# bitfan App API 记录

来源：mitmproxy 抓取 bitfan_user/5.40.2 (os/26.4.2) 实测，2026-12-08。

## 零、免 App 鉴权（2026-12-08 实测修正，bit_fan 项目据此实现）

**结论：整个流程不需要手机 App，也不需要 `access_token`。**

| 凭证 | 作用 | 有效期 | 续期方式 |
|---|---|---|---|
| `_bitfan_session`（网页登录 cookie） | 长期凭证 | 7 天，**每次请求自动再续 7 天** | 7 天内跑过一次即永不过期 |
| `jwt`（cookie） | `user-api.bitfan.id` 的唯一鉴权凭证 | 1 小时（`exp - iat = 3600`） | 带 `_bitfan_session` 请求任意 bitfan.id 页面，服务端 `Set-Cookie` 重新签发 |

实测要点：

1. **只带 `Cookie: jwt=<jwt>` 即可访问全部 user-api 接口**（`/current_user`、
   `/current_user/follows`、`/stocks/{slug}/chatrooms`、`/stocks/{slug}/chatroom/chats` …）。
   早期「必须同时带 Bearer」的结论不成立——Bearer 可以完全不带。
2. 只带 `_bitfan_session`（不带 jwt）访问 user-api → **401 Unauthorized**。
3. 带 `_bitfan_session` 请求 `https://bitfan.id/`（或 `/mypage`、甚至不存在的路径）
   → 响应里同时下发新的 `jwt`（1 小时）和新的 `_bitfan_session`（7 天后过期）。
4. `/oauth/token` 的 `grant_type=refresh_token` **不带 client_secret 会 401 invalid_client**，
   App 的 client_secret 拿不到，所以 App token 这条路不可持续——**直接用网页会话即可**。
5. 登录只需一次：邮箱 + 密码走 `/users/sign_in`（见第一节），拿到
   `_bitfan_session` 后即可长期复用；`bit_fan` 会把它存进 `session.json`。

请求头模板（最终版）：

```
Cookie: jwt=<jwt>
User-Agent: bitfan_user/5.40.2 os/26.4.2
Accept: */*
Accept-Language: ja
```

---

## 基础信息

| 项 | 值 |
|---|---|
| API 域名 | `https://user-api.bitfan.id` |
| 站点域名 | `https://bitfan.id` |
| 媒体 CDN | `https://bitfan-id.s3.ap-northeast-1.amazonaws.com` |
| 鉴权 | `Authorization: Bearer <access_token>` |
| UA | `bitfan_user/5.40.2 os/26.4.2` |
| 响应格式 | JSON，UTF-8 |

**重要**：`user-api.bitfan.id` 对中国大陆出口 IP 返回 403（`server: awselb/2.0`，
AWS WAF 拦截），必须走境外代理（日本节点）。`bitfan.id` 主站不受限。

### 请求头模板

```
Authorization: Bearer <access_token>
User-Agent: bitfan_user/5.40.2 os/26.4.2
Accept: */*
Accept-Language: ja
Cookie: jwt=<站点 jwt，可选>
```

---

## 一、登录与鉴权

### POST /oauth/token

用 authorization_code 换 token。App 自带 client_secret（CLI 侧拿不到，
靠 mitmproxy 注入登录态让 App 自己完成换 token）。

请求体（`application/x-www-form-urlencoded`）：

```
grant_type=authorization_code
code=<authorize 回调里的 code>
client_id=8884846d522e32f41c21c33446a5b57408f9a222ed6471d90ed829e2b330df4d
client_secret=<App 内置，未知>
redirect_uri=bitfanuser://login
```

响应 200：

```json
{
  "access_token": "<已脱敏，40 位随机串>",
  "token_type": "Bearer",
  "expires_in": 3600,
  "refresh_token": "<已脱敏，40 位随机串>",
  "scope": "app openid",
  "created_at": 1796664447,
  "id_token": "eyJ0eXAiOiJKV1Qi..."
}
```

- `expires_in` = 3600（1 小时），需用 `refresh_token` 续期。
- 不带 client_secret 时返回 401 `invalid_client`。

### 授权流程（网页侧）

```
GET  /oauth/authorize?client_id=...&redirect_uri=bitfanuser%3A%2F%2Flogin
     &response_type=code&scope=app%20openid&state=<UUID>&app=bitfanuser&layout_type=app
  → 未登录：302 /users/sign_in?layout_type=app&app=bitfan
  → 已登录：302 bitfanuser://login?code=<code>&state=<原样返回>
```

登录四步（账号密码方式）：
1. `GET /oauth/authorize` → 302 到 `/users/sign_in`，下发 `_bitfan_session`
2. `GET /users/sign_in` → 从表单取 `authenticity_token`
3. `POST /users/sign_in?app=bitfan&layout_type=app`
   （body: `authenticity_token` + `user[email]` + `user[password]`；
   **必须带 `Origin` 和 `Referer`，否则 400**）→ 302 回 authorize
4. 再 `GET /oauth/authorize` → 302 得到 code

授权地址**不带浏览器 UA 会被 nginx 403**。

---

## 二、当前用户

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/current_user` | 当前用户信息 |
| GET | `/current_time/now` | 服务器当前时间 |
| GET | `/current_user/follows?per=21&sort=live` | **关注的站点列表** |
| GET | `/current_user/system_notifications/latest_critical?device=app` | 重要通知 |
| GET | `/current_user/notification_messages/unread_count` | 未读数 |
| GET | `/campaigns` | 活动列表 |

### GET /current_user/follows

参数：`per=21`（每页）、`sort=live`（直播优先）。另有分页 `page`。

响应：

```json
{
  "owners": [
    {
      "id": <owner_id A>,
      "code": "<owner_code A>",
      "name": "<站点 A 名称>",
      "country": "JP",
      "language": "ja",
      "thumbnail_url": "https://.../cache/xxx.png",
      "now_on_air_flag": false,
      "stock": {
        "id": <stock_id A>,
        "code": "example-a",
        "name": "<站点 A 名称>",
        "official_url": "https://example-a.bitfan.id",
        "cover_image": {"default": "...", "wide": "...", "wide_app": "..."},
        "icon_image": {"default": "...", "w640h960": "..."},
        "genre": {"key": "entertainment", "value": "芸能・エンタメ"},
        "follow_status": true,
        "fanclub": null,
        "services": []
      }
    }
  ],
  "meta": {"current_page": 1, "next_page": 0, "prev_page": 0,
           "total_pages": 1, "total_count": 3}
}
```

**两套标识，务必区分**：

| 字段 | 示例 | 用途 |
|---|---|---|
| `owner.code` | `<owner_code A>` | 20 位 hex，用于 `/v2/base/owners/{code}`、`/owners/{code}/...` |
| `stock.code` | `example-a` | 子域 slug，用于 `/stocks/{slug}/...`、`/fanclubs/{slug}/...` |

`meta.total_count` 是总数，`total_pages` 决定翻页。

---

## 三、站点详情（进入某个 fanclub 时）

以 `example-a` / `<owner_code A>` 为例。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/v2/base/owners/{owner_code}?feed_owner=true` | 站点完整信息 |
| GET | `/current_user/stocks/{owner_code}/membership?feed_owner=true` | 我的会员状态 |
| POST | `/current_user/stocks/{owner_code}/visit?feed_owner=true` | 记录访问（空 body） |
| GET | `/owners/{owner_code}/stats/tip` | 打赏统计 |
| GET | `/stocks/{slug}/chatrooms?chat_type=group,private&results=all&skip_unread_count=true` | 聊天室列表 |
| GET | `/stocks/{slug}/chatrooms/total_unread_count?chat_type=group,private` | 未读总数 |

### GET /v2/base/owners/{owner_code}

顶层 keys：`feed_owner` / `stock` / `fanclub` / `pro` / `sns_accounts` /
`external_services` / `translate_result`。

- `feed_owner`：`id` / `code` / `name` / `country` / `language` / `thumbnail_url`
- `stock`：`id` / `code`(slug) / `official_url` / `cover_image` / `icon_image` /
  `genre` / `follower_count` / `active_chatroom_count` / `pro_owner`
- `fanclub`：`id` / `name` / `subdomain_name`(slug) / `official_url` /
  `published_status`(`opened`) / `published_at` / `base_background_color`
- `pro.courses[]`：会员等级，含 `name` / `label` / `tier` /
  `disclosure_scope_code` / `free_membership`

### GET /current_user/stocks/{owner_code}/membership

```json
{
  "pro": {
    "member_courses": [
      {"name": "<站点 A 免费会员名>", "tier": 2,
       "disclosure_scope_code": "member_<slug>_free",
       "end_datetime": null, "is_free": true},
      {"name": "<站点 A 付费会员名>", "tier": 1,
       "disclosure_scope_code": "member_<slug>_mc",
       "end_datetime": "<付费会员到期时间>", "is_free": false}
    ]
  },
  "followed": true,
  "total_point": <点数>,
  "available_point": <点数>
}
```

`disclosure_scope_code` 是内容可见范围的判定依据（免费/付费会员）。

### GET /stocks/{slug}/chatrooms

参数：`chat_type=group,private`（逗号需 URL 编码为 `%2C`）、`results=all`、
`skip_unread_count=true|false`。

**注意**：App 启动时用 `skip_unread_count=true`，**此时 `unread_count` 恒为 0**；
要真实未读数必须用 `skip_unread_count=false`（进站点时会再调一次）。

响应：`{"chatrooms": [...], "meta": {"current_page","next_page","prev_page","total_pages","total_count"}}`

#### chatrooms[] 元素结构（站点 A 实测）

```json
{
  "id": <chatroom_id 2>,
  "stock": {"id": <stock_id A>, "code": "example-a", "name": "<站点 A 名称>",
            "icon_image": {"default": "https://...xxx", "w640h960": "https://...xxx"}},
  "name": "<聊天室 2>",
  "agora_channel_name": "<agora_channel_uuid>",
  "thumbnail": "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/xxx.xxx",
  "status": true,
  "disclosure_scope": "paid",
  "disclosure_scope_code": "member_<slug>_mc",
  "postable_image": true,
  "postable_video": true,
  "postable_message": true,
  "members_viewable": false,
  "unread_count": 90,
  "authorized": true,
  "notified": true,
  "latest_read_chat_content_id": <latest_read_content_id>,
  "registration_url": null,
  "own_flag": false,
  "primary_owner_flag": false,
  "subowner_flag": false,
  "course_data": { "id": -1, "name": "<站点 A 付费会员名>", "label": "<站点 A 付费会员名>限定",
                   "tier": 1, "disclosure_scope_code": "member_<slug>_mc",
                   "course_payment_methods": [{"name": "<站点 A 付费会员名>", "price": 600}],
                   "have_members": true, "free_membership": false, ... },
  "tippable": false,
  "feed_owner_code": "<owner_code A>",
  "multiple_course_flag": false,
  "description": "聊天室说明（\\n 换行）",
  "tag_list": [],
  "chat_type": "group"
}
```

关键字段：

| 字段 | 说明 |
|---|---|
| `unread_count` | 未读数，**仅 `skip_unread_count=false` 时有效** |
| `latest_read_chat_content_id` | 已读到的最后一条消息 id（分页/增量基准） |
| `notified` | 是否开了消息提醒 |
| `authorized` | 是否有权进入（付费聊天室需对应会员） |
| `postable_image` / `postable_video` / `postable_message` | 允许发什么 |
| `agora_channel_name` | **聊天走 Agora SDK**（UUID 形式频道名） |
| `disclosure_scope_code` | 如 `member_<slug>_mc`（付费会员） |
| `course_data` | 所属会员等级详情（`price` 600 日元/月） |
| `chat_type` | `group` / `private` |

站点 A 两个聊天室实测：

| id | 名称 | unread | postable_video | agora_channel |
|---|---|---|---|---|
| <chatroom_id 1> | <聊天室 1> | 9 | false | `<agora_channel_uuid>` |
| <chatroom_id 2> | <聊天室 2> | 90 | **true** | `<agora_channel_uuid>` |

合计 99 条未读，与 App 显示一致。
`/stocks/example-a/chatrooms/total_unread_count?chat_type=group%2Cprivate`
返回 `{"unread_count": 90}`（只算了 <聊天室 2>，与列表相加 99 不一致，
说明该接口统计口径与列表不同，**应以列表为准**）。

### 聊天消息：GET /stocks/{slug}/chatroom/chats ★

> **是 `chatroom`（单数）不是 `chatrooms`（复数）**——之前一直 404 就是这个原因。

参数（全部必填）：

| 参数 | 说明 |
|---|---|
| `chatroom_id` | 聊天室 id（如 <chatroom_id 2>） |
| `current_chat_content_id` | 游标，**用 `chat_contents[].id`，不是 chat id** |
| `exclude_current_chat_content` | `true` = 不含游标那条；`false` = 含 |
| `lang` | `ja` |
| `max_index` | 首次加载用 `30`；**往前翻页用 `0`** |
| `since_index` | `30` |
| `status` | `active` |

**翻页规则（App 实测 + bit_fan 补充验证）**：

`current_chat_content_id` 是游标，`max_index` = 游标**之后（更新）**取多少条，
`since_index` = 游标**之前（更旧）**取多少条：

- 进入聊天室首屏：`current_chat_content_id={latest_read}`、
  `exclude_current_chat_content=false`、`max_index=30`、`since_index=30` → 返回 61 条
  （游标前后各约 30 条）
- 往**旧**翻页：`exclude_current_chat_content=true`、**`max_index=0`**、`since_index=30`，
  `current_chat_content_id` 设为**上一页 `chat_contents[].id` 的最小值** → 每次 30 条
- 往**新**翻页：`exclude_current_chat_content=true`、**`max_index=30`**、`since_index=0`，
  游标设为上一页 `chat_contents[].id` 的最大值 → 每次 30 条，到头返回空
- **完全不带游标参数**：直接返回最新一页（实测 11 条）
- 到底时返回不足 30 条，再翻返回空；`meta.oldest_id` 是全房间最老的 **chat id**，
  可用来判断是否已经翻到头

> **坑**：把 `max_index` 保持 30 会导致返回同一批数据、翻不动；
> 游标用 chat id 而非 `chat_contents[].id` 会跳过大段历史。

响应：`{"chats": [...], "meta": {...}}`

`meta`：`{"current_count","max_id","min_id","latest_id","oldest_id"}`
（都是 **chat id**，不是 content id；`oldest_id` 是全房间最老一条）

#### chats[] 元素结构

```json
{
  "id": <chat_id>,
  "user": {"id": <user_id>, "nickname": "<艺人昵称>",
           "profile_image": "https://bitfan-id.s3.../xxx.jpeg", "active": true},
  "type": "ChatImage",
  "chat_contents": [ { ...见下 } ],
  "own_flag": false,
  "owner_flag": true,
  "created_at": "2026-12-07 19:58:47"
}
```

| 字段 | 说明 |
|---|---|
| `type` | `ChatMessage`（文本）/ `ChatImage`（图片）/ `ChatVideo`（视频） |
| `owner_flag` | **true = 艺人本人发的** |
| `own_flag` | true = 自己发的 |
| `user.nickname` / `profile_image` | 发送者昵称 / 头像 |

#### chat_contents[] 元素

文本消息（`ChatMessage`）：

```json
{
  "id": <content_id>, "status": "active", "type": "ChatMessage",
  "reaction": {"id": null, "is_already": false, "reaction_type": null, "count": 22,
               "reactions": [{"reaction_type": "pien", "count": 1},
                             {"reaction_type": "good", "count": 21}],
               "owners": []},
  "created_at": "2026-12-07T18:34:21.000+09:00",
  "reply": {"id": <content_id>, ...},
  "mentions": [], "links": [],
  "body": "本文", "language": "ja",
  "translatable": true, "translated_body": null
}
```

`reaction.reaction_type` 取值：`laughter` / `pien` / `party` / `good` / `heart` / `sad`。

图片消息（`ChatImage`）——**媒体下载入口**：

```json
{
  "id": <content_id>, "status": "active", "type": "ChatImage",
  "reaction": {...},
  "created_at": "2026-12-07T19:58:47.000+09:00",
  "image_url": "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/xxx.xxx?X-Amz-...&X-Amz-Expires=900&...",
  "image_width": 4032, "image_height": 3024,
  "thumbnail_url": "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/xxx.jpeg?X-Amz-...",
  "thumbnail_width": 1000, "thumbnail_height": 750
}
```

**关键点**：

1. `image_url` 是**原图**（4032×3024 级别），`thumbnail_url` 是 1000px 缩略图。
2. 两者都是 **AWS S3 预签名 URL，`X-Amz-Expires=900` → 15 分钟过期**，必须现取现下。
3. **无需额外鉴权**，签名在 URL 里，`curl -A UA <url>` 直接 200。
4. `image_url` 的扩展名是 **`.xxx`**（未知），但实际 `Content-Type: image/jpeg`，
   下载时按 jpg 保存即可。
5. bucket 是 `bitfan-id.s3.ap-northeast-1.amazonaws.com`（与記事图同一个，
   ）。
6. 一条 chat 可含**多个** `chat_contents`（如 chat 7038547 发了 2 张图）。

实测（<聊天室 2>，448 条去重）：`ChatMessage` 441 / `ChatImage` 7（去重后 6 张）。
`owner_flag: true` 的图片 3 张，均为 4032×3024。

视频消息（`ChatVideo`）——**媒体下载入口**：

```json
{
  "id": <content_id>, "status": "active", "type": "ChatVideo",
  "reaction": {...},
  "created_at": "2026-01-13T16:55:55.000+09:00",
  "video_url": "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/xxx.mp4",
  "video_thumbnail_url": "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/xxx.jpg",
  "video_width": 854, "video_height": 1518
}
```

**关键点**：

1. 字段名与图片**完全不同**：`video_url` / `video_thumbnail_url` / `video_width` /
   `video_height`；`image_url` / `thumbnail_url` 在视频消息里是空串。
2. `video_url` 是**不带预签名的公开直链**（无 `X-Amz-*` 参数），**不会过期**，
   裸 `curl` 直接 200；`video_thumbnail_url` 同样如此。
3. 实际 `Content-Type: application/mp4`（不是 `video/mp4`），扩展名以 `.mp4` 结尾。
4. 视频体积较大（实测单条 0.2 ~ 5.4 MB），建议流式下载而非整体读入内存。
5. 聊天室是否允许发视频看 `chatrooms[].postable_video`。

> **注意**：早期若用「把结构体重新 `json.Marshal` 一遍」的方式生成 content 的原始
> JSON 快照，`video_url` 这类结构体未覆盖的字段会被丢掉。必须直接保留接口返回的
> 原始 JSON，否则库里会缺视频地址。

### 聊天相关其他接口

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/stocks/{slug}/chatrooms/{id}/pinned_chat_contents` | 置顶消息 |
| GET | `/stocks/{slug}/chatroom` | 聊天室详情（单数） |
| PUT | `/stocks/{slug}/chatroom/read` | 标记已读 |
| GET | `/stocks/{slug}/owner_list` | 艺人（owner）列表 |
| GET | `/stocks/{slug}/courses` | 会员等级列表 |
| GET | `/stocks/blocks` | 屏蔽列表 |
| GET | `/current_user/mutes` | 静音列表 |
| POST | `/current_user/agora/authorize` | **Agora 聊天鉴权**（返回 Agora token） |

`/current_user/agora/authorize` 印证了聊天走 **Agora SDK**——但消息内容本身
仍通过上述 HTTP 接口拉取（历史消息），实时推送才走 Agora。

### 会员状态：GET /current_user/stocks/{owner_code}/membership?feed_owner=true

站点 A（`pro` 型站点）实测：

```json
{
  "pro": {
    "member_courses": [
      {"name": "<站点 A 免费会员名>", "tier": 2,
       "disclosure_scope_code": "member_<slug>_free",
       "end_datetime": null, "is_free": true},
      {"name": "<站点 A 付费会员名>", "tier": 1,
       "disclosure_scope_code": "member_<slug>_mc",
       "end_datetime": "<付费会员到期时间>", "is_free": false}
    ]
  },
  "followed": true,
  "total_point": <点数>,
  "available_point": <点数>
}
```

有 `member_courses` 即表示已加入会员；`is_free: true` 是免费档。
付费档 `member_<slug>_mc` 对应聊天室的 `disclosure_scope_code`。

`/current_user/notification_messages/unread_count` 返回 `{"unread_count": 0}`，
与聊天室未读（99）是**两套独立计数**。

---

## 四、記事（文章）与ライブ配信（直播）列表 ★

### 記事：GET /current_user/stocks/{stock_code}/feed_contents

参数：`limit=20`

> **注意**：这里的路径参数是 `stock.code`（如 `<stock_code B>`），
> **不是** `fanclub.subdomain_name`（`example-b`）。两者可能完全不同，
> 务必从 `/v2/base/owners/{owner_code}` 的 `stock.code` 取。

响应（站点 B 实测，20 条）：

```json
{
  "contents": [ { ...见下 } ],
  "article_meta": {
    "current_count": 20,
    "max_published_at": 1794564000,
    "min_published_at": 1782867600,
    "first_id": <content_id>,
    "last_id": <content_id>
  }
}
```

`article_meta` 的 `max_published_at` / `min_published_at`（Unix 秒）与
`first_id` / `last_id` 是**游标式分页**字段，用于向前/向后加载更多。

#### contents[] 元素结构（已确认）

```json
{
  "id": <content_id>,
  "via_id": "<via_id>",
  "via": "bitfan_club",
  "via_name": "Bitfan",
  "sub_tags": [],
  "title": "<記事标题>",
  "sanitized_body": "正文纯文本（\\r\\n 换行）",
  "image_url": "https://bitfan-id.s3.ap-northeast-1.amazonaws.com/store/xxx.jpg",
  "published_at": "2026-11-13T19:00:00.000+09:00",
  "language": "ja",
  "display_language": "ja",
  "content_like_count": 33,
  "is_content_liked": false,
  "tip_count": 0,
  "comment_count": 0,
  "authorized": true,
  "permanent_url": "https://example-b.bitfan.id/contents/<via_id>",
  "subdomain_url": "https://example-b.bitfan.id/contents/<via_id>",
  "comment_permission": false,
  "web_edited": true,
  "disclosure_scope_code": "all",
  "authorized_by_disclosure_scope": true,
  "authorized_by_point": null,
  "authorized_by_serial_code": null,
  "point_authority": null,
  "medias": []
}
```

关键字段：

| 字段 | 说明 |
|---|---|
| `id` | 記事 id（分页游标用） |
| `via_id` | 网页侧 contents id，出现在 `permanent_url` 里 |
| `via` | 来源：`bitfan_club`（也可能有 `twitter` 等） |
| `title` / `sanitized_body` | 标题 / 正文纯文本 |
| `image_url` | 封面图（S3） |
| `permanent_url` / `subdomain_url` | 記事网页地址 |
| `disclosure_scope_code` | 可见范围：`all`=公开，`bitfan_course_{id}`=需特定会员 |
| `authorized` | **当前账号是否有权查看**（false 表示需付费会员） |
| `authorized_by_disclosure_scope` / `_by_point` / `_by_serial_code` | 授权来源 |
| `medias` | **音视频/附件列表**——站点 B 20 条全为空，结构待确认 |

实测分布（站点 B 20 条）：`via` 全为 `bitfan_club`；
`disclosure_scope_code` 为 `all` 18 条、`bitfan_course_<course_id 1>` 2 条；
`authorized` true 18 条、false 2 条（对应付费会员内容）。
若账号未加入任何 course（`membership.club.member_courses` 为空），付费記事就拿不到正文。

### 記事详情：GET /club/contents/{via_id}

> **路径参数是 `via_id`（网页侧 id，出现在 `permanent_url` 里），不是列表里的 `id`。**
> 列表 `id=<content_id>` → `via_id=<via_id>`；用 `id` 请求会 404。

响应：`{"content": {...}, "translate_result": {"status": false, "message": null}}`

`content` 字段比列表多出：`fanclub` / `stock` / `feed_owner_code` / `tag` /
`unpublished_at` / `disclosure_scope` / `translated_languages` /
`available_payment_with_app` / `available_payment_with_web` /
`image_downloadable` / `restrict_course_name` / `restrict_course_id` /
`restrict_course_tier` / `restrict_course_is_free` / `restrict_courses`。

**详情接口不含 `body`（HTML）**，只有 `sanitized_body`。
`medias` 在详情里是 `null`（列表里是 `[]`）。

> **正文图片怎么拿**：2026-12-09 实测 `/owners/{code}/contents?limit=100` 里
> 虽然带 `body` 键，但 89 篇全部是空串；`sanitized_body` 是纯文本，`<img>` 被剥掉。
> 正文图只存在于站点网页 `https://{sub}.bitfan.id/contents/{via_id}` 的
> `<div class="p-clubArticle__content">…</div>` 内（实测带登录 cookie 才能拿到付费正文）。
> 该容器外的封面、头像与上下篇导航缩略图都要排除，否则会抓错图。
> bit_fan 的做法：对已授权的記事，在正文或导航还没抓过时取一次网页，
> 把容器内 HTML 存进 `articles.body`，再由既有 `<img>` 解析下载到
> `articles/body_images/`，导出离线页时替换成本地相对路径。
>
> **正文里的 Vimeo 视频**：2026-12-09 实测記事 298607 的正文是
> `<iframe src="//player.vimeo.com/video/1115500288">`（5 秒短片，owner=Bitfan）。
> 该视频**没有 progressive mp4 直链**，配置接口 `player.vimeo.com/video/<id>/config`
> 的 `request.files` 只有 DASH/HLS 分离流，需 yt-dlp 拉流并用 ffmpeg 合并。
> 视频有 bitfan 域名限制：下载须给 yt-dlp 传 Referer，实测 `https://www.bitfan.id/`
> 即可（无需单篇記事 URL）。bit_fan 用 `--add-header Referer:https://www.bitfan.id/`
> \+ `--proxy <项目代理>` + `bestvideo+bestaudio --merge-output-format mp4`，
> 产物存 `articles/body_videos/yyyyMMdd_HHmmss_vimeo_<id>.mp4`，导出时把 iframe
> 换成 `<video src="body_videos/...">` 离线播放；本机无 yt-dlp/ffmpeg 时跳过下载、
> 离线页保留原 iframe 在线播放。
>
> **上/下篇导航**：原文网页底部的 `c-clubPaginationA`（New articles / Old posts）
> 不是接口字段。2026-12-09 用全量 89 篇核对：**每个分类各有一条时间线**——
> 166 条指向全部指向同 Tag 的記事，跨 Tag 的 6 条也只发生在 `Infomation` 与
> `Information` 之间（同一分类的两种拼写）。因此 bit_fan 抓网页时一并记录两个
> `<a class="c-clubPaginationA__prev/next" href="/contents/{via_id}">` 的指向，
> 存进 `articles.nav_prev_via` / `nav_next_via`（`nav_fetched` 标记是否已抓过，
> 避免对确实无导航的首尾篇反复重抓）。
> 导出时按 via_id 关联到本地文章，缩略图复用邻居已下载的封面，链接指向本地 HTML；
> 目标 via_id 不在本地时该侧留空。老数据（`nav_fetched=0`）降级为同 Tag 相邻导航。
>
> **nav_head 标记与回查**：网页上没有 `New articles` 指向的記事，说明它当时是
> **自己分类里最新的一篇**（只有 `Old posts`）。这类記事的 prev 指向会随着新記事发布
> 而改变，所以抓导航时置 `articles.nav_head=1`；同步时若发现本轮有本地没有的新記事，
> 就把所有 `nav_head=1` 的記事回抓一次网页、更新导航（实测同时段最多 3 篇，
> 回查开销可忽略）。回查后若该篇已经不是最新，`nav_head` 自动落回 0。
> 现有库可一次性回填：`UPDATE articles SET nav_head=1 WHERE nav_fetched=1 AND nav_prev_via=''`。

关联接口（点开記事时 App 会一起调）：

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/club_contents/{via_id}/tip_histories` | 打赏记录 `{histories, meta}` |
| GET | `/club/contents/{via_id}/comments` | 评论 `{comments, meta}`（含 `total_comment_count`） |
| POST | `/current_user/bypass_webview` | 跳过 WebView 标记（空 body） |
| GET | `https://{subdomain}.bitfan.id/contents/{via_id}?layout_type=app_v2` | WebView 页面 |

**未授权时**（`authorized: false`）`body` 和 `sanitized_body` 都被清空为 `""`，
`image_url` 可能仍返回（作为封面）。

### 記事列表（公开版）：GET /owners/{owner_code}/contents?limit=50

比 `feed_contents` 字段更全，**单条含 `body`（HTML）**：
`owner` / `via_url` / `content_type` / `tag` / `body` / `unpublished_at` /
`disclosure_scope` / `image_downloadable` / `like_count` / `restrict_courses` 等。

**分页实测**：`page` / `offset` / `last_id` / `max_id` / `min_published_at` /
`cursor` 等参数**全部无效**（永远返回第一页）；但 `limit` 可以调大——
站点 B `limit=100` 一次返回全部 89 条（`limit=200/500` 结果相同）。
`bit_fan` 因此直接用 `limit=100` 一次拉全。

实测（站点 B limit=50）：`contents` 返回 50 条，`via` 全为 `bitfan_club`，
`tag` 分布 `Information` 35 / `ぎゃらりー` 8 / `チケット` 7；
`disclosure_scope_code` 为 `all` 35 / `bitfan_course_<course_id 1>` 12 / `bitfan_course_<course_id 2>` 3。
**`content_type` 全为 null，`body` 全为空字符串，`medias` 全为空数组**——
記事本身的 `medias` 恒为空。

`ぎゃらりー`（画廊）标签的 8 条全部是 `bitfan_course_<course_id 1>` + `authorized: false`，
未授权时 `body` / `sanitized_body` 为空、`medias` 为 `[]`、仅 `image_url` 封面可拿。

### ライブ配信：GET /fanclubs/{subdomain_slug}/broadcastings

> 这里的路径参数是 `fanclub.subdomain_name`（如 `example-b`），
> 与 `feed_contents` 用的 `stock.code` 不同。

参数：`page`、`per`（offset 式分页）。
响应 `{"broadcastings": [...], "meta": {...}}`，元素结构与 `now_on_air` 完全相同
（实测：直播进行中时列表会包含当前这场；已结束但留有回放的场次也在列表里）。

### ライブ配信（当前直播中）：GET /fanclubs/{subdomain_slug}/broadcastings/now_on_air

`{"broadcasting": null}` 表示当前无直播；有值时的结构（实测）：

| 字段 | 说明 |
|---|---|
| `id` | 数字 ID（**不能**用于取详情，详情必须用 `url_token`） |
| `url_token` / `url` | 直播页 `https://{sub}.bitfan.id/broadcastings/{url_token}` |
| `guest_url_token` | 直播进行中存在，**下播后该键直接消失**（API 与网页路径均 404） |
| `title` / `description` | 标题 / 说明 |
| `type` | **实测只有 `RadioBroadcasting`（电台）**。`VimeoBroadcasting` / `AgoraBroadcasting` / `AgoraMediaGatewayBroadcasting` 是接口文档里的其他取值，**从未在真实响应里出现过** |
| `status` / `status_name` | `on_air` / `配信中` → 下播后 `successful` / `配信終了` |
| `scheduled_start_datetime` / `actual_start_datetime` | 带 `+09:00` 偏移；**没有结束时间字段** |
| `disclosure_scope` / `disclosure_scope_code` | 与記事同一套 scope（付费直播形如 `bitfan_course_<id>`） |
| `authorized` | 当前账号是否已授权观看（未授权时播放器不渲染） |
| `thumbnail` / `original_thumbnail` | S3 地址，扩展名可能是占位 `.xxx`，实测为 JPEG |
| `broadcasting_archive` | 回放信息，见下表 |
| `host_ids` | 仅详情接口返回；**下播后变成 `[]`** |
| `tippable` / `pro_course_data` / `permitted_platform` / `orientation` / `currently_active_campaign_code` / `view_count_displayable` | 其余元信息 |

`broadcasting_archive`（回放）—— **只有下划线字段，实测没有 `audioUrl` 驼峰**：

| 字段 | 说明 |
|---|---|
| `upload_status` | `init`（回放尚未生成）→ `success`（已生成）。实测下播后约 **84 秒**变 `success` |
| `show_status` | 下播后由 `false` 变 `true` |
| `show_start_datetime` | 回放**上架**时刻（≈下播时刻，截到分） |
| `show_end_datetime` | 回放**下架**时刻 = `show_start` + **24 小时**。**不是直播结束时间** |
| `url` | `https://{sub}.bitfan.id/broadcastings/{token}/broadcasting_archive`，是**需要登录 cookie 的 HTML 页**，不带 cookie 一律 401，**不能当媒体直链** |
| `src_url` | 真正的媒体直链：S3 预签名（`X-Amz-Expires=86400`），**每次请求 detail 都会重签**；旧签名在有效期内仍可用（不是一次性） |
| （无视频字段） | 视频型回放的 `videoId` / `privacyHash` **未观察到**，代码不解析 |

回放页 / 直播页里的备用取址方式（都需要带 cookie）：

- 回放页：`<audio id="audipPlayer" src=...>` —— 注意 **`src=` 后面没有引号**，且 `&` 被转义成 `&amp;`，取出来必须 `html.UnescapeString`，否则请求 400。
- 直播页：`data-archive-audio-url="..."`（同样有 `&amp;` 转义）、`data-archive-active="1"`、`data-archive-finished="0"`、`data-archive-start-datetime`。

预签名的两个坑：**HEAD 一律 403**（签名绑定 HTTP 方法），GET + `Range` 正常返回 206 —— 不要用 HEAD 探活，续传要靠 `Range`。

### 直播详情：GET /fanclubs/{subdomain_slug}/broadcastings/{url_token}

比 `now_on_air` 多一个 `host_ids`。用数字 `id` 取详情会 404，必须用 `url_token`。

### 直播状态（轻量轮询）：GET /fanclubs/{subdomain_slug}/broadcastings/{url_token}/status

```json
{ "status": "on_air" }      // 直播中
{ "status": "successful" }  // 已结束（**不是 off_air**）
```

轮询开播 / 下播最省流量的接口，但**比 detail 和直播页 HTML 滞后约 36 秒**；
只轮它会晚约 40 秒才收尾。下播判断建议用白名单 `== "successful"`，不要用 `!= "on_air"`。

### 直播评论与打赏：GET /fanclubs/{subdomain_slug}/broadcastings/{url_token}/broadcasting_comments

参数：`page`、`order=latest|oldest`、`only_tip=1`（只看打赏）。
`per` / `limit` **无效**，固定每页 100 条。

响应 `{"broadcasting_comments": [...], "meta": {...}}`，元素字段：

| 字段 | 说明 |
|---|---|
| `id` | 评论 ID |
| `user{id, nickname, profile_image, profile_image_name, active}` | 发送者（`profile_image_name` 是额外的头像文件名） |
| `own_flag` / `owner_flag` | 是否我发的 / 是否 fc 主发的 |
| `body` | 正文 |
| `heart_count` | 点赞数（可为空） |
| `amount` / `currency` | **非空即为打赏** |
| `campaign_id` / `campaign_code` | 关联活动 |
| `created_at` | 带 `+09:00` 偏移 |

同一路径 `POST` 可发评论（bit_fan 只读，不发）。

**`meta.total_pages` 不可信**：实测每翻一页 `total_pages` 都等于 `current_page + 1`，
只有最后一页才等于真实总页数（一场直播实测 24 页 / 2301 条，第 1 页却报 `total_pages=2`）。
翻页终止条件**只能信 `meta.next_page`**。

### 播放器与媒体传输（实测）

- **电台型（`RadioBroadcasting`）直播中走 Agora WebRTC**（SRTP 加密）：
  页面用 `POST /current_user/agora/authorize`（`role` 取 `subscriber`）换取观众 token，
  没有任何可直连的 m3u8 / rtmp / 第三方播放器地址；直播页 HTML 里也没有流地址。
  只有下播后 `broadcasting_archive.src_url` 才是音频直链。
- **视频型直播（Vimeo / HLS）没有任何实测依据**：2026-12-08 核对了关注的 3 个 fc，
  历史上全部直播只有 1 场，类型 `RadioBroadcasting`。直播页 HTML 里
  `data-type="RadioBroadcasting"`、带 Agora `data-pubkey` / `data-channel-name`，
  **没有 `data-video-id` / `data-event-id`，一个 vimeo 字样都没有**
  （`data-privacy-hash` 存在但为空值；页面里唯一的 iframe 是 Google Tag Manager）。
  因此 bit_fan **没有实现**视频型下载路径，等真的遇到再补。
- 未授权（`authorized=false`）时播放器区域根本不渲染，因此拿不到任何流信息。

### 试过但不存在（404 / 403）

`/broadcastings/{id}`、`.../{id}/comments`、`.../{id}/tips`、`.../{token}/chats`、
`.../archives`、`.../{id}/archive`、`/v2/fanclubs/{sub}/broadcastings`、
`/fanclubs/{sub}/live`、`/stocks/{code}/broadcastings`；
`/current_user/broadcastings` 返回 403。

另外对单场直播的 42 条猜测子路径全部 404：`broadcasting_hearts` / `hearts` /
`broadcasting_tips` / `tips` / `broadcasting_campaigns` / `campaigns` /
`broadcasting_guests` / `guests` / `viewers` / `broadcasting_viewers` /
`broadcasting_archive` / `archive` / `broadcasting_archives` / `replay` /
`broadcasting_reactions` / `reactions` / `broadcasting_stamps` / `broadcasting_polls` /
`polls` / `broadcasting_qa` / `broadcasting_questions` / `broadcasting_tickets` /
`tickets` / `broadcasting_entry` / `entry` / `broadcasting_status` / `timeline` /
`broadcasting_timeline` / `chat` / `broadcasting_chats` / `guest` / `guest_url`。

**结论：live 相关只有 5 个接口** —— `broadcastings`（列表）、`now_on_air`、
`broadcastings/{token}`（详情）、`broadcastings/{token}/status`、
`broadcastings/{token}/broadcasting_comments`。

列表接口的 `?status=` **过滤参数被忽略**（`?status=successful` 与 `?status=on_air` 返回完全相同的结果）。

---

## 四之二、站点详情的两类会员体系

`/v2/base/owners/{owner_code}` 的顶层 keys 因站而异：

| 站点类型 | 顶层 keys |
|---|---|
| 站点 A（pro 站） | `feed_owner` / `stock` / `fanclub` / **`pro`** / `sns_accounts` / `external_services` / `translate_result` |
| 站点 B（club 站） | `feed_owner` / `stock` / `fanclub` / **`club`** / `sns_accounts` / `external_services` / `translate_result` |

对应地，`membership` 响应里也是 `pro.member_courses` 或 `club.member_courses`。
**代码里要同时兼容两种结构。**

### club.courses[] / pro.courses[] 元素

```json
{
  "id": <course_id 1>,
  "name": "<会员等级 1>",
  "label": "<会员等级 1>以上",
  "description": "<div style=...>HTML</div>",
  "tier": 2,
  "disclosure_scope_code": "bitfan_course_<course_id 1>",
  "scheduled_to_close_at": null,
  "sanitized_description": "纯文本",
  "description_for_app": "<!doctype html>...完整 HTML 文档（App 内嵌 WebView 用）",
  "available_payment_with_app": true,
  "available_payment_with_web": true,
  "open_datetime": "...",
  "app_product_code": "...",
  "published": true
}
```

`disclosure_scope_code` 与記事的 `disclosure_scope_code` 对应，
用于判断某篇記事需要哪个会员等级。

站点 B 两档：`<会员等级 1>`(id=<course_id 1>, tier=2)、`<会员等级 2>`(id=<course_id 2>, tier=1)。

### 站点标识三件套（站点 B 实测）

| 用途 | 字段 | 值 |
|---|---|---|
| `/v2/base/owners/{}`、`/owners/{}/...`、`/current_user/stocks/{}/membership` | `owner.code` | `<owner_code B>` |
| `/stocks/{}/chatrooms`、`/current_user/stocks/{}/feed_contents` | `stock.code` | `<stock_code B>` |
| `/fanclubs/{}/broadcastings` | `fanclub.subdomain_name` | `example-b` |

**三个值互不相同，且 `stock.code` 无法从 URL 推导**，
必须先调 `/v2/base/owners/{owner_code}` 拿到 `stock.code` 和
`fanclub.subdomain_name` 才能构造后续请求。

---

## 五、支付相关（Apple IAP，仅记录）

| 方法 | 路径 |
|---|---|
| GET | `/native/payment/apple/bitfan/shot_products` |
| GET | `/native/payment/apple/bitfan/shot/tips` |
| GET | `/native/payment/apple/bitfan/subscription/licenses` |

---

## 六、待确认 / 下一步

### 已解决
- **`broadcastings[]` / `now_on_air` 元素结构**——已实测，字段表见上文直播小节。
- **直播流地址**——已确认：电台型直播中走 Agora WebRTC（无 m3u8 / flv 可直连）；
  下播后的回放地址在 `broadcasting_archive.src_url` 里。视频型**未观察到，未实现**。
- **直播评论与打赏**——`broadcasting_comments` 接口已确认可用。
- **下播全流程**——已实测（2026-12-08）：`now_on_air` 变 `null` → `guest_url_token` 消失、
  `host_ids` 变 `[]` → `show_status` 变 `true` 并填上上架/下架时刻 →
  `status` 变 `successful`（比 detail 滞后约 36 秒）→ 约 84 秒后 `upload_status=success`
  且 `src_url` 出现 S3 预签名 mp3。**回放没有被删除**，列表里仍保留该场次。

### 仍未确认
1. **回放 24 小时后是否被下架**——`show_end_datetime` = 上架 + 24 小时，
   预签名 `X-Amz-Expires` 也是 86400，两者同时到期；到期后是否还能取到回放未验证。
2. **视频型直播**——3 个 fc 历史直播全是电台型，`VimeoBroadcasting` / `AgoraBroadcasting` 的字段、播放器与下载方式全部未知，代码里也没有对应实现。
3. **`status` 的完整取值集合**——只实测到 `on_air` / `successful`，
   `scheduled` / `failed` / `canceled` 等未证实。
4. **打赏链路**——实测那场直播 0 条打赏（`only_tip=1` 返回空数组），
   `amount` / `currency` 的真实形态仍未验证。
5. **`/current_user/agora/authorize` 的完整请求体**——`role=subscriber` 有效，
   但带 `channel_name` 会 500；bit_fan 走浏览器录制，不需要自己拼这个请求。
6. **`refresh_token` 续期**——`POST /oauth/token` + `grant_type=refresh_token`，
   需确认是否也要 client_secret。
