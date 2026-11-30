package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/planner/agent"
	"github.com/naozhi/naozhi/internal/planner/front"
	"github.com/naozhi/naozhi/internal/session"
)

// TestPlannerPageRoutesBeyondLoopback: the Planner page's ledger routes on
// the server's own mux and on the mux a primary's `api` call reaches (planner
// RFC D153). A request with no sign-in is refused by the page's auth; one
// signed in is taken wherever it came from — another machine, through a
// proxy — and so is a primary's call over the node's link, which carries
// neither address nor credentials and reaches a mux holding only the api
// routes. Each handler answers for itself: none says 401 or 403.
func TestPlannerPageRoutesBeyondLoopback(t *testing.T) {
	const token = "ledger-beyond-loopback-token"
	ledger := front.New(filepath.Join(t.TempDir(), "fronts.json"), nil)
	if _, err := ledger.Apply(front.Update{ID: "cost", Name: "费用跟踪"}); err != nil {
		t.Fatal(err)
	}
	srv := NewWithOptions(ServerOptions{
		Addr:           ":0",
		Router:         session.NewRouter(session.RouterConfig{}),
		Backend:        "claude",
		DashboardToken: token,
		// Enabled is what gives the node its api mux; nothing is started.
		Planner: agent.New(agent.Config{Enabled: true, Layout: datadir.FromRoot(t.TempDir()), Home: t.TempDir(), Sessions: plannerFileSessions{}}),
		Fronts:  ledger,
	})
	t.Cleanup(srv.appCancel)
	api := srv.NodePlanner().API
	if api == nil {
		t.Fatal("a node running a Planner serves no api mux")
	}

	// want is the handler's own answer with nothing but the ledger wired:
	// the patrol is off (409), the notes are not kept (503), a session that
	// was never dispatched is no session of the page (404).
	routes := []struct {
		method, path, query, body string
		want                      int
	}{
		{"GET", "/api/planner/fronts", "", "", http.StatusOK},
		{"POST", "/api/planner/fronts", "", `{"id":"cost","state":"在对账"}`, http.StatusOK},
		{"POST", "/api/planner/fronts", "", `{"item":{"text":"核对十月账单","front":"cost"}}`, http.StatusOK},
		{"GET", "/api/planner/fronts/talk", "id=cost", "", http.StatusOK},
		{"GET", "/api/planner/fronts/activity", "id=cost", "", http.StatusOK},
		{"POST", "/api/planner/fronts/send", "", `{"key":"task:000000000000","text":"接着做"}`, http.StatusNotFound},
		{"POST", "/api/planner/patrol/decide", "", `{"ref":"ws_ab12cd34/bug-one","choice":"skip"}`, http.StatusConflict},
		{"POST", "/api/planner/patrol/run", "", `{"workspace":"ws_ab12cd34"}`, http.StatusConflict},
		{"POST", "/api/sessions/notes/useless", "", `{"key":"task:000000000000","id":"p0123456789ab"}`, http.StatusServiceUnavailable},
	}
	request := func(method, path, query, body string) *http.Request {
		target := path
		if query != "" {
			target += "?" + query
		}
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		return r
	}
	for _, rt := range routes {
		name := rt.method + " " + rt.path

		// No sign-in: the page's auth, whatever the address.
		for _, addr := range []string{"127.0.0.1:50000", "203.0.113.9:50000"} {
			r := request(rt.method, rt.path, rt.query, rt.body)
			r.RemoteAddr = addr
			w := httptest.NewRecorder()
			srv.mux.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s from %s with no sign-in: %d %s, want 401", name, addr, w.Code, w.Body)
			}
		}

		// Signed in, from another machine and through a proxy.
		for _, hdr := range []map[string]string{nil, {"X-Forwarded-For": "198.51.100.7", "X-Forwarded-Proto": "https"}} {
			r := request(rt.method, rt.path, rt.query, rt.body)
			r.RemoteAddr = "203.0.113.9:50000"
			r.Header.Set("Authorization", "Bearer "+token)
			for k, v := range hdr {
				r.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			srv.mux.ServeHTTP(w, r)
			if w.Code != rt.want {
				t.Errorf("%s signed in (%v): %d %s, want %d", name, hdr, w.Code, w.Body, rt.want)
			}
		}

		// A primary's call over the node's link, as the node runs it
		// (upstream.Connector.handleAPI): the route checked, then served
		// in-process with no address.
		if !node.IsAPIRoute(name) {
			t.Errorf("%s is not among a node's api routes", name)
			continue
		}
		if err := node.CheckAPIRequest(node.APIRequest{Method: rt.method, Path: rt.path, Query: rt.query, Body: []byte(rt.body)}); err != nil {
			t.Errorf("%s as an api call: %v", name, err)
			continue
		}
		r := request(rt.method, rt.path, rt.query, rt.body)
		r.RemoteAddr = ""
		w := httptest.NewRecorder()
		api.ServeHTTP(w, r)
		if w.Code != rt.want {
			t.Errorf("%s over the node's link: %d %s, want %d", name, w.Code, w.Body, rt.want)
		}
	}

	// What the calls wrote is in the ledger, and its read says it may be
	// edited, to a caller that is not this machine.
	r := request("GET", "/api/planner/fronts", "", "")
	r.RemoteAddr = "203.0.113.9:50000"
	r.Header.Set("Authorization", "Bearer "+token)
	r.Header.Set("X-Forwarded-For", "198.51.100.7")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, r)
	var got struct {
		Fronts []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"fronts"`
		Items    []front.Item `json:"items"`
		Writable bool         `json:"writable"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("ledger: %v: %s", err, w.Body)
	}
	if !got.Writable || len(got.Fronts) != 1 || got.Fronts[0].State != "在对账" {
		t.Errorf("ledger = %+v", got)
	}
	// The same words filed by each way in are one item, the user's.
	if len(got.Items) != 1 || got.Items[0].From != front.FromUser || got.Items[0].Front != "cost" {
		t.Errorf("items = %+v", got.Items)
	}

	// What a node's api mux does not hold stays unreachable over the link:
	// the scout's run, a session send, the memories' writes.
	for _, rt := range []struct{ method, path string }{
		{"POST", "/api/scout/run"}, {"POST", "/api/sessions/send"}, {"PUT", "/api/memories/file"}, {"DELETE", "/api/memories/file"},
	} {
		w := httptest.NewRecorder()
		api.ServeHTTP(w, request(rt.method, rt.path, "", `{}`))
		if w.Code != http.StatusNotFound && w.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s over the node's link: %d, want it not served", rt.method, rt.path, w.Code)
		}
	}
}
