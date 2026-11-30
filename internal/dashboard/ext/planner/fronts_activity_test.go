package planner

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/note"
)

// errTest fails the reopening of the session put away, so that no session
// of the line takes a message.
var errTest = errors.New("这个会话已在别的 key 下打开")

// activity asks what was done for a line, as a page on another machine
// does: the read is the ledger's, not held to loopback.
func (r *lineRig) activity(t *testing.T, query string) (activityResponse, int) {
	t.Helper()
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/api/planner/fronts/activity?"+query, nil)
	req.RemoteAddr = remote
	r.h.HandleFrontActivity(w, req)
	var resp activityResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: %v: %s", query, err, w.Body)
		}
	}
	return resp, w.Code
}

// acts is es as "kind text [| why] [@title]".
func acts(es []activityEntry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		l := string(e.Kind) + " " + e.Text
		if e.Why != "" {
			l += " | " + e.Why
		}
		if e.Key != "" {
			l += " @" + e.Title
		}
		out[i] = l
	}
	return out
}

// What was done for a line is what the journal holds of its sessions and of
// the line itself, the latest first, each session named as the user reads
// it: the Planner's notes, the ledger's writes (the user's own edit, an item
// filed), the sessions dispatched, and the user's words handed to the
// Planner. What was done on a session of no line, or for another line, is
// not among it.
func TestHandleFrontActivity(t *testing.T) {
	r := newLineRig(t)
	edit := func(body string) {
		t.Helper()
		w := httptest.NewRecorder()
		r.h.HandleFrontEdit(w, frontReq("POST", body, local, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("edit %s: %d %s", body, w.Code, w.Body)
		}
	}
	step := func() { r.now = r.now.Add(time.Minute) }

	if _, err := r.notes.Write(kLive, "十月的增量主要来自新开的三台", "摘要"); err != nil {
		t.Fatal(err)
	}
	// A note on a session of no line, and another line's own writes.
	if _, err := r.notes.Write(kLoose, "lint 修好了", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := r.fronts.Apply(front.Update{ID: "trip", Name: "出差"}); err != nil {
		t.Fatal(err)
	}
	step()
	edit(`{"id":"cost","next":"比价"}`)
	step()
	edit(`{"item":{"text":"复核金额","front":"cost"}}`)
	step()
	// No session takes a message: the words go to the Planner, and stay
	// with the line.
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	r.restoreErr = errTest
	if a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "那几台还在吗"}); code != http.StatusAccepted || a.Route != routeHanded {
		t.Fatalf("say: %d %+v", code, a)
	}
	step()

	resp, code := r.activity(t, "id=cost")
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	want := []string{
		"handed 这件事没有能接着聊的会话，你的话交给了 Planner 续派 | 那几台还在吗",
		"ledger 记一条未了：复核金额（你）",
		"ledger 你更新台账：下一步：比价",
		"note 十月的增量主要来自新开的三台 | 摘要 @更新并分析",
		"dispatch Planner 派出了这个会话 @更新并分析",
		"dispatch Planner 派出了这个会话 @复核",
		"dispatch Planner 派出了这个会话 @最早那次",
	}
	if got := acts(resp.Activity); !slices.Equal(got, want) {
		t.Fatalf("activity =\n  %s\nwant\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
	for i := 1; i < len(resp.Activity); i++ {
		if resp.Activity[i].Time.After(resp.Activity[i-1].Time) {
			t.Errorf("entry %d is later than the one before it: not the latest first", i)
		}
	}
	if a := resp.Activity[3]; a.Key != kLive || a.Kind != note.ActNote || a.ID == "" {
		t.Errorf("the note's entry = %+v", a)
	}

	// The other line has its own, and a line that is over still answers.
	if resp, code := r.activity(t, "id=trip"); code != http.StatusOK || !slices.Equal(acts(resp.Activity), []string{"ledger 建了这件事「出差」"}) {
		t.Errorf("the other line: %d %q", code, acts(resp.Activity))
	}
	edit(`{"id":"trip","close":true}`)
	if resp, code := r.activity(t, "id=trip"); code != http.StatusOK || len(resp.Activity) != 2 || resp.Activity[0].Text != "你结束了这件事" {
		t.Errorf("a line that is over: %d %q", code, acts(resp.Activity))
	}

	// Refusals: no such line, an ID that is none.
	if _, code := r.activity(t, "id=nope"); code != http.StatusNotFound {
		t.Errorf("an unknown line: %d, want 404", code)
	}
	for _, q := range []string{"", "id=", "id=Cost%20X", "id=../x"} {
		if _, code := r.activity(t, q); code != http.StatusBadRequest {
			t.Errorf("%q: %d, want 400", q, code)
		}
	}

	// With nothing wired the route still answers: no ledger is no line,
	// and a ledger with no journal behind it lists nothing.
	w := httptest.NewRecorder()
	New(nil, nil, nil, nil).HandleFrontActivity(w, httptest.NewRequest("GET", "/api/planner/fronts/activity?id=cost", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("no ledger: %d %s", w.Code, w.Body)
	}
	bare := New(nil, nil, nil, nil)
	bare.SetFronts(r.fronts)
	w = httptest.NewRecorder()
	bare.HandleFrontActivity(w, httptest.NewRequest("GET", "/api/planner/fronts/activity?id=cost", nil))
	if got := strings.TrimSpace(w.Body.String()); w.Code != http.StatusOK || got != `{"activity":[]}` {
		t.Errorf("no journal: %d %s", w.Code, got)
	}
}

// What was done for a line stays on the machine that keeps the ledger: a
// reverse node's `api` calls do not reach the route, and it is one of this
// package's, behind the page's auth with the rest.
func TestFrontActivityNotANodeRoute(t *testing.T) {
	const route = "GET /api/planner/fronts/activity"
	if node.IsAPIRoute(route) {
		t.Errorf("%s is forwarded to nodes", route)
	}
	var got []string
	for _, r := range New(nil, nil, nil, nil).Routes() {
		got = append(got, r.Pattern)
	}
	if !slices.Contains(got, route) {
		t.Errorf("%s is not among the package's routes", route)
	}
}

// The words handed to the Planner stay in the line's conversation: a page
// that reads it afresh, and one that asks for the news, both get them, as
// an entry of no session.
func TestFrontTalkKeepsHandedWords(t *testing.T) {
	r := newLineRig(t)
	delete(r.router.live, kLive)
	delete(r.router.live, kYours)
	r.restoreErr = errTest
	first, _ := r.talk(t, "id=cost")
	if slices.ContainsFunc(first.Entries, func(e TalkEntry) bool { return e.Kind == TalkHanded }) {
		t.Fatalf("words handed over before any were said: %q", lines(first.Entries))
	}
	r.now = r.now.Add(time.Minute)
	said := r.now
	if a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "这件事接着做，先出十一月的"}); code != http.StatusAccepted || a.Route != routeHanded {
		t.Fatalf("say: %d %+v", code, a)
	}
	r.now = r.now.Add(time.Minute)

	// The news from the mark the first read gave.
	news, code := r.talk(t, fmt.Sprintf("id=cost&after=%d", first.Mark))
	if code != http.StatusOK || len(news.Entries) != 1 {
		t.Fatalf("news: %d %q", code, lines(news.Entries))
	}
	if e := news.Entries[0]; e.Kind != TalkHanded || e.Key != "" || e.Text != "这件事接着做，先出十一月的" || e.Time != said.UnixMilli() || e.Event != nil || e.Note != nil {
		t.Errorf("the entry = %+v", e)
	}
	// A fresh read (the page reloaded) has it too, last.
	again, _ := r.talk(t, "id=cost")
	if n := len(again.Entries); n == 0 || again.Entries[n-1].Kind != TalkHanded || again.Entries[n-1].Text != "这件事接着做，先出十一月的" {
		t.Errorf("a fresh read = %q, want the words last", lines(again.Entries))
	}
	// Words sent to a session are that session's record's, not journaled.
	r.router.live[kLive] = r.now
	if a, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "送进会话的话"}); code != http.StatusAccepted || a.Route != routeSent {
		t.Fatalf("say to a live session: %d %+v", code, a)
	}
	later, _ := r.talk(t, "id=cost")
	if n := len(slices.DeleteFunc(slices.Clone(later.Entries), func(e TalkEntry) bool { return e.Kind != TalkHanded })); n != 1 {
		t.Errorf("handed entries = %d, want the one", n)
	}
	// Two weeks on, past what a session keeps of its side notes, the words
	// are still the line's conversation.
	r.now = r.now.Add(14 * 24 * time.Hour)
	old, _ := r.talk(t, "id=cost")
	if !slices.ContainsFunc(old.Entries, func(e TalkEntry) bool {
		return e.Kind == TalkHanded && e.Text == "这件事接着做，先出十一月的"
	}) {
		t.Errorf("two weeks on = %q, want the words handed over still", lines(old.Entries))
	}
	// A refusal hands nothing over, and keeps nothing.
	if err := r.agent.SetStopped(true); err != nil {
		t.Fatal(err)
	}
	delete(r.router.live, kLive)
	if _, code := r.say(t, local, nil, map[string]any{"id": "cost", "text": "没送出去的话"}); code != http.StatusConflict {
		t.Fatalf("a stopped Planner: %d", code)
	}
	last, _ := r.talk(t, "id=cost")
	if slices.ContainsFunc(last.Entries, func(e TalkEntry) bool { return e.Text == "没送出去的话" }) {
		t.Errorf("words that were refused are in the conversation: %q", lines(last.Entries))
	}
}
