package shell

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
)

const (
	mainSessionID          = "main"
	sweetSpotCompactTokens = 96_000
	autoCompactCooldown    = 15 * time.Minute
)

// effectiveCompactionBudget scales the proactive context compaction budget to
// the active model's ContextWindow (~80% of window for >=200k/1M models, 96k
// for 128k or unknown models) so 1M-window models never prematurely compact at
// 96k and destroy warm KV-Cache prefixes.
func effectiveCompactionBudget(contextWindow int) int {
	switch {
	case contextWindow <= 0 || contextWindow <= 131_072:
		return sweetSpotCompactTokens
	case contextWindow >= 900_000:
		return 800_000
	default:
		b := ((contextWindow * 80) / 100 / 1000) * 1000
		return max(sweetSpotCompactTokens, b)
	}
}

// SessionRecord tracks one conversation thread inside Agent Lite's single
// personal workspace: one permanent Main Chat ("main") plus zero or more
// isolated, disposable Side Chats ("side-*").
type SessionRecord struct {
	ID                string    `json:"id"`
	Kind              string    `json:"kind"` // "main" | "side" | "workbench" | "bot" | "bot_group"
	BotID             string    `json:"bot_id,omitempty"`
	GroupID           string    `json:"group_id,omitempty"`
	Title             string    `json:"title"`
	Project           string    `json:"project,omitempty"`          // legacy single bound slug (synced with MountedProjects)
	MountedProjects   []string  `json:"mounted_projects,omitempty"` // dynamically mounted top-level Project directories
	SessionFile       string    `json:"session_file,omitempty"`
	Preview           string    `json:"preview,omitempty"`
	MsgCount          int       `json:"msg_count"`
	Promoted          bool      `json:"promoted,omitempty"`
	Unread            bool      `json:"unread,omitempty"`
	ParentID          string    `json:"parent_id,omitempty"`
	RelationKind      string    `json:"relation_kind,omitempty"` // "" | "side_task" | "fork" | "delegated"
	CallbackMode      string    `json:"callback_mode,omitempty"` // "" | "supervise" | "none"
	ForkedFromEntryID string    `json:"forked_from_entry_id,omitempty"`
	ForkedFromTitle   string    `json:"forked_from_title,omitempty"`
	WorkDir           string    `json:"work_dir,omitempty"`
	WorktreePath      string    `json:"worktree_path,omitempty"`
	WorktreeBranch    string    `json:"worktree_branch,omitempty"`
	Model             string    `json:"model,omitempty"`
	Thinking          string    `json:"thinking,omitempty"`
	PermissionMode    string    `json:"permission_mode,omitempty"` // "ask" | "auto-safe" | "full"
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`

	// Additive fields of the multi-user / project layout work. All are
	// omitempty: a record written by v0.10.1 loads unchanged and a record that
	// never sets them serializes exactly as before.
	Home        string `json:"home,omitempty"`         // "" (Local Only) | "server" (synced)
	SyncMode    string `json:"sync_mode,omitempty"`    // of a synced session: "server" | "device"
	ServerID    string `json:"server_id,omitempty"`    // the thread's ID on its home server
	BoundDevice string `json:"bound_device,omitempty"` // device a server-home thread runs its tools on
	// AnchorProject is the project the thread was created for. With
	// PromptLayout "p2" or "p2v" its system prompt is canonical L1 + the frozen
	// L2 block of revision PrefixRev. PromptLayout "" is the v1 layout.
	AnchorProject string `json:"anchor_project,omitempty"`
	PromptLayout  string `json:"prompt_layout,omitempty"`
	PrefixRev     string `json:"prefix_rev,omitempty"`
	ForkedFrom    string `json:"forked_from,omitempty"` // snapshot or thread this one was forked from

	// Child fork KV-Cache & Readex card routing metadata (all omitempty).
	RuntimeProfile    string `json:"runtime_profile,omitempty"`     // "" (use Kind) | "main" | "workbench" | "bot" | "side"
	SideSurface       string `json:"side_surface,omitempty"`        // "" (BTW drawer) | "readex" (Readex floating follow-up card)
	ReadexWorkspaceID string `json:"readex_workspace_id,omitempty"` // owning Readex workspace ID when SideSurface == "readex"
}

// IsMainBot reports whether r is the amphibious Main Agent ("main" / Chief).
func (r *SessionRecord) IsMainBot() bool {
	if r == nil {
		return false
	}
	return r.ID == mainSessionID || r.Kind == "main" || r.BotID == mainSessionID
}

type sessionsDisk struct {
	ActiveID string          `json:"active_id"`
	Sessions []SessionRecord `json:"sessions"`
}

type cachedChatState struct {
	msgs                []*message
	chips               []capability.Chip
	sessionLang         string
	scopeSent           bool
	running             bool
	tool                string
	mountedSig          string
	worktreeSig         string
	pendingImages       []agent.ImageAttachment
	pendingFiles        []string
	queuedCount         int
	sideTaskAnnotations []sideTaskAnnotation
	composerComments    []ComposerComment
}

type queuedPrompt struct {
	comments []ComposerComment
	sessID   string
	text     string
	wbPrefix string
	origin   string
	imgs     []agent.ImageAttachment
	files    []string
}

type appliedModelPair struct {
	model    string
	thinking string
}

type sessionsState struct {
	activeID    string
	records     []SessionRecord
	cache       map[string]*cachedChatState
	scopeSent   bool   // whether [chat_scope: ...] has been sent in the active session
	mountedSig  string // signature of mounted projects sent to active session (triggers tail refresh on change)
	worktreeSig string // signature of worktree/work_dir sent to active session (triggers tail refresh on change)
	restoring   bool   // true while RestoreMainSession is hydrating persisted JSONL history

	// Per-session compaction state keyed by normalized sessionID so compacting
	// Main Chat never blocks or leaks [active_events_l0] into Workbenches or Side Chats.
	compactingBySess      map[string]bool
	postCompactionBySess  map[string]bool
	lastCompactAtBySess   map[string]time.Time
	compactionQueues      map[string][]queuedPrompt
	compactFlushGenBySess map[string]uint64
	compactStartToasted   map[string]bool
	compactEndToasted     map[string]bool
	interruptedBySess     map[string]agent.InterruptedTurn

	// Per-backend applied (model, thinking) tracking to skip no-op SetModel calls
	// and prevent duplicate model_change/thinking_level_change JSONL entries.
	appliedModelMu sync.Mutex
	appliedModel   map[agent.Backend]appliedModelPair

	// Active-session mirror fields kept synchronized for backward compatibility
	// with callers/tests outside sessions.go (e.g. proactive.go).
	postCompaction  bool
	compacting      bool
	lastCompactAt   time.Time
	compactionQueue []queuedPrompt
	compactFlushGen uint64

	// Side chat deletion confirmation (main thread only): deleteArmed holds
	// when a risky worktree session's delete button was armed; deleteChecking
	// marks sessions whose worktree risk check is in flight.
	deleteArmed    map[string]time.Time
	deleteChecking map[string]bool

	// Missing-worktree notices already shown (any goroutine; guarded).
	missingWTMu      sync.Mutex
	missingWTNoticed map[string]bool

	// loadErr is set when sessions.json existed but could not be read or
	// parsed (PM-475). While set, saveSessions refuses to overwrite the file
	// with the near-empty in-memory list; loadBackup is the copy made aside.
	loadErr    error
	loadBackup string
}

func (s *Shell) initSessions() {
	s.sess.cache = map[string]*cachedChatState{}
	now := s.data.Now()
	if s.dir != nil {
		s.loadSessionsDisk(now)
	}
	mainIdx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == mainSessionID })
	if mainIdx < 0 {
		s.sess.records = append([]SessionRecord{{
			ID:        mainSessionID,
			Kind:      "main",
			Title:     s.tr("主工作区", "Main Workspace"),
			CreatedAt: now,
			UpdatedAt: now,
		}}, s.sess.records...)
	} else if mainIdx > 0 {
		mainRec := s.sess.records[mainIdx]
		s.sess.records = append([]SessionRecord{mainRec}, append(s.sess.records[:mainIdx], s.sess.records[mainIdx+1:]...)...)
	}
	s.sess.activeID = mainSessionID
}

// loadSessionsDisk reads sessions.json into s.sess.records. store.Dir.Load
// already treats a missing file (fs.ErrNotExist) as empty; any other read or
// JSON error means the file holds the user's sessions in a form we cannot
// read, so it is copied aside and saving stays blocked (see saveSessions)
// until a later load succeeds or resetSessionsLoadGuard is called.
func (s *Shell) loadSessionsDisk(now time.Time) {
	var disk sessionsDisk
	err := s.dir.Load("sessions.json", &disk)
	if err == nil {
		s.sess.records = disk.Sessions
		s.sess.loadErr, s.sess.loadBackup = nil, ""
		return
	}
	s.sess.loadErr = err
	backup, berr := backupCorruptSessionsFile(s.dir.Path(), now)
	if berr != nil {
		log.Printf("sessions: sessions.json unreadable (%v); backup copy failed: %v; saving is blocked to keep the original", err, berr)
		s.toast(s.tr("会话列表 sessions.json 读取失败，已停止写入以保护原文件", "sessions.json could not be read; saving is paused to protect the original file"))
		return
	}
	s.sess.loadBackup = backup
	log.Printf("sessions: sessions.json unreadable (%v); copied to %s; saving is blocked until it loads or is reset", err, backup)
	s.toast(fmt.Sprintf(s.tr("会话列表 sessions.json 读取失败，已备份到 %s，并停止写入以保护原文件", "sessions.json could not be read; backed up to %s and saving is paused to protect it"), filepath.Base(backup)))
}

// resetSessionsLoadGuard lets saves overwrite sessions.json again after a
// failed load (explicit user reset; the original stays in the .corrupt copy).
func (s *Shell) resetSessionsLoadGuard() {
	s.sess.loadErr, s.sess.loadBackup = nil, ""
}

func (s *Shell) saveSessions() {
	if s.dir == nil {
		return
	}
	if s.sess.loadErr != nil {
		log.Printf("sessions: not saving sessions.json: the existing file failed to load (%v)", s.sess.loadErr)
		return
	}
	if err := s.dir.Save("sessions.json", sessionsDisk{
		ActiveID: s.sess.activeID,
		Sessions: s.sess.records,
	}); err != nil {
		log.Printf("sessions: save sessions.json: %v", err)
	}
}

func (s *Shell) isMainSession() bool {
	return s.sess.activeID == "" || s.sess.activeID == mainSessionID
}

func (s *Shell) activeSession() *SessionRecord {
	id := s.sess.activeID
	if id == "" {
		id = mainSessionID
	}
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			return &s.sess.records[i]
		}
	}
	return nil
}

func (s *Shell) mainSession() *SessionRecord {
	for i := range s.sess.records {
		if s.sess.records[i].ID == mainSessionID {
			return &s.sess.records[i]
		}
	}
	return nil
}

func (s *Shell) sessionByID(id string) *SessionRecord {
	if id == "" {
		id = mainSessionID
	}
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			return &s.sess.records[i]
		}
	}
	return nil
}

// ActiveWorkDir returns the effective working directory for rec:
// 1) rec.WorktreePath if set and exists on disk,
// 2) rec.WorkDir if set and exists on disk,
// 3) persisted workbench custom directory (bizWorkbenchDir) if set and exists,
// 4) the session's isolated directory (<workspace>/sessions/<id>/),
// 5) s.mem.Root() fallback if SessionDir cannot be created.
//
// Fail closed: when rec.WorktreePath is set but missing on disk, steps 2, 3
// and 5 are skipped. WorkDir is usually the very checkout the worktree was
// isolating from, so falling back to it would run the session's tools in the
// main repository. The session gets only its own sessions/<id> directory (or
// "" if that cannot be created) and the user is told the worktree is gone.
func (s *Shell) ActiveWorkDir(rec *SessionRecord) string {
	sessID := mainSessionID
	if rec != nil {
		if id := strings.TrimSpace(rec.ID); id != "" {
			sessID = id
		}
		if wt := strings.TrimSpace(rec.WorktreePath); wt != "" {
			if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
				return wt
			}
			if s != nil {
				s.noteMissingWorktree(sessID, wt)
				if s.mem != nil {
					if sd, err := s.mem.SessionDir(sessID); err == nil && strings.TrimSpace(sd) != "" {
						return sd
					}
				}
			}
			return ""
		}
		if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
			if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
				return wd
			}
		}
		if s != nil {
			if custom := strings.TrimSpace(s.bizWorkbenchDir(sessID)); custom != "" {
				if fi, err := os.Stat(custom); err == nil && fi.IsDir() {
					return custom
				}
			}
		}
	}
	if s != nil && s.mem != nil {
		if sd, err := s.mem.SessionDir(sessID); err == nil && strings.TrimSpace(sd) != "" {
			return sd
		}
		if strings.TrimSpace(s.mem.Root()) != "" {
			return s.mem.Root()
		}
	}
	return ""
}

// ActiveWorkDirForSession returns the effective working directory for sessionID.
func (s *Shell) ActiveWorkDirForSession(sessionID string) string {
	if s == nil {
		return ""
	}
	id := strings.TrimSpace(sessionID)
	if id == "" {
		id = mainSessionID
	}
	if rec := s.sessionByID(id); rec != nil {
		return s.ActiveWorkDir(rec)
	}
	if custom := strings.TrimSpace(s.bizWorkbenchDir(id)); custom != "" {
		if fi, err := os.Stat(custom); err == nil && fi.IsDir() {
			return custom
		}
	}
	if s.botSvc != nil && s.botSvc.Roster != nil {
		if botID, _ := s.ResolveSessionBotCaller(id); botID != "" && botID != "main" {
			if bp, ok := s.botSvc.Roster.Get(botID, true); ok && strings.TrimSpace(bp.WorkDir) != "" {
				if fi, err := os.Stat(strings.TrimSpace(bp.WorkDir)); err == nil && fi.IsDir() {
					return strings.TrimSpace(bp.WorkDir)
				}
			}
		}
	}
	if s.mem != nil {
		if sd, err := s.mem.SessionDir(id); err == nil && strings.TrimSpace(sd) != "" {
			return sd
		}
		if strings.TrimSpace(s.mem.Root()) != "" {
			return s.mem.Root()
		}
	}
	return ""
}

// explicitBoundWorkDir returns the user-explicitly-bound directory for rec
// (WorktreePath / WorkDir / bizWorkbenchDir), or "" when the session simply
// uses its default isolated session_dir.
func (s *Shell) explicitBoundWorkDir(rec *SessionRecord) string {
	if rec == nil {
		return ""
	}
	if wt := strings.TrimSpace(rec.WorktreePath); wt != "" {
		if fi, err := os.Stat(wt); err == nil && fi.IsDir() {
			return wt
		}
		// Missing worktree: fail closed, never hand out the main checkout
		// (rec.WorkDir) in its place. See ActiveWorkDir.
		return ""
	}
	if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
		if fi, err := os.Stat(wd); err == nil && fi.IsDir() {
			return wd
		}
	}
	if s != nil {
		if custom := strings.TrimSpace(s.bizWorkbenchDir(rec.ID)); custom != "" {
			if fi, err := os.Stat(custom); err == nil && fi.IsDir() {
				return custom
			}
		}
	}
	return ""
}

// EffectiveSessionModelThinking resolves the model and thinking level for
// sessionID: session override -> global settings -> ("deepseek-v4-flash", "low").
func (s *Shell) EffectiveSessionModelThinking(sessionID string) (model, thinking string) {
	return s.wbEffectiveModelThinking(s.sessionByID(sessionID))
}

// ResolveUserEntryIDForTurn finds the exact pi-go user entry ID for a 1-based
// user turn number (preferring the recorded message.entryID, falling back to
// positional turn-index lookup in SessionMessages rather than substring matching).
func (s *Shell) ResolveUserEntryIDForTurn(sessionID string, turnNum int, fallbackMsgID int) string {
	if s == nil {
		return ""
	}
	if sessionID == "" {
		sessionID = s.sess.activeID
		if sessionID == "" {
			sessionID = mainSessionID
		}
	}
	var msgs []*message
	if sessionID == s.sess.activeID || (s.sess.activeID == "" && sessionID == mainSessionID) {
		msgs = s.chat.msgs
	} else if st := s.sess.cache[sessionID]; st != nil {
		msgs = st.msgs
	}
	if fallbackMsgID > 0 {
		for _, m := range msgs {
			if m != nil && m.id == fallbackMsgID && strings.TrimSpace(m.entryID) != "" {
				return strings.TrimSpace(m.entryID)
			}
		}
	}
	if turnNum > 0 {
		seen := 0
		for _, m := range msgs {
			if m != nil && m.role == roleUser {
				seen++
				if seen == turnNum && strings.TrimSpace(m.entryID) != "" {
					return strings.TrimSpace(m.entryID)
				}
			}
		}
	}
	b := s.backendForSession(sessionID)
	sc, ok := b.(agent.SessionController)
	if !ok || sc == nil {
		return ""
	}
	sm := sc.SessionMessages()
	var userEntries []string
	for _, m := range sm {
		if m.Role == "user" && strings.TrimSpace(m.EntryID) != "" {
			userEntries = append(userEntries, strings.TrimSpace(m.EntryID))
		}
	}
	if turnNum > 0 && turnNum <= len(userEntries) {
		return userEntries[turnNum-1]
	}
	return ""
}

func (s *Shell) sideSessions() []SessionRecord {
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.RelationKind != "side_task" {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b SessionRecord) int {
		if a.UpdatedAt.After(b.UpdatedAt) {
			return -1
		}
		if b.UpdatedAt.After(a.UpdatedAt) {
			return 1
		}
		return strings.Compare(b.ID, a.ID)
	})
	return out
}

func normalizeSessID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return mainSessionID
	}
	return id
}

func (s *Shell) activeSessID() string {
	if s == nil {
		return mainSessionID
	}
	return normalizeSessID(s.sess.activeID)
}

func (s *Shell) ensureCompactionMaps() {
	if s.sess.compactingBySess == nil {
		s.sess.compactingBySess = map[string]bool{}
	}
	if s.sess.postCompactionBySess == nil {
		s.sess.postCompactionBySess = map[string]bool{}
	}
	if s.sess.lastCompactAtBySess == nil {
		s.sess.lastCompactAtBySess = map[string]time.Time{}
	}
	if s.sess.compactionQueues == nil {
		s.sess.compactionQueues = map[string][]queuedPrompt{}
	}
	if s.sess.compactFlushGenBySess == nil {
		s.sess.compactFlushGenBySess = map[string]uint64{}
	}
	if s.sess.compactStartToasted == nil {
		s.sess.compactStartToasted = map[string]bool{}
	}
	if s.sess.compactEndToasted == nil {
		s.sess.compactEndToasted = map[string]bool{}
	}
}

func (s *Shell) syncLegacyCompactionMirror() {
	s.ensureCompactionMaps()
	activeID := s.activeSessID()
	s.sess.compacting = s.sess.compactingBySess[activeID]
	s.sess.postCompaction = s.sess.postCompactionBySess[activeID]
	s.sess.lastCompactAt = s.sess.lastCompactAtBySess[activeID]
	s.sess.compactionQueue = s.sess.compactionQueues[activeID]
}

func (s *Shell) isSessionCompacting(sessID string) bool {
	sessID = normalizeSessID(sessID)
	if s.sess.compactingBySess != nil && s.sess.compactingBySess[sessID] {
		return true
	}
	// Support legacy direct writes to s.sess.compacting on the active session.
	if sessID == s.activeSessID() && s.sess.compacting {
		s.ensureCompactionMaps()
		s.sess.compactingBySess[sessID] = true
		return true
	}
	return false
}

func (s *Shell) setSessionCompacting(sessID string, v bool) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	if v {
		s.sess.compactingBySess[sessID] = true
	} else {
		delete(s.sess.compactingBySess, sessID)
	}
	s.syncLegacyCompactionMirror()
}

func (s *Shell) isSessionPostCompaction(sessID string) bool {
	sessID = normalizeSessID(sessID)
	if s.sess.postCompactionBySess != nil && s.sess.postCompactionBySess[sessID] {
		return true
	}
	if sessID == s.activeSessID() && s.sess.postCompaction {
		return true
	}
	return false
}

func (s *Shell) setSessionPostCompaction(sessID string, v bool) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	if v {
		s.sess.postCompactionBySess[sessID] = true
	} else {
		delete(s.sess.postCompactionBySess, sessID)
	}
	s.syncLegacyCompactionMirror()
}

func (s *Shell) sessionLastCompactAt(sessID string) time.Time {
	sessID = normalizeSessID(sessID)
	if s.sess.lastCompactAtBySess != nil {
		if t, ok := s.sess.lastCompactAtBySess[sessID]; ok {
			return t
		}
	}
	if sessID == s.activeSessID() {
		return s.sess.lastCompactAt
	}
	return time.Time{}
}

func (s *Shell) setSessionLastCompactAt(sessID string, t time.Time) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	s.sess.lastCompactAtBySess[sessID] = t
	s.syncLegacyCompactionMirror()
}

func (s *Shell) sessionCompactionQueueLen(sessID string) int {
	sessID = normalizeSessID(sessID)
	if s.sess.compactionQueues != nil {
		return len(s.sess.compactionQueues[sessID])
	}
	return 0
}

func (s *Shell) isSessionRunning(sessID string) bool {
	sessID = normalizeSessID(sessID)
	if sessID == s.activeSessID() {
		return s.chat.running
	}
	if st := s.sess.cache[sessID]; st != nil {
		return st.running
	}
	return false
}

func (s *Shell) showCompactionToast(sessID, msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	if normalizeSessID(sessID) != s.activeSessID() {
		return
	}
	if s.IsConsoleVisible() {
		s.consoleToast(msg)
		return
	}
	s.toast(msg)
}

func (s *Shell) applyBackendModelIfChanged(targetBackend agent.Backend, effModel, effThinking string) error {
	if targetBackend == nil || (effModel == "" && effThinking == "") {
		return nil
	}
	normModel := strings.TrimSpace(effModel)
	if slash := strings.IndexByte(normModel, '/'); slash > 0 {
		normModel = normModel[slash+1:]
	}
	normThinking := strings.TrimSpace(effThinking)

	// Prefer querying the backend's live model/thinking state when available so
	// external SetModel calls (e.g. Workbench switcher) never leave stale cache.
	if mp, ok := targetBackend.(interface {
		CurrentModelThinking() (model, thinking string)
	}); ok {
		curM, curT := mp.CurrentModelThinking()
		modelMatches := normModel == "" || strings.EqualFold(strings.TrimSpace(curM), normModel)
		thinkingMatches := normThinking == "" || strings.EqualFold(strings.TrimSpace(curT), normThinking)
		if modelMatches && thinkingMatches && (curM != "" || curT != "") {
			s.sess.appliedModelMu.Lock()
			if s.sess.appliedModel == nil {
				s.sess.appliedModel = map[agent.Backend]appliedModelPair{}
			}
			s.sess.appliedModel[targetBackend] = appliedModelPair{model: normModel, thinking: normThinking}
			s.sess.appliedModelMu.Unlock()
			return nil
		}
	} else {
		s.sess.appliedModelMu.Lock()
		if prev, ok := s.sess.appliedModel[targetBackend]; ok && prev.model == normModel && prev.thinking == normThinking {
			s.sess.appliedModelMu.Unlock()
			return nil
		}
		s.sess.appliedModelMu.Unlock()
	}

	err := targetBackend.SetModel(effModel, effThinking)
	if err == nil {
		s.sess.appliedModelMu.Lock()
		if s.sess.appliedModel == nil {
			s.sess.appliedModel = map[agent.Backend]appliedModelPair{}
		}
		s.sess.appliedModel[targetBackend] = appliedModelPair{model: normModel, thinking: normThinking}
		s.sess.appliedModelMu.Unlock()
	}
	return err
}

// SessionKind returns the normalized kind ("main" | "side" | "workbench") for sessionID.
// AllowedRootsForSession returns all directories legitimately accessible by
// file-delivery and visual-QA tools in sessionID: its active working directory
// (WorktreePath / WorkDir / Bot WorkDir), its private session directory, any
// mounted project directories, and the global workspace root.
func (s *Shell) AllowedRootsForSession(sessionID string) []string {
	if s == nil {
		return nil
	}
	id := strings.TrimSpace(sessionID)
	if id == "" {
		id = mainSessionID
	}
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(s.ActiveWorkDirForSession(id))
	if rec := s.sessionByID(id); rec != nil {
		add(rec.WorktreePath)
		add(rec.WorkDir)
	}
	add(s.bizWorkbenchDir(id))
	if s.mem != nil {
		if sd, err := s.mem.SessionDir(id); err == nil {
			add(sd)
		}
		add(s.mem.Root())
	}
	return out
}

func (s *Shell) SessionKind(sessionID string) string {
	sessID := normalizeSessID(sessionID)
	if sessID == mainSessionID {
		return "main"
	}
	if rec := s.sessionByID(sessID); rec != nil {
		if k := strings.ToLower(strings.TrimSpace(rec.Kind)); k != "" {
			return k
		}
	}
	if strings.HasPrefix(sessID, "bot-sess-") || strings.HasPrefix(sessID, "task-") || strings.HasPrefix(sessID, "room-") {
		return "bot"
	}
	return "side"
}

// SessionRuntimeProfile returns the MCP toolset & system-prompt profile that
// sessionID's backend must mount. Child side_task sessions inherit their
// parent's RuntimeProfile so Turn-1 requests share a byte-identical prefix
// (system prompt + static tool definitions) for LLM KV-Cache hits.
func (s *Shell) SessionRuntimeProfile(sessionID string) string {
	sessID := normalizeSessID(sessionID)
	if sessID == mainSessionID {
		return "main"
	}
	var prof string
	s.runOnUI(func() {
		if rec := s.sessionByID(sessID); rec != nil {
			prof = strings.ToLower(strings.TrimSpace(rec.RuntimeProfile))
			if prof == "" {
				prof = strings.ToLower(strings.TrimSpace(rec.Kind))
			}
		}
	})
	if prof != "" {
		return prof
	}
	return s.SessionKind(sessID)
}

var (
	frozenPromptMu   sync.RWMutex
	frozenPromptBySh = map[*Shell]map[string]string{}
)

// SetSessionFrozenSystemPrompt records the exact system prompt string built for
// sessionID so forked child sessions (BTW side tasks and Readex follow-up
// cards) reuse the exact byte-for-byte system prompt even if USER.md or skills
// changed later.
func (s *Shell) SetSessionFrozenSystemPrompt(sessionID, prompt string) {
	if s == nil || strings.TrimSpace(prompt) == "" {
		return
	}
	sessID := normalizeSessID(sessionID)
	frozenPromptMu.Lock()
	defer frozenPromptMu.Unlock()
	m := frozenPromptBySh[s]
	if m == nil {
		m = map[string]string{}
		frozenPromptBySh[s] = m
	}
	m[sessID] = prompt
}

// SessionFrozenSystemPrompt returns the recorded system prompt for sessionID,
// or "" if none has been recorded yet.
func (s *Shell) SessionFrozenSystemPrompt(sessionID string) string {
	if s == nil {
		return ""
	}
	sessID := normalizeSessID(sessionID)
	frozenPromptMu.RLock()
	defer frozenPromptMu.RUnlock()
	if m := frozenPromptBySh[s]; m != nil {
		return m[sessID]
	}
	return ""
}

// ClearSessionFrozenSystemPrompt deletes any cached frozen system prompt for
// sessionID when the session is cleaned up.
func (s *Shell) ClearSessionFrozenSystemPrompt(sessionID string) {
	if s == nil {
		return
	}
	sessID := normalizeSessID(sessionID)
	frozenPromptMu.Lock()
	defer frozenPromptMu.Unlock()
	if m := frozenPromptBySh[s]; m != nil {
		delete(m, sessID)
	}
}

// CheckChildSessionToolPolicy blocks parent-only orchestration tools at call
// time for 1-level child side_task sessions (which mount their parent's static
// tool schema list to preserve KV-Cache prefix identity).
func (s *Shell) CheckChildSessionToolPolicy(sessionID, toolName string) (bool, string) {
	if s == nil {
		return false, ""
	}
	base := normalizedToolName(toolName)
	switch base {
	case "chat_session", "create_chat_session", "send_message_to_chat_session", "bot_admin":
	default:
		return false, ""
	}
	sessID := normalizeSessID(sessionID)
	var rel string
	s.runOnUI(func() {
		if r := s.sessionByID(sessID); r != nil {
			rel = r.RelationKind
		}
	})
	if rel == "side_task" {
		return true, fmt.Sprintf("Child side-task / Readex follow-up cards cannot call orchestration tool %q; answer the focused question directly.", base)
	}
	return false, ""
}

func (s *Shell) sessionSigs(rec *SessionRecord) (mountSig, wtSig string) {
	mounts := normalizedMounts(rec)
	mountSig = strings.Join(mounts, ",")
	if rec != nil {
		perm := strings.TrimSpace(rec.PermissionMode)
		if rec.Kind == "workbench" { // its prompt states the tier, inherited or not
			perm = s.wbPermissionMode(rec)
		}
		wtSig = strings.TrimSpace(rec.WorktreePath) + "|" + strings.TrimSpace(rec.WorktreeBranch) + "|" + strings.TrimSpace(rec.WorkDir) + "|" + perm
	} else {
		wtSig = "|||"
	}
	return mountSig, wtSig
}

// MarkPostCompaction flags that the active session just compacted, so the next
// user turn appends a one-shot L0 INDEX digest without mutating SYSTEM.md.
func (s *Shell) MarkPostCompaction() {
	s.MarkPostCompactionFor(s.activeSessID())
}

// MarkPostCompactionFor flags that sessionID just compacted and flushes its
// buffered prompts cleanly without touching other concurrent sessions.
func (s *Shell) MarkPostCompactionFor(sessionID string) {
	sessID := normalizeSessID(sessionID)
	s.onMain(func() {
		s.setSessionPostCompaction(sessID, true)
		s.setSessionCompacting(sessID, false)
		s.setSessionLastCompactAt(sessID, s.data.Now())
		s.flushCompactionQueueFor(sessID)
	})
}

// handleSessionCompactionEvent processes backend CompactionStart / CompactionEnd
// events for sessID, updating per-session compaction state, surfacing calm
// localized toast feedback, and flushing queued prompts once ready.
func (s *Shell) handleSessionCompactionEvent(sessionID string, e agent.Event) {
	sessID := normalizeSessID(sessionID)
	s.ensureCompactionMaps()
	switch e.Kind {
	case agent.CompactionStart:
		s.setSessionCompacting(sessID, true)
		s.sess.compactEndToasted[sessID] = false
		if !s.sess.compactStartToasted[sessID] {
			s.sess.compactStartToasted[sessID] = true
			s.showCompactionToast(sessID, s.tr("正在压缩上下文…", "Compacting context…"))
		}
		if sessID == s.activeSessID() {
			s.notifyStreamBusyChange()
		}
		s.invalidate()
	case agent.CompactionEnd:
		s.setSessionCompacting(sessID, false)
		s.sess.compactStartToasted[sessID] = false
		if !e.IsError && !e.Aborted {
			s.setSessionPostCompaction(sessID, true)
			s.setSessionLastCompactAt(sessID, s.data.Now())
			if !s.sess.compactEndToasted[sessID] {
				s.sess.compactEndToasted[sessID] = true
				s.showCompactionToast(sessID, s.formatCompactionDoneToast(e.TokensBefore, e.TokensAfter))
			}
		} else if e.IsError && !s.sess.compactEndToasted[sessID] {
			s.sess.compactEndToasted[sessID] = true
			s.showCompactionToast(sessID, s.formatCompactionErrToast(e.Text))
		}
		if sessID == s.activeSessID() {
			s.notifyStreamBusyChange()
		}
		s.flushCompactionQueueFor(sessID)
		s.invalidate()
	}
}

func (s *Shell) formatCompactionDoneToast(tokensBefore, tokensAfter int) string {
	if tokensBefore > 0 && tokensAfter > 0 {
		return fmt.Sprintf(
			s.tr("上下文已压缩（%s → %s）", "Context compacted (%s → %s)"),
			fmtShortTokens(tokensBefore), fmtShortTokens(tokensAfter),
		)
	}
	return s.tr("上下文已压缩", "Context compacted")
}

func (s *Shell) formatCompactionErrToast(errText string) string {
	low := strings.ToLower(strings.TrimSpace(errText))
	if strings.Contains(low, "nothing to compact") {
		return s.tr("当前上下文较短，无需压缩", "Context is already compact — nothing to compact")
	}
	if strings.Contains(low, "already") || strings.Contains(low, "in progress") {
		return s.tr("正在压缩上下文，请稍候…", "Context compaction is already in progress…")
	}
	if errText == "" {
		return s.tr("上下文压缩未完成", "Context compaction did not complete")
	}
	return s.tr("上下文压缩未完成：", "Compaction did not complete: ") + errText
}

func isCompactionBusyErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "compaction is in progress") ||
		strings.Contains(low, "compaction in progress")
}

// enqueueCompactionPrompt buffers a user message sent while context compaction
// is running, displays a calm localized status notice instead of a raw error,
// and schedules a safe retry watcher until compaction completes.
func (s *Shell) enqueueCompactionPrompt(sessID, text, origin string) {
	s.enqueueCompactionPromptWithImages(sessID, text, origin, nil)
}

func (s *Shell) enqueueCompactionPromptWithImages(sessID, text, origin string, imgs []agent.ImageAttachment) {
	s.enqueueCompactionAttachments(sessID, text, origin, imgs, nil)
}
func (s *Shell) enqueueCompactionAttachments(sessID, text, origin string, imgs []agent.ImageAttachment, files []string) {
	s.enqueueCompactionAttachmentsWithContext(sessID, text, origin, imgs, files, "")
}

func (s *Shell) enqueueCompactionAttachmentsWithContext(sessID, text, origin string, imgs []agent.ImageAttachment, files []string, wbPrefix string) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	wasEmpty := len(s.sess.compactionQueues[sessID]) == 0
	s.sess.compactionQueues[sessID] = append(s.sess.compactionQueues[sessID], queuedPrompt{
		sessID:   sessID,
		text:     text,
		wbPrefix: wbPrefix,
		origin:   origin,
		imgs:     slices.Clone(imgs),
		files:    slices.Clone(files),
	})
	s.setSessionCompacting(sessID, true)
	if wasEmpty {
		calmMsg := s.tr("正在整理上下文，完成后自动发送…", "Organizing context — your message will send automatically once ready…")
		if sessID == s.activeSessID() {
			s.notice(calmMsg, false)
		} else {
			if s.sess.cache == nil {
				s.sess.cache = map[string]*cachedChatState{}
			}
			st := s.sess.cache[sessID]
			if st == nil {
				st = &cachedChatState{}
				s.sess.cache[sessID] = st
			}
			st.msgs = append(st.msgs, &message{
				id:        s.nextMsgID(),
				role:      roleNotice,
				text:      calmMsg,
				done:      true,
				createdAt: s.data.Now(),
			})
		}
	}
	s.scheduleCompactionQueueRetry(sessID)
	s.invalidate()
}

// scheduleCompactionQueueRetry watches the session's backend for compaction
// completion without EVER optimistically clearing compacting or invoking
// send()/bus.Take()/recordSessionActivity while compaction is still active.
func (s *Shell) scheduleCompactionQueueRetry(sessID string) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	s.sess.compactFlushGenBySess[sessID]++
	gen := s.sess.compactFlushGenBySess[sessID]
	targetBackend := s.backendForSession(sessID)
	csp, hasStateProvider := targetBackend.(agent.CompactionStateProvider)
	if !hasStateProvider {
		// Backends without IsCompacting() rely on explicit CompactionEnd or
		// MarkPostCompaction/MarkPostCompactionFor callbacks so we never spin
		// and pollute state.db or drain bus.Take().
		return
	}
	go func() {
		for attempt := 0; attempt < 60; attempt++ {
			time.Sleep(1500 * time.Millisecond)
			if csp.IsCompacting() {
				continue
			}
			done := make(chan bool, 1)
			s.onMain(func() {
				if s.sess.compactFlushGenBySess[sessID] != gen || len(s.sess.compactionQueues[sessID]) == 0 {
					done <- true
					return
				}
				if s.isSessionRunning(sessID) {
					done <- false
					return
				}
				if csp.IsCompacting() {
					done <- false
					return
				}
				s.setSessionCompacting(sessID, false)
				s.flushCompactionQueueFor(sessID)
				done <- len(s.sess.compactionQueues[sessID]) == 0
			})
			if <-done {
				return
			}
		}
	}()
}

// flushCompactionQueue pops and dispatches the next buffered prompt for the
// active session once compaction finishes and the session is idle.
func (s *Shell) flushCompactionQueue() {
	s.flushCompactionQueueFor(s.activeSessID())
}

// flushCompactionQueueFor pops and dispatches the next buffered prompt for
// sessID once compaction finishes and sessID is idle, preserving any attached
// images and never switching away from another active foreground session.
func (s *Shell) flushCompactionQueueFor(sessID string) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	if s.isSessionCompacting(sessID) || s.isSessionRunning(sessID) || len(s.sess.compactionQueues[sessID]) == 0 {
		return
	}
	if csp, ok := s.backendForSession(sessID).(agent.CompactionStateProvider); ok && csp.IsCompacting() {
		s.setSessionCompacting(sessID, true)
		return
	}
	next := s.sess.compactionQueues[sessID][0]
	s.sess.compactionQueues[sessID] = s.sess.compactionQueues[sessID][1:]
	if len(s.sess.compactionQueues[sessID]) == 0 {
		delete(s.sess.compactionQueues, sessID)
	}
	s.syncLegacyCompactionMirror()

	if sessID == s.activeSessID() {
		s.dispatchAttachmentsWithContext(next.text, next.origin, false, next.imgs, next.files, false, next.wbPrefix)
		return
	}
	s.dispatchBackgroundCompactionPrompt(sessID, next)
}

func (s *Shell) dispatchBackgroundCompactionPrompt(sessID string, item queuedPrompt) {
	targetBackend := s.backendForSession(sessID)
	if targetBackend == nil {
		return
	}
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	st := s.sess.cache[sessID]
	if st == nil {
		st = &cachedChatState{}
		s.sess.cache[sessID] = st
	}
	now := s.data.Now()
	cleanDisplay := commentDisplayText(item.text)
	userMsg := &message{
		id:        s.nextMsgID(),
		role:      roleUser,
		text:      cleanDisplay,
		done:      true,
		createdAt: now,
	}
	st.msgs = append(st.msgs, userMsg)
	st.running = true
	s.activityBegin(sessID)
	s.recordSessionActivityFor(sessID, true, userMsg.text)
	item.comments = queuedComments(item.text, item.imgs)
	ctxPrefix, _ := s.assembleTurnContext(sessID, cleanDisplay)
	wire := ctxPrefix + item.wbPrefix + formatAppShotContextPrefix(item.imgs) + formatAttachedFilesWirePrefix(item.files) + item.text
	s.submitUserPrompt(userMsg, item, wire, false, false)
}

// maybeCompactMainSession triggers proactive sweet-spot compaction on Main Chat.
func (s *Shell) maybeCompactMainSession() {
	s.maybeCompactSession(mainSessionID)
}

// maybeCompactSession triggers proactive sweet-spot compaction (~96K tokens,
// well before DeepSeek's 1M window) on ANY idle session (Main Chat, Workbench,
// or Side Chat), keeping latency low and firing OnSessionCompact distillation.
func (s *Shell) maybeCompactSession(sessionID string) {
	sessID := normalizeSessID(sessionID)
	if s.isSessionRunning(sessID) || s.pendingConfirm() || s.isSessionCompacting(sessID) {
		return
	}
	b := s.backendForSession(sessID)
	sc, ok := b.(agent.SessionController)
	if !ok || sc == nil {
		return
	}
	sp, ok := b.(agent.StatsProvider)
	if !ok || sp == nil {
		return
	}
	if last := s.sessionLastCompactAt(sessID); !last.IsZero() && s.data.Now().Sub(last) < autoCompactCooldown {
		return
	}
	u := sp.SessionStats()
	const autoCompactInstr = "Summarize key ongoing topics, decisions, active project/event slugs, and unfinished tasks concisely."
	// Use TRUE live context window tokens (not cumulative multi-turn sum!) scaled
	// to the active model's ContextWindow so we never prematurely compact a 1M
	// model at 96k and bust its warm KV-Cache prefix.
	budget := effectiveCompactionBudget(u.ContextWindow)
	if u.ContextTokens < budget {
		if u.ContextTokens >= preCompactionStartBudget(u.ContextWindow) {
			if pre, ok := b.(agent.PreCompactionController); ok && pre != nil {
				pre.StartPreCompact(autoCompactInstr)
			}
		}
		return
	}
	preWarmReady := false
	if pre, ok := b.(agent.PreCompactionController); ok && pre != nil {
		preWarmReady = pre.HasPreparedCompaction()
	}
	s.ensureCompactionMaps()
	s.setSessionCompacting(sessID, true)
	s.setSessionLastCompactAt(sessID, s.data.Now())
	s.sess.compactEndToasted[sessID] = false
	if !preWarmReady {
		s.sess.compactStartToasted[sessID] = true
		s.showCompactionToast(sessID, s.tr("正在压缩上下文…", "Compacting context…"))
	}
	tokensBefore := u.ContextTokens
	go func() {
		s.waitSessionReady(sessID)
		mu := s.sessionLock(sessID)
		mu.Lock()
		err := sc.Compact(autoCompactInstr)
		mu.Unlock()
		tokensAfter := sp.SessionStats().ContextTokens
		s.onMain(func() {
			s.finishCompactionRun(sessID, tokensBefore, tokensAfter, err, false)
		})
	}()
}

// compactActiveSession triggers manual context compaction (invoked by /compact
// or the UI context pill) asynchronously on the active session's backend with
// calm localized toast/status feedback and cached SessionStats refresh.
func (s *Shell) compactActiveSession(instructions string) {
	sessID := s.activeSessID()
	if s.chat.running {
		s.showCompactionToast(sessID, s.tr("请等待当前回复完成后再压缩上下文", "Wait for the current response to finish before compacting"))
		return
	}
	if s.isSessionCompacting(sessID) {
		s.showCompactionToast(sessID, s.tr("正在压缩上下文，请稍候…", "Context compaction is already in progress…"))
		return
	}
	b := s.backendForSession(sessID)
	sc, ok := b.(agent.SessionController)
	if !ok || sc == nil {
		s.showCompactionToast(sessID, s.tr("当前后端暂不支持上下文压缩", "Context compaction is not supported by this backend"))
		return
	}
	tokensBefore := 0
	sp, hasStats := b.(agent.StatsProvider)
	if hasStats && sp != nil {
		tokensBefore = sp.SessionStats().ContextTokens
	}
	instr := strings.TrimSpace(instructions)
	if instr == "" {
		instr = "Summarize key ongoing topics, decisions, active project/event slugs, and unfinished tasks concisely."
	}

	s.ensureCompactionMaps()
	s.setSessionCompacting(sessID, true)
	s.setSessionLastCompactAt(sessID, s.data.Now())
	s.sess.compactStartToasted[sessID] = true
	s.sess.compactEndToasted[sessID] = false
	s.showCompactionToast(sessID, s.tr("正在压缩上下文…", "Compacting context…"))
	s.notifyStreamBusyChange()
	s.invalidate()

	go func() {
		s.waitSessionReady(sessID)
		mu := s.sessionLock(sessID)
		mu.Lock()
		err := sc.Compact(instr)
		mu.Unlock()
		tokensAfter := 0
		if hasStats && sp != nil {
			tokensAfter = sp.SessionStats().ContextTokens
		}
		s.onMain(func() {
			s.finishCompactionRun(sessID, tokensBefore, tokensAfter, err, true)
		})
	}()
}

func (s *Shell) finishCompactionRun(sessID string, tokensBefore, tokensAfter int, err error, manual bool) {
	sessID = normalizeSessID(sessID)
	s.ensureCompactionMaps()
	s.setSessionCompacting(sessID, false)
	s.sess.compactStartToasted[sessID] = false
	if err == nil {
		s.setSessionPostCompaction(sessID, true)
		s.setSessionLastCompactAt(sessID, s.data.Now())
		if !s.sess.compactEndToasted[sessID] {
			s.sess.compactEndToasted[sessID] = true
			s.showCompactionToast(sessID, s.formatCompactionDoneToast(tokensBefore, tokensAfter))
		}
	} else if manual && !s.sess.compactEndToasted[sessID] {
		s.sess.compactEndToasted[sessID] = true
		s.showCompactionToast(sessID, s.formatCompactionErrToast(err.Error()))
	}
	if sessID == s.activeSessID() {
		s.notifyStreamBusyChange()
	}
	s.flushCompactionQueueFor(sessID)
	s.invalidate()
}

// RestoreMainSession binds or restores the permanent Main Chat's persisted JSONL
// file right after the backend starts so Main Chat stays continuous across launches.
func (s *Shell) RestoreMainSession() {
	sc, ok := s.backend.(agent.SessionController)
	if !ok {
		return
	}
	s.onMain(func() {
		rec := s.mainSession()
		if rec == nil {
			return
		}
		file := rec.SessionFile
		if file != "" {
			if fi, err := os.Stat(file); err != nil || fi.Size() == 0 {
				file = "" // stale path from a zero-message launch
			}
		}
		if file == "" {
			if adopted := s.findLatestUnclaimedSessionFile(); adopted != "" {
				file = adopted
				rec.SessionFile = adopted
				s.saveSessions()
			}
		}
		if file != "" {
			s.sess.restoring = true
			go func() {
				msgs, err := sc.SwitchSession(file)
				if err == nil {
					s.captureBackendInterruptedTurn(mainSessionID, s.backend)
				}
				s.onMain(func() {
					s.sess.restoring = false
					if err != nil || !s.isMainSession() {
						return
					}
					if len(s.chat.msgs) == 0 && len(msgs) == 0 {
						s.restoreDeliveries(mainSessionID, &s.chat.msgs)
					}
					if len(s.chat.msgs) == 0 && len(msgs) > 0 {
						s.hydrateRestoredMessages(msgs)
						s.sess.scopeSent = true
						s.sess.mountedSig, s.sess.worktreeSig = s.sessionSigs(s.mainSession())
						if s.chat.sessionLang == "" {
							s.chat.sessionLang = s.preferredLanguage()
							s.uiChinese = s.chat.sessionLang == LangZH
						}
						s.pro.userTurns = max(s.pro.userTurns, len(msgs)/2)
						s.pro.openChecked = true
						s.pro.guidedThisSession = true
						if m := s.mainSession(); m != nil {
							m.SessionFile = file
							if m.MsgCount < len(msgs) {
								m.MsgCount = len(msgs)
							}
							lastTxt := strings.TrimSpace(strings.ReplaceAll(msgs[len(msgs)-1].Text, "\n", " "))
							if r := []rune(lastTxt); len(r) > 68 {
								lastTxt = string(r[:68]) + "…"
							}
							if lastTxt != "" {
								m.Preview = lastTxt
							}
							s.saveSessions()
						}
					}
				})
			}()
			return
		}
		if s.isMainSession() && len(s.chat.msgs) == 0 {
			s.restoreDeliveries(mainSessionID, &s.chat.msgs)
		}
		// Genuinely fresh workspace with zero prior sessions: track the active live file.
		go func() {
			if f := sc.CurrentSessionFile(); f != "" {
				sc.SetSessionName("主工作区")
				s.onMain(func() {
					if m := s.mainSession(); m != nil {
						m.SessionFile = f
						s.saveSessions()
					}
				})
			}
		}()
	})
}

func (s *Shell) findLatestUnclaimedSessionFile() string {
	dir := s.sessionDir
	if dir == "" {
		return ""
	}
	claimed := map[string]bool{}
	for _, r := range s.sess.records {
		if r.ID != mainSessionID && r.SessionFile != "" {
			claimed[filepath.Clean(r.SessionFile)] = true
		}
	}
	des, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var bestPath string
	var bestMod time.Time
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		p := filepath.Join(dir, de.Name())
		if claimed[filepath.Clean(p)] {
			continue
		}
		fi, err := de.Info()
		if err != nil || fi.Size() == 0 {
			continue
		}
		if bestPath == "" || fi.ModTime().After(bestMod) {
			bestPath = p
			bestMod = fi.ModTime()
		}
	}
	return bestPath
}

func (s *Shell) sessionMessagesToMsgs(msgs []agent.SessionMessage) []*message {
	if len(msgs) == 0 {
		return nil
	}
	if len(msgs) > 80 {
		msgs = msgs[len(msgs)-80:]
	}
	var out []*message
	for _, m := range msgs {
		var ts time.Time
		if m.Timestamp > 0 {
			ts = time.UnixMilli(m.Timestamp)
		}
		if m.Role == "user" {
			out = append(out, &message{role: roleUser, text: commentDisplayText(cleanAttachmentSuffix(m.Text, m.Parts)), parts: slices.Clone(m.Parts), done: true, createdAt: ts, entryID: m.EntryID})
			continue
		}
		var restoredCardRefs []*inlineCardRef
		if len(m.Steps) > 0 {
			steps := make([]stepItem, 0, len(m.Steps))
			for _, st := range m.Steps {
				var stTime time.Time
				if st.Timestamp > 0 {
					stTime = time.UnixMilli(st.Timestamp)
				}
				dur := time.Duration(st.DurationMs) * time.Millisecond
				if st.Kind == "think" {
					ex := thinkingOneLineSummary(st.Text)
					steps = append(steps, stepItem{
						kind:      "think",
						tool:      "reasoning",
						phase:     "thinking",
						label:     ex,
						doneL:     ex,
						text:      st.Text,
						startedAt: stTime,
						dur:       dur,
						done:      true,
					})
					continue
				}
				baseTool := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(st.Tool, "mcp__lite__"), "mcp__studio__"), "mcp__worker__")
				if baseTool == "open_fragment" && !st.IsError {
					if fid, fparams, ok := parseOpenFragmentStepArgs(st.Args); ok {
						if ref := s.buildInlineCardRef(nil, fid, fparams); ref != nil {
							dup := false
							for _, prev := range restoredCardRefs {
								if prev.fragID == ref.fragID && sameStringMap(prev.params, ref.params) {
									dup = true
									break
								}
							}
							if !dup {
								restoredCardRefs = append(restoredCardRefs, ref)
							}
						}
					}
				}
				if toolApp(st.Tool) == "artifact" {
					st.Args, st.Result = "", ""
				}
				phase, lbl := s.classifyToolPhase(st.Tool)
				item := buildRichToolStep(st.Tool, st.ToolID, st.Args, phase, lbl, stTime)
				item.result = st.Result
				item.files = slices.Clone(st.Files)
				item.isErr = st.IsError
				item.dur = dur
				item.done = true
				steps = append(steps, item)
			}
			out = append(out, &message{role: roleStep, done: true, steps: steps, createdAt: ts, entryID: m.EntryID})
		}
		for _, ref := range restoredCardRefs {
			out = append(out, &message{role: roleCard, cardRef: ref, done: true, createdAt: ts, entryID: m.EntryID})
		}
		if strings.TrimSpace(m.Text) != "" || len(m.Parts) > 0 {
			out = append(out, &message{
				parts:     slices.Clone(m.Parts),
				role:      roleAgent,
				text:      m.Text,
				done:      true,
				createdAt: ts,
				elapsed:   time.Duration(m.ElapsedMs) * time.Millisecond,
				model:     m.Model,
				entryID:   m.EntryID,
			})
		}
	}
	return out
}

func (s *Shell) hydrateRestoredMessages(msgs []agent.SessionMessage) {
	restored := s.sessionMessagesToMsgs(msgs)
	s.restoreDeliveryHistory(s.activeSessID(), &restored, msgs)
	for _, m := range restored {
		s.addMsg(m)
	}
	if len(s.chat.msgs) > 0 {
		s.syncSessionSuggestions()
	}
}

// chatScopePrefix emits a KV-Cache-safe tail context block on Turn 1, after
// Compaction, or whenever mounted Project directories / worktree / permission
// mode change — NEVER mutating static SYSTEM.md so prompt-cache hit rates stay high.
func (s *Shell) chatScopePrefix() string {
	return s.chatScopePrefixFor(s.activeSessID())
}

// chatScopePrefixFor emits the Turn-1 / post-compaction full [session_context]
// block or a compact incremental delta for any session (active or background).
func (s *Shell) chatScopePrefixFor(sessionID string) string {
	var sb strings.Builder
	needIndex := false
	sessID := normalizeSessID(sessionID)
	isActive := sessID == s.activeSessID()

	rec := s.sessionByID(sessID)
	if rec == nil && isActive {
		rec = s.activeSession()
	}
	mounts := normalizedMounts(rec)
	mountSig, wtSig := s.sessionSigs(rec)
	wtPath, wtBranch, workDir := "", "", ""
	if rec != nil {
		wtPath = strings.TrimSpace(rec.WorktreePath)
		wtBranch = strings.TrimSpace(rec.WorktreeBranch)
		workDir = strings.TrimSpace(rec.WorkDir)
	}
	wtTag := ""
	if wtPath != "" {
		wtTag = fmt.Sprintf("[worktree: path=%s branch=%s]\n", wtPath, wtBranch)
		if fi, err := os.Stat(wtPath); err != nil || !fi.IsDir() {
			// Fail closed (see ActiveWorkDir): tell the agent the isolated
			// checkout is gone so it does not reach for the main repository.
			wtTag = fmt.Sprintf("[worktree: path=%s branch=%s missing=true — isolated worktree is gone; tools are confined to session_dir; never edit the main repository instead]\n", wtPath, wtBranch)
		}
	}

	var scopeSentPtr *bool
	var mountedSigPtr, worktreeSigPtr *string
	if isActive {
		scopeSentPtr = &s.sess.scopeSent
		mountedSigPtr = &s.sess.mountedSig
		worktreeSigPtr = &s.sess.worktreeSig
	} else {
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		st := s.sess.cache[sessID]
		if st == nil {
			st = &cachedChatState{}
			if rec != nil && rec.MsgCount > 0 {
				st.scopeSent = true
				st.mountedSig, st.worktreeSig = s.sessionSigs(rec)
			}
			s.sess.cache[sessID] = st
		}
		scopeSentPtr = &st.scopeSent
		mountedSigPtr = &st.mountedSig
		worktreeSigPtr = &st.worktreeSig
	}

	if !*scopeSentPtr {
		*scopeSentPtr = true
		needIndex = true
		if rec == nil || rec.ID == mainSessionID {
			sb.WriteString("[chat_scope: main]\n")
		} else if rec.Kind == "workbench" {
			if len(mounts) > 0 {
				fmt.Fprintf(&sb, "[chat_scope: workbench | projects:%s | title:%s]\n", mountSig, rec.Title)
			} else {
				fmt.Fprintf(&sb, "[chat_scope: workbench | title:%s]\n", rec.Title)
			}
		} else if len(mounts) > 0 {
			fmt.Fprintf(&sb, "[chat_scope: side | event:%s | projects:%s | title:%s]\n", mounts[0], mountSig, rec.Title)
		} else {
			fmt.Fprintf(&sb, "[chat_scope: side | unbound | title:%s]\n", rec.Title)
		}
	}
	if s.isSessionPostCompaction(sessID) {
		s.setSessionPostCompaction(sessID, false)
		needIndex = true
	}
	mountChanged := mountSig != *mountedSigPtr
	wtChanged := wtSig != *worktreeSigPtr
	if needIndex || mountChanged || wtChanged {
		*mountedSigPtr = mountSig
		*worktreeSigPtr = wtSig
		if s.mem != nil {
			kind := "main"
			if rec != nil && rec.Kind == "workbench" {
				kind = "workbench"
			} else if rec != nil && rec.Kind == "side" {
				kind = "side"
			}
			sessDir, _ := s.mem.SessionDir(sessID)
			sb.WriteString("[session_context]\n")
			if !needIndex {
				// Incremental delta: avoid re-emitting unchanged dir_model,
				// [active_rules], [connected_connectors], and 20-item personal wiki nav.
				fmt.Fprintf(&sb, "delta: true | session_id: %s | kind: %s\n", sessID, kind)
				if wtChanged {
					if wtPath != "" {
						sb.WriteString(wtTag)
					} else if workDir != "" {
						fmt.Fprintf(&sb, "[work_dir: %s]\n", workDir)
					} else if sessDir != "" {
						fmt.Fprintf(&sb, "[work_dir: %s]\n", sessDir)
					}
					if kind == "workbench" {
						fmt.Fprintf(&sb, "permission_mode: %s\n", s.wbPermissionMode(rec))
					}
				}
				if mountChanged {
					if len(mounts) > 0 {
						sb.WriteString("mounted_projects:\n")
						for _, pid := range mounts {
							if pd := s.mem.ReadProjectContextDigest(pid); pd != "" {
								sb.WriteString(pd + "\n")
							}
						}
					} else {
						sb.WriteString("projects_mounted: none\n")
					}
				}
				sb.WriteString("[/session_context]\n")
				return sb.String()
			}

			fmt.Fprintf(&sb, "session_id: %s | kind: %s | session_dir: %s\n", sessID, kind, sessDir)
			if kind == "workbench" {
				fmt.Fprintf(&sb, "permission_mode: %s\n", s.wbPermissionMode(rec))
			}
			if wtPath != "" {
				sb.WriteString(wtTag)
			} else if workDir != "" {
				fmt.Fprintf(&sb, "[work_dir: %s]\n", workDir)
			} else if sessDir != "" {
				fmt.Fprintf(&sb, "[work_dir: %s]\n", sessDir)
			}
			sb.WriteString("dir_model: 1:N decoupled — default cwd is session_dir (unless a local work_dir or worktree is explicitly bound); session_dir owns this chat's files/drafts/artifacts; projects/<id>/ are separate directories. Unmounting/archiving/revoking a project never interrupts this session.\n")
			if rulesBlock, _ := s.mem.RenderActiveRulesBlock(); rulesBlock != "" {
				sb.WriteString("[active_rules]\n")
				sb.WriteString(rulesBlock)
				sb.WriteString("\n[/active_rules]\n")
			}
			if s.connStore != nil {
				if connSum := s.connStore.ActiveSummaryForPrompt(); connSum != "" {
					sb.WriteString("[connected_connectors]\n")
					sb.WriteString(connSum)
					sb.WriteString("\n[/connected_connectors]\n")
				}
			}
			if kind != "workbench" {
				if st := s.settings.get(); st.EffectiveAgentName() != "" {
					fmt.Fprintf(&sb, "[agent_identity: name=%q id=%q lan_a2a=%v]\n", st.EffectiveAgentName(), st.AgentID, st.EffectiveA2AEnabled())
				}
			}
			if kind == "side" && len(mounts) == 0 {
				sb.WriteString("rule: unbound side chat — keep drafts in session_dir only; do NOT precipitate into any Project unless mounted.\n")
			} else if kind == "workbench" && len(mounts) == 0 {
				sb.WriteString("rule: unbound workbench — keep drafts in work_dir/session_dir only; do NOT precipitate into any Project unless mounted.\n")
			}
			if kind != "workbench" {
				if pw := s.mem.PersonalWiki(); pw != nil {
					if nav := strings.TrimSpace(pw.ReadNavigationDigest(20)); nav != "" {
						fmt.Fprintf(&sb, "personal_wiki_dir: %s\n%s\n", pw.Root(), nav)
					}
				}
			}
			if len(mounts) > 0 {
				sb.WriteString("mounted_projects:\n")
				for _, pid := range mounts {
					if pd := s.mem.ReadProjectContextDigest(pid); pd != "" {
						sb.WriteString(pd + "\n")
					}
				}
			}
			sb.WriteString("[/session_context]\n")
			if needIndex && kind != "workbench" {
				if digest := s.mem.ActiveIndexDigest(memory.DefaultDigestItems); digest != "" {
					sb.WriteString("[active_events_l0]\n")
					sb.WriteString(digest)
					sb.WriteString("\n[/active_events_l0]\n")
				}
			}
		}
	}
	return sb.String()
}

func (s *Shell) recordSessionActivity(isUser bool, text string) {
	s.recordSessionActivityFor(s.sess.activeID, isUser, text)
}

func (s *Shell) recordSessionActivityFor(sessionID string, isUser bool, text string) {
	if sessionID == "" {
		sessionID = mainSessionID
	}
	var rec *SessionRecord
	for i := range s.sess.records {
		if s.sess.records[i].ID == sessionID {
			rec = &s.sess.records[i]
			break
		}
	}
	if rec == nil {
		return
	}
	clean := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
	if r := []rune(clean); len(r) > 68 {
		clean = string(r[:68]) + "…"
	}
	if clean != "" {
		rec.Preview = clean
	}
	rec.MsgCount++
	rec.UpdatedAt = s.data.Now()
	if isUser && rec.Kind == "side" && (rec.Title == "" || rec.Title == "新对话" || rec.Title == "新旁聊" || rec.Title == "New Chat" || rec.Title == "New Side Chat") {
		title := strings.TrimSpace(strings.ReplaceAll(text, "\n", " "))
		if r := []rune(title); len(r) > 20 {
			title = string(r[:20]) + "…"
		}
		if title != "" {
			rec.Title = title
			if sc, ok := s.backendForSession(sessionID).(agent.SessionController); ok {
				t := title
				go sc.SetSessionName(t)
			}
		}
	}
	if sc, ok := s.backendForSession(sessionID).(agent.SessionController); ok {
		if f := sc.CurrentSessionFile(); f != "" && f != rec.SessionFile {
			rec.SessionFile = f
		}
	}
	// Record 100% verbatim turn into pure-Go SQLite FTS5 state.db for ~20ms session_search.
	if s.sessDB != nil && strings.TrimSpace(text) != "" {
		roleStr := "assistant"
		if isUser {
			roleStr = "user"
		}
		// Assistant turns are recorded at TurnDone, when the session leaf is
		// the turn's final entry; a user message's own entry isn't known yet.
		entryID := ""
		if !isUser {
			// existingSessionBackend never spawns a runtime just to read an ID.
			if tc, ok := s.existingSessionBackend(sessionID).(agent.SessionTreeController); ok {
				entryID = tc.CurrentLeafEntryID()
			}
		}
		if _, err := s.sessDB.RecordMessage(memory.SessionLogEntry{
			SessionID:     rec.ID,
			SessionKind:   rec.Kind,
			SessionTitle:  rec.Title,
			BoundProjects: normalizedMounts(rec),
			Promoted:      rec.Promoted,
			Role:          roleStr,
			Content:       text,
			CreatedAt:     rec.UpdatedAt,
			EntryID:       entryID,
		}); err != nil {
			log.Printf("sessions: record %s message for %s in state.db: %v", roleStr, rec.ID, err)
		}
		if !isUser && rec.ID == mainSessionID {
			s.maybeAutoDreamAsync()
		}
	}
	s.saveSessions()
}

func (s *Shell) stashCurrentSession() {
	s.closeLightbox()
	s.dismissSelectionComment(true)
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	id := s.sess.activeID
	if id == "" {
		id = mainSessionID
	}
	s.sess.cache[id] = &cachedChatState{
		msgs:                slices.Clone(s.chat.msgs),
		chips:               slices.Clone(s.chat.chips),
		sessionLang:         s.chat.sessionLang,
		scopeSent:           s.sess.scopeSent,
		running:             s.chat.running,
		tool:                s.chat.tool,
		mountedSig:          s.sess.mountedSig,
		worktreeSig:         s.sess.worktreeSig,
		pendingImages:       slices.Clone(s.chat.pendingImages),
		pendingFiles:        slices.Clone(s.chat.pendingFiles),
		queuedCount:         s.chat.queuedCount,
		sideTaskAnnotations: slices.Clone(s.chat.sideTaskAnnotations),
		composerComments:    slices.Clone(s.composerComments()),
	}
	if rec := s.activeSession(); rec != nil && rec.SessionFile == "" {
		if sc, ok := s.backendForSession(id).(agent.SessionController); ok {
			if f := sc.CurrentSessionFile(); f != "" {
				rec.SessionFile = f
			}
		}
	}
}

func (s *Shell) abortActiveTurnForSwitch() {
	if s.chat.running {
		go s.backend.Abort()
	}
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			s.answerConfirm(m.confirm, false)
		}
	}
	s.chat.running, s.chat.tool = false, ""
	s.activitySyncRun(s.activeSessID())
	s.lite.bubbles = nil
	s.resetLiteTurnFade()
	s.clearSmartSuggestions(true)
	s.cancelProactivePending()
}

// startSideChat opens a brand-new isolated Side Chat (optionally mounted to a
// Project) without disturbing or aborting any running Main Chat turn.
func (s *Shell) startSideChat(title, eventSlug string, workDir ...string) {
	if s.backendFactory == nil {
		s.abortActiveTurnForSwitch()
	}
	s.stashCurrentSession()
	s.clearSmartSuggestions(true)

	now := s.data.Now()
	title = strings.TrimSpace(title)
	if title == "" {
		if eventSlug != "" {
			title = eventSlug
		} else {
			title = s.tr("新对话", "New Chat")
		}
	}
	id := fmt.Sprintf("side-%d", now.UnixNano()%1e9)
	for seq := 1; s.sessionByID(id) != nil; seq++ {
		id = fmt.Sprintf("side-%d-%d", now.UnixNano()%1e9, seq)
	}
	slug := memory.SanitizeSlug(eventSlug)
	var mounts []string
	if slug != "" {
		mounts = []string{slug}
	}
	var wd string
	if len(workDir) > 0 {
		wd = strings.TrimSpace(workDir[0])
	}
	rec := SessionRecord{
		ID:              id,
		Kind:            "side",
		Title:           title,
		Project:         slug,
		MountedProjects: mounts,
		WorkDir:         wd,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	if slug != "" {
		// A chat opened for a project is anchored before its backend exists
		// (no-op, keeping the v1 dynamic mount, when that is not possible).
		s.anchorRecordToProject(&rec, slug)
	}
	if s.mem != nil {
		_, _ = s.mem.SessionDir(id)
	}
	s.sess.records = append(s.sess.records, rec)
	s.recordSessionNavVisit(id)
	s.sess.activeID = id
	s.resetIMSpringScrolls()
	s.syncLegacyCompactionMirror()
	s.sess.scopeSent = false
	s.sess.mountedSig = ""
	s.sess.worktreeSig = ""
	s.chat.msgs = nil
	s.chat.chips = nil
	s.chat.running = false
	s.chat.tool = ""
	s.chat.sessionLang = ""
	s.chat.pendingImages = nil
	s.chat.pendingFiles = nil
	s.chat.queuedCount = 0
	s.chat.sideTaskAnnotations = nil
	s.setComposerComments(nil)
	s.chat.sel = -1
	s.console.replyQuoteText = ""
	s.console.replyQuoteFrom = ""
	s.console.replyQuoteMsgID = 0
	s.uiChinese = s.preferredLanguage() == LangZH
	s.resetProactive()
	s.addSetupCards()
	s.rankChips()
	s.saveSessions()

	s.startLocalSession(id, title)
	s.bumpAnyActivity() // the open session changed
	s.focusInput = true
	s.invalidate()
	// Never trigger an unsolicited auto-greeting LLM turn on brand-new Console
	// 普通对话 / 进入项目对话 (prevents empty splash colliding with 正在思考 + Stop).
	if !s.IsConsoleVisible() && (s.panelShowing() || s.enforcePermGate) {
		s.maybeProactiveOnOpen()
	}
}

// switchSession switches the active chat panel to the permanent Main Chat or
// any existing Side Chat WITHOUT aborting running turns in concurrent mode.
func (s *Shell) switchSession(id string) {
	s.console.deleteConfirmKey = ""
	if id == "" {
		id = mainSessionID
	}
	if id == s.sess.activeID {
		s.focusInput = true
		s.invalidate()
		return
	}
	var target *SessionRecord
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			target = &s.sess.records[i]
			break
		}
	}
	if target == nil {
		return
	}
	s.console.deleteConfirmKey = ""
	s.recordSessionNavVisit(id)
	// Remember the outgoing Bot session before leaving it (e.g. before entering a workbench).
	s.rememberBotSession(s.activeSession())
	// Floating Chat (ModeChat / ModePanel) supports Bot threads ONLY.
	// Attempting to switch into a workbench thread while Floating Chat is active
	// opens that workbench cleanly in Board (ModeBoard) instead.
	if target.Kind == "workbench" && s.ActiveMode() == ModeChat {
		s.openWorkbenchInBoard(target.ID)
		return
	}
	if s.backendFactory == nil {
		s.abortActiveTurnForSwitch()
	}
	// Promote any legacy direct write to s.sess.compacting on the outgoing session
	// before switching activeID so per-session isolation stays exact.
	if s.sess.compacting {
		s.ensureCompactionMaps()
		s.sess.compactingBySess[s.activeSessID()] = true
	}
	s.stashCurrentSession()
	s.clearSmartSuggestions(true)

	target.Unread = false
	s.sess.activeID = target.ID
	s.resetIMSpringScrolls()
	s.rememberBotSession(target)
	s.syncLegacyCompactionMirror()
	cached := s.sess.cache[target.ID]
	if cached != nil {
		s.chat.msgs = slices.Clone(cached.msgs)
		s.restoreDeliveries(target.ID, &s.chat.msgs)
		s.chat.chips = slices.Clone(cached.chips)
		s.chat.sessionLang = cached.sessionLang
		s.sess.scopeSent = cached.scopeSent
		s.chat.running = cached.running
		s.chat.tool = cached.tool
		s.sess.mountedSig = cached.mountedSig
		s.sess.worktreeSig = cached.worktreeSig
		s.chat.pendingImages = slices.Clone(cached.pendingImages)
		s.chat.pendingFiles = slices.Clone(cached.pendingFiles)
		s.chat.queuedCount = cached.queuedCount
		s.chat.sideTaskAnnotations = slices.Clone(cached.sideTaskAnnotations)
		s.setComposerComments(cached.composerComments)
	} else {
		s.chat.msgs = nil
		s.chat.chips = nil
		if target.MsgCount > 0 {
			s.chat.sessionLang = s.preferredLanguage()
			s.sess.scopeSent = true
			s.sess.mountedSig, s.sess.worktreeSig = s.sessionSigs(target)
		} else {
			s.chat.sessionLang = ""
			s.sess.scopeSent = false
			s.sess.mountedSig = ""
			s.sess.worktreeSig = ""
		}
		s.chat.running = false
		s.chat.tool = ""
		s.chat.pendingImages = nil
		s.chat.pendingFiles = nil
		s.chat.queuedCount = 0
		s.chat.sideTaskAnnotations = nil
		s.setComposerComments(nil)
	}
	s.chat.sel = -1
	s.console.replyQuoteText = ""
	s.console.replyQuoteFrom = ""
	s.console.replyQuoteMsgID = 0
	if s.chat.sessionLang != "" {
		s.uiChinese = s.chat.sessionLang == LangZH
	} else {
		s.uiChinese = s.preferredLanguage() == LangZH
	}
	s.saveSessions()

	targetID := target.ID
	file := strings.TrimSpace(target.SessionFile)
	targetTitle := target.Title
	effModel, effThinking := s.EffectiveSessionModelThinking(targetID)
	alreadyHasDedicated := s.hasDedicatedRuntime(targetID)
	targetBackend := s.backendForSession(targetID)

	// CRITICAL (P0-2 / LIVE-P0-4): pi-go's SwitchSession & NewSessionFile call
	// rt.Abort immediately. NEVER invoke either on a running session or an
	// already-bound dedicated backend!
	if s.chat.running {
		s.rankChips()
		s.focusInput = true
		s.invalidate()
		return
	}

	if sc, ok := targetBackend.(agent.SessionController); ok {
		needHydrate := cached == nil
		curFile := strings.TrimSpace(sc.CurrentSessionFile())
		_, wasBound := s.sessionBackendBound(targetID)

		fileExists := false
		if file != "" {
			if fi, err := os.Stat(file); err == nil && !fi.IsDir() {
				fileExists = true
			}
		}

		sameFileLoaded := fileExists && curFile != "" && filepath.Clean(curFile) == filepath.Clean(file)
		dedicatedAlreadyLive := s.backendFactory != nil && alreadyHasDedicated &&
			(targetID == mainSessionID || sameFileLoaded || (!fileExists && (wasBound || curFile != "" || cached != nil)))

		if needHydrate && !fileExists && !dedicatedAlreadyLive {
			s.restoreDeliveries(targetID, &s.chat.msgs)
		}
		if dedicatedAlreadyLive {
			// Backend already owns this live session: never call SwitchSession/NewSessionFile.
			if sameFileLoaded {
				s.markSessionBackendBound(targetID, file)
			}
			if needHydrate && len(s.chat.msgs) == 0 {
				msgs := sc.SessionMessages()
				if len(msgs) == 0 {
					s.restoreDeliveries(targetID, &s.chat.msgs)
				}
				if len(msgs) > 0 {
					s.hydrateRestoredMessages(msgs)
					s.sess.scopeSent = true
					s.sess.mountedSig, s.sess.worktreeSig = s.sessionSigs(target)
					if s.chat.sessionLang == "" {
						s.chat.sessionLang = s.preferredLanguage()
						s.uiChinese = s.chat.sessionLang == LangZH
					}
				}
			}
			if effModel != "" || effThinking != "" {
				go func() {
					s.waitSessionReady(targetID)
					mu := s.sessionLock(targetID)
					mu.Lock()
					defer mu.Unlock()
					_ = s.applyBackendModelIfChanged(targetBackend, effModel, effThinking)
				}()
			}
		} else if fileExists {
			// Cold load (or single-backend switch) with a persisted JSONL file:
			// serialize with beginSessionInit + sessionLock so an immediate Prompt
			// waits for SwitchSession to finish instead of being aborted mid-flight.
			doneInit := s.beginSessionInit(targetID)
			go func() {
				mu := s.sessionLock(targetID)
				mu.Lock()
				defer mu.Unlock()
				defer doneInit()
				msgs, err := sc.SwitchSession(file)
				if err == nil {
					s.markSessionBackendBound(targetID, file)
					s.captureBackendInterruptedTurn(targetID, targetBackend)
					if effModel != "" || effThinking != "" {
						_ = s.applyBackendModelIfChanged(targetBackend, effModel, effThinking)
					}
					if needHydrate && (len(msgs) > 0 || s.artifactSvc != nil) {
						s.onMain(func() {
							if s.sess.activeID == targetID && len(s.chat.msgs) == 0 {
								s.hydrateRestoredMessages(msgs)
								if len(msgs) == 0 {
									return
								}
								s.sess.scopeSent = true
								s.sess.mountedSig, s.sess.worktreeSig = s.sessionSigs(s.sessionByID(targetID))
								if s.chat.sessionLang == "" {
									s.chat.sessionLang = s.preferredLanguage()
									s.uiChinese = s.chat.sessionLang == LangZH
								}
							}
						})
					}
				}
			}()
		} else if s.backendFactory == nil || (!alreadyHasDedicated && curFile == "" && !wasBound) {
			doneInit := s.beginSessionInit(targetID)
			go func() {
				mu := s.sessionLock(targetID)
				mu.Lock()
				defer mu.Unlock()
				defer doneInit()
				if nf, err := sc.NewSessionFile(targetTitle); err == nil && nf != "" {
					s.markSessionBackendBound(targetID, nf)
					s.onMain(func() {
						for i := range s.sess.records {
							if s.sess.records[i].ID == targetID {
								s.sess.records[i].SessionFile = nf
								s.saveSessions()
								break
							}
						}
					})
				} else {
					s.markSessionBackendBound(targetID, "")
				}
				if effModel != "" || effThinking != "" {
					_ = s.applyBackendModelIfChanged(targetBackend, effModel, effThinking)
				}
			}()
		} else {
			if effModel != "" || effThinking != "" {
				go func() {
					s.waitSessionReady(targetID)
					mu := s.sessionLock(targetID)
					mu.Lock()
					defer mu.Unlock()
					_ = s.applyBackendModelIfChanged(targetBackend, effModel, effThinking)
				}()
			}
		}
	} else {
		if cached == nil {
			s.restoreDeliveries(targetID, &s.chat.msgs)
		}
		if targetBackend != nil && (effModel != "" || effThinking != "") {
			_ = s.applyBackendModelIfChanged(targetBackend, effModel, effThinking)
		}
	}

	s.rankChips()
	s.syncSessionSuggestions()
	s.bumpAnyActivity() // the open session changed
	s.focusInput = true
	s.invalidate()
}

// deleteSideChat deletes a Side Chat thread and closes its dedicated runtime.
// Unbound side chats NEVER precipitate into any Project; bound side chats with
// >= 4 turns may quietly distill takeaways into their mounted Project.
func (s *Shell) deleteSideChat(id string) (string, error) {
	if id == "" || id == mainSessionID {
		return "", fmt.Errorf("cannot delete main session")
	}
	idx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	if idx < 0 {
		return "", fmt.Errorf("session not found: %s", id)
	}
	rec := s.sess.records[idx]
	mounts := normalizedMounts(&rec)
	transcript := s.collectSessionTranscript(id, rec)

	// The worktree goes first: if its work cannot be backed up, nothing else
	// about the session is torn down.
	s.closeSessionRuntime(id)
	var backupPatchPath string
	wtNote := ""
	if strings.TrimSpace(rec.WorktreePath) != "" {
		cleanup, err := s.cleanupSessionWorktree(rec)
		backupPatchPath = cleanup.patchPath
		if err != nil {
			msg := fmt.Sprintf(s.tr("未删除旁聊：worktree 备份失败，已保留 %s（%v）", "Side chat not deleted: worktree backup failed, kept %s (%v)"), rec.WorktreePath, err)
			log.Printf("sessions: %s", msg)
			s.notifyWorkspaceCard(msg)
			s.invalidate()
			return backupPatchPath, err
		}
		wtNote = cleanup.describe(s)
	}
	delete(s.sess.deleteArmed, id)

	if isSyncedRec(&rec) {
		s.deleteSyncedThread(rec.ServerID)
		transcript = "" // a synced thread's words are not copied into project notes
	}
	if !rec.Promoted && len(mounts) > 0 && rec.MsgCount >= 4 && s.mem != nil && s.distiller != nil && transcript != "" {
		boundSlug := mounts[0]
		go func(r SessionRecord, tr, targetSlug string) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			// Prefer projects/<slug>/ when targetSlug is a Project space instead
			// of writing to legacy events/.
			if _, perr := s.mem.GetProject(targetSlug); perr == nil {
				existingOV := ""
				if rawOV, rerr := os.ReadFile(filepath.Join(s.mem.ProjectDir(targetSlug), "OVERVIEW.md")); rerr == nil {
					existingOV = strings.TrimSpace(string(rawOV))
				}
				existingNotesTail := ""
				if rawNotes, rerr := s.mem.ReadRecentNotes(targetSlug, 8, ""); rerr == nil {
					if rs := []rune(strings.TrimSpace(rawNotes)); len(rs) > 700 {
						existingNotesTail = string(rs[len(rs)-700:])
					} else {
						existingNotesTail = strings.TrimSpace(rawNotes)
					}
				}
				plan, err := s.distiller.DistillMemory(ctx, memory.DistillInput{
					SourceLabel:       "关闭旁聊自动提炼 · " + r.Title,
					BoundEvent:        targetSlug,
					ExistingOverview:  existingOV,
					ExistingNotesTail: existingNotesTail,
					AllowNewEvent:     false,
					ActiveIndex:       s.mem.ActiveIndexDigest(memory.DefaultDigestItems),
					UserProfile:       s.mem.StaticUserPrompt(),
					Transcript:        tr,
				})
				if err == nil && strings.ToLower(strings.TrimSpace(plan.Action)) != "discard" {
					note := strings.TrimSpace(plan.Note)
					if note == "" {
						note = strings.TrimSpace(plan.OverviewUpdate)
					}
					if note != "" {
						_ = s.mem.AppendProjectNote(targetSlug, "agent", "关闭旁聊自动提炼 · "+r.Title, note)
					}
				}
				return
			}
			existingOV := ""
			existingNotesTail := ""
			existingOV, _, _ = s.mem.Read("event", targetSlug)
			if rawNotes, _, err := s.mem.Read("event_notes", targetSlug); err == nil {
				if rs := []rune(strings.TrimSpace(rawNotes)); len(rs) > 700 {
					existingNotesTail = string(rs[len(rs)-700:])
				} else {
					existingNotesTail = strings.TrimSpace(rawNotes)
				}
			}
			plan, err := s.distiller.DistillMemory(ctx, memory.DistillInput{
				SourceLabel:       "关闭旁聊自动提炼 · " + r.Title,
				BoundEvent:        targetSlug,
				ExistingOverview:  existingOV,
				ExistingNotesTail: existingNotesTail,
				AllowNewEvent:     false,
				ActiveIndex:       s.mem.ActiveIndexDigest(memory.DefaultDigestItems),
				UserProfile:       s.mem.StaticUserPrompt(),
				Transcript:        tr,
			})
			if err == nil {
				allowMerge := existingOV != "" && memory.SanitizeSlug(plan.EventSlug) == targetSlug
				_, _ = s.mem.ApplyDistillPlanWithMerge(plan, false, allowMerge)
			}
		}(rec, transcript, boundSlug)
	}

	wasActive := s.sess.activeID == id
	if wasActive {
		s.switchSession(mainSessionID)
	}
	idx = slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == id })
	if idx >= 0 {
		s.sess.records = slices.Delete(s.sess.records, idx, idx+1)
	}
	delete(s.sess.cache, id)
	s.activityForget(id)
	delete(s.sess.compactingBySess, id)
	delete(s.sess.postCompactionBySess, id)
	delete(s.sess.lastCompactAtBySess, id)
	delete(s.sess.compactionQueues, id)
	delete(s.sess.compactFlushGenBySess, id)
	delete(s.sess.compactStartToasted, id)
	delete(s.sess.compactEndToasted, id)
	s.syncLegacyCompactionMirror()
	var cleanupErr error
	if rec.SessionFile != "" {
		if err := os.Remove(rec.SessionFile); err != nil && !os.IsNotExist(err) {
			cleanupErr = err
		}
	}
	// Remove orphaned <workspace>/sessions/<id>/ directory cleanly.
	if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		if slug := memory.SanitizeSlug(id); slug != "" && slug != mainSessionID {
			if err := os.RemoveAll(filepath.Join(s.mem.Root(), "sessions", slug)); err != nil && cleanupErr == nil {
				cleanupErr = err
			}
		}
		if id != "" && id != mainSessionID && !strings.ContainsAny(id, "/\\") && id != "." && id != ".." {
			if err := os.RemoveAll(filepath.Join(s.mem.Root(), "sessions", id)); err != nil && cleanupErr == nil {
				cleanupErr = err
			}
		}
	}
	// Remove orphaned SQLite transcript rows from state.db.
	if s.sessDB != nil {
		if _, err := s.sessDB.DeleteSession(id); err != nil && cleanupErr == nil {
			cleanupErr = err
		}
	}
	s.saveSessions()
	if cleanupErr != nil {
		s.invalidate()
		return backupPatchPath, cleanupErr
	}
	msg := s.tr("已删除旁聊（沉淀记忆已保留）", "Side chat deleted (saved memory kept)")
	if wtNote != "" {
		msg += s.tr("；", "; ") + wtNote
	}
	s.notifyWorkspaceCard(msg)
	s.invalidate()
	return backupPatchPath, nil
}

func (s *Shell) notifyWorkspaceCard(msg string) {
	if f := s.frags.byID("builtin:workspace"); f != nil {
		f.cardToast(msg, nil)
		return
	}
	s.toast(msg)
}

func (s *Shell) collectSessionTranscript(id string, rec SessionRecord) string {
	var msgs []*message
	if id == s.sess.activeID {
		msgs = s.chat.msgs
	} else if c := s.sess.cache[id]; c != nil {
		msgs = c.msgs
	}
	var lines []string
	for _, m := range msgs {
		if m.role != roleUser && m.role != roleAgent {
			continue
		}
		t := strings.TrimSpace(strings.ReplaceAll(m.text, "\n", " "))
		if t == "" {
			continue
		}
		if r := []rune(t); len(r) > 220 {
			t = string(r[:220]) + "…"
		}
		prefix := "助理"
		if m.role == roleUser {
			prefix = "我"
		}
		lines = append(lines, fmt.Sprintf("- %s：%s", prefix, t))
	}
	if len(lines) > 16 {
		lines = lines[len(lines)-16:]
	}
	if len(lines) == 0 && rec.Preview != "" {
		lines = append(lines, "- "+rec.Preview)
	}
	return strings.Join(lines, "\n")
}

// promoteSideChatToMemory runs boundary distillation on a Side Chat (using the
// fast Flash distiller when configured, or clean deterministic fallback offline)
// and persists the result into the linked Event's L1/L2 files or daily log.
func (s *Shell) promoteSideChatToMemory(id string) {
	if s.mem == nil {
		return
	}
	var rec *SessionRecord
	for i := range s.sess.records {
		if s.sess.records[i].ID == id {
			rec = &s.sess.records[i]
			break
		}
	}
	if rec == nil {
		return
	}
	transcript := s.collectSessionTranscript(id, *rec)
	if transcript == "" {
		s.toast(s.tr("这条旁聊还没有可沉淀的内容", "Nothing to save from this side chat yet"))
		return
	}
	rec.Promoted = true
	if s.sessDB != nil {
		_ = s.sessDB.MarkSessionPromoted(rec.ID, normalizedMounts(rec))
	}
	s.saveSessions()

	if s.distiller != nil {
		rCopy := *rec
		s.notifyWorkspaceCard(s.tr("正在后台沉淀要点…", "Distilling side chat…"))
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			existingOV := ""
			existingNotesTail := ""
			if rCopy.Project != "" {
				existingOV, _, _ = s.mem.Read("event", rCopy.Project)
				if rawNotes, _, err := s.mem.Read("event_notes", rCopy.Project); err == nil {
					if rs := []rune(strings.TrimSpace(rawNotes)); len(rs) > 700 {
						existingNotesTail = string(rs[len(rs)-700:])
					} else {
						existingNotesTail = strings.TrimSpace(rawNotes)
					}
				}
			}
			plan, err := s.distiller.DistillMemory(ctx, memory.DistillInput{
				SourceLabel:       "旁聊沉淀 · " + rCopy.Title,
				BoundEvent:        rCopy.Project,
				ExistingOverview:  existingOV,
				ExistingNotesTail: existingNotesTail,
				AllowNewEvent:     true,
				ActiveIndex:       s.mem.ActiveIndexDigest(memory.DefaultDigestItems),
				UserProfile:       s.mem.StaticUserPrompt(),
				Transcript:        transcript,
			})
			if err == nil {
				allowMerge := existingOV != "" && memory.SanitizeSlug(plan.EventSlug) == rCopy.Project
				if summary, aerr := s.mem.ApplyDistillPlanWithMerge(plan, true, allowMerge); aerr == nil {
					toastMsg := s.localizeDistillToast(summary, rCopy.Title)
					s.onMain(func() {
						s.notifyWorkspaceCard(toastMsg)
					})
					return
				}
			}
			// Graceful deterministic fallback if distiller failed/timed out.
			s.onMain(func() {
				s.promoteSideChatDeterministic(rCopy, transcript)
			})
		}()
		return
	}

	s.promoteSideChatDeterministic(*rec, transcript)
}

func (s *Shell) promoteSideChatDeterministic(rec SessionRecord, transcript string) {
	note := fmt.Sprintf("**旁聊沉淀：%s**\n%s", rec.Title, transcript)
	scope, name := "daily", "today"
	if rec.Project != "" {
		scope, name = "event", rec.Project
	}
	if _, err := s.mem.Append(scope, name, note); err != nil {
		s.notifyWorkspaceCard(s.tr("沉淀失败：", "Save failed: ") + err.Error())
		return
	}
	if rec.Project != "" {
		s.notifyWorkspaceCard(s.tr("已沉淀到事项笔记", "Saved to event notes"))
	} else {
		s.notifyWorkspaceCard(s.tr("已沉淀到今日杂事日志", "Saved to today's daily log"))
	}
	s.invalidate()
}

func (s *Shell) localizeDistillToast(summary, fallbackTitle string) string {
	if !s.isZH() {
		return "Saved to memory · " + summary
	}
	resolveTitle := func(slug string) string {
		slug = strings.TrimSpace(slug)
		if s.mem != nil && slug != "" {
			for _, ev := range s.mem.List().Events {
				if ev.Name == slug && ev.Title != "" {
					return ev.Title
				}
			}
		}
		if strings.TrimSpace(fallbackTitle) != "" {
			return strings.TrimSpace(fallbackTitle)
		}
		return slug
	}
	switch {
	case strings.HasPrefix(summary, "updated event "):
		t := resolveTitle(strings.TrimPrefix(summary, "updated event "))
		return "已沉淀到「" + t + "」✓"
	case strings.HasPrefix(summary, "created event "):
		t := resolveTitle(strings.TrimPrefix(summary, "created event "))
		return "已新建并沉淀到「" + t + "」✓"
	case strings.Contains(summary, "daily"):
		return "已沉淀到今日杂事日志 ✓"
	case strings.Contains(summary, "USER.md"):
		return "已更新个人画像 ✓"
	case strings.HasPrefix(summary, "discarded"):
		return "无新增持久要点，已跳过"
	default:
		return "已沉淀到记忆库 ✓"
	}
}

func (s *Shell) toggleWorkspaceCard() {
	if f := s.frags.byID("builtin:workspace"); f != nil {
		s.closeFragment(f, "user")
		return
	}
	s.openFragment("builtin:workspace", nil, "user")
}

func relativeTimeShort(t, now time.Time, zh bool) string {
	if t.IsZero() {
		return ""
	}
	d := now.Sub(t)
	if d < time.Minute {
		if zh {
			return "刚刚"
		}
		return "now"
	}
	if d < time.Hour {
		m := int(d.Minutes())
		if zh {
			return fmt.Sprintf("%d分钟前", m)
		}
		return fmt.Sprintf("%dm", m)
	}
	if d < 24*time.Hour {
		h := int(d.Hours())
		if zh {
			return fmt.Sprintf("%d小时前", h)
		}
		return fmt.Sprintf("%dh", h)
	}
	return t.Format("01/02")
}
