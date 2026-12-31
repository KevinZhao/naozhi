package cli

import (
	"testing"

	"github.com/naozhi/naozhi/internal/cli/clievent"
)

// TestTextEntryErrorClass: a reply that is an API error is marked with its
// class; an answer that talks about one is not.
func TestTextEntryErrorClass(t *testing.T) {
	t.Parallel()
	for text, want := range map[string]string{
		"API Error: Could not load AWS credentials · Could not load credentials from any providers. Check or refresh your AWS credentials and try again.":          "credential_expired",
		"Request timed out. If the API is slow to answer, or a proxy or gateway holds responses, set API_TIMEOUT_MS above the limit in force (600000 by default).": "network",
		"API Error: 529 overloaded_error":                     "other",
		"日志里是 API Error: Could not load AWS credentials，先续期。": "",
		"API Error 的分类已改好。":                                   "",
		"Request timed out 是 CLI 的原话。":                        "",
	} {
		ev := clievent.Event{Type: "assistant", Message: &clievent.AssistantMessage{Content: []clievent.ContentBlock{{Type: "text", Text: text}}}}
		got := EventEntriesFromEventAt(ev, 1)
		if len(got) != 1 || got[0].ErrorClass != want || got[0].Detail != text {
			t.Errorf("%q: entries = %+v, want one with error_class %q", text, got, want)
		}
	}
}
