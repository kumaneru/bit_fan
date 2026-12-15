package bitfan

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"bit_fan/config"
)

// ErrMediaSignatureExpired 表示媒体下载返回 403 且响应体是 "URL signature expired"：
// S3/CDN 预签名链接过期，需要换新链接再下（不是 WAF 拦截，也不是永久失败）。
var ErrMediaSignatureExpired = errors.New("下载返回 403 Forbidden：URL signature expired")
var metaTag = regexp.MustCompile(`(?i)(<meta\s+(?:[^>"']|"[^"]*"|'[^']*')*?)/?>`)

// RetryArticleCover 在 Instagram 封面签名过期时获取同一张封面的新地址。
func (c *Client) RetryArticleCover(articleID int64, pageURL, expiredURL string, downloadErr error) ([]byte, string, error) {
	if !errors.Is(downloadErr, ErrMediaSignatureExpired) {
		return nil, "", downloadErr
	}
	expired, err := url.Parse(expiredURL)
	if err != nil || !isInstagramCDN(expired) {
		return nil, "", downloadErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if preview := c.articlePageCover(ctx, pageURL); isUpdatedInstagramCover(preview, expired) {
		body, contentType, err := c.DownloadBytes(preview)
		if !errors.Is(err, ErrMediaSignatureExpired) {
			return body, contentType, err
		}
	}
	if articleID <= 0 {
		return nil, "", downloadErr
	}
	fresh := c.refreshArticleCoverURL(ctx, articleID, expired)
	if fresh == "" {
		return nil, "", downloadErr
	}
	return c.DownloadBytes(fresh)
}

func isUpdatedInstagramCover(rawURL string, expired *url.URL) bool {
	fresh, err := url.Parse(rawURL)
	// 同一张封面可以换到另一个 Instagram CDN 节点。离线页面仍使用原 URL 的去重键。
	return err == nil && isInstagramCDN(fresh) && fresh.EscapedPath() == expired.EscapedPath() &&
		fresh.RawQuery != "" && (fresh.Host != expired.Host || fresh.RawQuery != expired.RawQuery)
}

func isInstagramCDN(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Port() == "" &&
		strings.HasSuffix(u.Hostname(), ".cdninstagram.com")
}

func (c *Client) articlePageCover(ctx context.Context, pageURL string) string {
	page, err := url.Parse(pageURL)
	if err != nil || page.Scheme != "https" || page.User != nil || page.Port() != "" ||
		(page.Hostname() != "bitfan.id" && !strings.HasSuffix(page.Hostname(), ".bitfan.id")) {
		return ""
	}
	body := c.publicCoverResponse(ctx, http.MethodGet, pageURL, "text/html")
	if body == nil {
		return ""
	}
	defer body.Close()
	return articlePreviewImage(io.LimitReader(body, 1<<20))
}

// refreshArticleCoverURL 调用 Bitfan 网页在 Instagram 图片加载失败时使用的接口。
func (c *Client) refreshArticleCoverURL(ctx context.Context, articleID int64, expired *url.URL) string {
	refreshURL := config.APIBaseURL + "/contents/" + strconv.FormatInt(articleID, 10) + "/refresh"
	body := c.publicCoverResponse(ctx, http.MethodPut, refreshURL, "application/json")
	if body == nil {
		return ""
	}
	defer body.Close()

	var response struct {
		Content struct {
			ID     int64 `json:"id"`
			Medias []struct {
				OriginalURL string `json:"original_url"`
				ImageURL    string `json:"image_url"`
				URL         string `json:"url"`
			} `json:"medias"`
		} `json:"content"`
	}
	if err := json.NewDecoder(io.LimitReader(body, 2<<20)).Decode(&response); err != nil ||
		response.Content.ID != articleID {
		return ""
	}
	for _, media := range response.Content.Medias {
		for _, candidate := range []string{media.OriginalURL, media.ImageURL, media.URL} {
			if isUpdatedInstagramCover(candidate, expired) {
				return candidate
			}
		}
	}
	return ""
}

func (c *Client) publicCoverResponse(ctx context.Context, method, rawURL, accept string) io.ReadCloser {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", config.WebUserAgent)
	req.Header.Set("Accept", accept)
	// 这两个请求与未登录时浏览 Bitfan 一样，无需发送 Cookie。
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil
	}
	return resp.Body
}

func articlePreviewImage(body io.Reader) string {
	page, err := io.ReadAll(body)
	if err != nil {
		return ""
	}
	// 将 Bitfan 带引号的 meta 标签转成自闭合标签，以读取属性和解码实体。
	for _, match := range metaTag.FindAllSubmatch(page, -1) {
		tag := string(match[1])
		if !strings.Contains(tag, "og:image") {
			continue
		}
		var meta struct {
			Property string `xml:"property,attr"`
			Content  string `xml:"content,attr"`
		}
		if err := xml.Unmarshal([]byte(tag+"/>"), &meta); err == nil && meta.Property == "og:image" && meta.Content != "" {
			return meta.Content
		}
	}
	return ""
}
