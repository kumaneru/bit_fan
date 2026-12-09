package bitfan

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"
)

// ---------------------------------------------------------------------------
// 記事正文（含图片）
// ---------------------------------------------------------------------------
//
// App API 的 contents 列表有两个坑：
//   - body 恒为空字符串；
//   - sanitized_body 是纯文本，图片被剥掉。
//
// 但站点网页把正文渲染成 <div class="p-clubArticle__content">…</div>，
// 里面的 <img src=...> 才是正文配图。这里只取这个容器，
// 不取封面、头像与上下篇导航的缩略图。
//
// 翻页导航同样只在网页里：底部 <div class="c-clubPaginationA"> 的两个链接
// （prev = New articles 更新的、next = Old posts 更早的）给出真实指向。
// 网站不按 Tag 分组，且拼写错误的 Infomation 与 Information 会混排，
// 所以本地不能按 Tag 推导，必须抓网页记录指向。

var (
	reArticleContentOpen = regexp.MustCompile(`(?i)<div[^>]*\bclass=["'][^"']*\bp-clubArticle__content\b[^"']*["'][^>]*>`)
	reArticleDiv         = regexp.MustCompile(`(?i)<div\b|</div>`)
	reArticleTagBlock    = regexp.MustCompile(`(?is)<(?:script|style|noscript)\b[^>]*>.*?</(?:script|style|noscript)\s*>|<(?:script|style|noscript)\b[^>]*/>`)
	reIframeBlock        = regexp.MustCompile(`(?is)<iframe\b[^>]*>.*?</iframe\s*>|<iframe\b[^>]*/?>`)
	reVimeoIframe        = regexp.MustCompile(`(?i)player\.vimeo\.com/video/\d+`)
	reVimeoID            = regexp.MustCompile(`(?i)player\.vimeo\.com/video/(\d+)`)
	reEventHandler       = regexp.MustCompile(`(?i)\son[a-z]+\s*=\s*(?:"[^"]*"|'[^']*'|[^\s>]+)`)
	reBodyImgSrc         = regexp.MustCompile(`(?i)(<img\b[^>]*\bsrc\s*=\s*)(["'])([^"']*)(["'])`)
	reNavAnchor          = regexp.MustCompile(`(?is)<a\b[^>]*\bc-clubPaginationA__(prev|next)\b[^>]*>`)
	reNavHref            = regexp.MustCompile(`(?i)\bhref\s*=\s*["']([^"']+)["']`)
	reNavVia             = regexp.MustCompile(`(?:^|/)contents/(\d+)`)
)

// ExtractVimeoIDs 从正文 HTML 里提取所有嵌入的 Vimeo 视频 ID（去重、保持出现顺序）。
// bitfan 的記事正文用 <iframe src="//player.vimeo.com/video/<id>"> 嵌视频。
func ExtractVimeoIDs(body string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range reVimeoID.FindAllStringSubmatch(body, -1) {
		if len(m) < 2 || seen[m[1]] {
			continue
		}
		seen[m[1]] = true
		out = append(out, m[1])
	}
	return out
}

// ArticleNavRef 是記事网页底部「上一篇 / 下一篇」的真实指向（via_id）。
type ArticleNavRef struct {
	PrevVia string // 原文 New articles：更近发布的一篇
	NextVia string // 原文 Old posts：更早发布的一篇
}

// ArticleBodyHTML 从記事网页取回含 <img> 的正文 HTML。
func (c *Client) ArticleBodyHTML(pageURL string) (string, error) {
	body, _, err := c.ArticlePage(pageURL)
	return body, err
}

// ArticlePage 用一次网页请求同时取回正文 HTML 与真实翻页指向。
func (c *Client) ArticlePage(pageURL string) (string, ArticleNavRef, error) {
	u, err := url.Parse(pageURL)
	if err != nil || u.Scheme != "https" || u.User != nil ||
		(u.Hostname() != "bitfan.id" && !strings.HasSuffix(u.Hostname(), ".bitfan.id")) {
		return "", ArticleNavRef{}, fmt.Errorf("不是 bitfan 記事地址: %s", pageURL)
	}
	_, page, err := c.WebRequest("GET", pageURL, nil, map[string]string{"Accept": "text/html"})
	if err != nil {
		return "", ArticleNavRef{}, err
	}
	body := extractArticleBodyHTML(string(page), pageURL)
	if body == "" {
		return "", ArticleNavRef{}, fmt.Errorf("页面里没有正文容器: %s", pageURL)
	}
	return body, extractArticleNavRefs(string(page)), nil
}

// extractArticleNavRefs 从网页 HTML 里提取底部翻页链接指向的 via_id。
func extractArticleNavRefs(page string) ArticleNavRef {
	var out ArticleNavRef
	for _, a := range reNavAnchor.FindAllString(page, -1) {
		kind := "prev"
		if strings.Contains(a, "c-clubPaginationA__next") {
			kind = "next"
		}
		m := reNavHref.FindStringSubmatch(a)
		if len(m) < 2 {
			continue
		}
		via := reNavVia.FindStringSubmatch(m[1])
		if len(via) < 2 {
			continue
		}
		if kind == "prev" {
			out.PrevVia = via[1]
		} else {
			out.NextVia = via[1]
		}
	}
	return out
}

// extractArticleBodyHTML 从网页 HTML 中截取正文容器，并把图片地址转成绝对地址。
func extractArticleBodyHTML(page, pageURL string) string {
	open := reArticleContentOpen.FindStringIndex(page)
	if open == nil {
		return ""
	}
	start := open[1]
	depth := 1
	end := -1
	for _, loc := range reArticleDiv.FindAllStringIndex(page[start:], -1) {
		tag := page[start+loc[0] : start+loc[1]]
		if strings.HasPrefix(strings.ToLower(tag), "</div") {
			depth--
		} else {
			depth++
		}
		if depth == 0 {
			end = start + loc[0]
			break
		}
	}
	if end < 0 {
		return ""
	}
	inner := page[start:end]
	if strings.TrimSpace(inner) == "" {
		return ""
	}

	// 去掉脚本 / 样式与事件处理器；iframe 只保留 Vimeo 视频（其余嵌入剥掉），
	// 这样视频链接能带进离线页，导出时再换成本地 mp4 播放标签。
	inner = reArticleTagBlock.ReplaceAllString(inner, "")
	inner = reIframeBlock.ReplaceAllStringFunc(inner, func(tag string) string {
		if reVimeoIframe.MatchString(tag) {
			return tag
		}
		return ""
	})
	inner = reEventHandler.ReplaceAllString(inner, "")

	base, err := url.Parse(pageURL)
	if err == nil {
		inner = reBodyImgSrc.ReplaceAllStringFunc(inner, func(tag string) string {
			m := reBodyImgSrc.FindStringSubmatch(tag)
			if len(m) < 4 {
				return tag
			}
			src := strings.TrimSpace(html.UnescapeString(m[3]))
			if strings.HasPrefix(strings.ToLower(src), "data:") {
				return "" // 内联 base64 图片不入离线页，避免正文 HTML 膨胀
			}
			if src == "" {
				return tag
			}
			abs, err := base.Parse(src)
			if err != nil || !abs.IsAbs() {
				return tag
			}
			return m[1] + m[2] + abs.String() + m[4]
		})
	}
	return strings.TrimSpace(inner)
}
