package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bit_fan/dal"
)

// TestCleanNonOwnerChats 确认清理只删非 fc 主的聊天消息、内容与聊天媒体，不动 fc 主和其他来源。
func TestCleanNonOwnerChats(t *testing.T) {
	openTempDB(t)
	root := t.TempDir()
	nonFile := filepath.Join(root, "non.jpg")
	ownerFile := filepath.Join(root, "owner.jpg")
	articleFile := filepath.Join(root, "article.jpg")
	for _, p := range []string{nonFile, ownerFile, articleFile} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("写测试文件: %v", err)
		}
	}

	owner := &dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}
	if err := dal.SaveOwner(owner); err != nil {
		t.Fatalf("SaveOwner: %v", err)
	}
	room := &dal.ChatRoom{ID: 1, OwnerCode: "o", Name: "房间", DirName: "room"}
	if err := dal.SaveChatRoom(room); err != nil {
		t.Fatalf("SaveChatRoom: %v", err)
	}
	if err := dal.SaveChats([]dal.Chat{
		{ID: 1, RoomID: 1, OwnerCode: "o", Nickname: "普通成员", OwnerFlag: false, CreatedAt: "2026-12-15T10:00:00+09:00", CreatedUnix: 1},
		{ID: 2, RoomID: 1, OwnerCode: "o", Nickname: "fc 主", OwnerFlag: true, CreatedAt: "2026-12-15T10:05:00+09:00", CreatedUnix: 2},
	}, []dal.ChatContent{
		{ID: 10, ChatID: 1, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "普通发言", OwnerFlag: false, CreatedAt: "2026-12-15T10:00:00+09:00"},
		{ID: 11, ChatID: 2, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "fc 主发言", OwnerFlag: true, CreatedAt: "2026-12-15T10:05:00+09:00"},
	}); err != nil {
		t.Fatalf("SaveChats: %v", err)
	}
	medias := []dal.Media{
		{OwnerCode: "o", Source: "chat", SourceID: 10, Kind: "image", URLKey: "k10", SubDir: "chat_images", URL: "https://x/10", LocalPath: nonFile},
		{OwnerCode: "o", Source: "chat", SourceID: 11, Kind: "image", URLKey: "k11", SubDir: "chat_images", URL: "https://x/11", LocalPath: ownerFile},
		{OwnerCode: "o", Source: "article", SourceID: 10, Kind: "image", URLKey: "kart", SubDir: "body_images", URL: "https://x/art", LocalPath: articleFile},
	}
	for i := range medias {
		if err := dal.SaveMedia(&medias[i]); err != nil {
			t.Fatalf("SaveMedia: %v", err)
		}
	}

	chats, contents, media, err := CountNonOwnerChats()
	if err != nil {
		t.Fatalf("CountNonOwnerChats: %v", err)
	}
	if chats != 1 || contents != 1 || media != 1 {
		t.Fatalf("统计不对: chats=%d contents=%d media=%d", chats, contents, media)
	}

	res, err := CleanNonOwnerChats(nil)
	if err != nil {
		t.Fatalf("CleanNonOwnerChats: %v", err)
	}
	if res.Chats != 1 || res.Contents != 1 || res.Media != 1 || res.RemovedFiles != 1 || res.FileErrors != 0 {
		t.Fatalf("清理统计不对: %+v", res)
	}
	if _, err := os.Stat(nonFile); !os.IsNotExist(err) {
		t.Fatalf("非 fc 主媒体文件应已删除: %v", err)
	}
	for _, p := range []string{ownerFile, articleFile} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("不应删除 %s: %v", p, err)
		}
	}

	var chatRows []dal.Chat
	if err := dal.DB().Find(&chatRows).Error; err != nil {
		t.Fatalf("查询 chats: %v", err)
	}
	if len(chatRows) != 1 || chatRows[0].ID != 2 || !chatRows[0].OwnerFlag {
		t.Fatalf("应保留 fc 主消息: %+v", chatRows)
	}
	var contentRows []dal.ChatContent
	if err := dal.DB().Find(&contentRows).Error; err != nil {
		t.Fatalf("查询 chat_contents: %v", err)
	}
	if len(contentRows) != 1 || contentRows[0].ID != 11 || !contentRows[0].OwnerFlag {
		t.Fatalf("应保留 fc 主内容: %+v", contentRows)
	}
	var mediaRows []dal.Media
	if err := dal.DB().Find(&mediaRows).Error; err != nil {
		t.Fatalf("查询 media: %v", err)
	}
	if len(mediaRows) != 2 {
		t.Fatalf("应保留 fc 主媒体与記事媒体共 2 条，得到 %d: %+v", len(mediaRows), mediaRows)
	}
	if n := dal.CountContents(1); n != 1 {
		t.Fatalf("清理后房间统计应剩 1 条，得到 %d", n)
	}
	if hits, err := dal.SearchChatContents("普通发言", 0, 10); err != nil || len(hits) != 0 {
		t.Fatalf("清理后搜索不应命中普通成员发言: hits=%v err=%v", hits, err)
	}
	if hits, err := dal.SearchChatContents("fc 主发言", 0, 10); err != nil || len(hits) != 1 {
		t.Fatalf("清理后搜索应保留 fc 主发言: hits=%v err=%v", hits, err)
	}
	if mn, mx, err := dal.ContentIDRange(1); err != nil || mn != 11 || mx != 11 {
		t.Fatalf("清理后房间范围应为 11~11，得到 %d~%d err=%v", mn, mx, err)
	}

	if chats, contents, media, err := CountNonOwnerChats(); err != nil || chats != 0 || contents != 0 || media != 0 {
		t.Fatalf("清理后统计应为 0: %d/%d/%d err=%v", chats, contents, media, err)
	}

	// 清理后刷新页面：页面里不应再出现普通成员的消息。
	if err := RefreshChatPages(root, nil); err != nil {
		t.Fatalf("RefreshChatPages: %v", err)
	}
	page, err := os.ReadFile(filepath.Join(root, "fc", "chatrooms", "room", "index.html"))
	if err != nil {
		t.Fatalf("读取刷新后的聊天页: %v", err)
	}
	if strings.Contains(string(page), "普通发言") || !strings.Contains(string(page), "fc 主发言") {
		t.Fatalf("刷新后的聊天页内容不对: %s", page)
	}

	// 再次清理应为空操作。
	res2, err := CleanNonOwnerChats(nil)
	if err != nil {
		t.Fatalf("第二次 CleanNonOwnerChats: %v", err)
	}
	if res2.Chats != 0 || res2.Contents != 0 || res2.Media != 0 || res2.RemovedFiles != 0 {
		t.Fatalf("第二次清理应无操作: %+v", res2)
	}
}
