package project

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// This file holds what the team server (project.Shared behind /v2/projects/*)
// and the device (project.Remote, the replica syncer) both speak: request and
// response bodies, and the errors of that conversation.

var (
	// ErrGone is returned for a Team Project that was purged on the server.
	ErrGone = errors.New("project: this team project was purged")
	// ErrInvalid wraps a request the server refuses as malformed.
	ErrInvalid = errors.New("project: invalid request")
)

// Actor is the authenticated caller of a Shared operation. The server fills
// it from the bearer token; nothing a client sends can change it.
type Actor struct {
	DeviceID    string // authenticated device, never taken from request body
	UID         string
	Handle      string
	DisplayName string

	system bool // see AutomationActor

	guest        Role   // see WebGuestActor
	guestProject string // the one project a guest may open
}

// WebGuestActor is who the server acts as for the holder of a project's
// web-share link: somebody with no account, let into that one project as a
// viewer or an editor (never an owner) for as long as the link lives. Only
// the server makes one, after it checked the link's token; a guest writes as
// "@guest" with the name it gave.
func WebGuestActor(projectID, name string, role Role) Actor {
	if role != RoleEditor {
		role = RoleViewer
	}
	name = clipText(oneLine(name), 40)
	if name == "" {
		name = "Guest"
	}
	return Actor{UID: "web-guest", Handle: "guest", DisplayName: name, guest: role, guestProject: projectID}
}

// Guest reports whether the actor is a web-share guest.
func (a Actor) Guest() bool { return a.guest != "" }

// AutomationActor is who the server writes as when it runs a project's own
// automations. It is an editor of every project and stands for no user, so
// nothing personal can reach a project through it.
func AutomationActor() Actor {
	return Actor{UID: "automation", Handle: "automation", DisplayName: "Automation", system: true}
}

// At returns the actor as it is written into files: "@handle".
func (a Actor) At() string { return "@" + a.Handle }

// Name returns the display name, or the handle when there is none.
func (a Actor) Name() string {
	if n := strings.TrimSpace(a.DisplayName); n != "" {
		return n
	}
	return a.Handle
}

// ChangeEvent is what Shared reports after a committed change, for the
// WebSocket fan-out. Kind is "project" (files, header, lifecycle), "members",
// "snapshots", "proposals", "claims" or "artifacts".
type ChangeEvent struct {
	Kind      string
	ProjectID string
	Seq       uint64
	Notify    []string // user IDs to tell
}

// ManifestResponse is the body of GET /v2/projects/{id}/manifest.
type ManifestResponse struct {
	Entries   []FileEntry `json:"entries"`
	Seq       uint64      `json:"change_seq"`
	MyRole    Role        `json:"my_role"`
	PrefixRev string      `json:"prefix_rev,omitempty"`
	Archived  bool        `json:"archived,omitempty"`
	Purged    bool        `json:"purged,omitempty"`
}

// WriteResult is the body of a file or typed write.
type WriteResult struct {
	Path   string `json:"path,omitempty"`
	SHA256 string `json:"sha256"`
	Seq    uint64 `json:"change_seq"`

	// Merged is set when the file had changed since the caller read it and
	// the server combined both changes. MergedContent is the file as saved.
	Merged        bool   `json:"merged,omitempty"`
	MergedContent string `json:"merged_content,omitempty"`
}

// ContentRequest is the body of PUT .../overview, /rules, /subpages/{name}
// and /wiki/{slug}.
type ContentRequest struct {
	Content      string `json:"content"`
	ExpectedHash string `json:"expected_hash"`
}

// NoteRequest is the body of POST .../notes. The author is never part of it.
type NoteRequest struct {
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
	Key    string `json:"key,omitempty"` // idempotency key
}

// LinksRequest is the body of PUT .../links.
type LinksRequest struct {
	Links        json.RawMessage `json:"links"` // []memory.SourceLink
	ExpectedHash string          `json:"expected_hash"`
}

// MemberRequest is the body of PUT .../members/{uid}.
type MemberRequest struct {
	Role string `json:"role"`
}

// PatchRequest is the body of PATCH /v2/projects/{id}. Nil fields are kept.
type PatchRequest struct {
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	Kind        *string `json:"kind,omitempty"`
}

// BizResponse is the body of GET .../biz and of POST .../biz/ops.
type BizResponse struct {
	Data   BizData `json:"data"`
	SHA256 string  `json:"sha256"`
	Seq    uint64  `json:"change_seq"`
}

// TodoResponse is the body of a todo operation.
type TodoResponse struct {
	Todo Todo   `json:"todo"`
	Seq  uint64 `json:"change_seq"`
}

// ModuleDataRequest is the body of PUT .../modules/{module_id}.
type ModuleDataRequest struct {
	Data         json.RawMessage `json:"data"`
	ExpectedHash string          `json:"expected_hash"`
}

// ModuleDataResponse is the body of GET .../modules/{module_id}.
type ModuleDataResponse struct {
	Data   json.RawMessage `json:"data,omitempty"`
	SHA256 string          `json:"sha256"`
}

// ImportMeta is the "meta" part of POST /v2/projects/import. The files follow
// as "file" parts whose filename is the slash-separated project path.
type ImportMeta struct {
	Title       string  `json:"title"`
	Kind        string  `json:"kind,omitempty"`
	Description string  `json:"description,omitempty"`
	Biz         BizData `json:"biz,omitempty"`   // the project's business slot data
	Todos       []Todo  `json:"todos,omitempty"` // the project's todos
}

// ImportFile is one file of a project being published.
type ImportFile struct {
	Path string
	Data []byte
}

// WorkItemsResponse is the body of GET /v1/projects/{id}/claims.
type WorkItemsResponse struct {
	Items []WorkItem `json:"items"`
}

// WorkClaimRequest is the body of POST /v1/projects/{id}/claims.
type WorkClaimRequest struct {
	WorkItemInput
	ThreadID     string `json:"thread_id,omitempty"`
	LeaseSeconds int64  `json:"lease_seconds,omitempty"` // 0 = WorkLeaseDefault
}

// Lease is the requested lease, kept within what a claim can ask for.
func (r WorkClaimRequest) Lease() time.Duration {
	if r.LeaseSeconds <= 0 {
		return 0
	}
	return time.Duration(min(r.LeaseSeconds, int64(WorkLeaseMax/time.Second))) * time.Second
}

// WorkReleaseRequest is the body of POST /v1/projects/{id}/claims/{item}/release.
type WorkReleaseRequest struct {
	ThreadID   string `json:"thread_id,omitempty"`
	NextStatus string `json:"next_status,omitempty"` // "open" (default) | "in_review" | "done"
}

// MemoryLogResponse is the body of GET /v1/projects/{id}/memory.
type MemoryLogResponse struct {
	Entries    []MemoryEntry    `json:"entries"`
	Compaction MemoryCompaction `json:"compaction"`
}

// MemoryCompactRequest is the body of POST /v1/projects/{id}/memory/compact.
type MemoryCompactRequest struct {
	ThroughSeq uint64 `json:"through_seq"`
	Summary    string `json:"summary"`
}

// WorkLog is the claim board and the memory log of Team Projects for one
// member: *Team on a device, *MemberOverlay on the team server.
type WorkLog interface {
	WorkItems(ctx context.Context, id string) ([]WorkItem, error)
	UpsertWorkItem(ctx context.Context, id string, in WorkItemInput) (WorkItem, error)
	ClaimWorkItem(ctx context.Context, id string, req WorkClaimRequest) (ClaimResult, error)
	ReleaseWorkItem(ctx context.Context, id, itemID string, req WorkReleaseRequest) (WorkItem, error)
	MemoryLog(ctx context.Context, id string, afterSeq uint64) (MemoryLogResponse, error)
	AppendMemory(ctx context.Context, id string, in MemoryEntryInput) (MemoryEntry, error)
	CompactMemory(ctx context.Context, id string, req MemoryCompactRequest) error
}

// TeamProjectID reports whether id has the shape of a server project ID.
func TeamProjectID(id string) bool {
	if !strings.HasPrefix(id, "t-") || len(id) != 12 {
		return false
	}
	for _, r := range id[2:] {
		if !(r >= 'a' && r <= 'z') && !(r >= '2' && r <= '7') {
			return false
		}
	}
	return true
}

var lowerBase32 = base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding)

// newTeamProjectID returns "t-" followed by 10 lowercase base32 characters.
func newTeamProjectID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "t-" + lowerBase32.EncodeToString(b[:])[:10]
}

// newItemID returns prefix-<time>-<random>: sortable by creation, unique
// across the members who create items at the same moment.
func newItemID(prefix string, now time.Time) string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + strings.ToLower(strings.TrimLeft(base32Time(now), "a")) + "-" + hex.EncodeToString(b[:])
}

func base32Time(t time.Time) string {
	ms := uint64(t.UnixMilli())
	var raw [8]byte
	for i := 7; i >= 0; i-- {
		raw[i] = byte(ms)
		ms >>= 8
	}
	return lowerBase32.EncodeToString(raw[:])
}
