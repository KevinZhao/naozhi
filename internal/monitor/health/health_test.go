package health

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/bgtask"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/workspace"
)

// fakeClock moves wall and monotonic time together on tick; sleep moves only
// the wall clock, as a machine sleep does.
type fakeClock struct {
	wall time.Time
	mono time.Duration
}

func (c *fakeClock) Now() time.Time      { return c.wall }
func (c *fakeClock) Mono() time.Duration { return c.mono }

// step is one reconcile: advance the clocks, then reconcile over facts.
type step struct {
	tick, sleep time.Duration
	facts       []Fact
}

type rig struct {
	clock  *fakeClock
	facts  []Fact
	m      *Machine
	events []Event
}

func newRig(t *testing.T, cfg Config, at ...time.Time) *rig {
	t.Helper()
	r := &rig{clock: &fakeClock{wall: time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)}}
	if len(at) > 0 {
		r.clock.wall = at[0]
	}
	cfg.Clock = r.clock
	cfg.Collect = func(time.Time) []Fact { return slices.Clone(r.facts) }
	r.m = New(cfg)
	r.m.Subscribe(func(ev Event) { r.events = append(r.events, ev) })
	return r
}

func (r *rig) run(steps []step) {
	for _, s := range steps {
		r.clock.wall = r.clock.wall.Add(s.tick + s.sleep)
		r.clock.mono += s.tick
		r.facts = s.facts
		r.m.Reconcile()
	}
}

// transitions renders the transition events as "unit:from>to".
func (r *rig) transitions() []string {
	var out []string
	for _, ev := range r.events {
		if t := ev.Transition; t != nil {
			out = append(out, t.Unit.ID+":"+string(t.From)+">"+string(t.Unit.State))
		}
	}
	return out
}

func (r *rig) state(id string) State {
	for _, u := range r.m.Snapshot().Units {
		if u.ID == id {
			return u.State
		}
	}
	return ""
}

// owned is a session fact whose workspace is set by the test rig's registry.
func owned(dir string, f Fact) Fact {
	f.Kind, f.Dir, f.Register = KindSession, dir, true
	if f.ID == "" {
		f.ID = "s"
	}
	return f
}

func TestStates(t *testing.T) {
	dir := t.TempDir()
	idle := owned(dir, Fact{})
	failed := owned(dir, Fact{Failed: "death_reason=cli_exited_code_1"})
	start := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	workflow := func(seen time.Time) Fact {
		return owned(dir, Fact{Workflow: "review", WorkflowSeen: seen})
	}
	remote := func(down bool) Fact {
		return Fact{ID: "n1/k", Kind: KindRemote, Node: "n1", NodeDown: down}
	}
	tests := []struct {
		name  string
		steps []step
		want  State
		trans []string
	}{
		{"idle on first sight is not news", []step{{facts: []Fact{idle}}}, Idle, nil},
		{"running is active", []step{{facts: []Fact{owned(dir, Fact{Running: true})}}}, Active, nil},
		{"no data is unknown", []step{{facts: []Fact{owned(dir, Fact{NoData: true})}}}, Unknown, nil},
		{"one failed reconcile is not enough", []step{
			{facts: []Fact{idle}},
			{tick: Interval, facts: []Fact{failed}},
		}, Idle, nil},
		{"two failed reconciles fail", []step{
			{facts: []Fact{idle}},
			{tick: Interval, facts: []Fact{failed}},
			{tick: Interval, facts: []Fact{failed}},
		}, Failed, []string{"s:idle>failed"}},
		{"a flap between failed and idle never fails", []step{
			{facts: []Fact{idle}},
			{tick: Interval, facts: []Fact{failed}},
			{tick: Interval, facts: []Fact{idle}},
			{tick: Interval, facts: []Fact{failed}},
		}, Idle, nil},
		{"recovery is immediate", []step{
			{facts: []Fact{failed}},
			{tick: Interval, facts: []Fact{failed}},
			{tick: Interval, facts: []Fact{idle}},
		}, Idle, []string{"s:unknown>failed", "s:failed>idle"}},
		{"unanswered question waits", []step{
			{facts: []Fact{owned(dir, Fact{Asking: true})}},
			{tick: Interval, facts: []Fact{owned(dir, Fact{Asking: true})}},
		}, Waiting, []string{"s:unknown>waiting"}},
		{"workflow observed recently is active", []step{
			{tick: 30 * time.Minute, facts: []Fact{workflow(start.Add(20 * time.Minute))}},
		}, Active, nil},
		{"workflow unobserved for an hour stalls", []step{
			{facts: []Fact{workflow(start)}},
			{tick: StallAfter, facts: []Fact{workflow(start)}},
			{tick: Interval, facts: []Fact{workflow(start)}},
		}, Stalled, []string{"s:active>stalled"}},
		{"a workflow seen before the start counts from the start", []step{
			{facts: []Fact{workflow(start.Add(-3 * time.Hour))}},
			{tick: StallAfter - 2*Interval, facts: []Fact{workflow(start.Add(-3 * time.Hour))}},
			{tick: Interval, facts: []Fact{workflow(start.Add(-3 * time.Hour))}},
		}, Active, nil},
		{"a sleep restarts the stall timer", []step{
			{facts: []Fact{workflow(start)}},
			{tick: 50 * time.Minute, facts: []Fact{workflow(start)}},
			{sleep: 2 * time.Hour, facts: []Fact{workflow(start)}},
			{tick: Interval, facts: []Fact{workflow(start)}},
			{tick: 30 * time.Minute, facts: []Fact{workflow(start)}},
		}, Active, nil},
		{"stalls an hour after the wake", []step{
			{facts: []Fact{workflow(start)}},
			{sleep: 2 * time.Hour, facts: []Fact{workflow(start)}},
			{tick: StallAfter, facts: []Fact{workflow(start)}},
			{tick: Interval, facts: []Fact{workflow(start)}},
		}, Stalled, []string{"s:active>stalled"}},
		{"a failure seen just before a sleep is debounced afresh", []step{
			{facts: []Fact{idle}},
			{tick: Interval, facts: []Fact{failed}},
			{sleep: time.Hour, facts: []Fact{failed}},
		}, Idle, nil},
		{"a node failing under a minute keeps the snapshot", []step{
			{facts: []Fact{remote(false)}},
			{tick: Interval, facts: []Fact{remote(true)}},
			{tick: 30 * time.Second, facts: []Fact{remote(true)}},
		}, Idle, nil},
		{"a node failing past a minute loses its sessions", []step{
			{facts: []Fact{remote(false)}},
			{tick: Interval, facts: []Fact{remote(true)}},
			{tick: Interval, facts: []Fact{remote(true)}},
		}, Lost, nil}, // unowned: journaled, not delivered
		{"a purged node's sessions stay lost", []step{
			{facts: []Fact{remote(false)}},
			{tick: Interval, facts: []Fact{remote(true)}},
			{tick: Interval, facts: []Fact{{Node: "n1", NodeDown: true}}},
			{tick: Interval, facts: []Fact{{Node: "n1", NodeDown: true}}},
		}, Lost, nil},
		{"a running cron job has not missed", []step{
			{facts: []Fact{owned(dir, Fact{Running: true, Missed: start.Add(time.Minute)})}},
			{tick: 2 * Interval, facts: []Fact{owned(dir, Fact{Running: true, Missed: start.Add(time.Minute)})}},
			{tick: Interval, facts: []Fact{owned(dir, Fact{Running: true, Missed: start.Add(time.Minute)})}},
		}, Active, nil},
		{"a missed cron run fails", []step{
			{facts: []Fact{owned(dir, Fact{Missed: start.Add(time.Minute)})}},
			{tick: 2 * Interval, facts: []Fact{owned(dir, Fact{Missed: start.Add(time.Minute)})}},
			{tick: Interval, facts: []Fact{owned(dir, Fact{Missed: start.Add(time.Minute)})}},
		}, Failed, []string{"s:unknown>failed"}},
		{"a cron run missed while asleep is not a failure", []step{
			{facts: []Fact{idle}},
			{sleep: 8 * time.Hour, facts: []Fact{owned(dir, Fact{Missed: start.Add(time.Hour)})}},
			{tick: Interval, facts: []Fact{owned(dir, Fact{Missed: start.Add(time.Hour)})}},
			{tick: Interval, facts: []Fact{owned(dir, Fact{Missed: start.Add(time.Hour)})}},
		}, Idle, nil},
		{"a vanished unit is dropped", []step{
			{facts: []Fact{idle}},
			{tick: Interval},
		}, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, Config{Workspaces: workspace.Load("", "node")})
			r.run(tt.steps)
			id := "s"
			if tt.want == Lost || tt.name == "a node failing under a minute keeps the snapshot" {
				id = "n1/k"
			}
			if got := r.state(id); got != tt.want {
				t.Errorf("state = %q, want %q", got, tt.want)
			}
			if got := r.transitions(); !slices.Equal(got, tt.trans) {
				t.Errorf("transitions = %q, want %q", got, tt.trans)
			}
		})
	}
}

func TestSystemicFault(t *testing.T) {
	dir := t.TempDir()
	auth := func(id string) Fact {
		return owned(dir, Fact{ID: id, Failed: "api error", ErrText: "API Error: 403 permission_error"})
	}
	refused := func(id string) Fact {
		return owned(dir, Fact{ID: id, Failed: "api error", ErrText: "API Error: Opus 5.5's safeguards flagged this session (https://www.anthropic.com/legal/aup). You may be seeing this for the first time."})
	}
	other := func(id string) Fact { return owned(dir, Fact{ID: id, Failed: "death_reason=cli_exited_code_1"}) }
	idle := func(id string) Fact { return owned(dir, Fact{ID: id}) }
	type fault struct {
		class    ErrorClass
		units    int
		resolved bool
	}
	tests := []struct {
		name   string
		steps  []step
		want   []fault
		merged int // failed transitions marked InFault
	}{
		{"one unit is no fault", []step{
			{facts: []Fact{auth("a"), idle("b")}},
			{tick: Interval, facts: []Fact{auth("a"), idle("b")}},
		}, nil, 0},
		{"two refusals are no fault", []step{
			{facts: []Fact{idle("a"), idle("b")}},
			{tick: Interval, facts: []Fact{refused("a"), refused("b")}},
			{tick: Interval, facts: []Fact{refused("a"), refused("b")}},
		}, nil, 0},
		{"failures older than the first sight do not merge", []step{
			{facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
		}, nil, 0},
		{"two units with one class merge once", []step{
			{facts: []Fact{idle("a"), idle("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b"), auth("c")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b"), auth("c")}},
		}, []fault{{ErrAuth, 2, false}}, 2},
		{"failures further apart than the window do not merge", []step{
			{facts: []Fact{auth("a"), idle("b")}},
			{tick: Interval, facts: []Fact{auth("a"), idle("b")}},
			{tick: FaultWindow, facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
		}, nil, 0},
		{"unclassified failures never merge", []step{
			{facts: []Fact{other("a"), other("b")}},
			{tick: Interval, facts: []Fact{other("a"), other("b")}},
		}, nil, 0},
		{"resolves once every unit recovered", []step{
			{facts: []Fact{idle("a"), idle("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{idle("a"), auth("b")}},
			{tick: Interval, facts: []Fact{idle("a"), idle("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
			{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
		}, []fault{{ErrAuth, 2, false}, {ErrAuth, 0, true}, {ErrAuth, 2, false}}, 4},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, Config{Workspaces: workspace.Load("", "node")})
			r.run(tt.steps)
			var got []fault
			merged := 0
			for _, ev := range r.events {
				if f := ev.Fault; f != nil {
					got = append(got, fault{f.Class, len(f.Units), f.Resolved})
				}
				if tr := ev.Transition; tr != nil && tr.InFault {
					merged++
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("faults = %v, want %v", got, tt.want)
			}
			if merged != tt.merged {
				t.Errorf("merged failures = %d, want %d", merged, tt.merged)
			}
		})
	}
}

// A unit that recovered ends the fault a reconcile later, the ones still
// failed named; their failures, in the window still, do not open it again,
// nor does one first seen failing by then, while new ones do.
func TestSystemicFaultOneRecovered(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	auth := func(id string) Fact {
		return owned(dir, Fact{ID: id, Failed: "api error", ErrText: "API Error: 403 permission_error", TurnAt: start.Add(2 * time.Minute)})
	}
	// ok is id idle, its last turn ended at minute n.
	ok := func(id string, n int) Fact {
		return owned(dir, Fact{ID: id, TurnAt: start.Add(time.Duration(n) * time.Minute)})
	}
	stopped := func(id string, n int) Fact {
		f := ok(id, n)
		f.Inconclusive = true
		return f
	}
	network := func(id string) Fact {
		f := auth(id)
		f.ErrClass = ErrNetwork
		return f
	}
	busy := func(id string) Fact { return owned(dir, Fact{ID: id, Running: true}) }
	tests := []struct {
		name  string
		facts [][]Fact // one reconcile a minute, from minute 1
		want  []string // each fault event as minute:units opened with or still failed
		// restarts are the minutes after which naozhi restarting changes none
		// of them.
		restarts []int
	}{
		{"one recovers, one fails late", [][]Fact{
			{ok("a", 0), ok("b", 0), ok("c", 0), ok("d", 0)},
			{auth("a"), auth("b"), auth("c"), ok("d", 0)},
			{auth("a"), auth("b"), auth("c"), ok("d", 0)},
			{ok("a", 4), auth("b"), auth("c"), auth("d")},
			{busy("a"), auth("b"), auth("c"), auth("d")},
			{busy("a"), auth("b"), auth("c"), auth("d")},
			{busy("a"), auth("b"), auth("c"), auth("d")},
		}, []string{"3:+a,b,c", "5:-b,c,d"}, []int{3, 5, 6}},
		{"failures pending when it ends stay out", [][]Fact{
			{ok("a", 0), ok("b", 0), ok("c", 0), ok("d", 0)},
			{auth("a"), auth("b"), ok("c", 0), ok("d", 0)},
			{auth("a"), auth("b"), ok("c", 0), ok("d", 0)},
			{ok("a", 4), auth("b"), ok("c", 0), ok("d", 0)},
			{ok("a", 4), auth("b"), auth("c"), auth("d")},
			{ok("a", 4), auth("b"), auth("c"), auth("d")},
			{ok("a", 4), auth("b"), auth("c"), auth("d")},
		}, []string{"3:+a,b", "5:-b"}, []int{3, 5, 6}},
		{"the one recovered fails again at once", [][]Fact{
			{ok("a", 0), ok("b", 0)},
			{auth("a"), auth("b")},
			{auth("a"), auth("b")},
			{ok("a", 4), auth("b")},
			{auth("a"), auth("b")},
			{auth("a"), auth("b")},
			{busy("a"), auth("b")},
			{ok("a", 8), auth("b")},
			{ok("a", 8), auth("b")},
		}, []string{"3:+a,b", "9:-b"}, []int{3, 4, 5, 6, 7}},
		{"idle with no turn since is no recovery", [][]Fact{
			{ok("a", 0), ok("b", 0)},
			{auth("a"), auth("b")},
			{auth("a"), auth("b")},
			{ok("a", 0), auth("b")},
			{ok("a", 0), auth("b")},
		}, []string{"3:+a,b"}, []int{3, 4}},
		{"nor is a turn stopped or a run with nothing to do", [][]Fact{
			{ok("a", 0), ok("b", 0)},
			{auth("a"), auth("b")},
			{auth("a"), auth("b")},
			{stopped("a", 4), auth("b")},
			{stopped("a", 4), auth("b")},
			{ok("a", 6), auth("b")},
			{ok("a", 6), auth("b")},
		}, []string{"3:+a,b", "7:-b"}, []int{3, 4, 5}},
		{"one in another class's fault by then is left to it", [][]Fact{
			{ok("a", 0), ok("b", 0), ok("c", 0)},
			{auth("a"), auth("b"), network("c")},
			{auth("a"), auth("b"), network("c")},
			{auth("a"), network("b"), network("c")},
			{ok("a", 5), network("b"), network("c")},
			{ok("a", 5), network("b"), network("c")},
			{ok("a", 5), network("b"), ok("c", 7)},
			{ok("a", 5), network("b"), ok("c", 7)},
		}, []string{"3:+a,b", "4:+b,c", "5:-", "8:-b"}, nil},
		{"one that failed after it opened recovers", [][]Fact{
			{ok("a", 0), ok("b", 0), ok("c", 0)},
			{auth("a"), auth("b"), ok("c", 0)},
			{auth("a"), auth("b"), auth("c")},
			{auth("a"), auth("b"), auth("c")},
			{auth("a"), auth("b"), ok("c", 5)},
			{auth("a"), auth("b"), ok("c", 5)},
		}, []string{"3:+a,b", "6:-a,b"}, []int{4}},
		{"new failures open it anew", [][]Fact{
			{ok("a", 0), ok("b", 0), ok("c", 0)},
			{auth("a"), auth("b"), ok("c", 0)},
			{auth("a"), auth("b"), ok("c", 0)},
			{ok("a", 4), auth("b"), ok("c", 0)},
			{ok("a", 4), auth("b"), ok("c", 0)},
			{auth("a"), auth("b"), auth("c")},
			{auth("a"), auth("b"), auth("c")},
		}, []string{"3:+a,b", "5:-b", "7:+a,c"}, []int{3}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, restart := range append([]int{0}, tt.restarts...) {
				j, err := journal.Open(filepath.Join(t.TempDir(), "log"))
				if err != nil {
					t.Fatal(err)
				}
				cfg := Config{Journal: j, Workspaces: workspace.Load("", "node")}
				r := newRig(t, cfg, start)
				var got []string
				for i, facts := range tt.facts {
					if i == restart {
						r = newRig(t, cfg, r.clock.wall)
					}
					seen := len(r.events)
					r.run([]step{{tick: Interval, facts: facts}})
					for _, ev := range r.events[seen:] {
						f := ev.Fault
						if f == nil {
							continue
						}
						sign, units := "+", f.Units
						if f.Resolved {
							sign, units = "-", nil
							for _, u := range f.Failing {
								units = append(units, u.ID)
							}
						}
						got = append(got, fmt.Sprintf("%d:%s%s", i+1, sign, strings.Join(units, ",")))
					}
				}
				if !slices.Equal(got, tt.want) {
					t.Errorf("restarted after minute %d: faults = %q, want %q", restart, got, tt.want)
				}
			}
		})
	}
}

func TestJournal(t *testing.T) {
	dir := t.TempDir()
	j, err := journal.Open(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	failed := owned(dir, Fact{Failed: "death_reason=no_output_timeout"})
	unowned := Fact{ID: "sys:x", Kind: KindSysession, Failed: "circuit breaker tripped"}

	r := newRig(t, Config{Journal: j, Workspaces: workspace.Load("", "node")})
	r.run([]step{
		{facts: []Fact{failed, unowned}},
		{tick: Interval, facts: []Fact{failed, unowned}},
	})
	if got, want := r.transitions(), []string{"s:unknown>failed", "sys:x:unknown>failed"}; !slices.Equal(got, want) {
		t.Errorf("delivered = %q, want %q (an unowned daemon still fails loudly)", got, want)
	}
	entries, err := j.Read(time.Time{}, r.clock.wall.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var units []string
	for _, e := range entries {
		var d journalData
		if err := json.Unmarshal(e.Data, &d); err != nil {
			t.Fatal(err)
		}
		units = append(units, e.Unit+":"+string(d.To))
		if e.Unit == "s" && (e.WS == "" || d.Evidence == "") {
			t.Errorf("entry %+v lacks workspace or evidence", e)
		}
	}
	slices.Sort(units)
	if want := []string{"s:failed", "sys:x:failed"}; !slices.Equal(units, want) {
		t.Errorf("journaled %q, want %q", units, want)
	}

	// A restart reports only what changed since the journal's last record.
	r2 := newRig(t, Config{Journal: j, Workspaces: workspace.Load("", "node")}, r.clock.wall.Add(time.Hour))
	r2.run([]step{
		{facts: []Fact{failed, {ID: "sys:x", Kind: KindSysession}}},
		{tick: Interval, facts: []Fact{failed, {ID: "sys:x", Kind: KindSysession}}},
	})
	if got, want := r2.transitions(), []string{"sys:x:failed>idle"}; !slices.Equal(got, want) {
		t.Errorf("after restart = %q, want %q", got, want)
	}
}

// TestFailureAcrossRestart: a session's death reason does not survive a
// restart, so a session that failed reads idle after it; it stays failed
// until something happens to it.
func TestFailureAcrossRestart(t *testing.T) {
	failedAt := time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC)
	before, after := failedAt.Add(-time.Minute), failedAt.Add(30*time.Minute)
	tests := []struct {
		name  string
		steps []Fact // one reconcile each, a minute apart
		want  State
		trans []string
	}{
		{"still idle, nothing since", []Fact{{LastActive: before}, {LastActive: before}, {LastActive: before}}, Failed, nil},
		{"resumed since", []Fact{{LastActive: after}}, Idle, []string{"s:failed>idle"}},
		// A background task's events move LastActive, not the turn's time.
		{"events since, no turn", []Fact{{LastActive: after, TurnAt: before}, {LastActive: after, TurnAt: before}}, Failed, nil},
		{"a turn since", []Fact{{LastActive: after, TurnAt: after}}, Idle, []string{"s:failed>idle"}},
		{"running", []Fact{{Running: true, LastActive: after}}, Active, []string{"s:failed>active"}},
		{"held, then resumed", []Fact{{LastActive: before}, {LastActive: before}, {LastActive: after}}, Idle, []string{"s:failed>idle"}},
		{"held, then active, then idle again", []Fact{{LastActive: before}, {LastActive: before}, {Running: true}, {LastActive: before}}, Idle,
			[]string{"s:failed>active", "s:active>idle"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			j, err := journal.Open(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(journalData{From: Idle, To: Failed, Kind: KindSession, Evidence: "death_reason=no_output_timeout"})
			if err := j.Append(journal.Entry{TS: failedAt, Kind: journal.KindHealth, Unit: "s", Data: data}); err != nil {
				t.Fatal(err)
			}
			r := newRig(t, Config{Journal: j, Workspaces: workspace.Load("", "node")}, failedAt.Add(time.Hour))
			steps := make([]step, len(tt.steps))
			for i, f := range tt.steps {
				steps[i] = step{tick: Interval, facts: []Fact{owned(dir, f)}}
			}
			r.run(steps)
			if got := r.state("s"); got != tt.want {
				t.Errorf("state = %s, want %s", got, tt.want)
			}
			if got := r.transitions(); !slices.Equal(got, tt.trans) {
				t.Errorf("transitions = %q, want %q", got, tt.trans)
			}
			if tt.want == Failed {
				u := r.m.Snapshot().Units[0]
				if !u.Since.Equal(failedAt) || u.Evidence == "" {
					t.Errorf("held unit = %+v, want the journaled failure", u)
				}
				if last := tt.steps[len(tt.steps)-1]; !u.TurnAt.Equal(last.TurnAt) {
					t.Errorf("unit TurnAt = %v, want the fact's %v", u.TurnAt, last.TurnAt)
				}
			}
		})
	}
}

// TestFirstSightAfterRestart: a unit first seen in the state the journal
// last recorded for it takes it at once; any other state still needs two
// agreeing reconciles.
func TestFirstSightAfterRestart(t *testing.T) {
	failedAt := time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC)
	failed := Fact{Failed: "death_reason=cli_exited_code_1", LastActive: failedAt.Add(-time.Minute)}
	tests := []struct {
		name     string
		recorded State
		fact     Fact
		want     []State // after each of two reconciles
		trans    []string
	}{
		{"failed, still failing", Failed, failed, []State{Failed, Failed}, nil},
		{"waiting, still waiting", Waiting, Fact{Asking: true}, []State{Waiting, Waiting}, nil},
		{"waiting, now failed", Waiting, failed, []State{Unknown, Failed}, []string{"s:waiting>failed"}},
		{"stalled, now waiting", Stalled, Fact{Asking: true}, []State{Unknown, Waiting}, []string{"s:stalled>waiting"}},
		{"stalled, workflow unseen since", Stalled, Fact{Workflow: "build", WorkflowSeen: failedAt.Add(-time.Hour)}, []State{Stalled, Stalled}, nil},
		{"stalled, workflow seen since", Stalled, Fact{Workflow: "build", WorkflowSeen: failedAt.Add(30 * time.Minute)}, []State{Active, Active},
			[]string{"s:stalled>active"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			j, err := journal.Open(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(journalData{From: Idle, To: tt.recorded, Kind: KindSession, Evidence: "recorded"})
			if err := j.Append(journal.Entry{TS: failedAt, Kind: journal.KindHealth, Unit: "s", Data: data}); err != nil {
				t.Fatal(err)
			}
			r := newRig(t, Config{Journal: j, Workspaces: workspace.Load("", "node")}, failedAt.Add(time.Hour))
			for i, want := range tt.want {
				r.run([]step{{tick: Interval, facts: []Fact{owned(dir, tt.fact)}}})
				if got := r.state("s"); got != want {
					t.Errorf("reconcile %d: state = %s, want %s", i+1, got, want)
				}
			}
			if got := r.transitions(); !slices.Equal(got, tt.trans) {
				t.Errorf("transitions = %q, want %q", got, tt.trans)
			}
		})
	}
}

func TestFaultAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	j, err := journal.Open(filepath.Join(dir, "log"))
	if err != nil {
		t.Fatal(err)
	}
	auth := func(id string) Fact {
		return owned(dir, Fact{ID: id, Failed: "api error", ErrText: "API Error: 403 permission_error"})
	}
	faults := func(r *rig) (out []bool) {
		for _, ev := range r.events {
			if ev.Fault != nil {
				out = append(out, ev.Fault.Resolved)
			}
		}
		return out
	}
	cfg := Config{Journal: j, Workspaces: workspace.Load("", "node")}
	r := newRig(t, cfg)
	r.run([]step{
		{facts: []Fact{owned(dir, Fact{ID: "a"}), owned(dir, Fact{ID: "b"})}},
		{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
		{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
	})
	if got := faults(r); !slices.Equal(got, []bool{false}) {
		t.Fatalf("before restart: faults = %v", got)
	}

	// Restarted within the window: the open fault is neither reported again
	// nor resolved while its units settle; it resolves once they recover.
	r2 := newRig(t, cfg, r.clock.wall.Add(2*time.Minute))
	r2.run([]step{
		{facts: []Fact{auth("a"), auth("b")}},
		{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
		{tick: Interval, facts: []Fact{auth("a"), auth("b")}},
	})
	if got := faults(r2); len(got) != 0 {
		t.Errorf("after restart: faults = %v, want none", got)
	}
	r2.run([]step{{tick: Interval, facts: []Fact{owned(dir, Fact{ID: "a"}), owned(dir, Fact{ID: "b"})}}})
	if got := faults(r2); !slices.Equal(got, []bool{true}) {
		t.Errorf("after recovery: faults = %v, want one resolution", got)
	}
}

func TestIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "planner", "index.json")
	reg := workspace.Load("", "node")
	r := newRig(t, Config{IndexPath: path, Workspaces: reg})
	r.run([]step{{facts: []Fact{
		owned(dir, Fact{ID: "b", Running: true, Index: &IndexEntry{Key: "b", Name: "fix-ci", Title: "Fix CI", Result: strings.Repeat("x", 400)}}),
		owned(dir, Fact{ID: "a", Index: &IndexEntry{Key: "a", EventLog: "/x/a.log", Purpose: "chat", Digest: "/x/a.md",
			Report: &IndexReport{State: "done", Summary: "已修好。", At: time.Date(2026, 11, 8, 9, 0, 0, 0, time.UTC)},
			Background: NewIndexBackground(bgtask.State{Tasks: []bgtask.Task{{ID: "b1", Kind: bgtask.KindBash, Summary: "make bench"}},
				LastProgress: time.Date(2026, 11, 8, 9, 30, 0, 0, time.UTC)})}}),
		{ID: "cron:j", Kind: KindCron},
	}}})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f indexFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	ws, _ := reg.Lookup(dir)
	if f.V != IndexVersion || len(f.Sessions) != 2 {
		t.Fatalf("index = %s", data)
	}
	a, b := f.Sessions[0], f.Sessions[1]
	if a.Key != "a" || a.Health != Idle || a.Workspace != ws.ID || a.EventLog != "/x/a.log" || a.DispatchedByPlanner ||
		a.Purpose != "chat" || a.Digest != "/x/a.md" || a.Report == nil || a.Report.State != "done" || a.Report.Summary != "已修好。" {
		t.Errorf("row a = %+v", a)
	}
	if b.Key != "b" || b.Health != Active || b.Name != "fix-ci" || b.Title != "Fix CI" || len(b.Result) >= 400 || b.Digest != "" || b.Report != nil {
		t.Errorf("row b = %+v", b)
	}
	// A row without a digest or report has neither key: older readers of
	// index.json see the rows they did.
	var rows struct {
		Sessions []map[string]any `json:"sessions"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	if _, ok := rows.Sessions[1]["digest"]; ok {
		t.Errorf("row b has a digest key: %s", data)
	}
	if _, ok := rows.Sessions[1]["report"]; ok {
		t.Errorf("row b has a report key: %s", data)
	}
	if got := rows.Sessions[0]["report"]; !reflect.DeepEqual(got, map[string]any{"state": "done", "summary": "已修好。", "at": "2026-11-08T09:00:00Z"}) {
		t.Errorf("row a report = %v", got)
	}
	// Idle with a task open is 后台中: health stays idle, background says
	// the work goes on; a row with none has no background key.
	if got := rows.Sessions[0]["background"]; a.Health != Idle || !reflect.DeepEqual(got, map[string]any{"count": float64(1),
		"tasks": []any{map[string]any{"id": "b1", "summary": "make bench"}}, "last_progress": "2026-11-08T09:30:00Z"}) {
		t.Errorf("row a background = %v (health %s)", got, a.Health)
	}
	if _, ok := rows.Sessions[1]["background"]; ok {
		t.Errorf("row b has a background key: %s", data)
	}
}

// TestRemoteWorkspace: a remote session belongs to the workspace registered
// for its directory on its node; the same path on another node, or here, is
// someone else's, and an unregistered remote directory stays unowned.
func TestRemoteWorkspace(t *testing.T) {
	dir := t.TempDir()
	regPath := filepath.Join(dir, "workspaces.json")
	data, _ := json.Marshal(map[string]any{"v": workspace.Version, "workspaces": []workspace.Workspace{
		{ID: "ws_app00001", Name: "app", Paths: map[string][]string{"mini": {"/srv/app"}}},
	}})
	if err := os.WriteFile(regPath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	reg := workspace.Load(regPath, "mac")
	idx := filepath.Join(dir, "index.json")
	r := newRig(t, Config{Workspaces: reg, IndexPath: idx})
	remote := func(node, key, dir string) Fact {
		return Fact{ID: node + "/" + key, Kind: KindRemote, Node: node, Dir: dir,
			Index: &IndexEntry{Key: key, Node: node}}
	}
	facts := []Fact{
		remote("mini", "a", "/srv/app/x"),
		remote("box", "a", "/srv/app/x"), // after mini's hit is cached
		remote("mini", "b", "/elsewhere"),
		{ID: "s", Kind: KindSession, Dir: "/srv/app/x"},
		// naozhi's own units belong to no workspace and are not unowned.
		{ID: "planner:main", Kind: KindSession},
		{ID: "sys:scout", Kind: KindSysession},
	}
	r.run([]step{{facts: facts}, {tick: Interval, facts: facts}})

	want := map[string]string{"mini/a": "ws_app00001", "box/a": "", "mini/b": "", "s": "", "planner:main": "", "sys:scout": ""}
	snap := r.m.Snapshot()
	for _, u := range snap.Units {
		if u.Workspace != want[u.ID] {
			t.Errorf("unit %s workspace = %q, want %q", u.ID, u.Workspace, want[u.ID])
		}
	}
	if snap.Unowned != 3 {
		t.Errorf("unowned = %d, want 3", snap.Unowned)
	}
	if n := len(reg.List()); n != 1 {
		t.Errorf("registry has %d workspaces, want 1 (remote paths are not registered)", n)
	}
	raw, err := os.ReadFile(idx)
	if err != nil {
		t.Fatal(err)
	}
	var f indexFile
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Sessions) != 3 {
		t.Fatalf("index = %s (err %v)", raw, err)
	}
	if row := f.Sessions[1]; row.Node != "mini" || row.Key != "a" || row.Workspace != "ws_app00001" {
		t.Errorf("index row = %+v, want mini/a in ws_app00001", row)
	}

	// mini goes down and its sessions are purged: mini/a stays in app, in
	// the snapshot and in index.json, also after an index refresh.
	r.run([]step{{tick: Interval, facts: []Fact{{Node: "mini", NodeDown: true}}}})
	r.m.RefreshIndex()
	snap = r.m.Snapshot()
	if len(snap.Units) != 2 || snap.Units[0].ID != "mini/a" || snap.Units[0].Workspace != "ws_app00001" || snap.Unowned != 1 {
		t.Errorf("after mini went down: units %+v, unowned %d", snap.Units, snap.Unowned)
	}
	if raw, err = os.ReadFile(idx); err != nil {
		t.Fatal(err)
	}
	f = indexFile{}
	if err := json.Unmarshal(raw, &f); err != nil || len(f.Sessions) != 2 {
		t.Fatalf("index after mini went down = %s (err %v)", raw, err)
	}
	if row := f.Sessions[0]; row.Node != "mini" || row.Key != "a" || row.Workspace != "ws_app00001" {
		t.Errorf("index row after mini went down = %+v, want mini/a in ws_app00001", row)
	}
}

func TestClassify(t *testing.T) {
	tests := []struct {
		text string
		want ErrorClass
	}{
		{"", ErrOther},
		{`API Error: 403 {"type":"error","error":{"type":"permission_error"}}`, ErrAuth},
		{"API Error: 401 invalid_api_key", ErrAuth},
		{"User: arn:aws:sts::1:assumed-role/x is not authorized to perform: bedrock:InvokeModel", ErrAuth},
		{`API Error: 400 Unsupported countries, regions, or territories`, ErrRegion},
		{"API Error: 429 rate_limit_error", ErrRateLimit},
		{"ThrottlingException: Too many requests", ErrRateLimit},
		{"dial tcp: lookup bedrock-runtime.us-east-1.amazonaws.com: no such host", ErrNetwork},
		{"dial tcp 10.0.0.5:4013: connect: connection refused", ErrNetwork},
		// The Claude CLI's reply once its own API retries ran out: no prefix.
		{"Request timed out", ErrNetwork},
		{"ExpiredTokenException: The security token included in the request is expired", ErrCredentialExpired},
		{"Midway credentials expired; run mwinit", ErrCredentialExpired},
		{"API Error: Could not load AWS credentials · Could not load credentials from any providers. Check or refresh your AWS credentials and try again.", ErrCredentialExpired},
		{"API Error: 400 Access to Anthropic models is not allowed from unsupported countries, regions, or territories. Please refer to https://www.anthropic.com/supported-countries for more information.", ErrRegion},
		{"Request timed out. If the API is slow to answer, or a proxy or gateway holds responses, set API_TIMEOUT_MS above the limit in force (600000 by default).", ErrNetwork},
		{"API Error: The response stopped arriving. The response above may be incomplete.", ErrNetwork},
		{"API Error: Your computer went to sleep mid-response. The response above may be incomplete.", ErrNetwork},
		{"API Error: Opus 5.5's safeguards flagged this session (https://www.anthropic.com/legal/aup). You may be seeing this for the first time.", ErrRefusal},
		{"write /tmp/x: no space left on device", ErrDiskFull},
		{"system/model_refusal_no_fallback", ErrRefusal},
		{"API Error: 529 overloaded_error", ErrOther},
		{"exit status 1", ErrOther},
	}
	for _, tt := range tests {
		if got := Classify(tt.text); got != tt.want {
			t.Errorf("Classify(%q) = %q, want %q", tt.text, got, tt.want)
		}
	}
}

// TestIdleSinceAcrossRestart: a unit first seen in the healthy state the
// journal last recorded keeps that record's time as its Since, so a
// restart does not date every idle session anew.
func TestIdleSinceAcrossRestart(t *testing.T) {
	idleAt := time.Date(2026, 11, 4, 9, 1, 0, 0, time.UTC)
	tests := []struct {
		name      string
		journaled State
		fact      Fact
		wantSince time.Time
	}{
		{"idle as recorded", Idle, Fact{}, idleAt},
		{"active as recorded", Active, Fact{Running: true}, idleAt},
		{"another state is new", Active, Fact{}, idleAt.Add(time.Hour + Interval)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			j, err := journal.Open(filepath.Join(dir, "log"))
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(journalData{From: Unknown, To: tt.journaled, Kind: KindSession})
			if err := j.Append(journal.Entry{TS: idleAt, Kind: journal.KindHealth, Unit: "s", Data: data}); err != nil {
				t.Fatal(err)
			}
			r := newRig(t, Config{Journal: j, Workspaces: workspace.Load("", "node")}, idleAt.Add(time.Hour))
			r.run([]step{{tick: Interval, facts: []Fact{owned(dir, tt.fact)}}})
			if u := r.m.Snapshot().Units[0]; !u.Since.Equal(tt.wantSince) {
				t.Errorf("since = %v, want %v", u.Since, tt.wantSince)
			}
		})
	}
}

// unowned is f as a local session outside every workspace.
func unowned(f Fact) Fact {
	f.Dir, f.Register = "", false
	return f
}

// TestTaskDone: a background task this run saw open that finished is
// reported once its turn is over; one the run never saw open, or whose
// unit failed meanwhile, is not.
func TestTaskDone(t *testing.T) {
	dir := t.TempDir()
	bg := &Task{ID: "b1", Name: "sleep 300", Start: time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)}
	running := bgtask.State{Tasks: []bgtask.Task{{ID: "b1", Kind: bgtask.KindBash, Summary: "sleep 300", Start: bg.Start, Last: bg.Start}}, LastProgress: bg.Start}
	open := owned(dir, Fact{Background: running})
	ended := owned(dir, Fact{})
	answered := owned(dir, Fact{Finished: bg, Reply: "跑完了"})
	replying := owned(dir, Fact{Running: true, Finished: bg})
	failed := owned(dir, Fact{Failed: "death_reason=cli_exited_code_1", Finished: bg})
	inTurn := owned(dir, Fact{Running: true, Background: running})
	tests := []struct {
		name  string
		steps [][]Fact
		want  []string
	}{
		{"finished and answered", [][]Fact{{open}, {ended}, {answered}}, []string{"s:sleep 300:跑完了"}},
		{"answered while running is reported once idle", [][]Fact{{open}, {replying}, {answered}, {answered}}, []string{"s:sleep 300:跑完了"}},
		{"seen only finished", [][]Fact{{answered}, {answered}}, nil},
		{"failed meanwhile", [][]Fact{{open}, {failed}, {failed}, {answered}}, nil},
		// A task the turn waited on, as a subagent, is not one left running.
		{"only ever seen within a turn", [][]Fact{{inTurn}, {inTurn}, {answered}}, nil},
		// A chat started in the default directory belongs to no workspace.
		{"no workspace", [][]Fact{{unowned(open)}, {unowned(ended)}, {unowned(answered)}}, []string{"s:sleep 300:跑完了"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, Config{Workspaces: workspace.Load("", "node")})
			for _, facts := range tt.steps {
				r.run([]step{{tick: Interval, facts: facts}})
			}
			var got []string
			for _, ev := range r.events {
				if d := ev.TaskDone; d != nil {
					got = append(got, d.Unit.ID+":"+d.Task+":"+d.Reply)
				}
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("task done = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestBackgroundTasksOfAUnit: a unit names its first open task with when it
// started, how many tasks it has open, the first BackgroundShown of them and
// the latest progress; an idle one stays
// idle (后台中 is idle with tasks open, not a state of its own), and two
// tasks that end in one go are each one this run saw open.
func TestBackgroundTasksOfAUnit(t *testing.T) {
	dir := t.TempDir()
	at := time.Date(2026, 11, 4, 8, 0, 0, 0, time.UTC)
	var bg bgtask.State
	for i, s := range []string{"bench a", "bench b", "watch ci"} {
		bg.Tasks = append(bg.Tasks, bgtask.Task{ID: fmt.Sprint("t", i), Kind: bgtask.KindBash, Summary: s, Start: at, Last: at.Add(time.Duration(i) * time.Minute)})
	}
	bg.LastProgress = at.Add(2 * time.Minute)
	r := newRig(t, Config{Workspaces: workspace.Load("", "node")})
	r.run([]step{{facts: []Fact{owned(dir, Fact{Background: bg})}}})
	u := r.m.Snapshot().Units[0]
	if u.State != Idle || u.Background != "bench a" || !u.BackgroundSince.Equal(at) || u.BackgroundN != 3 || !slices.Equal(u.BackgroundTasks, []string{"bench a", "bench b"}) || !u.BackgroundProgress.Equal(bg.LastProgress) {
		t.Fatalf("unit = %+v, want idle with 3 tasks open", u)
	}
	r.run([]step{{tick: Interval, facts: []Fact{owned(dir, Fact{})}}})
	if u := r.m.Snapshot().Units[0]; u.Background != "" || !u.BackgroundSince.IsZero() || u.BackgroundN != 0 || u.BackgroundTasks != nil || !u.BackgroundProgress.IsZero() {
		t.Errorf("unit = %+v, want no task open", u)
	}
}
