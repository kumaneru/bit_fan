// Package service 实现同步与媒体下载的业务逻辑。
package service

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// MediaStats 统计一次同步的媒体处理结果。
type MediaStats struct {
	Downloaded int
	Skipped    int
	Failed     int
	OwnerCopy  int
}

// Downloader 负责把媒体 URL 落盘并记入数据库。
type Downloader struct {
	Client *bitfan.Client
	Root   string
	// Stats 统计本次运行的结果。
	Stats MediaStats
	// Enabled 为 false 时只记录不下载。
	Enabled bool
	// Log 输出日志。
	Log func(format string, args ...any)
}

func (d *Downloader) logf(format string, args ...any) {
	if d.Log != nil {
		d.Log(format, args...)
		return
	}
	fmt.Printf(format+"\n", args...)
}

// MediaRequest 描述一个待保存的媒体。
type MediaRequest struct {
	OwnerCode string
	// OwnerDir 是 fc 子文件夹名。
	OwnerDir string
	// Source 取值：chat / article / profile。
	Source string
	// SourceID 是来源对象 id（content id / variation id / article id）。
	SourceID int64
	// Kind 取值：image / audio / movie。
	Kind string
	URL  string
	// articlePage 仅用于 Instagram 記事封面链接过期时获取新的签名。
	articlePage string
	// Time 决定文件名前缀 yyyyMMdd_HHmmss_。
	Time time.Time
	// SubDir 是相对 fc 目录的子路径。
	SubDir string
	// OwnerCopy 为 true 时额外复制一份到 fc 主的独立文件夹。
	OwnerCopy    bool
	OwnerCopyDir string
}

// Save 下载并保存媒体；已存在则跳过。返回本地路径。
func (d *Downloader) Save(req MediaRequest) (string, error) {
	if strings.TrimSpace(req.URL) == "" {
		return "", nil
	}
	urlKey := utils.URLKey(req.URL)
	subDir := filepath.ToSlash(req.SubDir)

	existing, err := dal.FindMedia(urlKey, subDir)
	if err == nil && existing != nil {
		if utils.FileExists(existing.LocalPath) {
			// 主文件在；确认 owner 副本是否也需要补一份。
			if req.OwnerCopy && existing.OwnerCopyPath == "" {
				if err := d.ensureOwnerCopy(existing, req); err != nil {
					d.logf("  [warn] 复制 owner 图片失败: %v", err)
				}
			}
			d.Stats.Skipped++
			return existing.LocalPath, nil
		}
		// 文件丢了，重新下载（沿用原文件名，避免目录里出现两份）。
		if existing.FileName != "" {
			return d.download(req, urlKey, subDir, existing.FileName)
		}
	}

	if !d.Enabled {
		d.Stats.Skipped++
		return "", nil
	}
	fileName := d.buildFileName(req)
	return d.download(req, urlKey, subDir, fileName)
}

// buildFileName 生成 yyyyMMdd_HHmmss_ + 原始文件名。
func (d *Downloader) buildFileName(req MediaRequest) string {
	base := utils.URLBaseName(req.URL)
	if base == "" {
		base = fmt.Sprintf("%s_%d", req.Source, req.SourceID)
	}
	stem, ext := utils.SplitExt(base)
	if ext == "" {
		// bitfan 的 S3 key 常以 .xxx 结尾，真实类型在下载后再判定。
		ext = defaultExtForKind(req.Kind)
	}
	name := utils.TimePrefix(req.Time) + utils.SanitizeName(stem) + ext
	return name
}

func defaultExtForKind(kind string) string {
	switch kind {
	case "audio":
		return ".m4a"
	case "movie":
		return ".mp4"
	default:
		return ".jpg"
	}
}

// mediaRetryDelay 失败后多久再试：20s、40s、80s … 封顶 1 小时（attempts 从 1 起）。
func mediaRetryDelay(attempts int) int64 {
	if attempts < 1 {
		attempts = 1
	}
	if attempts > 9 {
		attempts = 9
	}
	sec := int64(20) << (attempts - 1)
	if sec > 3600 {
		sec = 3600
	}
	return sec
}

// saveFailure 记录下载失败并安排下次重试。
// 同一 (url_key, sub_dir) 已有失败记录时沿用它的 attempts 累加，避免退避每次从头算。
func (d *Downloader) saveFailure(record *dal.Media) {
	prev := 0
	if old, err := dal.FindMedia(record.URLKey, record.SubDir); err == nil && old != nil {
		prev = old.Attempts
	}
	record.Attempts = prev + 1
	record.NextTry = dal.Now() + mediaRetryDelay(record.Attempts)
	_ = dal.SaveMedia(record)
}

// download 真正执行下载并落盘。
func (d *Downloader) download(req MediaRequest, urlKey, subDir, fileName string) (string, error) {
	if req.Kind == "movie" {
		return d.downloadStream(req, urlKey, subDir, fileName)
	}
	body, contentType, err := d.Client.DownloadBytes(req.URL)
	if err != nil && req.Source == "article" && subDir == "articles/cover_images" {
		body, contentType, err = d.Client.RetryArticleCover(req.SourceID, req.articlePage, req.URL, err)
	}
	if err != nil {
		d.Stats.Failed++
		record := &dal.Media{
			OwnerCode: req.OwnerCode, Source: req.Source, SourceID: req.SourceID,
			Kind: req.Kind, URLKey: urlKey, URL: req.URL, SubDir: subDir,
			FileName: fileName, Error: err.Error(), MediaTime: req.Time.Format(time.RFC3339),
		}
		d.saveFailure(record)
		return "", err
	}

	// 扩展名以真实内容为准（预签名 URL 的 .xxx 不代表类型）。
	stem, ext := utils.SplitExt(fileName)
	if detected := utils.ExtFromContentType(contentType); detected != "" {
		ext = detected
	} else if detected := utils.ExtFromMagic(body); detected != "" {
		ext = detected
	}
	if ext == "" {
		ext = defaultExtForKind(req.Kind)
	}
	fileName = stem + ext

	dir := filepath.Join(d.Root, req.OwnerDir, filepath.FromSlash(subDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		d.Stats.Failed++
		return "", fmt.Errorf("创建目录失败: %v", err)
	}
	fullPath := filepath.Join(dir, fileName)

	// 写临时文件再改名，避免中断留下半个文件。
	tmp := fullPath + ".part"
	if err := os.WriteFile(tmp, body, 0o644); err != nil {
		d.Stats.Failed++
		return "", fmt.Errorf("写入文件失败: %v", err)
	}
	if err := os.Rename(tmp, fullPath); err != nil {
		_ = os.Remove(tmp)
		d.Stats.Failed++
		return "", fmt.Errorf("重命名文件失败: %v", err)
	}

	md5sum := utils.MD5Hex(body)
	record := &dal.Media{
		OwnerCode: req.OwnerCode, Source: req.Source, SourceID: req.SourceID,
		Kind: req.Kind, URLKey: urlKey, URL: req.URL, SubDir: subDir,
		FileName: fileName, LocalPath: fullPath, Bytes: int64(len(body)),
		MD5: md5sum, ContentType: contentType,
		MediaTime: req.Time.Format(time.RFC3339), DownloadedAt: dal.Now(),
	}

	if req.OwnerCopy {
		if err := d.ensureOwnerCopy(record, req); err != nil {
			d.logf("  [warn] 复制 owner 图片失败: %v", err)
		}
	}

	if err := dal.SaveMedia(record); err != nil {
		return fullPath, fmt.Errorf("保存媒体记录失败: %v", err)
	}

	d.Stats.Downloaded++
	return fullPath, nil
}

// downloadStream 流式下载大文件（视频）。
//
// 与 download 的差别只有两点：不把响应整体读进内存（边写盘边算 MD5），
// 以及不做記事封面的签名重试（视频是不带预签名的公开直链，不会过期）。
// 文件命名规则与图片完全一致：yyyyMMdd_HHmmss_ + 原始文件名，扩展名以真实内容为准。
func (d *Downloader) downloadStream(req MediaRequest, urlKey, subDir, fileName string) (string, error) {
	dir := filepath.Join(d.Root, req.OwnerDir, filepath.FromSlash(subDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		d.Stats.Failed++
		return "", fmt.Errorf("创建目录失败: %v", err)
	}

	stem, ext := utils.SplitExt(fileName)
	if ext == "" {
		ext = defaultExtForKind(req.Kind)
	}
	// 先写临时文件，扩展名确定后再改名，避免中断留下半个文件。
	tmp := filepath.Join(dir, stem+ext+".part")
	n, contentType, md5sum, err := d.Client.DownloadToFile(req.URL, tmp)
	if err != nil {
		d.Stats.Failed++
		_ = os.Remove(tmp)
		record := &dal.Media{
			OwnerCode: req.OwnerCode, Source: req.Source, SourceID: req.SourceID,
			Kind: req.Kind, URLKey: urlKey, URL: req.URL, SubDir: subDir,
			FileName: fileName, Error: err.Error(), MediaTime: req.Time.Format(time.RFC3339),
		}
		d.saveFailure(record)
		return "", err
	}

	if detected := utils.ExtFromContentType(contentType); detected != "" {
		ext = detected
	} else if detected := utils.ExtFromMagic(readFileHead(tmp)); detected != "" {
		ext = detected
	}
	fileName = stem + ext
	fullPath := filepath.Join(dir, fileName)
	if err := os.Rename(tmp, fullPath); err != nil {
		_ = os.Remove(tmp)
		d.Stats.Failed++
		return "", fmt.Errorf("重命名文件失败: %v", err)
	}

	record := &dal.Media{
		OwnerCode: req.OwnerCode, Source: req.Source, SourceID: req.SourceID,
		Kind: req.Kind, URLKey: urlKey, URL: req.URL, SubDir: subDir,
		FileName: fileName, LocalPath: fullPath, Bytes: n,
		MD5: md5sum, ContentType: contentType,
		MediaTime: req.Time.Format(time.RFC3339), DownloadedAt: dal.Now(),
	}

	if req.OwnerCopy {
		if err := d.ensureOwnerCopy(record, req); err != nil {
			d.logf("  [warn] 复制 owner 视频失败: %v", err)
		}
	}

	if err := dal.SaveMedia(record); err != nil {
		return fullPath, fmt.Errorf("保存媒体记录失败: %v", err)
	}

	d.Stats.Downloaded++
	return fullPath, nil
}

// readFileHead 读文件开头若干字节，用于按文件头推断真实类型。
func readFileHead(p string) []byte {
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	head := make([]byte, 32)
	n, _ := f.Read(head)
	return head[:n]
}

// ensureOwnerCopy 把 fc 主发的图片额外复制一份到独立文件夹。
func (d *Downloader) ensureOwnerCopy(record *dal.Media, req MediaRequest) error {
	if record.LocalPath == "" {
		return nil
	}
	copyDir := req.OwnerCopyDir
	if copyDir == "" {
		copyDir = config.Sync.OwnerImageDir
	}
	dst := filepath.Join(d.Root, req.OwnerDir, copyDir, record.FileName)
	if utils.FileExists(dst) {
		record.OwnerCopyPath = dst
		return nil
	}
	if err := utils.CopyFile(record.LocalPath, dst); err != nil {
		return err
	}
	record.OwnerCopyPath = dst
	d.Stats.OwnerCopy++
	d.logf("  [owner] %s", dst)
	return nil
}
