package dal

import (
	"path/filepath"
	"testing"
)

func initTestDB(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	if err := Init(filepath.Join(dir, "t.db")); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(func() { _ = Close() })
}

// TestStatsTriggers 确认 room_stats / broadcast_stats 随增删改增量维护。
func TestStatsTriggers(t *testing.T) {
	initTestDB(t)

	if err := SaveChats(nil, []ChatContent{
		{ID: 10, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "a"},
		{ID: 30, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "b"},
		{ID: 20, ChatID: 2, RoomID: 2, OwnerCode: "o", Body: "c"},
	}); err != nil {
		t.Fatalf("SaveChats: %v", err)
	}
	if n := CountContents(1); n != 2 {
		t.Fatalf("room1 count = %d, want 2", n)
	}
	if min, max, err := ContentIDRange(1); err != nil || min != 10 || max != 30 {
		t.Fatalf("room1 range = %d..%d err=%v, want 10..30", min, max, err)
	}
	if min, max, _ := ContentIDRange(2); min != 20 || max != 20 {
		t.Fatalf("room2 range = %d..%d, want 20..20", min, max)
	}
	if n := CountContents(999); n != 0 {
		t.Fatalf("empty room count = %d, want 0", n)
	}

	// 同房间 upsert 更新正文：条数与范围不变。
	if err := SaveChats(nil, []ChatContent{
		{ID: 10, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "a-updated"},
	}); err != nil {
		t.Fatalf("SaveChats update: %v", err)
	}
	if n := CountContents(1); n != 2 {
		t.Fatalf("after update room1 count = %d, want 2", n)
	}
	if min, max, _ := ContentIDRange(1); min != 10 || max != 30 {
		t.Fatalf("after update room1 range = %d..%d, want 10..30", min, max)
	}

	// 把 content 20 从 room2 挪到 room1：两边的统计都要跟着变。
	if err := SaveChats(nil, []ChatContent{
		{ID: 20, ChatID: 1, RoomID: 1, OwnerCode: "o", Body: "c"},
	}); err != nil {
		t.Fatalf("SaveChats move: %v", err)
	}
	if n := CountContents(2); n != 0 {
		t.Fatalf("room2 count after move = %d, want 0", n)
	}
	if min, max, _ := ContentIDRange(2); min != 0 || max != 0 {
		t.Fatalf("room2 range after move = %d..%d, want 0..0", min, max)
	}
	if n := CountContents(1); n != 3 {
		t.Fatalf("room1 count after move = %d, want 3", n)
	}

	// 删除最大 id 后范围回退。
	if err := DB().Where("id = ?", 30).Delete(&ChatContent{}).Error; err != nil {
		t.Fatalf("delete content: %v", err)
	}
	if n := CountContents(1); n != 2 {
		t.Fatalf("room1 count after delete = %d, want 2", n)
	}
	if min, max, _ := ContentIDRange(1); min != 10 || max != 20 {
		t.Fatalf("room1 range after delete = %d..%d, want 10..20", min, max)
	}

	if err := SaveBroadcastComments([]BroadcastComment{
		{ID: 1, BroadcastingID: 100, OwnerCode: "o", Amount: 0, IsTip: false},
		{ID: 2, BroadcastingID: 100, OwnerCode: "o", Amount: 500, IsTip: true},
		{ID: 3, BroadcastingID: 200, OwnerCode: "o", Amount: 160, IsTip: true},
	}); err != nil {
		t.Fatalf("SaveBroadcastComments: %v", err)
	}
	if c, tips, amt, err := BroadcastCommentStats(100); err != nil || c != 2 || tips != 1 || amt != 500 {
		t.Fatalf("broadcast 100 stats = %d/%d/%d err=%v, want 2/1/500", c, tips, amt, err)
	}

	// 同 id upsert 改打赏金额：总额按差值更新。
	if err := SaveBroadcastComments([]BroadcastComment{
		{ID: 2, BroadcastingID: 100, OwnerCode: "o", Amount: 800, IsTip: true},
	}); err != nil {
		t.Fatalf("SaveBroadcastComments update: %v", err)
	}
	if c, tips, amt, _ := BroadcastCommentStats(100); c != 2 || tips != 1 || amt != 800 {
		t.Fatalf("broadcast 100 stats after update = %d/%d/%d, want 2/1/800", c, tips, amt)
	}

	if err := DB().Where("id = ?", 1).Delete(&BroadcastComment{}).Error; err != nil {
		t.Fatalf("delete comment: %v", err)
	}
	if c, tips, amt, _ := BroadcastCommentStats(100); c != 1 || tips != 1 || amt != 800 {
		t.Fatalf("broadcast 100 stats after delete = %d/%d/%d, want 1/1/800", c, tips, amt)
	}
	if c, tips, amt, _ := BroadcastCommentStats(999); c != 0 || tips != 0 || amt != 0 {
		t.Fatalf("empty broadcast stats = %d/%d/%d, want 0/0/0", c, tips, amt)
	}
}

// TestStatsBackfillLegacyDB 模拟老库首次升级：没有统计表/触发器/标记，
// Init 后应自动回填出与源表一致的统计，且后续增删继续增量维护。
func TestStatsBackfillLegacyDB(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "legacy.db")
	if err := Init(path); err != nil {
		t.Fatalf("Init: %v", err)
	}
	kinds := []string{"room_stats", "broadcast_stats", "schema_meta"}
	for _, k := range kinds {
		if err := DB().Exec("DROP TABLE IF EXISTS " + k).Error; err != nil {
			t.Fatalf("drop %s: %v", k, err)
		}
	}
	triggers := []string{
		"trg_room_stats_insert", "trg_room_stats_delete", "trg_room_stats_update",
		"trg_broadcast_stats_insert", "trg_broadcast_stats_delete", "trg_broadcast_stats_update",
	}
	for _, name := range triggers {
		if err := DB().Exec("DROP TRIGGER IF EXISTS " + name).Error; err != nil {
			t.Fatalf("drop trigger %s: %v", name, err)
		}
	}
	// 绕过触发器直接插入源数据，模拟升级前的库。
	if err := DB().Exec(`INSERT INTO chat_contents(id, chat_id, room_id, owner_code, body)
		VALUES (1, 1, 7, 'o', 'old'), (2, 1, 7, 'o', 'old2')`).Error; err != nil {
		t.Fatalf("insert legacy contents: %v", err)
	}
	if err := DB().Exec(`INSERT INTO broadcast_comments(id, broadcasting_id, owner_code, is_tip, amount)
		VALUES (1, 50, 'o', 1, 120), (2, 50, 'o', 0, 0)`).Error; err != nil {
		t.Fatalf("insert legacy comments: %v", err)
	}
	if err := Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := Init(path); err != nil {
		t.Fatalf("re-Init: %v", err)
	}
	defer func() { _ = Close() }()

	if n := CountContents(7); n != 2 {
		t.Fatalf("backfilled room count = %d, want 2", n)
	}
	if min, max, _ := ContentIDRange(7); min != 1 || max != 2 {
		t.Fatalf("backfilled range = %d..%d, want 1..2", min, max)
	}
	if c, tips, amt, _ := BroadcastCommentStats(50); c != 2 || tips != 1 || amt != 120 {
		t.Fatalf("backfilled broadcast stats = %d/%d/%d, want 2/1/120", c, tips, amt)
	}
	if err := SaveChats(nil, []ChatContent{{ID: 3, ChatID: 1, RoomID: 7, OwnerCode: "o", Body: "new"}}); err != nil {
		t.Fatalf("SaveChats after backfill: %v", err)
	}
	if min, max, _ := ContentIDRange(7); min != 1 || max != 3 {
		t.Fatalf("range after new content = %d..%d, want 1..3", min, max)
	}
}
