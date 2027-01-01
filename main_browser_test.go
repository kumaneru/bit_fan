package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"bit_fan/dal"
)

func setupBrowserStateDB(t *testing.T) {
	t.Helper()
	if err := dal.Init(filepath.Join(t.TempDir(), "bit_fan.db")); err != nil {
		t.Fatalf("dal.Init: %v", err)
	}
	t.Cleanup(func() { _ = dal.Close() })
}

func TestEnsureBrowserReusesSavedPathSilently(t *testing.T) {
	setupBrowserStateDB(t)
	// 任意存在的文件都可以作为“原位仍在”的占位浏览器。
	fake := filepath.Join(t.TempDir(), "chromium.exe")
	if err := os.WriteFile(fake, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := dal.SetState(browserStateKey, fake); err != nil {
		t.Fatal(err)
	}
	if got := ensureBrowser(globalFlags{}); got != fake {
		t.Fatalf("ensureBrowser() = %q，期望复用已记录的 %q", got, fake)
	}
}

func TestEnsureBrowserSearchesStandardPathsAndRecords(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows 路径测试")
	}
	setupBrowserStateDB(t)
	dir := t.TempDir()
	appDir := filepath.Join(dir, "Microsoft", "Edge", "Application")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(appDir, "msedge.exe")
	if err := os.WriteFile(want, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ProgramFiles", dir)
	t.Setenv("ProgramFiles(x86)", dir)
	t.Setenv("LOCALAPPDATA", dir)

	if got := ensureBrowser(globalFlags{}); got != want {
		t.Fatalf("ensureBrowser() = %q，期望找到 %q", got, want)
	}
	saved, ok, err := dal.GetState(browserStateKey)
	if err != nil || !ok || saved != want {
		t.Fatalf("记录的浏览器路径 = %q ok=%v err=%v，期望 %q", saved, ok, err, want)
	}
}

func TestEnsureBrowserExplicitMissingPath(t *testing.T) {
	setupBrowserStateDB(t)
	missing := filepath.Join(t.TempDir(), "no-such-browser.exe")
	if got := ensureBrowser(globalFlags{browser: missing}); got != "" {
		t.Fatalf("不存在的显式路径应返回空，实际 %q", got)
	}
}
