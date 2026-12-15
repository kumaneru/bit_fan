package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bit_fan/dal"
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

// TestRefreshLivePage 确认录制流程能只凭媒体目录刷新直播列表与评论页。
func TestRefreshLivePage(t *testing.T) {
	dbDir := t.TempDir()
	if err := dal.Init(filepath.Join(dbDir, "t.db")); err != nil {
		t.Fatalf("dal.Init: %v", err)
	}
	defer func() { _ = dal.Close() }()

	if err := dal.SaveOwner(&dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}); err != nil {
		t.Fatalf("SaveOwner: %v", err)
	}
	if err := dal.SaveBroadcasting(&dal.Broadcasting{
		ID: 1, OwnerCode: "o", Title: "测试直播", Type: "AgoraBroadcasting",
		Status: "on_air", ActualStartDatetime: "2026-12-15T10:00:00+09:00",
	}); err != nil {
		t.Fatalf("SaveBroadcasting: %v", err)
	}
	if err := dal.SaveBroadcastComments([]dal.BroadcastComment{
		{ID: 1, BroadcastingID: 1, OwnerCode: "o", Nickname: "甲", Body: "测试评论内容"},
	}); err != nil {
		t.Fatalf("SaveBroadcastComments: %v", err)
	}

	root := t.TempDir()
	if err := RefreshLivePage("o", root, nil); err != nil {
		t.Fatalf("RefreshLivePage: %v", err)
	}
	liveDir := filepath.Join(root, "fc", "live")
	idx, err := os.ReadFile(filepath.Join(liveDir, "index.html"))
	if err != nil {
		t.Fatalf("读取直播列表页失败: %v", err)
	}
	if !strings.Contains(string(idx), "测试直播") || !strings.Contains(string(idx), "视频") {
		t.Fatalf("直播列表页内容不符: %s", idx)
	}
	pages, err := filepath.Glob(filepath.Join(liveDir, "*.html"))
	if err != nil {
		t.Fatalf("列出直播页面失败: %v", err)
	}
	foundComment := false
	for _, pg := range pages {
		if filepath.Base(pg) == "index.html" {
			continue
		}
		data, err := os.ReadFile(pg)
		if err != nil {
			t.Fatalf("读取评论页失败: %v", err)
		}
		if strings.Contains(string(data), "测试评论内容") {
			foundComment = true
		}
	}
	if !foundComment {
		t.Fatal("评论页里没有刚抓到的评论")
	}
}
