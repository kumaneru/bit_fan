package bitfan

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
)

// ---------------------------------------------------------------------------
// 直播
// ---------------------------------------------------------------------------

// BroadcastingArchive 是直播回放（归档）信息。
//
// 字段名在接口里有两套写法：下划线（upload_status / src_url）与驼峰（audioUrl），
// 这里两套都解析，原始 JSON 另存一份。
//
// 视频型回放的标识字段（videoId / privacyHash / eventId）**没有解析**：
// 截至 2026-12-08，关注的 3 个 fc 只出现过 RadioBroadcasting，
// 这些字段从未在真实响应里出现过，等真的遇到视频型直播再补。
type BroadcastingArchive struct {
	UploadStatus      string  `json:"upload_status"`
	ShowStatus        bool    `json:"show_status"`
	ShowStartDatetime *string `json:"show_start_datetime"`
	ShowEndDatetime   *string `json:"show_end_datetime"`
	URL               *string `json:"url"`
	SrcURL            string  `json:"src_url"`
	// AudioURL 是电台型直播结束后生成的音频直链。
	AudioURL string `json:"audioUrl"`
}

// Available 判断回放是否已经可用（有可下载的媒体地址）。
//
// 注意：URL（…/broadcasting_archive）是**需要登录 cookie 的 HTML 页面**，
// 实测不带 cookie 一律 401，不能当媒体直链，所以不算「可用」。
func (a *BroadcastingArchive) Available() bool {
	if a == nil {
		return false
	}
	return a.SrcURL != "" || a.AudioURL != ""
}

// Broadcasting 是一场直播。
type Broadcasting struct {
	ID                     int64                `json:"id"`
	URLToken               string               `json:"url_token"`
	URL                    string               `json:"url"`
	GuestURLToken          string               `json:"guest_url_token"`
	Title                  string               `json:"title"`
	Description            string               `json:"description"`
	Type                   string               `json:"type"`
	Status                 string               `json:"status"`
	StatusName             string               `json:"status_name"`
	ScheduledStartDatetime string               `json:"scheduled_start_datetime"`
	ActualStartDatetime    string               `json:"actual_start_datetime"`
	DisclosureScope        string               `json:"disclosure_scope"`
	DisclosureScopeCode    string               `json:"disclosure_scope_code"`
	Authorized             bool                 `json:"authorized"`
	Thumbnail              string               `json:"thumbnail"`
	OriginalThumbnail      string               `json:"original_thumbnail"`
	Tippable               bool                 `json:"tippable"`
	FeedOwnerCode          string               `json:"feed_owner_code"`
	HostIDs                []int64              `json:"host_ids"`
	Archive                *BroadcastingArchive `json:"broadcasting_archive"`
	ProCourseData          json.RawMessage      `json:"pro_course_data"`
	Raw                    json.RawMessage      `json:"-"`
}

// OnAir 判断是否正在直播。
func (b *Broadcasting) OnAir() bool {
	return b != nil && b.Status == "on_air"
}

// Ended 判断直播是否已经结束。
//
// 用白名单而不是 `!= "on_air"`：空串、接口异常值或将来新增的中间态
// （如 scheduled）都不应被当成「已下播」而提前收尾。
func (b *Broadcasting) Ended() bool {
	return b != nil && b.Status == "successful"
}

// IsVideo 判断是否为带画面的直播类型。
func (b *Broadcasting) IsVideo() bool {
	if b == nil {
		return false
	}
	switch b.Type {
	case "RadioBroadcasting":
		return false
	}
	return true
}

// BroadcastComment 是一条直播评论或打赏。
//
// amount / currency 非空表示这是一条打赏；heart_count 是点赞数。
type BroadcastComment struct {
	ID   int64 `json:"id"`
	User struct {
		ID           int64  `json:"id"`
		Nickname     string `json:"nickname"`
		ProfileImage string `json:"profile_image"`
		// ProfileImageName 是接口额外返回的头像文件名（代码原先未解析）。
		ProfileImageName string `json:"profile_image_name"`
		Active           bool   `json:"active"`
	} `json:"user"`
	OwnFlag      bool            `json:"own_flag"`
	OwnerFlag    bool            `json:"owner_flag"`
	Body         string          `json:"body"`
	HeartCount   *int64          `json:"heart_count"`
	Amount       *float64        `json:"amount"` // 接口对带小数的金额返回 160.0，用 int64 会整页解析失败
	Currency     *string         `json:"currency"`
	CampaignID   *int64          `json:"campaign_id"`
	CampaignCode *string         `json:"campaign_code"`
	CreatedAt    string          `json:"created_at"`
	Raw          json.RawMessage `json:"-"`
}

// IsTip 判断这条评论是否带打赏金额。
func (c *BroadcastComment) IsTip() bool {
	return c.Amount != nil && *c.Amount != 0
}

// AmountValue 返回打赏金额（无打赏时为 0）。
func (c *BroadcastComment) AmountValue() int64 {
	if c.Amount == nil {
		return 0
	}
	return int64(math.Round(*c.Amount))
}

// HeartValue 返回点赞数（无数据时为 0）。
func (c *BroadcastComment) HeartValue() int64 {
	if c.HeartCount == nil {
		return 0
	}
	return *c.HeartCount
}

// parseBroadcasting 从响应体里取出直播对象。
// 兼容 {"broadcasting": {...}}、{"broadcasting": null} 与直接返回对象三种形态。
func parseBroadcasting(body []byte) (*Broadcasting, error) {
	var probe struct {
		Broadcasting json.RawMessage `json:"broadcasting"`
	}
	if err := json.Unmarshal(body, &probe); err == nil && len(probe.Broadcasting) > 0 {
		if string(probe.Broadcasting) == "null" {
			return nil, nil
		}
		body = probe.Broadcasting
	}
	var b Broadcasting
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, fmt.Errorf("解析直播信息失败: %v", err)
	}
	b.Raw = body
	// 回放字段名不统一，原始 JSON 里再兜一遍驼峰写法。
	if b.Archive != nil && !b.Archive.Available() {
		var loose map[string]any
		if json.Unmarshal(body, &loose) == nil {
			if arch, ok := loose["broadcasting_archive"].(map[string]any); ok {
				fillArchiveLoose(b.Archive, arch)
			}
		}
	}
	return &b, nil
}

func fillArchiveLoose(dst *BroadcastingArchive, src map[string]any) {
	str := func(keys ...string) string {
		for _, k := range keys {
			if v, ok := src[k].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
	if dst.AudioURL == "" {
		dst.AudioURL = str("audio_url", "audioUrl")
	}
	if dst.SrcURL == "" {
		dst.SrcURL = str("srcUrl", "src_url")
	}
	if dst.URL == nil {
		if v := str("url"); v != "" {
			dst.URL = &v
		}
	}
}

// ParseBroadcasting 解析一段直播 JSON（列表元素或详情响应）。
func ParseBroadcasting(body []byte) (*Broadcasting, error) { return parseBroadcasting(body) }

// NowOnAirDetail 取当前正在直播的完整信息；没有直播时返回 (nil, nil)。
func (c *Client) NowOnAirDetail(subdomain string) (*Broadcasting, error) {
	body, err := c.APIGetRaw("/fanclubs/"+subdomain+"/broadcastings/now_on_air", nil)
	if err != nil {
		return nil, err
	}
	return parseBroadcasting(body)
}

// BroadcastingDetail 用 url_token 取直播详情（比 now_on_air 多 host_ids）。
func (c *Client) BroadcastingDetail(subdomain, urlToken string) (*Broadcasting, error) {
	body, err := c.APIGetRaw("/fanclubs/"+subdomain+"/broadcastings/"+urlToken, nil)
	if err != nil {
		return nil, err
	}
	return parseBroadcasting(body)
}

// BroadcastingStatus 取直播状态（最轻量的轮询接口）。
//
// 实测取值：on_air（直播中）/ successful（已结束）。
// 注意这个接口比 detail 和直播页 HTML **滞后约 36 秒**，只轮它会晚收尾。
func (c *Client) BroadcastingStatus(subdomain, urlToken string) (string, error) {
	var out struct {
		Status string `json:"status"`
	}
	if err := c.APIGet("/fanclubs/"+subdomain+"/broadcastings/"+urlToken+"/status", nil, &out); err != nil {
		return "", err
	}
	return out.Status, nil
}

// BroadcastingComments 取一页直播评论。
//
// order 取 latest（默认）或 oldest；onlyTip 为 true 时只返回打赏。
func (c *Client) BroadcastingComments(subdomain, urlToken string, page int, order string, onlyTip bool) ([]BroadcastComment, *Meta, error) {
	q := url.Values{}
	if page > 0 {
		q.Set("page", strconv.Itoa(page))
	}
	if order != "" {
		q.Set("order", order)
	}
	if onlyTip {
		q.Set("only_tip", "1")
	}
	body, err := c.APIGetRaw("/fanclubs/"+subdomain+"/broadcastings/"+urlToken+"/broadcasting_comments", q)
	if err != nil {
		return nil, nil, err
	}
	var raw struct {
		Comments []json.RawMessage `json:"broadcasting_comments"`
		Meta     Meta              `json:"meta"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, nil, fmt.Errorf("解析直播评论失败: %v", err)
	}
	out := make([]BroadcastComment, 0, len(raw.Comments))
	for _, item := range raw.Comments {
		var cm BroadcastComment
		if err := json.Unmarshal(item, &cm); err != nil {
			return nil, nil, fmt.Errorf("解析直播评论失败: %v", err)
		}
		cm.Raw = item
		out = append(out, cm)
	}
	return out, &raw.Meta, nil
}

// AllBroadcastingComments 翻页取直播评论，每取一页回调一次（便于边抓边落库）。
//
// maxPages <= 0 表示不限页数；known 用于跳过本地已有的 id（返回是否还有新内容）。
//
// 终止条件**只信 meta.next_page**：实测 meta.total_pages 不可靠——
// 每翻一页 total_pages 都等于 current_page + 1，只有最后一页才等于真实总页数
// （实测一场直播 24 页 / 2301 条，第 1 页却报 total_pages=2）。
// 用 `page >= meta.TotalPages` 会在接口某天返回 total_pages == current_page 时漏页。
func (c *Client) AllBroadcastingComments(subdomain, urlToken string, order string, maxPages int, onPage func([]BroadcastComment) error) error {
	page := 1
	for {
		comments, meta, err := c.BroadcastingComments(subdomain, urlToken, page, order, false)
		if err != nil {
			return err
		}
		if len(comments) == 0 {
			return nil
		}
		if onPage != nil {
			if err := onPage(comments); err != nil {
				return err
			}
		}
		if meta == nil || meta.NextPage == 0 {
			return nil
		}
		if maxPages > 0 && page >= maxPages {
			return nil
		}
		page = meta.NextPage
	}
}
