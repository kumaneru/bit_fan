package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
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

// ---------------------------------------------------------------------------
// 回放去重
// ---------------------------------------------------------------------------
//
// 预签名 URL 每次请求都会重新签名（X-Amz-Date / X-Amz-Signature 都变），
// 但 **S3 对象 key 不变**，所以去重键取「去掉查询串的路径」。
// 录制文件名仍按 yyyyMMdd_HHmmss_<原标题> 规则不变，去重靠 sidecar 索引文件。

// MediaKey 返回媒体地址的稳定标识（去掉查询串后的路径）。
func MediaKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return u.Path
}

// mediaIndexEntry 记录某个稳定键对应的本地文件。
type mediaIndexEntry struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type mediaIndex struct {
	Entries map[string]mediaIndexEntry `json:"entries"`
}

const mediaIndexName = ".media_index.json"

func mediaIndexPath(dir string) string { return filepath.Join(dir, mediaIndexName) }

func loadMediaIndex(dir string) *mediaIndex {
	idx := &mediaIndex{Entries: map[string]mediaIndexEntry{}}
	data, err := os.ReadFile(mediaIndexPath(dir))
	if err != nil {
		return idx
	}
	if err := json.Unmarshal(data, idx); err != nil || idx.Entries == nil {
		return &mediaIndex{Entries: map[string]mediaIndexEntry{}}
	}
	return idx
}

func saveMediaIndex(dir string, idx *mediaIndex) error {
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(mediaIndexPath(dir), data, 0o644)
}

// findDownloaded 判断该稳定键是否已经下载过（文件存在且大小一致）。
func findDownloaded(dir, key string) (string, int64, bool) {
	if key == "" {
		return "", 0, false
	}
	e, ok := loadMediaIndex(dir).Entries[key]
	if !ok || e.Path == "" {
		return "", 0, false
	}
	fi, err := os.Stat(e.Path)
	if err != nil || fi.Size() != e.Size || fi.Size() == 0 {
		return "", 0, false
	}
	return e.Path, e.Size, true
}

// registerDownloaded 把下载结果记进索引。
func registerDownloaded(dir, key, path string, size int64) {
	if key == "" || path == "" {
		return
	}
	idx := loadMediaIndex(dir)
	idx.Entries[key] = mediaIndexEntry{Path: path, Size: size}
	_ = saveMediaIndex(dir, idx)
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

var reContentRange = regexp.MustCompile(`bytes\s+\d+-\d+/(\d+)`)

// downloadFile 下载直链到 dst，带重试与断点续传。
//
// 实测要点（bitfan 的 S3 预签名回放）：
//   - 预签名**绑定 HTTP 方法**：HEAD 一律 403，GET + Range 正常返回 206，
//     所以这里只用 GET，绝不用 HEAD 探活；
//   - 预签名每次请求 detail 都会重签，但旧签名在有效期内仍可用（不是一次性）；
//   - 中断后用 Range 从已下载字节数续传。
//
// 下载先写 dst+".part"，成功后再改名，避免半截文件被当成完整回放。
func downloadFile(ctx context.Context, cli *http.Client, rawURL, dst string, headers map[string]string) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	part := dst + ".part"
	var lastErr error
	for attempt := 1; attempt <= 3; attempt++ {
		n, err := downloadFileOnce(ctx, cli, rawURL, part, headers)
		if err == nil {
			if rerr := os.Rename(part, dst); rerr != nil {
				return n, rerr
			}
			return n, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return 0, err
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Duration(attempt) * 2 * time.Second):
		}
	}
	return 0, lastErr
}

// downloadFileOnce 下载一次；dst 已存在时用 Range 续传。
func downloadFileOnce(ctx context.Context, cli *http.Client, rawURL, dst string, headers map[string]string) (int64, error) {
	var offset int64
	if fi, err := os.Stat(dst); err == nil {
		offset = fi.Size()
	}
	hdrs := make(map[string]string, len(headers)+1)
	for k, v := range headers {
		hdrs[k] = v
	}
	if offset > 0 {
		hdrs["Range"] = fmt.Sprintf("bytes=%d-", offset)
	}

	resp, err := httpGet(ctx, cli, rawURL, hdrs)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()

	var f *os.File
	switch {
	case resp.StatusCode == http.StatusPartialContent && offset > 0:
		f, err = os.OpenFile(dst, os.O_WRONLY|os.O_APPEND, 0o644)
	case resp.StatusCode == http.StatusOK:
		// 服务端忽略了 Range（或本来就从头给）：截断重写。
		offset = 0
		f, err = os.Create(dst)
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		// 已有文件比服务端对象还大：多半是残留的脏数据，删掉重来。
		_ = os.Remove(dst)
		return 0, fmt.Errorf("续传范围无效（416），已删除残留文件后重试")
	default:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return 0, fmt.Errorf("下载返回 %s：%s", resp.Status, strings.TrimSpace(string(body)))
	}
	if err != nil {
		return 0, err
	}
	defer f.Close()

	n, copyErr := io.Copy(f, resp.Body)
	total := offset + n
	if copyErr != nil {
		return total, copyErr
	}
	if err := f.Sync(); err != nil {
		return total, err
	}
	// 校验是否完整，避免把半截文件当完整回放。
	if cr := resp.Header.Get("Content-Range"); cr != "" {
		if m := reContentRange.FindStringSubmatch(cr); m != nil {
			if want, perr := strconv.ParseInt(m[1], 10, 64); perr == nil && want != total {
				return total, fmt.Errorf("下载不完整：%d/%d 字节", total, want)
			}
		}
	} else if cl := resp.Header.Get("Content-Length"); cl != "" {
		if want, perr := strconv.ParseInt(cl, 10, 64); perr == nil && want != n {
			return total, fmt.Errorf("下载不完整：%d/%d 字节", n, want)
		}
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// 对外入口
// ---------------------------------------------------------------------------

// TryDirect 尝试不依赖浏览器直接下载 / 录制这场直播。
//
// 能走通的情况：直播已结束且回放可用（src_url / audioUrl 直链，
// 或回放页 / 直播页里解析出的媒体地址）。
//
// 直播进行中没有可直连的媒体地址（实测电台型走 Agora WebRTC，SRTP 加密），
// 会返回错误，由调用方回退到浏览器录制。
//
// 视频型直播（Vimeo / HLS / yt-dlp）**暂未实现**：截至 2026-12-08，
// 关注的 3 个 fc 一共只出现过 RadioBroadcasting 一种类型，
// 相关代码没有任何真实场次可验证，等真的遇到再补。
func TryDirect(ctx context.Context, client *bitfan.Client, b *bitfan.Broadcasting, outDir string, logf func(string, ...any)) (*DirectResult, error) {
	if b == nil {
		return nil, fmt.Errorf("没有直播信息")
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cli := directHTTP()

	// 1) 回放直链
	//
	// 只认真正的媒体地址（AudioURL / SrcURL）。
	// archive.url 是 …/broadcasting_archive 的 **HTML 页面**，不带 cookie 一律 401，
	// 绝不能当媒体下载（否则会把 81 KB 的网页存成 .bin 并当作回放落库）。
	if b.Archive != nil {
		var lastErr error
		for _, cand := range []string{b.Archive.AudioURL, b.Archive.SrcURL} {
			if cand == "" {
				continue
			}
			// 去重：同一个 S3 对象已经下载过就不再重复拉。
			if p, n, ok := findDownloaded(outDir, MediaKey(cand)); ok {
				logf("回放已存在，跳过重复下载: %s（%.1f MB）", p, float64(n)/(1<<20))
				return &DirectResult{Path: p, Bytes: n, Method: "回放直链（已存在）"}, nil
			}
			dst := filepath.Join(outDir, RecordFileName(b, archiveExt(cand)))
			logf("发现回放直链，直接下载: %s", redactQuery(cand))
			n, err := downloadFile(ctx, cli, cand, dst, nil)
			if err != nil {
				lastErr = err
				logf("[warn] 直链下载失败，换下一个候选: %v", err)
				continue
			}
			registerDownloaded(outDir, MediaKey(cand), dst, n)
			return &DirectResult{Path: dst, Bytes: n, Method: "回放直链"}, nil
		}
		// 直链都不可用时，退回页面里找 <audio src> / data-archive-audio-url。
		if page := archiveURLFromPages(client, b, logf); page != "" {
			if p, n, ok := findDownloaded(outDir, MediaKey(page)); ok {
				logf("回放已存在，跳过重复下载: %s（%.1f MB）", p, float64(n)/(1<<20))
				return &DirectResult{Path: p, Bytes: n, Method: "回放直链（已存在）"}, nil
			}
			dst := filepath.Join(outDir, RecordFileName(b, archiveExt(page)))
			logf("从回放页面取到媒体地址，开始下载: %s", redactQuery(page))
			n, err := downloadFile(ctx, cli, page, dst, nil)
			if err != nil {
				lastErr = err
				logf("[warn] 页面地址下载失败: %v", err)
			} else {
				registerDownloaded(outDir, MediaKey(page), dst, n)
				return &DirectResult{Path: dst, Bytes: n, Method: "回放直链（页面解析）"}, nil
			}
		}
		if lastErr != nil && !b.OnAir() && b.Archive.Available() {
			return nil, fmt.Errorf("下载回放失败: %v", lastErr)
		}
	}

	if b.OnAir() {
		return nil, fmt.Errorf("这场直播（%s）走 Agora WebRTC 实时流，直播进行中没有可直连的媒体地址", b.Type)
	}
	return nil, fmt.Errorf("这场直播没有可用的回放地址")
}

var (
	// 回放页里的 <audio src=...>：实测 src 后面**没有引号**，
	// 而且 & 被转义成 &amp;，取出来必须 html.UnescapeString，否则请求会 400。
	reAudioSrc = regexp.MustCompile(`<audio[^>]*\ssrc=([^\s>]+)`)
	// 直播页上的 data-archive-audio-url="..."
	reArchiveAudioURL = regexp.MustCompile(`data-archive-audio-url=["']([^"']+)["']`)
)

// extractArchiveMediaURL 从页面 HTML 里取回放媒体地址（没有则返回空串）。
func extractArchiveMediaURL(page string) string {
	for _, re := range []*regexp.Regexp{reAudioSrc, reArchiveAudioURL} {
		if m := re.FindStringSubmatch(page); m != nil {
			u := html.UnescapeString(strings.TrimSpace(m[1]))
			if strings.HasPrefix(u, "http") {
				return u
			}
		}
	}
	return ""
}

// archiveURLFromPages 直链不可用时，依次从「回放页」和「直播页」里兜底找媒体地址。
//
// 这两个页面都需要登录 cookie（不带 cookie 一律 401），所以走 client.WebRequest。
func archiveURLFromPages(client *bitfan.Client, b *bitfan.Broadcasting, logf func(string, ...any)) string {
	if client == nil || b == nil {
		return ""
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var pages []string
	if b.Archive != nil && b.Archive.URL != nil && *b.Archive.URL != "" {
		pages = append(pages, *b.Archive.URL)
	}
	if b.URL != "" {
		pages = append(pages, b.URL)
	}
	for _, p := range pages {
		_, body, err := client.WebRequest("GET", p, nil, nil)
		if err != nil {
			logf("[warn] 抓取页面失败 %s: %v", p, err)
			continue
		}
		if u := extractArchiveMediaURL(string(body)); u != "" {
			return u
		}
	}
	return ""
}

// redactQuery 打印日志时去掉预签名参数，避免把签名写进日志。
func redactQuery(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.RawQuery != "" {
		u.RawQuery = "<签名已省略>"
	}
	return u.String()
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
