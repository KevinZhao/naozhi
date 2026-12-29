package planner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// sendAnswer is what POST /api/planner/fronts/send answers.
type sendAnswer struct {
	Status        string `json:"status"`
	Route         string `json:"route"`
	Key           string `json:"key"`
	Error         string `json:"error"`
	FilesConsumed bool   `json:"files_consumed"`
}

// say posts body to the line's send as it reaches the listener from addr.
func (r *lineRig) say(t *testing.T, addr string, hdr map[string]string, body any) (sendAnswer, int) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest("POST", "/api/planner/fronts/send", strings.NewReader(string(raw)))
	req.RemoteAddr = addr
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.h.HandleFrontSend(w, req)
	var a sendAnswer
	_ = json.Unmarshal(w.Body.Bytes(), &a)
	return a, w.Code
}

func (r *lineRig) mark(t *testing.T, key string) *sidecar.Mark {
	t.Helper()
	m, _ := r.side.Get(key)
	return m.Mark
}

func (r *lineRig) reap(t *testing.T, key string) *sidecar.Reap {
	t.Helper()
	m, _ := r.side.Get(key)
	return m.Reap
}

// What the user says to a line goes to its most recently active session in
// the router, as the words they are, with no turn of the Planner's.
func TestFrontSendToLiveSession(t *testing.T) {
	r := newLineRig(t)
	a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "/new 那几台还在吗", "file_ids": []string{"f1", "f2"}})
	if code != http.StatusAccepted || a.Route != routeSent || a.Key != kLive || a.Status != "queued" {
		t.Fatalf("answer %d %+v, want it sent to the latest session", code, a)
	}
	if !slices.Equal(r.router.delivered, []string{kLive + " /new 那几台还在吗 f1,f2"}) {
		t.Errorf("delivered = %q, want the text as it was said, with its files", r.router.delivered)
	}
	if texts, _, _ := r.turns.sent(); len(texts) != 0 {
		t.Errorf("the Planner got a turn: %q", texts)
	}
	if r.mark(t, kLive) != nil || len(r.states) != 0 {
		t.Errorf("a task in progress was marked: %+v, states %q", r.mark(t, kLive), r.states)
	}

	// The latest one out of the router: the next one in it takes the
	// words, here the session the user opened that the line keeps.
	delete(r.router.live, kLive)
	a, code = r.say(t, local, nil, map[string]any{"id": "cost", "text": "接着说"})
	if code != http.StatusAccepted || a.Route != routeSent || a.Key != kYours {
		t.Fatalf("answer %d %+v, want the next session in the router", code, a)
	}

	// A refusal of the send is the answer, as the send wrote it.
	r.router.refuse = true
	a, code = r.say(t, local, nil, map[string]any{"id": "cost", "text": "再说一句"})
	if code != http.StatusForbidden || a.Error != "发送失败" || !a.FilesConsumed || a.Route != "" {
		t.Errorf("refused send: %d %+v", code, a)
	}
}

// send_id goes to the session send as it is, by line or by session; one that
// is no ID is refused before anything is sent.
func TestFrontSendNamesTheSend(t *testing.T) {
	r := newLineRig(t)
	for _, body := range []map[string]any{{"id": "cost", "text": "接着做", "send_id": "s0a1b"}, {"key": kLive, "text": "接着做", "send_id": "s0a1b"}, {"id": "cost", "text": "接着做"}} {
		if a, code := r.say(t, local, nil, body); code != http.StatusAccepted {
			t.Fatalf("%v: %d %+v", body, code, a)
		}
	}
	if !slices.Equal(r.router.sendIDs, []string{"s0a1b", "s0a1b", ""}) {
		t.Errorf("send ids = %q", r.router.sendIDs)
	}
	for _, id := range []string{"a b", "a\nb", strings.Repeat("a", 200)} {
		if a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "接着做", "send_id": id}); code != http.StatusBadRequest || a.Error != "invalid send_id" {
			t.Errorf("send_id %q: %d %+v, want 400", id, code, a)
		}
	}
	if len(r.router.sendIDs) != 3 {
		t.Errorf("a refused message was sent: %q", r.router.delivered)
	}
}

// A session marked done that the user speaks to is in progress again, as
// theirs.
func TestFrontSendSetsDoneBackToDoing(t *testing.T) {
	r := newLineRig(t)
	if err := r.board.Set(kLive, task.Done, task.ByReport, "会话汇报完成"); err != nil {
		t.Fatal(err)
	}
	r.states = nil
	a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "还差一步"})
	if code != http.StatusAccepted || a.Route != routeSent || a.Key != kLive {
		t.Fatalf("answer %d %+v", code, a)
	}
	if mk := r.mark(t, kLive); mk == nil || task.State(mk.State) != task.Doing || task.By(mk.By) != task.ByUser || mk.Why != task.SpokenWhy {
		t.Fatalf("mark = %+v, want 进行中 as the user's", mk)
	}
	if !slices.Equal(r.states, []string{kLive + "=doing"}) {
		t.Errorf("states = %q", r.states)
	}
	for _, tk := range r.board.List() {
		if tk.ID == kLive && tk.State != task.Doing {
			t.Errorf("task = %s, want 进行中", tk.State)
		}
	}

	// A send the session did not take leaves the task as it was: done, by
	// whoever marked it.
	if err := r.board.Set(kLive, task.Done, task.ByPlanner, "它汇报做完了"); err != nil {
		t.Fatal(err)
	}
	r.states, r.router.refuse = nil, true
	if a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "还差一步", "file_ids": []string{"gone"}}); code != http.StatusForbidden || a.Route != "" {
		t.Fatalf("refused send: %d %+v", code, a)
	}
	if mk := r.mark(t, kLive); mk == nil || task.State(mk.State) != task.Done || task.By(mk.By) != task.ByPlanner || len(r.states) != 0 {
		t.Errorf("after a refused send: mark %+v, states %q, want the task left done", mk, r.states)
	}
}

// With no session of the line in the router, the latest one put away is
// reopened and takes the words; its task, marked done, is in progress
// again.
func TestFrontSendReopensPutAway(t *testing.T) {
	r := newLineRig(t)
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "再核一遍九月的"})
	if code != http.StatusAccepted || a.Route != routeReopened || a.Key != kAway {
		t.Fatalf("answer %d %+v, want the session put away reopened", code, a)
	}
	if _, live := r.router.live[kAway]; !live || r.reap(t, kAway) != nil {
		t.Errorf("after reopening: in the router %v, record %+v", live, r.reap(t, kAway))
	}
	if !slices.Equal(r.router.delivered, []string{kAway + " 再核一遍九月的"}) {
		t.Errorf("delivered = %q", r.router.delivered)
	}
	if mk := r.mark(t, kAway); mk == nil || task.State(mk.State) != task.Doing || task.By(mk.By) != task.ByUser {
		t.Errorf("mark = %+v, want 进行中 as the user's", mk)
	}
	if texts, _, _ := r.turns.sent(); len(texts) != 0 {
		t.Errorf("the Planner got a turn: %q", texts)
	}
}

// Two messages said to a line one after the other go to the same session:
// the second read the line's sessions while the first was reopening the one
// put away, and finds it back in the router rather than going on to an
// earlier session.
func TestFrontSendReopenedMeanwhile(t *testing.T) {
	r := newLineRig(t)
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	const kOlder = "task:eeeeeeeeeeee"
	if err := r.side.Put(sidecar.Meta{Key: kOlder, Purpose: sidecar.PurposeTask, Title: "九月那次", Front: "cost", Created: r.now.Add(-60 * time.Hour),
		Mark: &sidecar.Mark{State: string(task.Done), By: string(task.ByReport), At: r.now.Add(-50 * time.Hour)},
		Turn: &sidecar.Turn{Ended: r.now.Add(-50 * time.Hour)},
		Reap: &sidecar.Reap{At: r.now.Add(-48 * time.Hour), SessionID: "99999999-2222-3333-4444-555555555555", Workspace: "/w"}}); err != nil {
		t.Fatal(err)
	}
	reopen := r.h.reopen
	var asked []string
	r.h.SetReopen(func(ctx context.Context, key string) error {
		asked = append(asked, key)
		if key == kAway {
			// The message before this one gets there first.
			if err := reopen(ctx, key); err != nil {
				t.Fatal(err)
			}
		}
		return reopen(ctx, key)
	})
	a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "还有一句"})
	if code != http.StatusAccepted || a.Route != routeSent || a.Key != kAway {
		t.Fatalf("answer %d %+v, want it sent to the session reopened meanwhile", code, a)
	}
	if !slices.Equal(asked, []string{kAway}) || r.reap(t, kOlder) == nil {
		t.Errorf("reopenings asked = %q, record of the earlier session %+v: want the earlier one left put away", asked, r.reap(t, kOlder))
	}
	if !slices.Equal(r.router.delivered, []string{kAway + " 还有一句"}) {
		t.Errorf("delivered = %q", r.router.delivered)
	}
	if texts, _, _ := r.turns.sent(); len(texts) != 0 {
		t.Errorf("the Planner got a turn: %q", texts)
	}
}

// A reopening checks the session's worktrees out again: it is not cut short
// when the page that asked gives up waiting.
func TestFrontSendReopenOutlivesRequest(t *testing.T) {
	r := newLineRig(t)
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	reopen := r.h.reopen
	ended := errors.New("not asked")
	r.h.SetReopen(func(ctx context.Context, key string) error {
		ended = ctx.Err()
		return reopen(ctx, key)
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest("POST", "/api/planner/fronts/send", strings.NewReader(`{"id":"cost","text":"再核一遍"}`)).WithContext(ctx)
	req.RemoteAddr = local
	w := httptest.NewRecorder()
	r.h.HandleFrontSend(w, req)
	if w.Code != http.StatusAccepted || ended != nil {
		t.Errorf("status %d, the reopening's context ended with %v: want it to outlive the request", w.Code, ended)
	}
}

// A session whose reopening fails keeps its record, and with no other
// session to take them the words go to the Planner with the line named: the
// user's own message, their words alone recorded.
func TestFrontSendHandsToPlanner(t *testing.T) {
	r := newLineRig(t)
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	r.restoreErr = errors.New("这个会话已在别的 key 下打开")
	a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "/clear 这件事接着做，先出十一月的"})
	if code != http.StatusAccepted || a.Route != routeHanded || a.Key != sessionkey.PlannerMainKey || a.Status != "accepted" {
		t.Fatalf("answer %d %+v, want it handed to the Planner", code, a)
	}
	if rp := r.reap(t, kAway); rp == nil || rp.SessionID == "" {
		t.Errorf("record of the session put away = %+v, want it kept after the reopening failed", rp)
	}
	if mk := r.mark(t, kAway); mk == nil || task.State(mk.State) != task.Done {
		t.Errorf("mark = %+v, want the task left done", mk)
	}
	if len(r.router.delivered) != 0 {
		t.Errorf("delivered = %q, want nothing sent to a session", r.router.delivered)
	}
	texts, srcs, said := r.turns.sent()
	if len(texts) != 1 || srcs[0] != agent.SourceUser {
		t.Fatalf("Planner turns = %q from %q, want one of the user's", texts, srcs)
	}
	if !strings.HasPrefix(texts[0], `<naozhi-front-ref>{"id":"cost","name":"费用跟踪"}</naozhi-front-ref>`+"\n<naozhi-snapshot") ||
		!strings.HasSuffix(texts[0], "\n\n/clear 这件事接着做，先出十一月的") {
		t.Errorf("Planner turn = %q", texts[0])
	}
	if !slices.Equal(said, []string{"/clear 这件事接着做，先出十一月的"}) {
		t.Errorf("words recorded = %q, want the user's own", said)
	}

	// A line with no session at all is handed over as well; one that is
	// over still takes the user's words (the Planner reopens it).
	if _, err := r.fronts.Apply(front.Update{ID: "trip", Name: "出差"}); err != nil {
		t.Fatal(err)
	}
	if a, code := r.say(t, local, nil, map[string]any{"id": "trip", "text": "订周四的票"}); code != http.StatusAccepted || a.Route != routeHanded {
		t.Errorf("a line with no session: %d %+v", code, a)
	}
	if _, err := r.fronts.Apply(front.Update{ID: "trip", Close: true}); err != nil {
		t.Fatal(err)
	}
	if a, code := r.say(t, local, nil, map[string]any{"id": "trip", "text": "改到周五"}); code != http.StatusAccepted || a.Route != routeHanded {
		t.Errorf("a line that is over: %d %+v", code, a)
	}

	// The Planner stopped: refused, nothing sent anywhere.
	if err := r.agent.SetStopped(true); err != nil {
		t.Fatal(err)
	}
	a, code = r.say(t, local, nil, map[string]any{"id": "cost", "text": "还在吗"})
	if code != http.StatusConflict || a.Error != agent.ErrStopped.Error() {
		t.Errorf("stopped Planner: %d %+v", code, a)
	}
	if texts, _, _ := r.turns.sent(); len(texts) != 3 {
		t.Errorf("Planner turns = %d, want the three before the stop", len(texts))
	}
	// And with no Planner at all.
	r.h.agent = nil
	if a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "还在吗"}); code != http.StatusConflict || a.Error != agent.ErrOff.Error() {
		t.Errorf("no Planner: %d %+v", code, a)
	}
}

// With a key the words go to that session: one the Planner dispatched or
// one the user opened that the gateway observes, reopened first when put
// away. There is no line to hand over, so a session out of reach is
// refused, and so is any other key.
func TestFrontSendToKey(t *testing.T) {
	r := newLineRig(t)
	a, code := r.say(t, local, nil, map[string]any{"key": kYours, "text": "看主账号"})
	if code != http.StatusAccepted || a.Route != routeSent || a.Key != kYours {
		t.Fatalf("to the user's own session: %d %+v", code, a)
	}
	// On no line: reached all the same.
	if a, code := r.say(t, local, nil, map[string]any{"key": kLoose, "text": "先别合并"}); code != http.StatusAccepted || a.Key != kLoose {
		t.Errorf("to a session on no line: %d %+v", code, a)
	}
	if a, code := r.say(t, local, nil, map[string]any{"key": kAway, "text": "再看一眼"}); code != http.StatusAccepted || a.Route != routeReopened || a.Key != kAway {
		t.Errorf("to a session put away: %d %+v", code, a)
	}
	if !slices.Equal(r.router.delivered, []string{kYours + " 看主账号", kLoose + " 先别合并", kAway + " 再看一眼"}) {
		t.Errorf("delivered = %q", r.router.delivered)
	}
	r.router.delivered = nil
	for name, tc := range map[string]struct {
		key    string
		status int
	}{
		"gone, no record":       {kGone, http.StatusConflict},
		"not observed":          {kOther, http.StatusNotFound},
		"never dispatched":      {"task:000000000000", http.StatusNotFound},
		"the Planner's own":     {sessionkey.PlannerMainKey, http.StatusNotFound},
		"a cron run":            {"cron:nightly", http.StatusNotFound},
		"no session key at all": {"bad\x00key", http.StatusBadRequest},
	} {
		if a, code := r.say(t, local, nil, map[string]any{"key": tc.key, "text": "x"}); code != tc.status || a.Route != "" {
			t.Errorf("%s: %d %+v, want %d", name, code, a, tc.status)
		}
	}
	if texts, _, _ := r.turns.sent(); len(r.router.delivered) != 0 || len(texts) != 0 {
		t.Errorf("a refused key reached a session or the Planner: %q, %q", r.router.delivered, texts)
	}
}

// What is said to a line, or by key to one of the page's sessions, is taken
// from any page past its auth, like the ledger's edit (D153): this
// machine's own, one on another machine or behind a proxy, a primary's
// through the node's `api` RPC.
func TestFrontSendFromAnyPage(t *testing.T) {
	for _, tc := range callers {
		r := newLineRig(t)
		if a, code := r.say(t, tc.remote, tc.hdr, map[string]any{"id": "cost", "text": "看主账号"}); code != http.StatusAccepted || a.Route != routeSent || a.Key != kLive {
			t.Errorf("%s, to the line: %d %+v", tc.name, code, a)
		}
		if a, code := r.say(t, tc.remote, tc.hdr, map[string]any{"key": kYours, "text": "先别合并"}); code != http.StatusAccepted || a.Route != routeSent || a.Key != kYours {
			t.Errorf("%s, to a session: %d %+v", tc.name, code, a)
		}
		if !slices.Equal(r.router.delivered, []string{kLive + " 看主账号", kYours + " 先别合并"}) {
			t.Errorf("%s: delivered = %q", tc.name, r.router.delivered)
		}
	}
}

// A malformed message is refused before anything is touched.
func TestFrontSendRefusals(t *testing.T) {
	r := newLineRig(t)
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	for name, body := range map[string]any{
		"neither id nor key": map[string]any{"text": "x"},
		"both id and key":    map[string]any{"id": "cost", "key": kLive, "text": "x"},
		"no words":           map[string]any{"id": "cost", "text": "  "},
		"not a line's id":    map[string]any{"id": "Bad ID", "text": "x"},
		"too long":           map[string]any{"id": "cost", "text": strings.Repeat("长", maxFrontText/3+1)},
		"not JSON":           "x",
	} {
		if a, code := r.say(t, local, nil, body); code != http.StatusBadRequest || a.Route != "" {
			t.Errorf("%s: %d %+v, want 400", name, code, a)
		}
	}
	if a, code := r.say(t, local, nil, map[string]any{"id": "nope", "text": "x"}); code != http.StatusNotFound {
		t.Errorf("unknown line: %d %+v", code, a)
	}
	// Nothing was reopened, sent or handed over by any of them.
	texts, _, _ := r.turns.sent()
	if len(r.router.delivered) != 0 || len(texts) != 0 || r.reap(t, kAway) == nil || len(r.states) != 0 {
		t.Errorf("a refused message did something: delivered %q, Planner %q, record %+v, states %q", r.router.delivered, texts, r.reap(t, kAway), r.states)
	}

	// Nothing wired: a line's words still reach the Planner's refusal, a
	// key is refused.
	bare := New(nil, nil, nil, nil)
	bare.SetFronts(r.fronts)
	for body, status := range map[string]int{`{"id":"cost","text":"x"}`: http.StatusConflict, `{"key":"` + kLive + `","text":"x"}`: http.StatusNotFound} {
		req := httptest.NewRequest("POST", "/api/planner/fronts/send", strings.NewReader(body))
		req.RemoteAddr = local
		w := httptest.NewRecorder()
		bare.HandleFrontSend(w, req)
		if w.Code != status {
			t.Errorf("nothing wired, %s: %d %s, want %d", body, w.Code, w.Body, status)
		}
	}
}
