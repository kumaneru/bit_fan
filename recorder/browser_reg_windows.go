//go:build windows

package recorder

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// FindRegistryBrowser 通过注册表查找已安装的 Edge / Chrome（Windows）。
// 先查 App Paths（Windows 官方登记已安装程序位置的地方），
// 再查 StartMenuInternet（部分自定义安装只在这里登记）。
func FindRegistryBrowser() (path, name string) {
	for _, b := range []struct{ exe, name string }{
		{"msedge.exe", "Microsoft Edge"},
		{"chrome.exe", "Google Chrome"},
	} {
		for _, loc := range []struct {
			root registry.Key
			sub  string
		}{
			{registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\` + b.exe},
			{registry.LOCAL_MACHINE, `SOFTWARE\WOW6432Node\Microsoft\Windows\CurrentVersion\App Paths\` + b.exe},
			{registry.CURRENT_USER, `SOFTWARE\Microsoft\Windows\CurrentVersion\App Paths\` + b.exe},
		} {
			if p := registryDefault(loc.root, loc.sub); browserFileExists(p) {
				return p, b.name
			}
		}
	}

	for _, loc := range []struct {
		root registry.Key
		sub  string
	}{
		{registry.LOCAL_MACHINE, `SOFTWARE\Clients\StartMenuInternet`},
		{registry.CURRENT_USER, `SOFTWARE\Clients\StartMenuInternet`},
	} {
		k, err := registry.OpenKey(loc.root, loc.sub, registry.ENUMERATE_SUB_KEYS)
		if err != nil {
			continue
		}
		subs, err := k.ReadSubKeyNames(-1)
		_ = k.Close()
		if err != nil {
			continue
		}
		for _, sub := range subs {
			p := parseBrowserCommand(registryDefault(loc.root, loc.sub+`\`+sub+`\shell\open\command`))
			if !browserFileExists(p) {
				continue
			}
			switch strings.ToLower(filepath.Base(p)) {
			case "msedge.exe":
				return p, "Microsoft Edge"
			case "chrome.exe":
				return p, "Google Chrome"
			}
		}
	}
	return "", ""
}

// registryDefault 读取注册表项的默认字符串值（清理引号/空白），失败返回空串。
func registryDefault(root registry.Key, sub string) string {
	if strings.TrimSpace(sub) == "" {
		return ""
	}
	k, err := registry.OpenKey(root, sub, registry.QUERY_VALUE)
	if err != nil {
		return ""
	}
	defer k.Close()
	val, _, err := k.GetStringValue("")
	if err != nil {
		return ""
	}
	return parseBrowserPath(val)
}

// parseBrowserPath 清理 App Paths 默认值：可能整体带引号或前后有空白。
func parseBrowserPath(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if s[0] == '"' {
		rest := s[1:]
		if i := strings.IndexByte(rest, '"'); i >= 0 {
			return strings.TrimSpace(rest[:i])
		}
	}
	return s
}

// parseBrowserCommand 从 `"C:\...\msedge.exe" --single-argument %1` 里提取可执行文件路径。
func parseBrowserCommand(cmd string) string {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return ""
	}
	if s[0] == '"' {
		rest := s[1:]
		if i := strings.IndexByte(rest, '"'); i >= 0 {
			return strings.TrimSpace(rest[:i])
		}
		return rest
	}
	lower := strings.ToLower(s)
	if i := strings.Index(lower, ".exe"); i >= 0 {
		return strings.TrimSpace(s[:i+4])
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}
