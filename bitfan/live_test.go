package bitfan

import (
	"encoding/json"
	"testing"
)

// TestBroadcastCommentAmount 打赏金额的解析。
//
// 线上实测：kanfc 那边的接口对带小数的金额会返回 `160.0`，用 int64 接收会报
// `json: cannot unmarshal number 160.0 into Go struct field ... of type int64`，
// 而这里是整页一起 Unmarshal，一条打赏评论就能让整场直播的评论全部丢弃。
func TestBroadcastCommentAmount(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		tip   bool
		value int64
	}{
		{"整数金额", `{"id":1,"body":"a","amount":500,"currency":"JPY"}`, true, 500},
		{"小数金额", `{"id":2,"body":"b","amount":160.0,"currency":"JPY"}`, true, 160},
		{"带小数位", `{"id":3,"body":"c","amount":160.5}`, true, 161},
		{"没有金额", `{"id":4,"body":"d"}`, false, 0},
		{"金额为零", `{"id":5,"body":"e","amount":0}`, false, 0},
	}
	for _, tc := range cases {
		var c BroadcastComment
		if err := json.Unmarshal([]byte(tc.raw), &c); err != nil {
			t.Fatalf("%s: 解析失败: %v", tc.name, err)
		}
		if got := c.IsTip(); got != tc.tip {
			t.Errorf("%s: IsTip() = %v, 期望 %v", tc.name, got, tc.tip)
		}
		if got := c.AmountValue(); got != tc.value {
			t.Errorf("%s: AmountValue() = %d, 期望 %d", tc.name, got, tc.value)
		}
	}
}
