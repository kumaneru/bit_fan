package service

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"bit_fan/bitfan"
	"bit_fan/dal"
)

var replayMu sync.Mutex
var playerPath = regexp.MustCompile("^/video/[0-9]+/?$")

func replayReady(b *bitfan.Broadcasting) bool {
	return b != nil && b.Ended() && b.Authorized && b.Archive != nil && b.Archive.ShowStatus
}

func isPlayer(raw string) bool {
	u, e := url.Parse(raw)
	return e == nil && u.Scheme == "https" && strings.EqualFold(u.Host, "player.vimeo.com") && u.User == nil && playerPath.MatchString(u.Path)
}

func checkReplay(ctx context.Context, p string, video bool) error {
	if !looksLikeMedia(p) {
		return fmt.Errorf("文件为空或返回网页")
	}
	out, e := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "file", "-show_entries", "stream=codec_type", "-of", "csv=p=0", p).Output()
	if e != nil {
		return fmt.Errorf("ffprobe 校验失败: %w", e)
	}
	a, v := false, false
	for _, kind := range strings.Fields(string(out)) {
		a = a || kind == "audio"
		v = v || kind == "video"
	}
	if !a || video && !v {
		return fmt.Errorf("回放缺少音轨或视频轨")
	}
	return nil
}

// downloadPlayer 把 Vimeo 播放页下载成 <dir>/video.mp4。
// 实际下载走 fetchVimeoMP4（与記事正文视频同一套参数与重试），这里只保留入口名。
func downloadPlayer(ctx context.Context, raw, dir string) error {
	_, err := fetchVimeoMP4(ctx, raw, dir, "video")
	return err
}

func downloadReplayMedia(ctx context.Context, b *bitfan.Broadcasting, dir, raw string, logf func(string, ...any)) (*DirectResult, error) {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, err
	}
	player := isPlayer(raw)
	ext, method := archiveExt(raw), "回放直链"
	if player {
		ext, method = ".mp4", "Vimeo"
	}
	// _replay 区分「直播期间的录制」；时间戳已能区分不同场次，不需要再加 ID。
	dst := filepath.Join(dir, RecordFileName(b, "_replay"+ext))
	if f, e := os.Stat(dst); e == nil {
		if err := checkReplay(ctx, dst, b.IsVideo()); err != nil {
			return nil, fmt.Errorf("已有同名文件未通过校验，保留原文件: %w", err)
		}
		return &DirectResult{Path: dst, Bytes: f.Size(), Method: method}, nil
	}
	if !player {
		if p, n, ok := findDownloaded(dir, MediaKey(raw)); ok && checkReplay(ctx, p, b.IsVideo()) == nil {
			return &DirectResult{Path: p, Bytes: n, Method: method}, nil
		}
	}
	stage, err := os.MkdirTemp(dir, fmt.Sprintf(".replay-%d-", b.ID))
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stage)
	tmp := filepath.Join(stage, "video"+ext)
	logf("下载回放 %d (%s) %s", b.ID, method, b.Title)
	if player {
		err = downloadPlayer(ctx, raw, stage)
	} else {
		if _, e := downloadFile(ctx, directHTTP(), raw, tmp, nil); e != nil {
			return nil, fmt.Errorf("回放直链下载失败，稍后重试以刷新签名")
		}
	}
	if err != nil {
		return nil, err
	}
	if err = checkReplay(ctx, tmp, b.IsVideo()); err != nil {
		return nil, err
	}
	info, err := os.Stat(tmp)
	if err != nil {
		return nil, err
	}
	if err = os.Rename(tmp, dst); err != nil {
		return nil, err
	}
	if !player {
		registerDownloaded(dir, MediaKey(raw), dst, info.Size())
	}
	return &DirectResult{Path: dst, Bytes: info.Size(), Method: method}, nil
}

func ReplaySaved(row *dal.Broadcasting) bool {
	if row.ReplayBytes <= 0 || row.ReplayPath == "" {
		return false
	}
	f, e := os.Stat(row.ReplayPath)
	return e == nil && f.Size() == row.ReplayBytes && looksLikeMedia(row.ReplayPath)
}

// ReplayCheckInterval 是自动检查「回放是否上架」的最小间隔。
// 回放一般下播后十几分钟才出现，保活每 3 分钟一轮，不能每轮都刷详情
// （一天几百次请求，容易被限流）。手动 replay 不走这个间隔。
const ReplayCheckInterval = 15 * time.Minute

// DownloadReplayIfDue 供同步自动补回放使用：同一场 15 分钟内已经查过就跳过，
// 不刷新详情、不请求任何接口；到点或从没查过才真正去下载。
func (s *Syncer) DownloadReplayIfDue(ctx context.Context, row *dal.Broadcasting, owner *dal.Owner) (bool, error) {
	if ReplaySaved(row) {
		return false, nil
	}
	if row.ReplayCheckedAt > 0 && dal.Now()-row.ReplayCheckedAt < int64(ReplayCheckInterval/time.Second) {
		return false, nil
	}
	// 先落标记再请求：这次即使失败，也要等下一个 15 分钟再试，
	// 否则 live 每轮都会对同一场没上架的直播重打一次。
	_ = dal.MarkBroadcastReplayChecked(row.ID)
	row.ReplayCheckedAt = dal.Now()
	return s.DownloadReplay(ctx, row, owner)
}

func (s *Syncer) DownloadReplay(ctx context.Context, row *dal.Broadcasting, owner *dal.Owner) (bool, error) {
	if ReplaySaved(row) {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if row.URLToken == "" || row.Subdomain == "" {
		return false, fmt.Errorf("缺少场次信息，请先同步")
	}
	b, e := s.Client.BroadcastingDetail(row.Subdomain, row.URLToken)
	if e != nil {
		return false, fmt.Errorf("无法刷新回放详情，请检查网络及登录状态")
	}
	if b == nil || b.ID != row.ID {
		return false, fmt.Errorf("场次信息不匹配")
	}
	if _, e = SaveBroadcasting(b, owner.Code, row.Subdomain); e != nil {
		return false, e
	}
	if !replayReady(b) {
		return false, nil
	}
	if b.IsVideo() && b.Archive.SrcURL == "" && b.Archive.UploadStatus == "success" && isPlayer(row.ArchiveSrcURL) {
		b.Archive.SrcURL = row.ArchiveSrcURL
	}
	if !b.Archive.Available() && b.Archive.UploadStatus != "success" {
		return false, nil
	}
	res, e := TryDirect(ctx, s.Client, b, filepath.Join(s.Downloader.Root, owner.DirName, "live"), s.logf)
	if e != nil {
		return false, e
	}
	if e = dal.SaveBroadcastReplay(row.ID, res.Path, res.Bytes); e != nil {
		return false, e
	}
	s.Downloader.Stats.Downloaded++
	s.logf("回放已保存: %s", res.Path)
	return true, nil
}
