package lanhub

import "hash/fnv"

// PeerPalette provides 10 high-contrast Figma-grade multiplayer cursor colors.
var PeerPalette = []string{
	"#3E63DD", // Cobalt
	"#E5484D", // Coral Red
	"#299764", // Emerald
	"#D97706", // Warm Amber
	"#8E4EC6", // Vivid Purple
	"#0891B2", // Ocean Cyan
	"#D6409F", // Magenta Rose
	"#0D9488", // Deep Teal
	"#5B5BD6", // Iris Indigo
	"#65A30D", // Fresh Olive
}

// AgentAccentColor is the calm Material 3 Expressive SeedIris accent for AI Agent cursors & trajectories.
const AgentAccentColor = "#6D5A9E"

// ColorForPeer deterministically assigns a cursor/avatar color for a human or AI Agent participant.
func ColorForPeer(peerID string, kind string) string {
	if kind == "agent" {
		return AgentAccentColor
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(peerID))
	return PeerPalette[int(h.Sum32())%len(PeerPalette)]
}

// Participant describes a connected human user or AI Agent in a collaborative/game room.
type Participant struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Role        string `json:"role"`                  // "owner" | "editor" | "player" | "commenter" | "viewer"
	Kind        string `json:"kind"`                  // "human" | "agent"
	OwnerName   string `json:"owner_name,omitempty"`  // set when Kind == "agent" (e.g. "小林")
	Color       string `json:"color"`
	Surface     string `json:"surface,omitempty"`     // active page / board / sheet / scene
	JoinedAtMs  int64  `json:"joined_at_ms"`
	LastActiveM int64  `json:"last_active_ms"`
}

// CursorState represents a live pointer position + semantic target anchor for
// smooth cross-viewport multiplayer cursor rendering.
type CursorState struct {
	PeerID      string  `json:"peer_id"`
	Name        string  `json:"name"`
	Kind        string  `json:"kind"`                 // "human" | "agent"
	OwnerName   string  `json:"owner_name,omitempty"`
	Color       string  `json:"color"`
	Role        string  `json:"role,omitempty"`
	Surface     string  `json:"surface,omitempty"`    // e.g. "design", "Sheet1", "slide:cover"
	TargetKey   string  `json:"target_key,omitempty"` // e.g. "board:OptionA.dc.html", "slide:2", "wb-canvas"
	NormX       float64 `json:"nx"`                   // 0..1 viewport normalized X
	NormY       float64 `json:"ny"`                   // 0..1 viewport normalized Y
	RelX        float64 `json:"rx,omitempty"`         // 0..1 relative to TargetKey bounding box
	RelY        float64 `json:"ry,omitempty"`         // 0..1 relative to TargetKey bounding box
	HasRel      bool    `json:"has_rel,omitempty"`
	WorldX      float64 `json:"wx,omitempty"`         // optional world-space coordinate
	WorldY      float64 `json:"wy,omitempty"`
	HasWorld    bool    `json:"has_world,omitempty"`
	Clicking    bool    `json:"clicking,omitempty"`
	ActionBadge string  `json:"badge,omitempty"`      // live pill subtitle e.g. "正在框选批注" / "写入公式 B4:E8"
	Visible     bool    `json:"visible"`
	Seq         uint64  `json:"seq"`
	UpdatedAtMs int64   `json:"t"`
}

// AgentTrajectoryEvent broadcasts a visible AI Agent collaborative action & virtual
// cursor path across all connected owner WebViews and LAN colleague browsers.
type AgentTrajectoryEvent struct {
	ID          string  `json:"id"`
	ActorID     string  `json:"actor_id"`
	ActorName   string  `json:"actor_name"`           // e.g. "✦ Agent Lite" or "✦ 小林的 Agent"
	OwnerName   string  `json:"owner_name,omitempty"`
	Color       string  `json:"color"`
	Phase       string  `json:"phase"`                // "start" | "move" | "act" | "done"
	ActionKind  string  `json:"action_kind"`          // "edit_file" | "sheet_update" | "db_write" | "comment_add" | "comment_reply" | "generate" | "check"
	Surface     string  `json:"surface,omitempty"`
	TargetKey   string  `json:"target_key,omitempty"` // e.g. "board:OptionA-Editorial.dc.html" or "node:n2" or "comment:1"
	TargetLabel string  `json:"target_label,omitempty"`
	Summary     string  `json:"summary"`              // human-readable action text shown on cursor badge & activity trail
	NormX       float64 `json:"nx"`
	NormY       float64 `json:"ny"`
	RelX        float64 `json:"rx,omitempty"`
	RelY        float64 `json:"ry,omitempty"`
	HasRel      bool    `json:"has_rel,omitempty"`
	TimestampMs int64   `json:"t"`
}
