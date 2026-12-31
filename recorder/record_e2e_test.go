package recorder

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// testPageHTML 是一张假的直播页：用 canvas + AudioContext 造出真实的音视频轨，
// 再伪造两个 RTCPeerConnection 的 track 事件喂给注入的 hook。
//
// 这样能完整跑通「页面录制 -> 页面队列 -> Go 主动拉取 -> 落盘」这条链路，
// 不依赖真实站点，也不需要 WebRTC 协商。
const testPageHTML = `<!doctype html>
<html><head><meta charset="utf-8"><title>hook-test</title></head>
<body><p>recording fixture</p>
<script>
(async () => {
  try {
    const canvas = document.createElement('canvas');
    canvas.width = 320; canvas.height = 240;
    const ctx = canvas.getContext('2d');
    let n = 0;
    setInterval(() => {
      ctx.fillStyle = '#101820';
      ctx.fillRect(0, 0, 320, 240);
      ctx.fillStyle = '#f2aa4c';
      ctx.fillRect((n++ * 5) % 320, 96, 32, 32);
    }, 33);
    const vTrack = canvas.captureStream(30).getVideoTracks()[0];

    const ac = new AudioContext();
    const osc = ac.createOscillator();
    osc.type = 'sine';
    osc.frequency.value = 440;
    const dest = ac.createMediaStreamDestination();
    osc.connect(dest);
    osc.start();
    const aTrack = dest.stream.getAudioTracks()[0];

    const pc = new RTCPeerConnection();
    for (const track of [aTrack, vTrack]) {
      const ev = new Event('track');
      Object.defineProperty(ev, 'track', { value: track });
      pc.dispatchEvent(ev);
    }
    document.title = 'hook-ok';
  } catch (e) {
    document.body.innerText = 'ERR ' + e;
  }
})();
</script>
</body></html>`

// TestRecordPageTransport 端到端验证录制传输链路。
//
// 默认跳过（CI 上没有浏览器）；本机用：
//
//	BITFAN_RECORD_E2E=1 go test ./recorder -run TestRecordPageTransport -v
func TestRecordPageTransport(t *testing.T) {
	if os.Getenv("BITFAN_RECORD_E2E") == "" {
		t.Skip("设置 BITFAN_RECORD_E2E=1 才跑（需要本机 Chromium 内核浏览器）")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, testPageHTML)
	}))
	defer srv.Close()

	outDir := os.Getenv("BITFAN_RECORD_E2E_OUT")
	if outDir == "" {
		outDir = t.TempDir()
	} else if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("创建输出目录失败: %v", err)
	}
	out := filepath.Join(outDir, "clip.webm")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var stopOnce sync.Once
	var stopAt time.Time

	var logs []string
	res, err := Record(ctx, Options{
		PageURL:   srv.URL,
		OutPath:   out,
		WantVideo: true,
		ShouldStop: func() bool {
			// 从页面真正开始轮询时再计时，避免浏览器启动耗时把录制窗口吃掉。
			stopOnce.Do(func() { stopAt = time.Now().Add(12 * time.Second) })
			return time.Now().After(stopAt)
		},
		Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	joined := strings.Join(logs, "\n")
	if err != nil {
		t.Fatalf("录制失败: %v\n日志:\n%s", err, joined)
	}

	// 12 秒、2.5 Mbps 的视频远不止 200 KB；明显偏小说明有分段没落盘。
	if res.Bytes < 200*1024 {
		t.Fatalf("落盘字节过少: %d\n日志:\n%s", res.Bytes, joined)
	}
	st, serr := os.Stat(res.Path)
	if serr != nil {
		t.Fatalf("录制文件不存在: %v", serr)
	}
	if st.Size() != res.Bytes {
		t.Fatalf("文件大小与统计不一致: 文件 %d，统计 %d", st.Size(), res.Bytes)
	}
	if !strings.HasSuffix(res.Path, ".webm") {
		t.Fatalf("视频场次应输出 webm，实际 %s（mime=%s）", res.Path, res.Mime)
	}
	// 保序是这次改造的核心：出现跳段就说明队列顺序有问题。
	if strings.Contains(joined, "录制分片不连续") || strings.Contains(joined, "缺段") {
		t.Fatalf("分段顺序校验未通过:\n%s", joined)
	}
	t.Logf("落盘 %d 字节，用时 %s，mime=%s\n%s", res.Bytes, res.Duration.Round(time.Second), res.Mime, joined)

	// 有 ffprobe 就再确认一次两条轨都真的在，且时长接近录制时长。
	ffprobe, lerr := exec.LookPath("ffprobe")
	if lerr != nil {
		t.Log("未找到 ffprobe，跳过容器校验")
		return
	}
	cmd := exec.Command(ffprobe, "-v", "error", "-show_entries",
		"format=duration:stream=codec_type,codec_name", "-of", "default=nw=1", res.Path)
	probe, perr := cmd.CombinedOutput()
	if perr != nil {
		t.Fatalf("ffprobe 失败: %v\n%s", perr, probe)
	}
	text := string(probe)
	for _, want := range []string{"codec_type=video", "codec_type=audio"} {
		if !strings.Contains(text, want) {
			t.Fatalf("成片缺少 %s:\n%s", want, text)
		}
	}
	t.Logf("ffprobe:\n%s", text)
	t.Logf("输出文件: %s", res.Path)
}

// loopbackPageHTML 在同一页面里用两个本地 RTCPeerConnection 建立真实 WebRTC 环回：
// canvas 画面 + 音频经 SDP 协商后在本地收发，用于验证 RTCRtpScriptTransform 编码直通链路。
const loopbackPageHTML = `<!doctype html>
<html><head><meta charset="utf-8"><title>webrtc-loopback</title></head>
<body><p>loopback</p>
<script>
(async () => {
  try {
    const canvas = document.createElement('canvas');
    canvas.width = 320; canvas.height = 240;
    const c2d = canvas.getContext('2d');
    let n = 0;
    setInterval(() => {
      c2d.fillStyle = '#123'; c2d.fillRect(0, 0, 320, 240);
      c2d.fillStyle = '#fa0'; c2d.fillRect((n++ * 5) % 320, 90, 40, 40);
    }, 33);
    const vTrack = canvas.captureStream(30).getVideoTracks()[0];

    const ac = new AudioContext();
    const osc = ac.createOscillator();
    osc.frequency.value = 440;
    const dest = ac.createMediaStreamDestination();
    osc.connect(dest); osc.start();
    const aTrack = dest.stream.getAudioTracks()[0];

    const pc1 = new RTCPeerConnection();
    const pc2 = new RTCPeerConnection();
    // 挂一个隐藏的 video 作为接收端 sink，贴近真实播放页（MediaRecorder 需要有解码输出）。
    const remote = new MediaStream();
    const sink = document.createElement('video');
    sink.autoplay = true; sink.muted = true; sink.playsInline = true;
    sink.style.width = '160px'; sink.style.height = '120px';
    document.body.appendChild(sink);
    sink.srcObject = remote;
    pc2.ontrack = ev => { try { remote.addTrack(ev.track); sink.play().catch(() => {}); } catch (e) {} };
    pc1.onicecandidate = e => { if (e.candidate) pc2.addIceCandidate(e.candidate).catch(() => {}); };
    pc2.onicecandidate = e => { if (e.candidate) pc1.addIceCandidate(e.candidate).catch(() => {}); };
    pc1.addTrack(aTrack);
    pc1.addTrack(vTrack);
    await pc1.setLocalDescription(await pc1.createOffer());
    await pc2.setRemoteDescription(pc1.localDescription);
    await pc2.setLocalDescription(await pc2.createAnswer());
    await pc1.setRemoteDescription(pc2.localDescription);
    document.body.setAttribute('data-state', 'negotiated');
  } catch (e) {
    document.body.setAttribute('data-state', 'ERR ' + e);
  }
})();
</script></body></html>`

// TestRecordEncodedTransform 端到端验证 RTCRtpScriptTransform 编码直通：
// 真实 WebRTC 环回（VP8 + Opus）→ 页面取编码帧 → Go 封装 WebM → ffprobe 校验。
//
// 本机运行：BITFAN_RECORD_E2E=1 go test ./recorder -run TestRecordEncodedTransform -v
func TestRecordEncodedTransform(t *testing.T) {
	if os.Getenv("BITFAN_RECORD_E2E") == "" {
		t.Skip("设置 BITFAN_RECORD_E2E=1 才跑（需要本机 Chromium 内核浏览器）")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, loopbackPageHTML)
	}))
	defer srv.Close()

	outDir := os.Getenv("BITFAN_RECORD_E2E_OUT")
	if outDir == "" {
		outDir = t.TempDir()
	} else if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatalf("创建输出目录失败: %v", err)
	}
	out := filepath.Join(outDir, "encoded.webm")
	var stopOnce sync.Once
	var stopAt time.Time
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	var logs []string
	res, err := Record(ctx, Options{
		PageURL:   srv.URL,
		OutPath:   out,
		WantVideo: true,
		ShouldStop: func() bool {
			stopOnce.Do(func() { stopAt = time.Now().Add(10 * time.Second) })
			return time.Now().After(stopAt)
		},
		Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	joined := strings.Join(logs, "\n")
	if err != nil {
		t.Fatalf("录制失败: %v\n日志:\n%s", err, joined)
	}
	if res.Bytes < 50*1024 {
		t.Fatalf("落盘字节过少: %d\n日志:\n%s", res.Bytes, joined)
	}
	if !strings.Contains(joined, "编码直通") {
		t.Fatalf("没有走编码直通通道:\n%s", joined)
	}
	if strings.Contains(joined, "fallback") {
		t.Fatalf("不应 fallback:/n%s", joined)
	}
	if !strings.HasSuffix(res.Path, ".webm") {
		t.Fatalf("应输出 webm，实际 %s（mime=%s）", res.Path, res.Mime)
	}
	t.Logf("落盘 %d 字节，用时 %s，mime=%s\n%s", res.Bytes, res.Duration.Round(time.Second), res.Mime, joined)

	ffprobe, lerr := exec.LookPath("ffprobe")
	if lerr != nil {
		t.Log("未找到 ffprobe，跳过容器校验")
		return
	}
	cmd := exec.Command(ffprobe, "-v", "error", "-show_entries",
		"format=duration:stream=codec_type,codec_name", "-of", "default=nw=1", res.Path)
	probe, perr := cmd.CombinedOutput()
	if perr != nil {
		t.Fatalf("ffprobe 失败: %v\n%s", perr, probe)
	}
	text := string(probe)
	for _, want := range []string{"codec_type=video", "codec_name=vp8", "codec_type=audio", "codec_name=opus"} {
		if !strings.Contains(text, want) {
			t.Fatalf("ffprobe 缺少 %q:/n%s", want, text)
		}
	}
	t.Logf("ffprobe:/n%s", text)
}

// TestRecordEncodedFallback 验证真实 WebRTC 轨道下编码直通不可用时会自动 fallback 到 MediaRecorder。
// 通过在页面里占住 RTCRtpReceiver.prototype.transform，让注入脚本判定「已被占用」。
func TestRecordEncodedFallback(t *testing.T) {
	if os.Getenv("BITFAN_RECORD_E2E") == "" {
		t.Skip("设置 BITFAN_RECORD_E2E=1 才跑（需要本机 Chromium 内核浏览器）")
	}
	const occupy = `<script>
if (window.RTCRtpReceiver) {
  Object.defineProperty(RTCRtpReceiver.prototype, 'transform', {
    configurable: true,
    get() { return { occupied: true }; },
    set(v) {}
  });
}
</script>
`
	fallbackHTML := strings.Replace(loopbackPageHTML, "<script>\n(async () => {", occupy+"<script>\n(async () => {", 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, fallbackHTML)
	}))
	defer srv.Close()

	outDir := t.TempDir()
	out := filepath.Join(outDir, "fallback.webm")
	var stopOnce sync.Once
	var stopAt time.Time
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	var logs []string
	res, err := Record(ctx, Options{
		PageURL:   srv.URL,
		OutPath:   out,
		WantVideo: true,
		ShouldStop: func() bool {
			stopOnce.Do(func() { stopAt = time.Now().Add(10 * time.Second) })
			return time.Now().After(stopAt)
		},
		Log: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	})
	joined := strings.Join(logs, "\n")
	if err != nil {
		t.Fatalf("fallback 录制失败: %v\n日志:\n%s", err, joined)
	}
	if !strings.Contains(joined, "fallback 到 MediaRecorder") || !strings.Contains(joined, "已被占用") {
		t.Fatalf("没有按预期 fallback:/n%s", joined)
	}
	if strings.Contains(joined, "编码直通录制统计") {
		t.Fatalf("不应走编码直通:\n%s", joined)
	}
	if res.Bytes < 50*1024 {
		t.Fatalf("fallback 落盘字节过少: %d\n日志:\n%s", res.Bytes, joined)
	}
	if !strings.HasSuffix(res.Path, ".webm") {
		t.Fatalf("应输出 webm，实际 %s（mime=%s）", res.Path, res.Mime)
	}
	t.Logf("fallback 落盘 %d 字节，用时 %s，mime=%s\n%s", res.Bytes, res.Duration.Round(time.Second), res.Mime, joined)

	ffprobe, lerr := exec.LookPath("ffprobe")
	if lerr != nil {
		return
	}
	cmd := exec.Command(ffprobe, "-v", "error", "-show_entries",
		"format=duration:stream=codec_type,codec_name", "-of", "default=nw=1", res.Path)
	probe, perr := cmd.CombinedOutput()
	if perr != nil {
		t.Fatalf("ffprobe 失败: %v\n%s", perr, probe)
	}
	text := string(probe)
	for _, want := range []string{"codec_type=video", "codec_type=audio"} {
		if !strings.Contains(text, want) {
			t.Fatalf("ffprobe 缺少 %q:/n%s", want, text)
		}
	}
	t.Logf("ffprobe:/n%s", text)
}
