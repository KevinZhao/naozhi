# internal/planner

The Planner: two CLI sessions and the deterministic code around them. Loaded when working here; repository-wide rules are in the root `CLAUDE.md`.

Design and decisions (D numbers): `docs/rfc/planner.md`, 490KB, so grep for the D number or section and read that part. Each package's comment says what it does and why. This file holds the map and the rules that cross packages.

## Map

- **Sessions**: `agent` (the two sessions, `agent.Pair`; `prompt_front.go`, `prompt_back.go`, `snapshot.go`), `action` (the ```` ```naozhi-action ```` blocks their replies carry, and the ```` ```naozhi-report ```` block of a dispatched session).
- **What is in progress**: `front` (the ledger of lines of work and open items, `fronts.json`), `task` (the page's list of sessions and promises), `promise`, `parked` (搁置区), `sidecar` (per-session fields), `digest` (a markdown summary per session), `note` (side notes and a line's 活动), `habit` (offers a standing task on the third time).
- **Acting on sessions**: `custody` (托管: retries and replies for the user), `reap` (收起: puts a done task's session and worktrees away).
- **Bringing things in**: `scout` (mail / Slack / Asana, pre-meeting), `patrol` (项目巡查: hourly checks, weekly deep check), `github` (open issues and PRs), `brief` (早报), `activity` (outputs index).
- **State**: `journal` (append-only events), `workspace` (registry). Wiring is in `internal/wireup/planner*.go`, routes in `internal/dashboard/ext/{planner,tasks,custody,inbox}`.

## Two sessions (D148, D149)

- `planner:main`, the front, takes only what the user started: their message, a session they hand over, an answer to its own question. It has the tools and permission mode of a session the user opens, keeps its conversation from day to day, and changes shift only past 250k tokens.
- `planner:bg`, the back, takes everything else: reports, turn ends, custody receipts, scout, patrol, briefs, reminders. Read tools only, under `dontAsk`. It says nothing to the user except by `note` / `notify` / `ask`, and starts a new conversation as its context grows or ages, so nothing may rely on it remembering: state goes in files.
- `HomeOf` (`agent/pair.go`) decides which session a turn goes to, by its source; one it does not name goes to the back. Answers and receipts of blocks not run go to the session that asked.
- Changing a prompt means bumping its version (`PromptVersionFront` / `PromptVersionBack`). The front prompt has a size limit (`TestFrontPrompt`).
- A `dontAsk` session's settings must drop the base file's `permissions.allow`, else those rules widen it.

## What a turn may do

The turn's source decides, and the gateway enforces it (`action`); the prompt alone is not a boundary.

- **Only in a turn the user started** (`needsUser`): relay, remember, park, halt, cancel, routine, switching a session's watch off, reopening a line that is over, and a dispatch with the user's words, MCP tools or ultracode.
- **A turn outside content started** (`refuseOutside`; scout, pre-meeting): none of the above, and no dispatch, custody, status or front either. A pre-meeting turn runs only promise and ask.
- **A watch turn** (`refuseWatch`): note, notify, front, and an ask naming a line.
- **A patrol turn** (`patrolRuns`): front and note; dispatch, ask and a timely notify only naming their finding. A receipt about a task it dispatched adds status and custody.
- A receipt turn is held to the same rules as the turn it answers, so refusal is no way round them.
- Blocks not run come back as one receipt to the session that wrote them. A new block type must be placed in each of these.

## Invariants

- **Trust model (D88)**: no approval steps before acting. What was done is visible (journal, 活动, notes) and can be stopped or undone.
- **The user's word wins**: a session's own report never replaces a mark that has the task done already, a line the user ended comes back only on their word, and an item they closed is not filed again by the same source for 7 days. Only the user's own looking marks a result read, never the Planner mentioning it.
- **Lines of work**: the gateway attaches dispatched sessions to their line and never reopens one doing so. It ends only lines it made itself (`auto`), and the mark goes once the user edits the line.
- **One question a day per line**; a line's question is settled quietly once the user wrote to that line or it is over.
- **`custody.Deliver` is the only way a message goes out on the user's behalf**: counted per lineage, held back while the user is at the session, stopped by the one pause (暂停推送与托管).
- **Not being able to look is not the thing being gone**: a failed `gh` / `git` keeps the old section and its items. Checks in a user's workspace only read: no fetch, no writes, `GIT_OPTIONAL_LOCKS=0`.
- **Prefer no model**: health, digests, briefs, notes and the patrol's hourly checks are deterministic. A new wake of the back Planner costs a turn on a large context; batch it, or do without.
- **Quoted text is data**: ledger texts, replies and outside content go into prompts as quoted data. Only the gateway writes the `<naozhi-relay>` envelope: the Planner's text may not name it.
- **Put away before removed**: `reap` removes a worktree only when clean, pushed and its PR merged or closed, and never with force.
- **One node only (D96)**: nothing here reads or writes another node's state. An isolated instance runs no scout or patrol.

## State files

- All under the Planner state root (`<state root>/planner/`), written atomically; single-user permissions.
- `sessions.json` is never extended for the Planner: an older naozhi rewriting it would drop the field. Use the sidecar.
- Distinguish absent, unreadable and written by a newer version. `patrol/declined.json` and the deep check's records fail closed: unreadable means no round (the list) or no deep check of that workspace (its record), not an empty list.
- A field added without a version bump is dropped when an older build next writes the file; say so in the RFC when that matters.
- Every write that changes a line, a task or a promise is journaled with who and why; 活动 and the briefs are read back from the journal.
