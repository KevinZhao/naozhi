package server

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/dashboard/auth"
)

// TestUploadOwner_RejectsForgedAuthCookie (#1399): a forged or stale auth
// cookie gives no owner key of its own, else a caller could move across upload
// quotas by changing it; a live session's does.
func TestUploadOwner_RejectsForgedAuthCookie(t *testing.T) {
	t.Parallel()

	const token = "deploy-token-xyz"
	ah := testAuth(token)
	valid := signIn(t, ah)

	t.Run("forged_cookie_ignored_bearer_wins", func(t *testing.T) {
		t.Parallel()
		r := httptest.NewRequest("POST", "/api/sessions/upload", nil)
		r.AddCookie(&http.Cookie{
			Name:  auth.AuthCookieName,
			Value: "AAAforgedAAAA" + strings.Repeat("0", 40),
		})
		r.Header.Set("Authorization", "Bearer "+token)
		owner, ok := uploadOwner(httptest.NewRecorder(), r, ah, false)
		if !ok || owner == "" {
			t.Fatalf("forged-cookie + Bearer path failed: ok=%v owner=%q", ok, owner)
		}
		sum := sha256.Sum256([]byte(token))
		bearerOwner := hex.EncodeToString(sum[:16])
		if owner != bearerOwner {
			t.Fatalf("forged-cookie path produced owner=%q, want Bearer-derived %q", owner, bearerOwner)
		}
	})

	t.Run("valid_cookie_still_honoured", func(t *testing.T) {
		t.Parallel()
		r := httptest.NewRequest("POST", "/api/sessions/upload", nil)
		r.AddCookie(&http.Cookie{
			Name:  auth.AuthCookieName,
			Value: valid,
		})
		owner, ok := uploadOwner(httptest.NewRecorder(), r, ah, false)
		if !ok || owner == "" {
			t.Fatalf("valid-cookie path failed: ok=%v owner=%q", ok, owner)
		}
		want := ownerKeyFromCookie(valid)
		if owner != want {
			t.Fatalf("valid-cookie owner = %q, want %q", owner, want)
		}
	})
}

// TestUploadOwner_NoTokenMode_AuthCookieIgnored: without a token there are no
// sessions, so a stray auth cookie is ignored and the owner is a fresh nz_anon's.
func TestUploadOwner_NoTokenMode_AuthCookieIgnored(t *testing.T) {
	t.Parallel()

	ah := auth.New("", nil, false)

	r := httptest.NewRequest("POST", "/api/sessions/upload", nil)
	r.AddCookie(&http.Cookie{
		Name:  auth.AuthCookieName,
		Value: "anything-can-go-here",
	})
	w := httptest.NewRecorder()
	owner, ok := uploadOwner(w, r, ah, false)
	if !ok || owner == "" {
		t.Fatalf("no-token-mode path failed: ok=%v owner=%q", ok, owner)
	}
	var sawAnon bool
	for _, c := range w.Result().Cookies() {
		if c.Name == anonCookieName {
			sawAnon = true
			break
		}
	}
	if !sawAnon {
		t.Fatalf("no nz_anon minted: the stray auth cookie was honoured, owner=%q", owner)
	}
}
