package service

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/recorder"
	"bit_fan/utils"
)

// sessionCookies 返回要注入浏览器的登录 cookie。
func sessionCookies() map[string]string { return config.Sess.Cookies }

// proxyURL 返回当前生效的代理（nil 表示直连）。
func proxyURL() *url.URL { return config.ProxyURL() }

// ---------------------------------------------------------------------------
// 落库
// ---------------------------------------------------------------------------

// SaveBroadcasting 把接口返回的直播信息落库，返回本地记录。
func SaveBroadcasting(b *bitfan.Broadcasting, ownerCode, subdomain string) (*dal.Broadcasting, error) {
	if b == nil {
		return nil, fmt.Errorf("没有直播信息")
	}
	row := &dal.Broadcasting{
		ID:                     b.ID,
		OwnerCode:              ownerCode,
		Subdomain:              subdomain,
		URLToken:               b.URLToken,
		URL:                    b.URL,
		Title:                  b.Title,
		Description:            b.Description,
		Type:                   b.Type,
		Status:                 b.Status,
		ScheduledStartDatetime: b.ScheduledStartDatetime,
		ActualStartDatetime:    b.ActualStartDatetime,
		DisclosureScopeCode:    b.DisclosureScopeCode,
		Authorized:             b.Authorized,
		Thumbnail:              b.Thumbnail,
		Tippable:               b.Tippable,
		SyncedAt:               dal.Now(),
	}
	for _, raw := range []string{b.ActualStartDatetime, b.ScheduledStartDatetime} {
		if raw == "" {
			continue
		}
		if t, err := utils.ParseTime(raw); err == nil {
			row.StartUnix = t.Unix()
			break
		}
	}
	if b.Archive != nil {
		row.ArchiveStatus = b.Archive.UploadStatus
		row.ArchiveAudio = b.Archive.AudioURL
		// 只存真正的媒体直链（预签名，24 小时后失效）；
		// archive.url 是需要 cookie 的 HTML 页面，单独存到 archive_page_url。
		row.ArchiveSrcURL = b.Archive.SrcURL
		row.ArchivePageURL = derefStr(b.Archive.URL)
		row.ArchiveShowStart = derefStr(b.Archive.ShowStartDatetime)
		row.ArchiveShowEnd = derefStr(b.Archive.ShowEndDatetime)
	}
	if len(b.Raw) > 0 {
		row.RawJSON = string(b.Raw)
	}
	// 保留本地已有的录制结果与评论统计，避免被覆盖清空。
	if old, err := dal.GetBroadcasting(b.ID); err == nil && old != nil {
		row.RecordPath = old.RecordPath
		row.RecordMethod = old.RecordMethod
		row.RecordBytes = old.RecordBytes
		row.RecordedAt = old.RecordedAt
		row.ReplayPath = old.ReplayPath
		row.ReplayBytes = old.ReplayBytes
		row.ReplayAt = old.ReplayAt
		row.ReplayCheckedAt = old.ReplayCheckedAt
		row.CommentCount = old.CommentCount
		row.DetailFetched = old.DetailFetched
		row.DetailFetchedAt = old.DetailFetchedAt
		row.TipCount = old.TipCount
		row.TipAmount = old.TipAmount
	}
	if err := dal.SaveBroadcasting(row); err != nil {
		return nil, err
	}
	return row, nil
}

// SaveComments 把一页评论落库，返回其中本地还没有的条数。
func SaveComments(comments []bitfan.BroadcastComment, broadcastingID int64, ownerCode string) (int, error) {
	if len(comments) == 0 {
		return 0, nil
	}
	maxID, err := dal.MaxBroadcastCommentID(broadcastingID)
	if err != nil {
		return 0, err
	}
	rows := make([]dal.BroadcastComment, 0, len(comments))
	newCount := 0
	for _, c := range comments {
		if c.ID > maxID {
			newCount++
		}
		unix := int64(0)
		if t, err := utils.ParseTime(c.CreatedAt); err == nil {
			unix = t.Unix()
		}
		currency := ""
		if c.Currency != nil {
			currency = *c.Currency
		}
		campaign := ""
		if c.CampaignCode != nil {
			campaign = *c.CampaignCode
		}
		rows = append(rows, dal.BroadcastComment{
			ID:             c.ID,
			BroadcastingID: broadcastingID,
			OwnerCode:      ownerCode,
			UserID:         c.User.ID,
			Nickname:       c.User.Nickname,
			ProfileImage:   c.User.ProfileImage,
			OwnFlag:        c.OwnFlag,
			OwnerFlag:      c.OwnerFlag,
			Body:           c.Body,
			HeartCount:     c.HeartValue(),
			IsTip:          c.IsTip(),
			Amount:         c.AmountValue(),
			Currency:       currency,
			CampaignCode:   campaign,
			CreatedAt:      c.CreatedAt,
			CreatedUnix:    unix,
			RawJSON:        string(c.Raw),
		})
	}
	if err := dal.SaveBroadcastComments(rows); err != nil {
		return 0, err
	}
	return newCount, nil
}

// refreshCommentStats 把本地评论统计写回直播记录。
func refreshCommentStats(broadcastingID int64) {
	count, tips, amount, err := dal.BroadcastCommentStats(broadcastingID)
	if err != nil {
		return
	}
	_ = dal.DB().Model(&dal.Broadcasting{}).Where("id = ?", broadcastingID).Updates(map[string]any{
		"comment_count": count,
		"tip_count":     tips,
		"tip_amount":    amount,
	}).Error
}

// SyncComments 抓取某场直播的评论与打赏（翻页），落库并返回新增条数。
//
// maxPages <= 0 表示不限页数。
func SyncComments(client *bitfan.Client, subdomain, urlToken string, broadcastingID int64, ownerCode string, maxPages int, logf func(string, ...any)) (int, error) {
	total := 0
	err := client.AllBroadcastingComments(subdomain, urlToken, "latest", maxPages, func(page []bitfan.BroadcastComment) error {
		n, err := SaveComments(page, broadcastingID, ownerCode)
		if err != nil {
			return err
		}
		total += n
		return nil
	})
	if err != nil {
		return total, err
	}
	refreshCommentStats(broadcastingID)
	if logf != nil && total > 0 {
		logf("直播评论新增 %d 条", total)
	}
	return total, nil
}

// ---------------------------------------------------------------------------
// 录制
// ---------------------------------------------------------------------------

// RecordOptions 是一次直播录制的参数。
type RecordOptions struct {
	Client       *bitfan.Client
	Broadcasting *bitfan.Broadcasting
	OwnerCode    string
	Subdomain    string
	// Root 是媒体根目录。
	Root string
	// OwnerDir 是该 fc 在媒体根目录下的子目录名。
	OwnerDir string
	// DirectOnly 为 true 时只用不依赖浏览器的方式（回放直链），失败即报错。
	DirectOnly bool
	// BrowserPath 为空时自动查找本机 Edge / Chrome。
	BrowserPath string
	// ReplayWait 是下播后等待站点生成回放的最长时间（0 表示默认 15 分钟）。
	ReplayWait time.Duration
	// KeepRecording 为 true 时，补抓到完整回放后仍保留直播期间的录制文件。
	// 默认 false：回放是整场，直播录制只覆盖「检测到开播之后」的部分，内容重叠且更残缺，
	// 回放到手后就把录制删掉；回放拿不到时录制一定会保留。
	KeepRecording bool
	// OnComments 在有新评论落库后调用（录制期间每 25 秒抓一次评论，有新评论就刷新直播页面）。
	OnComments func()
	Log        func(format string, args ...any)
}

// RecordOutcome 是一次录制的结果。
type RecordOutcome struct {
	Path   string
	Bytes  int64
	Method string
}

// RecordLive 录制一场直播，同时轮询抓取直播评论与打赏。
//
// 优先尝试不依赖浏览器的直接下载（回放直链）；
// 不可用时回退到浏览器录制（Agora WebRTC 实时流）。
func RecordLive(ctx context.Context, opts RecordOptions) (*RecordOutcome, error) {
	logf := opts.Log
	if logf == nil {
		logf = func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	}
	b := opts.Broadcasting
	if b == nil {
		return nil, fmt.Errorf("没有直播信息")
	}
	outDir := filepath.Join(opts.Root, opts.OwnerDir, "live")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建录制目录失败: %v", err)
	}

	// 录制期间同步抓评论（直播中评论会不断新增）。
	commentCtx, stopComments := context.WithCancel(ctx)
	defer stopComments()
	commentDone := make(chan struct{})
	if b.URLToken != "" && opts.Subdomain != "" {
		go func() {
			defer close(commentDone)
			ticker := time.NewTicker(25 * time.Second)
			defer ticker.Stop()
			for {
				n, err := SyncComments(opts.Client, opts.Subdomain, b.URLToken,
					b.ID, opts.OwnerCode, 0, logf)
				if err != nil {
					logf("[warn] 抓取直播评论失败: %v", err)
				} else if n > 0 && opts.OnComments != nil {
					opts.OnComments()
				}
				select {
				case <-commentCtx.Done():
					return
				case <-ticker.C:
				}
			}
		}()
	} else {
		close(commentDone)
	}

	var outcome *RecordOutcome
	var err error

	if !opts.DirectOnly {
		// 先试一次不依赖浏览器的路径（直播已结束且回放已生成）。
		if res, derr := TryDirect(ctx, opts.Client, b, outDir, logf); derr == nil {
			outcome = &RecordOutcome{Path: res.Path, Bytes: res.Bytes, Method: res.Method}
		} else if b.OnAir() {
			logf("直接录制不可用（%v），改用浏览器录制", derr)
		} else {
			logf("[warn] 直接下载失败: %v", derr)
			err = derr
		}
	} else {
		res, derr := TryDirect(ctx, opts.Client, b, outDir, logf)
		if derr != nil {
			err = derr
		} else {
			outcome = &RecordOutcome{Path: res.Path, Bytes: res.Bytes, Method: res.Method}
		}
	}

	if outcome == nil && err == nil && !opts.DirectOnly {
		// 浏览器录制：下播后自动收尾。
		var lastPoll time.Time
		var lastStatus string
		shouldStop := func() bool {
			if b.URLToken == "" || opts.Subdomain == "" {
				return false
			}
			if time.Since(lastPoll) < 20*time.Second {
				return endedStatus(lastStatus)
			}
			lastPoll = time.Now()
			st, err := opts.Client.BroadcastingStatus(opts.Subdomain, b.URLToken)
			if err != nil {
				return false
			}
			lastStatus = st
			if endedStatus(st) {
				logf("检测到直播已下播（status=%s）", st)
				return true
			}
			return false
		}

		outPath := filepath.Join(outDir, RecordFileName(b, ".webm"))
		res, rerr := recorder.Record(ctx, recorder.Options{
			PageURL:     b.URL,
			Cookies:     sessionCookies(),
			Proxy:       proxyURL(),
			BrowserPath: opts.BrowserPath,
			OutPath:     outPath,
			WantVideo:   b.IsVideo(),
			Log:         logf,
			ShouldStop:  shouldStop,
		})
		if rerr != nil {
			err = rerr
		} else {
			outcome = &RecordOutcome{Path: res.Path, Bytes: res.Bytes, Method: "浏览器录制（" + res.Browser + "）"}
		}
	}

	// 收尾前把评论再抓一遍（下播后接口会返回完整列表）。
	if b.URLToken != "" && opts.Subdomain != "" {
		if n, cerr := SyncComments(opts.Client, opts.Subdomain, b.URLToken, b.ID, opts.OwnerCode, 0, logf); cerr != nil {
			logf("[warn] 收尾抓取直播评论失败: %v", cerr)
		} else if n > 0 && opts.OnComments != nil {
			opts.OnComments()
		}
	}
	stopComments()
	select {
	case <-commentDone:
	case <-time.After(5 * time.Second):
	}

	if outcome != nil && b.Ended() {
		if err := dal.SaveBroadcastReplay(b.ID, outcome.Path, outcome.Bytes); err != nil {
			return nil, err
		}
		return outcome, nil
	}
	if outcome != nil {
		_ = dal.SaveBroadcastRecord(b.ID, outcome.Path, outcome.Method, outcome.Bytes, dal.Now())
		refreshCommentStats(b.ID)
		// 直播录制只能覆盖「检测到开播之后」的部分：下播后再补抓完整回放。
		if !opts.DirectOnly {
			if replay := fetchReplayAfterEnd(ctx, opts, b, outDir, outcome.Path, logf); replay != nil {
				if !opts.KeepRecording {
					dropLiveRecording(b.ID, outcome.Path, replay.Path, logf)
					// 录制已删，返回结果改成回放，避免命令行打印一个不存在的路径。
					outcome = replay
				}
			}
		}
		return outcome, nil
	}
	if !opts.DirectOnly && ctx.Err() == nil && b.OnAir() {
		if replay := fetchReplayAfterEnd(ctx, opts, b, outDir, "", logf); replay != nil {
			return replay, nil
		}
	}
	if err == nil {
		err = fmt.Errorf("录制失败")
	}
	return nil, err
}

// endedStatus 判断直播状态是否表示「已结束」。
//
// 实测取值只有 on_air（直播中）与 successful（已结束）。
// 这里用白名单而不是 `!= "on_air"`：空串、接口异常值或将来新增的中间态
// 都不应被当成下播，否则会提前收尾、把没录完的直播截断。
func endedStatus(st string) bool { return st == "successful" }

// fetchReplayAfterEnd 下播后重新查回放信息，有可用回放就整段下载。
//
// 回放通常不是下播瞬间就生成（upload_status 会先停在 init），
// 因此这里按间隔轮询一段时间，直到拿到回放或超时。
//
// 实测（2026-12-08）：下播后约 84 秒回放就绪；src_url 是 24 小时预签名，
// 每次请求 detail 都会重签。所以下载失败**不能直接放弃**——
// 下一轮重新拉 detail 就能拿到新签名，最多连续失败 maxReplayFailures 次才退出。
//
// 成功时返回回放结果（调用方据此决定是否删掉直播期间的录制），失败/超时返回 nil。
func fetchReplayAfterEnd(ctx context.Context, opts RecordOptions, b *bitfan.Broadcasting, outDir, recordPath string, logf func(string, ...any)) *RecordOutcome {
	if opts.Subdomain == "" || b.URLToken == "" || opts.Client == nil {
		return nil
	}
	wait := opts.ReplayWait
	if wait <= 0 {
		wait = 15 * time.Minute
	}
	deadline := time.Now().Add(wait)
	lastStatus := ""
	failures := 0
	const maxReplayFailures = 5
	for {
		detail, err := opts.Client.BroadcastingDetail(opts.Subdomain, b.URLToken)
		if err != nil {
			logf("[warn] 查询回放信息失败: %v", err)
		} else if detail != nil && detail.ID == b.ID {
			// 下播后的状态与归档字段必须落库，否则本地会一直停在 on_air / init。
			if _, serr := SaveBroadcasting(detail, opts.OwnerCode, opts.Subdomain); serr != nil {
				logf("[warn] 回放信息落库失败: %v", serr)
			}
			status := ""
			if detail.Archive != nil {
				status = detail.Archive.UploadStatus
			}
			if status != lastStatus {
				logf("回放状态: %s", nonEmpty(status, "无"))
				lastStatus = status
			}
			if replayReady(detail) && detail.Archive.Available() {
				logf("发现完整回放，开始补抓 ...")
				res, derr := TryDirect(ctx, opts.Client, detail, outDir, logf)
				if derr != nil {
					failures++
					logf("[warn] 补抓回放失败（第 %d/%d 次）: %v", failures, maxReplayFailures, derr)
					if failures >= maxReplayFailures {
						logf("补抓连续失败 %d 次，放弃（下一轮 detail 会给新签名，可稍后重试）", maxReplayFailures)
						return nil
					}
					// 预签名可能已失效：继续轮询，下一轮会重新拉 detail 拿到新签名。
				} else {
					// 与直播录制文件重名时加后缀，避免互相覆盖。
					if recordPath != "" && res.Path == recordPath {
						ext := filepath.Ext(res.Path)
						renamed := strings.TrimSuffix(res.Path, ext) + "_replay" + ext
						if os.Rename(res.Path, renamed) == nil {
							res.Path = renamed
						}
					}
					if err := dal.SaveBroadcastReplay(b.ID, res.Path, res.Bytes); err != nil {
						logf("[warn] 回放入库失败: %v", err)
						return nil
					}
					logf("回放已保存: %s（%s，%.1f MB）", res.Path, res.Method, float64(res.Bytes)/(1<<20))
					return &RecordOutcome{Path: res.Path, Bytes: res.Bytes, Method: res.Method}
				}
			}
		}
		if time.Now().After(deadline) {
			logf("等待 %s 站点仍未提供回放（最后状态: %s），本次只有直播期间的录制",
				wait, nonEmpty(lastStatus, "无"))
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(20 * time.Second):
		}
	}
}

// dropLiveRecording 补抓到完整回放后，删掉直播期间的那份录制。
//
// 为什么删：浏览器录制只能覆盖「检测到开播之后」的部分，回放是整场，
// 两者内容重叠且录制更残缺，留着只是白占空间。
// 为什么可能不删：回放是唯一一份完整音频，**必须先确认它真的落盘且不是 HTML 页面**
// （历史上出现过把需要 cookie 的回放页当成媒体下载的情况），否则保留录制。
func dropLiveRecording(id int64, recordPath, replayPath string, logf func(string, ...any)) {
	if recordPath == "" || replayPath == "" || recordPath == replayPath {
		return
	}
	if ok, reason := liveRecordingDroppable(recordPath, replayPath); !ok {
		logf("[warn] %s，保留直播录制: %s", reason, filepath.Base(recordPath))
		return
	}
	if err := os.Remove(recordPath); err != nil && !os.IsNotExist(err) {
		logf("[warn] 删除直播录制失败（数据库记录保持不变）: %v", err)
		return
	}
	if err := dal.ClearBroadcastRecord(id); err != nil {
		logf("[warn] 清理录制记录失败: %v", err)
	}
	logf("已删除直播期间的录制（完整回放已保存）: %s", filepath.Base(recordPath))
}

// liveRecordingDroppable 判断回放是否可靠到可以删掉直播录制；返回 (可删, 不可删的原因)。
func liveRecordingDroppable(recordPath, replayPath string) (bool, string) {
	if recordPath == "" || replayPath == "" || recordPath == replayPath {
		return false, "录制或回放路径为空/相同"
	}
	fi, err := os.Stat(replayPath)
	if err != nil {
		return false, "回放文件不存在"
	}
	if fi.Size() <= 0 {
		return false, "回放文件为空"
	}
	if !looksLikeMedia(replayPath) {
		return false, "回放文件不是媒体（疑似错误页）"
	}
	return true, ""
}

// looksLikeMedia 判断文件是不是媒体（而不是 HTML / JSON 之类的错误页）。
func looksLikeMedia(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := f.Read(head)
	head = head[:n]
	if n == 0 {
		return false
	}
	trimmed := strings.TrimLeft(string(head), " \t\r\n\ufeff")
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "<") || strings.HasPrefix(lower, "{") {
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// 导出
// ---------------------------------------------------------------------------

const liveCSS = `
.live-head{border:1px solid #d0d7de;border-radius:8px;padding:12px 14px;margin:0 0 16px;background:#f6f8fa}
.live-head .st{display:inline-block;font-size:.75rem;padding:1px 8px;border-radius:10px;background:#dafbe1;color:#1a7f37;font-weight:600;margin-right:6px}
.live-head .st.off{background:#eaeef2;color:#57606a}
.cm{display:flex;gap:10px;padding:10px 0;border-bottom:1px solid #eaeef2}
.cm img.avatar{width:36px;height:36px;border-radius:50%;object-fit:cover;flex:0 0 36px;background:#eaeef2}
.cm .nm{font-weight:600;font-size:.9rem}
.cm .tm{color:#57606a;font-size:.75rem;margin-left:6px;font-weight:400}
.cm .bd{white-space:pre-wrap;word-break:break-word;margin-top:2px}
.cm .tip{display:inline-block;font-size:.75rem;padding:1px 8px;border-radius:10px;background:#fff8c5;color:#7d4e00;font-weight:700;margin-right:6px}
.cm .own{font-size:.7rem;color:#0969da;margin-left:6px}
.cm .heart{color:#cf222e;font-size:.8rem;margin-left:8px}
.cm.own{background:#f6f8fa}
.empty{color:#57606a;padding:24px 0;text-align:center}
.rec{font-size:.85rem;color:#1a7f37}
@media (prefers-color-scheme:dark){.live-head{background:#161b22;border-color:#30363d}.live-head .st{background:#12261e;color:#3fb950}.live-head .st.off{background:#21262d;color:#9198a1}.cm{border-bottom-color:#21262d}.cm .tip{background:#2d2610;color:#e3b341}.cm.own{background:#161b22}.cm .tm,.empty{color:#9198a1}.rec{color:#3fb950}}
`

// RefreshLivePage 重新生成指定站点的直播列表与评论页。
// 供录制流程在没有完整 Syncer（只有媒体目录）时刷新页面用。
func RefreshLivePage(ownerCode, root string, logf func(string, ...any)) error {
	owner, err := dal.GetOwner(ownerCode)
	if err != nil {
		return err
	}
	if owner == nil {
		return fmt.Errorf("找不到站点 %s", ownerCode)
	}
	s := &Syncer{Downloader: &Downloader{Root: root}, Log: logf}
	return s.ExportLive(owner)
}

// ExportLive 生成某 fc 的直播页面：直播列表 + 每场直播的评论/打赏页。
func (s *Syncer) ExportLive(owner *dal.Owner) error {
	if s.Downloader == nil {
		return nil
	}
	list, err := dal.ListBroadcastings(owner.Code)
	if err != nil {
		return err
	}
	if len(list) == 0 {
		return nil
	}
	dir := filepath.Join(s.Downloader.Root, owner.DirName, "live")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	keep := map[string]bool{"index.html": true}
	var b strings.Builder
	b.WriteString("<h1>" + html.EscapeString(owner.Name) + " · 直播</h1>\n")
	b.WriteString("<p class=\"meta\">直播 " + strconv.Itoa(len(list)) + " 场")
	if utils.FileExists(filepath.Join(s.Downloader.Root, owner.DirName, "chatrooms", "index.html")) {
		b.WriteString(" · <a href=\"../chatrooms/index.html\">聊天室</a>")
	}
	if utils.FileExists(filepath.Join(s.Downloader.Root, owner.DirName, "articles", "index.html")) {
		b.WriteString(" · <a href=\"../articles/index.html\">記事</a>")
	}
	b.WriteString("</p>\n<ul class=\"list\">\n")

	for i := range list {
		row := &list[i]
		name := livePageFileName(row)
		keep[name] = true
		if err := s.exportLiveComments(dir, name, owner, row); err != nil {
			s.logf("  [warn] 导出直播评论页失败 (%d): %v", row.ID, err)
		}
		b.WriteString("<li><a href=\"" + html.EscapeString(name) + "\">" +
			html.EscapeString(nonEmpty(row.Title, "直播 "+strconv.FormatInt(row.ID, 10))) + "</a><br><span class=\"t\">" +
			html.EscapeString(liveTimeText(row)) + " JST · " + html.EscapeString(liveTypeLabel(row.Type)) +
			" · 评论 " + strconv.FormatInt(row.CommentCount, 10) +
			" · 打赏 " + strconv.FormatInt(row.TipCount, 10) + " 笔")
		if row.TipAmount > 0 {
			b.WriteString("（合计 " + strconv.FormatInt(row.TipAmount, 10) + "）")
		}
		if row.RecordPath != "" {
			b.WriteString(" · <span class=\"rec\">已录制 " + html.EscapeString(filepath.Base(row.RecordPath)) + "</span>")
		}
		if row.ReplayPath != "" {
			b.WriteString(" · <span class=\"rec\">有完整回放</span>")
		}
		if row.Status == "on_air" {
			b.WriteString(" · <span class=\"lock\">直播中</span>")
		} else if !row.Authorized {
			b.WriteString(" · <span class=\"lock\">未授权</span>")
		}
		b.WriteString("</span></li>\n")
	}
	b.WriteString("</ul>\n")
	if err := os.WriteFile(filepath.Join(dir, "index.html"),
		[]byte(htmlPage(owner.Name+" 直播", b.String())), 0o644); err != nil {
		return err
	}
	removeStaleFiles(dir, keep, ".html")
	return nil
}

// exportLiveComments 生成单场直播的评论 / 打赏页。
func (s *Syncer) exportLiveComments(dir, name string, owner *dal.Owner, row *dal.Broadcasting) error {
	comments, err := dal.ListBroadcastComments(row.ID)
	if err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString("<p class=\"meta\"><a href=\"index.html\">← " + html.EscapeString(owner.Name) + " 直播列表</a></p>\n")
	b.WriteString("<h1>" + html.EscapeString(nonEmpty(row.Title, "直播 "+strconv.FormatInt(row.ID, 10))) + "</h1>\n")

	b.WriteString("<div class=\"live-head\">\n")
	if row.Status == "on_air" {
		b.WriteString("<span class=\"st\">直播中</span>")
	} else {
		b.WriteString("<span class=\"st off\">已结束</span>")
	}
	b.WriteString("<span class=\"meta\">" + html.EscapeString(liveTimeText(row)) + " JST · " +
		html.EscapeString(liveTypeLabel(row.Type)) + "</span>\n")
	b.WriteString("<p class=\"meta\">评论 " + strconv.Itoa(len(comments)) + " 条 · 打赏 " +
		strconv.FormatInt(row.TipCount, 10) + " 笔（合计 " + strconv.FormatInt(row.TipAmount, 10) + "）</p>\n")
	if row.RecordPath != "" {
		rel := filepath.ToSlash(filepath.Base(row.RecordPath))
		b.WriteString("<p class=\"rec\">直播录制：<a href=\"" + html.EscapeString(rel) + "\">" +
			html.EscapeString(rel) + "</a>（" + html.EscapeString(row.RecordMethod) + "，" +
			humanSize(row.RecordBytes) + "，仅覆盖开始录制之后的部分）</p>\n")
	}
	if row.ReplayPath != "" {
		rel := filepath.ToSlash(filepath.Base(row.ReplayPath))
		b.WriteString("<p class=\"rec\">完整回放：<a href=\"" + html.EscapeString(rel) + "\">" +
			html.EscapeString(rel) + "</a>（" + humanSize(row.ReplayBytes) + "）</p>\n")
	}
	if row.URL != "" {
		b.WriteString("<p class=\"meta\"><a href=\"" + html.EscapeString(row.URL) +
			"\" target=\"_blank\" rel=\"noreferrer\">直播页链接</a></p>\n")
	}
	if !row.Authorized {
		b.WriteString("<p class=\"warn\">⚠ 这场直播需要更高会员等级，当前账号未授权。</p>\n")
	}
	b.WriteString("</div>\n")

	if len(comments) == 0 {
		b.WriteString("<p class=\"empty\">还没有抓到评论。</p>\n")
	}
	for _, c := range comments {
		cls := "cm"
		if c.OwnFlag {
			cls += " own"
		}
		b.WriteString("<div class=\"" + cls + "\">\n")
		if c.ProfileImage != "" {
			b.WriteString("<img class=\"avatar\" src=\"" + html.EscapeString(c.ProfileImage) + "\" alt=\"\" loading=\"lazy\">\n")
		} else {
			b.WriteString("<img class=\"avatar\" alt=\"\">\n")
		}
		b.WriteString("<div>\n<div class=\"nm\">" + html.EscapeString(nonEmpty(c.Nickname, "（匿名）")))
		if c.OwnFlag {
			b.WriteString("<span class=\"own\">我</span>")
		}
		if c.OwnerFlag {
			b.WriteString("<span class=\"own\">fc主</span>")
		}
		b.WriteString("<span class=\"tm\">" + html.EscapeString(commentTimeText(c)) + "</span>")
		if c.HeartCount > 0 {
			b.WriteString("<span class=\"heart\">♥ " + strconv.FormatInt(c.HeartCount, 10) + "</span>")
		}
		b.WriteString("</div>\n")
		if c.IsTip {
			label := strconv.FormatInt(c.Amount, 10)
			if c.Currency != "" {
				label += " " + c.Currency
			}
			b.WriteString("<div><span class=\"tip\">打赏 " + html.EscapeString(label) + "</span></div>\n")
		}
		if c.Body != "" {
			b.WriteString("<div class=\"bd\">" + html.EscapeString(c.Body) + "</div>\n")
		}
		b.WriteString("</div>\n</div>\n")
	}

	page := "<!DOCTYPE html>\n<html lang=\"ja\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n<title>" +
		html.EscapeString(nonEmpty(row.Title, "直播")) + "</title>\n<style>" + pageCSS + liveCSS +
		"</style>\n</head>\n<body>\n<main>\n" + b.String() + "</main>\n</body>\n</html>\n"
	return os.WriteFile(filepath.Join(dir, name), []byte(page), 0o644)
}

// livePageFileName 生成单场直播评论页的文件名：yyyyMMdd_HHmmss_<标题>.html。
func livePageFileName(row *dal.Broadcasting) string {
	t := time.Now()
	for _, raw := range []string{row.ActualStartDatetime, row.ScheduledStartDatetime} {
		if raw == "" {
			continue
		}
		if pt, err := utils.ParseTime(raw); err == nil {
			t = pt
			break
		}
	}
	title := nonEmpty(row.Title, "直播"+strconv.FormatInt(row.ID, 10))
	return utils.TimePrefix(t) + utils.SanitizeName(title) + ".html"
}

func liveTimeText(row *dal.Broadcasting) string {
	raw := row.ActualStartDatetime
	if raw == "" {
		raw = row.ScheduledStartDatetime
	}
	if t, err := utils.ParseTime(raw); err == nil {
		return t.In(utils.JST).Format("2006-01-02 15:04")
	}
	return "时间未知"
}

func liveTypeLabel(t string) string {
	switch t {
	case "RadioBroadcasting":
		return "电台"
	case "AgoraBroadcasting":
		return "视频"
	case "VimeoBroadcasting", "AgoraMediaGatewayBroadcasting":
		// 目前视频型观察到的是 AgoraBroadcasting；其余少见类型原样展示。
		return t
	case "":
		return "未知类型"
	default:
		return t
	}
}

func commentTimeText(c dal.BroadcastComment) string {
	if t, err := utils.ParseTime(c.CreatedAt); err == nil {
		return t.In(utils.JST).Format("2006-01-02 15:04:05")
	}
	return c.CreatedAt
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

// removeStaleFiles 删除目录里不在 keep 集合中的指定后缀文件。
func removeStaleFiles(dir string, keep map[string]bool, ext string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	removed := 0
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ext) || keep[e.Name()] {
			continue
		}
		if os.Remove(filepath.Join(dir, e.Name())) == nil {
			removed++
		}
	}
	return removed
}

// marshalIndent 便于日志展示。
func marshalIndent(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return ""
	}
	return string(b)
}
