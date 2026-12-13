# Unified Lite ↔ Chat ↔ Board & `agent-lite` CLI Architecture Contract

> **Status:** Authoritative Design & Interface Contract for parallel implementation (`unify-surfaces-eng`, `unify-l2-l3-eng`, `cli-eng`).  
> **Safety Anchor:** Legacy `app/internal/shell/panel.go` is permanently archived at git tag `archive/pre-unify-panel-v1`.  
> **Module:** `agentlite` (`app/go.mod`, Go 1.27.3, `mygo v1.0.0-beta.2`, pure-Go `pigo` runtime).

---

## 0. Design Pillars & Non-Negotiable Invariants

1. **Preserve Visual Forms, Converge Logic 100%:** Keep **L1 Lite** (`lite.go`), **L2 Chat** (`panel.go`), and **L3 Board / Console** (`console.go`) visual forms intact. Eliminate all duplicate state, draft maps, settings screens, and control wiring underneath them.
2. **Every Board Piece Is Tear-Outable & Dock-Backable — Down to Any Single Setting Item:** Any L3 Board module (`overview`, `inbox`, `files`, `projects`, `project:<id>`, `tasks`, `calendar`, `ideas`, `automations`, `hooks`, `skills`, `resources`, `attention`, `settings:<cat>`) **and any single Setting item** (`setting:<itemID>`) renders through **one canonical renderer** regardless of whether it is mounted inside L3 Board (`HostBoard`) or torn out into a live floating desktop card (`HostFloatingCard`) via `s.openFragment("surface:<id>", ...)`.
3. **Full-Parity Dual-Transport `agent-lite` CLI:** Everything the desktop UI can inspect or mutate is exposed over a user-only Unix domain socket (`<dataDir>/control.sock`, `0600`) in **Live IPC Mode**, and falls back cleanly (or via `--headless` / `AGENT_LITE_DATA=<tmp>`) to **Standalone Headless Mode** running the exact same Go core without GUI windows, emitting clean human text or `--json`.
4. **Zero-Conflict Parallel Implementation:** All 3 engineers own strictly disjoint file sets and avoid editing `shell.go` (using the codebase's idiomatic `sync.Mutex` extension map pattern like `iaExt(s)` / `viewsExt(s)` / `wbExt(s)`).

---

## 1. Composable Tear-Out / Dock-Back Surface Architecture (`unify-surfaces-eng`)

### 1.1 Canonical Surface ID Grammar

Every tear-outable desktop piece has a canonical **Surface ID** (`<surfaceID>`). When torn out onto the desktop as a floating card, its fragment ID inside `s.frags` (`fragments.go` / `cardframe.go` / `cards.go`) is:

```text
FragmentID = "surface:" + <surfaceID>
```

| Pattern | Kind (`SurfaceKind`) | Examples | Target Board View (`s.console.view`) |
| --- | --- | --- | --- |
| `<module>` | `SurfaceKindModule` | `overview`, `chat`, `attention`, `inbox`, `files`, `projects`, `tasks`, `calendar`, `ideas`, `automations`, `hooks`, `skills`, `resources` | Matching `cView*` constant (`cViewOverview`, `cViewInbox`, …) |
| `project:<id>` | `SurfaceKindProject` | `project:alpha`, `project:q4-launch` | `cViewProjectDetail` (`s.console.activeProjectID = <id>`) |
| `settings:<cat>` | `SurfaceKindSettingsCat` | `settings:models`, `settings:appearance`, `settings:shortcuts`, `settings:connectors`, `settings:privacy`, `settings:domains`, `settings:channels`, `settings:team`, `settings:rules` | `cViewSettings` (`viewsExt(s).settingsTab = <cat>`) |
| `setting:<itemID>` | `SurfaceKindSettingItem` | `setting:default-model`, `setting:smart-suggest`, `setting:theme-skin`, `setting:make-room`, `setting:update-alerts`, `setting:floating-ball`, `setting:language`, `setting:api-key`, `setting:developer-mode`, `setting:global-hotkeys`, `setting:morning-brief`, `setting:evening-review`, `setting:mcp-list`, `setting:conn-feishu`, `setting:auto-approve-local`, `setting:perm-screen`, `setting:clip-record`, `setting:a2a-name`, `setting:rules-optional`, `setting:channels-launchd`, `setting:domain-modules`, `setting:mcp-<serverName>` | `cViewSettings` via `s.NavigateToConsoleSetting(cat, itemID, "")` |

#### Canonical Aliases (`NormalizeSurfaceID`)

To keep CLI commands, natural-language chat triggers, and legacy `builtin:setting` params ergonomic, `NormalizeSurfaceID(raw string) string` MUST normalize:

- Strip optional leading `"surface:"` prefix; lowercase & trim.
- `"settings"` → `"settings:models"`.
- `"setting:model"`, `"setting:model-thinking"`, `"setting:thinking"` → `"setting:default-model"`.
- `"setting:theme"`, `"setting:skin"`, `"setting:mode"` → `"setting:theme-skin"`.
- `"setting:ball"`, `"setting:dock-icon"`, `"setting:dock"` → `"setting:floating-ball"`.
- `"setting:lang"` → `"setting:language"`.
- `"setting:api_key"`, `"setting:apikey"`, `"setting:key"` → `"setting:api-key"`.
- `"setting:devmode"`, `"setting:developer_mode"` → `"setting:developer-mode"`.
- `"setting:smart_suggest"` → `"setting:smart-suggest"`.
- `"setting:auto_approve"`, `"setting:auto_approve_local"` → `"setting:auto-approve-local"`.
- `"setting:permissions"`, `"setting:perms"` → `"setting:perm-screen"`.
- `"setting:clip_paused"`, `"setting:clipboard"` → `"setting:clip-record"`.
- `"setting:brief"`, `"setting:today_brief"` → `"setting:morning-brief"`.
- `"setting:review"`, `"setting:today_review"` → `"setting:evening-review"`.
- `"setting:agent_name"`, `"setting:agent-name"` → `"setting:a2a-name"`.
- `"setting:make_room"` → `"setting:make-room"`.
- `"setting:update_alerts"`, `"setting:updates"` → `"setting:update-alerts"`.
- `"setting:login"`, `"setting:launchd"`, `"setting:channels"` → `"setting:channels-launchd"`.

### 1.2 Exact Go Types & Signatures (`app/internal/shell/surfaces.go`)

```go
package shell

type SurfaceHost string

const (
	HostBoard        SurfaceHost = "board"
	HostFloatingCard SurfaceHost = "floating-card"
)

type SurfaceKind string

const (
	SurfaceKindModule      SurfaceKind = "module"
	SurfaceKindProject     SurfaceKind = "project"
	SurfaceKindSettingsCat SurfaceKind = "settings-category"
	SurfaceKindSettingItem SurfaceKind = "setting-item"
)

type SurfaceSpec struct {
	ID          string      `json:"id"`
	Kind        SurfaceKind `json:"kind"`
	Title       string      `json:"title"`
	Subtitle    string      `json:"subtitle,omitempty"`
	Category    string      `json:"category,omitempty"`     // settings tab for setting:*
	BoardView   string      `json:"board_view"`             // cView* constant
	TargetParam string      `json:"target_param,omitempty"` // projectID | settingsTab | settingItemID
	DefaultW    int         `json:"default_w"`
	DefaultH    int         `json:"default_h"`
	Tone        string      `json:"tone,omitempty"`
	Seed        string      `json:"seed,omitempty"`
}

type SurfaceStatus struct {
	ID         string      `json:"id"`
	FragmentID string      `json:"fragment_id"`
	Instance   string      `json:"instance,omitempty"`
	Kind       SurfaceKind `json:"kind"`
	Title      string      `json:"title"`
	TornOut    bool        `json:"torn_out"`
	Stowed     bool        `json:"stowed,omitempty"`
}

// Pure ID helpers
func NormalizeSurfaceID(raw string) string
func SurfaceFragmentID(surfaceID string) string
func ParseSurfaceFragmentID(fragID string) (surfaceID string, ok bool)

// Catalog & Lookup
func (s *Shell) LookupSurface(id string) (SurfaceSpec, bool)
func (s *Shell) SurfaceCatalog() []SurfaceSpec
func (s *Shell) ActiveTornOutSurfaces() []SurfaceStatus
func (s *Shell) IsSurfaceTornOut(id string) bool

// Core Lifecycle (uses existing s.openFragment / s.closeFragment / cardframe.go / cards.go)
func (s *Shell) TearOutSurface(id string) (*fragment, error)
func (s *Shell) DockSurfaceToBoard(id string) error

// Single-source-of-truth Surface Renderer
func (s *Shell) renderSurfaceBody(spec SurfaceSpec, host SurfaceHost, f *fragment)

// JSON bridge helpers (enable zero-conflict parallel compile with control_bridge.go)
func (s *Shell) SurfaceCatalogJSON() []byte
func (s *Shell) ActiveSurfacesJSON() []byte
```

### 1.3 Tear-Out & Dock-Back Flow

```mermaid
flowchart LR
    Board["L3 Board (HostBoard)<br/>Module header / Setting card ↗"] -->|"TearOutSurface(id)"| OpenFrag["s.openFragment('surface:'+id, params, 'user')"]
    OpenFrag --> FloatCard["Floating Card (HostFloatingCard)<br/>cardframe.go + cards.go layout/stack/stow"]
    FloatCard -->|"Live edits mutate same s.settings / s.data / s.mem"| SharedState["Shared Shell State + s.invalidate()"]
    SharedState --> Board
    FloatCard -->|"Header '放回看板 / Dock' button → DockSurfaceToBoard(id)"| CloseFrag["s.closeFragment(f, 'dock')"]
    CloseFrag --> NavBoard["s.ShowConsole('dock') + route to BoardView / Highlight Setting"]
```

- **`TearOutSurface(id string) (*fragment, error)`**:
  1. `spec, ok := s.LookupSurface(id)`. If `!ok`, return descriptive error.
  2. `fragID := SurfaceFragmentID(spec.ID)`.
  3. Open or bring forward via `f := s.openFragment(fragID, map[string]string{"surface": spec.ID}, "user")`.
  4. Card participates automatically in all `cards.go` features: Tidy / Stack / By Group / Free / Stow / Restore / Resize / CardMotion.
  5. Calls `s.invalidate()` so Board updates its "已撕出 / Torn out" pill state.
- **`DockSurfaceToBoard(id string) error`**:
  1. `spec, ok := s.LookupSurface(id)`. If `!ok`, return descriptive error.
  2. If `f := s.frags.byID(SurfaceFragmentID(spec.ID)); f != nil`, call `s.closeFragment(f, "dock")`.
  3. Open Board via `s.ShowConsole("dock")` (or if Board is already visible, focus it).
  4. Route to the exact target inside Board:
     - `SurfaceKindModule`: `s.consoleSwitchView(spec.BoardView)`
     - `SurfaceKindProject`: `s.console.activeProjectID = spec.TargetParam; s.consoleSwitchView(cViewProjectDetail)`
     - `SurfaceKindSettingsCat`: `viewsExt(s).settingsTab = spec.TargetParam; s.consoleSwitchView(cViewSettings)`
     - `SurfaceKindSettingItem`: `s.NavigateToConsoleSetting(spec.Category, spec.TargetParam, "")`

### 1.4 Single-Source-of-Truth Setting Item Renderer (`app/internal/shell/setting_items.go`)

Every item in `consoleSettingCatalog()` MUST be rendered by **ONE function** `s.renderSettingItem(itemID string, host SurfaceHost)`:

```go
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

// Single canonical renderer shared by Board Settings (HostBoard) AND Floating Setting Cards (HostFloatingCard).
func (s *Shell) renderSettingItem(itemID string, host SurfaceHost) bool

// Shared wrapper:
// - HostBoard: renders SurfaceLowest bordered card + highlight ring + top-right "↗ 撕出卡片" button (or "已撕出 · 放回" badge).
// - HostFloatingCard: renders clean borderless card content directly inside cardframe.go (zero double border/header!).
func (s *Shell) renderSettingCardChrome(settingID, key string, host SurfaceHost, body func())

// Unified Settings & Single-Setting card entrypoints (used by setup.go, permissions.go, cardframe.go)
func (s *Shell) renderUnifiedSettingsCard(f *fragment)
func (s *Shell) renderSingleSettingSurface(settingKey string, f *fragment)

// Programmatic Read/Write API (shared by UI, NL router, and CLI / Control Bridge)
func (s *Shell) ListSettingsSnapshot() []SettingItemSnapshot
func (s *Shell) GetSettingSnapshot(id string) (SettingItemSnapshot, bool)
func (s *Shell) SetSettingValue(id string, value any) (SettingItemSnapshot, error)

// JSON bridge helpers
func (s *Shell) SettingsSnapshotJSON() []byte
func (s *Shell) GetSettingJSON(id string) ([]byte, bool)
func (s *Shell) SetSettingAnyJSON(id string, value any) ([]byte, error)
```

#### Complete Canonical Setting Item Catalog (21 static + dynamic `mcp-<name>`)

Add the 3 missing first-class items (`language`, `api-key`, `developer-mode`) to `consoleSettingCatalog()` so **zero** settings remain orphaned in legacy `setup.go`:

1. **Models (`models`):** `default-model`, `api-key`, `smart-suggest`
2. **Appearance (`appearance`):** `theme-skin`, `language`, `make-room`, `floating-ball`, `update-alerts`, `developer-mode`
3. **Shortcuts (`shortcuts`):** `global-hotkeys`, `morning-brief`, `evening-review`
4. **Connectors (`connectors`):** `mcp-list`, `conn-feishu`, plus dynamic `mcp-<serverName>`
5. **Privacy (`privacy`):** `auto-approve-local`, `perm-screen`, `clip-record`
6. **Domains (`domains`):** `domain-modules`
7. **Channels (`channels`):** `channels-launchd`
8. **Team (`team`):** `a2a-name`
9. **Rules (`rules`):** `rules-optional`

#### Default Floating Card Sizes for `surface:*` (`cardframe.go`)

- `setting:<itemID>`:
  - Compact toggles / single selectors (`smart-suggest`, `make-room`, `update-alerts`, `floating-ball`, `language`, `morning-brief`, `evening-review`, `auto-approve-local`, `clip-record`, `developer-mode`, `mcp-*`): `380 × 210` (auto-fits cleanly via `measuredH`)
  - Rich setting cards (`default-model`, `theme-skin`, `api-key`, `global-hotkeys`, `perm-screen`, `a2a-name`, `rules-optional`, `channels-launchd`, `domain-modules`, `mcp-list`, `conn-feishu`): `440 × 360`
- `settings:<cat>`: `520 × 580`
- Board modules (`overview`, `inbox`, `files`, `projects`, `project:<id>`, `tasks`, `calendar`, `ideas`, `automations`, `hooks`, `skills`, `resources`, `attention`): `560 × 580` (with `overview`, `files`, `calendar`, `project:<id>` defaulting to `640 × 600` for comfortable layout).
- **`cardframe.go` Header Integration:** For any fragment where `sid, ok := ParseSurfaceFragmentID(f.id); ok`, `f.headerView(...)` renders a crisp tonal pill button **"放回看板" / "Dock"** (`Key("dock-to-board")`) directly before the `×` close button that invokes `s.DockSurfaceToBoard(sid)`.
- **`cardframe.go` ScrollView Stability:** In `cardShellView`, `surface:*` fragments render directly (like `builtin:settings`) or wrap non-ScrollView content so inner `ui.ScrollView`s preserve scroll position across reactive updates.

---

## 2. Unified Draft & Mode Bus + L2 ↔ L3 Convergence (`unify-l2-l3-eng`)

### 2.1 Unified State & Controllers (`app/internal/shell/unified_state.go`)

Stored via a process-safe `sync.Mutex` extension map `unifiedExt(s *Shell)` (matching `iaExt(s)` / `viewsExt(s)` / `wbExt(s)` so `shell.go` needs **zero edits**).

```go
package shell

// Canonical UI surface modes (backward-compatible with ModeLite / ModePanel / ModeConsole).
const (
	ModeChat  = "chat"  // alias of ModePanel ("panel")
	ModeBoard = "board" // alias of ModeConsole ("console")
)

type SessionDraft struct {
	SessionID           string                  `json:"session_id"`
	Text                string                  `json:"text"`
	AttachedText        string                  `json:"attached_text,omitempty"`
	PendingImages       []agent.ImageAttachment `json:"-"`
	PendingImageCount   int                     `json:"pending_image_count,omitempty"`
	ReplyQuoteText      string                  `json:"reply_quote_text,omitempty"`
	ReplyQuoteFrom      string                  `json:"reply_quote_from,omitempty"`
	ReplyQuoteMsgID     int                     `json:"reply_quote_msg_id,omitempty"`
	SideTaskAnnotations []sideTaskAnnotation    `json:"-"`
	UpdatedAt           time.Time               `json:"updated_at,omitempty"`
}

// --- Mode Bus ---
func NormalizeUIMode(raw string) (string, bool) // "lite" -> "lite", "chat"|"panel" -> "chat", "board"|"console" -> "board"
func (s *Shell) ActiveMode() string             // "lite" | "chat" | "board" | "hidden"
func (s *Shell) SwitchMode(mode, source string) error
func (s *Shell) ZoomUpMode(source string) string   // ⌘E: lite -> chat -> board (board -> chat)
func (s *Shell) ZoomDownMode(source string) string // board -> chat -> lite

// Lite Session Guard: prevents Lite from silently dispatching into a code Workbench.
func (s *Shell) EnsureLiteSafeSession() (switched bool, prevSessionID string)
func (s *Shell) ActiveSessionBadgeLabel() string

// --- Per-Session Unified Draft / Attachment / Quote Bus ---
func (s *Shell) DraftSessionID() string
func (s *Shell) DraftForSession(sessID string) SessionDraft
func (s *Shell) DraftText(sessID string) string
func (s *Shell) SetDraftText(sessID, text string)
func (s *Shell) SetDraftAttached(sessID, attached string)
func (s *Shell) SetDraftReplyQuote(sessID, from, text string, msgID int)
func (s *Shell) ClearDraftReplyQuote(sessID string)
func (s *Shell) ClearDraft(sessID string)
func (s *Shell) SyncDraftSignal(sig *ui.Signal[string])

// --- Unified Settings & Control Actions (zero divergence across L1/L2/L3) ---
func (s *Shell) ApplyThemeSkin(skin string) error
func (s *Shell) ApplyModelThinking(model, thinking string) error
func (s *Shell) ApplyAutoApproveLocal(on bool)
func (s *Shell) RenderUnifiedContextPill(key string, compact bool)
func (s *Shell) RenderUnifiedModelCapsule(anchor string)
```

### 2.2 Signal Continuity Invariants Across L1 Lite, L2 Chat, and L3 Board

1. **Single Source of Truth per Session:** `s.chat.input` (used by `panel.go` and `lite.go`) and `s.console.inputDraft` / `s.console.drafts` (used by `console.go`) BOTH synchronize through `unifiedExt(s).drafts[sessionID]`:
   - `SetDraftText(sessID, text)` updates `drafts[sessID].Text` AND, when `sessID == s.DraftSessionID()`, updates **both** `chat:input` (`&s.chat.input`) and `console:input` (`&s.console.inputDraft`) signals so switching L1 ↔ L2 ↔ L3 never loses a single character.
   - `SyncDraftSignal(sig)` detects session changes (`lastSessID != curSessID`), stashes the outgoing session's live text into `drafts[lastSessID]`, and loads `drafts[curSessID]` into `sig`, `s.chat.input`, `s.console.inputDraft`, and `s.chat.attached` / `s.console.replyQuote*`.
   - Sending a prompt clears the active session's draft across all 3 surfaces simultaneously via `s.ClearDraft(s.DraftSessionID())`.
2. **Unified `SwitchMode(mode, source)` Semantics:**
   - `"lite"`: Calls `s.EnsureLiteSafeSession()` (if active session is `Kind == "workbench"`, switches to `mainSessionID` and shows a non-intrusive hint/toast so Lite never silently sends into a coding workbench; if active session is a `side` chat, Lite renders a compact session badge pill with 1-click **"切回主聊"**). Hides Board & Chat panel cleanly, opens Lite (in headless mode updates `unifiedExt(s).activeMode = ModeLite`, `s.panelOpen = false`, `s.console.open = false`).
   - `"chat"` (or `"panel"`): Hides Board & Lite cleanly, opens L2 Chat panel (`s.showPanel(source)`), preserves exact active session and draft.
   - `"board"` (or `"console"`): Hides L2 Chat panel & Lite cleanly, opens L3 Board (`s.ShowConsole(source)`), preserves exact active session and draft.
   - **`⌘E` Zoom-Up Shortcut:** Bound in `lite.go`, `panel.go`, and `console.go`:
     - In Lite → `s.SwitchMode("chat", "zoom-up")`
     - In Chat → `s.SwitchMode("board", "zoom-up")`
     - In Board → `s.SwitchMode("chat", "zoom-toggle")`

### 2.3 L2 Chat ↔ L3 Board Duplication Removal Map

| Legacy Duplicate | Current Location | Converged Target |
| --- | --- | --- |
| Separate 350-line Settings screen (`builtin:settings`) | `setup.go:settingsView()` | 15-line delegation to `s.renderUnifiedSettingsCard(f)` (`setting_items.go`, same renderer as L3 Board Settings) |
| Separate single-setting switch (`builtin:setting`) | `permissions.go:singleSettingView()` | Delegates to `s.renderSingleSettingSurface(key, f)` (`setting_items.go`, identical to `surface:setting:<id>`) |
| Separate `s.console.drafts` vs `s.chat.input` | `console.go`, `panel.go`, `lite.go` | Unified `SessionDraft` bus in `unified_state.go` |
| Separate Context / Cache-Hit pill formatting | `panel.go` header vs `console.go` chat header | `s.RenderUnifiedContextPill(key, compact)` in `unified_state.go` |
| Separate Model / Thinking switcher buttons | `setup.go`, `permissions.go`, `panel.go`, `console_overview.go` | `s.ApplyModelThinking` + `s.RenderUnifiedModelCapsule` |
| Separate Theme Skin mutation snippets | `setup.go`, `console.go`, `console_views.go` | `s.ApplyThemeSkin(skin)` |
| Separate Mode Switching (`showLite`, `showPanel`, `ShowConsole`, `SwitchToLiteFromConsole`, `setMode`) | `windows.go`, `lite.go`, `panel.go`, `console.go` | `s.SwitchMode(mode, source)` |

---

## 3. Full-Parity `agent-lite` CLI & Control IPC (`cli-eng`)

### 3.1 Dual-Transport Architecture

```mermaid
flowchart TD
    CLI["agent-lite CLI (app/cmd/agent-lite)"] --> Check{"--headless flag<br/>OR socket unreachable?"}
    Check -->|"No (Live IPC — Default)"| Sock["HTTP/1.1 over Unix Domain Socket<br/><dataDir>/control.sock (chmod 0600)"]
    Sock --> Server["internal/control/server.go<br/>(inside Agent Lite.app)"]
    Server --> Bridge["shell/control_bridge.go<br/>runOnUI() → live *shell.Shell"]
    Check -->|"Yes (Standalone Headless)"| Headless["internal/control/headless.go<br/>Same Go core: store, apps, memory, quick, sysmgr, pigo<br/>Zero GUI windows"]
```

- **Socket Path Resolution:**
  1. Explicit `--socket <path>` or `AGENT_LITE_SOCKET`.
  2. Otherwise `filepath.Join(dataDir, "control.sock")` where `dataDir` is `--data <dir>`, `AGENT_LITE_DATA`, or macOS default user data dir (`~/Library/Application Support/Agent Lite`).
- **Socket Security & Lifecycle (`internal/control/server.go`):**
  - Parent directory created with `0o700`.
  - Before `net.Listen("unix", sockPath)`: if `sockPath` already exists, attempt a 150ms dial; if connection succeeds, return an error (`another live control server is already listening`); if `ECONNREFUSED` / stale, `os.Remove(sockPath)` and bind fresh.
  - Immediately `os.Chmod(sockPath, 0o600)` so only the local user can connect.
  - On `Close()` (wired to `mygo.App.OnWillQuit` in `app/main.go`): close listener and unlink `sockPath`.
- **Deadlock-Free UI Marshaling (`shell/control_bridge.go`):**
  ```go
  func (s *Shell) runOnUI(fn func()) {
      if s.panel == nil {
          s.testMu.Lock()
          defer s.testMu.Unlock()
          fn()
          return
      }
      done := make(chan struct{})
      s.panel.Update(func() {
          defer close(done)
          fn()
      })
      <-done
  }
  ```
  *(CRITICAL: Never call `s.onMain` + `<-done` when `s.panel == nil`, because headless shells queue `onMain` into `s.queue` with no event loop pumping it!)*

### 3.2 Canonical HTTP-over-Unix-Socket API Contract (`/v1`)

All responses use `Content-Type: application/json`.

**Success Envelope:**
```json
{ "ok": true, "transport": "live|headless", "data": { ... } }
```

**Error Envelope:**
```json
{ "ok": false, "error": { "code": "not_found|invalid_arg|unsupported_headless|busy|internal", "message": "..." } }
```

| Method & Endpoint | Request Body / Query | Response `data` | Live | Headless |
| --- | --- | --- | --- | --- |
| `GET /v1/status` | — | `{version, pid, data_dir, workspace_dir, socket_path, mode, active_session_id, running, model, thinking, theme, language, torn_out_count, open_cards_count, has_key}` | Yes | Yes (`mode: "headless"`) |
| `POST /v1/mode` | `{"mode":"lite\|chat\|board","source":"cli"}` | `{"mode":"...","previous":"..."}` | Yes | Persists default `Settings.Mode` |
| `GET /v1/surfaces` | — | `{"catalog":[SurfaceSpec...],"torn_out":[SurfaceStatus...]}` | Yes | Catalog only (`torn_out:[]`) |
| `POST /v1/surface/tear-out` | `{"id":"<surfaceID>"}` | `SurfaceStatus` | Yes | `501 unsupported_headless` |
| `POST /v1/surface/dock` | `{"id":"<surfaceID>"}` | `{"id":"...","docked":true,"board_view":"..."}` | Yes | `501 unsupported_headless` |
| `POST /v1/chat/send` | `{"text":"...","session_id":"","wait":true,"timeout_ms":60000,"steer":false}` | `{"session_id":"...","reply":"...","running":false,"elapsed_ms":...}` | Yes | Yes (via `pigo` or `agent.NewFake()` when `AGENT_LITE_FAKE=1`) |
| `POST /v1/compact` | `{"session_id":"","instructions":""}` | `{"session_id":"...","started":true}` | Yes | Yes |
| `GET /v1/sessions` | — | `{"active_id":"...","sessions":[SessionRecord...]}` | Yes | Yes |
| `POST /v1/sessions` | `{"kind":"side\|workbench","title":"...","project":"...","work_dir":"..."}` | `SessionRecord` | Yes | Yes |
| `POST /v1/sessions/switch` | `{"id":"..."}` | `{"active_id":"..."}` | Yes | Yes |
| `DELETE /v1/sessions/{id}` | — | `{"deleted":true,"id":"..."}` | Yes | Yes |
| `GET /v1/sessions/{id}/messages` | `?limit=50` | `{"session_id":"...","messages":[...]}` | Yes | Yes |
| `GET /v1/settings` | — | `{"settings":Settings,"items":[SettingItemSnapshot...]}` | Yes | Yes |
| `GET /v1/settings/{id}` | — | `SettingItemSnapshot` | Yes | Yes |
| `POST /v1/settings/{id}` | `{"value": <any>}` | `SettingItemSnapshot` | Yes | Yes |
| `GET /v1/projects` | — | `{"projects":[ProjectMeta...],"mounted":[...]}` | Yes | Yes |
| `POST /v1/projects` | `{"name":"...","summary":"...","work_dir":"...","isolated":false}` | `ProjectMeta` | Yes | Yes |
| `POST /v1/projects/{id}/mount` | `{"session_id":""}` | `{"session_id":"...","mounted":[...]}` | Yes | Yes |
| `POST /v1/projects/{id}/unmount` | `{"session_id":""}` | `{"session_id":"...","mounted":[...]}` | Yes | Yes |
| `GET/POST/DELETE /v1/apps/todos` | `?filter=today\|open\|done\|all` / `{title,due,priority,project}` / `/{id}` or `POST /v1/apps/todos/{id}/toggle` | Todo list / item | Yes | Yes |
| `GET/POST/DELETE /v1/apps/notes` | `?q=...` / `{title,body,tags}` / `/{id}` | Note list / item | Yes | Yes |
| `GET/POST/DELETE /v1/apps/reminders` | `?all=1` / `{text,at}` / `/{id}` | Reminder list / item | Yes | Yes |
| `GET/POST/DELETE /v1/apps/timers` | `{label,seconds}` / `/{id}` | Timer list / item | Yes | Yes |
| `GET/POST/DELETE /v1/apps/schedules` | `{name,cron,prompt}` / `/{id}` | Schedule list / item | Yes | Yes |
| `GET/POST /v1/apps/inbox` | `/{id}/resolve` | Inbox items | Yes | Yes |
| `GET/POST /v1/apps/ideas` | `{action:"scan"}` / `/{id}/dismiss` | Ideas list | Yes | Yes |
| `GET/POST /v1/apps/artifacts` | `?kind=cards\|files` | Artifacts list | Yes | Yes |
| `POST /v1/apps/quick` | `{"query":"100 USD to CNY"}` | `quick.Answer` | Yes | Yes |
| `GET/POST /v1/skills` | `POST /v1/skills/{name}/toggle` `{"enabled":bool}` | Skills list | Yes | Yes |
| `GET/POST /v1/mcp` | `POST /v1/mcp/{name}/toggle` | MCP servers list | Yes | Yes |
| `GET /v1/memory/search` | `?q=...&limit=10` | Memory search hits | Yes | Yes |
| `GET/POST /v1/memory/rules` | `POST /v1/memory/rules/{id}/toggle` | Rules snapshot | Yes | Yes |
| `GET /v1/cards` | — | `{"cards":[CardSummary...],"arrange":"tidy\|..."}` | Yes | `{"cards":[]}` |
| `POST /v1/cards/open` | `{"id":"todo:list","params":{}}` | `CardSummary` | Yes | `501 unsupported_headless` |
| `POST /v1/cards/close` | `{"id":"...","all":false}` | `{"closed":N}` | Yes | `501 unsupported_headless` |
| `POST /v1/cards/arrange` | `{"mode":"tidy\|stack\|group\|free"}` | `{"arrange":"..."}` | Yes | Updates `Settings.Arrange` |

### 3.3 `agent-lite` CLI Command Tree (`app/cmd/agent-lite/`)

Global flags (accepted before or after subcommands):
- `--json` — Emit raw machine-readable JSON (`data` or full envelope on error) to stdout.
- `--headless` — Force Standalone Headless Mode (skip Unix socket probe).
- `--socket <path>` — Override Unix control socket path.
- `--data <dir>` — Override data dir (also honors `AGENT_LITE_DATA`).
- `--session <id>` — Target session ID (defaults to active session / `main`).

```text
agent-lite
├── status
├── mode [lite|chat|board]
├── surface
│   ├── list
│   ├── tear-out <surface-id>       # e.g. overview, inbox, project:alpha, settings:privacy, setting:auto-approve-local
│   └── dock <surface-id>
├── chat
│   ├── send [--no-wait] [--steer] [--timeout 60s] <message>
│   └── history [--limit 30]
├── compact [instructions]
├── session
│   ├── list
│   ├── new [--kind side|workbench] [--project <id>] [--dir <path>] <title>
│   ├── switch <id>
│   └── delete <id>
├── setting
│   ├── list
│   ├── get <setting-id>
│   └── set <setting-id> <value>
├── project
│   ├── list
│   ├── create [--dir <path>] [--isolated] <name>
│   ├── mount <project-id>
│   └── unmount <project-id>
├── todo      {list [--filter today|open|done|all] | add [--due ...] [--priority ...] <title> | toggle <id> | rm <id>}
├── note      {list [--q ...] | add [--title ...] <body> | rm <id>}
├── reminder  {list | add --at <rfc3339|10m> <text> | rm <id>}
├── timer     {list | start [--label ...] <duration> | stop <id>}
├── schedule  {list | add --cron <expr> --name <name> <prompt> | rm <id>}
├── inbox     {list | resolve <id>}
├── artifact  {list [--kind cards|files]}
├── skill     {list | enable <name> | disable <name>}
├── memory    {search <query> | rules}
├── card      {list | open <frag-id> | close [<frag-id>|--all] | arrange <tidy|stack|group|free>}
└── quick     <expr>
```

---

## 4. Strict Disjoint File Ownership Split (Zero Conflicts!)

Each engineer works ONLY on their assigned files below. **Nobody touches `shell.go`.**

| Engineer | Owned New Files | Owned Edited Files | Zero-Conflict Isolation Rule |
| --- | --- | --- | --- |
| **`unify-surfaces-eng`** | `app/internal/shell/surfaces.go`<br/>`app/internal/shell/setting_items.go`<br/>`app/internal/shell/surfaces_test.go` | `app/internal/shell/console_settings_ia.go`<br/>`app/internal/shell/console_views.go`<br/>`app/internal/shell/console_overview.go`<br/>`app/internal/shell/cardframe.go`<br/>`app/internal/shell/fragments.go`<br/>`app/internal/shell/setup.go`<br/>`app/internal/shell/permissions.go` | Only depends on existing `*Shell` methods (`openFragment`, `closeFragment`, `ShowConsole`, `consoleSwitchView`, `NavigateToConsoleSetting`, `applyDefaultModelThinking`, `setLanguage`, `setBall`). Compiles & passes tests 100% standalone. |
| **`unify-l2-l3-eng`** | `app/internal/shell/unified_state.go`<br/>`app/internal/shell/unified_state_test.go` | `app/internal/shell/panel.go`<br/>`app/internal/shell/lite.go`<br/>`app/internal/shell/console.go`<br/>`app/internal/shell/windows.go` | Uses `unifiedExt(s)` extension map (zero edits to `shell.go`). Calls only existing `*Shell` methods + new `unified_state.go` methods. Compiles & passes tests 100% standalone. |
| **`cli-eng`** | `app/internal/control/protocol.go`<br/>`app/internal/control/server.go`<br/>`app/internal/control/client.go`<br/>`app/internal/control/headless.go`<br/>`app/internal/control/server_test.go`<br/>`app/internal/shell/control_bridge.go`<br/>`app/cmd/agent-lite/main.go`<br/>`app/cmd/agent-lite/cmd_*.go`<br/>`app/cmd/agent-lite/cli_test.go` | `app/main.go` (~15 lines in `start()` to host `control.Server` + `OnWillQuit` cleanup) | In `control_bridge.go`, accesses `unify-surfaces-eng` and `unify-l2-l3-eng` capabilities via primitive/JSON interface type assertions (`any(s).(interface{ ... })`) with clean fallbacks, so `cli-eng` compiles & passes ALL tests standalone before merge AND automatically binds full live parity immediately on merge! |

### Cross-Boundary Interface Assertions Used by `control_bridge.go`

To guarantee `cli-eng` compiles in isolation AND activates 100% live parity on merge with zero merge-time glue edits, `unify-surfaces-eng` and `unify-l2-l3-eng` MUST match these exact method signatures on `*Shell`:

```go
// Implemented by unify-surfaces-eng (surfaces.go & setting_items.go):
type liveSurfaceController interface {
	TearOutSurface(id string) (*fragment, error)
	DockSurfaceToBoard(id string) error
	SurfaceCatalogJSON() []byte
	ActiveSurfacesJSON() []byte
	SettingsSnapshotJSON() []byte
	GetSettingJSON(id string) ([]byte, bool)
	SetSettingAnyJSON(id string, value any) ([]byte, error)
}

// Implemented by unify-l2-l3-eng (unified_state.go):
type liveModeController interface {
	ActiveMode() string
	SwitchMode(mode, source string) error
	DraftText(sessID string) string
	SetDraftText(sessID, text string)
}
```

---

## 5. Verification Acceptance Criteria

1. **Surfaces (`go test ./internal/shell -run TestSurface`):**
   - Tearing out every Board module (`overview`, `inbox`, `files`, `projects`, `project:<id>`, `tasks`, `calendar`, `ideas`, `automations`, `hooks`, `skills`, `resources`, `settings:<cat>`) opens `surface:<id>` via `openFragment`, renders non-empty UI via `ui.Tester`, and `DockSurfaceToBoard(id)` closes the floating card and routes Board to the exact target.
   - Tearing out **every** catalog setting item (`setting:default-model`, `setting:auto-approve-local`, `setting:theme-skin`, `setting:floating-ball`, `setting:language`, `setting:clip-record`, etc.) renders the exact same interactive control via `renderSettingItem(id, HostFloatingCard)` as Board Settings (`HostBoard`), mutates shared `s.settings` live, and docks cleanly back to Board with that exact setting highlighted.
   - Legacy `builtin:settings` and `builtin:setting` render via the unified renderers (zero duplicated settings logic).
2. **L2 ↔ L3 Convergence (`go test ./internal/shell -run TestUnified`):**
   - Typing a draft in Lite → `ZoomUpMode` (`⌘E`) → Chat → `ZoomUpMode` (`⌘E`) → Board preserves exact draft text, attachment, and active session.
   - Switching sessions isolates drafts per session and restores them cleanly across all 3 modes.
   - Entering Lite while a `workbench` session was active triggers `EnsureLiteSafeSession()` so Lite never silently sends into a code workbench.
   - All existing `shell` tests pass (`go test ./internal/shell/...`).
3. **CLI & Control IPC (`go test ./internal/control/... ./cmd/agent-lite/...`):**
   - Live IPC mode: Unix socket binds with `0600`, serves all `/v1/*` endpoints, exercises `status`, `mode`, `surface tear-out`, `surface dock`, `setting get/set`, `todo/note/reminder/timer/schedule/inbox/project/session/chat/compact`, and cleans up socket on `Close()`.
   - Standalone Headless mode (`AGENT_LITE_DATA=<tmp>` + `--headless` + `--json`): runs cleanly with zero GUI windows, persists todos/notes/settings/projects/sessions, and executes `chat send` under `AGENT_LITE_FAKE=1`.
   - Full build succeeds: `cd app && go build . && go build ./cmd/agent-lite`.
