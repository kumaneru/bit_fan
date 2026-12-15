package service

import (
	"encoding/json"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strings"

	"bit_fan/dal"
	"bit_fan/utils"
)

// 聊天预览页：每个聊天室一份静态 index.html（自包含，双击即可离线看），
// 另生成 <fc>/chatrooms/index.html（该 fc 的房间列表）与媒体根目录 index.html（总入口）。

var reactionEmoji = map[string]string{
	"laughter": "😆",
	"pien":     "🥺",
	"party":    "🎉",
	"good":     "👍",
	"heart":    "❤️",
	"sad":      "😢",
}

// truncate 按 rune 截断，避免把多字节字符切坏。
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// exportRoomView 把一个聊天室的记录导出成预览网页。
func (s *Syncer) exportRoomView(owner *dal.Owner, room *dal.ChatRoom) error {
	if s.Downloader == nil {
		return nil
	}
	chats, err := dal.ListChats(room.ID)
	if err != nil {
		return err
	}
	contents, err := dal.ListContents(room.ID)
	if err != nil {
		return err
	}
	byChat := map[int64][]dal.ChatContent{}
	contentByID := map[int64]dal.ChatContent{}
	for _, cc := range contents {
		byChat[cc.ChatID] = append(byChat[cc.ChatID], cc)
		contentByID[cc.ID] = cc
	}
	chatByID := map[int64]dal.Chat{}
	for _, ch := range chats {
		chatByID[ch.ID] = ch
	}

	root := s.Downloader.Root
	roomDir := filepath.Join(root, owner.DirName, filepath.FromSlash(s.roomSubDir(room)))
	if err := os.MkdirAll(roomDir, 0o755); err != nil {
		return err
	}

	// 本地已下载的聊天媒体：source_id → 绝对路径
	local := map[int64]string{}
	var mediaRows []dal.Media
	if err := dal.DB().Where("source = ? AND owner_code = ?", "chat", owner.Code).Find(&mediaRows).Error; err == nil {
		for _, m := range mediaRows {
			if m.LocalPath == "" || !utils.FileExists(m.LocalPath) {
				continue
			}
			local[m.SourceID] = m.LocalPath
		}
	}

	rooms, err := dal.ListRooms(owner.Code)
	if err != nil {
		return err
	}

	var b strings.Builder
	b.WriteString(chatHeader(owner, room, rooms))
	b.WriteString("<main id=\"list\">\n")
	prevDate := ""
	for _, ch := range chats {
		date, timeText := chatTimeParts(ch.CreatedAt)
		if date != prevDate {
			b.WriteString("<div class=\"datebadge\" id=\"d" + date + "\">" + date + "</div>\n")
			prevDate = date
		}
		b.WriteString(renderChat(ch, byChat[ch.ID], contentByID, chatByID, roomDir, local, date, timeText))
	}
	b.WriteString("</main>\n")
	b.WriteString(chatFooter())

	page := chatPage(room.Name+" · "+owner.Name, b.String()+chatScript)
	return os.WriteFile(filepath.Join(roomDir, "index.html"), []byte(page), 0o644)
}

// chatPage 生成聊天预览页的 HTML 骨架（自带 <main id="list">，不再套 htmlPage 的 main）。
func chatPage(title, body string) string {
	return "<!DOCTYPE html>\n<html lang=\"ja\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n" +
		"<title>" + html.EscapeString(title) + "</title>\n<style>" + pageCSS + chatCSS +
		"</style>\n</head>\n<body>\n" + body + "</body>\n</html>\n"
}

// exportOwnerIndex 生成某 fc 的聊天室列表页。
func (s *Syncer) exportOwnerIndex(owner *dal.Owner) error {
	if s.Downloader == nil {
		return nil
	}
	rooms, err := dal.ListRooms(owner.Code)
	if err != nil {
		return err
	}
	if len(rooms) == 0 {
		return nil
	}
	dir := filepath.Join(s.Downloader.Root, owner.DirName, "chatrooms")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	var b strings.Builder
	b.WriteString("<h1>" + html.EscapeString(owner.Name) + "</h1>\n")
	b.WriteString("<p class=\"meta\">聊天室 " + fmt.Sprint(len(rooms)) + " 个")
	if utils.FileExists(filepath.Join(s.Downloader.Root, owner.DirName, "articles", "index.html")) {
		b.WriteString(" · <a href=\"../articles/index.html\">記事</a>")
	}
	b.WriteString("</p>\n")
	b.WriteString("<ul class=\"list\">\n")
	for _, r := range rooms {
		link := filepath.ToSlash(filepath.Join(r.DirName, "index.html"))
		b.WriteString("<li><a href=\"" + html.EscapeString(link) + "\">" +
			html.EscapeString(r.Name) + "</a><br><span class=\"t\">消息 " +
			fmt.Sprint(dal.CountContents(r.ID)) + " 条 · 未读 " + fmt.Sprint(r.UnreadCount))
		if !r.Authorized {
			b.WriteString(" · <span class=\"lock\">未授权</span>")
		}
		b.WriteString("</span></li>\n")
	}
	b.WriteString("</ul>\n")
	return os.WriteFile(filepath.Join(dir, "index.html"),
		[]byte(htmlPage(owner.Name+" 聊天室", b.String())), 0o644)
}

// exportRootIndex 生成媒体根目录的总入口页。
func (s *Syncer) exportRootIndex() error {
	if s.Downloader == nil {
		return nil
	}
	owners, err := dal.AllOwners()
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("<h1>bit_fan</h1>\n<p class=\"meta\">离线同步内容总览</p>\n")
	b.WriteString("<ul class=\"list\">\n")
	for _, o := range owners {
		rooms, _ := dal.ListRooms(o.Code)
		b.WriteString("<li>")
		if len(rooms) > 0 {
			b.WriteString("<a href=\"" + html.EscapeString(filepath.ToSlash(filepath.Join(o.DirName, "chatrooms", "index.html"))) +
				"\">" + html.EscapeString(o.Name) + "</a>")
		} else {
			b.WriteString(html.EscapeString(o.Name))
		}
		b.WriteString("<br><span class=\"t\">聊天室 " + fmt.Sprint(len(rooms)) + " 个")
		if utils.FileExists(filepath.Join(s.Downloader.Root, o.DirName, "articles", "index.html")) {
			b.WriteString(" · <a href=\"" +
				html.EscapeString(filepath.ToSlash(filepath.Join(o.DirName, "articles", "index.html"))) +
				"\">記事</a>")
		}
		b.WriteString("</span></li>\n")
	}
	b.WriteString("</ul>\n")
	return os.WriteFile(filepath.Join(s.Downloader.Root, "index.html"),
		[]byte(htmlPage("bit_fan", b.String())), 0o644)
}

// chatTimeParts 返回 (yyyy-MM-dd, yyyy-MM-dd HH:mm:ss)，按 JST。
func chatTimeParts(raw string) (string, string) {
	t, err := utils.ParseTime(raw)
	if err != nil {
		return raw, raw
	}
	jst := t.In(utils.JST)
	return jst.Format("2006-01-02"), jst.Format("2006-01-02 15:04:05")
}

// renderChat 渲染一条消息（一个 chat 及其全部 content）。
func renderChat(ch dal.Chat, contents []dal.ChatContent, contentByID map[int64]dal.ChatContent,
	chatByID map[int64]dal.Chat, roomDir string, local map[int64]string, date, timeText string) string {
	var b strings.Builder
	ownerAttr := "0"
	if ch.OwnerFlag {
		ownerAttr = "1"
	}
	b.WriteString("<div class=\"msg\" id=\"m" + fmt.Sprint(ch.ID) + "\" data-date=\"" + date +
		"\" data-owner=\"" + ownerAttr + "\">\n")
	b.WriteString(avatarHTML(ch.ProfileImage, ch.Nickname))
	b.WriteString("<div class=\"main\">\n<div class=\"head\"><span class=\"name\">" +
		html.EscapeString(ch.Nickname) + "</span>")
	if ch.OwnerFlag {
		b.WriteString("<span class=\"star\" title=\"fc 主\">★</span>")
	}
	b.WriteString("<span class=\"time\">" + html.EscapeString(timeText) + "</span></div>\n")
	b.WriteString("<div class=\"bubble\">\n")
	for _, cc := range contents {
		if cc.ReplyID != 0 {
			if ref, ok := contentByID[cc.ReplyID]; ok {
				b.WriteString(replyHTML(ref, chatByID))
			}
		}
		switch {
		case cc.VideoURL != "" || cc.Type == "ChatVideo":
			b.WriteString(videoHTML(cc, roomDir, local))
		case cc.ImageURL != "" || cc.Type == "ChatImage":
			b.WriteString(mediaHTML(cc, roomDir, local))
		case cc.Body != "":
			b.WriteString("<p class=\"text\">" + html.EscapeString(cc.Body) + "</p>\n")
		default:
			b.WriteString("<p class=\"text muted\">[" + html.EscapeString(cc.Type) + "]</p>\n")
		}
		if chips := reactionHTML(cc.ReactionJSON); chips != "" {
			b.WriteString(chips)
		}
	}
	b.WriteString("</div>\n</div>\n</div>\n")
	return b.String()
}

func avatarHTML(url, name string) string {
	initial := "?"
	if r := []rune(strings.TrimSpace(name)); len(r) > 0 {
		initial = string(r[0])
	}
	if strings.TrimSpace(url) == "" {
		return "<div class=\"avatar fallback\">" + html.EscapeString(initial) + "</div>\n"
	}
	return "<img class=\"avatar\" src=\"" + html.EscapeString(url) + "\" alt=\"\" " +
		"onerror=\"this.outerHTML='<div class=&quot;avatar fallback&quot;>" +
		html.EscapeString(initial) + "</div>'\">\n"
}

// replyHTML 渲染引用回复的原文摘要。
func replyHTML(ref dal.ChatContent, chatByID map[int64]dal.Chat) string {
	name := ""
	if ch, ok := chatByID[ref.ChatID]; ok {
		name = ch.Nickname
	}
	snippet := strings.TrimSpace(ref.Body)
	if snippet == "" {
		switch ref.Type {
		case "ChatImage":
			snippet = "[图片]"
		case "ChatVideo":
			snippet = "[视频]"
		default:
			snippet = "[" + ref.Type + "]"
		}
	}
	snippet = truncate(snippet, 60)
	return "<div class=\"reply\"><span class=\"rn\">↩ " + html.EscapeString(name) +
		"</span> " + html.EscapeString(snippet) + "</div>\n"
}

// mediaHTML 渲染图片：优先本地已下载文件，其次远程地址（预签名可能已过期）。
func mediaHTML(cc dal.ChatContent, roomDir string, local map[int64]string) string {
	src := ""
	if p, ok := local[cc.ID]; ok {
		if rel, err := filepath.Rel(roomDir, p); err == nil {
			src = filepath.ToSlash(rel)
		}
	}
	if src == "" {
		src = cc.ImageURL
	}
	if src == "" {
		return "<p class=\"text muted\">[图片]</p>\n"
	}
	return "<img class=\"media\" src=\"" + html.EscapeString(src) + "\" alt=\"聊天图片\" loading=\"lazy\">\n"
}

// videoHTML 渲染视频：优先本地已下载文件，其次远程直链。
//
// 视频的 video_url 是不带预签名的 S3 公开直链，不会像图片那样过期，
// 所以即使本地没下到，远程地址通常也仍然可播。
func videoHTML(cc dal.ChatContent, roomDir string, local map[int64]string) string {
	src := ""
	if p, ok := local[cc.ID]; ok {
		if rel, err := filepath.Rel(roomDir, p); err == nil {
			src = filepath.ToSlash(rel)
		}
	}
	if src == "" {
		src = cc.VideoURL
	}
	if src == "" {
		return "<p class=\"text muted\">[视频]</p>\n"
	}
	var b strings.Builder
	b.WriteString("<video class=\"media video\" controls preload=\"metadata\" playsinline")
	if cc.VideoWidth > 0 && cc.VideoHeight > 0 {
		b.WriteString(fmt.Sprintf(" width=\"%d\" height=\"%d\"", cc.VideoWidth, cc.VideoHeight))
	}
	b.WriteString(" src=\"" + html.EscapeString(src) + "\"></video>\n")
	return b.String()
}

// reactionHTML 把 reaction_json 渲染成一排表情计数。
func reactionHTML(raw string) string {
	if strings.TrimSpace(raw) == "" || raw == "null" {
		return ""
	}
	var r struct {
		Count     int `json:"count"`
		Reactions []struct {
			Type  string `json:"reaction_type"`
			Count int    `json:"count"`
		} `json:"reactions"`
	}
	if err := json.Unmarshal([]byte(raw), &r); err != nil || len(r.Reactions) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<div class=\"reactions\">")
	for _, it := range r.Reactions {
		if it.Count <= 0 {
			continue
		}
		emoji := reactionEmoji[it.Type]
		if emoji == "" {
			emoji = it.Type
		}
		b.WriteString("<span class=\"rc\" title=\"" + html.EscapeString(it.Type) + "\">" +
			emoji + " " + fmt.Sprint(it.Count) + "</span>")
	}
	b.WriteString("</div>\n")
	return b.String()
}

// chatHeader 生成吸顶头部：房间切换、按日期跳转、跳到最新、关键字搜索、只看 fc 主。
func chatHeader(owner *dal.Owner, room *dal.ChatRoom, rooms []dal.ChatRoom) string {
	avatar := room.Thumbnail
	if avatar == "" {
		avatar = owner.IconURL
	}
	var b strings.Builder
	b.WriteString("<header class=\"top\">\n")
	if avatar != "" {
		b.WriteString("<img class=\"room-avatar\" src=\"" + html.EscapeString(avatar) +
			"\" alt=\"\" onerror=\"this.style.display='none'\">\n")
	}
	b.WriteString("<select id=\"roomSel\" title=\"切换聊天室\">\n")
	for _, r := range rooms {
		sel := ""
		if r.ID == room.ID {
			sel = " selected"
		}
		link := filepath.ToSlash(filepath.Join("..", r.DirName, "index.html"))
		b.WriteString("<option value=\"" + html.EscapeString(link) + "\"" + sel + ">" +
			html.EscapeString(r.Name) + "</option>\n")
	}
	b.WriteString("</select>\n")
	b.WriteString("<div class=\"tools\">\n")
	b.WriteString("<label class=\"btn\" title=\"按日期跳转\">日期<input type=\"date\" id=\"dateJump\"></label>\n")
	b.WriteString("<button class=\"btn\" id=\"btnBottom\" type=\"button\" title=\"跳到最新\">最新</button>\n")
	b.WriteString("<button class=\"btn\" id=\"btnSearch\" type=\"button\" title=\"按关键字搜索\">搜索</button>\n")
	b.WriteString("<label class=\"btn\" title=\"只看 fc 主发的消息\"><input type=\"checkbox\" id=\"onlyOwner\">只看 fc 主</label>\n")
	b.WriteString("</div>\n</header>\n")
	b.WriteString("<div id=\"searchBar\" class=\"searchbar\" hidden>\n")
	b.WriteString("<input id=\"q\" type=\"search\" placeholder=\"输入关键字，回车或点击结果定位到上下文\">\n")
	b.WriteString("<div id=\"results\"></div>\n</div>\n")
	return b.String()
}

func chatFooter() string {
	return "<footer class=\"bottom\"><input type=\"text\" disabled placeholder=\"不支持发送消息（只读预览）\"></footer>\n"
}

const chatCSS = `
body{padding:0;background:#f6f8fa}
main{max-width:820px;margin:0 auto;padding:16px 12px 80px}
header.top{position:sticky;top:0;z-index:20;display:flex;align-items:center;gap:8px;flex-wrap:wrap;
  padding:10px 14px;background:rgba(255,255,255,.95);backdrop-filter:blur(6px);border-bottom:1px solid #eaeef2}
.room-avatar{width:32px;height:32px;border-radius:50%;object-fit:cover}
#roomSel{min-width:0;max-width:260px;font-size:.95rem;font-weight:600;padding:4px 6px;border:1px solid transparent;border-radius:6px;background:transparent}
#roomSel:hover{background:#f0f3f6}
.tools{margin-left:auto;display:flex;align-items:center;gap:6px;flex-wrap:wrap}
.btn{display:inline-flex;align-items:center;gap:4px;font-size:.8rem;color:#57606a;background:#f6f8fa;
  border:1px solid #d0d7de;border-radius:6px;padding:4px 8px;cursor:pointer}
.btn:hover{background:#eef1f4}
.btn input[type=date]{border:0;background:transparent;font-size:.8rem;color:inherit;width:7.5em}
.searchbar{position:sticky;top:53px;z-index:19;background:#fff;border-bottom:1px solid #eaeef2;padding:8px 14px}
.searchbar input{width:100%;box-sizing:border-box;padding:6px 10px;border:1px solid #d0d7de;border-radius:6px;font-size:.9rem}
#results{max-height:40vh;overflow:auto;margin-top:6px}
#results .hit{display:block;padding:6px 8px;border-radius:6px;cursor:pointer;font-size:.85rem}
#results .hit:hover{background:#f0f3f6}
#results .hit .t{color:#57606a;font-size:.78rem;margin-right:6px}
#results .hit mark{background:#fff8c5;padding:0 2px;border-radius:2px}
.datebadge{width:fit-content;margin:18px auto 12px;padding:2px 12px;border-radius:12px;background:#eaeef2;color:#57606a;font-size:.78rem}
.msg{display:flex;align-items:flex-start;gap:10px;margin-bottom:14px}
.avatar{width:36px;height:36px;border-radius:50%;object-fit:cover;flex:0 0 36px;background:#d0d7de}
.avatar.fallback{display:flex;align-items:center;justify-content:center;color:#fff;font-size:.9rem;background:#8c959f}
.msg .main{flex:1;min-width:0;max-width:78%}
.head{display:flex;align-items:baseline;gap:6px;flex-wrap:wrap}
.name{font-size:.9rem;font-weight:600}
.star{color:#d4a72c}
.time{font-size:.75rem;color:#8c959f}
.bubble{margin-top:4px;background:#fff;border:1px solid #eaeef2;border-radius:10px;padding:8px 12px;width:fit-content;max-width:100%}
.bubble .text{margin:0;font-size:.92rem;white-space:pre-wrap;word-break:break-word}
.bubble .text.muted{color:#8c959f}
.bubble .media{display:block;max-height:160px;max-width:100%;border-radius:8px;cursor:zoom-in}
.bubble .media.video{cursor:default;max-height:360px;background:#000}
.bubble .media+.text,.bubble .text+.media{margin-top:6px}
.reply{font-size:.8rem;color:#57606a;background:#f6f8fa;border-left:3px solid #d0d7de;border-radius:4px;padding:4px 8px;margin-bottom:6px}
.reply .rn{font-weight:600}
.reactions{margin-top:6px;display:flex;gap:6px;flex-wrap:wrap}
.rc{font-size:.75rem;color:#57606a;background:#f6f8fa;border:1px solid #eaeef2;border-radius:10px;padding:0 6px}
.msg.hl .bubble{box-shadow:0 0 0 2px #d4a72c}
.msg.hidden{display:none}
footer.bottom{position:fixed;left:0;right:0;bottom:0;z-index:20;padding:10px 14px;background:rgba(255,255,255,.95);border-top:1px solid #eaeef2}
footer.bottom input{width:100%;box-sizing:border-box;padding:8px 10px;border:1px solid #d0d7de;border-radius:8px;background:#f6f8fa;color:#8c959f}
#lightbox{position:fixed;inset:0;z-index:50;background:rgba(0,0,0,.85);display:flex;align-items:center;justify-content:center;cursor:zoom-out}
#lightbox[hidden]{display:none}
#lightbox img{max-width:96vw;max-height:96vh;object-fit:contain}
@media (prefers-color-scheme:dark){body{background:#0d1117}
header.top,footer.bottom,.searchbar{background:rgba(13,17,23,.95);border-color:#21262d}
#roomSel:hover,.btn:hover,#results .hit:hover{background:#161b22}
.btn{background:#161b22;border-color:#30363d;color:#9198a1}
.bubble{background:#161b22;border-color:#21262d}
.datebadge{background:#21262d;color:#9198a1}
.reply,.rc{background:#161b22;border-color:#30363d}
footer.bottom input{background:#161b22;border-color:#30363d}
.searchbar input{border-color:#30363d;background:#0d1117;color:#e6edf3}
#results .hit mark{background:#3d2e0a}}
`

const chatScript = `<div id="lightbox" hidden><img id="lightboxImg" alt=""></div>
<script>
(function () {
  var msgs = Array.prototype.slice.call(document.querySelectorAll('.msg'));
  var list = document.getElementById('list');
  var q = document.getElementById('q');
  var results = document.getElementById('results');
  var bar = document.getElementById('searchBar');
  var onlyOwner = document.getElementById('onlyOwner');

  function applyOwnerFilter() {
    msgs.forEach(function (m) {
      m.classList.toggle('hidden', onlyOwner.checked && m.dataset.owner !== '1');
    });
  }
  onlyOwner.addEventListener('change', applyOwnerFilter);

  document.getElementById('roomSel').addEventListener('change', function () {
    if (this.value) location.href = this.value;
  });

  document.getElementById('btnBottom').addEventListener('click', function () {
    window.scrollTo({ top: document.body.scrollHeight, behavior: 'smooth' });
  });

  document.getElementById('dateJump').addEventListener('change', function () {
    if (!this.value) return;
    var target = document.getElementById('d' + this.value);
    if (!target) {
      // 该日无消息：跳到之后最近的一天
      for (var i = 0; i < msgs.length; i++) {
        if (msgs[i].dataset.date >= this.value) { target = msgs[i]; break; }
      }
    }
    if (target) target.scrollIntoView({ behavior: 'smooth', block: 'start' });
  });

  document.getElementById('btnSearch').addEventListener('click', function () {
    bar.hidden = !bar.hidden;
    if (!bar.hidden) q.focus(); else { q.value = ''; results.innerHTML = ''; }
  });

  function highlight(el) {
    msgs.forEach(function (m) { m.classList.remove('hl'); });
    el.classList.add('hl');
    el.scrollIntoView({ behavior: 'smooth', block: 'center' });
  }

  function runSearch() {
    var kw = q.value.trim().toLowerCase();
    results.innerHTML = '';
    if (!kw) return;
    msgs.forEach(function (m) {
      var text = m.querySelector('.bubble').innerText;
      if (text.toLowerCase().indexOf(kw) < 0) return;
      var hit = document.createElement('a');
      hit.className = 'hit';
      var time = m.querySelector('.time').textContent;
      var idx = text.toLowerCase().indexOf(kw);
      var snip = text.slice(Math.max(0, idx - 20), idx + 40).replace(/\s+/g, ' ');
      hit.innerHTML = '<span class="t"></span><span class="s"></span>';
      hit.querySelector('.t').textContent = time;
      hit.querySelector('.s').textContent = snip;
      hit.addEventListener('click', function () { highlight(m); });
      results.appendChild(hit);
    });
    if (!results.children.length) {
      results.innerHTML = '<div class="hit">没有匹配的消息</div>';
    }
  }
  q.addEventListener('input', runSearch);

  list.addEventListener('click', function (e) {
    var t = e.target;
    // 只对图片开灯箱；视频有自己的 controls，不能塞进 <img>。
    if (t.tagName === 'IMG' && t.classList.contains('media')) {
      document.getElementById('lightboxImg').src = t.src;
      document.getElementById('lightbox').hidden = false;
    }
  });
  document.getElementById('lightbox').addEventListener('click', function () {
    this.hidden = true;
  });
  document.addEventListener('keydown', function (e) {
    if (e.key === 'Escape') {
      document.getElementById('lightbox').hidden = true;
      if (!bar.hidden) { bar.hidden = true; q.value = ''; results.innerHTML = ''; }
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
      e.preventDefault();
      bar.hidden = false;
      q.focus();
    }
  });

  window.scrollTo(0, document.body.scrollHeight);
})();
</script>
`
