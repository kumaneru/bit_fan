package service

import (
	"path/filepath"
	"testing"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
)

func openTempDB(t *testing.T) {
	t.Helper()
	if err := dal.Init(filepath.Join(t.TempDir(), "test.db")); err != nil {
		t.Fatalf("dal.Init: %v", err)
	}
	t.Cleanup(func() { _ = dal.Close() })
}

func testChats() []bitfan.Chat {
	return []bitfan.Chat{
		{
			ID: 100, OwnerFlag: false, CreatedAt: "2026-12-15T10:00:00+09:00",
			User:         bitfan.ChatUser{ID: 2, Nickname: "普通成员"},
			ChatContents: []bitfan.ChatContent{{ID: 1000, Type: "ChatMessage", Body: "普通发言", CreatedAt: "2026-12-15T10:00:00+09:00"}},
		},
		{
			ID: 105, OwnerFlag: true, CreatedAt: "2026-12-15T10:05:00+09:00",
			User:         bitfan.ChatUser{ID: 1, Nickname: "fc 主"},
			ChatContents: []bitfan.ChatContent{{ID: 1050, Type: "ChatMessage", Body: "fc 主发言", CreatedAt: "2026-12-15T10:05:00+09:00"}},
		},
	}
}

// TestPersistChatsOwnerOnly 确认 owner_only 只落库 fc 主的发言，但翻页范围仍覆盖整页。
func TestPersistChatsOwnerOnly(t *testing.T) {
	openTempDB(t)
	on := true
	config.ApplyOverrides(config.Overrides{OwnerOnly: &on})
	t.Cleanup(func() { config.ApplyOverrides(config.Overrides{}) })

	owner := &dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}
	room := &dal.ChatRoom{ID: 1, OwnerCode: "o", Name: "房间"}
	s := &Syncer{}

	res, err := s.persistChats(owner, room, testChats())
	if err != nil {
		t.Fatalf("persistChats: %v", err)
	}
	if res.NewContents != 1 {
		t.Fatalf("只应新增 1 条 fc 主内容，得到 %d", res.NewContents)
	}
	if res.MinID != 1000 || res.MaxID != 1050 || res.MinChatID != 100 || res.MaxChatID != 105 {
		t.Fatalf("翻页范围应覆盖整页所有消息: %+v", res)
	}
	if n := dal.CountContents(room.ID); n != 1 {
		t.Fatalf("chat_contents 应只有 1 条，得到 %d", n)
	}
	var contents []dal.ChatContent
	if err := dal.DB().Where("room_id = ?", room.ID).Find(&contents).Error; err != nil {
		t.Fatalf("查询内容: %v", err)
	}
	if len(contents) != 1 || contents[0].ID != 1050 || !contents[0].OwnerFlag {
		t.Fatalf("落库内容不对: %+v", contents)
	}
	var chats []dal.Chat
	if err := dal.DB().Where("room_id = ?", room.ID).Find(&chats).Error; err != nil {
		t.Fatalf("查询消息: %v", err)
	}
	if len(chats) != 1 || chats[0].ID != 105 || !chats[0].OwnerFlag {
		t.Fatalf("落库消息不对: %+v", chats)
	}

	res2, err := s.persistChats(owner, room, testChats())
	if err != nil {
		t.Fatalf("第二次 persistChats: %v", err)
	}
	if res2.NewContents != 0 {
		t.Fatalf("重复同步不应再计新增，得到 %d", res2.NewContents)
	}
}

// TestPersistChatsAllMembers 确认关闭开关后恢复保存所有成员。
func TestPersistChatsAllMembers(t *testing.T) {
	openTempDB(t)
	off := false
	config.ApplyOverrides(config.Overrides{OwnerOnly: &off})
	t.Cleanup(func() { config.ApplyOverrides(config.Overrides{}) })

	owner := &dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}
	room := &dal.ChatRoom{ID: 1, OwnerCode: "o", Name: "房间"}
	s := &Syncer{}

	res, err := s.persistChats(owner, room, testChats())
	if err != nil {
		t.Fatalf("persistChats: %v", err)
	}
	if res.NewContents != 2 {
		t.Fatalf("关闭 owner_only 应新增 2 条，得到 %d", res.NewContents)
	}
	if n := dal.CountContents(room.ID); n != 2 {
		t.Fatalf("chat_contents 应有 2 条，得到 %d", n)
	}
	var chats []dal.Chat
	if err := dal.DB().Where("room_id = ?", room.ID).Find(&chats).Error; err != nil {
		t.Fatalf("查询消息: %v", err)
	}
	if len(chats) != 2 {
		t.Fatalf("chats 应有 2 条，得到 %d", len(chats))
	}
}
