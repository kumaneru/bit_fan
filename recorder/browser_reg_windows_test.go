//go:build windows

package recorder

import "testing"

func TestParseBrowserCommand(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`"C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe" --single-argument %1`, `C:\Program Files (x86)\Microsoft\Edge\Application\msedge.exe`},
		{`"C:\Program Files\Google\Chrome\Application\chrome.exe"`, `C:\Program Files\Google\Chrome\Application\chrome.exe`},
		{`C:\Program Files\Google\Chrome\Application\chrome.exe --flag`, `C:\Program Files\Google\Chrome\Application\chrome.exe`},
		{`C:\chrome.exe`, `C:\chrome.exe`},
		{`  `, ``},
	}
	for _, c := range cases {
		if got := parseBrowserCommand(c.in); got != c.want {
			t.Errorf("parseBrowserCommand(%q) = %q, 期望 %q", c.in, got, c.want)
		}
	}
}

func TestParseBrowserPath(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{`"D:\Apps\Chrome\chrome.exe"`, `D:\Apps\Chrome\chrome.exe`},
		{`D:\Apps\Edge\msedge.exe`, `D:\Apps\Edge\msedge.exe`},
		{`  D:\Apps\Edge\msedge.exe  `, `D:\Apps\Edge\msedge.exe`},
		{``, ``},
	}
	for _, c := range cases {
		if got := parseBrowserPath(c.in); got != c.want {
			t.Errorf("parseBrowserPath(%q) = %q, 期望 %q", c.in, got, c.want)
		}
	}
}
