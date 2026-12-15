package service

import (
	"os"
	"strings"

	"gorm.io/gorm"

	"bit_fan/dal"
)

// CleanResult 是一次清理非 fc 主聊天记录的统计。
type CleanResult struct {
	Chats         int64
	Contents      int64
	Media         int64
	RemovedFiles  int
	FileErrors    int
	MissingFiles  int
	FirstFileFail string
}

// CountNonOwnerChats 统计本地已有的非 fc 主聊天记录（消息 / 消息内容 / 媒体记录）。
func CountNonOwnerChats() (chats, contents, media int64, err error) {
	db := dal.DB()
	if err = db.Model(&dal.Chat{}).Where("owner_flag = ?", false).Count(&chats).Error; err != nil {
		return 0, 0, 0, err
	}
	if err = db.Model(&dal.ChatContent{}).Where("owner_flag = ?", false).Count(&contents).Error; err != nil {
		return 0, 0, 0, err
	}
	if err = db.Model(&dal.Media{}).
		Where("source = ? AND source_id IN (SELECT id FROM chat_contents WHERE owner_flag = ?)", "chat", false).
		Count(&media).Error; err != nil {
		return 0, 0, 0, err
	}
	return chats, contents, media, nil
}

// CleanNonOwnerChats 删除本地已有的非 fc 主聊天记录：
//   - owner_flag=false 的 chats / chat_contents；
//   - 这些消息对应的聊天媒体记录（source=chat），以及它们已经下载到本地的主文件 / owner 副本。
//
// 只删本地数据，不会触碰記事、直播评论等其他表；数据库删除在事务里完成，
// 文件在事务提交后删除（个别文件删不掉会记入 FileErrors，下次可手动处理）。
func CleanNonOwnerChats(logf func(format string, args ...any)) (CleanResult, error) {
	var res CleanResult
	var medias []dal.Media

	err := dal.DB().Transaction(func(tx *gorm.DB) error {
		sub := "source = ? AND source_id IN (SELECT id FROM chat_contents WHERE owner_flag = ?)"
		if err := tx.Where(sub, "chat", false).Find(&medias).Error; err != nil {
			return err
		}
		r := tx.Where(sub, "chat", false).Delete(&dal.Media{})
		if r.Error != nil {
			return r.Error
		}
		res.Media = r.RowsAffected
		if r = tx.Where("owner_flag = ?", false).Delete(&dal.ChatContent{}); r.Error != nil {
			return r.Error
		}
		res.Contents = r.RowsAffected
		if r = tx.Where("owner_flag = ?", false).Delete(&dal.Chat{}); r.Error != nil {
			return r.Error
		}
		res.Chats = r.RowsAffected
		return nil
	})
	if err != nil {
		return CleanResult{}, err
	}

	// 删除本地文件：同一路径只删一次（例如 owner 副本万一与主文件同路径）。
	seen := map[string]bool{}
	var paths []string
	for _, m := range medias {
		for _, p := range []string{m.LocalPath, m.OwnerCopyPath} {
			p = strings.TrimSpace(p)
			if p == "" || seen[p] {
				continue
			}
			seen[p] = true
			paths = append(paths, p)
		}
	}
	for _, p := range paths {
		if err := os.Remove(p); err != nil {
			if os.IsNotExist(err) {
				res.MissingFiles++
				continue
			}
			res.FileErrors++
			if res.FirstFileFail == "" {
				res.FirstFileFail = p
			}
			if logf != nil {
				logf("  [warn] 删除聊天媒体文件失败 %s: %v", p, err)
			}
			continue
		}
		res.RemovedFiles++
	}
	return res, nil
}

// RefreshChatPages 重新生成所有站点的聊天室页面与索引页（清理本地聊天记录后刷新用）。
func RefreshChatPages(root string, logf func(format string, args ...any)) error {
	dl := &Downloader{Root: root}
	s := &Syncer{Downloader: dl, Log: logf}
	owners, err := dal.AllOwners()
	if err != nil {
		return err
	}
	for i := range owners {
		owner := &owners[i]
		rooms, err := dal.ListRooms(owner.Code)
		if err != nil {
			if logf != nil {
				logf("  [warn] 读取 %s 聊天室失败: %v", owner.Name, err)
			}
			continue
		}
		for j := range rooms {
			if err := s.exportRoomView(owner, &rooms[j]); err != nil && logf != nil {
				logf("  [warn] 刷新聊天室 %s 页面失败: %v", rooms[j].Name, err)
			}
		}
		if err := s.exportOwnerIndex(owner); err != nil && logf != nil {
			logf("  [warn] 刷新 %s 聊天室列表页失败: %v", owner.Name, err)
		}
	}
	return s.exportRootIndex()
}
