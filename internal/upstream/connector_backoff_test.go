package upstream

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/testhelper"
)

// lockedBuffer is a log sink the test reads while Run writes it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestRun_BackoffStaysAtCeiling: however long the primary has been away, the
// next attempt is at most reconnectBackoffCeiling off, and the failures past
// the first at the ceiling no longer warn until a session succeeds.
//
// NOT t.Parallel(): sets reconnectBackoffCeiling, handleConnDrainBudget and
// the default logger.
func TestRun_BackoffStaysAtCeiling(t *testing.T) {
	origCeiling, origDrain, origLogger := reconnectBackoffCeiling, handleConnDrainBudget, slog.Default()
	reconnectBackoffCeiling, handleConnDrainBudget = 20*time.Millisecond, 100*time.Millisecond
	var log lockedBuffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() {
		reconnectBackoffCeiling, handleConnDrainBudget = origCeiling, origDrain
		slog.SetDefault(origLogger)
	})

	// Every attempt fails but the 12th, which registers and hangs up.
	const succeeds = 12
	var attempts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) != succeeds {
			http.Error(w, "nope", http.StatusInternalServerError)
			return
		}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		var reg map[string]any
		if conn.ReadJSON(&reg) == nil {
			_ = conn.WriteJSON(map[string]string{"type": "registered"})
		}
	}))
	defer srv.Close()

	c := New(&Config{URL: "ws" + strings.TrimPrefix(srv.URL, "http"), NodeID: "n", Token: "t"}, testRouter(makeRouter()), nil, Discovery{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	warned := func() int { return strings.Count(log.String(), "connector disconnected") }
	// The first wait is a fixed 1s, the rest are at the ceiling.
	testhelper.Eventually(t, func() bool { return attempts.Load() >= succeeds-1 }, 5*time.Second,
		"the attempts did not keep coming at the ceiling")
	if n := warned(); n != 1 {
		t.Errorf("%d warnings in one outage, want 1:\n%s", n, log.String())
	}
	// The success starts over: the drop warns again.
	testhelper.Eventually(t, func() bool { return attempts.Load() > succeeds && warned() >= 2 }, 5*time.Second,
		"no warning after the session that succeeded dropped")
}
