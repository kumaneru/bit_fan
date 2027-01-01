// bit_fan：bitfan.id 的离线同步工具。
//
// 一次登录（账号密码）之后，登录态保存在 session.json 里长期复用：
//   - _bitfan_session 是长期凭证（每次请求自动续 7 天）；
//   - jwt 是 API 鉴权凭证（1 小时），程序会自动用会话 cookie 换新；
//   - 会话彻底失效时，若 config.yaml 里有账号密码会自动重新登录。
//
// 用法见 bit_fan help。
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"bit_fan/bitfan"
	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/service"
	"bit_fan/utils"
)

func main() {
	// 不带任何参数 = 直接双击 exe：跑一次全量同步并停在结果界面。
	interactive := len(os.Args) <= 1
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "错误:", err)
		if interactive {
			waitAnyKey()
		}
		os.Exit(1)
	}
	if interactive {
		waitAnyKey()
	}
}

type globalFlags struct {
	configPath string
	proxy      string
	mediaDir   string
	debug      bool
	// live 为 nil 表示不覆盖 config.yaml 的 live；非 nil 时本次运行覆盖。
	live *bool
	// ownerOnly 为 nil 表示不覆盖 config.yaml 的 owner_only；非 nil 时本次运行覆盖。
	ownerOnly *bool
	// interval 只在保活监控时生效，0 表示用默认值。
	interval time.Duration
	// noRecord 关闭自动录制（保活监控时不再自动录开播）。
	noRecord bool
	// browser 指定录制用的浏览器可执行文件（默认自动查找 Edge / Chrome）。
	browser string
	// chats 表示只管理聊天室拉取设置：不抓取内容，列出表格并交互切换。
	chats bool
	// cleanNonOwner 表示清理本地已有的其他成员聊天记录与对应媒体（保留 fc 主与本人）。
	cleanNonOwner bool
	// save 表示把本次的 --live / --no-live 写回 config.yaml，之后不带参数启动也照它来。
	save bool
}

func run(args []string) error {
	gf := globalFlags{}
	// 全局参数写在子命令之前
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch args[0] {
		case "--config":
			if len(args) < 2 {
				return errors.New("--config 需要参数")
			}
			gf.configPath = args[1]
			args = args[2:]
		case "--proxy":
			if len(args) < 2 {
				return errors.New("--proxy 需要参数")
			}
			gf.proxy = args[1]
			args = args[2:]
		case "--media-dir":
			if len(args) < 2 {
				return errors.New("--media-dir 需要参数")
			}
			gf.mediaDir = args[1]
			args = args[2:]
		case "--debug":
			gf.debug = true
			args = args[1:]
		case "--interval", "-interval":
			if len(args) < 2 {
				return errors.New("--interval 需要参数，例如 1m / 30s")
			}
			d, err := time.ParseDuration(args[1])
			if err != nil {
				return fmt.Errorf("--interval 无法解析 %q: %v", args[1], err)
			}
			gf.interval = d
			args = args[2:]
		case "--live", "-live":
			v := true
			gf.live = &v
			args = args[1:]
		case "--no-live", "-no-live":
			v := false
			gf.live = &v
			args = args[1:]
		case "--owner-only", "-owner-only":
			v := true
			gf.ownerOnly = &v
			args = args[1:]
		case "--no-owner-only", "-no-owner-only":
			v := false
			gf.ownerOnly = &v
			args = args[1:]
		case "--no-record", "-no-record":
			gf.noRecord = true
			args = args[1:]
		case "--save", "-save":
			gf.save = true
			args = args[1:]
		case "--set-groupchats", "-set-groupchats":
			gf.chats = true
			args = args[1:]
		case "--clean-non-owner", "-clean-non-owner":
			gf.cleanNonOwner = true
			args = args[1:]
		case "--browser":
			if len(args) < 2 {
				return errors.New("--browser 需要参数（浏览器可执行文件路径）")
			}
			gf.browser = args[1]
			args = args[2:]
		case "-h", "--help":
			printUsage()
			return nil
		default:
			return fmt.Errorf("未知全局参数: %s（用 bit_fan help 查看用法）", args[0])
		}
	}

	if err := bootstrap(gf); err != nil {
		return err
	}

	// 第一次运行（config.yaml 刚生成）：先问代理，登录与同步都要用到。
	if (len(args) == 0 || (len(args) > 0 && args[0] != "help" && args[0] != "logout")) && !gf.cleanNonOwner {
		firstRunProxy(gf)
	}

	// --save：把本次的 --live / --no-live 或 --owner-only / --no-owner-only 写进 config.yaml
	// （默认只是本次生效，不写回）。
	if gf.save {
		if gf.live == nil && gf.ownerOnly == nil {
			return errors.New("--save 需要配合 --live/--no-live 或 --owner-only/--no-owner-only 使用（把本次选择写进 config.yaml）")
		}
		var saved []string
		if gf.live != nil {
			config.Conf.Live = *gf.live
			saved = append(saved, fmt.Sprintf("live: %v", *gf.live))
		}
		if gf.ownerOnly != nil {
			config.Conf.OwnerOnly = *gf.ownerOnly
			saved = append(saved, fmt.Sprintf("owner_only: %v", *gf.ownerOnly))
		}
		if err := config.Save(); err != nil {
			return fmt.Errorf("写回 config.yaml 失败: %v", err)
		}
		fmt.Printf("已写入 %s：%s（之后不带参数启动也按它来）\n", config.ConfigPath, strings.Join(saved, "，"))
	} else {
		// 明确提示：这些开关只是本次的，不写回 config.yaml。
		if gf.live != nil {
			what := "保活监控"
			if !*gf.live {
				what = "只同步一次"
			}
			fmt.Printf("提示: 本次按%s运行（--live/--no-live 只在本次生效，不写回 config.yaml；要长期如此请加 --save）\n", what)
		}
		if gf.ownerOnly != nil {
			what := "只保存 fc 主与本人发言及媒体"
			if !*gf.ownerOnly {
				what = "保存全部成员发言与媒体"
			}
			fmt.Printf("提示: 本次%s运行（--owner-only/--no-owner-only 只在本次生效，不写回 config.yaml；要长期如此请加 --save）\n", what)
		}
	}

	// --clean-non-owner：清理本地已有的其他成员聊天记录（保留 fc 主与本人；纯本地操作，不需要登录）。
	if gf.cleanNonOwner {
		if err := initDB(); err != nil {
			return err
		}
		defer dal.Close()
		return cmdCleanNonOwner(gf)
	}

	// --interval 只有保活监控才用得上；非保活路径直接报错，免得被静默忽略。
	livePath := (len(args) == 0 && config.LiveMode()) || (len(args) > 0 && args[0] == "live")
	if gf.interval > 0 && !livePath {
		return errors.New("--interval 只在保活监控时有效（bit_fan live / --live / config.yaml 的 live: true）")
	}

	// --set-groupchats：只管理聊天室拉取设置，不做任何抓取。
	if gf.chats {
		if err := ensureSession(gf); err != nil {
			return err
		}
		return cmdChatRooms(gf)
	}

	// 不带子命令（= 双击 exe）：按 config.yaml 的 live（可被 --live / --no-live 覆盖）
	// 决定只同步一次还是进入保活监控。
	if len(args) == 0 {
		if err := ensureSession(gf); err != nil {
			return err
		}
		if config.LiveMode() {
			return cmdLive(nil, gf)
		}
		return runSync(gf)
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "login":
		return cmdLogin(rest, gf)
	case "status":
		return cmdStatus(rest, gf)
	case "search":
		return cmdSearch(rest, gf)
	case "logout":
		return cmdLogout()
	case "live":
		if err := ensureSession(gf); err != nil {
			return err
		}
		return cmdLive(rest, gf)
	case "replay":
		return cmdReplay(rest, gf)
	case "record":
		return cmdRecord(rest, gf)
	case "help", "-h", "--help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("未知命令: %s", cmd)
	}
}

// bootstrap 加载配置与会话，并应用命令行覆盖项。
func bootstrap(gf globalFlags) error {
	if gf.configPath == "" && strings.TrimSpace(os.Getenv("BITFAN_HOME")) == "" {
		// 双击 / 快捷方式启动时工作目录可能不是 exe 所在目录：
		// 当前目录没有 config.yaml 而 exe 旁边有，就改用 exe 所在目录。
		if _, err := os.Stat(config.ConfigPath); err != nil {
			if exe, err := os.Executable(); err == nil {
				dir := filepath.Dir(exe)
				if _, err := os.Stat(filepath.Join(dir, "config.yaml")); err == nil {
					config.SetDir(dir)
				}
			}
		}
	}
	if err := config.Load(gf.configPath); err != nil {
		return err
	}
	config.ApplyOverrides(config.Overrides{
		Proxy: gf.proxy, MediaDir: gf.mediaDir, Live: gf.live, OwnerOnly: gf.ownerOnly,
	})
	if err := config.LoadSession(); err != nil {
		return err
	}
	dal.Verbose = gf.debug
	return nil
}

func printUsage() {
	fmt.Println(`bit_fan - bitfan.id 离线同步工具（記事 / 聊天室 / 媒体）

用法:
  bit_fan [全局参数] <命令> [命令参数]

  直接双击 bit_fan.exe（不带参数）= 同步全部站点并显示结果。
  是否进入保活监控由 config.yaml 的 live 决定（默认 false：只同步一次）。
  第一次运行会先询问代理地址（可留空表示直连），没登录时再询问账号密码。

全局参数:
  --config PATH     配置文件路径（默认 ./config.yaml，可用环境变量 BITFAN_HOME 改目录）
  --proxy URL       代理地址，例如 http://127.0.0.1:7897（覆盖 config.yaml）
  --media-dir DIR   媒体根目录（覆盖 config.yaml）
  --debug           打印请求与 SQL 日志
  --live            本次运行强制保活监控（只在本次生效，不写回 config.yaml）
  --no-live         本次运行强制只同步一次（只在本次生效）
  --owner-only      本次只保存 fc 主与本人的聊天发言及图片视频（只在本次生效，不写回）
  --no-owner-only   本次保存全部成员的聊天发言与图片视频（只在本次生效）
  --save            把本次的 --live / --no-live / --owner-only / --no-owner-only 写进 config.yaml，
                    之后不带参数启动（含双击 exe）就按它来
  --interval DUR    保活监控的同步间隔，例如 1m / 30s（默认 3m，仅保活时有效）
  --no-record       关闭自动录制（保活监控时不再自动录开播）
  --browser PATH    指定录制用的浏览器可执行文件（默认自动查找 Edge / Chrome，找到后记录）
  --set-groupchats  只管理聊天室的拉取设置：不抓取任何内容，列出各 FC 的聊天室
                    （[x] = 拉取，[ ] = 不拉取），方向键 + 空格切换，回车保存
  --clean-non-owner 清理本地已有的其他成员聊天记录与对应图片/视频文件（保留 fc 主与本人；确认后执行）

命令:
  login             登录一次（账号密码），登录态写入 session.json 长期复用
  status            查看登录状态、代理、数据库与媒体目录
  search [--room ID] [--limit N] <关键字>
                    离线搜索本地聊天记录（正文 / 昵称，跨聊天室按时间倒序）
  logout            清除本地会话
  live [--interval 3m] [--poll 5s]
                          保活监控：启动后立即跑首轮全量同步（过程实时输出），
                          之后按 --interval 循环同步，同时续期登录态（Ctrl+C 退出）
                          --interval 是「同步间隔」，与开播检测无关；
                          开播检测是独立轮询，默认 5 秒（--poll），检测到开播立即开始录制
  replay ID | --all | --list  补下载指定场次、全部回放或仅查看列表
  record [--direct] [--browser PATH] [--max-duration DUR] [--replay-wait DUR] [--keep-recording]
                          立即录制当前正在直播的直播（同时抓评论与打赏）
                          --direct 只用不依赖浏览器的方式（回放直链），失败即报错
                          --max-duration 默认不限制（录到下播或 Ctrl+C）；--replay-wait 默认 15 分钟
                          --keep-recording 补抓到完整回放后仍保留直播期间的录制

录制说明:
  直播中 · Agora WebRTC 实时流 → 用本机 Edge / Chrome 无头模式录制（自动查找并记录，无需安装依赖）
                                 查找顺序: --browser > 已记录路径（启动时校验）> 常见安装路径 > 注册表
                                 电台场次录音频（m4a），视频场次同时录音视频（webm）
  已下播 · 有回放              → 回放直链直接下载（失败自动重取新签名重试，可断点续传）
                                 视频型回放的 Vimeo 播放页走 yt-dlp + ffmpeg 合并 mp4
  录制文件: <media_dir>/<fc 名>/live/yyyyMMdd_HHmmss_<标题>.<扩展名>
  评论与打赏: 录制期间同步抓取，存库并导出到同一目录的网页

媒体目录结构:
  <media_dir>/
    index.html                   总入口（各 fc 的聊天室与記事）
  <media_dir>/<fc 名>/
    profile/                     头像与封面
    articles/                    記事配图 + 每篇一份 HTML（先看 index.html）
    chatrooms/index.html         该 fc 的聊天室列表
    chatrooms/<聊天室名>/index.html   聊天预览网页（搜索 / 按日期跳转 / 切房间）
    live/index.html              该 fc 的直播列表与评论/打赏
    chat_images/                 聊天记录里的所有图片
    owner_images/                fc 主发的图片（额外一份副本）

文件名格式: yyyyMMdd_HHmmss_<原始文件名>`)
}

// ---------------------------------------------------------------------------
// 基础设施
// ---------------------------------------------------------------------------

func newClient(gf globalFlags) *bitfan.Client {
	c := bitfan.NewClient()
	c.Debug = gf.debug
	return c
}

func initDB() error {
	return dal.Init(config.DatabasePath())
}

func newDownloader(client *bitfan.Client) (*service.Downloader, error) {
	root := config.MediaRoot()
	if err := service.EnsureMediaRoot(root); err != nil {
		return nil, err
	}
	dl := bitfan.NewDownloadClient()
	dl.Debug = client.Debug
	return &service.Downloader{
		Client:  dl,
		Root:    root,
		Enabled: config.Sync.DownloadMedia,
		Log:     func(format string, args ...any) { fmt.Printf(format+"\n", args...) },
	}, nil
}

// stdinReader 全局复用，避免连续读取时丢掉已缓冲的行。
var stdinReader = bufio.NewReader(os.Stdin)

func readLine(prompt string) (string, error) {
	fmt.Print(prompt)
	line, err := stdinReader.ReadString('\n')
	if err != nil && strings.TrimSpace(line) == "" {
		return "", fmt.Errorf("读取输入失败: %v", err)
	}
	return strings.TrimSpace(line), nil
}

// sessionHint 说明登录态的续期规则。
func sessionHint() {
	fmt.Println("登录态已保存到", config.SessionPath)
	fmt.Println("提示: _bitfan_session 有效期 7 天，每次运行都会自动续期到 7 天；")
	fmt.Println("      jwt 约 1 小时，程序会自动换新。只要 7 天内运行过一次就无需重新登录。")
}

// authLost 判断错误是否属于「没有登录态 / 登录态已失效」。
func authLost(err error) bool {
	return errors.Is(err, bitfan.ErrSessionExpired) || errors.Is(err, bitfan.ErrNoSession)
}

// firstRunProxy 第一次运行（config.yaml 刚由程序生成）时询问代理地址并写回配置。
// 允许直接回车留空表示直连，方便境外网络的用户。
// 已经在命令行用 --proxy 或环境变量 BITFAN_PROXY 指定代理时不打扰；
// 非交互环境（管道 / 脚本）读不到输入时直接跳过。
func firstRunProxy(gf globalFlags) {
	if !config.Created || !stdinIsConsole() {
		return
	}
	if strings.TrimSpace(gf.proxy) != "" || strings.TrimSpace(os.Getenv("BITFAN_PROXY")) != "" {
		return
	}
	fmt.Println("首次运行，请先设置代理地址。")
	fmt.Println("  - 中国大陆网络通常必须走境外代理，例如 http://127.0.0.1:7897")
	fmt.Println("  - 境外网络可直连，直接回车留空即可")
	for i := 0; i < 3; i++ {
		raw, err := readLine("代理地址（可留空）: ")
		if err != nil {
			return // 非交互环境，不打扰
		}
		raw = strings.TrimSpace(raw)
		if raw == "" {
			fmt.Println("未填写代理，将直连；之后可在 config.yaml 的 proxy 里修改。")
			return
		}
		u, err := url.Parse(raw)
		if err != nil || u.Scheme == "" || u.Host == "" {
			fmt.Println("格式不对，需要形如 http://127.0.0.1:7897（重新输入，或回车留空）")
			continue
		}
		config.Conf.Proxy = raw
		if err := config.Save(); err != nil {
			fmt.Println("[warn] 写回配置失败:", err)
			return
		}
		fmt.Printf("代理已写入 %s：%s\n\n", config.ConfigPath, raw)
		return
	}
	fmt.Println("[warn] 多次输入都不对，本次按直连处理；之后可在 config.yaml 的 proxy 里修改。")
}

// ensureSession 保证有可用登录态：没有会话或会话已失效、且 config.yaml 里没存
// 账号密码时，交互询问账号密码重新登录。config.yaml 里有账号密码则交给后续流程
// 自动重登；代理 / 网络等临时错误不打扰用户，交给后续流程报错。
func ensureSession(gf globalFlags) error {
	if config.HasCredentials() {
		return nil // 后续流程会用 config.yaml 的账号密码自动重登
	}
	if config.HasSession() {
		err := newClient(gf).EnsureAuth()
		if err == nil || !authLost(err) {
			return nil
		}
		return promptLogin(gf, "登录态已失效，需要重新登录。")
	}
	return promptLogin(gf, "未检测到登录状态，先登录一次（之后会自动复用登录态）。")
}

// promptLogin 交互询问账号密码并登录，随后询问是否把账号密码存进 config.yaml。
// 非交互环境（管道 / 脚本）读不到输入时直接跳过，交给后续流程报标准错误。
func promptLogin(gf globalFlags, msg string) error {
	if !stdinIsConsole() {
		return nil // 非交互环境（管道 / 脚本）不打扰，交给后续流程报标准错误
	}
	fmt.Println(msg)
	email, err := readLine("邮箱: ")
	if err != nil {
		return nil
	}
	if email == "" {
		return errors.New("邮箱不能为空")
	}
	fmt.Println("（注意：终端会回显输入内容）")
	password, err := readLine("密码: ")
	if err != nil {
		return nil
	}
	if password == "" {
		return errors.New("密码不能为空")
	}

	client := newClient(gf)
	fmt.Println("正在登录", email, "...")
	if err := client.Login(email, password); err != nil {
		return err
	}
	user, err := client.CurrentUser()
	if err != nil {
		return fmt.Errorf("登录后校验失败: %v", err)
	}
	config.Sess.UserID = strconv.FormatInt(user.ID, 10)
	config.Sess.Nickname = user.Nickname
	if err := config.SaveSession(); err != nil {
		return err
	}

	if ans, err := readLine("是否把账号密码保存到 config.yaml（会话失效时可自动重登）？(y/n): "); err == nil {
		switch strings.ToLower(ans) {
		case "y", "yes":
			config.Conf.Email = email
			config.Conf.Password = password
			if err := config.Save(); err != nil {
				fmt.Println("[warn] 写回配置失败:", err)
			} else {
				fmt.Println("账号密码已保存到", config.ConfigPath)
			}
		default:
			fmt.Println("未保存账号密码（登录态失效时需要重新输入）。")
		}
	}

	fmt.Printf("登录成功: %s (%s)\n", user.Nickname, user.ScreenName)
	sessionHint()
	fmt.Println()
	return nil
}

// ---------------------------------------------------------------------------
// login
// ---------------------------------------------------------------------------

func cmdLogin(args []string, gf globalFlags) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	email := fs.String("email", "", "登录邮箱（留空则交互输入）")
	password := fs.String("password", "", "登录密码（留空则交互输入）")
	save := fs.Bool("save", false, "把输入的账号密码写回 config.yaml")
	if err := fs.Parse(args); err != nil {
		return err
	}

	loginEmail := strings.TrimSpace(*email)
	if loginEmail == "" {
		loginEmail = strings.TrimSpace(config.Conf.Email)
	}
	if loginEmail == "" {
		v, err := readLine("邮箱: ")
		if err != nil {
			return err
		}
		loginEmail = v
	}

	loginPassword := *password
	if loginPassword == "" {
		loginPassword = config.Conf.Password
	}
	if loginPassword == "" {
		fmt.Println("（注意：终端会回显输入内容）")
		v, err := readLine("密码: ")
		if err != nil {
			return err
		}
		loginPassword = v
	}

	client := newClient(gf)
	fmt.Println("正在登录", loginEmail, "...")
	if err := client.Login(loginEmail, loginPassword); err != nil {
		return err
	}

	user, err := client.CurrentUser()
	if err != nil {
		return fmt.Errorf("登录后校验失败: %v", err)
	}
	config.Sess.UserID = strconv.FormatInt(user.ID, 10)
	config.Sess.Nickname = user.Nickname
	if err := config.SaveSession(); err != nil {
		return err
	}

	if *save {
		config.Conf.Email = loginEmail
		config.Conf.Password = loginPassword
		if err := config.Save(); err != nil {
			return fmt.Errorf("写回配置失败: %v", err)
		}
		fmt.Println("账号密码已写入", config.ConfigPath)
	}

	fmt.Printf("登录成功: %s (%s)\n", user.Nickname, user.ScreenName)
	sessionHint()
	return nil
}

// ---------------------------------------------------------------------------
// status / logout
// ---------------------------------------------------------------------------

func cmdStatus(args []string, gf globalFlags) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	offline := fs.Bool("offline", false, "只查本地状态，不请求接口")
	if err := fs.Parse(args); err != nil {
		return err
	}

	fmt.Println("配置文件:", config.ConfigPath)
	fmt.Println("会话文件:", config.SessionPath)
	fmt.Println("数据库:  ", config.DatabasePath())
	fmt.Println("媒体目录:", config.MediaRoot())
	fmt.Println("代理:    ", config.ProxyDesc())
	fmt.Println("聊天图片范围:", config.Sync.ChatImagesScope, " fc主图片目录:", config.Sync.OwnerImageDir)
	if config.LiveMode() {
		fmt.Println("默认模式: 保活监控（无参数启动时循环同步）")
	} else {
		fmt.Println("默认模式: 只同步一次（无参数启动时同步完就结束）")
	}
	if config.OwnerOnlyMode() {
		fmt.Println("聊天保存范围: 只保存 fc 主与本人的发言及图片/视频")
	} else {
		fmt.Println("聊天保存范围: 全部成员的发言与图片/视频")
	}

	if config.HasSession() {
		fmt.Println("长期凭证: 已有 (_bitfan_session)")
	} else {
		fmt.Println("长期凭证: 无（需要先 bit_fan login）")
	}
	if jwt := config.Cookie(config.JWTCookieName); jwt != "" {
		if exp, err := bitfan.JWTExpiry(jwt); err == nil {
			fmt.Printf("jwt: 有效至 %s\n", time.Unix(exp, 0).Format("2006-01-02 15:04:05"))
		}
	} else {
		fmt.Println("jwt: 无（首次请求时会自动换新）")
	}
	if config.Sess.LoginAt != "" {
		fmt.Println("登录时间:", config.Sess.LoginAt)
	}
	if config.HasCredentials() {
		fmt.Println("config.yaml 已保存账号密码（会话失效时可自动重登）")
	}

	if *offline {
		return nil
	}

	client := newClient(gf)
	if err := client.EnsureAuth(); err != nil {
		fmt.Println("登录状态: 不可用 -", err)
		return nil
	}
	user, err := client.CurrentUser()
	if err != nil {
		fmt.Println("登录状态: 接口访问失败 -", err)
		return nil
	}
	fmt.Printf("登录状态: 有效（%s / %s）\n", user.Nickname, user.ScreenName)

	if err := initDB(); err != nil {
		return err
	}
	defer dal.Close()
	if stats, err := dal.Stats(); err == nil {
		fmt.Printf("数据库: 站点 %d / 記事 %d / 聊天室 %d / 消息 %d / 内容 %d / 媒体 %d\n",
			stats["owners"], stats["articles"], stats["chatrooms"],
			stats["chats"], stats["chat_contents"], stats["media"])
	}
	return nil
}

func cmdLogout() error {
	if err := config.ClearSession(); err != nil {
		return err
	}
	fmt.Println("已清除本地会话（config.yaml 里的账号密码未动）")
	return nil
}

// ---------------------------------------------------------------------------
// sync / live
// ---------------------------------------------------------------------------

func buildSyncer(gf globalFlags) (*service.Syncer, error) {
	if err := initDB(); err != nil {
		return nil, err
	}
	client := newClient(gf)
	dl, err := newDownloader(client)
	if err != nil {
		return nil, err
	}
	syncer := &service.Syncer{
		Client:     client,
		Downloader: dl,
		Log:        consoleLogger(),
		// 单次同步时逐条刷新正文/导航/聊天回溯进度；live 保活模式会覆盖成 nil。
		Progress: func(format string, args ...any) { fmt.Printf(format, args...) },
	}
	if dl != nil {
		dl.Log = syncer.Log
	}
	return syncer, nil
}

// clearProgressLine 擦掉当前行的 \r 进度（宽度按最长的进度行留足，中文按双宽算）。
func clearProgressLine() { fmt.Printf("\r%-140s\r", "") }

// consoleLogger 返回「先擦进度行再整行输出」的日志函数。
//
// 进度行是用 \r 原地刷新的，如果整行日志（尤其是下载器的 [owner] 行）直接打出去，
// 就会接在半截进度后面，看起来像一堆乱码。所以统一在输出前清一次行。
func consoleLogger() func(format string, args ...any) {
	return func(format string, args ...any) {
		clearProgressLine()
		fmt.Printf(format+"\n", args...)
	}
}

// runSync 同步全部站点并打印结果汇总；检测到正在直播时询问是否录制。
func runSync(gf globalFlags) error {
	syncer, err := buildSyncer(gf)
	if err != nil {
		return err
	}
	defer dal.Close()
	maybeOfferOwnerOnlyCleanup()
	if stdinIsConsole() {
		// 第一次见到某站点的聊天室时，列出来让用户选：[x] = 拉取，[ ] = 不拉取。
		// 保活模式（cmdLive）不设置它，免得挂在后台等人输入。
		syncer.AskChatRooms = askFreshRooms
	}
	if err := syncer.Run(); err != nil {
		return err
	}
	printSyncSummary(syncer.Synced)
	offerRecord(gf)
	return nil
}

// printSyncSummary 展示本次同步完成的 fc 列表与会员标记。
func printSyncSummary(owners []dal.Owner) {
	fmt.Println()
	if len(owners) == 0 {
		fmt.Println("本次没有同步到任何 fc。")
		return
	}
	fmt.Printf("已同步完毕以下 fc（%d 个）：\n", len(owners))
	for _, o := range owners {
		courses, err := dal.ListMemberCourses(o.Code)
		if err != nil {
			courses = nil
		}
		label := membershipLabel(courses)
		live := ""
		if o.NowOnAir {
			live = "  [直播中]"
		}
		fmt.Printf("\n  [%s] %s%s\n", label, o.Name, live)
		for _, c := range courses {
			fmt.Printf("         ・%s\n", describeCourse(c))
		}
	}
	fmt.Printf("\n媒体目录: %s\n", config.MediaRoot())
}

// membershipLabel 根据已加入的会员等级给出标记。
func membershipLabel(courses []dal.MemberCourse) string {
	if len(courses) == 0 {
		return "非会员"
	}
	for _, c := range courses {
		if !c.IsFree {
			return "会员"
		}
	}
	return "免费会员"
}

// describeCourse 生成单个会员等级的一行说明。
func describeCourse(c dal.MemberCourse) string {
	name := c.Name
	if name == "" {
		name = c.DisclosureScopeCode
	}
	if c.IsFree {
		return name + "（免费）"
	}
	if c.EndDatetime != "" {
		if t, err := utils.ParseTime(c.EndDatetime); err == nil {
			return fmt.Sprintf("%s（付费 · 到期 %s）", name, t.In(utils.JST).Format("2006-01-02"))
		}
	}
	return name + "（付费）"
}

func cmdLive(args []string, gf globalFlags) error {
	fs := flag.NewFlagSet("live", flag.ContinueOnError)
	def := 3 * time.Minute
	if gf.interval > 0 {
		def = gf.interval
	}
	interval := fs.Duration("interval", def, "同步间隔，例如 1m / 10m")
	poll := fs.Duration("poll", 5*time.Second, "开播检测间隔（独立于同步间隔），例如 5s / 10s")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("live 不接受多余参数：%s", strings.Join(fs.Args(), " "))
	}
	if *interval < 30*time.Second {
		return errors.New("间隔不能小于 30 秒")
	}
	if *poll < time.Second {
		return errors.New("开播检测间隔不能小于 1 秒")
	}

	syncer, err := buildSyncer(gf)
	if err != nil {
		return err
	}
	defer dal.Close()
	maybeOfferOwnerOnlyCleanup()

	if !gf.noRecord {
		// 启动时静默检查已记录的浏览器是否还在原位；不在或尚未记录则重新查找。
		gf.browser = ensureBrowser(gf)
	}
	rec := newAutoRecorder(gf)
	defer rec.Close()
	rec.Watch(*poll)

	// 日志先进缓冲：只有首轮或本轮有新内容才完整打印，否则只给一行心跳（warn 始终打印）。
	var buf bytes.Buffer
	logf := func(format string, args ...any) { fmt.Fprintf(&buf, format+"\n", args...) }
	syncer.Log = logf
	syncer.Progress = nil // 保活模式静默：进度行不刷屏
	if syncer.Downloader != nil {
		syncer.Downloader.Log = logf
	}
	flush := func(all bool) {
		for _, line := range strings.Split(buf.String(), "\n") {
			if line == "" {
				continue
			}
			if all || strings.Contains(line, "[warn]") || strings.Contains(line, "[note]") {
				fmt.Println(line)
			}
		}
		buf.Reset()
	}

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)

	fmt.Printf("保活监控已启动：每 %s 同步一次，Ctrl+C 退出\n", *interval)
	fmt.Printf("媒体目录: %s\n", config.MediaRoot())
	fmt.Println("立即开始首轮扫描（全量同步，过程实时输出）")

	round := 0
	failures := 0
	for {
		round++
		// 首轮全量导出，并且边扫描边打印：保活模式平时要把日志攒到一轮结束才吐，
		// 首轮动辄几十秒甚至几分钟，不实时输出会让人以为「启动后什么都没干、在等下一轮」。
		first := round == 1
		syncer.Incremental = !first
		if first {
			// 首轮直接打印，并让逐条进度（\r 原地刷新）也能看见；
			// 打印整行日志前先把进度行擦掉，免得两行糊在一起。
			syncer.Log = consoleLogger()
			syncer.Progress = func(format string, args ...any) { fmt.Printf(format, args...) }
			// 首轮是新房间的第一次机会：列出聊天室让用户选（只在真终端里，后台运行不会卡住）。
			if stdinIsConsole() {
				syncer.AskChatRooms = askFreshRooms
			}
			if syncer.Downloader != nil {
				syncer.Downloader.Log = syncer.Log
			}
		} else {
			syncer.Log = logf
			syncer.Progress = nil
			// 后续轮次在后台静默运行，不能停下来等人输入；新增房间按默认（拉取）处理。
			syncer.AskChatRooms = nil
			if syncer.Downloader != nil {
				syncer.Downloader.Log = logf
			}
		}
		start := time.Now()
		if err := syncer.Client.KeepAlive(); err != nil {
			logf("[warn] 保活失败（将由同步流程尝试自动重登）: %v", err)
		}
		runErr := syncer.Run()
		cost := time.Since(start).Truncate(time.Millisecond)
		changed := runErr == nil && syncer.Changed()

		if runErr != nil {
			failures++
			flush(true)
			fmt.Printf("[%s] 第 %d 轮失败（连续 %d 次，用时 %s）: %v\n",
				start.Format("15:04:05"), round, failures, cost, runErr)
			// 中途掉登录态且没有保存账号密码：交互重新登录一次，下一轮继续。
			if authLost(runErr) && !config.HasCredentials() {
				if err := promptLogin(gf, "登录态已失效，需要重新登录。"); err != nil {
					fmt.Println("[warn] 重新登录失败:", err)
				}
			}
		} else {
			failures = 0
			flush(first || changed)
			newMedia := 0
			if syncer.Downloader != nil {
				newMedia = syncer.Downloader.Stats.Downloaded
			}
			fmt.Printf("[%s] 第 %d 轮 ok · 用时 %s · 新增記事 %d / 新消息 %d / 新媒体 %d · jwt 至 %s\n",
				start.Format("15:04:05"), round, cost,
				syncer.Summary.NewArticles, syncer.Summary.NewContents, newMedia,
				jwtExpiryText())
			if syncer.Summary.UpgradedCourses > 0 || syncer.Summary.UnlockedArticles > 0 {
				fmt.Printf("           会员等级提升 %d 档，新解锁記事 %d 篇（页面已刷新）\n",
					syncer.Summary.UpgradedCourses, syncer.Summary.UnlockedArticles)
			}
		}

		next := time.Now().Add(*interval)
		fmt.Printf("           下一轮: %s\n", next.Format("2006-01-02 15:04:05"))

		// 开播自动录制：发现新开播的直播就在后台开始录，下播自动收尾。
		rec.Tick()

		select {
		case <-stop:
			fmt.Println("\n收到退出信号，正在停止录制并收尾 ...")
			rec.Close()
			if !rec.Wait(60 * time.Second) {
				fmt.Println("[warn] 等待录制收尾超时，录制文件可能不完整")
			}
			fmt.Println("监控结束。")
			return nil
		case <-time.After(*interval):
		}
	}
}

// jwtExpiryText 返回本地 jwt 的到期时间文本。
func jwtExpiryText() string {
	jwt := config.Cookie(config.JWTCookieName)
	if jwt == "" {
		return "无"
	}
	exp, err := bitfan.JWTExpiry(jwt)
	if err != nil {
		return "未知"
	}
	return time.Unix(exp, 0).Format("15:04:05")
}
