package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"bit_fan/dal"
)

// roomGroup 是聊天室表格里的一组：一个站点下的全部聊天室。
type roomGroup struct {
	Owner dal.Owner
	Rooms []*dal.ChatRoom
}

const roomHelp = "[x] = 拉取聊天记录，[ ] = 不拉取"

// isWideRune 判断字符在终端里是否占两列（CJK、假名、全角、emoji）。
func isWideRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x115F,
		r >= 0x2E80 && r <= 0x303E,
		r >= 0x3041 && r <= 0x33FF,
		r >= 0x3400 && r <= 0x4DBF,
		r >= 0x4E00 && r <= 0x9FFF,
		r >= 0xA000 && r <= 0xA4CF,
		r >= 0xAC00 && r <= 0xD7A3,
		r >= 0xF900 && r <= 0xFAFF,
		r >= 0xFE30 && r <= 0xFE6F,
		r >= 0xFF00 && r <= 0xFF60,
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1FAFF:
		return true
	}
	return false
}

// displayWidth 估算字符串在终端里占的列数。
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if isWideRune(r) {
			w += 2
		} else {
			w++
		}
	}
	return w
}

// padRight 按终端列宽右补空格（不能用 %-Ns，它按字节算，中文会歪）。
func padRight(s string, width int) string {
	if w := displayWidth(s); w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

// truncateWidth 把名字截到指定列宽，超出部分用省略号。
func truncateWidth(s string, width int) string {
	if displayWidth(s) <= width {
		return s
	}
	var b strings.Builder
	cur := 0
	for _, r := range s {
		rw := 1
		if isWideRune(r) {
			rw = 2
		}
		if cur+rw > width-1 {
			break
		}
		b.WriteRune(r)
		cur += rw
	}
	b.WriteString("…")
	return b.String()
}

// roomMark 返回复选框：[x] = 拉取，[ ] = 不拉取。
func roomMark(r *dal.ChatRoom) string {
	if r.SkipChats {
		return "[ ]"
	}
	return "[x]"
}

// printRooms 输出静态表格（非交互场景用），返回按显示顺序摊平后的房间。
func printRooms(w io.Writer, groups []roomGroup) []*dal.ChatRoom {
	var flat []*dal.ChatRoom
	for _, g := range groups {
		if len(g.Rooms) == 0 {
			continue
		}
		fmt.Fprintf(w, "== %s (%s) ==\n", g.Owner.Name, ownerSlug(g.Owner))
		for _, r := range g.Rooms {
			flat = append(flat, r)
			fmt.Fprintf(w, "%s %3d  %s %7d 条\n",
				roomMark(r), len(flat), padRight(truncateWidth(r.Name, 34), 36), dal.CountContents(r.ID))
		}
	}
	return flat
}

// ownerSlug 返回表头里显示用的站点标识（优先用 fc 子域名，比 stock.code 的哈希好认）。
func ownerSlug(o dal.Owner) string {
	if o.FanclubSubdomain != "" {
		return o.FanclubSubdomain
	}
	return o.StockCode
}

// roomPicker 是一个可以用方向键 + 空格操作的复选框列表。
type roomPicker struct {
	groups []roomGroup
	flat   []*dal.ChatRoom
	counts map[int64]int64
	idx    int
	vt     bool
	out    io.Writer
	// interactive 表示标准输入是控制台；为 false 时 run 直接返回（脚本 / 重定向）。
	interactive bool
	// key 默认读真实按键；测试里换成固定的按键序列。
	key func() (string, error)
	// persist 默认写数据库；测试里换成内存记录。
	persist func(id int64, skip bool)
	// clearProgress 默认擦掉控制台里的进度行；测试里换成空函数。
	clearProgress func()
}

func newRoomPicker(groups []roomGroup) *roomPicker {
	p := &roomPicker{
		groups:        groups,
		counts:        map[int64]int64{},
		out:           os.Stdout,
		interactive:   stdinIsConsole(),
		key:           readKey,
		persist:       func(id int64, skip bool) { _ = dal.SetRoomSkipChats(id, skip) },
		clearProgress: clearProgressLine,
		vt:            enableVT(),
	}
	for _, g := range groups {
		for _, r := range g.Rooms {
			p.flat = append(p.flat, r)
			p.counts[r.ID] = dal.CountContents(r.ID)
		}
	}
	return p
}

// apply 切换某个房间的状态并立即落库。
func (p *roomPicker) apply(i int, skip bool) {
	if i < 0 || i >= len(p.flat) {
		return
	}
	r := p.flat[i]
	if r.SkipChats == skip {
		return
	}
	r.SkipChats = skip
	p.persist(r.ID, skip)
}

// draw 重画整张表。支持 VT 时清屏回到左上角，否则退回滚动重印。
func (p *roomPicker) draw() {
	if p.vt {
		fmt.Fprint(p.out, "\x1b[2J\x1b[H")
	}
	fmt.Fprintln(p.out, "聊天室拉取设置（空格切换，改完回车保存）")
	fmt.Fprintln(p.out)
	idx := 0
	for _, g := range p.groups {
		if len(g.Rooms) == 0 {
			continue
		}
		fmt.Fprintf(p.out, "== %s (%s) ==\n", g.Owner.Name, ownerSlug(g.Owner))
		for _, r := range g.Rooms {
			cursor := " "
			if idx == p.idx {
				cursor = ">"
			}
			fmt.Fprintf(p.out, "%s %s %3d  %s %7d 条\n",
				cursor, roomMark(r), idx+1,
				padRight(truncateWidth(r.Name, 34), 36), p.counts[r.ID])
			idx++
		}
		fmt.Fprintln(p.out)
	}
	fmt.Fprintln(p.out, roomHelp)
	fmt.Fprintln(p.out, "↑↓ 移动 · 空格切换 · a 全拉取 · n 全不拉取 · 回车确认")
}

// run 进入交互，返回是否确认。取消时会把状态回滚到进入前。
func (p *roomPicker) run() (bool, error) {
	if len(p.flat) == 0 {
		return true, nil
	}
	if !p.interactive {
		return true, nil
	}
	restore, err := keyMode()
	if err != nil {
		// 拿不到原始按键（老终端）：退化为逐行输入编号。
		return p.runByLine()
	}
	defer restore()
	return p.runKeys()
}

// runKeys 是真正的按键循环（与终端模式无关，便于测试）。
func (p *roomPicker) runKeys() (bool, error) {
	p.clearProgress()
	p.draw()
	for {
		k, err := p.key()
		if err != nil {
			return false, err
		}
		switch k {
		case "up":
			if p.idx > 0 {
				p.idx--
			}
		case "down":
			if p.idx < len(p.flat)-1 {
				p.idx++
			}
		case "space":
			p.apply(p.idx, !p.flat[p.idx].SkipChats)
		case "all":
			for i := range p.flat {
				p.apply(i, false)
			}
		case "none":
			for i := range p.flat {
				p.apply(i, true)
			}
		case "enter":
			return true, nil
		default:
			// Esc / q / 其他键一律忽略：这一屏必须按回车确认，避免误触丢掉刚做的选择。
			continue
		}
		p.draw()
	}
}

// runByLine 是不能读原始按键时的回退：输入编号切换，回车结束。
func (p *roomPicker) runByLine() (bool, error) {
	p.clearProgress()
	printRooms(p.out, p.groups)
	fmt.Println(roomHelp)
	fmt.Println("当前终端不支持方向键，改为输入编号切换（多个用空格分隔），直接回车结束。")
	in := bufio.NewReader(os.Stdin)
	for {
		fmt.Print("编号: ")
		line, err := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		for _, tok := range strings.FieldsFunc(line, func(r rune) bool {
			return r == ' ' || r == ',' || r == '，' || r == '、' || r == '\t'
		}) {
			n, convErr := strconv.Atoi(tok)
			if convErr != nil || n < 1 || n > len(p.flat) {
				fmt.Printf("  忽略无效的输入: %s\n", tok)
				continue
			}
			r := p.flat[n-1]
			p.apply(n-1, !r.SkipChats)
			state := "拉取"
			if r.SkipChats {
				state = "不拉取"
			}
			fmt.Printf("  %s %d %s → %s\n", roomMark(r), n, r.Name, state)
		}
	}
}

// cmdChatRooms 处理 --set-groupchats：不抓取任何内容，只列出聊天室的拉取设置并允许切换。
func cmdChatRooms(gf globalFlags) error {
	syncer, err := buildSyncer(gf)
	if err != nil {
		return err
	}
	defer dal.Close()

	owners, err := dal.AllOwners()
	if err != nil {
		return err
	}
	var groups []roomGroup
	for _, o := range owners {
		rows, err := dal.ListRooms(o.Code)
		if err != nil {
			continue
		}
		var rooms []*dal.ChatRoom
		if len(rows) == 0 {
			// 本地还没有这个站点的聊天室：只拉列表（不抓消息），否则表格是空的没法选。
			if o.StockCode == "" {
				continue
			}
			fetched, _, ferr := syncer.FetchRooms(&o)
			if ferr != nil {
				fmt.Printf("  [warn] 拉取 %s 的聊天室列表失败: %v\n", o.Name, ferr)
				continue
			}
			rooms = fetched
		} else {
			for i := range rows {
				rooms = append(rooms, &rows[i])
			}
		}
		groups = append(groups, roomGroup{Owner: o, Rooms: rooms})
	}
	if len(groups) == 0 {
		fmt.Println("本地还没有任何聊天室记录。先跑一次同步再来设置。")
		return nil
	}

	if !stdinIsConsole() {
		// 非交互（脚本 / 重定向）：只打印当前状态，不等人输入。
		printRooms(os.Stdout, groups)
		fmt.Println(roomHelp)
		return nil
	}

	p := newRoomPicker(groups)
	ok, err := p.run()
	if err != nil {
		return err
	}
	fmt.Println()
	if !ok {
		fmt.Println("未能读取按键，本轮没有改动设置。")
		return nil
	}
	// 表格最后一次绘制就停在屏幕上，这里只确认一句，不再整表重印。
	fmt.Println("已保存。")
	return nil
}

// askFreshRooms 是首次同步时给用户看的列表：这些聊天室本地还没有记录。
// 默认全部拉取，用户把不想拉的那几个用空格取消即可。
func askFreshRooms(owner *dal.Owner, fresh []*dal.ChatRoom) map[int64]bool {
	fmt.Println()
	fmt.Printf("== %s (%s)：下面这些聊天室还没有同步过 ==\n", owner.Name, owner.StockCode)
	p := newRoomPicker([]roomGroup{{Owner: *owner, Rooms: fresh}})
	ok, _ := p.run()
	if !ok {
		fmt.Println("未能读取按键，本次全部按拉取处理（之后可以用 --set-groupchats 改）。")
	}
	skip := map[int64]bool{}
	n := 0
	for _, r := range fresh {
		if r.SkipChats {
			skip[r.ID] = true
			n++
		}
	}
	fmt.Printf("已选择：%d 个不拉取聊天记录，%d 个正常拉取\n", n, len(fresh)-n)
	return skip
}
