# 按设备的登录会话

状态：已实装（手机第二批之一，前置 [mobile-pwa-basics.md](mobile-pwa-basics.md)；[web-push.md](web-push.md) 依赖本文）

## 1. 背景与问题
- 登录 cookie `naozhi_auth` 的值是 `HMAC(token, cookieGen, seq)`，同一时刻所有浏览器拿到的是同一个值。服务端认不出是哪台设备，也没法只让一台失效。
- 因为不能单独撤销，#2074 把有效期从 24 小时压到 1 小时。手机上的桌面 app 放一小时再打开就要重新登录。
- `cookieGen` 每次进程启动随机生成（#595、#437），所以每次升级或重启，所有设备都要重新登录。
- iOS 的桌面 app 与 Safari 不共享 cookie，密码自动填充也不总是出现，重新登录意味着手工粘贴一长串 token。
- 现在没有任何登出入口。

## 2. 目标与非目标
目标：
1. 选择"保持登录"的设备 30 天内用过就不用再登录，升级和重启不影响。
2. 每台设备一个独立会话，可以在设置页看到并单独登出；登出后该设备的请求与 WS 立即失效。
3. 偷到 `devices.json` 不能登录；换 dashboard token 后所有设备失效。

非目标：多用户与权限；passkey / 二次验证；Bearer token 的调用方式（脚本、WS 内层 `auth`）不变；无 token 模式不变；反连节点的鉴权不变。

## 3. 方案
### 3.1 会话与存储
- 新叶子包 `internal/dashboard/auth/devices`，`Store` 持有全部会话。登录成功时生成 32 字节随机令牌，base64url 后作 cookie 值；服务端只存 `sha256(cookie 值)`。
- 记录：`{id, hash, name, created, last_seen, remember, secure}`。`id` 是另外生成的 8 字节随机数，用于列表与登出接口，与 cookie 无关。`name` 由登录时的 User-Agent 归成"iPhone · Safari"一类的短名（固定词表，不存原始 UA），不存 IP。
- 文件：`datadir.Layout.DevicesPath()` = `<root>/devices.json`，0600，`osutil.WriteFileAtomic`；符号链接或权限不是 0600 时不读，按没有会话处理并记 Error（与 `cookie_secret` 同一规则）。没有 StateDir 时只在内存。
- 文件头带 `token_mac = HMAC(cookie_secret, "devices" ‖ 0 ‖ dashboard token)`。读入时与当前 token 不符就丢弃全部会话，这样改 token 等于全部登出。局限：同时拿到 `devices.json` 与 `cookie_secret` 的人可以离线猜 token，所以 token 仍应是随机长串（短于 32 字符时配置检查已有警告）。
- 校验：cookie 值求 sha256 后查 map。令牌有 256 位随机量，按散列查表没有可利用的时间差。

### 3.2 有效期
| | 勾选"保持登录" | 不勾选 |
|---|---|---|
| 空闲多久失效 | 30 天 | 1 小时（同现在） |
| 最长 | 180 天后重新登录 | 24 小时 |
| cookie | `Max-Age` = 剩余空闲期，每次请求续 | 同左 |

- 服务端按 `last_seen` 与 `created` 判断，不只靠 cookie 的 `Max-Age`。
- `last_seen` 在内存里随请求更新；登录、登出、清理时写盘，此外每个会话最多每小时写一次。重启最多让它倒退一小时，只会提前失效（不勾选的会话可能因此在重启后要重新登录）。
- **写盘只有一把锁**：取快照、写临时文件、改名全程持有写锁，请求路径不等它。否则先取快照、后改名的写入会把刚登出的设备写回磁盘，重启后又有效。
- 每分钟清理一次过期会话。过期不能只在校验时发现：放着不用的设备没有请求，已连上的 WS 也不再校验。因此不勾选的会话在后台标签页里满一小时也会断开（后台页停止轮询），这是预期。
- 续期的 `Set-Cookie` 只在距上次下发超过 `Max-Age` 的 1/20 后再发（1 小时的会话 3 分钟，30 天的 36 小时）。否则重新登录时，旧 cookie 的迟到响应会用已失效的值盖掉新 cookie。
- 上限 64 个会话，满了淘汰最久未用的一个。登录要先过 token 与每 IP 每分钟 5 次的限流，外人灌不满。
- 登录请求若带着有效的旧 cookie，旧会话随之失效，同一台设备不会占两行。
- cookie 仍是 `HttpOnly`、`SameSite=Strict`、`Path=/`。`Secure` 的判断加一条：登录请求的 `Origin` 是 `https:` 也算。生产环境 CDN 到源站是 http 时 `X-Forwarded-Proto` 可能是 `http`，只看它会让 30 天的 cookie 不带 `Secure`；`Origin` 由浏览器给出，且已过同源检查。结论记在会话的 `secure` 里，续期沿用。

登录页加一个"在这台设备上保持登录"勾选框，默认勾选；页内登录弹窗同样。`POST /api/auth/login` 加字段 `remember`（缺省 false，旧页面按 1 小时处理）。登录页成功后跳转时带上 `location.hash`，通知的深链不因登录丢失。

### 3.3 登出与撤销
| 接口 | 作用 |
|---|---|
| `GET /api/auth/devices` | 列表：`id, name, created, last_seen, remember, current` |
| `DELETE /api/auth/devices/{id}` | 登出一台；是自己时同时清 cookie |
| `POST /api/auth/devices/revoke-others` | 登出其他全部 |

- 都走现有 `apiChain`（登录 + 同源）。用 Bearer 调用也允许，此时没有 `current`。
- **失效只有一条路**：登出、过期、淘汰、重新登录、换 token 都经 `Store` 的同一个函数：从 map 删，在锁外通知 `OnGone(id, owner)`，最后写盘；磁盘慢不耽误断开。监听者是 Hub（关掉该会话的 WS）和 Web Push（删订阅）。
- 登出时写盘失败返回 500 并说明"重启后可能恢复"，内存里仍已失效，WS 照关；没写成的留着标记，由每分钟的清理重试。
- WS 按 owner 找：owner key 沿用 `ownerKeyFromCookie`（cookie 的 sha256 前 16 字节），正好是 `hash` 的前半，由 Store 给出，不需要保留 cookie 原文。Hub 增加 `CloseOwner(owner)`。
- 竞态：握手通过之后、登记进 Hub 之前失效，会漏关。登记之后再查一次会话是否还在，不在就关闭。

设置页加"已登录的设备"一节：列表、"登出"、"登出其他设备"；当前设备标"本机"，登出本机后回登录页。

### 3.4 被替换的代码
`CookieMAC`、`cookieGen`、`cookieGenSeq`、`RotateCookieGen` 删除；`cookie_secret` 只剩 `token_mac` 一个用途。四个使用处改为问 Store：`Handlers.IsAuthenticated` / 续期、`connAdmission.deriveUploadOwner`、`uploadOwner`、`HubOptions.CookieMACFn`。
`nz_anon` 的有效期仍是 1 小时，不再等于登录 cookie 的，注释随之改。
附带变化：上传归属与每 owner 的 WS 连接上限从"所有浏览器合用"变为"每台设备一份"，正是这些限额的本意。

原先几条保证的去处：#470 / #595 / #437 防的是拿到 token 与 secret 后伪造 cookie，随机令牌无法由它们推出；#826 的整体失效由 `token_mac` 与"登出其他设备"承担；#2074 的可撤销性由本文实现。

## 4. 备选
| 方案 | 不选的原因 |
|---|---|
| 只把有效期改长，并把 `cookieGen` 存盘 | 被盗 cookie 几十天有效且无法单独撤销，等于退回 #2074 之前 |
| 签名的自包含令牌（JWT 一类）+ 撤销名单 | 撤销名单一样要存盘和查询，还多了密钥泄漏即可伪造的风险 |
| 短期 cookie + 长期刷新令牌 | 两种令牌都在同一个 cookie 罐里，被盗时一起丢，多出刷新时序的复杂度 |
| passkey | 适合作为后续的二次验证；单独做仍需要本文的会话存储 |

## 5. 测试
- `devices` 单测：写入停在改名之前时登出，重启后该设备仍无效；清理函数让空闲与超龄会话失效并各通知一次；带旧 cookie 登录后旧会话失效；签发与校验；空闲与最长期限（假时钟）；重启后仍有效；换 token 后全部失效；磁盘上没有 cookie 原文；文件损坏、权限不对、符号链接；上限淘汰；写盘失败时撤销仍生效；并发校验与撤销（`-race`）。
- `auth`：`X-Forwarded-Proto: http` 而 `Origin` 为 https 时 cookie 带 `Secure`，续期也带；`remember` 缺省为 1 小时；续期只发给带有效 cookie 的请求，Bearer 不发；旧 HMAC cookie 得 401；登出本机清 cookie。原有的轮换与续期测试改写为同一保证的新形式，不删保证（`auth_cookie_*`、`dashboard_send_owner_mac_test.go`、`wshub_cookie_mac_rotation_test.go`、`csrf_coverage_test.go`、`ws_test.go` 的辅助函数）。
- `server`：登出、过期、淘汰后该设备的 WS 都被关，另一设备的不受影响；握手与撤销的竞态；同一 cookie 在 HTTP 与 WS 上 owner 相同，两台设备不同；`/health` 对失效 cookie 只给公开部分。
- e2e：设置页列表与登出；登录页勾选框随请求发出。

## 6. 风险与回滚
- **长期 cookie 被盗**：窗口从 1 小时变为最长 30 天空闲。靠 `HttpOnly` + `Secure` + CSP 降低被盗的可能，靠单独登出与换 token 止损。被复制的 cookie 与原设备是同一行，列表看不出来。公用电脑可以不勾选。
- **存储写坏**：最坏结果是全部重新登录，不会放行。
- **回滚**：旧版本不认识新 cookie 也不读 `devices.json`，回滚后每台设备登录一次；回滚时还开着的新版页面要先刷新才能登录（旧接口拒绝不认识的 `remember` 字段）。升级到本版同样要登录一次。

## 7. 可观测性
登录、登出、淘汰、换 token 失效各一条 Info 日志，只带 `id` 与 `name`。写盘失败记 Error。`/health` 不加字段；进程已不再有计数器，会话数看设置页。

## 8. 兼容与发布
无配置项。新接口登记进 `routes` 快照与 `contract.js`。`devices.json` 是新文件；`cookie_secret` 格式不变。无开关，随版本整体发布；发布说明写明升级后需登录一次。

## 9. 设计评审记录（2026-12-22，独立评审）
- 第一轮阻塞 3 条，全部采纳：异步写盘会把已登出的设备写回；`Secure` 依赖可能为 `http` 的转发头；没有任何东西触发过期，淘汰也不关 WS。
- 非阻塞：重新登录留下旧行、离线猜 token 的局限、列表看不出被盗、`nz_anon` 有效期、要改写的测试、回滚后旧页面，均已写回。删掉了 WS 握手续期与 10 分钟写盘间隔。
- 第二轮：阻塞项均已解决，签字。采纳 4 条非阻塞：先断开再写盘、写盘失败重试、后台标签页的行为、续期不逐请求下发。
