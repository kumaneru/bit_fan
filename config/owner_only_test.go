package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOwnerOnlyConfig 确认 config.yaml 的 owner_only 能加载、覆盖并写回。
func TestOwnerOnlyConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	body := "email: \"\"\npassword: \"\"\nproxy: \"\"\nmedia_dir: ./\nlive: false\nowner_only: true\n"
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("写配置: %v", err)
	}

	oldConfigPath, oldSessionPath, oldConf, oldApplied := ConfigPath, SessionPath, Conf, applied
	t.Cleanup(func() {
		ConfigPath, SessionPath, Conf, applied = oldConfigPath, oldSessionPath, oldConf, oldApplied
	})

	if err := Load(path); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !Conf.OwnerOnly || !OwnerOnlyMode() {
		t.Fatalf("owner_only 应加载为 true: Conf.OwnerOnly=%v mode=%v", Conf.OwnerOnly, OwnerOnlyMode())
	}

	v := false
	ApplyOverrides(Overrides{OwnerOnly: &v})
	if OwnerOnlyMode() {
		t.Fatal("--no-owner-only 应覆盖配置")
	}
	ApplyOverrides(Overrides{})
	if !OwnerOnlyMode() {
		t.Fatal("清空覆盖后应恢复配置值")
	}

	if err := Save(); err != nil {
		t.Fatalf("Save: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取写回配置: %v", err)
	}
	if !strings.Contains(string(data), "owner_only: true") {
		t.Fatalf("写回的 config.yaml 缺少 owner_only: %s", data)
	}
}
