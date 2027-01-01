// Package wire defines the frames a device and a team server exchange over
// the /v2/ws WebSocket. It depends on nothing but the agent event type, so
// both sides import it.
package wire

import (
	"encoding/json"

	"agentlite/internal/agent"
)

// Version is the protocol version carried in every frame.
const Version = 2

// Frame types.
const (
	TypeHello    = "hello"    // device → server, first frame
	TypeWelcome  = "welcome"  // server → device, answer to hello
	TypePing     = "ping"     // device → server, every PingInterval
	TypePong     = "pong"     // server → device
	TypePresence = "presence" // server → device: a co-member came or went
	TypeChanged  = "changed"  // server → device: something changed, fetch it over REST

	// Synced threads. Frame.Thread names the thread.
	TypeSub      = "sub"       // device → server: follow a thread from a sequence on
	TypeUnsub    = "unsub"     // device → server: stop following it
	TypeEvent    = "ev"        // server → device: one event of a followed thread
	TypeInput    = "input"     // device → server: a user message
	TypeInputAck = "input_ack" // server → device: the message was accepted, or why not
	TypeAbort    = "abort"     // device → server: stop the running turn
	TypeError    = "error"     // server → device: a sub or an abort was refused

	// Device execution. Frame.ID is the call ID.
	TypeCall    = "call"    // server → device: run a tool
	TypeResult  = "result"  // device → server: what it returned
	TypeCancel  = "cancel"  // server → device: the result is no longer wanted
	TypeJournal = "journal" // device → server, after welcome: outcomes of recent calls
)

// Values of Hello.Roles.
const (
	RoleClient   = "client"   // shows threads
	RoleExecutor = "executor" // runs tool calls for the threads bound to it
)

// Values of ThreadInput.Mode.
const (
	ModeQueue = "queue" // default: runs after the current turn
	ModeSteer = "steer" // joins the current turn at its next step
)

// Values of ToolResult.CallState and of the call_state of a device_offline error.
const (
	CallDone       = "done"        // the tool ran; Content is its result
	CallNotStarted = "not_started" // the tool did not run, it is safe to call it again
	CallUnknown    = "unknown"     // the tool may have run
)

// Kinds of a changed frame.
const (
	KindProject = "project" // files, header or lifecycle of a Team Project
	KindMembers = "members" // membership or roles of a Team Project

	KindSnapshots = "snapshots" // shared snapshots of a Team Project
	KindProposals = "proposals" // proposals waiting for review, or decided
	KindArtifacts = "artifacts" // shared deliverables and their comments
	KindIM        = "im"        // IM conversations, messages, exchanges or directory
	KindIMKnocks  = "im_knocks" // inbound LAN contact knock requests

	// Sent only to the user's own connections.
	KindThreads = "threads" // one of the user's synced threads was added, changed or deleted
	KindDevices = "devices" // one of the user's devices connected or disconnected
)

// Frame is one WebSocket text message.
type Frame struct {
	V      int             `json:"v"`
	Type   string          `json:"t"`
	ID     string          `json:"id,omitempty"`
	Thread string          `json:"th,omitempty"`
	Seq    uint64          `json:"seq,omitempty"`
	Body   json.RawMessage `json:"b,omitempty"`
}

// Hello is the body of a hello frame.
type Hello struct {
	DeviceID   string `json:"device_id,omitempty"`
	AppVersion string `json:"app_version,omitempty"`

	DeviceName string   `json:"device_name,omitempty"`
	Platform   string   `json:"platform,omitempty"`
	Roles      []string `json:"roles,omitempty"`
	ToolHash   string   `json:"tool_hash,omitempty"` // of the tool schemas this build routes
	L1Hash     string   `json:"l1_hash,omitempty"`   // of this build's canonical system text
	UserActive bool     `json:"user_active,omitempty"`
}

// Welcome is the body of a welcome frame.
type Welcome struct {
	ServerID   string `json:"server_id"`
	UID        string `json:"uid"`
	Handle     string `json:"handle"`
	ServerTime int64  `json:"server_time"`

	HeartbeatS int              `json:"heartbeat_s,omitempty"`
	Threads    []WelcomeThread  `json:"threads,omitempty"`
	Projects   []WelcomeProject `json:"projects,omitempty"`
}

// WelcomeThread is one of the user's own threads and its last event.
type WelcomeThread struct {
	ID      string `json:"id"`
	LastSeq uint64 `json:"last_seq"`
	Running bool   `json:"running,omitempty"`
}

// WelcomeProject is one of the user's Team Projects and its last change.
type WelcomeProject struct {
	ID  string `json:"id"`
	Seq uint64 `json:"seq"`
}

// Presence is the body of a presence frame.
type Presence struct {
	UID    string `json:"uid"`
	Handle string `json:"handle"`
	Online bool   `json:"online"`
}

// Changed is the body of a changed frame. It carries no content: the device
// asks the REST API for what is new since the sequence it already has.
type Changed struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
	Seq  uint64 `json:"seq"`
}

// Sub is the body of a sub frame: events after Since are wanted.
type Sub struct {
	Since uint64 `json:"since"`
}

// EventEnvelope is one persisted event of a thread. Seq starts at 1 and
// never skips.
type EventEnvelope struct {
	Seq   uint64      `json:"seq"`
	At    int64       `json:"at"` // Unix milliseconds
	Event agent.Event `json:"event"`
}

// ThreadInput is one user message to a thread.
type ThreadInput struct {
	Key      string `json:"key,omitempty"` // idempotency key: a repeat is acknowledged, not run
	Text     string `json:"text"`
	Mode     string `json:"mode,omitempty"`
	Model    string `json:"model,omitempty"`
	Thinking string `json:"thinking,omitempty"`
}

// InputAck answers an input frame; it carries the input frame's ID.
type InputAck struct {
	Seq    uint64 `json:"seq"` // last event before the message
	Queued bool   `json:"queued,omitempty"`
	Error  string `json:"error,omitempty"`
}

// ToolCall asks the bound device to run one tool.
type ToolCall struct {
	CallID    string         `json:"call_id"`
	ThreadID  string         `json:"thread_id"`
	Tool      string         `json:"tool"`
	Args      map[string]any `json:"args,omitempty"`
	TimeoutMs int            `json:"timeout_ms,omitempty"`
}

// ToolResult is what the tool returned on the device.
type ToolResult struct {
	CallID    string `json:"call_id"`
	Content   string `json:"content"`
	IsError   bool   `json:"is_error,omitempty"`
	CallState string `json:"call_state,omitempty"`
}

// ErrorBody is the body of an error frame, the answer to a sub or an abort
// that was refused. The frame carries the ID and the thread of the request.
type ErrorBody struct {
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// CancelCall tells the device that nobody waits for a call any more.
type CancelCall struct {
	CallID string `json:"call_id"`
}

// Journal lists the calls a device finished recently. The device sends it
// after each welcome: a result whose frame was lost is recovered from it.
type Journal struct {
	Entries []JournalEntry `json:"entries"`
	// Running lists the calls the device is still working on.
	Running []string `json:"running,omitempty"`
}

// JournalEntry is the outcome of one finished call.
type JournalEntry struct {
	CallID     string `json:"call_id"`
	ThreadID   string `json:"thread_id"`
	Tool       string `json:"tool"`
	Content    string `json:"content"`
	IsError    bool   `json:"is_error,omitempty"`
	FinishedAt int64  `json:"finished_at"` // Unix milliseconds
}

// New builds a frame of type t with body marshalled from body (nil for none).
func New(t string, body any) Frame {
	f := Frame{V: Version, Type: t}
	if body != nil {
		if raw, err := json.Marshal(body); err == nil {
			f.Body = raw
		}
	}
	return f
}

// Decode parses one text message.
func Decode(raw []byte) (Frame, error) {
	var f Frame
	err := json.Unmarshal(raw, &f)
	return f, err
}
