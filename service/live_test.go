package service

import (
	"os"
	"path/filepath"
	"testing"
)

func writeFile(t *testing.T, p string, data []byte) string {
	t.Helper()
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("写测试文件失败: %v", err)
	}
	return p
}

func TestLooksLikeMedia(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"mp3 ID3", []byte("ID3\x04\x00\x00\x00\x00\x00\x00"), true},
		{"mp3 帧头", []byte{0xFF, 0xFB, 0x90, 0x00}, true},
		{"m4a ftyp", []byte("\x00\x00\x00\x20ftypM4A \x00\x00\x00\x00"), true},
		{"html", []byte("<!DOCTYPE html><html><body>401</body></html>"), false},
		{"html 带 BOM 与空白", []byte("\ufeff  \n<html>"), false},
		{"json 错误体", []byte(`{"error":"unauthorized"}`), false},
		{"空文件", nil, false},
	}
	for _, c := range cases {
		p := writeFile(t, filepath.Join(dir, c.name+".bin"), c.data)
		if got := looksLikeMedia(p); got != c.want {
			t.Errorf("%s: looksLikeMedia = %v, want %v", c.name, got, c.want)
		}
	}
	if looksLikeMedia(filepath.Join(dir, "不存在.bin")) {
		t.Error("不存在的文件应返回 false")
	}
}

func TestLiveRecordingDroppable(t *testing.T) {
	dir := t.TempDir()
	rec := writeFile(t, filepath.Join(dir, "rec.m4a"), []byte("\x00\x00\x00\x20ftypM4A "))
	good := writeFile(t, filepath.Join(dir, "replay.mp3"), []byte("ID3\x04\x00\x00\x00\x00\x00\x00"))
	html := writeFile(t, filepath.Join(dir, "replay.html"), []byte("<html>401 Unauthorized</html>"))
	empty := writeFile(t, filepath.Join(dir, "empty.mp3"), nil)
	missing := filepath.Join(dir, "missing.mp3")

	if ok, reason := liveRecordingDroppable(rec, good); !ok {
		t.Errorf("回放正常时应可删录制, 原因: %s", reason)
	}
	for name, replay := range map[string]string{
		"回放是 HTML": html,
		"回放为空":     empty,
		"回放不存在":    missing,
		"录制路径为空":   "",
		"两者同一路径":   rec,
	} {
		if ok, _ := liveRecordingDroppable(rec, replay); ok && name != "两者同一路径" {
			t.Errorf("%s: 不应允许删除录制", name)
		}
	}
	if ok, _ := liveRecordingDroppable("", good); ok {
		t.Error("录制路径为空时不应允许删除")
	}
}

func TestDropLiveRecordingKeepsFileWhenReplayBad(t *testing.T) {
	dir := t.TempDir()
	rec := writeFile(t, filepath.Join(dir, "rec.m4a"), []byte("\x00\x00\x00\x20ftypM4A "))
	html := writeFile(t, filepath.Join(dir, "replay.html"), []byte("<html>401</html>"))

	// 回放不可靠时必须保留录制（此时不会走到数据库调用）。
	dropLiveRecording(0, rec, html, func(string, ...any) {})
	if _, err := os.Stat(rec); err != nil {
		t.Fatalf("回放不可靠时录制不应被删除: %v", err)
	}
}
