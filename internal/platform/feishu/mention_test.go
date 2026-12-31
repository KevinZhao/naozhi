package feishu

import (
	"encoding/json"
	"testing"

	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

// TestParseSDKEvent_MentionNames: an @ of the bot is taken out, an @ of
// someone else reads as "@name", in a text and in a post alike.
func TestParseSDKEvent_MentionNames(t *testing.T) {
	t.Parallel()
	mention := func(key, name, openID string) *larkim.MentionEvent {
		return &larkim.MentionEvent{Key: strPtr(key), Name: strPtr(name), Id: &larkim.UserId{OpenId: strPtr(openID)}}
	}
	mentions := []*larkim.MentionEvent{
		mention("@_user_1", "Bot", "ou_bot"),
		mention("@_user_2", "张三", "ou_zhang"),
		mention("@_user_3", "李四", "ou_li"),
		mention("@_user_10", "王五", "ou_wang"),
		mention("@_user_4", "张三丰", "ou_feng"),
	}
	text := func(s string) string { b, _ := json.Marshal(map[string]string{"text": s}); return string(b) }
	at := func(key string) string { return `{"tag":"at","user_id":"` + key + `","user_name":"x"}` }
	post := func(els string) string { return `{"title":"","content":[[` + els + `]]}` }
	for _, tc := range []struct{ name, bot, msgType, content, want string }{
		{"text", "ou_bot", "text", text("@_user_1 把任务分给 @_user_2 和 @_user_3，抄送 @_user_10"), "把任务分给 @张三 和 @李四，抄送 @王五"},
		{"post", "ou_bot", "post", post(at("@_user_1") + `,{"tag":"text","text":" 分给 "},` + at("@_user_2") + `,{"tag":"text","text":" 做"}`), "分给 @张三 做"},
		{"post, a mention the event does not list", "ou_bot", "post", post(`{"tag":"text","text":"hi "},` + at("@_all")), "hi"},
		{"bot unknown", "", "text", text("@_user_1 分给 @_user_2 做"), "分给  做"},
		{"command after names", "ou_bot", "text", text("@_user_2 @_user_1 /new @_user_3"), "/new @李四"},
		{"command after a name that begins another", "ou_bot", "text", text("@_user_4 @_user_2 /new"), "/new"},
		{"command after a name, post", "ou_bot", "post", post(at("@_user_2") + `,{"tag":"text","text":" /new"}`), "/new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ev := sdkMediaEvent("ev_mention", tc.msgType, tc.content)
			ev.Event.Message.Mentions = mentions
			pe, ok := (&Feishu{botOpenID: tc.bot}).parseSDKEvent(ev)
			if !ok || pe.Msg.Text != tc.want {
				t.Errorf("Text = %q, %v; want %q", pe.Msg.Text, ok, tc.want)
			}
		})
	}
}
