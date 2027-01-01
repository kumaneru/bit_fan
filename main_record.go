package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/service"
	"bit_fan/utils"
)

// onAirTarget 是一场正在直播的直播及其所属站点。
type onAirTarget struct {
	B         *bitfan.Broadcasting
	OwnerCode string
	Subdomain string
	OwnerName string
	OwnerDir  string
}

// findOnAirTargets 找出当前所有正在直播的站点（需要数据库已初始化）。
func findOnAirTargets(gf globalFlags) ([]onAirTarget, error) {
	client := newClient(gf)
	if err := client.EnsureAuth(); err != nil {
		return nil, err
	}
	owners, err := client.AllFollows()
	if err != nil {
		return nil, fmt.Errorf("获取关注列表失败: %v", err)
	}
	var out []onAirTarget
	for _, fo := range owners {
		if !fo.NowOnAirFlag {
			continue
		}
		base, err := client.BaseOwner(fo.Code)
		if err != nil || base.Fanclub == nil || base.Fanclub.SubdomainName == "" {
			continue
		}
		sub := base.Fanclub.SubdomainName
		b, err := client.NowOnAirDetail(sub)
		if err != nil || b == nil || !b.OnAir() {
			continue
		}
		t := onAirTarget{
			B: b, OwnerCode: fo.Code, Subdomain: sub,
			OwnerName: fo.Name,
			OwnerDir:  utils.SanitizeName(fo.Name),
		}
		if row, err := dal.GetOwner(fo.Code); err == nil && row.DirName != "" {
			t.OwnerDir = row.DirName
			if row.Name != "" {
				t.OwnerName = row.Name
			}
		}
		out = append(out, t)
	}
	return out, nil
}

// describeTarget 生成一句直播说明。
func describeTarget(t onAirTarget) string {
	title := strings.TrimSpace(t.B.Title)
	if title == "" {
		title = "（无标题）"
	}
	return fmt.Sprintf("%s · %s", t.OwnerName, title)
}

// recordTarget 录制一场直播。
func recordTarget(ctx context.Context, gf globalFlags, t onAirTarget, directOnly bool, browserPath string, replayWait time.Duration, keepRecording bool) (*service.RecordOutcome, error) {
	client := newClient(gf)
	if err := client.EnsureAuth(); err != nil {
		return nil, err
	}
	fmt.Printf("\n开始录制：%s\n", describeTarget(t))
	if !t.B.Authorized {
		fmt.Println("[warn] 当前账号未授权这场直播，可能录不到内容")
	}
	// 录制期间有新评论或录制结束时刷新该场直播页面（评论页 / 列表页的汇总）。
	refresh := func() {
		if err := service.RefreshLivePage(t.OwnerCode, config.MediaRoot(), func(format string, args ...any) {
			fmt.Printf(format+"\n", args...)
		}); err != nil {
			fmt.Printf("[warn] 刷新直播页面失败: %v\n", err)
		}
	}
	defer refresh()
	return service.RecordLive(ctx, service.RecordOptions{
		Client:        client,
		Broadcasting:  t.B,
		OwnerCode:     t.OwnerCode,
		Subdomain:     t.Subdomain,
		Root:          config.MediaRoot(),
		OwnerDir:      t.OwnerDir,
		DirectOnly:    directOnly,
		BrowserPath:   browserPath,
		ReplayWait:    replayWait,
		KeepRecording: keepRecording,
		OnComments:    refresh,
		Log:           func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	})
}

// printRecordOutcome 展示录制结果。
func printRecordOutcome(o *service.RecordOutcome) {
	fmt.Printf("录制完成：%s\n", o.Path)
	fmt.Printf("  方式: %s  大小: %.2f MB\n", o.Method, float64(o.Bytes)/(1<<20))
}

// ---------------------------------------------------------------------------
// record 命令
// ---------------------------------------------------------------------------

func cmdRecord(args []string, gf globalFlags) error {
	fs := flag.NewFlagSet("record", flag.ContinueOnError)
	direct := fs.Bool("direct", false, "只用不依赖浏览器的方式（回放直链），失败即报错")
	browser := fs.String("browser", "", "指定浏览器可执行文件路径（默认自动查找 Edge / Chrome）")
	maxDur := fs.Duration("max-duration", 0, "最多录多久后自动停止，例如 30s / 2m（默认录到下播或 Ctrl+C）")
	replayWait := fs.Duration("replay-wait", 0, "下播后等待站点生成回放的最长时间（默认 15m）")
	keepRec := fs.Bool("keep-recording", false, "补抓到完整回放后仍保留直播期间的录制文件（默认回放到手就删录制）")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("record 不接受多余参数：%s", strings.Join(fs.Args(), " "))
	}

	if err := ensureSession(gf); err != nil {
		return err
	}
	if err := initDB(); err != nil {
		return err
	}
	defer dal.Close()

	targets, err := findOnAirTargets(gf)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		fmt.Println("当前没有正在直播的直播。")
		fmt.Println("提示: 下播后如果站点提供回放，先用同步刷新详情，再用 bit_fan replay --list 查看、bit_fan replay ID/--all 补下载。")
		return nil
	}
	if !*direct {
		if strings.TrimSpace(*browser) != "" {
			gf.browser = strings.TrimSpace(*browser)
		}
		gf.browser = ensureBrowser(gf)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if *maxDur > 0 {
		var stopTimer context.CancelFunc
		ctx, stopTimer = context.WithTimeout(ctx, *maxDur)
		defer stopTimer()
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	go func() {
		<-stop
		fmt.Println("\n收到退出信号，正在停止录制 ...")
		cancel()
	}()

	var failed int
	for _, t := range targets {
		outcome, err := recordTarget(ctx, gf, t, *direct, gf.browser, *replayWait, *keepRec)
		if err != nil {
			failed++
			fmt.Println("[warn] 录制失败:", err)
			continue
		}
		printRecordOutcome(outcome)
	}
	if failed > 0 && failed == len(targets) {
		return errors.New("所有直播都录制失败")
	}
	return nil
}

// ---------------------------------------------------------------------------
// 单次同步后的录制询问
// ---------------------------------------------------------------------------

// offerRecord 单次抓取模式下检测到直播时询问是否录制。
func offerRecord(gf globalFlags) {
	if gf.noRecord {
		return
	}
	targets, err := findOnAirTargets(gf)
	if err != nil || len(targets) == 0 {
		return
	}
	fmt.Println()
	for _, t := range targets {
		fmt.Printf("检测到正在直播：%s\n", describeTarget(t))
	}
	if !stdinIsConsole() {
		fmt.Println("当前不是交互环境，已跳过录制（可用 bit_fan record 手动录制）。")
		return
	}
	gf.browser = ensureBrowser(gf)
	ans, err := readLine("是否录制这场直播？(y/n): ")
	if err != nil {
		return
	}
	switch strings.ToLower(ans) {
	case "y", "yes":
	default:
		fmt.Println("已跳过录制。")
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	go func() {
		<-stop
		fmt.Println("\n收到退出信号，正在停止录制 ...")
		cancel()
	}()

	for _, t := range targets {
		outcome, err := recordTarget(ctx, gf, t, false, gf.browser, 0, false)
		if err != nil {
			fmt.Println("[warn] 录制失败:", err)
			continue
		}
		printRecordOutcome(outcome)
	}
}

// ---------------------------------------------------------------------------
// 保活监控下的自动录制
// ---------------------------------------------------------------------------

// autoRecorder 负责保活监控期间的开播自动录制。
type autoRecorder struct {
	gf      globalFlags
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	running map[int64]bool
	wg      sync.WaitGroup
}

func newAutoRecorder(gf globalFlags) *autoRecorder {
	ctx, cancel := context.WithCancel(context.Background())
	return &autoRecorder{gf: gf, ctx: ctx, cancel: cancel, running: map[int64]bool{}}
}

// Close 通知所有录制停止（ctx 取消）。
func (a *autoRecorder) Close() { a.cancel() }

// Wait 等正在进行的录制收尾（取空页面队列、补写 WebM 头等），超时返回 false。
func (a *autoRecorder) Wait(timeout time.Duration) bool {
	done := make(chan struct{})
	go func() {
		a.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// Watch 额外开一个轻量轮询（默认 5 秒，由 live 的 --poll 控制），
// 不必等同步间隔就能发现开播，尽量缩短「开播 → 开始录制」之间漏掉的时间
// （Agora 直播流不能回溯，漏掉的部分只能靠下播后的回放补）。
//
// 注意：这个间隔与 --interval（同步间隔，默认 3m）完全无关。
func (a *autoRecorder) Watch(every time.Duration) {
	if a.gf.noRecord {
		return
	}
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-a.ctx.Done():
				return
			case <-ticker.C:
				a.Tick()
			}
		}
	}()
}

// Tick 每轮同步后调用：发现新开播的直播就自动开始录制。
func (a *autoRecorder) Tick() {
	if a.gf.noRecord {
		return
	}
	targets, err := findOnAirTargets(a.gf)
	if err != nil {
		return
	}
	for _, t := range targets {
		a.mu.Lock()
		if a.running[t.B.ID] {
			a.mu.Unlock()
			continue
		}
		a.running[t.B.ID] = true
		a.wg.Add(1)
		a.mu.Unlock()
		go func(t onAirTarget) {
			defer a.wg.Done()
			defer func() {
				a.mu.Lock()
				a.running[t.B.ID] = false
				a.mu.Unlock()
			}()
			outcome, err := recordTarget(a.ctx, a.gf, t, false, a.gf.browser, 0, false)
			if err != nil {
				if a.ctx.Err() == nil {
					fmt.Printf("[warn] 直播录制失败（%s）: %v\n", describeTarget(t), err)
				}
				return
			}
			printRecordOutcome(outcome)
		}(t)
	}
}
