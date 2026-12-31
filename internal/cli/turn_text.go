package cli

import (
	"strings"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/textutil"
)

// turnText holds the prose a chunk-streaming backend (ACP, codex) writes
// during one turn. Chunks are too small to log each, so they gather here until
// the segment ends (a tool call, or the turn) and leave as one event. textBuf
// keeps the whole turn, segments a blank line apart, because the result event
// must carry the full reply. The embedding protocol's mu guards it.
type turnText struct {
	textBuf strings.Builder
	// sent is how much of textBuf has already left as text events.
	sent int
	// thoughtBuf gathers the reasoning stream of the current segment.
	thoughtBuf strings.Builder
}

func (t *turnText) reset() {
	t.textBuf.Reset()
	t.sent = 0
	t.thoughtBuf.Reset()
}

func (t *turnText) addText(s string) {
	if t.sent > 0 && t.sent == t.textBuf.Len() {
		// The backend puts nothing between two segments: joined as they come,
		// a heading or a list opening the second would not render.
		appendCapped(&t.textBuf, "\n\n")
		t.sent = t.textBuf.Len()
	}
	appendCapped(&t.textBuf, s)
}

func (t *turnText) addThought(s string) { appendCapped(&t.thoughtBuf, s) }

// appendCapped appends s to b up to the finalised-message ceiling, so a
// runaway peer cannot stream the process out of memory before its turn ends.
func appendCapped(b *strings.Builder, s string) {
	room := clievent.MaxAssistantMessageContentBytes - b.Len()
	if room <= 0 {
		return
	}
	if len(s) > room {
		// Rune-boundary split so a codepoint straddling room never leaves
		// invalid UTF-8 (bytes are forwarded verbatim to renderers).
		s = s[:textutil.TruncateAtRuneBoundary(s, room)]
	}
	b.WriteString(s)
}

// flush ends the current segment: what it holds as a thinking and a text
// event, none when it is empty.
func (t *turnText) flush(sessionID string) []clievent.Event {
	var events []clievent.Event
	add := func(kind, text string) {
		events = append(events, clievent.Event{
			Type:      "assistant",
			SessionID: sessionID,
			Message:   &clievent.AssistantMessage{Content: []clievent.ContentBlock{{Type: kind, Text: text}}},
		})
	}
	if thought := t.thoughtBuf.String(); thought != "" {
		t.thoughtBuf.Reset()
		add("thinking", thought)
	}
	if text := t.textBuf.String()[t.sent:]; strings.TrimSpace(text) != "" {
		t.sent = t.textBuf.Len()
		add("text", text)
	}
	return events
}

// finish ends the turn: the last segment's events and the whole turn's text.
func (t *turnText) finish(sessionID string) (events []clievent.Event, full string) {
	events, full = t.flush(sessionID), t.textBuf.String()
	t.reset()
	return events, full
}
