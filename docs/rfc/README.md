# RFC 索引

RFC 是落地前的设计取舍与实测记录，**不是最终规范**——架构层面的事实以 `../design/DESIGN.md` 为准。下表的状态按 v0.7.3 的代码核对过（2026-11-10）；不少 RFC 首屏的状态没跟上，两者不一致时以下表为准。已实施或废弃的历史 RFC 已删除，需要时用 `git log -- docs/rfc/<name>.md` 找回。

| RFC | 状态 | 范围 |
|---|---|---|
| [agent-team-ui.md](agent-team-ui.md) | 已实装（drill-in / agent_events） | 并行 agent/team 可视化与内部过程查看 |
| [attachment-gc-daemon.md](attachment-gc-daemon.md) | 已实现（默认关闭 + dry_run） | sysession `attachment-gc` daemon |
| [attachment-refcount.md](attachment-refcount.md) | v1 MVP 已落地 | 附件引用计数与双 TTL GC |
| [cc-asset-browser.md](cc-asset-browser.md) | 已实装（P2 的 TTL + singleflight 缓存未做） | Claude Code 资产只读浏览器 |
| [cli-mcp-config.md](cli-mcp-config.md) | 已实装 | `cli.mcp_config` → `--mcp-config` |
| [codex-backend.md](codex-backend.md)（+ `-validation` / `-phase2-feasibility`） | 部分实装：Phase 1 已合；Phase 2 只做了 embedded_context，askuser 卡片与 turn/steer 未接 | Codex CLI app-server backend |
| [computer-use.md](computer-use.md) | 部分实装：P1 的工具结果截图进事件流已做；截屏发送、截图 MCP、P2–P4 未做 | 计算机使用：桌面截图进 CC 上下文 + 以 MCP 操作这台 Mac（浏览器专用配置 + 域名白名单、桌面 AX 优先），决策 CU1–CU9 |
| [config-hot-reload.md](config-hot-reload.md) | Phase 1 已实现 | SIGHUP / API / CLI 配置热重载 |
| [cost-ledger.md](cost-ledger.md) | 已实装（PR-1~6；backfill / reconcile 命令已于 v0.1.49 删除） | `internal/costledger` 统一 cost 归口 |
| [cron-run-adoption.md](cron-run-adoption.md) | 已实装 | 升级不吞掉正在跑的 cron run |
| [cron-sysession-merge.md](cron-sysession-merge.md) | Implemented v5 | cron + sysession 调度层合并 |
| [dashboard-model-effort-control.md](dashboard-model-effort-control.md) | 已实装 | 会话级 model / effort 切换 |
| [dashboard-update-notice.md](dashboard-update-notice.md) | 已实装 | 新版本发现与一键生效 |
| [device-login.md](device-login.md) | 已实装 | 每台设备一个可单独登出的登录会话，30 天内免登录，升级不掉线 |
| [event-log-persistence.md](event-log-persistence.md) | v3 GA | EventLog 磁盘持久化 |
| [memory-link-rendering.md](memory-link-rendering.md) | 已实装（#261） | memory 链接渲染 |
| [meeting-notes.md](meeting-notes.md) | Draft v2（MR8 定做常开录音，未实施） | 会议录音、转写与纪要：Mac 线上会议自动录（进程音频捕获 + 麦克风两条音轨）、现场会议与手机 dashboard 录音、本机 Qwen3-ASR 识别、纪要进成品库、待办进任务；常开录音可行性实测（§12），决策 MR1–MR8 |
| [mobile-layout.md](mobile-layout.md) | 实施中（手机第三批） | 手机版面：会话页顶栏与“⋯”面板、会话里隐藏底栏、底栏四个标签、会话列表两行 |
| [mobile-pwa-basics.md](mobile-pwa-basics.md) | Draft v3（第一批 B1–B5 实施中） | 手机桌面 app 的基本功：手势与键盘视口、切回前台的连接活性、恢复位置与草稿、未确认的发送、手机回车换行 |
| [multi-backend.md](multi-backend.md) | 已实装（v2，基于实测） | Claude + Kiro 多 backend |
| [naozhi-owned-settings-v3.md](naozhi-owned-settings-v3.md) | 部分实装：PR-1/PR-2 已交付，PR-3（thinking 旋钮）、PR-4（UI）未做 | naozhi 独立 settings |
| [node-pairing.md](node-pairing.md) | Draft v1（未实施） | `naozhi node add` / `naozhi join` |
| [outbound-webhooks.md](outbound-webhooks.md) | Phase 1 已实现 | run 生命周期出站 webhook |
| [passthrough-mode.md](passthrough-mode.md)（+ `-validation`） | 已实装（opt-in，代码默认仍是 collect；Phase E 未做） | 直通 CC CLI 原生 command queue |
| [planner.md](planner.md)（+ `planner-landscape`） | 已实装到 v0.7.3：§15.1–§15.11，§15.12 ①–⑧（①随 v0.7.0 发布，v0.6.5 未单独打 tag；⑧ 原排 v0.7.1，因 v0.7.1 / v0.7.2 被修复版占用，随 v0.7.3 发布）与 UX 评审（11-08）第 1、3、4、5、6、7、9、10、11、12 条；§15.12 ⑨（`lookup`、一次性读取者、最小版污染标记）与 §15.13 中排进 v0.8.0 的小项（D69 默认 passthrough、P0 ⑤⑥⑦⑩⑪ 记录、隔离实例补漏、W2 PDF 预览）已实装、待随 v0.8.0 发布；改造规格见 §15.12（D100–D108，owner 11-08 批准，§17.2 已全部采纳），剩余内容排期见 §15.13；v0.9.0（Planner 降噪与单独聊，§15.14，D112–D117）已于 11-16 发布；v0.9.x 规格（§15.15，D118–D127，owner 11-17 定）：`halt` / `cancel` 只在你发起的回合、派出会话的 worktree 提示词、原始记录一键直达待实装，懂你的记忆界面按方案 B 实装（别的节点只读，写只在那台机器本机，D126 / D127），语音倒脑子推迟；v0.9.5（§15.16，D129 / D130，owner 11-20 定）：Planner 放权（读类 MCP 工具、`gh` 只读命令、读范围放宽到用户目录）、不再每天换班；v0.9.6（§15.17，D131 / D132）：例行关注（`routine`）与工作线台账（`front`）、早报按工作线写与晨间整理（§15.18，D133）、工作线的界面与 `routine` 改 / 删（§15.19，D134 / D135）；v0.9.7（§15.20、§15.21，D136 / D137）：做完的任务看过结果才算了结，你亲手标完成的连会话一起收起；v0.9.8 / v0.9.9 规格（§15.22、§15.23，D138–D143，owner 11-22 定，待实装）：你开的会话一轮结束也叫醒 Planner、会话里的旁注（`note`）、网络与地区出错等恢复再续、长任务进度；项目巡查（确定性检查 + 每周深查，开 PR 不合并）与未了事项（扩展工作线台账，不加 todo 系统） | Planner 规划 agent：每个节点一个 Planner（D96 修订"全局唯一"）+ 按需工作区幕僚、设计原则（确定性放网关 / 先信任后惊喜）、三种主动、信任阶梯与治理减法、三个面与工作台面、现有 dashboard 上新增 Planner 页面；§18 决策 D1–D137；`planner-landscape.md` 是两代 agent 产品调研与对照；**§15.24 第 0–3 期已实装（v0.10.6、v0.11.0、v0.12.0、v0.13.0）：Planner 当入口——一件事一条对话、前台与后台分开，分四期 v0.10.6 – v0.13.0（D144–D153）** |
| [project-access-profile.md](project-access-profile.md) | 已实装（PR-A / B / C，#2359）；档自带凭证 `aws_profile`（D6） | 项目级默认访问方式 |
| [project-stable-session-key.md](project-stable-session-key.md) | 已实装 | 项目级稳定 session key |
| [remote-planner.md](remote-planner.md) | 已实装（#3900，随 v0.6.0 发布） | 每个节点一个 Planner、只管本节点（D60 修订）；EC2 页面可以切换到 Mac 的 Planner，经反连 RPC `api` 转发 Planner 路由；巡检与早报只在一个节点上；会话列表按节点分组；断线降级与鉴权边界，决策 D96 |
| [reverse-protocol.md](reverse-protocol.md) | 已实现 | reverse-connect wire format |
| [selfupdate-signing.md](selfupdate-signing.md) | 部分实装：签名工具、release 流水线与 `.sig` 校验已合；`trustedSigKeys` 仍为空，客户端实际不验签；推迟到 P5 执行型主动落到 naozhi 仓库时再做（#1738，planner.md D111、§16.1） | 自更新二进制签名 |
| [sysession-telemetry-and-hardfail.md](sysession-telemetry-and-hardfail.md) | 部分实装：Phase 1（telemetry）已合；Phase 2 未做，`OnHardFail` 默认仍是 `os.Exit` | sysession 接 runtelemetry Broadcaster |
| [system-session.md](system-session.md) | 部分实装：Phase 1 已上线；Phase 2 只加了 attachment-gc daemon | System Session 统一抽象 |
| [web-push.md](web-push.md) | 已实装 | “等你”推送到手机（Web Push）与图标角标 |
| [workflow-dashboard.md](workflow-dashboard.md) | 已实现 v5 | Workflow 运行进度看板 |
| [wsproto.md](wsproto.md) | Phase 1 已实装（含 `contract.js`） | WS type 常量与 per-type frame |

> 已删除的历史 RFC（代码注释里仍有路径引用）：`consumer-interfaces`, `cron-panel-consolidation`, `cron-panel-consolidation-ui`, `cron-run-history`, `cron-v2-polish`, `csp-data-action`, `dashboard-cron-view-extraction`, `dashboard-es-modules`, `dashboard-event-uuid-idempotent-render`, `direct-user-settings`, `evententry-versioning`, `key-resolver`, `kiro-effort-control`, `kiro-effort-visibility`, `lightbox-gallery-nav`, `multi-backend-validation`, `pdf-attachment`, `send-engine-extraction`, `session-run-metrics`, `shim-golden-compat-drift`。原文可用 `git show 1793eda8:docs/rfc/<name>.md` 找回。
