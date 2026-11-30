package planner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/planner/promise"
	"github.com/naozhi/naozhi/internal/planner/task"
)

func strp(s string) *string { return &s }

func frontsHandler(t *testing.T) (*Handler, *front.Store) {
	t.Helper()
	s := front.New(filepath.Join(t.TempDir(), "fronts.json"), nil)
	if _, err := s.Apply(front.Update{ID: "net-move", Name: "网络迁移", State: strp("方案被否"), Waiting: strp("客户")}); err != nil {
		t.Fatal(err)
	}
	h := New(nil, nil, nil, nil)
	h.SetFronts(s)
	return h, s
}

// req is a request as it reaches the listener from remote, with hdr set.
func frontReq(method, body, remote string, hdr map[string]string) *http.Request {
	r := httptest.NewRequest(method, "/api/planner/fronts", strings.NewReader(body))
	r.RemoteAddr = remote
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	return r
}

// callers are the ways a request past the page's auth reaches the Planner
// page's routes: this machine's own page, a page on another machine, one
// behind a proxy, and a primary's page through the node's `api` RPC (which
// carries no RemoteAddr). All are the user's alike (D153).
var callers = []struct {
	name, remote string
	hdr          map[string]string
}{
	{"loopback", "127.0.0.1:50000", nil},
	{"another machine", "192.168.1.20:50000", nil},
	{"through a proxy on this machine", "127.0.0.1:50000", map[string]string{"X-Forwarded-For": "1.2.3.4"}},
	{"a node's api call", "", nil},
}

// The ledger lists to any caller past the page's auth, and says it may be
// edited wherever there is one (D153).
func TestHandleFronts(t *testing.T) {
	h, _ := frontsHandler(t)
	for _, tc := range callers {
		w := httptest.NewRecorder()
		h.HandleFronts(w, frontReq("GET", "", tc.remote, tc.hdr))
		var got frontsResponse
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		if len(got.Fronts) != 1 || got.Fronts[0].ID != "net-move" || !got.Writable {
			t.Errorf("%s: %+v", tc.name, got)
		}
	}
	w := httptest.NewRecorder()
	New(nil, nil, nil, nil).HandleFronts(w, frontReq("GET", "", "127.0.0.1:1", nil))
	if got := strings.TrimSpace(w.Body.String()); got != `{"fronts":[],"items":[],"loose":[],"writable":false}` {
		t.Errorf("no ledger: %s", got)
	}
}

// An edit is taken from any caller past the page's auth, changes the fields
// it names, and never makes a line: the page edits what it lists.
func TestHandleFrontEdit(t *testing.T) {
	const local = "127.0.0.1:50000"
	for _, tc := range callers {
		h, s := frontsHandler(t)
		w := httptest.NewRecorder()
		h.HandleFrontEdit(w, frontReq("POST", `{"id":"net-move","state":"路线图已改"}`, tc.remote, tc.hdr))
		if open := s.Open(); w.Code != http.StatusOK || len(open) != 1 || open[0].State != "路线图已改" {
			t.Errorf("%s: edit %d %s, ledger %+v", tc.name, w.Code, w.Body, open)
		}
		w = httptest.NewRecorder()
		h.HandleFrontEdit(w, frontReq("POST", `{"id":"net-move","close":true}`, tc.remote, tc.hdr))
		if w.Code != http.StatusOK || len(s.Open()) != 0 {
			t.Errorf("%s: close %d %s, open %+v", tc.name, w.Code, w.Body, s.Open())
		}
	}
	for _, tc := range []struct {
		name, body, remote string
		hdr                map[string]string
		code               int
	}{
		{"unknown line", `{"id":"nope","name":"新的"}`, local, nil, http.StatusNotFound},
		{"bad id", `{"id":"Net Move"}`, local, nil, http.StatusBadRequest},
		{"unknown field", `{"id":"net-move","sessions":["k"]}`, local, nil, http.StatusBadRequest},
		{"not JSON", `close it`, local, nil, http.StatusBadRequest},
	} {
		h, s := frontsHandler(t)
		w := httptest.NewRecorder()
		h.HandleFrontEdit(w, frontReq("POST", tc.body, tc.remote, tc.hdr))
		if w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
		if open := s.Open(); len(open) != 1 || open[0].State != "方案被否" {
			t.Errorf("%s: the ledger changed: %+v", tc.name, open)
		}
	}

	h, s := frontsHandler(t)
	w := httptest.NewRecorder()
	h.HandleFrontEdit(w, frontReq("POST", `{"id":"net-move","state":"路线图已改","waiting":""}`, local, nil))
	var got front.Front
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("edit: %d %s", w.Code, w.Body)
	}
	if got.State != "路线图已改" || got.Waiting != "" || got.Name != "网络迁移" {
		t.Errorf("edited = %+v", got)
	}
	w = httptest.NewRecorder()
	h.HandleFrontEdit(w, frontReq("POST", `{"id":"net-move","close":true}`, local, nil))
	if w.Code != http.StatusOK || len(s.Open()) != 0 {
		t.Errorf("close: %d, open %+v", w.Code, s.Open())
	}
}

// The Planner page of a node works as the node's own (D153): each of the
// page's ledger routes is this package's, behind the page's auth with the
// rest, and among the routes a primary's `api` call reaches. The scout's
// run, which no page starts, is not.
func TestLedgerRoutesAreNodeRoutes(t *testing.T) {
	var got []string
	for _, r := range New(nil, nil, nil, nil).Routes() {
		got = append(got, r.Pattern)
	}
	for _, r := range []string{
		"GET /api/planner/fronts", "POST /api/planner/fronts",
		"GET /api/planner/fronts/talk", "POST /api/planner/fronts/send", "GET /api/planner/fronts/activity",
		"POST /api/planner/patrol/run", "POST /api/planner/patrol/decide",
	} {
		if !node.IsAPIRoute(r) {
			t.Errorf("%s is not forwarded to nodes", r)
		}
		if !slices.Contains(got, r) {
			t.Errorf("%s is not among the package's routes", r)
		}
	}
	if node.IsAPIRoute("POST /api/scout/run") {
		t.Error("POST /api/scout/run is forwarded to nodes")
	}
}

// The open items list with the line each shows under, to any caller past
// the page's auth (§15.23, D143).
func TestHandleFrontItems(t *testing.T) {
	h, s := frontsHandler(t)
	w := httptest.NewRecorder()
	h.HandleFronts(w, frontReq("GET", "", "127.0.0.1:50000", nil))
	if !strings.Contains(w.Body.String(), `"items":[]`) {
		t.Fatalf("with no item: %s", w.Body)
	}
	if _, _, err := s.AddItem(front.Item{Text: "迁完剩下的调用点", Workspace: "ws_ab12cd34", Front: "net-move", Source: "task:9f3c2a71d0", From: front.FromReport}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddItem(front.Item{Text: "没归线的", Workspace: "ws_ab12cd34", Source: "https://github.com/owner/repo/pull/12", From: front.FromPlanner}); err != nil {
		t.Fatal(err)
	}
	w = httptest.NewRecorder()
	h.HandleFronts(w, frontReq("GET", "", "192.168.1.20:50000", nil))
	var got frontsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(got.Items) != 2 || got.Items[0].Front != "net-move" || got.Items[0].From != front.FromReport || got.Items[0].Source != "task:9f3c2a71d0" ||
		got.Items[1].Front != "" || got.Items[1].Workspace != "ws_ab12cd34" || !got.Writable {
		t.Errorf("items = %+v, writable %v", got.Items, got.Writable)
	}
}

// The user adds an open item and strikes one from any page past its auth,
// one thing a request; an added one is the user's, a struck one is closed
// by the user and off the list.
func TestHandleFrontItemEdit(t *testing.T) {
	const local = "127.0.0.1:50000"
	const add = `{"item":{"text":"给 README 补上安装步骤","workspace":"ws_ab12cd34","front":"net-move"}}`
	seed := func(s *front.Store) string {
		t.Helper()
		it, _, err := s.AddItem(front.Item{Text: "迁完剩下的调用点", Source: "task:9f3c2a71d0", From: front.FromReport})
		if err != nil {
			t.Fatal(err)
		}
		return it.ID
	}
	for _, tc := range []struct {
		name, body, remote string
		hdr                map[string]string
		code               int
	}{
		{"add and strike", `{"item":{"text":"x"},"item_done":"ID"}`, local, nil, http.StatusBadRequest},
		{"add and edit a line", `{"id":"net-move","state":"s","item":{"text":"x"}}`, local, nil, http.StatusBadRequest},
		{"strike and close a line", `{"id":"net-move","close":true,"item_done":"ID"}`, local, nil, http.StatusBadRequest},
		{"no text", `{"item":{"text":" "}}`, local, nil, http.StatusBadRequest},
		{"long text", `{"item":{"text":"` + strings.Repeat("字", front.ItemRunes+1) + `"}}`, local, nil, http.StatusBadRequest},
		{"a workspace's name", `{"item":{"text":"x","workspace":"repo"}}`, local, nil, http.StatusBadRequest},
		{"unknown line", `{"item":{"text":"x","front":"nope"}}`, local, nil, http.StatusNotFound},
		{"unknown item field", `{"item":{"text":"x","source":"task:1"}}`, local, nil, http.StatusBadRequest},
		{"unknown item", `{"item_done":"i0000000"}`, local, nil, http.StatusNotFound},
	} {
		h, s := frontsHandler(t)
		id := seed(s)
		w := httptest.NewRecorder()
		h.HandleFrontEdit(w, frontReq("POST", strings.ReplaceAll(tc.body, "ID", id), tc.remote, tc.hdr))
		if w.Code != tc.code {
			t.Errorf("%s: %d %s, want %d", tc.name, w.Code, w.Body, tc.code)
		}
		if items := s.Items(); len(items) != 1 || items[0].ID != id {
			t.Errorf("%s: the items changed: %+v", tc.name, items)
		}
		if open := s.Open(); len(open) != 1 || open[0].State != "方案被否" {
			t.Errorf("%s: the ledger changed: %+v", tc.name, open)
		}
	}

	for _, tc := range callers {
		h, s := frontsHandler(t)
		id := seed(s)
		w := httptest.NewRecorder()
		h.HandleFrontEdit(w, frontReq("POST", add, tc.remote, tc.hdr))
		if items := s.Items(); w.Code != http.StatusOK || len(items) != 2 || items[1].From != front.FromUser {
			t.Errorf("%s: add %d %s, items %+v", tc.name, w.Code, w.Body, items)
		}
		w = httptest.NewRecorder()
		h.HandleFrontEdit(w, frontReq("POST", `{"item_done":"`+id+`"}`, tc.remote, tc.hdr))
		if items := s.Items(); w.Code != http.StatusOK || len(items) != 1 || items[0].ID == id {
			t.Errorf("%s: strike %d %s, items %+v", tc.name, w.Code, w.Body, items)
		}
	}

	h, s := frontsHandler(t)
	id := seed(s)
	w := httptest.NewRecorder()
	h.HandleFrontEdit(w, frontReq("POST", add, local, nil))
	var got front.Item
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("add: %d %s", w.Code, w.Body)
	}
	if !front.ItemID(got.ID) || got.Text != "给 README 补上安装步骤" || got.From != front.FromUser || got.Front != "net-move" || got.Workspace != "ws_ab12cd34" {
		t.Errorf("added = %+v", got)
	}
	// One under no line and no workspace.
	w = httptest.NewRecorder()
	h.HandleFrontEdit(w, frontReq("POST", `{"item":{"text":"没归线的"}}`, local, nil))
	if w.Code != http.StatusOK || len(s.Items()) != 3 {
		t.Fatalf("add a loose one: %d %s", w.Code, w.Body)
	}

	w = httptest.NewRecorder()
	h.HandleFrontEdit(w, frontReq("POST", `{"item_done":"`+id+`"}`, local, nil))
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("strike: %d %s", w.Code, w.Body)
	}
	if got.ID != id || got.ClosedBy != front.ByUser || got.Closed.IsZero() {
		t.Errorf("struck = %+v", got)
	}
	if items := s.Items(); len(items) != 2 || items[0].ID == id || items[1].ID == id {
		t.Errorf("after the strike: %+v", items)
	}
	// Struck twice (two tabs) is struck.
	w = httptest.NewRecorder()
	h.HandleFrontEdit(w, frontReq("POST", `{"item_done":"`+id+`"}`, local, nil))
	if w.Code != http.StatusOK {
		t.Errorf("strike again: %d %s", w.Code, w.Body)
	}
}

// Each line lists the promises under it (§15.24: the user's to-dos, and
// what the Planner took on, that belong to that line of work), as the 任务
// list rows them. One under no line, or under a line that is over, is under
// none: the 任务 list shows those.
func TestHandleFrontsTodos(t *testing.T) {
	s := front.New(filepath.Join(t.TempDir(), "fronts.json"), nil)
	for _, u := range []front.Update{{ID: "cost", Name: "费用跟踪"}, {ID: "trip", Name: "出差"}, {ID: "old", Name: "旧事"}, {ID: "old", Close: true}} {
		if _, err := s.Apply(u); err != nil {
			t.Fatal(err)
		}
	}
	h := New(nil, nil, nil, nil)
	h.SetFronts(s)
	proms := promise.New(promise.Config{})
	var ids []string
	for _, p := range []promise.Promise{
		{Text: "发报价单（会议「周会」）", Source: promise.SourceUser, CloseWhen: "你做完这件事", Front: "cost"},
		{Text: "盯着报价的回复", CloseWhen: "对方回复了", Front: "cost"},
		{Text: "订机票", Source: promise.SourceUser},
		{Text: "收尾", Source: promise.SourceUser, Front: "old"},
	} {
		p, err := proms.Add(p)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
	}
	h.SetTasks(task.New(task.Config{Promises: proms}))

	w := httptest.NewRecorder()
	h.HandleFronts(w, frontReq("GET", "", "127.0.0.1:50000", nil))
	var got struct {
		Fronts []struct {
			ID    string `json:"id"`
			Todos []struct {
				ID        string `json:"id"`
				Kind      string `json:"kind"`
				Title     string `json:"title"`
				State     string `json:"state"`
				Mine      bool   `json:"mine"`
				CloseWhen string `json:"close_when"`
			} `json:"todos"`
		} `json:"fronts"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	by := map[string][]string{}
	for _, f := range got.Fronts {
		by[f.ID] = []string{}
		for _, td := range f.Todos {
			if td.Kind != "promise" || td.State != "doing" {
				t.Errorf("todo %+v, want an open promise's row", td)
			}
			mine := ""
			if td.Mine {
				mine = "|mine"
			}
			by[f.ID] = append(by[f.ID], td.ID+mine)
		}
	}
	if len(by) != 2 || len(by["trip"]) != 0 || len(by["cost"]) != 2 {
		t.Fatalf("todos by line = %v, want the two of cost and none of trip", by)
	}
	for _, want := range []string{ids[0] + "|mine", ids[1]} {
		found := false
		for _, g := range by["cost"] {
			found = found || g == want
		}
		if !found {
			t.Errorf("line cost's todos = %v, lack %s", by["cost"], want)
		}
	}
	// A line with none still answers a list, for the page to read.
	if !strings.Contains(w.Body.String(), `"todos":[]`) {
		t.Errorf("a line with no promise under it has no list: %s", w.Body)
	}
}
