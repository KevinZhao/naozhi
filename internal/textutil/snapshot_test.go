package textutil

import (
	"strings"
	"testing"
)

func TestElideSnapshots(t *testing.T) {
	const open = SnapshotOpen + `2026-11-04 09:30 CST">`
	const gone = open + "\n" + snapshotElided + "\n" + SnapshotClose
	full := open + "\n" + strings.Repeat("- 某个会话 [空闲]\n", 300) + SnapshotClose
	ref := `<naozhi-session-ref>{"key":"dashboard:pj:0000:general"}</naozhi-session-ref>` + "\n"
	for name, c := range map[string]struct{ in, want string }{
		"no snapshot":   {"现在都在干什么？", "现在都在干什么？"},
		"before words":  {full + "\n\n现在都在干什么？", gone + "\n\n现在都在干什么？"},
		"after a ref":   {ref + full + "\n\n帮我盯着这个", ref + gone + "\n\n帮我盯着这个"},
		"after a block": {"<naozhi-scout findings=\"1\">\n…\n</naozhi-scout>\n\n" + full, "<naozhi-scout findings=\"1\">\n…\n</naozhi-scout>\n\n" + gone},
		"merged": {
			"[以下是用户在你处理上一条消息期间追加发送的内容]\n\n[10:01] " + full + "\n\n第一条\n\n[10:02] " + full + "\n\n第二条\n",
			"[以下是用户在你处理上一条消息期间追加发送的内容]\n\n[10:01] " + gone + "\n\n第一条\n\n[10:02] " + gone + "\n\n第二条\n",
		},
		"unchanged mark": {`<naozhi-snapshot unchanged since="10:00" at="2026-11-04 10:05 CST"/>` + "\n\n好", `<naozhi-snapshot unchanged since="10:00" at="2026-11-04 10:05 CST"/>` + "\n\n好"},
		"cut short":      {open + "\n- 某个会话 [空", open + "\n- 某个会话 [空"},
		"only named":     {full + "\n\n" + SnapshotOpen + " 是什么？" + SnapshotClose, gone + "\n\n" + SnapshotOpen + " 是什么？" + SnapshotClose},
	} {
		got := ElideSnapshots(c.in)
		if got != c.want {
			t.Errorf("%s: ElideSnapshots = %q, want %q", name, got, c.want)
		}
		if again := ElideSnapshots(got); again != got {
			t.Errorf("%s: eliding twice = %q, want %q", name, again, got)
		}
	}
}
