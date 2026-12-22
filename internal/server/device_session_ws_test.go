package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/naozhi/naozhi/internal/dashboard/auth"
	"github.com/naozhi/naozhi/internal/session"
)

func deviceServer(t *testing.T) (*Server, string) {
	t.Helper()
	srv := NewWithOptions(ServerOptions{
		Addr: ":0", Router: session.NewRouter(session.RouterConfig{}), Backend: "claude", DashboardToken: "secret",
	})
	t.Cleanup(srv.appCancel)
	url, cleanup := startWSServer(t, srv.hub)
	t.Cleanup(cleanup)
	return srv, url
}

func dialCookie(t *testing.T, url, cookie string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(url, http.Header{"Cookie": {auth.AuthCookieName + "=" + cookie}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

// closedWithin reports whether the server closes conn within d.
func closedWithin(conn *websocket.Conn, d time.Duration) bool {
	conn.SetReadDeadline(time.Now().Add(d))
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			ne, timeout := err.(interface{ Timeout() bool })
			return !timeout || !ne.Timeout()
		}
	}
}

// A device signed out loses the connection it has open, and only that one.
func TestSignOutClosesTheDevicesSockets(t *testing.T) {
	srv, url := deviceServer(t)
	lost, kept := signIn(t, srv.auth), signIn(t, srv.auth)
	lostConn, keptConn := dialCookie(t, url, lost), dialCookie(t, url, kept)
	waitFor(t, func() bool {
		n := 0
		for _, c := range []string{lost, kept} {
			n += len(srv.hub.subs.ownedBy(ownerKeyFromCookie(c)))
		}
		return n == 2
	})
	s, _ := srv.auth.Devices.Check(lost)
	if _, err := srv.auth.Devices.Revoke(s.ID); err != nil {
		t.Fatal(err)
	}
	if !closedWithin(lostConn, 5*time.Second) {
		t.Error("the signed-out device's socket stays open")
	}
	if closedWithin(keptConn, 200*time.Millisecond) {
		t.Error("the other device's socket was closed")
	}
}

// The two transports derive one owner from a session, and two devices never
// share it.
func TestSessionOwner_SameOnBothTransports(t *testing.T) {
	srv, _ := deviceServer(t)
	owners := map[string]bool{}
	for range 2 {
		cookie := signIn(t, srv.auth)
		r := httptest.NewRequest(http.MethodGet, "/ws", nil)
		r.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: cookie})
		ws, authed, _ := srv.hub.admit.deriveUploadOwner(httptest.NewRecorder(), r, "10.0.0.1")
		http, _ := uploadOwner(httptest.NewRecorder(), r, srv.auth, false)
		if !authed || ws != http || ws != ownerKeyFromCookie(cookie) {
			t.Errorf("ws owner %q (authed %v), http owner %q", ws, authed, http)
		}
		owners[ws] = true
	}
	if len(owners) != 2 {
		t.Error("two devices share an owner")
	}
}

// Signed out after the upgrade took the cookie and before the hub knew the
// connection, when CloseOwner cannot find it.
func TestSignOutDuringTheUpgrade(t *testing.T) {
	srv, _ := deviceServer(t)
	cookie := signIn(t, srv.auth)
	s, _ := srv.auth.Devices.Check(cookie)
	srv.hub.admit.upgrader.CheckOrigin = func(*http.Request) bool {
		if _, err := srv.auth.Devices.Revoke(s.ID); err != nil {
			t.Error(err)
		}
		return true
	}
	url, cleanup := startWSServer(t, srv.hub)
	defer cleanup()
	if !closedWithin(dialCookie(t, url, cookie), 5*time.Second) {
		t.Error("a connection of a signed-out session stays open")
	}
}

// A page whose session ended redials with no token; that does not use up the
// sign-in attempts of its address.
func TestRedialWithoutATokenIsNoGuess(t *testing.T) {
	srv, url := deviceServer(t)
	for range 10 {
		conn := dialCookie(t, url, "ended")
		if err := conn.WriteJSON(map[string]string{"type": "auth"}); err != nil {
			t.Fatal(err)
		}
		var m struct {
			Type string `json:"type"`
		}
		if err := conn.ReadJSON(&m); err != nil || m.Type != "auth_fail" {
			t.Fatalf("%q %v, want auth_fail", m.Type, err)
		}
	}
	if !srv.auth.LoginPeek("127.0.0.1") {
		t.Error("the address cannot sign in any more")
	}
}

// Start runs the devices' sweep, which ends expired sessions and retries
// failed saves; here it clears the sessions of an old dashboard token.
func TestStartSweepsTheDevices(t *testing.T) {
	dir := t.TempDir()
	open := func(token string) *Server {
		return NewWithOptions(ServerOptions{
			Addr: "127.0.0.1:0", Router: session.NewRouter(session.RouterConfig{}), Backend: "claude",
			DashboardToken: token, StateDir: dir,
		})
	}
	old := open("a")
	cookie := signIn(t, old.auth)
	old.appCancel()

	srv := open("b")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.Start(ctx) }()
	defer func() { cancel(); <-done }()
	waitFor(t, func() bool {
		again := open("a")
		defer again.appCancel()
		_, still := again.auth.Devices.Check(cookie)
		return !still
	})
}

// An ended session's cookie gets /health's public part only.
func TestHealth_EndedSession(t *testing.T) {
	srv, _ := deviceServer(t)
	cookie := signIn(t, srv.auth)
	get := func() string {
		r := httptest.NewRequest("GET", "/health", nil)
		r.AddCookie(&http.Cookie{Name: auth.AuthCookieName, Value: cookie})
		w := httptest.NewRecorder()
		srv.mux.ServeHTTP(w, r)
		return w.Body.String()
	}
	if !strings.Contains(get(), `"sessions"`) {
		t.Fatal("signed in: no sessions section")
	}
	s, _ := srv.auth.Devices.Check(cookie)
	if _, err := srv.auth.Devices.Revoke(s.ID); err != nil {
		t.Fatal(err)
	}
	if body := get(); strings.Contains(body, `"sessions"`) {
		t.Errorf("signed out: %s", body)
	}
}
