package bitfan

import (
	"strings"
	"testing"
)

func TestExtractArticleBodyHTML(t *testing.T) {
	page := `<html><body>
<div class="p-clubArticle__thumb"><img src="https://cdn.example/cover.jpg"></div>
<div class="p-clubArticle__content">
  <p>本文第一行</p>
  <script>alert(1)</script>
  <p><img class="" src="/store/abc.jpeg" onerror="alert(1)"></p>
  <p><img src="https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/def.png?x=1&amp;y=2"></p>
  <p><img src="data:image/png;base64,AAAA"></p>
</div>
<div class="p-clubArticle__utility"><img src="https://cdn.example/prev.jpg"></div>
</body></html>`

	got := extractArticleBodyHTML(page, "https://kurusurin-fc.bitfan.id/contents/395356")
	for _, want := range []string{
		"本文第一行",
		"https://kurusurin-fc.bitfan.id/store/abc.jpeg",
		"https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/def.png?x=1&y=2",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("提取结果缺少 %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"cover.jpg", "prev.jpg", "<script", "onerror", "data:image"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("提取结果不应包含 %q:\n%s", unwanted, got)
		}
	}
}

func TestExtractArticleBodyHTMLMissing(t *testing.T) {
	if got := extractArticleBodyHTML(`<html><div class="other">x</div></html>`, "https://x.bitfan.id/contents/1"); got != "" {
		t.Errorf("没有正文容器时应返回空串, got %q", got)
	}
	if got := extractArticleBodyHTML(`<div class="p-clubArticle__content">`, "https://x.bitfan.id/contents/1"); got != "" {
		t.Errorf("容器未闭合时应返回空串, got %q", got)
	}
}

func TestExtractArticleBodyVimeoIframe(t *testing.T) {
	// 真实記事 298607：正文里是 Vimeo iframe，必须保留（其余 iframe 剥掉）。
	page := `<div class="p-clubArticle__content">
<p><iframe src="//player.vimeo.com/video/1115500288" width="100%" height="360"></iframe></p>
<p><iframe src="https://evil.example/embed"></iframe></p>
<p>正文文字</p>
</div>`
	got := extractArticleBodyHTML(page, "https://kurusurin-fc.bitfan.id/contents/298607")
	if !strings.Contains(got, "player.vimeo.com/video/1115500288") {
		t.Errorf("Vimeo iframe 应保留:\n%s", got)
	}
	if strings.Contains(got, "evil.example") {
		t.Errorf("非 Vimeo iframe 应剥掉:\n%s", got)
	}
	if !strings.Contains(got, "正文文字") {
		t.Errorf("正文文字丢失:\n%s", got)
	}
}

func TestExtractVimeoIDs(t *testing.T) {
	body := `<iframe src="//player.vimeo.com/video/1115500288"></iframe>
<iframe src="https://player.vimeo.com/video/222"></iframe>
<iframe src="//player.vimeo.com/video/1115500288"></iframe>`
	got := ExtractVimeoIDs(body)
	if len(got) != 2 || got[0] != "1115500288" || got[1] != "222" {
		t.Errorf("Vimeo ID 提取/去重错误: %v", got)
	}
	if got := ExtractVimeoIDs("<p>无视频</p>"); len(got) != 0 {
		t.Errorf("无 Vimeo 时应为空: %v", got)
	}
}

func TestExtractArticleNavRefs(t *testing.T) {
	// 取自真实記事页：prev = 更新的、next = 更早的，两者可跨 Tag。
	page := `<div class="c-clubPaginationA">
<a class="c-clubPaginationA__prev" href="/contents/443030">
  <div class="c-clubPaginationA__thumb"><img src="https://cdn.example/prev.jpg"></div>
  <p class="c-clubPaginationA__name">New articles</p>
  <p class="c-clubPaginationA__summary">#福岡は美人と明太子と来栖りん</p>
</a>
<a class="c-clubPaginationA__next" href="/contents/395143">
  <div class="c-clubPaginationA__thumb"><img src="https://cdn.example/next.jpg"></div>
  <p class="c-clubPaginationA__name">Old posts</p>
  <p class="c-clubPaginationA__summary">◯◯は熱いうちに打て</p>
</a></div>`
	got := extractArticleNavRefs(page)
	if got.PrevVia != "443030" || got.NextVia != "395143" {
		t.Errorf("导航指向解析错误: %+v", got)
	}
	// 首篇只有 next、末篇只有 prev；绝对地址也能取到 via_id。
	if got := extractArticleNavRefs(`<a class="c-clubPaginationA__next" href="https://x.bitfan.id/contents/999">x</a>`); got.PrevVia != "" || got.NextVia != "999" {
		t.Errorf("单侧/绝对地址导航解析错误: %+v", got)
	}
	if got := extractArticleNavRefs(`<div>no nav</div>`); got != (ArticleNavRef{}) {
		t.Errorf("无导航时应为空: %+v", got)
	}
}
