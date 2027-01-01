// Package agent defines the Backend the chat talks to (plan §6.4). The Pi
// adapter lives in agent/pi; Fake is a scripted backend for tests and for
// running the UI without a model.
package agent

// Status is the agent's process state.
type Status string

const (
	Starting Status = "starting"
	Ready    Status = "ready"
	Busy     Status = "busy" // a run is going
	Offline  Status = "offline"
)

// EventKind names an Event.
type EventKind string

const (
	TextDelta       EventKind = "text_delta"       // Text holds the new text
	ThinkDelta      EventKind = "think_delta"      // Text holds new reasoning text
	ToolStart       EventKind = "tool_start"       // Tool, ToolID, Args (JSON)
	ToolEnd         EventKind = "tool_end"         // Tool, ToolID, Result, IsError
	QueuedTurnStart EventKind = "queued_turn_start" // a queued FollowUp/Steer user message started its sub-turn
	TurnDone        EventKind = "turn_done"        // the run settled; Aborted says how
	Error           EventKind = "error"            // Text: a message for the user
	Retrying        EventKind = "retrying"         // Text: why
	StatusChg       EventKind = "status"           // Status
	CompactionStart EventKind = "compaction_start" // Text: reason ("manual" | "threshold" | "overflow")
	CompactionEnd   EventKind = "compaction_end"   // TokensBefore, TokensAfter, IsError, Aborted, Text

	// UserInput is a message a user sent to a synced thread. Only the event log
	// of a synced thread has it, so that every device and the web console can
	// show the whole conversation. Text is the message, EntryID its key.
	UserInput EventKind = "user_input"
)

// Event is something the agent did.
type Event struct {
	Kind         EventKind `json:"kind"`
	Text         string    `json:"text,omitempty"`
	Tool         string    `json:"tool,omitempty"`
	ToolID       string    `json:"tool_id,omitempty"` // pairs a ToolStart with its ToolEnd
	Args         string    `json:"args,omitempty"`    // the tool's arguments, JSON (ToolStart)
	Result       string    `json:"result,omitempty"`  // the tool's result text, cut short (ToolEnd)
	Details      any       `json:"details,omitempty"` // structured tool details (e.g. codemode call subjects)
	IsError      bool      `json:"is_error,omitempty"`
	Aborted      bool      `json:"aborted,omitempty"`
	Status       Status    `json:"status,omitempty"`
	EntryID      string    `json:"entry_id,omitempty"`      // active session leaf entry ID (e.g. on TurnDone)
	TokensBefore int       `json:"tokens_before,omitempty"` // pre-compaction context tokens (CompactionEnd)
	TokensAfter  int       `json:"tokens_after,omitempty"`  // post-compaction estimated context tokens (CompactionEnd)
}

// Backend runs the agent. Methods may be called from any goroutine; events
// arrive on the channel from Events in order.
type Backend interface {
	// Prompt sends a message. While a run is going it is queued as a
	// follow-up.
	Prompt(text string) error
	// Abort stops the current run.
	Abort() error
	// NewSession starts a new conversation.
	NewSession() error
	// SetModel switches the model and thinking level.
	SetModel(model, thinking string) error
	// Events streams what the agent does.
	Events() <-chan Event
	// Status reports the current state.
	Status() Status
	// Restart restarts a backend that went offline.
	Restart() error
	// Close stops the backend.
	Close() error
}

// BGTask is a point-in-time snapshot of one non-blocking background worker task.
type BGTask struct {
	ID              string
	Title           string
	Mode            string // "fresh" | "fork"
	Status          string // "queued" | "running" | "completed" | "failed" | "cancelled"
	Model           string
	OutputFile      string
	ActiveTool      string
	ToolCallCount   int
	TurnCount       int
	TotalTokens     int
	ElapsedMs       int64
	Summary         string
	Error           string
	OriginSessionID string
}

// BackgroundController is optionally implemented by a Backend that supports
// non-blocking background worker delegation (pi-go ext/bgworker).
type BackgroundController interface {
	BGTasks() []BGTask
	CancelBGTask(id string, all bool) []string
	SteerBGTask(id, message, delivery string) error
	ReadBGOutput(id string) (string, error)
}

// SessionUsage holds aggregate token & prompt-cache statistics for the active
// session (reported from provider usage chunks), plus ContextTokens and
// latest-turn cache metrics (LastInput / LastCacheRead / LastColdStart) so the
// UI can display live prefix-cache health alongside cumulative session savings.
type SessionUsage struct {
	Input         int
	Output        int
	CacheRead     int
	CacheWrite    int
	Total         int
	ContextTokens int
	ContextWindow int
	Cost          float64

	LastInput     int
	LastCacheRead int
	LastColdStart bool
}

// CacheHitRate returns the cumulative prompt-cache hit percentage (0–100) across
// the active session, or (0, false) before any prompt tokens are accounted for.
func (u SessionUsage) CacheHitRate() (int, bool) {
	return cacheHitPct(u.Input+u.CacheWrite, u.CacheRead)
}

// LastCacheHitRate returns the latest assistant turn's prompt-cache hit
// percentage (0–100) for real-time harness health diagnostics, falling back to
// the cumulative CacheHitRate when per-turn stats are unavailable.
func (u SessionUsage) LastCacheHitRate() (int, bool) {
	if u.LastInput+u.LastCacheRead > 0 {
		return cacheHitPct(u.LastInput, u.LastCacheRead)
	}
	return u.CacheHitRate()
}

func cacheHitPct(uncached, cached int) (int, bool) {
	denom := uncached + cached
	if denom <= 0 {
		return 0, false
	}
	pct := (cached*100 + denom/2) / denom
	if pct < 0 {
		pct = 0
	}
	if pct > 100 {
		pct = 100
	}
	return pct, true
}

// StatsProvider is optionally implemented by a Backend that tracks real-time
// session token and prompt-cache usage.
type StatsProvider interface {
	SessionStats() SessionUsage
}

// CompactionStateProvider is optionally implemented by a Backend that reports
// whether context compaction is currently in progress.
type CompactionStateProvider interface {
	IsCompacting() bool
}

// SubagentProfileInfo summarizes a built-in or discovered ext/subagent profile
// for display in Extensions -> Agent without coupling shell to pi-go internals.
type SubagentProfileInfo struct {
	Name           string
	Aliases        []string
	Description    string
	Source         string // "builtin" | "user" | "project" | "override"
	DefaultContext string // "fresh" | "fork" (subagent context mode, distinct from pi-go session Fork)
	Tools          []string
	ReadOnly       bool
}

// SubagentProvider is optionally implemented by Backends that mount pi-go's
// built-in ext/subagent extension alongside ext/bgworker.
type SubagentProvider interface {
	SubagentProfiles() []SubagentProfileInfo
	ActiveSubagentRuns() int
}

// SessionStep represents a single reasoning block or tool execution captured
// inside an assistant turn when reconstructing persisted JSONL sessions.
type SessionStep struct {
	Kind       string // "think" | "tool"
	Tool       string // tool name for Kind=="tool"
	ToolID     string
	Args       string   // JSON-encoded tool arguments
	Result     string   // trimmed tool output / stdout
	Files      []string // subject file paths extracted from structured Details (e.g. codemode writes/edits)
	Text       string   // full reasoning text for Kind=="think"
	IsError    bool
	DurationMs int64
	Timestamp  int64 // unix milliseconds
}

// MessagePart is a lightweight attachment reference. Payload bytes stay out of
// the reconstructed transcript.
type MessagePart struct {
	ID            string `json:"id,omitempty"`
	Kind          string `json:"kind"` // image | file | artifact
	DeliveryID    string `json:"delivery_id,omitempty"`
	AssetID       string `json:"asset_id,omitempty"`
	ArtifactID    string `json:"artifact_id,omitempty"`
	RevisionID    string `json:"revision_id,omitempty"`
	Name          string `json:"name,omitempty"`
	MIME          string `json:"mime,omitempty"`
	Width         int    `json:"width,omitempty"`
	Height        int    `json:"height,omitempty"`
	Size          int64  `json:"size,omitempty"`
	Caption       string `json:"caption,omitempty"`
	WidgetAlias   string `json:"widget_alias,omitempty"`
	WidgetDisplay string `json:"widget_display,omitempty"`
}

// SessionMessage is a single user or assistant message reconstructed from a
// persisted session file when switching between Main Chat, Side Chats, and
// Workbench sessions.
type SessionMessage struct {
	EntryID   string // pi-go session.Entry.ID (final leaf Entry.ID for multi-step assistant turns)
	Role      string // "user" | "assistant"
	Text      string
	Parts     []MessagePart `json:"parts,omitempty"`
	Steps     []SessionStep // ordered thinking & tool-call steps for Role=="assistant"
	Model     string
	Timestamp int64 // unix milliseconds
	ElapsedMs int64 // total turn duration in milliseconds if known
}

// SessionController is optionally implemented by a Backend that supports
// switching between persistent JSONL sessions (Main Chat + Side Chats) and
// triggering proactive sweet-spot context compaction.
type SessionController interface {
	CurrentSessionFile() string
	SwitchSession(sessionPath string) ([]SessionMessage, error)
	NewSessionFile(name string) (string, error)
	SetSessionName(name string)
	SessionMessages() []SessionMessage
	Compact(customInstructions string) error
}

// SessionTreeController is optionally implemented by a Backend that supports
// non-destructive session forking (preserving KV-Cache prefix hits) and true
// session tree rewinding.
type SessionTreeController interface {
	// ForkSessionAt creates a new persistent JSONL session file branching from
	// targetEntryID (or the current leaf when targetEntryID == "") WITHOUT
	// mutating the parent runtime's active session. The child JSONL preserves
	// byte-identical prior message entries so KV-Cache prefix hits carry over.
	ForkSessionAt(targetEntryID, name string) (newSessionPath string, err error)

	// RewindSessionTo truly rewinds the live pi-go session tree so its leaf
	// points to the entry immediately BEFORE beforeEntryID (removing the target
	// turn and everything after it from active LLM context), returning the
	// updated reconstructed SessionMessages.
	RewindSessionTo(beforeEntryID string) ([]SessionMessage, error)

	// CurrentLeafEntryID returns the active pi-go session's current leaf entry ID.
	CurrentLeafEntryID() string
}

// ImageAttachment is a base64-encoded image attached to a prompt, steer, or follow-up.
type ImageAttachment struct {
	Data        string // base64-encoded image bytes
	MimeType    string // e.g. "image/png", "image/jpeg"
	Label       string // optional filename or "AppShot"
	FilePath    string // optional local source path when dropped/pasted from disk
	AppName     string // optional foreground app name (from AppShot)
	WindowTitle string // optional foreground window title (from AppShot)
	AXSummary   string // optional Accessibility/URL text summary (also serves text-only models)
}

// SteeringController is optionally implemented by a Backend that supports
// mid-flight steering, queued follow-ups, and multimodal image attachments.
type SteeringController interface {
	// Steer injects mid-flight guidance into a running turn (interrupting at next tool boundary).
	Steer(text string, images []ImageAttachment) error
	// FollowUp queues a message to run right after the current turn finishes.
	FollowUp(text string, images []ImageAttachment) error
	// PromptWithImages starts a turn (or queues follow-up if busy) with optional images.
	PromptWithImages(text string, images []ImageAttachment) error
}

// HookExecution records a single lifecycle hook invocation during a turn.
type HookExecution struct {
	Event      string // "SessionStart" | "PreToolUse" | "PostToolUse" | "Stop" | "PreCompact"
	Name       string
	Command    string
	DurationMs int64
	Blocked    bool
	Error      string
	Timestamp  int64 // unix milliseconds
}

// HookController is optionally implemented by a Backend that executes and
// records user-configured lifecycle hooks from <AgentDir>/hooks.json.
type HookController interface {
	LastTurnHooks() []HookExecution
	HookConfigPath() string
}

// ContextImageItem describes an image block in the active session branch along
// with its estimated context token cost and user-controlled offload state.
type ContextImageItem struct {
	ID         string // stable key e.g. "<entryID>:<imgIdx>"
	EntryID    string
	ImageIndex int
	Turn       int
	Role       string
	MimeType   string
	ByteSize   int
	EstTokens  int
	Offloaded  bool
	ThumbPNG   []byte // optional small <=96px thumbnail PNG for UI popover
}

// TokenEconSnapshot reports cumulative creation-time stdout compression savings,
// active vs. offloaded context images, and compaction archive verification state.
type TokenEconSnapshot struct {
	SavedTokens        int64
	CompressedCommands int64
	TotalImages        int
	ActiveImages       int
	OffloadedImages    int
	OffloadedTokens    int
	LastArchivePath    string
	LastGapVerified    bool
}

// TokenEconProvider is optionally implemented by a Backend that supports
// creation-time tool output compression, KV-Cache-safe context image offloading,
// and lossless compaction archiving with gap verification.
type TokenEconProvider interface {
	TokenEconStats() TokenEconSnapshot
	ContextImages() []ContextImageItem
	SetContextImageOffloaded(id string, offloaded bool) error
	KeepLatestContextImages(keepN int) (changed int, err error)
}

// InterruptedTurn describes a session branch whose last turn was cut short
// by an abrupt process exit or crash before completing.
type InterruptedTurn struct {
	RepairedToolCalls []string `json:"repaired_tool_calls,omitempty"`
	UnansweredUser    bool     `json:"unanswered_user,omitempty"`
	LastUserText      string   `json:"last_user_text,omitempty"`
}

// Interrupted reports whether the session tail was cut off mid-turn.
func (it InterruptedTurn) Interrupted() bool {
	return len(it.RepairedToolCalls) > 0 || it.UnansweredUser
}

// InterruptedTurnController is optionally implemented by Backends that
// automatically heal dangling tool_use tails on session open/switch and
// support explicit user-confirmed or server-supervised continuation.
type InterruptedTurnController interface {
	ConsumeInterruptedTurn() (InterruptedTurn, bool)
	ContinueInterruptedTurn() error
}

// PreCompactionController is optionally implemented by Backends that can
// asynchronously pre-compute context compaction summaries in the background
// ahead of the blocking compaction threshold so subsequent Compaction swaps
// atomically in <1ms without stalling user input.
type PreCompactionController interface {
	StartPreCompact(customInstructions string) bool
	HasPreparedCompaction() bool
}

// ParallelExchangeRecorder is optionally implemented by Backends that can
// record a completed parallel Muse reception Q&A exchange into the parent
// session's transcript context once idle so subsequent turns retain memory.
type ParallelExchangeRecorder interface {
	RecordParallelExchange(userText, assistantText string) error
}
