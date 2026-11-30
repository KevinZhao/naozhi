package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// CapPlanner is the node tag for running the global Planner and answering the
// primary's `api` RPC with its Planner routes (docs/rfc/remote-planner.md
// §4): the primary's Planner page then works the node's Planner in place. A
// direct node declares it in CapsHeader.
const CapPlanner = "planner"

// MaxAPIBody caps an `api` request's body, as POST /api/planner/send caps its
// own.
const MaxAPIBody = 2 << 20

// ErrAPIUnsupported is an `api` call to a node that does not run a Planner or
// predates the RPC; the primary answers 501.
var ErrAPIUnsupported = errors.New("node does not serve the Planner")

// APIRequest is one dashboard API call the primary forwards to a node's own
// handler: Path is the /api/... path, Query the raw query without "?".
type APIRequest struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Query  string `json:"query,omitempty"`
	Body   []byte `json:"body,omitempty"`
}

// APIResponse is the node handler's answer.
type APIResponse struct {
	Status int    `json:"status"`
	Body   []byte `json:"body,omitempty"`
}

// apiRoutes are the routes an `api` call may reach: the Planner page's and
// the session view's Planner-side reads and writes, and the settings view's
// 懂你 reads, nothing else. Each is "METHOD path"; a node serves them from a
// mux holding only these, and the primary checks the same list before
// forwarding. The Planner page of a node works as that node's own does
// (planner RFC D153): the ledger of its lines of work, each line's
// conversation, what the user says to it, and their say on the patrol's
// findings are among them. The 懂你 edits and deletes (PUT / DELETE
// /api/memories/file) are deliberately not here: a node's memories are
// written only from that machine itself (D126, decision B). Nor is the
// scout's run (POST /api/scout/run), which D153 did not name.
var apiRoutes = map[string]bool{
	"GET /api/planner":                 true,
	"POST /api/planner/send":           true,
	"POST /api/planner/state":          true,
	"GET /api/planner/briefs":          true,
	"GET /api/planner/notes":           true,
	"POST /api/planner/memory/forget":  true,
	"GET /api/planner/fronts":          true,
	"POST /api/planner/fronts":         true,
	"GET /api/planner/fronts/talk":     true,
	"POST /api/planner/fronts/send":    true,
	"GET /api/planner/fronts/activity": true,
	"POST /api/planner/patrol/run":     true,
	"POST /api/planner/patrol/decide":  true,
	"GET /api/inbox":                   true,
	"POST /api/inbox/close":            true,
	"POST /api/inbox/decide":           true,
	"PUT /api/inbox/pause":             true,
	"DELETE /api/inbox/pause":          true,
	"GET /api/tasks":                   true,
	"POST /api/tasks/state":            true,
	"POST /api/tasks/stop":             true,
	"POST /api/tasks/seen":             true,
	"GET /api/custody":                 true,
	"PUT /api/custody":                 true,
	"PUT /api/custody/pause":           true,
	"DELETE /api/custody/pause":        true,
	"POST /api/custody/undo":           true,
	"GET /api/sessions/notes":          true,
	"POST /api/sessions/notes/useless": true,
	"GET /api/sessions/digest":         true,
	"GET /api/system/health":           true,
	"GET /api/memories":                true,
	"GET /api/memories/file":           true,
}

// CheckAPIRequest reports why req may not be forwarded or served: a method
// and path outside apiRoutes, a path not in canonical form, a body over
// MaxAPIBody.
func CheckAPIRequest(req APIRequest) error {
	if strings.ContainsAny(req.Path, "\\?#%") || strings.Contains(req.Path, "..") || strings.Contains(req.Path, "//") {
		return fmt.Errorf("api path not canonical: %q", req.Path)
	}
	for i := 0; i < len(req.Path); i++ {
		if req.Path[i] < 0x20 || req.Path[i] == 0x7f {
			return fmt.Errorf("api path not canonical: %q", req.Path)
		}
	}
	if !apiRoutes[req.Method+" "+req.Path] {
		return fmt.Errorf("api route not allowed: %s %q", req.Method, req.Path)
	}
	if strings.ContainsAny(req.Query, "#\x00\r\n") {
		return errors.New("api query not allowed")
	}
	if len(req.Body) > MaxAPIBody {
		return fmt.Errorf("api body too large: %d bytes", len(req.Body))
	}
	return nil
}

// APICaller is a node that forwards dashboard API calls to its own handlers.
type APICaller interface {
	CallAPI(ctx context.Context, req APIRequest) (APIResponse, error)
}

// CallAPI runs req on the node's Planner routes over the reverse conn.
func (c *ReverseConn) CallAPI(ctx context.Context, req APIRequest) (APIResponse, error) {
	if !c.meta.HasCap(CapPlanner) {
		return APIResponse{}, ErrAPIUnsupported
	}
	raw, err := c.rpc(ctx, "api", req)
	if err != nil {
		if strings.Contains(err.Error(), "unknown method") {
			return APIResponse{}, ErrAPIUnsupported
		}
		return APIResponse{}, err
	}
	var res APIResponse
	if err := json.Unmarshal(raw, &res); err != nil {
		return APIResponse{}, fmt.Errorf("api answer: %w", err)
	}
	return res, nil
}

// maxAPIAnswer caps a direct node's answer read into memory, as the reverse
// RPC caps its own (maxReverseRPCResponseBytes).
const maxAPIAnswer = maxReverseRPCResponseBytes

// CallAPI forwards req to the direct node's own route over HTTP with its
// token. ctx is the call's only bound, as it is a reverse node's: the
// caller gives a message to a line of work longer than the other routes,
// and a node that answered after this side gave up has delivered it all
// the same.
func (n *HTTPClient) CallAPI(ctx context.Context, req APIRequest) (APIResponse, error) {
	if !n.planner.Load() {
		return APIResponse{}, ErrAPIUnsupported
	}
	path := req.Path
	if req.Query != "" {
		path += "?" + req.Query
	}
	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
	}
	hreq, err := n.newRequest(ctx, req.Method, path, body, nil)
	if err != nil {
		return APIResponse{}, err
	}
	resp, err := n.apiClient.Do(hreq)
	if err != nil {
		return APIResponse{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIAnswer+1))
	if err != nil {
		return APIResponse{}, err
	}
	if len(b) > maxAPIAnswer {
		return APIResponse{}, fmt.Errorf("api answer too large (> %d bytes)", maxAPIAnswer)
	}
	if resp.StatusCode == http.StatusUnauthorized {
		return APIResponse{}, fmt.Errorf("node %s refused the token", n.ID)
	}
	return APIResponse{Status: resp.StatusCode, Body: b}, nil
}

// IsAPIRoute reports whether a mux pattern ("METHOD path") is one an `api`
// call may reach.
func IsAPIRoute(pattern string) bool { return apiRoutes[pattern] }
