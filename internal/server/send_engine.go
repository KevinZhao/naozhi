// send_engine.go — sendEngine is the dashboard's send pipeline: it submits
// validated sends to turn.Orchestrator and keeps the accounting that lets
// Shutdown wait for the turn goroutines it starts. Hub (WS entry) and
// SendHandler (HTTP entry) each hold one *sendEngine and no longer know about
// each other.
//
// sessionSend stays in send.go: two contract tests read "send.go" by filename
// (one of them the R175-SEC-P1 log-injection redaction gate, which would go
// silently green against a file that no longer holds sessionSend). See
// docs/rfc/send-engine-extraction.md §2.2.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/project"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/turn"
	"github.com/naozhi/naozhi/internal/wsproto"
)

// sendEngine is the validate → Submit → TrackSend chain that both transports
// share. Construct it only with newSendEngine: a zero value is a hazard, not a
// convenience — allowedRoot "" disables validateWorkspace's containment check
// entirely (server_validate.go), a nil ctx panics inside the detached
// remote-proxy goroutine where net/http's recover cannot reach, and a nil
// turns or router panics on the send / attachment-fallback paths.
type sendEngine struct {
	// ── owned state (migrated off Hub) ──
	// turns runs every turn, the IM dispatcher's too (one Orchestrator over
	// the composition root's queue).
	turns *turn.Orchestrator
	// wg tracks background send goroutines so drain can wait for them before
	// router/session state is torn down.
	wg sync.WaitGroup
	// trackMu + closed serialise a late Add(1) with drain's Wait.
	// CONTRACT: every goroutine registered on wg MUST go through TrackSend()
	// and honour its shuttingDown result; a direct wg.Add(1) can outlive
	// drain and dereference torn-down maps.
	trackMu sync.Mutex
	closed  bool
	// ctx is the engine's own child of sendEngineOpts.Ctx; drain cancels it.
	ctx    context.Context
	cancel context.CancelFunc
	// dedup answers a repeated turn ID from a primary (relayed or direct
	// sends) with the first answer.
	dedup *sendDedup
	// plannerTurns is the sources of the Planner turns in flight.
	plannerTurns plannerTurns

	// ── shared dependencies ──
	// INVARIANT: read-only after construction. Hub keeps its own reference to
	// each of these because the subscribe / broadcast / eventpush paths use
	// them too; both sides must point at the same instance
	// (send_engine_contract_test.go). Deduplicating them is Epic K (#2549).
	router      sendEngineRouter
	resolver    *session.KeyResolver
	agents      map[string]session.AgentOpts
	projectMgr  *project.Manager
	scratchPool *session.ScratchPool
	allowedRoot string
	// taskOpts is ServerOptions.TaskOpts; nil when not wired.
	taskOpts func(key string) (session.AgentOpts, bool)
	// tasks is ServerOptions.Tasks; nil when not wired.
	tasks *task.Board

	// notify is the only way out to the dashboard; never nil after
	// newSendEngine (a nil interface would panic inside a turn goroutine,
	// where the turn's recover would swallow it and the message would just
	// vanish).
	notify sendNotifier
}

// sendEngineOpts is what buildWSStack hands newSendEngine. Kept as a
// struct (not positional args) so a new dependency is a compile-time addition
// at one call site rather than a silently-zero field.
type sendEngineOpts struct {
	Turns       *turn.Orchestrator
	Ctx         context.Context
	Router      sendEngineRouter
	Resolver    *session.KeyResolver
	Agents      map[string]session.AgentOpts
	ProjectMgr  *project.Manager
	ScratchPool *session.ScratchPool
	AllowedRoot string
	TaskOpts    func(key string) (session.AgentOpts, bool)
	Tasks       *task.Board
	Notify      sendNotifier
	// PlannerTurnsPath is the Planner turn ledger's file; "" keeps it in
	// memory only.
	PlannerTurnsPath string
}

// newSendEngine is the only constructor. It does not reject a nil Router or
// Turns: an engine built for a test that never sends needs neither, and
// newHubForTest wires both. What it does guarantee is that ctx and notify
// are usable, because both have failure modes that are silent or fatal
// rather than a plain error. The engine's ctx is its own child of o.Ctx, so drain can cancel
// it without reaching into whoever owns the parent.
func newSendEngine(o sendEngineOpts) *sendEngine {
	if o.Ctx == nil {
		// Mirrors NewHub's ParentCtx handling. context.WithTimeout(nil, …)
		// panics, and the remote-proxy call site is a detached goroutine.
		o.Ctx = context.Background()
	}
	ctx, cancel := context.WithCancel(o.Ctx)
	notify := o.Notify
	// Typed-nil unwrap: a nil *wsBroadcaster boxed into the interface reads
	// non-nil, so the guard looks at the concrete type.
	if bn, ok := notify.(*wsBroadcaster); ok && bn == nil {
		notify = nil
	}
	if notify == nil {
		notify = nopNotifier{}
	}
	e := &sendEngine{
		turns:       o.Turns,
		ctx:         ctx,
		cancel:      cancel,
		dedup:       newSendDedup(),
		router:      o.Router,
		resolver:    o.Resolver,
		agents:      o.Agents,
		projectMgr:  o.ProjectMgr,
		scratchPool: o.ScratchPool,
		allowedRoot: o.AllowedRoot,
		taskOpts:    o.TaskOpts,
		tasks:       o.Tasks,
		notify:      notify,
	}
	e.plannerTurns.load(ctx, o.PlannerTurnsPath)
	return e
}

// TrackSend reserves a wg slot for a background send goroutine and returns a
// release function plus a shuttingDown flag. When shuttingDown is true the
// caller MUST NOT spawn the goroutine.
func (e *sendEngine) TrackSend() (release func(), shuttingDown bool) {
	e.trackMu.Lock()
	defer e.trackMu.Unlock()
	if e.closed {
		return func() {}, true
	}
	e.wg.Add(1)
	return e.wg.Done, false
}

// drain cancels the engine's ctx, closes TrackSend's admission window and
// waits for every goroutine it admitted; idempotent. IM turns run untracked.
// Three hard preconditions, invisible to -race (send-engine-extraction.md §3):
// the caller's own ctx is cancelled (h.cancel() for the WS remote proxies),
// else wg.Wait sits out a remote RPC's timeout; the broadcaster is closed,
// else a waited BroadcastSessionsUpdate arms a debounce callback past
// Shutdown; the caller holds none of the subscriber registry's or
// debouncer's locks, which the waited goroutines re-enter (deadlock). It
// runs before the node connections close, so no RPC writes a closed conn.
func (e *sendEngine) drain() {
	e.cancel()
	e.trackMu.Lock()
	e.closed = true
	e.trackMu.Unlock()
	e.wg.Wait()
}

// ── method surface for SendHandler (#2632) ──
//
// Everything below exists so dashboard_send.go never reaches into an engine
// field. Until #2632 the HTTP handler read h.engine.allowedRoot / .resolver /
// .ctx / .notify / .router directly (8 sites) — the same "two views of one
// state" shape #2551 set out to remove, just spelled differently. A new
// dependency of dashboard_send.go arrives as a method here, not as an
// `engine.<lowercase>` field read.

// remoteSendTimeout caps one remote-node Send RPC, from either path. A node
// answers once the session is up, so the first send to a new session waits
// out its spawn (~12s for an ACP backend); a shorter cap reports a send the
// node took as "unknown".
const remoteSendTimeout = 60 * time.Second

// remoteSend forwards an HTTP send to a remote node in a tracked goroutine and
// returns false — without spawning anything — when the engine is draining.
//
// The goroutine inherits e.ctx so drain cancels an in-flight RPC, and
// caps it at remoteSendTimeout so a hung node cannot hold a drain slot for the
// process lifetime. There is no ack channel on the HTTP path, so a transport
// error fans out via broadcastRemoteSendError (F1);
// remote transport errors are never informational, so unlike httpOrigin
// nothing is filtered. Neither is a node that answers busy: the message was
// not buffered.
func (e *sendEngine) remoteSend(nc node.Conn, nodeID string, req node.SendRequest) (accepted bool) {
	release, shuttingDown := e.TrackSend()
	if shuttingDown {
		return false
	}
	go func() {
		defer release()
		ctx, cancel := context.WithTimeout(e.ctx, remoteSendTimeout)
		defer cancel()
		key := req.Key
		res, err := nc.Send(ctx, req)
		if err != nil {
			slog.Error("remote send",
				"node", osutil.SanitizeForLog(nodeID, 128),
				"key", sessionkey.SanitizeLogAttr(key), "err", err)
			f := wsproto.SendError{Key: key, Node: nodeID, SendID: req.TurnID, Error: remoteSendErrorText(err, asyncErrorMessage(err))}
			if errors.Is(err, node.ErrSendUnknown) {
				// As the WS path's send_ack "unknown": the tab keeps the
				// message and retries it under the same turn ID.
				f.Status, f.TurnID = string(sendAckUnknown), req.TurnID
				nc.RefreshSubscription(key)
			}
			e.notify.broadcastRemoteSendError(f)
		} else if res.Status == string(sendAckBusy) {
			e.notify.broadcastRemoteSendError(wsproto.SendError{Key: key, Node: nodeID, SendID: req.TurnID, Error: errSendBusy.Error()})
		} else if res.Status != string(sendAckReset) {
			nc.RefreshSubscription(key)
		}
		e.notify.BroadcastSessionsUpdate()
	}()
	return true
}

// gateRemoteAccess refuses remote dispatch for a scratch: key or a key whose
// session resolves to a non-default access profile; the env overlay is
// host-local and never crosses the wire (RFC project-access-profile P1-a).
// Thin over gateRemoteAccessProfile so the handler needs no resolver.
func (e *sendEngine) gateRemoteAccess(targetNode, key string) error {
	return gateRemoteAccessProfile(e.resolver, targetNode, key)
}

// validateWorkspace resolves p and checks it against the engine's allowedRoot
// (server_validate.go semantics: "" root means unrestricted).
func (e *sendEngine) validateWorkspace(p string) (string, error) {
	return validateWorkspace(p, e.allowedRoot)
}

// bindWorkspace validates workspace and persists it as the chat-level
// override for chatKey, so later sends on any agent under that chat resume
// there. Returns validateWorkspace's generic client-facing error on rejection
// and writes nothing in that case.
func (e *sendEngine) bindWorkspace(chatKey, workspace string) error {
	wsPath, err := e.validateWorkspace(workspace)
	if err != nil {
		return err
	}
	e.router.SetWorkspace(chatKey, wsPath)
	return nil
}

// sessionWorkspace is the key's effective workspace without a request
// override: the live session's Workspace() (the CLI's actual cwd) if it is
// running, else the router's saved chat-key override. Empty when neither is
// known. The router lookup takes the chat-key prefix — the ":<agent>" suffix
// is not part of the workspace override key.
func (e *sendEngine) sessionWorkspace(key string) string {
	if sess := e.router.SessionFor(key); sess != nil {
		if ws := sess.Workspace(); ws != "" {
			return ws
		}
	}
	chatKey := key
	if idx := strings.LastIndexByte(key, ':'); idx > 0 {
		chatKey = key[:idx]
	}
	return e.router.Workspace(chatKey)
}

// resolveAttachmentWorkspace picks the validated absolute path to write
// file_ref attachments under for the given session key: an explicit
// reqWorkspace if the request carries one, else sessionWorkspace (the
// dashboard does not re-announce the workspace on every send). Returns
// validateWorkspace's generic client-facing error on rejection.
//
// A saved workspace is revalidated against allowedRoot on every call: it may
// predate a tightened root.
func (e *sendEngine) resolveAttachmentWorkspace(key, reqWorkspace string) (string, error) {
	if reqWorkspace != "" {
		return e.validateWorkspace(reqWorkspace)
	}
	ws := e.sessionWorkspace(key)
	if ws == "" {
		return "", fmt.Errorf("workspace is not a valid directory")
	}
	return e.validateWorkspace(ws)
}

// nopNotifier absorbs broadcasts for an engine built without a broadcaster, so the
// engine itself carries no nil checks on the send hot path.
type nopNotifier struct{}

func (nopNotifier) BroadcastSessionReady(string)               {}
func (nopNotifier) BroadcastSessionsUpdate()                   {}
func (nopNotifier) broadcastState(string, string, string)      {}
func (nopNotifier) broadcastSendError(string, string, string)  {}
func (nopNotifier) broadcastRemoteSendError(wsproto.SendError) {}
