package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestSaveSessionAtomic 确认会话保存是原子替换：不留 .tmp、能覆盖旧文件、权限 0600。
func TestSaveSessionAtomic(t *testing.T) {
	dir := t.TempDir()
	oldPath, oldSess := SessionPath, Sess
	t.Cleanup(func() {
		SessionPath = oldPath
		Sess = oldSess
	})
	SessionPath = filepath.Join(dir, "nested", "session.json")
	Sess = Session{Cookies: map[string]string{"jwt": "tok-1"}}

	if err := SaveSession(); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	if err := SaveSession(); err != nil {
		t.Fatalf("第二次 SaveSession: %v", err)
	}
	data, err := os.ReadFile(SessionPath)
	if err != nil {
		t.Fatalf("读取保存结果: %v", err)
	}
	if !strings.Contains(string(data), "tok-1") {
		t.Fatalf("内容缺失: %s", data)
	}
	entries, err := os.ReadDir(filepath.Dir(SessionPath))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("临时文件应已改名，不应残留: %s", e.Name())
		}
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(SessionPath); err == nil && info.Mode().Perm() != 0o600 {
			t.Fatalf("session.json 权限应为 0600，得到 %o", info.Mode().Perm())
		}
	}
}
