// Package datadir owns the on-disk layout policy for naozhi's state: given the
// directory a store file lives in, it is the only place that knows what the
// siblings are called (#1175, #2641).
//
// There is no data root in the config. There are TWO independently
// configurable store files with no same-directory constraint:
// `session.store_path` and `cron.store_path`. So a Layout wraps ONE store
// directory, constructed from a store file path (ForStore) or from a root the
// caller already holds (FromRoot). One Layout carrying both store paths would
// put RunsRoot() one method call away from reading the session root; one
// Layout per store file makes that miswiring unrepresentable.
//
// A configured path is never rebuilt from a root — Layout only ever derives
// SIBLINGS. The store file path itself stays whatever the operator wrote.
package datadir

import (
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// DirMode is the contractual mode for every naozhi-owned data directory.
// 0o700 keeps session state, event logs, and cron job/run JSON (which embed
// script source, env values, and output summaries) unreadable by other OS
// users on a shared host.
const DirMode fs.FileMode = 0o700

// Layout is the directory one store file lives in, plus the names of its
// siblings. Value type with one field: there is no nil Layout, no constructor
// that can fail, and nothing to nil-guard at an injection site (the typed-nil
// hazard of #377 / #2551 / #2561 cannot arise).
//
// The zero Layout has an empty root and every method returns "" — the same
// degrade-quietly behaviour the open-coded sites had when the store path was
// unset, and what EnsureDir already treats as a no-op.
type Layout struct {
	root string
}

// ForStore returns the Layout of the directory holding storePath. This is the
// constructor for the two configured store files; the file's own name is the
// caller's to keep.
func ForStore(storePath string) Layout {
	if storePath == "" {
		return Layout{}
	}
	return Layout{root: filepath.Dir(storePath)}
}

// FromRoot returns the Layout of an already-known state root, for callers that
// are handed the directory rather than a store file (ServerOptions.StateDir).
func FromRoot(root string) Layout {
	return Layout{root: root}
}

// Root is the directory itself.
func (l Layout) Root() string { return l.root }

// Join names a path inside the layout. Empty root yields "" rather than a
// root-relative path, so an unset store path cannot turn into a write at the
// filesystem root.
func (l Layout) Join(parts ...string) string {
	if l.root == "" {
		return ""
	}
	return filepath.Join(append([]string{l.root}, parts...)...)
}

// Session-store siblings.

// SessionIDsPath is the known-session-ID ledger (<root>/session-ids.json).
func (l Layout) SessionIDsPath() string { return l.Join("session-ids.json") }

// WorkspaceOverridesPath is the per-session workspace override file.
func (l Layout) WorkspaceOverridesPath() string { return l.Join("workspace-overrides.json") }

// EventsRoot is the per-session event-log directory (<root>/events).
func (l Layout) EventsRoot() string { return l.Join("events") }

// APIWatchRoot is the model API observation directory (<root>/apiwatch).
func (l Layout) APIWatchRoot() string { return l.Join("apiwatch") }

// CostRoot is the cost-ledger directory (<root>/cost).
func (l Layout) CostRoot() string { return l.Join("cost") }

// SessionRunsRoot is the per-session run-record directory
// (<root>/session-runs). Sole definition of that name: runhistory.NewStore
// takes this path rather than appending the segment itself, so the cost
// reporter and the store cannot disagree about where records live.
func (l Layout) SessionRunsRoot() string { return l.Join("session-runs") }

// CLIDebugRoot is the per-session CLI debug-log directory (<root>/cli-debug).
// Populated only when the operator opts in via NAOZHI_CLI_DEBUG; it holds raw
// `claude --debug-file` output (HTTP request/response + retry status codes),
// so a leaked file would expose prompt/tool internals — hence the same 0o700
// EnsureDir hardening as the other state roots.
func (l Layout) CLIDebugRoot() string { return l.Join("cli-debug") }

// SessionSettingsRoot holds the per-session Claude settings files
// (<root>/session-settings/<keyhash>.json): the naozhi-owned settings plus a
// session's crossSessionInbound / permissions.deny overrides.
func (l Layout) SessionSettingsRoot() string { return l.Join("session-settings") }

// ShimsRoot is the shim state directory when session.shim.state_dir is unset
// (<root>/shims): an instance with its own store_path finds only its own
// shims, never another instance's to shut down as argv drift.
func (l Layout) ShimsRoot() string { return l.Join("shims") }

// AccessProfileSecretsRoot holds per-profile secret material.
func (l Layout) AccessProfileSecretsRoot() string { return l.Join("access-profile-secrets") }

// SysSessionsRoot is the sysession runner's working directory
// (<root>/sys-sessions). Every sysession consumer MUST agree on it: it is the
// history panel's SkipWorkspace filter target, so a JSONL landing anywhere else
// leaks into the history list.
func (l Layout) SysSessionsRoot() string { return l.Join("sys-sessions") }

// NaozhiSettingsPath is the generated Claude settings file naozhi passes via
// --settings (<root>/naozhi-settings.json).
func (l Layout) NaozhiSettingsPath() string { return l.Join("naozhi-settings.json") }

// UISettingsPath is the dashboard UI-preferences file (<root>/ui-settings.json).
// Operator-chosen presentation state (today: theme) that used to live only in
// browser localStorage; persisting it server-side lets the choice survive a
// browser/device change or a cache clear. Single-user model: one file per
// instance (docs note in internal/uiprefs).
func (l Layout) UISettingsPath() string { return l.Join("ui-settings.json") }

// UpdateSchedulePath is the auto-update checker's next check time
// (<root>/update-check.json), kept so a restart does not start the interval
// over.
func (l Layout) UpdateSchedulePath() string { return l.Join("update-check.json") }

// ProjectsIndexPath is naozhi's per-project bookkeeping for projects.root
// (<root>/projects-index.json): the sidebar order of projects whose
// .naozhi/project.yaml carries none, so discovery never writes into a
// project directory.
func (l Layout) ProjectsIndexPath() string { return l.Join("projects-index.json") }

// PlannerRoot is the Planner state root (<root>/planner). Everything the
// Planner adds lives beneath it and no existing file is touched, so rolling
// back is "install the old binary and delete this directory"; an isolated
// instance with its own store_path gets its own root.
func (l Layout) PlannerRoot() string { return l.Join("planner") }

// PlannerLogRoot holds the Planner journal's monthly <YYYY-MM>.jsonl files
// (<root>/planner/log).
func (l Layout) PlannerLogRoot() string { return l.Join("planner", "log") }

// PlannerWorkspacesPath is the workspace registry
// (<root>/planner/workspaces.json).
func (l Layout) PlannerWorkspacesPath() string { return l.Join("planner", "workspaces.json") }

// PlannerIndexPath is the session index the Planner reads instead of asking
// every session (<root>/planner/index.json, docs/rfc/planner.md §6.2).
func (l Layout) PlannerIndexPath() string { return l.Join("planner", "index.json") }

// PlannerBgWorkDir is the back Planner session's working directory
// (<root>/planner/bg), apart from the front's so each keeps its own
// transcripts and auto-memory.
func (l Layout) PlannerBgWorkDir() string { return l.Join("planner", "bg") }

// PlannerBgAgentPath is the back Planner's own state (<root>/planner/agent-bg.json):
// what the front keeps in agent.json, minus the stop switch, which is the
// front's alone.
func (l Layout) PlannerBgAgentPath() string { return l.Join("planner", "agent-bg.json") }

// PlannerWorkDir is the front Planner session's working directory
// (<root>/planner/main): inside the state root, so the Planner loads no
// repository's CLAUDE.md, skills or .mcp.json.
func (l Layout) PlannerWorkDir() string { return l.Join("planner", "main") }

// PlannerAgentPath is the front Planner's own state: the runtime stop switch
// (for both sessions) and the day of its last shift change
// (<root>/planner/agent.json).
func (l Layout) PlannerAgentPath() string { return l.Join("planner", "agent.json") }

// PlannerTurnsPath is the sources of the Planner requests in flight, kept
// so a turn a shim carries over a restart is judged by them
// (<root>/planner/turns.json, docs/rfc/planner.md §15.6 安全).
func (l Layout) PlannerTurnsPath() string { return l.Join("planner", "turns.json") }

// PlannerHandoffRoot holds the daily handoff summaries, one
// <YYYY-MM-DD>.md per shift change (<root>/planner/handoff).
func (l Layout) PlannerHandoffRoot() string { return l.Join("planner", "handoff") }

// PlannerParkedPath is the 搁置区, the "等你定" items set aside: one line
// each with its source and the day it moved in (<root>/planner/parked.md,
// docs/rfc/planner.md §15.14 ⑤). Under the Planner's read scope, and the
// user may edit it.
func (l Layout) PlannerParkedPath() string { return l.Join("planner", "parked.md") }

// PlannerFrontsPath is the ledger of the user's lines of work the Planner
// keeps (<root>/planner/fronts.json, docs/rfc/planner.md §15.17), inside
// its read scope.
func (l Layout) PlannerFrontsPath() string { return l.Join("planner", "fronts.json") }

// PlannerHabitPath counts the dispatches the Planner gave a topic, by
// workspace and topic, and keeps which were put to the user as a standing
// task (<root>/planner/habit.json, docs/rfc/planner.md §15.24, D152).
func (l Layout) PlannerHabitPath() string { return l.Join("planner", "habit.json") }

// PlannerDecidePath is when each "等你定" item of the handoffs was first
// written as it now reads (<root>/planner/handoff/decide.json), which is
// what judges an item untouched.
func (l Layout) PlannerDecidePath() string { return l.Join("planner", "handoff", "decide.json") }

// PlannerSessionsRoot holds the session sidecar files, one
// <sha256(key)>.json per session with Planner fields (lineage, purpose;
// <root>/planner/sessions, §3.7). sessions.json is never touched.
func (l Layout) PlannerSessionsRoot() string { return l.Join("planner", "sessions") }

// PlannerDigestRoot holds the session digests the Planner reads instead of
// the event logs, one <persist.KeyHash(key)>.md per session beside its
// <hash>.json state (<root>/planner/digest, §15.12 ②): under the Planner
// root its Read rule already covers.
func (l Layout) PlannerDigestRoot() string { return l.Join("planner", "digest") }

// PlannerInboxPath holds the "等你" items (<root>/planner/inbox.json,
// §15.1).
func (l Layout) PlannerInboxPath() string { return l.Join("planner", "inbox.json") }

// PlannerPromisesPath holds the promises the Planner made to the user
// (<root>/planner/promises.json, §3.6).
func (l Layout) PlannerPromisesPath() string { return l.Join("planner", "promises.json") }

// PlannerPushStatePath holds the push pause and today's push count
// (<root>/planner/notify.json).
func (l Layout) PlannerPushStatePath() string { return l.Join("planner", "notify.json") }

// PlannerScoutRoot holds the scout's state: its cursors, the findings
// already seen, the next day's calendar and each run's record
// (<root>/planner/scout, docs/rfc/planner.md §15.6).
func (l Layout) PlannerScoutRoot() string { return l.Join("planner", "scout") }

// PlannerScoutWorkDir is the scout sessions' working directory; the history
// popover hides the CLI transcripts it leaves (<root>/planner/scout/work).
func (l Layout) PlannerScoutWorkDir() string { return l.Join("planner", "scout", "work") }

// PlannerMeetingsRoot holds the recorded meetings, one directory each with
// the audio, transcript and summary (<root>/planner/meetings,
// docs/rfc/meeting-notes.md §6): under the Planner's root, so it can read them.
func (l Layout) PlannerMeetingsRoot() string { return l.Join("planner", "meetings") }

// ScoutMCPConfigPath is the scout session's --mcp-config, cli.mcp_config
// cut down to the scout's servers. It sits with the per-session settings,
// out of the Planner's reach (<root>/session-settings/scout-mcp.json).
func (l Layout) ScoutMCPConfigPath() string { return l.Join("session-settings", "scout-mcp.json") }

// PlannerReaderRoot holds the Planner's web lookups (§15.12 ⑨): the
// shift's count, today's cache and each run's record
// (<root>/planner/reader).
func (l Layout) PlannerReaderRoot() string { return l.Join("planner", "reader") }

// PlannerGitHubRoot holds one markdown file of GitHub issues per
// registered repository, for the Planner to read (<root>/planner/github,
// docs/rfc/planner.md §15.14 ⑤).
func (l Layout) PlannerGitHubRoot() string { return l.Join("planner", "github") }

// PlannerPatrolRoot holds the project patrol's files, for the Planner to
// read: one markdown file per workspace looked over and naozhi.md
// (<root>/planner/patrol, docs/rfc/planner.md §15.23).
func (l Layout) PlannerPatrolRoot() string { return l.Join("planner", "patrol") }

// ReaderMCPConfigPath is a lookup's reader session's --mcp-config,
// cli.mcp_config cut down to the web search servers and the internal page
// read, beside the scout's (<root>/session-settings/reader-mcp.json).
func (l Layout) ReaderMCPConfigPath() string { return l.Join("session-settings", "reader-mcp.json") }

// PlannerMCPConfigPath is planner:main's --mcp-config, cli.mcp_config cut
// down to the servers whose read tools the Planner has, beside the scout's
// (<root>/session-settings/planner-mcp.json).
func (l Layout) PlannerMCPConfigPath() string {
	return l.Join("session-settings", "planner-mcp.json")
}

// TaskMCPConfigPath is the --mcp-config of a dispatched session whose
// dispatch allowed write tools (mcp_tools, docs/rfc/planner.md D98):
// cli.mcp_config with those servers' write switch on, beside the scout's, named by the key's hash
// (<root>/session-settings/task-mcp-<hash>.json).
func (l Layout) TaskMCPConfigPath(keyHash string) string {
	return l.Join("session-settings", "task-mcp-"+keyHash+".json")
}

// PlannerRunMarkerPath is written at start and removed on a clean shutdown
// (<root>/planner/running); finding it at start means the last run did not
// end cleanly.
func (l Layout) PlannerRunMarkerPath() string { return l.Join("planner", "running") }

// PlannerAttachmentsRel is PlannerAttachmentsRoot relative to the root, in
// the forward-slash form an EventEntry.ImagePaths value carries.
const PlannerAttachmentsRel = "planner/attachments"

// PlannerAttachmentsRoot holds the originals of the images tools return
// (<root>/planner/attachments, docs/rfc/planner.md §15.1 W1 / D83), in the
// internal/attachment day-dir + .meta layout. It is in the state root rather
// than a workspace so a screenshot never lands in the session's repository.
func (l Layout) PlannerAttachmentsRoot() string {
	return l.Join(filepath.FromSlash(PlannerAttachmentsRel))
}

// Cron-store siblings.

// RunsRoot is the cron run-record root (<root>/runs), with per-job
// subdirectories beneath it. Derived from the CRON store's layout — callers
// must build this Layout from cron.store_path, never from the session's.
func (l Layout) RunsRoot() string { return l.Join("runs") }

// EnsureDir creates path (and parents) at DirMode and tightens it down to a
// safe state, returning an error only when path cannot be made usable as a
// private directory.
//
// Steps:
//  1. MkdirAll(path, 0o700) — fails hard if the directory can't be created.
//  2. Lstat the leaf: reject a symlink or non-directory (a planted
//     <dataDir>/X → /etc symlink would otherwise silently redirect every
//     subsequent write outside the data root; MkdirAll does not error on a
//     symlink-to-dir). This is the authoritative redirect guard.
//  3. Chmod the leaf to 0o700 when it carries looser perms. MkdirAll only
//     applies perm to directories it actually creates, so a pre-existing
//     0o755 tree keeps its mode without this step. Chmod failure is logged
//     and tolerated (containers with read-only / non-owned bind mounts can't
//     chmod) — the Lstat redirect guard, not the mode, is the security
//     boundary.
//
// Empty path is a no-op (nil) so callers that derive the path from an
// unset data root degrade quietly, matching the prior os.MkdirAll-guarded
// call sites.
func EnsureDir(path string) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(path, DirMode); err != nil {
		return fmt.Errorf("create data directory %q: %w", path, err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("stat data directory %q: %w", path, err)
	}
	if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return fmt.Errorf("data directory %q is a symlink or non-directory (mode %s); refusing to use", path, fi.Mode())
	}
	if perm := fi.Mode().Perm(); perm != DirMode {
		if cerr := os.Chmod(path, DirMode); cerr != nil {
			slog.Warn("datadir: chmod to 0700 failed; leaving prior mode",
				"path", path, "had_mode", perm.String(), "err", cerr)
		} else {
			slog.Info("datadir: corrected directory mode to 0700",
				"path", path, "had_mode", perm.String())
		}
	}
	return nil
}
