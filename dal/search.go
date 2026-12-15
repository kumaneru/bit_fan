package dal

import (
	"strings"
	"unicode/utf8"
)

// FTS5 trigram 本地聊天全文索引（SQLite 不支持时自动退化为 LIKE）。
const ftsMarkerKey = "chat_search_trigram_v1"

var ftsReady bool

// initChatSearch 建立 FTS5 trigram 索引与同步触发器。
// 系统 SQLite 不支持 FTS5 或 trigram 时静默关闭，搜索自动退回 LIKE。
func initChatSearch() error {
	var existing string
	if err := db.Raw(`SELECT name FROM sqlite_master WHERE type = 'table' AND name = 'chat_search'`).Scan(&existing).Error; err != nil {
		return err
	}
	if err := db.Exec(`CREATE VIRTUAL TABLE IF NOT EXISTS chat_search USING fts5(
		body, nickname, tokenize='trigram'
	)`).Error; err != nil {
		if isFtsUnavailable(err) {
			return nil
		}
		return err
	}
	ftsReady = true
	for _, stmt := range searchTriggerSQL {
		if err := db.Exec(stmt).Error; err != nil {
			return err
		}
	}
	if existing == "" || !metaHas(ftsMarkerKey) {
		if err := rebuildChatSearch(); err != nil {
			return err
		}
		if err := metaSet(ftsMarkerKey, "1"); err != nil {
			return err
		}
	}
	return nil
}

func isFtsUnavailable(err error) bool {
	msg := strings.ToLower(err.Error())
	for _, term := range []string{"fts5", "trigram", "tokenizer", "module"} {
		if strings.Contains(msg, term) {
			return true
		}
	}
	return false
}

func rebuildChatSearch() error {
	if err := db.Exec("DELETE FROM chat_search").Error; err != nil {
		return err
	}
	return db.Exec(`INSERT INTO chat_search(rowid, body, nickname)
		SELECT cc.id, COALESCE(cc.body, ''), COALESCE(ch.nickname, '')
		FROM chat_contents cc
		LEFT JOIN chats ch ON ch.id = cc.chat_id`).Error
}

// 触发器：chat_search 随 chat_contents / chats 昵称同步。
// 通用 FTS 表支持普通 INSERT/DELETE/UPDATE，比 external content 少一层内容表一致性约束。
var searchTriggerSQL = []string{
	`CREATE TRIGGER IF NOT EXISTS trg_chat_search_insert AFTER INSERT ON chat_contents BEGIN
		INSERT INTO chat_search(rowid, body, nickname)
		VALUES (NEW.id, COALESCE(NEW.body, ''),
			COALESCE((SELECT nickname FROM chats WHERE id = NEW.chat_id), ''));
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_chat_search_delete AFTER DELETE ON chat_contents BEGIN
		DELETE FROM chat_search WHERE rowid = OLD.id;
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_chat_search_update AFTER UPDATE OF id, chat_id, body ON chat_contents
	WHEN OLD.id IS NOT NEW.id OR OLD.chat_id IS NOT NEW.chat_id OR COALESCE(OLD.body, '') IS NOT COALESCE(NEW.body, '') BEGIN
		DELETE FROM chat_search WHERE rowid = OLD.id;
		INSERT INTO chat_search(rowid, body, nickname)
		VALUES (NEW.id, COALESCE(NEW.body, ''),
			COALESCE((SELECT nickname FROM chats WHERE id = NEW.chat_id), ''));
	END`,
	`CREATE TRIGGER IF NOT EXISTS trg_chat_search_nickname AFTER UPDATE OF nickname ON chats
	WHEN COALESCE(OLD.nickname, '') IS NOT COALESCE(NEW.nickname, '') BEGIN
		UPDATE chat_search SET nickname = COALESCE(NEW.nickname, '')
		WHERE rowid IN (SELECT id FROM chat_contents WHERE chat_id = NEW.id);
	END`,
}

// ChatSearchHit 是一条聊天消息的搜索结果。
type ChatSearchHit struct {
	ContentID   int64  `gorm:"column:content_id"`
	ChatID      int64  `gorm:"column:chat_id"`
	RoomID      int64  `gorm:"column:room_id"`
	Body        string `gorm:"column:body"`
	Type        string `gorm:"column:type"`
	CreatedAt   string `gorm:"column:created_at"`
	CreatedUnix int64  `gorm:"column:created_unix"`
	Nickname    string `gorm:"column:nickname"`
	OwnerFlag   bool   `gorm:"column:owner_flag"`
	RoomName    string `gorm:"column:room_name"`
	OwnerName   string `gorm:"column:owner_name"`
}

// SearchChatContents 在本地聊天记录里按关键字搜索（正文或昵称）。
//
// 关键字 >= 3 个字符且 SQLite 支持时走 FTS5 trigram 索引；不足 3 个字符或索引
// 不可用时退回 LIKE，保证短词也能搜到。roomID > 0 时只搜该聊天室。
func SearchChatContents(keyword string, roomID int64, limit int) ([]ChatSearchHit, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 500 {
		limit = 500
	}
	out := []ChatSearchHit{}
	const selectCols = `SELECT cc.id AS content_id, cc.chat_id AS chat_id, cc.room_id AS room_id,
		COALESCE(cc.body, '') AS body, COALESCE(cc.type, '') AS type,
		COALESCE(cc.created_at, '') AS created_at, COALESCE(cc.created_unix, 0) AS created_unix,
		COALESCE(ch.nickname, '') AS nickname,
		COALESCE(ch.owner_flag, 0) AS owner_flag,
		COALESCE(r.name, '') AS room_name,
		COALESCE(o.name, '') AS owner_name`

	if ftsReady && utf8.RuneCountInString(kw) >= 3 && !strings.ContainsRune(kw, 0) {
		phrase := `"` + strings.ReplaceAll(kw, `"`, `""`) + `"`
		q := selectCols + ` FROM chat_search
			JOIN chat_contents cc ON cc.id = chat_search.rowid
			LEFT JOIN chats ch ON ch.id = cc.chat_id
			LEFT JOIN chatrooms r ON r.id = cc.room_id
			LEFT JOIN owners o ON o.code = cc.owner_code
			WHERE chat_search MATCH ?`
		args := []any{phrase}
		if roomID > 0 {
			q += ` AND cc.room_id = ?`
			args = append(args, roomID)
		}
		q += ` ORDER BY cc.created_unix DESC, cc.id DESC LIMIT ?`
		args = append(args, limit)
		err := db.Raw(q, args...).Scan(&out).Error
		return out, err
	}

	pattern := "%" + escapeLike(kw) + "%"
	q := selectCols + ` FROM chat_contents cc
		LEFT JOIN chats ch ON ch.id = cc.chat_id
		LEFT JOIN chatrooms r ON r.id = cc.room_id
		LEFT JOIN owners o ON o.code = cc.owner_code
		WHERE (cc.body LIKE ? ESCAPE '\' OR COALESCE(ch.nickname, '') LIKE ? ESCAPE '\')`
	args := []any{pattern, pattern}
	if roomID > 0 {
		q += ` AND cc.room_id = ?`
		args = append(args, roomID)
	}
	q += ` ORDER BY cc.created_unix DESC, cc.id DESC LIMIT ?`
	args = append(args, limit)
	err := db.Raw(q, args...).Scan(&out).Error
	return out, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
