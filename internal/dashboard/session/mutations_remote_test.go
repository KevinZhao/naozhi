package session

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/naozhi/naozhi/internal/node"
)

func (p peerAccessor) LookupNode(http.ResponseWriter, string) (node.Conn, bool) { return p.nc, true }

// TestRemoteMutation_RefreshesNodeRows: the page drops its own guard against
// stale rows once a delete or a rename of another node's session is answered,
// so the cached rows must have the change by then. A refused one reads nothing.
func TestRemoteMutation_RefreshesNodeRows(t *testing.T) {
	const key = "dashboard:direct:x:general"
	for _, tc := range []struct {
		name, method, body string
		handle             func(*Handlers) http.HandlerFunc
		status             int // the node's answer
		wantStatus         int
		wantRows           int
		wantLabel          string
	}{
		{"delete", http.MethodDelete, `{"key":"` + key + `","node":"pc"}`, func(h *Handlers) http.HandlerFunc { return h.HandleDelete }, 200, 200, 0, ""},
		{"delete gone", http.MethodDelete, `{"key":"` + key + `","node":"pc"}`, func(h *Handlers) http.HandlerFunc { return h.HandleDelete }, 404, 404, 1, "old"},
		{"delete failed", http.MethodDelete, `{"key":"` + key + `","node":"pc"}`, func(h *Handlers) http.HandlerFunc { return h.HandleDelete }, 500, 502, 1, "old"},
		{"rename", http.MethodPatch, `{"key":"` + key + `","node":"pc","label":"new"}`, func(h *Handlers) http.HandlerFunc { return h.HandleSetLabel }, 200, 200, 1, "new"},
		{"rename gone", http.MethodPatch, `{"key":"` + key + `","node":"pc","label":"new"}`, func(h *Handlers) http.HandlerFunc { return h.HandleSetLabel }, 404, 404, 1, "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var rows atomic.Value
			rows.Store(`[{"key":"` + key + `","user_label":"old"}]`)
			var reads atomic.Int32
			peer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
					reads.Add(1)
					_, _ = w.Write([]byte(`{"sessions":` + rows.Load().(string) + `}`))
				case r.Method == http.MethodGet:
					_, _ = w.Write([]byte(`[]`))
				case tc.status != http.StatusOK:
					w.WriteHeader(tc.status)
				case r.Method == http.MethodDelete:
					rows.Store(`[]`)
				default:
					rows.Store(`[{"key":"` + key + `","user_label":"new"}]`)
				}
			}))
			defer peer.Close()
			nc := node.NewHTTPClient("pc", peer.URL, "", "PC")
			cache := node.NewCacheManager(func() map[string]node.Conn { return map[string]node.Conn{"pc": nc} }, func() {})
			cache.RefreshAll()
			before := reads.Load()
			h := New(Deps{Router: newFakeRouter(), NodeAccess: peerAccessor{nc: nc}, NodeCache: cache})

			rec := httptest.NewRecorder()
			tc.handle(h)(rec, httptest.NewRequest(tc.method, "/", strings.NewReader(tc.body)))
			if rec.Code != tc.wantStatus {
				t.Fatalf("status %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body)
			}
			got, _ := cache.Sessions()
			if len(got["pc"]) != tc.wantRows {
				t.Fatalf("cached rows %v, want %d", got["pc"], tc.wantRows)
			}
			if tc.wantRows == 1 && got["pc"][0]["user_label"] != tc.wantLabel {
				t.Errorf("cached label %v, want %q", got["pc"][0]["user_label"], tc.wantLabel)
			}
			if tc.wantStatus != http.StatusOK && reads.Load() != before {
				t.Errorf("a refused change read the node again")
			}
		})
	}
}
