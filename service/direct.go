package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/utils"
)

// RecordFileName 生成录制文件名：yyyyMMdd_HHmmss_<原始标题>.<ext>。
// 时间优先取直播实际开播时间，取不到就用当前时间。
func RecordFileName(b *bitfan.Broadcasting, ext string) string {
	t := time.Now()
	if b != nil {
		for _, raw := range []string{b.ActualStartDatetime, b.ScheduledStartDatetime} {
			if raw == "" {
				continue
			}
			if pt, err := utils.ParseTime(raw); err == nil {
				t = pt
				break
			}
		}
	}
	title := ""
	if b != nil {
		title = b.Title
	}
	return utils.TimePrefix(t) + utils.SanitizeName(title) + ext
}

// DirectResult 是不依赖浏览器的下载 / 录制结果。
type DirectResult struct {
	Path   string
	Bytes  int64
	Method string
}

// directHTTP 构造直连 / 走代理的下载客户端。
func directHTTP() *http.Client {
	tr := &http.Transport{
		MaxIdleConns:        32,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 25 * time.Second,
	}
	if p := config.ProxyURL(); p != nil {
		tr.Proxy = http.ProxyURL(p)
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return &http.Client{Transport: tr, Timeout: 0}
}

func httpGet(ctx context.Context, cli *http.Client, rawURL string, headers map[string]string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", config.WebUserAgent)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return cli.Do(req)
}

// ---------------------------------------------------------------------------
// 直链下载（回放音频 / 视频文件）
// ---------------------------------------------------------------------------

func downloadFile(ctx context.Context, cli *http.Client, rawURL, dst string, headers map[string]string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	resp, err := httpGet(ctx, cli, rawURL, headers)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return 0, fmt.Errorf("下载返回 %s：%s", resp.Status, strings.TrimSpace(string(body)))
	}
	f, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	n, err := io.Copy(f, resp.Body)
	if err != nil {
		return n, err
	}
	return n, f.Sync()
}

// ---------------------------------------------------------------------------
// Vimeo 播放器解析
// ---------------------------------------------------------------------------

var (
	reDataVideoID = regexp.MustCompile(`data-video-id=["']([^"']+)["']`)
	reDataEventID = regexp.MustCompile(`data-event-id=["']([^"']+)["']`)
	reDataHash    = regexp.MustCompile(`data-privacy-hash=["']([^"']+)["']`)
)

// PlayerIDs 是从直播页 HTML 里解析出来的播放器标识。
type PlayerIDs struct {
	VideoID string
	EventID string
	Hash    string
}

// ExtractPlayerIDs 从直播页 HTML 里取出播放器标识（Vimeo 直播 / 回放用）。
func ExtractPlayerIDs(html string) PlayerIDs {
	var out PlayerIDs
	if m := reDataVideoID.FindStringSubmatch(html); m != nil {
		out.VideoID = m[1]
	}
	if m := reDataEventID.FindStringSubmatch(html); m != nil {
		out.EventID = m[1]
	}
	if m := reDataHash.FindStringSubmatch(html); m != nil {
		out.Hash = m[1]
	}
	return out
}

// vimeoHLS 解析 Vimeo 播放器配置，取出 HLS 播放列表地址。
func vimeoHLS(ctx context.Context, cli *http.Client, id PlayerIDs) (string, error) {
	candidates := []string{}
	if id.VideoID != "" {
		u := "https://player.vimeo.com/video/" + id.VideoID + "/config"
		if id.Hash != "" {
			u += "?h=" + url.QueryEscape(id.Hash)
		}
		candidates = append(candidates, u)
	}
	if id.EventID != "" {
		candidates = append(candidates,
			"https://player.vimeo.com/event/"+id.EventID+"/config",
			"https://vimeo.com/event/"+id.EventID+"/config",
		)
	}
	var lastErr error
	for _, raw := range candidates {
		resp, err := httpGet(ctx, cli, raw, map[string]string{
			"Referer": "https://vimeo.com/",
			"Accept":  "application/json,text/plain,*/*",
		})
		if err != nil {
			lastErr = err
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("%s 返回 %s", raw, resp.Status)
			continue
		}
		if hls := pickHLSFromConfig(body); hls != "" {
			return hls, nil
		}
		lastErr = fmt.Errorf("%s 里没有 HLS 地址", raw)
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("没有可用的 Vimeo 播放器标识")
	}
	return "", lastErr
}

var reHLSURL = regexp.MustCompile(`"hls"\s*:\s*\{[^\}]*?"url"\s*:\s*"([^"]+\.m3u8[^"]*)"`)

// pickHLSFromConfig 从 Vimeo player config JSON 里取出 HLS 地址。
// 优先走结构化解析，失败时退化为正则（字段顺序不保证）。
func pickHLSFromConfig(body []byte) string {
	s := string(body)
	// 结构化：request.files.hls.cdns.{name}.url
	var cfg struct {
		Request struct {
			Files struct {
				HLS struct {
					CDNs map[string]struct {
						URL string `json:"url"`
					} `json:"cdns"`
					URL string `json:"url"`
				} `json:"hls"`
			} `json:"files"`
		} `json:"request"`
	}
	if err := json.Unmarshal(body, &cfg); err == nil {
		if cfg.Request.Files.HLS.URL != "" {
			return unescapeJSONString(cfg.Request.Files.HLS.URL)
		}
		for _, c := range cfg.Request.Files.HLS.CDNs {
			if c.URL != "" {
				return unescapeJSONString(c.URL)
			}
		}
	}
	if m := reHLSURL.FindStringSubmatch(s); m != nil {
		return unescapeJSONString(m[1])
	}
	// 兜底：直接找任意 m3u8
	if m := regexp.MustCompile(`https?:\\?/\\?/[^"'\s]+\.m3u8[^"'\s]*`).FindString(s); m != "" {
		return unescapeJSONString(m)
	}
	return ""
}

func unescapeJSONString(s string) string {
	s = strings.ReplaceAll(s, `\/`, "/")
	s = strings.ReplaceAll(s, `\u0026`, "&")
	s = strings.ReplaceAll(s, `&amp;`, "&")
	return s
}

// ---------------------------------------------------------------------------
// HLS 下载
// ---------------------------------------------------------------------------

// downloadHLS 把 HLS 播放列表的分片顺序落盘。
// live 为 true 时持续跟随直播（直到 ctx 取消或出现 ENDLIST）。
func downloadHLS(ctx context.Context, cli *http.Client, playlistURL, dst string, live bool, logf func(string, ...any)) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	f, err := os.Create(dst)
	if err != nil {
		return 0, err
	}
	defer f.Close()

	var written int64
	seen := map[string]bool{}
	target := 4 * time.Second
	started := time.Now()
	lastLog := time.Now()

	for {
		if err := ctx.Err(); err != nil {
			return written, nil
		}
		_, segments, ended, dur, err := resolvePlaylist(ctx, cli, playlistURL)
		if err != nil {
			return written, err
		}
		if dur > 0 {
			target = dur
		}
		newCount := 0
		for _, seg := range segments {
			if seen[seg] {
				continue
			}
			seen[seg] = true
			resp, err := httpGet(ctx, cli, seg, nil)
			if err != nil {
				return written, err
			}
			if resp.StatusCode != http.StatusOK {
				resp.Body.Close()
				return written, fmt.Errorf("分片 %s 返回 %s", path.Base(seg), resp.Status)
			}
			n, copyErr := io.Copy(f, resp.Body)
			resp.Body.Close()
			if copyErr != nil {
				return written, copyErr
			}
			written += n
			newCount++
		}
		if newCount > 0 {
			_ = f.Sync()
			if logf != nil && time.Since(lastLog) >= 30*time.Second {
				logf("直录中 · 已下载 %s · 分片 %d", humanSize(written), len(seen))
				lastLog = time.Now()
			}
		}
		if ended || !live {
			break
		}
		wait := target / 2
		if wait < time.Second {
			wait = time.Second
		}
		select {
		case <-ctx.Done():
			return written, nil
		case <-time.After(wait):
		}
	}
	_ = f.Sync()
	_ = started
	return written, nil
}

// resolvePlaylist 解析播放列表：如果是 master playlist 就选第一个变体。
func resolvePlaylist(ctx context.Context, cli *http.Client, rawURL string) (mediaURL string, segments []string, ended bool, target time.Duration, err error) {
	body, err := fetchText(ctx, cli, rawURL)
	if err != nil {
		return "", nil, false, 0, err
	}
	if !strings.Contains(body, "#EXTM3U") {
		return "", nil, false, 0, fmt.Errorf("不是有效的 m3u8 播放列表")
	}
	base, err := url.Parse(rawURL)
	if err != nil {
		return "", nil, false, 0, err
	}
	if strings.Contains(body, "#EXT-X-STREAM-INF") {
		// master playlist：取第一个变体
		lines := strings.Split(body, "\n")
		for i, line := range lines {
			if !strings.HasPrefix(strings.TrimSpace(line), "#EXT-X-STREAM-INF") {
				continue
			}
			for j := i + 1; j < len(lines); j++ {
				cand := strings.TrimSpace(lines[j])
				if cand == "" || strings.HasPrefix(cand, "#") {
					continue
				}
				u, err := base.Parse(cand)
				if err != nil {
					return "", nil, false, 0, err
				}
				return resolvePlaylist(ctx, cli, u.String())
			}
		}
		return "", nil, false, 0, fmt.Errorf("master 播放列表里没有可用变体")
	}

	lines := strings.Split(body, "\n")
	ended = false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "#") {
			if strings.HasPrefix(line, "#EXT-X-ENDLIST") {
				ended = true
			}
			if strings.HasPrefix(line, "#EXT-X-TARGETDURATION:") {
				var sec int
				if _, e := fmt.Sscanf(strings.TrimPrefix(line, "#EXT-X-TARGETDURATION:"), "%d", &sec); e == nil && sec > 0 {
					target = time.Duration(sec) * time.Second
				}
			}
			continue
		}
		u, err := base.Parse(line)
		if err != nil {
			continue
		}
		segments = append(segments, u.String())
	}
	return rawURL, segments, ended, target, nil
}

func fetchText(ctx context.Context, cli *http.Client, rawURL string) (string, error) {
	resp, err := httpGet(ctx, cli, rawURL, nil)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s 返回 %s", rawURL, resp.Status)
	}
	return string(body), nil
}

// ---------------------------------------------------------------------------
// 对外入口
// ---------------------------------------------------------------------------

// TryDirect 尝试不依赖浏览器直接下载 / 录制这场直播。
//
// 能走通的情况：
//   - 直播已结束且回放可用（audioUrl / src_url / url 直链，或 Vimeo 回放）；
//   - 直播进行中且是 Vimeo 型（页面里能拿到 event/video id，HLS 可直接拉）。
//
// Agora WebRTC 型直播（电台 RadioBroadcasting 等）进行中时没有可直连的
// 媒体地址，会返回错误，由调用方回退到浏览器录制。
func TryDirect(ctx context.Context, client *bitfan.Client, b *bitfan.Broadcasting, outDir string, logf func(string, ...any)) (*DirectResult, error) {
	if b == nil {
		return nil, fmt.Errorf("没有直播信息")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cli := directHTTP()

	// 1) 回放直链
	if b.Archive != nil {
		for _, cand := range []string{b.Archive.AudioURL, b.Archive.SrcURL, derefStr(b.Archive.URL)} {
			if cand == "" {
				continue
			}
			dst := filepath.Join(outDir, RecordFileName(b, archiveExt(cand)))
			logf("发现回放直链，直接下载: %s", cand)
			n, err := downloadFile(ctx, cli, cand, dst, nil)
			if err != nil {
				return nil, fmt.Errorf("下载回放失败: %v", err)
			}
			return &DirectResult{Path: dst, Bytes: n, Method: "回放直链"}, nil
		}
	}

	// 2) Vimeo（回放 videoId，或直播中页面里的 event/video id）
	ids := PlayerIDs{}
	if b.Archive != nil && b.Archive.VideoID != "" {
		ids.VideoID = b.Archive.VideoID
		ids.Hash = b.Archive.PrivacyHash
	}
	if ids.VideoID == "" || b.OnAir() {
		if html, err := fetchLivePage(client, b); err == nil {
			page := ExtractPlayerIDs(html)
			if page.VideoID != "" {
				ids.VideoID = page.VideoID
			}
			if page.EventID != "" {
				ids.EventID = page.EventID
			}
			if page.Hash != "" {
				ids.Hash = page.Hash
			}
		}
	}
	if ids.VideoID != "" || ids.EventID != "" {
		// 已下播的回放：优先交给 yt-dlp（自带 Vimeo 解析、能选最佳清晰度、可断点续传）。
		if !b.OnAir() && ytdlpBin() != "" && ids.VideoID != "" {
			videoURL := "https://vimeo.com/" + ids.VideoID
			if ids.Hash != "" {
				videoURL += "/" + ids.Hash
			}
			logf("回放可用，用 yt-dlp 下载（无需浏览器）: %s", videoURL)
			base := strings.TrimSuffix(RecordFileName(b, ""), "")
			path, n, err := downloadWithYTDLP(ctx, videoURL, b.URL, outDir, base, logf)
			if err == nil {
				return &DirectResult{Path: path, Bytes: n, Method: "回放下载（yt-dlp）"}, nil
			}
			logf("[warn] yt-dlp 下载失败，改用 HLS 直连: %v", err)
		}

		hls, err := vimeoHLS(ctx, cli, ids)
		if err != nil {
			return nil, fmt.Errorf("解析 Vimeo 播放地址失败: %v", err)
		}
		// 有 ffmpeg 时优先用它拉流（更稳、支持重连）；否则用纯 Go 分片下载。
		if ffmpegBin() != "" {
			logf("已解析到 HLS 播放地址，用 ffmpeg 直接录制（无需浏览器）")
			ext := ".mp4"
			if b.OnAir() {
				ext = ".ts"
			}
			dst := filepath.Join(outDir, RecordFileName(b, ext))
			n, err := recordHLSWithFFmpeg(ctx, hls, dst, b.OnAir(), logf)
			if err != nil {
				return nil, fmt.Errorf("ffmpeg 录制失败: %v", err)
			}
			if n == 0 {
				return nil, fmt.Errorf("没有录到任何内容")
			}
			final := maybeRemux(dst, logf)
			if final != dst {
				if fi, err := os.Stat(final); err == nil {
					n = fi.Size()
				}
			}
			return &DirectResult{Path: final, Bytes: n, Method: "Vimeo HLS 直录（ffmpeg）"}, nil
		}

		logf("已解析到 HLS 播放地址，开始直接录制（无需浏览器；未安装 ffmpeg，用内置分片下载）")
		dst := filepath.Join(outDir, RecordFileName(b, ".ts"))
		n, err := downloadHLS(ctx, cli, hls, dst, b.OnAir(), logf)
		if err != nil {
			return nil, fmt.Errorf("下载 HLS 失败: %v", err)
		}
		if n == 0 {
			return nil, fmt.Errorf("没有下载到任何分片")
		}
		return &DirectResult{Path: dst, Bytes: n, Method: "Vimeo HLS 直录"}, nil
	}

	if b.OnAir() {
		return nil, fmt.Errorf("这场直播（%s）走 Agora WebRTC 实时流，直播进行中没有可直连的媒体地址", b.Type)
	}
	return nil, fmt.Errorf("这场直播没有可用的回放地址")
}

func fetchLivePage(client *bitfan.Client, b *bitfan.Broadcasting) (string, error) {
	if b.URL == "" {
		return "", fmt.Errorf("没有直播页地址")
	}
	_, body, err := client.WebRequest("GET", b.URL, nil, nil)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func archiveExt(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ".bin"
	}
	ext := strings.ToLower(path.Ext(u.Path))
	switch ext {
	case ".mp3", ".m4a", ".aac", ".wav", ".mp4", ".mov", ".webm", ".ogg":
		return ext
	}
	return ".bin"
}

var ytdlpOnce sync.Once
var ytdlpPath string

// ytdlpBin 返回本机 yt-dlp 路径（没有时为空）。
func ytdlpBin() string {
	ytdlpOnce.Do(func() {
		if p, err := exec.LookPath("yt-dlp"); err == nil {
			ytdlpPath = p
		}
	})
	return ytdlpPath
}

// writeCookiesFile 把当前登录态写成 Netscape 格式的 cookies.txt（给 yt-dlp 用）。
func writeCookiesFile() (string, func(), error) {
	var b strings.Builder
	b.WriteString("# Netscape HTTP Cookie File\n")
	for name, val := range config.Sess.Cookies {
		if val == "" {
			continue
		}
		b.WriteString(".bitfan.id\tTRUE\t/\tTRUE\t0\t" + name + "\t" + val + "\n")
	}
	f, err := os.CreateTemp("", "bitfan_cookies_*.txt")
	if err != nil {
		return "", func() {}, err
	}
	_, err = f.WriteString(b.String())
	closeErr := f.Close()
	if err == nil {
		err = closeErr
	}
	return f.Name(), func() { _ = os.Remove(f.Name()) }, err
}

// downloadWithYTDLP 用 yt-dlp 下载（回放）视频，返回最终文件路径与大小。
func downloadWithYTDLP(ctx context.Context, videoURL, referer, outDir, baseName string, logf func(string, ...any)) (string, int64, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cookiesFile, cleanup, err := writeCookiesFile()
	if err != nil {
		logf("[warn] 写 cookies 文件失败，yt-dlp 将以未登录方式尝试: %v", err)
	}
	defer cleanup()

	args := []string{
		"--no-playlist", "--no-warnings", "--newline",
		"--print", "after_move:filepath",
		"-f", "bv*+ba/b",
		"-o", filepath.Join(outDir, baseName+".%(ext)s"),
	}
	if referer != "" {
		args = append(args, "--referer", referer)
	}
	if cookiesFile != "" {
		args = append(args, "--cookies", cookiesFile)
	}
	args = append(args, videoURL)

	cmd := exec.CommandContext(ctx, ytdlpBin(), args...)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		return "", 0, fmt.Errorf("yt-dlp 退出: %v %s", err, strings.TrimSpace(errBuf.String()))
	}
	var path string
	for _, line := range strings.Split(outBuf.String(), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "[") {
			path = line
		}
	}
	if path == "" {
		return "", 0, fmt.Errorf("yt-dlp 没有输出文件路径")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	return path, fi.Size(), nil
}

var ffmpegOnce sync.Once
var ffmpegPath string

// ffmpegBin 返回本机 ffmpeg 路径（没有时为空）。
func ffmpegBin() string {
	ffmpegOnce.Do(func() {
		if p, err := exec.LookPath("ffmpeg"); err == nil {
			ffmpegPath = p
		}
	})
	return ffmpegPath
}

// recordHLSWithFFmpeg 用 ffmpeg 直接拉 HLS 并封装成文件。
// live 为 true 时输出 .ts（可边录边看、被中断也不损坏），结束后再转封装成 .mp4。
func recordHLSWithFFmpeg(ctx context.Context, hls, dst string, live bool, logf func(string, ...any)) (int64, error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	args := []string{"-y", "-loglevel", "error",
		"-user_agent", config.WebUserAgent,
		"-reconnect", "1", "-reconnect_streamed", "1", "-reconnect_delay_max", "5",
		"-i", hls, "-c", "copy"}
	if !live {
		args = append(args, "-movflags", "+faststart")
	}
	args = append(args, dst)

	cmd := exec.Command(ffmpegBin(), args...)
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil {
			return 0, fmt.Errorf("ffmpeg 退出: %v %s", err, strings.TrimSpace(errBuf.String()))
		}
	case <-ctx.Done():
		logf("收到停止信号，等待 ffmpeg 收尾 ...")
		// Windows 上无法给子进程发 SIGINT，直接结束进程；.ts 流式文件被截断仍可播放。
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-done
	}
	fi, err := os.Stat(dst)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// maybeRemux 有 ffmpeg 时把 .ts 无损封装成 .mp4，否则原样保留。
func maybeRemux(src string, logf func(string, ...any)) string {
	if ffmpegBin() == "" {
		return src
	}
	dst := strings.TrimSuffix(src, ".ts") + ".mp4"
	cmd := exec.Command(ffmpegPath, "-y", "-loglevel", "error", "-i", src, "-c", "copy", dst)
	if err := cmd.Run(); err != nil {
		if logf != nil {
			logf("[warn] ffmpeg 转封装失败，保留原始 .ts: %v", err)
		}
		return src
	}
	_ = os.Remove(src)
	return dst
}

func humanSize(n int64) string {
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
