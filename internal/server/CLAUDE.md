# internal/server

HTTP routes, the WebSocket hub and the dashboard (`static/`). Loaded when working here; repository-wide rules are in the root `CLAUDE.md`.

## Rules

- `routes.go` is the authoritative route list. A Planner route another node's page needs also goes in `node.IsAPIRoute`.
- Everything under `static/` is embedded and served from `/static/` by one auth-gated route, so nothing private goes there. `static_module_inventory_test.go` checks every module answers 401 without and 200 with a login.
- CSP: no inline `onclick` or other inline handlers. `vendor/` holds KaTeX and mermaid.
- `/ws` frame types live in `internal/wsproto`; `static/contract.js` is generated from them (`contractjs`), never edited by hand. The page registers with `wsm.on(NZ_CONTRACT.WS.<type>, ...)` (`ws_manager.js`). Frames relayed from another node carry a `node` field.

## The Planner page (`planner_view.js`; docs/rfc/planner.md §15.24 ③, D146)

- **Left column**, three parts: 要你处理 (what waits on the user, `notify.js`), 进行中的事 ("Planner 总览" and one row per line of work, `fronts.js`), 其他, folded (patrol items and findings, items under no line, `fronts.js`; loose sessions, the user's to-dos, done ones, `tasks.js`). A thing shows in one place: a promise under a line in progress is not listed again in 其他.
- **Middle column**, one of three: the front Planner's own conversation, a line's conversation with its panel 未了 / 会话 / 产出 / 活动 (`planner_thing.js`), or a session opened by itself. `planner_chat.js` owns the one input box for all of them.
- nzBus: the row chosen is `planner:thing`, what the column shows is `planner:shown`.
- Turns the user did not start are folded into 动态 rows unless 完整时间线 is on (`planner_layers.js`). The back Planner's record (后台动态) is read-only, with no input box.
- A question about a line is one card shown both in its conversation and in 要你处理; the two stay in step.
- In a line's conversation a session's result is looked at once its latest entry is on screen, not when the line is opened. A question card not answered there holds custody back.
- `front:<id>` and `<naozhi-front-ref>` render as cards that jump to the line (`planner_cards.js`). A brief's links (`#session=`, `#planner&thing=`, `#planner&item=`) are followed on this page, not in a new tab.
- Another node's Planner is read and written through `/api/remote/{node}/…`; a node too old to serve the ledger shows Planner 总览 alone.
- The Alt+P drawer shows the front's own conversation only.
