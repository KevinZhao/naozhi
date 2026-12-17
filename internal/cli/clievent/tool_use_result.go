package clievent

import "encoding/json"

// ToolUseResultKind is the type of a user frame's tool_use_result (the
// on-disk JSONL spells the key toolUseResult), decoded only that far. A
// string, list or absent value leaves it empty instead of failing the
// frame's decode.
type ToolUseResultKind string

// ParseToolUseResultKind is the kind of a raw tool_use_result value.
func ParseToolUseResultKind(raw []byte) ToolUseResultKind {
	var k ToolUseResultKind
	_ = k.UnmarshalJSON(raw)
	return k
}

// UnmarshalJSON reads the object's type and skips everything else; it never
// fails.
func (k *ToolUseResultKind) UnmarshalJSON(b []byte) error {
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	var v struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(b, &v) == nil {
		*k = ToolUseResultKind(v.Type)
	}
	return nil
}

// IsMediaRead reports a Read whose result the CLI renders as images: an image
// file ("image"), a PDF's pages ("parts") or a notebook's cell outputs
// ("notebook"). Those images are the model's working input, crops and page
// renders, not output for the transcript.
func (k ToolUseResultKind) IsMediaRead() bool {
	return k == "image" || k == "parts" || k == "notebook"
}
