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
		{
			ID: 110, OwnFlag: true, CreatedAt: "2026-12-15T10:06:00+09:00",
			User:         bitfan.ChatUser{ID: 99, Nickname: "自己"},
			ChatContents: []bitfan.ChatContent{{ID: 1100, Type: "ChatMessage", Body: "自己发言(own_flag)", CreatedAt: "2026-12-15T10:06:00+09:00"}},
		},
		{
			ID: 115, OwnFlag: false, CreatedAt: "2026-12-15T10:07:00+09:00",
			User:         bitfan.ChatUser{ID: 209, Nickname: "自己(按用户ID)"},
			ChatContents: []bitfan.ChatContent{{ID: 1150, Type: "ChatMessage", Body: "自己发言(user_id)", CreatedAt: "2026-12-15T10:07:00+09:00"}},
		},
	}
}

func withSelfUserID(t *testing.T, id string) {
	t.Helper()
	old := config.Sess.UserID
	config.Sess.UserID = id
	t.Cleanup(func() { config.Sess.UserID = old })
}

// TestPersistChatsOwnerOnly 确认 owner_only 保留 fc 主与自己的发言（own_flag 或 user_id 命中），翻页范围仍覆盖整页。
func TestPersistChatsOwnerOnly(t *testing.T) {
	openTempDB(t)
	on := true
	config.ApplyOverrides(config.Overrides{OwnerOnly: &on})
	t.Cleanup(func() { config.ApplyOverrides(config.Overrides{}) })
	withSelfUserID(t, "209")

	owner := &dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}
	room := &dal.ChatRoom{ID: 1, OwnerCode: "o", Name: "房间"}
	s := &Syncer{}

	res, err := s.persistChats(owner, room, testChats())
	if err != nil {
		t.Fatalf("persistChats: %v", err)
	}
	if res.NewContents != 3 {
		t.Fatalf("应新增 fc 主 + 2 条本人内容共 3 条，得到 %d", res.NewContents)
	}
	if res.NewOwnerContents != 1 {
		t.Fatalf("应记录 fc 主新发言 1 条，得到 %d", res.NewOwnerContents)
	}
	if res.MinID != 1000 || res.MaxID != 1150 || res.MinChatID != 100 || res.MaxChatID != 115 {
		t.Fatalf("翻页范围应覆盖整页所有消息: %+v", res)
	}
	if n := dal.CountContents(room.ID); n != 3 {
		t.Fatalf("chat_contents 应有 3 条，得到 %d", n)
	}
	wantContents := map[int64]bool{1050: true, 1100: true, 1150: true}
	var contents []dal.ChatContent
	if err := dal.DB().Where("room_id = ?", room.ID).Find(&contents).Error; err != nil {
		t.Fatalf("查询内容: %v", err)
	}
	if len(contents) != len(wantContents) {
		t.Fatalf("落库内容数量不对: %+v", contents)
	}
	for _, cc := range contents {
		if !wantContents[cc.ID] {
			t.Fatalf("不应落库普通成员内容: %+v", cc)
		}
	}
	wantChats := map[int64]bool{105: true, 110: true, 115: true}
	var chats []dal.Chat
	if err := dal.DB().Where("room_id = ?", room.ID).Find(&chats).Error; err != nil {
		t.Fatalf("查询消息: %v", err)
	}
	if len(chats) != len(wantChats) {
		t.Fatalf("落库消息数量不对: %+v", chats)
	}
	for _, ch := range chats {
		if !wantChats[ch.ID] {
			t.Fatalf("不应落库普通成员消息: %+v", ch)
		}
	}

	res2, err := s.persistChats(owner, room, testChats())
	if err != nil {
		t.Fatalf("第二次 persistChats: %v", err)
	}
	if res2.NewContents != 0 || res2.NewOwnerContents != 0 {
		t.Fatalf("重复同步不应再计新增，得到 contents=%d owner=%d", res2.NewContents, res2.NewOwnerContents)
	}
}

// TestPersistChatsAllMembers 确认关闭开关后恢复保存所有成员。
func TestPersistChatsAllMembers(t *testing.T) {
	openTempDB(t)
	off := false
	config.ApplyOverrides(config.Overrides{OwnerOnly: &off})
	t.Cleanup(func() { config.ApplyOverrides(config.Overrides{}) })
	withSelfUserID(t, "209")

	owner := &dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}
	room := &dal.ChatRoom{ID: 1, OwnerCode: "o", Name: "房间"}
	s := &Syncer{}

	res, err := s.persistChats(owner, room, testChats())
	if err != nil {
		t.Fatalf("persistChats: %v", err)
	}
	if res.NewContents != 4 {
		t.Fatalf("关闭 owner_only 应新增 4 条，得到 %d", res.NewContents)
	}
	if res.NewOwnerContents != 1 {
		t.Fatalf("应记录 fc 主新发言 1 条，得到 %d", res.NewOwnerContents)
	}
	if n := dal.CountContents(room.ID); n != 4 {
		t.Fatalf("chat_contents 应有 4 条，得到 %d", n)
	}
	var chats []dal.Chat
	if err := dal.DB().Where("room_id = ?", room.ID).Find(&chats).Error; err != nil {
		t.Fatalf("查询消息: %v", err)
	}
	if len(chats) != 4 {
		t.Fatalf("chats 应有 4 条，得到 %d", len(chats))
	}
}
