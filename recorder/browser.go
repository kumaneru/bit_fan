package recorder

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// browser 描述一个可用的 Chromium 内核浏览器。
type browser struct {
	Path string
	Name string
}

// FindStandardBrowser 在常见安装路径里查找 Edge / Chrome（不查注册表）。
// Windows 下用 ProgramFiles / LOCALAPPDATA 等环境变量拼接，兼容非 C 盘系统盘。
func FindStandardBrowser() (path, name string) {
	var cands []browser
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		if pf == "" {
			pf = `C:\Program Files`
		}
		pf86 := os.Getenv("ProgramFiles(x86)")
		if pf86 == "" {
			pf86 = `C:\Program Files (x86)`
		}
		cands = []browser{
			{filepath.Join(pf86, `Microsoft\Edge\Application\msedge.exe`), "Microsoft Edge"},
			{filepath.Join(pf, `Microsoft\Edge\Application\msedge.exe`), "Microsoft Edge"},
			{filepath.Join(pf, `Google\Chrome\Application\chrome.exe`), "Google Chrome"},
			{filepath.Join(pf86, `Google\Chrome\Application\chrome.exe`), "Google Chrome"},
		}
		if la := os.Getenv("LOCALAPPDATA"); la != "" {
			cands = append(cands,
				browser{filepath.Join(la, `Microsoft\Edge\Application\msedge.exe`), "Microsoft Edge"},
				browser{filepath.Join(la, `Google\Chrome\Application\chrome.exe`), "Google Chrome"},
			)
		}
	case "darwin":
		cands = []browser{
			{"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge", "Microsoft Edge"},
			{"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "Google Chrome"},
		}
	default:
		cands = []browser{
			{"/usr/bin/microsoft-edge", "Microsoft Edge"},
			{"/usr/bin/microsoft-edge-stable", "Microsoft Edge"},
			{"/usr/bin/google-chrome", "Google Chrome"},
			{"/usr/bin/google-chrome-stable", "Google Chrome"},
			{"/usr/bin/chromium", "Chromium"},
			{"/usr/bin/chromium-browser", "Chromium"},
		}
	}
	for _, c := range cands {
		if browserFileExists(c.Path) {
			return c.Path, c.Name
		}
	}
	return "", ""
}

// FindBrowser 查找本机已安装的 Chromium 内核浏览器（优先 Edge，其次 Chrome）。
// 先查常见安装路径，找不到再查注册表（仅 Windows）；返回空字符串表示没找到。
func FindBrowser() (path, name string) {
	if p, n := FindStandardBrowser(); p != "" {
		return p, n
	}
	return FindRegistryBrowser()
}

func browserFileExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && !fi.IsDir()
}

// launchOptions 是启动浏览器所需的参数。
type launchOptions struct {
	BrowserPath string
	Proxy       *url.URL
	// WindowSize 影响页面布局（播放器是否渲染）。
	WindowSize string
}

type launchedBrowser struct {
	cmd      *exec.Cmd
	wsURL    string
	port     string
	profile  string
	stderr   io.ReadCloser
	killOnce bool
}

// launch 拉起无头浏览器并等它报出 DevTools 端口。
func launch(opts launchOptions) (*launchedBrowser, error) {
	tmp, err := os.MkdirTemp("", "bitfan_rec_*")
	if err != nil {
		return nil, fmt.Errorf("创建临时浏览器目录失败: %v", err)
	}
	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--user-data-dir=" + tmp,
		"--autoplay-policy=no-user-gesture-required",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-background-timer-throttling",
		"--disable-renderer-backgrounding",
		"--disable-backgrounding-occluded-windows",
		"--mute-audio",
		"--disable-features=Translate,MediaRouter",
	}
	if opts.WindowSize != "" {
		args = append(args, "--window-size="+opts.WindowSize)
	}
	if opts.Proxy != nil {
		args = append(args, "--proxy-server="+opts.Proxy.String())
	}
	cmd := exec.Command(opts.BrowserPath, args...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		os.RemoveAll(tmp)
		return nil, fmt.Errorf("启动浏览器失败: %v", err)
	}
	lb := &launchedBrowser{cmd: cmd, profile: tmp, stderr: stderr}

	wsURL := ""
	re := regexp.MustCompile(`DevTools listening on (ws://\S+)`)
	done := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(stderr)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			if m := re.FindStringSubmatch(sc.Text()); m != nil && wsURL == "" {
				wsURL = m[1]
				close(done)
			}
		}
	}()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		lb.kill()
		return nil, fmt.Errorf("等待浏览器 DevTools 端口超时")
	}
	lb.wsURL = wsURL
	if u, err := url.Parse(wsURL); err == nil {
		lb.port = u.Port()
	}
	return lb, nil
}

func (b *launchedBrowser) kill() {
	if b == nil || b.cmd == nil || b.cmd.Process == nil {
		return
	}
	_ = b.cmd.Process.Kill()
	_, _ = b.cmd.Process.Wait()
	if b.profile != "" {
		// 浏览器退出需要一点时间清理临时目录，失败也无妨。
		for i := 0; i < 10; i++ {
			if err := os.RemoveAll(b.profile); err == nil {
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
}

// newPageTarget 新建一个标签页并返回它的 DevTools WebSocket 地址。
func (b *launchedBrowser) newPageTarget() (string, error) {
	req, err := http.NewRequest(http.MethodPut, "http://127.0.0.1:"+b.port+"/json/new?about:blank", nil)
	if err != nil {
		return "", err
	}
	cli := &http.Client{Timeout: 25 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var out struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", fmt.Errorf("创建标签页失败: %v (%s)", err, truncate(string(body), 200))
	}
	if out.WebSocketDebuggerURL == "" {
		return "", fmt.Errorf("创建标签页失败: %s", truncate(string(body), 200))
	}
	return out.WebSocketDebuggerURL, nil
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}
