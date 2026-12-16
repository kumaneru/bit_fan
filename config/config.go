// Package config 负责用户配置（config.yaml）与登录会话（session.json）的读写。
//
//   - config.yaml 里可以放账号密码、代理、媒体目录等长期配置；
//   - session.json 里放登录后拿到的 cookie，等价于 refresh_token，
//     一次登录后长期复用，程序自动续签。
package config

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// SessionCookieName 是 Rails 会话 cookie，7 天滚动续期，是真正的「长期凭证」。
	SessionCookieName = "_bitfan_session"
	// JWTCookieName 是 user-api 认可的鉴权 cookie，1 小时有效，可由会话 cookie 换新。
	JWTCookieName = "jwt"
)

// ---------------------------------------------------------------------------
// 固定参数（不通过 config.yaml 暴露，需要调整请直接改这里）
// ---------------------------------------------------------------------------

const (
	// BaseURL 是 bitfan 网页站地址。
	BaseURL = "https://bitfan.id"
	// APIBaseURL 是 App 使用的 user-api 地址。
	APIBaseURL = "https://user-api.bitfan.id"

	// WebUserAgent 是网页登录用的浏览器 UA；缺这个 authorize 会 403。
	WebUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 " +
		"(KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	// AppUserAgent 是 App 接口用的 UA，版本号需与抓包一致。
	AppUserAgent = "bitfan_user/5.40.2 os/26.4.2"

	// 以下为登录流程使用的 OAuth 参数，需与 App 抓包保持一致。
	ClientID    = "8884846d522e32f41c21c33446a5b57408f9a222ed6471d90ed829e2b330df4d"
	RedirectURI = "bitfanuser://login"
	Scope       = "app openid"
	AppName     = "bitfanuser"
	LayoutType  = "app"

	// DBFileName 是 SQLite 数据库文件名（位于配置文件所在目录）。
	DBFileName = "bit_fan.db"
)

// SyncParams 是同步行为的固定参数。
type SyncParams struct {
	// ArticleLimit 記事列表单次拉取条数（实测 limit=100 可一次拿全）。
	ArticleLimit int
	// ChatPageSize 聊天翻页每页条数（对应接口的 max_index / since_index）。
	ChatPageSize int
	// MaxChatPages 单个聊天室最多翻多少页，防止死循环。
	MaxChatPages int
	// PageDelayMS 翻页之间的间隔毫秒数，避免被限流。
	PageDelayMS int
	// DownloadMedia 是否下载图片/音视频。
	DownloadMedia bool
	// ChatImagesScope 聊天图片存放范围：
	//   fc   → <fc>/chat_images/           （该 fc 所有聊天室图片放一个文件夹）
	//   room → <fc>/chatrooms/<房间>/images/（每个聊天室各自一个文件夹）
	ChatImagesScope string
	// OwnerImageDir fc 主（owner_flag=true）发的图片额外副本目录名。
	OwnerImageDir string
	// ChatVideosDir 聊天视频存放目录名（相对 fc 目录）。
	// 视频不随 ChatImagesScope 拆分，统一放在 fc 下一层。
	ChatVideosDir string
	// OwnerVideoDir fc 主（owner_flag=true）发的视频额外副本目录名。
	OwnerVideoDir string
	// DownloadArticleBodyImages 是否解析記事正文 HTML 里的 <img> 并下载。
	DownloadArticleBodyImages bool
	// DownloadProfileMedia 是否下载站点头像/封面。
	DownloadProfileMedia bool
}

// Sync 是全程序使用的同步参数。
var Sync = SyncParams{
	ArticleLimit:              100,
	ChatPageSize:              30,
	MaxChatPages:              200,
	PageDelayMS:               400,
	DownloadMedia:             true,
	ChatImagesScope:           "fc",
	OwnerImageDir:             "owner_images",
	ChatVideosDir:             "chat_videos",
	OwnerVideoDir:             "owner_videos",
	DownloadArticleBodyImages: true,
	DownloadProfileMedia:      true,
}

// Config 是用户可编辑的配置文件（config.yaml）。
// 只保留真正需要按环境调整的项；站点地址、UA、OAuth 参数与同步参数均为代码内固定值。
type Config struct {
	// Email / Password 可留空；留空时首次需要交互输入一次，之后靠 session.json 复用。
	Email    string `yaml:"email"`
	Password string `yaml:"password"`

	// Proxy 形如 http://127.0.0.1:7897。
	// 优先级：命令行 --proxy > 环境变量 BITFAN_PROXY > 此处 > 系统 HTTP(S)_PROXY。
	// user-api.bitfan.id 对中国大陆出口 IP 返回 403，通常必须配置境外代理。
	Proxy string `yaml:"proxy"`

	// MediaDir 媒体根目录，每个 fc 会在其下建一个子文件夹。
	MediaDir string `yaml:"media_dir"`

	// Live 决定「不带参数（双击 exe）」时的默认行为：
	//   false → 只同步一次就结束；
	//   true  → 进入保活监控，循环同步并续期登录态。
	// 命令行 --live / --no-live 可临时覆盖；显式执行 bit_fan live 总是保活。
	Live bool `yaml:"live"`

	// OwnerOnly 为 true 时聊天室只保存 fc 主（owner_flag=true）与当前登录账号本人
	// （own_flag=true 或 user.id 等于当前用户 id）的发言及其图片/视频，
	// 其他成员的发言、图片、视频不落库也不下载；聊天室翻页游标照常推进。
	// 只影响之后的同步，已有的其他成员记录不会被删除。
	// 命令行 --owner-only / --no-owner-only 可临时覆盖，--save 可写回。
	OwnerOnly bool `yaml:"owner_only"`
}

// Session 是登录后落盘的会话状态。
type Session struct {
	// Cookies 目前保存 _bitfan_session 与 jwt。
	Cookies map[string]string `json:"cookies"`
	// UserID / Nickname 便于展示。
	UserID   string `json:"user_id"`
	Nickname string `json:"nickname"`
	// LoginAt 首次登录时间；LastRefreshAt 最近一次换新 jwt 的时间。
	LoginAt       string `json:"login_at"`
	LastRefreshAt string `json:"last_refresh_at"`
	// JWTExp 是 jwt 的过期时间（Unix 秒），用于判断是否需要续签。
	JWTExp int64 `json:"jwt_exp"`
}

// Overrides 是命令行参数对配置的覆盖。
type Overrides struct {
	Proxy    string
	MediaDir string
	// Live 为 nil 表示不覆盖；非 nil 时覆盖 config.yaml 的 live。
	Live *bool
	// OwnerOnly 为 nil 表示不覆盖；非 nil 时覆盖 config.yaml 的 owner_only。
	OwnerOnly *bool
}

var (
	// Dir 是配置目录，默认当前目录，可用 BITFAN_HOME 覆盖。
	Dir         string
	ConfigPath  string
	SessionPath string

	Conf    Config
	Sess    Session
	applied Overrides

	// Created 为 true 表示本次 Load 时 config.yaml 并不存在、刚写出默认配置，
	// 即「第一次运行」。用于首次运行时询问代理地址。
	Created bool
)

func init() {
	Dir = strings.TrimSpace(os.Getenv("BITFAN_HOME"))
	if Dir == "" {
		Dir = "."
	}
	ConfigPath = filepath.Join(Dir, "config.yaml")
	SessionPath = filepath.Join(Dir, "session.json")
	Conf = Default()
	Sess = Session{Cookies: map[string]string{}}
}

// SetDir 切换配置目录（config.yaml / session.json / bit_fan.db 所在目录）。
func SetDir(dir string) {
	Dir = dir
	ConfigPath = filepath.Join(dir, "config.yaml")
	SessionPath = filepath.Join(dir, "session.json")
}

// Default 返回带默认值的配置。
func Default() Config {
	return Config{
		Proxy:    "",
		MediaDir: "./",
	}
}

// Load 读取配置文件；不存在时写出默认值（并把 Created 置为 true）。
func Load(path string) error {
	Created = false
	if strings.TrimSpace(path) != "" {
		ConfigPath = path
		SessionPath = filepath.Join(filepath.Dir(path), "session.json")
	}
	if err := os.MkdirAll(filepath.Dir(ConfigPath), 0o755); err != nil {
		return fmt.Errorf("创建配置目录失败: %v", err)
	}
	data, err := os.ReadFile(ConfigPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("读取配置文件失败: %v", err)
		}
		Conf = Default()
		Created = true
		return Save()
	}
	cfg := Default()
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return fmt.Errorf("解析配置文件失败: %v", err)
	}
	Conf = cfg
	Conf.normalize()
	return nil
}

func (c *Config) normalize() {
	if strings.TrimSpace(c.MediaDir) == "" {
		c.MediaDir = Default().MediaDir
	}
}

// writePrivateFile 原子写入含敏感信息的文件（权限 0600）：先写同目录临时文件再改名。
// 进程中断/磁盘写满时不会留下半截 JSON（损坏的 session.json 会导致要重新登录），
// 也不会让 config.yaml 变成空文件。
func writePrivateFile(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// 临时文件名带随机串：并发保存（多个请求同时续 cookie）也不会互相覆盖临时文件。
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	// Windows 上 Chmod 只影响只读位（0600 仍是可写）；失败也不影响文件可用。
	_ = os.Chmod(tmp, perm)
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Save 写回配置文件。
func Save() error {
	data, err := yaml.Marshal(&Conf)
	if err != nil {
		return err
	}
	return writePrivateFile(ConfigPath, data, 0o600)
}

// ApplyOverrides 应用命令行覆盖项（只影响本次运行，不写回文件）。
func ApplyOverrides(o Overrides) {
	applied = o
}

// LiveMode 返回本次运行「无参数启动」时是否进入保活监控。
func LiveMode() bool {
	if applied.Live != nil {
		return *applied.Live
	}
	return Conf.Live
}

// OwnerOnlyMode 返回本次运行是否只保存 fc 主与本人的聊天发言与图片视频。
func OwnerOnlyMode() bool {
	if applied.OwnerOnly != nil {
		return *applied.OwnerOnly
	}
	return Conf.OwnerOnly
}

// ProxyURL 返回最终生效的代理地址；为空表示直连（或遵循系统环境变量）。
func ProxyURL() *url.URL {
	raw := strings.TrimSpace(applied.Proxy)
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("BITFAN_PROXY"))
	}
	if raw == "" {
		raw = strings.TrimSpace(Conf.Proxy)
	}
	if raw == "" || raw == "0" || raw == "none" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil
	}
	return u
}

// ProxyDesc 用于日志展示当前代理来源。
func ProxyDesc() string {
	if u := ProxyURL(); u != nil {
		return u.String()
	}
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return "系统环境变量 " + key + "=" + v
		}
	}
	return "未配置（直连）"
}

// MediaRoot 返回媒体根目录（绝对化）。
// config.yaml 里的相对路径（如默认的 ./）相对「配置文件所在目录」解析，
// 因此无论从哪个工作目录运行 exe，媒体都落在 bit_fan 文件夹内；
// 命令行 --media-dir 仍按当前工作目录解析。
func MediaRoot() string {
	if d := strings.TrimSpace(applied.MediaDir); d != "" {
		if abs, err := filepath.Abs(d); err == nil {
			return abs
		}
		return d
	}
	dir := strings.TrimSpace(Conf.MediaDir)
	if dir == "" {
		dir = "./"
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(ConfigPath), dir)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return dir
	}
	return abs
}

// DatabasePath 返回数据库路径：固定为配置文件所在目录下的 bit_fan.db。
func DatabasePath() string {
	return filepath.Join(filepath.Dir(ConfigPath), DBFileName)
}

// LoadSession 读取已保存的会话；不存在时返回空会话。
func LoadSession() error {
	Sess = Session{Cookies: map[string]string{}}
	data, err := os.ReadFile(SessionPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取会话失败: %v", err)
	}
	if err := json.Unmarshal(data, &Sess); err != nil {
		return fmt.Errorf("解析会话失败: %v", err)
	}
	if Sess.Cookies == nil {
		Sess.Cookies = map[string]string{}
	}
	return nil
}

// SaveSession 落盘当前会话（权限 0600，含敏感 cookie）。
func SaveSession() error {
	if Sess.Cookies == nil {
		Sess.Cookies = map[string]string{}
	}
	data, err := json.MarshalIndent(Sess, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(SessionPath, data, 0o600)
}

// ClearSession 清空并删除会话文件。
func ClearSession() error {
	Sess = Session{Cookies: map[string]string{}}
	if err := os.Remove(SessionPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// Cookie 取会话里的 cookie 值。
func Cookie(name string) string {
	if Sess.Cookies == nil {
		return ""
	}
	return Sess.Cookies[name]
}

// SetCookie 写入会话 cookie。
func SetCookie(name, value string) {
	if Sess.Cookies == nil {
		Sess.Cookies = map[string]string{}
	}
	Sess.Cookies[name] = value
}

// HasSession 判断是否已有可复用的长期凭证。
func HasSession() bool {
	return strings.TrimSpace(Cookie(SessionCookieName)) != ""
}

// HasCredentials 判断配置里是否存了账号密码。
func HasCredentials() bool {
	return strings.TrimSpace(Conf.Email) != "" && strings.TrimSpace(Conf.Password) != ""
}
