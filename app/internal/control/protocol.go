// Package control implements Agent Lite's dual-transport control plane:
//   - Live IPC over a user-only Unix domain socket (<dataDir>/control.sock, 0600)
//   - Standalone Headless engine sharing the exact same Go core without GUI windows
//
// Both transports serve the exact same /v1/* HTTP/JSON API contract.
package control

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/botcoord"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/quick"
	"agentlite/internal/sysmgr"
	"agentlite/pkg/appkit"
)

const (
	// AppVersion matches app/mygo.json.
	AppVersion = "0.12.2"

	TransportLive     = "live"
	TransportHeadless = "headless"
	// TransportServer labels responses served by a team server on behalf of
	// one user's tenant.
	TransportServer = "server"
)

// Error codes in the JSON error envelope.
const (
	CodeNotFound            = "not_found"
	CodeInvalidArg          = "invalid_arg"
	CodeUnsupportedHeadless = "unsupported_headless"
	CodeBusy                = "busy"
	CodeInternal            = "internal"

	// Codes of the multi-user team server (/v2/*) and of /v1/server/*.
	CodeUnauthorized    = "unauthorized"     // 401
	CodeForbidden       = "forbidden"        // 403
	CodeVersionConflict = "version_conflict" // 409
	CodeGone            = "gone"             // 410
)

// ErrUnavailable is returned by Client when the desktop app's Unix control socket
// is not listening or unreachable, signaling the CLI to fall back to headless mode.
var ErrUnavailable = errors.New("agent-lite control socket unavailable")

// APIError is a structured control-plane error mapped directly to HTTP status + JSON envelope.
type APIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Code == "" {
		return e.Message
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func ErrNotFound(msg string) *APIError {
	return &APIError{Status: http.StatusNotFound, Code: CodeNotFound, Message: msg}
}

func ErrInvalidArg(msg string) *APIError {
	return &APIError{Status: http.StatusBadRequest, Code: CodeInvalidArg, Message: msg}
}

func ErrUnsupportedHeadless(msg string) *APIError {
	return &APIError{Status: http.StatusNotImplemented, Code: CodeUnsupportedHeadless, Message: msg}
}

func ErrBusy(msg string) *APIError {
	return &APIError{Status: http.StatusConflict, Code: CodeBusy, Message: msg}
}

func ErrInternal(msg string) *APIError {
	return &APIError{Status: http.StatusInternalServerError, Code: CodeInternal, Message: msg}
}

func ErrUnauthorized(msg string) *APIError {
	return &APIError{Status: http.StatusUnauthorized, Code: CodeUnauthorized, Message: msg}
}

func ErrForbidden(msg string) *APIError {
	return &APIError{Status: http.StatusForbidden, Code: CodeForbidden, Message: msg}
}

func ErrGone(msg string) *APIError {
	return &APIError{Status: http.StatusGone, Code: CodeGone, Message: msg}
}

// Envelope is the canonical response wrapper for all /v1/* JSON endpoints.
type Envelope struct {
	OK        bool            `json:"ok"`
	Transport string          `json:"transport,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Error     *APIError       `json:"error,omitempty"`
}

// ---------- Path Resolution ----------

// DefaultDataDir returns Agent Lite's user data directory, honoring AGENT_LITE_DATA.
func DefaultDataDir() string {
	if d := strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".agent_lite_data"
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "Agent Lite")
	case "windows":
		if cfg, err := os.UserConfigDir(); err == nil && cfg != "" {
			return filepath.Join(cfg, "Agent Lite")
		}
		return filepath.Join(home, "AppData", "Roaming", "Agent Lite")
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			return filepath.Join(xdg, "agent-lite")
		}
		return filepath.Join(home, ".local", "share", "agent-lite")
	}
}

// DefaultSocketPath resolves the Unix control socket path for a dataDir.
// On Unix systems where sockaddr_un.sun_path is capped at 104 bytes (macOS),
// paths exceeding 96 bytes automatically hash to a deterministic short socket
// under os.TempDir() so both server and client always agree.
func DefaultSocketPath(dataDir string) string {
	var candidate string
	if strings.TrimSpace(dataDir) != "" {
		candidate = filepath.Join(dataDir, "control.sock")
	} else if s := strings.TrimSpace(os.Getenv("AGENT_LITE_SOCKET")); s != "" {
		return s
	} else {
		candidate = filepath.Join(DefaultDataDir(), "control.sock")
	}
	if runtime.GOOS != "windows" && len(candidate) > 96 {
		sum := sha256.Sum256([]byte(filepath.Clean(candidate)))
		return filepath.Join(os.TempDir(), "al-"+hex.EncodeToString(sum[:6])+".sock")
	}
	return candidate
}

// ResolveSettingPath matches app/main.go's setting.json resolution rule.
func ResolveSettingPath(dataDir string, isolated bool) string {
	if isolated && strings.TrimSpace(dataDir) != "" {
		return filepath.Join(dataDir, "setting.json")
	}
	if d := strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")); d != "" {
		return filepath.Join(d, "setting.json")
	}
	if p := strings.TrimSpace(os.Getenv("AGENT_LITE_CONFIG")); p != "" {
		return p
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".agent_lite/setting.json"
	}
	return filepath.Join(home, ".agent_lite", "setting.json")
}

// ResolveWorkspaceDir matches app/main.go's workspace resolution rule.
func ResolveWorkspaceDir(dataDir string, isolated bool) string {
	if isolated && strings.TrimSpace(dataDir) != "" {
		return filepath.Join(dataDir, "workspace")
	}
	if d := strings.TrimSpace(os.Getenv("AGENT_LITE_DATA")); d != "" {
		return filepath.Join(d, "workspace")
	}
	return memory.DefaultWorkspaceDir()
}

// ---------- Surface & Setting Contracts ----------

type SurfaceSpec struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	Title       string `json:"title"`
	Subtitle    string `json:"subtitle,omitempty"`
	Category    string `json:"category,omitempty"`
	BoardView   string `json:"board_view"`
	TargetParam string `json:"target_param,omitempty"`
	DefaultW    int    `json:"default_w"`
	DefaultH    int    `json:"default_h"`
	Tone        string `json:"tone,omitempty"`
	Seed        string `json:"seed,omitempty"`
}

type SurfaceStatus struct {
	ID         string `json:"id"`
	FragmentID string `json:"fragment_id"`
	Instance   string `json:"instance,omitempty"`
	Kind       string `json:"kind"`
	Title      string `json:"title"`
	TornOut    bool   `json:"torn_out"`
	Stowed     bool   `json:"stowed,omitempty"`
}

type SettingItemSnapshot struct {
	ID       string   `json:"id"`
	Tab      string   `json:"tab"`
	TabLabel string   `json:"tab_label"`
	Title    string   `json:"title"`
	Subtitle string   `json:"subtitle"`
	Type     string   `json:"type"` // "bool" | "enum" | "string" | "composite"
	Value    any      `json:"value"`
	Options  []string `json:"options,omitempty"`
}

// NormalizeSurfaceID normalizes user/CLI surface IDs and canonical setting aliases.
func NormalizeSurfaceID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	for len(trimmed) >= len("surface:") && strings.EqualFold(trimmed[:len("surface:")], "surface:") {
		trimmed = strings.TrimSpace(trimmed[len("surface:"):])
	}
	if trimmed == "" {
		return ""
	}
	for _, scheme := range []string{"artifact:", "note:", "session:", "microapp:", "studio:", "studio-artboard:", "readex-lab:", "readex-qa:"} {
		if len(trimmed) >= len(scheme) && strings.EqualFold(trimmed[:len(scheme)], scheme) {
			payload := strings.TrimSpace(trimmed[len(scheme):])
			if payload == "" {
				return ""
			}
			return scheme + payload
		}
	}
	s := strings.ToLower(trimmed)
	if s == "settings" {
		return "settings:models"
	}
	if s == "settings:domains" {
		return "settings:developer"
	}
	if s == "settings:general" {
		return "settings:appearance"
	}
	aliases := map[string]string{
		"setting:model":              "setting:default-model",
		"setting:model-thinking":     "setting:default-model",
		"setting:thinking":           "setting:default-model",
		"setting:theme":              "setting:theme-skin",
		"setting:skin":               "setting:theme-skin",
		"setting:mode":               "setting:theme-skin",
		"setting:ball":               "setting:floating-ball",
		"setting:dock-icon":          "setting:floating-ball",
		"setting:dock":               "setting:floating-ball",
		"setting:lang":               "setting:language",
		"setting:api_key":            "setting:api-key",
		"setting:apikey":             "setting:api-key",
		"setting:key":                "setting:api-key",
		"setting:devmode":            "setting:developer-mode",
		"setting:developer_mode":     "setting:developer-mode",
		"setting:smart_suggest":      "setting:smart-suggest",
		"setting:auto_approve":       "setting:auto-approve-local",
		"setting:auto_approve_local": "setting:auto-approve-local",
		"setting:permissions":        "setting:perm-screen",
		"setting:perms":              "setting:perm-screen",
		"setting:clip_paused":        "setting:clip-record",
		"setting:clipboard":          "setting:clip-record",
		"setting:brief":              "setting:morning-brief",
		"setting:today_brief":        "setting:morning-brief",
		"setting:review":             "setting:evening-review",
		"setting:today_review":       "setting:evening-review",
		"setting:agent_name":         "setting:a2a-name",
		"setting:agent-name":         "setting:a2a-name",
		"setting:make_room":          "setting:make-room",
		"setting:update_alerts":      "setting:update-alerts",
		"setting:updates":            "setting:update-alerts",
		"setting:login":               "setting:channels-launchd",
		"setting:launchd":             "setting:channels-launchd",
		"setting:channels":            "setting:channels-launchd",
		"setting:inline_html_widgets": "setting:inline-html-widgets",
		"setting:widget_m0_probe":     "setting:widget-m0-probe",
	}
	if canon, ok := aliases[s]; ok {
		return canon
	}
	return s
}

// NormalizeSettingID normalizes a setting ID (with or without leading "setting:").
func NormalizeSettingID(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = strings.TrimPrefix(s, "surface:")
	s = strings.TrimPrefix(s, "setting:")
	if s == "" {
		return ""
	}
	norm := NormalizeSurfaceID("setting:" + s)
	return strings.TrimPrefix(norm, "setting:")
}

// CanonicalSurfaceCatalog builds the complete catalog of Board modules, settings
// categories, individual setting items, and active projects (used by headless mode
// and as a zero-conflict fallback in live mode).
func CanonicalSurfaceCatalog(projects []memory.ProjectMeta, mcpServers []sysmgr.MCPServer) []SurfaceSpec {
	specs := []SurfaceSpec{
		{ID: "overview", Kind: "module", Title: "Overview", BoardView: "overview", DefaultW: 640, DefaultH: 600},
		{ID: "chat", Kind: "module", Title: "Chat", BoardView: "chat", DefaultW: 560, DefaultH: 580},
		{ID: "attention", Kind: "module", Title: "Attention", BoardView: "attention", DefaultW: 560, DefaultH: 580},
		{ID: "inbox", Kind: "module", Title: "Inbox", BoardView: "inbox", DefaultW: 560, DefaultH: 580},
		{ID: "files", Kind: "module", Title: "Files & Artifacts", BoardView: "files", DefaultW: 640, DefaultH: 600},
		{ID: "projects", Kind: "module", Title: "Projects", BoardView: "projects", DefaultW: 560, DefaultH: 580},
		{ID: "tasks", Kind: "module", Title: "Tasks", BoardView: "tasks", DefaultW: 560, DefaultH: 580},
		{ID: "calendar", Kind: "module", Title: "Calendar", BoardView: "calendar", DefaultW: 640, DefaultH: 600},
		{ID: "ideas", Kind: "module", Title: "Ideas", BoardView: "ideas", DefaultW: 560, DefaultH: 580},
		{ID: "automations", Kind: "module", Title: "Automations", BoardView: "automations", DefaultW: 560, DefaultH: 580},
		{ID: "hooks", Kind: "module", Title: "Hooks", BoardView: "hooks", DefaultW: 560, DefaultH: 580},
		{ID: "skills", Kind: "module", Title: "Skills", BoardView: "skills", DefaultW: 560, DefaultH: 580},
		{ID: "resources", Kind: "module", Title: "Resources", BoardView: "resources", DefaultW: 560, DefaultH: 580},
	}
	for _, p := range projects {
		title := p.Title
		if title == "" {
			title = p.ID
		}
		specs = append(specs, SurfaceSpec{
			ID:          "project:" + p.ID,
			Kind:        "project",
			Title:       title,
			BoardView:   "project-detail",
			TargetParam: p.ID,
			DefaultW:    640,
			DefaultH:    600,
		})
	}
	cats := [][2]string{
		{"models", "Models & AI"},
		{"appearance", "General & Appearance"},
		{"shortcuts", "Shortcuts & Briefings"},
		{"connectors", "Connectors & MCP"},
		{"privacy", "Permissions & Privacy"},
		{"domains", "Business Modules"},
		{"channels", "Channels & Dreams"},
		{"team", "Team & A2A"},
		{"rules", "Global & Rules"},
	}
	for _, c := range cats {
		specs = append(specs, SurfaceSpec{
			ID:          "settings:" + c[0],
			Kind:        "settings-category",
			Title:       c[1],
			Category:    c[0],
			BoardView:   "settings",
			TargetParam: c[0],
			DefaultW:    520,
			DefaultH:    580,
		})
	}
	type itemMeta struct {
		id, cat, title string
		compact        bool
	}
	items := []itemMeta{
		{"default-model", "models", "Default Model & Thinking Depth", false},
		{"api-key", "models", "DeepSeek API Key", false},
		{"smart-suggest", "models", "Smart Suggestions & Tab Completion", true},
		{"theme-skin", "appearance", "Theme Skin & Default Launch Mode", false},
		{"language", "appearance", "Interface Language", true},
		{"make-room", "appearance", "Auto Make-Room for Cards", true},
		{"floating-ball", "appearance", "Floating Ball & Dock Icon", true},
		{"update-alerts", "appearance", "Update Alerts & In-Place Updates", true},
		{"developer-mode", "appearance", "Developer Mode", true},
		{"global-hotkeys", "shortcuts", "Global Hotkeys", false},
		{"morning-brief", "shortcuts", "Morning Briefing (09:00)", true},
		{"evening-review", "shortcuts", "Evening Review (After 18:00)", true},
		{"mcp-list", "connectors", "External MCP Servers & Exposure", false},
		{"conn-feishu", "connectors", "Feishu / Lark & External Connectors", false},
		{"auto-approve-local", "privacy", "Auto-Approve Local Actions", true},
		{"perm-screen", "privacy", "macOS System Permissions", false},
		{"clip-record", "privacy", "Record Clipboard History", true},
		{"domain-modules", "domains", "Domain Modules & Workspace Slots", false},
		{"channels-launchd", "channels", "Launch at Login, Channels & Memory Dreams", false},
		{"a2a-name", "team", "Assistant Name & LAN A2A Collaboration", false},
		{"rules-optional", "rules", "Team & Personal Rules (USER.md)", false},
	}
	for _, it := range items {
		w, h := 440, 360
		if it.compact {
			w, h = 380, 210
		}
		specs = append(specs, SurfaceSpec{
			ID:          "setting:" + it.id,
			Kind:        "setting-item",
			Title:       it.title,
			Category:    it.cat,
			BoardView:   "settings",
			TargetParam: it.id,
			DefaultW:    w,
			DefaultH:    h,
		})
	}
	for _, srv := range mcpServers {
		if srv.Builtin || srv.Name == "" {
			continue
		}
		specs = append(specs, SurfaceSpec{
			ID:          "setting:mcp-" + srv.Name,
			Kind:        "setting-item",
			Title:       "MCP · " + srv.Name,
			Category:    "connectors",
			BoardView:   "settings",
			TargetParam: "mcp-" + srv.Name,
			DefaultW:    380,
			DefaultH:    210,
		})
	}
	return specs
}

// ---------- Request & Response Types ----------

type UsageSnapshot struct {
	Input         int     `json:"input"`
	Output        int     `json:"output"`
	CacheRead     int     `json:"cache_read"`
	CacheWrite    int     `json:"cache_write"`
	Total         int     `json:"total"`
	ContextTokens int     `json:"context_tokens"`
	ContextWindow int     `json:"context_window"`
	Cost          float64 `json:"cost,omitempty"`
	LastInput     int     `json:"last_input,omitempty"`
	LastCacheRead int     `json:"last_cache_read,omitempty"`
	LastColdStart bool    `json:"last_cold_start,omitempty"`
}

type MemoryStatsSnapshot struct {
	Projects  int `json:"projects"`
	WikiPages int `json:"wiki_pages"`
	Events    int `json:"events"`
	Daily     int `json:"daily"`
	Conflicts int `json:"conflicts"`
}

type CardSummary struct {
	Instance string            `json:"instance"`
	ID       string            `json:"id"`
	Title    string            `json:"title,omitempty"`
	Stowed   bool              `json:"stowed,omitempty"`
	Params   map[string]string `json:"params,omitempty"`
}

type StatusResponse struct {
	Version         string              `json:"version"`
	PID             int                 `json:"pid"`
	DataDir         string              `json:"data_dir"`
	WorkspaceDir    string              `json:"workspace_dir"`
	SocketPath      string              `json:"socket_path,omitempty"`
	Mode            string              `json:"mode"`
	ActiveSessionID string              `json:"active_session_id"`
	Running         bool                `json:"running"`
	Model           string              `json:"model"`
	Thinking        string              `json:"thinking"`
	Theme           string              `json:"theme"`
	Language        string              `json:"language"`
	HasKey          bool                `json:"has_key"`
	KVHitPct        int                 `json:"kv_hit_pct"`
	HasKVHit        bool                `json:"has_kv_hit"`
	ContextTokens   int                 `json:"context_tokens"`
	ContextWindow   int                 `json:"context_window"`
	Usage           UsageSnapshot       `json:"usage"`
	TornOutCount    int                 `json:"torn_out_count"`
	OpenCardsCount  int                 `json:"open_cards_count"`
	OpenSurfaces    []SurfaceStatus     `json:"open_surfaces,omitempty"`
	OpenCards       []CardSummary       `json:"open_cards,omitempty"`
	MemoryStats     MemoryStatsSnapshot `json:"memory_stats"`
}

type ModeRequest struct {
	Mode   string `json:"mode"`
	Source string `json:"source,omitempty"`
}

type ModeResponse struct {
	Mode     string `json:"mode"`
	Previous string `json:"previous"`
}

type SurfacesResponse struct {
	Catalog []SurfaceSpec   `json:"catalog"`
	TornOut []SurfaceStatus `json:"torn_out"`
}

type SurfaceActionRequest struct {
	ID string `json:"id"`
}

type SurfaceDockResponse struct {
	ID        string `json:"id"`
	Docked    bool   `json:"docked"`
	BoardView string `json:"board_view,omitempty"`
}

type ChatSendRequest struct {
	Text      string `json:"text"`
	SessionID string `json:"session_id,omitempty"`
	Wait      *bool  `json:"wait,omitempty"` // default true
	TimeoutMs int    `json:"timeout_ms,omitempty"`
	Steer     bool   `json:"steer,omitempty"`
	Stream    bool   `json:"stream,omitempty"`
}

func (r ChatSendRequest) ShouldWait() bool {
	if r.Wait == nil {
		return true
	}
	return *r.Wait
}

type ChatSendResponse struct {
	SessionID     string        `json:"session_id"`
	Text          string        `json:"text"`
	Reply         string        `json:"reply"`
	Running       bool          `json:"running"`
	ElapsedMs     int64         `json:"elapsed_ms"`
	Usage         UsageSnapshot `json:"usage"`
	KVHitPct      int           `json:"kv_hit_pct"`
	HasKVHit      bool          `json:"has_kv_hit,omitempty"`
	ContextTokens int           `json:"context_tokens"`
	ContextWindow int           `json:"context_window"`
}

// StreamEvent is emitted as NDJSON lines when ChatSend is called with stream=true.
type StreamEvent struct {
	Type    string            `json:"type"` // "delta" | "think" | "tool_start" | "tool_end" | "error" | "done"
	Text    string            `json:"text,omitempty"`
	Tool    string            `json:"tool,omitempty"`
	ToolID  string            `json:"tool_id,omitempty"`
	Args    string            `json:"args,omitempty"`
	Result  string            `json:"result,omitempty"`
	IsError bool              `json:"is_error,omitempty"`
	Data    *ChatSendResponse `json:"data,omitempty"`
}

type StreamEmitter func(ev StreamEvent) error

type CompactRequest struct {
	SessionID    string `json:"session_id,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

type CompactResponse struct {
	SessionID    string `json:"session_id"`
	Started      bool   `json:"started"`
	TokensBefore int    `json:"tokens_before"`
	TokensAfter  int    `json:"tokens_after"`
	Summary      string `json:"summary,omitempty"`
}

type SessionSummary struct {
	ID              string    `json:"id"`
	Kind            string    `json:"kind"`
	Title           string    `json:"title"`
	Project         string    `json:"project,omitempty"`
	MountedProjects []string  `json:"mounted_projects,omitempty"`
	SessionFile     string    `json:"session_file,omitempty"`
	Preview         string    `json:"preview,omitempty"`
	MsgCount        int       `json:"msg_count"`
	WorkDir         string    `json:"work_dir,omitempty"`
	Model           string    `json:"model,omitempty"`
	Thinking        string    `json:"thinking,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`

	// Additive fields mirroring shell.SessionRecord. All omitempty, so the
	// wire form of a session that sets none of them is unchanged.
	Home          string `json:"home,omitempty"`
	SyncMode      string `json:"sync_mode,omitempty"`
	ServerID      string `json:"server_id,omitempty"`
	BoundDevice   string `json:"bound_device,omitempty"`
	AnchorProject string `json:"anchor_project,omitempty"` // project the thread was created for
	PromptLayout  string `json:"prompt_layout,omitempty"`  // "" (v1) | "p2" | "p2v"
	PrefixRev     string `json:"prefix_rev,omitempty"`     // frozen project prefix revision
	ForkedFrom    string `json:"forked_from,omitempty"`
	// ForkedFromTitle names the source: a thread's title, or "@handle" of the
	// author of the snapshot in ForkedFrom.
	ForkedFromTitle string `json:"forked_from_title,omitempty"`
}

type SessionsResponse struct {
	ActiveID string           `json:"active_id"`
	Sessions []SessionSummary `json:"sessions"`
}

type NewSessionRequest struct {
	Kind    string `json:"kind,omitempty"` // "side" | "workbench"
	Title   string `json:"title,omitempty"`
	Project string `json:"project,omitempty"`
	WorkDir string `json:"work_dir,omitempty"`

	// AnchorProject creates the session for a project: it is anchored before
	// its backend starts. Empty means Project. Additive and optional.
	AnchorProject string `json:"anchor_project,omitempty"`
	// Home "server" creates a synced session on the connected team server.
	// Anything else, and always the default, is Local Only. SyncMode is then
	// "server" (default) or "device": coding and desktop tools run on this
	// device. BoundDevice may only name this device; bind the session to
	// another one afterwards.
	Home        string `json:"home,omitempty"`
	SyncMode    string `json:"sync_mode,omitempty"`
	BoundDevice string `json:"bound_device,omitempty"`
	ForkedFrom  string `json:"forked_from,omitempty"`
}

type SwitchSessionRequest struct {
	ID string `json:"id"`
}

type SwitchSessionResponse struct {
	ActiveID string `json:"active_id"`
}

type DeleteResponse struct {
	Deleted bool   `json:"deleted"`
	ID      string `json:"id"`
}

type ChatMessageSummary struct {
	ID        int       `json:"id,omitempty"`
	EntryID   string    `json:"entry_id,omitempty"`
	Role      string    `json:"role"`
	Text      string    `json:"text"`
	Model     string    `json:"model,omitempty"`
	CreatedAt time.Time `json:"created_at,omitempty"`
	ElapsedMs int64     `json:"elapsed_ms,omitempty"`
}

type SessionMessagesResponse struct {
	SessionID string               `json:"session_id"`
	Messages  []ChatMessageSummary `json:"messages"`
}

type SessionStatsResponse struct {
	SessionID     string        `json:"session_id"`
	Running       bool          `json:"running"`
	MsgCount      int           `json:"msg_count"`
	Model         string        `json:"model"`
	Thinking      string        `json:"thinking"`
	KVHitPct      int           `json:"kv_hit_pct"`
	HasKVHit      bool          `json:"has_kv_hit"`
	ContextTokens int           `json:"context_tokens"`
	ContextWindow int           `json:"context_window"`
	Usage         UsageSnapshot `json:"usage"`
}

type SettingsListResponse struct {
	Settings map[string]any        `json:"settings"`
	Items    []SettingItemSnapshot `json:"items"`
}

type SetSettingRequest struct {
	Value any `json:"value"`
}

type ProjectsResponse struct {
	Projects []memory.ProjectMeta `json:"projects"`
	Mounted  []string             `json:"mounted"`
}

type CreateProjectRequest struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	Title       string `json:"title,omitempty"`
	Kind        string `json:"kind,omitempty"`
	Summary     string `json:"summary,omitempty"`
	Description string `json:"description,omitempty"`
	WorkDir     string `json:"work_dir,omitempty"`
	Scope       string `json:"scope,omitempty"`
	Isolated    bool   `json:"isolated,omitempty"`
	// Publish creates a "shared" project on the connected team server
	// instead of as a local Team Draft.
	Publish bool `json:"publish,omitempty"`
}

type ProjectScopeRequest struct {
	Scope string `json:"scope"`
}

type ProjectMountRequest struct {
	SessionID string `json:"session_id,omitempty"`
}

type ProjectMountResponse struct {
	SessionID string   `json:"session_id"`
	Mounted   []string `json:"mounted"`
}

type DeleteProjectResponse struct {
	Deleted bool                 `json:"deleted"`
	ID      string               `json:"id"`
	Receipt *memory.PurgeReceipt `json:"receipt,omitempty"`
}

// Apps request/response types
type CreateTodoRequest struct {
	Title    string `json:"title"`
	Due      string `json:"due,omitempty"`
	Priority string `json:"priority,omitempty"`
	Project  string `json:"project,omitempty"`
}

type ToggleTodoRequest struct {
	Done *bool `json:"done,omitempty"`
}

type CreateNoteRequest struct {
	Title string   `json:"title,omitempty"`
	Body  string   `json:"body,omitempty"`
	Text  string   `json:"text,omitempty"`
	Tags  []string `json:"tags,omitempty"`
}

type CreateReminderRequest struct {
	Text    string `json:"text"`
	At      string `json:"at"`
	Project string `json:"project,omitempty"`
}

type CreateTimerRequest struct {
	Label    string `json:"label,omitempty"`
	Seconds  int    `json:"seconds,omitempty"`
	Duration string `json:"duration,omitempty"`
	Kind     string `json:"kind,omitempty"`
}

type CreateScheduleRequest struct {
	Name            string `json:"name,omitempty"`
	Title           string `json:"title,omitempty"`
	Kind            string `json:"kind,omitempty"`
	Action          string `json:"action,omitempty"`
	Mode            string `json:"mode,omitempty"`
	CheckScript     string `json:"check_script,omitempty"`
	ScriptTimeoutMs int    `json:"script_timeout_ms,omitempty"`
	Cron            string `json:"cron,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
	RunAt           string `json:"run_at,omitempty"`
	Prompt          string `json:"prompt,omitempty"`
	TargetSession   string `json:"target_session,omitempty"`
}

type TestScheduleScriptRequest struct {
	ScheduleID      string   `json:"schedule_id,omitempty"`
	Title           string   `json:"title,omitempty"`
	Kind            string   `json:"kind,omitempty"`
	CheckScript     string   `json:"check_script,omitempty"`
	ScriptTimeoutMs int      `json:"script_timeout_ms,omitempty"`
	MountedProjects []string `json:"mounted_projects,omitempty"`
}

type TestScheduleScriptResponse struct {
	DryRun          bool           `json:"dry_run"`
	Wake            bool           `json:"wake"`
	Prompt          string         `json:"prompt,omitempty"`
	PromptTruncated bool           `json:"prompt_truncated,omitempty"`
	Tier            string         `json:"tier,omitempty"`
	CompleteWatch   bool           `json:"complete_watch,omitempty"`
	ToolCalls       int            `json:"tool_calls"`
	DurationMs      int64          `json:"duration_ms"`
	StateUpdated    map[string]any `json:"state_updated,omitempty"`
	StateDeleted    []string       `json:"state_deleted,omitempty"`
}

type CreateInboxRequest struct {
	Title  string `json:"title"`
	Body   string `json:"body,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Source string `json:"source,omitempty"`
}

type ResolveInboxRequest struct {
	Status     string `json:"status,omitempty"`
	Resolution string `json:"resolution,omitempty"`
}

type IdeasActionRequest struct {
	Action          string `json:"action,omitempty"` // "scan" | "add"
	Title           string `json:"title,omitempty"`
	Rationale       string `json:"rationale,omitempty"`
	SuggestedPrompt string `json:"suggested_prompt,omitempty"`
	SuggestedKind   string `json:"suggested_kind,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
}

type IdeasResponse struct {
	Ideas      []apps.Idea `json:"ideas"`
	LastScanAt *time.Time  `json:"last_scan_at,omitempty"`
	LastResult string      `json:"last_result,omitempty"`
}

type ArtifactsResponse struct {
	Cards []apps.CardArtifact `json:"cards,omitempty"`
	Files []apps.FileArtifact `json:"files,omitempty"`
}

type CreateClipRequest struct {
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
}

type QuickRequest struct {
	Query string `json:"query"`
}

type QuickResponse struct {
	Matched bool       `json:"matched"`
	Kind    quick.Kind `json:"kind,omitempty"`
	Text    string     `json:"text,omitempty"`
	Copy    string     `json:"copy,omitempty"`
}

type SkillItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Enabled     bool   `json:"enabled"`
	Path        string `json:"path,omitempty"`
}

type ToggleRequest struct {
	Enabled *bool `json:"enabled,omitempty"`
}

type MemorySearchResponse struct {
	Query string                   `json:"query"`
	Hits  []memory.SearchHit       `json:"hits"`
	Wiki  []memory.WikiSearchHit   `json:"wiki_hits,omitempty"`
}

type MemoryProfileResponse struct {
	Content string `json:"content"`
	Hash    string `json:"hash,omitempty"`
	Path    string `json:"path,omitempty"`
}

type UpdateProfileRequest struct {
	Content string `json:"content"`
	Append  bool   `json:"append,omitempty"`
}

type MemoryWikiResponse struct {
	Project string            `json:"project,omitempty"`
	Pages   []memory.WikiPage `json:"pages,omitempty"`
	Page    *memory.WikiPage  `json:"page,omitempty"`
}

type MemoryConflictsResponse struct {
	Project   string            `json:"project,omitempty"`
	Conflicts []memory.WikiPage `json:"conflicts"`
}

type ResolveConflictRequest struct {
	Slug       string `json:"slug"`
	Resolution string `json:"resolution"`
	Project    string `json:"project,omitempty"`
}

type DreamRequest struct {
	Action string `json:"action,omitempty"` // "propose" | "list" | "apply" | "discard"
	ID     string `json:"id,omitempty"`
}

type DreamResponse struct {
	Action     string                 `json:"action"`
	Proposal   *memory.DreamProposal  `json:"proposal,omitempty"`
	Proposals  []memory.DreamProposal `json:"proposals,omitempty"`
	BackupPath string                 `json:"backup_path,omitempty"`
	Discarded  bool                   `json:"discarded,omitempty"`
}

type CardsListResponse struct {
	Cards   []CardSummary `json:"cards"`
	Arrange string        `json:"arrange"`
}

type OpenCardRequest struct {
	ID     string            `json:"id"`
	Params map[string]string `json:"params,omitempty"`
}

type CloseCardRequest struct {
	ID  string `json:"id,omitempty"`
	All bool   `json:"all,omitempty"`
}

type CloseCardResponse struct {
	Closed int `json:"closed"`
}

type ShowCardRequest struct {
	Card  *card.Card `json:"card,omitempty"`
	Title string     `json:"title,omitempty"`
	Body  string     `json:"body,omitempty"`
	Tone  string     `json:"tone,omitempty"`
}

type ArrangeCardsRequest struct {
	Mode string `json:"mode"`
}

type ArrangeCardsResponse struct {
	Arrange string `json:"arrange"`
}

type CardActionRequest struct {
	Action string            `json:"action"` // "list" | "open" | "close" | "show" | "arrange"
	ID     string            `json:"id,omitempty"`
	All    bool              `json:"all,omitempty"`
	Mode   string            `json:"mode,omitempty"`
	Params map[string]string `json:"params,omitempty"`
	Card   *card.Card        `json:"card,omitempty"`
	Title  string            `json:"title,omitempty"`
	Body   string            `json:"body,omitempty"`
	Tone   string            `json:"tone,omitempty"`
}

// Addressable Controls & ActionBus request/response types (Issue #2)
type ControlsListResponse struct {
	Controls []appkit.ControlSnapshot `json:"controls"`
	Pinned   []string                 `json:"pinned"`
	Count    int                      `json:"count"`
}

type ControlInvokeRequest struct {
	ControlURI string         `json:"control_uri,omitempty"`
	ActionURI  string         `json:"action_uri,omitempty"`
	AppID      string         `json:"app_id,omitempty"`
	Args       map[string]any `json:"args,omitempty"`
	SessionID  string         `json:"session_id,omitempty"`
}

type ControlPinRequest struct {
	ControlURI string `json:"control_uri"`
}

type ControlUnpinResponse struct {
	Unpinned string   `json:"unpinned"`
	Pinned   []string `json:"pinned"`
}

type ControlUndoRequest struct {
	LedgerID string `json:"ledger_id,omitempty"`
	AppID    string `json:"app_id,omitempty"`
}

// ---------- Identity, Multi-Bot, Group & Coordination Contracts ----------

type IdentityResponse struct {
	EffectiveName  string `json:"effective_name"`
	ConfiguredName string `json:"configured_name,omitempty"`
	MachineName    string `json:"machine_name"`
	UsingMachine   bool   `json:"using_machine"`
	AgentID        string `json:"agent_id,omitempty"`
}

type SetIdentityRequest struct {
	Name  string `json:"name"`
	Clear bool   `json:"clear,omitempty"`
}

type BotsListResponse struct {
	Bots  []botroster.BotProfile `json:"bots"`
	Count int                    `json:"count"`
}

type BotCreateRequest struct {
	Name           string                                `json:"name"`
	Handle         string                                `json:"handle,omitempty"`
	Role           string                                `json:"role,omitempty"`
	SystemPrompt   string                                `json:"system_prompt,omitempty"`
	Private        bool                                  `json:"private,omitempty"`
	Model          string                                `json:"model,omitempty"`
	Thinking       string                                `json:"thinking,omitempty"`
	WorkDir        string                                `json:"work_dir,omitempty"`
	PermissionMode string                                `json:"permission_mode,omitempty"`
	MCPStates      map[string]botroster.CapabilityState `json:"mcp_states,omitempty"`
	SkillStates    map[string]botroster.CapabilityState `json:"skill_states,omitempty"`
}

type BotUpdateRequest struct {
	ID             string                                `json:"id"`
	Name           *string                               `json:"name,omitempty"`
	Handle         *string                               `json:"handle,omitempty"`
	Role           *string                               `json:"role,omitempty"`
	SystemPrompt   *string                               `json:"system_prompt,omitempty"`
	Private        *bool                                 `json:"private,omitempty"`
	Model          *string                               `json:"model,omitempty"`
	Thinking       *string                               `json:"thinking,omitempty"`
	WorkDir        *string                               `json:"work_dir,omitempty"`
	PermissionMode *string                               `json:"permission_mode,omitempty"`
	MCPStates      map[string]botroster.CapabilityState `json:"mcp_states,omitempty"`
	SkillStates    map[string]botroster.CapabilityState `json:"skill_states,omitempty"`
}

type BotActionRequest struct {
	ID string `json:"id"`
}

type GroupsListResponse struct {
	Groups []botroom.GroupProfile `json:"groups"`
	Count  int                    `json:"count"`
}

type GroupCreateRequest struct {
	Name               string   `json:"name"`
	Mode               string   `json:"mode,omitempty"` // "admin" | "everyone"
	AdminBotID         string   `json:"admin_bot_id,omitempty"`
	Members            []string `json:"members,omitempty"`
	ScopeKey           string   `json:"scope_key,omitempty"`
	BridgePrivateBrief bool     `json:"bridge_private_brief,omitempty"`
}

type GroupMemberRequest struct {
	GroupID string `json:"group_id"`
	BotID   string `json:"bot_id"`
}

type GroupPostRequest struct {
	GroupID  string   `json:"group_id"`
	SenderID string   `json:"sender_id,omitempty"` // empty / "user" for human invite, or Bot ID
	Message  string   `json:"message"`
	Intent   string   `json:"intent,omitempty"` // "visible" | "request"
	Targets  []string `json:"targets,omitempty"`
}

type GroupPostResponse struct {
	Entry      botroom.LedgerEntry       `json:"entry"`
	Dispatched []botcoord.DispatchResult `json:"dispatched,omitempty"`
}

type CoordWaitsResponse struct {
	Waits []botcoord.WaitRecord `json:"waits"`
	Count int                   `json:"count"`
}

type CoordWorkActionRequest struct {
	WorkID string `json:"work_id,omitempty"`
	BotID  string `json:"bot_id,omitempty"`
}

// ---------- Backend Interface ----------

// Backend is implemented by both shell.ControlBridge (Live IPC) and control.Headless (Standalone).
type Backend interface {
	Status(ctx context.Context) (StatusResponse, error)
	SetMode(ctx context.Context, req ModeRequest) (ModeResponse, error)

	// Surfaces
	ListSurfaces(ctx context.Context) (SurfacesResponse, error)
	TearOutSurface(ctx context.Context, id string) (SurfaceStatus, error)
	DockSurface(ctx context.Context, id string) (SurfaceDockResponse, error)

	// Chat & Compaction
	ChatSend(ctx context.Context, req ChatSendRequest, emit StreamEmitter) (ChatSendResponse, error)
	Compact(ctx context.Context, req CompactRequest) (CompactResponse, error)

	// Sessions
	ListSessions(ctx context.Context) (SessionsResponse, error)
	NewSession(ctx context.Context, req NewSessionRequest) (SessionSummary, error)
	SwitchSession(ctx context.Context, id string) (SwitchSessionResponse, error)
	DeleteSession(ctx context.Context, id string) (DeleteResponse, error)
	SessionMessages(ctx context.Context, id string, limit int) (SessionMessagesResponse, error)
	SessionStats(ctx context.Context, id string) (SessionStatsResponse, error)

	// Settings
	ListSettings(ctx context.Context) (SettingsListResponse, error)
	GetSetting(ctx context.Context, id string) (SettingItemSnapshot, error)
	SetSetting(ctx context.Context, id string, value any) (SettingItemSnapshot, error)

	// Projects
	ListProjects(ctx context.Context, includeArchived bool) (ProjectsResponse, error)
	CreateProject(ctx context.Context, req CreateProjectRequest) (memory.ProjectMeta, error)
	SetProjectScope(ctx context.Context, id, scope string) (memory.ProjectMeta, error)
	MountProject(ctx context.Context, projectID, sessionID string) (ProjectMountResponse, error)
	UnmountProject(ctx context.Context, projectID, sessionID string) (ProjectMountResponse, error)
	DeleteProject(ctx context.Context, id string) (DeleteProjectResponse, error)

	// Personal Apps
	ListTodos(ctx context.Context, filter string) ([]apps.Todo, error)
	CreateTodo(ctx context.Context, req CreateTodoRequest) (apps.Todo, error)
	ToggleTodo(ctx context.Context, id string, done *bool) (apps.Todo, error)
	DeleteTodo(ctx context.Context, id string) (DeleteResponse, error)

	ListNotes(ctx context.Context, query string, limit int) ([]apps.Note, error)
	CreateNote(ctx context.Context, req CreateNoteRequest) (apps.Note, error)
	DeleteNote(ctx context.Context, id string) (DeleteResponse, error)

	ListReminders(ctx context.Context, all bool) ([]apps.Reminder, error)
	CreateReminder(ctx context.Context, req CreateReminderRequest) (apps.Reminder, error)
	DeleteReminder(ctx context.Context, id string) (DeleteResponse, error)

	ListTimers(ctx context.Context) ([]apps.Timer, error)
	CreateTimer(ctx context.Context, req CreateTimerRequest) (apps.Timer, error)
	DeleteTimer(ctx context.Context, id string) (DeleteResponse, error)

	ListSchedules(ctx context.Context, includeCompleted bool) ([]apps.ScheduledTask, error)
	CreateSchedule(ctx context.Context, req CreateScheduleRequest) (apps.ScheduledTask, error)
	TestScheduleScript(ctx context.Context, req TestScheduleScriptRequest) (TestScheduleScriptResponse, error)
	DeleteSchedule(ctx context.Context, id string) (DeleteResponse, error)

	ListInbox(ctx context.Context, kind, status string) ([]apps.InboxItem, error)
	CreateInbox(ctx context.Context, req CreateInboxRequest) (apps.InboxItem, error)
	ResolveInbox(ctx context.Context, id string, req ResolveInboxRequest) (apps.InboxItem, error)
	DeleteInbox(ctx context.Context, id string) (DeleteResponse, error)

	ListIdeas(ctx context.Context, status string) (IdeasResponse, error)
	ActionIdeas(ctx context.Context, req IdeasActionRequest) (IdeasResponse, error)
	DismissIdea(ctx context.Context, id string) (apps.Idea, error)

	ListArtifacts(ctx context.Context, kind, projectID, query string) (ArtifactsResponse, error)
	DeleteArtifact(ctx context.Context, id string) (DeleteResponse, error)

	ListClips(ctx context.Context, query string, limit int) ([]apps.Clip, error)
	CreateClip(ctx context.Context, req CreateClipRequest) (apps.Clip, error)
	DeleteClip(ctx context.Context, id string) (DeleteResponse, error)

	QuickEval(ctx context.Context, query string) (QuickResponse, error)

	// Skills & MCP
	ListSkills(ctx context.Context) ([]SkillItem, error)
	ToggleSkill(ctx context.Context, name string, enabled *bool) (SkillItem, error)
	ListMCP(ctx context.Context) ([]sysmgr.MCPServer, error)
	ToggleMCP(ctx context.Context, name string, enabled *bool) (sysmgr.MCPServer, error)

	// Memory
	MemorySearch(ctx context.Context, query string, limit int) (MemorySearchResponse, error)
	MemoryProfile(ctx context.Context) (MemoryProfileResponse, error)
	UpdateMemoryProfile(ctx context.Context, req UpdateProfileRequest) (MemoryProfileResponse, error)
	MemoryWiki(ctx context.Context, project, slug string) (MemoryWikiResponse, error)
	MemoryEvents(ctx context.Context) (memory.Summary, error)
	MemoryConflicts(ctx context.Context, project string) (MemoryConflictsResponse, error)
	ResolveMemoryConflict(ctx context.Context, req ResolveConflictRequest) (memory.WikiPage, error)
	MemoryDream(ctx context.Context, req DreamRequest) (DreamResponse, error)
	MemoryRules(ctx context.Context) (memory.RulesSnapshot, error)
	ToggleMemoryRule(ctx context.Context, id string, enabled *bool) (memory.RuleItem, error)

	// Cards
	ListCards(ctx context.Context) (CardsListResponse, error)
	OpenCard(ctx context.Context, req OpenCardRequest) (CardSummary, error)
	CloseCard(ctx context.Context, req CloseCardRequest) (CloseCardResponse, error)
	ShowCard(ctx context.Context, req ShowCardRequest) (CardSummary, error)
	ArrangeCards(ctx context.Context, mode string) (ArrangeCardsResponse, error)

	// Addressable Controls & ActionBus (Issue #2)
	ListControls(ctx context.Context, appID string) (ControlsListResponse, error)
	InspectControl(ctx context.Context, controlURI string) (appkit.ControlSnapshot, error)
	InvokeControl(ctx context.Context, req ControlInvokeRequest) (appkit.ActionResult, error)
	PinControl(ctx context.Context, controlURI string) (appkit.ControlSnapshot, error)
	UnpinControl(ctx context.Context, controlURI string) (ControlUnpinResponse, error)
	UndoControl(ctx context.Context, req ControlUndoRequest) (appkit.LedgerEntry, error)

	// Identity, Multi-Bot Roster, Groups & Coordination
	GetIdentity(ctx context.Context) (IdentityResponse, error)
	SetIdentity(ctx context.Context, req SetIdentityRequest) (IdentityResponse, error)
	ListBots(ctx context.Context, includePrivate bool) (BotsListResponse, error)
	CreateBot(ctx context.Context, req BotCreateRequest) (botroster.BotProfile, error)
	UpdateBot(ctx context.Context, req BotUpdateRequest) (botroster.BotProfile, error)
	StopBot(ctx context.Context, id string) (botroster.BotProfile, error)
	DeleteBot(ctx context.Context, id string) (DeleteResponse, error)
	ListGroups(ctx context.Context) (GroupsListResponse, error)
	CreateGroup(ctx context.Context, req GroupCreateRequest) (botroom.GroupProfile, error)
	InviteGroupMember(ctx context.Context, req GroupMemberRequest) (botroom.GroupProfile, error)
	RemoveGroupMember(ctx context.Context, req GroupMemberRequest) (botroom.GroupProfile, error)
	PostGroupMessage(ctx context.Context, req GroupPostRequest) (GroupPostResponse, error)
	CoordStatus(ctx context.Context) (botcoord.StatusSnapshot, error)
	CoordWaits(ctx context.Context, botID string) (CoordWaitsResponse, error)
	CoordResume(ctx context.Context, workID string) (botcoord.WorkRecord, error)
	CoordStop(ctx context.Context, req CoordWorkActionRequest) (DeleteResponse, error)
}

// ---------- Team Server (multi-user `agent-lite serve`) ----------

// ServerRedeemRequest is the body of POST /v2/auth/redeem.
type ServerRedeemRequest struct {
	Code        string `json:"code"`
	DisplayName string `json:"display_name,omitempty"`
	Handle      string `json:"handle,omitempty"`
	DeviceID    string `json:"device_id,omitempty"` // generated by the device; the server makes one when empty
	DeviceName  string `json:"device_name,omitempty"`
	Platform    string `json:"platform,omitempty"`
	AppVersion  string `json:"app_version,omitempty"`
	// Password, when set, becomes the account's password, so that its other
	// devices can sign in with ServerLoginRequest.
	Password       string `json:"password,omitempty"`
	PersonID       string `json:"person_id,omitempty"`
	DevicePubKey   string `json:"device_pubkey,omitempty"`
	DeviceCert     string `json:"device_cert,omitempty"`
	ChallengeNonce string `json:"challenge_nonce,omitempty"`
	ChallengeSig   string `json:"challenge_sig,omitempty"`
}

// ServerLoginRequest is the body of POST /v2/auth/login. The answer is a
// ServerRedeemResponse.
type ServerLoginRequest struct {
	Handle     string `json:"handle"`
	Password   string `json:"password"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
	Platform   string `json:"platform,omitempty"`
	AppVersion string `json:"app_version,omitempty"`
}

// ServerPasswordRequest is the body of POST /v2/auth/password and of
// POST /v1/server/password.
type ServerPasswordRequest struct {
	User    string `json:"user,omitempty"`             // uid or @handle; empty = the caller. Others: admin only
	Current string `json:"current_password,omitempty"` // needed to change one's own password when one is set
	New     string `json:"new_password"`
}

// ServerUserCreateRequest is the body of POST /v2/users and of
// POST /v1/server/users (admin only).
type ServerUserCreateRequest struct {
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name,omitempty"`
	Role        string `json:"role,omitempty"` // "member" (default) | "admin"
	// Password is the initial password. Without one the answer carries a
	// single-use code that signs in the user's first device.
	Password string `json:"password,omitempty"`
}

// ServerUserCreateResponse is the created user.
type ServerUserCreateResponse struct {
	User   ServerUser    `json:"user"`
	Invite *ServerInvite `json:"invite,omitempty"`
}

// ServerRedeemResponse carries the device token. The token is shown once.
type ServerRedeemResponse struct {
	UID            string `json:"uid"`
	PersonID       string `json:"person_id,omitempty"`
	Handle         string `json:"handle"`
	DisplayName    string `json:"display_name"`
	Role           string `json:"role"`
	DeviceID       string `json:"device_id"`
	Token          string `json:"token"`
	ServerID       string `json:"server_id"`
	ServerName     string `json:"server_name"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
}

// ServerWhoAmI is the response of GET /v2/auth/whoami.
type ServerWhoAmI struct {
	UID         string `json:"uid"`
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	DeviceID    string `json:"device_id"`
	ServerID    string `json:"server_id"`
	ServerName  string `json:"server_name"`
	AppVersion  string `json:"app_version"`
	L1Hash      string `json:"l1_hash"`
}

// ServerUser is one row of the user directory (GET /v2/users).
type ServerUser struct {
	UID         string    `json:"uid"`
	Handle      string    `json:"handle"`
	DisplayName string    `json:"display_name"`
	Role        string    `json:"role"`
	Status      string    `json:"status"`
	Online      bool      `json:"online"`
	CreatedAt   time.Time `json:"created_at"`
	// HasPassword is reported to admins, and to each user about themselves.
	HasPassword bool `json:"has_password,omitempty"`
}

// ServerUserPatch is the body of PATCH /v2/users/{uid}. Nil fields are kept.
type ServerUserPatch struct {
	DisplayName *string `json:"display_name,omitempty"`
	Role        *string `json:"role,omitempty"`   // admin only
	Status      *string `json:"status,omitempty"` // admin only: "active" | "disabled"
}

// ServerDevice is one device of a user (GET /v2/devices).
type ServerDevice struct {
	DeviceID   string    `json:"device_id"`
	UID        string    `json:"uid"`
	Handle     string    `json:"handle"`
	Name       string    `json:"name"`
	Platform   string    `json:"platform"`
	AppVersion string    `json:"app_version"`
	CreatedAt  time.Time `json:"created_at"`
	LastSeenAt time.Time `json:"last_seen_at"`
	Revoked    bool      `json:"revoked"`           // no usable token is left
	Current    bool      `json:"current,omitempty"` // the device that asked
}

// ServerInviteRequest is the body of POST /v2/auth/invites and of
// POST /v1/server/invites.
type ServerInviteRequest struct {
	Role        string `json:"role,omitempty"`         // "member" (default) | "admin"
	ProjectID   string `json:"project_id,omitempty"`   // optional: also add to this project
	ProjectRole string `json:"project_role,omitempty"` // "owner" | "editor" | "viewer"
	TTL         string `json:"ttl,omitempty"`          // Go duration, e.g. "72h"
	MaxUses     int    `json:"max_uses,omitempty"`     // default 1
}

// ServerInvite describes an invite. Code is set only in the response that
// creates it: the server keeps a hash.
type ServerInvite struct {
	ID             string    `json:"id"`
	Code           string    `json:"code,omitempty"`
	Kind           string    `json:"kind"` // "bootstrap" | "user" | "device"
	Role           string    `json:"role"`
	UID            string    `json:"uid,omitempty"`
	ProjectID      string    `json:"project_id,omitempty"`
	ProjectRole    string    `json:"project_role,omitempty"`
	CreatedBy      string    `json:"created_by,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	ExpiresAt      time.Time `json:"expires_at"`
	MaxUses        int       `json:"max_uses"`
	Uses           int       `json:"uses"`
	JoinCommand    string    `json:"join_command,omitempty"`
	InviteURL      string    `json:"invite_url,omitempty"`
	CollabWebURL   string    `json:"collab_web_url,omitempty"`
	TLSFingerprint string    `json:"tls_fingerprint,omitempty"`
}

// EndpointProbeResult describes the reachability of one configured server URL
// (primary, backup LAN, or Tailscale).
type EndpointProbeResult struct {
	URL       string `json:"url"`
	Class     string `json:"class,omitempty"` // "loopback" | "lan" | "tailscale" | "public"
	Reachable bool   `json:"reachable"`
	Active    bool   `json:"active,omitempty"`
	LatencyMs int64  `json:"latency_ms,omitempty"`
	Error     string `json:"error,omitempty"`
}

// ServerInfo is the public description of a team server (GET /v2/info).
type ServerInfo struct {
	ServerID       string   `json:"server_id"`
	Name           string   `json:"name"`
	Version        string   `json:"version"`
	LANURLs        []string `json:"lan_urls,omitempty"`
	SecureLANURLs  []string `json:"secure_lan_urls,omitempty"`
	TailscaleURLs  []string `json:"tailscale_urls,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
	ChallengeNonce string   `json:"challenge_nonce,omitempty"`
	LANOnly        bool     `json:"lan_only,omitempty"`
	SandboxDriver   string   `json:"sandbox_driver,omitempty"`
	SandboxActive   bool     `json:"sandbox_active,omitempty"`
	NeedsBootstrap  bool     `json:"needs_bootstrap"`             // no personal admin has joined yet
	HasPasswordAuth bool     `json:"has_password_auth,omitempty"` // at least one active account (@admin or member) has password sign-in ready
}

// ServerStatusResponse is this device's connection to a team server.
type ServerStatusResponse struct {
	Connected         bool                  `json:"connected"`
	URL               string                `json:"url,omitempty"`
	ActiveURL         string                `json:"active_url,omitempty"`
	AlternateURLs     []string              `json:"alternate_urls,omitempty"`
	Endpoints         []EndpointProbeResult `json:"endpoints,omitempty"`
	LocalTailscaleIPs []string              `json:"local_tailscale_ips,omitempty"`
	ServerID          string                `json:"server_id,omitempty"`
	ServerName        string                `json:"server_name,omitempty"`
	UID               string                `json:"uid,omitempty"`
	Handle            string                `json:"handle,omitempty"`
	DisplayName       string                `json:"display_name,omitempty"`
	Role              string                `json:"role,omitempty"`
	DeviceID          string                `json:"device_id,omitempty"`
	// Reachable and Error describe the live check. They are empty when no
	// server is configured.
	Reachable bool   `json:"reachable"`
	Error     string `json:"error,omitempty"`
}

// ServerJoinRequest is the body of POST /v1/server/join. With a Code it
// redeems an invite, and Password becomes the new account's password. Without
// one it signs in to an existing account with Handle and Password.
type ServerJoinRequest struct {
	URL            string   `json:"url"`
	AlternateURLs  []string `json:"alternate_urls,omitempty"`
	TLSFingerprint string   `json:"tls_fingerprint,omitempty"`
	AsPeer         bool     `json:"as_peer,omitempty"`
	Code           string   `json:"code,omitempty"`
	Password       string   `json:"password,omitempty"`
	DisplayName    string   `json:"display_name,omitempty"`
	Handle         string   `json:"handle,omitempty"`
	DeviceName     string   `json:"device_name,omitempty"`
}

// ServerLeaveRequest is the optional body of POST /v1/server/leave.
type ServerLeaveRequest struct {
	DeleteReplicas bool `json:"delete_replicas,omitempty"`
}

// HostServerStartRequest is the optional body of POST /v1/server/host/start.
// Empty fields fall back on the stored host preferences.
type HostServerStartRequest struct {
	Listen          string   `json:"listen,omitempty"`
	DataDir         string   `json:"data_dir,omitempty"`
	Name            string   `json:"name,omitempty"`
	ServerShell     *bool    `json:"server_shell,omitempty"`
	LANOnly         bool     `json:"lan_only,omitempty"`
	AllowedProjects []string `json:"allowed_projects,omitempty"`
	IdleUnload      string   `json:"idle_unload,omitempty"` // Go duration
	// JoinAsAdmin also connects this device to the server it hosts, as its
	// admin, with no bootstrap code typed.
	JoinAsAdmin bool   `json:"join_as_admin,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Handle      string `json:"handle,omitempty"`
}

// HostServerStatusResponse describes the team server this app hosts, if any.
type HostServerStatusResponse struct {
	Supported       bool     `json:"supported"` // false when this process cannot host a server
	Running         bool     `json:"running"`
	Enabled         bool     `json:"enabled"` // stored preference: host at startup
	Listen          string   `json:"listen,omitempty"`
	Addr            string   `json:"addr,omitempty"`
	DataDir         string   `json:"data_dir,omitempty"`
	Name            string   `json:"name,omitempty"`
	ServerID        string   `json:"server_id,omitempty"`
	ServerShell     bool     `json:"server_shell"`
	LANOnly         bool     `json:"lan_only,omitempty"`
	AllowedProjects []string `json:"allowed_projects,omitempty"`
	TLSFingerprint  string   `json:"tls_fingerprint,omitempty"`
	SecureLANURLs   []string `json:"secure_lan_urls,omitempty"`
	IdleUnload    string   `json:"idle_unload,omitempty"`
	LocalURL      string   `json:"local_url,omitempty"`
	LANURLs       []string `json:"lan_urls,omitempty"`
	TailscaleURLs []string `json:"tailscale_urls,omitempty"`
	SandboxDriver string   `json:"sandbox_driver,omitempty"`
	SandboxActive bool     `json:"sandbox_active,omitempty"`
	BootstrapCode string   `json:"bootstrap_code,omitempty"`
	Users         int      `json:"users"`
	Devices       int      `json:"devices"`
	OnlineUsers   int      `json:"online_users"`
	LoadedTenants int      `json:"loaded_tenants"`
	StartedAt     string   `json:"started_at,omitempty"`
}

// TeamHost runs a team server inside this process. internal/serve provides
// the implementation; control only sees this interface, so it never imports
// the server.
type TeamHost interface {
	HostStatus() HostServerStatusResponse
	HostStart(req HostServerStartRequest) (HostServerStatusResponse, error)
	HostStop() (HostServerStatusResponse, error)
	// HostJoinLocal registers this device as the admin of the hosted server.
	HostJoinLocal(displayName, handle, deviceID, deviceName, appVersion string) (ServerRedeemResponse, error)
}

// TeamBackend is the optional team surface of a Backend. NewMux discovers it
// by type assertion, so a Backend that does not implement it keeps working
// and simply has no /v1/server/* routes.
type TeamBackend interface {
	// This device as a client of a team server.
	ServerStatus(ctx context.Context) (ServerStatusResponse, error)
	ServerJoin(ctx context.Context, req ServerJoinRequest) (ServerStatusResponse, error)
	ServerLeave(ctx context.Context, deleteReplicas bool) (ServerStatusResponse, error)
	// Actions on the connected server (admin where the server says so).
	ServerCreateInvite(ctx context.Context, req ServerInviteRequest) (ServerInvite, error)
	ServerListUsers(ctx context.Context) ([]ServerUser, error)
	ServerCreateUser(ctx context.Context, req ServerUserCreateRequest) (ServerUserCreateResponse, error)
	ServerUpdateUser(ctx context.Context, user string, patch ServerUserPatch) (ServerUser, error)
	ServerSetPassword(ctx context.Context, req ServerPasswordRequest) (ServerUser, error)
	ServerListDevices(ctx context.Context) ([]ServerDevice, error)
	ServerRevokeDevice(ctx context.Context, deviceID string) (DeleteResponse, error)
	// The team server this app itself hosts.
	HostServerStatus(ctx context.Context) (HostServerStatusResponse, error)
	HostServerStart(ctx context.Context, req HostServerStartRequest) (HostServerStatusResponse, error)
	HostServerStop(ctx context.Context) (HostServerStatusResponse, error)
	// Team Projects of the connected server on this device.
	ProjectInfo(ctx context.Context, id string) (project.Info, error)
	PublishProject(ctx context.Context, id string) (project.Info, error)
	JoinTeamProject(ctx context.Context, id string) (project.Info, error)
	LeaveTeamProject(ctx context.Context, id string, quit bool) (DeleteResponse, error)
	PinProject(ctx context.Context, id string, pinned bool) (project.Info, error)
	ListProjectMembers(ctx context.Context, id string) ([]project.Member, error)
	SetProjectMember(ctx context.Context, id string, req ProjectMemberRequest) ([]project.Member, error)
	RemoveProjectMember(ctx context.Context, id, uid string) ([]project.Member, error)
	// Snapshots of private threads, shared with a Team Project.
	ListSnapshots(ctx context.Context, projectID string) ([]project.SnapshotMeta, error)
	GetSnapshot(ctx context.Context, projectID, snapshotID string) (project.Snapshot, error)
	ShareSnapshot(ctx context.Context, req ShareSnapshotRequest) (project.SnapshotMeta, error)
	DeleteSnapshot(ctx context.Context, projectID, snapshotID string) (DeleteResponse, error)
	ForkSnapshot(ctx context.Context, req ForkSnapshotRequest) (SessionSummary, error)
	// Changes waiting for an editor or owner.
	ListProposals(ctx context.Context, projectID, status string) ([]project.Proposal, error)
	CreateProposal(ctx context.Context, projectID string, p project.Proposal) (project.Proposal, error)
	DecideProposal(ctx context.Context, projectID, proposalID, decision string) (project.Proposal, error)
	GetProjectWriteMode(ctx context.Context, projectID string) (ProjectWriteMode, error)
	SetProjectWriteMode(ctx context.Context, projectID, mode string) (ProjectWriteMode, error)
	// Shared deliverables.
	ListProjectArtifacts(ctx context.Context, projectID string) ([]project.Artifact, error)
	PublishProjectArtifact(ctx context.Context, req PublishArtifactRequest) (project.Artifact, error)
	// Synced sessions, and this device as the executor of their tools.
	PromoteSession(ctx context.Context, req PromoteSessionRequest) (SessionSummary, error)
	RebindSessionDevice(ctx context.Context, sessionID, deviceID string) (SessionSummary, error)
	DeviceExecutorStatus(ctx context.Context) (DeviceExecutorStatusResponse, error)
	// Automations of a Team Project. They run on the server.
	ListProjectAutomations(ctx context.Context, projectID string) ([]apps.ScheduledTask, error)
	SaveProjectAutomation(ctx context.Context, projectID string, req ProjectAutomationRequest) (apps.ScheduledTask, error)
	DeleteProjectAutomation(ctx context.Context, projectID, id string) (DeleteResponse, error)
}

// ProjectLANShareRequest configures an ad-hoc Client LAN project share.
type ProjectLANShareRequest struct {
	Role string `json:"role,omitempty"` // "editor" | "viewer"
}

// ProjectLANShareResponse describes an active Client LAN project share.
type ProjectLANShareResponse struct {
	Active         bool   `json:"active"`
	ProjectID      string `json:"project_id"`
	HostServerID   string `json:"host_server_id,omitempty"`
	Role           string `json:"role"`
	InviteCode     string `json:"invite_code,omitempty"`
	InviteLink     string `json:"invite_link,omitempty"`
	WebCollabURL   string `json:"web_collab_url,omitempty"`
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
}

// ServerJoinLinkRequest redeems an `agentlite://join?...` LAN or peer invite link.
type ServerJoinLinkRequest struct {
	InviteLink  string `json:"invite_link"`
	DisplayName string `json:"display_name,omitempty"`
	Handle      string `json:"handle,omitempty"`
}

// ServerJoinLinkResponse reports the joined host and any auto-mounted project.
type ServerJoinLinkResponse struct {
	Server    ServerStatusResponse `json:"server"`
	PeerURL   string               `json:"peer_url,omitempty"`
	ServerID  string               `json:"server_id,omitempty"`
	ProjectID string               `json:"project_id,omitempty"`
	AsPeer    bool                 `json:"as_peer"`
}

// LANProjectBackend is the optional Client-to-Client LAN co-creation surface
// implemented by the live GUI Shell bridge.
type LANProjectBackend interface {
	ShareProjectLAN(ctx context.Context, projectID, role string) (ProjectLANShareResponse, error)
	UnshareProjectLAN(ctx context.Context, projectID string) (DeleteResponse, error)
	JoinInviteLink(ctx context.Context, req ServerJoinLinkRequest) (ServerJoinLinkResponse, error)
}
