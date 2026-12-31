package planner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/monitor/health"
	"github.com/naozhi/naozhi/internal/notify"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/journal"
	"github.com/naozhi/naozhi/internal/planner/note"
	"github.com/naozhi/naozhi/internal/planner/reap"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/session/sessionview"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// routerFake is Sessions over records and a set of keys in the router.
type routerFake struct {
	// live are the keys in the router, with their last activity.
	live    map[string]time.Time
	records map[string]Record
	// reads are the Record calls, "key since limit".
	reads []string
	// delivered are the messages sent, "key text [file ids]".
	delivered []string
	sendIDs   []string
	// refuse makes Deliver refuse as a session send does.
	refuse bool
}

func (f *routerFake) Record(_ context.Context, key string, since int64, limit int) (Record, bool) {
	rec, ok := f.records[key]
	if !ok {
		return Record{}, false
	}
	f.reads = append(f.reads, fmt.Sprintf("%s %d %d", key, since, limit))
	es := rec.Entries
	if since > 0 {
		i := 0
		for i < len(es) && es[i].Time < since {
			i++
		}
		return Record{Entries: es[i:], Running: rec.Running}, true
	}
	more := len(es) > limit
	if more {
		es = es[len(es)-limit:]
	}
	return Record{Entries: es, More: more, Running: rec.Running}, true
}

func (f *routerFake) Reach(key string) error {
	if _, ok := f.live[key]; !ok {
		return errors.New("找不到会话 " + key)
	}
	return nil
}

func (f *routerFake) Deliver(w http.ResponseWriter, _ *http.Request, key, text string, ids []string, sendID string) (string, bool) {
	if f.refuse {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"发送失败","files_consumed":true}`))
		return "", false
	}
	f.delivered = append(f.delivered, strings.TrimSpace(key+" "+text+" "+strings.Join(ids, ",")))
	f.sendIDs = append(f.sendIDs, sendID)
	return "queued", true
}

// plannerSessions is the router as the Planner's agent sees it: its own
// session alive.
type plannerSessions struct{}

func (plannerSessions) State(key string) agent.SessionState {
	return agent.SessionState{Exists: key == sessionkey.PlannerMainKey, Alive: key == sessionkey.PlannerMainKey, SessionID: "sid"}
}
func (plannerSessions) Ensure(context.Context, string, sessionview.AgentOpts) error   { return nil }
func (plannerSessions) Recreate(context.Context, string, sessionview.AgentOpts) error { return nil }
func (plannerSessions) Release(string) bool                                           { return true }
func (plannerSessions) Background(string) bool                                        { return false }
func (plannerSessions) Label(string) string                                           { return "" }
func (plannerSessions) Name(string) string                                            { return "" }
func (plannerSessions) CompactedSince(string, time.Time) bool                         { return false }

// plannerTurns records what reaches the Planner's turn.
type plannerTurns struct {
	mu    sync.Mutex
	texts []string
	srcs  []agent.Source
	said  []string
}

func (f *plannerTurns) SubmitPlanner(_ string, src agent.Source, said *agent.Words, text string, _ []clievent.Attachment, _ sessionview.AgentOpts, _ func(string, error)) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.texts, f.srcs = append(f.texts, text), append(f.srcs, src)
	if said != nil {
		f.said = append(f.said, said.Text)
	}
	return false, nil
}
func (*plannerTurns) PlannerTurnSources(string) []agent.Source { return nil }
func (*plannerTurns) PlannerTurnWords(string) []agent.Words    { return nil }
func (*plannerTurns) PlannerReceipt(string, string)            {}
func (*plannerTurns) PlannerNote(string, string)               {}
func (*plannerTurns) DropPlannerQueue(string)                  {}
func (*plannerTurns) PlannerPending(string) int                { return 0 }

func (f *plannerTurns) sent() ([]string, []agent.Source, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.texts), slices.Clone(f.srcs), slices.Clone(f.said)
}

// Sessions of the rig's line "cost" (费用跟踪) and around it.
const (
	kLive  = "task:aaaaaaaaaaaa"          // dispatched under the line, in the router
	kAway  = "task:bbbbbbbbbbbb"          // dispatched under the line, put away
	kGone  = "task:cccccccccccc"          // dispatched under the line, gone with no record
	kYours = "dashboard:direct:u:general" // opened by the user, kept by the line
	kLoose = "task:dddddddddddd"          // dispatched, on no line
	kOther = "dashboard:direct:x:general" // opened by the user, not observed
	local  = "127.0.0.1:50000"
	remote = "192.168.1.20:50000"
)

// lineRig is the handler over a real ledger, sidecars, 任务 board, reaper,
// notes and Planner agent, with the router and the send engine faked.
type lineRig struct {
	h      *Handler
	fronts *front.Store
	side   *sidecar.Store
	board  *task.Board
	router *routerFake
	turns  *plannerTurns
	agent  *agent.Agent
	notes  *note.Notes
	now    time.Time
	units  []health.Unit
	// restoreErr fails the reaper's putting a session back.
	restoreErr error
	states     []string
}

func newLineRig(t *testing.T) *lineRig {
	t.Helper()
	r := &lineRig{now: time.Date(2026, 11, 20, 10, 0, 0, 0, time.Local), router: &routerFake{live: map[string]time.Time{}, records: map[string]Record{}}, turns: &plannerTurns{}}
	clock := func() time.Time { return r.now }
	r.side = sidecar.Open(t.TempDir(), clock)
	r.fronts = front.New(filepath.Join(t.TempDir(), "fronts.json"), clock)
	put := func(m sidecar.Meta) {
		t.Helper()
		if err := r.side.Put(m); err != nil {
			t.Fatal(err)
		}
	}
	h := time.Hour
	put(sidecar.Meta{Key: kLive, Purpose: sidecar.PurposeTask, Title: "更新并分析", Front: "cost", Created: r.now.Add(-5 * h)})
	put(sidecar.Meta{Key: kAway, Purpose: sidecar.PurposeTask, Title: "复核", Front: "cost", Created: r.now.Add(-30 * h),
		Mark: &sidecar.Mark{State: string(task.Done), By: string(task.ByReport), At: r.now.Add(-26 * h)}, SeenAt: r.now.Add(-25 * h),
		Turn: &sidecar.Turn{Ended: r.now.Add(-26 * h)},
		Reap: &sidecar.Reap{At: r.now.Add(-24 * h), SessionID: "11111111-2222-3333-4444-555555555555", Workspace: "/w"}})
	put(sidecar.Meta{Key: kGone, Purpose: sidecar.PurposeTask, Title: "最早那次", Front: "cost", Created: r.now.Add(-90 * h), Retired: r.now.Add(-80 * h), SeenAt: r.now.Add(-70 * h)})
	put(sidecar.Meta{Key: kLoose, Purpose: sidecar.PurposeTask, Title: "修 lint", Finding: "f1", Created: r.now.Add(-2 * h)})
	if _, err := r.fronts.Apply(front.Update{ID: "cost", Name: "费用跟踪", State: strp("十月账单已出"), Sessions: []string{kYours}}); err != nil {
		t.Fatal(err)
	}
	r.router.live[kLive] = r.now.Add(-10 * time.Minute)
	r.router.live[kYours] = r.now.Add(-3 * h)
	r.router.live[kLoose] = r.now.Add(-h)
	r.units = []health.Unit{
		{ID: kLive, Kind: health.KindSession, State: health.Active, Since: r.now.Add(-10 * time.Minute)},
		{ID: kYours, Kind: health.KindSession, State: health.Waiting, Since: r.now.Add(-3 * h)},
		{ID: kLoose, Kind: health.KindSession, State: health.Idle, Since: r.now.Add(-h)},
	}
	reaper := reap.New(reap.Config{Sessions: r.side, Now: clock, Restore: func(k, _, _, _ string) error {
		if r.restoreErr != nil {
			return r.restoreErr
		}
		r.router.live[k] = r.now
		return nil
	}})
	r.board = task.New(task.Config{
		Sessions: r.side,
		Now:      clock,
		Health:   func() health.Snapshot { return health.Snapshot{At: r.now, Units: r.units} },
		Watched:  func(key string) bool { return key == kYours },
		Name:     func(key string) string { return map[string]string{kYours: "查账单"}[key] },
		Live: func() map[string]task.Live {
			return map[string]task.Live{kLive: {Running: true}}
		},
		LastActive: func(key string) (time.Time, bool) {
			at, ok := r.router.live[key]
			return at, ok
		},
		OnState: func(key string, st task.State) {
			r.states = append(r.states, key+"="+string(st))
			reaper.OnState(key, st)
		},
	})
	j, err := journal.Open(filepath.Join(t.TempDir(), "log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { j.Close() })
	// The ledger's writes from here on are journaled, as the gateway wires
	// it; the line the rig starts with was made before.
	r.fronts.SetJournal(j)
	r.notes = note.New(note.Config{Journal: j, Now: clock, Dispatched: func(key string) time.Time {
		if m, ok := r.side.Get(key); ok && m.Purpose == sidecar.PurposeTask {
			return m.Created
		}
		return time.Time{}
	}})

	lay := datadir.FromRoot(t.TempDir())
	r.agent = agent.New(agent.Config{Enabled: true, Layout: lay, Home: t.TempDir(), Sessions: plannerSessions{}})
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.agent.Start(ctx, r.turns)
	// The loop's first reconcile writes the agent's state; a test over
	// before it would find its temp directory busy at cleanup.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(lay.PlannerAgentPath()); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the Planner's agent did not start")
		}
	}

	r.h = New(r.agent, nil, nil, nil)
	r.h.SetFronts(r.fronts)
	r.h.SetTasks(r.board)
	r.h.SetNotes(r.notes)
	r.h.SetSessions(r.router)
	r.h.SetReopen(reaper.Reopen)
	r.h.now = clock
	return r
}

// ms is the rig's now less d, in unix ms.
func (r *lineRig) ms(d time.Duration) int64 { return r.now.Add(-d).UnixMilli() }

// talk asks a page of the line's conversation.
func (r *lineRig) talk(t *testing.T, query string) (talkResponse, int) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/planner/fronts/talk?"+query, nil)
	req.RemoteAddr = remote
	r.h.HandleFrontTalk(w, req)
	var resp talkResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: %v: %s", query, err, w.Body)
		}
	}
	return resp, w.Code
}

// lines is es as "kind key text".
func lines(es []TalkEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		text := ""
		switch {
		case e.Note != nil:
			text = e.Note.Text
		case e.Event != nil:
			text = e.Event.Summary
		default:
			text = e.Text
		}
		out[i] = e.Kind + " " + e.Key + " " + text
	}
	return out
}

// A line's conversation is its sessions' milestones in one, by time, each
// with its session's key and title: the session put away read from the
// record kept, the one gone only listed, the Planner's notes among them;
// the reply of the turn still running comes once the turn ends.
func TestHandleFrontTalk(t *testing.T) {
	r := newLineRig(t)
	h := time.Hour
	r.router.records[kAway] = Record{Entries: []clievent.EventEntry{
		from(ev(r.ms(28*h), clievent.KindUser, "复核十月账单"), clievent.SourcePlanner),
		ev(r.ms(28*h)+1, clievent.KindToolUse, "Bash"),
		ev(r.ms(27*h), clievent.KindText, "复核完了，没有差额"),
		ev(r.ms(27*h)+1, clievent.KindResult, ""),
	}}
	secret := ev(r.ms(4*h)+5, clievent.KindText, "十月比九月多三成")
	secret.JSONLPath = "/home/u/.claude/projects/x/agent.jsonl"
	r.router.records[kLive] = Record{Running: true, Entries: []clievent.EventEntry{
		from(ev(r.ms(5*h), clievent.KindUser, "更新十月账单并分析"), clievent.SourcePlanner),
		ev(r.ms(4*h), clievent.KindText, "先拉数据"),
		secret,
		ev(r.ms(4*h)+6, clievent.KindResult, ""),
		ev(r.ms(20*time.Minute), clievent.KindUser, "那几台还在吗"),
		ev(r.ms(10*time.Minute), clievent.KindText, "在查"),
	}}
	r.router.records[kYours] = Record{Entries: []clievent.EventEntry{
		ev(r.ms(3*h)-1, clievent.KindUser, "<local-command-stdout>Set model to X</local-command-stdout>"), // nobody's words
		ev(r.ms(3*h), clievent.KindUser, "账单在哪看"),
		ev(r.ms(3*h)+1, clievent.KindAskQuestion, "看哪个账号？"),
	}}
	r.now = r.now.Add(-2 * h)
	if _, err := r.notes.Write(kLive, "十月的增量主要来自新开的三台", "摘要"); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(2 * h)

	resp, code := r.talk(t, "id=cost")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want := []string{
		"brief " + kAway + " 复核十月账单",
		"reply " + kAway + " 复核完了，没有差额",
		"brief " + kLive + " 更新十月账单并分析",
		"reply " + kLive + " 十月比九月多三成",
		"user " + kYours + " 账单在哪看",
		"ask " + kYours + " 看哪个账号？",
		"note " + kLive + " 十月的增量主要来自新开的三台",
		"user " + kLive + " 那几台还在吗",
	}
	if got := lines(resp.Entries); !slices.Equal(got, want) {
		t.Fatalf("conversation = %q\nwant %q", got, want)
	}
	if resp.HasMore || resp.Before != 0 {
		t.Errorf("has_more %v before %d, want the whole of it", resp.HasMore, resp.Before)
	}
	// Each entry names its session; the record's host paths stay home.
	if e := resp.Entries[3]; e.Title != "更新并分析" || e.Event == nil || e.Event.JSONLPath != "" || e.Time != r.ms(4*h)+5 {
		t.Errorf("entry = %+v event %+v", e, e.Event)
	}
	if e := resp.Entries[4]; e.Title != "查账单" {
		t.Errorf("title of the user's own session = %q", e.Title)
	}
	// The mark is the slack behind now; the reply not judged yet, written
	// before it, is what the answer says to hold.
	held := r.ms(10 * time.Minute)
	if resp.Mark != r.now.Add(-talkSlack).UnixMilli() || resp.Hold != held {
		t.Errorf("mark %d hold %d, want the slack behind now and the running turn's last text (%d)", resp.Mark, resp.Hold, held)
	}
	if resp.Front.ID != "cost" || resp.Front.Name != "费用跟踪" {
		t.Errorf("front = %+v", resp.Front)
	}
	// The line's sessions, the most recently active first, each with what
	// it is doing; the one gone is listed, with no entry.
	var sess []string
	for _, s := range resp.Sessions {
		sess = append(sess, fmt.Sprintf("%s %s live=%v reopen=%v", s.Key, s.Status, s.Live, s.Reopen))
	}
	wantSess := []string{
		kLive + " running live=true reopen=false",
		kYours + " waiting live=true reopen=false",
		kAway + " idle live=false reopen=true",
		kGone + " idle live=false reopen=false",
	}
	if !slices.Equal(sess, wantSess) {
		t.Errorf("sessions = %q\nwant %q", sess, wantSess)
	}

	// The turn runs on: asked from the mark with the hold, nothing is given
	// again, and the hold stands.
	r.now = r.now.Add(time.Minute)
	still, code := r.talk(t, fmt.Sprintf("id=cost&after=%d&hold=%d", resp.Mark, resp.Hold))
	if code != http.StatusOK || len(still.Entries) != 0 || still.Hold != held || still.Mark != r.now.Add(-talkSlack).UnixMilli() {
		t.Fatalf("turn still running: %q hold %d mark %d (status %d)", lines(still.Entries), still.Hold, still.Mark, code)
	}

	// The turn ends with nothing more said: its last text is the turn's
	// reply, at the time it was written — before the mark, and given for
	// the hold brought back. The session put away a day ago is not read.
	r.now = r.now.Add(time.Minute)
	r.router.reads = nil
	rec := r.router.records[kLive]
	rec.Running = false
	rec.Entries = append(rec.Entries, ev(r.now.Add(-10*time.Second).UnixMilli(), clievent.KindResult, ""))
	r.router.records[kLive] = rec
	news, code := r.talk(t, fmt.Sprintf("id=cost&after=%d&hold=%d", still.Mark, still.Hold))
	if got := lines(news.Entries); code != http.StatusOK || !slices.Equal(got, []string{"reply " + kLive + " 在查"}) || news.Entries[0].Time != held {
		t.Fatalf("news = %q (status %d)", got, code)
	}
	if news.Sessions != nil {
		t.Errorf("news carry the line's sessions: %+v", news.Sessions)
	}
	if news.Mark != r.now.Add(-talkSlack).UnixMilli() || news.HasMore || news.Hold != 0 {
		t.Errorf("after the news: mark %d more %v hold %d, want the slack behind now and nothing held", news.Mark, news.HasMore, news.Hold)
	}
	if slices.ContainsFunc(r.router.reads, func(s string) bool { return strings.HasPrefix(s, kAway) }) {
		t.Errorf("reads for the news = %q, want the session put away left alone", r.router.reads)
	}
	if !slices.Contains(r.router.reads, fmt.Sprintf("%s %d %d", kLive, held, talkDepth)) {
		t.Errorf("reads for the news = %q, want the live one read from the reply held", r.router.reads)
	}
	// From the new mark the reply is not given again; nothing new leaves
	// the mark no further back than the one asked with.
	if again, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d", news.Mark)); len(again.Entries) != 0 || again.Mark != news.Mark {
		t.Errorf("asked again: %q mark %d", lines(again.Entries), again.Mark)
	}
	again, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d", r.now.UnixMilli()))
	if len(again.Entries) != 0 || again.Mark != r.now.UnixMilli() {
		t.Errorf("nothing new: %q mark %d", lines(again.Entries), again.Mark)
	}

	// Pages go back from the latest by the cursor, and joined are the
	// conversation once over.
	var all []string
	for q, n := "id=cost&limit=3", 0; ; n++ {
		p, code := r.talk(t, q)
		if code != http.StatusOK || n > 10 {
			t.Fatalf("page %d: status %d", n, code)
		}
		all = append(lines(p.Entries), all...)
		if !p.HasMore {
			break
		}
		if p.Before == 0 || (n > 0 && p.Mark != 0) {
			t.Fatalf("page %d: before %d mark %d", n, p.Before, p.Mark)
		}
		q = fmt.Sprintf("id=cost&limit=3&before=%d", p.Before)
	}
	if !slices.Equal(all, append(slices.Clone(want), "reply "+kLive+" 在查")) {
		t.Errorf("pages joined = %q", all)
	}

	for q, status := range map[string]int{
		"id=nope":                http.StatusNotFound,
		"id=Bad%20ID":            http.StatusBadRequest,
		"":                       http.StatusBadRequest,
		"id=cost&before=x":       http.StatusBadRequest,
		"id=cost&after=-1":       http.StatusBadRequest,
		"id=cost&after=0":        http.StatusBadRequest,
		"id=cost&after=5&hold=x": http.StatusBadRequest,
		"id=cost&limit=0":        http.StatusBadRequest,
		"id=cost&limit=99999":    http.StatusOK,
	} {
		if _, code := r.talk(t, q); code != status {
			t.Errorf("?%s: status %d, want %d", q, code, status)
		}
	}
	w := httptest.NewRecorder()
	New(nil, nil, nil, nil).HandleFrontTalk(w, httptest.NewRequest("GET", "/api/planner/fronts/talk?id=cost", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("no ledger: status %d", w.Code)
	}
}

// A turn's last text so far sits far behind while another session of the
// line fills page after page of news: the marks move on past it, and when
// the turn ends with nothing more said the reply still comes, once, for the
// hold the caller brings back.
func TestHandleFrontTalkHeldReply(t *testing.T) {
	r := newLineRig(t)
	start := r.now
	r.router.records[kLive] = Record{Running: true, Entries: []clievent.EventEntry{
		from(ev(start.Add(-time.Hour).UnixMilli(), clievent.KindUser, "更新十月账单并分析"), clievent.SourcePlanner),
		ev(start.Add(-50*time.Minute).UnixMilli(), clievent.KindText, "数据拉好了，在跑对比"),
		ev(start.Add(-49*time.Minute).UnixMilli(), clievent.KindToolUse, "Bash"),
	}}
	first, code := r.talk(t, "id=cost")
	if code != http.StatusOK || first.Hold != start.Add(-50*time.Minute).UnixMilli() {
		t.Fatalf("first read: status %d hold %d", code, first.Hold)
	}

	// Eight things said in the other session, a minute apart.
	var said []clievent.EventEntry
	for i := range 8 {
		said = append(said, ev(start.Add(time.Duration(i+1)*time.Minute).UnixMilli(), clievent.KindUser, fmt.Sprintf("第 %d 句", i+1)))
	}
	r.router.records[kYours] = Record{Entries: said}
	r.now = start.Add(10 * time.Minute)

	got := map[string]int{}
	mark, hold := first.Mark, first.Hold
	for n := 0; ; n++ {
		if n == 2 {
			// The turn ends here, between two asks, with no closing text.
			rec := r.router.records[kLive]
			rec.Running = false
			rec.Entries = append(rec.Entries, ev(r.now.Add(-time.Minute).UnixMilli(), clievent.KindResult, ""))
			r.router.records[kLive] = rec
		}
		p, code := r.talk(t, fmt.Sprintf("id=cost&limit=3&after=%d&hold=%d", mark, hold))
		if code != http.StatusOK || n > 10 {
			t.Fatalf("ask %d: status %d", n, code)
		}
		if p.Mark <= mark && p.HasMore {
			t.Fatalf("ask %d: mark %d did not move on from %d", n, p.Mark, mark)
		}
		for _, e := range p.Entries {
			got[e.Kind+" "+e.Event.Summary]++
		}
		mark, hold = p.Mark, p.Hold
		if !p.HasMore && n >= 2 {
			break
		}
	}
	if n := got["reply 数据拉好了，在跑对比"]; n == 0 {
		t.Errorf("the reply of the turn that ended never came: %v", got)
	}
	for i := range 8 {
		if got[fmt.Sprintf("user 第 %d 句", i+1)] == 0 {
			t.Errorf("news miss 第 %d 句: %v", i+1, got)
		}
	}
	if mark != r.now.Add(-talkSlack).UnixMilli() || hold != 0 {
		t.Errorf("at the end: mark %d hold %d, want the slack behind now and nothing held", mark, hold)
	}
	// Once past the turn's end, the reply is not given again.
	if p, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d&hold=%d", mark, hold)); len(p.Entries) != 0 {
		t.Errorf("asked again: %q", lines(p.Entries))
	}
}

// A long record is read in part; a page that comes up short reads it
// deeper, so what it holds further back is not lost, and nothing from
// before where a record read in part starts is given out of order.
func TestHandleFrontTalkReadsDeeper(t *testing.T) {
	r := newLineRig(t)
	base := r.ms(10 * time.Hour)
	// One early exchange, then a long run of tool calls, then the end.
	es := turn(base, "开头的交代")
	for i := range int64(600) {
		es = append(es, ev(base+1000+i, clievent.KindToolUse, "Bash"))
	}
	es = append(es, turn(base+5000, "收尾")...)
	r.router.records[kLive] = Record{Entries: es}
	r.router.records[kYours] = Record{Entries: turn(base+500, "中间插的一句")}

	resp, code := r.talk(t, "id=cost")
	want := []string{
		"user " + kLive + " 开头的交代", "reply " + kLive + " 好：开头的交代",
		"user " + kYours + " 中间插的一句", "reply " + kYours + " 好：中间插的一句",
		"user " + kLive + " 收尾", "reply " + kLive + " 好：收尾",
	}
	if got := lines(resp.Entries); code != http.StatusOK || !slices.Equal(got, want) || resp.HasMore {
		t.Fatalf("conversation = %q more %v\nwant %q", got, resp.HasMore, want)
	}
	if !slices.Contains(r.router.reads, fmt.Sprintf("%s 0 %d", kLive, talkDepth)) || !slices.Contains(r.router.reads, fmt.Sprintf("%s 0 %d", kLive, 4*talkDepth)) {
		t.Errorf("reads = %q, want the long record read deeper", r.router.reads)
	}

	// A page already full above where the long record's part starts is
	// given as it is, with the cursor to go on from: no deeper read.
	r.router.reads = nil
	p, _ := r.talk(t, "id=cost&limit=2")
	if got := lines(p.Entries); !slices.Equal(got, want[4:]) || !p.HasMore || p.Before == 0 {
		t.Fatalf("latest two = %q more %v before %d", got, p.HasMore, p.Before)
	}
	if slices.Contains(r.router.reads, fmt.Sprintf("%s 0 %d", kLive, 4*talkDepth)) {
		t.Errorf("reads = %q, want no deeper read for a full page", r.router.reads)
	}
	p, _ = r.talk(t, fmt.Sprintf("id=cost&limit=2&before=%d", p.Before))
	if got := lines(p.Entries); !slices.Equal(got, want[2:4]) || !p.HasMore {
		t.Fatalf("the page before = %q more %v", got, p.HasMore)
	}

	// A record longer than the deepest read: the conversation ends where
	// that read does, saying no more.
	for i := range int64(talkDepthMax) {
		es = append(es, ev(base+6000+i, clievent.KindToolUse, "Bash"))
	}
	r.router.records[kLive] = Record{Entries: append(es, turn(base+20000, "最后")...)}
	resp, _ = r.talk(t, "id=cost")
	if got := lines(resp.Entries); !slices.Equal(got, append(slices.Clone(want[2:4]), "user "+kLive+" 最后", "reply "+kLive+" 好：最后")) || resp.HasMore {
		t.Errorf("past the deepest read = %q more %v", got, resp.HasMore)
	}
}

// The ledger lists each line with its sessions and what they are doing, as
// the 任务 list says it, and the sessions on no line.
func TestHandleFrontsMembers(t *testing.T) {
	r := newLineRig(t)
	w := httptest.NewRecorder()
	r.h.HandleFronts(w, frontReq("GET", "", remote, nil))
	var got frontsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(got.Fronts) != 1 || got.Fronts[0].ID != "cost" || !slices.Equal(got.Fronts[0].Sessions, []string{kYours}) {
		t.Fatalf("fronts = %+v", got.Fronts)
	}
	var members []string
	for _, s := range got.Fronts[0].Members {
		members = append(members, fmt.Sprintf("%s %s %s %s", s.Key, s.Title, s.Status, s.Task))
	}
	want := []string{
		kLive + " 更新并分析 running doing",
		kYours + " 查账单 waiting waiting",
		kAway + " 复核 idle done",
		kGone + " 最早那次 idle done",
	}
	if !slices.Equal(members, want) {
		t.Errorf("members = %q\nwant %q", members, want)
	}
	// What the 任务 list says of each is what the line says.
	for _, tk := range r.board.List() {
		for _, s := range got.Fronts[0].Members {
			if s.Key == tk.ID && s.Task != tk.State {
				t.Errorf("%s: the line says %s, the list %s", s.Key, s.Task, tk.State)
			}
		}
	}
	if len(got.Loose) != 1 || got.Loose[0].Key != kLoose || got.Loose[0].Finding != "f1" || got.Loose[0].Title != "修 lint" || !got.Loose[0].Live {
		t.Errorf("loose = %+v, want the dispatched session on no line", got.Loose)
	}
	// The line over, its sessions still listed by 任务 are loose.
	if _, err := r.fronts.Apply(front.Update{ID: "cost", Close: true}); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	r.h.HandleFronts(w, frontReq("GET", "", remote, nil))
	got = frontsResponse{}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	var loose []string
	for _, s := range got.Loose {
		loose = append(loose, s.Key)
	}
	slices.Sort(loose)
	if len(got.Fronts) != 0 || !slices.Equal(loose, []string{kYours, kLive, kLoose}) {
		t.Errorf("after the line ended: fronts %+v loose %q", got.Fronts, loose)
	}
}

// rigClock is the inbox's clock over the rig's.
type rigClock struct{ r *lineRig }

func (c rigClock) Now() time.Time    { return c.r.now }
func (rigClock) Mono() time.Duration { return 0 }

// The Planner's questions about a line stand in its conversation (D151), at
// the time each was asked, as the inbox holds them: open with its answers,
// or closed with the one picked. Another line's, and a question about no
// line, are not the line's. One the reader has open comes again with the
// news once it was answered, though it was asked before the mark.
func TestHandleFrontTalkQuestions(t *testing.T) {
	r := newLineRig(t)
	inbox := notify.New(notify.Config{Clock: rigClock{r}, System: func(string, string) error { return nil }})
	inbox.HandleDecisions("ask", func(notify.Item, notify.Action) error { return nil })
	r.h.SetInbox(inbox)
	ask := func(source, title string) notify.Item {
		t.Helper()
		it, opened := inbox.Add(notify.Item{Kind: notify.KindQuestion, Unit: sessionkey.PlannerMainKey, Title: title, Why: "退掉每月省 40%", Source: source,
			Decision: &notify.Decision{Handler: "ask", Actions: []notify.Action{"退掉", "先不动"}}})
		if !opened {
			t.Fatalf("%s not opened", title)
		}
		return it
	}
	h := time.Hour
	r.router.records[kLive] = Record{Entries: []clievent.EventEntry{
		{Type: "user", Time: r.ms(3 * h), Summary: "查一下账单", UUID: "u1"},
		{Type: "text", Time: r.ms(3*h - time.Minute), Summary: "多出 3 台实例", UUID: "t1"},
		{Type: "result", Time: r.ms(3*h - 2*time.Minute)},
	}}
	now := r.now
	r.now = now.Add(-2 * h)
	card := ask(front.AskSource("cost"), "多出的 3 台实例退不退？")
	ask(front.AskSource("trip"), "航班改不改签？")
	ask("ask:r1", "今天发版吗？")
	r.now = now

	resp, code := r.talk(t, "id=cost")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want := []string{"user " + kLive + " 查一下账单", "reply " + kLive + " 多出 3 台实例", "question  "}
	if got := lines(resp.Entries); !slices.Equal(got, want) {
		t.Fatalf("entries = %q, want %q", got, want)
	}
	q := resp.Entries[2]
	if q.Item == nil || q.Item.ID != card.ID || q.Item.State != notify.StateOpen || q.Time != card.Created.UnixMilli() ||
		!slices.Equal(q.Item.Decision.Actions, []notify.Action{"退掉", "先不动"}) || q.Item.Why != "退掉每月省 40%" {
		t.Errorf("question entry = %+v, want the open card at the time it was asked", q)
	}

	// Nothing new: the open question, asked before the mark, is not given again.
	if news, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d", resp.Mark)); len(news.Entries) != 0 {
		t.Fatalf("news with nothing changed = %q", lines(news.Entries))
	}
	// Answered since the mark: it comes again, closed, with what was picked.
	r.now = now.Add(time.Minute)
	if err := inbox.Decide(card.ID, "退掉"); err != nil {
		t.Fatal(err)
	}
	r.now = now.Add(2 * time.Minute)
	news, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d", resp.Mark))
	if len(news.Entries) != 1 || news.Entries[0].Kind != TalkQuestion || news.Entries[0].Item.ID != card.ID ||
		news.Entries[0].Item.State != notify.StateClosed || news.Entries[0].Item.Decision.Answer != "退掉" {
		t.Fatalf("news after the answer = %+v, want the card closed with its answer", news.Entries)
	}
	// And not once more from the mark after that.
	r.now = now.Add(3 * time.Minute)
	if again, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d", news.Mark)); len(again.Entries) != 0 {
		t.Errorf("news from the later mark = %q, want none", lines(again.Entries))
	}
	// A fresh read shows it as it stands.
	fresh, _ := r.talk(t, "id=cost")
	if n := len(fresh.Entries); n != 3 || fresh.Entries[2].Item.Decision.Answer != "退掉" {
		t.Errorf("a fresh read = %+v", fresh.Entries)
	}
}

// A line's question the user settled by speaking is cleared from "要你处理"
// (notify.Settle, D153), and the line's conversation is where it stays: the
// news brings it closed, and a fresh read shows it, with what was asked and
// why it closed.
func TestHandleFrontTalkKeepsSettledQuestion(t *testing.T) {
	r := newLineRig(t)
	inbox := notify.New(notify.Config{Clock: rigClock{r}, System: func(string, string) error { return nil }})
	r.h.SetInbox(inbox)
	now := r.now
	r.now = now.Add(-time.Hour)
	card, _ := inbox.Add(notify.Item{Kind: notify.KindQuestion, Unit: sessionkey.PlannerMainKey, Title: "多出的 3 台实例退不退？", Source: front.AskSource("cost"),
		Decision: &notify.Decision{Handler: "ask", Actions: []notify.Action{"退掉", "先不动"}}})
	r.now = now
	resp, _ := r.talk(t, "id=cost")

	r.now = now.Add(time.Minute)
	if err := inbox.Settle(card.ID, "你已在对话里说了"); err != nil {
		t.Fatal(err)
	}
	if _, closed := inbox.List(10); len(closed) != 1 || !closed[0].Quiet {
		t.Fatalf("the inbox's closed list = %+v, want the card marked quiet", closed)
	}
	r.now = now.Add(2 * time.Minute)
	kept := func(what string, entries []TalkEntry) {
		t.Helper()
		var qs []TalkEntry
		for _, e := range entries {
			if e.Kind == TalkQuestion {
				qs = append(qs, e)
			}
		}
		if len(qs) != 1 || qs[0].Item.ID != card.ID || qs[0].Item.State != notify.StateClosed ||
			qs[0].Item.Title != "多出的 3 台实例退不退？" || qs[0].Item.ClosedWhy != "你已在对话里说了" {
			t.Errorf("%s = %+v, want the question closed, saying why", what, qs)
		}
	}
	news, _ := r.talk(t, fmt.Sprintf("id=cost&after=%d", resp.Mark))
	kept("the news", news.Entries)
	fresh, _ := r.talk(t, "id=cost")
	kept("a fresh read", fresh.Entries)
}
