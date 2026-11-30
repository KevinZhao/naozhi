package upstream

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync"
	"testing"

	dashplanner "github.com/naozhi/naozhi/internal/dashboard/ext/planner"
	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/planner/front"
)

// TestPlannerAPILedger (planner RFC D153): over the reverse link a primary's
// page reads this node's ledger of the lines of work, told it may be edited,
// and edits it — a line's fields, an open item added and struck — as the
// node's own page does. The scout's run stays off the link, whatever the
// node's mux would serve.
func TestPlannerAPILedger(t *testing.T) {
	ledger := front.New(filepath.Join(t.TempDir(), "fronts.json"), nil)
	if _, err := ledger.Apply(front.Update{ID: "cost", Name: "费用跟踪"}); err != nil {
		t.Fatal(err)
	}
	h := dashplanner.New(nil, nil, nil, nil)
	h.SetFronts(ledger)
	// As server.mountRoutes builds the node mux: only the api routes.
	mux := http.NewServeMux()
	for _, rt := range h.Routes() {
		if node.IsAPIRoute(rt.Pattern) {
			mux.HandleFunc(rt.Pattern, rt.Handler)
		}
	}
	c := New(&Config{URL: "wss://x", NodeID: "n", Token: "t"}, testRouter(makeRouter()), nil, Discovery{}, nil)
	c.ServePlanner(Planner{API: mux})
	call := func(req node.APIRequest) node.APIResponse {
		t.Helper()
		params, _ := json.Marshal(req)
		raw, err := c.handleRequest(context.Background(), context.Background(), node.ReverseMsg{Method: "api", Params: params}, &sync.WaitGroup{})
		if err != nil {
			t.Fatal(err)
		}
		var res node.APIResponse
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	type list struct {
		Fronts []struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"fronts"`
		Items    []front.Item `json:"items"`
		Writable bool         `json:"writable"`
	}
	read := func() list {
		t.Helper()
		res := call(node.APIRequest{Method: "GET", Path: "/api/planner/fronts"})
		var got list
		if res.Status != http.StatusOK || json.Unmarshal(res.Body, &got) != nil {
			t.Fatalf("forwarded read = %d %s", res.Status, res.Body)
		}
		return got
	}

	if got := read(); !got.Writable || len(got.Fronts) != 1 || got.Fronts[0].ID != "cost" {
		t.Fatalf("ledger = %+v", got)
	}
	if res := call(node.APIRequest{Method: "POST", Path: "/api/planner/fronts", Body: []byte(`{"id":"cost","state":"在对账"}`)}); res.Status != http.StatusOK {
		t.Fatalf("forwarded edit = %d %s", res.Status, res.Body)
	}
	res := call(node.APIRequest{Method: "POST", Path: "/api/planner/fronts", Body: []byte(`{"item":{"text":"核对十月账单","front":"cost"}}`)})
	var added front.Item
	if res.Status != http.StatusOK || json.Unmarshal(res.Body, &added) != nil || added.From != front.FromUser {
		t.Fatalf("forwarded add = %d %s", res.Status, res.Body)
	}
	if got := read(); got.Fronts[0].State != "在对账" || len(got.Items) != 1 || got.Items[0].ID != added.ID {
		t.Fatalf("after the edit and the add: %+v", got)
	}
	body, _ := json.Marshal(map[string]string{"item_done": added.ID})
	if res := call(node.APIRequest{Method: "POST", Path: "/api/planner/fronts", Body: body}); res.Status != http.StatusOK {
		t.Fatalf("forwarded strike = %d %s", res.Status, res.Body)
	}
	if got := read(); len(got.Items) != 0 {
		t.Fatalf("after the strike: %+v", got.Items)
	}
	// The line's conversation and what was done for it read the same way.
	for _, path := range []string{"/api/planner/fronts/talk", "/api/planner/fronts/activity"} {
		if res := call(node.APIRequest{Method: "GET", Path: path, Query: "id=cost"}); res.Status != http.StatusOK {
			t.Errorf("forwarded GET %s = %d %s", path, res.Status, res.Body)
		}
	}
	if res := call(node.APIRequest{Method: "POST", Path: "/api/planner/fronts", Body: []byte(`{"id":"cost","close":true}`)}); res.Status != http.StatusOK || len(ledger.Open()) != 0 {
		t.Fatalf("forwarded close = %d %s, open %+v", res.Status, res.Body, ledger.Open())
	}

	if res := call(node.APIRequest{Method: "POST", Path: "/api/scout/run", Body: []byte(`{}`)}); res.Status != http.StatusNotFound {
		t.Errorf("forwarded scout run = %d %s, want 404", res.Status, res.Body)
	}
}
