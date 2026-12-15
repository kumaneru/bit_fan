package main

import (
	"flag"
	"fmt"
	"strings"
	"time"
	"unicode"

	"bit_fan/dal"
	"bit_fan/utils"
)

// cmdSearch 离线搜索本地聊天记录（正文 / 昵称），按时间倒序输出。
func cmdSearch(args []string, gf globalFlags) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	room := fs.Int64("room", 0, "只搜指定聊天室 id")
	limit := fs.Int("limit", 30, "最多显示条数")
	if err := fs.Parse(args); err != nil {
		return err
	}
	kw := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if kw == "" {
		return fmt.Errorf("用法: bit_fan search [--room ID] [--limit N] <关键字>")
	}
	if *limit <= 0 {
		*limit = 30
	}
	if err := initDB(); err != nil {
		return err
	}
	defer dal.Close()

	hits, err := dal.SearchChatContents(kw, *room, *limit)
	if err != nil {
		return err
	}
	if len(hits) == 0 {
		fmt.Printf("没有找到包含 %q 的消息\n", kw)
		return nil
	}
	fmt.Printf("找到 %d 条包含 %q 的消息（按时间从新到旧）：\n\n", len(hits), kw)
	for _, h := range hits {
		fmt.Printf("#%d  %s  [%s] %s: %s\n",
			h.ContentID, searchTime(h), searchRoomLabel(h), searchNick(h),
			searchSnippet(h.Body, h.Type, kw, 100))
	}
	return nil
}

func searchTime(h dal.ChatSearchHit) string {
	if h.CreatedUnix > 0 {
		return time.Unix(h.CreatedUnix, 0).In(utils.JST).Format("2006-01-02 15:04:05")
	}
	if t, err := utils.ParseTime(h.CreatedAt); err == nil {
		return t.In(utils.JST).Format("2006-01-02 15:04:05")
	}
	return h.CreatedAt
}

func searchRoomLabel(h dal.ChatSearchHit) string {
	switch {
	case h.OwnerName != "" && h.RoomName != "":
		return h.OwnerName + " / " + h.RoomName
	case h.RoomName != "":
		return h.RoomName
	case h.OwnerName != "":
		return h.OwnerName
	default:
		return "聊天室 " + fmt.Sprint(h.RoomID)
	}
}

func searchNick(h dal.ChatSearchHit) string {
	if strings.TrimSpace(h.Nickname) == "" {
		return "（无昵称）"
	}
	return h.Nickname
}

// searchSnippet 压缩空白并截取关键字附近的一段，避免一条长消息刷屏。
func searchSnippet(body, typ, kw string, maxRunes int) string {
	s := strings.Join(strings.Fields(body), " ")
	if s == "" {
		if typ != "" {
			return "[" + typ + "]"
		}
		return "（空）"
	}
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	start := 0
	if idx := runeIndexFold(r, []rune(kw)); idx >= 0 {
		if start = idx - maxRunes/3; start < 0 {
			start = 0
		}
	}
	end := start + maxRunes
	if end > len(r) {
		end = len(r)
		if start = end - maxRunes; start < 0 {
			start = 0
		}
	}
	out := string(r[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(r) {
		out += "…"
	}
	return out
}

// runeIndexFold 按 rune 做大小写不敏感的子串查找（避免把多字节字符切坏）。
func runeIndexFold(hay, needle []rune) int {
	if len(needle) == 0 || len(needle) > len(hay) {
		return -1
	}
	for i := 0; i+len(needle) <= len(hay); i++ {
		ok := true
		for j := range needle {
			if unicode.ToLower(hay[i+j]) != unicode.ToLower(needle[j]) {
				ok = false
				break
			}
		}
		if ok {
			return i
		}
	}
	return -1
}
