package service

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bit_fan/config"
	"bit_fan/dal"
)

// TestCleanNonOwnerChats 确认清理只删其他成员的聊天消息、内容与聊天媒体，不动 fc 主、本人和其他来源。
func TestCleanNonOwnerChats(t *testing.T) {
	openTempDB(t)
	oldUID := config.Sess.UserID
	config.Sess.UserID = "4"
	t.Cleanup(func() { config.Sess.UserID = oldUID })
	root := t.TempDir()
	nonFile := filepath.Join(root, "non.jpg")
	ownerFile := filepath.Join(root, "owner.jpg")
	ownFile := filepath.Join(root, "own.jpg")
	selfIDFile := filepath.Join(root, "self_id.jpg")
	articleFile := filepath.Join(root, "article.jpg")
	for _, p := range []string{nonFile, ownerFile, ownFile, selfIDFile, articleFile} {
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
		{ID: 3, RoomID: 1, OwnerCode: "o", Nickname: "自己", OwnerFlag: false, OwnFlag: true, UserID: 3, CreatedAt: "2026-12-15T10:06:00+09:00", CreatedUnix: 3},
		{ID: 4, RoomID: 1, OwnerCode: "o", Nickname: "自己(按用户ID)", OwnerFlag: false, OwnFlag: false, UserID: 4, CreatedAt: "2026-12-15T10:07:00+09:00", CreatedUnix: 4},
	}, []dal.ChatContent{
		{ID: 10, ChatID: 1, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "普通发言", OwnerFlag: false, CreatedAt: "2026-12-15T10:00:00+09:00"},
		{ID: 11, ChatID: 2, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "fc 主发言", OwnerFlag: true, CreatedAt: "2026-12-15T10:05:00+09:00"},
		{ID: 12, ChatID: 3, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "自己发言", OwnerFlag: false, CreatedAt: "2026-12-15T10:06:00+09:00"},
		{ID: 13, ChatID: 4, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "用户ID匹配发言", OwnerFlag: false, CreatedAt: "2026-12-15T10:07:00+09:00"},
	}); err != nil {
		t.Fatalf("SaveChats: %v", err)
	}
	medias := []dal.Media{
		{OwnerCode: "o", Source: "chat", SourceID: 10, Kind: "image", URLKey: "k10", SubDir: "chat_images", URL: "https://x/10", LocalPath: nonFile},
		{OwnerCode: "o", Source: "chat", SourceID: 11, Kind: "image", URLKey: "k11", SubDir: "chat_images", URL: "https://x/11", LocalPath: ownerFile},
		{OwnerCode: "o", Source: "chat", SourceID: 12, Kind: "image", URLKey: "k12", SubDir: "chat_images", URL: "https://x/12", LocalPath: ownFile},
		{OwnerCode: "o", Source: "chat", SourceID: 13, Kind: "image", URLKey: "k13", SubDir: "chat_images", URL: "https://x/13", LocalPath: selfIDFile},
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
		t.Fatalf("其他成员媒体文件应已删除: %v", err)
	}
	for _, p := range []string{ownerFile, ownFile, selfIDFile, articleFile} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("不应删除 %s: %v", p, err)
		}
	}

	var chatRows []dal.Chat
	if err := dal.DB().Find(&chatRows).Error; err != nil {
		t.Fatalf("查询 chats: %v", err)
	}
	if len(chatRows) != 3 {
		t.Fatalf("应保留 fc 主与 2 条本人消息共 3 条: %+v", chatRows)
	}
	keptChats := map[int64]bool{2: true, 3: true, 4: true}
	for _, ch := range chatRows {
		if !keptChats[ch.ID] {
			t.Fatalf("不应保留其他成员消息: %+v", ch)
		}
	}
	var contentRows []dal.ChatContent
	if err := dal.DB().Find(&contentRows).Error; err != nil {
		t.Fatalf("查询 chat_contents: %v", err)
	}
	if len(contentRows) != 3 {
		t.Fatalf("应保留 fc 主与本人内容共 3 条: %+v", contentRows)
	}
	keptContents := map[int64]bool{11: true, 12: true, 13: true}
	for _, cc := range contentRows {
		if !keptContents[cc.ID] {
			t.Fatalf("不应保留其他成员内容: %+v", cc)
		}
	}
	var mediaRows []dal.Media
	if err := dal.DB().Find(&mediaRows).Error; err != nil {
		t.Fatalf("查询 media: %v", err)
	}
	if len(mediaRows) != 4 {
		t.Fatalf("应保留 fc 主/本人媒体与記事媒体共 4 条，得到 %d: %+v", len(mediaRows), mediaRows)
	}
	if n := dal.CountContents(1); n != 3 {
		t.Fatalf("清理后房间统计应剩 3 条，得到 %d", n)
	}
	if hits, err := dal.SearchChatContents("普通发言", 0, 10); err != nil || len(hits) != 0 {
		t.Fatalf("清理后搜索不应命中普通成员发言: hits=%v err=%v", hits, err)
	}
	for _, kw := range []string{"fc 主发言", "自己发言", "用户ID匹配发言"} {
		if hits, err := dal.SearchChatContents(kw, 0, 10); err != nil || len(hits) != 1 {
			t.Fatalf("清理后搜索应保留 %s: hits=%v err=%v", kw, hits, err)
		}
	}
	if mn, mx, err := dal.ContentIDRange(1); err != nil || mn != 11 || mx != 13 {
		t.Fatalf("清理后房间范围应为 11~13，得到 %d~%d err=%v", mn, mx, err)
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
	if strings.Contains(string(page), "普通发言") || !strings.Contains(string(page), "fc 主发言") ||
		!strings.Contains(string(page), "自己发言") || !strings.Contains(string(page), "用户ID匹配发言") {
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
