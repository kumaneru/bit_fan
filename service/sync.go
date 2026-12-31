package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// Summary 是一次同步的计数汇总。
type Summary struct {
	Owners       int
	Articles     int
	NewArticles  int
	Rooms        int
	NewContents  int
	SkippedRooms int
	// UpgradedCourses 是本次新增的已加入会员等级数（会员等级提升）。
	UpgradedCourses int
	// UnlockedArticles 是原本未授权、本轮变成已授权的記事数。
	UnlockedArticles int
}

// Syncer 是同步流程的编排者。
type Syncer struct {
	Client     *bitfan.Client
	Downloader *Downloader
	Log        func(format string, args ...any)
	// Progress 输出逐条进度（用 \r 原地刷新，末尾自带换行由调用方控制）。
	// 单次同步时直接打印到控制台；live 保活模式设为 nil 以免刷屏。
	Progress func(format string, args ...any)

	// Incremental 为 true 时，只有本轮确实有新内容才重新导出 HTML（live 模式用）。
	Incremental bool

	// Synced 是本次同步成功保存的站点列表（用于结束时展示）。
	Synced []dal.Owner
	// Summary 是本次同步的计数。
	Summary Summary

	// articlesChanged 记录 Incremental 轮次中本轮記事/会员权限有变化的站点，
	// 用于只在記事确有更新时输出「記事 HTML N 份」提示。
	articlesChanged map[string]bool

	// AskChatRooms 在首次见到某站点的聊天室时调用（只传本地还没有记录的房间），
	// 返回其中「不拉取聊天记录」的 room id 集合。为 nil 表示不询问，全部照旧拉取
	// （保活模式与脚本调用就是这样，免得卡在等人输入）。
	AskChatRooms func(owner *dal.Owner, fresh []*dal.ChatRoom) map[int64]bool
}

// Changed 返回本轮是否有新内容。
func (s *Syncer) Changed() bool {
	if s.Summary.NewArticles > 0 || s.Summary.NewContents > 0 ||
		s.Summary.UpgradedCourses > 0 || s.Summary.UnlockedArticles > 0 {
		return true
	}
	return s.Downloader != nil && s.Downloader.Stats.Downloaded > 0
}

func (s *Syncer) logf(format string, args ...any) {
	if s.Log != nil {
		s.Log(format, args...)
		return
	}
	fmt.Printf(format+"\n", args...)
}

// progressf 打印可刷新的进度行（不带换行），live 模式未设置时静默。
func (s *Syncer) progressf(format string, args ...any) {
	if s.Progress != nil {
		s.Progress(format, args...)
	}
}

// Run 执行一次完整同步（watch 循环里每轮都会重置计数）。
func (s *Syncer) Run() error {
	s.Synced = nil
	s.Summary = Summary{}
	s.articlesChanged = nil
	if s.Downloader != nil {
		s.Downloader.Stats = MediaStats{}
	}

	if err := s.Client.EnsureAuth(); err != nil {
		return err
	}
	user, err := s.Client.CurrentUser()
	if err != nil {
		return fmt.Errorf("获取当前用户失败: %w", err)
	}
	config.Sess.UserID = fmt.Sprintf("%d", user.ID)
	config.Sess.Nickname = user.Nickname
	_ = config.SaveSession()
	// live 后续轮次只输出有更新的站点明细，重复的固定抬头不刷屏。
	if !s.Incremental {
		s.logf("当前用户: %s (%s)  代理: %s", user.Nickname, user.ScreenName, config.ProxyDesc())
	}

	owners, err := s.Client.AllFollows()
	if err != nil {
		return fmt.Errorf("获取关注列表失败: %w", err)
	}
	if !s.Incremental {
		s.logf("关注站点 %d 个", len(owners))
	}

	for _, fo := range owners {
		if err := s.syncOwner(fo); err != nil {
			s.logf("[warn] 同步站点 %s 失败: %v", fo.Name, err)
		}
	}

	s.logf("---- 同步完成 ----")
	s.logf("站点 %d / 記事 %d（新增 %d）/ 聊天室 %d（跳过未授权 %d）/ 新增消息内容 %d",
		s.Summary.Owners, s.Summary.Articles, s.Summary.NewArticles,
		s.Summary.Rooms, s.Summary.SkippedRooms, s.Summary.NewContents)
	if s.Summary.UpgradedCourses > 0 || s.Summary.UnlockedArticles > 0 {
		s.logf("[note] 会员等级提升 %d 档，新解锁記事 %d 篇（正文与配图已补齐，页面已刷新）",
			s.Summary.UpgradedCourses, s.Summary.UnlockedArticles)
	}
	if s.Downloader != nil {
		s.logf("媒体: 新下载 %d / 已存在跳过 %d / 失败 %d / fc主副本 %d",
			s.Downloader.Stats.Downloaded, s.Downloader.Stats.Skipped,
			s.Downloader.Stats.Failed, s.Downloader.Stats.OwnerCopy)
		if !s.Incremental {
			s.logf("媒体目录: %s", s.Downloader.Root)
		}
		if err := s.exportAll(); err != nil {
			s.logf("[warn] 导出页面失败: %v", err)
		}
	}
	return nil
}

// exportAll 重新生成全部 HTML：記事、聊天室预览页、聊天室列表页与总入口。
// Incremental 模式下本轮没有新内容就跳过（live 模式每几分钟跑一次，避免无谓重写）。
func (s *Syncer) exportAll() error {
	if s.Incremental && !s.Changed() {
		s.logf("本轮无新内容，跳过 HTML 导出")
		return nil
	}
	for i := range s.Synced {
		owner := &s.Synced[i]
		if err := s.exportArticles(owner); err != nil {
			s.logf("  [warn] 导出記事 HTML 失败: %v", err)
		}
		rooms, err := dal.ListRooms(owner.Code)
		if err != nil {
			s.logf("  [warn] 读取聊天室失败: %v", err)
		}
		for j := range rooms {
			if err := s.exportRoomView(owner, &rooms[j]); err != nil {
				s.logf("  [warn] 导出聊天预览页失败: %v", err)
			}
		}
		if err := s.exportOwnerIndex(owner); err != nil {
			s.logf("  [warn] 导出聊天室列表页失败: %v", err)
		}
		if err := s.ExportLive(owner); err != nil {
			s.logf("  [warn] 导出直播页面失败: %v", err)
		}
	}
	return s.exportRootIndex()
}

// syncOwner 同步单个站点。
func (s *Syncer) syncOwner(fo bitfan.Owner) error {
	base, err := s.Client.BaseOwner(fo.Code)
	if err != nil {
		return fmt.Errorf("获取站点详情失败: %v", err)
	}

	owner := &dal.Owner{
		Code:         fo.Code,
		FeedOwnerID:  fo.ID,
		Name:         fo.Name,
		ThumbnailURL: fo.ThumbnailURL,
		NowOnAir:     fo.NowOnAirFlag,
		Followed:     true,
		SyncedAt:     dal.Now(),
	}
	if base.Stock.Code != "" {
		owner.StockCode = base.Stock.Code
		owner.StockName = base.Stock.Name
		owner.OfficialURL = base.Stock.OfficialURL
		owner.IconURL = base.Stock.IconImage.Best()
		owner.CoverURL = base.Stock.CoverImage.Best()
	} else if fo.Stock != nil {
		owner.StockCode = fo.Stock.Code
		owner.StockName = fo.Stock.Name
		owner.OfficialURL = fo.Stock.OfficialURL
		owner.IconURL = fo.Stock.IconImage.Best()
		owner.CoverURL = fo.Stock.CoverImage.Best()
	}
	if base.Fanclub != nil {
		owner.FanclubSubdomain = base.Fanclub.SubdomainName
		owner.FanclubName = base.Fanclub.Name
	}
	if owner.Name == "" {
		owner.Name = owner.StockName
	}
	if courses := base.Courses(); len(courses) > 0 {
		if b, err := json.Marshal(courses); err == nil {
			owner.CoursesJSON = string(b)
		}
	}

	// 目录名保持稳定：已存在则沿用，避免每次同步换目录。
	owner.DirName = s.ensureOwnerDirName(owner)

	// live 后续轮次（Incremental）：该站点的日志先攒起来，确认有新内容才整段输出；
	// 没有更新的站点不打印（[warn] / [note] 仍照常保留）。首轮与单次同步直接输出。
	if s.Incremental {
		before := s.Summary
		downloadedBefore := 0
		if s.Downloader != nil {
			downloadedBefore = s.Downloader.Stats.Downloaded
		}
		var ownerBuf bytes.Buffer
		buffered := func(format string, args ...any) {
			fmt.Fprintf(&ownerBuf, format+"\n", args...)
		}
		prevLog := s.Log
		var prevDlLog func(format string, args ...any)
		s.Log = buffered
		if s.Downloader != nil {
			prevDlLog = s.Downloader.Log
			s.Downloader.Log = buffered
		}
		defer func() {
			s.Log = prevLog
			if s.Downloader != nil {
				s.Downloader.Log = prevDlLog
			}
			if s.Summary.NewArticles > before.NewArticles ||
				s.Summary.UpgradedCourses > before.UpgradedCourses ||
				s.Summary.UnlockedArticles > before.UnlockedArticles {
				if s.articlesChanged == nil {
					s.articlesChanged = map[string]bool{}
				}
				s.articlesChanged[owner.Code] = true
			}
			changed := s.ownerChanged(before, downloadedBefore)
			for _, line := range strings.Split(ownerBuf.String(), "\n") {
				if line == "" {
					continue
				}
				if !changed && !strings.Contains(line, "[warn]") && !strings.Contains(line, "[note]") {
					continue
				}
				if prevLog != nil {
					prevLog("%s", line)
				} else {
					fmt.Println(line)
				}
			}
		}()
	}

	// 会员状态
	if ms, err := s.Client.Membership(fo.Code); err == nil {
		if b, err := json.Marshal(ms); err == nil {
			owner.MembershipJSON = string(b)
		}
		courses := make([]dal.MemberCourse, 0, len(ms.MemberCourses()))
		for _, mc := range ms.MemberCourses() {
			end := ""
			if mc.EndDatetime != nil {
				end = *mc.EndDatetime
			}
			courses = append(courses, dal.MemberCourse{
				DisclosureScopeCode: mc.DisclosureScopeCode,
				Name:                mc.Name,
				Tier:                mc.Tier,
				IsFree:              mc.IsFree,
				EndDatetime:         end,
				Image:               mc.Image,
			})
		}
		if added := s.trackMembership(owner.Code, courses); len(added) > 0 {
			s.Summary.UpgradedCourses += len(added)
			s.logf("  [note] 会员等级提升：新增 %s —— 重新同步原本无法查看的記事",
				strings.Join(added, "、"))
		}
		if err := dal.SaveMemberCourses(owner.Code, courses); err != nil {
			s.logf("[warn] 保存会员等级失败: %v", err)
		}
	} else {
		s.logf("[warn] 获取会员状态失败: %v", err)
	}

	if err := dal.SaveOwner(owner); err != nil {
		return fmt.Errorf("保存站点失败: %v", err)
	}
	s.Summary.Owners++
	s.Synced = append(s.Synced, *owner)
	s.logf("== %s  (owner=%s stock=%s fanclub=%s) → %s",
		owner.Name, owner.Code, owner.StockCode, owner.FanclubSubdomain, owner.DirName)

	s.syncProfileMedia(owner)
	s.syncArticles(owner)
	s.syncChatrooms(owner)
	s.syncBroadcastings(owner)
	return nil
}

// ownerChanged 判断该站点本轮是否有新增内容或新下载的媒体（用于 live 后续轮次过滤日志）。
func (s *Syncer) ownerChanged(before Summary, downloadedBefore int) bool {
	return s.Summary.NewArticles > before.NewArticles ||
		s.Summary.NewContents > before.NewContents ||
		s.Summary.UpgradedCourses > before.UpgradedCourses ||
		s.Summary.UnlockedArticles > before.UnlockedArticles ||
		(s.Downloader != nil && s.Downloader.Stats.Downloaded > downloadedBefore)
}

// trackMembership 把「我已加入的会员等级」快照存进 sync_state，并与上次对比，
// 返回本次新增的等级名（会员等级提升）。
// 本地还没有快照时只记录、不视为提升，避免首次同步误报。
func (s *Syncer) trackMembership(ownerCode string, courses []dal.MemberCourse) []string {
	key := "member_courses:" + ownerCode
	now := make([]string, 0, len(courses))
	names := map[string]string{}
	for _, c := range courses {
		if c.DisclosureScopeCode == "" {
			continue
		}
		now = append(now, c.DisclosureScopeCode)
		name := c.Name
		if name == "" {
			name = c.DisclosureScopeCode
		}
		names[c.DisclosureScopeCode] = name
	}
	sort.Strings(now)

	raw, ok, err := dal.GetState(key)
	if err != nil {
		s.logf("  [warn] 读取会员等级快照失败: %v", err)
		return nil
	}
	var prev []string
	if ok {
		if err := json.Unmarshal([]byte(raw), &prev); err != nil {
			prev = nil
		}
	}
	if b, err := json.Marshal(now); err == nil {
		if err := dal.SetState(key, string(b)); err != nil {
			s.logf("  [warn] 写入会员等级快照失败: %v", err)
		}
	}
	if !ok {
		return nil
	}

	old := make(map[string]bool, len(prev))
	for _, c := range prev {
		old[c] = true
	}
	var added []string
	for _, c := range now {
		if !old[c] {
			added = append(added, names[c])
		}
	}
	return added
}

// ensureOwnerDirName 生成（或沿用）站点目录名。
func (s *Syncer) ensureOwnerDirName(owner *dal.Owner) string {
	var existing dal.Owner
	if err := dal.DB().Where("code = ?", owner.Code).First(&existing).Error; err == nil && existing.DirName != "" {
		return existing.DirName
	}
	base := utils.SanitizeName(owner.Name)
	// 避免与其它站点重名
	var others []dal.Owner
	if err := dal.DB().Where("dir_name = ? AND code <> ?", base, owner.Code).Find(&others).Error; err == nil && len(others) > 0 {
		base = base + "_" + shortCode(owner.Code)
	}
	return base
}

func shortCode(code string) string {
	if len(code) > 6 {
		return code[:6]
	}
	return code
}

// syncProfileMedia 下载站点头像与封面。
func (s *Syncer) syncProfileMedia(owner *dal.Owner) {
	if s.Downloader == nil {
		return
	}
	pageURL := owner.OfficialURL
	if pageURL == "" && owner.FanclubSubdomain != "" {
		pageURL = "https://" + owner.FanclubSubdomain + ".bitfan.id"
	}
	now := time.Now()
	items := []struct {
		name string
		url  string
	}{
		{"icon", owner.IconURL},
		{"cover", owner.CoverURL},
		{"thumbnail", owner.ThumbnailURL},
	}
	for _, it := range items {
		if it.url == "" {
			continue
		}
		if _, err := s.Downloader.Save(MediaRequest{
			OwnerCode: owner.Code, OwnerDir: owner.DirName,
			Source: "profile", SourceID: 0, Kind: "image",
			URL: it.url, Time: now, SubDir: "profile",
		}); err != nil {
			s.logf("  [warn] 下载站点图片失败 (%s): %v%s", it.name, err, mediaPageLine(pageURL))
		}
	}
}

func mediaPageLine(pageURL string) string {
	if pageURL == "" {
		return ""
	}
	return "\n    页面链接: " + pageURL
}

var reImgSrc = regexp.MustCompile(`(?i)<img[^>]+src=["']([^"']+)["']`)

// syncArticles 同步記事并下载配图。
func (s *Syncer) syncArticles(owner *dal.Owner) {
	limit := config.Sync.ArticleLimit
	newBefore := s.Summary.NewArticles
	s.progressf("\r  記事：获取列表…                              ")
	resp, err := s.Client.OwnerContents(owner.Code, limit)
	if err != nil || len(resp.Contents) == 0 {
		// 回退到当前用户视角的列表
		if owner.StockCode != "" {
			if resp2, err2 := s.Client.FeedContents(owner.StockCode, limit); err2 == nil && len(resp2.Contents) > 0 {
				resp = resp2
				err = nil
			}
		}
	}
	if err != nil {
		s.logf("  [warn] 获取記事失败: %v", err)
		return
	}
	if len(resp.Contents) == 0 {
		s.progressf("\r                                                            \r")
		if !s.Incremental {
			s.logf("  記事 0 条")
		}
		return
	}
	// 列表已到手，清掉「获取列表…」这行；后面若抓网页会重新刷进度。
	s.progressf("\r  記事：列表 %d 条，检查正文与导航…                  ", len(resp.Contents))

	// 必须在保存前读取本地旧状态：SaveArticles 会直接覆盖 authorized 与正文。
	// 这个 map 同时用来判断哪些記事已经抓过网页正文，避免每轮重复抓 89 个页面。
	ids := make([]int64, 0, len(resp.Contents))
	for _, a := range resp.Contents {
		ids = append(ids, a.ID)
	}
	before, err := dal.LocalArticles(ids)
	if err != nil {
		s.logf("  [warn] 读取本地記事状态失败: %v", err)
		before = map[int64]dal.LocalArticle{}
	}

	// 本轮是否出现了本地没有的記事。出现了就可能改变"当时最新"那几篇的
	// New articles 指向，需要回查它们的网页导航（见 needNavRefetch）。
	hasNew := false
	for _, a := range resp.Contents {
		if _, ok := before[a.ID]; !ok {
			hasNew = true
			break
		}
	}

	// App API 的 body 恒为空、sanitized_body 是剥掉图片的纯文本；
	// 正文 HTML（含 <img>）和真实翻页指向只在站点网页里。对已授权的記事：
	// 正文还没抓过、或导航还没抓过时，请求一次网页同时补齐两者。
	// 抓不到就保留原样，下一次同步会再试。
	if config.Sync.DownloadArticleBodyImages && s.Client != nil {
		// 网页抓取是記事同步里最慢的一步（每篇一次请求）。逐条打印进度，
		// 避免长时间无输出看起来像卡死；只在确实要抓网页时才刷新计数。
		webTotal := len(resp.Contents)
		webDone := 0
		rechecked := 0
		for i := range resp.Contents {
			a := &resp.Contents[i]
			if !a.Authorized || a.PermanentURL == "" {
				continue
			}
			if isYouTubeVia(a.Via) {
				// YouTube 关联的动态帖（/feed/）没有普通記事正文容器和翻页栏，
				// 不抓网页；标题、简介、缩略图与视频链接都来自 API 数据。
				continue
			}
			loc, ok := before[a.ID]
			needBody := strings.TrimSpace(a.Body) == "" && (!ok || strings.TrimSpace(loc.Body) == "")
			needNav := needNavRefetch(ok, loc, hasNew)
			if !needBody && !needNav {
				continue
			}
			webDone++
			if ok && loc.NavHead {
				rechecked++
			}
			s.progressf("\r  記事正文/导航 %d/%d  %s", webDone, webTotal, shortTitle(a.Title))
			bodyHTML, nav, berr := s.Client.ArticlePage(a.PermanentURL)
			if berr != nil {
				s.logf("  [warn] 抓取記事网页失败 (%d): %v", a.ID, berr)
				continue
			}
			if needBody {
				a.Body = bodyHTML
			}
			// 保留本地旧值：正文抓取失败但导航抓到时，导航照常落库。
			if nav.PrevVia != "" {
				a.NavPrevVia = nav.PrevVia
			} else if ok {
				a.NavPrevVia = loc.NavPrevVia
			}
			if nav.NextVia != "" {
				a.NavNextVia = nav.NextVia
			} else if ok {
				a.NavNextVia = loc.NavNextVia
			}
			// 网页上没有 New articles 指向 = 它当时是分类里最新的一篇。
			// 打上标记，等出现新記事时回查，避免导出页的翻页一直停在旧状态。
			a.NavHead = nav.PrevVia == ""
			a.NavFetched = true
		}
		if webDone > 0 {
			// 进度行用 \r 不换行，这里补一个完成行并换行，避免和后续日志粘在一起。
			s.progressf("\r  記事正文/导航 %d/%d  完成                    \n", webDone, webTotal)
		}
		if rechecked > 0 {
			s.logf("  出现新記事，回查了 %d 篇最新記事的翻页导航", rechecked)
		}
	}

	rows := make([]dal.Article, 0, len(resp.Contents))
	for i := range resp.Contents {
		a := &resp.Contents[i]
		pubUnix := int64(0)
		if t, err := utils.ParseTime(a.PublishedAt); err == nil {
			pubUnix = t.Unix()
		}
		// API 对象不带导航字段，本轮没抓网页时 a.NavFetched 恒为 false。
		// 必须从本地旧值回填，否则 SaveArticles 的 upsert 会把 nav_fetched
		// 覆盖回 0，导致每次同步都误以为没抓过、重新抓一遍全部网页。
		navPrev, navNext, navFetched, navHead := carryNavFromLocal(a.NavPrevVia, a.NavNextVia, a.NavFetched, a.NavHead, before[a.ID])
		// App API 的 body 恒为空。本轮没抓网页时必须沿用本地已抓到的正文 HTML，
		// 否则 upsert 会把它清空，正文图下载（依赖 a.Body）也随之失效。
		body, sanitizedBody := carryBodyFromLocal(a.Body, a.SanitizedBody, before[a.ID])
		// 写回 API 对象，下面的正文图下载循环才能解析到 <img src>。
		a.Body, a.SanitizedBody = body, sanitizedBody
		rows = append(rows, dal.Article{
			ID: a.ID, OwnerCode: owner.Code, ViaID: a.ViaID, Via: a.Via, Tag: a.Tag,
			Title: a.Title, Body: body, SanitizedBody: sanitizedBody,
			ImageURL: a.ImageURL, PublishedAt: a.PublishedAt, PublishedUnix: pubUnix,
			PermanentURL: a.PermanentURL, NavPrevVia: navPrev, NavNextVia: navNext,
			NavFetched: navFetched, NavHead: navHead, DisclosureScopeCode: a.DisclosureScopeCode,
			Authorized: a.Authorized, ImageDownloadable: a.ImageDownloadable,
			LikeCount: firstNonZero(a.LikeCount, a.ContentLikeCount), CommentCount: a.CommentCount,
			RestrictCourseName: a.RestrictCourseName,
			RawJSON:            string(a.Raw), SyncedAt: dal.Now(),
		})
	}
	// 会员降级（或权限临时波动）时，接口会把原本已授权的記事变回未授权、正文清空。
	// 这里保留本地已抓到的内容，降级不影响已有数据。
	kept := keepAuthorizedContent(rows, before)
	if err := dal.SaveArticles(rows); err != nil {
		s.logf("  [warn] 保存記事失败: %v", err)
		return
	}
	s.Summary.Articles += len(rows)

	for _, id := range ids {
		if _, ok := before[id]; !ok {
			s.Summary.NewArticles++
		}
	}
	unlocked := 0
	for _, a := range resp.Contents {
		if loc, ok := before[a.ID]; ok && !loc.Authorized && a.Authorized {
			unlocked++
		}
	}
	s.Summary.UnlockedArticles += unlocked

	skipped := 0
	imgTotal := len(resp.Contents)
	imgDone := 0
	for _, a := range resp.Contents {
		// 正文图不依赖封面：没有封面的記事也要照常下正文图。
		if s.Downloader == nil {
			continue
		}
		if !a.Authorized && !a.ImageDownloadable {
			skipped++
			continue
		}
		imgDone++
		s.progressf("\r  記事配图 %d/%d  %s", imgDone, imgTotal, shortTitle(a.Title))
		pageURL := a.PermanentURL
		if pageURL == "" {
			pageURL = a.SubdomainURL
		}
		t := utils.ParseTimeOr(a.PublishedAt, time.Now())
		if a.ImageURL != "" {
			if _, err := s.Downloader.Save(MediaRequest{
				OwnerCode: owner.Code, OwnerDir: owner.DirName,
				Source: "article", SourceID: a.ID, Kind: "image",
				URL: a.ImageURL, articlePage: a.PermanentURL, Time: t, SubDir: "articles/cover_images",
			}); err != nil {
				s.logf("  [warn] 下载記事封面失败 (%d): %v%s", a.ID, err, mediaPageLine(pageURL))
			}
		}

		// 正文里的图片
		if config.Sync.DownloadArticleBodyImages && a.Body != "" {
			for _, m := range reImgSrc.FindAllStringSubmatch(a.Body, -1) {
				src := m[1]
				if src == "" || strings.HasPrefix(src, "data:") {
					continue
				}
				if _, err := s.Downloader.Save(MediaRequest{
					OwnerCode: owner.Code, OwnerDir: owner.DirName,
					Source: "article", SourceID: a.ID, Kind: "image",
					URL: src, Time: t, SubDir: "articles/body_images",
				}); err != nil {
					s.logf("  [warn] 下载记事正文图片失败 (%d): %v%s", a.ID, err, mediaPageLine(pageURL))
				}
			}
			// 正文里嵌的 Vimeo 视频（yt-dlp + bitfan Referer），已下载会跳过。
			s.Downloader.DownloadArticleVideos(owner.DirName, &dal.Article{
				ID: a.ID, OwnerCode: owner.Code, Body: a.Body, PublishedAt: a.PublishedAt,
			})
		}
	}
	// 清掉可能残留的进度行（列表检查 / 配图），再打汇总。
	s.progressf("\r                                                            \r")
	if !s.Incremental || s.Summary.NewArticles > newBefore || unlocked > 0 {
		s.logf("  記事 %d 条（新增 %d，未授权跳过配图 %d 条）", len(rows), s.Summary.NewArticles, skipped)
	}
	if unlocked > 0 {
		s.logf("  [note] 新解锁 %d 篇原本无法查看的記事（会员等级提升）", unlocked)
	}
	// 会员降级后每轮都会沿用本地内容（kept > 0）；保活后续轮次不再重复提醒。
	if kept > 0 && !s.Incremental {
		s.logf("  [note] 会员等级下降：%d 篇已抓到的記事内容原样保留", kept)
	}
}

// keepAuthorizedContent 在会员降级时保留本地已抓到的正文与授权状态：
// 接口返回未授权且正文为空时，沿用本地已有的内容，返回被保留的篇数。
func keepAuthorizedContent(rows []dal.Article, before map[int64]dal.LocalArticle) int {
	kept := 0
	for i := range rows {
		loc, ok := before[rows[i].ID]
		if !ok || !loc.Authorized || rows[i].Authorized {
			continue
		}
		rows[i].Authorized = true
		if rows[i].Body == "" {
			rows[i].Body = loc.Body
		}
		if rows[i].SanitizedBody == "" {
			rows[i].SanitizedBody = loc.SanitizedBody
		}
		if !rows[i].NavFetched && loc.NavFetched {
			rows[i].NavPrevVia = loc.NavPrevVia
			rows[i].NavNextVia = loc.NavNextVia
			rows[i].NavFetched = loc.NavFetched
			rows[i].NavHead = loc.NavHead
		}
		kept++
	}
	return kept
}

func firstNonZero(values ...int64) int64 {
	for _, v := range values {
		if v != 0 {
			return v
		}
	}
	return 0
}

// needNavRefetch 判断本轮是否需要为这篇抓一次网页取导航。
//   - 本地没有记录、或从没抓过导航 → 必抓；
//   - 本轮出现了新記事，而这篇抓导航时没有「New articles」指向（当时是分类里最新的）
//     → 它的更新方向可能要多出一篇，回查一次确认。
func needNavRefetch(ok bool, loc dal.LocalArticle, hasNew bool) bool {
	if !ok || !loc.NavFetched {
		return true
	}
	return hasNew && loc.NavHead
}

// carryNavFromLocal 在本轮没抓网页时从本地旧值回填导航字段。
// 返回 (prev, next, fetched, head)。API 对象不带这些字段，若不回填，
// SaveArticles 的 upsert 会把 nav_fetched 从 1 覆盖回 0，
// 导致每次同步都重新抓一遍全部网页（实测 89 篇 → 每轮 1~2 分钟）。
func carryNavFromLocal(prev, next string, fetched, head bool, loc dal.LocalArticle) (string, string, bool, bool) {
	if !fetched && loc.NavFetched {
		return loc.NavPrevVia, loc.NavNextVia, true, loc.NavHead
	}
	return prev, next, fetched, head
}

// carryBodyFromLocal 在本轮 API 没返回正文时从本地旧值回填正文 HTML 与纯文本。
// App API 的 body 恒为空、sanitized_body 不含图片；不回填会让 upsert 把已抓到的
// 正文 HTML 清空，正文图下载循环（依赖 a.Body）也随之失效，离线页只剩封面。
func carryBodyFromLocal(body, sanitized string, loc dal.LocalArticle) (string, string) {
	if strings.TrimSpace(body) == "" && strings.TrimSpace(loc.Body) != "" {
		body = loc.Body
	}
	if strings.TrimSpace(sanitized) == "" && strings.TrimSpace(loc.SanitizedBody) != "" {
		sanitized = loc.SanitizedBody
	}
	return body, sanitized
}

// shortTitle 截断标题供进度行显示，避免超长标题刷屏。
func shortTitle(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	r := []rune(s)
	if len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return s
}

// FetchRooms 拉取聊天室列表并写入数据库，只更新房间元数据，不抓任何聊天记录。
// 第二个返回值是本地原本没有的房间（首次同步 / 站点新增了聊天室），调用方可以据此询问用户。
func (s *Syncer) FetchRooms(owner *dal.Owner) ([]*dal.ChatRoom, []*dal.ChatRoom, error) {
	resp, err := s.Client.Chatrooms(owner.StockCode, false)
	if err != nil {
		return nil, nil, err
	}
	rooms := make([]*dal.ChatRoom, 0, len(resp.Chatrooms))
	var fresh []*dal.ChatRoom
	for _, r := range resp.Chatrooms {
		room := &dal.ChatRoom{
			ID: r.ID, OwnerCode: owner.Code, StockCode: owner.StockCode,
			Name: r.Name, ChatType: r.ChatType, AgoraChannelName: r.AgoraChannelName,
			Thumbnail: r.Thumbnail, UnreadCount: r.UnreadCount,
			LatestReadChatContentID: r.LatestReadChatContentID,
			DisclosureScopeCode:     r.DisclosureScopeCode,
			Authorized:              r.Authorized,
			PostableImage:           r.PostableImage,
			PostableVideo:           r.PostableVideo,
			PostableMessage:         r.PostableMessage,
			Description:             r.Description,
			RawJSON:                 string(r.Raw),
			SyncedAt:                dal.Now(),
		}
		if r.CourseData != nil {
			room.CourseName = r.CourseData.Name
		}
		room.DirName = s.ensureRoomDirName(room)

		// 保留本地的同步范围与「不拉取」标记，否则每轮都会被冲回默认值。
		if existing, err := dal.GetRoom(room.ID); err == nil && existing != nil {
			room.MinContentID = existing.MinContentID
			room.MaxContentID = existing.MaxContentID
			room.SkipChats = existing.SkipChats
		} else {
			fresh = append(fresh, room)
		}
		if err := dal.SaveChatRoom(room); err != nil {
			s.logf("  [warn] 保存聊天室 %s 失败: %v", room.Name, err)
		}
		rooms = append(rooms, room)
	}
	return rooms, fresh, nil
}

// syncChatrooms 同步聊天室与聊天记录。
func (s *Syncer) syncChatrooms(owner *dal.Owner) {
	if owner.StockCode == "" {
		s.logf("  该站点缺少 stock.code，跳过聊天室")
		return
	}
	rooms, fresh, err := s.FetchRooms(owner)
	if err != nil {
		s.logf("  [warn] 获取聊天室失败: %v", err)
		return
	}
	if len(rooms) == 0 {
		if !s.Incremental {
			s.logf("  聊天室 0 个")
		}
		return
	}

	// 第一次见到这些聊天室：让用户先选哪些要拉、哪些只留房间信息。
	if len(fresh) > 0 && s.AskChatRooms != nil {
		skip := s.AskChatRooms(owner, fresh)
		for _, room := range fresh {
			room.SkipChats = skip[room.ID]
			if err := dal.SetRoomSkipChats(room.ID, room.SkipChats); err != nil {
				s.logf("  [warn] 保存聊天室 %s 的拉取设置失败: %v", room.Name, err)
			}
		}
	}

	for _, room := range rooms {
		s.Summary.Rooms++

		if !room.Authorized {
			s.Summary.SkippedRooms++
			if !s.Incremental {
				s.logf("  - 聊天室 %s (id=%d) 未授权，跳过", room.Name, room.ID)
			}
			continue
		}

		if room.SkipChats {
			if !s.Incremental {
				s.logf("  - 聊天室 %s (id=%d) 设为不拉取聊天记录，跳过", room.Name, room.ID)
			}
			continue
		}

		if !s.Incremental {
			s.logf("  - 聊天室 %s (id=%d, 未读 %d) 同步中 ...", room.Name, room.ID, room.UnreadCount)
		}
		newCount, ownerNewCount, err := s.syncRoomChats(owner, room)
		if err != nil {
			s.logf("  [warn] 聊天室 %s (id=%d) 同步失败: %v", room.Name, room.ID, err)
			continue
		}
		s.Summary.NewContents += newCount
		s.retryFailedChatMedia(owner, room)
		s.backfillOwnerImages(owner, room)
		// live 后续轮次只打印有新消息的聊天室。
		if s.Incremental && newCount == 0 {
			continue
		}
		if s.Incremental {
			s.logf("  - 聊天室 %s (id=%d, 未读 %d)", room.Name, room.ID, room.UnreadCount)
		}
		minID, maxID, _ := dal.ContentIDRange(room.ID)
		s.logf("    新增消息内容 %d 条，本地共 %d 条（content id %d ~ %d）",
			newCount, dal.CountContents(room.ID), minID, maxID)
		if ownerNewCount > 0 {
			s.logf("    [note] 本次拉取含 fc 主新发言 %d 条（聊天室 %s）", ownerNewCount, room.Name)
		}
	}
}

// ensureRoomDirName 生成（或沿用）聊天室目录名。
func (s *Syncer) ensureRoomDirName(room *dal.ChatRoom) string {
	var existing dal.ChatRoom
	if err := dal.DB().Where("id = ?", room.ID).First(&existing).Error; err == nil && existing.DirName != "" {
		return existing.DirName
	}
	base := utils.SanitizeName(room.Name)
	var others []dal.ChatRoom
	if err := dal.DB().Where("dir_name = ? AND id <> ?", base, room.ID).Find(&others).Error; err == nil && len(others) > 0 {
		base = fmt.Sprintf("%s_%d", base, room.ID)
	}
	return base
}

// syncBroadcastings 同步直播信息与评论（当前在播的那场会翻页抓全部评论）。
func (s *Syncer) syncBroadcastings(owner *dal.Owner) {
	if owner.FanclubSubdomain == "" {
		return
	}
	sub := owner.FanclubSubdomain

	// 当前直播
	if now, err := s.Client.NowOnAirDetail(sub); err != nil {
		s.logf("  [warn] 获取当前直播失败: %v", err)
	} else if now != nil {
		row, err := SaveBroadcasting(now, owner.Code, sub)
		if err != nil {
			s.logf("  [warn] 保存直播失败: %v", err)
		} else {
			s.logf("  直播中: %s（%s，%s）", nonEmpty(now.Title, "无标题"), liveTypeLabel(now.Type),
				authorizedText(now.Authorized))
			if now.URLToken != "" && now.Authorized {
				if n, err := SyncComments(s.Client, sub, now.URLToken, row.ID, owner.Code, 0, s.logf); err != nil {
					s.logf("  [warn] 抓取直播评论失败: %v", err)
				} else if n > 0 {
					s.Summary.NewContents += n
				}
			}
		}
	}

	// 直播列表（含已结束、可能有回放的）
	//
	// 列表里没有的场次（被原作者删除 / 下架）**不删除本地记录**：
	// 数据库是唯一数据源，评论、录制、回放与导出页都按库里的行来，缺一场就是少一条新闻，
	// 不会反向清理。抓取只做「新增 / 更新」，从不删行。
	resp, err := s.Client.Broadcastings(sub, 1, 50)
	if err != nil || len(resp.Broadcastings) == 0 {
		return
	}
	// 继续读取后续场次；防止服务端重复返回同一页。
	for page := 1; ; {
		next := resp.Meta.NextPage
		if next == 0 && page < resp.Meta.TotalPages {
			next = page + 1
		}
		if next <= page {
			break
		}
		more, err := s.Client.Broadcastings(sub, next, 50)
		if err != nil {
			s.logf("[warn] 直播第 %d 页获取失败: %v", next, err)
			break
		}
		if more == nil || len(more.Broadcastings) == 0 || (more.Meta.CurrentPage > 0 && more.Meta.CurrentPage != next) {
			break
		}
		first, _ := bitfan.ParseBroadcasting(more.Broadcastings[0])
		if first == nil {
			break
		}
		duplicate := false
		for _, raw := range resp.Broadcastings {
			var item struct{ ID int64 }
			if json.Unmarshal(raw, &item) == nil && item.ID == first.ID {
				duplicate = true
				break
			}
		}
		if duplicate {
			break
		}
		resp.Broadcastings = append(resp.Broadcastings, more.Broadcastings...)
		resp.Meta = more.Meta
		page = next
	}
	total := len(resp.Broadcastings)
	saved := 0
	for i, item := range resp.Broadcastings {
		b, err := bitfan.ParseBroadcasting(item)
		if err != nil || b == nil {
			s.progressf("\r  直播 %d/%d", i+1, total)
			continue
		}
		// 这一轮要逐场过一遍，已结束且本地没评论的还要再抓一次评论，慢的时候要几十秒。
		s.progressf("\r  直播 %d/%d  %s", i+1, total, shortTitle(nonEmpty(b.Title, "无标题")))
		row, saveErr := SaveBroadcasting(b, owner.Code, sub)
		if saveErr != nil {
			continue
		}
		saved++
		if s.Downloader != nil && s.Downloader.Enabled && b.Ended() && b.Authorized && (b.Archive == nil || b.Archive.ShowStatus || row.ArchiveStatus == "success") {
			if _, err := s.DownloadReplayIfDue(context.Background(), row, owner); err != nil {
				s.Downloader.Stats.Failed++
				s.logf("[warn] 回放 %d: %v", b.ID, err)
			}
		}

		// 已结束的直播：只有「有会员权限 + 还没抓过」的才抓一次（详情 + 评论）。
		// 没权限的连直播本身都拿不到，抓评论只会一场一个 401；抓过的（哪怕 0 条评论）也不再重复。
		if !b.OnAir() && b.URLToken != "" && b.Authorized {
			if old, err := dal.GetBroadcasting(b.ID); err == nil && old != nil && !old.DetailFetched {
				s.progressf("\r  直播 %d/%d  抓详情与评论：%s                  ", i+1, total, shortTitle(nonEmpty(b.Title, "无标题")))
				// 列表给的是精简信息，详情更全（多 host_ids 等），顺手补上。
				if d, err := s.Client.BroadcastingDetail(sub, b.URLToken); err == nil && d != nil && d.ID == b.ID {
					_, _ = SaveBroadcasting(d, owner.Code, sub)
				}
				if _, err := SyncComments(s.Client, sub, b.URLToken, b.ID, owner.Code, 0, nil); err == nil {
					refreshCommentStats(b.ID)
					_ = dal.MarkBroadcastDetailFetched(b.ID)
				}
			}
		}
	}
	s.progressf("\r                                                                        \r")
	if saved > 0 && !s.Incremental {
		s.logf("  直播 %d 场", saved)
	}
}

func authorizedText(ok bool) string {
	if ok {
		return "已授权"
	}
	return "未授权"
}

// EnsureMediaRoot 确保媒体根目录存在。
func EnsureMediaRoot(root string) error {
	return os.MkdirAll(root, 0o755)
}
