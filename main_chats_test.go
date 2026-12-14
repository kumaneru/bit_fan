package main

import (
	"io"
	"testing"

	"bit_fan/dal"
)

// testPicker 构造一个不碰数据库、按键来自固定序列的选择器。
func testPicker(rooms []*dal.ChatRoom, keys []string) (*roomPicker, map[string]bool, map[int64]bool) {
	saved := map[int64]bool{}
	pos := 0
	p := &roomPicker{
		groups:        []roomGroup{{Owner: dal.Owner{Name: "测试", StockCode: "test"}, Rooms: rooms}},
		flat:          rooms,
		counts:        map[int64]int64{},
		out:           io.Discard,
		interactive:   true,
		persist:       func(id int64, skip bool) { saved[id] = skip },
		clearProgress: func() {},
		key: func() (string, error) {
			if pos >= len(keys) {
				return "enter", nil
			}
			k := keys[pos]
			pos++
			return k, nil
		},
	}
	return p, map[string]bool{}, saved
}

func threeRooms() []*dal.ChatRoom {
	return []*dal.ChatRoom{
		{ID: 1, Name: "ENGAWA CHAT"},
		{ID: 2, Name: "秘密の屋根裏部屋"},
		{ID: 3, Name: "第三个"},
	}
}

func TestPickerToggleAndConfirm(t *testing.T) {
	rooms := threeRooms()
	p, _, saved := testPicker(rooms, []string{"space", "enter"})

	ok, err := p.runKeys()
	if err != nil || !ok {
		t.Fatalf("应当确认退出: ok=%v err=%v", ok, err)
	}
	if !rooms[0].SkipChats {
		t.Fatalf("空格应当把第一项切到「不拉取」")
	}
	if !saved[1] {
		t.Fatalf("切换后应当立即落库")
	}
	if rooms[1].SkipChats || rooms[2].SkipChats {
		t.Fatalf("未操作的行不应变化")
	}
}

func TestPickerMoveDown(t *testing.T) {
	rooms := threeRooms()
	p, _, saved := testPicker(rooms, []string{"down", "down", "space", "enter"})

	if ok, _ := p.runKeys(); !ok {
		t.Fatal("应当确认退出")
	}
	if !rooms[2].SkipChats {
		t.Fatalf("两次下移后应切换第三项，实际 idx=%d", p.idx)
	}
	if !saved[3] {
		t.Fatalf("第三项应落库")
	}
	if rooms[0].SkipChats {
		t.Fatalf("第一项不应被切换")
	}
}

func TestPickerMoveBounds(t *testing.T) {
	rooms := threeRooms()
	p, _, _ := testPicker(rooms, []string{"up", "up", "space", "down", "down", "down", "down", "space", "enter"})

	if ok, _ := p.runKeys(); !ok {
		t.Fatal("应当确认退出")
	}
	if !rooms[0].SkipChats {
		t.Fatal("连续上移应停在第 0 行并被空格切换")
	}
	if !rooms[2].SkipChats {
		t.Fatal("连续下移应停在最后一行并被空格切换")
	}
}

func TestPickerEscIsIgnored(t *testing.T) {
	rooms := threeRooms()
	// Esc 不应当取消，也不应当回滚；必须再按回车才结束。
	p, _, saved := testPicker(rooms, []string{"space", "esc", "enter"})

	ok, err := p.runKeys()
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("Esc 不应结束选择，只能回车确认")
	}
	if !rooms[0].SkipChats {
		t.Fatal("Esc 不应回滚已做的选择")
	}
	if !saved[1] {
		t.Fatal("切换结果应保留在库里")
	}
}

func TestPickerAllAndNone(t *testing.T) {
	rooms := threeRooms()
	p, _, _ := testPicker(rooms, []string{"none", "enter"})
	p.runKeys()
	for _, r := range rooms {
		if !r.SkipChats {
			t.Fatalf("none 之后 %s 应为不拉取", r.Name)
		}
	}

	rooms = threeRooms()
	p2, _, _ := testPicker(rooms, []string{"none", "all", "enter"})
	p2.runKeys()
	for _, r := range rooms {
		if r.SkipChats {
			t.Fatalf("all 之后 %s 应为拉取", r.Name)
		}
	}
}

func TestRoomMark(t *testing.T) {
	if got := roomMark(&dal.ChatRoom{}); got != "[x]" {
		t.Fatalf("默认（拉取）应为 [x]，实际 %s", got)
	}
	if got := roomMark(&dal.ChatRoom{SkipChats: true}); got != "[ ]" {
		t.Fatalf("不拉取应为 [ ]，实际 %s", got)
	}
}

func TestPadAndTruncate(t *testing.T) {
	// 「秘密の屋根裏部屋」= 8 个全角字符 = 16 列。
	if w := displayWidth("秘密の屋根裏部屋"); w != 16 {
		t.Fatalf("全角宽度计算错误: %d", w)
	}
	if w := displayWidth("ENGAWA CHAT"); w != 11 {
		t.Fatalf("半角宽度计算错误: %d", w)
	}
	if got := displayWidth(padRight("秘密", 10)); got != 10 {
		t.Fatalf("补齐后应为 10 列，实际 %d", got)
	}
	if got := truncateWidth("秘密の屋根裏部屋", 8); displayWidth(got) > 8 {
		t.Fatalf("截断超出宽度: %q (%d)", got, displayWidth(got))
	}
}
