// planner_send.go — the turn entry of the Planner's two sessions
// (internal/planner/agent). Their messages skip prepareSend, which refuses the
// planner: namespace, so planner:main and planner:bg only ever spawn with the
// launch spec the agent hands in, never as an ordinary dashboard session.
package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/cli"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/cliinfo"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/textutil"
	"github.com/naozhi/naozhi/internal/turn"
)

// errPlannerNamespace answers a dashboard or relayed send to a planner: key.
var errPlannerNamespace = sendUsageError("Planner 的消息请从 Planner 页面发送")

// errTaskNamespace answers a send creating a task: session: only a dispatch
// block does.
var errTaskNamespace = sendUsageError("task: 会话只能由 Planner 派出")

// errScoutNamespace answers a send to a scout: key: only a scout run talks
// to one.
var errScoutNamespace = sendUsageError("巡检与会议纪要会话不接收消息")

var (
	errPlannerBusy     = errors.New("服务忙：Planner 消息未送达，请稍后重试")
	errPlannerClosing  = errors.New("服务正在关闭，消息未送达")
	errPlannerNoEngine = errors.New("planner turn entry not wired")
)

// SubmitPlanner runs text and images (nil for none) from src as a turn on
// key, spawning it with opts; said (nil for none) is the user's own words in
// it, recorded with the request (PlannerTurnWords); done (nil for none) gets
// the reply text or the turn's error. queued is text waiting behind a
// running turn. It is the agent's Turns.SubmitPlanner, and sends the first
// message of a session the Planner dispatched (task:, src ""), which also
// spawns with options the gateway set.
func (s *Server) SubmitPlanner(key string, src agent.Source, said *agent.Words, text string, images []clievent.Attachment, opts session.AgentOpts, done func(reply string, err error)) (queued bool, err error) {
	if s.hub == nil || s.hub.engine == nil {
		return false, errPlannerNoEngine
	}
	return s.hub.engine.submitPlanner(key, src, said, text, images, opts, done)
}

// PlannerTurnWords is the user's words of key's requests in flight, oldest
// first; none between turns. It is the agent's Turns.PlannerTurnWords.
func (s *Server) PlannerTurnWords(key string) []agent.Words {
	if s.hub == nil || s.hub.engine == nil {
		return nil
	}
	return s.hub.engine.plannerTurns.words(key)
}

// PlannerTurnSources is the sources of key's requests in flight, sorted;
// none between turns. It is the agent's Turns.PlannerTurnSources.
func (s *Server) PlannerTurnSources(key string) []agent.Source {
	if s.hub == nil || s.hub.engine == nil {
		return nil
	}
	return s.hub.engine.plannerTurns.sources(key)
}

// PlannerPending is how many requests on key were submitted and have neither
// finished nor been dropped: the ones running and the ones queued behind
// them, which the ledger of requests in flight does not hold until their
// Begin. It is the agent's Turns.PlannerPending.
func (s *Server) PlannerPending(key string) int {
	if s.hub == nil || s.hub.engine == nil {
		return 0
	}
	return s.hub.engine.plannerTurns.pendingN(key)
}

// PlannerResult tells the turn ledger a result of key's arrived and was
// judged: it answers the requests carried over from the last run, if any.
// The router's result sink calls it after the action runner.
func (s *Server) PlannerResult(key string) {
	if s.hub != nil && s.hub.engine != nil {
		s.hub.engine.plannerTurns.resulted(key)
	}
}

// SettlePlannerTurns settles the Planner requests carried over from the
// last run (plannerTurns.settle). Called once at startup, after the shims
// are reattached and the router's result sink is set; deliver is that sink.
// ReattachedTurn is session.Router.ReattachedTurn: how the turn in flight
// when the last run ended stands on key's reattached CLI, ended only for a
// result past after.
type ReattachedTurn func(key string, after cli.TurnWatermark, known bool) (text string, ended, running bool)

func (s *Server) SettlePlannerTurns(reattached ReattachedTurn, deliver func(key, text string)) {
	if s.hub != nil && s.hub.engine != nil {
		s.hub.engine.plannerTurns.settle(reattached, deliver)
	}
}

// plannerTurnMaxAge bounds a request carried over from the last run: no
// turn outlives the watchdog's total timeout.
const plannerTurnMaxAge = cliinfo.DefaultTotalTimeout

// plannerTurns is the sources of the requests in flight, by which a turn's
// result is judged (agent.Agent.TurnSources). A request counts from its
// Begin to its own Finish. Requests on one key may run side by side
// (passthrough's detached turns, a PriorityNow send) and the CLI may answer
// them in one result, so a result is judged by all of them: never by fewer
// sources than its own. The list is kept on disk (path) as well: a
// shim-held turn finishes on the CLI the next run reattaches, so the
// requests in flight when a run ended are carried over (restored), until
// a result answers them or they are older than any turn runs.
type plannerTurns struct {
	path string
	// ctx is the engine's. Once it is done (shutdown) a finish no longer
	// reaches the file: the turns a shim carries over stay on it.
	ctx context.Context

	mu       sync.Mutex
	next     uint64
	live     map[uint64]plannerTurn
	restored []plannerTurn
	// pending is the submitted requests not yet finished or dropped, by key
	// and under an ID of their own: the back Planner changes its conversation
	// only with none (agent.Turns.PlannerPending). Memory only: a restart
	// drops the queue anyway.
	pending map[uint64]pendingTurn
}

type pendingTurn struct {
	key string
	at  time.Time
}

// pend counts a request submitted on key and returns what unpend takes it
// off by.
func (t *plannerTurns) pend(key string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.next++
	if t.pending == nil {
		t.pending = map[uint64]pendingTurn{}
	}
	t.pending[t.next] = pendingTurn{key: key, at: time.Now()}
	return t.next
}

func (t *plannerTurns) unpend(id uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.pending, id)
}

// pendingN is how many of key's requests are pending. One older than any
// turn runs (plannerTurnMaxAge) is a request nothing finished, not a queue:
// it does not count, so a lost one cannot hold the back Planner's
// conversation forever.
func (t *plannerTurns) pendingN(key string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := 0
	for _, p := range t.pending {
		if p.key == key && time.Since(p.at) < plannerTurnMaxAge {
			n++
		}
	}
	return n
}

type plannerTurn struct {
	Key   string       `json:"key"`
	Src   agent.Source `json:"source"`
	Began time.Time    `json:"began"`
	// Words is the user's own words in the request (D98), nil for none: a
	// turn carried over from the last run may still pass them on.
	Words *agent.Words `json:"words,omitempty"`
	// After is where the session's shim stream stood at Begin
	// (cli.TurnWatermark); "" when none was known. A result replayed after
	// a restart answers the request only when it sits past this, so the
	// previous turn's result is never taken for it.
	After string `json:"after,omitempty"`
}

type plannerTurnsFile struct {
	V     int           `json:"v"`
	Turns []plannerTurn `json:"turns"`
}

// load sets the file and the engine's ctx and carries over the requests
// the file holds.
func (t *plannerTurns) load(ctx context.Context, path string) {
	t.path, t.ctx = path, ctx
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return
	}
	var f plannerTurnsFile
	if err == nil {
		err = json.Unmarshal(data, &f)
	}
	if err != nil {
		slog.Warn("planner turns: ledger unreadable; no request carried over", "path", path, "err", err)
		return
	}
	for _, e := range f.Turns {
		if e.Src != "" && time.Since(e.Began) < plannerTurnMaxAge {
			// As this build judges it: an earlier one's source it no
			// longer has would hold the turn to nothing.
			e.Src = e.Src.Carried()
			t.restored = append(t.restored, e)
		}
	}
	if len(t.restored) > 0 {
		slog.Info("planner turns: requests carried over from the last run", "count", len(t.restored))
	}
}

// begin records a request from src on key and returns its ID; a request
// with no source (a task: session's first message) is not recorded, 0.
func (t *plannerTurns) begin(key string, src agent.Source, said *agent.Words, after string) uint64 {
	if src == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.live == nil {
		t.live = map[uint64]plannerTurn{}
	}
	t.next++
	t.live[t.next] = plannerTurn{Key: key, Src: src, Began: time.Now(), After: after, Words: said}
	t.saveLocked()
	return t.next
}

func (t *plannerTurns) finish(id uint64) {
	if id == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.live, id)
	t.saveLocked()
}

// resulted drops all of key's carried-over requests. They all went into
// the one turn the reattached CLI holds: the Planner's key is Serial, so
// no two of its turns run side by side, and a request still queued at the
// restart never began, so it was not recorded. The CLI answers a merged
// batch with one result; dropping only the oldest would leave the rest,
// the user's words among them, to judge the next turn (D98).
func (t *plannerTurns) resulted(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.restored)
	t.restored = slices.DeleteFunc(t.restored, func(e plannerTurn) bool { return e.Key == key })
	if n > len(t.restored) {
		t.saveLocked()
	}
}

// settle answers the requests carried over from the last run by the turn
// key's reattached CLI holds (reattached, the router's ReattachedTurn). One
// still running is answered by its result as that comes. One that ended
// while naozhi was down never reached the result sink, so its reply goes to
// deliver now, judged by the requests it answers. Either way, with nothing
// running the requests are answered: what is left of them is dropped, or it
// would judge the next turn.
func (t *plannerTurns) settle(reattached ReattachedTurn, deliver func(key, text string)) {
	t.mu.Lock()
	var keys []string
	after := map[string]string{} // the oldest carried-over request's
	for _, e := range t.restored {
		if !slices.Contains(keys, e.Key) {
			keys = append(keys, e.Key)
			after[e.Key] = e.After
		}
	}
	t.mu.Unlock()
	for _, key := range keys {
		w, known := cli.ParseTurnWatermark(after[key])
		text, ended, running := reattached(key, w, known)
		if running {
			continue
		}
		if ended {
			deliver(key, text)
		}
		t.mu.Lock()
		n := len(t.restored)
		t.restored = slices.DeleteFunc(t.restored, func(e plannerTurn) bool { return e.Key == key })
		if n > len(t.restored) {
			t.saveLocked()
		}
		t.mu.Unlock()
		slog.Info("planner turns: carried-over requests settled", "key", key, "replayed", ended)
	}
}

func (t *plannerTurns) sources(key string) []agent.Source {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []agent.Source
	for _, e := range slices.Concat(t.restored, slices.Collect(maps.Values(t.live))) {
		if e.Key == key {
			out = append(out, e.Src)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// words is the user's words of key's requests in flight, oldest first.
func (t *plannerTurns) words(key string) []agent.Words {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []agent.Words
	for _, e := range t.restored {
		if e.Key == key && e.Words != nil {
			out = append(out, *e.Words)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(t.live)) {
		if e := t.live[id]; e.Key == key && e.Words != nil {
			out = append(out, *e.Words)
		}
	}
	return out
}

// saveLocked writes the requests in flight; it fails open to a warning,
// the list in memory still holding.
func (t *plannerTurns) saveLocked() {
	if t.path == "" || (t.ctx != nil && t.ctx.Err() != nil) {
		return
	}
	f := plannerTurnsFile{V: 1, Turns: slices.Clone(t.restored)}
	for _, id := range slices.Sorted(maps.Keys(t.live)) {
		f.Turns = append(f.Turns, t.live[id])
	}
	data, err := json.Marshal(f)
	if err == nil {
		err = datadir.EnsureDir(filepath.Dir(t.path))
	}
	if err == nil {
		err = osutil.WriteFileAtomic(t.path, data, 0o600)
	}
	if err != nil {
		slog.Warn("planner turns: save the ledger", "path", t.path, "err", err)
	}
}

// DropPlannerQueue discards the messages queued for key's next turn; their
// origins are told DropRemoved. The running turn, if any, is left alone.
func (s *Server) DropPlannerQueue(key string) {
	if s.hub != nil && s.hub.engine != nil {
		s.hub.engine.turns.Retire(s.hub.engine.ctx, key)
	}
}

// PlannerReceipt shows text to key's subscribers as a system event. It is
// not persisted and never reaches the CLI: the receipt is the gateway's, not
// part of the Planner's conversation.
func (s *Server) PlannerReceipt(key, text string) {
	if s.hub != nil {
		s.hub.bcast.broadcastSessionSystemEvent(key, text)
	}
}

// PlannerNote writes text into key's conversation history as a system event,
// so a page opened later still shows it; subscribers see it at once. Unlike
// PlannerReceipt it is part of the conversation the dashboard replays, though
// it still never reaches the CLI. The history is in memory: a gateway restart
// drops it, so the agent journals its notes too (agent.Agent.Note). With no
// session for key it falls back to a broadcast.
func (s *Server) PlannerNote(key, text string) {
	text = osutil.SanitizeForLog(text, plannerNoteBytes)
	if s.router != nil {
		if sess := s.router.SessionFor(key); sess != nil {
			sess.LogSystemEvent(text)
			return
		}
	}
	s.PlannerReceipt(key, text)
}

// plannerNoteBytes caps a note; a promise's text is at most 500 runes.
const plannerNoteBytes = 2048

func (e *sendEngine) submitPlanner(key string, src agent.Source, said *agent.Words, text string, images []clievent.Attachment, opts session.AgentOpts, done func(string, error)) (bool, error) {
	o := &plannerOrigin{key: key, src: src, said: said, turns: &e.plannerTurns, opts: opts, notify: e.notify, done: done, mark: e.turnWatermark}
	o.pend = e.plannerTurns.pend(key)
	// A turn bringing outside content in may only promise and ask (§15.6),
	// one a watched session's turn end started only note, notify and front
	// (D138): merged with the user's message it would refuse what they
	// asked, so it runs by itself; and the Planner's turns are judged by the sources
	// of the requests in flight, so none runs beside another (passthrough
	// would hand the CLI both at once).
	r := turn.Request{Key: key, Text: text, Images: images, Origin: o, Alone: src.Alone(), Serial: sessionkey.IsPlannerNSKey(key)}
	if src == "" {
		// A dispatch's first message is the Planner's, not the user's.
		r.Source = clievent.SourcePlanner
	} else {
		// The Planner page tells your turns from the rest by it (D113).
		r.Source = src.Entry()
	}
	switch e.turns.Submit(e.ctx, r, dashAdmission{track: e.TrackSend, ctx: e.ctx}) {
	case turn.AckOwner, turn.AckDetached:
		return false, nil
	case turn.AckQueued:
		return true, nil
	case turn.AckDropped:
		o.unpend()
		return false, errPlannerBusy
	default:
		o.unpend()
		return false, errPlannerClosing
	}
}

// plannerOrigin is one Planner turn request. Each has its own sink so a
// request waiting for its reply (the handoff) is finished on its own even
// when it merges with a user message. A failure is broadcast like an HTTP
// send's.
type plannerOrigin struct {
	key string
	// mark is where key's shim stream stands now (the session's
	// TurnWatermark), recorded at Begin; nil records none.
	mark func(key string) (cli.TurnWatermark, bool)
	// src is what the request came from, recorded in turns from its Begin
	// to its Finish under id.
	src agent.Source
	// said is the user's own words in the request, recorded with src.
	said *agent.Words
	id   uint64
	// pend is the request's place among the pending ones (plannerTurns.pend),
	// taken off once it finished or was dropped.
	pend   uint64
	turns  *plannerTurns
	opts   session.AgentOpts
	notify sendNotifier
	done   func(string, error)
}

func (o *plannerOrigin) Sink() string                         { return fmt.Sprintf("planner:%p", o) }
func (*plannerOrigin) Admitted(context.Context, turn.Ack)     {}
func (o *plannerOrigin) SessionOpts(string) session.AgentOpts { return o.opts }
func (*plannerOrigin) BeforeSession(context.Context)          {}
func (*plannerOrigin) Blocking() bool                         { return false }
func (*plannerOrigin) SessionReady(context.Context, session.SessionStatus) clievent.EventCallback {
	return nil
}

func (o *plannerOrigin) Begin(_ context.Context, t turn.TurnInfo) turn.Delivery {
	if t.Role == turn.RoleObserver {
		return nil
	}
	if o.id == 0 {
		var after string
		if o.mark != nil {
			if w, ok := o.mark(o.key); ok {
				after = w.String()
			}
		}
		o.id = o.turns.begin(o.key, o.src, o.said, after)
	}
	return o
}

func (o *plannerOrigin) unpend() {
	if o.pend != 0 {
		o.turns.unpend(o.pend)
		o.pend = 0
	}
}

func (o *plannerOrigin) Finish(_ context.Context, out turn.Outcome) {
	// After done: a wake chain submits its next block from there, and the
	// conversation must not look idle between the two.
	defer o.unpend()
	o.turns.finish(o.id)
	o.id = 0
	msg, failed, err := dashOrigin{key: o.key}.failure(out)
	if failed && !informationalSendErr(err) {
		o.notify.broadcastSendError(o.key, "", msg)
	}
	if o.done == nil {
		return
	}
	switch {
	case failed:
		o.done("", cmp.Or(err, errors.New(msg)))
	case out.Result == nil:
		o.done("", nil)
	case out.Result.IsError:
		// The CLI ended the turn on an error (the API not reached, credentials
		// expired) and Send returns it as a result: nobody read the message.
		err := fmt.Errorf("the turn ended in an error: %s", textutil.TruncateRunes(out.Result.Text, 200))
		if out.Result.Aborted || out.Result.CLIAborted() {
			err = agent.ErrAborted
		}
		o.done(out.Result.Text, err)
	default:
		o.done(out.Result.Text, nil)
	}
}

func (o *plannerOrigin) Dropped(context.Context, turn.DropReason) {
	defer o.unpend()
	if o.done != nil {
		o.done("", agent.ErrDropped)
	}
}

// turnWatermark is where key's shim stream stands now; ok=false without a
// session or a shim.
func (e *sendEngine) turnWatermark(key string) (cli.TurnWatermark, bool) {
	if e.router == nil {
		return cli.TurnWatermark{}, false
	}
	sess := e.router.SessionFor(key)
	if sess == nil {
		return cli.TurnWatermark{}, false
	}
	return sess.TurnWatermark()
}
