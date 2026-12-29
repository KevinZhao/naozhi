package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/node"
)

// apiNode is a node answering `api` calls; it records the last one and how
// long it was given.
type apiNode struct {
	fakeCapNode
	status string
	got    node.APIRequest
	given  time.Duration
	res    node.APIResponse
	err    error
}

func (n *apiNode) Status() string { return n.status }
func (n *apiNode) CallAPI(ctx context.Context, req node.APIRequest) (node.APIResponse, error) {
	n.got = req
	if d, ok := ctx.Deadline(); ok {
		n.given = time.Until(d)
	}
	return n.res, n.err
}

func remoteAPIMux(nc node.Conn) *http.ServeMux {
	s := &Server{nodes: newNodeRegistry(map[string]node.Conn{"pc": nc})}
	mux := http.NewServeMux()
	for _, m := range []string{"GET", "POST", "PUT", "DELETE"} {
		mux.HandleFunc(m+" /api/remote/{node}/{path...}", s.handleRemoteAPI)
	}
	return mux
}

func TestHandleRemoteAPI(t *testing.T) {
	planner := map[string]bool{node.CapPlanner: true}
	cases := []struct {
		name, method, url, body string
		node                    *apiNode
		want                    int
		forwarded               bool
	}{
		{name: "forwards a Planner route", method: "POST", url: "/api/remote/pc/tasks/state?x=1", body: `{"id":"task:a","state":"done"}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", res: node.APIResponse{Status: 200, Body: []byte(`{"ok":true}`)}},
			want: 200, forwarded: true},
		{name: "passes the node's own refusal", method: "GET", url: "/api/remote/pc/planner",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", res: node.APIResponse{Status: 409, Body: []byte(`{"error":"off"}`)}},
			want: 409, forwarded: true},
		{name: "refuses a route outside the list", method: "POST", url: "/api/remote/pc/sessions/send", body: `{}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok"}, want: 404},
		{name: "refuses a method the route lacks", method: "DELETE", url: "/api/remote/pc/tasks",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok"}, want: 404},
		{name: "refuses uploads to the node's Planner", method: "POST", url: "/api/remote/pc/planner/send", body: `{"text":"hi","file_ids":["f1"]}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok"}, want: 400},
		{name: "forwards the ledger's read", method: "GET", url: "/api/remote/pc/planner/fronts",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", res: node.APIResponse{Status: 200, Body: []byte(`{"fronts":[],"writable":true}`)}},
			want: 200, forwarded: true},
		{name: "forwards a line's conversation with its query", method: "GET", url: "/api/remote/pc/planner/fronts/talk?id=cost&after=1700000000000",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", res: node.APIResponse{Status: 200, Body: []byte(`{"entries":[]}`)}},
			want: 200, forwarded: true},
		{name: "forwards what is said to a line", method: "POST", url: "/api/remote/pc/planner/fronts/send", body: `{"id":"cost","text":"接着做"}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", res: node.APIResponse{Status: 202, Body: []byte(`{"status":"accepted","route":"sent"}`)}},
			want: 202, forwarded: true},
		{name: "refuses uploads to a node's line", method: "POST", url: "/api/remote/pc/planner/fronts/send", body: `{"id":"cost","text":"hi","file_ids":["f1"]}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok"}, want: 400},
		{name: "forwards the say on a finding", method: "POST", url: "/api/remote/pc/planner/patrol/decide", body: `{"ref":"ws_ab12cd34/bug-one","choice":"skip"}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", res: node.APIResponse{Status: 200, Body: []byte(`{"status":"ok"}`)}},
			want: 200, forwarded: true},
		{name: "refuses the scout's run", method: "POST", url: "/api/remote/pc/scout/run", body: `{}`,
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok"}, want: 404},
		{name: "a node without a Planner", method: "GET", url: "/api/remote/pc/tasks",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc"}, status: "ok"}, want: 501},
		{name: "a node offline", method: "GET", url: "/api/remote/pc/tasks",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "error"}, want: 503},
		{name: "a node that does not answer in time", method: "GET", url: "/api/remote/pc/tasks",
			node: &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: planner}, status: "ok", err: context.DeadlineExceeded}, want: 504, forwarded: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var body *strings.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			} else {
				body = strings.NewReader("")
			}
			rec := httptest.NewRecorder()
			remoteAPIMux(tc.node).ServeHTTP(rec, httptest.NewRequest(tc.method, tc.url, body))
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.want, rec.Body.String())
			}
			if forwarded := tc.node.got.Path != ""; forwarded != tc.forwarded {
				t.Fatalf("forwarded = %v, want %v", forwarded, tc.forwarded)
			}
			if !tc.forwarded {
				return
			}
			wantPath := "/api/" + strings.SplitN(strings.TrimPrefix(tc.url, "/api/remote/pc/"), "?", 2)[0]
			if tc.node.got.Method != tc.method || tc.node.got.Path != wantPath || string(tc.node.got.Body) != tc.body {
				t.Fatalf("forwarded %+v", tc.node.got)
			}
			if rec.Code < 300 && rec.Body.String() != string(tc.node.res.Body) {
				t.Fatalf("body = %q", rec.Body.String())
			}
			// A message to a line may wait on a session being reopened: it
			// is given a send's time, any other call the short one.
			bound := remoteAPITimeout
			if wantPath == routeFrontSend {
				bound = remoteSendTimeout
			}
			if tc.node.given <= bound-5*time.Second || tc.node.given > bound {
				t.Fatalf("given %v, want about %v", tc.node.given, bound)
			}
		})
	}
}

// listedNode is a node listing one session.
type listedNode struct {
	fakeCapNode
	key string
}

func (n *listedNode) FetchSessions(context.Context) ([]map[string]any, error) {
	return []map[string]any{{"key": n.key, "state": "ready"}}, nil
}

// TestRemoteSessionsLeaveNodesWithAPlanner: this node's health ledger (and
// so its inbox, brief and index.json) leaves out the sessions of a node
// running its own Planner, which covers them; a node without one stays in.
func TestRemoteSessionsLeaveNodesWithAPlanner(t *testing.T) {
	conns := map[string]node.Conn{
		"pc":     &listedNode{fakeCapNode: fakeCapNode{id: "pc", caps: map[string]bool{node.CapPlanner: true}}, key: "task:a"},
		"worker": &listedNode{fakeCapNode: fakeCapNode{id: "worker"}, key: "dashboard:direct:x:general"},
	}
	cache := node.NewCacheManager(func() map[string]node.Conn { return conns }, func() {})
	cache.RefreshAll()
	s := &Server{nodes: newNodeRegistry(conns), nodeCache: cache}
	sessions, status := s.RemoteSessions()
	if _, ok := sessions["pc"]; ok || status["pc"] != "" {
		t.Fatalf("pc kept: %v %v", sessions, status)
	}
	if len(sessions["worker"]) != 1 || status["worker"] != "ok" {
		t.Fatalf("worker: %v %v", sessions, status)
	}
	if all, _ := cache.Sessions(); len(all["pc"]) != 1 {
		t.Fatal("the cache itself lost pc")
	}
}

// A list read again unchanged is a 304 to the page, whatever the node's
// version; a refusal is never one.
func TestHandleRemoteAPI_Tagged(t *testing.T) {
	n := &apiNode{fakeCapNode: fakeCapNode{id: "pc", caps: map[string]bool{node.CapPlanner: true}}, status: "ok",
		res: node.APIResponse{Status: 200, Body: []byte(`{"tasks":[]}`)}}
	mux := remoteAPIMux(n)
	get := func(inm string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/api/remote/pc/tasks", nil)
		r.Header.Set("If-None-Match", inm)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	tag := get("").Header().Get("ETag")
	if w := get(tag); tag == "" || w.Code != http.StatusNotModified || w.Body.Len() != 0 {
		t.Errorf("unchanged: tag %q, %d %q", tag, w.Code, w.Body)
	}
	n.res.Body = []byte(`{"tasks":[1]}`)
	if w := get(tag); w.Code != 200 || w.Body.String() != `{"tasks":[1]}` {
		t.Errorf("changed: %d %q", w.Code, w.Body)
	}
	n.res = node.APIResponse{Status: 409, Body: []byte(`{"tasks":[]}`)}
	if w := get(tag); w.Code != 409 || w.Header().Get("ETag") != "" {
		t.Errorf("refusal: %d, tag %q", w.Code, w.Header().Get("ETag"))
	}
}
