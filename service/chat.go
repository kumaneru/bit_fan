package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// chatPersistResult 是一次落库的结果。
type chatPersistResult struct {
	NewContents      int
	NewOwnerContents int
	MinID            int64
	MaxID            int64
	MinChatID        int64
	MaxChatID        int64
}

// syncRoomChats 同步一个聊天室的全部消息。
//
// 分页语义（实测）：
//   - 不带游标 → 最新一页；
//   - 向前（更新）：exclude=true, max_index=N, since_index=0，游标 = 上一页最大 content id；
//   - 向后（更旧）：exclude=true, max_index=0, since_index=N，游标 = 上一页最小 content id；
//   - 游标必须是 chat_contents[].id，用 chat id 会跳过大段历史。
func (s *Syncer) syncRoomChats(owner *dal.Owner, room *dal.ChatRoom) (int, int, error) {
	pageSize := config.Sync.ChatPageSize
	maxPages := config.Sync.MaxChatPages
	delay := time.Duration(config.Sync.PageDelayMS) * time.Millisecond

	slug := owner.StockCode
	if slug == "" {
		return 0, 0, fmt.Errorf("站点 %s 缺少 stock.code，无法拉取聊天", owner.Name)
	}

	// 不管中途正常结束还是报错，都把进度行擦掉，后面的日志不会接在半截进度后面。
	defer s.progressf("\r%*s\r", 120, "")

	totalNew := 0
	totalOwnerNew := 0
	pages := 0

	// 本地已同步范围用聊天室记录里的游标，而不是 chat_contents 的范围：
	// owner_only 模式只保存 fc 主与本人的消息，库里范围会比实际翻过的范围窄，
	// 若拿库里的范围当游标，每次都会从头全量回溯。老库没有游标时退回库里的范围。
	preMin, preMax := room.MinContentID, room.MaxContentID
	if preMin == 0 || preMax == 0 {
		dbMin, dbMax, err := dal.ContentIDRange(room.ID)
		if err != nil {
			return 0, 0, err
		}
		if dbMax > 0 {
			if preMin == 0 || (dbMin > 0 && dbMin < preMin) {
				preMin = dbMin
			}
			if dbMax > preMax {
				preMax = dbMax
			}
		}
	}
	// syncedMin/Max 跟踪本次实际翻到的服务端 content id 范围（包含未落库的其他成员消息）。
	syncedMin, syncedMax := preMin, preMax
	mergeBounds := func(minID, maxID int64) {
		if minID > 0 && (syncedMin == 0 || minID < syncedMin) {
			syncedMin = minID
		}
		if maxID > syncedMax {
			syncedMax = maxID
		}
	}

	fetch := func(q bitfan.ChatsQuery) ([]bitfan.Chat, *bitfan.ChatMeta, error) {
		if delay > 0 && pages > 0 {
			time.Sleep(delay)
		}
		pages++
		chats, meta, err := s.Client.Chats(slug, q)
		if err != nil {
			return nil, nil, err
		}
		return chats, meta, nil
	}

	// 1) 最新一页（不带游标）
	tailChats, tailMeta, err := fetch(bitfan.ChatsQuery{RoomID: room.ID})
	if err != nil {
		return 0, 0, err
	}
	lastChatID := int64(0)
	tailMinChatID := int64(0)
	if len(tailChats) > 0 {
		res, err := s.persistChats(owner, room, tailChats)
		if err != nil {
			return totalNew, totalOwnerNew, err
		}
		totalNew += res.NewContents
		totalOwnerNew += res.NewOwnerContents
		lastChatID = res.MaxChatID
		tailMinChatID = res.MinChatID
		mergeBounds(res.MinID, res.MaxID)
	}

	minID, maxID := syncedMin, syncedMax

	// 2) 向前补齐新消息（本地已有记录时）
	if preMax > 0 {
		cursor := preMax
		newPages := 0 // 只数这一步翻了几页，进度里的「第 N 页」才对得上
		for pages < maxPages {
			chats, meta, err := fetch(bitfan.ChatsQuery{
				RoomID: room.ID, Cursor: cursor, Exclude: true,
				MaxIndex: pageSize, SinceIndex: 0,
			})
			if err != nil {
				return totalNew, totalOwnerNew, err
			}
			if len(chats) == 0 {
				// 空页不等于「已经追到最新」：meta.latest_id（chat 编号）还大于本地见到的最新 chat，
				// 说明分页提前断了或中间消息缺失；保留断点报错，不能静默当成同步完成。
				if meta != nil && meta.LatestID > 0 && lastChatID > 0 && lastChatID < meta.LatestID {
					return totalNew, totalOwnerNew, fmt.Errorf("聊天室 %s 向前翻页提前返回空页（本地最新 chat %d < latest_id %d），保留断点重试",
						room.Name, lastChatID, meta.LatestID)
				}
				break
			}
			res, err := s.persistChats(owner, room, chats)
			if err != nil {
				return totalNew, totalOwnerNew, err
			}
			totalNew += res.NewContents
			totalOwnerNew += res.NewOwnerContents
			newPages++
			mergeBounds(res.MinID, res.MaxID)
			if res.MaxChatID > lastChatID {
				lastChatID = res.MaxChatID
			}
			// 首次同步翻的是整个房间的历史，几百页、上万条，中途没有反馈很像卡死。
			// 进度行用 \r 原地刷新：左边是起点，箭头右边是刚读到的位置。
			s.progressf("\r    聊天室 %s 取新消息 content %d → %d · 第 %d 页",
				shortTitle(room.Name), preMax, res.MaxID, newPages)
			if res.MaxID <= cursor {
				return totalNew, totalOwnerNew, fmt.Errorf("聊天室 %s 向前翻页没有推进（content %d），保留断点重试", room.Name, cursor)
			}
			cursor = res.MaxID
			if len(chats) < pageSize {
				break
			}
		}
	}

	// 3) 向后回溯历史（首次同步，或库里有缺视频地址的旧记录需要补齐）
	// 之前用 owner_only 同步过、跳过其他成员消息的房间，关闭该开关后强制完整回溯一次，
	// 把漏掉的普通成员历史补回来，翻到 oldest 后清除标记。
	ownerOnly := config.OwnerOnlyMode()
	ownerOnlyMissing := false
	if !ownerOnly {
		if v, ok, _ := dal.GetState(ownerOnlyFillKey(room.ID)); ok && v == "1" {
			ownerOnlyMissing = true
		}
	}
	fullHistory := preMin == 0 || ownerOnlyMissing
	if !fullHistory && s.needVideoBackfill(room.ID) {
		s.logf("    检测到历史视频记录缺少地址，全量回溯一次以补齐")
		fullHistory = true
	}
	if ownerOnlyMissing {
		s.logf("    检测到该房间之前按 owner_only 保存过，完整回溯补齐其他成员的发言")
	}
	if fullHistory {
		cursor := minID
		if preMin > 0 {
			// 回填场景：本地已有记录，缺地址的旧视频可能夹在 min~max 之间，
			// 从 maxID 往后翻才能覆盖整个本地范围（从 minID 翻会漏掉中间段）。
			cursor = maxID
		}
		if cursor == 0 && len(tailChats) > 0 {
			cursor = contentMinID(tailChats)
		}
		// 记下开始回溯的位置，进度行里用它当起点，方便判断这次是从哪儿翻起的。
		startCursor := cursor
		backPages := 0 // 同理：只数回溯翻了几页
		oldestChatID := int64(0)
		if tailMeta != nil {
			oldestChatID = tailMeta.OldestID
		}
		// 已知的最小 chat 编号（chat id），用来判断「到底到没到 oldest_id」。
		// 从首屏已经见过的范围起算，否则房间本身只有一页时会把空页误判成异常。
		lastMinChatID := tailMinChatID
		reachedOldest := false
		for pages < maxPages && cursor > 0 {
			chats, meta, err := fetch(bitfan.ChatsQuery{
				RoomID: room.ID, Cursor: cursor, Exclude: true,
				MaxIndex: 0, SinceIndex: pageSize,
			})
			if err != nil {
				return totalNew, totalOwnerNew, err
			}
			if len(chats) == 0 {
				// 正常回溯会在包含最老消息的那一页命中 MinChatID <= oldest_id 结束。
				// 没到 oldest 却返回空页 = 分页提前断了（或服务端删了旧消息），
				// 不能当成「历史已完整」；报错保留断点，也不会写回填完成标记。
				if oldestChatID > 0 && (lastMinChatID == 0 || lastMinChatID > oldestChatID) {
					return totalNew, totalOwnerNew, fmt.Errorf("聊天室 %s 历史回溯提前返回空页（最小 chat %d > oldest_id %d），保留断点重试",
						room.Name, lastMinChatID, oldestChatID)
				}
				reachedOldest = true
				break
			}
			res, err := s.persistChats(owner, room, chats)
			if err != nil {
				return totalNew, totalOwnerNew, err
			}
			totalNew += res.NewContents
			totalOwnerNew += res.NewOwnerContents
			backPages++
			mergeBounds(res.MinID, res.MaxID)
			if lastMinChatID == 0 || res.MinChatID < lastMinChatID {
				lastMinChatID = res.MinChatID
			}
			s.progressf("\r    聊天室 %s 回溯 content %d → %d · 第 %d 页 · 新增 %d 条",
				shortTitle(room.Name), startCursor, res.MinID, backPages, totalNew)
			if meta != nil && meta.OldestID > 0 {
				oldestChatID = meta.OldestID
			}
			if res.MinID >= cursor {
				return totalNew, totalOwnerNew, fmt.Errorf("聊天室 %s 历史回溯没有推进（content %d），保留断点重试", room.Name, cursor)
			}
			cursor = res.MinID
			// 已经翻到房间最老的一条
			if oldestChatID > 0 && res.MinChatID <= oldestChatID {
				reachedOldest = true
				break
			}
		}
		if pages >= maxPages && cursor > 0 && !reachedOldest {
			s.logf("    [warn] 历史回溯达到页数上限（%d 页），还没到 oldest_id，下次同步继续", maxPages)
		}
		// 只有「因回填触发」且确实翻到头（或房间本身一页翻完）才写标记，首次同步不需要。
		// 中途因页数上限/异常停下的不写，避免把没补完的房间当成已完成。
		if preMin > 0 && reachedOldest {
			markVideoBackfilled(room.ID)
		}
		if ownerOnlyMissing && reachedOldest {
			_ = dal.SetState(ownerOnlyFillKey(room.ID), "0")
		}
	}
	if ownerOnly && syncedMax > 0 {
		// 记下这个房间跳过过普通成员的消息，之后关闭 owner_only 时从 max 向 oldest 完整补一次。
		if err := dal.SetState(ownerOnlyFillKey(room.ID), "1"); err != nil {
			s.logf("    [warn] 写入 owner_only 同步标记失败: %v", err)
		}
	}

	// 更新本地同步范围（服务端翻到的范围，owner_only 下也照常推进）
	room.MinContentID = syncedMin
	room.MaxContentID = syncedMax
	room.SyncedAt = dal.Now()
	if err := dal.SaveChatRoom(room); err != nil {
		return totalNew, totalOwnerNew, err
	}
	return totalNew, totalOwnerNew, nil
}

// ownerOnlyFillKey 是 owner_only 跳过普通成员消息的房间标记（1 = 需要关闭后补全历史）。
func ownerOnlyFillKey(roomID int64) string {
	return fmt.Sprintf("owner_only_skip:%d", roomID)
}

// currentSelfUserID 返回当前登录账号的用户 id（未登录或解析失败时为 0）。
func currentSelfUserID() int64 {
	id, _ := strconv.ParseInt(strings.TrimSpace(config.Sess.UserID), 10, 64)
	return id
}

// isSelfChat 判断一条聊天消息是否是当前登录账号自己发的。
// 优先用接口返回的 own_flag；同时以 user.id == 当前用户 id 兜底（老数据/字段缺失时也能识别）。
func isSelfChat(ch bitfan.Chat) bool {
	if ch.OwnFlag {
		return true
	}
	uid := currentSelfUserID()
	return uid > 0 && ch.User.ID == uid
}

// isSelfChatRow 按本地 chats 记录判断是否本人发言。
func isSelfChatRow(chatID int64) bool {
	var ch dal.Chat
	if err := dal.DB().Select("id", "own_flag", "user_id").Where("id = ?", chatID).Take(&ch).Error; err != nil {
		return false
	}
	if ch.OwnFlag {
		return true
	}
	uid := currentSelfUserID()
	return uid > 0 && ch.UserID == uid
}

// persistChats 把一批消息写入数据库并下载其中的图片。
func (s *Syncer) persistChats(owner *dal.Owner, room *dal.ChatRoom, chats []bitfan.Chat) (chatPersistResult, error) {
	var res chatPersistResult
	if len(chats) == 0 {
		return res, nil
	}

	ownerOnly := config.OwnerOnlyMode()
	// 范围按整页所有消息计算（包含被 owner_only 跳过的普通成员），
	// 供翻页游标与「是否翻到头」判断使用。
	for _, ch := range chats {
		if res.MinChatID == 0 || ch.ID < res.MinChatID {
			res.MinChatID = ch.ID
		}
		if ch.ID > res.MaxChatID {
			res.MaxChatID = ch.ID
		}
		for _, cc := range ch.ChatContents {
			if res.MinID == 0 || cc.ID < res.MinID {
				res.MinID = cc.ID
			}
			if cc.ID > res.MaxID {
				res.MaxID = cc.ID
			}
		}
	}

	rows := make([]dal.Chat, 0, len(chats))
	contents := make([]dal.ChatContent, 0, len(chats))
	ids := make([]int64, 0, len(chats))
	ownerIDs := make([]int64, 0, len(chats))

	for _, ch := range chats {
		if ownerOnly && !ch.OwnerFlag && !isSelfChat(ch) {
			continue
		}
		createdUnix := int64(0)
		if t, err := utils.ParseTime(ch.CreatedAt); err == nil {
			createdUnix = t.Unix()
		}
		rows = append(rows, dal.Chat{
			ID: ch.ID, RoomID: room.ID, OwnerCode: owner.Code,
			UserID: ch.User.ID, Nickname: ch.User.Nickname, ProfileImage: ch.User.ProfileImage,
			Type: ch.Type, OwnerFlag: ch.OwnerFlag, OwnFlag: ch.OwnFlag,
			CreatedAt: ch.CreatedAt, CreatedUnix: createdUnix,
			RawJSON: string(ch.Raw),
		})

		for _, cc := range ch.ChatContents {
			ccUnix := int64(0)
			if t, err := utils.ParseTime(cc.CreatedAt); err == nil {
				ccUnix = t.Unix()
			}
			contents = append(contents, dal.ChatContent{
				ID: cc.ID, ChatID: ch.ID, RoomID: room.ID, OwnerCode: owner.Code,
				Type: cc.Type, Status: cc.Status, Body: cc.Body, Language: cc.Language,
				ImageURL: cc.ImageURL, ThumbnailURL: cc.ThumbnailURL,
				ImageWidth: cc.ImageWidth, ImageHeight: cc.ImageHeight,
				VideoURL: cc.VideoURL, VideoThumbnailURL: cc.VideoThumbnailURL,
				VideoWidth: cc.VideoWidth, VideoHeight: cc.VideoHeight,
				CreatedAt: cc.CreatedAt, CreatedUnix: ccUnix,
				ReactionJSON: string(cc.Reaction), ReplyID: replyID(cc.Reply),
				OwnerFlag: ch.OwnerFlag, RawJSON: string(cc.Raw),
			})
			ids = append(ids, cc.ID)
			if ch.OwnerFlag {
				ownerIDs = append(ownerIDs, cc.ID)
			}
		}
	}

	// 统计哪些是新的
	existing := map[int64]bool{}
	if len(ids) > 0 {
		var found []dal.ChatContent
		if err := dal.DB().Where("id IN ?", ids).Find(&found).Error; err == nil {
			for _, f := range found {
				existing[f.ID] = true
			}
		}
	}
	for _, id := range ids {
		if !existing[id] {
			res.NewContents++
		}
	}
	for _, id := range ownerIDs {
		if !existing[id] {
			res.NewOwnerContents++
		}
	}
	if err := dal.SaveChats(rows, contents); err != nil {
		return res, err
	}

	// 下载图片与视频（owner_only 下只下载 fc 主与本人的消息附件）
	if s.Downloader != nil {
		for _, ch := range chats {
			if ownerOnly && !ch.OwnerFlag && !isSelfChat(ch) {
				continue
			}
			for _, cc := range ch.ChatContents {
				if cc.ImageURL == "" && cc.VideoURL == "" {
					continue
				}
				t, err := utils.ParseTime(cc.CreatedAt)
				if err != nil {
					t = utils.ParseTimeOr(ch.CreatedAt, time.Now())
				}
				if cc.ImageURL != "" {
					req := MediaRequest{
						OwnerCode: owner.Code, OwnerDir: owner.DirName,
						Source: "chat", SourceID: cc.ID, Kind: "image",
						URL: cc.ImageURL, Time: t,
						SubDir:       s.chatImagesSubDir(owner, room),
						OwnerCopy:    ch.OwnerFlag,
						OwnerCopyDir: config.Sync.OwnerImageDir,
					}
					if _, err := s.Downloader.Save(req); err != nil {
						err = s.retryChatMediaExpired(owner, room, req, cc.ID, "image", err)
						if err != nil {
							s.logf("  [warn] 下载聊天图片失败 (content %d): %v", cc.ID, err)
						}
					}
				}
				if cc.VideoURL != "" {
					req := MediaRequest{
						OwnerCode: owner.Code, OwnerDir: owner.DirName,
						Source: "chat", SourceID: cc.ID, Kind: "movie",
						URL: cc.VideoURL, Time: t,
						SubDir:       config.Sync.ChatVideosDir,
						OwnerCopy:    ch.OwnerFlag,
						OwnerCopyDir: config.Sync.OwnerVideoDir,
					}
					if _, err := s.Downloader.Save(req); err != nil {
						err = s.retryChatMediaExpired(owner, room, req, cc.ID, "movie", err)
						if err != nil {
							s.logf("  [warn] 下载聊天视频失败 (content %d): %v", cc.ID, err)
						}
					}
				}
			}
		}
	}
	return res, nil
}

// refreshChatMediaURL 聊天附件（S3 预签名约 900 秒过期）下载报「URL signature expired」后，
// 以该 content 为锚点重取一次同窗口消息，拿到同一附件的新签名地址。取不到返回空串。
func (s *Syncer) refreshChatMediaURL(owner *dal.Owner, room *dal.ChatRoom, contentID int64, kind string) string {
	if s.Client == nil || owner == nil || owner.StockCode == "" || room == nil {
		return ""
	}
	pageSize := config.Sync.ChatPageSize
	chats, _, err := s.Client.Chats(owner.StockCode, bitfan.ChatsQuery{
		RoomID: room.ID, Cursor: contentID, Exclude: false,
		MaxIndex: pageSize, SinceIndex: pageSize,
	})
	if err != nil {
		return ""
	}
	for _, ch := range chats {
		for _, cc := range ch.ChatContents {
			if cc.ID != contentID {
				continue
			}
			if kind == "movie" {
				return cc.VideoURL
			}
			return cc.ImageURL
		}
	}
	return ""
}

// rememberChatMediaURL 把刷新后的附件地址写回 chat_contents，后续导出与新一次重试都用新地址。
func rememberChatMediaURL(contentID int64, kind, fresh string) {
	col := "image_url"
	if kind == "movie" {
		col = "video_url"
	}
	_ = dal.DB().Model(&dal.ChatContent{}).Where("id = ?", contentID).Update(col, fresh).Error
}

// retryChatMediaExpired 只在「签名过期」时换新链接重下一次；其他错误原样返回。
func (s *Syncer) retryChatMediaExpired(owner *dal.Owner, room *dal.ChatRoom, req MediaRequest, contentID int64, kind string, err error) error {
	if !errors.Is(err, bitfan.ErrMediaSignatureExpired) {
		return err
	}
	fresh := s.refreshChatMediaURL(owner, room, contentID, kind)
	if fresh == "" {
		return err
	}
	rememberChatMediaURL(contentID, kind, fresh)
	req.URL = fresh
	if _, err2 := s.Downloader.Save(req); err2 != nil {
		return err2
	}
	return nil
}

// retryFailedChatMedia 重试本房间到期失败的聊天附件（图片/视频）。
//
// 失败记录的 next_try 由 Downloader 指数退避安排（见 mediaRetryDelay）；到点就在同步该房间时补下一次。
// 只在本房间内重试（按 content_id 关联），每轮最多 10 条；成功一条不逐条提示，末尾给一行汇总。
func (s *Syncer) retryFailedChatMedia(owner *dal.Owner, room *dal.ChatRoom) {
	if s.Downloader == nil || !s.Downloader.Enabled {
		return
	}
	rows, err := dal.FailedChatMediaDue(room.ID, dal.Now(), 10)
	if err != nil || len(rows) == 0 {
		return
	}
	fixed := 0
	for _, m := range rows {
		var cc dal.ChatContent
		if err := dal.DB().Where("id = ?", m.SourceID).Take(&cc).Error; err != nil {
			continue
		}
		if config.OwnerOnlyMode() && !cc.OwnerFlag && !isSelfChatRow(cc.ChatID) {
			continue
		}
		t := utils.ParseTimeOr(cc.CreatedAt, time.Now())
		kind := "image"
		req := MediaRequest{
			OwnerCode: owner.Code, OwnerDir: owner.DirName,
			Source: "chat", SourceID: cc.ID, Kind: kind,
			URL: cc.ImageURL, Time: t, SubDir: m.SubDir,
			OwnerCopy: cc.OwnerFlag, OwnerCopyDir: config.Sync.OwnerImageDir,
		}
		if m.Kind == "movie" {
			kind = "movie"
			req.Kind = kind
			req.URL = cc.VideoURL
			req.OwnerCopyDir = config.Sync.OwnerVideoDir
		}
		if strings.TrimSpace(req.URL) == "" {
			continue
		}
		if _, err := s.Downloader.Save(req); err != nil {
			err = s.retryChatMediaExpired(owner, room, req, cc.ID, kind, err)
			if err != nil {
				continue
			}
		}
		fixed++
	}
	if fixed > 0 {
		s.logf("    补下之前失败的聊天媒体 %d 条", fixed)
	}
}

// needVideoBackfill 判断该房间是否需要为历史视频记录补齐 video_url。
//
// 早期版本的 raw_json 是用结构体重新序列化生成的，丢掉了 video_url 等字段，
// 所以库里 type=ChatVideo 的旧记录可能没有地址（AutoMigrate 加的列默认是 NULL）。
// 发现缺失就全量回溯一次补齐；补齐后写入标记，不会重复全量拉取。
func (s *Syncer) needVideoBackfill(roomID int64) bool {
	key := fmt.Sprintf("video_backfill:%d", roomID)
	if v, ok, err := dal.GetState(key); err == nil && ok && v == "1" {
		return false
	}
	var n int64
	if err := dal.DB().Model(&dal.ChatContent{}).
		Where("room_id = ? AND type = ? AND (video_url IS NULL OR video_url = '')", roomID, "ChatVideo").
		Count(&n).Error; err != nil {
		return false
	}
	return n > 0
}

// markVideoBackfilled 记录该房间已完成视频地址回填。
func markVideoBackfilled(roomID int64) {
	_ = dal.SetState(fmt.Sprintf("video_backfill:%d", roomID), "1")
}

func contentMinID(chats []bitfan.Chat) int64 {
	var min int64
	for _, ch := range chats {
		for _, cc := range ch.ChatContents {
			if min == 0 || cc.ID < min {
				min = cc.ID
			}
		}
	}
	return min
}

func replyID(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var r struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0
	}
	return r.ID
}

// chatImagesSubDir 返回聊天图片的存放子目录（相对 fc 目录）。
func (s *Syncer) chatImagesSubDir(owner *dal.Owner, room *dal.ChatRoom) string {
	if config.Sync.ChatImagesScope == "room" {
		return filepath.ToSlash(filepath.Join("chatrooms", room.DirName, "images"))
	}
	return "chat_images"
}

// roomSubDir 返回聊天室记录目录（相对 fc 目录）。
func (s *Syncer) roomSubDir(room *dal.ChatRoom) string {
	return filepath.ToSlash(filepath.Join("chatrooms", room.DirName))
}

// backfillOwnerImages 扫描本地记录，补齐 fc 主（owner_flag=true）图片与视频的额外副本。
//
// 增量同步不会重复遇到旧消息，所以单独做一次回填，保证 owner_images / owner_videos 始终完整。
func (s *Syncer) backfillOwnerImages(owner *dal.Owner, room *dal.ChatRoom) {
	if s.Downloader == nil {
		return
	}
	var contents []dal.ChatContent
	if err := dal.DB().
		Where("room_id = ? AND owner_flag = ? AND (image_url <> '' OR video_url <> '')", room.ID, true).
		Order("id asc").
		Find(&contents).Error; err != nil {
		s.logf("    [warn] 读取 fc 主媒体记录失败: %v", err)
		return
	}
	if len(contents) == 0 {
		return
	}
	subDir := s.chatImagesSubDir(owner, room)
	for _, cc := range contents {
		t := utils.ParseTimeOr(cc.CreatedAt, time.Now())
		if cc.ImageURL != "" {
			req := MediaRequest{
				OwnerCode: owner.Code, OwnerDir: owner.DirName,
				Source: "chat", SourceID: cc.ID, Kind: "image",
				URL: cc.ImageURL, Time: t,
				SubDir: subDir, OwnerCopy: true,
				OwnerCopyDir: config.Sync.OwnerImageDir,
			}
			if _, err := s.Downloader.Save(req); err != nil {
				s.logf("    [warn] 补齐 fc 主图片失败 (content %d): %v", cc.ID, err)
			}
		}
		if cc.VideoURL != "" {
			req := MediaRequest{
				OwnerCode: owner.Code, OwnerDir: owner.DirName,
				Source: "chat", SourceID: cc.ID, Kind: "movie",
				URL: cc.VideoURL, Time: t,
				SubDir: config.Sync.ChatVideosDir, OwnerCopy: true,
				OwnerCopyDir: config.Sync.OwnerVideoDir,
			}
			if _, err := s.Downloader.Save(req); err != nil {
				s.logf("    [warn] 补齐 fc 主视频失败 (content %d): %v", cc.ID, err)
			}
		}
	}
}
