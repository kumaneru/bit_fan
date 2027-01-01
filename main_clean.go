package main

import (
	"errors"
	"fmt"
	"strings"

	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/service"
)

// ownerOnlySeenKey 记录程序观察到的 owner_only 配置状态，用于在 false → true 时只询问一次
// 是否清理本地已有的其他成员记录（保留 fc 主与本人；值 "0" = 关闭， "1" = 开启且已询问/无需询问）。
const ownerOnlySeenKey = "owner_only_seen"

// cleanupStdinIsConsole 可在测试里替换，用于模拟控制台交互；
// 运行时默认与 stdinIsConsole 一致。
var cleanupStdinIsConsole = stdinIsConsole

func yesNo(ans string) bool {
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "y", "yes":
		return true
	default:
		return false
	}
}

func printNonOwnerCounts(chats, contents, media int64) {
	fmt.Printf("  其他成员消息: %d 条\n", chats)
	fmt.Printf("  其他成员消息内容: %d 条\n", contents)
	fmt.Printf("  对应聊天媒体记录: %d 条（含已下载的图片/视频文件）\n", media)
}

func reportCleanResult(res service.CleanResult) {
	fmt.Printf("已清理：消息 %d 条 / 消息内容 %d 条 / 媒体记录 %d 条 / 本地文件 %d 个",
		res.Chats, res.Contents, res.Media, res.RemovedFiles)
	if res.MissingFiles > 0 {
		fmt.Printf("（另有 %d 个文件本来就不存在）", res.MissingFiles)
	}
	if res.FileErrors > 0 {
		fmt.Printf("；%d 个文件删除失败（首个: %s）", res.FileErrors, res.FirstFileFail)
	}
	fmt.Println()
}

func markOwnerOnlySeen() {
	state := "0"
	if config.Conf.OwnerOnly {
		state = "1"
	}
	_ = dal.SetState(ownerOnlySeenKey, state)
}

// maybeOfferOwnerOnlyCleanup 在持久配置 owner_only 从关闭变为开启后，
// 首次进入同步流程时询问一次是否清理已有的其他成员聊天记录（保留 fc 主与本人）。
// 询问后无论选是/否都记为已处理（不再重复询问）；非交互运行不询问也不标记，下次再问。
func maybeOfferOwnerOnlyCleanup() {
	if !config.Conf.OwnerOnly {
		_ = dal.SetState(ownerOnlySeenKey, "0")
		return
	}
	// 本轮用 --no-owner-only 临时关闭时不要提示清理（与本次选择矛盾）。
	if !config.OwnerOnlyMode() {
		return
	}
	if v, ok, err := dal.GetState(ownerOnlySeenKey); err == nil && ok && v == "1" {
		return
	}
	chats, contents, media, err := service.CountNonOwnerChats()
	if err != nil {
		fmt.Printf("[warn] 检查已有其他成员聊天记录失败: %v\n", err)
		return
	}
	if chats == 0 && contents == 0 && media == 0 {
		markOwnerOnlySeen()
		return
	}
	if !cleanupStdinIsConsole() {
		fmt.Printf("[提示] owner_only 已开启，本地仍有其他成员聊天记录（消息 %d / 内容 %d / 媒体 %d，不含 fc 主与本人）；当前非交互运行未清理，可在终端运行 bit_fan --clean-non-owner 清理。\n",
			chats, contents, media)
		return
	}

	fmt.Println()
	fmt.Println("检测到 config.yaml 的 owner_only 已从关闭改为开启，本地已有其他成员聊天记录（不含 fc 主与本人）：")
	printNonOwnerCounts(chats, contents, media)
	ans, err := readLine("是否清理这些记录及对应的本地图片/视频？清理后不可恢复 (y/N): ")
	if err != nil {
		fmt.Println("未能读取回答，本次未清理；之后可用 bit_fan --clean-non-owner 手动清理。")
		return
	}
	if !yesNo(ans) {
		fmt.Println("已保留这些记录（之后可用 bit_fan --clean-non-owner 手动清理）。")
		markOwnerOnlySeen()
		return
	}
	if err := runNonOwnerCleanup(); err != nil {
		fmt.Printf("[warn] 清理失败: %v（下次同步会再次询问）\n", err)
		return
	}
	markOwnerOnlySeen()
}

// runNonOwnerCleanup 执行清理并刷新聊天室页面。
func runNonOwnerCleanup() error {
	res, err := service.CleanNonOwnerChats(func(format string, args ...any) {
		fmt.Printf(format+"\n", args...)
	})
	if err != nil {
		return err
	}
	if res.Chats == 0 && res.Contents == 0 && res.Media == 0 && res.RemovedFiles == 0 {
		fmt.Println("没有需要清理的其他成员聊天记录。")
		return nil
	}
	reportCleanResult(res)
	if err := service.RefreshChatPages(config.MediaRoot(), func(format string, args ...any) {
		fmt.Printf(format+"\n", args...)
	}); err != nil {
		fmt.Printf("[warn] 清理完成，但刷新聊天页面失败: %v\n", err)
	} else {
		fmt.Println("聊天室页面已刷新。")
	}
	return nil
}

// cmdCleanNonOwner 是手动清理入口（bit_fan --clean-non-owner），执行前确认一次。
func cmdCleanNonOwner(gf globalFlags) error {
	chats, contents, media, err := service.CountNonOwnerChats()
	if err != nil {
		return fmt.Errorf("统计其他成员聊天记录失败: %v", err)
	}
	if chats == 0 && contents == 0 && media == 0 {
		fmt.Println("没有需要清理的其他成员聊天记录。")
		markOwnerOnlySeen()
		return nil
	}
	fmt.Println("本地已有的其他成员聊天记录（不含 fc 主与本人）：")
	printNonOwnerCounts(chats, contents, media)
	if !cleanupStdinIsConsole() {
		return errors.New("清理需要交互确认（标准输入不是控制台）")
	}
	ans, err := readLine("确认删除这些记录及对应的本地图片/视频？此操作不可恢复 (y/N): ")
	if err != nil {
		return err
	}
	if !yesNo(ans) {
		fmt.Println("已取消，未删除任何数据。")
		markOwnerOnlySeen()
		return nil
	}
	if err := runNonOwnerCleanup(); err != nil {
		return fmt.Errorf("清理失败: %v", err)
	}
	markOwnerOnlySeen()
	return nil
}
