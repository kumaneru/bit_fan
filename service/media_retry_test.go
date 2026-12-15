package service

import "testing"

// TestMediaRetryDelay 指数退避：20s 起翻倍，封顶 1 小时。
func TestMediaRetryDelay(t *testing.T) {
	want := []int64{20, 40, 80, 160, 320, 640, 1280, 2560, 3600, 3600}
	for i, w := range want {
		if got := mediaRetryDelay(i + 1); got != w {
			t.Errorf("attempts %d → %d，期望 %d", i+1, got, w)
		}
	}
	if got := mediaRetryDelay(0); got != 20 {
		t.Errorf("attempts 0 应按下限 20 秒，得到 %d", got)
	}
}
