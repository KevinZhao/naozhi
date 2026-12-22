package feishu

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/naozhi/naozhi/internal/limits"
	"github.com/naozhi/naozhi/internal/platform"
)

// rejectedTokenFeishu returns an adapter whose token endpoint issues tok-1,
// tok-2, ... and whose other endpoints answer tok-1 the way Feishu answers an
// expired tenant_access_token: HTTP 400 with code 99991663.
func rejectedTokenFeishu(t *testing.T) (f *Feishu, tokens, accepted *atomic.Int32) {
	t.Helper()
	tokens, accepted = new(atomic.Int32), new(atomic.Int32)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch {
		case r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal":
			fmt.Fprintf(w, `{"code":0,"tenant_access_token":"tok-%d","expire":7200}`, tokens.Add(1))
		case r.Header.Get("Authorization") == "Bearer tok-1":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":99991663,"msg":"Invalid access token for authorization. Please make a request with token attached."}`))
		case strings.Contains(r.URL.Path, "/resources/"):
			accepted.Add(1)
			_, _ = w.Write([]byte("file body"))
		default:
			accepted.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"message_id":"om_1","reaction_id":"r_1"},"bot":{"open_id":"ou_bot"}}`))
		}
	}))
	t.Cleanup(srv.Close)
	f = New(Config{AppID: "a", AppSecret: "b"}, nil)
	t.Cleanup(func() { _ = f.Stop() })
	f.baseURL = srv.URL
	return f, tokens, accepted
}

// TestReplyWithRetry_ExpiredTenantToken: a reply sent with an expired tenant
// token is delivered once, after one refresh, in the chat and in a topic.
func TestReplyWithRetry_ExpiredTenantToken(t *testing.T) {
	t.Parallel()
	for _, thread := range []string{"", "om_root"} {
		t.Run("thread="+thread, func(t *testing.T) {
			t.Parallel()
			f, tokens, accepted := rejectedTokenFeishu(t)
			id, err := platform.ReplyWithRetry(context.Background(), f,
				platform.OutgoingMessage{ChatID: "oc_1", ThreadID: thread, Text: "hi"}, limits.PlatformReplyMaxAttempts)
			if err != nil || id != "om_1" {
				t.Errorf("reply = %q, %v; want it delivered with a fresh token", id, err)
			}
			if tokens.Load() != 2 || accepted.Load() != 1 {
				t.Errorf("token requests %d, accepted sends %d; want 2 and 1", tokens.Load(), accepted.Load())
			}
		})
	}
}

// TestOutboundCalls_DropRejectedToken: every authenticated call that has its
// token rejected drops it from the cache, so the same call made again gets a
// fresh one and succeeds.
func TestOutboundCalls_DropRejectedToken(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	card := platform.QuestionCard{Items: []platform.QuestionItem{{
		Question: "Q", Options: []platform.QuestionOption{{Label: "A"}},
	}}}
	calls := map[string]func(f *Feishu) error{
		"edit": func(f *Feishu) error { return f.EditMessage(ctx, "om_1", "x") },
		"question card": func(f *Feishu) error {
			_, err := f.SendQuestionCard(ctx, "oc_1", card)
			return err
		},
		"add reaction": func(f *Feishu) error { return f.AddReaction(ctx, "om_1", platform.ReactionQueued) },
		"remove reaction": func(f *Feishu) error {
			f.reactionIDs.Store(reactionCacheKey("om_1", reactionEmojiType(platform.ReactionQueued)), reactionCacheEntry{id: "r_1"})
			return f.RemoveReaction(ctx, "om_1", platform.ReactionQueued)
		},
		"download": func(f *Feishu) error {
			_, err := f.DownloadFile(ctx, "om_1", "file_1")
			return err
		},
		"bot info": func(f *Feishu) error { return f.fetchBotInfo(ctx) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, tokens, _ := rejectedTokenFeishu(t)
			if err := call(f); !platform.IsTokenInvalidated(err) {
				t.Errorf("first call err = %v, want a token-invalidated error", err)
			}
			if err := call(f); err != nil {
				t.Errorf("second call err = %v, want success with a fresh token", err)
			}
			if tokens.Load() != 2 {
				t.Errorf("token requests = %d, want 2", tokens.Load())
			}
		})
	}
}

// TestGetAccessToken_ExpiryIsWallClock: the cached expiry carries no monotonic
// reading, which Time.String would print as an "m=" suffix. With one, a token
// that expired while the machine was suspended would still look fresh.
func TestGetAccessToken_ExpiryIsWallClock(t *testing.T) {
	t.Parallel()
	f, _, _ := rejectedTokenFeishu(t)
	if _, err := f.getAccessToken(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s := f.tokenExpiry.String(); strings.Contains(s, "m=") {
		t.Errorf("tokenExpiry = %s, want no monotonic reading", s)
	}
}
