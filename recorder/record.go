package recorder

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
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

// pageState 是页面里录制器状态的快照。
type pageState struct {
	Hooked   bool     `json:"hooked"`
	Tracks   int      `json:"tracks"`
	Chunks   int      `json:"chunks"`
	Bytes    int64    `json:"bytes"`
	Mime     string   `json:"mime"`
	RecState string   `json:"recState"`
	LoginReq bool     `json:"loginReq"`
	Log      []string `json:"log"`
}

const stateExpr = `(() => ({
	hooked: !!window.__bfHooked,
	tracks: (window.__bfTracks||[]).length,
	chunks: window.__bfChunks||0,
	bytes: window.__bfBytes||0,
	mime: window.__bfMime||'',
	recState: window.__bfRecorder ? window.__bfRecorder.state : 'none',
	loginReq: document.body ? document.body.innerText.includes('Login required') : false,
	log: (window.__bfLog||[]).slice(-6)
}))()`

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
	if err := cd.Call("Runtime.addBinding", map[string]any{"name": "__bitfanChunk"}, nil); err != nil {
		return nil, fmt.Errorf("注册数据通道失败: %v", err)
	}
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

	var written int64
	var mu sync.Mutex
	var lastChunkAt atomic.Int64
	lastChunkAt.Store(time.Now().UnixNano())

	// 页面自身的 JS 异常经常一串一串重复（例如站点订阅逻辑在无头环境里失败），
	// 同一个错误只打第一次，避免把真正的录制信息淹掉。
	pageErrs := map[string]int{}
	var pageErrsMu sync.Mutex

	// 事件循环：把页面回传的分片写盘。
	go func() {
		for {
			select {
			case <-cd.Closed():
				return
			case m := <-cd.events:
				switch m.Method {
				case "Runtime.bindingCalled":
					var p struct {
						Name    string `json:"name"`
						Payload string `json:"payload"`
					}
					if json.Unmarshal(m.Params, &p) != nil || p.Name != "__bitfanChunk" {
						continue
					}
					raw, err := base64.StdEncoding.DecodeString(p.Payload)
					if err != nil || len(raw) == 0 {
						continue
					}
					mu.Lock()
					n, _ := f.Write(raw)
					mu.Unlock()
					atomic.AddInt64(&written, int64(n))
					lastChunkAt.Store(time.Now().UnixNano())
				case "Runtime.exceptionThrown":
					var p struct {
						ExceptionDetails struct {
							Text      string `json:"text"`
							Exception struct {
								Description string `json:"description"`
							} `json:"exception"`
						} `json:"exceptionDetails"`
					}
					if json.Unmarshal(m.Params, &p) == nil {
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
		}
	}()

	logf("打开直播页: %s", opts.PageURL)
	if err := cd.Call("Page.navigate", map[string]any{"url": opts.PageURL}, nil); err != nil {
		return nil, fmt.Errorf("打开直播页失败: %v", err)
	}

	start := time.Now()
	lastReport := time.Now()
	var lastBytes int64
	started := false
	loginWarned := false
	chunkWarned := false
	stopped := false

	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	finish := func() (*Result, error) {
		// 让页面停止录制并把最后一块吐出来。
		_ = cd.Eval(`(() => { try { if (window.__bfRecorder && window.__bfRecorder.state !== 'inactive') { window.__bfRecorder.stop(); } } catch (e) {} return true; })()`, nil)
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			time.Sleep(300 * time.Millisecond)
			if time.Since(time.Unix(0, lastChunkAt.Load())) > 2*time.Second {
				break
			}
		}
		mu.Lock()
		_ = f.Sync()
		mu.Unlock()
		size := atomic.LoadInt64(&written)
		pageErrsMu.Lock()
		if len(pageErrs) > 0 {
			total := 0
			for _, n := range pageErrs {
				total += n
			}
			logf("页面自身报错 %d 次（%d 类），与录制文件无关", total, len(pageErrs))
		}
		pageErrsMu.Unlock()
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
		if size == 0 {
			return res, fmt.Errorf("没有录到任何音视频数据")
		}
		// 实际编码格式可能与预期不同（浏览器优先给 mp4），按真实 mime 修正扩展名。
		if ext := extFromMime(res.Mime, opts.WantVideo); ext != "" && filepath.Ext(res.Path) != ext {
			newPath := strings.TrimSuffix(res.Path, filepath.Ext(res.Path)) + ext
			mu.Lock()
			_ = f.Close()
			mu.Unlock()
			if err := os.Rename(res.Path, newPath); err == nil {
				res.Path = newPath
			}
		}
		return res, nil
	}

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
		case <-ticker.C:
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
		cur := atomic.LoadInt64(&written)
		if cur > 0 && opts.OnProgress != nil && cur != lastBytes {
			opts.OnProgress(cur, time.Since(start))
		}
		if time.Since(lastReport) >= 30*time.Second || (started && lastBytes == 0 && cur > 0) {
			logf("录制中 · 已录 %s · 轨道 %d · 分片 %d · 浏览器 %s",
				humanBytes(cur), st.Tracks, st.Chunks, browserName)
			lastReport = time.Now()
		}
		// 页面在出分片、本地却一直是 0 字节：说明分片没送到 Go 侧，打出页面日志便于定位。
		if cur == 0 && st.Chunks > 0 && !chunkWarned {
			chunkWarned = true
			logf("[warn] 页面已有 %d 个分片（页面累计 %s），本地仍无数据；页面日志: %s",
				st.Chunks, humanBytes(st.Bytes), strings.Join(st.Log, " | "))
		}
		lastBytes = cur

		// 页面里录制器已停（直播结束 / 轨道断开）：收尾。
		if started && st.RecState == "inactive" {
			logf("页面录制器已停止")
			return finish()
		}
	}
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
const hookScript = `
(() => {
  if (window.__bfHooked) return;
  window.__bfHooked = true;
  window.__bfTracks = [];
  window.__bfChunks = 0;
  window.__bfBytes = 0;
  window.__bfRecorder = null;
  window.__bfLog = [];
  const wantVideo = !!window.__bfWantVideo;
  const log = (m) => { try { window.__bfLog.push(new Date().toISOString().slice(11,19) + ' ' + m); } catch (e) {} };

  const OrigPC = window.RTCPeerConnection;
  if (!OrigPC) { log('no RTCPeerConnection'); return; }

  function pickMime(hasVideo) {
    const types = hasVideo
      ? ['video/mp4;codecs=avc1.42E01E,mp4a.40.2', 'video/mp4', 'video/webm;codecs=vp8,opus', 'video/webm;codecs=vp9,opus', 'video/webm']
      : ['audio/mp4;codecs=mp4a.40.2', 'audio/mp4', 'audio/webm;codecs=opus', 'audio/webm', 'audio/ogg;codecs=opus'];
    for (const m of types) {
      if (window.MediaRecorder && MediaRecorder.isTypeSupported(m)) return m;
    }
    return '';
  }

  function tryStart() {
    if (window.__bfRecorder) return;
    const audio = window.__bfTracks.filter(t => t.kind === 'audio' && t.readyState === 'live');
    const video = window.__bfTracks.filter(t => t.kind === 'video' && t.readyState === 'live');
    if (audio.length === 0) return;
    if (wantVideo && video.length === 0) return; // 再等一会儿视频轨
    const tracks = wantVideo ? audio.concat(video) : [audio[0]];
    try {
      const stream = new MediaStream(tracks);
      const mime = pickMime(tracks.length > 1);
      const rec = new MediaRecorder(stream, mime
        ? { mimeType: mime, audioBitsPerSecond: 192000, videoBitsPerSecond: 2500000 }
        : undefined);
      rec.ondataavailable = (ev) => {
        if (!ev.data || ev.data.size === 0) return;
        const fr = new FileReader();
        fr.onload = () => {
          const b64 = String(fr.result).split(',')[1] || '';
          window.__bfChunks++;
          window.__bfBytes += ev.data.size;
          try { window.__bitfanChunk(b64); } catch (e) { log('binding err ' + e); }
        };
        fr.readAsDataURL(ev.data);
      };
      rec.onerror = (e) => log('recorder error ' + (e && e.error));
      rec.start(5000);
      window.__bfRecorder = rec;
      window.__bfMime = rec.mimeType || mime;
      log('recorder started mime=' + window.__bfMime + ' tracks=' + tracks.length);
    } catch (e) { log('startRecorder err ' + e); }
  }

  function onTrack(ev) {
    try {
      const t = ev.track;
      if (!t) return;
      log('track kind=' + t.kind + ' readyState=' + t.readyState);
      window.__bfTracks.push(t);
      tryStart();
      // 视频轨迟迟不来（电台型 / 纯音频）时，兜底用已有轨道开录。
      setTimeout(tryStart, 6000);
    } catch (e) { log('onTrack err ' + e); }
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
})();
`
