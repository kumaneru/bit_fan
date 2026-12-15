package dal

import (
	"path/filepath"
	"testing"
)

// TestFailedChatMediaDue 确认失败重试查询只返回「本房间 + chat + 未成功 + 已到期」的记录。
func TestFailedChatMediaDue(t *testing.T) {
	dir := t.TempDir()
	if err := Init(filepath.Join(dir, "t.db")); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() { _ = Close() }()

	if err := SaveChats(nil, []ChatContent{
		{ID: 100, ChatID: 1, RoomID: 1, OwnerCode: "o"},
		{ID: 101, ChatID: 1, RoomID: 1, OwnerCode: "o"},
		{ID: 200, ChatID: 2, RoomID: 2, OwnerCode: "o"},
	}); err != nil {
		t.Fatalf("SaveChats: %v", err)
	}
	now := Now()
	rows := []Media{
		// 到期失败的聊天媒体（应返回）
		{OwnerCode: "o", Source: "chat", SourceID: 100, Kind: "image", URLKey: "k1", SubDir: "s", URL: "https://x/1", Error: "boom", Attempts: 1, NextTry: now - 10},
		// 还没到重试时间
		{OwnerCode: "o", Source: "chat", SourceID: 101, Kind: "image", URLKey: "k2", SubDir: "s", URL: "https://x/2", Error: "boom", Attempts: 1, NextTry: now + 100},
		// 已成功（有 local_path、无 error）
		{OwnerCode: "o", Source: "chat", SourceID: 101, Kind: "image", URLKey: "k3", SubDir: "s", URL: "https://x/3", LocalPath: "/tmp/a.jpg", NextTry: now - 10},
		// 别的房间
		{OwnerCode: "o", Source: "chat", SourceID: 200, Kind: "image", URLKey: "k4", SubDir: "s", URL: "https://x/4", Error: "boom", NextTry: now - 10},
		// 非聊天来源
		{OwnerCode: "o", Source: "article", SourceID: 100, Kind: "image", URLKey: "k5", SubDir: "s", URL: "https://x/5", Error: "boom", NextTry: now - 10},
	}
	for i := range rows {
		if err := SaveMedia(&rows[i]); err != nil {
			t.Fatalf("SaveMedia: %v", err)
		}
	}

	got, err := FailedChatMediaDue(1, now, 10)
	if err != nil {
		t.Fatalf("FailedChatMediaDue: %v", err)
	}
	if len(got) != 1 || got[0].URLKey != "k1" {
		t.Fatalf("应只返回到期失败的聊天媒体 k1，得到 %+v", got)
	}
}
