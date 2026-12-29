// connector_rpc.go owns the reverse-RPC method dispatch invoked by handleConn
// for every "request" frame from the primary. Each branch validates inputs,
// calls into router / projectMgr / discovery, and marshals the response via
// marshalResult (connector.go).
package upstream

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"syscall"

	"github.com/naozhi/naozhi/internal/backendid"
	"github.com/naozhi/naozhi/internal/claudefs"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/discovery"
	"github.com/naozhi/naozhi/internal/limits"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/session/sessionview"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// answerList replaces a list body the primary already holds (its tag in
// params) with the short unchanged answer; errors pass through.
func answerList(params json.RawMessage) func(json.RawMessage, error) (json.RawMessage, error) {
	return func(body json.RawMessage, err error) (json.RawMessage, error) {
		if err != nil {
			return nil, err
		}
		return node.AnswerListFetch(params, body), nil
	}
}

// handleRequest dispatches a reverse-RPC request received from the primary.
//
// Context rule: connCtx is cancelled when handleConn returns (WS drop, ping
// timeout, shutdown) — use it for work that is meaningless once this
// connection ends (send's session spawn, fetch_events) so
// reconnects do not leak goroutines. appCtx is cancelled only when the
// Connector shuts down — takeover and close_discovered use it because the
// CLI child must survive a reconnect while WaitAndCleanup / Takeover run.
// A sent turn uses neither: it runs on the node's Orchestrator. New branches
// default to connCtx.
func (c *Connector) handleRequest(appCtx, connCtx context.Context, req node.ReverseMsg, wg *sync.WaitGroup) (json.RawMessage, error) {
	switch req.Method {
	case "fetch_sessions":
		return answerList(req.Params)(marshalResult(c.listSessions()))

	case "api":
		return c.handleAPI(connCtx, req.Params)

	case "fetch_projects":
		if c.projMgr == nil {
			return marshalResult([]any{})
		}
		return answerList(req.Params)(marshalResult(c.projMgr.All()))

	case "fetch_discovered":
		if fn := c.discovery.Sessions; fn != nil {
			return answerList(req.Params)(fn())
		}
		return marshalResult([]any{})

	case "fetch_discovered_preview":
		var p struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("fetch_discovered_preview params: %w", err)
		}
		// Defense-in-depth at the RPC boundary (mirrors takeover /
		// close_discovered) so a compromised primary cannot pass ".." /
		// path-traversal session IDs even if the internal check is removed.
		if p.SessionID != "" && !claudefs.IsValidSessionID(p.SessionID) {
			return nil, fmt.Errorf("invalid session_id format")
		}
		if fn := c.discovery.Preview; fn != nil {
			return fn(p.SessionID)
		}
		return marshalResult([]any{})

	case "fetch_events":
		var p struct {
			Key    string `json:"key"`
			After  int64  `json:"after"`
			Before int64  `json:"before"`
			Limit  int    `json:"limit"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("fetch_events params: %w", err)
		}
		if err := sessionkey.ValidateSessionKey(p.Key); err != nil {
			return nil, fmt.Errorf("fetch_events key: %w", err)
		}
		sess := c.router.SessionFor(p.Key)
		if sess == nil {
			if res, ok, err := c.putAwayEvents(connCtx, p.Key, p.After, p.Before, p.Limit); ok {
				return res, err
			}
			// %q escapes bidi/C1/newline bytes that would otherwise reach slog
			// on the opposite node via err.Error().
			return nil, fmt.Errorf("session not found: %q", p.Key)
		}
		if p.After <= 0 && (p.Before > 0 || p.Limit > 0) {
			entries, hasMore := eventsPage(connCtx, sess, p.Before, p.Limit)
			return marshalResult(eventsPageResult{Events: clievent.ForWire(entries), HasMore: hasMore})
		}
		// #2456: re-admit the watermark ms (same rule as the WS subscribe
		// catch-up) so a same-ms sibling is not lost across the relay.
		return marshalResult(clievent.ForWire(sess.EventEntriesSince(clievent.SinceInclusive(p.After))))

	case "fetch_backends":
		// Return THIS node's backend manifest for the primary's node-aware
		// picker. detected is nil: it only feeds a LOCAL dashboard's doctor
		// panel, and probing --version per binary would add a fork-storm to
		// the reverse-RPC hot path. BackendsManifest coerces nil to [].
		return marshalResult(c.router.BackendsManifest(nil))

	case "send":
		var p struct {
			Key       string `json:"key"`
			Text      string `json:"text"`
			Workspace string `json:"workspace"`
			Backend   string `json:"backend"`   // node.CapSendBackend
			ResumeID  string `json:"resume_id"` // node.CapSendBackend
			TurnID    string `json:"turn_id"`   // node.CapSendIdempotent
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("send params: %w", err)
		}
		if err := sessionkey.ValidateSessionKey(p.Key); err != nil {
			return nil, fmt.Errorf("send key: %w", err)
		}
		if !backendid.IsValid(p.Backend) {
			return nil, errors.New("send backend: invalid identifier")
		}
		if p.TurnID != "" && !node.ValidTurnID(p.TurnID) {
			return nil, errors.New("send turn_id: invalid identifier")
		}
		// Reject oversized text at the trust boundary before it reaches CLI
		// stdin; a compromised primary could otherwise push up to the WS read
		// cap (~16 MB). The cap lives in internal/limits so this package does
		// not import dispatch.
		if n := len(p.Text); n > limits.MaxCoalescedText {
			return nil, fmt.Errorf("send text too long: %d bytes", n)
		}
		ws := ""
		if p.Workspace != "" {
			// Syntactic pre-check before Clean/EvalSymlinks: Clean folds
			// `/home/../etc` into `/etc`, defeating a post-Clean prefix check.
			if err := sessionview.ValidateRemoteWorkspacePath(p.Workspace); err != nil {
				return nil, fmt.Errorf("workspace path invalid: %w", err)
			}
			// With no allowed root configured the workspace cannot be bounded;
			// refuse rather than let a compromised primary root a CLI session
			// anywhere (e.g. /etc).
			if c.defaultWorkspace == "" {
				return nil, fmt.Errorf("workspace overrides disabled: no allowed root configured on this node")
			}
			clean, err := c.sanitizeWorkspacePath(p.Workspace, "workspace", false)
			if err != nil {
				return nil, err
			}
			ws = clean
		}
		// The turn runs on the node's own Orchestrator, not on connCtx: it may
		// drain IM or dashboard messages queued behind it, so a link drop must
		// not cancel it. connCtx bounds only the session spawn SubmitRelayed
		// does before it answers.
		if c.turns == nil {
			return nil, errors.New("send unavailable: turn pipeline not wired")
		}
		res, err := c.turns.SubmitRelayed(connCtx, node.SendRequest{
			Key: p.Key, Text: p.Text, Workspace: ws,
			Backend: p.Backend, ResumeID: p.ResumeID, TurnID: p.TurnID,
		})
		if err != nil {
			return nil, err
		}
		// A primary that does not read the status shows a busy send, which was
		// dropped, as accepted; an error is what it reports as a failure.
		// Queued and reset only change the wording there, so they pass.
		if res.Status == "busy" && !c.hubSendStatus.Load() {
			return nil, node.ErrSendBusy
		}
		if res.Dup {
			return marshalResult(map[string]any{"status": res.Status, "dup": true})
		}
		return marshalResult(map[string]string{"status": res.Status})

	case "takeover":
		var p struct {
			PID           int    `json:"pid"`
			SessionID     string `json:"session_id"`
			CWD           string `json:"cwd"`
			ProcStartTime uint64 `json:"proc_start_time"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("takeover params: %w", err)
		}
		if p.PID <= 0 || p.SessionID == "" {
			return nil, fmt.Errorf("pid and session_id are required")
		}
		if !claudefs.IsValidSessionID(p.SessionID) {
			return nil, fmt.Errorf("invalid session_id format")
		}
		if p.ProcStartTime == 0 {
			return nil, fmt.Errorf("proc_start_time is required")
		}
		cwd := p.CWD
		if cwd == "" {
			cwd = "unknown"
		}
		// Validate CWD against workspace root (same check as "send" RPC).
		if cwd != "unknown" {
			// Syntactic pre-check always — traversal / control bytes / relative
			// paths must not reach filepath.Clean.
			if err := sessionview.ValidateRemoteWorkspacePath(cwd); err != nil {
				return nil, fmt.Errorf("takeover cwd invalid: %w", err)
			}
			// No allowed root configured: refuse the cwd override (same policy
			// as "send").
			if c.defaultWorkspace == "" {
				return nil, fmt.Errorf("takeover cwd overrides disabled: no allowed root configured on this node")
			}
			// Takeover does not tolerate ENOENT: the shim is still alive in the directory.
			cleanCWD, err := c.sanitizeWorkspacePath(cwd, "takeover cwd", false)
			if err != nil {
				return nil, err
			}
			cwd = cleanCWD
		}
		cwdKey := sessionkey.SanitizeCWDKey(cwd)
		key := sessionkey.TakeoverKey(cwdKey)
		// Everything that can refuse runs before SIGTERM, so a refused takeover
		// leaves the external CLI running. The lease holds key until the spawn,
		// so a second takeover is refused while this CLI exits; until the
		// goroutine owns it, any return or panic releases it. Empty AgentOpts:
		// the remote node has no agents registry, so overrides (#2493) stay local.
		lease, err := c.router.ReserveTakeover(key, sessionview.AgentOpts{})
		if err != nil {
			return nil, fmt.Errorf("takeover refused: %w", err)
		}
		handedOff := false
		defer func() {
			if !handedOff {
				lease.Release()
			}
		}()
		actual, err := discovery.ProcStartTime(p.PID)
		if err != nil {
			return nil, fmt.Errorf("cannot verify process identity for pid %d: %w", p.PID, err)
		}
		if actual != p.ProcStartTime {
			return nil, fmt.Errorf("process identity mismatch (pid %d may have been reused)", p.PID)
		}
		if err := osutil.SendTerm(p.PID); err != nil {
			if !errors.Is(err, syscall.ESRCH) {
				return nil, fmt.Errorf("kill process %d: %w", p.PID, err)
			}
		}
		pid, sessionID, procStartTime, reqCWD, claudeDir := p.PID, p.SessionID, p.ProcStartTime, p.CWD, c.claudeDir
		// wg keeps reconnect waiting for in-flight cleanup; appCtx so a
		// transient connection drop does not abort cleanup already in progress.
		wg.Add(1)
		handedOff = true
		go func() {
			defer wg.Done()
			defer lease.Release() // no-op once Takeover consumed it
			defer func() {
				if r := recover(); r != nil {
					slog.Error("connector takeover panic", "key", key, "panic", r, "stack", string(debug.Stack()))
				}
			}()
			discovery.WaitAndCleanup(appCtx, pid, procStartTime, claudeDir, reqCWD, sessionID)
			if appCtx.Err() != nil {
				return // connector shutting down
			}
			if _, err := lease.Takeover(appCtx, sessionID, cwd); err != nil {
				slog.Debug("connector takeover failed", "key", key, "err", err)
			}
		}()
		return marshalResult(map[string]string{"status": "accepted", "key": key})

	case "close_discovered":
		// Proxied from the primary's handleClose: the primary already verified
		// PID ∈ discovered and the caller is an authenticated node.
		// ProcStartTime still guards against PID reuse.
		var p struct {
			PID           int    `json:"pid"`
			SessionID     string `json:"session_id"`
			CWD           string `json:"cwd"`
			ProcStartTime uint64 `json:"proc_start_time"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("close_discovered params: %w", err)
		}
		if p.PID <= 0 {
			return nil, fmt.Errorf("pid is required")
		}
		if p.ProcStartTime == 0 {
			return nil, fmt.Errorf("proc_start_time is required")
		}
		if p.SessionID != "" && !claudefs.IsValidSessionID(p.SessionID) {
			return nil, fmt.Errorf("invalid session_id format")
		}
		// CWD feeds discovery.WaitAndCleanup, which derives a lockDir and
		// os.RemoveAll's it. Reject syntactic traversal / control bytes /
		// relative paths up front; when defaultWorkspace is configured also
		// enforce the EvalSymlinks + allowed-root check takeover performs. Empty
		// defaultWorkspace falls back to syntactic-only validation (single-node).
		if p.CWD != "" {
			if err := sessionview.ValidateRemoteWorkspacePath(p.CWD); err != nil {
				return nil, fmt.Errorf("close_discovered cwd invalid: %w", err)
			}
			if c.defaultWorkspace != "" {
				// close_discovered often runs after the CLI exited and its CWD is
				// gone: tolerateMissing falls back to the cleaned path while
				// still enforcing IsAbs + allowed-root.
				cleanCWD, err := c.sanitizeWorkspacePath(p.CWD, "close_discovered cwd", true)
				if err != nil {
					return nil, err
				}
				p.CWD = cleanCWD
			}
		}
		actual, err := discovery.ProcStartTime(p.PID)
		if err != nil {
			return nil, fmt.Errorf("cannot verify process identity for pid %d: %w", p.PID, err)
		}
		if actual != p.ProcStartTime {
			return nil, fmt.Errorf("process identity mismatch (pid %d may have been reused)", p.PID)
		}
		if err := osutil.SendTerm(p.PID); err != nil {
			if !errors.Is(err, syscall.ESRCH) {
				return nil, fmt.Errorf("kill process %d: %w", p.PID, err)
			}
		}
		pid, sessionID, procStartTime, cwd, claudeDir := p.PID, p.SessionID, p.ProcStartTime, p.CWD, c.claudeDir
		// Track with connection wg so reconnect waits for this cleanup to finish.
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("connector close_discovered panic", "pid", pid, "panic", r, "stack", string(debug.Stack()))
				}
			}()
			if appCtx.Err() != nil {
				return
			}
			discovery.WaitAndCleanup(appCtx, pid, procStartTime, claudeDir, cwd, sessionID)
		}()
		return marshalResult(map[string]string{"status": "ok"})

	case "update_config":
		var p struct {
			ProjectName string          `json:"project_name"`
			Config      json.RawMessage `json:"config"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("update_config params: %w", err)
		}
		// Validate project_name up front so the ErrNotFound / ValidateConfig
		// error paths never log attacker-controlled bidi / newline bytes.
		if err := project.ValidateProjectName(p.ProjectName); err != nil {
			return nil, fmt.Errorf("update_config: %w", err)
		}
		if c.projMgr == nil {
			return nil, fmt.Errorf("projects not configured")
		}
		var cfg project.ProjectConfig
		if err := json.Unmarshal(p.Config, &cfg); err != nil {
			return nil, fmt.Errorf("invalid config: %w", err)
		}
		// Same validation the dashboard HTTP handler enforces: a compromised
		// primary must not push unbounded prompts, NUL-truncated argv, or
		// flag-injected model names through the reverse-RPC trust boundary.
		if err := project.ValidateConfig(cfg); err != nil {
			return nil, fmt.Errorf("update_config validate: %w", err)
		}
		if err := c.projMgr.UpdateConfig(p.ProjectName, cfg); err != nil {
			return nil, fmt.Errorf("update config: %w", err)
		}
		return marshalResult(map[string]string{"status": "ok"})

	case "remove_session":
		var p struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("remove_session params: %w", err)
		}
		if err := sessionkey.ValidateSessionKey(p.Key); err != nil {
			return nil, fmt.Errorf("remove_session key: %w", err)
		}
		removed := c.router.Remove(p.Key)
		return marshalResult(map[string]bool{"removed": removed})

	case "interrupt_session":
		var p struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("interrupt_session params: %w", err)
		}
		if err := sessionkey.ValidateSessionKey(p.Key); err != nil {
			return nil, fmt.Errorf("interrupt_session key: %w", err)
		}
		// Prefer the non-destructive control_request path: raw SIGINT kills
		// Claude `-p` outright, forcing a fresh spawn (losing resume context and
		// leaking socket files). Matches the dashboard HTTP / WS handlers.
		outcome := c.router.InterruptSessionSafe(p.Key)
		interrupted := outcome == sessionview.InterruptSent
		return marshalResult(map[string]bool{"interrupted": interrupted})

	case "set_session_label":
		var p struct {
			Key   string `json:"key"`
			Label string `json:"label"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("set_session_label params: %w", err)
		}
		if err := sessionkey.ValidateSessionKey(p.Key); err != nil {
			return nil, fmt.Errorf("set_session_label key: %w", err)
		}
		// Full validation (length + UTF-8 + C0/C1 control gate) again on the
		// server-role node: defends against a compromised control node shipping
		// log-injection / terminal-corruption bytes.
		label, err := sessionview.ValidateUserLabel(p.Label)
		if err != nil {
			return nil, fmt.Errorf("set_session_label label: %w", err)
		}
		updated := c.router.SetUserLabel(p.Key, label)
		return marshalResult(map[string]bool{"updated": updated})

	case "set_favorite":
		var p struct {
			ProjectName string `json:"project_name"`
			Favorite    bool   `json:"favorite"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, fmt.Errorf("set_favorite params: %w", err)
		}
		// Validate project_name at the trust boundary (mirrors update_config).
		if err := project.ValidateProjectName(p.ProjectName); err != nil {
			return nil, fmt.Errorf("set_favorite: %w", err)
		}
		if c.projMgr == nil {
			return nil, fmt.Errorf("projects not configured")
		}
		if err := c.projMgr.SetFavorite(p.ProjectName, p.Favorite); err != nil {
			return nil, fmt.Errorf("set favorite: %w", err)
		}
		return marshalResult(map[string]any{"status": "ok", "favorite": p.Favorite})

	default:
		if res, ok, err := c.handleFileRequest(req); ok {
			return res, err
		}
		// %q so bidi/C1/newline bytes in a primary-injected method name are
		// escaped before the remote logs the error string.
		return nil, fmt.Errorf("unknown method: %q", req.Method)
	}
}

// maxEventsPageLimit caps a paged fetch_events, matching the dashboard
// events endpoint's own page cap.
const maxEventsPageLimit = 500

// eventsPageResult is fetch_events' answer when the primary asks for a page.
type eventsPageResult struct {
	Events  []clievent.EventEntry `json:"events"`
	HasMore bool                  `json:"has_more"`
}

// eventsPage reads the pages the dashboard's events endpoint serves locally:
// before > 0 is a "load earlier" page, else the opening page for a page-size
// hint (bounded like a want_history subscribe's). Entries are never nil.
func eventsPage(ctx context.Context, sess Session, before int64, limit int) ([]clievent.EventEntry, bool) {
	if limit <= 0 || limit > maxEventsPageLimit {
		limit = maxEventsPageLimit
	}
	var entries []clievent.EventEntry
	var hasMore bool
	if before > 0 {
		entries, hasMore = sess.EventPageBeforeCtx(ctx, before, limit)
	} else {
		pageCtx, cancel := context.WithTimeout(ctx, subscribeHistoryTimeout)
		entries, hasMore = sess.InitialHistoryPage(pageCtx, limit)
		cancel()
	}
	if entries == nil {
		entries = []clievent.EventEntry{}
	}
	return entries, hasMore
}
