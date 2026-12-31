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
	// 编码直通（RTCRtpScriptTransform）状态
	Mode           string `json:"mode"`
	EncStatus      string `json:"encStatus"`
	EncReason      string `json:"encReason"`
	EncCodecV      string `json:"encCodecV"`
	EncCodecA      string `json:"encCodecA"`
	EncFrames      int    `json:"encFrames"`
	EncQueued      int    `json:"encQueued"`
	EncQueuedBytes int64  `json:"encQueuedBytes"`
	EncDropped     int    `json:"encDropped"`
	EncAudioOnly   bool   `json:"encAudioOnly"`
	EncWorkerErr   string `json:"encWorkerErr"`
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
	log: (window.__bfLog||[]).slice(-6),
	mode: window.__bfMode||'',
	encStatus: window.__bfEncStatus||'',
	encReason: window.__bfEncReason||'',
	encCodecV: window.__bfEncCodecV||'',
	encCodecA: window.__bfEncCodecA||'',
	encFrames: window.__bfEncFrames||0,
	encQueued: (window.__bfEncQ||[]).length,
	encQueuedBytes: window.__bfEncQueuedBytes||0,
	encDropped: window.__bfEncDropped||0,
	encAudioOnly: !!window.__bfEncAudioOnly,
	encWorkerErr: window.__bfEncWorkerErr||''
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

// 编码直通取帧：每次返回一批编码帧（最多约 192 KiB 原始数据）。
const encTakeExpr = `(() => {
	try { return window.__bfTakeEnc ? window.__bfTakeEnc() : null; }
	catch (e) { return { err: String(e) }; }
})()`

const encFlushExpr = `(() => {
	try { if (window.__bfEncFlush) window.__bfEncFlush(); } catch (e) {}
	return true;
})()`

// encFrameJSON 是页面返回的一帧编码数据。
type encFrameJSON struct {
	I   int    `json:"i"`   // receiver id
	K   int    `json:"k"`   // 0 音频 1 视频
	C   string `json:"c"`   // 编码名：vp8/opus...
	TS  int64  `json:"ts"`  // RTP ticks（Chrome 的 frame.timestamp）
	TM  int64  `json:"tm"`  // 页面到达时间（Date.now，毫秒）
	Key bool   `json:"key"` // 是否关键帧
	W   int    `json:"w"`
	H   int    `json:"h"`
	S   uint32 `json:"s"`
	CH  int    `json:"ch"`
	D   string `json:"d"` // base64 编码帧数据
}

type encBatchJSON struct {
	AudioOnly bool           `json:"ao"`
	Frames    []encFrameJSON `json:"f"`
	Err       string         `json:"err"`
}

// Record 录制一场直播，直到 ctx 取消或 ShouldStop 返回 true。
func Record(ctx context.Context, opts Options) (*Result, error) {
	return recordImpl(ctx, opts)
}

func recordImpl(ctx context.Context, opts Options) (*Result, error) {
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

	// ---------------------- 编码直通（RTCRtpScriptTransform） ----------------------
	mode := "" // "" / "media" / "encoded"
	fallbackLogged := false
	workerWarned := false
	var mux *webmMuxer
	var pendingAudio, pendingVideo []encodedPacket
	var sawVideoKey bool
	encFramesSeen, encKeysSeen := 0, 0
	encAudioOnlyFlag := false
	codecV, codecA := "", ""

	startMuxAudioOnly := func() error {
		if len(pendingAudio) == 0 {
			return nil
		}
		first := pendingAudio[0]
		ac := normalizeCodec(first.Codec)
		if ac == "" {
			ac = "opus"
		}
		ch := first.Channels
		if ch <= 0 {
			ch = 2
		}
		_ = f.Truncate(0)
		if _, err := f.Seek(0, 0); err != nil {
			return err
		}
		anchor := first.ArrivalMs
		m, err := newWebMMuxer(webmOptions{
			HasAudio: true, AudioCodec: ac, Channels: ch, StartMs: anchor, File: f,
		})
		if err != nil {
			return err
		}
		mux = m
		codecA = ac
		encAudioOnlyFlag = true
		nAudio := len(pendingAudio)
		for _, pkt := range pendingAudio {
			if e := mux.WritePacket(pkt); e != nil {
				return e
			}
		}
		pendingAudio, pendingVideo = nil, nil
		logf("已启动编码直通封装：纯音频 %s（%d 声道），开头缓存 %d 帧", ac, ch, nAudio)
		return nil
	}

	startMuxAV := func() error {
		if len(pendingVideo) == 0 || len(pendingAudio) == 0 {
			return nil
		}
		videoKey := pendingVideo[0] // 首帧必为关键帧
		// 视频关键帧之前缓冲的音频只保留 1.5 秒，避免开头音频拖太长。
		cut := 0
		for cut < len(pendingAudio) && pendingAudio[cut].ArrivalMs < videoKey.ArrivalMs-1500 {
			cut++
		}
		audio := pendingAudio[cut:]
		sortPacketsByArrival(audio)
		anchor := videoKey.ArrivalMs
		if len(audio) > 0 && audio[0].ArrivalMs < anchor {
			anchor = audio[0].ArrivalMs
		}
		w, h := videoKey.Width, videoKey.Height
		vc := normalizeCodec(videoKey.Codec)
		var codecPrivate []byte
		if vc == "h264" {
			sps, pps := h264ParamSets(videoKey.Data)
			var err error
			codecPrivate, err = buildAVCC(sps, pps)
			if err != nil {
				return fmt.Errorf("H.264 关键帧无法提取 SPS/PPS: %v", err)
			}
			if w <= 0 || h <= 0 {
				if info, ok := parseH264SPS(sps); ok {
					w, h = info.width, info.height
				}
			}
		}
		if (w <= 0 || h <= 0) && vc == "vp8" {
			if cw, chh, ok := vp8Dimensions(videoKey.Data); ok {
				w, h = cw, chh
			}
		}
		if w <= 0 || h <= 0 {
			return fmt.Errorf("视频关键帧缺少宽高信息（编码 %s）", videoKey.Codec)
		}
		ac := "opus"
		ch := 2
		if len(audio) > 0 {
			if c := normalizeCodec(audio[0].Codec); c != "" {
				ac = c
			}
			if audio[0].Channels > 0 {
				ch = audio[0].Channels
			}
		}
		_ = f.Truncate(0)
		if _, err := f.Seek(0, 0); err != nil {
			return err
		}
		m, err := newWebMMuxer(webmOptions{
			HasVideo: true, HasAudio: true, VideoCodec: vc, AudioCodec: ac,
			Width: w, Height: h, Channels: ch, StartMs: anchor, File: f,
			CodecPrivate: codecPrivate,
		})
		if err != nil {
			return err
		}
		mux = m
		codecV, codecA = vc, ac
		encAudioOnlyFlag = false
		for _, pkt := range audio {
			if e := mux.WritePacket(pkt); e != nil {
				return e
			}
		}
		nVideo := 0
		for _, pkt := range pendingVideo {
			if e := mux.WritePacket(pkt); e != nil {
				return e
			}
			nVideo++
		}
		pendingAudio, pendingVideo = nil, nil
		logf("已启动编码直通封装：视频 %s %dx%d / 音频 %s，开头缓冲音频 %d 帧、视频 %d 帧", vc, w, h, ac, len(audio), nVideo)
		return nil
	}

	handleEncPkt := func(pkt encodedPacket, audioOnly bool) error {
		encFramesSeen++
		if pkt.Kind == 1 && pkt.Key {
			encKeysSeen++
		}
		if mux != nil {
			if pkt.Kind == 1 && encAudioOnlyFlag {
				return nil
			}
			return mux.WritePacket(pkt)
		}
		if pkt.Kind == 1 {
			if audioOnly {
				return nil
			}
			if !sawVideoKey {
				if !pkt.Key {
					return nil // 等第一个视频关键帧，之前的 delta 帧丢弃
				}
				sawVideoKey = true
			}
			pendingVideo = append(pendingVideo, pkt)
		} else {
			pendingAudio = append(pendingAudio, pkt)
			if len(pendingAudio) > 4000 {
				pendingAudio = pendingAudio[len(pendingAudio)-4000:]
			}
		}
		if audioOnly {
			return startMuxAudioOnly()
		}
		if sawVideoKey && len(pendingAudio) > 0 {
			return startMuxAV()
		}
		return nil
	}

	handleEncFrame := func(fr encFrameJSON, audioOnly bool) error {
		raw, derr := base64.StdEncoding.DecodeString(fr.D)
		if derr != nil || len(raw) == 0 {
			decodeErrs++
			if decodeErrs <= 3 {
				logf("[warn] 编码帧解码失败（第 %d 次）: %v", decodeErrs, derr)
			}
			return nil
		}
		pkt := encodedPacket{
			Kind: fr.K, Codec: fr.C, Timestamp: fr.TS, Key: fr.Key,
			SSRC: fr.S, Width: fr.W, Height: fr.H, Channels: fr.CH,
			ArrivalMs: fr.TM, Data: raw,
		}
		return handleEncPkt(pkt, audioOnly)
	}

	// drainEncoded 从页面取编码帧并喂给封装器，返回本轮取到的批次数。
	drainEncoded := func(max int) int {
		took := 0
		for i := 0; i < max; i++ {
			var batch encBatchJSON
			if err := cd.Eval(encTakeExpr, &batch); err != nil {
				break
			}
			if batch.Err != "" {
				decodeErrs++
				if decodeErrs <= 3 {
					logf("[warn] 页面取编码帧失败: %s", truncate(batch.Err, 160))
				}
				continue
			}
			if len(batch.Frames) == 0 {
				break
			}
			took++
			if batch.AudioOnly {
				encAudioOnlyFlag = true
			}
			for _, fr := range batch.Frames {
				if err := handleEncFrame(fr, batch.AudioOnly || encAudioOnlyFlag && mux == nil); err != nil {
					writeErr = err
					logf("[warn] 编码直通写入失败: %v", err)
					return took
				}
			}
		}
		return took
	}

	finish := func() (*Result, error) {
		var st pageState
		_ = cd.Eval(stateExpr, &st)
		if st.Mode == "encoded" {
			mode = "encoded"
		}
		if mode == "encoded" {
			// 通知 Worker 立即 flush，等待剩余帧到主线程并把页面队列取空。
			_ = cd.Eval(encFlushExpr, nil)
			time.Sleep(250 * time.Millisecond)
			deadline := time.Now().Add(6 * time.Second)
			idle := 0
			for time.Now().Before(deadline) {
				before := encFramesSeen
				drainEncoded(16)
				if encFramesSeen != before {
					idle = 0
				} else {
					idle++
					if idle >= 4 {
						break
					}
				}
				time.Sleep(80 * time.Millisecond)
			}
			audioPkts, videoPkts := 0, 0
			if mux != nil {
				if cerr := mux.Close(); cerr != nil && writeErr == nil {
					writeErr = cerr
				}
				audioPkts, videoPkts = mux.Stats()
			}
			_ = f.Sync()
			if fi, serr := f.Stat(); serr == nil {
				written = fi.Size()
			}
			_ = cd.Eval(stateExpr, &st)

			pageErrsMu.Lock()
			if len(pageErrs) > 0 {
				total := 0
				for _, n := range pageErrs {
					total += n
				}
				logf("页面自身报错 %d 次（%d 类），与录制文件无关", total, len(pageErrs))
			}
			pageErrsMu.Unlock()
			if decodeErrs > 0 {
				logf("录制数据自检：编码帧解码失败 %d 次", decodeErrs)
			}
			logf("编码直通录制统计：接收编码帧 %d（关键帧 %d）/ 封装音频 %d 帧、视频 %d 帧 / 丢弃 %d",
				encFramesSeen, encKeysSeen, audioPkts, videoPkts, st.EncDropped)

			res := &Result{
				Path:     opts.OutPath,
				Bytes:    written,
				Duration: time.Since(start),
				Browser:  browserName,
				Mime:     "video/webm",
			}
			if codecV == "h264" {
				res.Mime = "video/matroska"
			}
			if writeErr != nil {
				return res, fmt.Errorf("写入录制文件失败: %v", writeErr)
			}
			if written == 0 || mux == nil {
				return res, fmt.Errorf("没有录到任何音视频数据")
			}
			_ = f.Close()
			if codecV == "h264" {
				newPath := strings.TrimSuffix(res.Path, filepath.Ext(res.Path)) + ".mkv"
				if newPath != res.Path {
					if rerr := os.Rename(res.Path, newPath); rerr == nil {
						res.Path = newPath
					} else {
						logf("[warn] 重命名录制文件为 .mkv 失败: %v", rerr)
					}
				}
			}
			ext := strings.ToLower(filepath.Ext(res.Path))
			if ext == ".webm" || ext == ".mkv" {
				if n := finalizeWebM(res.Path, logf); n > 0 {
					res.Bytes = n
				}
			}
			return res, nil
		}

		// 旧 MediaRecorder 路径：页面停止录制，最后一段会在 ondataavailable 里落到队列。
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
		_ = cd.Eval(stateExpr, &st)
		res.Mime = st.Mime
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
			if mode == "encoded" {
				drainEncoded(pullPerPass)
			} else {
				drain(pullPerPass)
			}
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
		if st.Mode == "encoded" && mode != "encoded" {
			mode = "encoded"
			codecV, codecA = st.EncCodecV, st.EncCodecA
			encAudioOnlyFlag = st.EncAudioOnly
			started = true
			logf("已开始录制（编码直通 RTCRtpScriptTransform，视频 %s / 音频 %s，纯音频=%v，%s）",
				dashIfEmpty(codecV), dashIfEmpty(codecA), encAudioOnlyFlag, browserName)
		}
		if st.Mode == "media" && mode == "" {
			mode = "media"
			if st.EncStatus == "fallback" || st.EncReason != "" {
				reason := st.EncReason
				if reason == "" {
					reason = "编码直通不可用"
				}
				if !fallbackLogged {
					fallbackLogged = true
					logf("[note] 编码直通未启用，已 fallback 到 MediaRecorder：%s", reason)
				}
			}
		}
		if st.EncWorkerErr != "" && !workerWarned && mode != "encoded" {
			workerWarned = true
			logf("[warn] 编码直通 Worker 异常: %s", truncate(st.EncWorkerErr, 160))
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
		if mode == "encoded" {
			if fi, serr := f.Stat(); serr == nil {
				cur = fi.Size()
			}
		}
		if cur > 0 && opts.OnProgress != nil && cur != lastBytes {
			opts.OnProgress(cur, time.Since(start))
		}
		if time.Since(lastReport) >= 30*time.Second || (started && lastBytes == 0 && cur > 0) {
			if mode == "encoded" {
				logf("录制中（编码直通）· 已录 %s · 轨道 %d · 编码帧 %d · 待取 %d · 浏览器 %s",
					humanBytes(cur), st.Tracks, st.EncFrames, st.EncQueued, browserName)
			} else {
				logf("录制中 · 已录 %s · 轨道 %d · 分段 %d · 待取 %d · 浏览器 %s",
					humanBytes(cur), st.Tracks, st.Chunks, st.SegTotal-st.SegHead, browserName)
			}
			lastReport = time.Now()
		}
		// 页面在出分片、本地却一直是 0 字节：说明数据没送到 Go 侧。
		if mode != "encoded" && cur == 0 && st.Chunks > 0 && !chunkWarned {
			chunkWarned = true
			logf("[warn] 页面已产出 %d 个分段（页面累计 %s），本地仍无数据；待取 %d 段 / %s，页面日志: %s",
				st.Chunks, humanBytes(st.Bytes), st.SegTotal-st.SegHead, humanBytes(st.QueuedBytes), strings.Join(st.Log, " | "))
		}
		if st.Dropped > 0 && !dropWarned && mode != "encoded" {
			dropWarned = true
			logf("[warn] 页面待取队列溢出，已丢弃 %d 个分段（取数跟不上产出，文件会缺数据）", st.Dropped)
		}
		if mode == "encoded" && st.EncDropped > 0 && !dropWarned {
			dropWarned = true
			logf("[warn] 页面编码帧队列溢出，已丢弃 %d 帧（取数跟不上产出，画面可能缺帧）", st.EncDropped)
		}
		// 录制状态还是 recording，但页面不再产出新分段：说明采集侧卡住了。
		// 真实直播里这通常意味着播放器被静音/切后台，越早看到越好。
		if mode != "encoded" && st.RecState == "recording" {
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
	tmp := path + ".fix" + filepath.Ext(path)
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

func dashIfEmpty(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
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
  // 编码直通（RTCRtpScriptTransform）状态
  window.__bfMode = '';         // '' / 'encoded' / 'media'
  window.__bfEncStatus = '';    // '' / 'trying' / 'active' / 'fallback'
  window.__bfEncReason = '';
  window.__bfEncCodecV = '';
  window.__bfEncCodecA = '';
  window.__bfEncQ = [];
  window.__bfEncQueuedBytes = 0;
  window.__bfEncFrames = 0;
  window.__bfEncDropped = 0;
  window.__bfEncAudioOnly = false;
  window.__bfEncWorkerErr = '';
  window.__bfEncFirstAudioAt = 0;
  window.__bfEncVideoReady = false;
  window.__bfEncDisabled = false;
  window.__bfEncFlush = () => {};
  const PIECE = 196608;         // 192 KiB，4 的倍数，每块可独立 base64 解码
  const MAX_QUEUE = 64 * 1024 * 1024;
  const ENC_MAX_QUEUE = 256 * 1024 * 1024;
  const ENC_MAX_RAW = 192 * 1024;
  const wantVideo = !!window.__bfWantVideo;
  const log = (m) => {
    try {
      window.__bfLog.push(new Date().toISOString().slice(11, 19) + ' ' + m);
      if (window.__bfLog.length > 40) window.__bfLog.shift();
    } catch (e) {}
  };

  // ---------------- 编码直通：Encoded Transform ----------------
  const encCapable = wantVideo && !!(window.RTCRtpScriptTransform && window.RTCRtpReceiver && ('transform' in RTCRtpReceiver.prototype));
  const ENC_VIDEO = {vp8: 1, vp9: 1, av1: 1, h264: 1};
  const ENC_AUDIO = {opus: 1};
  const encRecv = new Map();    // id -> {id, kind, track, pc, codecs}
  const encAttached = new WeakMap(); // receiver -> id（Agora 会对同一 receiver 重复派发 track 事件）
  const encSel = {audio: 0, video: 0};
  let encNextId = 0;
  let encWorker = null;
  let encUnsupported = false;

  function b64(u8) {
    let s = '';
    const CH = 0x8000;
    for (let i = 0; i < u8.length; i += CH) {
      s += String.fromCharCode.apply(null, u8.subarray(i, i + CH));
    }
    return btoa(s);
  }

  function parseSDPCodecs(sdp, kind) {
    const out = {};
    if (!sdp) return out;
    const start = sdp.indexOf('m=' + kind + ' ');
    if (start < 0) return out;
    let rest = sdp.slice(start);
    const next = rest.indexOf('\nm=', 1);
    if (next >= 0) rest = rest.slice(0, next);
    const lines = rest.split('\n');
    for (let i = 0; i < lines.length; i++) {
      const m = lines[i].match(/^a=rtpmap:(\d+)\s+([^\/\s]+)\/(\d+)(?:\/(\d+))?/);
      if (m) out[m[1]] = {name: m[2].toLowerCase(), rate: parseInt(m[3], 10) || 0, channels: parseInt(m[4] || '0', 10) || 0};
    }
    return out;
  }

  function encWorkerMain() {
    let queue = [];
    let bytes = 0;
    function flush() {
      if (!queue.length) return;
      const batch = queue;
      queue = [];
      bytes = 0;
      postMessage({t: 'f', f: batch});
    }
    setInterval(flush, 100);
    self.onmessage = (ev) => {
      if (ev.data === 'flush') flush();
    };
    self.onrtctransform = (ev) => {
      const t = ev.transformer;
      const opt = t.options || {};
      const id = opt.id, kind = opt.kind;
      t.readable.pipeThrough(new TransformStream({
        transform(frame, controller) {
          try {
            const m = frame.getMetadata ? frame.getMetadata() : {};
            const copy = new Uint8Array(frame.data).slice();
            queue.push({
              i: id, k: kind === 'video' ? 1 : 0, c: '',
              ts: Number(frame.timestamp) || 0,
              key: frame.type === 'key',
              pt: m.payloadType || 0,
              s: m.synchronizationSource || 0,
              w: m.width || 0, h: m.height || 0,
              tm: Date.now(), d: copy
            });
            bytes += copy.length;
            if (queue.length >= 300 || bytes >= 2 * 1024 * 1024) flush();
          } catch (e) {}
          controller.enqueue(frame);
        }
      })).pipeTo(t.writable).catch((e) => {
        try { postMessage({t: 'e', e: String(e && (e.message || e))}); } catch (x) {}
      });
    };
  }

  function encFallback(reason) {
    if (window.__bfMode === 'encoded') return; // 已经跑起来就不再中途切换
    if (window.__bfEncStatus === 'fallback') return;
    window.__bfEncStatus = 'fallback';
    window.__bfEncDisabled = true;
    window.__bfEncReason = String(reason || '编码直通不可用');
    window.__bfEncQ = [];
    window.__bfEncQueuedBytes = 0;
    log('encoded fallback: ' + window.__bfEncReason);
    tryStart(true);
  }

  function onWorkerError(msg) {
    window.__bfEncWorkerErr = String(msg || 'worker error');
    encUnsupported = true;
    window.__bfEncDisabled = true;
    if (!window.__bfMode) encFallback('Worker 异常: ' + window.__bfEncWorkerErr);
  }

  if (encCapable) {
    try {
      const url = URL.createObjectURL(new Blob(['(' + encWorkerMain.toString() + ')()'], {type: 'text/javascript'}));
      encWorker = new Worker(url);
      URL.revokeObjectURL(url);
      encWorker.onmessage = (ev) => {
        const msg = ev.data || {};
        if (msg.t === 'e') { onWorkerError(msg.e || 'worker error'); return; }
        if (msg.t !== 'f' || !msg.f) return;
        if (window.__bfEncStatus === 'fallback' || window.__bfEncDisabled) return;
        for (let i = 0; i < msg.f.length; i++) handleEncFrame(msg.f[i]);
      };
      encWorker.onerror = (ev) => {
        onWorkerError('Worker 运行错误: ' + (ev && ev.message ? ev.message : 'unknown'));
      };
    } catch (e) {
      encUnsupported = true;
      window.__bfEncReason = '创建 Worker 失败: ' + e;
      log(window.__bfEncReason);
      encWorker = null;
    }
  }

  function encReceiverSetup(receiver, track, pc) {
    const attached = encAttached.get(receiver);
    if (attached) {
      // 同一个 receiver 再次派发 track（Agora 会重复触发）：transform 已经挂好，直接沿用。
      const ri = encRecv.get(attached);
      if (ri) {
        ri.track = track;
        if (pc && !ri.pc) ri.pc = pc;
      }
      return true;
    }
    if (!encWorker) {
      encFallback('编码直通 Worker 不可用' + (window.__bfEncReason ? '（' + window.__bfEncReason + '）' : ''));
      return false;
    }
    if (receiver.transform) {
      encFallback('receiver.transform 已被占用');
      return false;
    }
    const id = ++encNextId;
    let codecs = {};
    try {
      const sdp = pc && pc.remoteDescription ? pc.remoteDescription.sdp : '';
      codecs = parseSDPCodecs(sdp, track.kind);
    } catch (e) {}
    encRecv.set(id, {id: id, kind: track.kind, track: track, pc: pc, codecs: codecs});
    const cur = encSel[track.kind];
    if (!cur) {
      encSel[track.kind] = id;
    } else {
      const old = encRecv.get(cur);
      if (window.__bfMode !== 'encoded' && old && old.track && old.track.muted && !track.muted) {
        encSel[track.kind] = id;
      }
    }
    try {
      receiver.transform = new RTCRtpScriptTransform(encWorker, {id: id, kind: track.kind});
      encAttached.set(receiver, id);
    } catch (e) {
      encRecv.delete(id);
      encFallback('设置 RTCRtpScriptTransform 失败: ' + e);
      return false;
    }
    if (window.__bfEncStatus !== 'trying') window.__bfEncStatus = 'trying';
    if (!window.__bfFallbackTimer) {
      window.__bfFallbackTimer = setTimeout(() => {
        if (window.__bfMode !== 'encoded' && !window.__bfRecorder) {
          encFallback('18 秒内没有收到可用的编码帧');
        }
      }, 18000);
    }
    return true;
  }

  function resolveCodec(ri, pt) {
    let c = ri.codecs ? ri.codecs[String(pt)] : null;
    if (!c && ri.pc && ri.pc.remoteDescription) {
      try {
        ri.codecs = parseSDPCodecs(ri.pc.remoteDescription.sdp, ri.track.kind);
        c = ri.codecs[String(pt)];
      } catch (e) {}
    }
    return c || null;
  }

  function handleEncFrame(fr) {
    if (window.__bfEncStatus === 'fallback' || window.__bfEncDisabled) return;
    if (window.__bfMode === 'encoded' && window.__bfEncAudioOnly && fr.k === 1) return;
    const ri = encRecv.get(fr.i);
    if (!ri) return;
    if (fr.k === 1 && !wantVideo) return;
    if (!encSel[ri.kind]) encSel[ri.kind] = fr.i;
    if (encSel[ri.kind] !== fr.i) return;
    const ci = resolveCodec(ri, fr.pt);
    const name = ci ? ci.name : '';
    if (fr.k === 1) {
      if (!name || !ENC_VIDEO[name]) {
        encFallback('视频编码 ' + (name || ('pt ' + fr.pt)) + ' 暂不支持编码直通');
        return;
      }
      if (window.__bfEncCodecV && window.__bfEncCodecV !== name) {
        encFallback('视频编码从 ' + window.__bfEncCodecV + ' 切换为 ' + name + '，改用 MediaRecorder');
        return;
      }
      window.__bfEncCodecV = name;
    } else {
      if (!name || !ENC_AUDIO[name]) {
        encFallback('音频编码 ' + (name || ('pt ' + fr.pt)) + ' 暂不支持编码直通');
        return;
      }
      window.__bfEncCodecA = name;
    }
    fr.c = name;
    fr.ch = ci && ci.channels ? ci.channels : 2;
    if (fr.k === 1) {
      if (!window.__bfEncVideoReady) {
        if (!fr.key) return; // 等第一个关键帧，之前的 delta 帧丢弃
        window.__bfEncVideoReady = true;
      }
    }
    if (window.__bfEncQueuedBytes + fr.d.length > ENC_MAX_QUEUE) {
      window.__bfEncDropped++;
      if (window.__bfEncDropped <= 3) log('encoded queue full, drop ' + (fr.k === 1 ? 'video' : 'audio'));
      return;
    }
    window.__bfEncQ.push(fr);
    window.__bfEncQueuedBytes += fr.d.length;
    window.__bfEncFrames++;
    if (fr.k === 0 && !window.__bfEncFirstAudioAt) window.__bfEncFirstAudioAt = Date.now();
    maybeEncodedStart();
  }

  function maybeEncodedStart() {
    if (window.__bfMode === 'encoded' || window.__bfEncStatus === 'fallback' || window.__bfEncDisabled) return;
    if (!window.__bfEncFirstAudioAt) return;
    if (!window.__bfEncVideoReady) {
      if (Date.now() - window.__bfEncFirstAudioAt < 15000) return;
      window.__bfEncAudioOnly = true;
      window.__bfEncReason = '15 秒内没有收到视频关键帧，按纯音频编码直通录制';
    }
    window.__bfMode = 'encoded';
    window.__bfEncStatus = 'active';
    log('encoded mode active video=' + (window.__bfEncCodecV || '-') + ' audio=' + (window.__bfEncCodecA || '-') + ' audioOnly=' + window.__bfEncAudioOnly);
  }

  window.__bfTakeEnc = () => {
    if (!window.__bfEncQ || window.__bfEncQ.length === 0) return null;
    const frames = [];
    let rawBudget = ENC_MAX_RAW;
    let n = 0;
    while (window.__bfEncQ.length > 0 && n < 240) {
      const fr = window.__bfEncQ[0];
      if (frames.length > 0 && fr.d.length > rawBudget) break;
      window.__bfEncQ.shift();
      window.__bfEncQueuedBytes -= fr.d.length;
      frames.push({i: fr.i, k: fr.k, c: fr.c, ts: fr.ts, tm: fr.tm, key: fr.key, w: fr.w, h: fr.h, s: fr.s, ch: fr.ch, d: b64(fr.d)});
      rawBudget -= fr.d.length;
      n++;
      if (rawBudget <= 0) break;
    }
    return {ao: !!window.__bfEncAudioOnly, f: frames};
  };
  window.__bfEncFlush = () => {
    if (encWorker) { try { encWorker.postMessage('flush'); } catch (e) {} }
    return true;
  };

  // ---------------- MediaRecorder（旧通道 / 编码直通 fallback） ----------------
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
      ? ['video/webm;codecs=vp8,opus', 'video/webm;codecs=vp9,opus', 'video/webm',
         'video/mp4;codecs=avc1.42E01E,mp4a.40.2', 'video/mp4']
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
        const seq = window.__bfSegAlloc++;
        window.__bfSegAt[seq] = Date.now();
        const fr = new FileReader();
        fr.onload = () => {
          delete window.__bfSegAt[seq];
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
      rec.start(2000);  // 2 秒一段
      window.__bfRecorder = rec;
      window.__bfMode = 'media';
      window.__bfMime = rec.mimeType || mime;
      log('recorder started mime=' + window.__bfMime + ' tracks=' + tracks.length + ' ' + why);
    } catch (e) {
      log('startRecorder err ' + e);
    }
  }

  let ticks = 0;
  function tryStart(force) {
    if (window.__bfRecorder) return;
    if (window.__bfMode === 'encoded') return;
    if (window.__bfEncStatus === 'trying' && !force) return;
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
      if (ticks >= 30) startWith([a], 'no-video-fallback');
      return;
    }
    if (!v.muted || ticks >= 12) startWith([a, v], v.muted ? 'video-not-ready' : 'ready');
  }

  function tick() {
    if (window.__bfRecorder || window.__bfMode === 'encoded') return;
    ticks++;
    if (window.__bfEncStatus === 'trying') {
      if (ticks < 120) setTimeout(tick, 500);
      return;
    }
    tryStart();
    if (window.__bfRecorder || window.__bfMode === 'encoded') return;
    if (ticks < 120) setTimeout(tick, 500);
  }

  function onTrack(ev, pc) {
    try {
      const t = ev.track;
      if (!t) return;
      log('track kind=' + t.kind + ' readyState=' + t.readyState + ' muted=' + t.muted);
      window.__bfTracks.push(t);
      try { t.addEventListener('unmute', () => { log(t.kind + ' unmuted'); tryStart(); }); } catch (e) {}
      if (wantVideo && encCapable && !encUnsupported && ev.receiver && !window.__bfEncDisabled && window.__bfMode !== 'encoded') {
        if (encReceiverSetup(ev.receiver, t, pc)) return;
        return;
      }
      tryStart();
    } catch (e) {
      log('onTrack err ' + e);
    }
  }

  const Wrapped = function (...args) {
    const pc = new OrigPC(...args);
    try { pc.addEventListener('track', (ev) => onTrack(ev, pc)); } catch (e) { log('addEventListener err ' + e); }
    log('RTCPeerConnection created');
    return pc;
  };
  Wrapped.prototype = OrigPC.prototype;
  for (const k of Object.getOwnPropertyNames(OrigPC)) {
    if (k === 'prototype' || k === 'length' || k === 'name') continue;
    try { Wrapped[k] = OrigPC[k]; } catch (e) {}
  }
  window.RTCPeerConnection = Wrapped;
  log('hook installed wantVideo=' + wantVideo + ' encCapable=' + encCapable);
  setTimeout(tick, 300);
})();
`
