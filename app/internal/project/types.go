// Package project is the collaborative surface over memory.Store's projects:
// effective scope, roles, the Store / Registry abstraction with its local
// implementation, the deterministic L2 prompt block, and the dual-layer memory
// router. It never imports internal/shell: device state (personal todos,
// console_biz.json, identity) reaches it through LocalHooks.
package project

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/memory"
)

// Scope is a project's effective sharing scope.
type Scope string

const (
	ScopePersonal Scope = "personal" // local project
	ScopeIsolated Scope = "isolated" // local vault project
	ScopeShared   Scope = "shared"   // Team Project (or a local Team Draft)
)

// Role is a member's role in a project.
type Role string

const (
	RoleOwner  Role = "owner"
	RoleEditor Role = "editor"
	RoleViewer Role = "viewer"
)

// CanEdit reports whether the role may write shared knowledge directly.
func (r Role) CanEdit() bool { return r == RoleOwner || r == RoleEditor }

// CanManage reports whether the role may change the header, rules, members, or lifecycle.
func (r Role) CanManage() bool { return r == RoleOwner }

// Member is one person in a project.
type Member struct {
	UID         string    `json:"uid"`
	Handle      string    `json:"handle"`
	DisplayName string    `json:"display_name"`
	Role        Role      `json:"role"`
	AddedAt     time.Time `json:"added_at"`
	Online      bool      `json:"online,omitempty"`
}

// Info is what views and tools need about one project.
type Info struct {
	memory.ProjectMeta
	EffScope  Scope    `json:"eff_scope"`
	Published bool     `json:"published"` // true when it exists on a server
	MyRole    Role     `json:"my_role"`   // owner for local projects
	Me        Member   `json:"me"`        // local projects: {Handle:"me"}
	Members   []Member `json:"members,omitempty"`
	ChangeSeq uint64   `json:"change_seq,omitempty"`
	PrefixRev string   `json:"prefix_rev,omitempty"`
	Stale     bool     `json:"stale,omitempty"` // replica shown while the server is unreachable
}

// CreateInput describes a project to create. Scope decides local vs server in
// a registry that has a server; Local creates every scope on this machine.
type CreateInput struct {
	ID          string `json:"id,omitempty"`
	Title       string `json:"title"`
	Kind        string `json:"kind,omitempty"`
	Description string `json:"description,omitempty"`
	Scope       Scope  `json:"scope,omitempty"` // "" keeps the v0.10.1 fallback label
}

// FileEntry is one row of a project's file manifest.
type FileEntry struct {
	Path      string    `json:"path"`
	SHA256    string    `json:"sha256"`
	Size      int64     `json:"size"`
	Type      string    `json:"type"`
	Summary   string    `json:"summary,omitempty"`
	UpdatedBy string    `json:"updated_by,omitempty"` // @handle
	UpdatedAt time.Time `json:"updated_at"`
	Seq       uint64    `json:"seq"`
	Deleted   bool      `json:"deleted,omitempty"`
}

// Todo uses the apps.Todo JSON shape plus the two team handles.
type Todo struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	StartAt         *time.Time `json:"start_at,omitempty"`
	Due             *time.Time `json:"due,omitempty"`
	DueTime         bool       `json:"due_time,omitempty"`
	Done            bool       `json:"done"`
	DoneAt          *time.Time `json:"done_at,omitempty"`
	Progress        int        `json:"progress,omitempty"`
	Priority        string     `json:"priority,omitempty"`
	ProjectID       string     `json:"project_id,omitempty"`
	SessionID       string     `json:"session_id,omitempty"`
	CalendarEventID string     `json:"calendar_event_id,omitempty"`
	ReminderID      string     `json:"reminder_id,omitempty"`
	Created         time.Time  `json:"created"`
	CreatedBy       string     `json:"created_by,omitempty"` // @handle
	Assignee        string     `json:"assignee,omitempty"`   // @handle
}

// TodoOp is one typed change to a project's todo list.
type TodoOp struct {
	Key  string `json:"key"` // idempotency key
	Op   string `json:"op"`  // "add" | "update" | "done" | "reopen" | "delete"
	ID   string `json:"id,omitempty"`
	Todo *Todo  `json:"todo,omitempty"` // fields for add / update
}

// BizData is one project's business slot data: the JSON object console_biz.json
// keeps per project. This package treats it as opaque.
type BizData = json.RawMessage

// BizOp is one typed change to a project's business slot data.
type BizOp struct {
	Key  string          `json:"key"` // idempotency key
	Op   string          `json:"op"`  // "pr.add", "milestone.cycle", "kpi.update", ...
	ID   string          `json:"id,omitempty"`
	If   string          `json:"if,omitempty"` // expected current status for cycle ops
	Args json.RawMessage `json:"args,omitempty"`
}

// Snapshot is a frozen, explicitly shared copy of part of a private thread.
type Snapshot struct {
	ID        string        `json:"id"` // "snap-<ulid>", assigned by the server
	ProjectID string        `json:"project_id"`
	Title     string        `json:"title"`
	Note      string        `json:"note,omitempty"` // author's one-line "why I am sharing this"
	Author    Member        `json:"author"`         // set by the server from the token
	CreatedAt time.Time     `json:"created_at"`
	Source    SnapshotSrc   `json:"source"`
	Model     string        `json:"model,omitempty"`
	PrefixRev string        `json:"prefix_rev,omitempty"` // project block the thread ran on
	Messages  []SnapshotMsg `json:"messages"`
	Artifacts []SnapshotArt `json:"artifacts,omitempty"` // refs to shared artifacts only
	SHA256    string        `json:"sha256"`              // over the canonical JSON without this field
}

// SnapshotMeta is a snapshot's listing row, without its messages.
type SnapshotMeta struct {
	ID           string      `json:"id"`
	ProjectID    string      `json:"project_id"`
	Title        string      `json:"title"`
	Note         string      `json:"note,omitempty"`
	Author       Member      `json:"author"`
	CreatedAt    time.Time   `json:"created_at"`
	Source       SnapshotSrc `json:"source"`
	PrefixRev    string      `json:"prefix_rev,omitempty"`
	MessageCount int         `json:"message_count"`
	SHA256       string      `json:"sha256"`
}

// SnapshotSrc says where the shared thread ran. The source thread ID is
// deliberately absent: a snapshot is not a handle to the thread.
type SnapshotSrc struct {
	Home string `json:"home"` // "local" | "server"
	Kind string `json:"kind"` // "side" | "workbench" | "main"
}

// SnapshotMsg is one message of a snapshot.
type SnapshotMsg struct {
	Role      string    `json:"role"` // "user" | "assistant"
	Text      string    `json:"text"`
	Tools     []string  `json:"tools,omitempty"` // one-line summaries: "edit src/api.go (+12 −3)"
	CreatedAt time.Time `json:"created_at"`
}

// SnapshotArt references a shared artifact from a snapshot.
type SnapshotArt struct {
	ID         string `json:"id"`
	Title      string `json:"title,omitempty"`
	Kind       string `json:"kind,omitempty"`
	RevisionID string `json:"revision_id,omitempty"`
}

// Proposal is a write a member could not apply directly, kept for an editor or
// owner to apply or reject.
type Proposal struct {
	ID        string    `json:"id"` // "prop-<id>", assigned by the server
	ProjectID string    `json:"project_id"`
	Author    Member    `json:"author"`
	Op        string    `json:"op"`                 // "append_note" | "update_overview" | "write_subpage" | "add_source" | "set_rules" | "wiki_write" | "write_file"
	Path      string    `json:"path,omitempty"`     // target file, relative to the project
	Content   string    `json:"content"`            // the full new content
	Encoding  string    `json:"encoding,omitempty"` // "base64" for a source that is not UTF-8 text
	BaseHash  string    `json:"base_hash,omitempty"`
	Note      string    `json:"note,omitempty"`
	Status    string    `json:"status"` // "pending" | "applied" | "rejected" | "withdrawn"
	CreatedAt time.Time `json:"created_at"`
	DecidedBy string    `json:"decided_by,omitempty"` // @handle
	DecidedAt time.Time `json:"decided_at,omitempty"`
}

// Proposal statuses.
const (
	ProposalPending   = "pending"
	ProposalApplied   = "applied"
	ProposalRejected  = "rejected"
	ProposalWithdrawn = "withdrawn"
)

// ConflictError wraps memory.ErrVersionConflict, so errors.Is keeps working.
type ConflictError struct {
	Path        string
	CurrentHash string
	CurrentBy   string // @handle
	CurrentAt   time.Time
	// ProposalID names the proposal the refused content was kept as, when the
	// server tried to merge it and both sides had changed the same lines.
	ProposalID string
}

func (e *ConflictError) Error() string {
	if e == nil {
		return memory.ErrVersionConflict.Error()
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "project: %s changed since it was read", e.Path)
	if e.CurrentBy != "" {
		fmt.Fprintf(&sb, " (by %s", e.CurrentBy)
		if !e.CurrentAt.IsZero() {
			fmt.Fprintf(&sb, " at %s", e.CurrentAt.Format("2006-01-02 15:04"))
		}
		sb.WriteString(")")
	}
	if e.CurrentHash != "" {
		fmt.Fprintf(&sb, "; current hash %s", e.CurrentHash)
	} else {
		sb.WriteString("; it does not exist now")
	}
	if e.ProposalID != "" {
		fmt.Fprintf(&sb, "; both versions changed the same lines, so yours was kept as proposal %s for review", e.ProposalID)
	}
	return sb.String()
}

// Unwrap makes errors.Is(err, memory.ErrVersionConflict) true.
func (e *ConflictError) Unwrap() error { return memory.ErrVersionConflict }

var (
	ErrForbidden = errors.New("project: your role does not allow this")
	ErrOffline   = errors.New("project: server unreachable; this change needs a connection")
	ErrVault     = errors.New("project: vault projects cannot be published or opened in a synced thread")
	// ErrLocalOnly is returned by the local store for operations only a Team
	// Project on a server supports (members, snapshots, proposals).
	ErrLocalOnly = errors.New("project: this needs a Team Project on a server")
	// ErrNotFound is returned for a file, snapshot or revision that does not exist.
	ErrNotFound = errors.New("project: not found")
)

// EffectiveScope is the one place scope is computed. bizScope is the
// device-local scope console_biz.json may hold for the project. It never
// changes the label an existing local project shows: a replica is shared and
// published; otherwise the meta scope wins, then bizScope, then the v0.10.1
// Kind fallback ("general" shows as isolated, everything else as shared).
func EffectiveScope(meta memory.ProjectMeta, bizScope string) (scope Scope, published bool) {
	if meta.Origin != nil {
		return ScopeShared, true
	}
	s := strings.ToLower(strings.TrimSpace(meta.Scope))
	if s == "" {
		s = strings.ToLower(strings.TrimSpace(bizScope))
	}
	if s == "" { // v0.10.1 fallback, kept verbatim
		if meta.Kind == "general" {
			s = "isolated"
		} else {
			s = "shared"
		}
	}
	return Scope(s), false
}

// ParseRole normalizes a role string; ok is false for anything but the three roles.
func ParseRole(s string) (Role, bool) {
	switch r := Role(strings.ToLower(strings.TrimSpace(s))); r {
	case RoleOwner, RoleEditor, RoleViewer:
		return r, true
	}
	return "", false
}
