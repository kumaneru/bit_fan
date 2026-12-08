package bitfan

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"testing"
)

type coverRoundTripper func(*http.Request) (*http.Response, error)

func (f coverRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestRetryArticleCover(t *testing.T) {
	const page = "https://example.bitfan.id/feed/123"
	const cover = "https://scontent-nrt1-1.cdninstagram.com/v/cover.jpg"
	const expired = cover + "?oe=old"
	const refreshed = cover + "?oe=new&oh=signature"
	const refreshEndpoint = "https://user-api.bitfan.id/contents/123/refresh"
	for _, test := range []struct {
		name, preview string
		refreshImage  string
		wantDownload  bool
	}{
		{"new signature", refreshed, "", true},
		{"different CDN node", strings.Replace(refreshed, "nrt1", "nrt6", 1), "", true},
		{"same signature", expired, refreshed, true},
		{"preview still expired", cover + "?oe=also-old", refreshed, true},
		{"different image", expired, strings.Replace(refreshed, "cover.jpg", "other.jpg", 1), false},
		{"different provider", expired, strings.Replace(refreshed, "cdninstagram.com", "example.com", 1), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var retried bool
			var originals, refreshes int
			client := &Client{Retry: 1, HTTP: &http.Client{Transport: coverRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("Cookie") != "" {
					t.Error("public cover requests must not send cookies")
				}
				resp := &http.Response{StatusCode: http.StatusOK, Status: "200 OK", Header: make(http.Header)}
				switch req.URL.String() {
				case expired:
					originals++
					fallthrough
				case cover + "?oe=also-old":
					resp.StatusCode, resp.Status = http.StatusForbidden, "403 Forbidden"
					resp.Body = io.NopCloser(strings.NewReader("URL signature expired"))
				case page:
					resp.Body = io.NopCloser(strings.NewReader(`<meta content="` + html.EscapeString(test.preview) + `" property="og:image">`))
				case refreshEndpoint:
					refreshes++
					if req.Method != http.MethodPut || test.refreshImage == "" {
						t.Fatalf("unexpected refresh request: %s %s", req.Method, req.URL)
					}
					// The response can keep the expired cover URL and include other carousel images.
					resp.Body = io.NopCloser(strings.NewReader(fmt.Sprintf(
						`{"content":{"id":123,"image_url":%q,"medias":[{"original_url":%q},{"original_url":%q}]}}`,
						expired, strings.Replace(refreshed, "cover.jpg", "carousel.jpg", 1), test.refreshImage)))
				case test.preview, test.refreshImage:
					retried = true
					resp.Header.Set("Content-Type", "image/jpeg")
					resp.Body = io.NopCloser(strings.NewReader("image"))
				default:
					t.Fatalf("unexpected request: %s", req.URL)
				}
				return resp, nil
			})}}

			_, _, downloadErr := client.DownloadBytes(expired)
			body, contentType, err := client.RetryArticleCover(123, page, expired, downloadErr)
			wantRefreshes := 0
			if test.refreshImage != "" {
				wantRefreshes = 1
			}
			if originals != 1 || refreshes != wantRefreshes {
				t.Fatalf("original requests = %d, refresh requests = %d, want 1 and %d", originals, refreshes, wantRefreshes)
			}
			if test.wantDownload {
				if !retried || err != nil || string(body) != "image" || contentType != "image/jpeg" {
					t.Fatalf("refreshed cover: retried=%t, body=%q, type=%q, err=%v", retried, body, contentType, err)
				}
			} else if retried || err != errMediaSignatureExpired {
				t.Fatalf("expired cover: retried=%t, err=%v", retried, err)
			}
		})
	}
}
