# bit_fan

bitfan.id 的离线同步工具：登录一次后长期复用登录态，把关注的 fanclub 的
**記事 / 聊天室 / 聊天记录 / 图片音视频** 全部拉到本地并写入 SQLite，
同时生成可离线浏览的网页——全程不需要手机 App。

## 快速开始

**最简单：直接双击 `bit_fan.exe`。** 不带参数运行会同步全部关注站点，
结束后列出本次同步的 fc 与会员标记，并停在「按任意键退出」（窗口不会一闪而过）。

**第一次运行**会先询问代理地址，写入 `config.yaml`（可留空）：

```
首次运行，请先设置代理地址。
  - 中国大陆网络通常必须走境外代理，例如 http://127.0.0.1:7897
  - 境外网络可直连，直接回车留空即可
代理地址（可留空）: http://127.0.0.1:7897
代理已写入 config.yaml：http://127.0.0.1:7897
```

- **留空** → `proxy: ""`，直连，适合境外用户；之后想改随时编辑 `config.yaml`。
- 格式不对会提示重输（最多 3 次，仍不对则本次按直连处理）。
- 已经用 `--proxy` 或环境变量 `BITFAN_PROXY` 指定了代理时不会问。
- 只在 `config.yaml` 是本次刚生成（即第一次运行）时询问，之后不再打扰。

接着，**没登录时会当场询问账号密码**（`config.yaml` 里已存账号密码则不问，自动重登）：

```
未检测到登录状态，先登录一次（之后会自动复用登录态）。   ← 完全没有 session.json
登录态已失效，需要重新登录。                             ← 会话过期（超过 7 天没跑过）
邮箱: xxx@example.com
密码: （终端会回显输入内容）
是否把账号密码保存到 config.yaml（会话失效时可自动重登）？(y/n): y
登录成功: 昵称 (screen_name)
提示: _bitfan_session 有效期 7 天，每次运行都会自动续期到 7 天；
      jwt 约 1 小时，程序会自动换新。只要 7 天内运行过一次就无需重新登录。
```

登录完直接继续同步，之后每次运行自动复用登录态、不再询问。
选 `y` 会把账号密码明文写进 `config.yaml`，会话真失效时可自动重登；
选 `n` 只保存 `session.json`，失效时需要重新输入。

> 代理询问与登录询问都只在**控制台**里进行；被管道 / 脚本调用（标准输入不是控制台）时
> 两个询问都会静默跳过，不会卡住也不会打印半截提示。

命令行用法：

```bash
./bit_fan login --save   # 登录一次（可省略，双击时会自动问）
./bit_fan                # 同步一次（与双击 exe 等价）
./bit_fan live           # 保活监控：挂着一直跑，有新内容自动落盘
./bit_fan status         # 查看登录状态、代理、默认模式、数据概况
```

## 命令与参数

| 命令 | 说明 |
|---|---|
| （无参数 / 双击 exe） | 按 `config.yaml` 的 `live`：只同步一次，或进入保活监控 |
| `live [--interval 3m]` | 保活监控：循环同步 + 续期登录态，`Ctrl+C` 退出（显式执行时总是保活）；检测到开播自动录制 |
| `record [--direct] [--max-duration 30s] [--replay-wait 15m]` | 立即录制当前正在直播的直播，同时抓评论与打赏 |
| `login [--email --password --save]` | 登录一次，保存会话 |
| `status [--offline]` | 登录状态、代理、默认模式、数据库与媒体目录概况 |
| `logout` | 清除本地会话（不动 `config.yaml` 的账号密码） |

全局参数（写在子命令**前面**）：

| 参数 | 说明 |
|---|---|
| `--config PATH` | 配置文件路径（默认 exe 旁的 `config.yaml`，也可用环境变量 `BITFAN_HOME` 改目录） |
| `--proxy URL` | 代理地址，覆盖 `config.yaml` |
| `--media-dir DIR` | 媒体根目录，覆盖 `config.yaml` |
| `--live` / `--no-live` | 本次运行强制保活 / 强制只同步一次（不写回 config） |
| `--interval 1m` | 保活间隔，配合 `--live` 使用；非保活路径传它会报错 |
| `--no-record` | 关闭自动录制（保活监控时不再自动录开播） |
| `--browser PATH` | 指定录制用的浏览器可执行文件（默认自动查找 Edge / Chrome） |
| `--debug` | 打印请求与 SQL 日志 |

## 配置（config.yaml）

只保留 5 项需要按环境调整的内容：

```yaml
email: ""                          # 可留空；留空则没登录时交互询问
password: ""
proxy: http://127.0.0.1:7897       # 境外代理；也可写 none / 0 强制直连
media_dir: ./                      # 媒体根目录，默认即 bit_fan 文件夹本身
live: false                        # 双击 exe 时是否进入保活监控；false = 只同步一次
```

| 启动方式 | 结果 |
|---|---|
| 双击 exe，`live: false` | 只同步一次，结束后显示 fc 与会员标记 |
| 双击 exe，`live: true` | 直接进入保活监控 |
| `bit_fan --live` / `bit_fan --no-live` | 本次强制保活 / 强制只同步一次 |
| `bit_fan live` | 永远保活，不受 config 影响 |

其余全部是代码内的固定值，写在 `config/config.go` 顶部的常量与 `Sync` 变量里：
站点地址、UA、OAuth 参数（`client_id` 等）、同步参数（`chat_images_scope`、
`owner_image_dir`、`download_media`、`article_limit`、`chat_page_size` 等），
需要调整请改代码重新编译。数据库固定为配置目录下的 `bit_fan.db`。

## 保活监控（live）

`bit_fan live` 常驻运行，默认每 3 分钟一轮（最短 30 秒）：

- **保活**：每轮先访问一次主站，让服务端重新签发 `jwt` 并把 `_bitfan_session`
  再续 7 天——只要它一直在跑，登录态就永不过期；会话真失效时自动用
  `config.yaml` 里的账号密码重登，没有存账号密码则当场询问一次再继续。
- **持续监控**：每轮同步全部站点的新記事、新聊天消息与新媒体，有新内容立即落盘
  并重新生成对应 HTML。
- **安静**：首轮完整打印，之后只有本轮有新内容才打详情，平时只输出一行心跳，例如
  `[09:31:05] 第 2 轮 ok · 用时 11s · 新增記事 0 / 新消息 0 / 新媒体 0 · jwt 至 10:31:05`；
  `[warn]` 行始终打印。某轮失败不会退出，会继续下一轮。
- **省事**：本轮没有新内容时跳过全部 HTML 导出，不会每几分钟重写一遍页面；
  但检测到会员等级提升或記事被新解锁时会强制导出一次。
- `Ctrl+C` 优雅退出。

## 直播录制

| 场景 | 行为 |
|---|---|
| 保活监控（`live`） | 独立轮询开播（默认 **5 秒**，`--poll` 可调，与 `--interval` 同步间隔无关），发现新开播的直播**自动开始录制**，下播自动收尾 |
| 只同步一次（`live: false`） | 同步完若检测到正在直播，**询问是否录制**（y/n） |
| `bit_fan record` | 立即录制当前正在直播的直播 |

录制方式按流的类型自动选择：

| 直播类型 | 录制方式 |
|---|---|
| 直播中 · Agora WebRTC（电台 `RadioBroadcasting` 等） | 用本机 **Edge / Chrome 无头模式**录制：注入登录 cookie，hook `RTCPeerConnection` 抓远端音视频轨，浏览器内 `MediaRecorder` 编码（优先 `audio/mp4` → `.m4a`）。**不需要 ffmpeg，也不需要安装任何依赖** |
| 已下播 · 有回放 | 回放直链直接下载（失败自动重取新签名重试、可断点续传），**不依赖浏览器** |
| 视频型直播（Vimeo / HLS） | **暂未实现**。至今 3 个 fc 只出现过电台型，没有任何真实场次可验证，等真的遇到再补 |

- 录制文件：`media_dir/<fc 名>/live/yyyyMMdd_HHmmss_<直播标题>.<扩展名>`
- **评论与打赏**：录制期间每 25 秒抓一次 `broadcasting_comments`，落库并导出到
  `live/yyyyMMdd_HHmmss_<直播标题>.html`（打赏带金额标记，列表页有汇总）
- **不能回溯**：Agora 直播流没有回放缓冲，录制只能覆盖「开始录之后」的部分。
  因此下播后会自动再查一次回放，可用就整段补抓（`--replay-wait` 控制等待时长，默认 15 分钟）。
  **回放补抓成功后会删掉直播那段录制**（内容重叠且更残缺）；回放拿不到时录制一定保留。
  想两者都留加 `--keep-recording`。
- 录制期间不要关闭终端；`Ctrl+C` 会优雅收尾（等浏览器吐完最后一块再落盘）。
- 找不到浏览器时录制会明确报错并跳过，不影响同步。

## 产物：离线网页

同步完成后直接双击 `index.html` 就能离线浏览，从总入口进到各 fc 的聊天室与記事。

```
bit_fan/                          ← media_dir 默认就是这里
  index.html                      总入口：各 fc 的聊天室与記事
  <fc 名>/
    profile/                      站点头像 / 封面
    articles/
      index.html                  記事总目录（按时间倒序，带编号）
      <编号>_yyyyMMdd_HHmmss_<标题>.html   每篇記事一份，配图用本地相对路径，页尾带原网页真实的上/下篇导航
      cover_images/               記事封面图
      body_images/                正文里的图片（从記事网页正文提取，首次同步自动补抓）
      body_videos/                正文里嵌的 Vimeo 视频（yt-dlp 下载为 mp4，离线页用 <video> 播放）
    chatrooms/
      index.html                  该 fc 的聊天室列表
      <聊天室名>/index.html        聊天预览网页
    live/
      index.html                  该 fc 的直播列表（评论数 / 打赏汇总 / 录制文件）
      yyyyMMdd_HHmmss_<标题>.html  单场直播的评论与打赏
      yyyyMMdd_HHmmss_<标题>.m4a   录制文件（扩展名随实际编码而定）
    chat_images/                  聊天记录里的所有图片
    chat_videos/                  聊天记录里的所有视频
    owner_images/                 fc 主本人发的图片（额外一份独立副本）
    owner_videos/                 fc 主本人发的视频（额外一份独立副本）
```

**記事页面**

- 编号按发布时间从旧到新递增（最旧 `001`），新記事只会往后加号，旧文件编号不变。
- 需要更高会员等级才能看的記事带醒目提醒（`⚠ 需要 <会员等级名>`），
  列表页顶部也会汇总「⚠ N 篇需要更高会员等级」。

**聊天预览页**

- 气泡布局 + 日期分隔、头像 / 昵称 / 时间、fc 主 `★` 标记、回复引用、表情计数、
  图片点击放大；图片优先用本地已下载文件，头像用远程地址。
- 顶部可切换聊天室、按日期跳转、跳到最新、关键字搜索（点结果定位到上下文）、
  「只看 fc 主」过滤；支持 `Ctrl+F` 与 `Esc`。
- 每个页面都是自包含单文件（内联 CSS/JS），支持深色模式。

**直播页面**

- 列表页汇总每场直播的评论数、打赏笔数与金额、录制文件与完整回放。
- 单场页按时间列出评论与打赏：头像 / 昵称 / 时间 / 点赞数，打赏带金额标记，
  「我」与「fc 主」分别标注；未授权的直播有醒目提醒。

**媒体文件**

- 文件名统一为 `yyyyMMdd_HHmmss_<原始文件名>`（时间取内容自身时间，JST）。
- bitfan 的 S3 key 常以 `.xxx` 结尾，扩展名按真实 `Content-Type` / 文件头修正。
- 去重键是「去掉 query 的 URL + 子目录」，S3 预签名每次不同但对象 key 不变，
  所以重复同步不会重复下载。

## 会员等级变化

每次同步都会把「我已加入的会员等级」快照存进 `sync_state`
（键为 `member_courses:<owner_code>`）并与上次对比。

- **等级提升**（出现新增等级）：打印 `[note] 会员等级提升：新增 …`，
  原本未授权的記事现在能拿到正文与配图了（配图自动补下载），`⚠` 提醒随之消失，
  HTML 立即刷新——即使在 `live` 增量模式下也会强制导出一次。
- **等级下降**（课程到期 / 退订）：不触发任何重新同步，也不会把已抓到的内容冲掉。
  接口这时会把原本能看的記事变回未授权、正文清空，同步会沿用本地已有的正文与
  授权状态，页面照旧显示全文，已下载的配图也仍在；只打印一行
  `[note] 会员等级下降：N 篇已抓到的記事内容原样保留`。
- 同等级续费、到期时间延长不算变化，不影响任何东西。

## 登录态如何长期复用

实测结论（详见 `docs/API.md`）：

| 凭证 | 作用 | 有效期 | 续期方式 |
|---|---|---|---|
| `_bitfan_session` | 长期凭证（作用等同 refresh_token） | 7 天，**每次请求自动再续 7 天** | 只要 7 天内跑过一次就永不过期 |
| `jwt` | `user-api.bitfan.id` 的唯一鉴权凭证 | 1 小时 | 带 `_bitfan_session` 请求任意 bitfan.id 页面，服务端 `Set-Cookie` 重新签发 |

- **登录一次即可**，`session.json` 保存 cookie，程序每次运行自动换新 jwt。
- **超过 7 天完全没跑过** → 会话 cookie 真的过期了，此时按上一节的询问流程重新登录。
- **不需要 App 的 access_token**：早期结论「必须同时带 Bearer」已被修正，
  只带 `Cookie: jwt=<jwt>` 就能访问全部 API。

## 代理

`user-api.bitfan.id` 对中国大陆出口 IP 返回 403（AWS WAF），通常必须走境外代理。
代理按以下优先级生效：

1. 命令行 `--proxy http://127.0.0.1:7897`
2. 环境变量 `BITFAN_PROXY`
3. `config.yaml` 的 `proxy:`
4. 系统 `HTTPS_PROXY` / `HTTP_PROXY`（都没有则直连）

## 同步策略

- **記事**：`/owners/{owner_code}/contents?limit=100`（实测一次可取全）；
  App 接口的 `body` 为空、`sanitized_body` 是剥掉图片的纯文本，正文图只存在于站点网页。
  因此对已授权且尚未抓过的記事，会额外取一次网页，同时拿到 `p-clubArticle__content`
  正文 HTML（含 `<img>` 与 Vimeo `<iframe>`）和底部翻页指向；正文图下载到 `body_images/`
  并把 `<img src>` 改成本地相对路径。正文里若嵌了 Vimeo 视频（`<iframe src="//player.vimeo.com/video/<id>">`），
  会用 yt-dlp 下载为 mp4 放到 `body_videos/`，导出时把 iframe 换成本地 `<video>` 离线播放；
  yt-dlp 用 `https://www.bitfan.id/` 作 Referer（视频有 bitfan 域名限制），代理沿用项目设置。
  已抓过正文与导航的記事不会重复取网页；未授权（付费）記事只记录元数据。
  每篇离线页页尾的「上一篇 / 下一篇」严格照原网页 `c-clubPaginationA` 的真实指向：
  **每个分类各有一条时间线**（`Infomation` 与 `Information` 属同一分类的两种拼写），
  指向存进 DB（`nav_prev_via` / `nav_next_via`），缩略图复用邻居已下载的封面，
  链接指向本地 HTML，完全离线可用。老数据没抓过导航时降级为同分类相邻导航。
  当时是分类里最新的那篇（网页上没有「New articles」）会打 `nav_head` 标记，
  同步时一旦发现新記事，就回抓这些标记的記事确认导航是否需要更新，
  避免导出页的翻页永远停在旧状态。
- **聊天**：
  - 每次都检查全部站点与全部聊天室；本地还没有记录的聊天室会回溯到最旧一条，
    已有记录的只向前补新消息。
  - 游标必须是 `chat_contents[].id`；`max_index` = 游标之后、`since_index` = 游标之前。
  - 每次同步结束会把 fc 主（`owner_flag=true`）的图片补齐到 `owner_images/`、
    视频补齐到 `owner_videos/`。
  - 聊天视频走 `chat_contents[].video_url`（`type=ChatVideo`），是**不带预签名的
    S3 公开直链**，不会像图片那样过期；预览页用 `<video controls>` 渲染，
    本地没下到时直接回退远程地址。视频体积较大，走流式下载，不整体读进内存。

## 数据库

SQLite（`bit_fan.db`，纯 Go 驱动，无需 CGO），表：
`owners` / `member_courses` / `articles` / `chatrooms` / `chats` /
`chat_contents` / `media` / `sync_state` / `broadcastings` / `broadcast_comments`。
原始 JSON 也一并保存，便于以后补字段。

## 构建与分发

```bash
go build -o bit_fan.exe .
```

依赖：`gorm.io/gorm`、`github.com/glebarez/sqlite`（无 CGO）、`gopkg.in/yaml.v3`。
录制功能**不引入任何新依赖**——WebSocket 与 CDP 客户端都用标准库手写，所以仍然是单文件 EXE；
**直播录制不需要 `ffmpeg` / `yt-dlp`**（为视频型直播准备的路径已移除）。
唯一例外：**記事正文里的 Vimeo 视频**需要本机装有 `yt-dlp`（或 `python -m yt_dlp`）与 `ffmpeg`
来下载并合并 HLS/DASH 流；没有这两样时视频下载会跳过（正文与图片不受影响，离线页保留在线 iframe）。

**分发时只发 `bit_fan.exe` 即可**（单文件约 17 MB，HTML 模板都在代码里），
对方放到一个可写文件夹里首次运行会自动生成 `config.yaml`、`session.json`、`bit_fan.db`。
注意**不要**连同以下文件一起发出去：

- `session.json`（等同对方拿到你的账号）、`config.yaml`（可能存了账号密码）
- `bit_fan.db` 与各 fc 媒体目录（你的个人数据）

另外两点：此 exe 为 Windows 版，macOS / Linux 需拿源码重新编译
（`console_other.go` 已备好）；能抓到多少内容取决于账号的会员等级，
未授权的記事只有标题和封面，正文拿不到。
