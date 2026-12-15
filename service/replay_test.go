package service

import (
	"bit_fan/bitfan"
	"bit_fan/dal"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplayRules(t *testing.T) {
	if !isPlayer("https://player.vimeo.com/video/123?h=example") || isPlayer("https://player.vimeo.com.invalid/video/123") {
		t.Fatal("player detection")
	}
	b := &bitfan.Broadcasting{Status: "successful", Authorized: true, Archive: &bitfan.BroadcastingArchive{ShowStatus: true}}
	if !replayReady(b) {
		t.Fatal("visible archive")
	}
	b.Authorized = false
	if replayReady(b) {
		t.Fatal("unauthorized")
	}
	b.Authorized = true
	b.Archive.ShowStatus = false
	if replayReady(b) {
		t.Fatal("hidden")
	}
	b.Archive.ShowStatus = true
	b.Status = "on_air"
	if replayReady(b) {
		t.Fatal("live")
	}
	p := filepath.Join(t.TempDir(), "error.mp4")
	if e := os.WriteFile(p, []byte("<html>"), 0600); e != nil {
		t.Fatal(e)
	}
	if ReplaySaved(&dal.Broadcasting{ReplayPath: p, ReplayBytes: 6}) {
		t.Fatal("HTML reported as media")
	}
}

func TestReplayLocalMedia(t *testing.T) {
	for _, tool := range []string{"ffmpeg", "ffprobe", "yt-dlp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip(tool)
		}
	}
	t.Setenv("BITFAN_PROXY", "none")
	t.Setenv("NO_PROXY", "127.0.0.1,localhost")
	dir := t.TempDir()
	src := filepath.Join(dir, "sample.mp4")
	out, e := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=s=160x90", "-f", "lavfi", "-i", "sine", "-t", "1", "-c:v", "libx264", "-c:a", "aac", src).CombinedOutput()
	if e != nil {
		t.Fatalf("%v %s", e, out)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("h") != "test" {
			http.Error(w, "missing h", 403)
			return
		}
		http.ServeFile(w, r, src)
	}))
	defer srv.Close()
	ctx := context.Background()
	raw := srv.URL + "/sample.mp4?h=test"
	if e := downloadPlayer(ctx, raw, dir); e != nil {
		t.Fatal(e)
	}
	if e := checkReplay(ctx, filepath.Join(dir, "video.mp4"), true); e != nil {
		t.Fatal(e)
	}
	b := &bitfan.Broadcasting{ID: 65740, Status: "successful", Title: "test", ActualStartDatetime: "2026-12-14T12:00:00Z", Authorized: true, Archive: &bitfan.BroadcastingArchive{ShowStatus: true, SrcURL: raw}}
	res, e := TryDirect(ctx, nil, b, dir, nil)
	if e != nil {
		t.Fatal(e)
	}
	if !ReplaySaved(&dal.Broadcasting{ReplayPath: res.Path, ReplayBytes: res.Bytes}) {
		t.Fatal("missing file")
	}
	srv.Close()
	again, e := TryDirect(ctx, nil, b, dir, nil)
	if e != nil || again.Path != res.Path {
		t.Fatalf("duplicate: %v", e)
	}
	// 回放文件名保留 _replay 后缀（与直播期间的录制区分），不带场次 ID。
	if !strings.HasSuffix(filepath.Base(res.Path), "_replay.mp4") {
		t.Fatalf("回放文件名不符合规则: %s", res.Path)
	}
	if strings.Contains(filepath.Base(res.Path), "_65740") {
		t.Fatalf("文件名不应再带场次 ID: %s", res.Path)
	}
}

func TestRecordFileName(t *testing.T) {
	b := &bitfan.Broadcasting{ID: 65740, Title: "test", ActualStartDatetime: "2026-12-14T12:00:00+09:00"}
	// 同名不同场次靠时间戳区分；文件名里不出现场次 ID。
	if got := RecordFileName(b, ".webm"); strings.Contains(got, "_65740") || !strings.HasSuffix(got, "_test.webm") {
		t.Fatalf("录制文件名不符合规则: %s", got)
	}
	if got := RecordFileName(b, "_replay.mp4"); !strings.HasSuffix(got, "_test_replay.mp4") {
		t.Fatalf("回放文件名不符合规则: %s", got)
	}
}

func TestReplayBackoff(t *testing.T) {
	// Client 为 nil：退避期间只要真的去请求接口就会 panic，用来证明「跳过」是彻底的。
	s := &Syncer{}
	owner := &dal.Owner{}

	// 14 分钟前查过：还没到 15 分钟，直接跳过。
	row := &dal.Broadcasting{ID: 1, URLToken: "token", Subdomain: "sub", ReplayCheckedAt: dal.Now() - 14*60}
	if ok, err := s.DownloadReplayIfDue(context.Background(), row, owner); ok || err != nil {
		t.Fatalf("15 分钟内应跳过: ok=%v err=%v", ok, err)
	}

	// 已经下载好的回放：永久跳过，与退避无关。
	dir := t.TempDir()
	p := filepath.Join(dir, "x.mp4")
	data := []byte("ftypisom0123456789")
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	saved := &dal.Broadcasting{ID: 2, ReplayPath: p, ReplayBytes: int64(len(data))}
	if ok, err := s.DownloadReplayIfDue(context.Background(), saved, owner); ok || err != nil {
		t.Fatalf("已保存的回放应跳过: ok=%v err=%v", ok, err)
	}
}
