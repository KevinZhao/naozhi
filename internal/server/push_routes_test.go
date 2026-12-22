package server

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/naozhi/naozhi/internal/dashboard/auth"
	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/webpush"
)

func pushServer(t *testing.T, token string) (srv *Server, dir string) {
	t.Helper()
	dir = t.TempDir()
	srv = NewWithOptions(ServerOptions{
		Addr: ":0", Router: session.NewRouter(session.RouterConfig{}), Backend: "claude",
		DashboardToken: token, WebPush: webpush.New(dir),
	})
	t.Cleanup(srv.appCancel)
	return srv, dir
}

func remembered(t *testing.T, a *auth.Handlers, remember bool) (cookie string) {
	t.Helper()
	cookie, _, err := a.Devices.Issue("iPhone", remember, true, "")
	if err != nil {
		t.Fatal(err)
	}
	return cookie
}

func pushCall(srv *Server, method, path, cookie, origin, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://127.0.0.1:8180"+path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:5000"
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: cookie})
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, r)
	return w
}

func subscriptionBody(t *testing.T, endpoint string) string {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.RawURLEncoding
	data, _ := json.Marshal(webpush.Subscription{
		Endpoint: endpoint, P256dh: b64.EncodeToString(key.PublicKey().Bytes()), Auth: b64.EncodeToString(make([]byte, 16)),
	})
	return string(data)
}

func TestPushRoutes_OnlyASignedInDeviceThatStays(t *testing.T) {
	srv, _ := pushServer(t, "secret")
	stay, brief := remembered(t, srv.auth, true), remembered(t, srv.auth, false)
	body := subscriptionBody(t, "https://web.push.apple.com/abc")

	var st struct {
		Key      string `json:"key"`
		Eligible bool   `json:"eligible"`
	}
	for cookie, want := range map[string]bool{stay: true, brief: false} {
		w := pushCall(srv, "GET", "/api/push", cookie, "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &st); err != nil || st.Eligible != want || len(st.Key) != 87 {
			t.Errorf("status %d %s, want eligible %v", w.Code, w.Body, want)
		}
	}
	for name, tc := range map[string]struct {
		cookie, origin, body string
		want                 int
	}{
		"signed out":     {"", "", body, 401},
		"not remembered": {brief, "", body, 403},
		"cross origin":   {stay, "https://evil.example", body, 403},
		"other host":     {stay, "", subscriptionBody(t, "https://169.254.169.254/latest"), 400},
		"not JSON":       {stay, "", "{", 400},
		"good":           {stay, "", body, 200},
	} {
		if w := pushCall(srv, "PUT", "/api/push/subscription", tc.cookie, tc.origin, tc.body); w.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, w.Code, w.Body, tc.want)
		}
	}
	r := httptest.NewRequest("PUT", "http://127.0.0.1:8180/api/push/subscription", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	srv.mux.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("bearer: %d, want 403", w.Code)
	}
}

// Signing a device out ends its pushes, and leaves the other's.
func TestPushRoutes_SignOutEndsThem(t *testing.T) {
	srv, dir := pushServer(t, "secret")
	a, b := remembered(t, srv.auth, true), remembered(t, srv.auth, true)
	for cookie, ep := range map[string]string{a: "a", b: "b"} {
		if w := pushCall(srv, "PUT", "/api/push/subscription", cookie, "", subscriptionBody(t, "https://web.push.apple.com/"+ep)); w.Code != 200 {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	s, _ := srv.auth.Devices.Check(a)
	if _, err := srv.auth.Devices.Revoke(s.ID); err != nil {
		t.Fatal(err)
	}
	// What the next start would load.
	left := webpush.New(dir)
	other, _ := srv.auth.Devices.Check(b)
	var asked []string
	left.Bind(func(id string) bool { asked = append(asked, id); return true })
	if len(asked) != 1 || asked[0] != other.ID {
		t.Errorf("subscriptions left of %v, want only %s", asked, other.ID)
	}
}

// Without a dashboard token there are no sessions: the endpoint names the
// browser.
func TestPushRoutes_NoToken(t *testing.T) {
	srv, _ := pushServer(t, "")
	body := subscriptionBody(t, "https://web.push.apple.com/abc")
	if w := pushCall(srv, "PUT", "/api/push/subscription", "", "", body); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := pushCall(srv, "DELETE", "/api/push/subscription", "", "", `{"endpoint":"https://web.push.apple.com/abc","p256dh":"","auth":""}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if w := pushCall(srv, "POST", "/api/push/test", "", "", body); w.Code != http.StatusConflict {
		t.Errorf("after DELETE a test answers %d %s, want 409", w.Code, w.Body)
	}
}

func TestPushRoutes_NotWired(t *testing.T) {
	srv := NewWithOptions(ServerOptions{Addr: ":0", Router: session.NewRouter(session.RouterConfig{}), Backend: "claude"})
	t.Cleanup(srv.appCancel)
	if w := pushCall(srv, "GET", "/api/push", "", "", ""); w.Code != http.StatusServiceUnavailable {
		t.Errorf("%d, want 503", w.Code)
	}
}

// The service itself asks whether a session is still in, before each send: a
// subscription may outlast the sign-out that should have dropped it.
func TestPushService_AsksTheSessions(t *testing.T) {
	dir := t.TempDir()
	first := webpush.New(dir)
	var sub webpush.Subscription
	if err := json.Unmarshal([]byte(subscriptionBody(t, "https://web.push.apple.com/abc")), &sub); err != nil {
		t.Fatal(err)
	}
	if err := first.Subscribe("ended", sub); err != nil {
		t.Fatal(err)
	}
	svc := webpush.New(dir)
	srv := NewWithOptions(ServerOptions{
		Addr: ":0", Router: session.NewRouter(session.RouterConfig{}), Backend: "claude", DashboardToken: "secret", WebPush: svc,
	})
	t.Cleanup(srv.appCancel)
	if err := svc.Test("ended", ""); !errors.Is(err, webpush.ErrNotSubscribed) {
		t.Errorf("the start kept it: %v", err)
	}
	if err := svc.Subscribe("ended", sub); !errors.Is(err, webpush.ErrNotSubscribed) {
		t.Errorf("registered for no session: %v", err)
	}
}
