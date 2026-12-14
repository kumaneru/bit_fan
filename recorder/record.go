package recorder

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Options 是浏览器录制的参数。
type Options struct {
	// PageURL 是直播页地址。
	PageURL string
	// Cookies 是要注入浏览器的登录 cookie。
	Cookies map[string]string
	// CookieDomain 默认 .bitfan.id。
	CookieDomain string
	// Proxy 是浏览器使用的代理（nil 表示直连）。
	Proxy *url.URL
	// BrowserPath 为空时自动查找本机 Edge / Chrome。
	BrowserPath string
	// OutPath 是输出文件路径。
	OutPath string
	// WantVideo 为 true 时连同视频轨一起录（视频型直播）；否则只录音频。
	WantVideo bool
	// Log 打印进度。
	Log func(format string, args ...any)
	// ShouldStop 每次轮询时被调用，返回 true 则收尾结束（直播已下播等）。
	ShouldStop func() bool
	// OnProgress 收到新数据时回调（已落盘字节数、已录时长）。
	OnProgress func(written int64, elapsed time.Duration)
}

// Result 是一次录制的结果。
type Result struct {
	Path     string
	Bytes    int64
	Duration time.Duration
	Mime     string
	Browser  string
}

// pullInterval 是向页面取录制数据的间隔。
//
// 数据不再由页面通过 Runtime.addBinding 主动推送：binding 传大字符串时会被静默丢弃，
// 页面侧只能看到「分片数在涨」，Go 侧一个字节都收不到（就是那个 0 B 的故障）。
// 改成小步主动拉取后，每一块的到达、顺序、长度都能在 Go 侧核对。
const (
	pullInterval  = 120 * time.Millisecond
	pullPerPass   = 6  // 每次最多取几块（约 1.1 MB 原始数据），落盘慢时可追赶
	flushMaxWait  = 20 // 收尾时最多再排空多少秒
	flushIdleStop = 2  // 连续多少秒没有新数据判定排空结束
)

// pageState 是页面里录制器状态的快照。
type pageState struct {
	Hooked   bool   `json:"hooked"`
	Tracks   int    `json:"tracks"`
	Chunks   int    `json:"chunks"` // MediaRecorder 已产出的分段数
	Bytes    int64  `json:"bytes"`  // 页面累计产出的原始字节
	Mime     string `json:"mime"`
	RecState string `json:"recState"`
	LoginReq bool   `json:"loginReq"`
	// 待取队列：SegTotal-SegHead 就是还压在页面里的分段数。
	SegHead     int      `json:"segHead"`
	SegTotal    int      `json:"segTotal"`
	QueuedBytes int64    `json:"queuedBytes"`
	Dropped     int      `json:"dropped"`
	Holes       int      `json:"holes"`
	Log         []string `json:"log"`
}

// pulledChunk 是页面 __bfTake() 返回的一块数据。
type pulledChunk struct {
	Seg  int    `json:"s"`    // 分段号（MediaRecorder 的一次 dataavailable）
	Off  int    `json:"o"`    // 段内 base64 字符偏移
	Data string `json:"d"`    // base64 片段，长度不超过 192 KiB 字符
	Last bool   `json:"last"` // 是否为该段的最后一块
	Hole bool   `json:"hole"` // 页面判定该段读取失败、主动跳过
	Err  string `json:"err"`
}

const stateExpr = `(() => ({
	hooked: !!window.__bfHooked,
	tracks: (window.__bfTracks||[]).length,
	chunks: window.__bfChunks||0,
	bytes: window.__bfBytes||0,
	mime: window.__bfMime||'',
	recState: window.__bfRecorder ? window.__bfRecorder.state : 'none',
	loginReq: document.body ? document.body.innerText.includes('Login required') : false,
	segHead: window.__bfHead||0,
	segTotal: window.__bfSegAlloc||0,
	queuedBytes: window.__bfQueuedBytes||0,
	dropped: window.__bfDropped||0,
	holes: window.__bfHoles||0,
	log: (window.__bfLog||[]).slice(-6)
}))()`

const takeExpr = `(() => {
	try { return window.__bfTake ? window.__bfTake() : null; }
	catch (e) { return { err: String(e) }; }
})()`

const stopExpr = `(() => {
	try {
		if (window.__bfRecorder && window.__bfRecorder.state !== 'inactive') window.__bfRecorder.stop();
	} catch (e) {}
	return true;
})()`

// Record 录制一场直播，直到 ctx 取消或 ShouldStop 返回 true。
func Record(ctx context.Context, opts Options) (*Result, error) {
	logf := opts.Log
	if logf == nil {
		logf = func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	}
	if opts.PageURL == "" {
		return nil, fmt.Errorf("缺少直播页地址")
	}
	if opts.OutPath == "" {
		return nil, fmt.Errorf("缺少输出路径")
	}
	if err := os.MkdirAll(filepath.Dir(opts.OutPath), 0o755); err != nil {
		return nil, fmt.Errorf("创建输出目录失败: %v", err)
	}

	browserPath, browserName := opts.BrowserPath, ""
	if browserPath == "" {
		browserPath, browserName = FindBrowser()
	}
	if browserPath == "" {
		return nil, fmt.Errorf("未找到可用的 Chromium 内核浏览器（Microsoft Edge / Google Chrome），无法录制直播")
	}
	if browserName == "" {
		browserName = filepath.Base(browserPath)
	}

	lb, err := launch(launchOptions{BrowserPath: browserPath, Proxy: opts.Proxy, WindowSize: "1280,900"})
	if err != nil {
		return nil, err
	}
	defer lb.kill()

	pageWS, err := lb.newPageTarget()
	if err != nil {
		return nil, err
	}
	cd, err := newCDP(pageWS)
	if err != nil {
		return nil, err
	}
	defer cd.Close()

	_ = cd.Call("Page.enable", nil, nil)
	_ = cd.Call("Runtime.enable", nil, nil)
	_ = cd.Call("Network.enable", nil, nil)
	hook := hookScript
	if opts.WantVideo {
		hook = "window.__bfWantVideo = true;\n" + hook
	}
	if err := cd.Call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": hook}, nil); err != nil {
		return nil, fmt.Errorf("注入录制脚本失败: %v", err)
	}

	domain := opts.CookieDomain
	if domain == "" {
		domain = ".bitfan.id"
	}
	for name, val := range opts.Cookies {
		if val == "" {
			continue
		}
		var r struct {
			Success bool `json:"success"`
		}
		_ = cd.Call("Network.setCookie", map[string]any{
			"name": name, "value": val, "domain": domain,
			"path": "/", "secure": true, "httpOnly": true,
		}, &r)
		if !r.Success {
			logf("[warn] 注入 cookie %s 失败", name)
		}
	}

	f, err := os.Create(opts.OutPath)
	if err != nil {
		return nil, fmt.Errorf("创建输出文件失败: %v", err)
	}
	defer f.Close()

	// 页面自身的 JS 异常经常一串一串重复（例如站点订阅逻辑在无头环境里失败），
	// 同一个错误只打第一次，避免把真正的录制信息淹掉。
	pageErrs := map[string]int{}
	var pageErrsMu sync.Mutex

	go func() {
		for {
			select {
			case <-cd.Closed():
				return
			case m := <-cd.events:
				switch m.Method {
				case "Runtime.exceptionThrown":
					var p struct {
						ExceptionDetails struct {
							Text      string `json:"text"`
							Exception struct {
								Description string `json:"description"`
							} `json:"exception"`
						} `json:"exceptionDetails"`
					}
					if json.Unmarshal(m.Params, &p) != nil {
						continue
					}
					d := p.ExceptionDetails.Exception.Description
					if d == "" {
						d = p.ExceptionDetails.Text
					}
					key := truncate(d, 80)
					pageErrsMu.Lock()
					first := pageErrs[key] == 0
					pageErrs[key]++
					pageErrsMu.Unlock()
					if first {
						logf("[warn] 页面异常: %s（同类错误后续不再重复打印，不影响录制文件本身）", truncate(d, 200))
					}
				}
			}
		}
	}()

	logf("打开直播页: %s", opts.PageURL)
	if err := cd.Call("Page.navigate", map[string]any{"url": opts.PageURL}, nil); err != nil {
		return nil, fmt.Errorf("打开直播页失败: %v", err)
	}

	start := time.Now()
	lastReport := time.Now()
	var written int64
	var lastBytes int64
	var writeErr error
	// 分段连续性校验：期望的下一块必须接着上一块。
	expectSeg, expectOff := 0, 0
	gaps, holes, decodeErrs := 0, 0, 0
	started := false
	loginWarned := false
	chunkWarned := false
	dropWarned := false
	stallWarned := false
	var lastSegTotal int
	var segStallSince time.Time
	stopped := false

	// drain 向页面取数据并写盘，返回本轮取到的块数。
	// 只在主 goroutine 调用，因此 written / f 都不需要加锁。
	drain := func(max int) int {
		took := 0
		for i := 0; i < max; i++ {
			var c *pulledChunk
			if err := cd.Eval(takeExpr, &c); err != nil || c == nil {
				break
			}
			took++
			if c.Err != "" {
				decodeErrs++
				if decodeErrs <= 3 {
					logf("[warn] 页面取录制数据失败: %s", truncate(c.Err, 160))
				}
				continue
			}
			if c.Hole {
				holes++
				expectSeg, expectOff = c.Seg+1, 0
				continue
			}
			if c.Seg != expectSeg || c.Off != expectOff {
				gaps++
				if gaps == 1 {
					logf("[warn] 录制分片不连续：期望第 %d 段偏移 %d，收到第 %d 段偏移 %d（后续可能音画错位）",
						expectSeg, expectOff, c.Seg, c.Off)
				}
			}
			expectSeg, expectOff = c.Seg, c.Off+len(c.Data)
			if c.Last {
				expectSeg, expectOff = c.Seg+1, 0
			}
			raw, derr := base64.StdEncoding.DecodeString(c.Data)
			if derr != nil || len(raw) == 0 {
				decodeErrs++
				if decodeErrs <= 3 {
					logf("[warn] 录制分片解码失败（第 %d 次）: %v", decodeErrs, derr)
				}
				continue
			}
			n, werr := f.Write(raw)
			if werr != nil {
				writeErr = werr
				logf("[warn] 写入录制文件失败: %v", werr)
				return took
			}
			written += int64(n)
		}
		return took
	}

	finish := func() (*Result, error) {
		// 页面停止录制，最后一段会在 ondataavailable 里落到队列。
		_ = cd.Eval(stopExpr, nil)
		// 主动把页面里剩下的分段取完；连续几秒没有新数据就认为取空了。
		deadline := time.Now().Add(flushMaxWait * time.Second)
		idleSince := time.Now()
		for time.Now().Before(deadline) {
			before := written
			drain(16)
			if written != before {
				idleSince = time.Now()
			} else if time.Since(idleSince) > flushIdleStop*time.Second {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		_ = f.Sync()

		size := written
		pageErrsMu.Lock()
		if len(pageErrs) > 0 {
			total := 0
			for _, n := range pageErrs {
				total += n
			}
			logf("页面自身报错 %d 次（%d 类），与录制文件无关", total, len(pageErrs))
		}
		pageErrsMu.Unlock()
		if gaps > 0 || holes > 0 || decodeErrs > 0 {
			logf("录制数据自检：序号不连续 %d 次、缺段 %d 次、解码失败 %d 次", gaps, holes, decodeErrs)
		}

		res := &Result{
			Path:     opts.OutPath,
			Bytes:    size,
			Duration: time.Since(start),
			Browser:  browserName,
		}
		var st pageState
		if cd.Eval(stateExpr, &st) == nil {
			res.Mime = st.Mime
		}
		if writeErr != nil {
			return res, fmt.Errorf("写入录制文件失败: %v", writeErr)
		}
		if size == 0 {
			return res, fmt.Errorf("没有录到任何音视频数据")
		}
		// 实际编码格式可能与预期不同（浏览器优先给 mp4），按真实 mime 修正扩展名。
		if ext := extFromMime(res.Mime, opts.WantVideo); ext != "" && filepath.Ext(res.Path) != ext {
			newPath := strings.TrimSuffix(res.Path, filepath.Ext(res.Path)) + ext
			_ = f.Close()
			if err := os.Rename(res.Path, newPath); err == nil {
				res.Path = newPath
			}
		}
		if strings.HasSuffix(res.Path, ".webm") {
			_ = f.Close()
			if n := finalizeWebM(res.Path, logf); n > 0 {
				res.Bytes = n
			}
		}
		return res, nil
	}

	pullTicker := time.NewTicker(pullInterval)
	defer pullTicker.Stop()
	reportTicker := time.NewTicker(3 * time.Second)
	defer reportTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			logf("收到停止信号，正在收尾 ...")
			return finish()
		case <-cd.Closed():
			if stopped {
				return finish()
			}
			return nil, fmt.Errorf("浏览器连接中断，录制中止")
		case <-pullTicker.C:
			drain(pullPerPass)
		case <-reportTicker.C:
		}

		if opts.ShouldStop != nil && opts.ShouldStop() {
			stopped = true
			logf("直播已结束，正在收尾 ...")
			return finish()
		}

		var st pageState
		if err := cd.Eval(stateExpr, &st); err != nil {
			continue
		}
		if st.LoginReq && !loginWarned {
			loginWarned = true
			logf("[warn] 页面显示需要登录，录制可能失败（请检查登录态）")
		}
		if st.RecState == "recording" && !started {
			started = true
			logf("已开始录制（%s，%s）", st.Mime, browserName)
		}
		cur := written
		if cur > 0 && opts.OnProgress != nil && cur != lastBytes {
			opts.OnProgress(cur, time.Since(start))
		}
		if time.Since(lastReport) >= 30*time.Second || (started && lastBytes == 0 && cur > 0) {
			logf("录制中 · 已录 %s · 轨道 %d · 分段 %d · 待取 %d · 浏览器 %s",
				humanBytes(cur), st.Tracks, st.Chunks, st.SegTotal-st.SegHead, browserName)
			lastReport = time.Now()
		}
		// 页面在出分片、本地却一直是 0 字节：说明数据没送到 Go 侧。
		if cur == 0 && st.Chunks > 0 && !chunkWarned {
			chunkWarned = true
			logf("[warn] 页面已产出 %d 个分段（页面累计 %s），本地仍无数据；待取 %d 段 / %s，页面日志: %s",
				st.Chunks, humanBytes(st.Bytes), st.SegTotal-st.SegHead, humanBytes(st.QueuedBytes), strings.Join(st.Log, " | "))
		}
		if st.Dropped > 0 && !dropWarned {
			dropWarned = true
			logf("[warn] 页面待取队列溢出，已丢弃 %d 个分段（取数跟不上产出，文件会缺数据）", st.Dropped)
		}
		// 录制状态还是 recording，但页面不再产出新分段：说明采集侧卡住了。
		// 真实直播里这通常意味着播放器被静音/切后台，越早看到越好。
		if st.RecState == "recording" {
			if st.SegTotal == lastSegTotal {
				if segStallSince.IsZero() {
					segStallSince = time.Now()
				} else if !stallWarned && time.Since(segStallSince) > 8*time.Second {
					stallWarned = true
					logf("[warn] 页面已 8 秒没有产出新分段（采集可能卡住），页面日志: %s", strings.Join(st.Log, " | "))
				}
			} else {
				segStallSince = time.Time{}
				lastSegTotal = st.SegTotal
			}
		}
		lastBytes = cur

		// 页面里录制器已停（直播结束 / 轨道断开）：收尾。
		if started && st.RecState == "inactive" {
			logf("页面录制器已停止（累计分段 %d，页面日志: %s）", st.Chunks, strings.Join(st.Log, " | "))
			return finish()
		}
	}
}

// finalizeWebM 用 ffmpeg 无损重封装一次，补上流式 WebM 缺失的 Duration/Cues。
//
// MediaRecorder 是边录边写的，产出的 WebM 没有总时长，播放器会把它当成还在直播的流，
// 进度条拖不动。remux 不改编码，只重写头部，几百毫秒就能完成。
// 没装 ffmpeg 或失败时返回 0，原文件保持可用。
func finalizeWebM(path string, logf func(string, ...any)) int64 {
	ff, err := exec.LookPath("ffmpeg")
	if err != nil {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	tmp := path + ".fix.webm"
	cmd := exec.CommandContext(ctx, ff, "-y", "-v", "error", "-i", path, "-c", "copy", tmp)
	if out, err := cmd.CombinedOutput(); err != nil {
		_ = os.Remove(tmp)
		logf("[warn] 补写视频时长失败（录制文件本身可播放）: %s", truncate(strings.TrimSpace(string(out)), 160))
		return 0
	}
	fi, err := os.Stat(tmp)
	if err != nil || fi.Size() == 0 {
		_ = os.Remove(tmp)
		return 0
	}
	if err := os.Remove(path); err != nil {
		_ = os.Remove(tmp)
		return 0
	}
	if err := os.Rename(tmp, path); err != nil {
		return 0
	}
	return fi.Size()
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.2f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	default:
		return fmt.Sprintf("%d B", n)
	}
}

// extFromMime 按浏览器实际使用的编码格式给出文件扩展名。
func extFromMime(mime string, wantVideo bool) string {
	m := strings.ToLower(strings.TrimSpace(strings.Split(mime, ";")[0]))
	switch m {
	case "audio/mp4":
		return ".m4a"
	case "video/mp4":
		return ".mp4"
	case "audio/webm":
		return ".weba"
	case "video/webm":
		return ".webm"
	case "audio/ogg":
		return ".ogg"
	}
	if m == "" {
		return ""
	}
	if wantVideo {
		return ".webm"
	}
	return ".weba"
}

// hookScript 在页面最前面执行：包裹 RTCPeerConnection 抓远端轨并用 MediaRecorder 录制。
//
// 录制数据存在页面队列里（window.__bfSegs），由 Go 侧按 192 KiB 主动取走，
// 不再通过 Runtime.addBinding 推送——binding 传大字符串会静默丢数据。
const hookScript = `
(() => {
  if (window.__bfHooked) return;
  window.__bfHooked = true;
  window.__bfTracks = [];
  window.__bfChunks = 0;        // MediaRecorder 已产出的分段数
  window.__bfBytes = 0;         // 页面累计产出的原始字节
  window.__bfRecorder = null;
  window.__bfLog = [];
  window.__bfSegs = {};         // 段号 -> base64 字符串（FileReader 读好后）
  window.__bfSegAt = {};        // 段号 -> 分配时间（用来判定读取卡死）
  window.__bfSegAlloc = 0;      // 已分配出去的段号总数
  window.__bfHead = 0;          // 下一个要被取走的段号
  window.__bfOff = 0;           // 当前段内已取走的字符偏移
  window.__bfQueuedBytes = 0;   // 已读好、还没被取走的 base64 字符数
  window.__bfDropped = 0;
  window.__bfHoles = 0;
  window.__bfTakeSeq = 0;
  const PIECE = 196608;         // 192 KiB，4 的倍数，每块可独立 base64 解码
  const MAX_QUEUE = 64 * 1024 * 1024;
  const wantVideo = !!window.__bfWantVideo;
  const log = (m) => {
    try {
      window.__bfLog.push(new Date().toISOString().slice(11, 19) + ' ' + m);
      if (window.__bfLog.length > 40) window.__bfLog.shift();
    } catch (e) {}
  };

  // Go 侧定时调用：按段号顺序取一块。队首段还没读好就返回 null，
  // 保证落盘顺序与 MediaRecorder 产出的顺序一致（乱序会直接毁掉时间戳）。
  window.__bfTake = () => {
    const head = window.__bfHead;
    const seg = window.__bfSegs[head];
    if (!seg) {
      const at = window.__bfSegAt[head];
      if (at && Date.now() - at > 15000) {
        delete window.__bfSegAt[head];
        window.__bfHead++;
        window.__bfOff = 0;
        window.__bfHoles++;
        log('skip stuck segment ' + head);
        return { hole: true, s: head };
      }
      return null;
    }
    const off = window.__bfOff;
    const piece = seg.slice(off, off + PIECE);
    window.__bfOff = off + piece.length;
    const last = window.__bfOff >= seg.length;
    if (last) {
      window.__bfQueuedBytes -= seg.length;
      delete window.__bfSegs[head];
      delete window.__bfSegAt[head];
      window.__bfHead++;
      window.__bfOff = 0;
    }
    return { s: head, o: off, d: piece, last: last };
  };

  const OrigPC = window.RTCPeerConnection;
  if (!OrigPC) { log('no RTCPeerConnection'); return; }

  function pickMime(hasVideo) {
    const types = hasVideo
      // 视频场次优先 WebM(VP8 + Opus)：Chromium 的 MP4(fMP4) 封装在长时间录制里
      // 容易写出重复时间戳，是音画不同步的主要嫌疑；WebM 的时间戳语义更稳。
      ? ['video/webm;codecs=vp8,opus', 'video/webm;codecs=vp9,opus', 'video/webm',
         'video/mp4;codecs=avc1.42E01E,mp4a.40.2', 'video/mp4']
      // 纯音频场次继续用 MP4/AAC：m4a 兼容性更好，也不存在音画同步问题。
      : ['audio/mp4;codecs=mp4a.40.2', 'audio/mp4',
         'audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus'];
    for (const m of types) {
      if (window.MediaRecorder && MediaRecorder.isTypeSupported(m)) return m;
    }
    return '';
  }

  function startWith(tracks, why) {
    try {
      const stream = new MediaStream(tracks);
      const hasVideo = tracks.some(t => t.kind === 'video');
      const mime = pickMime(hasVideo);
      const rec = new MediaRecorder(stream, mime
        ? { mimeType: mime, audioBitsPerSecond: 192000, videoBitsPerSecond: 2500000 }
        : undefined);
      rec.ondataavailable = (ev) => {
        if (!ev.data || ev.data.size === 0) return;
        // 段号在事件里立刻分配，FileReader 读完后才进队列：
        // 这样即使多个 Blob 的读取完成顺序颠倒，取数时仍按段号还原原始顺序。
        const seq = window.__bfSegAlloc++;
        window.__bfSegAt[seq] = Date.now();
        const fr = new FileReader();
        fr.onload = () => {
          delete window.__bfSegAt[seq];
          // FileReader 给的是 data:<mime>,<base64>，而 mime 本身可能带逗号
          // （video/webm;codecs=vp8,opus），所以不能用 split(',')[1]：
          // 那样拿到的是 "opus;base64,..."，base64 解码必然失败，
          // 结果就是页面分片数一直涨、本地却始终 0 字节。按标记定位。
          const url = String(fr.result || '');
          const mark = url.indexOf(';base64,');
          const b64 = mark >= 0 ? url.slice(mark + 8) : '';
          if (!b64) { log('empty segment ' + seq); return; }
          if (window.__bfQueuedBytes + b64.length > MAX_QUEUE) {
            window.__bfDropped++;
            log('queue full, drop segment ' + seq);
            return;
          }
          window.__bfQueuedBytes += b64.length;
          window.__bfSegs[seq] = b64;
          window.__bfChunks++;
          window.__bfBytes += ev.data.size;
        };
        fr.onerror = () => { delete window.__bfSegAt[seq]; log('read segment failed ' + seq); };
        fr.readAsDataURL(ev.data);
      };
      rec.onerror = (e) => log('recorder error ' + (e && e.error));
      rec.start(2000);  // 2 秒一段：段更小，取数更及时，单段丢失影响也更小
      window.__bfRecorder = rec;
      window.__bfMime = rec.mimeType || mime;
      log('recorder started mime=' + window.__bfMime + ' tracks=' + tracks.length + ' ' + why);
    } catch (e) {
      log('startRecorder err ' + e);
    }
  }

  let ticks = 0;
  function tryStart() {
    if (window.__bfRecorder) return;
    const aLive = window.__bfTracks.filter(t => t.kind === 'audio' && t.readyState === 'live');
    const a = aLive.find(t => !t.muted) || aLive[0];
    if (!a) return;
    if (!wantVideo) {
      startWith([a], 'audio-only');
      return;
    }
    const vLive = window.__bfTracks.filter(t => t.kind === 'video' && t.readyState === 'live');
    const v = vLive.find(t => !t.muted) || vLive[0];
    if (!v) {
      // 只有音频轨：等 15 秒仍没有视频轨，就按纯音频录，别把整场丢掉。
      if (ticks >= 30) startWith([a], 'no-video-fallback');
      return;
    }
    // 视频轨收到了但还没出数据（muted）时最多再等 6 秒，
    // 避免音频先开录、视频晚到造成的开口音画偏移。
    if (!v.muted || ticks >= 12) startWith([a, v], v.muted ? 'video-not-ready' : 'ready');
  }

  function tick() {
    if (window.__bfRecorder) return;
    ticks++;
    tryStart();
    if (window.__bfRecorder) return;
    if (ticks < 120) setTimeout(tick, 500);
  }

  function onTrack(ev) {
    try {
      const t = ev.track;
      if (!t) return;
      log('track kind=' + t.kind + ' readyState=' + t.readyState + ' muted=' + t.muted);
      window.__bfTracks.push(t);
      try { t.addEventListener('unmute', () => { log(t.kind + ' unmuted'); tryStart(); }); } catch (e) {}
      tryStart();
    } catch (e) {
      log('onTrack err ' + e);
    }
  }

  const Wrapped = function (...args) {
    const pc = new OrigPC(...args);
    try { pc.addEventListener('track', onTrack); } catch (e) { log('addEventListener err ' + e); }
    log('RTCPeerConnection created');
    return pc;
  };
  Wrapped.prototype = OrigPC.prototype;
  for (const k of Object.getOwnPropertyNames(OrigPC)) {
    if (k === 'prototype' || k === 'length' || k === 'name') continue;
    try { Wrapped[k] = OrigPC[k]; } catch (e) {}
  }
  window.RTCPeerConnection = Wrapped;
  log('hook installed wantVideo=' + wantVideo);
  setTimeout(tick, 300);  // 兜底轮询：track 事件没触发但流已就绪的场次也能开录
})();
`
