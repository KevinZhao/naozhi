package webpush

import (
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/osutil/jsonfile"
)

const (
	// maxSubscriptions caps the store; the one longest without a delivered
	// push makes room.
	maxSubscriptions = 32
	maxEndpoint      = 1024
	maxFileBytes     = 256 << 10
)

// ErrSubscription marks a subscription that is refused as it stands.
var ErrSubscription = errors.New("webpush: subscription not accepted")

// Subscription is what the browser's PushManager hands out.
type Subscription struct {
	Endpoint string `json:"endpoint"`
	P256dh   string `json:"p256dh"` // base64url
	Auth     string `json:"auth"`   // base64url
}

// keys are the decoded key material.
func (s Subscription) keys() (uaPublic, auth []byte, err error) {
	if uaPublic, err = b64.DecodeString(s.P256dh); err == nil {
		_, err = ecdh.P256().NewPublicKey(uaPublic)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("%w: p256dh: %w", ErrSubscription, err)
	}
	if auth, err = b64.DecodeString(s.Auth); err != nil || len(auth) != 16 {
		return nil, nil, fmt.Errorf("%w: auth is not 16 octets", ErrSubscription)
	}
	return uaPublic, auth, nil
}

// pushHosts are the push services of the browsers. Anything else is refused:
// the gateway posts to this URL from inside its own network. jmt17 is what
// Chrome hands out off its stable channel, and lately on some Android phones.
var pushHosts = []string{"*.push.apple.com", "fcm.googleapis.com", "jmt17.google.com", "*.push.services.mozilla.com", "*.notify.windows.com"}

// allowedEndpoint checks an endpoint against pushHosts.
func allowedEndpoint(endpoint string) error {
	u, err := url.Parse(endpoint)
	if err != nil || len(endpoint) > maxEndpoint || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
		return fmt.Errorf("%w: endpoint", ErrSubscription)
	}
	// u.Host with a port, even the default one, matches nothing.
	for _, h := range pushHosts {
		if suffix, wild := strings.CutPrefix(h, "*"); u.Host == h || wild && len(u.Host) > len(suffix) && strings.HasSuffix(u.Host, suffix) {
			return nil
		}
	}
	return fmt.Errorf("%w: %q is no push service", ErrSubscription, u.Host)
}

// record is one subscription as subscriptions.json keeps it.
type record struct {
	// Device is the login session it was made in, "" without a dashboard token.
	Device string `json:"device,omitempty"`
	Subscription
	Created time.Time `json:"created"`
	LastOK  time.Time `json:"last_ok,omitzero"`
}

// used is when the subscription last proved itself.
func (r record) used() time.Time {
	if r.LastOK.After(r.Created) {
		return r.LastOK
	}
	return r.Created
}

// document is subscriptions.json.
type document struct {
	Version       int      `json:"version"`
	Subscriptions []record `json:"subscriptions"`
}

// store holds the subscriptions, at most one per device and per endpoint.
type store struct {
	path string

	// saveMu is held from the snapshot to the rename, so an older snapshot
	// never lands on a newer one. Taken before mu.
	saveMu sync.Mutex

	mu   sync.Mutex
	recs []record
}

func openStore(path string) *store {
	s := &store{path: path}
	doc, out, err := jsonfile.Load[document](path, jsonfile.Options{MaxBytes: maxFileBytes, Label: "webpush subscriptions"})
	if err != nil {
		slog.Error("webpush: subscriptions not read, each device registers again when it opens", "path", path, "err", err)
		return s
	}
	if out == jsonfile.Parsed {
		s.recs = doc.Subscriptions
	}
	return s
}

func (s *store) list() []record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.recs)
}

// find returns the subscription of device or, without one, of endpoint.
func (s *store) find(device, endpoint string) (record, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.recs, func(r record) bool { return mine(r, device, endpoint) })
	if i < 0 {
		return record{}, false
	}
	return s.recs[i], true
}

func mine(r record, device, endpoint string) bool {
	if device != "" {
		return r.Device == device
	}
	return r.Endpoint == endpoint
}

// put adds the subscription in place of the device's and the endpoint's last
// one, and reports whether anything changed.
func (s *store) put(device string, sub Subscription, now time.Time) bool {
	s.mu.Lock()
	r := record{Device: device, Subscription: sub, Created: now}
	for _, old := range s.recs {
		if old.Device == device && old.Subscription == sub {
			s.mu.Unlock()
			return false
		}
		if old.Endpoint == sub.Endpoint {
			r.LastOK = old.LastOK
		}
	}
	s.recs = slices.DeleteFunc(s.recs, func(old record) bool {
		return old.Endpoint == sub.Endpoint || device != "" && old.Device == device
	})
	for len(s.recs) >= maxSubscriptions {
		oldest := slices.MinFunc(s.recs, func(a, b record) int { return a.used().Compare(b.used()) })
		s.recs = slices.DeleteFunc(s.recs, func(r record) bool { return r.Endpoint == oldest.Endpoint })
	}
	s.recs = append(s.recs, r)
	s.mu.Unlock()
	s.save()
	return true
}

// drop removes the subscriptions which picks and returns how many there were.
func (s *store) drop(which func(record) bool) int {
	s.mu.Lock()
	before := len(s.recs)
	s.recs = slices.DeleteFunc(s.recs, which)
	n := before - len(s.recs)
	s.mu.Unlock()
	if n > 0 {
		s.save()
	}
	return n
}

// delivered notes a push the service took for each of endpoints.
func (s *store) delivered(endpoints []string, now time.Time) {
	if len(endpoints) == 0 {
		return
	}
	s.mu.Lock()
	for i := range s.recs {
		if slices.Contains(endpoints, s.recs[i].Endpoint) {
			s.recs[i].LastOK = now
		}
	}
	s.mu.Unlock()
	s.save()
}

// save writes the subscriptions. A failure is only logged: a lost addition is
// registered again when the page next opens, and a lost removal is found out
// by the session check or the push service's 410.
func (s *store) save() {
	if s.path == "" {
		return
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if err := writeJSON(s.path, document{Version: 1, Subscriptions: s.list()}); err != nil {
		slog.Error("webpush: subscriptions not saved", "err", err)
	}
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := datadir.EnsureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return osutil.WriteFileAtomic(path, data, 0o600)
}
