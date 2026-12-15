// Package dal 负责 SQLite 存储（schema 与数据访问）。
package dal

// Owner 是一个关注的站点（fc）。
type Owner struct {
	Code             string `gorm:"primaryKey;column:code" json:"code"`
	FeedOwnerID      int64  `gorm:"column:feed_owner_id" json:"feed_owner_id"`
	Name             string `gorm:"column:name" json:"name"`
	StockCode        string `gorm:"column:stock_code;index" json:"stock_code"`
	StockName        string `gorm:"column:stock_name" json:"stock_name"`
	FanclubSubdomain string `gorm:"column:fanclub_subdomain;index" json:"fanclub_subdomain"`
	FanclubName      string `gorm:"column:fanclub_name" json:"fanclub_name"`
	OfficialURL      string `gorm:"column:official_url" json:"official_url"`
	ThumbnailURL     string `gorm:"column:thumbnail_url" json:"thumbnail_url"`
	IconURL          string `gorm:"column:icon_url" json:"icon_url"`
	CoverURL         string `gorm:"column:cover_url" json:"cover_url"`
	NowOnAir         bool   `gorm:"column:now_on_air" json:"now_on_air"`
	Followed         bool   `gorm:"column:followed" json:"followed"`
	// MembershipJSON 保存会员状态原始 JSON。
	MembershipJSON string `gorm:"column:membership_json" json:"membership_json"`
	// CoursesJSON 保存站点会员等级定义原始 JSON。
	CoursesJSON string `gorm:"column:courses_json" json:"courses_json"`
	// DirName 是媒体目录里使用的子文件夹名。
	DirName  string `gorm:"column:dir_name" json:"dir_name"`
	SyncedAt int64  `gorm:"column:synced_at" json:"synced_at"`
}

// TableName 指定表名。
func (Owner) TableName() string { return "owners" }

// MemberCourse 是我已加入的会员等级。
type MemberCourse struct {
	OwnerCode           string `gorm:"primaryKey;column:owner_code" json:"owner_code"`
	DisclosureScopeCode string `gorm:"primaryKey;column:disclosure_scope_code" json:"disclosure_scope_code"`
	Name                string `gorm:"column:name" json:"name"`
	Tier                int    `gorm:"column:tier" json:"tier"`
	IsFree              bool   `gorm:"column:is_free" json:"is_free"`
	EndDatetime         string `gorm:"column:end_datetime" json:"end_datetime"`
	Image               string `gorm:"column:image" json:"image"`
	SyncedAt            int64  `gorm:"column:synced_at" json:"synced_at"`
}

// TableName 指定表名。
func (MemberCourse) TableName() string { return "member_courses" }

// Article 是一篇記事。
type Article struct {
	ID            int64  `gorm:"primaryKey;column:id" json:"id"`
	OwnerCode     string `gorm:"column:owner_code;index" json:"owner_code"`
	ViaID         string `gorm:"column:via_id;index" json:"via_id"`
	Via           string `gorm:"column:via" json:"via"`
	Tag           string `gorm:"column:tag" json:"tag"`
	Title         string `gorm:"column:title" json:"title"`
	Body          string `gorm:"column:body" json:"body"`
	SanitizedBody string `gorm:"column:sanitized_body" json:"sanitized_body"`
	ImageURL      string `gorm:"column:image_url" json:"image_url"`
	PublishedAt   string `gorm:"column:published_at" json:"published_at"`
	PublishedUnix int64  `gorm:"column:published_unix;index" json:"published_unix"`
	PermanentURL  string `gorm:"column:permanent_url" json:"permanent_url"`
	// NavPrevVia / NavNextVia 是原网页底部翻页链接指向的記事 via_id
	// （prev=New articles 更新的、next=Old posts 更早的）。网站不按 Tag 分组，
	// 必须照网页真实指向翻页，故抓正文时一并记录。
	NavPrevVia string `gorm:"column:nav_prev_via" json:"nav_prev_via"`
	NavNextVia string `gorm:"column:nav_next_via" json:"nav_next_via"`
	// NavFetched 标记是否已经抓过网页导航，避免对确实没有翻页链接的文章反复重抓。
	NavFetched bool `gorm:"column:nav_fetched" json:"nav_fetched"`
	// NavHead 标记抓导航时这一篇没有「New articles」指向，即当时在自己分类里是最新的。
	// 之后一旦出现新記事，这篇的 prev 指向会变，导出前需要回查一次网页更新导航。
	NavHead             bool   `gorm:"column:nav_head" json:"nav_head"`
	DisclosureScopeCode string `gorm:"column:disclosure_scope_code" json:"disclosure_scope_code"`
	Authorized          bool   `gorm:"column:authorized" json:"authorized"`
	ImageDownloadable   bool   `gorm:"column:image_downloadable" json:"image_downloadable"`
	LikeCount           int64  `gorm:"column:like_count" json:"like_count"`
	CommentCount        int64  `gorm:"column:comment_count" json:"comment_count"`
	RestrictCourseName  string `gorm:"column:restrict_course_name" json:"restrict_course_name"`
	RawJSON             string `gorm:"column:raw_json" json:"raw_json"`
	SyncedAt            int64  `gorm:"column:synced_at" json:"synced_at"`
}

// TableName 指定表名。
func (Article) TableName() string { return "articles" }

// ChatRoom 是一个聊天室。
type ChatRoom struct {
	ID                      int64  `gorm:"primaryKey;column:id" json:"id"`
	OwnerCode               string `gorm:"column:owner_code;index" json:"owner_code"`
	StockCode               string `gorm:"column:stock_code;index" json:"stock_code"`
	Name                    string `gorm:"column:name" json:"name"`
	ChatType                string `gorm:"column:chat_type" json:"chat_type"`
	AgoraChannelName        string `gorm:"column:agora_channel_name" json:"agora_channel_name"`
	Thumbnail               string `gorm:"column:thumbnail" json:"thumbnail"`
	UnreadCount             int64  `gorm:"column:unread_count" json:"unread_count"`
	LatestReadChatContentID int64  `gorm:"column:latest_read_chat_content_id" json:"latest_read_chat_content_id"`
	DisclosureScopeCode     string `gorm:"column:disclosure_scope_code" json:"disclosure_scope_code"`
	Authorized              bool   `gorm:"column:authorized" json:"authorized"`
	PostableImage           bool   `gorm:"column:postable_image" json:"postable_image"`
	PostableVideo           bool   `gorm:"column:postable_video" json:"postable_video"`
	PostableMessage         bool   `gorm:"column:postable_message" json:"postable_message"`
	Description             string `gorm:"column:description" json:"description"`
	CourseName              string `gorm:"column:course_name" json:"course_name"`
	DirName                 string `gorm:"column:dir_name" json:"dir_name"`
	RawJSON                 string `gorm:"column:raw_json" json:"raw_json"`
	// MinContentID / MaxContentID 是本地已同步到的 content id 范围。
	MinContentID int64 `gorm:"column:min_content_id" json:"min_content_id"`
	MaxContentID int64 `gorm:"column:max_content_id" json:"max_content_id"`
	// SkipChats 为 true 表示只保留房间元数据，不拉取这个聊天室的聊天记录。
	// 用户可以在首次同步时选择，也可以随时用 --set-groupchats 改。
	SkipChats bool  `gorm:"column:skip_chats" json:"skip_chats"`
	SyncedAt  int64 `gorm:"column:synced_at" json:"synced_at"`
}

// TableName 指定表名。
func (ChatRoom) TableName() string { return "chatrooms" }

// Chat 是一条消息（聚合）。
type Chat struct {
	ID           int64  `gorm:"primaryKey;column:id" json:"id"`
	RoomID       int64  `gorm:"column:room_id;index" json:"room_id"`
	OwnerCode    string `gorm:"column:owner_code;index" json:"owner_code"`
	UserID       int64  `gorm:"column:user_id" json:"user_id"`
	Nickname     string `gorm:"column:nickname" json:"nickname"`
	ProfileImage string `gorm:"column:profile_image" json:"profile_image"`
	Type         string `gorm:"column:type" json:"type"`
	OwnerFlag    bool   `gorm:"column:owner_flag;index" json:"owner_flag"`
	OwnFlag      bool   `gorm:"column:own_flag" json:"own_flag"`
	CreatedAt    string `gorm:"column:created_at" json:"created_at"`
	CreatedUnix  int64  `gorm:"column:created_unix;index" json:"created_unix"`
	RawJSON      string `gorm:"column:raw_json" json:"raw_json"`
}

// TableName 指定表名。
func (Chat) TableName() string { return "chats" }

// ChatContent 是一条消息内容。
type ChatContent struct {
	ID           int64  `gorm:"primaryKey;column:id" json:"id"`
	ChatID       int64  `gorm:"column:chat_id;index" json:"chat_id"`
	RoomID       int64  `gorm:"column:room_id;index" json:"room_id"`
	OwnerCode    string `gorm:"column:owner_code;index" json:"owner_code"`
	Type         string `gorm:"column:type" json:"type"`
	Status       string `gorm:"column:status" json:"status"`
	Body         string `gorm:"column:body" json:"body"`
	Language     string `gorm:"column:language" json:"language"`
	ImageURL     string `gorm:"column:image_url" json:"image_url"`
	ThumbnailURL string `gorm:"column:thumbnail_url" json:"thumbnail_url"`
	ImageWidth   int    `gorm:"column:image_width" json:"image_width"`
	ImageHeight  int    `gorm:"column:image_height" json:"image_height"`
	// 视频（type=ChatVideo）专用列。
	VideoURL          string `gorm:"column:video_url" json:"video_url"`
	VideoThumbnailURL string `gorm:"column:video_thumbnail_url" json:"video_thumbnail_url"`
	VideoWidth        int    `gorm:"column:video_width" json:"video_width"`
	VideoHeight       int    `gorm:"column:video_height" json:"video_height"`
	CreatedAt         string `gorm:"column:created_at" json:"created_at"`
	CreatedUnix       int64  `gorm:"column:created_unix;index" json:"created_unix"`
	ReactionJSON      string `gorm:"column:reaction_json" json:"reaction_json"`
	ReplyID           int64  `gorm:"column:reply_id" json:"reply_id"`
	OwnerFlag         bool   `gorm:"column:owner_flag;index" json:"owner_flag"`
	RawJSON           string `gorm:"column:raw_json" json:"raw_json"`
}

// TableName 指定表名。
func (ChatContent) TableName() string { return "chat_contents" }

// Media 是一个已下载（或待下载）的媒体文件。
type Media struct {
	ID        int64  `gorm:"primaryKey;autoIncrement;column:id" json:"id"`
	OwnerCode string `gorm:"column:owner_code;index" json:"owner_code"`
	// Source 取值：chat / article / profile。
	Source   string `gorm:"column:source;index" json:"source"`
	SourceID int64  `gorm:"column:source_id" json:"source_id"`
	// Kind 取值：image / audio / movie。
	Kind string `gorm:"column:kind" json:"kind"`
	// URLKey 是去掉 query 的 URL，用于去重（S3 预签名每次不同）。
	URLKey string `gorm:"column:url_key;uniqueIndex:idx_media_key_dir" json:"url_key"`
	URL    string `gorm:"column:url" json:"url"`
	// SubDir 是相对媒体根目录的子路径。
	SubDir   string `gorm:"column:sub_dir;uniqueIndex:idx_media_key_dir" json:"sub_dir"`
	FileName string `gorm:"column:file_name" json:"file_name"`
	// LocalPath 是主文件绝对路径；OwnerCopyPath 是 fc 主图片的额外副本。
	LocalPath     string `gorm:"column:local_path" json:"local_path"`
	OwnerCopyPath string `gorm:"column:owner_copy_path" json:"owner_copy_path"`
	Bytes         int64  `gorm:"column:bytes" json:"bytes"`
	MD5           string `gorm:"column:md5;index" json:"md5"`
	ContentType   string `gorm:"column:content_type" json:"content_type"`
	MediaTime     string `gorm:"column:media_time" json:"media_time"`
	DownloadedAt  int64  `gorm:"column:downloaded_at" json:"downloaded_at"`
	Error         string `gorm:"column:error" json:"error"`
	// Attempts / NextTry 是失败重试状态：每次失败 attempts+1，next_try 之前不再重试
	// （指数退避，20 秒起、封顶 1 小时）。下载成功后 SaveMedia 的 upsert 会把它们归零。
	Attempts int   `gorm:"column:attempts;default:0" json:"attempts"`
	NextTry  int64 `gorm:"column:next_try;index" json:"next_try"`
}

// TableName 指定表名。
func (Media) TableName() string { return "media" }

// Broadcasting 是一场直播（含回放信息与本地录制结果）。
type Broadcasting struct {
	ID                     int64  `gorm:"primaryKey;column:id" json:"id"`
	OwnerCode              string `gorm:"column:owner_code;index" json:"owner_code"`
	Subdomain              string `gorm:"column:subdomain" json:"subdomain"`
	URLToken               string `gorm:"column:url_token;index" json:"url_token"`
	URL                    string `gorm:"column:url" json:"url"`
	Title                  string `gorm:"column:title" json:"title"`
	Description            string `gorm:"column:description" json:"description"`
	Type                   string `gorm:"column:type" json:"type"`
	Status                 string `gorm:"column:status" json:"status"`
	ScheduledStartDatetime string `gorm:"column:scheduled_start_datetime" json:"scheduled_start_datetime"`
	ActualStartDatetime    string `gorm:"column:actual_start_datetime" json:"actual_start_datetime"`
	StartUnix              int64  `gorm:"column:start_unix;index" json:"start_unix"`
	DisclosureScopeCode    string `gorm:"column:disclosure_scope_code" json:"disclosure_scope_code"`
	Authorized             bool   `gorm:"column:authorized" json:"authorized"`
	Thumbnail              string `gorm:"column:thumbnail" json:"thumbnail"`
	Tippable               bool   `gorm:"column:tippable" json:"tippable"`
	// Archive* 保存回放信息。
	//
	// 旧的 archive_video_id 列（视频型回放的视频标识）已不再读写：
	// 视频型（AgoraBroadcasting）回放的实际地址是 Vimeo 播放页 URL，存在 archive_src_url。
	// 老数据库里的这一列会被 AutoMigrate 保留（gorm 不删列），不影响读写。
	ArchiveStatus string `gorm:"column:archive_status" json:"archive_status"`
	ArchiveAudio  string `gorm:"column:archive_audio" json:"archive_audio"`
	// ArchiveSrcURL 是媒体直链（S3 预签名，24 小时后失效，不可长期依赖）。
	ArchiveSrcURL string `gorm:"column:archive_src_url" json:"archive_src_url"`
	// ArchivePageURL 是回放页（…/broadcasting_archive），需要登录 cookie 才能打开。
	ArchivePageURL string `gorm:"column:archive_page_url" json:"archive_page_url"`
	// ArchiveShowStart / ArchiveShowEnd 是回放的上架 / 下架时刻。
	// 注意 ArchiveShowEnd 是「下播 + 24 小时」，不是直播结束时间。
	ArchiveShowStart string `gorm:"column:archive_show_start" json:"archive_show_start"`
	ArchiveShowEnd   string `gorm:"column:archive_show_end" json:"archive_show_end"`
	// Record* 保存本地录制结果。
	RecordPath   string `gorm:"column:record_path" json:"record_path"`
	RecordMethod string `gorm:"column:record_method" json:"record_method"`
	RecordBytes  int64  `gorm:"column:record_bytes" json:"record_bytes"`
	RecordedAt   int64  `gorm:"column:recorded_at" json:"recorded_at"`
	// Replay* 保存下播后补抓的完整回放（直播录制只能从开播检测到之后才有数据）。
	ReplayPath  string `gorm:"column:replay_path" json:"replay_path"`
	ReplayBytes int64  `gorm:"column:replay_bytes" json:"replay_bytes"`
	ReplayAt    int64  `gorm:"column:replay_at" json:"replay_at"`
	// ReplayCheckedAt 是上一次自动检查「回放是否上架」（刷新详情）的时间。
	// 回放通常在下播后十几分钟才出现，保活每 3 分钟一轮时不能每轮都刷详情，
	// 同一场 15 分钟内最多查一次；手动 replay 命令不受它限制。
	ReplayCheckedAt int64 `gorm:"column:replay_checked_at" json:"replay_checked_at"`
	// CommentCount 是本地已抓到的评论数。
	CommentCount int64 `gorm:"column:comment_count" json:"comment_count"`
	// DetailFetched 表示这场直播已经完整抓过一次（详情 + 评论，评论 0 条也算），
	// 之后同步不再重复请求。没有会员权限的直播不会去抓，这个标记一直是 false。
	DetailFetched   bool   `gorm:"column:detail_fetched" json:"detail_fetched"`
	DetailFetchedAt int64  `gorm:"column:detail_fetched_at" json:"detail_fetched_at"`
	TipCount        int64  `gorm:"column:tip_count" json:"tip_count"`
	TipAmount       int64  `gorm:"column:tip_amount" json:"tip_amount"`
	RawJSON         string `gorm:"column:raw_json" json:"raw_json"`
	SyncedAt        int64  `gorm:"column:synced_at" json:"synced_at"`
}

// TableName 指定表名。
func (Broadcasting) TableName() string { return "broadcastings" }

// BroadcastComment 是一条直播评论或打赏。
type BroadcastComment struct {
	ID             int64  `gorm:"primaryKey;column:id" json:"id"`
	BroadcastingID int64  `gorm:"column:broadcasting_id;index" json:"broadcasting_id"`
	OwnerCode      string `gorm:"column:owner_code;index" json:"owner_code"`
	UserID         int64  `gorm:"column:user_id" json:"user_id"`
	Nickname       string `gorm:"column:nickname" json:"nickname"`
	ProfileImage   string `gorm:"column:profile_image" json:"profile_image"`
	OwnFlag        bool   `gorm:"column:own_flag" json:"own_flag"`
	OwnerFlag      bool   `gorm:"column:owner_flag;index" json:"owner_flag"`
	Body           string `gorm:"column:body" json:"body"`
	HeartCount     int64  `gorm:"column:heart_count" json:"heart_count"`
	IsTip          bool   `gorm:"column:is_tip;index" json:"is_tip"`
	Amount         int64  `gorm:"column:amount" json:"amount"`
	Currency       string `gorm:"column:currency" json:"currency"`
	CampaignCode   string `gorm:"column:campaign_code" json:"campaign_code"`
	CreatedAt      string `gorm:"column:created_at" json:"created_at"`
	CreatedUnix    int64  `gorm:"column:created_unix;index" json:"created_unix"`
	RawJSON        string `gorm:"column:raw_json" json:"raw_json"`
}

// TableName 指定表名。
func (BroadcastComment) TableName() string { return "broadcast_comments" }

// SyncState 保存同步游标等键值状态。
type SyncState struct {
	Key       string `gorm:"primaryKey;column:key" json:"key"`
	Value     string `gorm:"column:value" json:"value"`
	UpdatedAt int64  `gorm:"column:updated_at" json:"updated_at"`
}

// TableName 指定表名。
func (SyncState) TableName() string { return "sync_state" }

// LocalArticle 是本地已有記事的关键状态，用于防止会员降级冲掉已抓到的内容。
type LocalArticle struct {
	Authorized    bool
	Body          string
	SanitizedBody string
	NavPrevVia    string
	NavNextVia    string
	NavFetched    bool
	NavHead       bool
}

// AllModels 返回需要迁移的全部表。
func AllModels() []any {
	return []any{
		&Owner{}, &MemberCourse{}, &Article{},
		&ChatRoom{}, &Chat{}, &ChatContent{},
		&Media{}, &SyncState{},
		&Broadcasting{}, &BroadcastComment{},
	}
}
