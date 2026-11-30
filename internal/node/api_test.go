package node

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckAPIRequest(t *testing.T) {
	cases := []struct {
		req APIRequest
		ok  bool
	}{
		{APIRequest{Method: "GET", Path: "/api/tasks"}, true},
		{APIRequest{Method: "POST", Path: "/api/planner/send", Body: []byte(`{"text":"hi"}`)}, true},
		{APIRequest{Method: "GET", Path: "/api/sessions/notes", Query: "key=task%3Aabc"}, true},
		{APIRequest{Method: "GET", Path: "/api/sessions/digest", Query: "key=task%3Aabc"}, true},
		{APIRequest{Method: "POST", Path: "/api/tasks/seen", Body: []byte(`{"ids":["task:abc"]}`)}, true},
		{APIRequest{Method: "GET", Path: "/api/tasks/seen"}, false},
		{APIRequest{Method: "POST", Path: "/api/tasks"}, false},
		{APIRequest{Method: "POST", Path: "/api/sessions/send"}, false},
		// The Planner page of a node works as the node's own (D153): the
		// ledger, a line's conversation and what is said to it, the say on
		// the patrol's findings, "没用" on a Planner note.
		{APIRequest{Method: "GET", Path: "/api/planner/fronts"}, true},
		{APIRequest{Method: "POST", Path: "/api/planner/fronts", Body: []byte(`{"item_done":"i0000001"}`)}, true},
		{APIRequest{Method: "GET", Path: "/api/planner/fronts/talk", Query: "id=cost&after=1700000000000"}, true},
		{APIRequest{Method: "POST", Path: "/api/planner/fronts/send", Body: []byte(`{"id":"cost","text":"hi"}`)}, true},
		{APIRequest{Method: "GET", Path: "/api/planner/fronts/activity", Query: "id=cost"}, true},
		{APIRequest{Method: "POST", Path: "/api/planner/patrol/decide", Body: []byte(`{"ref":"ws_ab12cd34/f1","choice":"skip"}`)}, true},
		{APIRequest{Method: "POST", Path: "/api/planner/patrol/run", Body: []byte(`{"workspace":"ws_ab12cd34"}`)}, true},
		{APIRequest{Method: "POST", Path: "/api/sessions/notes/useless", Body: []byte(`{"key":"task:abc","id":"p0123456789ab"}`)}, true},
		{APIRequest{Method: "PUT", Path: "/api/planner/fronts"}, false},
		{APIRequest{Method: "GET", Path: "/api/planner/fronts/send"}, false},
		{APIRequest{Method: "POST", Path: "/api/planner/fronts/send", Body: make([]byte, MaxAPIBody+1)}, false},
		// What no page starts, and a node's memories, stay the node's own.
		{APIRequest{Method: "POST", Path: "/api/scout/run"}, false},
		{APIRequest{Method: "PUT", Path: "/api/memories/file"}, false},
		{APIRequest{Method: "DELETE", Path: "/api/memories/file"}, false},
		{APIRequest{Method: "GET", Path: "/api/tasks/../config"}, false},
		{APIRequest{Method: "GET", Path: "/api//tasks"}, false},
		{APIRequest{Method: "GET", Path: "/api/tasks?x=1"}, false},
		{APIRequest{Method: "GET", Path: "/api/tasks\n"}, false},
		{APIRequest{Method: "GET", Path: "/api/tasks", Query: "a\r\nb"}, false},
		{APIRequest{Method: "POST", Path: "/api/planner/send", Body: make([]byte, MaxAPIBody+1)}, false},
	}
	for _, tc := range cases {
		if err := CheckAPIRequest(tc.req); (err == nil) != tc.ok {
			t.Errorf("%s %q %q: err = %v, want ok %v", tc.req.Method, tc.req.Path, tc.req.Query, err, tc.ok)
		}
	}
}

// TestHTTPClientCallAPI: a direct node declares CapPlanner on its
// /api/sessions answers poll by poll; only then are calls forwarded, with
// the path, query, body and token.
func TestHTTPClientCallAPI(t *testing.T) {
	planner := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions":
			if planner {
				w.Header().Set(CapsHeader, CapSendIdempotent+","+CapPlanner)
			}
			_, _ = w.Write([]byte(`{"sessions":[]}`))
		case "/api/tasks/state":
			b, _ := io.ReadAll(r.Body)
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(r.Header.Get("Authorization") + "|" + r.URL.RawQuery + "|" + string(b)))
		}
	}))
	defer srv.Close()
	n := NewHTTPClient("pc", srv.URL, "tok", "PC")
	ctx := context.Background()
	req := APIRequest{Method: "POST", Path: "/api/tasks/state", Query: "a=1", Body: []byte(`{}`)}
	if _, err := n.CallAPI(ctx, req); !errors.Is(err, ErrAPIUnsupported) {
		t.Fatalf("before a poll: %v", err)
	}
	if _, err := n.FetchSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if !n.Meta().HasCap(CapPlanner) {
		t.Fatal("CapPlanner not learned")
	}
	res, err := n.CallAPI(ctx, req)
	if err != nil || res.Status != http.StatusAccepted || string(res.Body) != "Bearer tok|a=1|{}" {
		t.Fatalf("%+v %v", res, err)
	}
	planner = false
	if _, err := n.FetchSessions(ctx); err != nil {
		t.Fatal(err)
	}
	if n.Meta().HasCap(CapPlanner) {
		t.Fatal("CapPlanner kept after the node stopped declaring it")
	}
}

// TestHTTPClientCallAPIBoundIsTheCallers: a forwarded call to a direct node
// lasts as long as its caller says, as one to a reverse node does. The polls'
// own timeout does not cut it short: a message to a line of work may wait on
// the node past it, and the node delivers what this side gave up on.
func TestHTTPClientCallAPIBoundIsTheCallers(t *testing.T) {
	const slow = 300 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions":
			w.Header().Set(CapsHeader, CapPlanner)
			_, _ = w.Write([]byte(`{"sessions":[]}`))
		case "/api/planner/fronts/send":
			select {
			case <-time.After(slow):
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write([]byte(`{"route":"sent"}`))
		}
	}))
	defer srv.Close()
	n := NewHTTPClient("pc", srv.URL, "tok", "PC")
	if _, err := n.FetchSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The polls' timeout, shrunk below the node's answer.
	n.httpClient.Timeout = slow / 6
	req := APIRequest{Method: "POST", Path: "/api/planner/fronts/send", Body: []byte(`{"id":"cost","text":"接着做"}`)}

	ctx, cancel := context.WithTimeout(context.Background(), 20*slow)
	defer cancel()
	res, err := n.CallAPI(ctx, req)
	if err != nil || res.Status != http.StatusOK || string(res.Body) != `{"route":"sent"}` {
		t.Fatalf("a call within its caller's bound: %+v %v", res, err)
	}

	// The caller's bound still ends it, and says so as a deadline.
	short, cancelShort := context.WithTimeout(context.Background(), slow/6)
	defer cancelShort()
	if _, err := n.CallAPI(short, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a call past its caller's bound: %v, want a deadline", err)
	}
	// A poll keeps its own.
	if n.httpClient.Timeout == 0 || n.apiClient.Timeout != 0 {
		t.Fatalf("timeouts: poll %v, api %v", n.httpClient.Timeout, n.apiClient.Timeout)
	}
}

func TestReverseConnCallAPIWithoutCap(t *testing.T) {
	c := &ReverseConn{}
	if _, err := c.CallAPI(context.Background(), APIRequest{Method: "GET", Path: "/api/tasks"}); !errors.Is(err, ErrAPIUnsupported) {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(ErrAPIUnsupported.Error(), "Planner") {
		t.Fatal("message")
	}
}
