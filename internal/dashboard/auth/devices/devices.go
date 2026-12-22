// Package devices keeps the dashboard's login sessions, one per signed-in
// device (docs/rfc/device-login.md). A device's cookie is a random token; only
// its SHA-256 is kept, so devices.json signs nobody in.
//
// A session ends in one way, whatever ended it (sign-out, expiry, the cap, a
// new sign-in on the same device): it leaves the map, the OnGone listeners
// drop what hangs off it, and the file is written last.
package devices

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/naozhi/naozhi/internal/datadir"
	"github.com/naozhi/naozhi/internal/osutil"
	"github.com/naozhi/naozhi/internal/osutil/jsonfile"
)

const (
	// RememberIdle and RememberMax bound a "stay signed in" session: since it
	// was last used, and since it signed in.
	RememberIdle = 30 * 24 * time.Hour
	RememberMax  = 180 * 24 * time.Hour
	// BriefIdle and BriefMax bound any other session.
	BriefIdle = time.Hour
	BriefMax  = 24 * time.Hour

	// maxDevices caps the sessions; the longest unused one makes room.
	maxDevices = 64
	// seenEvery is how stale a session's last use may be on disk.
	seenEvery  = time.Hour
	sweepEvery = time.Minute
	// renewShare: a cookie is sent again once this share of its idle time is
	// used up. Not on every response: a late answer to the cookie a new
	// sign-in replaced would put the dead one back.
	renewShare = 20

	maxFileBytes = 256 << 10
)

// record is one session as devices.json keeps it.
type record struct {
	ID       string    `json:"id"`
	Hash     string    `json:"hash"` // hex SHA-256 of the cookie value
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"last_seen"`
	Remember bool      `json:"remember"`
	Secure   bool      `json:"secure"`

	saved  time.Time // LastSeen as last written
	issued time.Time // when the cookie was last sent
}

func (r *record) idle() time.Duration {
	if r.Remember {
		return RememberIdle
	}
	return BriefIdle
}

// expires is when the session ends if it is not used again.
func (r *record) expires() time.Time {
	end := r.Created.Add(BriefMax)
	if r.Remember {
		end = r.Created.Add(RememberMax)
	}
	if idle := r.LastSeen.Add(r.idle()); idle.Before(end) {
		return idle
	}
	return end
}

// owner is the upload-owner key of the session's cookie, the same as
// server.ownerKeyFromCookie derives from its value.
func (r *record) owner() string { return r.Hash[:32] }

// document is devices.json.
type document struct {
	Version int `json:"version"`
	// TokenMAC ties the sessions to the dashboard token they signed in with.
	TokenMAC string    `json:"token_mac"`
	Devices  []*record `json:"devices"`
}

// Session is what a request's cookie stands for.
type Session struct {
	ID       string
	Owner    string
	Remember bool
	Secure   bool // the cookie was issued over TLS
}

// Device is a session as the settings page lists it.
type Device struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"last_seen"`
	Remember bool      `json:"remember"`
}

// Config is what Open needs.
type Config struct {
	Path   string // "" keeps the sessions in memory
	Secret []byte // keys TokenMAC
	Token  string // the dashboard token
	Now    func() time.Time
}

// Store holds the sessions. Safe for concurrent use; a nil Store knows none.
type Store struct {
	path     string
	tokenMAC string
	now      func() time.Time

	// saveMu is held from the snapshot to the rename: a save holding an older
	// snapshot would otherwise put a signed-out device back on disk. Taken
	// before mu.
	saveMu sync.Mutex

	mu     sync.Mutex
	byHash map[string]*record
	dirty  bool
	gone   []func(id, owner string)
}

// Open reads the sessions of cfg.Path. A missing or unusable file, or one
// written under another dashboard token, leaves none: every device signs in
// again.
func Open(cfg Config) *Store {
	mac := hmac.New(sha256.New, cfg.Secret)
	mac.Write([]byte("devices\x00" + cfg.Token))
	s := &Store{
		path:     cfg.Path,
		tokenMAC: hex.EncodeToString(mac.Sum(nil)),
		now:      cfg.Now,
		byHash:   map[string]*record{},
	}
	if s.now == nil {
		// Without the monotonic reading, which stands still while the host
		// sleeps: a session would outlive the night.
		s.now = func() time.Time { return time.Now().Round(0) }
	}
	s.load()
	return s
}

func (s *Store) load() {
	if s.path == "" {
		return
	}
	if fi, err := os.Lstat(s.path); err == nil && fi.Mode()&fs.ModeSymlink == 0 && fi.Mode().Perm() != 0o600 {
		slog.Error("auth devices: unsafe file mode, every device signs in again", "path", s.path, "mode", fi.Mode().Perm())
		return
	}
	doc, out, err := jsonfile.Load[document](s.path, jsonfile.Options{
		MaxBytes: maxFileBytes, Label: "auth devices", Corrupt: jsonfile.LeaveCorrupt,
	})
	if err != nil {
		slog.Error("auth devices: file not read, every device signs in again", "path", s.path, "err", err)
		return
	}
	if out != jsonfile.Parsed {
		return
	}
	if subtle.ConstantTimeCompare([]byte(doc.TokenMAC), []byte(s.tokenMAC)) != 1 {
		slog.Info("auth devices: dashboard token changed, every device signs in again", "count", len(doc.Devices))
		// Left on disk they would be good again should the old token return.
		s.dirty = true
		return
	}
	now := s.now()
	for _, r := range doc.Devices {
		if r == nil || r.ID == "" || !isHash(r.Hash) || !now.Before(r.expires()) {
			continue
		}
		r.saved = r.LastSeen
		s.byHash[r.Hash] = r
	}
}

func isHash(h string) bool {
	b, err := hex.DecodeString(h)
	return err == nil && len(b) == sha256.Size
}

func hashOf(cookie string) string {
	sum := sha256.Sum256([]byte(cookie))
	return hex.EncodeToString(sum[:])
}

// OnGone registers fn, called with every session that ends, outside the
// store's locks.
func (s *Store) OnGone(fn func(id, owner string)) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.gone = append(s.gone, fn)
	s.mu.Unlock()
}

// Issue signs a device in and returns its cookie value and lifetime. replaced
// is the session the sign-in request still carried, "" for none.
func (s *Store) Issue(name string, remember, secure bool, replaced string) (cookie string, maxAge time.Duration, err error) {
	if s == nil {
		return "", 0, errors.New("auth devices: no store")
	}
	var b [40]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", 0, fmt.Errorf("auth devices: %w", err)
	}
	cookie = base64.RawURLEncoding.EncodeToString(b[:32])
	now := s.now()
	r := &record{
		ID: hex.EncodeToString(b[32:]), Hash: hashOf(cookie), Name: name,
		Created: now, LastSeen: now, Remember: remember, Secure: secure, issued: now,
	}
	s.mu.Lock()
	ended := s.dropLocked(func(d *record) bool { return replaced != "" && d.ID == replaced })
	for len(s.byHash) >= maxDevices {
		oldest := slices.MinFunc(s.recordsLocked(), func(a, b *record) int { return a.LastSeen.Compare(b.LastSeen) })
		ended = append(ended, s.dropLocked(func(d *record) bool { return d == oldest })...)
	}
	s.byHash[r.Hash] = r
	s.dirty = true
	s.mu.Unlock()
	slog.Info("auth devices: signed in", "id", r.ID, "name", name, "remember", remember)
	s.announce(ended, "replaced")
	if err := s.save(); err != nil {
		slog.Error("auth devices: not saved, a restart signs this device out", "err", err)
	}
	return cookie, r.expires().Sub(now), nil
}

// Check returns the session of a cookie value and counts it as used.
func (s *Store) Check(cookie string) (Session, bool) {
	if s == nil || cookie == "" {
		return Session{}, false
	}
	// Looked up by hash: nothing about a 256-bit token can be learned from
	// how long that takes.
	h := hashOf(cookie)
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.byHash[h]
	if r == nil || !now.Before(r.expires()) {
		return Session{}, false
	}
	r.LastSeen = now
	if now.Sub(r.saved) >= seenEvery {
		s.dirty = true
	}
	return Session{ID: r.ID, Owner: r.owner(), Remember: r.Remember, Secure: r.Secure}, true
}

// Renew reports whether session id's cookie is due to be sent again, and with
// what lifetime.
func (s *Store) Renew(id string) (maxAge time.Duration, due bool) {
	if s == nil {
		return 0, false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.byIDLocked(id)
	if r == nil || now.Sub(r.issued) < r.idle()/renewShare {
		return 0, false
	}
	r.issued = now
	return r.expires().Sub(now), true
}

// Live reports whether session id is still signed in.
func (s *Store) Live(id string) bool {
	return s.live(func(r *record) bool { return r.ID == id })
}

// LiveOwner is Live by the session's owner key.
func (s *Store) LiveOwner(owner string) bool {
	return s.live(func(r *record) bool { return r.owner() == owner })
}

func (s *Store) live(is func(*record) bool) bool {
	if s == nil {
		return false
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.byHash {
		if is(r) {
			return now.Before(r.expires())
		}
	}
	return false
}

// List returns the sessions, most recently used first.
func (s *Store) List() []Device {
	out := []Device{}
	if s == nil {
		return out
	}
	now := s.now()
	s.mu.Lock()
	for _, r := range s.byHash {
		if now.Before(r.expires()) {
			out = append(out, Device{ID: r.ID, Name: r.Name, Created: r.Created, LastSeen: r.LastSeen, Remember: r.Remember})
		}
	}
	s.mu.Unlock()
	slices.SortFunc(out, func(a, b Device) int {
		return cmp.Or(b.LastSeen.Compare(a.LastSeen), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Revoke signs device id out; false when there is none. An error means it is
// signed out but still on disk, until the sweep's retry succeeds.
func (s *Store) Revoke(id string) (bool, error) {
	n, err := s.revoke(func(r *record) bool { return r.ID == id })
	return n > 0, err
}

// RevokeOthers signs every device out but keep.
func (s *Store) RevokeOthers(keep string) (int, error) {
	return s.revoke(func(r *record) bool { return r.ID != keep })
}

func (s *Store) revoke(which func(*record) bool) (int, error) {
	if s == nil {
		return 0, nil
	}
	s.mu.Lock()
	ended := s.dropLocked(which)
	s.mu.Unlock()
	if len(ended) == 0 {
		return 0, nil
	}
	s.announce(ended, "signed_out")
	return len(ended), s.save()
}

// Run ends the expired sessions and writes what changed, now and every minute
// until ctx is done.
func (s *Store) Run(ctx context.Context) {
	tick := time.NewTicker(sweepEvery)
	defer tick.Stop()
	s.sweep()
	for {
		select {
		case <-ctx.Done():
			s.sweep()
			return
		case <-tick.C:
			s.sweep()
		}
	}
}

func (s *Store) sweep() {
	now := s.now()
	s.mu.Lock()
	ended := s.dropLocked(func(r *record) bool { return !now.Before(r.expires()) })
	dirty := s.dirty
	s.mu.Unlock()
	s.announce(ended, "expired")
	if !dirty {
		return
	}
	if err := s.save(); err != nil {
		slog.Error("auth devices: not saved, retrying in a minute", "err", err)
	}
}

func (s *Store) recordsLocked() []*record {
	out := make([]*record, 0, len(s.byHash))
	for _, r := range s.byHash {
		out = append(out, r)
	}
	return out
}

func (s *Store) byIDLocked(id string) *record {
	for _, r := range s.byHash {
		if r.ID == id {
			return r
		}
	}
	return nil
}

// dropLocked removes the sessions which picks; the caller announces them once
// mu is released.
func (s *Store) dropLocked(which func(*record) bool) []*record {
	var out []*record
	for h, r := range s.byHash {
		if which(r) {
			delete(s.byHash, h)
			out = append(out, r)
			s.dirty = true
		}
	}
	return out
}

func (s *Store) announce(ended []*record, why string) {
	s.mu.Lock()
	gone := slices.Clone(s.gone)
	s.mu.Unlock()
	for _, r := range ended {
		slog.Info("auth devices: session ended", "id", r.ID, "name", r.Name, "why", why)
		for _, fn := range gone {
			fn(r.ID, r.owner())
		}
	}
}

// save writes the sessions as they are once it holds saveMu.
func (s *Store) save() error {
	if s.path == "" {
		return nil
	}
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	doc := document{Version: 1, TokenMAC: s.tokenMAC, Devices: s.recordsLocked()}
	data, err := json.Marshal(doc)
	seen := make(map[*record]time.Time, len(doc.Devices))
	for _, r := range doc.Devices {
		seen[r] = r.LastSeen
	}
	s.dirty = false
	s.mu.Unlock()
	if err == nil {
		err = write(s.path, data)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err != nil {
		s.dirty = true
		return fmt.Errorf("auth devices: save: %w", err)
	}
	for r, at := range seen {
		r.saved = at
	}
	return nil
}

// write is a variable so a test can hold a save between snapshot and rename.
var write = func(path string, data []byte) error {
	if err := datadir.EnsureDir(filepath.Dir(path)); err != nil {
		return err
	}
	return osutil.WriteFileAtomic(path, data, 0o600)
}
