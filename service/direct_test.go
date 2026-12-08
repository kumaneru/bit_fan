package service

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMediaKeyIgnoresPresignedQuery(t *testing.T) {
	a := "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/abc.mp3?X-Amz-Date=20261208T104625Z&X-Amz-Signature=aaa"
	b := "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/abc.mp3?X-Amz-Date=20261208T105627Z&X-Amz-Signature=bbb"
	if MediaKey(a) != MediaKey(b) {
		t.Fatalf("预签名不同不应导致 key 不同: %q vs %q", MediaKey(a), MediaKey(b))
	}
	if got, want := MediaKey(a), "/store/abc.mp3"; got != want {
		t.Fatalf("MediaKey = %q, want %q", got, want)
	}
}

func TestMediaIndexDedupe(t *testing.T) {
	dir := t.TempDir()
	key := "/store/abc.mp3"

	if _, _, ok := findDownloaded(dir, key); ok {
		t.Fatal("空目录不应命中")
	}

	f := filepath.Join(dir, "20261208_181005_title.mp3")
	if err := os.WriteFile(f, make([]byte, 128), 0o644); err != nil {
		t.Fatal(err)
	}
	registerDownloaded(dir, key, f, 128)

	p, n, ok := findDownloaded(dir, key)
	if !ok || p != f || n != 128 {
		t.Fatalf("命中结果不对: ok=%v p=%q n=%d", ok, p, n)
	}

	// 文件被删或大小变了都要视为未命中，避免拿半截文件当完整回放。
	if err := os.WriteFile(f, make([]byte, 64), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := findDownloaded(dir, key); ok {
		t.Fatal("大小不一致时不应命中")
	}
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := findDownloaded(dir, key); ok {
		t.Fatal("文件不存在时不应命中")
	}
}

func TestExtractArchiveMediaURL(t *testing.T) {
	// 实测：回放页里 <audio src=...> 没有引号，且 & 被转义成 &amp;。
	page := `<div><audio id="audipPlayer" src=https://example.com/store/a.mp3?X-Amz-Date=1&amp;X-Amz-Expires=86400 controls></audio></div>`
	got := extractArchiveMediaURL(page)
	want := "https://example.com/store/a.mp3?X-Amz-Date=1&X-Amz-Expires=86400"
	if got != want {
		t.Fatalf("extractArchiveMediaURL = %q, want %q", got, want)
	}

	// 直播页上的 data-archive-audio-url
	page2 := `<div data-archive-active="1" data-archive-audio-url="https://example.com/store/b.mp3?a=1&amp;b=2"></div>`
	if got := extractArchiveMediaURL(page2); got != "https://example.com/store/b.mp3?a=1&b=2" {
		t.Fatalf("data-archive-audio-url 解析不对: %q", got)
	}

	if got := extractArchiveMediaURL(`<div>no media here</div>`); got != "" {
		t.Fatalf("没有媒体时应返回空串, got %q", got)
	}
}

func TestArchiveExt(t *testing.T) {
	cases := map[string]string{
		"https://x/store/a.mp3?sig=1":    ".mp3",
		"https://x/store/a.mp4":          ".mp4",
		"https://x/broadcasting_archive": ".bin",
	}
	for in, want := range cases {
		if got := archiveExt(in); got != want {
			t.Errorf("archiveExt(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRedactQuery(t *testing.T) {
	in := "https://x/store/a.mp3?X-Amz-Signature=deadbeef"
	got := redactQuery(in)
	if got == in {
		t.Fatal("应去掉查询串")
	}
	if want := "https://x/store/a.mp3?<签名已省略>"; got != want {
		t.Fatalf("redactQuery = %q, want %q", got, want)
	}
}
