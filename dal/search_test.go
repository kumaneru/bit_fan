package dal

import "testing"

// TestSearchChatContents 确认 FTS trigram、短词 LIKE 退化、昵称搜索与更新/删除同步。
func TestSearchChatContents(t *testing.T) {
	initTestDB(t)

	chats := []Chat{
		{ID: 1, RoomID: 1, OwnerCode: "o", Nickname: "Alice"},
		{ID: 2, RoomID: 2, OwnerCode: "o", Nickname: "小明"},
	}
	if err := SaveChats(chats, []ChatContent{
		{ID: 101, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "Hello world from bitfan", Type: "ChatText"},
		{ID: 102, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "你好，世界", Type: "ChatText"},
		{ID: 103, ChatID: 2, RoomID: 2, OwnerCode: "o", Body: "今天的天气很好", Type: "ChatText"},
		{ID: 104, ChatID: 2, RoomID: 2, OwnerCode: "o", Body: "100% done", Type: "ChatText"},
	}); err != nil {
		t.Fatalf("SaveChats: %v", err)
	}

	check := func(name, kw string, roomID int64, wantIDs ...int64) {
		t.Helper()
		hits, err := SearchChatContents(kw, roomID, 20)
		if err != nil {
			t.Fatalf("%s: SearchChatContents(%q): %v", name, kw, err)
		}
		got := map[int64]bool{}
		for _, h := range hits {
			got[h.ContentID] = true
		}
		if len(got) != len(wantIDs) {
			t.Fatalf("%s: hits = %+v, want IDs %v", name, hits, wantIDs)
		}
		for _, id := range wantIDs {
			if !got[id] {
				t.Fatalf("%s: missing content %d in %+v", name, id, hits)
			}
		}
	}

	check("FTS 英文正文", "world", 0, 101)
	check("FTS 中文 >=3 字", "天气很好", 0, 103)
	check("短词退回 LIKE", "你好", 0, 102)
	check("2 字中文退回 LIKE", "天气", 0, 103)
	check("FTS 昵称", "Alice", 0, 101, 102)
	check("短昵称退回 LIKE", "小明", 0, 103, 104)
	check("房间过滤命中", "world", 1, 101)
	check("房间过滤不串房", "world", 2)
	check("LIKE 通配符按字面匹配", "%", 0, 104)

	// 更新正文：旧词应搜不到，新词能搜到。
	if err := SaveChats(nil, []ChatContent{
		{ID: 101, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "Goodbye moon", Type: "ChatText"},
	}); err != nil {
		t.Fatalf("update content: %v", err)
	}
	check("更新后旧词失效", "world", 0)
	check("更新后新词命中", "Goodbye", 0, 101)

	// 更新昵称：chats 触发器同步索引。
	if err := SaveChats([]Chat{
		{ID: 1, RoomID: 1, OwnerCode: "o", Nickname: "Alicia"},
	}, nil); err != nil {
		t.Fatalf("update nickname: %v", err)
	}
	check("更新昵称后命中", "Alicia", 0, 101, 102)

	// 删除正文：索引同步删除。
	if err := DB().Where("id = ?", 103).Delete(&ChatContent{}).Error; err != nil {
		t.Fatalf("delete content: %v", err)
	}
	check("删除后不再命中", "天气很好", 0)
}
