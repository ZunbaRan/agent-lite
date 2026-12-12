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
	TextDelta  EventKind = "text_delta"  // Text holds the new text
	ThinkDelta EventKind = "think_delta" // Text holds new reasoning text
	ToolStart  EventKind = "tool_start"  // Tool, ToolID, Args (JSON)
	ToolEnd    EventKind = "tool_end"    // Tool, ToolID, Result, IsError
	TurnDone   EventKind = "turn_done"   // the run settled; Aborted says how
	Error      EventKind = "error"       // Text: a message for the user
	Retrying   EventKind = "retrying"    // Text: why
	StatusChg  EventKind = "status"      // Status
)

// Event is something the agent did.
type Event struct {
	Kind    EventKind
	Text    string
	Tool    string
	ToolID  string // pairs a ToolStart with its ToolEnd
	Args    string // the tool's arguments, JSON (ToolStart)
	Result  string // the tool's result text, cut short (ToolEnd)
	IsError bool
	Aborted bool
	Status  Status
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
	ID            string
	Title         string
	Mode          string // "fresh" | "fork"
	Status        string // "queued" | "running" | "completed" | "failed" | "cancelled"
	Model         string
	OutputFile    string
	ActiveTool    string
	ToolCallCount int
	TurnCount     int
	TotalTokens   int
	ElapsedMs     int64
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
	Cost          float64

	LastInput     int
	LastCacheRead int
	LastColdStart bool
}

// CacheHitRate returns the cumulative prompt-cache hit percentage (0–100) across
// the active session, or (0, false) before any prompt tokens are accounted for.
func (u SessionUsage) CacheHitRate() (int, bool) {
	return cacheHitPct(u.Input, u.CacheRead)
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

// SessionStep represents a single reasoning block or tool execution captured
// inside an assistant turn when reconstructing persisted JSONL sessions.
type SessionStep struct {
	Kind       string // "think" | "tool"
	Tool       string // tool name for Kind=="tool"
	ToolID     string
	Args       string // JSON-encoded tool arguments
	Result     string // trimmed tool output / stdout
	Text       string // full reasoning text for Kind=="think"
	IsError    bool
	DurationMs int64
	Timestamp  int64 // unix milliseconds
}

// SessionMessage is a single user or assistant message reconstructed from a
// persisted session file when switching between Main Chat, Side Chats, and
// Workbench sessions.
type SessionMessage struct {
	Role      string        // "user" | "assistant"
	Text      string
	Steps     []SessionStep // ordered thinking & tool-call steps for Role=="assistant"
	Model     string
	Timestamp int64         // unix milliseconds
	ElapsedMs int64         // total turn duration in milliseconds if known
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
