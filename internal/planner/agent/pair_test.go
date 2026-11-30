package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/session/sessionview"
	"github.com/naozhi/naozhi/internal/sessionkey"
	"github.com/naozhi/naozhi/internal/textutil"
)

// pairSessions is the router as the Pair's two sessions see it: one
// fakeSessions per key.
type pairSessions struct{ by map[string]*fakeSessions }

func newPairSessions() *pairSessions {
	return &pairSessions{by: map[string]*fakeSessions{
		sessionkey.PlannerMainKey: {key: sessionkey.PlannerMainKey},
		sessionkey.PlannerBgKey:   {key: sessionkey.PlannerBgKey},
	}}
}

func (p *pairSessions) f(key string) *fakeSessions {
	if f := p.by[key]; f != nil {
		return f
	}
	return p.by[sessionkey.PlannerMainKey]
}
func (p *pairSessions) State(key string) SessionState { return p.f(key).State(key) }
func (p *pairSessions) Ensure(ctx context.Context, key string, o sessionview.AgentOpts) error {
	return p.f(key).Ensure(ctx, key, o)
}
func (p *pairSessions) Recreate(ctx context.Context, key string, o sessionview.AgentOpts) error {
	return p.f(key).Recreate(ctx, key, o)
}
func (p *pairSessions) Release(key string) bool    { return p.f(key).Release(key) }
func (p *pairSessions) Background(key string) bool { return p.f(key).Background(key) }
func (p *pairSessions) Label(key string) string    { return p.f(key).Label(key) }
func (p *pairSessions) Name(key string) string     { return p.f(key).Name(key) }
func (p *pairSessions) CompactedSince(key string, t time.Time) bool {
	return p.f(key).CompactedSince(key, t)
}

// recTurns is fakeTurns that remembers which session each request was for.
type recTurns struct {
	fakeTurns
	mu    sync.Mutex
	keys  []string
	srcs2 map[string][]Source
}

func (r *recTurns) SubmitPlanner(key string, src Source, said *Words, text string, images []clievent.Attachment, opts sessionview.AgentOpts, done func(string, error)) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keys = append(r.keys, key)
	if r.srcs2 == nil {
		r.srcs2 = map[string][]Source{}
	}
	r.srcs2[key] = append(r.srcs2[key], src)
	return r.fakeTurns.SubmitPlanner(key, src, said, text, images, opts, done)
}

func newTestPair(t *testing.T, now *time.Time) (*Pair, *pairSessions, *recTurns, datadir.Layout) {
	t.Helper()
	lay := datadir.FromRoot(t.TempDir())
	ps := newPairSessions()
	p := NewPair(Config{
		Enabled:     true,
		Layout:      lay,
		Home:        t.TempDir(),
		Sessions:    ps,
		OwnSettings: true,
		Now:         func() time.Time { return *now },
	})
	rt := &recTurns{}
	p.Front.turns, p.Back.turns = rt, rt
	// A Planner alive at the start is one this agent started.
	p.Front.state.Scope, p.Back.state.Scope = p.Front.cur.sum(), p.Back.cur.sum()
	return p, ps, rt, lay
}

// Every source's turns have a home, and each is the session §15.24 gives it:
// the user's messages and what they hand over go to the front; what answers
// a session's own reply or question goes to the session that asked; the rest
// (the dispatched sessions' reports and turn ends, custody, watching, the
// scout, the pre-meeting brief, the patrol, the morning tidy, a due reminder)
// to the back.
func TestHomeOf(t *testing.T) {
	cases := []struct {
		src  Source
		want Home
	}{
		{SourceUser, HomeFront},
		{SourceHandover, HomeFront},
		{SourceShift, HomeFront},
		{SourceAnswer, HomeAsker},
		{SourceUnrun, HomeAsker},
		{SourceRefusal, HomeAsker},
		{SourceWatchRefusal, HomeAsker},
		{SourcePatrolRefusal, HomeAsker},
		// Outside content: the back's, whoever asked for it (D149).
		{SourceLookup, HomeBack},
		{SourceReceipt, HomeBack},
		{SourceReminder, HomeBack},
		{SourceScout, HomeBack},
		{SourceBriefing, HomeBack},
		{SourceMorning, HomeBack},
		{SourceWatch, HomeBack},
		{SourceWatchOutside, HomeBack},
		{SourcePatrol, HomeBack},
		{SourcePatrolReceipt, HomeBack},
		// A source nobody listed does not take the user's conversation.
		{Source("something new"), HomeBack},
	}
	for _, c := range cases {
		if got := HomeOf(c.src); got != c.want {
			t.Errorf("HomeOf(%q) = %d, want %d", c.src, got, c.want)
		}
	}
	// The table covers every source the package defines.
	for _, s := range []Source{SourceUser, SourceHandover, SourceReceipt, SourceReminder, SourceShift, SourceScout, SourceBriefing,
		SourceRefusal, SourceUnrun, SourceLookup, SourceMorning, SourceAnswer, SourceWatch, SourceWatchOutside,
		SourceWatchRefusal, SourcePatrol, SourcePatrolRefusal, SourcePatrolReceipt} {
		if !slices.ContainsFunc(cases, func(c struct {
			src  Source
			want Home
		}) bool {
			return c.src == s
		}) {
			t.Errorf("source %q has no row", s)
		}
	}
}

// What each call of the Pair submits lands on the session its source belongs
// to, and the receipts of a reply on the session whose reply they are about.
func TestPairRoutesBySource(t *testing.T) {
	now := time.Now()
	p, ps, rt, _ := newTestPair(t, &now)
	ps.by[sessionkey.PlannerBgKey].st = SessionState{Exists: true, Alive: true, SessionID: "b1"}
	main, bg := sessionkey.PlannerMainKey, sessionkey.PlannerBgKey
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	must(p.Front.Send("你好", "", nil))
	must(p.Front.SendFront("接着做", FrontRef{ID: "x", Name: "X"}, nil))
	must(p.Front.Send("看看这个", refKey, nil))
	must(p.Wake(SourceScout, nil, "<naozhi-scout>x</naozhi-scout>"))
	must(p.Wake(SourceBriefing, nil, "b"))
	must(p.Wake(SourceMorning, nil, "m"))
	must(p.Wake(SourceReminder, nil, "r"))
	must(p.WakeEnded(SourcePatrol, nil, nil, "p"))
	must(p.Tell("一个任务汇报了"))
	must(p.TellPatrol("巡查任务汇报了"))
	must(p.TellWatch("dashboard:direct:u:general", `{"key":"k"}`, false))
	// The back is idle and nobody is chatting on it: the watch line goes at once.

	// A lookup's answer is outside content: the back's, whoever is named.
	must(p.WakeFor(main, SourceLookup, nil, "<naozhi-lookup>1</naozhi-lookup>"))
	must(p.WakeFor(bg, SourceLookup, nil, "<naozhi-lookup>2</naozhi-lookup>"))
	// The receipts of a reply go back to its session, a question's answer to
	// whoever asked it.
	must(p.TellTo(main, "派出失败"))
	must(p.TellUnrunTo(main, "没执行"))
	must(p.TellUnrunTo(bg, "没执行"))
	must(p.TellRefusedTo(bg, "被拒"))
	must(p.TellWatchRefusedTo(bg, "被拒"))
	must(p.TellPatrolRefusedTo(bg, "被拒"))
	must(p.TellAnswerTo(main, "回答", Words{Text: "是"}))
	must(p.TellAnswerTo(bg, "回答", Words{Text: "否"}))

	want := []struct {
		key string
		src Source
	}{
		{main, SourceUser}, {main, SourceUser}, {main, SourceHandover},
		{bg, SourceScout}, {bg, SourceBriefing}, {bg, SourceMorning}, {bg, SourceReminder}, {bg, SourcePatrol},
		{bg, SourceReceipt}, {bg, SourcePatrolReceipt}, {bg, SourceWatch},
		{bg, SourceLookup}, {bg, SourceLookup},
		{main, SourceReceipt}, {main, SourceUnrun}, {bg, SourceUnrun}, {bg, SourceRefusal}, {bg, SourceWatchRefusal}, {bg, SourcePatrolRefusal},
		{main, SourceAnswer}, {bg, SourceAnswer},
	}
	if len(rt.keys) != len(want) {
		t.Fatalf("submitted %d requests %q, want %d", len(rt.keys), rt.keys, len(want))
	}
	for i, w := range want {
		if rt.keys[i] != w.key || rt.fakeTurns.srcs[i] != w.src {
			t.Errorf("request %d: key %s source %s, want %s from %s", i, rt.keys[i], rt.fakeTurns.srcs[i], w.key, w.src)
		}
	}

	// A key that is neither's is no session of the Planner's.
	if err := p.TellTo("task:abc", "x"); !errors.Is(err, ErrNoSession) {
		t.Errorf("TellTo(a task) = %v, want ErrNoSession", err)
	}
	if err := p.TellAnswerTo("", "x", Words{}); !errors.Is(err, ErrNoSession) {
		t.Errorf("TellAnswerTo(\"\") = %v, want ErrNoSession", err)
	}
}

// The turn state the action runner judges a reply by is the session's own: a
// scout turn on the back says nothing of the front's reply.
func TestPairTurnStateByKey(t *testing.T) {
	now := time.Now()
	p, _, rt, _ := newTestPair(t, &now)
	main, bg := sessionkey.PlannerMainKey, sessionkey.PlannerBgKey
	rt.sources = []Source{SourceScout}
	// fakeTurns gives every key the same sources; the point here is the
	// routing, so make them differ by key.
	byKey := &keyedState{sources: map[string][]Source{bg: {SourceScout}, main: {SourceUser}}, words: map[string][]Words{main: {{Text: "做"}}}}
	p.Front.turns, p.Back.turns = byKey, byKey
	if got := p.OutsideTurn(bg); got != "巡检" {
		t.Errorf("OutsideTurn(bg) = %q, want 巡检", got)
	}
	if got := p.OutsideTurn(main); got != "" {
		t.Errorf("OutsideTurn(main) = %q, want none", got)
	}
	if w := p.TurnWords(main); len(w) != 1 || w[0].Text != "做" {
		t.Errorf("TurnWords(main) = %+v", w)
	}
	if w := p.TurnWords(bg); len(w) != 0 {
		t.Errorf("TurnWords(bg) = %+v, want none", w)
	}
	if p.WatchTurn(main) || p.PatrolTurn(bg) || p.UnrunTurn(bg) || p.PatrolTaskTurn(main) {
		t.Error("a state of a turn that is not there")
	}
	if p.OutsideTurn("task:x") != "" || p.UnrunTurn("task:x") || p.TurnWords("task:x") != nil {
		t.Error("a task: key has turn state")
	}
	// The morning tidy is waited for on the back, where it runs.
	byKey.sources[bg] = []Source{SourceMorning}
	if !p.Tidying() {
		t.Error("Tidying is false with the tidy in flight on the back")
	}
	byKey.sources[bg], byKey.sources[main] = nil, []Source{SourceMorning}
	if p.Tidying() {
		t.Error("Tidying looked at the front")
	}
}

type keyedState struct {
	fakeTurns
	sources map[string][]Source
	words   map[string][]Words
}

func (k *keyedState) PlannerTurnSources(key string) []Source { return k.sources[key] }
func (k *keyedState) PlannerTurnWords(key string) []Words    { return k.words[key] }

// There is one stop switch: the front's, which the back reads. Stopping ends
// both processes and both refuse messages; the back drops the watch lines it
// held; turning it back on revives both.
func TestPairOneStopSwitch(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, loc)
	p, ps, _, lay := newTestPair(t, &now)
	ctx := context.Background()
	p.Front.reconcile(ctx)
	p.Back.reconcile(ctx)
	if !ps.by[sessionkey.PlannerMainKey].st.Alive || !ps.by[sessionkey.PlannerBgKey].st.Alive {
		t.Fatal("both sessions should be up")
	}
	// A line the back holds (the user is chatting on the front: no, the back
	// waits on its own watchEvery): force one in.
	p.Back.mu.Lock()
	p.Back.holdLocked(heldReceipt{Text: "{}", At: now, Watch: true, Key: "dashboard:direct:u:general"})
	p.Back.mu.Unlock()

	if err := p.Front.SetStopped(true); err != nil {
		t.Fatal(err)
	}
	if ps.by[sessionkey.PlannerMainKey].st.Alive || ps.by[sessionkey.PlannerBgKey].st.Alive {
		t.Error("a process survived the stop")
	}
	if err := p.Back.Tell("x"); !errors.Is(err, ErrStopped) {
		t.Errorf("the back took a message while stopped: %v", err)
	}
	if err := p.Wake(SourceScout, nil, "x"); !errors.Is(err, ErrStopped) {
		t.Errorf("Wake while stopped = %v, want ErrStopped", err)
	}
	if err := p.Front.Send("x", "", nil); !errors.Is(err, ErrStopped) {
		t.Errorf("the front took a message while stopped: %v", err)
	}
	p.Back.mu.Lock()
	held := len(p.Back.state.Held)
	p.Back.mu.Unlock()
	if held != 0 {
		t.Errorf("the back kept %d watch lines for a stopped Planner", held)
	}
	// The switch is the front's file; the back's holds none of it.
	if data, err := os.ReadFile(lay.PlannerAgentPath()); err != nil || !strings.Contains(string(data), `"stopped": true`) {
		t.Errorf("agent.json = %s, %v", data, err)
	}
	if data, err := os.ReadFile(lay.PlannerBgAgentPath()); err == nil && strings.Contains(string(data), `"stopped": true`) {
		t.Errorf("agent-bg.json keeps a switch: %s", data)
	}

	// A new run reads the one switch for both.
	again := NewPair(Config{Enabled: true, Layout: lay, Sessions: ps, Now: func() time.Time { return now }})
	if !again.Back.stopped() || !again.Front.stopped() {
		t.Error("a restart lost the stop")
	}

	if err := p.Front.SetStopped(false); err != nil {
		t.Fatal(err)
	}
	p.Front.reconcile(ctx)
	p.Back.reconcile(ctx)
	if !ps.by[sessionkey.PlannerMainKey].st.Alive || !ps.by[sessionkey.PlannerBgKey].st.Alive {
		t.Error("resuming did not revive both")
	}
}

// The state naozhi wrote before there were two sessions reads: the front
// keeps its shift, its prompt version and its live process's scope, so an
// upgrade does not take the front for a new conversation; what it held for
// the Planner (receipts, watch lines) moves to the back.
func TestPairReadsLegacyState(t *testing.T) {
	loc := time.FixedZone("CST", 8*3600)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, loc)
	lay := datadir.FromRoot(t.TempDir())
	legacy := persisted{V: 1, Shift: "2026-11-29", Prompt: PromptVersionFront, ShiftAt: now.Add(-30 * time.Hour), Scope: "abc",
		Held: []heldReceipt{
			{Text: "回执", At: now.Add(-time.Hour), Patrol: true},
			{Text: `{"key":"dashboard:direct:u:general"}`, At: now.Add(-time.Minute), Watch: true, Key: "dashboard:direct:u:general"},
		}}
	data, _ := json.Marshal(legacy)
	if err := os.MkdirAll(filepath.Dir(lay.PlannerAgentPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lay.PlannerAgentPath(), data, 0o600); err != nil {
		t.Fatal(err)
	}

	ps := newPairSessions()
	ps.by[sessionkey.PlannerMainKey].st = SessionState{Exists: true, Alive: true, SessionID: "old"}
	p := NewPair(Config{Enabled: true, Layout: lay, Home: t.TempDir(), Sessions: ps, Now: func() time.Time { return now }})
	p.Front.turns, p.Back.turns = &recTurns{}, &recTurns{}

	p.Front.mu.Lock()
	f := p.Front.state
	p.Front.mu.Unlock()
	if f.Shift != "2026-11-29" || f.Prompt != PromptVersionFront || !f.ShiftAt.Equal(legacy.ShiftAt) || f.Scope != "abc" || len(f.Held) != 0 {
		t.Errorf("front state = %+v", f)
	}
	p.Back.mu.Lock()
	b := p.Back.state
	p.Back.mu.Unlock()
	if len(b.Held) != 2 || !b.Held[0].Patrol || !b.Held[1].Watch {
		t.Errorf("back held = %+v, want the two lines", b.Held)
	}
	// Both files say it, not only memory.
	var onDisk persisted
	raw, err := os.ReadFile(lay.PlannerAgentPath())
	if err != nil || json.Unmarshal(raw, &onDisk) != nil || len(onDisk.Held) != 0 || onDisk.Shift != "2026-11-29" {
		t.Errorf("agent.json after = %s, %v", raw, err)
	}
	raw, err = os.ReadFile(lay.PlannerBgAgentPath())
	if err != nil || json.Unmarshal(raw, &onDisk) != nil || len(onDisk.Held) != 2 {
		t.Errorf("agent-bg.json = %s, %v", raw, err)
	}

	// The running front is not a new conversation: a reconcile changes
	// neither its shift nor its conversation. (Its scope differs from
	// today's, so it is restarted on the conversation, not replaced.)
	p.Front.reconcile(context.Background())
	p.Front.mu.Lock()
	shift := p.Front.state.Shift
	p.Front.mu.Unlock()
	if shift != "2026-11-29" || ps.by[sessionkey.PlannerMainKey].recreated != 0 {
		t.Errorf("the front changed its shift: %s, recreated %d", shift, ps.by[sessionkey.PlannerMainKey].recreated)
	}

	// A second start finds nothing left to move.
	again := NewPair(Config{Enabled: true, Layout: lay, Home: t.TempDir(), Sessions: ps, Now: func() time.Time { return now }})
	again.Back.mu.Lock()
	n := len(again.Back.state.Held)
	again.Back.mu.Unlock()
	if n != 2 {
		t.Errorf("the back holds %d lines after a second start, want 2", n)
	}
}

// The two sessions keep their own: key, name, working directory, state file,
// the policy that decides how they take another session's message, and their
// tools — a session's own for the front (D149), the read ones for the back.
func TestPairLaunchSpecs(t *testing.T) {
	now := time.Now()
	p, _, _, lay := newTestPair(t, &now)
	f, b := p.Front.Opts(), p.Back.Opts()
	if p.Front.key != sessionkey.PlannerMainKey || p.Back.key != sessionkey.PlannerBgKey {
		t.Errorf("keys %s, %s", p.Front.key, p.Back.key)
	}
	if f.Name != NameFor(lay.PlannerRoot()) || b.Name != BackNameFor(lay.PlannerRoot()) || f.Name == b.Name {
		t.Errorf("names %q, %q", f.Name, b.Name)
	}
	if p.Name() != b.Name {
		t.Errorf("the dispatched sessions report to %q, want the back's %q", p.Name(), b.Name)
	}
	if f.Workspace != lay.PlannerWorkDir() || b.Workspace != lay.PlannerBgWorkDir() || f.Workspace == b.Workspace {
		t.Errorf("working directories %q, %q", f.Workspace, b.Workspace)
	}
	// The front only notes another session's message; the back runs it.
	if f.CrossSessionInbound != "hold" || b.CrossSessionInbound != "accept" {
		t.Errorf("inbound %q, %q, want hold, accept", f.CrossSessionInbound, b.CrossSessionInbound)
	}
	if !f.Exempt || !b.Exempt {
		t.Errorf("exempt: %v, %v", f.Exempt, b.Exempt)
	}
	if f.PermissionMode != "" || len(f.Tools) != 0 || f.StrictMCPConfig || len(f.PermissionsAllow) != 0 {
		t.Errorf("the front is not on a session's own tools: mode %q, tools %q, strict %v, allow %q", f.PermissionMode, f.Tools, f.StrictMCPConfig, f.PermissionsAllow)
	}
	if b.PermissionMode != "dontAsk" || !slices.Equal(b.Tools, append(slices.Clone(Tools), "Bash")) || !b.StrictMCPConfig || len(b.PermissionsAllow) == 0 {
		t.Errorf("the back is not on the read tools: mode %q, tools %q, strict %v, allow %q", b.PermissionMode, b.Tools, b.StrictMCPConfig, b.PermissionsAllow)
	}
	// Both stop at the credentials with the same rules; the front's one
	// more takes a tool out (frontDeny).
	if len(b.PermissionsDeny) == 0 || !slices.Equal(f.PermissionsDeny, slices.Concat(frontDeny, b.PermissionsDeny)) {
		t.Errorf("deny rules differ: front %d, back %d", len(f.PermissionsDeny), len(b.PermissionsDeny))
	}
	if !strings.HasPrefix(f.SystemPrompt, "你是 Planner（前台") || !strings.HasPrefix(b.SystemPrompt, "你是 Planner 的后台会话") {
		t.Errorf("prompts: front %q, back %q", textutil.TruncateRunes(f.SystemPrompt, 20), textutil.TruncateRunes(b.SystemPrompt, 20))
	}
	// Taking another policy is a change of scope: the front's old process is
	// restarted on its conversation at the upgrade.
	if p.Front.cur.inbound != "hold" || p.Back.cur.inbound != "accept" || p.Front.cur.sum() == p.Back.cur.sum() {
		t.Errorf("scope fingerprints: %q %q", p.Front.cur.sum(), p.Back.cur.sum())
	}
	if p.Back.statePath() != lay.PlannerBgAgentPath() || p.Front.statePath() != lay.PlannerAgentPath() {
		t.Errorf("state paths %s, %s", p.Front.statePath(), p.Back.statePath())
	}
}

// The two sessions run at once without sharing state: the front's messages,
// the back's receipts, wakes and watch lines, and both lifecycles, from
// several goroutines (run with -race). Every request lands on its own
// session, and neither's snapshot memory nor held lines leak into the other.
func TestPairRunsTogether(t *testing.T) {
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	p, ps, rt, _ := newTestPair(t, &now)
	ps.by[sessionkey.PlannerMainKey].st = SessionState{Exists: true, Alive: true, SessionID: "m1"}
	ps.by[sessionkey.PlannerBgKey].st = SessionState{Exists: true, Alive: true, SessionID: "b1"}
	ctx := context.Background()

	var wg sync.WaitGroup
	run := func(n int, f func(i int)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range n {
				f(i)
			}
		}()
	}
	run(40, func(int) { _ = p.Front.Send("你好", "", nil) })
	run(40, func(int) { _ = p.Tell("一个汇报") })
	run(40, func(i int) { _ = p.Wake(SourceScout, nil, "x") })
	run(40, func(i int) { _ = p.TellWatch("dashboard:direct:u:a"+string(rune('a'+i%5)), `{"k":1}`, i%2 == 0) })
	run(40, func(int) { _ = p.TellTo(sessionkey.PlannerMainKey, "派出失败") })
	run(40, func(int) { p.RecordDispatched(Dispatched{Key: "task:a", Title: "t"}); _ = p.Front.Snapshot() })
	run(20, func(int) { p.Front.reconcile(ctx) })
	run(20, func(int) { p.Back.reconcile(ctx) })
	wg.Wait()

	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, s := range rt.srcs2[sessionkey.PlannerMainKey] {
		if s == SourceScout || s == SourceWatch || s == SourceWatchOutside || s == SourcePatrolReceipt {
			t.Fatalf("the front ran a %s turn", s)
		}
	}
	for _, s := range rt.srcs2[sessionkey.PlannerBgKey] {
		if s == SourceUser || s == SourceHandover {
			t.Fatalf("the back ran a %s turn", s)
		}
	}
	if len(rt.srcs2[sessionkey.PlannerMainKey]) == 0 || len(rt.srcs2[sessionkey.PlannerBgKey]) == 0 {
		t.Fatalf("a session got nothing: %d / %d", len(rt.srcs2[sessionkey.PlannerMainKey]), len(rt.srcs2[sessionkey.PlannerBgKey]))
	}
	p.Front.mu.Lock()
	defer p.Front.mu.Unlock()
	if len(p.Front.state.Held) != 0 {
		t.Errorf("the front holds %d lines meant for the back", len(p.Front.state.Held))
	}
}

// stoppingTurns stops the Planner as its first request is submitted, before
// that request's turn ends, and remembers which session each note was for.
type stoppingTurns struct {
	fakeTurns
	stop     func()
	noteKeys []string
}

func (s *stoppingTurns) SubmitPlanner(key string, src Source, said *Words, text string, images []clievent.Attachment, opts sessionview.AgentOpts, done func(string, error)) (bool, error) {
	s.stop()
	return s.fakeTurns.SubmitPlanner(key, src, said, text, images, opts, done)
}

func (s *stoppingTurns) PlannerNote(key, text string) {
	s.noteKeys = append(s.noteKeys, key)
	s.fakeTurns.PlannerNote(key, text)
}

// A note is for the user, who reads the front's conversation: one the back
// writes (a wake whose later blocks could not be handed over) lands there,
// in the conversation and in the journal the page reads back.
func TestBackNotesGoToTheFront(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	p, _, _, lay := newTestPair(t, &now)
	j, err := journal.Open(lay.PlannerLogRoot())
	if err != nil {
		t.Fatal(err)
	}
	p.Front.cfg.Journal, p.Back.cfg.Journal = j, j
	// The Planner is stopped while the first block's turn runs: the second
	// cannot go, which the wake says in a note.
	turns := &stoppingTurns{stop: func() {
		p.Front.mu.Lock()
		p.Front.state.Stopped = true
		p.Front.mu.Unlock()
	}}
	p.Front.turns, p.Back.turns = turns, turns
	var failed []int
	if err := p.Wake(SourceScout, func(i int, err error) {
		if err != nil {
			failed = append(failed, i)
		}
	}, "第一批", "第二批"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(failed, []int{1}) {
		t.Fatalf("blocks not sent = %v, want the second", failed)
	}
	if !slices.Equal(turns.noteKeys, []string{sessionkey.PlannerMainKey}) || len(turns.notes) != 1 || !strings.Contains(turns.notes[0], "巡检还有 1 批内容没有交给 Planner") {
		t.Errorf("notes %q went to %q, want one in the front's conversation", turns.notes, turns.noteKeys)
	}
	notes, err := p.Front.Notes()
	if err != nil || len(notes) != 1 || !strings.Contains(notes[0].Text, "没有交给 Planner") {
		t.Errorf("the front's notes = %+v, %v", notes, err)
	}
}

// The front takes no Planner session as one handed over: the back is in the
// router too, and is no session of the user's.
func TestSendRefusesPlannerSessions(t *testing.T) {
	now := time.Now()
	p, ps, _, _ := newTestPair(t, &now)
	for _, k := range []string{sessionkey.PlannerMainKey, sessionkey.PlannerBgKey} {
		ps.by[k].st = SessionState{Exists: true, Alive: true, SessionID: "s"}
		if err := p.Front.Send("看看这个", k, nil); !errors.Is(err, ErrNoRef) {
			t.Errorf("Send with ref %s = %v, want ErrNoRef", k, err)
		}
	}
}
