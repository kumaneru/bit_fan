// Package service 实现同步与媒体下载的业务逻辑。
package service

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// Vimeo 视频在記事正文里以 <iframe src="//player.vimeo.com/video/<id>"> 嵌入。
// 实测（2026-12-09，記事 298607）:
//   - Vimeo 只有 DASH/HLS 分离流，没有 progressive mp4 直链，必须靠 yt-dlp + ffmpeg 合并；
//   - 视频受 bitfan 域名限制，下载要给 yt-dlp 传 Referer；
//     实测 https://www.bitfan.id/ 与单篇記事页都能作 Referer，统一用前者（稳定、与具体文章无关）。
//   - 代理沿用项目 config.ProxyURL()。
const (
	vimeoReferer  = "https://www.bitfan.id/"
	videoSubDir   = "articles/body_videos"
	vimeoURLTmpl  = "https://player.vimeo.com/video/%s"
	vimeoPageTmpl = "https://vimeo.com/%s"
)

// DownloadArticleVideos 下载記事正文里嵌入的 Vimeo 视频到 body_videos/。
// 已下载（media 表有记录且文件在）则跳过；失败只写库不打断同步。
// 返回本次新下载的数量。
func (d *Downloader) DownloadArticleVideos(ownerDir string, a *dal.Article) int {
	if a == nil || strings.TrimSpace(a.Body) == "" {
		return 0
	}
	ids := bitfan.ExtractVimeoIDs(a.Body)
	if len(ids) == 0 || d.Client == nil {
		return 0
	}
	t := utils.ParseTimeOr(a.PublishedAt, time.Now())
	downloaded := 0
	for _, id := range ids {
		urlKey := fmt.Sprintf(vimeoURLTmpl, id)
		dir := filepath.Join(d.Root, ownerDir, filepath.FromSlash(videoSubDir))
		stem := utils.TimePrefix(t) + "vimeo_" + utils.SanitizeName(id)
		existing, err := dal.FindMedia(urlKey, videoSubDir)
		if err == nil && existing != nil && existing.LocalPath != "" && utils.FileExists(existing.LocalPath) {
			// 早前失败留下的分轨/分片清掉，只留最终 mp4。
			cleanVimeoPartials(dir, stem)
			continue
		}
		path, err := d.downloadOneVimeo(a.OwnerCode, ownerDir, a.ID, id, urlKey, t)
		if err != nil {
			d.logf("  [warn] 下载 Vimeo 视频失败 (%s): %v", id, err)
			_ = dal.SaveMedia(&dal.Media{
				OwnerCode: a.OwnerCode, Source: "article", SourceID: a.ID,
				Kind: "movie", URLKey: urlKey, URL: fmt.Sprintf(vimeoPageTmpl, id),
				SubDir: videoSubDir, Error: err.Error(),
				MediaTime: t.Format(time.RFC3339), DownloadedAt: dal.Now(),
			})
			continue
		}
		downloaded++
		_ = path
	}
	return downloaded
}

// fetchVimeoMP4 用 yt-dlp 把 Vimeo 播放页抓成 mp4，返回 <outDir>/<stem>.mp4。
//
// 記事正文视频与直播回放共用这一套（别再各写一份）：
//   - URL 用 -a - 从 stdin 传，带 h= 的私密查询参数不进进程命令行；
//   - Referer 统一 vimeoReferer，代理沿用配置；
//   - 分片下完偶发中断（实测有 3 篇被中断），外层重试 3 轮，yt-dlp 从 .part-FragN 续传；
//   - 成功或失败都清掉分片残留，目录里只留最终 mp4。
func fetchVimeoMP4(ctx context.Context, pageURL, outDir, stem string) (string, error) {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return "", fmt.Errorf("创建视频目录失败: %v", err)
	}
	outTemplate := filepath.Join(outDir, stem+".%(ext)s")
	target := filepath.Join(outDir, stem+".mp4")
	args := []string{
		"--no-warnings", "--no-playlist", "--newline",
		"--retries", "10", "--fragment-retries", "10",
		"--retry-sleep", "2", "--socket-timeout", "30",
		"--add-header", "Referer:" + vimeoReferer,
		"-f", "bestvideo+bestaudio/best", "--merge-output-format", "mp4",
		"-o", outTemplate,
		"-a", "-",
	}
	if proxy := config.ProxyURL(); proxy != nil {
		args = append(args, "--proxy", proxy.String())
	}
	const maxAttempts = 3
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		cmd, cerr := ytdlpCommand(ctx, args)
		if cerr != nil {
			return "", cerr
		}
		cmd.Stdin = strings.NewReader(pageURL + "\n")
		// yt-dlp 的输出（进度/信息）吞掉，不刷屏；失败时取摘要供排查。
		out, runErr := cmd.CombinedOutput()
		if runErr == nil {
			lastErr = nil
			break
		}
		lastErr = fmt.Errorf("yt-dlp(第 %d/%d 次): %v: %s",
			attempt, maxAttempts, runErr, summarizeYtdlpOutput(string(out)))
		if attempt < maxAttempts {
			time.Sleep(time.Duration(attempt) * 3 * time.Second)
		}
	}
	if lastErr != nil {
		cleanVimeoPartials(outDir, stem)
		return "", lastErr
	}
	info, err := os.Stat(target)
	if err != nil || info.Size() == 0 {
		cleanVimeoPartials(outDir, stem)
		return "", fmt.Errorf("未找到下载产物 %s", target)
	}
	cleanVimeoPartials(outDir, stem)
	return target, nil
}

// downloadOneVimeo 用 yt-dlp 下载单个 Vimeo 视频并为 mp4，落盘 + 记库，返回绝对路径。
func (d *Downloader) downloadOneVimeo(ownerCode, ownerDir string, sourceID int64, id, urlKey string, t time.Time) (string, error) {
	if !d.Enabled {
		return "", nil
	}
	dir := filepath.Join(d.Root, ownerDir, filepath.FromSlash(videoSubDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("创建视频目录失败: %v", err)
	}
	stem := utils.TimePrefix(t) + "vimeo_" + utils.SanitizeName(id)
	target, err := fetchVimeoMP4(context.Background(), fmt.Sprintf(vimeoURLTmpl, id), dir, stem)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("读取下载产物失败: %v", err)
	}
	if err := dal.SaveMedia(&dal.Media{
		OwnerCode: ownerCode, Source: "article", SourceID: sourceID, Kind: "movie",
		URLKey: urlKey, URL: fmt.Sprintf(vimeoPageTmpl, id),
		SubDir: videoSubDir, FileName: filepath.Base(target),
		LocalPath: target, Bytes: info.Size(), ContentType: "video/mp4",
		MediaTime: t.Format(time.RFC3339), DownloadedAt: dal.Now(),
	}); err != nil {
		return "", fmt.Errorf("保存媒体记录失败: %v", err)
	}
	d.Stats.Downloaded++
	return target, nil
}

// ytdlpCommand 构造 yt-dlp 命令：优先 PATH 上的 yt-dlp，找不到则 python -m yt_dlp。
func ytdlpCommand(ctx context.Context, args []string) (*exec.Cmd, error) {
	if path, err := exec.LookPath("yt-dlp"); err == nil {
		return exec.CommandContext(ctx, path, args...), nil
	}
	for _, py := range []string{"python", "python3"} {
		if path, err := exec.LookPath(py); err == nil {
			cmd := exec.CommandContext(ctx, path, append([]string{"-m", "yt_dlp"}, args...)...)
			return cmd, nil
		}
	}
	return nil, fmt.Errorf("找不到 yt-dlp 或 python")
}

// summarizeYtdlpOutput 把 yt-dlp 的输出压成一句错误摘要：
// 去掉刷屏的百分比进度行，优先保留 ERROR/WARNING 这类有用信息。
func summarizeYtdlpOutput(s string) string {
	s = strings.ReplaceAll(s, "\r", "\n")
	keep := make([]string, 0, 8)
	all := make([]string, 0, 8)
	for _, line := range strings.Split(s, "\n") {
		t := strings.TrimSpace(line)
		if t == "" {
			continue
		}
		all = append(all, t)
		if strings.Contains(t, "% of") || strings.Contains(t, "ETA ") {
			continue
		}
		keep = append(keep, t)
	}
	if len(keep) == 0 {
		keep = all
	}
	if len(keep) > 6 {
		keep = keep[len(keep)-6:]
	}
	if len(keep) == 0 {
		return "(无输出)"
	}
	return tail(strings.Join(keep, " | "), 800)
}

// cleanVimeoPartials 清掉某个视频的半成品（.part / .part-FragN / .ytdl / 分轨 mp4），
// 保留最终的 <stem>.mp4。
func cleanVimeoPartials(dir, stem string) {
	matches, err := filepath.Glob(filepath.Join(dir, stem+"*"))
	if err != nil {
		return
	}
	final := stem + ".mp4"
	for _, m := range matches {
		if filepath.Base(m) == final {
			continue
		}
		_ = os.Remove(m)
	}
}

// tail 取字符串末尾 n 个字符，用于错误信息。
func tail(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[len(r)-n:])
	}
	return s
}
