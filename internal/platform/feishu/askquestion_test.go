package feishu

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/naozhi/naozhi/internal/platform"
	"github.com/naozhi/naozhi/internal/testhelper"
)

func TestBuildQuestionCardJSON_Shape(t *testing.T) {
	t.Parallel()
	card := platform.QuestionCard{
		ToolUseID: "toolu_abc",
		Items: []platform.QuestionItem{{
			Question: "Which approach?",
			Header:   "Error style",
			Options: []platform.QuestionOption{
				{Label: "Return an error", Description: "idiomatic Go"},
				{Label: "Panic", Description: "unrecoverable"},
			},
		}},
	}
	data, err := buildQuestionCardJSON(card)
	if err != nil {
		t.Fatalf("buildQuestionCardJSON err=%v", err)
	}
	// Validate it's a well-formed JSON object with schema 2.0.
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal err=%v, raw=%s", err, string(data))
	}
	if got["schema"] != "2.0" {
		t.Errorf("schema = %v, want 2.0", got["schema"])
	}
	// Cheap structural checks: the value object must be embedded in each button.
	s := string(data)
	if !strings.Contains(s, `"tool_use_id":"toolu_abc"`) {
		t.Error("value.tool_use_id not embedded in card")
	}
	if !strings.Contains(s, `"tag":"button"`) {
		t.Error("single-question card missing option buttons")
	}
	if !strings.Contains(s, `"kind":"ask_answer"`) {
		t.Error("value.kind not embedded in card")
	}
	if !strings.Contains(s, "Return an error") {
		t.Error("option label missing from card")
	}
	// Description should be joined to the label with em dash in the button text.
	if !strings.Contains(s, "Return an error — idiomatic Go") {
		t.Errorf("option description not joined: %s", s)
	}
}

// TestBuildQuestionCardJSON_SchemaV2Buttons: the option buttons are direct
// body elements in the card JSON 2.0 button form, each with one callback
// behavior carrying its answer. Schema 2.0 refuses the whole card over an
// "action" container or any property it does not know, so the button's keys
// are pinned exactly.
func TestBuildQuestionCardJSON_SchemaV2Buttons(t *testing.T) {
	t.Parallel()
	data, err := buildQuestionCardJSON(platform.QuestionCard{
		ToolUseID: "toolu_abc",
		Items: []platform.QuestionItem{{
			Question: "Deploy?",
			Options:  []platform.QuestionOption{{Label: "Yes"}, {Label: "No"}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var card struct {
		Body struct {
			Elements []map[string]json.RawMessage `json:"elements"`
		} `json:"body"`
	}
	if err := json.Unmarshal(data, &card); err != nil {
		t.Fatal(err)
	}
	var labels []string
	for _, el := range card.Body.Elements {
		switch tag := string(el["tag"]); tag {
		case `"markdown"`:
		case `"button"`:
			if keys := slices.Sorted(maps.Keys(el)); !slices.Equal(keys, []string{"behaviors", "tag", "text", "type"}) {
				t.Errorf("button keys = %v", keys)
			}
			var behaviors []struct {
				Type  string                    `json:"type"`
				Value platform.AskAnswerPayload `json:"value"`
			}
			if err := json.Unmarshal(el["behaviors"], &behaviors); err != nil || len(behaviors) != 1 {
				t.Fatalf("behaviors = %s, %v; want one", el["behaviors"], err)
			}
			b := behaviors[0]
			if b.Type != "callback" || b.Value.Kind != platform.AskAnswerKind || b.Value.ToolUseID != "toolu_abc" {
				t.Errorf("behavior = %+v, want a callback carrying the answer", b)
			}
			labels = append(labels, b.Value.Label)
		default:
			t.Errorf("body element with tag %s, want only markdown and button", tag)
		}
	}
	if !slices.Equal(labels, []string{"Yes", "No"}) {
		t.Errorf("button answers = %v, want one per option in order", labels)
	}
}

func TestBuildMultiQuestionMarkdownCardJSON(t *testing.T) {
	t.Parallel()
	card := platform.QuestionCard{
		ToolUseID: "toolu_abc",
		Items: []platform.QuestionItem{
			{
				Question: "Which approach?",
				Header:   "Error style",
				Options: []platform.QuestionOption{
					{Label: "Return an error", Description: "idiomatic"},
					{Label: "Panic"},
				},
			},
			{
				Question: "Target?",
				Header:   "Target",
				Options:  []platform.QuestionOption{{Label: "I'll paste code"}, {Label: "Point me to file"}},
			},
		},
	}
	data, err := buildMultiQuestionMarkdownCardJSON(card)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("unmarshal err=%v", err)
	}
	if got["schema"] != "2.0" {
		t.Errorf("schema = %v", got["schema"])
	}
	// Walk to the markdown content and assert both questions appear.
	body := got["body"].(map[string]any)
	elems := body["elements"].([]any)
	if len(elems) != 1 {
		t.Fatalf("expected 1 element (markdown only — no buttons), got %d", len(elems))
	}
	md := elems[0].(map[string]any)
	if md["tag"] != "markdown" {
		t.Errorf("expected markdown tag, got %v", md["tag"])
	}
	content := md["content"].(string)
	mustContain := []string{
		"Error style", "Target",
		"Return an error", "Panic", "I'll paste code", "Point me to file",
		"一次回复全部", // the reply-together prompt
		"回复示例",   // example reply
	}
	for _, s := range mustContain {
		if !strings.Contains(content, s) {
			t.Errorf("multi-question card missing %q", s)
		}
	}
}

func TestBuildQuestionCardJSON_LongLabelTrimmed(t *testing.T) {
	t.Parallel()
	// Use distinct characters for the label vs description so we can assert on
	// the button display text only. The value.label still carries the full
	// string — that's intentional so the composed answer is not truncated.
	card := platform.QuestionCard{
		ToolUseID: "t1",
		Items: []platform.QuestionItem{{
			Question: "q",
			Header:   "H",
			Options:  []platform.QuestionOption{{Label: "L", Description: strings.Repeat("d", 200)}},
		}},
	}
	data, err := buildQuestionCardJSON(card)
	if err != nil {
		t.Fatalf("err=%v", err)
	}
	// Decode and walk to find every button's text.content — which is
	// the display string we clip. 100 is the cap; allow a couple chars of
	// slack for the "L — " prefix.
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("unmarshal err=%v", err)
	}
	maxRuneLen := 0
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if tag, _ := t["tag"].(string); tag == "button" {
				if textMap, ok := t["text"].(map[string]any); ok {
					// Rune count is what matters — TruncateRunesNoEllipsis clips by
					// rune, and a byte-length assertion would spuriously fail on
					// multi-byte em dashes present in the "Label — Desc" join.
					if c, _ := textMap["content"].(string); utf8.RuneCountInString(c) > maxRuneLen {
						maxRuneLen = utf8.RuneCountInString(c)
					}
				}
			}
			for _, vv := range t {
				walk(vv)
			}
		case []any:
			for _, vv := range t {
				walk(vv)
			}
		}
	}
	walk(parsed)
	if maxRuneLen == 0 {
		t.Fatal("could not find any button text content")
	}
	if maxRuneLen > 100 {
		t.Errorf("button text rune count = %d, want <=100", maxRuneLen)
	}
}

func TestDispatchCardAction_RoutesAsMessage(t *testing.T) {
	t.Parallel()
	f := &Feishu{}
	var called atomic.Int32
	var got platform.IncomingMessage
	handler := func(_ context.Context, m platform.IncomingMessage) {
		called.Add(1)
		got = m
	}
	payload := platform.AskAnswerPayload{
		Kind:      "ask_answer",
		ToolUseID: "toolu_xyz",
		Header:    "Error style",
		Label:     "Return an error",
		AgentID:   "code-reviewer",
	}
	// messageID is left empty intentionally — populating it would trigger the
	// background EditMessage call, which requires a configured Feishu client
	// (token cache + stopCtx). The card-edit path is cosmetic polish and is
	// exercised via integration harness, not here.
	f.dispatchCardAction(context.Background(), payload, "oc_123", "", "group", "ou_user", handler)
	if called.Load() != 1 {
		t.Fatalf("handler called %d times, want 1", called.Load())
	}
	if got.Text != "Error style: Return an error." {
		t.Errorf("message text = %q", got.Text)
	}
	if got.ChatID != "oc_123" || got.UserID != "ou_user" || got.ChatType != "group" {
		t.Errorf("chat routing drift: %+v", got)
	}
	if !got.MentionMe {
		t.Error("card click should force MentionMe=true so group dispatch fires")
	}
	// #2148: the asking agent rides back so the answer is not routed to "general".
	if got.AgentID != "code-reviewer" {
		t.Errorf("AgentID = %q, want code-reviewer", got.AgentID)
	}
}

func TestDispatchCardAction_IgnoresUnknownKind(t *testing.T) {
	t.Parallel()
	f := &Feishu{}
	var called atomic.Int32
	handler := func(_ context.Context, _ platform.IncomingMessage) { called.Add(1) }
	f.dispatchCardAction(context.Background(),
		platform.AskAnswerPayload{Kind: "something_else", Label: "X"},
		"oc_1", "om_1", "direct", "ou_1", handler)
	if called.Load() != 0 {
		t.Errorf("handler should not fire on unknown kind, got %d", called.Load())
	}
}

// TestBuildQuestionCardJSON_ValueFields: the originating chat type and agent
// id ride in the button value so the card-click answer routes back to the same
// session. chat_type fixes the 1:1-misrouted-as-group bug (every "oc_" prefix
// was treated as group); agent_id fixes #2148 (answers defaulted to the
// "general" agent). Non-whitelisted chat types and empty agent ids must not be
// emitted — the value round-trips through Feishu into the session key.
func TestBuildQuestionCardJSON_ValueFields(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, chatType, agentID string
		want, notWant           []string
	}{
		{"embeds chat_type", "direct", "", []string{`"chat_type":"direct"`}, []string{`"agent_id"`}},
		{"omits unknown chat_type", "p2p", "", nil, []string{`"chat_type"`}},
		{"embeds agent_id", "direct", "code-reviewer", []string{`"agent_id":"code-reviewer"`}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			data, err := buildQuestionCardJSON(platform.QuestionCard{
				ToolUseID: "t1",
				ChatType:  tt.chatType,
				AgentID:   tt.agentID,
				Items: []platform.QuestionItem{{
					Question: "q",
					Header:   "H",
					Options:  []platform.QuestionOption{{Label: "A"}},
				}},
			})
			if err != nil {
				t.Fatalf("err=%v", err)
			}
			for _, w := range tt.want {
				if !strings.Contains(string(data), w) {
					t.Errorf("card value missing %s: %s", w, data)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(string(data), w) {
					t.Errorf("card value must not contain %s: %s", w, data)
				}
			}
		})
	}
}

// TestDispatchCardAction_ChatTypeResolution pins the routing chat type for
// every envelope/value pairing. The WS path passes an empty envelope, so the
// tampered-value rows are what stop a forged button chat_type from reaching
// the session key. ws_value_group pins #2007 (v2 envelopes carry no chat_type,
// so the value must win); the chat id is an "oc_" prefix throughout, which must
// not force group for a 1:1 chat.
func TestDispatchCardAction_ChatTypeResolution(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, envelope, value, want string
	}{
		{"ws_value_group", "", "group", "group"},
		{"ws_value_direct", "", "direct", "direct"},
		{"ws_value_missing", "", "", "direct"},
		{"ws_value_tampered", "", "evil", "direct"},
		{"ws_value_p2p", "", "p2p", "direct"},
		{"envelope_wins_over_value", "direct", "group", "direct"},
		{"envelope_group", "group", "", "group"},
		{"envelope_tampered", "evil", "group", "direct"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := &Feishu{}
			var got platform.IncomingMessage
			var called atomic.Int32
			handler := func(_ context.Context, m platform.IncomingMessage) {
				called.Add(1)
				got = m
			}
			f.dispatchCardAction(context.Background(),
				platform.AskAnswerPayload{Kind: "ask_answer", Label: "L", ChatType: tt.value},
				"oc_chat", "", tt.envelope, "ou_user", handler)
			if called.Load() != 1 {
				t.Fatalf("handler called %d times, want 1", called.Load())
			}
			if got.ChatType != tt.want {
				t.Errorf("ChatType = %q, want %q", got.ChatType, tt.want)
			}
		})
	}
}

// TestDispatchCardAction_EditsCardOnlyOnceAccepted: the card is marked
// answered only when dispatch reports the click accepted; a click it refuses
// (im_access, rate limit, budget, not the asker) leaves the buttons (#3628).
// The asker in the value reaches dispatch, which judges it.
func TestDispatchCardAction_EditsCardOnlyOnceAccepted(t *testing.T) {
	t.Parallel()
	f, rec := newSendFeishu(t, 0)
	var got platform.IncomingMessage
	val := platform.AskAnswerPayload{Kind: platform.AskAnswerKind, Label: "A", AskerID: "ou_asker"}
	f.dispatchCardAction(context.Background(), val, "oc_1", "om_card", "group", "ou_other",
		func(_ context.Context, m platform.IncomingMessage) { got = m })
	if got.AskerID != "ou_asker" || got.UserID != "ou_other" {
		t.Errorf("dispatched asker %q user %q, want ou_asker / ou_other", got.AskerID, got.UserID)
	}
	if posts := rec.all(); len(posts) != 0 {
		t.Fatalf("card edited before dispatch accepted the click: %+v", posts)
	}
	if got.OnAccepted == nil {
		t.Fatal("no OnAccepted: the card cannot wait for dispatch's verdict")
	}
	got.OnAccepted()
	testhelper.Eventually(t, func() bool { return len(rec.all()) == 1 }, 5*time.Second, "card edit after acceptance")
	if p := rec.all()[0]; p.path != "/open-apis/im/v1/messages/om_card" {
		t.Errorf("edit went to %q, want the card", p.path)
	}
}
