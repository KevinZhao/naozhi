package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/planner/sidecar"
	"github.com/naozhi/naozhi/internal/planner/task"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/sessionkey"
)

// frontPutAway is the record kept of the sessions put away, by key.
type frontPutAway map[string][]clievent.EventEntry

func (p frontPutAway) Events(_ context.Context, key string, _ int64, limit int) ([]clievent.EventEntry, bool, bool) {
	es, ok := p[key]
	if !ok {
		return nil, false, false
	}
	more := len(es) > limit
	if more {
		es = es[len(es)-limit:]
	}
	return es, more, true
}

// TestFrontDeliverPlain: what the user says to a line of work reaches the
// session as the words it is. A session send resets on a bare /new and
// takes /urgent as a command; the same texts through Deliver are a turn's
// text, no reset and no priority, and are the user's own (no source).
func TestFrontDeliverPlain(t *testing.T) {
	h := newParityHarness(t, parityOpts{})
	h.session(parityKey, false)
	fs := frontSessions{s: h.srv}

	// The session send's own handling, which Deliver must not have.
	if got := h.httpSend(t, "/new"); got != "reset" {
		t.Fatalf("session send of /new = %q, want reset (the behaviour Deliver leaves out)", got)
	}
	// The reset dropped the injected session; the line's send finds none.
	if err := fs.Reach(parityKey); err == nil {
		t.Fatal("the session is still in the router after /new")
	}
	turns := h.session(parityKey, false)

	for _, text := range []string{"/new", "/clear", "/urgent 现在就看", "/urgent", "/tmp/a.txt 还在吗"} {
		w := httptest.NewRecorder()
		status, ok := fs.Deliver(w, httptest.NewRequest(http.MethodPost, "/api/planner/fronts/send", nil), parityKey, text, nil, "")
		if !ok || status != "accepted" {
			t.Fatalf("Deliver(%q) = %q %v: %d %s", text, status, ok, w.Code, w.Body)
		}
		c := turns.turn(t, text, okTurn("好"))
		if c.Text != text || c.Priority != "" || c.Source != "" {
			t.Errorf("Deliver(%q) reached the session as %+v, want the text as it is, the user's own", text, c)
		}
		h.waitEngineIdle()
		if err := fs.Reach(parityKey); err != nil {
			t.Fatalf("after Deliver(%q) the session is gone: %v", text, err)
		}
	}
	turns.noMoreTurns(t)
}

// TestFrontDeliverNeverCreates: a key the router does not hold is refused
// before anything is sent — a send to it would start an ordinary session
// under the key, without the context the line was worked in — and so are
// the keys no user message goes to.
func TestFrontDeliverNeverCreates(t *testing.T) {
	h := newParityHarness(t, parityOpts{})
	fs := frontSessions{s: h.srv}
	for _, key := range []string{"dashboard:direct:gone:general", "task:0a1b2c3d4e5f", "planner:main", "cron:nightly"} {
		w := httptest.NewRecorder()
		status, ok := fs.Deliver(w, httptest.NewRequest(http.MethodPost, "/api/planner/fronts/send", nil), key, "接着做", nil, "")
		var body struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &body)
		if ok || status != "" || w.Code != http.StatusConflict || body.Error != errFrontGone {
			t.Errorf("Deliver to %s = %q %v: %d %s, want a 409", key, status, ok, w.Code, w.Body)
		}
		if h.router.SessionFor(key) != nil {
			t.Errorf("Deliver to %s created a session", key)
		}
	}
	h.waitEngineIdle()
	// An upload named with a refused message is not consumed: the refusal
	// comes before the take.
	w := httptest.NewRecorder()
	if _, ok := fs.Deliver(w, httptest.NewRequest(http.MethodPost, "/api/planner/fronts/send", nil), "dashboard:direct:gone:general", "x", []string{"0123456789abcdef0123456789abcdef"}, ""); ok || strings.Contains(w.Body.String(), "files_consumed") {
		t.Errorf("refused before the take, yet: %d %s", w.Code, w.Body)
	}
}

// TestFrontRecord: a line's session is read from the router while it is
// there (its latest entries, or the ones from a time on, and whether a turn
// runs), and from the record kept once it was put away; a key with neither
// has nothing to read.
func TestFrontRecord(t *testing.T) {
	h := newParityHarness(t, parityOpts{})
	turns := h.session(parityKey, false)
	log := turns.proc.EventLog
	for i, e := range []clievent.EventEntry{
		{Type: clievent.KindUser, Summary: "查账单"},
		{Type: clievent.KindText, Summary: "查完了"},
		{Type: clievent.KindResult},
		{Type: clievent.KindUser, Summary: "再查九月"},
	} {
		e.Time = int64(1000 * (i + 1))
		log.Append(e)
	}
	const away = "task:0a1b2c3d4e5f"
	fs := frontSessions{s: h.srv, putAway: frontPutAway{away: {
		{Time: 100, Type: clievent.KindUser, Summary: "复核", Source: clievent.SourcePlanner},
		{Time: 200, Type: clievent.KindText, Summary: "复核完了"},
		{Time: 300, Type: clievent.KindResult},
	}}}
	ctx := context.Background()
	texts := func(es []clievent.EventEntry) string {
		var out []string
		for _, e := range es {
			out = append(out, e.Type+":"+e.Summary)
		}
		return strings.Join(out, " ")
	}

	rec, ok := fs.Record(ctx, parityKey, 0, 3)
	if !ok || texts(rec.Entries) != "text:查完了 result: user:再查九月" || !rec.More || rec.Running {
		t.Errorf("latest 3 of the live session = %q more %v running %v ok %v", texts(rec.Entries), rec.More, rec.Running, ok)
	}
	if rec, ok := fs.Record(ctx, parityKey, 0, 10); !ok || len(rec.Entries) != 4 || rec.More {
		t.Errorf("the whole live record = %q more %v", texts(rec.Entries), rec.More)
	}
	// From a time on, that time's own entry included.
	if rec, ok := fs.Record(ctx, parityKey, 3000, 10); !ok || texts(rec.Entries) != "result: user:再查九月" {
		t.Errorf("the live record from 3000 = %q ok %v", texts(rec.Entries), ok)
	}

	rec, ok = fs.Record(ctx, away, 0, 2)
	if !ok || texts(rec.Entries) != "text:复核完了 result:" || !rec.More || rec.Running {
		t.Errorf("latest 2 of the record put away = %q more %v ok %v", texts(rec.Entries), rec.More, ok)
	}
	if rec, ok := fs.Record(ctx, away, 200, 10); !ok || texts(rec.Entries) != "text:复核完了 result:" || rec.More {
		t.Errorf("the record put away from 200 = %q more %v ok %v", texts(rec.Entries), rec.More, ok)
	}
	if _, ok := fs.Record(ctx, "task:ffffffffffff", 0, 10); ok {
		t.Error("a key with no session and no record was read")
	}
	if _, ok := (frontSessions{s: h.srv}).Record(ctx, away, 0, 10); ok {
		t.Error("a session put away was read with no records wired")
	}
}

// TestFrontActivityBehindAuth: what was done for a line of work is read
// through the page's auth like the rest of the ledger. Through the real mux
// an anonymous request, or one with another token, is refused by the auth
// link; one with the token reaches the handler (which, with no ledger wired
// here, has no such line).
func TestFrontActivityBehindAuth(t *testing.T) {
	t.Parallel()
	const token = "front-activity-token"
	srv := NewWithOptions(ServerOptions{Addr: ":0", Router: session.NewRouter(session.RouterConfig{}), Backend: "claude", DashboardToken: token})
	t.Cleanup(srv.appCancel)
	get := func(bearer string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "http://naozhi.example/api/planner/fronts/activity?id=cost", nil)
		req.Host = "naozhi.example"
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		srv.mux.ServeHTTP(w, req)
		return w
	}
	if w := get(""); w.Code != http.StatusUnauthorized || !strings.Contains(w.Body.String(), "unauthorized") {
		t.Errorf("anonymous: %d %s, want the auth link's 401", w.Code, w.Body)
	}
	if w := get("not-the-token"); w.Code != http.StatusUnauthorized {
		t.Errorf("a wrong token: %d, want 401", w.Code)
	}
	if w := get(token); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "no ledger") {
		t.Errorf("with the token: %d %s, want the handler's answer", w.Code, w.Body)
	}
}

// frontPageWS is the Planner page's connection: subscribed to the Planner's
// conversation alone, whatever session it shows.
func (h *parityHarness) frontPageWS() *parityWS {
	c := &wsClient{hub: h.srv.hub, send: make(chan []byte, 256), done: make(chan struct{})}
	registerSub(h.srv.hub, c, sessionkey.PlannerMainKey)
	return &parityWS{h: h, c: c}
}

// TestFrontDeliverFailureIsTold: a message taken and then failed is told to
// the Planner's page by its send_id, though the page follows planner:main
// only.
func TestFrontDeliverFailureIsTold(t *testing.T) {
	h := newParityHarness(t, parityOpts{})
	turns := h.session(parityKey, false)
	page := h.frontPageWS()
	w := httptest.NewRecorder()
	if status, ok := (frontSessions{s: h.srv}).Deliver(w, httptest.NewRequest(http.MethodPost, "/api/planner/fronts/send", nil), parityKey, "接着做", nil, "s1"); !ok || status != "accepted" {
		t.Fatalf("Deliver = %q %v: %d %s", status, ok, w.Code, w.Body)
	}
	turns.turn(t, "turn", parityOutcome{Err: errParityBoom})
	h.waitEngineIdle()
	if errs := page.framesOfType("send_error"); len(errs) != 1 || errs[0].SendID != "s1" || errs[0].Key != parityKey || errs[0].Error == "" {
		t.Fatalf("send_error frames %+v, want one naming s1", errs)
	}
}

// TestFrontDeliverOverLink: no frame of this node reaches a primary's page,
// so a message made there is refused when its session cannot start, and a
// turn that fails is written in the session's record.
func TestFrontDeliverOverLink(t *testing.T) {
	call := func(t *testing.T, h *parityHarness, text string) (string, *httptest.ResponseRecorder) {
		t.Helper()
		var status string
		h.srv.nodeAPI = http.NewServeMux()
		h.srv.nodeAPI.HandleFunc("POST /api/planner/fronts/send", func(w http.ResponseWriter, r *http.Request) {
			status, _ = frontSessions{s: h.srv}.Deliver(w, r, parityKey, text, nil, "")
		})
		w := httptest.NewRecorder()
		h.srv.NodePlanner().API.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/planner/fronts/send", nil))
		return status, w
	}
	t.Run("session does not start", func(t *testing.T) {
		h := newParityHarness(t, parityOpts{agents: map[string]session.AgentOpts{"general": {Model: "not a model"}}})
		turns := h.session(parityKey, false)
		if status, w := call(t, h, "接着做"); status != "" || w.Code != http.StatusForbidden {
			t.Fatalf("answer %q %d %s, want a refusal", status, w.Code, w.Body)
		}
		h.waitEngineIdle()
		turns.noMoreTurns(t)
	})
	t.Run("turn fails", func(t *testing.T) {
		h := newParityHarness(t, parityOpts{})
		turns := h.session(parityKey, false)
		if status, w := call(t, h, "接着做"); status != "accepted" {
			t.Fatalf("answer %q %d %s", status, w.Code, w.Body)
		}
		turns.turn(t, "turn", parityOutcome{Err: errParityBoom})
		h.waitEngineIdle()
		if got, want := h.systemEvents(parityKey), relayFailPrefix+asyncErrorMessage(errParityBoom); len(got) != 1 || got[0] != want {
			t.Fatalf("system events = %q, want [%q]", got, want)
		}
	})
}

// TestSendSetsDoneTaskBackToDoing: the user's own message to a dispatched
// session whose task is marked done, sent from its own view or by a
// primary, puts the task back in progress once it is taken; a refused one
// and the gateway's own messages leave the mark.
func TestSendSetsDoneTaskBackToDoing(t *testing.T) {
	const key = "task:0a1b2c3d4e5f"
	for _, tc := range []struct {
		name string
		send func(t *testing.T, h *parityHarness)
		turn bool
		want task.State
	}{
		{"HTTP", func(t *testing.T, h *parityHarness) {
			req := httptest.NewRequest(http.MethodPost, "/api/sessions/send", strings.NewReader(`{"key":"`+key+`","text":"还差一步"}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			if h.hs.sendH.handleSend(w, req); w.Code != http.StatusAccepted {
				t.Fatalf("send: %d %s", w.Code, w.Body)
			}
		}, true, task.Doing},
		{"WebSocket", func(t *testing.T, h *parityHarness) {
			ws := h.ws()
			ws.sendTo(key, "m1", "还差一步")
			if got := ws.ack(t, "m1"); got != "accepted" {
				t.Fatalf("ack = %q", got)
			}
		}, true, task.Doing},
		{"relayed", func(t *testing.T, h *parityHarness) {
			if _, err := h.srv.SubmitRelayed(context.Background(), node.SendRequest{Key: key, Text: "还差一步"}); err != nil {
				t.Fatal(err)
			}
		}, true, task.Doing},
		{"custody", func(t *testing.T, h *parityHarness) {
			if err := h.srv.SubmitCustody(key, "继续", "network", 1); err != nil {
				t.Fatal(err)
			}
		}, true, task.Done},
		{"refused", func(t *testing.T, h *parityHarness) {
			h.engine().drain()
			ws := h.ws()
			ws.sendTo(key, "m1", "还差一步")
			if got := ws.ack(t, "m1"); got != "busy" {
				t.Fatalf("ack = %q", got)
			}
		}, false, task.Done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newParityHarness(t, parityOpts{})
			side := sidecar.Open(t.TempDir(), time.Now)
			if err := side.Put(sidecar.Meta{Key: key, Purpose: sidecar.PurposeTask, Title: "查账单", Created: time.Now()}); err != nil {
				t.Fatal(err)
			}
			board := task.New(task.Config{Sessions: side, Now: time.Now})
			if err := board.Set(key, task.Done, task.ByReport, "会话汇报完成"); err != nil {
				t.Fatal(err)
			}
			h.engine().tasks = board
			turns := h.session(key, false)
			tc.send(t, h)
			if tc.turn {
				turns.turn(t, "turn", okTurn("好"))
			}
			h.waitEngineIdle()
			if m, _ := side.Get(key); m.Mark == nil || task.State(m.Mark.State) != tc.want {
				t.Errorf("mark = %+v, want %s", m.Mark, tc.want)
			}
		})
	}
}
