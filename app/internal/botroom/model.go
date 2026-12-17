// Package botroom implements Agent Lite's 3-Way Zero-Echo Multi-Bot Room
// Protocol (visible / invite / call), dual-cursor public JSONL ledger +
// member-isolated room sessions, ScopeKey anti-contamination gating for
// ownChatBrief, and SQLite FTS5 cross-vault retrieval (read_own_chat & read_group_chat).
package botroom

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

const (
	// RoomFirstLook caps unread ledger history on a member's first turn in a group.
	RoomFirstLook = 12
	// RoomDeltaMax caps incremental unread ledger entries on subsequent turns.
	RoomDeltaMax = 24
	// PassToken allows a Bot in `everyone` mode to abstain silently with zero UI bubble.
	PassToken = "[PASS]"
)

var (
	ErrGroupNotFound             = errors.New("bot group not found")
	ErrGroupDissolved            = errors.New("bot group has been dissolved")
	ErrPrivateBotForbiddenInRoom = errors.New("private bots cannot join or access groups")
	ErrNotGroupMember            = errors.New("bot is not a member of this group")
)

// RoomMode governs who responds when a human posts an un-mentioned `invite` in a group.
type RoomMode string

const (
	ModeAdmin    RoomMode = "admin"
	ModeEveryone RoomMode = "everyone"
)

// ParseRoomMode normalizes a mode string, defaulting to ModeAdmin.
func ParseRoomMode(raw string) RoomMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(ModeEveryone), "all", "broadcast":
		return ModeEveryone
	default:
		return ModeAdmin
	}
}

// EnvelopeKind classifies a group message under the 3-Way Zero-Echo Room Protocol.
type EnvelopeKind string

const (
	KindVisible EnvelopeKind = "visible" // public statement / closing summary: 0 wakeups, @Name is UI highlight only
	KindInvite  EnvelopeKind = "invite"  // human prompt / broadcast: wakes mentioned bots or admin/everyone (no barrier)
	KindCall    EnvelopeKind = "call"    // structured delegation request: arms calls + waits barrier
	KindResult  EnvelopeKind = "result"  // structured delegation receipt: wakes original delegator ONCE when barrier clears
)

// GroupProfile persists metadata and per-member cursor state for one Multi-Bot room.
type GroupProfile struct {
	ID                 string           `json:"id"` // "grp-<8hex>"
	Name               string           `json:"name"`
	Mode               RoomMode         `json:"mode"` // "admin" | "everyone"
	AdminBotID         string           `json:"admin_bot_id"`
	MemberIDs          []string         `json:"member_ids"`
	SeenSeq            map[string]int64 `json:"seen_seq"`      // botId -> highest seen ledger seq
	AnchoredSeen       map[string]bool  `json:"anchored_seen"` // botId -> whether first turn already ran
	ScopeKey           string           `json:"scope_key"`
	BridgePrivateBrief bool             `json:"bridge_private_brief,omitempty"`
	LatestSeq          int64            `json:"latest_seq"`
	Dissolved          bool             `json:"dissolved,omitempty"`
	CreatedAt          time.Time        `json:"created_at"`
	UpdatedAt          time.Time        `json:"updated_at"`
}

// Clone returns a deep copy of g.
func (g GroupProfile) Clone() GroupProfile {
	cp := g
	if len(g.MemberIDs) > 0 {
		cp.MemberIDs = make([]string, len(g.MemberIDs))
		copy(cp.MemberIDs, g.MemberIDs)
	}
	cp.SeenSeq = make(map[string]int64, len(g.SeenSeq))
	for k, v := range g.SeenSeq {
		cp.SeenSeq[k] = v
	}
	cp.AnchoredSeen = make(map[string]bool, len(g.AnchoredSeen))
	for k, v := range g.AnchoredSeen {
		cp.AnchoredSeen[k] = v
	}
	return cp
}

// LedgerEntry is one immutable line in ledger/group-<roomId>.jsonl.
type LedgerEntry struct {
	Seq            int64        `json:"seq"`
	RoomID         string       `json:"room_id"`
	Kind           EnvelopeKind `json:"kind"`        // "visible" | "invite" | "call" | "result"
	SenderKind     string       `json:"sender_kind"` // "user" | "bot"
	SenderID       string       `json:"sender_id"`
	SenderName     string       `json:"sender_name"`
	Text           string       `json:"text"`
	Mentions       []string     `json:"mentions,omitempty"`     // UI highlight bot IDs / handles
	WakeTargets    []string     `json:"wake_targets,omitempty"` // ALWAYS empty for KindVisible!
	CallIDs        []string     `json:"call_ids,omitempty"`
	ParentWorkID   string       `json:"parent_work_id,omitempty"`
	ResultRef      string       `json:"result_ref,omitempty"`
	SuppressedPass bool         `json:"suppressed_pass,omitempty"` // true when bot replied "[PASS]"
	CreatedAt      time.Time    `json:"created_at"`
}

// MemberTurnFeed holds the bounded incremental context window fed to a member's
// isolated room:<roomId>:<botId> session when woken.
type MemberTurnFeed struct {
	RoomID               string        `json:"room_id"`
	BotID                string        `json:"bot_id"`
	LogicalAddress       string        `json:"logical_address"`
	PreviousSeenSeq      int64         `json:"previous_seen_seq"`
	NewSeenSeq           int64         `json:"new_seen_seq"`
	SkippedCount         int           `json:"skipped_count"`
	InjectedOwnChatBrief bool          `json:"injected_own_chat_brief"`
	Entries              []LedgerEntry `json:"entries"`
	FormattedPrompt      string        `json:"formatted_prompt"`
	AllowSilentPass      bool          `json:"allow_silent_pass"`
}

// IsSilentPass reports whether a Bot's reply is the silent abstention token [PASS].
func IsSilentPass(text string) bool {
	t := strings.TrimSpace(text)
	return strings.EqualFold(t, PassToken)
}

// NewGroupID generates a "grp-<8hex>" identifier.
func NewGroupID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "grp-" + hex.EncodeToString(b[:])
}
