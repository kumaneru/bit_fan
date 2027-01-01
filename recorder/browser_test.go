package recorder

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFindStandardBrowserUsesEnvDirs(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows 专用路径测试")
	}
	dir := t.TempDir()
	appDir := filepath.Join(dir, "Microsoft", "Edge", "Application")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(appDir, "msedge.exe")
	if err := os.WriteFile(want, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "missing")
	t.Setenv("ProgramFiles", dir)
	t.Setenv("ProgramFiles(x86)", empty)
	t.Setenv("LOCALAPPDATA", empty)
	got, name := FindStandardBrowser()
	if got != want || name != "Microsoft Edge" {
		t.Fatalf("FindStandardBrowser() = %q, %q; 期望 %q, Microsoft Edge", got, name, want)
	}
}

func TestFindStandardBrowserReturnsEmptyWhenAbsent(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows 专用路径测试")
	}
	dir := t.TempDir()
	t.Setenv("ProgramFiles", dir)
	t.Setenv("ProgramFiles(x86)", dir)
	t.Setenv("LOCALAPPDATA", dir)
	if got, _ := FindStandardBrowser(); got != "" {
		t.Fatalf("期望找不到浏览器，实际返回 %q", got)
	}
}
