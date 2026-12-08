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
