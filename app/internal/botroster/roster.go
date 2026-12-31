package botroster

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

var (
	ErrBotNotFound          = errors.New("bot not found")
	ErrCannotDeleteMain     = errors.New("cannot delete main chief bot")
	ErrMainCannotBePrivate  = errors.New("main chief bot cannot be marked private")
	ErrMainPromptProtected  = errors.New("main bot prompt and role are system-protected and cannot be edited")
	ErrDuplicateHandle      = errors.New("bot handle already in use")
	ErrDisjointWorkspaceReq = errors.New("private bot workspace overlaps with an existing workspace")
)

// RoomMembershipChecker reports whether roomID is active (not dissolved) AND
// botID is currently a member of roomID.
type RoomMembershipChecker func(roomID, botID string) bool

// threadBinding tracks an ephemeral or room-scoped logical thread's active session
// and历史 segment rollover chain without polluting the Bot's foreground chat.
type threadBinding struct {
	LogicalAddr   string        `json:"logical_addr"`
	BotID         string        `json:"bot_id"`
	RoomID        string        `json:"room_id,omitempty"`
	WorkID        string        `json:"work_id,omitempty"`
	ActiveSession string        `json:"active_session"`
	Segments      []SegmentMeta `json:"segments,omitempty"`
	Terminated    bool          `json:"terminated,omitempty"`
}

type rosterDisk struct {
	Bots        []BotProfile             `json:"bots"`
	TaskThreads map[string]threadBinding `json:"task_threads,omitempty"`
	RoomThreads map[string]threadBinding `json:"room_threads,omitempty"`
}

// CreateBotRequest holds fields for creating a new specialist Bot.
type CreateBotRequest struct {
	ID             string
	Name           string
	Handle         string
	AvatarSeed     string
	Mascot         string // one of Mascots; "" picks by ID
	Runner         string // "local" (default) | "cloud" (immutable after creation)
	Role           string
	SystemPrompt   string
	Private        bool
	Model          string
	Thinking       string
	WorkDir        string
	PermissionMode string
	MCPStates      map[string]CapabilityState
	SkillStates    map[string]CapabilityState
	ScopeKey       string
	Exposure       string
	DailyExtLimit  int
}

// UpdateBotPatch specifies optional updates to an existing BotProfile.
type UpdateBotPatch struct {
	Name           *string
	Handle         *string
	AvatarSeed     *string
	Mascot         *string
	Role           *string
	SystemPrompt   *string
	Private        *bool
	Model          *string
	Thinking       *string
	WorkDir        *string
	PermissionMode *string
	MCPStates      map[string]CapabilityState
	SkillStates    map[string]CapabilityState
	ScopeKey       *string
	Exposure       *string
	DailyExtLimit  *int
}

// Options configures a Roster instance.
type Options struct {
	StateDir        string
	PrivateBotsRoot string // defaults to ~/.agent_lite/private-bots
	MainName        string // defaults to ResolveMachineAgentName()
	GlobalWorkspace string // optional host workspace root for disjointness checks
	RoomChecker     RoomMembershipChecker
	OnStopBot       func(botID string) // cascade callback to stop open coord works
}

// Roster manages persistent BotProfiles, logical session mappings, and private
// workspace disjointness validation.
type Roster struct {
	mu              sync.RWMutex
	stateDir        string
	filePath        string
	privateRoot     string
	globalWorkspace string
	bots            map[string]*BotProfile
	taskThreads     map[string]threadBinding // workID -> binding
	roomThreads     map[string]threadBinding // roomID+":"+botID -> binding
	roomChecker     RoomMembershipChecker
	onStopBot       func(botID string)
}

// DefaultPrivateBotsRoot returns ~/.agent_lite/private-bots.
func DefaultPrivateBotsRoot() string {
	if env := strings.TrimSpace(os.Getenv("AGENT_LITE_PRIVATE_BOTS_ROOT")); env != "" {
		return env
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return filepath.Join(".agent_lite", "private-bots")
	}
	return filepath.Join(home, ".agent_lite", "private-bots")
}

// Open loads or initializes the Bot Roster from opts.StateDir.
func Open(opts Options) (*Roster, error) {
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir != "" {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return nil, fmt.Errorf("create roster state dir: %w", err)
		}
	}
	privRoot := strings.TrimSpace(opts.PrivateBotsRoot)
	if privRoot == "" {
		privRoot = DefaultPrivateBotsRoot()
	}
	mainName := strings.TrimSpace(opts.MainName)
	if mainName == "" {
		mainName = ResolveMachineAgentName()
	}

	r := &Roster{
		stateDir:        stateDir,
		privateRoot:     privRoot,
		globalWorkspace: strings.TrimSpace(opts.GlobalWorkspace),
		bots:            map[string]*BotProfile{},
		taskThreads:     map[string]threadBinding{},
		roomThreads:     map[string]threadBinding{},
		roomChecker:     opts.RoomChecker,
		onStopBot:       opts.OnStopBot,
	}
	if stateDir != "" {
		r.filePath = filepath.Join(stateDir, "bots_roster.json")
		if raw, err := os.ReadFile(r.filePath); err == nil && len(raw) > 0 {
			var disk rosterDisk
			if err := json.Unmarshal(raw, &disk); err == nil {
				for i := range disk.Bots {
					bp := disk.Bots[i].Clone()
					r.bots[bp.ID] = &bp
				}
				for k, v := range disk.TaskThreads {
					r.taskThreads[k] = v
				}
				for k, v := range disk.RoomThreads {
					r.roomThreads[k] = v
				}
			}
		}
	}
	r.ensureMainLocked(mainName)
	if err := r.saveLocked(); err != nil {
		return nil, err
	}
	return r, nil
}

// SetRoomChecker wires the live group membership checker used by ResolveLogicalSession.
func (r *Roster) SetRoomChecker(fn RoomMembershipChecker) {
	r.mu.Lock()
	r.roomChecker = fn
	r.mu.Unlock()
}

// SetOnStopBot registers the cascade hook invoked whenever a Bot is stopped or deleted.
func (r *Roster) SetOnStopBot(fn func(botID string)) {
	r.mu.Lock()
	r.onStopBot = fn
	r.mu.Unlock()
}

// PrivateBotsRoot returns the configured private-bots root directory.
func (r *Roster) PrivateBotsRoot() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.privateRoot
}

func (r *Roster) ensureMainLocked(mainName string) {
	now := time.Now().UTC()
	if strings.TrimSpace(mainName) == "" {
		mainName = ResolveMachineAgentName()
	}
	existing, ok := r.bots[MainBotID]
	if !ok || existing == nil {
		h := NormalizeHandle(mainName)
		if h == "" {
			h = "chief"
		}
		h = r.uniqueHandleLocked(h, MainBotID)
		r.bots[MainBotID] = &BotProfile{
			ID:            MainBotID,
			Name:          mainName,
			Handle:        h,
			AvatarSeed:    "chief-main",
			Role:          "Main Bot",
			SystemPrompt:  "",
			IsMain:        true,
			Private:       false,
			MCPStates:     map[string]CapabilityState{},
			SkillStates:   map[string]CapabilityState{},
			ActiveSession: MainBotID,
			ScopeKey:      ComputeScopeKey(r.globalWorkspace, ""),
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		return
	}
	existing.ID = MainBotID
	existing.IsMain = true
	existing.Private = false
	existing.Stopped = false
	// Main Bot's prompt & role are system-protected and never exposed or editable.
	existing.Role = "Main Bot"
	existing.SystemPrompt = ""
	if strings.TrimSpace(existing.Name) == "" {
		existing.Name = mainName
	}
	if strings.TrimSpace(existing.Handle) == "" {
		h := NormalizeHandle(existing.Name)
		if h == "" {
			h = "chief"
		}
		existing.Handle = r.uniqueHandleLocked(h, MainBotID)
	}
	if strings.TrimSpace(existing.ActiveSession) == "" {
		existing.ActiveSession = MainBotID
	}
	if existing.MCPStates == nil {
		existing.MCPStates = map[string]CapabilityState{}
	}
	if existing.SkillStates == nil {
		existing.SkillStates = map[string]CapabilityState{}
	}
	if strings.TrimSpace(existing.ScopeKey) == "" {
		existing.ScopeKey = ComputeScopeKey(existing.WorkDir, "")
	}
}

// SyncMainName updates the Main Chief Bot's display name (and refreshes its
// handle if not customized away from the prior name) when settings change.
func (r *Roster) SyncMainName(name string) BotProfile {
	n := strings.TrimSpace(name)
	if n == "" {
		n = ResolveMachineAgentName()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensureMainLocked(n)
	m := r.bots[MainBotID]
	oldAuto := NormalizeHandle(m.Name)
	m.Name = n
	if m.Handle == "" || m.Handle == oldAuto || m.Handle == "agent-lite" {
		nh := NormalizeHandle(n)
		if nh == "" {
			nh = "chief"
		}
		m.Handle = r.uniqueHandleLocked(nh, MainBotID)
	}
	m.UpdatedAt = time.Now().UTC()
	_ = r.saveLocked()
	return m.Clone()
}

func (r *Roster) uniqueHandleLocked(base, selfID string) string {
	if base == "" {
		base = "bot"
	}
	taken := func(cand string) bool {
		for id, b := range r.bots {
			if id != selfID && strings.EqualFold(b.Handle, cand) {
				return true
			}
		}
		return false
	}
	if !taken(base) {
		return base
	}
	for i := 2; i < 1000; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken(cand) {
			return cand
		}
	}
	return base + "-" + selfID
}

func (r *Roster) saveLocked() error {
	if r.filePath == "" {
		return nil
	}
	disk := rosterDisk{
		Bots:        make([]BotProfile, 0, len(r.bots)),
		TaskThreads: r.taskThreads,
		RoomThreads: r.roomThreads,
	}
	ids := make([]string, 0, len(r.bots))
	for id := range r.bots {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool {
		if ids[i] == MainBotID {
			return true
		}
		if ids[j] == MainBotID {
			return false
		}
		return ids[i] < ids[j]
	})
	for _, id := range ids {
		disk.Bots = append(disk.Bots, r.bots[id].Clone())
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	tmp := r.filePath + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, r.filePath)
}

// List returns all bots ordered with Main Chief first. When includePrivate is
// false (e.g. for list_bots tool calls from peer bots), all Private bots are omitted.
func (r *Roster) List(includePrivate bool) []BotProfile {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]BotProfile, 0, len(r.bots))
	for _, b := range r.bots {
		if !includePrivate && b.Private {
			continue
		}
		out = append(out, b.Clone())
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsMain != out[j].IsMain {
			return out[i].IsMain
		}
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// Get looks up a Bot by ID, @Handle, or exact Name. When allowPrivate is false,
// Private bots behave as non-existent (complete invisibility to peer bots).
func (r *Roster) Get(idOrHandle string, allowPrivate bool) (BotProfile, bool) {
	q := strings.TrimSpace(idOrHandle)
	if q == "" {
		return BotProfile{}, false
	}
	qNoAt := strings.TrimLeft(q, "@＠")
	normH := NormalizeHandle(qNoAt)

	r.mu.RLock()
	defer r.mu.RUnlock()

	if b, ok := r.bots[qNoAt]; ok && b != nil {
		if !allowPrivate && b.Private {
			return BotProfile{}, false
		}
		return b.Clone(), true
	}
	for _, b := range r.bots {
		if !allowPrivate && b.Private {
			continue
		}
		if (normH != "" && strings.EqualFold(b.Handle, normH)) || strings.EqualFold(b.Name, qNoAt) {
			return b.Clone(), true
		}
	}
	return BotProfile{}, false
}

// Create provisions a new specialist BotProfile (with private workspace
// symlink-evaluated disjointness validation when req.Private is true).
func (r *Roster) Create(req CreateBotRequest) (BotProfile, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return BotProfile{}, fmt.Errorf("bot name is required")
	}
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = NewBotID()
	}
	if id == MainBotID && req.Private {
		return BotProfile{}, ErrMainCannotBePrivate
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.bots[id]; exists {
		return BotProfile{}, fmt.Errorf("bot %q already exists", id)
	}

	handle := NormalizeHandle(req.Handle)
	if handle == "" {
		handle = NormalizeHandle(name)
	}
	if handle == "" {
		handle = id
	}
	if strings.TrimSpace(req.Handle) != "" {
		for _, b := range r.bots {
			if strings.EqualFold(b.Handle, handle) {
				return BotProfile{}, fmt.Errorf("%w: @%s", ErrDuplicateHandle, handle)
			}
		}
	} else {
		handle = r.uniqueHandleLocked(handle, id)
	}

	workDir := strings.TrimSpace(req.WorkDir)
	if req.Private {
		privWS, err := r.prepareDisjointPrivateWorkspaceLocked(id)
		if err != nil {
			return BotProfile{}, err
		}
		workDir = privWS
	} else if workDir != "" {
		if err := r.ensureNotInsidePrivateRootLocked(workDir); err != nil {
			return BotProfile{}, err
		}
	}

	now := time.Now().UTC()
	seed := strings.TrimSpace(req.AvatarSeed)
	if seed == "" {
		seed = id
	}
	mcpStates := map[string]CapabilityState{}
	for k, v := range req.MCPStates {
		if strings.TrimSpace(k) != "" {
			mcpStates[strings.TrimSpace(k)] = ParseCapabilityState(string(v))
		}
	}
	skillStates := map[string]CapabilityState{}
	for k, v := range req.SkillStates {
		if strings.TrimSpace(k) != "" {
			skillStates[strings.TrimSpace(k)] = ParseCapabilityState(string(v))
		}
	}

	activeSess := "sess-" + id + "-p1"
	if id == MainBotID {
		activeSess = MainBotID
	}
	runner := NormalizeRunner(req.Runner)
	if id == MainBotID || req.Private {
		runner = RunnerLocal
	}
	exposure := NormalizeExposure(req.Exposure)
	if req.Private {
		exposure = ExposureNone
	}
	bp := &BotProfile{
		ID:             id,
		Name:           name,
		Handle:         handle,
		AvatarSeed:     seed,
		Mascot:         NormalizeMascot(req.Mascot),
		Runner:         runner,
		Exposure:       exposure,
		DailyExtLimit:  req.DailyExtLimit,
		Role:           strings.TrimSpace(req.Role),
		SystemPrompt:   strings.TrimSpace(req.SystemPrompt),
		IsMain:         id == MainBotID,
		Private:        req.Private,
		Model:          strings.TrimSpace(req.Model),
		Thinking:       strings.TrimSpace(req.Thinking),
		WorkDir:        workDir,
		PermissionMode: strings.TrimSpace(req.PermissionMode),
		MCPStates:      mcpStates,
		SkillStates:    skillStates,
		ActiveSession:  activeSess,
		ScopeKey:       ComputeScopeKey(workDir, req.ScopeKey),
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	r.bots[id] = bp
	if err := r.saveLocked(); err != nil {
		delete(r.bots, id)
		return BotProfile{}, err
	}
	return bp.Clone(), nil
}

// Update modifies an existing BotProfile. Note: toggling Private is only allowed
// on non-main bots and enforces strict workspace disjointness.
func (r *Roster) Update(id string, patch UpdateBotPatch) (BotProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	bp, ok := r.bots[strings.TrimSpace(id)]
	if !ok || bp == nil {
		return BotProfile{}, ErrBotNotFound
	}
	if patch.Private != nil && *patch.Private && bp.IsMain {
		return BotProfile{}, ErrMainCannotBePrivate
	}
	if patch.Handle != nil {
		nh := NormalizeHandle(*patch.Handle)
		if nh == "" {
			return BotProfile{}, fmt.Errorf("handle cannot be empty")
		}
		for otherID, other := range r.bots {
			if otherID != bp.ID && strings.EqualFold(other.Handle, nh) {
				return BotProfile{}, fmt.Errorf("%w: @%s", ErrDuplicateHandle, nh)
			}
		}
		bp.Handle = nh
	}
	if patch.Name != nil {
		if n := strings.TrimSpace(*patch.Name); n != "" {
			bp.Name = n
		}
	}
	if patch.AvatarSeed != nil {
		bp.AvatarSeed = strings.TrimSpace(*patch.AvatarSeed)
	}
	if patch.Mascot != nil {
		bp.Mascot = NormalizeMascot(*patch.Mascot)
	}
	if patch.Role != nil {
		if bp.IsMain {
			return BotProfile{}, ErrMainPromptProtected
		}
		bp.Role = strings.TrimSpace(*patch.Role)
	}
	if patch.SystemPrompt != nil {
		if bp.IsMain {
			return BotProfile{}, ErrMainPromptProtected
		}
		bp.SystemPrompt = strings.TrimSpace(*patch.SystemPrompt)
	}
	if patch.Model != nil {
		bp.Model = strings.TrimSpace(*patch.Model)
	}
	if patch.Thinking != nil {
		bp.Thinking = strings.TrimSpace(*patch.Thinking)
	}
	if patch.PermissionMode != nil {
		bp.PermissionMode = strings.TrimSpace(*patch.PermissionMode)
	}
	if patch.Private != nil {
		if *patch.Private && !bp.Private {
			privWS, err := r.prepareDisjointPrivateWorkspaceLocked(bp.ID)
			if err != nil {
				return BotProfile{}, err
			}
			bp.Private = true
			bp.Exposure = ExposureNone
			bp.WorkDir = privWS
		} else if !*patch.Private && bp.Private {
			bp.Private = false
			bp.WorkDir = ""
		}
	}
	if patch.Exposure != nil {
		if bp.Private {
			bp.Exposure = ExposureNone
		} else {
			bp.Exposure = NormalizeExposure(*patch.Exposure)
		}
	}
	if patch.DailyExtLimit != nil {
		if *patch.DailyExtLimit < 0 {
			bp.DailyExtLimit = 0
		} else {
			bp.DailyExtLimit = *patch.DailyExtLimit
		}
	}
	if patch.WorkDir != nil && !bp.Private {
		wd := strings.TrimSpace(*patch.WorkDir)
		if wd != "" {
			if err := r.ensureNotInsidePrivateRootLocked(wd); err != nil {
				return BotProfile{}, err
			}
		}
		bp.WorkDir = wd
	}
	if patch.MCPStates != nil {
		if bp.MCPStates == nil {
			bp.MCPStates = map[string]CapabilityState{}
		}
		for k, v := range patch.MCPStates {
			if strings.TrimSpace(k) != "" {
				bp.MCPStates[strings.TrimSpace(k)] = ParseCapabilityState(string(v))
			}
		}
	}
	if patch.SkillStates != nil {
		if bp.SkillStates == nil {
			bp.SkillStates = map[string]CapabilityState{}
		}
		for k, v := range patch.SkillStates {
			if strings.TrimSpace(k) != "" {
				bp.SkillStates[strings.TrimSpace(k)] = ParseCapabilityState(string(v))
			}
		}
	}
	if patch.ScopeKey != nil {
		bp.ScopeKey = ComputeScopeKey(bp.WorkDir, *patch.ScopeKey)
	} else {
		bp.ScopeKey = ComputeScopeKey(bp.WorkDir, "")
	}
	bp.UpdatedAt = time.Now().UTC()
	if err := r.saveLocked(); err != nil {
		return BotProfile{}, err
	}
	return bp.Clone(), nil
}

// Stop marks a non-main Bot stopped, terminates its ephemeral task threads, and
// invokes the cascade OnStopBot hook so open coordination works/waits settle cleanly.
func (r *Roster) Stop(id string) (BotProfile, error) {
	r.mu.Lock()
	bp, ok := r.bots[strings.TrimSpace(id)]
	if !ok || bp == nil {
		r.mu.Unlock()
		return BotProfile{}, ErrBotNotFound
	}
	if !bp.IsMain {
		bp.Stopped = true
	}
	bp.UpdatedAt = time.Now().UTC()
	for wid, tb := range r.taskThreads {
		if tb.BotID == bp.ID {
			tb.Terminated = true
			r.taskThreads[wid] = tb
		}
	}
	_ = r.saveLocked()
	cp := bp.Clone()
	hook := r.onStopBot
	r.mu.Unlock()

	if hook != nil {
		hook(cp.ID)
	}
	return cp, nil
}

// Resume clears Stopped on a BotProfile so it can accept new messages again.
func (r *Roster) Resume(id string) (BotProfile, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	bp, ok := r.bots[strings.TrimSpace(id)]
	if !ok || bp == nil {
		return BotProfile{}, ErrBotNotFound
	}
	bp.Stopped = false
	bp.UpdatedAt = time.Now().UTC()
	if err := r.saveLocked(); err != nil {
		return BotProfile{}, err
	}
	return bp.Clone(), nil
}

// Delete removes a specialist BotProfile (rejecting "main") and cascades stop cleanup.
func (r *Roster) Delete(id string) error {
	target := strings.TrimSpace(id)
	if target == MainBotID {
		return ErrCannotDeleteMain
	}
	r.mu.Lock()
	bp, ok := r.bots[target]
	if !ok || bp == nil {
		r.mu.Unlock()
		return ErrBotNotFound
	}
	delete(r.bots, target)
	for wid, tb := range r.taskThreads {
		if tb.BotID == target {
			delete(r.taskThreads, wid)
		}
	}
	for rk, tb := range r.roomThreads {
		if tb.BotID == target {
			delete(r.roomThreads, rk)
		}
	}
	err := r.saveLocked()
	hook := r.onStopBot
	r.mu.Unlock()

	if hook != nil {
		hook(target)
	}
	return err
}

// RegisterTaskThread binds task:<workId> to an isolated physical sessionId.
func (r *Roster) RegisterTaskThread(workID, botID, sessionID string) string {
	wid := strings.TrimSpace(workID)
	bid := strings.TrimSpace(botID)
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = "task-" + wid + "-p1"
	}
	r.mu.Lock()
	r.taskThreads[wid] = threadBinding{
		LogicalAddr:   FormatTaskAddr(wid),
		BotID:         bid,
		WorkID:        wid,
		ActiveSession: sid,
		Terminated:    false,
	}
	_ = r.saveLocked()
	r.mu.Unlock()
	return sid
}

// TerminateTaskThread marks task:<workId> settled/destroyed. Subsequent
// ResolveLogicalSession("task:<workId>") calls strictly return ("", false).
func (r *Roster) TerminateTaskThread(workID string) {
	wid := strings.TrimSpace(workID)
	r.mu.Lock()
	if tb, ok := r.taskThreads[wid]; ok {
		tb.Terminated = true
		r.taskThreads[wid] = tb
		_ = r.saveLocked()
	}
	r.mu.Unlock()
}

// RegisterRoomThread binds room:<roomId>:<botId> to a member-exclusive room sessionId.
func (r *Roster) RegisterRoomThread(roomID, botID, sessionID string) string {
	rid := strings.TrimSpace(roomID)
	bid := strings.TrimSpace(botID)
	key := rid + ":" + bid
	r.mu.Lock()
	defer r.mu.Unlock()
	if existing, ok := r.roomThreads[key]; ok && !existing.Terminated && existing.ActiveSession != "" {
		return existing.ActiveSession
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = fmt.Sprintf("room-%s-%s-p1", rid, bid)
	}
	r.roomThreads[key] = threadBinding{
		LogicalAddr:   FormatRoomAddr(rid, bid),
		BotID:         bid,
		RoomID:        rid,
		ActiveSession: sid,
		Terminated:    false,
	}
	_ = r.saveLocked()
	return sid
}

// RemoveRoomThread invalidates room:<roomId>:<botId> when a Bot leaves a group.
func (r *Roster) RemoveRoomThread(roomID, botID string) {
	key := strings.TrimSpace(roomID) + ":" + strings.TrimSpace(botID)
	r.mu.Lock()
	if tb, ok := r.roomThreads[key]; ok {
		tb.Terminated = true
		r.roomThreads[key] = tb
		_ = r.saveLocked()
	}
	r.mu.Unlock()
}

// DissolveRoomThreads invalidates all room:<roomId>:* sessions when a group is dissolved.
func (r *Roster) DissolveRoomThreads(roomID string) {
	prefix := strings.TrimSpace(roomID) + ":"
	r.mu.Lock()
	changed := false
	for k, tb := range r.roomThreads {
		if strings.HasPrefix(k, prefix) && !tb.Terminated {
			tb.Terminated = true
			r.roomThreads[k] = tb
			changed = true
		}
	}
	if changed {
		_ = r.saveLocked()
	}
	r.mu.Unlock()
}

// ResolveLogicalSession resolves a logical address ("main", "foreground:<botId>",
// "task:<workId>", "room:<roomId>:<botId>") to its active underlying sessionId.
//
// CRITICAL INVARIANT (No Cross-Context Fallback):
// If a "task:<workId>" has terminated/settled or does not exist, OR if a
// "room:<roomId>:<botId>" belongs to a dissolved room or a Bot no longer in that
// room, ResolveLogicalSession MUST strictly return ("", false) and NEVER fall
// back to "foreground:<botId>" (zero private-chat callback pollution).
func (r *Roster) ResolveLogicalSession(addr string) (sessionID string, ok bool) {
	parsed, err := ParseLogicalAddress(addr)
	if err != nil {
		return "", false
	}

	r.mu.RLock()
	checker := r.roomChecker
	switch parsed.Kind {
	case AddrKindMain:
		bp := r.bots[MainBotID]
		r.mu.RUnlock()
		if bp == nil {
			return MainBotID, true
		}
		if bp.ActiveSession == "" {
			return MainBotID, true
		}
		return bp.ActiveSession, true

	case AddrKindForeground:
		bp, exists := r.bots[parsed.BotID]
		r.mu.RUnlock()
		if !exists || bp == nil || bp.Stopped {
			return "", false
		}
		return bp.ActiveSession, bp.ActiveSession != ""

	case AddrKindTask:
		tb, exists := r.taskThreads[parsed.WorkID]
		var botStopped bool
		if exists && tb.BotID != "" {
			if bp := r.bots[tb.BotID]; bp == nil || bp.Stopped {
				botStopped = true
			}
		}
		r.mu.RUnlock()
		if !exists || tb.Terminated || botStopped || tb.ActiveSession == "" {
			// STRICT NO-FALLBACK INVARIANT: never route dead task receipts to foreground:<botId>!
			return "", false
		}
		return tb.ActiveSession, true

	case AddrKindRoom:
		key := parsed.RoomID + ":" + parsed.BotID
		tb, hasBinding := r.roomThreads[key]
		bp, botExists := r.bots[parsed.BotID]
		r.mu.RUnlock()

		if !botExists || bp == nil || bp.Stopped || bp.Private {
			return "", false
		}
		if hasBinding && tb.Terminated {
			return "", false
		}
		if checker != nil {
			if !checker(parsed.RoomID, parsed.BotID) {
				// STRICT NO-FALLBACK INVARIANT: bot left room or room dissolved!
				return "", false
			}
			if hasBinding && tb.ActiveSession != "" {
				return tb.ActiveSession, true
			}
			// Lazily materialize room thread session for valid active room member.
			sid := r.RegisterRoomThread(parsed.RoomID, parsed.BotID, "")
			return sid, true
		}
		if !hasBinding || tb.ActiveSession == "" {
			return "", false
		}
		return tb.ActiveSession, true
	}
	r.mu.RUnlock()
	return "", false
}

// SegmentsForLogicalAddress returns the archived historical segments + current
// active session for any logical address.
func (r *Roster) SegmentsForLogicalAddress(addr string) (activeSession string, segments []SegmentMeta, ok bool) {
	parsed, err := ParseLogicalAddress(addr)
	if err != nil {
		return "", nil, false
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	switch parsed.Kind {
	case AddrKindMain, AddrKindForeground:
		bp := r.bots[parsed.BotID]
		if bp == nil {
			return "", nil, false
		}
		return bp.ActiveSession, slices.Clone(bp.Segments), true
	case AddrKindTask:
		tb, exists := r.taskThreads[parsed.WorkID]
		if !exists || tb.Terminated {
			return "", nil, false
		}
		return tb.ActiveSession, slices.Clone(tb.Segments), true
	case AddrKindRoom:
		tb, exists := r.roomThreads[parsed.RoomID+":"+parsed.BotID]
		if !exists || tb.Terminated {
			return "", nil, false
		}
		return tb.ActiveSession, slices.Clone(tb.Segments), true
	}
	return "", nil, false
}

// ---------- Private Bot Disjoint Workspace Validation ----------

func canonicalEvalPath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur := filepath.Clean(abs)
	var tail []string
	for {
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{eval}, tail...)
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append([]string{filepath.Base(cur)}, tail...)
		cur = parent
	}
}

func pathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ca, err1 := canonicalEvalPath(a)
	cb, err2 := canonicalEvalPath(b)
	if err1 != nil || err2 != nil {
		ca, cb = filepath.Clean(a), filepath.Clean(b)
	}
	if ca == cb {
		return true
	}
	if rel, err := filepath.Rel(ca, cb); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	if rel, err := filepath.Rel(cb, ca); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	return false
}

// ValidateDisjointPaths verifies via filepath.EvalSymlinks that candidateDir does
// not overlap (neither ancestor nor descendant) with any otherDirs.
func ValidateDisjointPaths(candidateDir string, otherDirs []string) error {
	cand, err := canonicalEvalPath(candidateDir)
	if err != nil {
		return err
	}
	for _, other := range otherDirs {
		if strings.TrimSpace(other) == "" {
			continue
		}
		if pathsOverlap(cand, other) {
			return fmt.Errorf("%w: %s overlaps %s", ErrDisjointWorkspaceReq, cand, other)
		}
	}
	return nil
}

func (r *Roster) prepareDisjointPrivateWorkspaceLocked(botID string) (string, error) {
	wsDir := filepath.Join(r.privateRoot, botID, "workspace")
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		return "", fmt.Errorf("create private bot workspace: %w", err)
	}
	evalWS, err := filepath.EvalSymlinks(wsDir)
	if err != nil {
		return "", fmt.Errorf("eval symlinks for private workspace: %w", err)
	}
	var others []string
	if r.globalWorkspace != "" {
		others = append(others, r.globalWorkspace)
	}
	for id, b := range r.bots {
		if id != botID && strings.TrimSpace(b.WorkDir) != "" {
			others = append(others, b.WorkDir)
		}
	}
	if err := ValidateDisjointPaths(evalWS, others); err != nil {
		return "", err
	}
	return evalWS, nil
}

func (r *Roster) ensureNotInsidePrivateRootLocked(workDir string) error {
	if r.privateRoot == "" || strings.TrimSpace(workDir) == "" {
		return nil
	}
	if pathsOverlap(workDir, r.privateRoot) {
		return fmt.Errorf("%w: non-private bot work_dir %s cannot overlap private-bots root %s", ErrDisjointWorkspaceReq, workDir, r.privateRoot)
	}
	return nil
}
