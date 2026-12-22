package push

import "github.com/naozhi/naozhi/internal/dashboard/httputil"

// Routes returns the endpoints this package owns.
//
// Patterns must stay string literals: routes_snapshot_test.go reads them from
// the AST as the anti-drift gate.
func (h *Handler) Routes() []httputil.Route {
	return []httputil.Route{
		{Pattern: "GET /api/push", Handler: h.HandleStatus},
		{Pattern: "PUT /api/push/subscription", Handler: h.HandleSubscribe},
		{Pattern: "DELETE /api/push/subscription", Handler: h.HandleUnsubscribe},
		{Pattern: "POST /api/push/test", Handler: h.HandleTest},
	}
}
