// Package webpush sends notifications to the browsers that subscribed to
// them (docs/rfc/web-push.md), the only way to reach an installed dashboard
// that is closed: RFC 8030 delivery, RFC 8291 encryption, RFC 8292 identity.
//
// It decides nothing about what is worth a push; internal/notify does.
package webpush

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

const (
	queueSize   = 64
	parallel    = 4
	sendTimeout = 10 * time.Second
	// retryWait is how long a failed send waits for its one retry when the
	// service names no time; one longer than maxRetryWait is given up.
	retryWait    = 2 * time.Second
	maxRetryWait = time.Minute
	testEvery    = 10 * time.Second
	// settle is how long a new subscription may be answered 404 or 410 before
	// the service knows it: FCM does that now and then for about a minute.
	settle     = time.Minute
	settleWait = 5 * time.Second

	ttlHigh = 12 * time.Hour
	ttl     = 4 * time.Hour
)

var (
	// ErrNotSubscribed: the device has no subscription.
	ErrNotSubscribed = errors.New("webpush: not subscribed")
	// ErrTooSoon: the device had a test push within testEvery.
	ErrTooSoon = errors.New("webpush: tested a moment ago")
)

// Message is one notification as sw.js reads it.
type Message struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	URL   string `json:"url"` // path and fragment on the dashboard's origin
	Badge int    `json:"badge"`
	// KeepBadge leaves the icon's number as it is; Badge says nothing then.
	KeepBadge bool `json:"keep_badge,omitempty"`
	// High is for what waits on the user: delivered at once even to a phone
	// saving power, and kept longer for one that is off.
	High bool `json:"-"`
}

// Rejected is a push service's refusal.
type Rejected struct {
	Host   string
	Status int
	Reason string // Apple's, "" when none was given
	// Gone: the subscription has ended and was removed.
	Gone bool
}

func (e *Rejected) Error() string {
	return fmt.Sprintf("webpush: %s answered %d %s", e.Host, e.Status, e.Reason)
}

// Unreachable is a push service that could not be asked.
type Unreachable struct {
	Host string
	Err  error
}

func (e *Unreachable) Error() string { return fmt.Sprintf("webpush: %s: %v", e.Host, e.Err) }
func (e *Unreachable) Unwrap() error { return e.Err }

// Service owns the subscriptions and sends to them. Safe for concurrent use.
type Service struct {
	vapidPath string
	subs      *store
	queue     chan Message
	client    *http.Client
	allow     func(endpoint string) error
	now       func() time.Time
	retryWait time.Duration

	ctx    context.Context // ends the sends in flight
	cancel context.CancelFunc
	stop   chan struct{}
	done   chan struct{}
	// retries are the sends waiting for a second attempt; run waits for them.
	retries sync.WaitGroup

	mu      sync.Mutex
	started bool
	stopped bool
	badge   int // of the newest message
	live    func(device string) bool
	tested  map[string]time.Time

	keyMu sync.Mutex
	key   *vapid
}

// New returns a Service keeping its files in dir ("" keeps them in memory).
// It sends once Start is called.
func New(dir string) *Service {
	s := &Service{
		queue: make(chan Message, queueSize),
		allow: allowedEndpoint,
		// Without the monotonic reading, which stands still while the host
		// sleeps: an expired token would pass for a fresh one in the morning.
		now:       func() time.Time { return time.Now().Round(0) },
		retryWait: retryWait,
		stop:      make(chan struct{}),
		done:      make(chan struct{}),
		tested:    map[string]time.Time{},
		client: &http.Client{
			Timeout:       sendTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	path := ""
	if dir != "" {
		s.vapidPath = filepath.Join(dir, "vapid.json")
		path = filepath.Join(dir, "subscriptions.json")
	}
	s.subs = openStore(path)
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s
}

// Bind sets the check of whether a login session is still signed in, and
// drops the subscriptions of those that are not. live is nil without a
// dashboard token: there are no sessions then. Call it before Start.
func (s *Service) Bind(live func(device string) bool) {
	s.mu.Lock()
	s.live = live
	s.mu.Unlock()
	if n := s.subs.drop(func(r record) bool { return !s.signedIn(r.Device) }); n > 0 {
		slog.Info("webpush: subscriptions of ended sessions removed", "count", n)
	}
}

func (s *Service) signedIn(device string) bool {
	s.mu.Lock()
	live := s.live
	s.mu.Unlock()
	return live == nil || device != "" && live(device)
}

// Start sends what is queued, on its own goroutine until Stop.
func (s *Service) Start() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true
	go s.run()
}

// Stop finishes what is queued, without second attempts, or gives it up when ctx is
// done. A Push after it is dropped.
func (s *Service) Stop(ctx context.Context) {
	s.mu.Lock()
	first, started := !s.stopped, s.started
	s.stopped = true
	s.mu.Unlock()
	if first {
		close(s.stop)
	}
	if started {
		select {
		case <-s.done:
		case <-ctx.Done():
			slog.Warn("webpush: stopped with pushes unsent")
		}
	}
	s.cancel()
}

// Push queues m for every subscription. It never waits: with the queue full,
// or once stopped, m is dropped.
func (s *Service) Push(m Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		slog.Warn("webpush: dropped, stopping", "id", m.ID)
		return
	}
	s.badge = m.Badge
	select {
	case s.queue <- m:
	default:
		slog.Warn("webpush: dropped, queue full", "id", m.ID)
	}
}

func (s *Service) run() {
	defer close(s.done)
	defer s.retries.Wait()
	for {
		select {
		case m := <-s.queue:
			s.broadcast(m)
		case <-s.stop:
			// Nothing is queued after stop: Push checks it under mu.
			for {
				select {
				case m := <-s.queue:
					s.broadcast(m)
				default:
					return
				}
			}
		}
	}
}

// broadcast sends m to every subscription and waits for all of them, but not
// for a second attempt: one slow device must not hold up the next message.
func (s *Service) broadcast(m Message) {
	var (
		wg  sync.WaitGroup
		sem = make(chan struct{}, parallel)
		mu  sync.Mutex
		ok  []string
	)
	for _, r := range s.subs.list() {
		wg.Go(func() {
			sem <- struct{}{}
			defer func() { <-sem }()
			if wait, err := s.send(r, m); err != nil {
				slog.Warn("webpush: not delivered", "id", m.ID, "device", r.Device, "err", err, "retry", wait >= 0)
				if wait >= 0 {
					s.retries.Go(func() { s.retry(r, m, wait) })
				}
				return
			}
			mu.Lock()
			ok = append(ok, r.Endpoint)
			mu.Unlock()
		})
	}
	wg.Wait()
	s.subs.delivered(ok, s.now())
}

// retry is the second and last attempt at a send, wait from now.
func (s *Service) retry(r record, m Message, wait time.Duration) {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-t.C:
	case <-s.stop:
		slog.Warn("webpush: given up, stopping", "id", m.ID, "device", r.Device)
		return
	}
	// Turned off, or subscribed anew, meanwhile.
	if now, ok := s.subs.find(r.Device, r.Endpoint); !ok || now.Endpoint != r.Endpoint {
		return
	}
	// A newer message may have arrived first; the icon keeps its number.
	s.mu.Lock()
	m.Badge = s.badge
	s.mu.Unlock()
	if _, err := s.send(r, m); err != nil {
		slog.Warn("webpush: given up", "id", m.ID, "device", r.Device, "err", err)
		return
	}
	s.subs.delivered([]string{r.Endpoint}, s.now())
}

// send makes one attempt at r; wait is how long to leave before another,
// negative when none would help. A subscription found ended, by its session or
// by the service, is removed.
func (s *Service) send(r record, m Message) (wait time.Duration, err error) {
	if !s.signedIn(r.Device) {
		s.remove(r, "session ended")
		return -1, ErrNotSubscribed
	}
	wait, err = s.post(r, m)
	var rej *Rejected
	if errors.As(err, &rej) && rej.Gone {
		s.remove(r, "ended by the push service")
	}
	if wait > maxRetryWait {
		wait = -1
	}
	return wait, err
}

func (s *Service) remove(r record, why string) {
	if s.subs.drop(func(o record) bool { return o.Endpoint == r.Endpoint && o.Device == r.Device }) > 0 {
		slog.Info("webpush: subscription removed", "device", r.Device, "why", why)
	}
}

// post makes one attempt. wait is how long to leave before another, negative
// when another would not help. No error carries the endpoint: whoever knows
// it can address the device.
func (s *Service) post(r record, m Message) (wait time.Duration, err error) {
	if err := s.allow(r.Endpoint); err != nil {
		return -1, err
	}
	u, err := url.Parse(r.Endpoint)
	if err != nil {
		return -1, ErrSubscription
	}
	uaPublic, auth, err := r.keys()
	if err != nil {
		return -1, err
	}
	key, err := s.vapid()
	if err != nil {
		return -1, err
	}
	authorization, err := key.authorization(r.Endpoint, s.now())
	if err != nil {
		return -1, err
	}
	var plain bytes.Buffer
	enc := json.NewEncoder(&plain)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(m); err != nil {
		return -1, err
	}
	body, err := encrypt(plain.Bytes(), uaPublic, auth)
	if err != nil {
		return -1, err
	}
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, r.Endpoint, bytes.NewReader(body))
	if err != nil {
		return -1, ErrSubscription
	}
	urgency, keep := "normal", ttl
	if m.High {
		urgency, keep = "high", ttlHigh
	}
	req.Header.Set("Authorization", authorization)
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", strconv.Itoa(int(keep/time.Second)))
	req.Header.Set("Urgency", urgency)
	resp, err := s.client.Do(req)
	if err != nil {
		// *url.Error repeats the whole URL.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return s.retryWait, &Unreachable{Host: u.Host, Err: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return 0, nil
	}
	rej := &Rejected{Host: u.Host, Status: resp.StatusCode, Reason: reason(resp.Body)}
	switch {
	case resp.StatusCode/100 == 4 && rej.Reason == "VapidPkHashMismatch":
		rej.Gone = true
	case resp.StatusCode == http.StatusNotFound, resp.StatusCode == http.StatusGone:
		if s.now().Sub(r.Created) < settle {
			return settleWait, rej
		}
		rej.Gone = true
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		key.forget(r.Endpoint)
	}
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
		return s.retryAfter(resp.Header.Get("Retry-After")), rej
	}
	return -1, rej
}

// reason reads Apple's {"reason": …} from a refusal.
func reason(body io.Reader) string {
	data, _ := io.ReadAll(io.LimitReader(body, 1<<10))
	var v struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(data, &v) != nil || len(v.Reason) > 64 {
		return ""
	}
	return v.Reason
}

func (s *Service) retryAfter(h string) time.Duration {
	if sec, err := strconv.Atoi(h); err == nil && sec >= 0 {
		// Capped so the product cannot overflow; past the limit either way.
		return time.Duration(min(sec, 3600)) * time.Second
	}
	if at, err := http.ParseTime(h); err == nil {
		return max(at.Sub(s.now()), 0)
	}
	return s.retryWait
}

// vapid returns the key, read or made on first use: a gateway no browser
// subscribed to keeps none. An unusable file is reported on every use and
// never replaced, which would end every subscription.
func (s *Service) vapid() (*vapid, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.key == nil {
		key, err := openVAPID(s.vapidPath)
		if err != nil {
			slog.Error("webpush: off, its key cannot be used", "err", err)
			return nil, err
		}
		s.key = key
	}
	return s.key, nil
}

// Key is the public key browsers subscribe with, base64url.
func (s *Service) Key() (string, error) {
	key, err := s.vapid()
	if err != nil {
		return "", err
	}
	return b64.EncodeToString(key.public), nil
}

// Subscribe registers sub for a login session ("" without a dashboard token)
// in place of the one it had.
func (s *Service) Subscribe(device string, sub Subscription) error {
	if err := s.allow(sub.Endpoint); err != nil {
		return err
	}
	if _, _, err := sub.keys(); err != nil {
		return err
	}
	if s.subs.put(device, sub, s.now()) {
		slog.Info("webpush: subscribed", "device", device)
	}
	// The session may have ended since the request was let in, its Drop
	// finding nothing yet.
	if !s.signedIn(device) {
		s.Drop(device)
		return ErrNotSubscribed
	}
	return nil
}

// Unsubscribe removes the device's subscription or, without a login session,
// that of endpoint.
func (s *Service) Unsubscribe(device, endpoint string) {
	if s.subs.drop(func(r record) bool { return mine(r, device, endpoint) }) > 0 {
		slog.Info("webpush: unsubscribed", "device", device)
	}
}

// Drop removes what an ended login session subscribed.
func (s *Service) Drop(device string) {
	if device != "" {
		s.Unsubscribe(device, "")
	}
}

// Test sends one device a test notification and returns what came of it.
func (s *Service) Test(device, endpoint string) error {
	r, ok := s.subs.find(device, endpoint)
	if !ok {
		return ErrNotSubscribed
	}
	now := s.now()
	s.mu.Lock()
	for ep, at := range s.tested {
		if now.Sub(at) >= testEvery {
			delete(s.tested, ep)
		}
	}
	_, soon := s.tested[r.Endpoint]
	if !soon {
		s.tested[r.Endpoint] = now
	}
	s.mu.Unlock()
	if soon {
		return ErrTooSoon
	}
	m := Message{ID: "test", Title: "测试通知", Body: "这台设备能收到推送", URL: "/dashboard", KeepBadge: true}
	if _, err := s.send(r, m); err != nil {
		slog.Warn("webpush: test not delivered", "device", r.Device, "err", err)
		// Nothing was shown, so there is nothing to wait for.
		s.mu.Lock()
		delete(s.tested, r.Endpoint)
		s.mu.Unlock()
		return err
	}
	s.subs.delivered([]string{r.Endpoint}, now)
	return nil
}
