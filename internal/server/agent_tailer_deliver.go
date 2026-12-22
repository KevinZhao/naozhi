package server

import (
	"log/slog"
	"time"

	"github.com/naozhi/naozhi/internal/node"
	"github.com/naozhi/naozhi/internal/subagent"
	"github.com/naozhi/naozhi/internal/wsproto"
)

// Delivery side of the agent tailer: every subscriber reads the transcript
// through its own cursor, which moves only past frames its send queue took.
// The registry's poll goroutine is the only one that delivers; it never waits
// for a client, it comes back.

const (
	// agentTailerDrainInterval paces delivery passes while some subscriber
	// still has transcript to read.
	agentTailerDrainInterval = 20 * time.Millisecond

	// agentTailerPageBytes is about what one subscriber reads per pass.
	agentTailerPageBytes = 256 << 10

	// agentTailerPassBytes is about what one pass reads for all of them; those
	// it leaves out go on in the next pass.
	agentTailerPassBytes = 2 << 20
)

// tailSub is one client's subscription to a tailer. Fields but client are the
// poll goroutine's.
type tailSub struct {
	client *wsClient
	pos    subagent.TranscriptPos
	meta   node.AgentMetaPatch // the last one sent
}

// subscribe gives c a cursor at the transcript's start, in place of the one
// it had. It returns false when the tailer is closed or c is.
func (t *agentTailer) subscribe(c *wsClient) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	// attach/detachClient race guard: writePump may have already run the
	// one-and-only detachClient; re-inserting the dead client would pin it in
	// t.subs (refCount stuck at 1). c.done is observed under t.mu (#2259).
	select {
	case <-c.done:
		return false
	default:
	}
	t.subs[c] = &tailSub{client: c}
	t.refCount.Store(int32(len(t.subs)))
	return true
}

// unsubscribe removes c: once it returns, no frame of this tailer is queued
// for c. It reports whether that leaves a closed tailer with nobody to drain.
func (t *agentTailer) unsubscribe(c *wsClient) (finished bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.subs, c)
	t.refCount.Store(int32(len(t.subs)))
	return t.closed && len(t.subs) == 0
}

// deliver runs one delivery pass over the tailer's subscribers, taking what
// it reads from budget. pending asks for another pass soon; finished is a
// closed tailer whose last subscriber is gone.
func (t *agentTailer) deliver(budget *int) (pending, finished bool) {
	t.mu.Lock()
	closed := t.closed
	subs := make([]*tailSub, 0, len(t.subs))
	for _, s := range t.subs {
		subs = append(subs, s)
	}
	t.mu.Unlock()
	if len(subs) == 0 {
		return false, closed
	}
	// Lines written since the last poll still belong before agent_done.
	if closed && !t.drained {
		t.drained = !t.readNew(time.Now())
		pending = !t.drained
	}
	for _, s := range subs {
		more, over := t.deliverTo(s, closed && t.drained, budget)
		pending = pending || more
		if over {
			finished = t.unsubscribe(s.client)
		}
	}
	return pending, finished
}

// deliverTo queues s's next events, then agent_meta if it changed. With final
// set, a subscriber that has every event gets the last agent_meta and
// agent_done instead. pending asks for another pass soon; over ends the
// subscription.
func (t *agentTailer) deliverTo(s *tailSub, final bool, budget *int) (pending, over bool) {
	c := s.client
	select {
	case <-c.done:
		return false, true
	default:
	}
	// Fill to half of the queue, leaving the rest to the tab's other traffic,
	// and only once it has run down to a quarter, so that a slow client's
	// refill is a page rather than an event.
	half := max(cap(c.send)/2, 1)
	room := half - len(c.send)
	if room < (half+1)/2 || *budget <= 0 {
		return true, false
	}
	page, err := t.reader.Page(s.pos, room, agentTailerPageBytes)
	*budget -= page.Bytes
	if err != nil {
		// The transcript is gone or unreadable: a live tailer retries at its
		// next poll, a closed one has nothing more to give.
		slog.Debug("agent_tailer: page error", "key", t.key, "task", t.taskID, "err", err)
		page.More = false
		if !final {
			return false, false
		}
	}
	frames := make([][]byte, len(page.Events))
	for i := range page.Events {
		// A marshal error cannot happen in practice; its nil frame is skipped.
		frames[i], _ = marshalPooled(wsproto.NewAgentEvent(wsproto.AgentEvent{
			Key: t.key, TaskID: t.taskID, Event: &page.Events[i].Entry,
		}))
	}

	// Under t.mu, so that a subscription replaced or removed meanwhile sends
	// nothing more. trySendRaw does not block.
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.subs[c] != s {
		return false, false
	}
	for i, frame := range frames {
		if frame != nil && !c.trySendRaw(frame) {
			return true, false
		}
		s.pos = page.Events[i].Next
	}
	s.pos = page.Next
	final = final && !page.More
	if !final && t.meta == s.meta {
		return page.More, false
	}
	// Checked rather than tried: a drop counts toward closing the client.
	if cap(c.send)-len(c.send) < 2 {
		return true, false
	}
	m := t.meta
	meta, err := marshalPooled(wsproto.NewAgentMeta(wsproto.AgentMeta{Key: t.key, TaskID: t.taskID, AgentMeta: &m}))
	if err == nil && !c.trySendRaw(meta) {
		return true, false
	}
	s.meta = m
	if !final {
		return page.More, false
	}
	done, err := marshalPooled(wsproto.NewAgentDone(wsproto.AgentDone{Key: t.key, TaskID: t.taskID, Status: t.doneStatus}))
	if err == nil && !c.trySendRaw(done) {
		return true, false
	}
	return false, true
}
