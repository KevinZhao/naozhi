// Package wsproto is the single source of truth for the browser WebSocket
// protocol (#2535): every message type the dashboard can receive or send is
// a constant here, and every outbound frame is a per-type struct whose JSON
// shape is pinned byte-for-byte against the legacy node.ServerMsg flat union
// (golden tests in frames_golden_test.go). The node RPC protocol
// (node.ReverseMsg, ProtocolVersion handshake) is deliberately NOT here —
// wsproto is the browser wire only.
//
// Frames are constructed through the New* functions, which stamp Type;
// construction sites never write a type literal. Field declaration order
// inside every frame follows node.ServerMsg's order so the marshaled bytes
// stay identical through the migration (relay passes frames through as raw
// bytes; byte identity is the cheap way to prove ~100 mechanical call-site
// rewrites changed nothing).
package wsproto

import (
	"encoding/json"

	"github.com/naozhi/naozhi/internal/cli/clievent"
	"github.com/naozhi/naozhi/internal/cli/workflow"
)

// MsgType names one browser WS message type.
type MsgType string

// Outbound (server → browser) message types.
const (
	TypeAuthOK                 MsgType = "auth_ok"
	TypeAuthFail               MsgType = "auth_fail"
	TypePong                   MsgType = "pong"
	TypeError                  MsgType = "error"
	TypeSubscribed             MsgType = "subscribed"
	TypeUnsubscribed           MsgType = "unsubscribed"
	TypeHistory                MsgType = "history"
	TypeEvent                  MsgType = "event"
	TypeSendAck                MsgType = "send_ack"
	TypeSendError              MsgType = "send_error"
	TypeInterruptAck           MsgType = "interrupt_ack"
	TypeSessionState           MsgType = "session_state"
	TypeSessionsUpdate         MsgType = "sessions_update"
	TypeRunStarted             MsgType = "run_started"
	TypeRunEnded               MsgType = "run_ended"
	TypeAgentEvent             MsgType = "agent_event"
	TypeAgentMeta              MsgType = "agent_meta"
	TypeAgentDone              MsgType = "agent_done"
	TypeAgentSubscribeRejected MsgType = "agent_subscribe_rejected"
	TypeWorkflowState          MsgType = "workflow_state"
	TypeWorkflowSet            MsgType = "workflow_set"
	TypeNotify                 MsgType = "notify"
	TypeInboxCount             MsgType = "inbox_count"
	TypeSessionNote            MsgType = "session_note"
	TypeMeetingState           MsgType = "meeting_state"
)

// Inbound (browser → server) message types, parsed out of node.ClientMsg.
const (
	TypeAuth             MsgType = "auth"
	TypeSubscribe        MsgType = "subscribe"
	TypeUnsubscribe      MsgType = "unsubscribe"
	TypeSend             MsgType = "send"
	TypeInterrupt        MsgType = "interrupt"
	TypePing             MsgType = "ping"
	TypeAgentSubscribe   MsgType = "agent_subscribe"
	TypeAgentUnsubscribe MsgType = "agent_unsubscribe"
	// TypeViewing names the session this connection has open in a visible,
	// focused tab, "" for none; the dashboard renews it while the session
	// stays open (custody's "you are at it", internal/planner/custody).
	TypeViewing MsgType = "viewing"
)

// AgentMetaPatch carries aggregator counters pushed out-of-band so the
// dashboard can refresh a banner row without re-rendering the agent view.
// node.AgentMetaPatch aliases this type.
type AgentMetaPatch struct {
	LastTool   string `json:"last_tool,omitempty"`
	LastDetail string `json:"last_detail,omitempty"`
	ToolUses   int    `json:"tool_uses,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
}

// ── outbound frames ─────────────────────────────────────────────────────────
//
// One struct per type, fields limited to what that type actually carries.
// Callers go through New*; writing a frame literal without it leaves Type
// empty and the frame registry test red.

// AuthOK carries the asset version of the dashboard page the hub's server
// serves; a tab whose page names another version runs other assets.
type AuthOK struct {
	Type         MsgType `json:"type"`
	AssetVersion string  `json:"asset_version,omitempty"`
}

func NewAuthOK(f AuthOK) AuthOK { f.Type = TypeAuthOK; return f }

type AuthFail struct {
	Type  MsgType `json:"type"`
	Error string  `json:"error,omitempty"`
	// RetryAfter (seconds, advisory) is set only on rate-limit auth_fail,
	// mirroring the HTTP Retry-After header on /api/auth/login 429.
	RetryAfter int `json:"retry_after,omitempty"`
}

func NewAuthFail(f AuthFail) AuthFail { f.Type = TypeAuthFail; return f }

type Pong struct {
	Type MsgType `json:"type"`
}

func NewPong() Pong { return Pong{Type: TypePong} }

type Error struct {
	Type  MsgType `json:"type"`
	Key   string  `json:"key,omitempty"`
	Error string  `json:"error,omitempty"`
	Node  string  `json:"node,omitempty"`
}

func NewError(f Error) Error { f.Type = TypeError; return f }

type Subscribed struct {
	Type   MsgType `json:"type"`
	Key    string  `json:"key,omitempty"`
	State  string  `json:"state,omitempty"`
	Reason string  `json:"reason,omitempty"`
	Node   string  `json:"node,omitempty"`
}

func NewSubscribed(f Subscribed) Subscribed { f.Type = TypeSubscribed; return f }

type Unsubscribed struct {
	Type MsgType `json:"type"`
	Key  string  `json:"key,omitempty"`
	Node string  `json:"node,omitempty"`
}

func NewUnsubscribed(f Unsubscribed) Unsubscribed { f.Type = TypeUnsubscribed; return f }

type History struct {
	Type   MsgType               `json:"type"`
	Key    string                `json:"key,omitempty"`
	Events []clievent.EventEntry `json:"events,omitempty"`
	Node   string                `json:"node,omitempty"`
	// HasMore, on the initial frame, says whether events older than the
	// slice exist. *bool so an explicit false still serializes; nil means
	// "fall back to the client's length heuristic".
	HasMore *bool `json:"has_more,omitempty"`
	// Initial marks the opening page the dashboard renders by replacing the
	// pane; every incremental append MUST leave it false.
	Initial bool `json:"initial,omitempty"`
}

// NewHistory, NewEvent and NewAgentEvent carry their entries through
// clievent.ForWire, so every WS frame holding an EventEntry leaves without
// the local agent-linkage fields and with credential shapes redacted.
func NewHistory(f History) History {
	f.Type = TypeHistory
	f.Events = clievent.ForWire(f.Events)
	return f
}

type Event struct {
	Type  MsgType              `json:"type"`
	Key   string               `json:"key,omitempty"`
	Event *clievent.EventEntry `json:"event,omitempty"`
	Node  string               `json:"node,omitempty"`
}

func NewEvent(f Event) Event {
	f.Type = TypeEvent
	f.Event = clievent.ForWireOne(f.Event)
	return f
}

type SendAck struct {
	Type   MsgType `json:"type"`
	Key    string  `json:"key,omitempty"`
	ID     string  `json:"id,omitempty"`
	Status string  `json:"status,omitempty"`
	Error  string  `json:"error,omitempty"`
	Node   string  `json:"node,omitempty"`
	// TurnID is the send_id an "unknown" ack's retry must reuse.
	TurnID string `json:"turn_id,omitempty"`
}

func NewSendAck(f SendAck) SendAck { f.Type = TypeSendAck; return f }

type SendError struct {
	Type  MsgType `json:"type"`
	Key   string  `json:"key,omitempty"`
	Error string  `json:"error,omitempty"`
	Node  string  `json:"node,omitempty"`
	// SendID is the failed request's send_id: the tab that made it finds its
	// text and bubble by it, every other tab ignores the frame. Empty for a
	// request that named none.
	SendID string `json:"send_id,omitempty"`
	// Status "unknown" with TurnID: a remote send's answer was lost, and the
	// retry must reuse TurnID (as send_ack "unknown").
	Status string `json:"status,omitempty"`
	TurnID string `json:"turn_id,omitempty"`
}

func NewSendError(f SendError) SendError { f.Type = TypeSendError; return f }

type InterruptAck struct {
	Type   MsgType `json:"type"`
	Key    string  `json:"key,omitempty"`
	ID     string  `json:"id,omitempty"`
	Status string  `json:"status,omitempty"`
	Error  string  `json:"error,omitempty"`
	Node   string  `json:"node,omitempty"`
}

func NewInterruptAck(f InterruptAck) InterruptAck { f.Type = TypeInterruptAck; return f }

type SessionState struct {
	Type   MsgType `json:"type"`
	Key    string  `json:"key,omitempty"`
	State  string  `json:"state,omitempty"`
	Reason string  `json:"reason,omitempty"`
	Node   string  `json:"node,omitempty"`
}

func NewSessionState(f SessionState) SessionState { f.Type = TypeSessionState; return f }

type SessionsUpdate struct {
	Type MsgType `json:"type"`
}

func NewSessionsUpdate() SessionsUpdate { return SessionsUpdate{Type: TypeSessionsUpdate} }

// RunStarted / RunEnded are the subsystem-neutral run-lifecycle frames
// (#2540): the wire projection of runtelemetry.RunRecord, with Subsystem
// discriminating the producer. They replaced four per-subsystem frames
// (cron_run_started/ended, daemon_run_started/ended) that spelled the same
// facts in two field vocabularies — job_id vs name, and a dashboard that had
// to know every producer to render "a run happened".

type RunStarted struct {
	Type      MsgType `json:"type"`
	Subsystem string  `json:"subsystem"`
	OwnerID   string  `json:"owner_id"`
	RunID     string  `json:"run_id"`
	StartedAt int64   `json:"started_at"`
	Trigger   string  `json:"trigger,omitempty"`
	SessionID string  `json:"session_id,omitempty"`
	Fresh     bool    `json:"fresh,omitempty"`
}

func NewRunStarted(f RunStarted) RunStarted { f.Type = TypeRunStarted; return f }

// RunEnded fires for every terminal state (succeeded / failed / skipped /
// timed_out / canceled). ErrorMsg is present only when the producing
// subsystem's policy allows it on the wire — cron passes it through
// post-redaction, sysession never does (system-session.md §9.4); that policy
// lives at the broadcast boundary, not here.
type RunEnded struct {
	Type       MsgType `json:"type"`
	Subsystem  string  `json:"subsystem"`
	OwnerID    string  `json:"owner_id"`
	RunID      string  `json:"run_id"`
	State      string  `json:"state"`
	StartedAt  int64   `json:"started_at,omitempty"`
	EndedAt    int64   `json:"ended_at,omitempty"`
	DurationMS int64   `json:"duration_ms,omitempty"`
	SessionID  string  `json:"session_id,omitempty"`
	ErrorClass string  `json:"error_class,omitempty"`
	ErrorMsg   string  `json:"error_msg,omitempty"`
	Trigger    string  `json:"trigger,omitempty"`
}

func NewRunEnded(f RunEnded) RunEnded { f.Type = TypeRunEnded; return f }

type AgentEvent struct {
	Type   MsgType              `json:"type"`
	Key    string               `json:"key,omitempty"`
	Event  *clievent.EventEntry `json:"event,omitempty"`
	TaskID string               `json:"task_id,omitempty"`
}

func NewAgentEvent(f AgentEvent) AgentEvent {
	f.Type = TypeAgentEvent
	f.Event = clievent.ForWireOne(f.Event)
	return f
}

type AgentMeta struct {
	Type      MsgType         `json:"type"`
	Key       string          `json:"key,omitempty"`
	TaskID    string          `json:"task_id,omitempty"`
	AgentMeta *AgentMetaPatch `json:"meta,omitempty"`
}

func NewAgentMeta(f AgentMeta) AgentMeta { f.Type = TypeAgentMeta; return f }

type AgentDone struct {
	Type   MsgType `json:"type"`
	Key    string  `json:"key,omitempty"`
	Status string  `json:"status,omitempty"`
	TaskID string  `json:"task_id,omitempty"`
}

func NewAgentDone(f AgentDone) AgentDone { f.Type = TypeAgentDone; return f }

type AgentSubscribeRejected struct {
	Type   MsgType `json:"type"`
	Key    string  `json:"key,omitempty"`
	Reason string  `json:"reason,omitempty"`
	TaskID string  `json:"task_id,omitempty"`
}

func NewAgentSubscribeRejected(f AgentSubscribeRejected) AgentSubscribeRejected {
	f.Type = TypeAgentSubscribeRejected
	return f
}

// WorkflowState carries one workflow of a subscribed session's board
// (docs/rfc/workflow-dashboard.md §6.1). A full frame (BaseVersion 0) holds
// the header and phases and never rows; a delta holds every row whose rev
// is above BaseVersion, less RowsOmitted ones the frame budget left out.
// Versions are the board's, in the space of GET /api/sessions/workflow.
type WorkflowState struct {
	Type        MsgType           `json:"type"`
	Key         string            `json:"key"`
	Node        string            `json:"node,omitempty"`
	TaskID      string            `json:"task_id"`
	Epoch       string            `json:"epoch"`
	Version     uint64            `json:"version"`
	BaseVersion uint64            `json:"base_version,omitempty"`
	Full        bool              `json:"full"`
	ServerNow   int64             `json:"server_now"` // ms
	RowsOmitted int               `json:"rows_omitted,omitempty"`
	Workflow    workflow.WireView `json:"workflow"`
}

func NewWorkflowState(f WorkflowState) WorkflowState { f.Type = TypeWorkflowState; return f }

// WorkflowSet lists every task the subscribed session's board publishes
// (empty for an empty board); the dashboard drops what it no longer names.
type WorkflowSet struct {
	Type      MsgType  `json:"type"`
	Key       string   `json:"key"`
	Node      string   `json:"node,omitempty"`
	Epoch     string   `json:"epoch"`
	TaskIDs   []string `json:"task_ids"`
	ServerNow int64    `json:"server_now"` // ms
}

// NewWorkflowSet stamps Type; nil TaskIDs encode as [].
func NewWorkflowSet(f WorkflowSet) WorkflowSet {
	f.Type = TypeWorkflowSet
	if f.TaskIDs == nil {
		f.TaskIDs = []string{}
	}
	return f
}

// Notify asks every dashboard to show a browser notification for an inbox
// item, if its page is in the background (docs/rfc/planner.md §10.1). Key
// is the session a click opens ("" for none). Title and Body are the
// gateway's own text: state and names, never tool output.
type Notify struct {
	Type  MsgType `json:"type"`
	ID    string  `json:"id"`
	Kind  string  `json:"kind"`
	Level string  `json:"level"`
	Title string  `json:"title"`
	Body  string  `json:"body,omitempty"`
	Key   string  `json:"key,omitempty"`
}

func NewNotify(f Notify) Notify { f.Type = TypeNotify; return f }

// InboxCount counts the open "等你" items, sent when they change (a page
// takes its first count from GET /api/inbox). Open is every open item,
// Badge those that wait on the user to act: questions, decisions and errors
// (§15.7 S1).
type InboxCount struct {
	Type  MsgType `json:"type"`
	Open  int     `json:"open"`
	Badge int     `json:"badge"`
}

func NewInboxCount(open, badge int) InboxCount {
	return InboxCount{Type: TypeInboxCount, Open: open, Badge: badge}
}

// SessionNote carries one new gateway side note on session Key
// (docs/rfc/planner.md §15.3 ③), as GET /api/sessions/notes lists it. It is
// not a session event: it starts no turn and never reaches the CLI.
type SessionNote struct {
	Type MsgType         `json:"type"`
	Key  string          `json:"key"`
	Note json.RawMessage `json:"note"`
}

func NewSessionNote(key string, note json.RawMessage) SessionNote {
	return SessionNote{Type: TypeSessionNote, Key: key, Note: note}
}

// MeetingState is the meeting recorder's status (meeting.Status), sent when
// it changes: the red "录音中" strip on every view follows it
// (docs/rfc/meeting-notes.md §6).
type MeetingState struct {
	Type  MsgType         `json:"type"`
	State json.RawMessage `json:"state"`
}

func NewMeetingState(state json.RawMessage) MeetingState {
	return MeetingState{Type: TypeMeetingState, State: state}
}
