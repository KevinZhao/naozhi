package server

import (
	"context"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/naozhi/naozhi/internal/dashboard/auth"
	"github.com/naozhi/naozhi/internal/session"
)

// Hub manages WebSocket client connections and event subscriptions. Its
// state lives in sub-objects that own their locks and fields: subs (who is
// connected, authenticated and subscribed), admit (connection caps, rate
// limits, credentials), engine (the send pipeline), bcast (frame fan-out and
// sessions_update coalescing) and tailers (agent JSONL tailing). engine and
// bcast are siblings buildWSStack builds and hands in; the Hub uses them and
// orders the teardown of all of them in Shutdown.
type Hub struct {
	// subs is who is connected, authenticated and subscribed to what.
	subs *subscriberRegistry
	// router is the HubRouter consumer subset (consumer.go) so tests can
	// inject a fake.
	router HubRouter
	// engine is the send pipeline; SendHandler holds the same instance, both
	// taken from buildWSStack's wiring.
	// Named engine, not send, because wsClient already has a `send` channel
	// and h.send / c.send would read alike.
	engine *sendEngine
	// nodes is the same registry instance as Server.nodes (pinned by
	// hub_shared_state_test.go); the registry owns its mutex.
	nodes *nodeRegistry
	// resolver centralises session key → opts derivation; nil keeps the
	// inline fallback for tests.
	resolver *session.KeyResolver
	// scheduler is the narrow CronView hook: stub revival on re-subscribe
	// and first-prompt auto-save. Nil keeps both dormant.
	scheduler   CronView
	uploadStore *uploadStore    // optional, for resolving WS-sent file_ids
	ctx         context.Context // cancelled on Shutdown to stop push loops and WS remote proxies
	cancel      context.CancelFunc

	// resubscribeInterval is how often a push loop whose process went away
	// looks for a new one (defaultResubscribeInterval; tests shorten it).
	resubscribeInterval time.Duration
	// historyRetryInterval is how soon a push loop retries a history frame
	// dropped on a full send buffer (defaultHistoryRetryInterval; tests
	// shorten it).
	historyRetryInterval time.Duration
	// workflowPace times workflowPushLoop (defaultWorkflowPace; tests
	// shorten it).
	workflowPace workflowPace

	// clientWG tracks per-client pump/eventPushLoop goroutines; owned by the
	// connection lifecycle (conn.Close), whereas the send goroutines are owned
	// by sendEngine (ctx cancel + drain) and debounce fires by bcast.
	clientWG sync.WaitGroup

	// admit owns the connection caps, rate limits and credential checks.
	admit *connAdmission

	// bcast is the engine's sendNotifier and owns the broadcast paths; it
	// shares subs as its recipients. Shutdown closes it, then waits for it.
	bcast *wsBroadcaster

	// tailers is the agentTailer registry behind agent_subscribe /
	// agent_unsubscribe; initialised by NewHub, torn down in Shutdown.
	tailers *tailerRegistry

	// viewing takes the viewing frames (handleViewing); nil drops them.
	viewing ViewingSink
}

// HubOptions holds configuration for a Hub.
type HubOptions struct {
	Router    HubRouter
	DashToken string
	// Nodes is the Server-owned node registry. Nil (bare test Hubs) gets a
	// private empty registry so every nodes access stays nil-safe.
	Nodes *nodeRegistry
	// Resolver, when non-nil, gives WS subscribe/send the same planner-binding
	// precedence as IM dispatch; nil falls back to the inline merge.
	Resolver *session.KeyResolver
	// Scheduler is the optional CronView hook; nil keeps stub revival and
	// prompt auto-save dormant.
	Scheduler        CronView
	AllowedRoot      string // agent tailer's JSONL root: the resolved Claude projects root
	TrustedProxy     bool
	WSAuthLimiter    func(ip string) bool
	WSAuthPeek       func(ip string) bool // reads WSAuthLimiter's bucket without spending it
	WSUpgradeLimiter func(ip string) bool
	// Auth checks the login session of an upgrade's cookie and, without a
	// dashboard token, mints the per-browser nz_anon cookie, so the WS upload
	// owner is the HTTP one (#1326). Nil accepts no cookie.
	Auth *auth.Handlers
	// ParentCtx, when set, parents h.ctx so an application cancel tears down
	// send/push goroutines even if Shutdown() is never called. Nil ⇒ Background.
	ParentCtx context.Context
	// UploadStore resolves WS-sent file_ids. Wired here rather than through a
	// SetUploadStore call after Start (#2552): the store is built one line
	// earlier in buildServer, so there is no window where a Hub is serving
	// upgrades with an unwired store.
	UploadStore *uploadStore
	// Engine and Broadcaster are the siblings buildWSStack builds first; the
	// engine notifies Broadcaster, and the Hub shares its recipients. Both
	// are required: NewHub panics on either being nil.
	Engine      *sendEngine
	Broadcaster *wsBroadcaster
	// Viewing is where the viewing frames go (custody.Engine); nil drops
	// them.
	Viewing ViewingSink
}

// NewHub creates a new WebSocket hub around the engine and broadcaster
// buildWSStack built. h.ctx derives from opts.ParentCtx (Background when nil)
// so a parent cancel reaches Hub goroutines even without Shutdown();
// CancelFunc is idempotent so both paths compose.
func NewHub(opts HubOptions) *Hub {
	if opts.Engine == nil || opts.Broadcaster == nil {
		panic("server: NewHub needs the Engine and Broadcaster buildWSStack builds")
	}
	parent := opts.ParentCtx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	nodes := opts.Nodes
	if nodes == nil {
		nodes = newNodeRegistry(nil)
	}
	h := &Hub{
		subs:        opts.Broadcaster.recipients,
		router:      opts.Router,
		engine:      opts.Engine,
		bcast:       opts.Broadcaster,
		nodes:       nodes,
		resolver:    opts.Resolver,
		scheduler:   opts.Scheduler,
		admit:       newConnAdmission(opts),
		uploadStore: opts.UploadStore,
		viewing:     opts.Viewing,
		ctx:         ctx,
		cancel:      cancel,

		resubscribeInterval:  defaultResubscribeInterval,
		historyRetryInterval: defaultHistoryRetryInterval,
		workflowPace:         defaultWorkflowPace,
	}
	h.tailers = newTailerRegistry(opts.AllowedRoot)
	return h
}

func (h *Hub) register(c *wsClient) {
	h.subs.add(c)
}

// CloseOwner closes the connections of upload owner, a login session that
// ended; their pumps unregister them.
func (h *Hub) CloseOwner(owner string) {
	for _, c := range h.subs.ownedBy(owner) {
		if c.conn != nil {
			_ = c.conn.Close()
		}
	}
	h.admit.sendLimiters.Delete(owner)
}

func (h *Hub) unregister(c *wsClient) {
	// The closures take EventLog locks; the registry hands them back so they
	// run with its lock released.
	unsubs, removed := h.subs.remove(c)
	for _, unsub := range unsubs {
		unsub()
	}
	// Not guarded on removed: readPump's own unregister runs after the last
	// viewing frame it took, and a closed tab must not stay "at" a session.
	if h.viewing != nil {
		h.viewing.DropViewer(c.viewer)
	}
	if removed {
		// Guarded on `removed` so a double-unregister cannot drive the
		// counter negative.
		h.admit.releaseConn(1)
		// Reads c's owner under the admission lock, so a concurrent re-key
		// cannot leak the new owner's slot.
		h.admit.releaseOwnerFor(c)
		// Drop agent_subscribe refs so an abrupt disconnect cannot wedge a
		// tailer slot in broadcasting mode.
		h.tailers.detachClient(c)
	}

	nodes := h.nodes.Conns()
	if len(nodes) == 0 {
		return
	}

	// Parallel RemoveClient fan-out (max(RTT) not sum(RTT)); blocking on the
	// WaitGroup keeps Shutdown's nodes.Close() strictly after every in-flight
	// call because readPump's defer runs unregister synchronously (#1356).
	if len(nodes) == 1 {
		nodes[0].RemoveClient(c)
	} else {
		var wg sync.WaitGroup
		wg.Add(len(nodes))
		for _, conn := range nodes {
			conn := conn
			go func() {
				defer wg.Done()
				conn.RemoveClient(c)
			}()
		}
		wg.Wait()
	}
}

// Shutdown closes all WebSocket client connections and relays.
//
// LOCK ORDER CONTRACT: unsub closures invoked from here and unregister take
// eventLog.subMu; they are invoked after the registry's lock is released, and
// no EventLog callback (notifySubscribers, eventPushLoop) may take that lock
// while holding subMu. Breaking this is an ABBA deadlock that surfaces as systemd
// TimeoutStopSec + SIGKILL (shutdown_lock_order_test.go).
func (h *Hub) Shutdown() {
	h.cancel() // stop push loops and WS remote proxies; drain cancels the engine's own ctx

	// Before the clients go: no sessions_update fire may open past the
	// bcast.wait below, and a window that never fired gives its slot back here.
	h.bcast.close()

	// Close client conns first, then wait for pumps/eventPushLoop, so
	// node/router teardown cannot race unregister → RemoveClient. drain hands
	// the unsub closures back so they run with the registry's lock released.
	clients, unsubs := h.subs.drain()
	for _, unsub := range unsubs {
		unsub()
	}
	// unregister releases a slot only for a client still registered, and
	// drain just emptied the registry, so release the slots here.
	if len(clients) > 0 {
		h.admit.releaseConn(len(clients))
	}
	conns := make([]*websocket.Conn, 0, len(clients))
	for _, c := range clients {
		if c.conn != nil {
			conns = append(conns, c.conn)
		}
	}

	for _, conn := range conns {
		conn.Close()
	}

	// After closing conns so in-flight pollOnce iterations finish against a
	// closed client (SendRaw drops gracefully).
	h.tailers.Shutdown()

	// clientWG.Wait MUST precede releasing the wired linkers: an in-flight
	// completeSubscribe → maybeWireLinkerTailer would otherwise find the set
	// gone and silently drop a wiring. After Wait no client goroutine remains.
	h.clientWG.Wait()
	// A fire that started before close may still be fanning out; let it
	// finish before the admission state goes.
	h.bcast.wait()
	h.tailers.releaseLinkers()

	// After clientWG.Wait: no owner-slot or send-budget caller remains.
	h.admit.close()

	// Send barrier. Position is load-bearing and drain's godoc spells out why:
	// h.cancel() and h.bcast.close() above, none of the registry's locks
	// or the debouncer's held (the drained goroutines re-enter them
	// through sendNotifier), and before the node Close loop below.
	// wshub_shutdown_order_test.go pins the source order.
	h.engine.drain()

	// Nodes close last so unregister → RemoveClient and in-flight RPCs
	// cannot race a closed node.
	for _, conn := range h.nodes.Conns() {
		conn.Close()
	}
}
