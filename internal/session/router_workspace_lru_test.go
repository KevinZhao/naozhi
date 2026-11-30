package session

import (
	"fmt"
	"testing"
)

// TestSetWorkspace_EvictsLRUWhenAtCapacity pins the capacity self-healing
// (#cwd-overflow): once the override map hits maxWorkspaceOverrides, a brand-new
// SetWorkspace must EVICT the least-recently-set session-less override rather
// than dropping the new write (which used to silently fall the new session back
// to defaultCWD = workspace root).
func TestSetWorkspace_EvictsLRUWhenAtCapacity(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})

	// Fill exactly to capacity with session-less one-shot keys, set in order
	// so chat0 is least-recently-set.
	for i := 0; i < maxWorkspaceOverrides; i++ {
		r.SetWorkspace(fmt.Sprintf("dashboard:direct:k%d", i), fmt.Sprintf("/ws/%d", i))
	}
	if got := stateOf(r).workspaces.Len(); got != maxWorkspaceOverrides {
		t.Fatalf("precondition: overrides=%d want %d", got, maxWorkspaceOverrides)
	}

	// New key at capacity → must be accepted (LRU eviction frees a slot).
	newKey := "dashboard:direct:fresh-demo"
	r.SetWorkspace(newKey, "/home/ec2-user/workspace/demo")

	if got := r.Workspace(newKey); got != "/home/ec2-user/workspace/demo" {
		t.Fatalf("new override dropped at capacity: Workspace(%q)=%q want the project dir (regression: silent drop)", newKey, got)
	}
	// The least-recently-set key (k0) is the victim.
	if got := r.Workspace("dashboard:direct:k0"); got != "/default" {
		t.Errorf("expected k0 (oldest) evicted → resolves to default; got %q", got)
	}
	// A more-recently-set key survives.
	if got := r.Workspace("dashboard:direct:k500"); got != "/ws/500" {
		t.Errorf("k500 should survive eviction; got %q", got)
	}
	// Size invariant: still bounded.
	if got := stateOf(r).workspaces.Len(); got != maxWorkspaceOverrides {
		t.Errorf("size after eviction=%d want %d (cap held)", got, maxWorkspaceOverrides)
	}
	// seq map must not outlive its override.
	if err := stateOf(r).workspaces.CheckInvariants(); err != nil {
		t.Errorf("seq map drift after eviction: %v", err)
	}
}

// TestSetWorkspace_NeverEvictsLiveSession ensures an override whose chat has a
// live session is protected from eviction even when it is the oldest entry.
func TestSetWorkspace_NeverEvictsLiveSession(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})

	// chat0 is the oldest override AND has a live session.
	liveChat := "dashboard:direct:k0"
	r.SetWorkspace(liveChat, "/ws/live")
	markChatLive(r, liveChat)

	for i := 1; i < maxWorkspaceOverrides; i++ {
		r.SetWorkspace(fmt.Sprintf("dashboard:direct:k%d", i), fmt.Sprintf("/ws/%d", i))
	}

	// New key at capacity: eviction must pick the oldest SESSION-LESS key
	// (k1), NOT the live chat0.
	r.SetWorkspace("dashboard:direct:fresh", "/ws/fresh")

	if got := r.Workspace(liveChat); got != "/ws/live" {
		t.Errorf("live session's override was evicted: got %q want /ws/live", got)
	}
	if got := r.Workspace("dashboard:direct:k1"); got != "/default" {
		t.Errorf("oldest session-less key k1 should be the victim; got %q", got)
	}
}

// TestSetWorkspace_DropsWhenAllLive verifies the DoS bound still holds: if every
// override belongs to a live chat, a new key is dropped (size never exceeds cap)
// rather than evicting an active conversation's cwd.
func TestSetWorkspace_DropsWhenAllLive(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})
	for i := 0; i < maxWorkspaceOverrides; i++ {
		k := fmt.Sprintf("dashboard:direct:k%d", i)
		r.SetWorkspace(k, fmt.Sprintf("/ws/%d", i))
		markChatLive(r, k)
	}
	r.SetWorkspace("dashboard:direct:overflow", "/ws/overflow")

	if got := r.Workspace("dashboard:direct:overflow"); got != "/default" {
		t.Errorf("with all overrides live, new key must be dropped (DoS bound): got %q want /default", got)
	}
	if got := stateOf(r).workspaces.Len(); got != maxWorkspaceOverrides {
		t.Errorf("size=%d want %d — must never exceed cap", got, maxWorkspaceOverrides)
	}
}

// TestSetWorkspace_DiskLoadedKeysEvictedFirst pins the intended priority: keys
// without a seq entry (loaded from disk / Takeover-installed) sort as oldest, so
// the stale historical one-shot keys that overflow the map are evicted before
// any key set in this process via SetWorkspace.
func TestSetWorkspace_DiskLoadedKeysEvictedFirst(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})

	// Simulate disk-loaded keys: present in overrides, absent from seq.
	disk := make(map[string]string, maxWorkspaceOverrides-1)
	for i := 0; i < maxWorkspaceOverrides-1; i++ {
		disk[fmt.Sprintf("dashboard:direct:disk%d", i)] = fmt.Sprintf("/disk/%d", i)
	}
	stateOf(r).workspaces.Seed(disk)
	// One key set the normal way (has a seq → newest).
	seqKey := "dashboard:direct:seqd"
	r.SetWorkspace(seqKey, "/ws/seqd")
	if got := stateOf(r).workspaces.Len(); got != maxWorkspaceOverrides {
		t.Fatalf("precondition: overrides=%d want %d", got, maxWorkspaceOverrides)
	}

	// New key forces one eviction — must hit a disk-loaded key, never the
	// seq-tracked one.
	r.SetWorkspace("dashboard:direct:fresh", "/ws/fresh")
	if got := r.Workspace(seqKey); got != "/ws/seqd" {
		t.Errorf("seq-tracked key evicted before disk-loaded keys: got %q want /ws/seqd", got)
	}
}

// TestResetChatAndSetWorkspace_AtomicNoIntermediateState is the regression guard
// for #2342: /cd used to call ResetChat then SetWorkspace as two separate locked
// sections, so a concurrent reader between them could observe the chat reset AND
// the old override deleted, resolving the workspace to defaultCWD before the new
// path was installed. The atomic method must leave no such window: the override
// is either the old value or the new value, never absent.
func TestResetChatAndSetWorkspace_AtomicNoIntermediateState(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})
	chatKey := "feishu:group:c1"
	r.SetWorkspace(chatKey, "/ws/old")

	if got := r.Workspace(chatKey); got != "/ws/old" {
		t.Fatalf("precondition: Workspace=%q want /ws/old", got)
	}

	r.ResetChatAndSetWorkspace(chatKey, "/ws/new")
	if got := r.Workspace(chatKey); got != "/ws/new" {
		t.Errorf("after ResetChatAndSetWorkspace: Workspace(%q)=%q want /ws/new", chatKey, got)
	}
}

// TestResetChatAndSetWorkspace_FreshKey verifies the atomic method installs an
// override for a chat that had none (first /cd in a chat).
func TestResetChatAndSetWorkspace_FreshKey(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})
	chatKey := "feishu:group:fresh"

	if got := r.Workspace(chatKey); got != "/default" {
		t.Fatalf("precondition: Workspace=%q want /default", got)
	}

	r.ResetChatAndSetWorkspace(chatKey, "/ws/fresh")
	if got := r.Workspace(chatKey); got != "/ws/fresh" {
		t.Errorf("Workspace(%q)=%q want /ws/fresh", chatKey, got)
	}
}

// TestResetChatAndSetWorkspace_ConcurrentReaderNeverSeesDefault hammers the
// atomic method from one goroutine while a reader polls Workspace from another.
// Because reset+set are fused under the table lock, the reader must only ever observe the
// old or the new override value, never the default (which the #2342 two-call
// ordering would briefly expose). Run with -race.
func TestResetChatAndSetWorkspace_ConcurrentReaderNeverSeesDefault(t *testing.T) {
	r := NewRouter(RouterConfig{Workspace: "/default"})
	chatKey := "feishu:group:hot"
	r.SetWorkspace(chatKey, "/ws/0")

	done := make(chan struct{})
	go func() {
		for i := 1; i <= 2000; i++ {
			r.ResetChatAndSetWorkspace(chatKey, fmt.Sprintf("/ws/%d", i))
		}
		close(done)
	}()

	for {
		select {
		case <-done:
			return
		default:
			if got := r.Workspace(chatKey); got == "/default" {
				t.Fatalf("reader observed default workspace mid-/cd — reset/set not atomic (#2342)")
			}
		}
	}
}

// markChatLive gives chat a session, so its workspace override is not evictable.
func markChatLive(r *Router, chat string) {
	r.ss.Update(func(tx sessTx) {
		key := chat + ":general"
		tx.Put(key, &ManagedSession{key: key})
	})
}
