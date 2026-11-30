package task

import (
	"slices"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
)

// A line's sessions are the ones it keeps together with the ones dispatched
// under it, each once, the most recently active first; each says whether a
// message still reaches it, whether it can be reopened, and when it was
// last active.
func TestFrontSessions(t *testing.T) {
	side := sidecar.Open("", func() time.Time { return t0 })
	put := func(m sidecar.Meta) {
		t.Helper()
		if err := side.Put(m); err != nil {
			t.Fatal(err)
		}
	}
	// In the router, dispatched under the line and kept by it.
	put(sidecar.Meta{Key: "task:live", Purpose: sidecar.PurposeTask, Title: "查账单", Front: "cost", Created: t0.Add(-5 * time.Hour),
		Turn: &sidecar.Turn{Ended: t0.Add(-4 * time.Hour)}})
	// Put away an hour ago, last active three hours ago; the line's own
	// list no longer keeps it.
	put(sidecar.Meta{Key: "task:away", Purpose: sidecar.PurposeTask, Title: "对账", Front: "cost", Created: t0.Add(-9 * time.Hour),
		Turn: &sidecar.Turn{Ended: t0.Add(-3 * time.Hour)}, Report: &sidecar.Report{State: "done", At: t0.Add(-3 * time.Hour)},
		Reap: &sidecar.Reap{At: t0.Add(-time.Hour), SessionID: "11111111-2222-3333-4444-555555555555"}})
	// Put away with no session to resume: gone.
	put(sidecar.Meta{Key: "task:lost", Purpose: sidecar.PurposeTask, Title: "旧的", Front: "cost", Created: t0.Add(-20 * time.Hour),
		Reap: &sidecar.Reap{At: t0.Add(-10 * time.Hour)}})
	// Dispatched under another line.
	put(sidecar.Meta{Key: "task:other", Purpose: sidecar.PurposeTask, Title: "别的事", Front: "dev", Created: t0})
	router := map[string]time.Time{
		"task:live":                  t0.Add(-2 * time.Hour),
		"dashboard:direct:a:general": t0.Add(-30 * time.Minute),
		"task:other":                 t0,
	}
	b := New(Config{Sessions: side, Now: func() time.Time { return t0 }, LastActive: func(key string) (time.Time, bool) {
		at, ok := router[key]
		return at, ok
	}})
	// The line keeps a session the user opened (no sidecar), the live task,
	// and a key that is no session here.
	f := front.Front{ID: "cost", Name: "费用跟踪", Sessions: []string{"task:live", "dashboard:direct:a:general", "feishu:direct:gone:general"}}

	got := b.FrontSessions(f)
	want := []FrontSession{
		{Key: "dashboard:direct:a:general", Live: true, LastActive: t0.Add(-30 * time.Minute)},
		{Key: "task:live", Title: "查账单", Live: true, LastActive: t0.Add(-2 * time.Hour)},
		{Key: "task:away", Title: "对账", Reopen: true, LastActive: t0.Add(-3 * time.Hour)},
		{Key: "task:lost", Title: "旧的", LastActive: t0.Add(-10 * time.Hour)},
		{Key: "feishu:direct:gone:general"},
	}
	if len(got) != len(want) {
		t.Fatalf("sessions = %+v, want %d", got, len(want))
	}
	for i, w := range want {
		if g := got[i]; g.Key != w.Key || g.Title != w.Title || g.Live != w.Live || g.Reopen != w.Reopen || !g.LastActive.Equal(w.LastActive) {
			t.Errorf("session %d = %+v, want %+v", i, g, w)
		}
	}

	// A line with none, and a Board with no router to ask.
	if got := b.FrontSessions(front.Front{ID: "empty"}); len(got) != 0 {
		t.Errorf("a line with no session: %+v", got)
	}
	for _, s := range New(Config{Sessions: side}).FrontSessions(f) {
		if s.Live {
			t.Errorf("no router wired, yet live: %+v", s)
		}
	}
}

// A session of a line says what it is doing in one word read off its row
// of the 任务 list — 等你 before a new result before 在跑, else 空闲 — and
// the sessions the list shows that are on no line in progress are loose, in
// the list's order.
func TestFronts(t *testing.T) {
	r := newYoursRig(t)
	put := func(m sidecar.Meta) {
		t.Helper()
		if err := r.sc.Put(m); err != nil {
			t.Fatal(err)
		}
	}
	// Dispatched under the line: one at work in the background, one whose
	// done report the user has not looked at, one archived long ago.
	put(sidecar.Meta{Key: "task:bbbbbbbbbbbb", Purpose: sidecar.PurposeTask, Title: "跑评测", Front: "cost", Created: t0.Add(-2 * time.Hour)})
	put(sidecar.Meta{Key: "task:cccccccccccc", Purpose: sidecar.PurposeTask, Title: "对账", Front: "cost", Created: t0.Add(-3 * time.Hour),
		Mark:   &sidecar.Mark{State: string(Done), By: string(ByReport), At: t0.Add(-time.Hour)},
		Report: &sidecar.Report{State: "done", Summary: "对完了", At: t0.Add(-time.Hour)}})
	put(sidecar.Meta{Key: "task:dddddddddddd", Purpose: sidecar.PurposeTask, Title: "上个月的", Front: "cost", Created: t0.Add(-40 * 24 * time.Hour),
		Retired: t0.Add(-30 * 24 * time.Hour), SeenAt: t0.Add(-29 * 24 * time.Hour)})
	// A patrol finding's task: on no line.
	put(sidecar.Meta{Key: "task:eeeeeeeeeeee", Purpose: sidecar.PurposeTask, Title: "修 lint", Finding: "f1", Created: t0.Add(-30 * time.Minute)})
	r.units = append(r.units,
		health.Unit{ID: "task:bbbbbbbbbbbb", Kind: health.KindSession, State: health.Idle, Since: t0.Add(-10 * time.Minute)},
		health.Unit{ID: "task:cccccccccccc", Kind: health.KindSession, State: health.Idle, Since: t0.Add(-time.Hour)},
		health.Unit{ID: "task:eeeeeeeeeeee", Kind: health.KindSession, State: health.Active, Since: t0.Add(-30 * time.Minute)})
	r.live["task:bbbbbbbbbbbb"] = Live{Background: &health.IndexBackground{Count: 1}}
	r.live["task:eeeeeeeeeeee"] = Live{Running: true}

	// The line keeps a session the user opened that waits on them and one
	// in a turn; the line that is over keeps the failed one.
	open := front.Front{ID: "cost", Name: "费用跟踪", Sessions: []string{yIM, yDash}}
	over := front.Front{ID: "old", Name: "旧事", Sessions: []string{ySlk}, Closed: t0.Add(-time.Hour)}
	members, loose := r.b.Fronts([]front.Front{open})
	if _, ok := members[over.ID]; ok || len(members) != 1 {
		t.Fatalf("members = %+v, want the one line asked for", members)
	}
	got := map[string]FrontSession{}
	for _, s := range members["cost"] {
		got[s.Key] = s
	}
	for key, want := range map[string]struct {
		status Status
		task   State
		title  string
	}{
		yIM:                 {StatusWaiting, Waiting, "名字 " + yIM},
		yDash:               {StatusRunning, Doing, "名字 " + yDash},
		"task:bbbbbbbbbbbb": {StatusRunning, Doing, "跑评测"},
		"task:cccccccccccc": {StatusNew, Done, "对账"},
		"task:dddddddddddd": {StatusIdle, Done, "上个月的"},
	} {
		s, ok := got[key]
		if !ok || s.Status != want.status || s.Task != want.task || s.Title != want.title {
			t.Errorf("%s = %+v (listed %v), want %s / %s / %q", key, s, ok, want.status, want.task, want.title)
		}
	}
	if len(got) != 5 {
		t.Errorf("members of the line = %+v, want 5", members["cost"])
	}
	// A result not looked at says when it came, which the morning brief
	// dates it by; a session with none says nothing.
	if s := got["task:cccccccccccc"]; !s.ResultAt.Equal(t0.Add(-time.Hour)) {
		t.Errorf("the new result is dated %v, want the report's time", s.ResultAt)
	}
	if s := got["task:bbbbbbbbbbbb"]; !s.ResultAt.IsZero() {
		t.Errorf("a session with no result is dated %v", s.ResultAt)
	}
	// Each says what its row of the list says.
	for _, tk := range r.b.List() {
		if s, ok := got[tk.ID]; ok && (s.Task != tk.State || s.Status != status(tk)) {
			t.Errorf("%s: line says %s / %s, the list %s / %s", tk.ID, s.Task, s.Status, tk.State, status(tk))
		}
	}

	// Asked only which sessions a message reaches, the board reads nothing
	// of what they are doing: no health table, no live states.
	health0, live0 := r.b.cfg.Health, r.b.cfg.Live
	r.b.cfg.Health = func() health.Snapshot { t.Error("health read for reach"); return health.Snapshot{} }
	r.b.cfg.Live = func() map[string]Live { t.Error("live states read for reach"); return nil }
	reach := r.b.FrontReach(open)
	if len(reach) != 5 {
		t.Errorf("reach = %+v, want the same 5 sessions", reach)
	}
	for _, s := range reach {
		if s.Status != "" || s.Task != "" || s.Title != got[s.Key].Title {
			t.Errorf("reach of %s = %+v, want its title and no state", s.Key, s)
		}
	}
	if one := r.b.Reach([]string{yDash}); len(one) != 1 || one[0].Key != yDash || one[0].Status != "" {
		t.Errorf("Reach = %+v", one)
	}
	r.b.cfg.Health, r.b.cfg.Live = health0, live0

	// Loose: what the list shows that is on no line in progress, in its
	// order (失败 first, then the ones in progress, the newest first). The
	// archived one of the line is on the line, not loose; the session of
	// the line that is over is loose; the unwatched one is not listed.
	var keys []string
	for _, s := range loose {
		keys = append(keys, s.Key)
	}
	want := []string{ySlk, "task:eeeeeeeeeeee", "task:aaaaaaaaaaaa"}
	if !slices.Equal(keys, want) {
		t.Fatalf("loose = %v, want %v", keys, want)
	}
	if s := loose[1]; s.Finding != "f1" || s.Status != StatusRunning || s.Title != "修 lint" {
		t.Errorf("the finding's task = %+v", s)
	}
	if s := loose[0]; s.Task != Failed || s.Status != StatusNew {
		t.Errorf("the failed session = %+v, want its failure a new result", s)
	}

	// With no line at all every listed session is loose; the project
	// session idle for more than a day has left the list, and is not.
	_, loose = r.b.Fronts(nil)
	listed := 0
	for _, tk := range r.b.List() {
		if tk.Kind == KindSession {
			listed++
		}
	}
	if len(loose) != listed || listed != 7 {
		t.Errorf("loose with no line = %d of %+v, the list shows %d sessions; want 7", len(loose), loose, listed)
	}
}

// The sessions the user may speak to through the Planner page: the ones the
// Planner dispatched and the ones the user opened that the gateway
// observes.
func TestIsSession(t *testing.T) {
	r := newYoursRig(t)
	if err := r.sc.Put(sidecar.Meta{Key: "dashboard:direct:away:general", Mark: &sidecar.Mark{State: string(Done), By: string(ByUser), At: t0},
		Reap: &sidecar.Reap{At: t0, SessionID: "s", LastPrompt: "看账单"}}); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]bool{
		"task:aaaaaaaaaaaa":             true,
		yDash:                           true,
		"dashboard:direct:away:general": true,  // put away from 你开的
		"task:000000000000":             false, // never dispatched
		yOff:                            false, // not observed
		"cron:nightly":                  false,
		"dashboard:direct:r:general":    false, // another node's
		"planner:main":                  false,
	} {
		watched := r.b.cfg.Watched
		r.b.cfg.Watched = func(k string) bool { return k != "planner:main" && watched(k) }
		if got := r.b.IsSession(key); got != want {
			t.Errorf("IsSession(%s) = %v, want %v", key, got, want)
		}
		r.b.cfg.Watched = watched
	}
}

// Speaking to a session marked done sets it back to 进行中 as the user's;
// one not marked done is left alone.
func TestSpoken(t *testing.T) {
	r := newYoursRig(t)
	const key = "task:aaaaaaaaaaaa"
	if err := r.b.Spoken(key); err != nil || len(r.states) != 0 {
		t.Fatalf("Spoken to a task in progress: %v, states %v", err, r.states)
	}
	if err := r.b.Set(key, Done, ByReport, "会话汇报完成"); err != nil {
		t.Fatal(err)
	}
	r.states = nil
	r.now = r.now.Add(time.Minute)
	if err := r.b.Spoken(key); err != nil {
		t.Fatal(err)
	}
	m, _ := r.sc.Get(key)
	if m.Mark == nil || State(m.Mark.State) != Doing || By(m.Mark.By) != ByUser || m.Mark.Why != SpokenWhy {
		t.Fatalf("mark = %+v, want doing as the user's", m.Mark)
	}
	if !slices.Equal(r.states, []string{key + "=doing"}) {
		t.Errorf("OnState = %v, want the reaper told it is in progress again", r.states)
	}
	for _, tk := range r.b.List() {
		if tk.ID == key && tk.State != Doing {
			t.Errorf("task = %+v, want 进行中", tk)
		}
	}
	// A session the user opened, marked done: back as well.
	if err := r.b.Set(yDash, Done, ByUser, ""); err != nil {
		t.Fatal(err)
	}
	if err := r.b.Spoken(yDash); err != nil {
		t.Fatal(err)
	}
	if m, _ := r.sc.Get(yDash); m.Mark == nil || State(m.Mark.State) != Doing {
		t.Errorf("mark of the user's session = %+v, want doing", m.Mark)
	}
	if err := r.b.Spoken("dashboard:direct:none:general"); err != nil {
		t.Errorf("Spoken to a session with no sidecar: %v", err)
	}
}

// The gateway ends the lines of work it made itself once nothing is left of
// them (§15.24): every session of the line done and its result looked at,
// no open item under it, and three days with nothing written to the line
// and nothing done in its sessions. Each of those alone keeps a line, and a
// line the Planner or the user made is never ended, however quiet. A line
// with no session left to speak of (none put on it, one long gone) is over.
func TestEndIdle(t *testing.T) {
	r := newYoursRig(t)
	at := t0.Add(-4 * 24 * time.Hour) // when the lines were made and last written
	ledgerNow := at
	ledger := front.New("", func() time.Time { return ledgerNow })
	done := func(key, line string, seen time.Time) sidecar.Meta {
		return sidecar.Meta{Key: key, Purpose: sidecar.PurposeTask, Title: "做完的", Front: line, Created: at, Retired: at.Add(2 * time.Hour),
			Mark:   &sidecar.Mark{State: string(Done), By: string(ByReport), At: at.Add(time.Hour)},
			Report: &sidecar.Report{State: "done", Summary: "做完了", At: at.Add(time.Hour)}, SeenAt: seen}
	}
	seen := at.Add(3 * time.Hour)
	// line makes a line of the gateway's with one session on it.
	line := func(name string, m func(line string) sidecar.Meta) string {
		t.Helper()
		f, made, err := ledger.Ensure(name)
		if err != nil || !made {
			t.Fatalf("Ensure(%q): %v, %v", name, made, err)
		}
		if m == nil {
			return f.ID
		}
		meta := m(f.ID)
		if _, err := ledger.Attach(f.ID, meta.Key); err != nil {
			t.Fatal(err)
		}
		if meta.Purpose != "" {
			if err := r.sc.Put(meta); err != nil {
				t.Fatal(err)
			}
		}
		return f.ID
	}
	over := line("做完也看过", func(l string) sidecar.Meta { return done("task:000000000001", l, seen) })
	unread := line("结果还没看", func(l string) sidecar.Meta { return done("task:000000000002", l, time.Time{}) })
	item := line("还有未了事项", func(l string) sidecar.Meta { return done("task:000000000003", l, seen) })
	if _, _, err := ledger.AddItem(front.Item{Text: "还差一步", Front: item, From: front.FromReport, Source: "task:000000000003"}); err != nil {
		t.Fatal(err)
	}
	doing := line("还在做", func(l string) sidecar.Meta {
		return sidecar.Meta{Key: "task:000000000004", Purpose: sidecar.PurposeTask, Title: "没做完的", Front: l, Created: at}
	})
	// Done and looked at, but it ran on until yesterday.
	active := line("昨天还在动", func(l string) sidecar.Meta {
		m := done("task:000000000005", l, t0.Add(-25*time.Hour))
		m.Turn = &sidecar.Turn{Ended: t0.Add(-26 * time.Hour)}
		return m
	})
	// Done and looked at days ago, still in the router with a background
	// task of its open.
	running := line("后台任务还在跑", func(l string) sidecar.Meta {
		m := done("task:000000000008", l, seen)
		m.Retired = time.Time{}
		return m
	})
	r.live["task:000000000008"] = Live{Background: &health.IndexBackground{Count: 1}}
	// A session the user opened, waiting on them (the rig's health table).
	waiting := line("等你回答", func(string) sidecar.Meta { return sidecar.Meta{Key: yIM} })
	empty := line("没有会话", nil)
	gone := line("会话早没了", func(string) sidecar.Meta { return sidecar.Meta{Key: "feishu:direct:gone:general"} })
	// The Planner's own line, as quiet and as done.
	if _, err := ledger.Apply(front.Update{ID: "planner-made", Name: "Planner 建的线", Sessions: []string{"task:000000000006"}}); err != nil {
		t.Fatal(err)
	}
	if err := r.sc.Put(done("task:000000000006", "planner-made", seen)); err != nil {
		t.Fatal(err)
	}
	// Made two days ago: its session done and looked at, but not three
	// days quiet.
	ledgerNow = t0.Add(-2 * 24 * time.Hour)
	recent := line("不满三天", func(l string) sidecar.Meta { return done("task:000000000007", l, seen) })
	ledgerNow = t0

	ids := func(fs []front.Front) []string {
		var out []string
		for _, f := range fs {
			out = append(out, f.ID)
		}
		slices.Sort(out)
		return out
	}
	want := []string{over, empty, gone}
	slices.Sort(want)
	if got := ids(r.b.EndIdle(ledger)); !slices.Equal(got, want) {
		t.Fatalf("ended %v, want %v (done and looked at, no session, session gone)", got, want)
	}
	for name, id := range map[string]string{"有未看的结果": unread, "有未了事项": item, "会话没做完": doing, "会话昨天还在动": active,
		"后台任务还在跑": running, "会话在等你": waiting, "Planner 建的": "planner-made", "不满三天": recent} {
		if f, ok := ledger.Get(id); !ok || !f.Open() {
			t.Errorf("%s的线被结束了: %+v", name, f)
		}
	}
	for _, id := range want {
		if f, _ := ledger.Get(id); f.Open() || !f.Closed.Equal(t0) {
			t.Errorf("line %s = %+v, want it closed now", id, f)
		}
	}
	if got := r.b.EndIdle(ledger); len(got) != 0 {
		t.Errorf("a second sweep ended %v", ids(got))
	}
	// The background task over, nothing of that line is going.
	delete(r.live, "task:000000000008")
	if got := ids(r.b.EndIdle(ledger)); !slices.Equal(got, []string{running}) {
		t.Fatalf("once its background task ended: ended %v, want its line", got)
	}

	// What held each line gone, it is ended: the result looked at (and the
	// day a done task stays listed passed), three days passed, the item
	// struck (three days after the strike: striking it was the user at the
	// line). The Planner's line stays.
	if _, err := r.sc.Update("task:000000000002", func(m *sidecar.Meta) bool { m.SeenAt = t0; return true }); err != nil {
		t.Fatal(err)
	}
	for _, it := range ledger.Items() {
		if _, err := ledger.CloseItem(it.ID, front.ByUser); err != nil {
			t.Fatal(err)
		}
	}
	// sweep moves both clocks on and ends what is due.
	sweep := func(at time.Time) []string {
		r.now, ledgerNow = at, at
		return ids(r.b.EndIdle(ledger))
	}
	if got := sweep(t0.Add(Archive - time.Second)); len(got) != 0 {
		t.Fatalf("a second short of a day after the look: ended %v", got)
	}
	want = []string{unread, recent}
	slices.Sort(want)
	if got := sweep(t0.Add(25 * time.Hour)); !slices.Equal(got, want) {
		t.Fatalf("a day on: ended %v, want %v", got, want)
	}
	// The session that ran on until 26 hours before: three days after that.
	if got := sweep(t0.Add(front.IdleEnd - 26*time.Hour - time.Second)); len(got) != 0 {
		t.Fatalf("a second short of three days after its session last moved: ended %v", got)
	}
	if got := sweep(t0.Add(front.IdleEnd - 26*time.Hour)); !slices.Equal(got, []string{active}) {
		t.Fatalf("three days after its session last moved: ended %v, want its line", got)
	}
	if got := sweep(t0.Add(front.IdleEnd - time.Second)); len(got) != 0 {
		t.Fatalf("a second short of three days after the item was struck: ended %v", got)
	}
	if got := sweep(t0.Add(front.IdleEnd)); !slices.Equal(got, []string{item}) {
		t.Fatalf("three days after the item was struck: ended %v, want its line", got)
	}
	if f, _ := ledger.Get("planner-made"); !f.Open() {
		t.Error("the Planner's line was ended")
	}

	// A Board with no sidecars knows no session to be over: it ends none.
	bare := New(Config{Now: func() time.Time { return t0.Add(30 * 24 * time.Hour) }})
	if got := bare.EndIdle(ledger); len(got) != 0 {
		t.Errorf("with no sidecars: ended %v", ids(got))
	}
}
