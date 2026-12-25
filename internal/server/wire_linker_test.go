package server

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/naozhi/naozhi/internal/session"
	"github.com/naozhi/naozhi/internal/subagent"
)

type countingTaskDone struct{ hooks atomic.Int32 }

func (d *countingTaskDone) SetOnAgentTaskDone(func(taskID, status string)) { d.hooks.Add(1) }

// TestWireLinker_DoesNotKeepTheLinker: a wired linker goes with its process.
// Its callbacks reach the process and its event buffer, so a hub that kept it
// would keep every process the gateway ever ran.
func TestWireLinker_DoesNotKeepTheLinker(t *testing.T) {
	hub := newHubForTest(t, HubOptions{Router: session.NewRouter(session.RouterConfig{})}, sendEngineOpts{})
	defer hub.Shutdown()
	gone := func() weak.Pointer[subagent.Linker] {
		l := subagent.NewLinker()
		hub.wireLinker("k", l, &countingTaskDone{})
		return weak.Make(l)
	}()
	for deadline := time.Now().Add(5 * time.Second); gone.Value() != nil; {
		if time.Now().After(deadline) {
			t.Fatal("the hub still holds a linker nobody else does")
		}
		runtime.GC()
	}
	runtime.KeepAlive(hub)
}

// TestWireLinker_ConcurrentSubscribesWireOnce: a second wiring would start two
// tailers' worth of work per resolved agent.
func TestWireLinker_ConcurrentSubscribesWireOnce(t *testing.T) {
	hub := newHubForTest(t, HubOptions{Router: session.NewRouter(session.RouterConfig{})}, sendEngineOpts{})
	defer hub.Shutdown()
	l, done := subagent.NewLinker(), &countingTaskDone{}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() { hub.wireLinker("k", l, done) })
	}
	wg.Wait()
	if n := done.hooks.Load(); n != 1 {
		t.Errorf("wired %d times, want once", n)
	}
}
