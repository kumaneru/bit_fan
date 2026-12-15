package bitfan

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func resetRateLimit() {
	rateMu.Lock()
	rateUntil = time.Time{}
	rateMu.Unlock()
}

func TestParseRetryAfter(t *testing.T) {
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"", 30 * time.Second},
		{"7", 7 * time.Second},
		{"0", time.Second},          // 下限 1 秒
		{"-5", 30 * time.Second},    // 负数视为无效，按默认
		{"99999", 10 * time.Minute}, // 上限 10 分钟
		{"not-a-number", 30 * time.Second},
	}
	for _, c := range cases {
		if got := parseRetryAfter(c.in); got != c.want {
			t.Errorf("parseRetryAfter(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	future := time.Now().Add(5 * time.Second).UTC().Format(http.TimeFormat)
	if d := parseRetryAfter(future); d <= 0 || d > 10*time.Minute {
		t.Errorf("HTTP 日期应解析成正的等待时间，得到 %v", d)
	}
	past := time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat)
	if d := parseRetryAfter(past); d != time.Second {
		t.Errorf("过去的 HTTP 日期应按下限 1 秒，得到 %v", d)
	}
}

func TestRateLimitCooldown(t *testing.T) {
	resetRateLimit()
	t.Cleanup(resetRateLimit)

	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("slow down"))
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	c := NewClient()

	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp, _, err := c.do(req)
	if err != nil || resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("第一次应拿到 429: resp=%v err=%v", resp, err)
	}

	started := time.Now()
	req2, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	resp2, body, err := c.do(req2)
	if err != nil || resp2.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("冷却后第二次应成功: resp=%v body=%q err=%v", resp2, body, err)
	}
	if elapsed := time.Since(started); elapsed < 800*time.Millisecond {
		t.Fatalf("第二次请求没有等够 Retry-After: 只等了 %v", elapsed)
	}
}

func TestDownloadToFileSignatureExpired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("URL signature expired"))
	}))
	defer srv.Close()
	c := NewClient()
	_, _, _, err := c.DownloadToFile(srv.URL, filepath.Join(t.TempDir(), "x.bin"))
	if !errors.Is(err, ErrMediaSignatureExpired) {
		t.Fatalf("流式下载遇到签名过期应返回 ErrMediaSignatureExpired，得到 %v", err)
	}
}
