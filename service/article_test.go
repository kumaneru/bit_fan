package service

import (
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
	// 本轮没抓网页（fetched=false）时，必须沿用本地已抓过的导航，
	// 否则 upsert 会把 nav_fetched 冲回 0，导致每轮重抓全部网页。
	loc := dal.LocalArticle{NavPrevVia: "20", NavNextVia: "10", NavFetched: true}
	p, n, f := carryNavFromLocal("", "", false, loc)
	if p != "20" || n != "10" || !f {
		t.Errorf("未抓网页时应回填本地导航: %+v", [3]any{p, n, f})
	}
	// 本轮抓到了新导航（fetched=true）时以新值为准。
	p, n, f = carryNavFromLocal("30", "40", true, loc)
	if p != "30" || n != "40" || !f {
		t.Errorf("本轮抓到导航时应以新值为准: %+v", [3]any{p, n, f})
	}
	// 本地也没抓过：保持空，下次同步会再试。
	p, n, f = carryNavFromLocal("", "", false, dal.LocalArticle{})
	if p != "" || n != "" || f {
		t.Errorf("本地未抓过时应保持空: %+v", [3]any{p, n, f})
	}
	// 本地标记没抓、本轮抓到侧为空但 fetched=true：仍以本轮为准（首/末篇单侧）。
	p, n, f = carryNavFromLocal("", "99", true, loc)
	if p != "" || n != "99" || !f {
		t.Errorf("单侧导航应保持本轮值: %+v", [3]any{p, n, f})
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
