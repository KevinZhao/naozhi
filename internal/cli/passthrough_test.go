package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/naozhi/naozhi/internal/cli/clierr"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/testhelper"
	"github.com/naozhi/naozhi/internal/textutil"
)

// passthroughShim extends shimTestServer with a recv goroutine that parses
// client-sent shim frames ("write" frames carrying NDJSON user messages) and
// routes them into a channel. Tests can listen for these writes and react
// (emit replay events, emit result, etc).
type passthroughShim struct {
	srv      *shimTestServer
	proc     *Process
	writeCh  chan shimClientMsg
	readerWG sync.WaitGroup
}

func newPassthroughShim(t *testing.T) *passthroughShim {
	t.Helper()
	p, srv := shimTestPair(&ClaudeProtocol{})
	s := &passthroughShim{
		srv:     srv,
		proc:    p,
		writeCh: make(chan shimClientMsg, 64),
	}
	s.readerWG.Add(1)
	go s.recvLoop()
	return s
}

// recvLoop reads frames the Process writes to the shim (stdin writes,
// ping/interrupt/etc) and pushes parsed frames to writeCh.
func (s *passthroughShim) recvLoop() {
	defer s.readerWG.Done()
	reader := bufio.NewReader(s.srv.conn)
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			return
		}
		var msg shimClientMsg
		if err := json.Unmarshal(line, &msg); err != nil {
			continue
		}
		select {
		case s.writeCh <- msg:
		default:
			// Drop if channel full — keeps recvLoop non-blocking
		}
	}
}

// expectWrite waits for the next "write" frame from the process and returns
// the parsed clievent.InputMessage. Fails if no write arrives within timeout.
func (s *passthroughShim) expectWrite(t *testing.T, timeout time.Duration) clievent.InputMessage {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case msg := <-s.writeCh:
			if msg.Type != "write" {
				// Skip non-write frames (ping, interrupt, shutdown, etc).
				continue
			}
			var input clievent.InputMessage
			if err := json.Unmarshal([]byte(msg.Line), &input); err != nil {
				t.Fatalf("expectWrite: failed to unmarshal user message line: %v", err)
			}
			return input
		case <-deadline:
			t.Fatalf("expectWrite: timeout after %v waiting for stdin write", timeout)
		}
	}
}

// emitReplay sends an isReplay:true user event back to the process.
func (s *passthroughShim) emitReplay(uuid string, texts ...string) {
	content := make([]map[string]any, 0, len(texts))
	for _, t := range texts {
		content = append(content, map[string]any{"type": "text", "text": t})
	}
	ev := map[string]any{
		"type":     "user",
		"uuid":     uuid,
		"isReplay": true,
		"message": map[string]any{
			"role":    "user",
			"content": content,
		},
	}
	data, _ := json.Marshal(ev)
	s.srv.SendStdout(string(data))
}

// emitInit sends a system/init event (starts a new turn).
func (s *passthroughShim) emitInit(sessionID string) {
	ev := fmt.Sprintf(`{"type":"system","subtype":"init","session_id":"%s"}`, sessionID)
	s.srv.SendStdout(ev)
}

// emitResult sends a result event (turn complete) with the given text.
func (s *passthroughShim) emitResult(sessionID, text string) {
	ev := map[string]any{
		"type":           "result",
		"subtype":        "success",
		"session_id":     sessionID,
		"result":         text,
		"total_cost_usd": 0.001,
	}
	data, _ := json.Marshal(ev)
	s.srv.SendStdout(string(data))
}

// emitAssistantAskQuestion sends an assistant event whose content contains a
// tool_use block for AskUserQuestion. This is the shape the real CLI emits
// when the model calls AskUserQuestion in -p mode.
func (s *passthroughShim) emitAssistantAskQuestion(toolUseID string) {
	inp, _ := json.Marshal(map[string]any{
		"questions": []map[string]any{{
			"question": "Choose?",
			"options":  []map[string]any{{"label": "yes"}, {"label": "no"}},
		}},
	})
	ev := map[string]any{
		"type": "assistant",
		"message": map[string]any{
			"role": "assistant",
			"content": []map[string]any{{
				"type":  "tool_use",
				"id":    toolUseID,
				"name":  "AskUserQuestion",
				"input": json.RawMessage(inp),
			}},
		},
	}
	data, _ := json.Marshal(ev)
	s.srv.SendStdout(string(data))
}

func (s *passthroughShim) close() {
	s.srv.Close()
	s.readerWG.Wait()
}

// TestPassthrough_Independent_OneMessageOneResult verifies the simplest case:
// a single SendPassthrough writes stdin, receives a replay, gets the matching
// result, and returns to caller.
func TestPassthrough_Independent_OneMessageOneResult(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	resultCh := make(chan *clievent.SendResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "hello", nil, nil, "")
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- res
	}()

	// Wait for stdin write
	input := sh.expectWrite(t, 2*time.Second)
	if input.Type != "user" {
		t.Fatalf("stdin input.Type = %q, want user", input.Type)
	}
	if input.UUID == "" {
		t.Fatal("stdin input.UUID empty; expected passthrough to generate one")
	}
	if text, ok := input.Message.Content.(string); !ok || text != "hello" {
		t.Fatalf("stdin input.Message.Content = %v, want %q", input.Message.Content, "hello")
	}

	// Emit init → replay → result
	sh.emitInit("s1")
	sh.emitReplay(input.UUID, "hello")
	sh.emitResult("s1", "hi back")

	select {
	case res := <-resultCh:
		if res.Text != "hi back" {
			t.Errorf("result.Text = %q, want 'hi back'", res.Text)
		}
		if res.MergedCount != 1 {
			t.Errorf("result.MergedCount = %d, want 1", res.MergedCount)
		}
	case err := <-errCh:
		t.Fatalf("SendPassthrough returned error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("SendPassthrough did not return within 3s")
	}
}

// The init's session ID is the process's before the turn's result: the store
// persists a session only with one, and a first turn may outlast a restart.
func TestPassthrough_InitSessionIDBeforeResult(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()
	go func() { _, _ = sh.proc.SendPassthrough(context.Background(), "hello", nil, nil, "") }()

	sh.expectWrite(t, 2*time.Second)
	sh.emitInit("s1")
	deadline := time.Now().Add(2 * time.Second)
	for sh.proc.SessionID() != "s1" {
		if time.Now().After(deadline) {
			t.Fatalf("SessionID() = %q after init, want s1", sh.proc.SessionID())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestPassthrough_Merged_FanoutHeadFollower verifies that two concurrent sends
// whose replays come back as a single merged replay event get result fan-out
// with head/follower semantics.
func TestPassthrough_Merged_FanoutHeadFollower(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	outA := make(chan passthroughOut, 1)
	outB := make(chan passthroughOut, 1)

	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "msg A", nil, nil, "")
		outA <- passthroughOut{res, err}
	}()
	inputA := sh.expectWrite(t, 2*time.Second)

	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "msg B", nil, nil, "")
		outB <- passthroughOut{res, err}
	}()
	inputB := sh.expectWrite(t, 2*time.Second)

	// Simulate the CLI merging both messages into one turn. Live behaviour:
	// a single merged-replay event with a CLI-generated uuid and content
	// that doesn't match any naozhi uuid. The current Process sweeps every
	// unclaimed pending slot on such an event. Emit a single merged replay
	// (single text field concatenating the messages) and one result.
	sh.emitInit("s1")
	_ = inputA
	_ = inputB
	sh.emitReplay("cli-merged-uuid", "msg A msg B")
	sh.emitResult("s1", "merged reply text")

	var a, b passthroughOut
	select {
	case a = <-outA:
	case <-time.After(3 * time.Second):
		t.Fatal("slot A did not return")
	}
	select {
	case b = <-outB:
	case <-time.After(3 * time.Second):
		t.Fatal("slot B did not return")
	}
	if a.err != nil || b.err != nil {
		t.Fatalf("errors: a=%v b=%v", a.err, b.err)
	}
	if a.res.MergedCount != 2 || b.res.MergedCount != 2 {
		t.Errorf("MergedCount: a=%d b=%d, want 2 for both", a.res.MergedCount, b.res.MergedCount)
	}
	// Head (A — first to arrive) should have full text, follower B should
	// have empty Text and point MergedWithHead at A's slot id.
	if a.res.Text != "merged reply text" {
		t.Errorf("head A text = %q, want full", a.res.Text)
	}
	if a.res.MergedWithHead != 0 {
		t.Errorf("head A MergedWithHead = %d, want 0", a.res.MergedWithHead)
	}
	if b.res.Text != "" {
		t.Errorf("follower B text = %q, want empty", b.res.Text)
	}
	if b.res.MergedWithHead == 0 {
		t.Errorf("follower B MergedWithHead = 0, want head's slot id")
	}
	if b.res.HeadText != "merged reply text" {
		t.Errorf("follower B HeadText = %q, want head's full text", b.res.HeadText)
	}
}

// TestPassthrough_CtxCancel_TombstoneDoesNotBreakFIFO verifies that a canceled
// Send leaves its slot in place so the result of a later slot still lands on
// the correct caller.
func TestPassthrough_CtxCancel_TombstoneDoesNotBreakFIFO(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	// Slot A — will be canceled
	ctxA, cancelA := context.WithCancel(context.Background())
	outA := make(chan passthroughOut, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(ctxA, "msg A", nil, nil, "")
		outA <- passthroughOut{res, err}
	}()
	inputA := sh.expectWrite(t, 2*time.Second)

	// Slot B — stays alive, should still get its own result correctly
	outB := make(chan passthroughOut, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "msg B", nil, nil, "")
		outB <- passthroughOut{res, err}
	}()
	inputB := sh.expectWrite(t, 2*time.Second)

	// Cancel A before any replay/result arrives. The slot stays in
	// pendingSlots as a tombstone.
	cancelA()
	aResult := <-outA
	if !errors.Is(aResult.err, context.Canceled) {
		t.Fatalf("slot A err = %v, want context.Canceled", aResult.err)
	}

	// Now emit replay for A and replay for B as two independent events.
	// Both should try to match by uuid; A's replay finds a canceled slot
	// (its result is dropped). B's replay + result delivers to B.
	sh.emitInit("s1")
	sh.emitReplay(inputA.UUID, "msg A")
	sh.emitResult("s1", "reply to A")

	// Wait for the canceled slot A to be dropped from pendingSlots before
	// B's turn begins — observable via PassthroughDepth rather than a
	// fixed 100ms sleep that is too long on idle and too short on -race.
	testhelper.Eventually(t, func() bool {
		return sh.proc.PassthroughDepth() <= 1
	}, 2*time.Second, "canceled slot A was not dropped from pendingSlots")

	sh.emitInit("s1")
	sh.emitReplay(inputB.UUID, "msg B")
	sh.emitResult("s1", "reply to B")

	select {
	case b := <-outB:
		if b.err != nil {
			t.Fatalf("slot B err = %v", b.err)
		}
		if b.res.Text != "reply to B" {
			t.Errorf("slot B got text = %q, want 'reply to B' (FIFO corrupted!)", b.res.Text)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("slot B did not return")
	}
}

// TestPassthrough_CLIDeath_FansOutErrProcessExited verifies that when the
// CLI exits, all pending slots get clierr.ErrProcessExited.
func TestPassthrough_CLIDeath_FansOutErrProcessExited(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	outA := make(chan passthroughOut, 1)
	outB := make(chan passthroughOut, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "msg A", nil, nil, "")
		outA <- passthroughOut{res, err}
	}()
	_ = sh.expectWrite(t, 2*time.Second)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "msg B", nil, nil, "")
		outB <- passthroughOut{res, err}
	}()
	_ = sh.expectWrite(t, 2*time.Second)

	// CLI exits while both slots are waiting
	sh.srv.SendCLIExited(0)

	for i, ch := range []chan passthroughOut{outA, outB} {
		select {
		case o := <-ch:
			if !errors.Is(o.err, clierr.ErrProcessExited) {
				t.Errorf("slot %d err = %v, want clierr.ErrProcessExited", i, o.err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("slot %d did not return after CLI exit", i)
		}
	}
}

// TestPassthrough_Discard_FiresErrSessionReset verifies /new semantics.
func TestPassthrough_Discard_FiresErrSessionReset(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	out := make(chan passthroughOut, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "msg", nil, nil, "")
		out <- passthroughOut{res, err}
	}()
	_ = sh.expectWrite(t, 2*time.Second)

	sh.proc.DiscardPassthroughPending(clierr.ErrSessionReset)

	select {
	case o := <-out:
		if !errors.Is(o.err, clierr.ErrSessionReset) {
			t.Errorf("err = %v, want clierr.ErrSessionReset", o.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("slot did not return after Discard")
	}
}

// TestPassthrough_MaxPending_RejectsWhenFull verifies the back-pressure path.
func TestPassthrough_MaxPending_RejectsWhenFull(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	// Fill exactly to the limit. All these sends block waiting for result.
	var wg sync.WaitGroup
	for i := 0; i < maxPendingSlots; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = sh.proc.SendPassthrough(context.Background(), "filler", nil, nil, "")
		}()
		_ = sh.expectWrite(t, 2*time.Second)
	}

	// One more — should fail immediately with clierr.ErrTooManyPending.
	_, err := sh.proc.SendPassthrough(context.Background(), "overflow", nil, nil, "")
	if !errors.Is(err, clierr.ErrTooManyPending) {
		t.Errorf("overflow err = %v, want clierr.ErrTooManyPending", err)
	}

	// Tear down: CLI death unblocks the filler sends.
	sh.srv.SendCLIExited(0)
	wg.Wait()
}

// TestPassthrough_PriorityNowForwarded verifies that priority="now" is
// serialized into the stdin payload as the top-level priority field.
func TestPassthrough_PriorityNowForwarded(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	go func() {
		_, _ = sh.proc.SendPassthrough(context.Background(), "stop!", nil, nil, "now")
	}()
	input := sh.expectWrite(t, 2*time.Second)
	if input.Priority != "now" {
		t.Errorf("stdin priority = %q, want 'now'", input.Priority)
	}

	// Clean up so the blocked SendPassthrough returns
	sh.srv.SendCLIExited(0)
}

// TestPassthrough_ReplayEventNotLoggedAsUserTurn verifies that the CLI's
// replay echo does NOT produce a *second* user entry in ring.EventLog. The first
// entry is the one SendPassthrough writes itself (so session-switch reloads
// can re-render the bubble — mirrors legacy Send); readLoop's replay filter
// must drop the echo so the dashboard doesn't render the same message twice.
func TestPassthrough_ReplayEventNotLoggedAsUserTurn(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	// Send and complete one turn.
	out := make(chan error, 1)
	go func() {
		_, err := sh.proc.SendPassthrough(context.Background(), "hi", nil, nil, "")
		out <- err
	}()
	input := sh.expectWrite(t, 2*time.Second)
	sh.emitInit("s1")
	sh.emitReplay(input.UUID, "hi")
	sh.emitResult("s1", "reply")
	<-out

	// ring.EventLog should contain exactly one user entry (from SendPassthrough's
	// own Append) — the replay echo must not add a duplicate.
	entries := sh.proc.EventEntries()
	userCount := 0
	for _, e := range entries {
		if e.Type == "user" && strings.Contains(e.Summary, "hi") {
			userCount++
		}
	}
	if userCount != 1 {
		t.Errorf("want exactly one user entry for 'hi' (from SendPassthrough Append, replay filtered), got %d: %+v", userCount, entries)
	}
	// Must contain a result entry
	foundResult := false
	for _, e := range entries {
		if e.Type == "result" {
			foundResult = true
		}
	}
	if !foundResult {
		t.Error("ring.EventLog does not contain result entry")
	}
}

// TestUserEntryUUIDIsTheOneWritten: the logged user entry's UUID is the uuid
// written to the CLI, in the form the transcript reader gives the line that
// repeats it, so the two copies of a message dedup by UUID however long it
// waited in the CLI's queue.
func TestUserEntryUUIDIsTheOneWritten(t *testing.T) {
	sends := map[string]func(*Process) error{
		"passthrough": func(p *Process) error {
			_, err := p.SendPassthrough(context.Background(), "hi", nil, nil, "")
			return err
		},
		"send": func(p *Process) error {
			_, err := p.Send(context.Background(), "hi", nil, nil)
			return err
		},
	}
	for name, send := range sends {
		t.Run(name, func(t *testing.T) {
			sh := newPassthroughShim(t)
			defer sh.close()
			go sh.proc.readLoop()
			out := make(chan error, 1)
			go func() { out <- send(sh.proc) }()
			input := sh.expectWrite(t, 2*time.Second)
			sh.emitInit("s1")
			sh.emitReplay(input.UUID, "hi")
			sh.emitResult("s1", "reply")
			if err := <-out; err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range sh.proc.EventEntries() {
				if e.Type == clievent.KindUser {
					got = append(got, e.UUID)
				}
			}
			want := textutil.DashlessUUID(input.UUID)
			if want == "" || len(got) != 1 || got[0] != want {
				t.Errorf("user entry UUIDs = %q, want the written uuid %q", got, input.UUID)
			}
		})
	}
}

// TestPassthrough_FIFOOrder_TwoIndependentSends verifies that two independent
// (non-merged) sends get their own results in FIFO order — ie. the first
// sender's uuid-match claims result #1, the second claims result #2.
func TestPassthrough_FIFOOrder_TwoIndependentSends(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	outA := make(chan passthroughOut, 1)
	outB := make(chan passthroughOut, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "first", nil, nil, "")
		outA <- passthroughOut{res, err}
	}()
	inputA := sh.expectWrite(t, 2*time.Second)

	// Wait slightly so ordering is stable across runs
	time.Sleep(50 * time.Millisecond)

	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "second", nil, nil, "")
		outB <- passthroughOut{res, err}
	}()
	inputB := sh.expectWrite(t, 2*time.Second)

	// Turn 1: A only
	sh.emitInit("s1")
	sh.emitReplay(inputA.UUID, "first")
	sh.emitResult("s1", "result-A")

	// Turn 2: B only
	sh.emitInit("s1")
	sh.emitReplay(inputB.UUID, "second")
	sh.emitResult("s1", "result-B")

	a := <-outA
	b := <-outB
	if a.err != nil || b.err != nil {
		t.Fatalf("errs: a=%v b=%v", a.err, b.err)
	}
	if a.res.Text != "result-A" {
		t.Errorf("first send got %q, want result-A", a.res.Text)
	}
	if b.res.Text != "result-B" {
		t.Errorf("second send got %q, want result-B", b.res.Text)
	}
}

// TestPassthrough_ACPProtocol_Rejected verifies that non-replay protocols
// can't be used in passthrough mode.
func TestPassthrough_ACPProtocol_Rejected(t *testing.T) {
	// Construct a Process with an ACP-like protocol that returns
	// SupportsReplay() == false.
	proto := &ACPProtocol{}
	p := &Process{
		protocol: proto,
		caps:     ProtocolCaps(proto),
		done:     make(chan struct{}),
	}
	_, err := p.SendPassthrough(context.Background(), "msg", nil, nil, "")
	if err == nil || !strings.Contains(err.Error(), "does not support replay") {
		t.Errorf("err = %v, want 'does not support replay'", err)
	}
}

// TestPassthrough_DeadProcess_FastReject verifies that SendPassthrough on a
// dead Process returns clierr.ErrProcessExited without blocking.
func TestPassthrough_DeadProcess_FastReject(t *testing.T) {
	proto := &ClaudeProtocol{}
	p := &Process{
		protocol: proto,
		caps:     ProtocolCaps(proto),
		done:     make(chan struct{}),
	}
	close(p.done)
	_, err := p.SendPassthrough(context.Background(), "msg", nil, nil, "")
	if !errors.Is(err, clierr.ErrProcessExited) {
		t.Errorf("err = %v, want clierr.ErrProcessExited", err)
	}
}

// TestRemoveSlotByID_ZerosTail verifies R20260530-COR-3: after removing a slot
// the now-unused tail element of the backing array is set to nil so the dropped
// *sendSlot does not stay reachable until overwritten, while FIFO order of the
// remaining slots is preserved.
func TestRemoveSlotByID_ZerosTail(t *testing.T) {
	s1 := &sendSlot{id: 1}
	s2 := &sendSlot{id: 2}
	s3 := &sendSlot{id: 3}
	p := &Process{slots: sendSlots{pending: []*sendSlot{s1, s2, s3}}}

	p.removeSlotByID(2) // remove from the middle

	// FIFO order preserved among survivors.
	if len(p.slots.pending) != 2 || p.slots.pending[0].id != 1 || p.slots.pending[1].id != 3 {
		t.Fatalf("pendingSlots = %+v, want ids [1 3]", p.slots.pending)
	}

	// Tail of the backing array must be nil — inspect via reslice to the
	// original capacity so the freed slot is observable.
	full := p.slots.pending[:cap(p.slots.pending)]
	if got := full[2]; got != nil {
		t.Errorf("backing tail = %+v, want nil (dangling slot ref)", got)
	}
}

// TestPassthrough_AssistantEvent_DeliveredToOnEvent verifies #1958: under
// passthrough mode, an interim assistant event (carrying AskUserQuestion) is
// delivered to the claimed slot's onEvent callback before the turn result
// arrives. Before the fix, dispatchProtocolEvent only delivered result events
// to slot owners; assistant events fell through to the legacy eventCh path
// and were never seen by the slot's onEvent, so askQuestionFired was never
// set and the bailout text was not suppressed.
func TestPassthrough_AssistantEvent_DeliveredToOnEvent(t *testing.T) {
	sh := newPassthroughShim(t)
	defer sh.close()
	go sh.proc.readLoop()

	var (
		mu             sync.Mutex
		eventsReceived []clievent.Event
	)
	onEvent := func(ev clievent.Event) {
		mu.Lock()
		eventsReceived = append(eventsReceived, ev)
		mu.Unlock()
	}

	resultCh := make(chan *clievent.SendResult, 1)
	errCh := make(chan error, 1)
	go func() {
		res, err := sh.proc.SendPassthrough(context.Background(), "hello", nil, onEvent, "")
		if err != nil {
			errCh <- err
			return
		}
		resultCh <- res
	}()

	input := sh.expectWrite(t, 2*time.Second)

	// Emit: init → replay → assistant(AskUserQuestion) → result.
	sh.emitInit("s1")
	sh.emitReplay(input.UUID, "hello")
	sh.emitAssistantAskQuestion("tu-aq-1")
	sh.emitResult("s1", "bailed out")

	select {
	case <-resultCh:
	case err := <-errCh:
		t.Fatalf("SendPassthrough error: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("SendPassthrough did not return within 3s")
	}

	// Verify that the onEvent callback received the assistant event.
	mu.Lock()
	received := make([]clievent.Event, len(eventsReceived))
	copy(received, eventsReceived)
	mu.Unlock()

	var gotAssistant bool
	var gotAskQuestion bool
	for _, ev := range received {
		if ev.Type == "assistant" {
			gotAssistant = true
		}
		if ev.AskQuestion != nil {
			gotAskQuestion = true
		}
	}
	if !gotAssistant {
		t.Error("#1958: onEvent did not receive any assistant event in passthrough mode")
	}
	if !gotAskQuestion {
		t.Error("#1958: onEvent did not receive AskQuestion event in passthrough mode (askQuestionFired would not be set)")
	}
}
