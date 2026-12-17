package apps

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// Inbox item categories aligned with Lawrence 2.0 PRD (WEB-01 / OPS-04):
//   - "a2a": incoming LAN Agent-to-Agent messages & requests
//   - "approval": outbound action approvals / authorization requests
//   - "deadline": unconfirmed deadline / calendar / todo drafts
//   - "triage": inbound emails, monitor digests, or unfiled attachments
const (
	InboxA2A      = "a2a"
	InboxApproval = "approval"
	InboxDeadline = "deadline"
	InboxTriage   = "triage"
)

const (
	InboxPending = "pending"
	InboxDone    = "done"
	InboxSnoozed = "snoozed"
)

// InboxItem is one actionable item inside the user's unified Inbox.
type InboxItem struct {
	ID          string    `json:"id"`
	ExternalID  string    `json:"external_id,omitempty"` // optional dedup key (e.g. A2A msg ID)
	Kind        string    `json:"kind"`                  // a2a | approval | deadline | triage
	Status      string    `json:"status"`                // pending | done | snoozed
	Unread      bool      `json:"unread"`
	Title       string    `json:"title"`
	Body        string    `json:"body,omitempty"`
	Source      string    `json:"source,omitempty"`        // human label, e.g. "LAN A2A · 同事A的助理"
	FromAgentID string    `json:"from_agent_id,omitempty"` // A2A sender agent_id
	FromName    string    `json:"from_name,omitempty"`     // A2A sender display name
	FromAddr    string    `json:"from_addr,omitempty"`     // A2A sender ip:port
	ThreadID    string    `json:"thread_id,omitempty"`     // A2A thread correlation
	MessageKind string    `json:"message_kind,omitempty"`  // A2A message kind: chat | question | reply | ping
	Hop         int       `json:"hop,omitempty"`           // A2A autonomous reply hop depth
	ProjectID   string     `json:"project_id,omitempty"`    // optional triaged Project ID
	SessionID   string     `json:"session_id,omitempty"`    // originating chat session ID, if any
	Resolution  string     `json:"resolution,omitempty"`    // short note on how it was resolved
	ReplyBody   string     `json:"reply_body,omitempty"`    // full text replied by our Agent / user via A2A
	RepliedAt   *time.Time `json:"replied_at,omitempty"`    // timestamp of last outbound A2A reply
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// NewInboxItem specifies fields when creating an Inbox item.
type NewInboxItem struct {
	ExternalID  string
	Kind        string
	Title       string
	Body        string
	Source      string
	FromAgentID string
	FromName    string
	FromAddr    string
	ThreadID    string
	MessageKind string
	Hop         int
	ProjectID   string
	SessionID   string
}

type inboxDisk struct {
	Items []InboxItem `json:"items"`
}

// Inbox manages persisted actionable items across A2A messages, approvals,
// deadline drafts, and unfiled triage items.
type Inbox struct {
	d    *Data
	dir  *store.Dir
	mu   sync.RWMutex
	disk inboxDisk
}

func openInbox(d *Data, dir *store.Dir) (*Inbox, error) {
	ib := &Inbox{d: d, dir: dir}
	if dir != nil {
		if err := loadJSONWithBackup(dir, "inbox.json", &ib.disk); err != nil {
			ib.disk = inboxDisk{}
		}
	}
	return ib, nil
}

func (ib *Inbox) saveLocked() error {
	if ib.dir == nil {
		return nil
	}
	return ib.dir.Save("inbox.json", ib.disk)
}

func normalizeInboxKind(k string) string {
	switch strings.ToLower(strings.TrimSpace(k)) {
	case InboxA2A, "message", "a2a_message":
		return InboxA2A
	case InboxApproval, "auth", "confirm":
		return InboxApproval
	case InboxDeadline, "obligation", "draft":
		return InboxDeadline
	default:
		return InboxTriage
	}
}

// Add appends a new pending Inbox item (idempotent when ExternalID matches).
func (ib *Inbox) Add(in NewInboxItem) (InboxItem, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return InboxItem{}, errors.New("inbox title is required")
	}
	now := ib.d.Now()
	ib.mu.Lock()
	if ext := strings.TrimSpace(in.ExternalID); ext != "" {
		for i := range ib.disk.Items {
			if ib.disk.Items[i].ExternalID == ext {
				cp := ib.disk.Items[i]
				ib.mu.Unlock()
				return cp, nil
			}
		}
	}
	item := InboxItem{
		ID:          NewID("ibx"),
		ExternalID:  strings.TrimSpace(in.ExternalID),
		Kind:        normalizeInboxKind(in.Kind),
		Status:      InboxPending,
		Unread:      true,
		Title:       title,
		Body:        strings.TrimSpace(in.Body),
		Source:      strings.TrimSpace(in.Source),
		FromAgentID: strings.TrimSpace(in.FromAgentID),
		FromName:    strings.TrimSpace(in.FromName),
		FromAddr:    strings.TrimSpace(in.FromAddr),
		ThreadID:    strings.TrimSpace(in.ThreadID),
		MessageKind: strings.TrimSpace(in.MessageKind),
		Hop:         in.Hop,
		ProjectID:   strings.TrimSpace(in.ProjectID),
		SessionID:   strings.TrimSpace(in.SessionID),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	ib.disk.Items = append([]InboxItem{item}, ib.disk.Items...)
	for len(ib.disk.Items) > 200 {
		evictIdx := -1
		// Evict oldest done items first, then snoozed, preserving pending items.
		for i := len(ib.disk.Items) - 1; i >= 0; i-- {
			if ib.disk.Items[i].Status == InboxDone {
				evictIdx = i
				break
			}
		}
		if evictIdx < 0 {
			for i := len(ib.disk.Items) - 1; i >= 0; i-- {
				if ib.disk.Items[i].Status == InboxSnoozed {
					evictIdx = i
					break
				}
			}
		}
		if evictIdx < 0 {
			evictIdx = len(ib.disk.Items) - 1
		}
		ib.disk.Items = slices.Delete(ib.disk.Items, evictIdx, evictIdx+1)
	}
	err := ib.saveLocked()
	ib.mu.Unlock()
	if err == nil {
		ib.d.changed("inbox")
	}
	return item, err
}

// List returns Inbox items filtered by optional kind and status (newest first).
func (ib *Inbox) List(kind, status string) []InboxItem {
	k := strings.ToLower(strings.TrimSpace(kind))
	st := strings.ToLower(strings.TrimSpace(status))
	ib.mu.RLock()
	all := slices.Clone(ib.disk.Items)
	ib.mu.RUnlock()

	var out []InboxItem
	for _, it := range all {
		if k != "" && k != "all" && it.Kind != k {
			continue
		}
		if st != "" && st != "all" && it.Status != st {
			continue
		}
		out = append(out, it)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Status != out[j].Status {
			if out[i].Status == InboxPending {
				return true
			}
			if out[j].Status == InboxPending {
				return false
			}
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// Get fetches one Inbox item by ID.
func (ib *Inbox) Get(id string) (InboxItem, bool) {
	ib.mu.RLock()
	defer ib.mu.RUnlock()
	for _, it := range ib.disk.Items {
		if it.ID == id {
			return it, true
		}
	}
	return InboxItem{}, false
}

// MarkRead clears the unread flag on one item.
func (ib *Inbox) MarkRead(id string) {
	ib.mu.Lock()
	changed := false
	for i := range ib.disk.Items {
		if ib.disk.Items[i].ID == id && ib.disk.Items[i].Unread {
			ib.disk.Items[i].Unread = false
			changed = true
			break
		}
	}
	if changed {
		_ = ib.saveLocked()
	}
	ib.mu.Unlock()
	if changed {
		ib.d.changed("inbox")
	}
}

// SetStatus transitions an Inbox item to pending | done | snoozed.
func (ib *Inbox) SetStatus(id, status, resolution string) (InboxItem, error) {
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case InboxPending, InboxDone, InboxSnoozed:
	default:
		return InboxItem{}, fmt.Errorf("invalid inbox status %q", status)
	}
	ib.mu.Lock()
	var found *InboxItem
	for i := range ib.disk.Items {
		if ib.disk.Items[i].ID == id {
			ib.disk.Items[i].Status = status
			ib.disk.Items[i].Unread = false
			if strings.TrimSpace(resolution) != "" {
				ib.disk.Items[i].Resolution = strings.TrimSpace(resolution)
			}
			ib.disk.Items[i].UpdatedAt = ib.d.Now()
			cp := ib.disk.Items[i]
			found = &cp
			break
		}
	}
	if found == nil {
		ib.mu.Unlock()
		return InboxItem{}, fmt.Errorf("inbox item %q not found", id)
	}
	err := ib.saveLocked()
	ib.mu.Unlock()
	if err == nil {
		ib.d.changed("inbox")
	}
	return *found, err
}

// RecordReply attaches an outbound A2A reply body to the matching Inbox item
// (matching by ExternalID == replyTo or by ThreadID) so the user can always
// inspect the full text their Agent sent back, even across app restarts.
func (ib *Inbox) RecordReply(threadID, replyTo, replyBody string) {
	body := strings.TrimSpace(replyBody)
	if body == "" {
		return
	}
	rt := strings.TrimSpace(replyTo)
	th := strings.TrimSpace(threadID)
	if rt == "" && th == "" {
		return
	}
	now := ib.d.Now()
	ib.mu.Lock()
	matched := -1
	for i := range ib.disk.Items {
		if rt != "" && ib.disk.Items[i].ExternalID == rt {
			matched = i
			break
		}
	}
	if matched < 0 && th != "" {
		for i := range ib.disk.Items {
			if ib.disk.Items[i].ThreadID == th && ib.disk.Items[i].Kind == InboxA2A {
				matched = i
				break
			}
		}
	}
	changed := false
	if matched >= 0 {
		t := now
		ib.disk.Items[matched].ReplyBody = body
		ib.disk.Items[matched].RepliedAt = &t
		ib.disk.Items[matched].UpdatedAt = now
		_ = ib.saveLocked()
		changed = true
	}
	ib.mu.Unlock()
	if changed {
		ib.d.changed("inbox")
	}
}

// AssignProject links an Inbox item to a Project directory.
func (ib *Inbox) AssignProject(id, projectID string) (InboxItem, error) {
	ib.mu.Lock()
	var found *InboxItem
	for i := range ib.disk.Items {
		if ib.disk.Items[i].ID == id {
			ib.disk.Items[i].ProjectID = strings.TrimSpace(projectID)
			ib.disk.Items[i].UpdatedAt = ib.d.Now()
			cp := ib.disk.Items[i]
			found = &cp
			break
		}
	}
	if found == nil {
		ib.mu.Unlock()
		return InboxItem{}, fmt.Errorf("inbox item %q not found", id)
	}
	err := ib.saveLocked()
	ib.mu.Unlock()
	if err == nil {
		ib.d.changed("inbox")
	}
	return *found, err
}

// Delete removes one item from the Inbox.
func (ib *Inbox) Delete(id string) error {
	ib.mu.Lock()
	idx := slices.IndexFunc(ib.disk.Items, func(it InboxItem) bool { return it.ID == id })
	if idx < 0 {
		ib.mu.Unlock()
		return fmt.Errorf("inbox item %q not found", id)
	}
	ib.disk.Items = slices.Delete(ib.disk.Items, idx, idx+1)
	err := ib.saveLocked()
	ib.mu.Unlock()
	if err == nil {
		ib.d.changed("inbox")
	}
	return err
}

// PendingCount returns how many items are still pending (for red-dot badge).
func (ib *Inbox) PendingCount() int {
	ib.mu.RLock()
	defer ib.mu.RUnlock()
	n := 0
	for _, it := range ib.disk.Items {
		if it.Status == InboxPending {
			n++
		}
	}
	return n
}

// UnreadCount returns how many pending items are still unread.
func (ib *Inbox) UnreadCount() int {
	ib.mu.RLock()
	defer ib.mu.RUnlock()
	n := 0
	for _, it := range ib.disk.Items {
		if it.Status == InboxPending && it.Unread {
			n++
		}
	}
	return n
}

// Summary returns a short status digest for context & diagnostics.
func (ib *Inbox) Summary() string {
	p := ib.PendingCount()
	u := ib.UnreadCount()
	if p == 0 {
		return "inbox clear (0 pending)"
	}
	return fmt.Sprintf("%d pending (%d unread)", p, u)
}
