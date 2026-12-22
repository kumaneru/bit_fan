package service

import (
	"fmt"
	"html"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// exportArticles 把某站点的全部記事各写成一份 HTML（放在 <fc>/articles/ 下，
// 与配图同目录，图片用相对路径引用），并生成 index.html 方便浏览。
// 编号按发布时间从旧到新递增（最旧 001），新記事只会往后加号，旧文件编号不变。
func (s *Syncer) exportArticles(owner *dal.Owner) error {
	articles, err := dal.ListArticles(owner.Code)
	if err != nil {
		return err
	}
	if len(articles) == 0 {
		return nil
	}
	dir := filepath.Join(s.mediaRoot(), owner.DirName, "articles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	// 先收集每篇的文件名与本地媒体映射，供下一篇导航复用邻居的封面缩略图。
	names := make([]string, len(articles))
	locals := make([]map[string]string, len(articles))
	for i := range articles {
		a := &articles[i]
		media, err := dal.MediaBySource("article", a.ID)
		if err != nil {
			return err
		}
		locals[i] = localMediaMap(media)
		names[i] = articleFileName(a, i+1)
	}
	navs := buildArticleNavs(articles, names, locals)

	entries := make([]indexEntry, 0, len(articles))
	current := map[string]bool{}
	for i := range articles {
		a := &articles[i]
		no := i + 1
		name := names[i]
		if err := os.WriteFile(filepath.Join(dir, name), []byte(renderArticle(a, no, locals[i], navs[i])), 0o644); err != nil {
			return err
		}
		current[name] = true
		entries = append(entries, indexEntry{
			No:         no,
			FileName:   name,
			Title:      a.Title,
			Time:       articleTimeText(a),
			Tag:        a.Tag,
			Scope:      scopeLabel(a),
			NeedCourse: needCourse(a),
		})
	}
	// 列表页按时间倒序展示（最新在上），编号保持不变。
	for l, r := 0, len(entries)-1; l < r; l, r = l+1, r-1 {
		entries[l], entries[r] = entries[r], entries[l]
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(renderIndex(owner, entries)), 0o644); err != nil {
		return err
	}
	if err := s.exportYouTubeIndex(owner, articles, names, locals); err != nil {
		return err
	}
	if removed := removeStaleArticleHTML(dir, current); removed > 0 {
		s.logf("  清理旧記事 HTML %d 份", removed)
	}
	if !s.Incremental || s.articlesChanged[owner.Code] {
		s.logf("  記事 HTML %d 份 → %s", len(entries), dir)
	}
	return nil
}

// reArticleHTML 匹配本程序生成的記事 HTML 文件名（含带编号与旧的无编号两种）。
var reArticleHTML = regexp.MustCompile(`^(\d{3}_)?\d{8}_\d{6}_.+\.html$`)

// removeStaleArticleHTML 删除重新编号或改标题后遗留的旧文件。
func removeStaleArticleHTML(dir string, current map[string]bool) int {
	files, err := filepath.Glob(filepath.Join(dir, "*.html"))
	if err != nil {
		return 0
	}
	removed := 0
	for _, f := range files {
		base := filepath.Base(f)
		if current[base] || !reArticleHTML.MatchString(base) {
			continue
		}
		if err := os.Remove(f); err == nil {
			removed++
		}
	}
	return removed
}

// mediaRoot 返回媒体根目录。
func (s *Syncer) mediaRoot() string {
	if s.Downloader != nil {
		return s.Downloader.Root
	}
	return config.MediaRoot()
}

// localMediaMap 建立「去掉 query 的 URL → 本地相对路径」映射，只收录确实存在的文件。
func localMediaMap(media []dal.Media) map[string]string {
	out := map[string]string{}
	for _, m := range media {
		if m.LocalPath == "" || m.FileName == "" || m.URLKey == "" {
			continue
		}
		if !utils.FileExists(m.LocalPath) {
			continue
		}
		// SubDir 形如 articles/cover_images 或 articles/body_images，这里转成相对 articles/ 的路径。
		// 必须去掉斜杠：path.Join("/body_images", f) 会得到 "/body_images/f"，
		// 离线 HTML 里变成从磁盘根目录找文件，图片必然加载不出来。
		rel := strings.TrimPrefix(m.SubDir, "articles")
		rel = strings.TrimPrefix(rel, "/")
		out[m.URLKey] = path.Join(rel, m.FileName)
	}
	return out
}

// articleNavLink 是离线页上一篇 / 下一篇的一条链接。
type articleNavLink struct {
	FileName string // 同目录下的本地 HTML 文件名（已 PathEscape）
	Title    string
	Thumb    string // 邻居封面图相对 articles/ 的路径，没有则为空
	Tag      string // 邻居的分类（一般与当前篇相同）
}

type articleNav struct {
	Newer *articleNavLink // 更近发布的一篇（原文 New articles）
	Older *articleNavLink // 更早发布的一篇（原文 Old posts）
}

// buildArticleNavs 按原网页记录的真实指向生成每篇的上一篇 / 下一篇。
// articles 已按发布时间从旧到新排序；mkLink 用目标文章 via_id 关联到本地文件。
//
// 网站的翻页是一条时间线，不按 Tag 分组，拼写错误的 Infomation 与 Information
// 也混排，所以不能本地按 Tag 推导。抓正文时把网页底部 c-clubPaginationA 的
// 两个指向（prev=New articles 更新的、next=Old posts 更早的）存进 DB，导出时照此关联。
// 老数据还没抓过导航（NavFetched=false）时，降级为按 Tag 分组，避免翻页消失。
func buildArticleNavs(articles []dal.Article, names []string, locals []map[string]string) []articleNav {
	navs := make([]articleNav, len(articles))
	viaIndex := make(map[string]int, len(articles))
	byTag := map[string][]int{}
	for i, a := range articles {
		viaIndex[a.ViaID] = i
		byTag[a.Tag] = append(byTag[a.Tag], i)
	}
	mkLink := func(j int) *articleNavLink {
		a := &articles[j]
		l := &articleNavLink{FileName: url.PathEscape(names[j]), Title: a.Title, Tag: a.Tag}
		if j < len(locals) {
			if rel, ok := locals[j][utils.URLKey(a.ImageURL)]; ok {
				l.Thumb = rel
			}
		}
		return l
	}
	// 老数据降级：同 Tag 内按发布时间相邻互为导航。
	fallback := func(i int) articleNav {
		var n articleNav
		idxs := byTag[articles[i].Tag]
		for k, j := range idxs {
			if j != i {
				continue
			}
			if k > 0 {
				n.Older = mkLink(idxs[k-1])
			}
			if k+1 < len(idxs) {
				n.Newer = mkLink(idxs[k+1])
			}
		}
		return n
	}

	for i, a := range articles {
		if !a.NavFetched {
			navs[i] = fallback(i)
			continue
		}
		// 网页 prev = New articles（更新的），next = Old posts（更早的）。
		// 指向的 via_id 不在本地（未收录 / 未授权）时该侧留空，不臆造链接。
		if j, ok := viaIndex[a.NavPrevVia]; ok {
			navs[i].Newer = mkLink(j)
		}
		if j, ok := viaIndex[a.NavNextVia]; ok {
			navs[i].Older = mkLink(j)
		}
	}
	return navs
}

// articleFileName 生成 <编号>_yyyyMMdd_HHmmss_<标题>.html。
func articleFileName(a *dal.Article, no int) string {
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = fmt.Sprintf("article_%d", a.ID)
	}
	return fmt.Sprintf("%03d_", no) +
		utils.TimePrefix(utils.ParseTimeOr(a.PublishedAt, time.Time{})) + utils.SanitizeName(title) + ".html"
}

func articleTimeText(a *dal.Article) string {
	t, err := utils.ParseTime(a.PublishedAt)
	if err != nil {
		return a.PublishedAt
	}
	return t.In(utils.JST).Format("2006-01-02 15:04:05")
}

func scopeLabel(a *dal.Article) string {
	if a.DisclosureScopeCode == "" || a.DisclosureScopeCode == "all" {
		return "公开"
	}
	if a.Authorized {
		return "会员内容（已授权）"
	}
	return "会员内容（未授权）"
}

// needCourse 返回「需要更高会员等级」的提醒文字；已授权或公开内容返回空。
func needCourse(a *dal.Article) string {
	if a.Authorized {
		return ""
	}
	if a.RestrictCourseName != "" {
		return "需要 " + a.RestrictCourseName
	}
	return "需要更高会员等级"
}

type indexEntry struct {
	No         int
	FileName   string
	Title      string
	Time       string
	Tag        string
	Scope      string
	NeedCourse string
}

const pageCSS = `body{margin:0;padding:24px 16px;font-family:-apple-system,"Segoe UI","Hiragino Sans","Yu Gothic UI",Meiryo,sans-serif;line-height:1.8;color:#1f2328;background:#fff}
main{max-width:760px;margin:0 auto}
h1{font-size:1.5rem;line-height:1.4;margin:0 0 8px}
.meta{color:#57606a;font-size:.9rem;margin:0 0 4px}
.meta a{color:#0969da}
figure{margin:16px 0}
img{max-width:100%;height:auto;border-radius:6px}
video{max-width:100%;height:auto;border-radius:6px;display:block;margin:12px 0}
.body p{margin:0 0 1em;white-space:pre-wrap;word-break:break-word}
.note{color:#57606a;background:#f6f8fa;border-left:3px solid #d0d7de;padding:8px 12px;border-radius:4px}
.warn{color:#7d4e00;background:#fff8c5;border-left:4px solid #d4a72c;padding:10px 14px;border-radius:4px;margin:12px 0;font-weight:600}
.tag{display:inline-block;font-size:.75rem;padding:1px 6px;border-radius:10px;background:#ddf4ff;color:#0969da;margin-right:6px}
.lock{display:inline-block;font-size:.75rem;padding:1px 6px;border-radius:10px;background:#ffebe9;color:#cf222e;margin-right:6px;font-weight:600}
.scope{font-size:.75rem;color:#57606a}
.no{display:inline-block;min-width:3.2em;font-variant-numeric:tabular-nums;color:#57606a;font-weight:600;margin-right:6px}
ul.list{list-style:none;padding:0;margin:0}
ul.list li{padding:10px 0;border-bottom:1px solid #eaeef2}
ul.list .t{font-size:.85rem;color:#57606a}
ul.list li.locked>a{color:#8c959f}
.artnav{display:flex;gap:12px;margin:36px 0 8px;padding-top:20px;border-top:1px solid #eaeef2}
.artnav a{flex:1;min-width:0;display:flex;align-items:center;gap:10px;padding:10px 12px;border:1px solid #d0d7de;border-radius:8px;text-decoration:none;color:inherit;background:#fff}
.artnav a:hover{background:#f6f8fa;border-color:#8c959f}
.artnav a.next{text-align:right;justify-content:flex-end}
.artnav .arrow{font-size:1.4rem;line-height:1;color:#57606a;flex:none}
.artnav .thumb{width:52px;height:52px;object-fit:cover;border-radius:5px;flex:none;background:#eaeef2}
.artnav .txt{min-width:0}
.artnav .lbl{display:block;font-size:.72rem;color:#57606a;margin-bottom:2px}
.artnav .ttl{display:block;font-size:.88rem;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
@media (prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}.meta,.scope,.note{color:#9198a1}.note{background:#161b22;border-left-color:#30363d}.warn{color:#e3b341;background:#2d2610;border-left-color:#9e6a03}.tag{background:#13233a;color:#58a6ff}.lock{background:#3d1518;color:#ff7b72}.meta a{color:#58a6ff}ul.list li{border-bottom-color:#21262d}.artnav{border-top-color:#21262d}.artnav a{background:#161b22;border-color:#30363d}.artnav a:hover{background:#21262d;border-color:#484f58}.artnav .arrow,.artnav .lbl{color:#9198a1}.artnav .thumb{background:#21262d}}
.yt-jump{margin:24px 0 8px;text-align:center}
.yt-jump a{display:inline-block;max-width:100%;padding:12px 22px;border-radius:999px;background:#f00;color:#fff;text-decoration:none;font-weight:700;word-break:break-all;box-sizing:border-box}
.yt-jump a:hover{background:#c00}
.tabs{display:flex;gap:4px;margin:10px 0 12px;border-bottom:1px solid #d0d7de}
.tabs a,.tabs span{display:inline-block;padding:6px 14px;text-decoration:none;color:#57606a;border-bottom:2px solid transparent;margin-bottom:-1px;font-size:.95rem}
.tabs a:hover{color:#0969da}
.tabs .active{color:#1f2328;font-weight:700;border-bottom-color:#0969da}
.yt-feed{display:flex;flex-direction:column;gap:18px;margin-top:16px}
.yt-card{border:1px solid #d0d7de;border-radius:10px;overflow:hidden;background:#fff}
.yt-thumb{display:block;position:relative;background:#000;aspect-ratio:16/9;overflow:hidden}
.yt-thumb img{display:block;width:100%;height:100%;object-fit:cover;border-radius:0;margin:0}
.yt-info{padding:12px 14px 14px}
.yt-head{display:flex;align-items:center;gap:8px;flex-wrap:wrap;margin-bottom:4px}
.yt-head .meta{margin:0}
.yt-badge{display:inline-block;background:#f00;color:#fff;font-size:.72rem;font-weight:700;padding:1px 7px;border-radius:4px}
.yt-card h2{font-size:1.08rem;line-height:1.45;margin:2px 0 6px}
.yt-card h2 a{color:inherit;text-decoration:none}
.yt-card h2 a:hover{text-decoration:underline}
.yt-desc{color:#57606a;font-size:.9rem;margin:0 0 10px;white-space:pre-wrap;word-break:break-word}
.yt-actions{display:flex;align-items:center;gap:14px;flex-wrap:wrap;margin:0}
.yt-go{display:inline-block;padding:8px 16px;border-radius:999px;background:#f00;color:#fff;text-decoration:none;font-weight:700}
.yt-go:hover{background:#c00}
.yt-more{font-size:.88rem}
@media (prefers-color-scheme:dark){.tabs{border-bottom-color:#21262d}.tabs a,.tabs span{color:#9198a1}.tabs .active{color:#e6edf3;border-bottom-color:#58a6ff}.yt-card{background:#161b22;border-color:#30363d}.yt-desc{color:#9198a1}.yt-more{color:#58a6ff}}`

func htmlPage(title, body string) string {
	return "<!DOCTYPE html>\n<html lang=\"ja\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n" +
		"<title>" + html.EscapeString(title) + "</title>\n<style>" + pageCSS + "</style>\n</head>\n<body>\n<main>\n" +
		body + "</main>\n</body>\n</html>\n"
}

// renderArticle 生成单篇記事的 HTML。
func renderArticle(a *dal.Article, no int, local map[string]string, nav articleNav) string {
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = fmt.Sprintf("記事 %d", a.ID)
	}
	var b strings.Builder
	b.WriteString("<h1><span class=\"no\">" + fmt.Sprintf("%03d", no) + "</span>" + html.EscapeString(title) + "</h1>\n")
	b.WriteString("<p class=\"meta\">" + html.EscapeString(articleTimeText(a)) + " JST")
	if a.Tag != "" {
		b.WriteString(" · <span class=\"tag\">" + html.EscapeString(a.Tag) + "</span>")
	}
	b.WriteString(" · " + html.EscapeString(scopeLabel(a)) + "</p>\n")
	if a.PermanentURL != "" {
		b.WriteString("<p class=\"meta\"><a href=\"" + html.EscapeString(a.PermanentURL) +
			"\" target=\"_blank\" rel=\"noreferrer\">原文链接</a></p>\n")
	}
	if need := needCourse(a); need != "" {
		b.WriteString("<p class=\"warn\">⚠ 这篇記事" + html.EscapeString(need) +
			"才能查看，当前账号未授权，正文与配图不可见。</p>\n")
	}
	if rel, ok := local[utils.URLKey(a.ImageURL)]; ok {
		b.WriteString("<figure><img src=\"" + html.EscapeString(rel) + "\" alt=\"\"></figure>\n")
	}
	b.WriteString("<div class=\"body\">\n" + articleBodyHTML(a, local) + "</div>\n")
	if isYouTubeVia(a.Via) {
		b.WriteString(renderYouTubeJump(a))
	}
	b.WriteString(renderArticleNav(nav))
	return htmlPage(title, b.String())
}

// isYouTubeVia 判断条目是否为 Bitfan 从 YouTube 关联生成的动态帖（/feed/）。
func isYouTubeVia(via string) bool {
	return strings.EqualFold(strings.TrimSpace(via), "youtube")
}

// youtubeWatchURL 返回条目的 YouTube 观看地址（优先用 via_id 拼官方 watch 链接）。
func youtubeWatchURL(a *dal.Article) string {
	if id := strings.TrimSpace(a.ViaID); id != "" {
		return "https://www.youtube.com/watch?v=" + url.QueryEscape(id)
	}
	return strings.TrimSpace(a.PermanentURL)
}

// renderYouTubeJump 渲染 YouTube 动态帖底部的醒目跳转链接（不下载视频本体）。
func renderYouTubeJump(a *dal.Article) string {
	target := youtubeWatchURL(a)
	if target == "" {
		return ""
	}
	return "<p class=\"yt-jump\"><a href=\"" + html.EscapeString(target) +
		"\" target=\"_blank\" rel=\"noreferrer\">▶ 在 YouTube 打开这个视频：" +
		html.EscapeString(target) + "</a></p>\n"
}

// ownerPageTabs 生成「記事 / YouTube / 直播」三个页面之间的切换标签。
// 只有本地确实存在对应页面（有内容可导出）时才显示该标签。
func ownerPageTabs(owner *dal.Owner, current string) string {
	var articles, youtube, live int64
	db := dal.DB()
	if db == nil {
		return ""
	}
	db.Model(&dal.Article{}).Where("owner_code = ?", owner.Code).Count(&articles)
	db.Model(&dal.Article{}).Where("owner_code = ? AND LOWER(via) = ?", owner.Code, "youtube").Count(&youtube)
	db.Model(&dal.Broadcasting{}).Where("owner_code = ?", owner.Code).Count(&live)
	type tab struct {
		key, label, href string
		ok               bool
	}
	tabs := []tab{
		{"articles", "記事", "../articles/index.html", articles > 0},
		{"youtube", "YouTube", "../youtube/index.html", youtube > 0},
		{"live", "直播", "../live/index.html", live > 0},
	}
	shown := 0
	for _, t := range tabs {
		if t.ok {
			shown++
		}
	}
	if shown == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<nav class=\"tabs\">")
	for _, t := range tabs {
		if !t.ok {
			continue
		}
		if t.key == current {
			b.WriteString("<span class=\"active\">" + t.label + "</span>")
		} else {
			b.WriteString("<a href=\"" + t.href + "\">" + t.label + "</a>")
		}
	}
	b.WriteString("</nav>\n")
	return b.String()
}

// exportYouTubeIndex 生成单独的 YouTube 动态页（卡片流）：列出全部 via=youtube 的条目，
// 点击封面/标题进入本地記事详情，卡片下方有醒目的 YouTube 跳转链接；不下载视频本体。
func (s *Syncer) exportYouTubeIndex(owner *dal.Owner, articles []dal.Article, names []string, locals []map[string]string) error {
	var idxs []int
	for i := range articles {
		if isYouTubeVia(articles[i].Via) {
			idxs = append(idxs, i)
		}
	}
	if len(idxs) == 0 {
		return nil
	}
	dir := filepath.Join(s.mediaRoot(), owner.DirName, "youtube")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("<h1>" + html.EscapeString(owner.Name) + "</h1>\n")
	b.WriteString(ownerPageTabs(owner, "youtube"))
	b.WriteString("<p class=\"meta\">YouTube 动态 " + strconv.Itoa(len(idxs)) + " 条 · 视频不下载，点封面或标题看本地详情，点红色按钮跳转 YouTube</p>\n")
	b.WriteString("<div class=\"yt-feed\">\n")
	// articles 按发布时间从旧到新；卡片流按最新在前展示。
	for k := len(idxs) - 1; k >= 0; k-- {
		i := idxs[k]
		a := &articles[i]
		title := strings.TrimSpace(a.Title)
		if title == "" {
			title = fmt.Sprintf("YouTube 动态 %d", a.ID)
		}
		detailHref := "../articles/" + url.PathEscape(names[i])
		watch := youtubeWatchURL(a)
		poster := ""
		if rel, ok := locals[i][utils.URLKey(a.ImageURL)]; ok {
			poster = "../articles/" + rel
		} else if strings.TrimSpace(a.ImageURL) != "" {
			poster = strings.TrimSpace(a.ImageURL)
		}
		desc := strings.Join(strings.Fields(a.SanitizedBody), " ")
		desc = truncate(desc, 160)

		b.WriteString("<article class=\"yt-card\">\n")
		if poster != "" {
			b.WriteString("<a class=\"yt-thumb\" href=\"" + html.EscapeString(detailHref) +
				"\"><img src=\"" + html.EscapeString(poster) + "\" alt=\"\" loading=\"lazy\"></a>\n")
		}
		b.WriteString("<div class=\"yt-info\">\n<div class=\"yt-head\"><span class=\"yt-badge\">YouTube</span><span class=\"meta\">" +
			html.EscapeString(articleTimeText(a)) + " JST")
		if a.LikeCount > 0 {
			b.WriteString(" · ♥ " + strconv.FormatInt(a.LikeCount, 10))
		}
		b.WriteString("</span></div>\n")
		b.WriteString("<h2><a href=\"" + html.EscapeString(detailHref) + "\">" + html.EscapeString(title) + "</a></h2>\n")
		if desc != "" {
			b.WriteString("<p class=\"yt-desc\">" + html.EscapeString(desc) + "</p>\n")
		}
		b.WriteString("<p class=\"yt-actions\">")
		if watch != "" {
			b.WriteString("<a class=\"yt-go\" href=\"" + html.EscapeString(watch) +
				"\" target=\"_blank\" rel=\"noreferrer\">▶ 在 YouTube 打开</a>")
		}
		b.WriteString("<a class=\"yt-more\" href=\"" + html.EscapeString(detailHref) + "\">本地详情 →</a></p>\n")
		b.WriteString("</div>\n</article>\n")
	}
	b.WriteString("</div>\n")
	return os.WriteFile(filepath.Join(dir, "index.html"), []byte(htmlPage(owner.Name+" YouTube", b.String())), 0o644)
}

// renderArticleNav 渲染同分类内的上一篇 / 下一篇（复刻原文的 New articles / Old posts）。
func renderArticleNav(nav articleNav) string {
	if nav.Newer == nil && nav.Older == nil {
		return ""
	}
	link := func(l *articleNavLink, newer bool) string {
		if l == nil || l.FileName == "" {
			return ""
		}
		label, arrow, cls := "Old posts", "‹", ""
		if newer {
			label, arrow, cls = "New articles", "›", "next"
		}
		var b strings.Builder
		if cls != "" {
			b.WriteString("<a class=\"" + cls + "\" href=\"" + html.EscapeString(l.FileName) + "\">\n")
		} else {
			b.WriteString("<a href=\"" + html.EscapeString(l.FileName) + "\">\n")
		}
		if !newer {
			b.WriteString("<span class=\"arrow\">" + arrow + "</span>\n")
		}
		if l.Thumb != "" {
			b.WriteString("<img class=\"thumb\" src=\"" + html.EscapeString(l.Thumb) + "\" alt=\"\">\n")
		}
		b.WriteString("<span class=\"txt\"><span class=\"lbl\">" + html.EscapeString(label) +
			"</span><span class=\"ttl\">" + html.EscapeString(l.Title) + "</span></span>\n")
		if newer {
			b.WriteString("<span class=\"arrow\">" + arrow + "</span>\n")
		}
		b.WriteString("</a>\n")
		return b.String()
	}
	return "<nav class=\"artnav\">\n" + link(nav.Older, false) + link(nav.Newer, true) + "</nav>\n"
}

// reVimeoIframe 匹配正文里的 Vimeo 嵌入，导出时换成本地 mp4 播放标签。
var reVimeoIframe = regexp.MustCompile(`(?is)<iframe\b[^>]*\bsrc\s*=\s*["'][^"']*player\.vimeo\.com/video/(\d+)[^"']*["'][^>]*>\s*</iframe\s*>`)

// articleBodyHTML 优先用 body（HTML），否则把 sanitized_body 纯文本转成段落。
func articleBodyHTML(a *dal.Article, local map[string]string) string {
	if strings.TrimSpace(a.Body) != "" {
		// 正文里的 <img> 指向本地已下载文件，下载不到的保留远程地址。
		out := reImgSrc.ReplaceAllStringFunc(a.Body, func(tag string) string {
			m := reImgSrc.FindStringSubmatch(tag)
			if len(m) < 2 {
				return tag
			}
			if rel, ok := local[utils.URLKey(m[1])]; ok {
				return strings.Replace(tag, m[1], rel, 1)
			}
			return tag
		})
		// Vimeo iframe：本地有下载好的 mp4 就换成 <video>，否则保留原 iframe 在线播放。
		out = reVimeoIframe.ReplaceAllStringFunc(out, func(tag string) string {
			m := reVimeoIframe.FindStringSubmatch(tag)
			videoKey := fmt.Sprintf(vimeoURLTmpl, m[1])
			if rel, ok := local[utils.URLKey(videoKey)]; ok {
				return `<video controls playsinline preload="metadata" src="` + html.EscapeString(rel) + `"></video>`
			}
			return tag
		})
		return out
	}
	text := strings.TrimSpace(a.SanitizedBody)
	if text == "" {
		if !a.Authorized {
			return "<p class=\"note\">未授权内容，正文不可见。</p>\n"
		}
		return "<p class=\"note\">（这篇記事没有正文）</p>\n"
	}
	var b strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		b.WriteString("<p>" + html.EscapeString(line) + "</p>\n")
	}
	return b.String()
}

// renderIndex 生成記事列表页；需要更高会员等级的条目带醒目标记。
func renderIndex(owner *dal.Owner, entries []indexEntry) string {
	locked := 0
	for _, e := range entries {
		if e.NeedCourse != "" {
			locked++
		}
	}
	var b strings.Builder
	b.WriteString("<h1>" + html.EscapeString(owner.Name) + "</h1>\n")
	b.WriteString(ownerPageTabs(owner, "articles"))
	b.WriteString("<p class=\"meta\">記事 " + fmt.Sprint(len(entries)) + " 篇")
	if locked > 0 {
		b.WriteString(" · <span class=\"lock\">⚠ " + fmt.Sprint(locked) + " 篇需要更高会员等级</span>")
	}
	b.WriteString("</p>\n")
	b.WriteString("<ul class=\"list\">\n")
	for _, e := range entries {
		liClass := ""
		if e.NeedCourse != "" {
			liClass = " class=\"locked\""
		}
		b.WriteString("<li" + liClass + ">")
		b.WriteString("<span class=\"no\">" + fmt.Sprintf("%03d", e.No) + "</span>")
		if e.NeedCourse != "" {
			b.WriteString("<span class=\"lock\">⚠ " + html.EscapeString(e.NeedCourse) + "</span>")
		}
		b.WriteString("<a href=\"" + html.EscapeString(url.PathEscape(e.FileName)) + "\">" +
			html.EscapeString(e.Title) + "</a><br><span class=\"t\">" +
			html.EscapeString(e.Time) + " JST")
		if e.Tag != "" {
			b.WriteString(" · <span class=\"tag\">" + html.EscapeString(e.Tag) + "</span>")
		}
		b.WriteString(" · <span class=\"scope\">" + html.EscapeString(e.Scope) + "</span></span></li>\n")
	}
	b.WriteString("</ul>\n")
	return htmlPage(owner.Name+" 記事一覧", b.String())
}
