package cli

// process_event_format.go — clievent.Event → EventEntry conversion and tool input
// formatting; logEventAt is the only non-pure entry (AppendBatch + cost atomic).

import (
	"cmp"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/naozhi/naozhi/internal/apierr"
	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/textutil"
)

// EventEntriesFromEventAt converts an clievent.Event to zero or more EventEntry values,
// stamped with the caller-supplied wall-clock (shared with ev.RecvAt). Each
// known content block of an assistant message (thinking / tool_use / text)
// yields its own entry so downstream consumers don't drop blocks after the first.
func EventEntriesFromEventAt(ev clievent.Event, nowMS int64) []clievent.EventEntry {
	return eventEntriesAt(ev, nowMS, "")
}

// eventEntriesAt is EventEntriesFromEventAt with the root a Write / Edit
// entry's Path is relative to ("" leaves Path empty).
func eventEntriesAt(ev clievent.Event, nowMS int64, root string) []clievent.EventEntry {
	now := nowMS
	base := clievent.EventEntry{Time: now}
	// A cross-session message arrives as a replay no bubble showed.
	if ev.Type == "user" && ev.Peer != nil {
		return []clievent.EventEntry{peerMessageEntry(base, ev)}
	}
	// Replay events are the CLI's ack for a message already shown via the
	// optimistic bubble; logging them double-displays. readLoop skips them too.
	if ev.Type == "user" && ev.IsReplay {
		return nil
	}

	switch ev.Type {
	case "user":
		// A non-replay user frame is a tool result (or CLI-injected text) and
		// gets no row of its own; only the images a tool returned do.
		return toolResultImageEntries(base, ev.ToolResultImages)
	case "system":
		entry := base
		entry.Type = clievent.KindSystem
		entry.Summary = ev.SubType
		if ev.SubType == "init" {
			return nil
		}
		switch ev.SubType {
		case "task_started":
			entry.Type = clievent.KindTaskStart
			entry.TaskID = ev.TaskID
			entry.ToolUseID = ev.ToolUseID
			entry.TaskType = ev.TaskType
			if ev.Description != "" {
				entry.Summary = textutil.TruncateRunes(ev.Description, 120)
			}
		case "task_progress", "task_updated":
			// A workflow's progress is its panel's (RFC §9): one row per
			// snapshot flooded the ring, its persisted log and the activity line.
			if ev.WorkflowTask {
				return nil
			}
			entry.Type = clievent.KindTaskProgress
			entry.TaskID = ev.TaskID
			entry.ToolUseID = ev.ToolUseID
			// task_updated carries only a patch; the subtype is no summary (the
			// dashboard copies a progress Summary into the agent's description).
			if ev.Description != "" {
				entry.Summary = textutil.TruncateRunes(ev.Description, 120)
			} else if ev.SubType == "task_updated" {
				entry.Summary = ""
			}
			if ev.Patch != nil {
				entry.Status = ev.Patch.Status
			}
			entry.LastTool = ev.LastToolName
			if ev.Usage != nil {
				entry.ToolUses = ev.Usage.ToolUses
				entry.Tokens = ev.Usage.TotalTokens
				entry.DurationMS = ev.Usage.DurationMS
			}
		case "task_notification":
			entry.Type = clievent.KindTaskDone
			entry.TaskID = ev.TaskID
			entry.ToolUseID = ev.ToolUseID
			entry.TaskType = workflowTaskType(ev)
			// CC sends a notification's text as summary, not description; a
			// workflow's summary names the run and its outcome.
			switch {
			case ev.WorkflowTask && ev.TaskSummary != "":
				entry.Summary = textutil.TruncateRunes(ev.TaskSummary, 120)
			case ev.Description != "":
				entry.Summary = textutil.TruncateRunes(ev.Description, 120)
			case ev.TaskSummary != "":
				entry.Summary = textutil.TruncateRunes(ev.TaskSummary, 120)
			}
			entry.Status = ev.Status
			if ev.Usage != nil {
				entry.ToolUses = ev.Usage.ToolUses
				entry.Tokens = ev.Usage.TotalTokens
				entry.DurationMS = ev.Usage.DurationMS
			}
		case "peer_message_hold":
			if p := ev.Peer; p != nil {
				// A message is held, then at most released (its peer replay,
				// logged as a peer_message, follows) or dropped.
				if p.State == "released" {
					return nil
				}
				entry.Type = clievent.KindPeerHold
				entry.Peer, entry.Summary = p.Name, p.Name
				entry.Status, entry.Reason = "held", p.Cause
				if p.State == "dropped" {
					entry.Status, entry.Reason = "dropped", p.Outcome
				}
			}
		case "permission_denied", "model_refusal_no_fallback":
			if r := ev.Refusal; r != nil {
				entry.Type = clievent.KindPermissionDenied
				if ev.SubType == "model_refusal_no_fallback" {
					entry.Type = clievent.KindModelRefusal
				}
				entry.Tool = r.Tool
				entry.Reason = r.Reason
				entry.Summary, entry.Detail = textutil.TruncateRunesPair(r.Text, 120, clievent.EventDetailMaxRunes)
			}
		case "model_fallback", "model_consent_fallback", "model_refusal_fallback":
			if m := ev.ModelSwitch; m != nil {
				entry.Type = clievent.KindModelFallback
				entry.Summary = textutil.TruncateRunes(cmp.Or(m.From, "?")+" → "+m.To, 120)
				entry.Reason = m.Why
				entry.Detail = textutil.TruncateRunes(m.Text, clievent.EventDetailMaxRunes)
			}
		case "stop_hook_summary", "turn_duration", "hook_started", "hook_response",
			// 1p auth (e.g. fable-5) streams these telemetry events many times per
			// turn; un-skipped they render as bare ⚙ rows. Drop at the source so they
			// never enter ring.EventLog.
			"thinking_tokens", "background_tasks_changed",
			// Repo-mutation signals with no row-worthy payload: vcs_state_changed
			// is a re-read-the-repo hint for the Bash command already on the
			// timeline, and code_change_published re-fires on every push to a PR
			// branch; its PR reaches the dashboard header via Event.CodeChange.
			"vcs_state_changed", "code_change_published",
			// The slash-command list changed (plugin/MCP load); the frame carries
			// nothing a timeline row could show.
			"commands_changed",
			// --name titles every session at spawn; the sidebar already shows it.
			"session_title_changed",
			// Auto-mode classifier progress (checking/done) for a tool call already
			// on the timeline; no row-worthy payload. permission_denied stays a row.
			"permission_check_status",
			// An effort change after a model fallback (the fallback is its own
			// row), compaction's progress (compact_boundary stays a row) and a
			// CLI notice whose text the entry does not carry.
			"per_turn_effort_changed", "status", "informational":
			return nil
		}
		return []clievent.EventEntry{entry}
	case "assistant":
		// ACP tool_call_update events carry no Message content — pure progress for
		// an existing tool_use bubble. Synthesise a thin entry the dashboard threads
		// onto the prior tool_use by ToolUseID (Multi-Backend RFC §8.3 D17).
		if ev.SubType == "tool_result" && ev.ToolCall != nil {
			entry := base
			entry.Type = clievent.KindToolUse
			entry.ToolUseID = ev.ToolUseID
			if ev.ToolCall.Title != "" {
				entry.Tool = ev.ToolCall.Title
				entry.Summary = ev.ToolCall.Title
			}
			// Share the ToolCall pointer: ACPProtocol allocates it fresh per event and
			// downstream (eventlog Append, dashboard Marshal) only reads it.
			entry.ToolCall = ev.ToolCall
			return []clievent.EventEntry{entry}
		}
		if ev.Message == nil {
			return nil
		}
		// Skip the make() when Content is empty (rare empty thinking blocks).
		if len(ev.Message.Content) == 0 {
			return nil
		}
		// Pre-size so multi-block events avoid append-driven reallocs.
		out := make([]clievent.EventEntry, 0, len(ev.Message.Content))
		for _, block := range ev.Message.Content {
			// Skip unknown block types BEFORE the ~240 B `entry := base` copy.
			switch block.Type {
			case "thinking", "tool_use", "text":
			default:
				continue
			}
			entry := base
			switch block.Type {
			case "thinking":
				entry.Type = clievent.KindThinking
				// One UTF-8 scan derives both Summary and Detail.
				entry.Summary, entry.Detail = textutil.TruncateRunesPair(block.Text, 120, clievent.EventDetailMaxRunes)
			case "tool_use":
				entry.Type = clievent.KindToolUse
				entry.Summary = block.Name
				entry.Tool = block.Name
				switch block.Name {
				case "Agent":
					inp := parseAgentInput(block.Input)
					entry.Type = clievent.KindAgent
					entry.Subagent = inp.SubagentType
					if entry.Subagent == "" {
						entry.Subagent = inp.Name
					}
					entry.TeamName = inp.TeamName
					entry.Summary = textutil.TruncateRunes(inp.Description, 120)
					entry.Background = inp.RunInBackground
					entry.ToolUseID = block.ID
					// Reuse the parsed agentInput instead of a second Unmarshal via
					// formatToolDetail; output mirrors FormatToolInput's Agent branch.
					if inp.Description != "" {
						entry.Detail = "Agent " + textutil.TruncateRunes(inp.Description, 60)
					} else {
						entry.Detail = "Agent"
					}
				case "TodoWrite":
					entry.Detail = formatToolDetail(block)
					if todos, rawTodos, ok := clievent.ParseTodosWithRaw(block.Input); ok {
						entry.Type = clievent.KindTodo
						entry.Tool = "TodoWrite"
						entry.Summary = clievent.TodosSummary(todos)
						// Dashboard renderTodoList expects a JSON array of clievent.TodoItem, not the
						// `{"todos":[...]}` envelope; reuse the parsed RawMessage (no re-Marshal).
						entry.Detail = string(rawTodos)
					}
				default:
					entry.Detail = formatToolDetail(block)
					tagToolEntry(&entry, block, root)
				}
				// ACP tool_call events carry a progress payload (kind / status / rawOutput)
				// the dashboard renders as a folded row; forward it. Stream-json leaves
				// ev.ToolCall nil and uses the legacy Tool / Detail fields (RFC §8.3 D17).
				if ev.ToolCall != nil {
					// Shared pointer; see the tool_result branch above.
					entry.ToolCall = ev.ToolCall
				}
			case "text":
				entry.Type = clievent.KindText
				// Single-scan dual truncation; see the thinking branch.
				entry.Summary, entry.Detail = textutil.TruncateRunesPair(block.Text, 120, 16000)
				if apierr.IsEnvelope(block.Text) {
					k, _ := apierr.ClassifyError(block.Text)
					entry.ErrorClass = k.Class()
				}
			}
			// No default: the guard switch above already skips unknown block.Type.
			out = append(out, entry)
		}
		// AskUserQuestion card as its own entry, AFTER the tool_use so transcript
		// order and the Agent → task_started tool_use_id linkage are preserved.
		if ev.AskQuestion != nil {
			entry := base
			entry.Type = clievent.KindAskQuestion
			entry.Tool = "AskUserQuestion"
			entry.ToolUseID = ev.AskQuestion.ToolUseID
			// Summary is the sidebar digest; AskQuestion carries the full card.
			if len(ev.AskQuestion.Items) > 0 {
				entry.Summary = textutil.TruncateRunes(ev.AskQuestion.Items[0].Question, 120)
			} else {
				entry.Summary = "AskUserQuestion"
			}
			entry.AskQuestion = ev.AskQuestion
			out = append(out, entry)
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case "result":
		// Result is turn-boundary metadata only. The visible text was already logged
		// by preceding assistant frames (ACPProtocol.ReadEvent synthesises one at
		// stopReason, so both backends share the invariant); copying ev.Result into
		// Summary/Detail would duplicate the bubble. dashboard.js never renders "result".
		entry := base
		entry.Type = clievent.KindResult
		entry.Cost = ev.CostUSD
		// A backend rejection (kiro session/prompt error, codex failed turn)
		// names its reason in no assistant frame, so without a system line the
		// turn just stops in the dashboard with no hint why. ev.Result was
		// sanitized by the protocol.
		if ev.BackendError != nil && ev.Result != "" {
			notice := base
			notice.Type = clievent.KindSystem
			notice.Summary = ev.Result
			return []clievent.EventEntry{notice, entry}
		}
		return []clievent.EventEntry{entry}
	}
	return nil
}

// workflowTaskType is the TaskType a task_done entry carries: CC names the
// type on task_started only, so a workflow's notification is tagged from the
// Tracker's verdict (ev.WorkflowTask) for InjectHistory.
func workflowTaskType(ev clievent.Event) string {
	if ev.WorkflowTask {
		return TaskTypeWorkflow
	}
	return ""
}

// toolResultImageEntries renders one tool_result entry per result that
// returned an image, linked to its tool call by ToolUseID. The entry holds
// thumbnails and the stored originals' paths, never the originals. Detail
// stays empty so merged.contentKey identifies it by its thumbnails, which the
// Claude JSONL tier derives from the same bytes (discovery.parseHistoryLine).
func toolResultImageEntries(base clievent.EventEntry, results []clievent.ToolResultImages) []clievent.EventEntry {
	var out []clievent.EventEntry
	for _, r := range results {
		entry := base
		entry.Type = clievent.KindToolResult
		entry.ToolUseID = r.ToolUseID
		entry.Summary = textutil.TruncateRunes(r.Text, 120)
		paths := make([]string, 0, len(r.Images))
		anyPath := false
		for _, img := range r.Images {
			thumb := MakeThumbnail(img.Data, clievent.ThumbMaxDim)
			if thumb == "" {
				continue
			}
			entry.Images = append(entry.Images, thumb)
			paths = append(paths, img.Path)
			anyPath = anyPath || img.Path != ""
		}
		if len(entry.Images) == 0 {
			continue
		}
		if anyPath {
			entry.ImagePaths = paths
		}
		out = append(out, entry)
	}
	return out
}

// peerMessageEntry is the entry of an inbound cross-session message. Its UUID
// is the CLI's message uuid, which the transcript line (or, mid-turn, its
// queued_command's source_uuid) repeats, so the Claude JSONL tier's copy
// dedups against it (discovery.parseHistoryLine).
func peerMessageEntry(base clievent.EventEntry, ev clievent.Event) clievent.EventEntry {
	entry := base
	entry.Type = clievent.KindPeerMessage
	entry.UUID = textutil.DashlessUUID(ev.UUID)
	entry.Peer, entry.PeerMode = ev.Peer.Name, ev.Peer.Mode
	entry.Summary, entry.Detail = textutil.TruncateRunesPair(ev.Peer.Body, 120, clievent.EventDetailMaxRunes)
	return entry
}

// logEventAt converts an clievent.Event to one or more EventEntry values and appends them to the event log.
// readLoop passes the same time.Now() value that stamps ev.RecvAt so timestamps match,
// and for a result the run it answers, which its result entry carries.
func (p *Process) logEventAt(ev clievent.Event, nowMS int64, runID string) {
	p.meter.TrackShadow(ev, nowMS)
	// Before formatting: the entries carry the paths storeToolImages records.
	p.storeToolImages(ev.ToolResultImages)
	entries := eventEntriesAt(ev, nowMS, p.activityRoot())
	if len(entries) == 0 {
		return
	}
	if ev.Peer != nil {
		if fn := p.peerKeyFor.Load(); fn != nil {
			for i := range entries {
				entries[i].PeerKey = (*fn)(entries[i].Peer)
			}
		}
	}
	if ev.Type == "result" {
		p.meter.RecordResultCost(ev.CostUSD)
		for i := range entries {
			if entries[i].Type == clievent.KindResult {
				entries[i].RunID = runID
			}
		}
	}
	// AppendBatch takes l.mu and notifies subscribers ONCE; per-entry Append
	// would lock N times and wake eventPushLoop spuriously per block.
	p.eventLog.AppendBatch(entries)
}

// LastResultAt is when the read loop received the process's last result
// frame; zero before one.
func (p *Process) LastResultAt() time.Time { return p.meter.LastResultAt() }

// agentInput holds the parsed fields from an Agent tool call input.
type agentInput struct {
	SubagentType    string `json:"subagent_type"`
	Name            string `json:"name"`
	TeamName        string `json:"team_name"`
	Description     string `json:"description"`
	RunInBackground bool   `json:"run_in_background"`
}

func parseAgentInput(input json.RawMessage) agentInput {
	if len(input) == 0 {
		return agentInput{}
	}
	var inp agentInput
	if err := json.Unmarshal(input, &inp); err != nil {
		// Warn, not Debug: a silent zero-value return produces blank agent cards
		// and hides which CLI emitted a malformed Agent.input.
		slog.Warn("parseAgentInput: unmarshal failed",
			"err", err, "input_len", len(input))
	}
	return inp
}

func formatToolDetail(block clievent.ContentBlock) string {
	if len(block.Input) == 0 {
		return block.Name
	}
	return clievent.FormatToolInput(block.Name, block.Input)
}
