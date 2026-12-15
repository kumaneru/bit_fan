package dal

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

var (
	db     *gorm.DB
	dbLock sync.Mutex
	// Verbose 打开后打印 SQL 日志。
	Verbose bool
)

// Init 打开（或创建）数据库并迁移表结构。
func Init(path string) error {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建数据库目录失败: %v", err)
		}
	}
	logLevel := logger.Silent
	if Verbose {
		logLevel = logger.Info
	}
	handle, err := gorm.Open(sqlite.Open(path), &gorm.Config{
		Logger: logger.Default.LogMode(logLevel),
	})
	if err != nil {
		return fmt.Errorf("打开数据库失败: %v", err)
	}
	db = handle

	// SQLite 单写者：WAL + 忙等待，避免并发写锁冲突。
	if err := db.Exec("PRAGMA journal_mode=WAL").Error; err != nil {
		return fmt.Errorf("设置 WAL 失败: %v", err)
	}
	if err := db.Exec("PRAGMA busy_timeout=5000").Error; err != nil {
		return fmt.Errorf("设置 busy_timeout 失败: %v", err)
	}
	if err := db.AutoMigrate(AllModels()...); err != nil {
		return fmt.Errorf("迁移表结构失败: %v", err)
	}
	if err := initStatsAcceleration(); err != nil {
		return fmt.Errorf("初始化增量统计失败: %v", err)
	}
	if err := initChatSearch(); err != nil {
		return fmt.Errorf("初始化聊天搜索索引失败: %v", err)
	}
	return nil
}

// DB 返回数据库句柄（读操作用）。
func DB() *gorm.DB { return db }

// Close 关闭数据库。
func Close() error {
	dbLock.Lock()
	defer dbLock.Unlock()
	if db == nil {
		return nil
	}
	sqlDB, err := db.DB()
	if err != nil {
		return err
	}
	db = nil
	return sqlDB.Close()
}

// Now 返回当前 Unix 秒。
func Now() int64 { return time.Now().Unix() }

// upsert 按指定冲突列做 INSERT ... ON CONFLICT DO UPDATE。
func upsert(value any, conflictCols ...string) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	if db == nil {
		return fmt.Errorf("数据库未初始化")
	}
	cols := make([]clause.Column, 0, len(conflictCols))
	for _, c := range conflictCols {
		cols = append(cols, clause.Column{Name: c})
	}
	return db.Clauses(clause.OnConflict{Columns: cols, UpdateAll: true}).Create(value).Error
}

// ---------------------------------------------------------------------------
// 写入
// ---------------------------------------------------------------------------

// SaveOwner 保存站点信息。
func SaveOwner(o *Owner) error { return upsert(o, "code") }

// SaveMemberCourses 全量替换某站点的会员等级。
func SaveMemberCourses(ownerCode string, courses []MemberCourse) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	if err := db.Where("owner_code = ?", ownerCode).Delete(&MemberCourse{}).Error; err != nil {
		return err
	}
	if len(courses) == 0 {
		return nil
	}
	now := Now()
	for i := range courses {
		courses[i].OwnerCode = ownerCode
		courses[i].SyncedAt = now
	}
	return db.Create(&courses).Error
}

// SaveArticles 批量保存記事。
func SaveArticles(articles []Article) error {
	if len(articles) == 0 {
		return nil
	}
	return upsert(&articles, "id")
}

// SaveChatRoom 保存聊天室。
func SaveChatRoom(r *ChatRoom) error { return upsert(r, "id") }

// SaveChats 批量保存消息与消息内容。
func SaveChats(chats []Chat, contents []ChatContent) error {
	if len(chats) > 0 {
		if err := upsert(&chats, "id"); err != nil {
			return err
		}
	}
	if len(contents) > 0 {
		if err := upsert(&contents, "id"); err != nil {
			return err
		}
	}
	return nil
}

// SaveMedia 保存媒体记录（按 url_key + sub_dir 去重）。
func SaveMedia(m *Media) error { return upsert(m, "url_key", "sub_dir") }

// SaveBroadcasting 保存直播记录。
func SaveBroadcasting(b *Broadcasting) error { return upsert(b, "id") }

// SaveBroadcastComments 批量保存直播评论。
func SaveBroadcastComments(rows []BroadcastComment) error {
	if len(rows) == 0 {
		return nil
	}
	return upsert(&rows, "id")
}

// MarkBroadcastDetailFetched 标记这场直播已经完整抓过一次（详情 + 评论，
// 评论 0 条也算），之后同步不再重复请求。
func MarkBroadcastDetailFetched(id int64) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	return db.Model(&Broadcasting{}).Where("id = ?", id).Updates(map[string]any{
		"detail_fetched":    true,
		"detail_fetched_at": Now(),
	}).Error
}

// MarkBroadcastReplayChecked 记下这次自动检查回放（刷新详情）的时间，
// 用于 15 分钟退避，避免保活模式每轮都对同一场未上架回放的直播重复请求。
func MarkBroadcastReplayChecked(id int64) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	return db.Model(&Broadcasting{}).Where("id = ?", id).Update("replay_checked_at", Now()).Error
}

// SaveBroadcastRecord 只更新本地录制结果字段。
func SaveBroadcastRecord(id int64, path, method string, bytes int64, at int64) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	return db.Model(&Broadcasting{}).Where("id = ?", id).Updates(map[string]any{
		"record_path":   path,
		"record_method": method,
		"record_bytes":  bytes,
		"recorded_at":   at,
	}).Error
}

// ClearBroadcastRecord 清空本地录制结果（补抓到完整回放、录制文件已删除时调用）。
func ClearBroadcastRecord(id int64) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	return db.Model(&Broadcasting{}).Where("id = ?", id).Updates(map[string]any{
		"record_path":   "",
		"record_method": "",
		"record_bytes":  0,
	}).Error
}

// SaveBroadcastReplay 记录下播后补抓的完整回放文件。
func SaveBroadcastReplay(id int64, path string, bytes int64) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	return db.Model(&Broadcasting{}).Where("id = ?", id).Updates(map[string]any{
		"replay_path":  path,
		"replay_bytes": bytes,
		"replay_at":    Now(),
	}).Error
}

// SetState 写入同步状态键值。
func SetState(key, value string) error {
	return upsert(&SyncState{Key: key, Value: value, UpdatedAt: Now()}, "key")
}

// GetState 读取同步状态；键不存在时 ok 为 false。
func GetState(key string) (value string, ok bool, err error) {
	var out SyncState
	if err := db.Where("key = ?", key).First(&out).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return "", false, nil
		}
		return "", false, err
	}
	return out.Value, true, nil
}

// ---------------------------------------------------------------------------
// 查询
// ---------------------------------------------------------------------------

// AllOwners 返回全部站点（按名称排序）。
func AllOwners() ([]Owner, error) {
	var out []Owner
	err := db.Order("name asc").Find(&out).Error
	return out, err
}

// GetOwner 按 code 取站点记录。
func GetOwner(code string) (*Owner, error) {
	var out Owner
	if err := db.Where("code = ?", code).First(&out).Error; err != nil {
		return nil, err
	}
	return &out, nil
}

// ListMemberCourses 返回某站点我已加入的会员等级（付费在前）。
func ListMemberCourses(ownerCode string) ([]MemberCourse, error) {
	var out []MemberCourse
	err := db.Where("owner_code = ?", ownerCode).Order("is_free asc, tier asc").Find(&out).Error
	return out, err
}

// ListArticles 返回某站点的全部記事（按发布时间从旧到新，用于顺序编号）。
func ListArticles(ownerCode string) ([]Article, error) {
	var out []Article
	err := db.Where("owner_code = ?", ownerCode).Order("published_unix asc, id asc").Find(&out).Error
	return out, err
}

// LocalArticles 返回给定 id 中本地已存在記事的关键状态。
// 既用于统计新增 / 新解锁，也用于会员降级时保留已抓到的正文。
func LocalArticles(ids []int64) (map[int64]LocalArticle, error) {
	out := map[int64]LocalArticle{}
	if len(ids) == 0 {
		return out, nil
	}
	var found []Article
	err := db.Select("id", "authorized", "body", "sanitized_body", "nav_prev_via", "nav_next_via", "nav_fetched", "nav_head").
		Where("id IN ?", ids).Find(&found).Error
	if err != nil {
		return out, err
	}
	for _, a := range found {
		out[a.ID] = LocalArticle{
			Authorized:    a.Authorized,
			Body:          a.Body,
			SanitizedBody: a.SanitizedBody,
			NavPrevVia:    a.NavPrevVia,
			NavNextVia:    a.NavNextVia,
			NavFetched:    a.NavFetched,
			NavHead:       a.NavHead,
		}
	}
	return out, nil
}

// ListRooms 返回某站点的聊天室。
func ListRooms(ownerCode string) ([]ChatRoom, error) {
	var out []ChatRoom
	q := db.Order("id asc")
	if ownerCode != "" {
		q = q.Where("owner_code = ?", ownerCode)
	}
	err := q.Find(&out).Error
	return out, err
}

// GetRoom 按 id 取聊天室。
func GetRoom(roomID int64) (*ChatRoom, error) {
	var out ChatRoom
	if err := db.Where("id = ?", roomID).First(&out).Error; err != nil {
		return nil, err
	}
	return &out, nil
}

// SetRoomSkipChats 设置某聊天室是否停止拉取聊天记录（只保留房间元数据）。
// 只改这一个字段，不动已经抓到的消息。
func SetRoomSkipChats(roomID int64, skip bool) error {
	dbLock.Lock()
	defer dbLock.Unlock()
	return db.Model(&ChatRoom{}).Where("id = ?", roomID).
		Update("skip_chats", skip).Error
}

// CountContents 返回某聊天室本地的消息条数（读取触发器维护的 room_stats）。
func CountContents(roomID int64) int64 {
	n, _, _, err := readRoomStats(roomID)
	if err != nil {
		return 0
	}
	return n
}

// ContentIDRange 返回某聊天室本地已同步的 content id 范围（读取 room_stats）。
func ContentIDRange(roomID int64) (minID, maxID int64, err error) {
	_, minID, maxID, err = readRoomStats(roomID)
	return minID, maxID, err
}

// ListChats 返回某聊天室的全部消息（按时间升序）。
func ListChats(roomID int64) ([]Chat, error) {
	var out []Chat
	err := db.Where("room_id = ?", roomID).Order("created_unix asc, id asc").Find(&out).Error
	return out, err
}

// ListContents 返回某聊天室的全部消息内容（按 id 升序）。
func ListContents(roomID int64) ([]ChatContent, error) {
	var out []ChatContent
	err := db.Where("room_id = ?", roomID).Order("id asc").Find(&out).Error
	return out, err
}

// FindMedia 按 url_key + sub_dir 查媒体记录。
func FindMedia(urlKey, subDir string) (*Media, error) {
	var out Media
	err := db.Where("url_key = ? AND sub_dir = ?", urlKey, subDir).First(&out).Error
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// FailedChatMediaDue 返回某聊天室到期（next_try <= now）可重试的失败聊天媒体记录。
//
// 只挑 source='chat'：記事封面/正文图会在下次同步文章时重新走 Save（封面还有签名刷新），
// 不在这里重复处理。按 next_try 升序，先到期的先补。
func FailedChatMediaDue(roomID int64, now int64, limit int) ([]Media, error) {
	var out []Media
	if limit <= 0 {
		limit = 10
	}
	err := db.Table("media").
		Select("media.*").
		Joins("JOIN chat_contents ON chat_contents.id = media.source_id AND chat_contents.room_id = ?", roomID).
		Where("media.source = ? AND media.error <> '' AND COALESCE(media.local_path, '') = '' AND media.next_try <= ?", "chat", now).
		Order("media.next_try ASC").
		Limit(limit).
		Find(&out).Error
	return out, err
}

// MediaBySource 按来源对象取媒体记录（如某篇記事的全部配图）。
func MediaBySource(source string, sourceID int64) ([]Media, error) {
	var out []Media
	err := db.Where("source = ? AND source_id = ?", source, sourceID).Find(&out).Error
	return out, err
}

// MediaByMD5 查内容相同的已下载媒体（用于提示重复）。
func MediaByMD5(md5sum string) ([]Media, error) {
	var out []Media
	err := db.Where("md5 = ?", md5sum).Find(&out).Error
	return out, err
}

// ListBroadcastings 返回直播记录（按开播时间从新到旧）；ownerCode 为空表示全部。
func ListBroadcastings(ownerCode string) ([]Broadcasting, error) {
	var out []Broadcasting
	q := db.Order("start_unix desc, id desc")
	if ownerCode != "" {
		q = q.Where("owner_code = ?", ownerCode)
	}
	err := q.Find(&out).Error
	return out, err
}

// GetBroadcasting 按 id 取直播记录。
func GetBroadcasting(id int64) (*Broadcasting, error) {
	var out Broadcasting
	if err := db.Where("id = ?", id).First(&out).Error; err != nil {
		return nil, err
	}
	return &out, nil
}

// FindBroadcastingByToken 按 url_token 取直播记录。
func FindBroadcastingByToken(token string) (*Broadcasting, error) {
	var out Broadcasting
	if err := db.Where("url_token = ?", token).First(&out).Error; err != nil {
		return nil, err
	}
	return &out, nil
}

// ListBroadcastComments 返回某场直播的全部评论（按时间从旧到新）。
func ListBroadcastComments(broadcastingID int64) ([]BroadcastComment, error) {
	var out []BroadcastComment
	err := db.Where("broadcasting_id = ?", broadcastingID).
		Order("created_unix asc, id asc").Find(&out).Error
	return out, err
}

// MaxBroadcastCommentID 返回某场直播本地已抓到的最大评论 id（没有时为 0）。
func MaxBroadcastCommentID(broadcastingID int64) (int64, error) {
	var row struct {
		MaxID int64
	}
	err := db.Model(&BroadcastComment{}).
		Select("COALESCE(MAX(id),0) as max_id").
		Where("broadcasting_id = ?", broadcastingID).
		Scan(&row).Error
	return row.MaxID, err
}

// BroadcastCommentStats 返回某场直播本地评论数 / 打赏条数 / 打赏总额
// （读取触发器维护的 broadcast_stats，不再每次聚合 broadcast_comments）。
func BroadcastCommentStats(broadcastingID int64) (count, tips, amount int64, err error) {
	var row struct {
		Count  int64
		Tips   int64
		Amount int64
	}
	err = db.Table("broadcast_stats").
		Select("comment_count AS count, tip_count AS tips, tip_amount AS amount").
		Where("broadcasting_id = ?", broadcastingID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, err
	}
	return row.Count, row.Tips, row.Amount, nil
}

// Stats 返回各表条数，用于 status 展示。
func Stats() (map[string]int64, error) {
	out := map[string]int64{}
	tables := []struct {
		name  string
		model any
	}{
		{"owners", &Owner{}},
		{"articles", &Article{}},
		{"chatrooms", &ChatRoom{}},
		{"chats", &Chat{}},
		{"chat_contents", &ChatContent{}},
		{"media", &Media{}},
		{"broadcastings", &Broadcasting{}},
		{"broadcast_comments", &BroadcastComment{}},
	}
	for _, t := range tables {
		var n int64
		if err := db.Model(t.model).Count(&n).Error; err != nil {
			return nil, err
		}
		out[t.name] = n
	}
	return out, nil
}
