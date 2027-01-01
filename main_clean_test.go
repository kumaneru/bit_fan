package main

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"bit_fan/config"
	"bit_fan/dal"
)

type cleanupFixture struct {
	dir       string
	nonFile   string
	ownerFile string
	ownFile   string
	mediaRoot string
}

func setupCleanupFixture(t *testing.T, ownerOnly bool, input string) cleanupFixture {
	t.Helper()
	dir := t.TempDir()
	mediaRoot := filepath.Join(dir, "media")
	if err := os.MkdirAll(mediaRoot, 0o755); err != nil {
		t.Fatalf("创建媒体目录: %v", err)
	}
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := fmt.Sprintf("email: \"\"\npassword: \"\"\nproxy: \"\"\nmedia_dir: %s\nlive: false\nowner_only: %v\n",
		filepath.ToSlash(mediaRoot), ownerOnly)
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatalf("写 config.yaml: %v", err)
	}

	oldConfigPath, oldSessionPath, oldConf := config.ConfigPath, config.SessionPath, config.Conf
	oldReader, oldConsole := stdinReader, cleanupStdinIsConsole
	t.Cleanup(func() {
		config.ConfigPath, config.SessionPath, config.Conf = oldConfigPath, oldSessionPath, oldConf
		config.ApplyOverrides(config.Overrides{})
		stdinReader = oldReader
		cleanupStdinIsConsole = oldConsole
	})
	if err := config.Load(cfgPath); err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	stdinReader = bufio.NewReader(strings.NewReader(input))
	cleanupStdinIsConsole = func() bool { return true }

	if err := dal.Init(filepath.Join(dir, "bit_fan.db")); err != nil {
		t.Fatalf("dal.Init: %v", err)
	}
	t.Cleanup(func() { _ = dal.Close() })

	nonFile := filepath.Join(mediaRoot, "non.jpg")
	ownerFile := filepath.Join(mediaRoot, "owner.jpg")
	ownFile := filepath.Join(mediaRoot, "own.jpg")
	for _, p := range []string{nonFile, ownerFile, ownFile} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("写测试媒体: %v", err)
		}
	}

	if err := dal.SaveOwner(&dal.Owner{Code: "o", Name: "测试FC", DirName: "fc"}); err != nil {
		t.Fatalf("SaveOwner: %v", err)
	}
	if err := dal.SaveChatRoom(&dal.ChatRoom{ID: 1, OwnerCode: "o", Name: "房间", DirName: "room"}); err != nil {
		t.Fatalf("SaveChatRoom: %v", err)
	}
	if err := dal.SaveChats([]dal.Chat{
		{ID: 1, RoomID: 1, OwnerCode: "o", Nickname: "普通成员", OwnerFlag: false, CreatedAt: "2026-12-15T10:00:00+09:00"},
		{ID: 2, RoomID: 1, OwnerCode: "o", Nickname: "fc 主", OwnerFlag: true, CreatedAt: "2026-12-15T10:05:00+09:00"},
		{ID: 3, RoomID: 1, OwnerCode: "o", Nickname: "自己", OwnerFlag: false, OwnFlag: true, CreatedAt: "2026-12-15T10:06:00+09:00"},
	}, []dal.ChatContent{
		{ID: 10, ChatID: 1, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "普通发言", OwnerFlag: false, CreatedAt: "2026-12-15T10:00:00+09:00"},
		{ID: 11, ChatID: 2, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "fc 主发言", OwnerFlag: true, CreatedAt: "2026-12-15T10:05:00+09:00"},
		{ID: 12, ChatID: 3, RoomID: 1, OwnerCode: "o", Type: "ChatMessage", Body: "自己发言", OwnerFlag: false, CreatedAt: "2026-12-15T10:06:00+09:00"},
	}); err != nil {
		t.Fatalf("SaveChats: %v", err)
	}
	for _, m := range []*dal.Media{
		{OwnerCode: "o", Source: "chat", SourceID: 10, Kind: "image", URLKey: "k10", SubDir: "chat_images", URL: "https://x/10", LocalPath: nonFile},
		{OwnerCode: "o", Source: "chat", SourceID: 11, Kind: "image", URLKey: "k11", SubDir: "chat_images", URL: "https://x/11", LocalPath: ownerFile},
		{OwnerCode: "o", Source: "chat", SourceID: 12, Kind: "image", URLKey: "k12", SubDir: "chat_images", URL: "https://x/12", LocalPath: ownFile},
	} {
		if err := dal.SaveMedia(m); err != nil {
			t.Fatalf("SaveMedia: %v", err)
		}
	}
	return cleanupFixture{dir: dir, nonFile: nonFile, ownerFile: ownerFile, ownFile: ownFile, mediaRoot: mediaRoot}
}

// TestOwnerOnlyTransitionCleanupYes 确认 owner_only 从关闭变为开启后，询问一次并同意会删除非 fc 主记录与媒体。
func TestOwnerOnlyTransitionCleanupYes(t *testing.T) {
	fx := setupCleanupFixture(t, true, "y\n")
	if err := dal.SetState(ownerOnlySeenKey, "0"); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	maybeOfferOwnerOnlyCleanup()

	if n := dal.CountContents(1); n != 2 {
		t.Fatalf("清理后房间应剩 fc 主 + 自己共 2 条内容，得到 %d", n)
	}
	var chats []dal.Chat
	if err := dal.DB().Find(&chats).Error; err != nil || len(chats) != 2 {
		t.Fatalf("应保留 fc 主与自己共 2 条消息: %+v err=%v", chats, err)
	}
	for _, ch := range chats {
		if ch.ID != 2 && ch.ID != 3 {
			t.Fatalf("不应保留普通成员消息: %+v", ch)
		}
	}
	var media []dal.Media
	if err := dal.DB().Find(&media).Error; err != nil || len(media) != 2 {
		t.Fatalf("应保留 fc 主与自己共 2 条媒体: %+v err=%v", media, err)
	}
	for _, m := range media {
		if m.SourceID != 11 && m.SourceID != 12 {
			t.Fatalf("不应保留普通成员媒体: %+v", m)
		}
	}
	if _, err := os.Stat(fx.nonFile); !os.IsNotExist(err) {
		t.Fatalf("普通成员媒体文件应已删除: %v", err)
	}
	for _, p := range []string{fx.ownerFile, fx.ownFile} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("fc 主/自己媒体文件不应删除 %s: %v", p, err)
		}
	}
	if v, ok, _ := dal.GetState(ownerOnlySeenKey); !ok || v != "1" {
		t.Fatalf("同意清理后应记 owner_only_seen=1，得到 %q ok=%v", v, ok)
	}
	page, err := os.ReadFile(filepath.Join(fx.mediaRoot, "fc", "chatrooms", "room", "index.html"))
	if err != nil {
		t.Fatalf("应已刷新聊天页: %v", err)
	}
	if strings.Contains(string(page), "普通发言") || !strings.Contains(string(page), "fc 主发言") ||
		!strings.Contains(string(page), "自己发言") {
		t.Fatalf("刷新后的聊天页应含 fc 主与自己发言: %s", page)
	}
}

// TestOwnerOnlyTransitionCleanupNoOnce 确认拒绝清理后保留记录，并且之后不再重复询问/删除。
func TestOwnerOnlyTransitionCleanupNoOnce(t *testing.T) {
	fx := setupCleanupFixture(t, true, "n\n")
	if err := dal.SetState(ownerOnlySeenKey, "0"); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	maybeOfferOwnerOnlyCleanup()

	if n := dal.CountContents(1); n != 3 {
		t.Fatalf("拒绝清理后应保留 3 条内容，得到 %d", n)
	}
	if _, err := os.Stat(fx.nonFile); err != nil {
		t.Fatalf("拒绝清理后非 fc 主文件应保留: %v", err)
	}
	if v, ok, _ := dal.GetState(ownerOnlySeenKey); !ok || v != "1" {
		t.Fatalf("拒绝清理后也应记 owner_only_seen=1，得到 %q ok=%v", v, ok)
	}

	// 再次进入同步流程（即使输入 y）也不应再询问或清理。
	stdinReader = bufio.NewReader(strings.NewReader("y\n"))
	maybeOfferOwnerOnlyCleanup()
	if n := dal.CountContents(1); n != 3 {
		t.Fatalf("已询问过不应再次清理，得到 %d 条", n)
	}
}

// TestOwnerOnlyTransitionSkippedWhenOverriddenOff 确认 config 开着但本轮 --no-owner-only 时不提示清理。
func TestOwnerOnlyTransitionSkippedWhenOverriddenOff(t *testing.T) {
	setupCleanupFixture(t, true, "y\n")
	off := false
	config.ApplyOverrides(config.Overrides{OwnerOnly: &off})
	if err := dal.SetState(ownerOnlySeenKey, "0"); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	maybeOfferOwnerOnlyCleanup()
	if n := dal.CountContents(1); n != 3 {
		t.Fatalf("--no-owner-only 本轮不应触发清理，得到 %d 条", n)
	}
	if v, ok, _ := dal.GetState(ownerOnlySeenKey); !ok || v != "0" {
		t.Fatalf("跳过时应保留原状态 0，得到 %q ok=%v", v, ok)
	}
}

// TestOwnerOnlyTransitionNonInteractive 确认非交互运行不询问、不清理、也不标记已询问。
func TestOwnerOnlyTransitionNonInteractive(t *testing.T) {
	setupCleanupFixture(t, true, "")
	cleanupStdinIsConsole = func() bool { return false }
	if err := dal.SetState(ownerOnlySeenKey, "0"); err != nil {
		t.Fatalf("SetState: %v", err)
	}
	maybeOfferOwnerOnlyCleanup()
	if n := dal.CountContents(1); n != 3 {
		t.Fatalf("非交互运行不应清理，得到 %d 条", n)
	}
	if v, ok, _ := dal.GetState(ownerOnlySeenKey); ok && v == "1" {
		t.Fatal("非交互运行不应标记已询问")
	}
}
