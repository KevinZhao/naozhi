package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/naozhi/naozhi/internal/eventlog/persist"
	"github.com/naozhi/naozhi/internal/shim"
)

// A shim reconcile tick that lands while naozhi closes a key's process on
// purpose leaves the key's shim alone: a removal (an Archive, as a done
// task's reap) or a reset (/new, /cd, a cron run's end) unregisters the key
// before the close, and adopting its still-live shim then would bring the key
// back as a session the close leaves dead (shim_eof), which health judges
// failed and custody resumes, and which resumes the conversation /new ended.
func TestShimNotAdoptedDuringClose(t *testing.T) {
	for _, tc := range []struct {
		name  string
		close func(r *Router, key string) bool
	}{
		{"archive", func(r *Router, key string) bool { _, ok := r.Archive(key); return ok }},
		{"remove", (*Router).Remove},
		{"reset", func(r *Router, key string) bool { r.Reset(key); return true }},
		{"reset and discard override", func(r *Router, key string) bool { r.ResetAndDiscardOverride(key); return true }},
		{"reset chat", func(r *Router, key string) bool {
			r.ResetChatAndSetWorkspace(chatKeyFor(key), "/tmp/ws2")
			return true
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestRouter(4)
			const key = "feishu:direct:abc123:general"
			state := shim.State{Key: key, SessionID: "cc-old", Workspace: "/tmp/ws", Backend: "claude", ShimPID: 4242}
			var adopted, closing bool
			proc := newHookCloseProc(func() {
				closing = r.closing.has(key)
				_, adopted = r.adoptShimTarget(state, "claude")
			})
			injectSession(r, key, proc)
			if !tc.close(r, key) {
				t.Fatal("close refused")
			}
			if adopted || !closing {
				t.Errorf("during the close: adopted=%v closing=%v, want the shim left alone", adopted, closing)
			}
			if r.ss.Load(key) != nil {
				t.Error("the key came back as a session")
			}
			if r.closing.has(key) {
				t.Error("still closing once the close ended")
			}
			// Once the close is over a live shim is adoptable again (#1875).
			if _, adopted := r.adoptShimTarget(state, "claude"); !adopted {
				t.Error("not adopted after the close")
			}
		})
	}
}

// A stop marks the key closing for its close too, so a reconcile tick does
// not reattach the dying shim to the stopped session; its death reason stays
// "stopped", which health does not read as a failure.
func TestStopSessionMarksClosing(t *testing.T) {
	r := newTestRouter(4)
	const key = "task:abc123"
	var closing bool
	s := injectSession(r, key, newHookCloseProc(func() { closing = r.closing.has(key) }))
	if !r.StopSession(key) {
		t.Fatal("not stopped")
	}
	if !closing || r.closing.has(key) {
		t.Errorf("closing during the close=%v, after=%v; want true, false", closing, r.closing.has(key))
	}
	if got := s.Snapshot().DeathReason; got != DeathReasonStopped {
		t.Errorf("death reason = %q, want %q", got, DeathReasonStopped)
	}
}

// A reset ends its closing mark however it goes: with no process to close, and
// when the close panics.
func TestResetEndsClosingMark(t *testing.T) {
	const key = "feishu:direct:abc123:general"
	for name, proc := range map[string]processIface{
		"no process":   nil,
		"close panics": newHookCloseProc(func() { panic("boom") }),
	} {
		t.Run(name, func(t *testing.T) {
			r := newTestRouter(4)
			injectSession(r, key, proc)
			func() {
				defer func() { _ = recover() }()
				r.Reset(key)
			}()
			if r.closing.has(key) {
				t.Error("still closing after the reset")
			}
		})
	}
}

// A one-shot key is never used again, so its reset takes its settings file
// along; any other key keeps it for the session that follows.
func TestResetDropsOneShotSettings(t *testing.T) {
	for key, want := range map[string]bool{
		"scout:run1":                   false,
		"patrol:run1":                  false,
		"meeting:m1":                   false,
		"feishu:direct:abc123:general": true,
	} {
		r := newTestRouter(4)
		r.spawn.sessionSettingsDir = t.TempDir()
		path := filepath.Join(r.spawn.sessionSettingsDir, persist.KeyHash(key)+".json")
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		injectSession(r, key, newIdleProc())
		r.Reset(key)
		if _, err := os.Stat(path); (err == nil) != want {
			t.Errorf("%s: settings file kept = %v, want %v", key, err == nil, want)
		}
	}
}

// A removal whose key is being spawned again leaves that spawn's settings
// file, which the CLI about to start reads.
func TestRemoveKeepsSettingsOfASpawnInFlight(t *testing.T) {
	const key = "feishu:direct:abc123:general"
	r := newTestRouter(4)
	r.spawn.sessionSettingsDir = t.TempDir()
	path := filepath.Join(r.spawn.sessionSettingsDir, persist.KeyHash(key)+".json")
	injectSession(r, key, newHookCloseProc(func() {
		r.ss.Update(func(tx sessTx) { tx.Ext().spawns.BeginSpawn(key) })
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Error(err)
		}
	}))
	r.Remove(key)
	if _, err := os.Stat(path); err != nil {
		t.Errorf("settings file: %v", err)
	}
}
