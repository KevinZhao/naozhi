package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// browser is a subscribed device with its private key.
type browser struct {
	key  *ecdh.PrivateKey
	auth []byte
	sub  Subscription
}

func newBrowser(t *testing.T, endpoint string) browser {
	t.Helper()
	key, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	auth := make([]byte, 16)
	_, _ = rand.Read(auth)
	return browser{key, auth, Subscription{
		Endpoint: endpoint, P256dh: b64.EncodeToString(key.PublicKey().Bytes()), Auth: b64.EncodeToString(auth),
	}}
}

// open decrypts what the push service was sent.
func (b browser) open(t *testing.T, body []byte) Message {
	t.Helper()
	salt, asPublic, sealed := body[:16], body[21:86], body[86:]
	peer, err := ecdh.P256().NewPublicKey(asPublic)
	if err != nil {
		t.Fatal(err)
	}
	shared, _ := b.key.ECDH(peer)
	ikm, _ := hkdf.Key(sha256.New, shared, b.auth, "WebPush: info\x00"+string(b.key.PublicKey().Bytes())+string(asPublic), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, sealed, nil)
	if err != nil {
		t.Fatalf("the browser cannot read it: %v", err)
	}
	var m Message
	if err := json.Unmarshal(bytes.TrimSuffix(plain, []byte{2}), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

type hit struct {
	path string
	head http.Header
	body []byte
}

// pushService is a fake one; answer picks each response.
type pushService struct {
	*httptest.Server
	mu   sync.Mutex
	hits []hit
}

func newPushService(t *testing.T, answer func(w http.ResponseWriter, r *http.Request, n int)) *pushService {
	t.Helper()
	p := &pushService{}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.hits = append(p.hits, hit{r.URL.Path, r.Header, body})
		n := len(p.hits)
		p.mu.Unlock()
		if answer == nil {
			w.WriteHeader(http.StatusCreated)
			return
		}
		answer(w, r, n)
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *pushService) got() []hit {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]hit(nil), p.hits...)
}

func newService(t *testing.T, dir string, p *pushService) *Service {
	t.Helper()
	s := New(dir)
	s.retryWait = time.Millisecond
	s.allow = func(string) error { return nil }
	if p != nil {
		s.client.Transport = p.Client().Transport
	}
	t.Cleanup(func() { s.Stop(t.Context()) })
	return s
}

func stopWithin(t *testing.T, s *Service, d time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	start := time.Now()
	s.Stop(ctx)
	if took := time.Since(start); took > d+2*time.Second {
		t.Errorf("Stop took %v", took)
	}
}

func TestPush_ReachesEveryDevice(t *testing.T) {
	p := newPushService(t, nil)
	s := newService(t, "", p)
	a, b := newBrowser(t, p.URL+"/a"), newBrowser(t, p.URL+"/b")
	for dev, br := range map[string]browser{"d1": a, "d2": b} {
		if err := s.Subscribe(dev, br.sub); err != nil {
			t.Fatal(err)
		}
	}
	want := Message{ID: "in_1", Title: "等你回答", Body: "a <b> & c", URL: "/dashboard#session=x&item=in_1", Badge: 3}
	s.Start()
	high := want
	high.High = true
	s.Push(high)
	stopWithin(t, s, 5*time.Second)
	hits := p.got()
	if len(hits) != 2 {
		t.Fatalf("%d requests, want 2", len(hits))
	}
	for _, h := range hits {
		br := map[string]browser{"/a": a, "/b": b}[h.path]
		if got := br.open(t, h.body); got != want {
			t.Errorf("%s got %+v", h.path, got)
		}
		if h.head.Get("Urgency") != "high" || h.head.Get("TTL") != "43200" || h.head.Get("Content-Encoding") != "aes128gcm" ||
			!strings.HasPrefix(h.head.Get("Authorization"), "vapid t=") {
			t.Errorf("headers %v", h.head)
		}
	}
	for _, r := range s.subs.list() {
		if r.LastOK.IsZero() {
			t.Error("delivery not noted")
		}
	}
	// After Stop a push is dropped, not a panic or a wait.
	s.Push(want)
}

func TestSend_Answers(t *testing.T) {
	status := func(code int, head, body string) func(http.ResponseWriter, *http.Request, int) {
		return func(w http.ResponseWriter, _ *http.Request, _ int) {
			if head != "" {
				k, v, _ := strings.Cut(head, ": ")
				w.Header().Set(k, v)
			}
			w.WriteHeader(code)
			_, _ = io.WriteString(w, body)
		}
	}
	for name, tc := range map[string]struct {
		answer func(http.ResponseWriter, *http.Request, int)
		tries  int
		kept   bool
		ok     bool
	}{
		"gone":          {status(410, "", ""), 1, false, false},
		"not found":     {status(404, "", ""), 1, false, false},
		"other key":     {status(400, "", `{"reason":"VapidPkHashMismatch"}`), 1, false, false},
		"bad token":     {status(403, "", `{"reason":"BadJwtToken"}`), 1, true, false},
		"broken":        {status(500, "", ""), 2, true, false},
		"busy":          {status(429, "Retry-After: 0", ""), 2, true, false},
		"busy for long": {status(429, "Retry-After: 61", ""), 1, true, false},
		"broken for once": {func(w http.ResponseWriter, _ *http.Request, n int) {
			w.WriteHeader(map[bool]int{true: 503, false: 201}[n == 1])
		}, 2, true, true},
		"redirect": {status(302, "Location: /elsewhere", ""), 1, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPushService(t, tc.answer)
			s := newService(t, "", p)
			if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
				t.Fatal(err)
			}
			s.now = func() time.Time { return time.Now().Add(settle) }
			s.broadcast(Message{Title: "x"})
			s.retries.Wait()
			if r, _ := s.subs.find("d", ""); r.LastOK.IsZero() == tc.ok {
				t.Errorf("last delivered %v, want ok %v", r.LastOK, tc.ok)
			}
			if n := len(p.got()); n != tc.tries {
				t.Errorf("%d attempts, want %d", n, tc.tries)
			}
			if _, kept := s.subs.find("d", ""); kept != tc.kept {
				t.Errorf("kept %v, want %v", kept, tc.kept)
			}
		})
	}
}

// The endpoint is the device's address: whoever reads the log must not learn it.
func TestSend_EndpointNotInErrorsOrLog(t *testing.T) {
	var logged bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	defer slog.SetDefault(old)
	p := newPushService(t, nil)
	s := newService(t, "", p)
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/secret-path").sub); err != nil {
		t.Fatal(err)
	}
	p.Close()
	err := s.Test("d", "")
	var un *Unreachable
	if !errors.As(err, &un) {
		t.Fatalf("err %v, want Unreachable", err)
	}
	s.broadcast(Message{Title: "x"})
	if strings.Contains(err.Error()+logged.String(), "secret-path") {
		t.Errorf("endpoint shown: %v\n%s", err, &logged)
	}
	if !strings.Contains(logged.String(), "not delivered") {
		t.Error("failures left no log line")
	}
}

func TestPush_NeverWaits(t *testing.T) {
	release := make(chan struct{})
	p := newPushService(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	s := newService(t, "", p)
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
		t.Fatal(err)
	}
	s.Start()
	start := time.Now()
	for range 3 * queueSize {
		s.Push(Message{Title: "x"})
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("Push waited %v on a stuck service", took)
	}
	// A stuck send does not hold a shutdown past its deadline.
	stopWithin(t, s, 50*time.Millisecond)
}

func TestSignedOutDeviceGetsNothing(t *testing.T) {
	p := newPushService(t, nil)
	s := newService(t, "", p)
	var mu sync.Mutex
	in := map[string]bool{"d": true}
	set := func(v bool) { mu.Lock(); in["d"] = v; mu.Unlock() }
	s.Bind(func(d string) bool { mu.Lock(); defer mu.Unlock(); return in[d] })
	sub := newBrowser(t, p.URL+"/a").sub

	if err := s.Subscribe("d", sub); err != nil {
		t.Fatal(err)
	}
	set(false) // ended, and its Drop has not run
	s.broadcast(Message{Title: "x"})
	if n := len(p.got()); n != 0 {
		t.Errorf("%d pushes to a signed-out device", n)
	}
	if len(s.subs.list()) != 0 {
		t.Error("its subscription is kept")
	}
	// A registration that was let in before the session ended.
	if err := s.Subscribe("d", sub); !errors.Is(err, ErrNotSubscribed) || len(s.subs.list()) != 0 {
		t.Errorf("late registration: %v, %d kept", err, len(s.subs.list()))
	}
	// One without a session does not count as signed in.
	if err := s.Subscribe("", sub); !errors.Is(err, ErrNotSubscribed) {
		t.Errorf("no session: %v", err)
	}
	set(true)
	if err := s.Subscribe("d", sub); err != nil {
		t.Fatal(err)
	}
	s.Drop("d")
	if len(s.subs.list()) != 0 {
		t.Error("Drop left it")
	}
}

func TestSubscribe_ReplacesAndReopens(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "webpush")
	s := newService(t, dir, nil)
	one, two := newBrowser(t, "https://x/1").sub, newBrowser(t, "https://x/2").sub
	for _, step := range []struct {
		dev string
		sub Subscription
	}{{"a", one}, {"a", two}, {"b", two}} {
		if err := s.Subscribe(step.dev, step.sub); err != nil {
			t.Fatal(err)
		}
		if n := len(s.subs.list()); n != 1 {
			t.Fatalf("%d subscriptions, want 1", n)
		}
	}
	path := filepath.Join(dir, "subscriptions.json")
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file %v %v", fi, err)
	}
	again := newService(t, dir, nil)
	if r, ok := again.subs.find("b", ""); !ok || r.Subscription != two {
		t.Errorf("reopened: %+v %v", r, ok)
	}
	// Sessions gone while the gateway was down are found at Bind.
	again.Bind(func(string) bool { return false })
	if n := len(newService(t, dir, nil).subs.list()); n != 0 {
		t.Errorf("%d left of ended sessions", n)
	}
}

func TestSubscribe_Cap(t *testing.T) {
	s := newService(t, "", nil)
	now := time.Now()
	s.now = func() time.Time { now = now.Add(time.Second); return now }
	sub := newBrowser(t, "https://x/").sub
	for i := range maxSubscriptions + 1 {
		sub.Endpoint = "https://x/" + strconv.Itoa(i)
		if err := s.Subscribe("d"+strconv.Itoa(i), sub); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			s.subs.delivered([]string{sub.Endpoint}, now.Add(time.Hour))
		}
	}
	_, first := s.subs.find("d0", "")
	_, second := s.subs.find("d1", "")
	if n := len(s.subs.list()); n != maxSubscriptions || !first || second {
		t.Errorf("%d kept, delivered one %v, idle one %v", n, first, second)
	}
}

func TestSubscribe_Refuses(t *testing.T) {
	s := New("")
	good := newBrowser(t, "").sub
	for _, ep := range []string{
		"https://web.push.apple.com/a", "https://fcm.googleapis.com/fcm/send/a", "https://jmt17.google.com/fcm/send/a",
		"https://updates.push.services.mozilla.com/wpush/v2/a", "https://wns2-by3p.notify.windows.com/w/?token=a",
	} {
		sub := good
		sub.Endpoint = ep
		if err := s.Subscribe("", sub); err != nil {
			t.Errorf("%s: %v", ep, err)
		}
	}
	for _, ep := range []string{
		"", "https://127.0.0.1/a", "https://169.254.169.254/latest", "https://localhost/a", "https://[::1]/a",
		"http://web.push.apple.com/a", "https://web.push.apple.com:8443/a", "https://web.push.apple.com:443/a",
		"https://web.push.apple.com.evil.com/a", "https://evilpush.apple.com/a", "https://.push.apple.com/a", "https://x.jmt17.google.com/a", "https://www.google.com/a", "https://u:p@web.push.apple.com/a",
		"https://evil.com/web.push.apple.com", "https://evil.com#.push.apple.com", "https://evil.com\\.push.apple.com/", "file:///etc/passwd",
		"https://web.push.apple.com/" + strings.Repeat("a", maxEndpoint),
	} {
		sub := good
		sub.Endpoint = ep
		if err := s.Subscribe("", sub); !errors.Is(err, ErrSubscription) {
			t.Errorf("%.60q: %v", ep, err)
		}
	}
	for name, sub := range map[string]Subscription{
		"no key":     {"https://web.push.apple.com/a", "", good.Auth},
		"off curve":  {"https://web.push.apple.com/a", b64.EncodeToString(make([]byte, 65)), good.Auth},
		"short auth": {"https://web.push.apple.com/a", good.P256dh, "AAAA"},
	} {
		if err := s.Subscribe("", sub); !errors.Is(err, ErrSubscription) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTest_OncePerInterval(t *testing.T) {
	p := newPushService(t, nil)
	s := newService(t, "", p)
	now := time.Now()
	s.now = func() time.Time { return now }
	if err := s.Test("d", ""); !errors.Is(err, ErrNotSubscribed) {
		t.Errorf("no subscription: %v", err)
	}
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
		t.Fatal(err)
	}
	if err := s.Test("d", ""); err != nil {
		t.Error(err)
	}
	if err := s.Test("d", ""); !errors.Is(err, ErrTooSoon) {
		t.Errorf("again at once: %v", err)
	}
	now = now.Add(testEvery)
	if err := s.Test("d", ""); err != nil {
		t.Error(err)
	}
}

// FCM may not know a subscription yet that was made a moment ago.
func TestSend_NewSubscriptionNotKnownYet(t *testing.T) {
	p := newPushService(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusGone) })
	s := newService(t, "", p)
	now := time.Now()
	s.now = func() time.Time { return now }
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
		t.Fatal(err)
	}
	var rej *Rejected
	if err := s.Test("d", ""); !errors.As(err, &rej) || rej.Gone {
		t.Errorf("err %v, want a refusal that does not end it", err)
	}
	r, kept := s.subs.find("d", "")
	if wait, _ := s.send(r, Message{}); !kept || wait < 0 {
		t.Errorf("kept %v, tried again after %v", kept, wait)
	}
	now = now.Add(settle)
	if err := s.Test("d", ""); !errors.As(err, &rej) || !rej.Gone {
		t.Errorf("a minute on: %v, want it ended", err)
	}
}

// A device whose service asks to wait holds up nobody else's next message.
func TestBroadcast_DoesNotWaitForARetry(t *testing.T) {
	p := newPushService(t, func(w http.ResponseWriter, r *http.Request, _ int) {
		if r.URL.Path == "/slow" {
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(http.StatusTooManyRequests)
		}
	})
	s := newService(t, "", p)
	for _, d := range []string{"slow", "fast"} {
		if err := s.Subscribe(d, newBrowser(t, p.URL+"/"+d).sub); err != nil {
			t.Fatal(err)
		}
	}
	s.Start()
	s.Push(Message{Title: "1"})
	s.Push(Message{Title: "2"})
	fast := func() (n int) {
		for _, h := range p.got() {
			if h.path == "/fast" {
				n++
			}
		}
		return n
	}
	for end := time.Now().Add(5 * time.Second); fast() < 2 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	if n := fast(); n != 2 {
		t.Errorf("%d messages on the other device, want 2", n)
	}
	// Nor does a waiting retry hold up a shutdown.
	start := time.Now()
	stopWithin(t, s, 20*time.Second)
	if took := time.Since(start); took > 5*time.Second {
		t.Errorf("Stop took %v", took)
	}
}

func TestSend_Normal(t *testing.T) {
	p := newPushService(t, nil)
	s := newService(t, "", p)
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
		t.Fatal(err)
	}
	s.broadcast(Message{Title: "x"})
	if h := p.got()[0].head; h.Get("Urgency") != "normal" || h.Get("TTL") != "14400" {
		t.Errorf("headers %v", h)
	}
}

// subscriptions.json may name any host, whoever wrote it: it is checked again
// before the gateway connects.
func TestSend_ChecksTheHostAgain(t *testing.T) {
	p := newPushService(t, nil)
	s := newService(t, "", p)
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
		t.Fatal(err)
	}
	s.allow = allowedEndpoint
	s.broadcast(Message{Title: "x"})
	if n := len(p.got()); n != 0 {
		t.Errorf("%d requests to a host that is no push service", n)
	}
}

// Sleep stops the monotonic clock but not a token's expiry.
func TestDefaultClockCountsSleep(t *testing.T) {
	if now := New("").now(); now != now.Round(0) {
		t.Error("the clock carries a monotonic reading")
	}
}

func TestSend_RefusedTokenIsSignedAgain(t *testing.T) {
	p := newPushService(t, func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusForbidden) })
	s := newService(t, "", p)
	if err := s.Subscribe("d", newBrowser(t, p.URL+"/a").sub); err != nil {
		t.Fatal(err)
	}
	s.broadcast(Message{Title: "x"})
	s.broadcast(Message{Title: "x"})
	if h := p.got(); len(h) != 2 || h[0].head.Get("Authorization") == h[1].head.Get("Authorization") {
		t.Errorf("%d requests, the second under the refused token", len(h))
	}
}

// The file ends up as the store is, however the saves interleave.
func TestSaves_LastOneWins(t *testing.T) {
	for range 20 {
		dir := t.TempDir()
		s := newService(t, dir, nil)
		sub := newBrowser(t, "").sub
		var wg sync.WaitGroup
		for i := range 8 {
			own := sub
			own.Endpoint = "https://x/" + strconv.Itoa(i)
			wg.Go(func() {
				_ = s.Subscribe("d"+strconv.Itoa(i), own)
				if i%2 == 0 {
					s.Drop("d" + strconv.Itoa(i))
				}
			})
		}
		wg.Wait()
		if got := len(openStore(filepath.Join(dir, "subscriptions.json")).list()); got != 4 {
			t.Fatalf("%d on disk, want 4", got)
		}
	}
}

// By the time of a second attempt a newer message has set the icon's number,
// or the user has turned push off.
func TestRetry_AfterThingsMovedOn(t *testing.T) {
	p := newPushService(t, nil)
	s := newService(t, "", p)
	br := newBrowser(t, p.URL+"/a")
	if err := s.Subscribe("d", br.sub); err != nil {
		t.Fatal(err)
	}
	r, _ := s.subs.find("d", "")
	s.Push(Message{Title: "newer", Badge: 2})
	s.retry(r, Message{Title: "older", Badge: 1}, 0)
	if h := p.got(); len(h) != 1 || br.open(t, h[0].body).Badge != 2 {
		t.Errorf("%d requests, want one with badge 2", len(h))
	}
	s.Unsubscribe("d", "")
	s.retry(r, Message{Title: "older"}, 0)
	if n := len(p.got()); n != 1 {
		t.Error("sent after push was turned off")
	}
}
