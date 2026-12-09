package bitfan

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// 通用结构
// ---------------------------------------------------------------------------

// Meta 是 offset 式分页的元信息。
type Meta struct {
	CurrentPage int `json:"current_page"`
	NextPage    int `json:"next_page"`
	PrevPage    int `json:"prev_page"`
	TotalPages  int `json:"total_pages"`
	TotalCount  int `json:"total_count"`
}

// ImageSet 是 bitfan 的多规格图片集合。
//
// 实测该字段有两种形态：对象（{"default": "...", "wide": "..."}）
// 或直接是字符串（等价于 default），这里做容错解析。
type ImageSet struct {
	Default  string `json:"default"`
	Wide     string `json:"wide"`
	WideApp  string `json:"wide_app"`
	W640H960 string `json:"w640h960"`
}

// UnmarshalJSON 兼容字符串 / 对象 / null 三种形态。
func (s *ImageSet) UnmarshalJSON(b []byte) error {
	trimmed := strings.TrimSpace(string(b))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if strings.HasPrefix(trimmed, `"`) {
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return err
		}
		s.Default = v
		return nil
	}
	type alias ImageSet
	var a alias
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*s = ImageSet(a)
	return nil
}

// Best 返回最合适的图片地址（优先 default）。
func (s *ImageSet) Best() string {
	if s == nil {
		return ""
	}
	for _, v := range []string{s.Default, s.WideApp, s.Wide, s.W640H960} {
		if v != "" {
			return v
		}
	}
	return ""
}

// ---------------------------------------------------------------------------
// 用户与关注
// ---------------------------------------------------------------------------

// User 是当前登录用户。
type User struct {
	ID                   int64  `json:"id"`
	ScreenName           string `json:"screen_name"`
	Nickname             string `json:"nickname"`
	ProfileImage         string `json:"profile_image"`
	IdentificationStatus string `json:"identification_status"`
}

// CurrentUserResponse 是 /current_user 的响应。
type CurrentUserResponse struct {
	User User `json:"user"`
}

// Stock 是站点（fanclub 的载体）。
type Stock struct {
	ID                  int64     `json:"id"`
	Code                string    `json:"code"`
	Name                string    `json:"name"`
	Description         string    `json:"description"`
	OfficialURL         string    `json:"official_url"`
	CoverImage          *ImageSet `json:"cover_image"`
	IconImage           *ImageSet `json:"icon_image"`
	FollowStatus        bool      `json:"follow_status"`
	FollowerCount       int64     `json:"follower_count"`
	ActiveChatroomCount int64     `json:"active_chatroom_count"`
	Fanclub             *Fanclub  `json:"fanclub"`
}

// Fanclub 是粉丝俱乐部信息。
type Fanclub struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	SubdomainName   string `json:"subdomain_name"`
	OfficialURL     string `json:"official_url"`
	PublishedStatus string `json:"published_status"`
}

// Owner 是 feed_owner（关注列表里的站点主体）。
type Owner struct {
	ID           int64  `json:"id"`
	Code         string `json:"code"`
	Name         string `json:"name"`
	Country      string `json:"country"`
	Language     string `json:"language"`
	ThumbnailURL string `json:"thumbnail_url"`
	NowOnAirFlag bool   `json:"now_on_air_flag"`
	Stock        *Stock `json:"stock"`
}

// FollowsResponse 是 /current_user/follows 的响应。
type FollowsResponse struct {
	Owners []Owner `json:"owners"`
	Meta   Meta    `json:"meta"`
}

// Course 是会员等级定义。
type Course struct {
	ID                  int64  `json:"id"`
	Name                string `json:"name"`
	Label               string `json:"label"`
	Tier                int    `json:"tier"`
	DisclosureScopeCode string `json:"disclosure_scope_code"`
	FreeMembership      bool   `json:"free_membership"`
	Published           bool   `json:"published"`
}

// MemberCourse 是我已加入的会员等级。
type MemberCourse struct {
	Name                string  `json:"name"`
	Tier                int     `json:"tier"`
	DisclosureScopeCode string  `json:"disclosure_scope_code"`
	EndDatetime         *string `json:"end_datetime"`
	IsFree              bool    `json:"is_free"`
	Image               string  `json:"image"`
}

// CourseGroup 兼容 pro / club 两种站点结构。
type CourseGroup struct {
	Courses       []Course       `json:"courses"`
	MemberCourses []MemberCourse `json:"member_courses"`
}

// BaseOwnerResponse 是 /v2/base/owners/{code} 的响应。
type BaseOwnerResponse struct {
	FeedOwner Owner        `json:"feed_owner"`
	Stock     Stock        `json:"stock"`
	Fanclub   *Fanclub     `json:"fanclub"`
	Pro       *CourseGroup `json:"pro"`
	Club      *CourseGroup `json:"club"`
}

// Courses 返回站点定义的会员等级（兼容 pro / club）。
func (r *BaseOwnerResponse) Courses() []Course {
	if r == nil {
		return nil
	}
	if r.Pro != nil && len(r.Pro.Courses) > 0 {
		return r.Pro.Courses
	}
	if r.Club != nil && len(r.Club.Courses) > 0 {
		return r.Club.Courses
	}
	return nil
}

// MembershipResponse 是 /current_user/stocks/{code}/membership 的响应。
type MembershipResponse struct {
	Pro            *CourseGroup `json:"pro"`
	Club           *CourseGroup `json:"club"`
	Followed       bool         `json:"followed"`
	TotalPoint     int64        `json:"total_point"`
	AvailablePoint int64        `json:"available_point"`
}

// MemberCourses 返回我已加入的会员等级（兼容 pro / club）。
func (r *MembershipResponse) MemberCourses() []MemberCourse {
	if r == nil {
		return nil
	}
	if r.Pro != nil && len(r.Pro.MemberCourses) > 0 {
		return r.Pro.MemberCourses
	}
	if r.Club != nil && len(r.Club.MemberCourses) > 0 {
		return r.Club.MemberCourses
	}
	return nil
}

// ---------------------------------------------------------------------------
// 記事
// ---------------------------------------------------------------------------

// Article 是一篇記事。
type Article struct {
	ID                  int64           `json:"id"`
	ViaID               string          `json:"via_id"`
	Via                 string          `json:"via"`
	ViaName             string          `json:"via_name"`
	Tag                 string          `json:"tag"`
	SubTags             []string        `json:"sub_tags"`
	Title               string          `json:"title"`
	Body                string          `json:"body"`
	SanitizedBody       string          `json:"sanitized_body"`
	ImageURL            string          `json:"image_url"`
	PublishedAt         string          `json:"published_at"`
	UnpublishedAt       *string         `json:"unpublished_at"`
	PermanentURL        string          `json:"permanent_url"`
	SubdomainURL        string          `json:"subdomain_url"`
	DisclosureScopeCode string          `json:"disclosure_scope_code"`
	Authorized          bool            `json:"authorized"`
	ImageDownloadable   bool            `json:"image_downloadable"`
	ContentLikeCount    int64           `json:"content_like_count"`
	LikeCount           int64           `json:"like_count"`
	CommentCount        int64           `json:"comment_count"`
	RestrictCourseName  string          `json:"restrict_course_name"`
	Medias              json.RawMessage `json:"medias"`
	Raw                 json.RawMessage `json:"-"`
	// 以下字段由网页抓取补齐（正文抓取时一并记录真实翻页指向），API 不返回。
	NavPrevVia string `json:"-"`
	NavNextVia string `json:"-"`
	NavFetched bool   `json:"-"`
	// NavHead 表示这一篇当时没有 New articles 指向（分类里最新），出现新記事时要回查。
	NavHead bool `json:"-"`
}

// ArticleMeta 是記事列表的游标信息。
type ArticleMeta struct {
	CurrentCount   int   `json:"current_count"`
	MaxPublishedAt int64 `json:"max_published_at"`
	MinPublishedAt int64 `json:"min_published_at"`
	FirstID        int64 `json:"first_id"`
	LastID         int64 `json:"last_id"`
}

// ArticlesResponse 是記事列表响应。
type ArticlesResponse struct {
	Contents    []Article   `json:"contents"`
	ArticleMeta ArticleMeta `json:"article_meta"`
}

// ArticleDetailResponse 是記事详情响应。
type ArticleDetailResponse struct {
	Content Article `json:"content"`
}

// ---------------------------------------------------------------------------
// 聊天室
// ---------------------------------------------------------------------------

// ChatRoom 是一个聊天室。
type ChatRoom struct {
	ID                      int64           `json:"id"`
	Stock                   *Stock          `json:"stock"`
	Name                    string          `json:"name"`
	AgoraChannelName        string          `json:"agora_channel_name"`
	Thumbnail               string          `json:"thumbnail"`
	Status                  bool            `json:"status"`
	DisclosureScope         string          `json:"disclosure_scope"`
	DisclosureScopeCode     string          `json:"disclosure_scope_code"`
	PostableImage           bool            `json:"postable_image"`
	PostableVideo           bool            `json:"postable_video"`
	PostableMessage         bool            `json:"postable_message"`
	MembersViewable         bool            `json:"members_viewable"`
	UnreadCount             int64           `json:"unread_count"`
	Authorized              bool            `json:"authorized"`
	Notified                bool            `json:"notified"`
	LatestReadChatContentID int64           `json:"latest_read_chat_content_id"`
	RegistrationURL         *string         `json:"registration_url"`
	OwnFlag                 bool            `json:"own_flag"`
	PrimaryOwnerFlag        bool            `json:"primary_owner_flag"`
	SubownerFlag            bool            `json:"subowner_flag"`
	FeedOwnerCode           string          `json:"feed_owner_code"`
	MultipleCourseFlag      bool            `json:"multiple_course_flag"`
	Description             string          `json:"description"`
	TagList                 []string        `json:"tag_list"`
	ChatType                string          `json:"chat_type"`
	Tippable                bool            `json:"tippable"`
	CourseData              *Course         `json:"course_data"`
	Raw                     json.RawMessage `json:"-"`
}

// ChatRoomsResponse 是聊天室列表响应。
type ChatRoomsResponse struct {
	Chatrooms []ChatRoom `json:"chatrooms"`
	Meta      Meta       `json:"meta"`
}

// ChatUser 是消息发送者。
type ChatUser struct {
	ID           int64  `json:"id"`
	Nickname     string `json:"nickname"`
	ProfileImage string `json:"profile_image"`
	Active       bool   `json:"active"`
}

// ChatContent 是一条消息内容（一条 chat 可含多个 content）。
type ChatContent struct {
	ID              int64           `json:"id"`
	Status          string          `json:"status"`
	Type            string          `json:"type"`
	Reaction        json.RawMessage `json:"reaction"`
	CreatedAt       string          `json:"created_at"`
	Reply           json.RawMessage `json:"reply"`
	Mentions        json.RawMessage `json:"mentions"`
	Links           json.RawMessage `json:"links"`
	Body            string          `json:"body"`
	Language        string          `json:"language"`
	TranslatedBody  *string         `json:"translated_body"`
	ImageURL        string          `json:"image_url"`
	ImageWidth      int             `json:"image_width"`
	ImageHeight     int             `json:"image_height"`
	ThumbnailURL    string          `json:"thumbnail_url"`
	ThumbnailWidth  int             `json:"thumbnail_width"`
	ThumbnailHeight int             `json:"thumbnail_height"`
	// 视频（type=ChatVideo）专用字段；与图片字段互斥。
	// video_url 是不带预签名的 S3 公开直链，不会过期。
	VideoURL          string          `json:"video_url"`
	VideoThumbnailURL string          `json:"video_thumbnail_url"`
	VideoWidth        int             `json:"video_width"`
	VideoHeight       int             `json:"video_height"`
	Raw               json.RawMessage `json:"-"`
}

// Chat 是一条消息（聚合）。
type Chat struct {
	ID           int64           `json:"id"`
	User         ChatUser        `json:"user"`
	Type         string          `json:"type"`
	ChatContents []ChatContent   `json:"chat_contents"`
	OwnFlag      bool            `json:"own_flag"`
	OwnerFlag    bool            `json:"owner_flag"`
	CreatedAt    string          `json:"created_at"`
	Raw          json.RawMessage `json:"-"`
}

// ChatMeta 是聊天列表的元信息（都是 chat id，不是 content id）。
type ChatMeta struct {
	CurrentCount int   `json:"current_count"`
	MaxID        int64 `json:"max_id"`
	MinID        int64 `json:"min_id"`
	LatestID     int64 `json:"latest_id"`
	OldestID     int64 `json:"oldest_id"`
}

// ChatsQuery 是聊天分页参数。
//
// 语义（实测）：
//   - current_chat_content_id 是游标，必须用 chat_contents[].id（不是 chat id）；
//   - max_index   = 游标之后（更新）取多少条；
//   - since_index = 游标之前（更旧）取多少条；
//   - exclude_current_chat_content = 是否不含游标本身。
//
// 向后翻页：exclude=true, max_index=0,  since_index=N
// 向前翻页：exclude=true, max_index=N,  since_index=0
// 首屏：    exclude=false, max_index=N, since_index=N
// 不带游标：返回最新一页。
type ChatsQuery struct {
	RoomID     int64
	Cursor     int64
	Exclude    bool
	MaxIndex   int
	SinceIndex int
}

// BroadcastingsResponse 是直播列表响应（元素结构未确认，保留原始 JSON）。
type BroadcastingsResponse struct {
	Broadcastings []json.RawMessage `json:"broadcastings"`
	Meta          Meta              `json:"meta"`
}

// NowOnAirResponse 是当前直播响应。
type NowOnAirResponse struct {
	Broadcasting json.RawMessage `json:"broadcasting"`
}

// ---------------------------------------------------------------------------
// 接口方法
// ---------------------------------------------------------------------------

// CurrentUser 取当前用户信息。
func (c *Client) CurrentUser() (*User, error) {
	var out CurrentUserResponse
	if err := c.APIGet("/current_user", nil, &out); err != nil {
		return nil, err
	}
	return &out.User, nil
}

// Follows 取关注的站点列表。
func (c *Client) Follows(page, per int) (*FollowsResponse, error) {
	q := url.Values{}
	if per > 0 {
		q.Set("per", strconv.Itoa(per))
	}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	q.Set("sort", "live")
	var out FollowsResponse
	if err := c.APIGet("/current_user/follows", q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// AllFollows 翻页取全部关注。
func (c *Client) AllFollows() ([]Owner, error) {
	var all []Owner
	page := 1
	for {
		resp, err := c.Follows(page, 21)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Owners...)
		if resp.Meta.NextPage == 0 || page >= resp.Meta.TotalPages || len(resp.Owners) == 0 {
			break
		}
		page = resp.Meta.NextPage
	}
	return all, nil
}

// BaseOwner 取站点完整信息（含 stock.code 与 fanclub.subdomain_name）。
func (c *Client) BaseOwner(ownerCode string) (*BaseOwnerResponse, error) {
	q := url.Values{}
	q.Set("feed_owner", "true")
	var out BaseOwnerResponse
	if err := c.APIGet("/v2/base/owners/"+ownerCode, q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// Membership 取我在该站点的会员状态。
func (c *Client) Membership(ownerCode string) (*MembershipResponse, error) {
	q := url.Values{}
	q.Set("feed_owner", "true")
	var out MembershipResponse
	if err := c.APIGet("/current_user/stocks/"+ownerCode+"/membership", q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// OwnerContents 取站点的記事列表（字段最全，含 body）。
func (c *Client) OwnerContents(ownerCode string, limit int) (*ArticlesResponse, error) {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	body, err := c.APIGetRaw("/owners/"+ownerCode+"/contents", q)
	if err != nil {
		return nil, err
	}
	return parseArticles(body)
}

// FeedContents 取当前用户视角的記事列表（路径参数是 stock.code）。
func (c *Client) FeedContents(stockCode string, limit int) (*ArticlesResponse, error) {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(limit))
	body, err := c.APIGetRaw("/current_user/stocks/"+stockCode+"/feed_contents", q)
	if err != nil {
		return nil, err
	}
	return parseArticles(body)
}

func parseArticles(body []byte) (*ArticlesResponse, error) {
	var raw struct {
		Contents    []json.RawMessage `json:"contents"`
		ArticleMeta ArticleMeta       `json:"article_meta"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析记事列表失败: %v", err)
	}
	out := &ArticlesResponse{ArticleMeta: raw.ArticleMeta}
	for _, item := range raw.Contents {
		var a Article
		if err := json.Unmarshal(item, &a); err != nil {
			return nil, fmt.Errorf("解析记事失败: %v", err)
		}
		a.Raw = item
		out.Contents = append(out.Contents, a)
	}
	return out, nil
}

// Chatrooms 取聊天室列表。skipUnread=false 才会返回真实未读数。
func (c *Client) Chatrooms(stockSlug string, skipUnread bool) (*ChatRoomsResponse, error) {
	q := url.Values{}
	q.Set("chat_type", "group,private")
	q.Set("results", "all")
	if skipUnread {
		q.Set("skip_unread_count", "true")
	} else {
		q.Set("skip_unread_count", "false")
	}
	body, err := c.APIGetRaw("/stocks/"+stockSlug+"/chatrooms", q)
	if err != nil {
		return nil, err
	}
	var raw struct {
		Chatrooms []json.RawMessage `json:"chatrooms"`
		Meta      Meta              `json:"meta"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, fmt.Errorf("解析聊天室列表失败: %v", err)
	}
	out := &ChatRoomsResponse{Meta: raw.Meta}
	for _, item := range raw.Chatrooms {
		var r ChatRoom
		if err := json.Unmarshal(item, &r); err != nil {
			return nil, fmt.Errorf("解析聊天室失败: %v", err)
		}
		r.Raw = item
		out.Chatrooms = append(out.Chatrooms, r)
	}
	return out, nil
}

// Chats 取聊天消息（注意路径是单数 chatroom）。
func (c *Client) Chats(stockSlug string, q ChatsQuery) ([]Chat, *ChatMeta, error) {
	vals := url.Values{}
	vals.Set("chatroom_id", strconv.FormatInt(q.RoomID, 10))
	vals.Set("lang", "ja")
	vals.Set("status", "active")
	if q.Cursor > 0 {
		vals.Set("current_chat_content_id", strconv.FormatInt(q.Cursor, 10))
		if q.Exclude {
			vals.Set("exclude_current_chat_content", "true")
		} else {
			vals.Set("exclude_current_chat_content", "false")
		}
		vals.Set("max_index", strconv.Itoa(q.MaxIndex))
		vals.Set("since_index", strconv.Itoa(q.SinceIndex))
	}

	body, err := c.APIGetRaw("/stocks/"+stockSlug+"/chatroom/chats", vals)
	if err != nil {
		return nil, nil, err
	}
	var raw struct {
		Chats []json.RawMessage `json:"chats"`
		Meta  ChatMeta          `json:"meta"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, nil, fmt.Errorf("解析聊天消息失败: %v", err)
	}
	chats := make([]Chat, 0, len(raw.Chats))
	for _, item := range raw.Chats {
		var ch Chat
		if err := json.Unmarshal(item, &ch); err != nil {
			return nil, nil, fmt.Errorf("解析聊天消息失败: %v", err)
		}
		ch.Raw = item
		// 单条 content 的原始 JSON 直接取接口返回值。
		// 不能用 json.Marshal(结构体) 重新序列化——那样结构体里没有的字段
		// （例如视频的 video_url）会被丢掉，raw_json 就不再是完整快照。
		var rawContents struct {
			ChatContents []json.RawMessage `json:"chat_contents"`
		}
		if err := json.Unmarshal(item, &rawContents); err == nil {
			for i := range ch.ChatContents {
				if i < len(rawContents.ChatContents) {
					ch.ChatContents[i].Raw = rawContents.ChatContents[i]
				}
			}
		}
		for i := range ch.ChatContents {
			if len(ch.ChatContents[i].Raw) == 0 {
				if b, err := json.Marshal(ch.ChatContents[i]); err == nil {
					ch.ChatContents[i].Raw = b
				}
			}
		}
		chats = append(chats, ch)
	}
	return chats, &raw.Meta, nil
}

// Broadcastings 取直播列表。
func (c *Client) Broadcastings(subdomain string, page, per int) (*BroadcastingsResponse, error) {
	q := url.Values{}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if per > 0 {
		q.Set("per", strconv.Itoa(per))
	}
	var out BroadcastingsResponse
	if err := c.APIGet("/fanclubs/"+subdomain+"/broadcastings", q, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// NowOnAir 取当前正在直播的信息。
func (c *Client) NowOnAir(subdomain string) (*NowOnAirResponse, error) {
	var out NowOnAirResponse
	if err := c.APIGet("/fanclubs/"+subdomain+"/broadcastings/now_on_air", nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
