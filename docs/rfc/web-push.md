# Web Push 与图标角标

状态：已实装（手机第二批之一，依赖 [device-login.md](device-login.md)；推送规则见 [planner.md](planner.md) §10.1、§15.1）

## 1. 背景与问题
- "等你"的推送管线 `internal/notify` 已有两个出口：WS 帧 `notify`（页面在后台且获得许可时弹浏览器通知）与 macOS 通知中心。
- iPhone 上这两个都收不到：页面转到后台几秒就被冻结，WS 随之断开；`new Notification` 在 iOS 上也不可用，只有 service worker 能显示通知。
- 结果是手机上只有打开 app 才知道有会话在等回答。主屏图标也没有数字。

## 2. 目标与非目标
目标：
1. 装到主屏的 app 关着或锁屏时，管线放行的每条推送都能到手机；点开直接到对应会话或"等你"条目。
2. 图标角标显示等你处理的条数。
3. 通知内容端到端加密，推送服务商看不到正文。

非目标：
- 不改推送规则：什么事推、每天 20 条上限、夜间静默、暂停都沿用 `notify`。普通一轮结束仍不推送。夜间静默按 `cron.timezone` 的修正单独成 PR，先于本文合并。
- 不做静默推送。iOS 不允许，因此在电脑上处理掉条目后，手机角标要到下次打开或下次推送才更新。
- 不推其他节点的 Planner 的条目（页面切到 Mac 的 Planner 时看到的那些）；做法另议。
- `sw.js` 不加 fetch 监听，不做离线缓存。

## 3. 方案
### 3.1 包与装配
新顶层包 `internal/webpush`，只依赖标准库与 `datadir` / `osutil`；HTTP 处理在 `internal/dashboard/ext/push`：

| 文件 | 内容 |
|---|---|
| `encrypt.go` | RFC 8291 `aes128gcm` 加密（`crypto/ecdh`、`crypto/hkdf`、AES-GCM），单记录 |
| `vapid.go` | RFC 8292：P-256 密钥、ES256 JWT，按推送服务的 origin 缓存 |
| `store.go` | 订阅的读写 |
| `service.go` | 队列、发送、重试、清理 |

`cmd/naozhi/main.go` 建 `Service`，经 `notifier.SetWebPush` 接成第三个出口（标题、正文、深链与角标数都由 `notify` 算好再交出去），并经 `ServerOptions` 给路由用。

- `deliver` 只把推送放进队列（容量 64，满了丢弃并记日志），不等网络。
- 角标数随推送带出，来自 `Notifier` 里的一个原子量，在载入 inbox 与条目变化时更新。`deliver` 不能调 `Counts()`：管线卡死的报警（`WatchPeer`）也走 `deliver`，而它卡住的可能正是那把锁。
- `Notifier` 没有真正的停止，关停期间仍可能有推送进来，所以 `Service.Stop` 之后的入队是记日志后丢弃，不是往关闭的 channel 写。`main.go` 的关停步骤在 `http-drain` 之后加 `webpush`，正在发的最多等 2 秒（之后还要存会话，得赶在 systemd 的停止时限内）；`runshutdown_order_test.go` 同步。

### 3.2 密钥与订阅
- `<root>/webpush/vapid.json`、`<root>/webpush/subscriptions.json`，目录 0700、文件 0600，原子写，符号链接不读。
- VAPID 密钥首次使用时生成。文件在但读不懂时不覆盖：记 Error 并停用推送，避免悄悄作废所有订阅。
- 订阅记录：`{device, endpoint, p256dh, auth, created, last_ok}`。`device` 是登录会话的 `id`；同一会话再次登记就替换旧的一条；`endpoint` 全局唯一，换了会话再登记时归到新会话。无 token 模式 `device` 为空，按 `endpoint` 去重。上限 32 条，满了淘汰 `last_ok` 最旧的。
- 会话失效时经 `devices.OnGone` 删掉它的订阅；启动时删掉找不到会话的。登记与登出会赛跑，所以**每次发送前都查会话是否还在**，不在就删订阅不发；登记写入后也再查一次。检查以函数注入，`webpush` 仍是叶子；无 token 模式不检查，有 token 时 `device` 为空视为已失效。
- 只有勾选了"保持登录"的会话能开推送，其他返回 403：不勾选的会话空闲一小时就失效，手机放进口袋推送就断了，不如明说。Bearer 调用没有会话，同样 403。
- JWT 的 `sub` 用项目主页这个固定地址（所有部署相同），不带用户的邮箱或域名。Apple 要求它是合法的 `https:` 或 `mailto:`。`exp` 为 12 小时。

### 3.3 接口
| 接口 | 作用 |
|---|---|
| `GET /api/push` | `{key, eligible}`：公钥、是否允许开启（勾了"保持登录"或无 token 模式）。是否已登记不用返回：页面显示前总会重新登记一次 |
| `PUT /api/push/subscription` | 登记或刷新当前设备的订阅，体为 `{endpoint, p256dh, auth}` |
| `DELETE /api/push/subscription` | 关闭当前设备的推送 |
| `POST /api/push/test` | 只给当前设备发一条测试，不受静默与上限约束，每设备 10 秒一次 |

都走现有 `apiChain`。无 token 模式下后两个用请求体里的 `endpoint` 指明设备。

**endpoint 白名单**（防 SSRF）：只接受 `https`、默认端口、无用户信息，主机为 `*.push.apple.com`、`fcm.googleapis.com`、`jmt17.google.com`（Chrome 非稳定版与部分安卓机型）、`*.push.services.mozilla.com`、`*.notify.windows.com`；长度 ≤1024。发送时再查一次；HTTP 客户端不跟随重定向，响应只读前 1 KiB。`p256dh` 必须是合法的 P-256 点，`auth` 必须是 16 字节。

### 3.4 发送
- 正文 JSON：`{id, title, body, url, badge}`；测试通知带 `keep_badge`，不动角标。`url` 为 `linkFor("/dashboard", p)`，与 macOS 通知用同一套深链；标题 80 字、正文 240 字（现有上限），总长不超过 3993 字节。
- 头：等你回答的（问题、决策）和紧急级别的 `Urgency: high`，其余 `normal`；`TTL` 前者 12 小时，其余 4 小时。不用 `Topic`：每个条目通常只推一次。
- 每条推送并发发往各设备，最多 4 路，每次 10 秒超时。网络错误、429、5xx 重试一次（遵守 `Retry-After`，超过 60 秒就放弃），等待期间不挡后面的推送。404、410 删除订阅，但登记不到一分钟的先留着并重试一次：FCM 有时还不认识刚建的订阅（实测遇到）；401、403 丢掉缓存的 JWT；任何 4xx 的 `reason` 是 `VapidPkHashMismatch` 时也删除；其他 4xx 记 Warn 不重试。

### 3.5 service worker
- `push`：解析正文，`showNotification(title, {body, tag: id, data: {url}, icon})`，同时 `setAppBadge(badge)`（0 则清除）。正文解析失败也显示一条"有新的通知"：每次 push 都必须显示，否则 iOS 会收回订阅。两件事分别 catch，角标失败不影响通知。
- `notificationclick`：关闭通知；`url` 必须同源。有打开着的 dashboard 窗口时，先经 `MessageChannel` 把 hash 发给页面，最多等 500 毫秒：有应答就 `focus()`，没有应答（页面已被系统回收或冻结）或没有窗口就 `openWindow(url)`。顺序不能反：WebKit 的点击许可只有 2 秒，Chromium 的 `focus()` 会用掉它，之后再 `openWindow` 都会被拒。两个调用的拒绝都接住，`focus()` 被拒时改用 `openWindow`。
- 页面收到后按 `notify.js` 现有的深链逻辑走；会话列表还没读到时先记着，与启动时的 hash 同样处理。

### 3.6 页面
- 新模块 `push.js`，设置页加"通知"一节；Planner 页原有的"允许浏览器通知"按钮改为调用同一个开启函数。

| 状态 | 显示 |
|---|---|
| iPhone 且不是从主屏打开 | "先把本页添加到主屏幕，再从图标打开，就能开启推送" |
| 系统已拒绝 | "通知被系统关闭，请到 系统设置 → 通知 里打开" |
| 登录时没勾"保持登录" | "推送需要保持登录：登出后重新登录并勾选" |
| 未开启 | "开启推送" |
| 已开启 | "本设备已开启"、"发送测试通知"、"关闭" |

- 开启必须在点击里直接调 `pushManager.subscribe`，所以公钥与 `serviceWorker.ready` 在这一节显示时先取好，取好之前按钮不可点。
- 启动对账：本机标记为开启且许可仍在时，若订阅没了或公钥与服务端不符就重新订阅；每次启动都 `PUT` 一次，页内登录成功后也做一次（它不重载页面，而旧会话的订阅已删）。对账失败不打扰用户，设置页会显示未开启。
- 同一条不重复弹：有订阅的页面收到本节点的 `notify` 帧时，用 service worker 以同一个 `tag` 弹出，推送到了就原位替换；这样推送没到时也不会漏。WebKit 不按 `tag` 替换（bug 258922），两处都先关掉旧的再弹。其他节点 Planner 的条目没有 Web Push，照旧弹。
- 角标：`onInboxCount` 每次拿到本节点的数就调 `setAppBadge`，含打开时第一次读取（帧只在变化时来）；登出时清除。

## 4. 备选
| 方案 | 不选的原因 |
|---|---|
| 引入 `webpush-go` | 加密与 JWT 合计约 200 行，标准库齐全且 RFC 有完整测试向量；少一个处理密钥的依赖 |
| Declarative Web Push | iOS 18.4 起才有，其他浏览器不支持；正文格式可以以后兼容，不影响本设计 |
| 用飞书机器人代替 | 已有的 IM 渠道，点开到不了 dashboard 的会话，也没有角标 |
| 页面在前台时服务端不发 | 要维护每台设备的可见性；最多每天 20 条，前台多一条横幅可以接受 |

## 5. 测试
- `encrypt`：RFC 8291 附录 A 的完整向量（固定密钥与盐，逐字节比对）；加密后用接收方私钥解回原文；超长报错。
- `vapid`：JWT 三段可用公钥验签，`aud` 只含 origin，`exp` ≤24 小时，同一 origin 复用；密钥文件损坏时不覆盖。
- `store` / `service`（`httptest` TLS 假推送服务）：替换、去重、上限；410 删除、500 重试一次、429 遵守 `Retry-After`、302 不跟随；队列满时 `deliver` 不阻塞；关停在期限内返回，关停后入队不 panic；会话已失效的订阅不发并被删；登记与登出交错。
- 白名单表驱动：IP、`localhost`、`push.apple.com.evil.com`、带端口、带用户信息、`http` 全部拒绝。
- `notify`：放行的推送三个出口都收到；静默与暂停时都收不到；角标数等于 `Counts.Badge`；占住 inbox 锁时报警仍能送出。
- `server`：四个接口的登录与同源；登出设备后订阅被删。
- `sw.js` 用 node 的 `vm` 跑：坏正文也显示一条；有应答才 `focus`、500 毫秒无应答走 `openWindow`、`focus` 被拒走 `openWindow`，且 `openWindow` 之前没有调过成功的 `focus`；跨源 `url` 拒绝；仍没有 fetch 监听。
- e2e：各状态的显示；开启、测试、关闭（替换 `pushManager`）；有订阅时 `notify` 帧不再弹；消息带到指定会话。
- 真机验证：安装、开启、锁屏收到、点开到会话、角标增减、登出后不再收到；`openWindow` 是否带 `SameSite=Strict` 的登录 cookie、是否落在深链而不是首页（WebKit 263687）。

## 6. 风险与回滚
- **锁屏露出内容**：标题与正文会显示在锁屏上，与 Mac 通知一致；可在 iOS 设置里关闭预览。
- **出口网络**：服务器要能访问推送服务的 443。不通时只是推送失败，测试按钮会给出原因。
- **丢了手机**：登出它之后不再发，但登出前已交给推送服务的，手机开机后仍可能收到，最长 12 小时（`TTL`）。
- **Apple 收回订阅**：每次 push 都显示通知，加上启动对账，下次打开自动恢复。
- 回滚：旧版本不读 `webpush/`。旧 `sw.js` 没有 `push` 处理，也没有服务端发送，手机上只是不再收到。

## 7. 可观测性
失败、丢弃、删除订阅各记日志（进程已不再有计数器），带推送服务主机名、状态码与 Apple 的 `reason`，不带 endpoint 全文与正文（Go 的 `*url.Error` 含完整 URL，要先拆开）。`/health` 不加字段。

## 8. 兼容与发布
无配置项。没有设备开启时不发请求（密钥在第一次打开设置页时生成），行为与现在相同；开启由用户在每台设备上点击。随版本整体发布，发布后由用户在 iPhone 上开启并用测试按钮确认。

## 9. 设计评审记录（2026-12-22，独立评审）
- 第一轮阻塞 6 条，全部采纳：登记与登出赛跑会让丢失的手机继续收到通知；取角标会让管线卡死的报警也卡住；"先停 notifier"做不到；点击后等 2 秒再 `openWindow` 必然被拒；夜间静默按 UTC 算；不勾"保持登录"的会话一小时后推送就断。
- 非阻塞：截断、其他节点的条目、打开时的角标、登录丢深链、日志里的 endpoint、403 的判断、HTTP 处理的位置，均已写回。删掉了 `Topic`。
- 第二轮：阻塞项均已解决，签字。采纳 6 条非阻塞：角标初值、页内登录后重新登记、无 token 模式的检查、`eligible` 字段、截断与深链由 `notify` 负责、`reason` 不限 403。

## 10. 实装记录（2026-12-22）
- 真实链路：Linux Chromium 145 经 Google 推送服务收到测试通知，关着页面收到异常退出告警。iPhone 与 Safari 待真机验证。
- 设计之外的发现：`jmt17.google.com`；刚订阅时 FCM 的 410；主机睡眠时单调时钟停住，会用过期的 JWT。
