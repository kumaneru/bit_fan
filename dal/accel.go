package dal

import (
	"errors"

	"gorm.io/gorm"
)

// 本文件是 SQLite 侧的增量统计加速：
// room_stats / broadcast_stats 由触发器维护，替代反复的 COUNT/SUM 全表聚合。
const statMarkerKey = "stats_v1"

// initStatsAcceleration 在 AutoMigrate 之后建立统计表与触发器。
// 老库首次升级时会自动回填一次已有数据，不清空任何归档内容。
func initStatsAcceleration() error {
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS schema_meta (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`).Error; err != nil {
		return err
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS room_stats (
		room_id INTEGER PRIMARY KEY,
		content_count INTEGER NOT NULL DEFAULT 0,
		min_content_id INTEGER NOT NULL DEFAULT 0,
		max_content_id INTEGER NOT NULL DEFAULT 0
	)`).Error; err != nil {
		return err
	}
	if err := db.Exec(`CREATE TABLE IF NOT EXISTS broadcast_stats (
		broadcasting_id INTEGER PRIMARY KEY,
		comment_count INTEGER NOT NULL DEFAULT 0,
		tip_count INTEGER NOT NULL DEFAULT 0,
		tip_amount INTEGER NOT NULL DEFAULT 0
	)`).Error; err != nil {
		return err
	}

	for _, stmt := range accelTriggerSQL {
		if err := db.Exec(stmt).Error; err != nil {
			return err
		}
	}

	// 首次升级或老库回填：统计表从现有消息重建一次。
	if !metaHas(statMarkerKey) {
		if err := rebuildStats(); err != nil {
			return err
		}
		if err := metaSet(statMarkerKey, "1"); err != nil {
			return err
		}
	}
	return nil
}

func metaHas(key string) bool {
	var n int64
	_ = db.Table("schema_meta").Where("key = ?", key).Count(&n).Error
	return n > 0
}

func metaSet(key, value string) error {
	return db.Exec(`INSERT INTO schema_meta(key, value) VALUES(?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value).Error
}

// rebuildStats 从源表重建增量统计。
func rebuildStats() error {
	if err := db.Exec("DELETE FROM room_stats").Error; err != nil {
		return err
	}
	if err := db.Exec(`INSERT INTO room_stats(room_id, content_count, min_content_id, max_content_id)
		SELECT room_id, COUNT(*), COALESCE(MIN(id), 0), COALESCE(MAX(id), 0)
		FROM chat_contents GROUP BY room_id`).Error; err != nil {
		return err
	}
	if err := db.Exec("DELETE FROM broadcast_stats").Error; err != nil {
		return err
	}
	return db.Exec(`INSERT INTO broadcast_stats(broadcasting_id, comment_count, tip_count, tip_amount)
		SELECT broadcasting_id, COUNT(*), COALESCE(SUM(is_tip), 0), COALESCE(SUM(amount), 0)
		FROM broadcast_comments GROUP BY broadcasting_id`).Error
}

// 触发器：room_stats 随 chat_contents 增删改增量维护。
var accelTriggerSQL = []string{
	`CREATE TRIGGER IF NOT EXISTS trg_room_stats_insert AFTER INSERT ON chat_contents BEGIN
		INSERT INTO room_stats(room_id, content_count, min_content_id, max_content_id)
		VALUES (NEW.room_id, 1, NEW.id, NEW.id)
		ON CONFLICT(room_id) DO UPDATE SET
			content_count = content_count + 1,
			min_content_id = CASE WHEN min_content_id = 0 OR NEW.id < min_content_id THEN NEW.id ELSE min_content_id END,
			max_content_id = CASE WHEN NEW.id > max_content_id THEN NEW.id ELSE max_content_id END;
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_room_stats_delete AFTER DELETE ON chat_contents BEGIN
		UPDATE room_stats SET
			content_count = content_count - 1,
			min_content_id = CASE WHEN min_content_id = OLD.id THEN
				COALESCE((SELECT MIN(id) FROM chat_contents WHERE room_id = OLD.room_id), 0) ELSE min_content_id END,
			max_content_id = CASE WHEN max_content_id = OLD.id THEN
				COALESCE((SELECT MAX(id) FROM chat_contents WHERE room_id = OLD.room_id), 0) ELSE max_content_id END
		WHERE room_id = OLD.room_id;
		DELETE FROM room_stats WHERE room_id = OLD.room_id AND content_count <= 0;
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_room_stats_update AFTER UPDATE OF id, room_id ON chat_contents
	WHEN OLD.room_id IS NOT NEW.room_id OR OLD.id IS NOT NEW.id BEGIN
		UPDATE room_stats SET
			content_count = content_count - 1,
			min_content_id = CASE WHEN min_content_id = OLD.id THEN
				COALESCE((SELECT MIN(id) FROM chat_contents WHERE room_id = OLD.room_id AND id <> NEW.id), 0)
				ELSE min_content_id END,
			max_content_id = CASE WHEN max_content_id = OLD.id THEN
				COALESCE((SELECT MAX(id) FROM chat_contents WHERE room_id = OLD.room_id AND id <> NEW.id), 0)
				ELSE max_content_id END
		WHERE room_id = OLD.room_id;
		DELETE FROM room_stats WHERE room_id = OLD.room_id AND content_count <= 0;
		INSERT INTO room_stats(room_id, content_count, min_content_id, max_content_id)
		VALUES (NEW.room_id, 1, NEW.id, NEW.id)
		ON CONFLICT(room_id) DO UPDATE SET
			content_count = content_count + 1,
			min_content_id = CASE WHEN min_content_id = 0 OR NEW.id < min_content_id THEN NEW.id ELSE min_content_id END,
			max_content_id = CASE WHEN NEW.id > max_content_id THEN NEW.id ELSE max_content_id END;
	END`,
	// 触发器：broadcast_stats 随 broadcast_comments 增删改增量维护。
	`CREATE TRIGGER IF NOT EXISTS trg_broadcast_stats_insert AFTER INSERT ON broadcast_comments BEGIN
		INSERT INTO broadcast_stats(broadcasting_id, comment_count, tip_count, tip_amount)
		VALUES (NEW.broadcasting_id, 1, CASE WHEN NEW.is_tip THEN 1 ELSE 0 END, COALESCE(NEW.amount, 0))
		ON CONFLICT(broadcasting_id) DO UPDATE SET
			comment_count = comment_count + 1,
			tip_count = tip_count + CASE WHEN NEW.is_tip THEN 1 ELSE 0 END,
			tip_amount = tip_amount + COALESCE(NEW.amount, 0);
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_broadcast_stats_delete AFTER DELETE ON broadcast_comments BEGIN
		UPDATE broadcast_stats SET
			comment_count = comment_count - 1,
			tip_count = tip_count - CASE WHEN OLD.is_tip THEN 1 ELSE 0 END,
			tip_amount = tip_amount - COALESCE(OLD.amount, 0)
		WHERE broadcasting_id = OLD.broadcasting_id;
		DELETE FROM broadcast_stats WHERE broadcasting_id = OLD.broadcasting_id AND comment_count <= 0;
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_broadcast_stats_update AFTER UPDATE OF broadcasting_id, is_tip, amount ON broadcast_comments
	WHEN OLD.broadcasting_id IS NOT NEW.broadcasting_id
		OR OLD.is_tip IS NOT NEW.is_tip
		OR COALESCE(OLD.amount, 0) IS NOT COALESCE(NEW.amount, 0) BEGIN
		UPDATE broadcast_stats SET
			comment_count = comment_count - 1,
			tip_count = tip_count - CASE WHEN OLD.is_tip THEN 1 ELSE 0 END,
			tip_amount = tip_amount - COALESCE(OLD.amount, 0)
		WHERE broadcasting_id = OLD.broadcasting_id;
		DELETE FROM broadcast_stats WHERE broadcasting_id = OLD.broadcasting_id AND comment_count <= 0;
		INSERT INTO broadcast_stats(broadcasting_id, comment_count, tip_count, tip_amount)
		VALUES (NEW.broadcasting_id, 1, CASE WHEN NEW.is_tip THEN 1 ELSE 0 END, COALESCE(NEW.amount, 0))
		ON CONFLICT(broadcasting_id) DO UPDATE SET
			comment_count = comment_count + 1,
			tip_count = tip_count + CASE WHEN NEW.is_tip THEN 1 ELSE 0 END,
			tip_amount = tip_amount + COALESCE(NEW.amount, 0);
	END`,
}

// 统计读取（错误时返回零值，保持旧查询函数的宽容语义）。
func readRoomStats(roomID int64) (count, minID, maxID int64, err error) {
	var row struct {
		Count int64
		MinID int64
		MaxID int64
	}
	err = db.Table("room_stats").
		Select("content_count AS count, min_content_id AS min_id, max_content_id AS max_id").
		Where("room_id = ?", roomID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, err
	}
	return row.Count, row.MinID, row.MaxID, nil
}
