// Package bitfan 封装 bitfan.id 的登录、鉴权与 API 访问。
package bitfan

import (
	"compress/gzip"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"bit_fan/config"
	"bit_fan/utils"
)

// Client 是带会话的 HTTP 客户端。
//
// 鉴权结论（实测）：
//   - user-api.bitfan.id 只认 Cookie: jwt=<jwt>，不需要 App 的 access_token；
//   - jwt 1 小时过期，但只要带上 _bitfan_session 请求 bitfan.id 任意页面，
//     服务端就会通过 Set-Cookie 重新签发 jwt，同时把会话 cookie 再续 7 天。
type Client struct {
	HTTP  *http.Client
	Debug bool
	// Retry 单个请求的尝试次数（含首次）。
	Retry int
}

// NewClient 按配置构造客户端。
func NewClient() *Client {
	transport := &http.Transport{
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   25 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
	}
	if proxy := config.ProxyURL(); proxy != nil {
		transport.Proxy = http.ProxyURL(proxy)
	} else {
		transport.Proxy = http.ProxyFromEnvironment
	}
	return &Client{
		HTTP: &http.Client{
			Transport: transport,
			Timeout:   60 * time.Second,
			// 登录流程需要逐跳观察 302，不能自动跟随。
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		Retry: 3,
	}
}

// NewDownloadClient 构造下载媒体用的客户端（超时更长）。
func NewDownloadClient() *Client {
	c := NewClient()
	c.HTTP.Timeout = 10 * time.Minute
	return c
}

// cookieHeader 拼出当前会话的 Cookie 头。
func cookieHeader() string {
	parts := make([]string, 0, len(config.Sess.Cookies))
	for name, value := range config.Sess.Cookies {
		if value == "" {
			continue
		}
		parts = append(parts, name+"="+value)
	}
	return strings.Join(parts, "; ")
}

// captureCookies 把响应里的 Set-Cookie 写回会话；发生变化时落盘。
func captureCookies(resp *http.Response) {
	changed := false
	for _, ck := range resp.Cookies() {
		if ck.Name == "" {
			continue
		}
		if ck.Value == "" && ck.MaxAge < 0 {
			// 被清除的 cookie
			if _, ok := config.Sess.Cookies[ck.Name]; ok {
				delete(config.Sess.Cookies, ck.Name)
				changed = true
			}
			continue
		}
		if config.Sess.Cookies[ck.Name] != ck.Value {
			config.SetCookie(ck.Name, ck.Value)
			changed = true
		}
	}
	if changed {
		if exp, err := JWTExpiry(config.Cookie(config.JWTCookieName)); err == nil {
			config.Sess.JWTExp = exp
		}
		_ = config.SaveSession()
	}
}

// 429 限流处理：全进程共用一个冷却终点。
//
// 服务端返回 429 时往往带 Retry-After（秒数或 HTTP 日期）。同步/录制是单进程串行请求，
// 只要记住这个时间点，在冷却结束前所有请求（API、网页、下载）先等够了再发；
// 否则一轮同步里后续请求会接着撞 429，整轮直接失败。
var (
	rateMu    sync.Mutex
	rateUntil time.Time
)

// rateLimitWait 阻塞到当前 429 冷却结束。
func rateLimitWait() {
	rateMu.Lock()
	until := rateUntil
	rateMu.Unlock()
	if d := time.Until(until); d > 0 {
		time.Sleep(d)
	}
}

// noteRateLimit 按 Retry-After 记录冷却终点，返回本次要等多久。
func noteRateLimit(resp *http.Response) time.Duration {
	wait := parseRetryAfter(resp.Header.Get("Retry-After"))
	rateMu.Lock()
	if t := time.Now().Add(wait); t.After(rateUntil) {
		rateUntil = t
	}
	rateMu.Unlock()
	return wait
}

// parseRetryAfter 解析 Retry-After 头：秒数或 HTTP 日期；没有/无效时按 30 秒。
// 下限 1 秒，上限 10 分钟（防服务端给出离谱的长等待）。
func parseRetryAfter(v string) time.Duration {
	const (
		fallback = 30 * time.Second
		minWait  = time.Second
		maxWait  = 10 * time.Minute
	)
	clamp := func(d time.Duration) time.Duration {
		if d < minWait {
			return minWait
		}
		if d > maxWait {
			return maxWait
		}
		return d
	}
	v = strings.TrimSpace(v)
	if v == "" {
		return fallback
	}
	if n, err := strconv.Atoi(v); err == nil {
		if n < 0 {
			return fallback
		}
		return clamp(time.Duration(n) * time.Second)
	}
	if at, err := http.ParseTime(v); err == nil {
		return clamp(time.Until(at))
	}
	return fallback
}

// do 发送请求并读取响应体（自动处理 gzip），返回响应与 body。
func (c *Client) do(req *http.Request) (*http.Response, []byte, error) {
	rateLimitWait()
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests {
		noteRateLimit(resp)
	}

	var reader io.Reader = resp.Body
	if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		gz, err := gzip.NewReader(resp.Body)
		if err != nil {
			return resp, nil, err
		}
		defer gz.Close()
		reader = gz
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return resp, nil, err
	}
	captureCookies(resp)
	if c.Debug {
		fmt.Printf("[debug] %s %s -> %s (%d bytes)\n", req.Method, redactURL(req.URL.String()), resp.Status, len(body))
	}
	return resp, body, nil
}

// WebRequest 请求 bitfan.id 主站（浏览器 UA + 全部会话 cookie）。
func (c *Client) WebRequest(method, rawURL string, form url.Values, headers map[string]string) (*http.Response, []byte, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, rawURL, body)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("User-Agent", config.WebUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	req.Header.Set("Accept-Language", "ja,en-US;q=0.9,en;q=0.8")
	req.Header.Set("Accept-Encoding", "gzip")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if ck := cookieHeader(); ck != "" {
		req.Header.Set("Cookie", ck)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return c.do(req)
}

// APIGet 调用 user-api（App UA + jwt cookie），自动重试与 401 续签。
func (c *Client) APIGet(path string, query url.Values, out any) error {
	body, err := c.APIGetRaw(path, query)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("解析 %s 响应失败: %v (body=%s)", path, err, truncate(string(body), 300))
	}
	return nil
}

// APIGetRaw 同 APIGet，但返回原始响应体（需要保留未知字段时使用）。
func (c *Client) APIGetRaw(path string, query url.Values) ([]byte, error) {
	rawURL := config.APIBaseURL + path
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}

	var lastErr error
	for attempt := 1; attempt <= c.Retry; attempt++ {
		if err := c.ensureJWT(); err != nil {
			return nil, err
		}
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("User-Agent", config.AppUserAgent)
		req.Header.Set("Accept", "*/*")
		req.Header.Set("Accept-Language", "ja")
		req.Header.Set("Accept-Encoding", "gzip")
		if jwt := config.Cookie(config.JWTCookieName); jwt != "" {
			req.Header.Set("Cookie", config.JWTCookieName+"="+jwt)
		}

		resp, body, err := c.do(req)
		if err != nil {
			lastErr = err
			sleepBackoff(attempt)
			continue
		}
		switch {
		case resp.StatusCode == http.StatusUnauthorized:
			// jwt 失效：强制换新后重试一次。
			if err := c.RefreshJWT(true); err != nil {
				return nil, err
			}
			lastErr = errors.New("401 Unauthorized（已尝试续签 jwt）")
			continue
		case resp.StatusCode == http.StatusForbidden:
			return nil, fmt.Errorf("403 Forbidden：%s\n"+
				"若响应来自 AWS WAF（server: awselb），说明当前出口 IP 被拦，"+
				"请在 config.yaml 的 proxy 或 --proxy 指定境外代理（当前代理：%s）",
				truncate(string(body), 200), config.ProxyDesc())
		case resp.StatusCode == http.StatusTooManyRequests:
			// 429：冷却时间已由 do() 记下，下一轮请求前会等够 Retry-After 再发。
			lastErr = fmt.Errorf("限流 429（Retry-After 后重试）")
			continue
		case resp.StatusCode >= 500:
			lastErr = fmt.Errorf("服务端 %s：%s", resp.Status, truncate(string(body), 200))
			sleepBackoff(attempt)
			continue
		case resp.StatusCode != http.StatusOK:
			return nil, fmt.Errorf("请求 %s 返回 %s：%s", path, resp.Status, truncate(string(body), 300))
		}
		return body, nil
	}
	if lastErr == nil {
		lastErr = errors.New("请求失败")
	}
	return nil, fmt.Errorf("请求 %s 失败（重试 %d 次）：%v", path, c.Retry, lastErr)
}

// ensureJWT 保证本地有一个还没过期的 jwt。
func (c *Client) ensureJWT() error {
	jwt := config.Cookie(config.JWTCookieName)
	if jwt != "" {
		if exp, err := JWTExpiry(jwt); err == nil && exp > time.Now().Unix()+120 {
			return nil
		}
	}
	return c.RefreshJWT(false)
}

// DownloadBytes 下载媒体（S3 预签名 URL，无需鉴权），返回内容与 Content-Type。
func (c *Client) DownloadBytes(rawURL string) ([]byte, string, error) {
	var lastErr error
	for attempt := 1; attempt <= c.Retry; attempt++ {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("User-Agent", config.AppUserAgent)
		req.Header.Set("Accept", "*/*")

		resp, body, err := c.do(req)
		if err != nil {
			lastErr = err
			sleepBackoff(attempt)
			continue
		}
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("下载返回 %s：%s", resp.Status, truncate(string(body), 200))
			if resp.StatusCode == http.StatusForbidden {
				if strings.TrimSpace(string(body)) == "URL signature expired" {
					return nil, "", ErrMediaSignatureExpired
				}
				// 预签名过期或被 WAF 拦，重试没有意义。
				return nil, "", lastErr
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				continue // 冷却已记录，do() 下一轮会等够再发
			}
			sleepBackoff(attempt)
			continue
		}
		return body, resp.Header.Get("Content-Type"), nil
	}
	if lastErr == nil {
		lastErr = errors.New("下载失败")
	}
	return nil, "", lastErr
}

func sleepBackoff(attempt int) {
	time.Sleep(time.Duration(attempt) * 800 * time.Millisecond)
}

// DownloadToFile 流式下载到 dst，返回写入字节数、content-type 与内容的 MD5（十六进制）。
//
// 视频等大文件走这里：DownloadBytes 会把整个响应读进内存，
// 几十 MB 的视频既费内存也容易在中断时白下。
func (c *Client) DownloadToFile(rawURL, dst string) (int64, string, string, error) {
	var lastErr error
	for attempt := 1; attempt <= c.Retry; attempt++ {
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			return 0, "", "", err
		}
		req.Header.Set("User-Agent", config.AppUserAgent)
		req.Header.Set("Accept", "*/*")

		rateLimitWait()
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			sleepBackoff(attempt)
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			noteRateLimit(resp)
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			resp.Body.Close()
			lastErr = fmt.Errorf("下载返回 %s：%s", resp.Status, truncate(string(body), 200))
			if resp.StatusCode == http.StatusForbidden {
				if strings.TrimSpace(string(body)) == "URL signature expired" {
					return 0, "", "", ErrMediaSignatureExpired
				}
				// 预签名过期或被 WAF 拦，重试没有意义。
				return 0, "", "", lastErr
			}
			if resp.StatusCode == http.StatusTooManyRequests {
				continue // 冷却已记录，下一轮先 rateLimitWait
			}
			sleepBackoff(attempt)
			continue
		}

		var reader io.Reader = resp.Body
		var gz *gzip.Reader
		if strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
			gz, err = gzip.NewReader(resp.Body)
			if err != nil {
				resp.Body.Close()
				return 0, "", "", err
			}
			reader = gz
		}

		f, err := os.Create(dst)
		if err != nil {
			resp.Body.Close()
			if gz != nil {
				gz.Close()
			}
			return 0, "", "", err
		}
		hasher := md5.New()
		n, copyErr := io.Copy(io.MultiWriter(f, hasher), reader)
		closeErr := f.Close()
		resp.Body.Close()
		if gz != nil {
			gz.Close()
		}
		captureCookies(resp)
		if copyErr != nil {
			lastErr = copyErr
			sleepBackoff(attempt)
			continue
		}
		if closeErr != nil {
			return 0, "", "", closeErr
		}
		return n, resp.Header.Get("Content-Type"), hex.EncodeToString(hasher.Sum(nil)), nil
	}
	if lastErr == nil {
		lastErr = errors.New("下载失败")
	}
	return 0, "", "", lastErr
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// redactURL 打印日志时遮蔽敏感参数与预签名签名。
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	for _, key := range []string{"code", "state", "access_token", "refresh_token", "id_token", "X-Amz-Signature", "X-Amz-Credential"} {
		if q.Has(key) {
			q.Set(key, utils.Mask(q.Get(key)))
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}
