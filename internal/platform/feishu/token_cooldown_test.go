package feishu

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/naozhi/naozhi/internal/limits"
	"github.com/naozhi/naozhi/internal/platform"
)

// TestReplyWithRetry_TokenRefreshFailure: a refresh that got no answer from
// Feishu is tried again by the reply's next attempt, so one bad response does
// not lose the message; a refresh Feishu refused with an error code is not
// repeated within the reply.
func TestReplyWithRetry_TokenRefreshFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		first     http.HandlerFunc // answers the first token request
		delivered bool
	}{
		{"502 html", func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "bad gateway", http.StatusBadGateway)
		}, true},
		{"500 with an error code", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"code":2200,"msg":"internal error"}`))
		}, true},
		{"unreadable body", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"code":0,"tenant_acc`))
		}, true},
		{"no token in body", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}, true},
		{"connection dropped", func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}, true},
		{"app_secret refused", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"code":10014,"msg":"app secret invalid"}`))
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var tokens, sends atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if r.URL.Path != "/open-apis/auth/v3/tenant_access_token/internal" {
					sends.Add(1)
					_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_1"}}`))
					return
				}
				if tokens.Add(1) == 1 {
					tt.first(w, r)
					return
				}
				_, _ = w.Write([]byte(`{"code":0,"tenant_access_token":"tok","expire":7200}`))
			}))
			t.Cleanup(srv.Close)
			f := New(Config{AppID: "a", AppSecret: "b"}, nil)
			t.Cleanup(func() { _ = f.Stop() })
			f.baseURL = srv.URL

			_, err := platform.ReplyWithRetry(context.Background(), f,
				platform.OutgoingMessage{ChatID: "oc_1", Text: "the answer"}, limits.PlatformReplyMaxAttempts)
			if tt.delivered {
				if err != nil || tokens.Load() != 2 || sends.Load() != 1 {
					t.Errorf("err %v, token requests %d, sends %d; want delivered after a second token request",
						err, tokens.Load(), sends.Load())
				}
				return
			}
			var api *APIError
			if !errors.As(err, &api) || api.Code != 10014 {
				t.Errorf("err = %v, want the token endpoint's APIError", err)
			}
			if tokens.Load() != 1 || sends.Load() != 0 {
				t.Errorf("token requests %d, sends %d; want 1 and 0", tokens.Load(), sends.Load())
			}
		})
	}
}
