package clievent

import (
	"encoding/json"
	"testing"
)

func TestToolUseResultKind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		raw      string
		kind     ToolUseResultKind
		fileRead bool
	}{
		{raw: `{"type":"image","file":{"base64":"eA==","type":"image/png"}}`, kind: "image", fileRead: true},
		{raw: `{"type":"parts","file":{"filePath":"/w/a.pdf","count":1}}`, kind: "parts", fileRead: true},
		{raw: `{"type":"notebook","file":{"cells":[]}}`, kind: "notebook", fileRead: true},
		{raw: `{"type":"text","file":{"content":"x"}}`, kind: "text"},
		{raw: `{"type":123}`},
		{raw: `{"status":"async_launched"}`},
		{raw: `"plain output"`},
		{raw: `[{"type":"image"}]`},
		{raw: `null`},
	}
	for _, tc := range tests {
		var f struct {
			K ToolUseResultKind `json:"k"`
		}
		if err := json.Unmarshal([]byte(`{"k":`+tc.raw+`}`), &f); err != nil {
			t.Errorf("%s: decode failed: %v", tc.raw, err)
			continue
		}
		if f.K != tc.kind || f.K.IsMediaRead() != tc.fileRead {
			t.Errorf("%s: kind %q fileRead %v, want %q %v", tc.raw, f.K, f.K.IsMediaRead(), tc.kind, tc.fileRead)
		}
	}
	if k := ParseToolUseResultKind(nil); k != "" || k.IsMediaRead() {
		t.Errorf("absent value = %q, want empty", k)
	}
}
