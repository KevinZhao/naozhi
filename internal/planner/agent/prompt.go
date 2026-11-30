package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/naozhi/naozhi/internal/textutil"
)

// The versions of the two sessions' system prompts (§15.24, D148), each
// raised when its text changes. A process keeps the prompt it spawned with:
// the front takes a new version on its conversation, restarted once idle
// (promptFresh; on a CLI without that flag it changes its shift); the back
// starts over on it.
const (
	PromptVersionFront = 34
	PromptVersionBack  = 35
)

// memoryList is the auto-memory indexes as a prompt lists them, one a line.
func memoryList(memory []string) string {
	var mem strings.Builder
	for _, m := range memory {
		mem.WriteString("  - " + m + "\n")
	}
	if mem.Len() == 0 {
		mem.WriteString("  - （启动时没找到）\n")
	}
	return mem.String()
}

// handoffPrompt asks the outgoing front session for its handoff summary
// (§15.12 ⑧: by thread, 2,000 字 in all; §15.14 ⑤: every item with its
// source, the "等你定" section the gateway sweeps into the 搁置区). The back
// writes none: it starts over with what the files hold.
const handoffPrompt = `现在换班：请写交接摘要，交给接班的新会话。只写摘要本身，不要动作块，不要调用工具，总共不超过 2000 字，用下面五个小标题，没有内容的写"无"。每条事项都要带出处：任务 key、承诺 ID、#issue，或用户那句话的时间（如"11-14 15:25 用户说"）；查不到出处的不写。
## 进行中（用户在意、还没结束的事）
按任务或话题线分条，一条一线，每条不超过 200 字：开头写线名（任务名或话题，派出的会话带上它的 key），再写现状、下一步、在等谁。任务的状态和最新结论网关会另附索引，不必逐个抄。
## 等你定（要用户拍板、还没定的事）
一条一行：要定什么、出处。上一份交接里还没定的照抄，有了新进展就改写那一行；原样抄了超过 3 天的网关会移进 parked.md（搁置区）。搁置区里的和用户说放下的不要再写，"搁置 N 条"那一行由网关写。
## 答应用户的事
## 用户新说的偏好与决定
## 待跟进`

// refTitleRunes bounds a session reference's title, keeping the block well
// inside the logged bubble's EventDetailMaxRunes.
const refTitleRunes = 100

// sessionRef is the block naming a session the user hands over. The fields
// go through JSON, whose escaping of < and > keeps a title from closing the
// tag; the dashboard reads the same block back into a session card.
func sessionRef(key, name, title string) string {
	b, _ := json.Marshal(struct {
		Key   string `json:"key"`
		Name  string `json:"name,omitempty"`
		Title string `json:"title,omitempty"`
	}{key, name, textutil.TruncateRunes(title, refTitleRunes)})
	return "<naozhi-session-ref>" + string(b) + "</naozhi-session-ref>"
}

// frontRef is the block naming the line of work the user spoke in when none
// of its sessions could take what they said (SendFront). JSON keeps a name
// from closing the tag, as in sessionRef.
func frontRef(f FrontRef) string {
	b, _ := json.Marshal(struct {
		ID   string `json:"id"`
		Name string `json:"name,omitempty"`
	}{f.ID, textutil.TruncateRunes(f.Name, refTitleRunes)})
	return "<naozhi-front-ref>" + string(b) + "</naozhi-front-ref>"
}

// handoffMessage is the incoming session's first message: the summary,
// then the gateway's 任务 index ("" for none).
func handoffMessage(day, summary, index string) string {
	msg := fmt.Sprintf("<naozhi-handoff day=%q>\n%s\n</naozhi-handoff>\n", day, summary)
	if index == "" {
		return msg + "这是上一班会话留下的交接摘要。读一遍记住，回一句\"已接班\"即可。"
	}
	return msg + index + "\n这是上一班会话留下的交接摘要，和网关现在的任务索引（每个任务一行：状态 · 标题 · key 或承诺 ID · 最新结论 · 摘要路径）。读一遍记住，回一句\"已接班\"即可。"
}
