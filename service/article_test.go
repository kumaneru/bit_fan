package service

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"bit_fan/dal"
)

func TestLocalMediaMapBodyImagesRelative(t *testing.T) {
	dir := t.TempDir()
	cover := filepath.Join(dir, "cover.jpg")
	body := filepath.Join(dir, "body.jpg")
	if err := os.WriteFile(cover, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(body, []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	media := []dal.Media{
		{URLKey: "https://x/a.jpg", SubDir: "articles", FileName: "cover.jpg", LocalPath: cover},
		{URLKey: "https://x/b.jpg", SubDir: "articles/body_images", FileName: "body.jpg", LocalPath: body},
	}
	got := localMediaMap(media)
	if got["https://x/a.jpg"] != "cover.jpg" {
		t.Errorf("封面相对路径不对: %q", got["https://x/a.jpg"])
	}
	if want := path.Join("body_images", "body.jpg"); got["https://x/b.jpg"] != want {
		t.Errorf("正文图相对路径 = %q, want %q", got["https://x/b.jpg"], want)
	}
	if len(got) != 2 {
		t.Errorf("应有两条映射, got %d", len(got))
	}
}

func TestArticleBodyHTMLVimeo(t *testing.T) {
	a := &dal.Article{Body: `<p>正文</p><p><iframe src="//player.vimeo.com/video/1115500288" width="100%"></iframe></p>`}
	// 有本地 mp4：iframe 换成 <video>，引用相对路径。
	local := map[string]string{
		fmt.Sprintf(vimeoURLTmpl, "1115500288"): "body_videos/20250801_120000_vimeo_1115500288.mp4",
	}
	got := articleBodyHTML(a, local)
	if !strings.Contains(got, `<video`) || !strings.Contains(got, "body_videos/20250801_120000_vimeo_1115500288.mp4") {
		t.Errorf("应换成本地 video: %s", got)
	}
	if strings.Contains(got, "<iframe") {
		t.Errorf("有本地 mp4 时不应保留 iframe: %s", got)
	}
	// 没有本地 mp4：保留原 iframe 在线播放。
	got = articleBodyHTML(a, map[string]string{})
	if !strings.Contains(got, "player.vimeo.com/video/1115500288") {
		t.Errorf("无本地 mp4 应保留 iframe: %s", got)
	}
}

func TestBuildArticleNavs(t *testing.T) {
	// 按原网页真实指向翻页：可跨 Tag、拼写错误的组也能和正确拼写混排。
	// articles 已按发布时间从旧到新排序。
	articles := []dal.Article{
		{ViaID: "10", Tag: "Information", Title: "A1", ImageURL: "https://x/a1.jpg", NavFetched: true, NavPrevVia: "20", NavNextVia: ""},
		{ViaID: "20", Tag: "ぎゃらりー", Title: "B1", NavFetched: true, NavPrevVia: "30", NavNextVia: "10"},
		{ViaID: "30", Tag: "Infomation", Title: "C1", ImageURL: "https://x/c1.jpg", NavFetched: true, NavPrevVia: "", NavNextVia: "20"},
	}
	names := []string{"001_A1.html", "002_B1.html", "003_C1.html"}
	locals := []map[string]string{
		{"https://x/a1.jpg": "a1.jpg"}, {}, {"https://x/c1.jpg": "c1.jpg"},
	}
	navs := buildArticleNavs(articles, names, locals)

	// A1: prev 指向 20（跨到 ぎゃらりー），没有 next。
	if navs[0].Older != nil || navs[0].Newer == nil || navs[0].Newer.Title != "B1" {
		t.Errorf("A1 导航错误: %+v", navs[0])
	}
	// B1: prev=30（Infomation，跨 Tag 混排），next=10。
	if navs[1].Newer == nil || navs[1].Newer.Title != "C1" || navs[1].Older == nil || navs[1].Older.Title != "A1" {
		t.Errorf("B1 跨 Tag 导航错误: %+v", navs[1])
	}
	if navs[1].Newer.Thumb != "c1.jpg" || navs[1].Newer.FileName != "003_C1.html" {
		t.Errorf("B1 邻居缩略图/链接错误: %+v", navs[1].Newer)
	}
	// C1: 只有 next=20，没有 prev。
	if navs[2].Newer != nil || navs[2].Older == nil || navs[2].Older.Title != "B1" {
		t.Errorf("C1 导航错误: %+v", navs[2])
	}
}

func TestBuildArticleNavsFallback(t *testing.T) {
	// 老数据没抓过导航时降级为同 Tag 分组，避免翻页消失。
	articles := []dal.Article{
		{ViaID: "10", Tag: "Information", Title: "A1"},
		{ViaID: "20", Tag: "ぎゃらりー", Title: "B1"},
		{ViaID: "30", Tag: "Information", Title: "A2"},
	}
	navs := buildArticleNavs(articles, []string{"001.html", "002.html", "003.html"}, nil)
	if navs[0].Newer == nil || navs[0].Newer.Title != "A2" || navs[0].Older != nil {
		t.Errorf("降级同 Tag 导航错误: %+v", navs[0])
	}
	if navs[1].Older != nil || navs[1].Newer != nil {
		t.Errorf("单独分类不该有导航: %+v", navs[1])
	}
	if navs[2].Older == nil || navs[2].Older.Title != "A1" || navs[2].Newer != nil {
		t.Errorf("降级同 Tag 导航错误: %+v", navs[2])
	}
}

func TestBuildArticleNavsMissingTarget(t *testing.T) {
	// 指向的 via_id 不在本地时该侧留空，不臆造链接。
	articles := []dal.Article{
		{ViaID: "10", Title: "A1", NavFetched: true, NavPrevVia: "999", NavNextVia: ""},
	}
	navs := buildArticleNavs(articles, []string{"001.html"}, nil)
	if navs[0].Newer != nil || navs[0].Older != nil {
		t.Errorf("目标缺失不该有导航: %+v", navs[0])
	}
}

func TestCarryNavFromLocal(t *testing.T) {
	// 本轮没抓网页（fetched=false）时，必须沿用本地已抓过的导航（含 head 标记），
	// 否则 upsert 会把 nav_fetched 冲回 0，导致每轮重抓全部网页。
	loc := dal.LocalArticle{NavPrevVia: "20", NavNextVia: "10", NavFetched: true, NavHead: false}
	p, n, f, h := carryNavFromLocal("", "", false, false, loc)
	if p != "20" || n != "10" || !f || h {
		t.Errorf("未抓网页时应回填本地导航: %+v", [4]any{p, n, f, h})
	}
	// head 标记同样要回填，否则"没有 New articles"的记号会丢。
	locHead := dal.LocalArticle{NavNextVia: "10", NavFetched: true, NavHead: true}
	if _, _, f2, h2 := carryNavFromLocal("", "", false, false, locHead); !f2 || !h2 {
		t.Errorf("未抓网页时应回填 head 标记: fetched=%v head=%v", f2, h2)
	}
	// 本轮抓到了新导航（fetched=true）时以新值为准。
	p, n, f, h = carryNavFromLocal("30", "40", true, false, loc)
	if p != "30" || n != "40" || !f || h {
		t.Errorf("本轮抓到导航时应以新值为准: %+v", [4]any{p, n, f, h})
	}
	// 本地也没抓过：保持空，下次同步会再试。
	p, n, f, h = carryNavFromLocal("", "", false, false, dal.LocalArticle{})
	if p != "" || n != "" || f || h {
		t.Errorf("本地未抓过时应保持空: %+v", [4]any{p, n, f, h})
	}
	// 本地标记没抓、本轮抓到侧为空但 fetched=true：仍以本轮为准（首/末篇单侧）。
	p, n, f, h = carryNavFromLocal("", "99", true, false, loc)
	if p != "" || n != "99" || !f || h {
		t.Errorf("单侧导航应保持本轮值: %+v", [4]any{p, n, f, h})
	}
}

func TestNeedNavRefetch(t *testing.T) {
	fetched := dal.LocalArticle{NavFetched: true, NavPrevVia: "20", NavHead: false}
	head := dal.LocalArticle{NavFetched: true, NavHead: true}
	noNav := dal.LocalArticle{}
	cases := []struct {
		name   string
		ok     bool
		loc    dal.LocalArticle
		hasNew bool
		want   bool
	}{
		{"本地没有", false, dal.LocalArticle{}, false, true},
		{"从没抓过导航", true, noNav, false, true},
		{"抓过且非最新，无新記事", true, fetched, false, false},
		{"抓过且非最新，有新記事", true, fetched, true, false},
		{"抓过且是分类最新，无新記事", true, head, false, false},
		{"抓过且是分类最新，出现新記事", true, head, true, true},
	}
	for _, c := range cases {
		if got := needNavRefetch(c.ok, c.loc, c.hasNew); got != c.want {
			t.Errorf("%s: needNavRefetch=%v want %v", c.name, got, c.want)
		}
	}
}

func TestCarryBodyFromLocal(t *testing.T) {
	// API 的 body 恒空，本轮没抓网页时必须沿用本地正文 HTML，
	// 否则 upsert 清空正文，正文图下载循环（依赖 <img src>）直接失效。
	loc := dal.LocalArticle{Body: `<div class="p-clubArticle__content"><img src="x.jpg"></div>`, SanitizedBody: "纯文本"}
	body, sanitized := carryBodyFromLocal("", "", loc)
	if body != loc.Body || sanitized != loc.SanitizedBody {
		t.Errorf("API 空正文应回填本地: body=%q sanitized=%q", body, sanitized)
	}
	// 本轮抓到了新正文时以新值为准。
	body, _ = carryBodyFromLocal("<p>新正文</p>", "新", loc)
	if body != "<p>新正文</p>" {
		t.Errorf("本轮抓到正文应以新值为准: %q", body)
	}
	// 本地也没抓过：保持空。
	body, sanitized = carryBodyFromLocal("", "", dal.LocalArticle{})
	if body != "" || sanitized != "" {
		t.Errorf("本地无正文时应保持空: %q %q", body, sanitized)
	}
}

func TestRenderArticleNav(t *testing.T) {
	nav := articleNav{
		Older: &articleNavLink{FileName: "001_%E6%97%A7.html", Title: "旧篇", Thumb: "old.jpg", Tag: "Information"},
		Newer: &articleNavLink{FileName: "003_%E6%96%B0.html", Title: "新篇", Tag: "Information"},
	}
	got := renderArticleNav(nav)
	for _, want := range []string{
		"<nav class=\"artnav\">", "Old posts", "New articles",
		"href=\"001_%E6%97%A7.html\"", "href=\"003_%E6%96%B0.html\"", "old.jpg", "新篇", "旧篇",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("渲染结果缺少 %q:\n%s", want, got)
		}
	}
	if got := renderArticleNav(articleNav{}); got != "" {
		t.Errorf("无导航时应返回空串, got %q", got)
	}
}

func TestRenderYouTubeFeedArticle(t *testing.T) {
	a := &dal.Article{
		ID: 5130364, Via: "youtube", ViaID: "r42ebLZ0EGw",
		Title: "YouTube 动态帖", SanitizedBody: "这是一段简介", Authorized: true,
		PublishedAt: "2026-12-21 00:31:31", PermanentURL: "https://kisui-shio.bitfan.id/feed/5130364",
		ImageURL: "https://i.ytimg.com/vi/r42ebLZ0EGw/hqdefault.jpg",
	}
	local := map[string]string{"https://i.ytimg.com/vi/r42ebLZ0EGw/hqdefault.jpg": "cover.jpg"}
	got := renderArticle(a, 1, local, articleNav{})
	if !strings.Contains(got, `class="yt-jump"`) {
		t.Fatalf("缺少 YouTube 跳转链接: %s", got)
	}
	if !strings.Contains(got, "https://www.youtube.com/watch?v=r42ebLZ0EGw") {
		t.Fatalf("跳转链接地址不对: %s", got)
	}
	if !strings.Contains(got, "这是一段简介") || !strings.Contains(got, "cover.jpg") {
		t.Fatalf("简介或封面未渲染: %s", got)
	}
	if strings.Contains(got, "<iframe") || strings.Contains(got, "<video") {
		t.Fatalf("不应嵌入视频播放器: %s", got)
	}
}

func TestIsYouTubeVia(t *testing.T) {
	for _, v := range []string{"youtube", "YouTube", " youtube "} {
		if !isYouTubeVia(v) {
			t.Errorf("应识别为 YouTube: %q", v)
		}
	}
	for _, v := range []string{"", "bitfan_club", "bitfan_pro"} {
		if isYouTubeVia(v) {
			t.Errorf("不应识别为 YouTube: %q", v)
		}
	}
}

func TestExportYouTubePageAndTabs(t *testing.T) {
	openTempDB(t)
	root := t.TempDir()
	owner := &dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}
	if err := dal.SaveOwner(owner); err != nil {
		t.Fatalf("SaveOwner: %v", err)
	}
	if err := dal.SaveArticles([]dal.Article{
		{ID: 1, OwnerCode: "o", Via: "bitfan_club", Title: "普通記事", Authorized: true, PublishedAt: "2026-12-20 10:00:00", PublishedUnix: 100},
		{ID: 2, OwnerCode: "o", Via: "youtube", ViaID: "vid123", Title: "YouTube 动态", SanitizedBody: "这是一段简介",
			Authorized: true, LikeCount: 9, PublishedAt: "2026-12-21 10:00:00", PublishedUnix: 200,
			PermanentURL: "https://x.bitfan.id/feed/2"},
	}); err != nil {
		t.Fatalf("SaveArticles: %v", err)
	}
	if err := dal.SaveBroadcasting(&dal.Broadcasting{
		ID: 10, OwnerCode: "o", Title: "测试直播", Status: "ended", Authorized: true,
		ActualStartDatetime: "2026-12-21T22:00:00+09:00",
	}); err != nil {
		t.Fatalf("SaveBroadcasting: %v", err)
	}
	s := &Syncer{Downloader: &Downloader{Root: root}}
	if err := s.exportArticles(owner); err != nil {
		t.Fatalf("exportArticles: %v", err)
	}
	if err := s.ExportLive(owner); err != nil {
		t.Fatalf("ExportLive: %v", err)
	}

	read := func(rel string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, "fc", rel))
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", rel, err)
		}
		return string(data)
	}
	yt := read(filepath.Join("youtube", "index.html"))
	for _, want := range []string{"YouTube 动态", "这是一段简介", "https://www.youtube.com/watch?v=vid123", `class="yt-badge"`, "../articles/"} {
		if !strings.Contains(yt, want) {
			t.Errorf("YouTube 页缺少 %q:/n%s", want, yt)
		}
	}
	if strings.Contains(yt, "普通記事") {
		t.Errorf("YouTube 页不应包含普通記事:\n%s", yt)
	}
	art := read(filepath.Join("articles", "index.html"))
	for _, want := range []string{`href="../youtube/index.html"`, `href="../live/index.html"`, `<span class="active">記事</span>`} {
		if !strings.Contains(art, want) {
			t.Errorf("記事列表页缺少 %q:/n%s", want, art)
		}
	}
	live := read(filepath.Join("live", "index.html"))
	for _, want := range []string{`href="../articles/index.html"`, `href="../youtube/index.html"`, `<span class="active">直播</span>`} {
		if !strings.Contains(live, want) {
			t.Errorf("直播页缺少 %q:/n%s", want, live)
		}
	}
}
