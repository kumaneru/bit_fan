package dal

import (
	"path/filepath"
	"testing"
)

// TestBroadcastingArchiveColumns 确认新增的回放列能迁移出来并正确读写。
func TestBroadcastingArchiveColumns(t *testing.T) {
	dir := t.TempDir()
	if err := Init(filepath.Join(dir, "t.db")); err != nil {
		t.Fatalf("Init: %v", err)
	}
	defer func() {
		if err := Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	// AutoMigrate 必须补出新增列。
	for _, col := range []string{"archive_page_url", "archive_show_start", "archive_show_end"} {
		var cnt int64
		if err := db.Raw("SELECT COUNT(*) FROM pragma_table_info('broadcastings') WHERE name = ?", col).Scan(&cnt).Error; err != nil {
			t.Fatalf("查询列 %s 失败: %v", col, err)
		}
		if cnt != 1 {
			t.Fatalf("列 %s 未迁移出来, count=%d", col, cnt)
		}
	}

	row := &Broadcasting{
		ID:               1,
		URLToken:         "tok",
		Title:            "t",
		Status:           "successful",
		ArchiveStatus:    "success",
		ArchiveSrcURL:    "https://x/store/a.mp3?sig=1",
		ArchivePageURL:   "https://x/broadcastings/tok/broadcasting_archive",
		ArchiveShowStart: "2026-12-08T19:45:00.000+09:00",
		ArchiveShowEnd:   "2026-12-09T19:45:00.000+09:00",
	}
	if err := SaveBroadcasting(row); err != nil {
		t.Fatalf("SaveBroadcasting: %v", err)
	}
	got, err := GetBroadcasting(1)
	if err != nil {
		t.Fatalf("GetBroadcasting: %v", err)
	}
	if got.ArchivePageURL != row.ArchivePageURL {
		t.Errorf("ArchivePageURL = %q, want %q", got.ArchivePageURL, row.ArchivePageURL)
	}
	if got.ArchiveShowStart != row.ArchiveShowStart || got.ArchiveShowEnd != row.ArchiveShowEnd {
		t.Errorf("show 时间不对: %q / %q", got.ArchiveShowStart, got.ArchiveShowEnd)
	}
	if got.ArchiveSrcURL != row.ArchiveSrcURL {
		t.Errorf("ArchiveSrcURL = %q, want %q", got.ArchiveSrcURL, row.ArchiveSrcURL)
	}
}
