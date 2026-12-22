package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/dashboard/auth/devices"
)

func memStore() *devices.Store { return devices.Open(devices.Config{}) }

// clock is a settable time for a store.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func authAt(c *clock) *Handlers {
	return New("secret", devices.Open(devices.Config{Token: "secret", Now: c.now}), false)
}

// login posts body and returns the auth cookie it set, nil for none.
func login(t *testing.T, a *Handlers, body string, edit func(*http.Request)) *http.Cookie {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://naozhi.example/api/auth/login", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	a.HandleLogin(w, r)
	return authCookie(w)
}

// authCookie is the auth cookie a browser is left with after w: the last one.
func authCookie(w *httptest.ResponseRecorder) *http.Cookie {
	var last *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == AuthCookieName {
			last = c
		}
	}
	return last
}

func do(h http.Handler, method, path, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://naozhi.example"+path, nil)
	if cookie != "" {
		r.AddCookie(&http.Cookie{Name: AuthCookieName, Value: cookie})
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// routes mounts the session endpoints as the server does, behind RequireAuth.
func routes(a *Handlers) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range a.Routes() {
		mux.HandleFunc(rt.Pattern, a.RequireAuth(rt.Handler))
	}
	return mux
}

func TestLogin_Lifetime(t *testing.T) {
	for _, c := range []struct {
		body string
		want time.Duration
	}{
		{`{"token":"secret"}`, time.Hour}, // #2074: short unless asked for
		{`{"token":"secret","remember":false}`, time.Hour},
		{`{"token":"secret","remember":true}`, 30 * 24 * time.Hour},
	} {
		got := login(t, authAt(&clock{time.Now()}), c.body, nil)
		if got == nil || got.MaxAge != int(c.want/time.Second) {
			t.Errorf("%s: cookie %+v, want Max-Age %v", c.body, got, c.want)
			continue
		}
		if !got.HttpOnly || got.SameSite != http.SameSiteStrictMode || got.Path != "/" {
			t.Errorf("%s: cookie attributes %+v", c.body, got)
		}
	}
}

// Two sign-ins never share a cookie, and one store's cookie means nothing to
// another's (#470).
func TestLogin_EachDeviceItsOwnCookie(t *testing.T) {
	c := &clock{time.Now()}
	a, b := authAt(c), authAt(c)
	one, two := login(t, a, `{"token":"secret"}`, nil), login(t, a, `{"token":"secret"}`, nil)
	if one.Value == two.Value {
		t.Fatal("two devices got the same cookie")
	}
	r := httptest.NewRequest(http.MethodGet, "/api/x", nil)
	r.AddCookie(one)
	if !a.IsAuthenticated(r) || b.IsAuthenticated(r) {
		t.Errorf("own store %v, other store %v; want true, false", a.IsAuthenticated(r), b.IsAuthenticated(r))
	}
}

// Behind a CDN whose hop to us is plain http, X-Forwarded-Proto says http
// while the browser is on https.
func TestLogin_SecureFollowsTheBrowsersOrigin(t *testing.T) {
	for _, c := range []struct {
		origin, proto string
		want          bool
	}{
		{"https://naozhi.example", "http", true},
		{"https://naozhi.example", "https", true},
		{"http://naozhi.example", "http", false},
		{"", "https", true},
		{"", "", false},
	} {
		clk := &clock{time.Now()}
		a := authAt(clk)
		a.TrustedProxy = true
		got := login(t, a, `{"token":"secret","remember":true}`, func(r *http.Request) {
			r.Header.Set("X-Forwarded-For", "203.0.113.9")
			r.Header.Set("X-Forwarded-Proto", c.proto)
			if c.origin != "" {
				r.Header.Set("Origin", c.origin)
			}
		})
		if got == nil || got.Secure != c.want {
			t.Errorf("origin %q proto %q: cookie %+v, want Secure %v", c.origin, c.proto, got, c.want)
			continue
		}
		clk.t = clk.t.Add(48 * time.Hour)
		if again := authCookie(do(routes(a), "GET", "/api/auth/devices", got.Value)); again == nil || again.Secure != c.want {
			t.Errorf("origin %q proto %q: renewed cookie %+v, want Secure %v", c.origin, c.proto, again, c.want)
		}
	}
}

func TestRequireAuth_RenewsTheCookieInUse(t *testing.T) {
	clk := &clock{time.Now()}
	a := authAt(clk)
	h := routes(a)
	c := login(t, a, `{"token":"secret"}`, nil)

	if got := authCookie(do(h, "GET", "/api/auth/devices", c.Value)); got != nil {
		t.Errorf("renewed right after the login: %+v", got)
	}
	// In use every 40 minutes, it outlives its hour many times over.
	for range 6 {
		clk.t = clk.t.Add(40 * time.Minute)
		w := do(h, "GET", "/api/auth/devices", c.Value)
		got := authCookie(w)
		if w.Code != http.StatusOK || got == nil || got.Value != c.Value || got.MaxAge != 3600 {
			t.Fatalf("status %d cookie %+v, want the same cookie for another hour", w.Code, got)
		}
	}
	clk.t = clk.t.Add(61 * time.Minute)
	w := do(h, "GET", "/api/auth/devices", c.Value)
	if w.Code != http.StatusUnauthorized || authCookie(w) != nil {
		t.Errorf("an hour unused: status %d cookie %+v, want 401 and none", w.Code, authCookie(w))
	}
}

// Only a cookie session is handed a cookie.
func TestRequireAuth_NoCookieForOthers(t *testing.T) {
	bearer := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/x", nil)
	bearer.Header.Set("Authorization", "Bearer secret")
	forged := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/x", nil)
	forged.AddCookie(&http.Cookie{Name: AuthCookieName, Value: "forged"})
	for _, c := range []struct {
		name string
		a    *Handlers
		r    *http.Request
		want int
	}{
		{"bearer", New("secret", memStore(), false), bearer, http.StatusOK},
		{"forged cookie", New("secret", memStore(), false), forged, http.StatusUnauthorized},
		{"no token configured", New("", memStore(), false), forged, http.StatusOK},
	} {
		w := httptest.NewRecorder()
		c.a.RequireAuth(func(w http.ResponseWriter, _ *http.Request) {})(w, c.r)
		if w.Code != c.want || authCookie(w) != nil {
			t.Errorf("%s: status %d cookie %+v, want %d and none", c.name, w.Code, authCookie(w), c.want)
		}
	}
}

func listed(t *testing.T, h http.Handler, cookie string) (rows []deviceRow) {
	t.Helper()
	var body struct {
		Enabled bool        `json:"enabled"`
		Devices []deviceRow `json:"devices"`
	}
	w := do(h, "GET", "/api/auth/devices", cookie)
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.Enabled {
		t.Fatalf("list: %d %s", w.Code, w.Body)
	}
	return body.Devices
}

func TestDevices_ListAndSignOut(t *testing.T) {
	a := authAt(&clock{time.Now()})
	h := routes(a)
	phone := login(t, a, `{"token":"secret","remember":true}`, func(r *http.Request) {
		r.Header.Set("User-Agent", "Mozilla/5.0 (iPhone; CPU iPhone OS 26_1 like Mac OS X) <script>")
	}).Value
	mac := login(t, a, `{"token":"secret"}`, nil).Value

	var phoneID, macID string
	for _, d := range listed(t, h, phone) {
		if d.Current {
			phoneID = d.ID
			if d.Name != "iPhone" || !d.Remember {
				t.Errorf("own row %+v, want a remembered iPhone", d)
			}
		} else {
			macID = d.ID
		}
	}
	if w := do(h, "DELETE", "/api/auth/devices/"+macID, phone); w.Code != http.StatusOK || authCookie(w) != nil {
		t.Errorf("sign out the other: %d, cookie %+v", w.Code, authCookie(w))
	}
	if w := do(h, "GET", "/api/auth/devices", mac); w.Code != http.StatusUnauthorized {
		t.Errorf("signed-out device: %d, want 401", w.Code)
	}
	if w := do(h, "DELETE", "/api/auth/devices/"+macID, phone); w.Code != http.StatusNotFound {
		t.Errorf("sign out twice: %d, want 404", w.Code)
	}
	w := do(h, "DELETE", "/api/auth/devices/"+phoneID, phone)
	if c := authCookie(w); w.Code != http.StatusOK || c == nil || c.MaxAge >= 0 {
		t.Errorf("sign out this one: %d, cookie %+v; want it removed", w.Code, c)
	}
}

func TestDevices_SignOutOthers(t *testing.T) {
	a := authAt(&clock{time.Now()})
	h := routes(a)
	keep := login(t, a, `{"token":"secret"}`, nil).Value
	other := login(t, a, `{"token":"secret"}`, nil).Value
	if w := do(h, "POST", "/api/auth/devices/revoke-others", keep); w.Code != http.StatusOK {
		t.Fatalf("revoke-others: %d %s", w.Code, w.Body)
	}
	if rows := listed(t, h, keep); len(rows) != 1 || !rows[0].Current {
		t.Errorf("left: %+v, want only this device", rows)
	}
	if w := do(h, "GET", "/api/auth/devices", other); w.Code != http.StatusUnauthorized {
		t.Errorf("other device: %d, want 401", w.Code)
	}
}

// Signing in again on a device replaces its session instead of adding a row.
func TestLogin_ReplacesTheSessionItCarries(t *testing.T) {
	a := authAt(&clock{time.Now()})
	first := login(t, a, `{"token":"secret"}`, nil)
	second := login(t, a, `{"token":"secret","remember":true}`, func(r *http.Request) { r.AddCookie(first) })
	if rows := listed(t, routes(a), second.Value); len(rows) != 1 {
		t.Errorf("rows %+v, want one", rows)
	}
	// A wrong token ends nothing.
	login(t, a, `{"token":"nope"}`, func(r *http.Request) { r.AddCookie(second) })
	if rows := listed(t, routes(a), second.Value); len(rows) != 1 {
		t.Errorf("rows after a failed login %+v, want one", rows)
	}
}

// The cookie that removes a TLS session's one is Secure too, whatever scheme
// the proxy names on this request: browsers refuse to let a plain one replace it.
func TestDevices_RemovalKeepsSecure(t *testing.T) {
	a := authAt(&clock{time.Now()})
	h := routes(a)
	c := login(t, a, `{"token":"secret"}`, func(r *http.Request) { r.Header.Set("Origin", "https://"+r.Host) })
	id := listed(t, h, c.Value)[0].ID
	if gone := authCookie(do(h, "DELETE", "/api/auth/devices/"+id, c.Value)); gone == nil || !gone.Secure {
		t.Errorf("removal cookie %+v, want Secure", gone)
	}
}
