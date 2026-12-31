package botroster

import (
	"crypto/rand"
	"encoding/hex"
	"path/filepath"
	"strings"
	"time"
	"unicode"
)

// CapabilityState controls how a Bot mounts an MCP server or Skill pack.
type CapabilityState string

const (
	StateAlways  CapabilityState = "always"
	StateCatalog CapabilityState = "catalog"
	StateOff     CapabilityState = "off"

	MainBotID = "main"
)

// ParseCapabilityState normalizes raw input into a valid CapabilityState,
// defaulting to StateCatalog when unspecified.
func ParseCapabilityState(raw string) CapabilityState {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(StateAlways), "on", "direct":
		return StateAlways
	case string(StateOff), "disabled", "false", "none":
		return StateOff
	default:
		return StateCatalog
	}
}

const (
	RunnerLocal = "local"
	RunnerCloud = "cloud"

	ExposureNone     = "none"     // visible only to the owner on their own client
	ExposureContacts = "contacts" // exposed as a contactable Bot card to teammates/contacts
)

// NormalizeExposure normalizes a Bot exposure policy ("none" default, or "contacts").
func NormalizeExposure(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case ExposureContacts, "public", "team", "shared":
		return ExposureContacts
	default:
		return ExposureNone
	}
}

// NormalizeRunner normalizes a Bot runner string ("local" default, or "cloud").
func NormalizeRunner(raw string) string {
	if strings.EqualFold(strings.TrimSpace(raw), RunnerCloud) {
		return RunnerCloud
	}
	return RunnerLocal
}

// SegmentMeta records one archived historical Part of a logical thread after
// Steward switch or user /new-part rollover.
type SegmentMeta struct {
	Part          int       `json:"part"`
	SessionID     string    `json:"session_id"`
	Summary       string    `json:"summary,omitempty"`
	MessageCount  int       `json:"message_count,omitempty"`
	TokenEstimate int       `json:"token_estimate,omitempty"`
	ArchivedAt    time.Time `json:"archived_at"`
}

// BotProfile defines an addressable Actor with isolated context sharding,
// independent MCP/Skill states, dedicated SystemPrompt, and optional Private sandbox.
type BotProfile struct {
	ID             string                     `json:"id"`              // "main" or "bot-<8hex>"
	Name           string                     `json:"name"`            // main defaults to EffectiveAgentName()
	Handle         string                     `json:"handle"`          // unique normalized @mention handle
	AvatarSeed     string                     `json:"avatar_seed"`     // deterministic palette seed
	Role           string                     `json:"role"`            // 1-line responsibility summary for list_bots
	SystemPrompt   string                     `json:"system_prompt"`   // Bot-specific persona & domain instructions
	IsMain         bool                       `json:"is_main"`         // true strictly for "main"
	Private        bool                       `json:"private"`         // one-way privacy sandbox (forbidden on main)
	Model          string                     `json:"model"`           // independent model override (empty = inherit default)
	Thinking       string                     `json:"thinking"`        // independent reasoning depth override
	WorkDir        string                     `json:"work_dir"`        // independent default working directory
	PermissionMode string                     `json:"permission_mode"` // "ask" | "auto-safe" | "full"
	MCPStates      map[string]CapabilityState `json:"mcp_states"`      // per-Bot MCP state matrix
	SkillStates    map[string]CapabilityState `json:"skill_states"`    // per-Bot Skill state matrix
	ActiveSession  string                     `json:"active_session"`  // active Part underlying sessionId
	Segments       []SegmentMeta              `json:"segments"`        // historical Part rollover chain
	ScopeKey       string                     `json:"scope_key"`       // anti-contamination scope key (normalized WorkDir / tag)
	Stopped        bool                       `json:"stopped,omitempty"`
	Mascot         string                     `json:"mascot,omitempty"`
	Runner         string                     `json:"runner,omitempty"`   // "local" (default) | "cloud" (immutable after creation)
	Exposure       string                     `json:"exposure,omitempty"` // "none" (default) | "contacts" (Private forces "none")
	DailyExtLimit  int                        `json:"daily_ext_limit,omitempty"`
	CreatedAt      time.Time                  `json:"created_at"`
	UpdatedAt      time.Time                  `json:"updated_at"`
}

// EffectiveExposure returns the Bot's active external exposure; Private bots
// are strictly locked to ExposureNone.
func (p BotProfile) EffectiveExposure() string {
	if p.Private {
		return ExposureNone
	}
	return NormalizeExposure(p.Exposure)
}

// IsExposedToContacts reports whether teammates/contacts may see and message this Bot.
func (p BotProfile) IsExposedToContacts() bool {
	return p.EffectiveExposure() == ExposureContacts
}

// IsCloudRunner reports whether this Bot executes on the Cloud Team Server.
func (p BotProfile) IsCloudRunner() bool {
	return !p.IsMain && !p.Private && NormalizeRunner(p.Runner) == RunnerCloud
}

// Clone returns a deep copy of p so callers cannot mutate internal Roster maps.
func (p BotProfile) Clone() BotProfile {
	cp := p
	if p.MCPStates != nil {
		cp.MCPStates = make(map[string]CapabilityState, len(p.MCPStates))
		for k, v := range p.MCPStates {
			cp.MCPStates[k] = v
		}
	} else {
		cp.MCPStates = map[string]CapabilityState{}
	}
	if p.SkillStates != nil {
		cp.SkillStates = make(map[string]CapabilityState, len(p.SkillStates))
		for k, v := range p.SkillStates {
			cp.SkillStates[k] = v
		}
	} else {
		cp.SkillStates = map[string]CapabilityState{}
	}
	if len(p.Segments) > 0 {
		cp.Segments = make([]SegmentMeta, len(p.Segments))
		copy(cp.Segments, p.Segments)
	}
	return cp
}

// ActiveCounts returns the count of non-Off MCPs and Skills configured on p.
func (p BotProfile) ActiveCounts() (mcpCount, skillCount int) {
	for _, st := range p.MCPStates {
		if st != StateOff {
			mcpCount++
		}
	}
	for _, st := range p.SkillStates {
		if st != StateOff {
			skillCount++
		}
	}
	return mcpCount, skillCount
}

// NewBotID generates a collision-resistant "bot-<8hex>" identifier.
func NewBotID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return "bot-" + hex.EncodeToString(b[:])
}

// NormalizeHandle normalizes an @handle into a canonical mention token without
// leading '@'. Supports ASCII letters, digits, CJK characters, '_' and '-'.
func NormalizeHandle(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimLeft(s, "@＠")
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	var sb strings.Builder
	lastDash := false
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			sb.WriteRune(r + ('a' - 'A'))
			lastDash = false
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_':
			sb.WriteRune(r)
			lastDash = false
		case unicode.IsLetter(r) || unicode.IsNumber(r):
			sb.WriteRune(r)
			lastDash = false
		case r == '-' || unicode.IsSpace(r) || r == '.':
			if sb.Len() > 0 && !lastDash {
				sb.WriteByte('-')
				lastDash = true
			}
		}
	}
	out := strings.Trim(sb.String(), "-")
	if rs := []rune(out); len(rs) > 32 {
		out = strings.Trim(string(rs[:32]), "-")
	}
	return out
}

// ComputeScopeKey derives a canonical project/workspace scope key so group
// ownChatBrief injection never leaks unrelated cross-project notes.
func ComputeScopeKey(workDir, explicitScope string) string {
	if exp := strings.TrimSpace(explicitScope); exp != "" {
		return strings.ToLower(exp)
	}
	wd := strings.TrimSpace(workDir)
	if wd == "" {
		return "default"
	}
	if abs, err := filepath.Abs(wd); err == nil {
		wd = abs
	}
	if eval, err := filepath.EvalSymlinks(wd); err == nil {
		wd = eval
	}
	return filepath.Clean(wd)
}
