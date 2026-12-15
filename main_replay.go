package main

import (
	"bit_fan/dal"
	"bit_fan/service"
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
)

func cmdReplay(args []string, gf globalFlags) error {
	if len(args) != 1 {
		return fmt.Errorf("用法: bit_fan replay ID | --all | --list")
	}
	mode := args[0]
	id, e := strconv.ParseInt(mode, 10, 64)
	if mode != "--all" && mode != "--list" && (e != nil || id <= 0) {
		return fmt.Errorf("请输入有效的场次编号")
	}
	if e = initDB(); e != nil {
		return e
	}
	defer dal.Close()
	rows, e := dal.ListBroadcastings("")
	if e != nil {
		return e
	}
	if mode == "--list" {
		for _, r := range rows {
			state := "未下载"
			if service.ReplaySaved(&r) {
				state = "已保存"
			}
			fmt.Printf("%d  %s  %s  %s  %s\n", r.ID, r.Status, r.ArchiveStatus, state, r.Title)
		}
		return nil
	}
	if e = ensureSession(gf); e != nil {
		return e
	}
	client := newClient(gf)
	if e = client.EnsureAuth(); e != nil {
		return e
	}
	dl, e := newDownloader(client)
	if e != nil {
		return e
	}
	s := &service.Syncer{Client: client, Downloader: dl}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	changed := map[string]*dal.Owner{}
	found, failed := 0, 0
	for i := range rows {
		r := &rows[i]
		if id > 0 && id != r.ID {
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		found++
		if service.ReplaySaved(r) {
			fmt.Printf("%d 已保存 %s\n", r.ID, r.ReplayPath)
			continue
		}
		owner, err := dal.GetOwner(r.OwnerCode)
		if err != nil || owner == nil {
			failed++
			fmt.Printf("%d 找不到频道，请先同步\n", r.ID)
			continue
		}
		ok, err := s.DownloadReplay(ctx, r, owner)
		if err != nil {
			failed++
			fmt.Printf("%d 下载失败: %v\n", r.ID, err)
			continue
		}
		if !ok {
			fmt.Printf("%d 暂无可观看的回放\n", r.ID)
			if id > 0 {
				failed++
			}
			continue
		}
		changed[owner.Code] = owner
	}
	for _, o := range changed {
		if err := s.ExportLive(o); err != nil {
			fmt.Printf("导出页面失败: %v\n", err)
		}
	}
	if found == 0 {
		return fmt.Errorf("本地没有对应场次，请先同步")
	}
	fmt.Printf("新增回放 %d 场\n", dl.Stats.Downloaded)
	if failed > 0 {
		return fmt.Errorf("%d 场未完成", failed)
	}
	return nil
}
