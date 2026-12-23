package botpool

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/botcoord"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
)

// ServiceOptions configures the unified Multi-Bot & Group Coordination Service.
type ServiceOptions struct {
	StateDir               string
	PrivateBotsRoot        string
	GlobalWorkspace        string
	MainName               string
	IdleTimeout            time.Duration
	Factory                BackendFactory
	PackCatalogProvider    func() []botroster.CapabilityPackSpec
	PackLoader             botroster.PackLoader
	ConfirmPrivateOutbound PrivateOutboundConfirmer
	OnWakeReady            func() // optional reactive wakeup callback when ready queue receives items
}

// Service unifies Roster, 5-table SQLite Coordinator, 3-way Zero-Echo Room Manager,
// and Cold/Hot SessionPool into one thread-safe runtime shared by GUI Shell,
// StudioMCP tools, control.sock IPC, and standalone Headless CLI.
type Service struct {
	Roster *botroster.Roster
	Coord  *botcoord.Coordinator
	Rooms  *botroom.Manager
	Pool   *Pool

	mu                 sync.Mutex
	stateDir           string
	capSessions        map[string]*botroster.TurnCapabilitySession
	packCatFn          func() []botroster.CapabilityPackSpec
	packLoader         botroster.PackLoader
	onWakeReady        func()
	liveWorkerAttached bool
	syncWaits          map[string]int  // callID -> tool calls blocked on it
	quietCalls         map[string]bool // callIDs whose waiting turn was stopped
}

type originSessionKey struct{}

// WithOriginSession records the conversation a cross-Bot call is made from, so
// its receipt and its pills belong there and not in the caller's main chat.
func WithOriginSession(ctx context.Context, sessionID string) context.Context {
	return context.WithValue(ctx, originSessionKey{}, strings.TrimSpace(sessionID))
}

func originSession(ctx context.Context) string {
	id, _ := ctx.Value(originSessionKey{}).(string)
	return id
}

// OpenService initializes the complete Multi-Bot persistence & runtime stack under opts.StateDir.
func OpenService(opts ServiceOptions) (*Service, error) {
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		return nil, errors.New("botpool.OpenService: StateDir is required")
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return nil, err
	}

	roster, err := botroster.Open(botroster.Options{
		StateDir:        stateDir,
		PrivateBotsRoot: opts.PrivateBotsRoot,
		MainName:        opts.MainName,
		GlobalWorkspace: opts.GlobalWorkspace,
	})
	if err != nil {
		return nil, fmt.Errorf("open bot roster: %w", err)
	}

	coord, err := botcoord.Open(botcoord.Config{
		DBPath:          filepath.Join(stateDir, "bots_coord.sqlite"),
		HandoffDir:      filepath.Join(stateDir, "handoff-results"),
		AddressResolver: roster.ResolveLogicalSession,
	})
	if err != nil {
		return nil, fmt.Errorf("open bot coordinator: %w", err)
	}
	roster.SetOnStopBot(func(botID string) {
		_ = coord.StopBotWorks(botID)
	})

	rooms, err := botroom.Open(botroom.Options{
		StateDir: stateDir,
		Roster:   roster,
		Coord:    coord,
	})
	if err != nil {
		_ = coord.Close()
		return nil, fmt.Errorf("open bot rooms: %w", err)
	}

	pool, err := New(Options{
		Roster:                 roster,
		Coord:                  coord,
		TranscriptDir:          filepath.Join(stateDir, "bot_transcripts"),
		IdleTimeout:            opts.IdleTimeout,
		KeepMainResident:       true,
		Factory:                opts.Factory,
		ConfirmPrivateOutbound: opts.ConfirmPrivateOutbound,
	})
	if err != nil {
		_ = rooms.Close()
		_ = coord.Close()
		return nil, fmt.Errorf("open bot pool: %w", err)
	}

	return &Service{
		Roster:      roster,
		Coord:       coord,
		Rooms:       rooms,
		Pool:        pool,
		stateDir:    stateDir,
		capSessions: map[string]*botroster.TurnCapabilitySession{},
		syncWaits:   map[string]int{},
		quietCalls:  map[string]bool{},
		packCatFn:   opts.PackCatalogProvider,
		packLoader:  opts.PackLoader,
		onWakeReady: opts.OnWakeReady,
	}, nil
}

// Close cleanly shuts down the session pool, FTS5 vault, and SQLite coordinator.
func (s *Service) Close() error {
	if s == nil {
		return nil
	}
	_ = s.Pool.Close()
	_ = s.Rooms.Close()
	return s.Coord.Close()
}

// SetOnWakeReady registers a reactive callback fired whenever new coordination
// work is pushed into the ready queue.
func (s *Service) SetOnWakeReady(fn func()) {
	s.mu.Lock()
	s.onWakeReady = fn
	s.mu.Unlock()
}

// SetLiveWorkerAttached marks whether an execution runtime worker is actively
// draining Coord.PopNextReady() and settling calls in real time.
func (s *Service) SetLiveWorkerAttached(on bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.liveWorkerAttached = on
	s.mu.Unlock()
}

// HasLiveWorker reports whether a live execution worker is attached.
func (s *Service) HasLiveWorker() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.liveWorkerAttached
}

// SettledCallView summarizes one settled cross-Bot call returned to a synchronous caller.
type SettledCallView struct {
	CallID         string `json:"call_id"`
	CalleeBotID    string `json:"callee_bot_id"`
	CalleeName     string `json:"callee_name,omitempty"`
	Status         string `json:"status"`
	DeliveryStatus string `json:"delivery_status"`
	ResultSummary  string `json:"result_summary"`
	ResultRef      string `json:"result_ref,omitempty"`
}

// WaitCallsSettled blocks until all specified callIDs reach a terminal status
// ('done', 'failed', or 'stopped') or ctx expires (capped at 60s).
//
// Results it returns are marked read. Results it gives up on stay unread and
// wake the caller when they arrive, see DeliversLate.
func (s *Service) WaitCallsSettled(ctx context.Context, callIDs []string) ([]SettledCallView, error) {
	return s.waitCallsSettled(ctx, callIDs, 60*time.Second)
}

func (s *Service) waitCallsSettled(ctx context.Context, callIDs []string, limit time.Duration) (views []SettledCallView, err error) {
	if s == nil || s.Coord == nil || len(callIDs) == 0 {
		return nil, nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	s.addSyncWait(callIDs, 1)
	defer func() {
		if err == nil {
			_ = s.Coord.MarkResultsRead(callIDs)
			s.addSyncWait(callIDs, -1)
			return
		}
		if ctx.Err() != nil {
			s.quiet(callIDs) // the turn was stopped: do not start another one
			s.addSyncWait(callIDs, -1)
			return
		}
		// A result may have come in after the last look but before this wait
		// ended, when the worker still left it to us.
		s.addSyncWait(callIDs, -1)
		if woke, rerr := s.Coord.RequeueUnread(callIDs); rerr == nil && woke {
			s.notifyWake()
		}
	}()

	tk := time.NewTicker(40 * time.Millisecond)
	defer tk.Stop()

	db := s.Coord.DB()
	for {
		out := make([]SettledCallView, 0, len(callIDs))
		allDone := true
		for _, cid := range callIDs {
			cid = strings.TrimSpace(cid)
			if cid == "" {
				continue
			}
			var v SettledCallView
			err := db.QueryRow(`
				SELECT call_id, callee_bot_id, status, delivery_status, result_summary, result_ref
				FROM calls WHERE call_id = ?`, cid).Scan(
				&v.CallID, &v.CalleeBotID, &v.Status, &v.DeliveryStatus, &v.ResultSummary, &v.ResultRef)
			if err != nil {
				allDone = false
				break
			}
			if v.Status != "done" && v.Status != "failed" && v.Status != "stopped" {
				allDone = false
				break
			}
			if bp, ok := s.Roster.Get(v.CalleeBotID, true); ok {
				v.CalleeName = bp.Name
			}
			out = append(out, v)
		}
		if allDone {
			return out, nil
		}
		select {
		case <-waitCtx.Done():
			return out, waitCtx.Err()
		case <-tk.C:
		}
	}
}

// SetPackRuntime wires the global capability pack catalog & dynamic loader.
func (s *Service) SetPackRuntime(catFn func() []botroster.CapabilityPackSpec, loader botroster.PackLoader) {
	s.mu.Lock()
	s.packCatFn = catFn
	s.packLoader = loader
	s.capSessions = map[string]*botroster.TurnCapabilitySession{}
	s.mu.Unlock()
}

func (s *Service) addSyncWait(callIDs []string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range callIDs {
		id = strings.TrimSpace(id)
		if s.syncWaits[id] += n; s.syncWaits[id] <= 0 {
			delete(s.syncWaits, id)
		}
	}
}

func (s *Service) quiet(callIDs []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range callIDs {
		s.quietCalls[strings.TrimSpace(id)] = true
	}
}

// SyncWaiting reports whether a tool call is blocked on callID and will hand
// the result to the caller itself.
func (s *Service) SyncWaiting(callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.syncWaits[strings.TrimSpace(callID)] > 0
}

// DeliversLate reports whether the result of callID should start a turn of its
// caller. It should not while a tool call still waits for it, nor when the user
// stopped the turn that waited; then the caller's next turn picks it up.
func (s *Service) DeliversLate(callID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := strings.TrimSpace(callID)
	return s.syncWaits[id] == 0 && !s.quietCalls[id]
}

func (s *Service) notifyWake() {
	s.mu.Lock()
	fn := s.onWakeReady
	s.mu.Unlock()
	if fn != nil {
		fn()
	}
}

// CapabilitySession returns (or creates) the turn-frozen capability controller for botID.
func (s *Service) CapabilitySession(botID string) (*botroster.TurnCapabilitySession, error) {
	bp, ok := s.Roster.Get(botID, true)
	if !ok {
		return nil, botroster.ErrBotNotFound
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cs, exists := s.capSessions[bp.ID]; exists {
		return cs, nil
	}
	var packs []botroster.CapabilityPackSpec
	if s.packCatFn != nil {
		packs = s.packCatFn()
	}
	cs := botroster.NewTurnCapabilitySession(bp, packs, s.packLoader)
	s.capSessions[bp.ID] = cs
	return cs, nil
}

// InvalidateCapabilitySession resets the cached TurnCapabilitySession when a Bot's
// profile or MCP/Skill state matrix is edited in UI/CLI (between turns).
func (s *Service) InvalidateCapabilitySession(botID string) {
	s.mu.Lock()
	delete(s.capSessions, strings.TrimSpace(botID))
	s.mu.Unlock()
}

// MessageBot dispatches a cross-Bot call after enforcing Private Bot invisibility
// and one-way outbound UI confirmation.
func (s *Service) MessageBot(ctx context.Context, callerBotID, callerReturnAddr, target, goal, extraCtx string, spawnTask, blockingWait bool) (botcoord.DispatchResult, error) {
	caller, callee, err := s.Pool.CheckBotCallPermission(ctx, callerBotID, target, goal)
	if err != nil {
		return botcoord.DispatchResult{}, err
	}
	if callee.Stopped {
		return botcoord.DispatchResult{}, fmt.Errorf("target bot %q (%s) is currently stopped", callee.Name, callee.ID)
	}
	res, err := s.Coord.DispatchCall(botcoord.DispatchRequest{
		CallerBotID:      caller.ID,
		CallerReturnAddr: callerReturnAddr,
		CalleeBotID:      callee.ID,
		Goal:             goal,
		Context:          extraCtx,
		SpawnTask:        spawnTask,
		BlockingWait:     blockingWait,
		OriginSession:    originSession(ctx),
	})
	if err != nil {
		return botcoord.DispatchResult{}, err
	}
	if spawnTask && !res.Coalesced && strings.HasPrefix(res.ChildAddress, "task:") {
		s.Roster.RegisterTaskThread(res.ChildWorkID, callee.ID, "")
	}
	s.notifyWake()
	return res, nil
}

// NoteBot writes a Zero-Wake asynchronous memory note (0 tokens, wake=0).
func (s *Service) NoteBot(ctx context.Context, callerBotID, target, note string) (botcoord.InboxItem, error) {
	caller, callee, err := s.Pool.CheckBotCallPermission(ctx, callerBotID, target, note)
	if err != nil {
		return botcoord.InboxItem{}, err
	}
	return s.Coord.SendNote(caller.ID, callee.ID, botroster.FormatForegroundAddr(callee.ID), note, "")
}

// PostToGroup posts either a `visible` statement (0 wakeups) or a structured
// `request` delegation (`call` envelope) into a Multi-Bot group.
func (s *Service) PostToGroup(ctx context.Context, callerBotID, groupID, message, intent string, targets []string) (botroom.LedgerEntry, []botcoord.DispatchResult, error) {
	cid := strings.TrimSpace(callerBotID)
	if cid == "" || cid == "user" {
		entry, err := s.Rooms.PostUserInvite(groupID, "User", message)
		if err == nil && len(entry.WakeTargets) > 0 {
			s.notifyWake()
		}
		return entry, nil, err
	}
	caller, ok := s.Roster.Get(cid, true)
	if !ok {
		return botroom.LedgerEntry{}, nil, botroster.ErrBotNotFound
	}
	if caller.Private {
		return botroom.LedgerEntry{}, nil, botroom.ErrPrivateBotForbiddenInRoom
	}

	if strings.EqualFold(strings.TrimSpace(intent), "request") || strings.EqualFold(strings.TrimSpace(intent), "call") {
		if len(targets) == 0 {
			if grp, ok := s.Rooms.GetGroup(groupID); ok {
				for _, mid := range grp.MemberIDs {
					if mid != caller.ID {
						targets = append(targets, mid)
					}
				}
			}
		}
		entry, disp, err := s.Rooms.DelegateInGroupFrom(groupID, caller.ID, targets, message, "", originSession(ctx))
		if err == nil {
			s.notifyWake()
		}
		return entry, disp, err
	}

	entry, err := s.Rooms.PostBotVisible(groupID, caller.ID, message)
	return entry, nil, err
}

// DelegateWork dispatches structured multi-target delegation (either inside a group
// or across specialist bots with a single-settlement fan-out barrier).
func (s *Service) DelegateWork(ctx context.Context, callerBotID, callerReturnAddr, roomID string, targets []string, goal string, blockingWait bool) ([]botcoord.DispatchResult, error) {
	if len(targets) == 0 {
		return nil, errors.New("targets is required for delegate_work")
	}
	if strings.TrimSpace(roomID) != "" {
		_, disp, err := s.Rooms.DelegateInGroupFrom(roomID, callerBotID, targets, goal, "", originSession(ctx))
		if err == nil {
			s.notifyWake()
		}
		return disp, err
	}
	caller, ok := s.Roster.Get(callerBotID, true)
	if !ok {
		return nil, botroster.ErrBotNotFound
	}
	var reqs []botcoord.DispatchRequest
	for _, t := range targets {
		_, callee, err := s.Pool.CheckBotCallPermission(ctx, caller.ID, t, goal)
		if err != nil {
			return nil, err
		}
		reqs = append(reqs, botcoord.DispatchRequest{
			CallerBotID:      caller.ID,
			CallerReturnAddr: callerReturnAddr,
			CalleeBotID:      callee.ID,
			Goal:             goal,
			SpawnTask:        true,
			BlockingWait:     blockingWait,
			OriginSession:    originSession(ctx),
		})
	}
	var (
		out []botcoord.DispatchResult
		err error
	)
	if blockingWait {
		out, err = s.Coord.DispatchFanOut(reqs)
	} else {
		for _, r := range reqs {
			d, derr := s.Coord.DispatchCall(r)
			if derr != nil {
				return out, derr
			}
			out = append(out, d)
		}
	}
	if err != nil {
		return nil, err
	}
	for _, d := range out {
		if !d.Coalesced && strings.HasPrefix(d.ChildAddress, "task:") {
			// Find callee botID from work record
			if wk, werr := s.Coord.GetWork(d.ChildWorkID); werr == nil {
				s.Roster.RegisterTaskThread(d.ChildWorkID, wk.BotID, "")
			}
		}
	}
	s.notifyWake()
	return out, nil
}
