// Package utils 提供文件名净化、时间解析等通用工具。
package utils

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// JST 是 bitfan 服务端使用的时区。
var JST = time.FixedZone("JST", 9*3600)

var invalidNameChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]`)

// SanitizeName 把任意文本变成可安全用作文件/目录名的形式。
func SanitizeName(s string) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ", "\t", " ").Replace(s)
	s = invalidNameChars.ReplaceAllString(s, "_")
	// 去掉首尾的空白、点、连字符、下划线，避免目录名以符号结尾。
	s = strings.Trim(s, ". -_")
	if s == "" {
		return "unknown"
	}
	// Windows 单段路径上限 255，给前缀和后缀留出余量。
	if len([]rune(s)) > 80 {
		r := []rune(s)
		s = string(r[:80])
	}
	return s
}

// ParseTime 解析 bitfan 返回的各种时间格式。
// 支持：2026-12-07T19:58:47.000+09:00 / 2026-12-07 19:58:47 / RFC3339。
// 带时区偏移的按原偏移解析；**不带时区的按 JST 解析**——bitfan 的
// 記事 published_at 与 chats.created_at 都是 JST 墙上时间，
// 若按 UTC 解析会整体差 9 小时（文件名时间前缀与 *_unix 都会错）。
// 解析失败时返回零值与 error。
func ParseTime(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, fmt.Errorf("空时间")
	}
	zoned := []string{
		time.RFC3339,
		"2006-01-02T15:04:05.000-07:00",
		"2006-01-02T15:04:05-07:00",
	}
	for _, layout := range zoned {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, nil
		}
	}
	naive := []string{
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05",
		"2006-01-02",
	}
	for _, layout := range naive {
		if t, err := time.ParseInLocation(layout, raw, JST); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法解析时间: %s", raw)
}

// ParseTimeOr 解析失败时返回 fallback。
func ParseTimeOr(raw string, fallback time.Time) time.Time {
	t, err := ParseTime(raw)
	if err != nil {
		return fallback
	}
	return t
}

// TimePrefix 返回 yyyyMMdd_HHmmss_ 前缀（按 JST 墙上时间）。
func TimePrefix(t time.Time) string {
	if t.IsZero() {
		t = time.Now()
	}
	return t.In(JST).Format("20060102_150405") + "_"
}

// URLBaseName 取 URL 路径最后一段（不含 query），即「本身的文件名」。
func URLBaseName(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	base := path.Base(u.Path)
	if base == "/" || base == "." {
		return ""
	}
	if decoded, err := url.PathUnescape(base); err == nil {
		base = decoded
	}
	return base
}

// URLKey 取 URL 中不含 query 的部分，作为媒体去重的稳定标识。
// S3 预签名 URL 的签名每次都不同，但路径（对象 key）不变。
func URLKey(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return rawURL
	}
	return u.Scheme + "://" + u.Host + u.Path
}

var knownExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true,
	".heic": true, ".bmp": true, ".mp4": true, ".mov": true, ".m4v": true,
	".mp3": true, ".m4a": true, ".wav": true, ".aac": true, ".flac": true,
}

// SplitExt 拆出文件名与扩展名。
// bitfan 的 S3 key 常以占位扩展名 .xxx 结尾，此时视为「无扩展名」，
// 真实类型在下载后按 Content-Type / 文件头判定。
func SplitExt(base string) (stem, ext string) {
	raw := path.Ext(base)
	lower := strings.ToLower(raw)
	if knownExts[lower] {
		return strings.TrimSuffix(base, raw), lower
	}
	if lower == ".xxx" {
		return strings.TrimSuffix(base, raw), ""
	}
	return base, ""
}

// ExtFromContentType 根据 Content-Type 推断扩展名。
func ExtFromContentType(ct string) string {
	ct = strings.ToLower(strings.TrimSpace(strings.Split(ct, ";")[0]))
	switch ct {
	case "image/jpeg", "image/jpg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/heic":
		return ".heic"
	case "image/bmp":
		return ".bmp"
	case "video/mp4":
		return ".mp4"
	case "application/mp4":
		// S3 上的视频常以 application/mp4 下发（实测 bitfan 即如此）。
		return ".mp4"
	case "video/quicktime":
		return ".mov"
	case "audio/mpeg", "audio/mp3":
		return ".mp3"
	case "audio/mp4", "audio/x-m4a", "audio/aac":
		return ".m4a"
	case "audio/wav", "audio/x-wav":
		return ".wav"
	}
	return ""
}

// ExtFromMagic 根据文件头字节推断扩展名。
func ExtFromMagic(b []byte) string {
	switch {
	case len(b) >= 3 && b[0] == 0xFF && b[1] == 0xD8 && b[2] == 0xFF:
		return ".jpg"
	case len(b) >= 8 && string(b[:8]) == "\x89PNG\r\n\x1a\n":
		return ".png"
	case len(b) >= 6 && (string(b[:6]) == "GIF87a" || string(b[:6]) == "GIF89a"):
		return ".gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return ".webp"
	case len(b) >= 12 && string(b[4:8]) == "ftyp":
		return ".mp4"
	case len(b) >= 3 && string(b[:3]) == "ID3":
		return ".mp3"
	}
	return ""
}

// MD5Hex 计算字节内容的 md5。
func MD5Hex(b []byte) string {
	sum := md5.Sum(b)
	return hex.EncodeToString(sum[:])
}

// FileExists 判断路径是否为已存在的普通文件。
func FileExists(p string) bool {
	info, err := os.Stat(p)
	return err == nil && !info.IsDir()
}

// CopyFile 复制文件（用于 owner 图片额外副本）。
func CopyFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Sync()
}

// Mask 遮蔽敏感串，用于日志输出。
func Mask(s string) string {
	if s == "" {
		return "(空)"
	}
	r := []rune(s)
	if len(r) <= 12 {
		return string(r[:2]) + "..."
	}
	return string(r[:6]) + "..." + string(r[len(r)-4:])
}
