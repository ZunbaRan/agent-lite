package control

import (
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/hybrid/wire"
)

// The JSON of /v2/threads, shared by the team server and its clients.

// Values of SessionSummary.Home and SyncMode.
const (
	HomeServer     = "server" // the thread runs on the team server
	SyncModeServer = "server" // tools run on the server only
	SyncModeDevice = "device" // coding and desktop tools run on the bound device
)

// ThreadInfo describes one synced thread to its owner.
type ThreadInfo struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"`
	Title           string    `json:"title"`
	AnchorProject   string    `json:"anchor_project,omitempty"`
	SyncMode        string    `json:"sync_mode"`
	BoundDevice     string    `json:"bound_device,omitempty"`
	DeviceName      string    `json:"device_name,omitempty"`
	DeviceOnline    bool      `json:"device_online,omitempty"`
	PromptLayout    string    `json:"prompt_layout,omitempty"`
	PrefixRev       string    `json:"prefix_rev,omitempty"`
	LastSeq         uint64    `json:"last_seq"`
	Running         bool      `json:"running,omitempty"`
	WorkDir         string    `json:"work_dir,omitempty"`
	Model           string    `json:"model,omitempty"`
	Thinking        string    `json:"thinking,omitempty"`
	ForkedFrom      string    `json:"forked_from,omitempty"`
	ForkedFromTitle string    `json:"forked_from_title,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ThreadsResponse is the answer of GET /v2/threads.
type ThreadsResponse struct {
	Threads []ThreadInfo `json:"threads"`
}

// ThreadWorkspace is what a device tells the server about the folder of a
// thread bound to it.
type ThreadWorkspace struct {
	Cwd                 string   `json:"cwd,omitempty"`
	Roots               []string `json:"roots,omitempty"`
	MemberProfile       string   `json:"member_profile,omitempty"`
	MemberProfileSHA256 string   `json:"member_profile_sha256,omitempty"`
}

// CreateThreadRequest is the body of POST /v2/threads.
type CreateThreadRequest struct {
	Kind          string `json:"kind,omitempty"` // "main" | "side" (default) | "workbench"
	Title         string `json:"title,omitempty"`
	SyncMode      string `json:"sync_mode,omitempty"` // "server" (default) | "device"
	BoundDevice   string `json:"bound_device,omitempty"`
	AnchorProject string `json:"anchor_project,omitempty"`
	// AnchorScope is the project's scope on the asking device. A vault is
	// refused even if the server does not know the project.
	AnchorScope     string           `json:"anchor_scope,omitempty"`
	MountedProjects []string         `json:"mounted_projects,omitempty"`
	PrefixRev       string           `json:"prefix_rev,omitempty"` // "" means the current one
	Workspace       *ThreadWorkspace `json:"workspace,omitempty"`
	Model           string           `json:"model,omitempty"`
	Thinking        string           `json:"thinking,omitempty"`
}

// ThreadMessage is one message of an imported conversation.
type ThreadMessage struct {
	Role string `json:"role"` // "user" | "assistant"
	Text string `json:"text"`
}

// ImportThreadRequest is the body of POST /v2/threads/import. Exactly one of
// HandoffBrief, SessionJSONL and Messages carries the conversation.
type ImportThreadRequest struct {
	CreateThreadRequest
	ForkedFrom      string `json:"forked_from,omitempty"`
	ForkedFromTitle string `json:"forked_from_title,omitempty"`

	HandoffBrief string          `json:"handoff_brief,omitempty"`
	SessionJSONL string          `json:"session_jsonl,omitempty"`
	Messages     []ThreadMessage `json:"messages,omitempty"`
}

// PatchThreadRequest is the body of PATCH /v2/threads/{id}.
type PatchThreadRequest struct {
	Title       *string          `json:"title,omitempty"`
	BoundDevice *string          `json:"bound_device,omitempty"`
	Workspace   *ThreadWorkspace `json:"workspace,omitempty"` // folder on the new device
}

// ThreadEventsResponse is the answer of GET /v2/threads/{id}/events.
type ThreadEventsResponse struct {
	Events  []wire.EventEnvelope `json:"events"`
	LastSeq uint64               `json:"last_seq"`
	Running bool                 `json:"running,omitempty"`
}

// ---------- /v2/projects/{id}/automations ----------

// ProjectAutomationsResponse lists the automations of a Team Project.
type ProjectAutomationsResponse struct {
	Automations []apps.ScheduledTask `json:"automations"`
}

// ProjectAutomationRequest creates an automation (ID empty) or changes the
// fields that are set.
type ProjectAutomationRequest struct {
	ID              string               `json:"id,omitempty"`
	Title           *string              `json:"title,omitempty"`
	Kind            *apps.ScheduleKind   `json:"kind,omitempty"`   // "once" | "interval" | "cron"
	Action          *apps.ScheduleAction `json:"action,omitempty"` // "project_refresh" | "notify"
	RunAt           *time.Time           `json:"run_at,omitempty"`
	IntervalSeconds *int                 `json:"interval_seconds,omitempty"`
	CronExpr        *string              `json:"cron_expr,omitempty"`
	Prompt          *string              `json:"prompt,omitempty"` // text of a "notify"
	Refresh         *apps.ProjectRefresh `json:"refresh,omitempty"`
	Enabled         *bool                `json:"enabled,omitempty"`
	Paused          *bool                `json:"paused,omitempty"`
}
