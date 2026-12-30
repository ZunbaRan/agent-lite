package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/botcoord"
	"agentlite/internal/botpool"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/mcpserver"
	"agentlite/internal/sandbox"
	"agentlite/internal/theme"
)

// ==================== MULTI-BOT & GROUP UI + RUNTIME BRIDGE ====================
//
// Integrates Issue #3's Multi-Bot distributed context network into Board mode
// while keeping Lite & Chat modes anchored strictly to Muse / Main Chief ("main").
// Visual system: Quiet MD3E Bright (crisp tonal elevation, deterministic HCT Seed avatars).

type botUIState struct {
	botsExpanded    bool
	botsAddMenuOpen bool

	// Creation inline sheets
	createBotOpen   bool
	newBotName      string
	newBotHandle    string
	newBotRole      string
	newBotPrompt    string
	newBotPrivate   bool

	createGroupOpen bool
	newGroupName    string
	newGroupMode    string // "admin" | "everyone"
	newGroupMembers map[string]bool

	// Dedicated Settings -> Bots tab state
	settingsBotID     string
	settingsCapFilter string // "all" | "mcp" | "skill"
	settingsCapQuery  string
	settingsNewOpen   bool

	// Right-drawer Bot Config draft state
	cfgBotID      string
	cfgName       string
	cfgHandle     string
	cfgRole       string
	cfgPrompt     string
	cfgWorkDir    string

	// Group collapsible trace strip expansion & spilled result_ref preview
	expandedTraceSeq map[string]bool // "<groupId>:<seq>" -> expanded
	spilledCache     map[string]string
	activeGroupTyper map[string]string // groupId -> currently typing bot name

	// Exclusive room:<groupId>:<botId> & task:<workId> backends (no pumpSessionEvents dual-reader race)
	roomBackendMu  sync.Mutex
	roomBackends   map[string]agent.Backend
	coordSessMu    sync.Mutex
	coordSessLocks map[string]*sync.Mutex
	coordSem       chan struct{}

	coordWorkerActive atomic.Bool
	coordWorkerDirty  atomic.Bool
}

var (
	botUIMu     sync.Mutex
	botUIStates = map[*Shell]*botUIState{}
)

func botUIExt(s *Shell) *botUIState {
	botUIMu.Lock()
	st, ok := botUIStates[s]
	botUIMu.Unlock()
	if ok {
		return st
	}
	botUIMu.Lock()
	defer botUIMu.Unlock()
	if st, ok = botUIStates[s]; ok {
		return st
	}
	st = &botUIState{
		botsExpanded:     true,
		newGroupMode:     string(botroom.ModeAdmin),
		newGroupMembers:  map[string]bool{botroster.MainBotID: true},
		expandedTraceSeq: map[string]bool{},
		spilledCache:     map[string]string{},
		activeGroupTyper: map[string]string{},
		roomBackends:     map[string]agent.Backend{},
		coordSessLocks:   map[string]*sync.Mutex{},
		coordSem:         make(chan struct{}, 4),
	}
	botUIStates[s] = st
	return st
}

func (s *Shell) initBotService() {
	if s == nil {
		return
	}
	if s.botSvc == nil && s.dir != nil {
		baseDir := s.dir.Path()
		privRoot := filepath.Join(baseDir, "private-bots")
		wsRoot := ""
		if s.mem != nil {
			wsRoot = s.mem.Root()
		}
		mainName := ResolveMachineAgentName()
		if s.settings != nil {
			mainName = s.settings.get().EffectiveAgentName()
		}
		svc, err := botpool.OpenService(botpool.ServiceOptions{
			StateDir:        filepath.Join(baseDir, "bot_state"),
			PrivateBotsRoot: privRoot,
			GlobalWorkspace: wsRoot,
			MainName:        mainName,
			PackCatalogProvider: func() []botroster.CapabilityPackSpec {
				return s.collectCapabilityPacks()
			},
			PackLoader: func(_ context.Context, name string) (string, error) {
				if s.skStore != nil {
					if sk, ok := s.skStore.Read(name, nil); ok && strings.TrimSpace(sk.Content) != "" {
						return sk.Content, nil
					}
				}
				return "", nil
			},
			ConfirmPrivateOutbound: func(ctx context.Context, fromBot, toBot botroster.BotProfile, summary string) bool {
				return s.UI().Confirm(ctx, mcpserver.ConfirmRequest{
					Title: fmt.Sprintf(s.tr("允许隐私 Bot「%s」向外发送摘要？", "Allow Private Bot %q to send summary?"), fromBot.Name),
					Items: []string{
						fmt.Sprintf(s.tr("发送方（Private）：%s (@%s)", "From (Private): %s (@%s)"), fromBot.Name, fromBot.Handle),
						fmt.Sprintf(s.tr("接收方：%s (@%s)", "To: %s (@%s)"), toBot.Name, toBot.Handle),
					},
					Verb:   s.tr("放行此次摘要", "Allow Summary"),
					Detail: summary,
				})
			},
			OnWakeReady: func() {
				s.kickBotCoordWorker()
				s.onMain(func() {})
			},
		})
		if err == nil {
			svc.SetLiveWorkerAttached(s.backendFactory != nil)
			s.botSvc = svc
		}
	} else if s.botSvc != nil {
		s.botSvc.SetLiveWorkerAttached(s.backendFactory != nil)
	}
	s.syncBotSessionsFromService()
}

func (bu *botUIState) lockCoordSession(physSessID string) *sync.Mutex {
	bu.coordSessMu.Lock()
	if bu.coordSessLocks == nil {
		bu.coordSessLocks = map[string]*sync.Mutex{}
	}
	mu, ok := bu.coordSessLocks[physSessID]
	if !ok {
		mu = &sync.Mutex{}
		bu.coordSessLocks[physSessID] = mu
	}
	bu.coordSessMu.Unlock()
	mu.Lock()
	return mu
}

// kickBotCoordWorker drains queued Multi-Bot coordination tasks (`message_bot`,
// `delegate_work`, and `post_to_group(intent="request")`) in parallel across up
// to 4 concurrent specialist Bot runtimes (while serializing per physical Bot
// session) whenever a live BackendFactory is attached.
func (s *Shell) kickBotCoordWorker() {
	if s == nil || s.botSvc == nil || s.backendFactory == nil {
		return
	}
	bu := botUIExt(s)
	bu.coordWorkerDirty.Store(true)
	if !bu.coordWorkerActive.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer bu.coordWorkerActive.Store(false)
		for bu.coordWorkerDirty.Swap(false) {
			var wg sync.WaitGroup
			for {
				item, ok, err := s.botSvc.Coord.PopNextReady()
				if err != nil || !ok {
					break
				}
				bu.coordSem <- struct{}{}
				wg.Add(1)
				go func(it botcoord.ReadyItem) {
					defer wg.Done()
					defer func() { <-bu.coordSem }()
					s.executeCoordReadyItem(it)
				}(item)
			}
			wg.Wait()
		}
	}()
}

func (s *Shell) executeCoordReadyItem(item botcoord.ReadyItem) {
	if s == nil || s.botSvc == nil || s.botSvc.Coord == nil {
		return
	}
	wk, err := s.botSvc.Coord.GetWork(item.WorkID)
	if err != nil || wk.Status == "paused" || wk.Status == "stopped" {
		return
	}
	inboxItems, _ := s.botSvc.Coord.DrainPreStepInbox(wk.WorkID)

	// Find any open call targeting this child work.
	var callID, callerBotID string
	_ = s.botSvc.Coord.DB().QueryRow(`
		SELECT call_id, caller_bot_id FROM calls
		WHERE child_work_id = ? AND status = 'open'
		ORDER BY created_at DESC LIMIT 1`, wk.WorkID).Scan(&callID, &callerBotID)
	if callID == "" {
		for _, it := range inboxItems {
			if it.CallID != "" && (it.Kind == "request" || it.Kind == "revise") {
				callID = it.CallID
				callerBotID = it.FromBotID
			}
		}
	}
	if callID == "" {
		// Parent barrier wakeup (`barrier_resolved`): if in a group room, post a visible closing summary!
		if item.Reason == "barrier_resolved" && wk.RoomID != "" {
			var receipts []string
			for _, it := range inboxItems {
				if it.Kind == "result" {
					receipts = append(receipts, it.PayloadJSON)
				}
			}
			if len(receipts) > 0 {
				roomSessID, ok := s.botSvc.Roster.ResolveLogicalSession(botroster.FormatRoomAddr(wk.RoomID, wk.BotID))
				if ok && roomSessID != "" {
					if b := s.roomBackendForGroupMember(roomSessID); b != nil {
						closingPrompt := "You delegated work to specialist peers in this group and all receipts have arrived:\n" +
							strings.Join(receipts, "\n") + "\nSynthesize a concise closing summary for the group."
						if reply := s.runIsolatedGroupMemberTurn(b, closingPrompt); strings.TrimSpace(reply) != "" {
							_, _ = s.botSvc.Rooms.PostBotVisible(wk.RoomID, wk.BotID, reply)
							s.onMain(func() {})
						}
					}
				}
			}
		}
		return
	}

	// Build prompt for the specialist callee Bot (`task:<workId>` or `room:<roomId>:<botId>`).
	goalText := strings.TrimSpace(wk.GoalText)
	var extraCtx, notesBuf []string
	for _, it := range inboxItems {
		var payload map[string]any
		_ = json.Unmarshal([]byte(it.PayloadJSON), &payload)
		switch it.Kind {
		case "request", "revise":
			if g, _ := payload["goal"].(string); strings.TrimSpace(g) != "" {
				goalText = strings.TrimSpace(g)
			}
			if c, _ := payload["context"].(string); strings.TrimSpace(c) != "" {
				extraCtx = append(extraCtx, strings.TrimSpace(c))
			}
		case "note":
			if n, _ := payload["note"].(string); strings.TrimSpace(n) != "" {
				notesBuf = append(notesBuf, fmt.Sprintf("- [note from %s]: %s", it.FromBotID, strings.TrimSpace(n)))
			}
		}
	}
	callerLabel := callerBotID
	if cb, ok := s.botSvc.Roster.Get(callerBotID, true); ok {
		callerLabel = fmt.Sprintf("%s (@%s)", cb.Name, cb.Handle)
	}
	var pb strings.Builder
	if len(notesBuf) > 0 {
		pb.WriteString("<bot_inbox_notes>\n" + strings.Join(notesBuf, "\n") + "\n</bot_inbox_notes>\n\n")
	}
	fmt.Fprintf(&pb, "[Work #%s from %s]\nGoal: %s\n", callID, callerLabel, goalText)
	if len(extraCtx) > 0 {
		fmt.Fprintf(&pb, "Context:\n%s\n", strings.Join(extraCtx, "\n"))
	}
	pb.WriteString("\nUse tools silently if needed, then answer directly and briefly.")

	physSessID := "task-" + wk.WorkID
	if wk.RoomID != "" {
		if rs, ok := s.botSvc.Roster.ResolveLogicalSession(botroster.FormatRoomAddr(wk.RoomID, wk.BotID)); ok && rs != "" {
			physSessID = rs
		}
	}
	if wk.RoomID != "" {
		if bp, ok := s.botSvc.Roster.Get(wk.BotID, true); ok {
			s.onMain(func() {
				botUIExt(s).activeGroupTyper[wk.RoomID] = bp.Name
			})
		}
	}

	physSessMu := botUIExt(s).lockCoordSession(physSessID)
	b := s.roomBackendForGroupMember(physSessID)
	reply := ""
	status := "done"
	if b != nil {
		reply = s.runIsolatedGroupMemberTurn(b, pb.String())
	}
	physSessMu.Unlock()
	if strings.TrimSpace(reply) == "" {
		status = "failed"
		reply = "specialist bot returned empty output"
	}

	// Index delegated task completion into FTS5 + Cold JSONL so read_own_chat(mode="call_id") finds it!
	if s.botSvc.Rooms != nil && s.botSvc.Rooms.FTS() != nil {
		_, _ = s.botSvc.Rooms.FTS().RecordOwnChat(wk.BotID, physSessID, 1, callID, "assistant", reply)
	}
	if s.botSvc.Pool != nil {
		_ = s.botSvc.Pool.AppendColdMessage(physSessID, botpool.ColdMessage{
			Role:      "assistant",
			SenderID:  wk.BotID,
			Text:      reply,
			CallID:    callID,
			CreatedAt: time.Now(),
		})
	}

	if wk.RoomID != "" {
		_, _, _ = s.botSvc.Rooms.SettleGroupCall(wk.RoomID, wk.BotID, callID, callerBotID, reply)
		s.onMain(func() {
			delete(botUIExt(s).activeGroupTyper, wk.RoomID)
		})
	} else {
		_, _ = s.botSvc.Coord.SettleCall(botcoord.SettleRequest{
			CallID:     callID,
			Status:     status,
			ResultText: reply,
		})
	}
	s.kickBotCoordWorker()
}

// recordBotOwnChatTurn persists 1-on-1 user/assistant messages for Main Chief ("main")
// and specialist Bot sessions ("bot-sess-<botId>") into VaultFTS (`bots_vault_fts.sqlite`)
// and `bot_transcripts/` cold JSONL so `read_own_chat` works across live & rolled-over Parts.
func (s *Shell) recordBotOwnChatTurn(sessionID string, isUser bool, text string) {
	if s == nil || s.botSvc == nil || strings.TrimSpace(text) == "" {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = mainSessionID
	}
	var botID string
	if sid == mainSessionID {
		botID = botroster.MainBotID
	} else if strings.HasPrefix(sid, "bot-sess-") {
		botID = strings.TrimPrefix(sid, "bot-sess-")
	} else {
		return
	}
	bp, ok := s.botSvc.Roster.Get(botID, true)
	if !ok {
		return
	}
	partNum := len(bp.Segments) + 1
	physSess := strings.TrimSpace(bp.ActiveSession)
	if physSess == "" {
		physSess = sid
	}
	role := "assistant"
	senderID := bp.ID
	senderName := bp.Name
	if isUser {
		role = "user"
		senderID = "user"
		senderName = "User"
	}
	if s.botSvc.Rooms != nil && s.botSvc.Rooms.FTS() != nil {
		_, _ = s.botSvc.Rooms.FTS().RecordOwnChat(bp.ID, physSess, partNum, "", role, text)
	}
	if s.botSvc.Pool != nil {
		_ = s.botSvc.Pool.AppendColdMessage(physSess, botpool.ColdMessage{
			Role:       role,
			SenderID:   senderID,
			SenderName: senderName,
			Text:       text,
			CreatedAt:  time.Now(),
		})
	}
}

// drainBotForegroundInboxPrefix drains zero-wake `note_bot` notes (and any unread
// foreground receipts) for `main` or `bot-sess-<botId>` right before a natural turn.
func (s *Shell) drainBotForegroundInboxPrefix(sessionID string) string {
	if s == nil || s.botSvc == nil || s.botSvc.Coord == nil {
		return ""
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		sid = mainSessionID
	}
	var botID string
	if sid == mainSessionID {
		botID = botroster.MainBotID
	} else if strings.HasPrefix(sid, "bot-sess-") {
		botID = strings.TrimPrefix(sid, "bot-sess-")
	} else {
		return ""
	}
	addr := botroster.FormatForegroundAddr(botID)
	fg, err := s.botSvc.Coord.EnsureForegroundWork(botID, addr, -1)
	if err != nil {
		return ""
	}
	items, err := s.botSvc.Coord.DrainPreStepInbox(fg.WorkID)
	if err != nil || len(items) == 0 {
		return ""
	}
	var lines []string
	for _, it := range items {
		fromLbl := it.FromBotID
		if fb, ok := s.botSvc.Roster.Get(it.FromBotID, true); ok {
			fromLbl = fmt.Sprintf("%s (@%s)", fb.Name, fb.Handle)
		}
		var payload map[string]any
		_ = json.Unmarshal([]byte(it.PayloadJSON), &payload)
		switch it.Kind {
		case "note":
			if note, _ := payload["note"].(string); strings.TrimSpace(note) != "" {
				lines = append(lines, fmt.Sprintf("- [Note from %s]: %s", fromLbl, strings.TrimSpace(note)))
			}
		case "result":
			if sum, _ := payload["result_summary"].(string); strings.TrimSpace(sum) != "" {
				lines = append(lines, fmt.Sprintf("- [Delegation receipt %s from %s]: %s", it.CallID, fromLbl, strings.TrimSpace(sum)))
			}
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "<bot_inbox_updates>\n" + strings.Join(lines, "\n") + "\n</bot_inbox_updates>\n\n"
}

// BotService returns the unified Multi-Bot & Group Coordination Service.
func (s *Shell) BotService() *botpool.Service {
	if s == nil {
		return nil
	}
	return s.botSvc
}

// PrivateBotsRoot returns the active private-bots vault root directory.
func (s *Shell) PrivateBotsRoot() string {
	if s != nil && s.botSvc != nil && s.botSvc.Roster != nil {
		return s.botSvc.Roster.PrivateBotsRoot()
	}
	return sandbox.DefaultPrivateBotsRoot()
}

// IsPrivateBotSession reports whether sessionID belongs to a Private Bot.
func (s *Shell) IsPrivateBotSession(sessionID string) bool {
	if s == nil || s.botSvc == nil {
		return false
	}
	botID, _ := s.ResolveSessionBotCaller(sessionID)
	if botID == "" || botID == botroster.MainBotID {
		return false
	}
	bp, ok := s.botSvc.Roster.Get(botID, true)
	return ok && bp.Private
}

// ResolveSessionBotCaller maps a Shell/MCP sessionID to its trusted (botID, logicalAddress).
// Uses deterministic prefixes and thread-safe Roster lookups first so it never
// needs to block on the UI thread during session switches or backend startup.
func (s *Shell) ResolveSessionBotCaller(sessionID string) (botID, logicalAddr string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || sid == mainSessionID {
		return botroster.MainBotID, botroster.MainBotID
	}
	if s == nil {
		return botroster.MainBotID, botroster.MainBotID
	}
	if strings.HasPrefix(sid, "bot-sess-") {
		bid := strings.TrimPrefix(sid, "bot-sess-")
		if bid != "" {
			return bid, botroster.FormatForegroundAddr(bid)
		}
	}
	if strings.HasPrefix(sid, "grp-sess-") {
		gid := strings.TrimPrefix(sid, "grp-sess-")
		if gid != "" {
			return botroster.MainBotID, botroster.FormatRoomAddr(gid, botroster.MainBotID)
		}
	}
	if strings.HasPrefix(sid, "task-") && s.botSvc != nil && s.botSvc.Coord != nil {
		wid := strings.TrimPrefix(sid, "task-")
		if wk, err := s.botSvc.Coord.GetWork(wid); err == nil && wk.BotID != "" {
			return wk.BotID, botroster.FormatTaskAddr(wid)
		}
	}
	if strings.HasPrefix(sid, "room-") && s.botSvc != nil {
		// room-<roomId>-<botId>-p1
		for _, b := range s.botSvc.Roster.List(true) {
			if strings.Contains(sid, "-"+b.ID+"-") {
				return b.ID, botroster.FormatForegroundAddr(b.ID)
			}
		}
	}
	if s.botSvc != nil {
		for _, b := range s.botSvc.Roster.List(true) {
			if b.ActiveSession == sid || b.ID == sid {
				return b.ID, botroster.FormatForegroundAddr(b.ID)
			}
		}
	}
	var rec *SessionRecord
	s.runOnUI(func() {
		if r := s.sessionByID(sid); r != nil {
			cp := *r
			rec = &cp
		}
	})
	if rec != nil {
		switch rec.Kind {
		case "bot":
			if rec.BotID != "" {
				return rec.BotID, botroster.FormatForegroundAddr(rec.BotID)
			}
		case "bot_group":
			if rec.GroupID != "" {
				return botroster.MainBotID, botroster.FormatRoomAddr(rec.GroupID, botroster.MainBotID)
			}
		}
	}
	return botroster.MainBotID, botroster.MainBotID
}

// BuildBotSystemPromptForSession returns a prefix-stable, zero-teammate-jitter
// SystemPrompt when sessionID belongs to a specialist Bot (or room Bot thread).
func (s *Shell) BuildBotSystemPromptForSession(sessionID string) (string, bool) {
	if s == nil || s.botSvc == nil {
		return "", false
	}
	botID, _ := s.ResolveSessionBotCaller(sessionID)
	if botID == "" || botID == botroster.MainBotID {
		return "", false
	}
	bp, ok := s.botSvc.Roster.Get(botID, true)
	if !ok {
		return "", false
	}
	cs, err := s.botSvc.CapabilitySession(bp.ID)
	if err != nil {
		return botroster.BuildBotSystemPrompt(bp, s.collectCapabilityPacks()), true
	}
	return cs.OnTurnStart(), true
}

func (s *Shell) syncMainBotIdentity() {
	if s == nil || s.botSvc == nil || s.settings == nil {
		return
	}
	s.botSvc.Roster.SyncMainName(s.settings.get().EffectiveAgentName())
}

func (s *Shell) collectCapabilityPacks() []botroster.CapabilityPackSpec {
	var out []botroster.CapabilityPackSpec
	if s.mcpStore != nil {
		if srvs, err := s.mcpStore.List(); err == nil {
			for _, srv := range srvs {
				if srv.Builtin {
					continue
				}
				st := botroster.StateCatalog
				if !srv.IsEnabled() {
					st = botroster.StateOff
				}
				out = append(out, botroster.CapabilityPackSpec{
					Name:    srv.Name,
					Kind:    "mcp",
					Summary: srv.TransportSummary(),
					State:   st,
				})
			}
		}
	}
	if s.skStore != nil {
		if skills, err := s.skStore.List(); err == nil {
			for _, sk := range skills {
				out = append(out, botroster.CapabilityPackSpec{
					Name:    sk.ID,
					Kind:    "skill",
					Summary: sk.Description,
					State:   botroster.StateCatalog,
				})
			}
		}
	}
	return out
}

func botSessionID(botID string) string {
	if botID == "" || botID == botroster.MainBotID {
		return mainSessionID
	}
	return "bot-sess-" + botID
}

func groupSessionID(groupID string) string {
	return "grp-sess-" + groupID
}

func (s *Shell) syncBotSessionsFromService() {
	if s == nil || s.botSvc == nil {
		return
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	changed := false
	for _, b := range s.botSvc.Roster.List(true) {
		if b.IsMain {
			continue
		}
		sid := botSessionID(b.ID)
		if existing := s.sessionByID(sid); existing == nil {
			s.sess.records = append(s.sess.records, SessionRecord{
				ID:             sid,
				Kind:           "bot",
				BotID:          b.ID,
				Title:          b.Name,
				WorkDir:        b.WorkDir,
				Model:          b.Model,
				Thinking:       b.Thinking,
				PermissionMode: b.PermissionMode,
				CreatedAt:      now,
				UpdatedAt:      b.UpdatedAt,
			})
			changed = true
		} else {
			existing.Kind = "bot"
			existing.BotID = b.ID
			existing.Title = b.Name
			existing.WorkDir = b.WorkDir
			existing.Model = b.Model
			existing.Thinking = b.Thinking
			existing.PermissionMode = b.PermissionMode
		}
	}
	for _, g := range s.botSvc.Rooms.ListGroups() {
		sid := groupSessionID(g.ID)
		if existing := s.sessionByID(sid); existing == nil {
			s.sess.records = append(s.sess.records, SessionRecord{
				ID:        sid,
				Kind:      "bot_group",
				GroupID:   g.ID,
				Title:     g.Name,
				CreatedAt: now,
				UpdatedAt: g.UpdatedAt,
			})
			changed = true
		} else {
			existing.Kind = "bot_group"
			existing.GroupID = g.ID
			existing.Title = g.Name
		}
	}
	if changed {
		s.saveSessions()
	}
}

// CreateSpecialistBotSession creates a new specialist BotProfile and mounts its
// dedicated Board conversation record.
func (s *Shell) CreateSpecialistBotSession(req botroster.CreateBotRequest) (botroster.BotProfile, SessionRecord, error) {
	if s.botSvc == nil {
		return botroster.BotProfile{}, SessionRecord{}, fmt.Errorf("bot service unavailable")
	}
	bp, err := s.botSvc.Roster.Create(req)
	if err != nil {
		return botroster.BotProfile{}, SessionRecord{}, err
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	rec := SessionRecord{
		ID:             botSessionID(bp.ID),
		Kind:           "bot",
		BotID:          bp.ID,
		Title:          bp.Name,
		WorkDir:        bp.WorkDir,
		Model:          bp.Model,
		Thinking:       bp.Thinking,
		PermissionMode: bp.PermissionMode,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	s.sess.records = append(s.sess.records, rec)
	s.saveSessions()
	s.invalidate()
	return bp, rec, nil
}

// UpdateBotProfileAndSession updates a BotProfile and syncs its SessionRecord & settings.
func (s *Shell) UpdateBotProfileAndSession(botID string, patch botroster.UpdateBotPatch) (botroster.BotProfile, error) {
	if s.botSvc == nil {
		return botroster.BotProfile{}, fmt.Errorf("bot service unavailable")
	}
	bp, err := s.botSvc.Roster.Update(botID, patch)
	if err != nil {
		return botroster.BotProfile{}, err
	}
	s.botSvc.InvalidateCapabilitySession(bp.ID)
	if bp.IsMain && patch.Name != nil {
		s.applyAgentNameSetting(bp.Name)
	}
	sid := botSessionID(bp.ID)
	if rec := s.sessionByID(sid); rec != nil && !bp.IsMain {
		rec.Title = bp.Name
		rec.WorkDir = bp.WorkDir
		rec.Model = bp.Model
		rec.Thinking = bp.Thinking
		rec.PermissionMode = bp.PermissionMode
		rec.UpdatedAt = time.Now()
		s.saveSessions()
	}
	s.invalidate()
	return bp, nil
}

// DeleteSpecialistBotSession deletes a specialist Bot and removes its Board session.
func (s *Shell) DeleteSpecialistBotSession(botID string) error {
	if s.botSvc == nil {
		return fmt.Errorf("bot service unavailable")
	}
	if err := s.botSvc.Roster.Delete(botID); err != nil {
		return err
	}
	sid := botSessionID(botID)
	if s.sess.activeID == sid {
		s.switchSession(mainSessionID)
	}
	s.sess.records = slices.DeleteFunc(s.sess.records, func(r SessionRecord) bool {
		return r.ID == sid || (r.Kind == "bot" && r.BotID == botID)
	})
	delete(s.sess.cache, sid)
	s.saveSessions()
	s.invalidate()
	return nil
}

// CreateBotGroupSession creates a new Multi-Bot room and mounts its Board session.
func (s *Shell) CreateBotGroupSession(req botroom.CreateGroupRequest) (botroom.GroupProfile, SessionRecord, error) {
	if s.botSvc == nil {
		return botroom.GroupProfile{}, SessionRecord{}, fmt.Errorf("bot service unavailable")
	}
	grp, err := s.botSvc.Rooms.CreateGroup(req)
	if err != nil {
		return botroom.GroupProfile{}, SessionRecord{}, err
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	rec := SessionRecord{
		ID:        groupSessionID(grp.ID),
		Kind:      "bot_group",
		GroupID:   grp.ID,
		Title:     grp.Name,
		CreatedAt: now,
		UpdatedAt: now,
	}
	s.sess.records = append(s.sess.records, rec)
	s.saveSessions()
	s.invalidate()
	return grp, rec, nil
}

// DeleteBotGroupSession dissolves a Multi-Bot room and removes its Board session.
func (s *Shell) DeleteBotGroupSession(groupID string) error {
	if s.botSvc == nil {
		return fmt.Errorf("bot service unavailable")
	}
	if err := s.botSvc.Rooms.DissolveGroup(groupID); err != nil {
		return err
	}
	sid := groupSessionID(groupID)
	if s.sess.activeID == sid {
		s.switchSession(mainSessionID)
	}
	s.sess.records = slices.DeleteFunc(s.sess.records, func(r SessionRecord) bool {
		return r.ID == sid || (r.Kind == "bot_group" && r.GroupID == groupID)
	})
	delete(s.sess.cache, sid)
	s.saveSessions()
	s.invalidate()
	return nil
}

// OpenBotOrGroupInBoard transitions from Lite/Chat or a receipt pill directly into
// Board mode focused on the target specialist Bot or Multi-Bot Group.
func (s *Shell) OpenBotOrGroupInBoard(targetID string) {
	sid := strings.TrimSpace(targetID)
	if s.sessionByID(sid) == nil {
		if s.sessionByID(botSessionID(sid)) != nil {
			sid = botSessionID(sid)
		} else if s.sessionByID(groupSessionID(sid)) != nil {
			sid = groupSessionID(sid)
		}
	}
	if s.sessionByID(sid) == nil {
		return
	}
	_ = s.SwitchMode(ModeBoard, "bot-receipt-jump")
	s.switchSession(sid)
	s.consoleSwitchView(cViewChat)
	s.invalidate()
}

func (s *Shell) activeBotTypingSpeakerName(rec *SessionRecord) string {
	if rec == nil || s.botSvc == nil {
		return ""
	}
	if rec.Kind == "bot" && rec.BotID != "" {
		if bp, ok := s.botSvc.Roster.Get(rec.BotID, true); ok {
			return bp.Name
		}
	}
	if rec.Kind == "bot_group" && rec.GroupID != "" {
		return botUIExt(s).activeGroupTyper[rec.GroupID]
	}
	return ""
}

func (s *Shell) activeCoordBadgeCount() int {
	if s == nil || s.botSvc == nil || s.botSvc.Coord == nil {
		return 0
	}
	snap, err := s.botSvc.Coord.Status()
	if err != nil {
		return 0
	}
	return snap.ActiveWorks + snap.OpenWaits + snap.PausedWorks
}

func botAvatarPalette(seed string) theme.SeedPalette {
	if strings.TrimSpace(seed) == "" || seed == "chief-main" {
		return theme.Seed(theme.SeedSlate)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(seed))
	idx := int(h.Sum32()) % len(theme.SeedNames)
	if idx < 0 {
		idx = -idx
	}
	return theme.Seed(theme.SeedNames[idx])
}

func botAvatarInitial(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "B"
	}
	rs := []rune(trimmed)
	for _, r := range rs {
		if r >= 0x4E00 && r <= 0x9FFF {
			return string(r)
		}
	}
	return strings.ToUpper(string(rs[0]))
}

// handleBotNewPartCommand executes Steward `/new-part` seamless Part rollover
// on main or any specialist Bot session, preserving the logical address.
func (s *Shell) handleBotNewPartCommand(rec *SessionRecord, raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !strings.HasPrefix(trimmed, "/new-part") {
		return false
	}
	if s.botSvc == nil {
		return false
	}
	botID := botroster.MainBotID
	if rec != nil && rec.Kind == "bot" && rec.BotID != "" {
		botID = rec.BotID
	} else if rec != nil && !rec.IsMainBot() {
		return false
	}
	note := strings.TrimSpace(strings.TrimPrefix(trimmed, "/new-part"))
	if note == "" {
		note = s.tr("用户主动开启新分段", "User initiated new conversation segment")
	}
	addr := botroster.FormatForegroundAddr(botID)
	roll, err := s.botSvc.Roster.PushThreadPart(addr, note, len(s.chat.msgs), 0)
	if err != nil {
		s.consoleToast(err.Error())
		return true
	}
	s.addMsg(&message{
		role: roleNotice,
		text: fmt.Sprintf(s.tr("已切换至 Part %d（旧分段已归档，逻辑地址 %s 保持不变）\n%s",
			"Switched to Part %d (archived prior segment; logical address %s unchanged)\n%s"),
			roll.NewPartNumber, roll.LogicalAddress, roll.HandoffPrompt),
		done: true,
	})
	s.invalidate()
	return true
}

// sendBotGroupUserMessage routes a human prompt inside a Multi-Bot room through
// the 3-Way Zero-Echo `invite` protocol and wakes target member sessions.
func (s *Shell) sendBotGroupUserMessage(rec *SessionRecord, text string) {
	if rec == nil || rec.GroupID == "" || s.botSvc == nil {
		return
	}
	entry, err := s.botSvc.Rooms.PostUserInvite(rec.GroupID, s.tr("我", "Me"), text)
	if err != nil {
		s.consoleToast(err.Error())
		return
	}
	rec.Preview = oneLine(text, 64)
	rec.UpdatedAt = time.Now()
	s.ensureConsoleSpringScroll().Reset(peekScrollY(streamExt(s).imScrollState))
	s.saveSessions()
	s.invalidate()

	if len(entry.WakeTargets) == 0 {
		return
	}
	groupID := rec.GroupID
	targets := slices.Clone(entry.WakeTargets)

	if firstBot, ok := s.botSvc.Roster.Get(targets[0], false); ok && !firstBot.Stopped {
		botUIExt(s).activeGroupTyper[groupID] = firstBot.Name
	}
	s.chat.running = true
	s.invalidate()

	// Dispatch woken member turns asynchronously against their isolated room:<groupId>:<botId> sessions.
	go func() {
		defer s.onMain(func() {
			delete(botUIExt(s).activeGroupTyper, groupID)
			s.chat.running = len(botUIExt(s).activeGroupTyper) > 0
		})
		for _, botID := range targets {
			bp, ok := s.botSvc.Roster.Get(botID, false)
			if !ok || bp.Stopped {
				continue
			}
			feed, err := s.botSvc.Rooms.BuildMemberTurnFeed(groupID, bp.ID, "")
			if err != nil {
				continue
			}
			s.onMain(func() {
				botUIExt(s).activeGroupTyper[groupID] = bp.Name
				s.chat.running = true
			})

			roomSessID, ok := s.botSvc.Roster.ResolveLogicalSession(feed.LogicalAddress)
			if !ok || roomSessID == "" {
				continue
			}
			b := s.roomBackendForGroupMember(roomSessID)
			reply := ""
			if b != nil {
				reply = s.runIsolatedGroupMemberTurn(b, feed.FormattedPrompt)
			}
			if strings.TrimSpace(reply) != "" {
				_, _ = s.botSvc.Rooms.PostBotVisible(groupID, bp.ID, reply)
				s.onMain(func() {})
			}
		}
	}()
}

// roomBackendForGroupMember returns an isolated agent.Backend for a room:<groupId>:<botId>
// logical session WITHOUT attaching pumpSessionEvents, so runIsolatedGroupMemberTurn is
// the sole consumer of b.Events() and never races with a background event pump.
func (s *Shell) roomBackendForGroupMember(roomSessID string) agent.Backend {
	if s == nil {
		return nil
	}
	if s.backendFactory == nil {
		return s.backend
	}
	bu := botUIExt(s)
	bu.roomBackendMu.Lock()
	if bu.roomBackends == nil {
		bu.roomBackends = map[string]agent.Backend{}
	}
	if existing, ok := bu.roomBackends[roomSessID]; ok && existing != nil {
		bu.roomBackendMu.Unlock()
		return existing
	}
	bu.roomBackendMu.Unlock()

	var sessDir, bgDir string
	if s.mem != nil {
		if d, err := s.mem.SessionDir(roomSessID); err == nil {
			sessDir = d
			bgDir = d + "/bg_artifacts"
		}
	}
	b, err := s.backendFactory(roomSessID, sessDir, bgDir)
	if err != nil || b == nil {
		return nil
	}
	if effModel, effThinking := s.EffectiveSessionModelThinking(roomSessID); effModel != "" || effThinking != "" {
		_ = b.SetModel(effModel, effThinking)
	}

	bu.roomBackendMu.Lock()
	if existing, ok := bu.roomBackends[roomSessID]; ok && existing != nil {
		bu.roomBackendMu.Unlock()
		go b.Close()
		return existing
	}
	bu.roomBackends[roomSessID] = b
	bu.roomBackendMu.Unlock()
	return b
}

func (s *Shell) closeBotRoomBackends() {
	if s == nil {
		return
	}
	bu := botUIExt(s)
	bu.roomBackendMu.Lock()
	all := bu.roomBackends
	bu.roomBackends = map[string]agent.Backend{}
	bu.roomBackendMu.Unlock()
	for _, b := range all {
		if b != nil {
			_ = b.Close()
		}
	}
}

func (s *Shell) runIsolatedGroupMemberTurn(b agent.Backend, prompt string) string {
	if b == nil {
		return ""
	}
	// For Fake backend in tests/demo or real backend: drain events until TurnDone.
	evCh := b.Events()
	if err := b.Prompt(prompt); err != nil {
		return ""
	}
	var sb strings.Builder
	timeout := time.NewTimer(45 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case ev, ok := <-evCh:
			if !ok {
				return strings.TrimSpace(sb.String())
			}
			switch ev.Kind {
			case agent.TextDelta:
				sb.WriteString(ev.Text)
			case agent.TurnDone, agent.Error:
				return strings.TrimSpace(sb.String())
			}
		case <-timeout.C:
			return strings.TrimSpace(sb.String())
		}
	}
}

// ==================== LEFT SUBRAIL: CHIEF + BOTS & GROUPS SECTION ====================

func (s *Shell) openCreateBotModal() {
	bu := botUIExt(s)
	s.closeConsolePopovers()
	bu.botsAddMenuOpen = false
	bu.createBotOpen = true
	bu.createGroupOpen = false
	bu.botsExpanded = true
	s.setStr("bot:new:name", &bu.newBotName, "")
	s.setStr("bot:new:handle", &bu.newBotHandle, "")
	s.setStr("bot:new:role", &bu.newBotRole, "")
	s.setStr("bot:new:prompt", &bu.newBotPrompt, "")
	bu.newBotPrivate = false
	s.invalidate()
}

func (s *Shell) openCreateBotGroupModal() {
	bu := botUIExt(s)
	s.closeConsolePopovers()
	bu.botsAddMenuOpen = false
	bu.createGroupOpen = true
	bu.createBotOpen = false
	bu.botsExpanded = true
	s.setStr("grp:new:name", &bu.newGroupName, "")
	bu.newGroupMode = string(botroom.ModeAdmin)
	bu.newGroupMembers = map[string]bool{botroster.MainBotID: true}
	s.invalidate()
}

func (s *Shell) renderSubrailBotsAndGroupsSection(q string) {
	if s.botSvc == nil {
		return
	}
	s.syncBotSessionsFromService()
	bu := botUIExt(s)
	accent := s.consoleAccent()

	var specialistBots []botroster.BotProfile
	for _, b := range s.botSvc.Roster.List(true) {
		if b.IsMain {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(b.Name+" "+b.Handle+" "+b.Role), q) {
			continue
		}
		specialistBots = append(specialistBots, b)
	}
	var groups []botroom.GroupProfile
	for _, g := range s.botSvc.Rooms.ListGroups() {
		if q != "" && !strings.Contains(strings.ToLower(g.Name), q) {
			continue
		}
		groups = append(groups, g)
	}

	if q != "" && len(specialistBots) == 0 && len(groups) == 0 && !strings.Contains(strings.ToLower("bots 群聊"), q) {
		return
	}

	// Inline creation sheets when user clicked "+ -> 新建专职 Bot / 组建 Bot 群聊"
	if bu.createBotOpen {
		s.renderCreateBotInlineCard()
	}
	if bu.createGroupOpen {
		s.renderCreateGroupInlineCard()
	}

	ui.Row().Key("c-bots-hd").Group().Style(
		style.Padding(5, 8, 5, 11), style.Radius(999), style.Gap(6), style.Align(style.Center),
		style.Background(style.Transparent),
		style.Hover(style.Background(theme.SurfaceHigh)),
	).Children(func() {
		ui.Row().Key("c-bots-hd-toggle").Style(
			style.Grow(1), style.MinWidth(0), style.Gap(7), style.Align(style.Center),
			style.Padding(2, 0), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label("Bots").Children(func() {
			ui.Icon(lucide.Bot()).Style(style.FontSize(13.5), style.TextColor(theme.Ink3), style.NoShrink(true))
			ui.Text("Bots").Style(
				style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
		}).OnClick(func() {
			bu.botsExpanded = !bu.botsExpanded
			bu.botsAddMenuOpen = false
			s.invalidate()
		})

		plusSt := style.Of(
			style.Width(18), style.Height(18), style.Radius(999),
			style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		)
		if bu.botsAddMenuOpen {
			plusSt = style.Of(plusSt, style.Opacity(1), style.Background(theme.SurfaceContainer))
		} else {
			plusSt = style.Of(plusSt, style.Opacity(0), style.GroupHover(style.Opacity(1)))
		}
		ui.Box().Key("c-bots-quick-add").Style(plusSt).Role(ui.RoleButton).
			Label(s.tr("新增 Bot 或群聊", "New Bot or Group")).
			Tooltip(s.tr("新建专职 Bot / 组建群聊", "New Bot / Group")).Children(func() {
			ui.Icon(iconPlus).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			bu.botsAddMenuOpen = !bu.botsAddMenuOpen
			s.invalidate()
		})

		chev := iconNext
		if bu.botsExpanded || q != "" {
			chev = lucide.ChevronDown()
		}
		ui.Box().Key("c-bots-chev").Style(
			style.Width(16), style.Height(16), style.Radius(999),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Children(func() {
			ui.Icon(chev).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			bu.botsExpanded = !bu.botsExpanded
			bu.botsAddMenuOpen = false
			s.invalidate()
		})
	})

	if bu.botsAddMenuOpen {
		ui.Column().Key("c-bots-add-pop").Style(
			style.Margin(2, 6, 4, 18), style.Padding(5), style.Radius(12), style.Gap(2),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.Elev2), style.NoShrink(true),
		).Children(func() {
			addSubOpt := func(key, title, sub string, ico *ui.SVG, fn func()) {
				ui.Row().Key(key).Style(
					style.Padding(6, 9), style.Radius(8), style.Gap(8), style.Align(style.Center),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(title).Children(func() {
					ui.Icon(ico).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
				}).OnClick(fn)
			}
			addSubOpt("c-bots-opt-bot", s.tr("新建专职 Bot", "New Specialist Bot"), s.tr("独立人设 · 专属工具与记忆", "Dedicated role & memory"), lucide.Bot(), func() {
				s.openCreateBotModal()
			})
			addSubOpt("c-bots-opt-grp", s.tr("组建群聊", "New Bot Group"), s.tr("多位 Bot 协作讨论", "Multi-Bot room"), lucide.Users(), func() {
				s.openCreateBotGroupModal()
			})
		})
	}

	if !bu.botsExpanded && q == "" {
		return
	}

	ui.Column().Key("c-bots-items").Style(style.Padding(1, 0, 4, 12), style.Gap(2)).Children(func() {
		if len(specialistBots) == 0 && len(groups) == 0 {
			ui.Row().Key("c-bots-empty-row").Style(
				style.Padding(6, 10), style.Radius(10), style.Gap(6), style.Align(style.Center),
			).Children(func() {
				ui.Text(s.tr("暂无专职 Bot，点击 + 创建分片记忆助手", "No specialist Bots yet — click + to create")).Style(
					style.FontSize(11.5), style.TextColor(theme.Ink3), style.Grow(1),
				)
			})
		}

		for bIdx, bp := range specialistBots {
			bp := bp
			sid := botSessionID(bp.ID)
			botSlot := s.registerQuickSidebarTarget(sid)
			rec := s.sessionByID(sid)
			active := s.sess.activeID == sid
			running := s.isSessionRunningLocked(sid)
			pal := botAvatarPalette(bp.AvatarSeed)
			bg, fg := style.Transparent, theme.Ink2
			if active {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}

			botRow := ui.Row().Key("c-bot-item-"+bp.ID).Group().Style(
				style.Padding(5, 6, 5, 8), style.Radius(12), style.Gap(7), style.Align(style.Center),
				style.Background(bg),
				style.Hover(style.Background(func() style.Color {
					if active {
						return bg
					}
					return theme.SurfaceHigh
				}())),
				staggeredSidebarRowMotion(bIdx),
			)
			s.attachSidebarLamp("sr:bot:"+bp.ID, 12, botRow)
			botRow.Children(func() {
				ui.Row().Key("c-bot-open-"+bp.ID).Style(
					style.Grow(1), style.MinWidth(0), style.Gap(7), style.Align(style.Center),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(bp.Name).Children(func() {
					ui.Box().Style(
						style.Width(22), style.Height(22), style.Radius(7),
						style.Background(pal.Container), style.NoShrink(true),
					).Children(func() {
						ui.Text(botAvatarInitial(bp.Name)).Style(
							style.FontSize(11), style.FontWeight(700), style.TextColor(pal.OnContainer),
							style.Margin(style.AutoMargin),
						)
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(0)).Children(func() {
						ui.Text(bp.Name).Style(
							style.FontSize(12.5), style.FontWeight(func() style.Weight {
								if active {
									return 600
								}
								return 500
							}()), style.TextColor(fg), style.SingleLine(true),
						)
						sub := "@" + bp.Handle
						if strings.TrimSpace(bp.Role) != "" {
							sub = bp.Role
						}
						ui.Text(sub).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					if running {
						ui.Box().Style(
							style.Width(7), style.Height(7), style.Radius(4),
							style.Background(accent.Primary), style.NoShrink(true),
						)
					} else if rec != nil && rec.Unread {
						ui.Box().Style(
							style.Width(6), style.Height(6), style.Radius(3),
							style.Background(accent.Primary), style.NoShrink(true),
						)
					}
				}).OnClick(func() {
					s.switchSession(sid)
					s.consoleSwitchView(cViewChat)
				})

				s.renderHoldCmdBadge(botSlot)
				botConfirmKey := "bot:" + bp.ID
				if !s.isDeleteConfirmArmed(botConfirmKey) {
					ui.Box().Key("c-bot-del-"+bp.ID).Style(
						style.Width(18), style.Height(18), style.Radius(999),
						style.Opacity(0), style.GroupHover(style.Opacity(1)),
						style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("删除 Bot %s", "Delete Bot %s"), bp.Name)).Tooltip(s.tr("删除", "Delete")).Children(func() {
						ui.Icon(iconTrash).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
					}).OnClick(func() {
						s.armDeleteConfirm(botConfirmKey)
					})
				}
			})
			if s.isDeleteConfirmArmed("bot:" + bp.ID) {
				s.renderSidebarDeleteConfirmBar("c-bot-del-"+bp.ID, "", func() {
					s.console.deleteConfirmKey = ""
					if err := s.DeleteSpecialistBotSession(bp.ID); err != nil {
						s.consoleToast(s.tr("删除 Bot 失败：", "Failed to delete Bot: ") + err.Error())
						return
					}
					s.consoleToast(s.tr("已删除专职 Bot", "Specialist Bot deleted"))
				})
			}
		}

		for gIdx, grp := range groups {
			grp := grp
			sid := groupSessionID(grp.ID)
			grpSlot := s.registerQuickSidebarTarget(sid)
			active := s.sess.activeID == sid
			bg, fg := style.Transparent, theme.Ink2
			if active {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}
			modeTag := "Admin"
			if grp.Mode == botroom.ModeEveryone {
				modeTag = "Everyone"
			}

			grpRow := ui.Row().Key("c-grp-item-"+grp.ID).Group().Style(
				style.Padding(5, 6, 5, 8), style.Radius(12), style.Gap(7), style.Align(style.Center),
				style.Background(bg),
				style.Hover(style.Background(func() style.Color {
					if active {
						return bg
					}
					return theme.SurfaceHigh
				}())),
				staggeredSidebarRowMotion(len(specialistBots)+gIdx),
			)
			s.attachSidebarLamp("sr:grp:"+grp.ID, 12, grpRow)
			grpRow.Children(func() {
				ui.Row().Key("c-grp-open-"+grp.ID).Style(
					style.Grow(1), style.MinWidth(0), style.Gap(7), style.Align(style.Center),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(grp.Name).Children(func() {
					ui.Box().Style(
						style.Width(22), style.Height(22), style.Radius(7),
						style.Background(accent.Container), style.NoShrink(true),
					).Children(func() {
						ui.Icon(lucide.Users()).Style(style.FontSize(11.5), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(0)).Children(func() {
						ui.Text(grp.Name).Style(
							style.FontSize(12.5), style.FontWeight(func() style.Weight {
								if active {
									return 600
								}
								return 500
							}()), style.TextColor(fg), style.SingleLine(true),
						)
						ui.Text(fmt.Sprintf("%s · %d Bots", modeTag, len(grp.MemberIDs))).Style(
							style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true),
						)
					})
				}).OnClick(func() {
					s.switchSession(sid)
					s.consoleSwitchView(cViewChat)
				})

				s.renderHoldCmdBadge(grpSlot)
				grpConfirmKey := "grp:" + grp.ID
				if !s.isDeleteConfirmArmed(grpConfirmKey) {
					ui.Box().Key("c-grp-del-"+grp.ID).Style(
						style.Width(18), style.Height(18), style.Radius(999),
						style.Opacity(0), style.GroupHover(style.Opacity(1)),
						style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("解散群聊 %s", "Dissolve group %s"), grp.Name)).Tooltip(s.tr("解散", "Dissolve")).Children(func() {
						ui.Icon(iconTrash).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
					}).OnClick(func() {
						s.armDeleteConfirm(grpConfirmKey)
					})
				}
			})
			if s.isDeleteConfirmArmed("grp:" + grp.ID) {
				s.renderSidebarDeleteConfirmBar("c-grp-del-"+grp.ID, "", func() {
					s.console.deleteConfirmKey = ""
					if err := s.DeleteBotGroupSession(grp.ID); err != nil {
						s.consoleToast(s.tr("解散群聊失败：", "Failed to dissolve group: ") + err.Error())
						return
					}
					s.consoleToast(s.tr("已解散 Bot 群聊", "Bot group dissolved"))
				})
			}
		}
	})
}

func (s *Shell) renderCreateBotInlineCard() {
	bu := botUIExt(s)
	submit := func() {
		name := strings.TrimSpace(s.strSig("bot:new:name", &bu.newBotName).Peek())
		if name == "" {
			name = strings.TrimSpace(bu.newBotName)
		}
		if name == "" {
			s.consoleToast(s.tr("请输入专职 Bot 名称", "Bot name is required"))
			return
		}
		handle := strings.TrimSpace(s.strSig("bot:new:handle", &bu.newBotHandle).Peek())
		role := strings.TrimSpace(s.strSig("bot:new:role", &bu.newBotRole).Peek())
		prompt := strings.TrimSpace(s.strSig("bot:new:prompt", &bu.newBotPrompt).Peek())
		_, rec, err := s.CreateSpecialistBotSession(botroster.CreateBotRequest{
			Name:         name,
			Handle:       handle,
			Role:         role,
			SystemPrompt: prompt,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		bu.createBotOpen = false
		s.switchSession(rec.ID)
		s.consoleSwitchView(cViewChat)
		s.console.rightDrawerOpen = true
		s.console.rightDrawerTab = "botcfg"
		s.invalidate()
	}

	ui.Column().Key("c-create-bot-card").Style(
		style.Padding(10), style.Radius(14), style.Gap(6),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.NoShrink(true),
	).Children(func() {
		ui.Text(s.tr("新建专职 Bot", "New Specialist Bot")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		s.bindInput("bot:new:name", &bu.newBotName, nil).
			Placeholder(s.tr("名称（如：前端架构师）", "Bot name")).
			OnSubmit(submit).Key("c-newbot-name").Label(s.tr("专职 Bot 名称", "Specialist Bot name")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))
		s.bindInput("bot:new:handle", &bu.newBotHandle, nil).
			Placeholder(s.tr("@handle（可选）", "@handle (optional)")).
			OnSubmit(submit).Key("c-newbot-handle").Label("Bot Handle").
			Style(s.consoleInputStyle(), style.Width(style.Fill))
		s.bindInput("bot:new:role", &bu.newBotRole, nil).
			Placeholder(s.tr("一句话职责定位", "One-line role summary")).
			OnSubmit(submit).Key("c-newbot-role").Label(s.tr("职责定位", "Bot role")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))
		ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
			s.consoleQuietBtn("c-newbot-cancel", s.tr("取消", "Cancel"), func() {
				bu.createBotOpen = false
				s.invalidate()
			})
			s.consolePrimaryBtn("c-newbot-ok", s.tr("创建 Bot", "Create Bot"), submit)
		})
	})
}

func (s *Shell) renderCreateGroupInlineCard() {
	bu := botUIExt(s)
	accent := s.consoleAccent()
	availableBots := s.botSvc.Roster.List(false) // Private bots cannot join groups!

	submit := func() {
		name := strings.TrimSpace(s.strSig("grp:new:name", &bu.newGroupName).Peek())
		if name == "" {
			name = strings.TrimSpace(bu.newGroupName)
		}
		if name == "" {
			s.consoleToast(s.tr("请输入群聊名称", "Group name is required"))
			return
		}
		var members []string
		for _, b := range availableBots {
			if bu.newGroupMembers[b.ID] {
				members = append(members, b.ID)
			}
		}
		if len(members) == 0 {
			s.consoleToast(s.tr("请至少勾选 1 位群成员", "Select at least 1 group member"))
			return
		}
		adminID := members[0]
		if slices.Contains(members, botroster.MainBotID) {
			adminID = botroster.MainBotID
		}
		_, rec, err := s.CreateBotGroupSession(botroom.CreateGroupRequest{
			Name:       name,
			Mode:       botroom.ParseRoomMode(bu.newGroupMode),
			AdminBotID: adminID,
			MemberIDs:  members,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		bu.createGroupOpen = false
		s.switchSession(rec.ID)
		s.consoleSwitchView(cViewChat)
		s.invalidate()
	}

	ui.Column().Key("c-create-grp-card").Style(
		style.Padding(10), style.Radius(14), style.Gap(6),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.NoShrink(true),
	).Children(func() {
		ui.Text(s.tr("组建 Bot 群聊", "Create Multi-Bot Group")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		s.bindInput("grp:new:name", &bu.newGroupName, nil).
			Placeholder(s.tr("群名称（如：发版评审群）", "Group name")).
			OnSubmit(submit).Key("c-newgrp-name").Label(s.tr("群聊名称", "Group name")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))

		ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
			for _, m := range []string{"admin", "everyone"} {
				m := m
				sel := bu.newGroupMode == m
				bg, fg := theme.SurfaceLow, theme.Ink2
				if sel {
					bg, fg = accent.Container, accent.OnContainer
				}
				lbl := "Admin"
				if m == "everyone" {
					lbl = "Everyone"
				}
				ui.Box().Key("c-newgrp-mode-"+m).Style(
					style.Padding(3, 9), style.Radius(999), style.Background(bg),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg))
				}).OnClick(func() {
					bu.newGroupMode = m
					s.invalidate()
				})
			}
		})

		selectedCount := 0
		ui.Column().Style(style.Gap(3)).Children(func() {
			for _, b := range availableBots {
				b := b
				checked := bu.newGroupMembers[b.ID]
				if checked {
					selectedCount++
				}
				ui.Row().Key("c-newgrp-mem-"+b.ID).Style(
					style.Padding(3, 6), style.Radius(8), style.Gap(6), style.Align(style.Center),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleCheckBox).Checked(checked).Label(b.Name).Children(func() {
					mark := "☐"
					if checked {
						mark = "☑"
					}
					ui.Text(mark).Style(style.FontSize(12), style.TextColor(accent.Primary))
					ui.Text(b.Name + " (@" + b.Handle + ")").Style(style.FontSize(11.5), style.TextColor(theme.Ink), style.SingleLine(true))
				}).OnClick(func() {
					bu.newGroupMembers[b.ID] = !checked
					s.invalidate()
				})
			}
		})

		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Justify(style.End)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("已选 %d 位", "%d selected"), selectedCount)).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
			s.consoleQuietBtn("c-newgrp-cancel", s.tr("取消", "Cancel"), func() {
				bu.createGroupOpen = false
				s.invalidate()
			})
			s.consolePrimaryBtn("c-newgrp-ok", s.tr("组建群聊", "Create Group"), submit)
		})
	})
}

// ==================== CENTER HEADER & GROUP MULTI-BOT STREAM ====================

func (s *Shell) hasBotConfigDrawerTab() bool {
	if s.botSvc == nil {
		return false
	}
	rec := s.activeSession()
	if rec == nil || s.isMainSession() {
		return false
	}
	return rec.Kind == "bot" || rec.Kind == "bot_group"
}

func (s *Shell) renderBotHeaderCapsules(activeRec *SessionRecord) {
	if s.botSvc == nil {
		return
	}
	accent := s.consoleAccent()

	if activeRec != nil && activeRec.Kind == "bot_group" && activeRec.GroupID != "" {
		grp, ok := s.botSvc.Rooms.GetGroup(activeRec.GroupID)
		if !ok {
			return
		}
		modeLabel := "Admin"
		nextMode := botroom.ModeEveryone
		if grp.Mode == botroom.ModeEveryone {
			modeLabel = "Everyone"
			nextMode = botroom.ModeAdmin
		}
		ui.Row().Key("c-grp-mode-pill").Style(
			style.Height(24), style.Padding(0, 9), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(accent.Container), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("切换群响应模式", "Toggle group mode")).Children(func() {
			ui.Text(modeLabel).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnContainer))
		}).OnClick(func() {
			_, _ = s.botSvc.Rooms.SetGroupMode(grp.ID, nextMode)
			s.invalidate()
		})

		ui.Row().Key("c-grp-members-pill").Style(
			style.Height(24), style.Padding(0, 9), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("管理群成员", "Manage group members")).Children(func() {
			ui.Icon(lucide.Users()).Style(style.FontSize(11), style.TextColor(theme.Ink2))
			ui.Text(fmt.Sprintf(s.tr("%d 成员", "%d Bots"), len(grp.MemberIDs))).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
		}).OnClick(func() {
			s.ensureConsoleWidths()
			if !s.console.wbRightOpen && s.console.rightWidth != nil && s.console.rightWidth.Peek() > 440 {
				s.console.rightWidth.Set(consoleRightW)
			}
			s.console.rightDrawerOpen = true
			s.console.rightDrawerTab = "botcfg"
			s.invalidate()
		})
		return
	}

	// Specialist Bot ONLY (Main Chat uses global settings and hides internal prompt/config pill)
	if activeRec == nil || activeRec.Kind != "bot" || activeRec.BotID == "" {
		return
	}
	botID := activeRec.BotID
	bp, ok := s.botSvc.Roster.Get(botID, true)
	if !ok || bp.IsMain {
		return
	}
	packs := s.collectCapabilityPacks()
	mcpN, skillM := 0, 0
	for _, p := range packs {
		if p.Kind == "mcp" {
			st, has := bp.MCPStates[p.Name]
			if (!has && p.State != botroster.StateOff) || (has && st != botroster.StateOff) {
				mcpN++
			}
		} else if p.Kind == "skill" {
			st, has := bp.SkillStates[p.Name]
			if (!has && p.State != botroster.StateOff) || (has && st != botroster.StateOff) {
				skillM++
			}
		}
	}
	if len(packs) == 0 {
		mcpN, skillM = bp.ActiveCounts()
	}

	capLabel := fmt.Sprintf("MCP · %d / Skill · %d", mcpN, skillM)
	ui.Row().Key("c-bot-cap-pill").Style(
		style.Height(24), style.Padding(0, 9), style.Radius(999), style.Gap(5), style.Align(style.Center),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(capLabel).Tooltip(s.tr("打开 Bot 设置（身份、模型、MCP 与 Skill）", "Open Bot Settings")).Children(func() {
		ui.Icon(lucide.SlidersHorizontal()).Style(style.FontSize(11), style.TextColor(accent.Primary), style.NoShrink(true))
		ui.Text(capLabel).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
		ui.Text(s.tr("设置", "Settings")).Style(style.FontSize(10.5), style.FontWeight(650), style.TextColor(accent.Primary), style.SingleLine(true))
	}).OnClick(func() {
		s.OpenBotSettings(bp.ID)
	})
}

func (s *Shell) renderBotGroupConversation(activeRec *SessionRecord, springMount *imSpringScrollMount) {
	if activeRec == nil || activeRec.GroupID == "" || s.botSvc == nil {
		return
	}
	grp, ok := s.botSvc.Rooms.GetGroup(activeRec.GroupID)
	if !ok {
		return
	}
	entries, _ := s.botSvc.Rooms.ReadLedger(grp.ID, false) // omits [PASS] automatically!
	accent := s.consoleAccent()
	bu := botUIExt(s)

	if len(entries) == 0 {
		s.ensureConsoleSpringScroll().Reset(0)
		ui.Column().Key("c-grp-empty").Style(
			style.Padding(36, 18), style.Radius(16), style.Gap(8),
			style.Align(style.Center), style.Background(theme.SurfaceLow),
		).Children(func() {
			ui.Text(grp.Name).Style(style.Font(theme.Display), style.FontSize(20), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Text(fmt.Sprintf(s.tr("多 Bot 协作群聊 · 模式：%s · 成员 %d 位（输入 @Handle 点名发言；Bot 回复中提及他人仅高亮不循环唤醒）",
				"Multi-Bot Room · Mode: %s · %d Bots (@Handle to invite; Bot replies mentioning peers never loop)"),
				grp.Mode, len(grp.MemberIDs))).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
		})
		return
	}

	for _, e := range entries {
		e := e
		switch {
		case e.Kind == botroom.KindCall || e.Kind == botroom.KindResult:
			// Compact collapsible coordination trace strip (with spilled handoff-results/<callId>.txt preview!)
			traceKey := fmt.Sprintf("%s:%d", grp.ID, e.Seq)
			expanded := bu.expandedTraceSeq[traceKey]
			springMount.WrapRow("c-im-spr-coord-"+traceKey, func() {
				ui.Column().Key("c-coord-trace-"+traceKey).Style(
					style.Padding(8, 12), style.Radius(12), style.Gap(6),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Cursor(style.CursorPointer)).
						Role(ui.RoleButton).Label(s.tr("展开协同轨迹详情", "Toggle coordination trace")).Children(func() {
						badge := s.tr("协同委派", "Delegated")
						if e.Kind == botroom.KindResult {
							badge = s.tr("协同回执", "Receipt")
						}
						s.consolePill(badge, accent.Container, accent.OnContainer)
						ui.Text(e.SenderName + ": " + oneLine(e.Text, 68)).Style(
							style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink),
							style.Grow(1), style.MinWidth(0), style.SingleLine(true),
						)
						if e.ResultRef != "" {
							ui.Text(s.tr("查看全文", "Full output")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.Primary))
						}
					}).OnClick(func() {
						bu.expandedTraceSeq[traceKey] = !expanded
						if !expanded && e.ResultRef != "" && bu.spilledCache[e.ResultRef] == "" {
							if raw, err := os.ReadFile(e.ResultRef); err == nil {
								txt := string(raw)
								if rs := []rune(txt); len(rs) > 2000 {
									txt = string(rs[:2000]) + "\n…"
								}
								bu.spilledCache[e.ResultRef] = txt
							}
						}
						s.invalidate()
					})

					if expanded {
						detail := e.Text
						if e.ResultRef != "" && bu.spilledCache[e.ResultRef] != "" {
							detail = bu.spilledCache[e.ResultRef]
						}
						ui.Box().Style(
							style.Padding(8, 10), style.Radius(8), style.Background(theme.SurfaceLowest),
						).Children(func() {
							ui.Text(detail).Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink2))
						})
					}
				})
			})

		case e.SenderKind == "user":
			springMount.WrapRow(fmt.Sprintf("c-im-spr-gmu-%d", e.Seq), func() {
				ui.Row().Key(fmt.Sprintf("c-gm-u-%d", e.Seq)).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
					ui.Column().Style(
						style.MaxWidth(520), style.Padding(10, 16), style.Radius(18, 6, 18, 18), style.Gap(6),
						style.Background(accent.Container),
					).Children(func() {
						ui.Text(e.Text).Style(style.FontSize(13.5), style.LineHeight(1.65), style.TextColor(accent.OnContainer))
						mentionIDs := e.Mentions
						if len(mentionIDs) == 0 && len(e.WakeTargets) > 0 && strings.Contains(e.Text, "@") {
							mentionIDs = e.WakeTargets
						}
						if len(mentionIDs) > 0 {
							ui.Row().Style(style.Gap(4), style.Wrap(true)).Children(func() {
								for _, mid := range mentionIDs {
									lbl := "@" + mid
									pal := accent
									if mb, ok := s.botSvc.Roster.Get(mid, false); ok {
										lbl = "@" + mb.Handle + " · " + mb.Name
										pal = botAvatarPalette(mb.AvatarSeed)
									}
									s.consolePill(lbl, pal.Container, pal.OnContainer)
								}
							})
						}
					})
				})
			})

		default:
			// Multi-Bot bubble with per-Bot seed-colored avatar, Role tag, and @Mention highlight badges
			bp, hasBot := s.botSvc.Roster.Get(e.SenderID, false)
			seed := e.SenderID
			roleTag := ""
			handleTag := ""
			if hasBot {
				seed = bp.AvatarSeed
				roleTag = bp.Role
				handleTag = "@" + bp.Handle
			}
			pal := botAvatarPalette(seed)

			springMount.WrapRow(fmt.Sprintf("c-im-spr-gmb-%d", e.Seq), func() {
				ui.Row().Key(fmt.Sprintf("c-gm-b-%d", e.Seq)).Style(
					style.Width(style.Fill), style.Gap(10), style.Align(style.Start),
				).Children(func() {
					ui.Box().Style(
						style.Width(30), style.Height(30), style.Radius(10),
						style.Background(pal.Container), style.NoShrink(true),
					).Children(func() {
						ui.Text(botAvatarInitial(e.SenderName)).Style(
							style.FontSize(13), style.FontWeight(700), style.TextColor(pal.OnContainer),
							style.Margin(style.AutoMargin),
						)
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.MaxWidth(580), style.Gap(4)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(e.SenderName).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
							if handleTag != "" {
								ui.Text(handleTag).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							}
							if roleTag != "" {
								s.consolePill(oneLine(roleTag, 22), theme.SurfaceLow, theme.Ink2)
							}
						})
						ui.Column().Style(
							style.Padding(10, 14), style.Radius(6, 16, 16, 16), style.Gap(6),
							style.Background(theme.SurfaceLow),
						).Children(func() {
							ui.Text(e.Text).Style(style.FontSize(13.5), style.LineHeight(1.65), style.TextColor(theme.Ink))
							if len(e.Mentions) > 0 {
								ui.Row().Style(style.Gap(4), style.Wrap(true)).Children(func() {
									for _, mid := range e.Mentions {
										lbl := "@" + mid
										if mb, ok := s.botSvc.Roster.Get(mid, false); ok {
											lbl = "@" + mb.Handle
										}
										s.consolePill(lbl, pal.Container, pal.OnContainer)
									}
								})
							}
						})
					})
				})
			})
		}
	}
}

func (s *Shell) renderAttachBotMentions() {
	if s.botSvc == nil {
		return
	}
	bots := s.botSvc.Roster.List(false)
	if len(bots) <= 1 {
		return
	}
	ui.Text(s.tr("专职 Bots (@点名协同)", "Specialist Bots (@mention)")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
	ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
		for _, b := range bots {
			b := b
			pal := botAvatarPalette(b.AvatarSeed)
			lbl := "@" + b.Handle
			ui.Row().Key("c-att-bot-"+b.ID).Style(
				style.Padding(4, 10), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(pal.Primary))
				ui.Text(b.Name + " (" + lbl + ")").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
			}).OnClick(func() {
				s.consoleInsertMention("@"+b.Handle, fmt.Sprintf(s.tr("已提及 %s", "Mentioned %s"), b.Name))
			})
		}
	})
}

// ==================== RIGHT DRAWER: "Bot 配置" TAB ====================

func (s *Shell) consoleRightDrawerBotConfig() {
	if s.botSvc == nil {
		return
	}
	rec := s.activeSession()
	if rec != nil && rec.Kind == "bot_group" && rec.GroupID != "" {
		s.renderRightDrawerGroupConfig(rec.GroupID)
		return
	}

	if rec == nil || rec.Kind != "bot" || rec.BotID == "" {
		return
	}
	bp, ok := s.botSvc.Roster.Get(rec.BotID, true)
	if !ok || bp.IsMain {
		return
	}
	bu := botUIExt(s)
	accent := s.consoleAccent()

	if bu.cfgBotID != bp.ID {
		bu.cfgBotID = bp.ID
		s.setStr("botcfg:name", &bu.cfgName, bp.Name)
		s.setStr("botcfg:handle", &bu.cfgHandle, bp.Handle)
		s.setStr("botcfg:role", &bu.cfgRole, bp.Role)
		s.setStr("botcfg:prompt", &bu.cfgPrompt, bp.SystemPrompt)
		s.setStr("botcfg:workdir", &bu.cfgWorkDir, bp.WorkDir)
	}

	saveProfile := func() {
		name := strings.TrimSpace(s.strSig("botcfg:name", &bu.cfgName).Peek())
		handle := strings.TrimSpace(s.strSig("botcfg:handle", &bu.cfgHandle).Peek())
		role := strings.TrimSpace(s.strSig("botcfg:role", &bu.cfgRole).Peek())
		wd := strings.TrimSpace(s.strSig("botcfg:workdir", &bu.cfgWorkDir).Peek())
		patch := botroster.UpdateBotPatch{
			Name:    &name,
			Handle:  &handle,
			Role:    &role,
			WorkDir: &wd,
		}
		if _, err := s.UpdateBotProfileAndSession(bp.ID, patch); err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.consoleToast(s.tr("已保存 Bot 配置", "Saved Bot configuration"))
	}

	// 1. Compact Identity & Quick Session Summary Card
	ui.Column().Key("c-botcfg-id-card").Style(
		style.Padding(12), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(s.tr("快捷身份与工作目录", "Quick Identity & Workspace")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))

		ui.Text(s.tr("名称", "Name")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
		s.bindInput("botcfg:name", &bu.cfgName, nil).
			OnSubmit(saveProfile).Key("c-botcfg-name").Label(s.tr("Bot 名称", "Bot name")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))

		ui.Text(s.tr("一句话职责", "Role")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
		s.bindInput("botcfg:role", &bu.cfgRole, nil).
			Placeholder(s.tr("如：负责法务条款与合规审查", "e.g. Legal & compliance reviewer")).
			OnSubmit(saveProfile).Key("c-botcfg-role").Label(s.tr("职责描述", "Role summary")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))

		ui.Text(s.tr("独立默认工作目录", "Default Working Directory")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
		s.bindInput("botcfg:workdir", &bu.cfgWorkDir, nil).
			Placeholder(s.tr("留空则使用默认工作区", "Empty = default workspace")).
			OnSubmit(saveProfile).Key("c-botcfg-wd").Label(s.tr("工作目录", "WorkDir")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))

		ui.Row().Style(style.Justify(style.End), style.Gap(6)).Children(func() {
			s.consoleQuietBtn("c-botcfg-newpart", fmt.Sprintf("Part %d · /new-part", len(bp.Segments)+1), func() {
				_ = s.handleBotNewPartCommand(rec, "/new-part")
			})
			s.consolePrimaryBtn("c-botcfg-save", s.tr("保存", "Save"), saveProfile)
		})
	})

	// 2. Quick Model Picker Card
	ui.Column().Key("c-botcfg-runtime-card").Style(
		style.Padding(12), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(s.tr("独立模型", "Dedicated Model")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Row().Style(style.Gap(4), style.Wrap(true)).Children(func() {
			for _, mod := range []string{"", "deepseek-v4-flash", "deepseek-v4-pro"} {
				mod := mod
				sel := bp.Model == mod
				lbl := mod
				if lbl == "" {
					lbl = s.tr("继承全局", "Inherit")
				}
				bg, fg := theme.SurfaceLow, theme.Ink2
				if sel {
					bg, fg = accent.Container, accent.OnContainer
				}
				ui.Box().Key("c-botcfg-mod-"+lbl).Style(
					style.Padding(4, 9), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
				}).OnClick(func() {
					v := mod
					_, _ = s.UpdateBotProfileAndSession(bp.ID, botroster.UpdateBotPatch{Model: &v})
				})
			}
		})
	})

	// 3. Clean Portal Card -> Jump to full Settings -> Bots tab (no crammed toggle wall in right drawer!)
	packs := s.collectCapabilityPacks()
	alwaysCnt, catalogCnt, offCnt := s.countBotPackStates(bp, packs)
	ui.Column().Key("c-botcfg-cap-portal").Style(
		style.Padding(12), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(s.tr("专属提示词与 MCP / Skill 能力", "Instructions, MCP & Skills")).Style(
			style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
		)
		ui.Text(fmt.Sprintf(
			s.tr("当前能力：%d 常驻 · %d 按需 · %d 关闭。完整提示词与能力开关请在「设置 › Bots」中管理。",
				"Capabilities: %d always · %d on-demand · %d off. Manage full instructions & capabilities in Settings › Bots."),
			alwaysCnt, catalogCnt, offCnt,
		)).Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consoleTintedBtn("c-botcfg-open-tab", s.tr("前往 Bot 设置 →", "Open Bot Settings →"), func() {
				s.OpenBotSettings(bp.ID)
			})
		})
	})
}

func (s *Shell) countBotPackStates(bp botroster.BotProfile, packs []botroster.CapabilityPackSpec) (alwaysCnt, catalogCnt, offCnt int) {
	for _, p := range packs {
		cur := p.State
		if p.Kind == "mcp" {
			if st, has := bp.MCPStates[p.Name]; has {
				cur = st
			}
		} else {
			if st, has := bp.SkillStates[p.Name]; has {
				cur = st
			}
		}
		switch cur {
		case botroster.StateAlways:
			alwaysCnt++
		case botroster.StateOff:
			offCnt++
		default:
			catalogCnt++
		}
	}
	return
}

// OpenBotSettings navigates directly to the dedicated Settings -> Bots tab
// focused on targetBotID, remembering the return view.
func (s *Shell) OpenBotSettings(targetBotID string) {
	bu := botUIExt(s)
	ia := iaExt(s)
	ve := viewsExt(s)
	if strings.TrimSpace(targetBotID) != "" {
		bu.settingsBotID = strings.TrimSpace(targetBotID)
		bu.cfgBotID = ""
	}
	if s.console.view != cViewSettings {
		ia.returnView = s.console.view
	}
	ve.settingsTab = "bots"
	ia.highlightSettingID = ""
	ia.lastBreadcrumbItem = ""
	s.clearConsoleSettingsQuery()
	s.consoleSwitchView(cViewSettings)
	s.invalidate()
}

// consoleSettingsBotsTab renders the dedicated Settings -> Bots page in a
// Master-Detail split (left Bot list + right Bot detail) on wide/standard Board
// surfaces, gracefully degrading to a compact top selector + detail stack on
// narrow/floating card widths:
//   - Strict protection on Main Chat: NEVER exposes or allows editing of Main Chat's
//     built-in system prompt or internal coordinator role
//   - Full spacious editing of specialist Bot identity, model, workdir, instructions,
//     and filterable MCP / Skill capabilities with zero horizontal clipping.
func (s *Shell) consoleSettingsBotsTab() {
	if s.botSvc == nil {
		s.consoleCard("c-set-bots-empty", func() {
			ui.Text(s.tr("当前环境未初始化 Multi-Bot 服务。", "Multi-Bot service not initialized.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
		})
		return
	}
	bu := botUIExt(s)
	lk := curLook()
	accent := lk.Accent
	allBots := s.botSvc.Roster.List(true)
	if len(allBots) == 0 {
		return
	}

	// Default selection: first specialist Bot if one exists, otherwise Main Bot.
	selectedID := strings.TrimSpace(bu.settingsBotID)
	foundSel := false
	for _, b := range allBots {
		if b.ID == selectedID {
			foundSel = true
			break
		}
	}
	if !foundSel {
		selectedID = allBots[0].ID
		for _, b := range allBots {
			if !b.IsMain {
				selectedID = b.ID
				break
			}
		}
		bu.settingsBotID = selectedID
	}

	toggleNewForm := func() {
		bu.settingsNewOpen = !bu.settingsNewOpen
		if bu.settingsNewOpen {
			s.setStr("bot:new:name", &bu.newBotName, "")
			s.setStr("bot:new:handle", &bu.newBotHandle, "")
			s.setStr("bot:new:role", &bu.newBotRole, "")
			s.setStr("bot:new:prompt", &bu.newBotPrompt, "")
		}
		s.invalidate()
	}

	botModelSubtitle := func(b botroster.BotProfile) string {
		handlePart := "@" + strings.TrimSpace(b.Handle)
		if strings.TrimSpace(b.Handle) == "" {
			handlePart = "@" + b.ID
		}
		if b.IsMain {
			return handlePart + " · " + s.tr("主聊天", "Main")
		}
		mod := strings.TrimSpace(b.Model)
		if mod == "" {
			mod = s.tr("继承全局", "Default")
		} else {
			mod = strings.TrimPrefix(mod, "deepseek-")
		}
		return handlePart + " · " + mod
	}

	renderNewBotCard := func() {
		submitNew := func() {
			name := strings.TrimSpace(s.strSig("bot:new:name", &bu.newBotName).Peek())
			if name == "" {
				s.viewsSetNotice(s.tr("请输入专职 Bot 名称", "Bot name is required"))
				return
			}
			handle := strings.TrimSpace(s.strSig("bot:new:handle", &bu.newBotHandle).Peek())
			role := strings.TrimSpace(s.strSig("bot:new:role", &bu.newBotRole).Peek())
			prompt := strings.TrimSpace(s.strSig("bot:new:prompt", &bu.newBotPrompt).Peek())
			created, _, err := s.CreateSpecialistBotSession(botroster.CreateBotRequest{
				Name:         name,
				Handle:       handle,
				Role:         role,
				SystemPrompt: prompt,
			})
			if err != nil {
				s.viewsSetNotice(err.Error())
				return
			}
			bu.settingsNewOpen = false
			bu.settingsBotID = created.ID
			bu.cfgBotID = ""
			s.viewsSetNotice(s.tr("已创建专职 Bot：", "Created specialist Bot: ") + created.Name)
		}

		s.consoleCard("cset-bot-new-form", func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(2)).Children(func() {
					ui.Text(s.tr("新建专职 Bot", "New Specialist Bot")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					ui.Text(s.tr("配置独立角色、@Handle 与领域指令，创建后即可定制专属模型和 MCP / Skill 能力。", "Define a dedicated role, @handle, and specialist instructions.")).Style(
						style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3),
					)
				})
				s.consoleQuietBtn("cset-nb-cancel", s.tr("取消", "Cancel"), func() {
					bu.settingsNewOpen = false
					s.invalidate()
				})
			})

			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(4)).Children(func() {
					ui.Text(s.tr("名称", "Name")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
					s.bindInput("bot:new:name", &bu.newBotName, nil).
						Placeholder(s.tr("名称（如：架构评审官）", "Name")).
						OnSubmit(submitNew).Key("cset-nb-name").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
				})
				ui.Column().Style(style.Width(176), style.MinWidth(140), style.Gap(4)).Children(func() {
					ui.Text("@Handle").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
					s.bindInput("bot:new:handle", &bu.newBotHandle, nil).
						Placeholder(s.tr("@handle（可选）", "@handle (optional)")).
						OnSubmit(submitNew).Key("cset-nb-handle").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
				})
			})
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(s.tr("一句话职责", "Specialist Role")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				s.bindInput("bot:new:role", &bu.newBotRole, nil).
					Placeholder(s.tr("一句话职责（供团队自动发现路由）", "One-line specialist role")).
					OnSubmit(submitNew).Key("cset-nb-role").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
			})
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(s.tr("专属指令", "Instructions")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				s.bindArea("bot:new:prompt", &bu.newBotPrompt, nil).Lines(3, 6).
					Placeholder(s.tr("专属指令（领域规范、评审清单或交付要求）…", "Specialist instructions…")).
					Key("cset-nb-prompt").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
			})
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Justify(style.End), style.Gap(8), style.Wrap(true)).Children(func() {
				s.consolePrimaryBtn("cset-nb-save", s.tr("创建并配置", "Create Bot"), submitNew)
			})
		})
	}

	renderSelectedBotDetail := func() {
		if bu.settingsNewOpen {
			renderNewBotCard()
			return
		}

		bp, ok := s.botSvc.Roster.Get(selectedID, true)
		if !ok {
			return
		}

		if bu.cfgBotID != bp.ID {
			bu.cfgBotID = bp.ID
			s.setStr("botcfg:name", &bu.cfgName, bp.Name)
			s.setStr("botcfg:handle", &bu.cfgHandle, bp.Handle)
			if !bp.IsMain {
				s.setStr("botcfg:role", &bu.cfgRole, bp.Role)
				s.setStr("botcfg:prompt", &bu.cfgPrompt, bp.SystemPrompt)
				s.setStr("botcfg:workdir", &bu.cfgWorkDir, bp.WorkDir)
			} else {
				s.setStr("botcfg:role", &bu.cfgRole, "")
				s.setStr("botcfg:prompt", &bu.cfgPrompt, "")
				s.setStr("botcfg:workdir", &bu.cfgWorkDir, "")
			}
		}

		// MAIN CHAT: Strictly hide & lock internal coordinator prompt and role!
		if bp.IsMain {
			s.consoleCard("c-set-bot-main-locked", func() {
				saveMain := func() {
					name := strings.TrimSpace(s.strSig("botcfg:name", &bu.cfgName).Peek())
					handle := strings.TrimSpace(s.strSig("botcfg:handle", &bu.cfgHandle).Peek())
					patch := botroster.UpdateBotPatch{
						Name:   &name,
						Handle: &handle,
					}
					if _, err := s.UpdateBotProfileAndSession(bp.ID, patch); err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					s.viewsSetNotice(s.tr("已更新主聊天显示名称", "Updated Main Chat display name"))
				}

				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("主聊天身份", "Main Chat Identity")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(120),
					)
					s.consolePill(s.tr("内置保护", "System Protected"), accent.Container, accent.OnContainer)
				})
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10), style.Wrap(true)).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(4)).Children(func() {
						ui.Text(s.tr("显示名称", "Display Name")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
						s.bindInput("botcfg:name", &bu.cfgName, nil).
							Placeholder(ResolveMachineAgentName()).
							OnSubmit(saveMain).Key("cset-main-name").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
					})
					ui.Column().Style(style.Width(176), style.MinWidth(140), style.Gap(4)).Children(func() {
						ui.Text("@Handle").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
						s.bindInput("botcfg:handle", &bu.cfgHandle, nil).
							OnSubmit(saveMain).Key("cset-main-handle").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
					})
				})
				ui.Row().Key("cset-main-prompt-lock").Style(
					style.Width(style.Fill), style.MinWidth(0),
					style.Padding(10, 12), style.Radius(lk.RInner), style.Gap(8), style.Align(style.Center),
					style.Background(lk.TonalBg),
				).Children(func() {
					ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Text(s.tr("主聊天内置系统提示词与协调规则不对外公开，且不可查看或编辑；默认模型与全局连接器/MCP 请在对应设置页调整。",
						"Main Chat's built-in system instructions and coordination rules are confidential and non-editable.")).
						Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.5), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
				})
				ui.Row().Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
					s.consolePrimaryBtn("cset-main-save", s.tr("保存名称", "Save Identity"), saveMain)
				})
			})
			return
		}

		// SPECIALIST BOT: Full Configuration Cards (Identity/Model/WorkDir + Instructions + Filterable MCP/Skill Matrix)
		saveSpec := func() {
			name := strings.TrimSpace(s.strSig("botcfg:name", &bu.cfgName).Peek())
			handle := strings.TrimSpace(s.strSig("botcfg:handle", &bu.cfgHandle).Peek())
			role := strings.TrimSpace(s.strSig("botcfg:role", &bu.cfgRole).Peek())
			prompt := strings.TrimSpace(s.strSig("botcfg:prompt", &bu.cfgPrompt).Peek())
			wd := strings.TrimSpace(s.strSig("botcfg:workdir", &bu.cfgWorkDir).Peek())
			patch := botroster.UpdateBotPatch{
				Name:         &name,
				Handle:       &handle,
				Role:         &role,
				SystemPrompt: &prompt,
				WorkDir:      &wd,
			}
			if _, err := s.UpdateBotProfileAndSession(bp.ID, patch); err != nil {
				s.viewsSetNotice(err.Error())
				return
			}
			s.viewsSetNotice(s.tr("已保存 Bot 设置：", "Saved Bot settings: ") + name)
		}

		// Card A: Specialist Identity, Model & Working Directory
		pal := botAvatarPalette(bp.AvatarSeed)
		s.consoleCard("c-set-bot-profile", func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Row().Style(style.Grow(1), style.MinWidth(160), style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Box().Style(style.Width(9), style.Height(9), style.Radius(5), style.Background(pal.Primary), style.NoShrink(true))
					ui.Text(s.tr("基础身份、模型与工作目录", "Identity, Model & Working Folder")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0),
					)
				})
				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
					s.consoleQuietBtn("cset-bot-open-chat", s.tr("进入对话 →", "Open Chat →"), func() {
						s.OpenBotOrGroupInBoard(bp.ID)
					})
					csetConfirmKey := "cset-bot:" + bp.ID
					if s.isDeleteConfirmArmed(csetConfirmKey) {
						s.renderInlineDeleteConfirmPills("cset-bot-del", s.tr("确认删除", "Delete"), true, func() {
							s.console.deleteConfirmKey = ""
							delName := bp.Name
							if err := s.DeleteSpecialistBotSession(bp.ID); err != nil {
								s.viewsSetNotice(s.tr("删除 Bot 失败：", "Failed to delete Bot: ") + err.Error())
								return
							}
							bu.settingsBotID = ""
							bu.cfgBotID = ""
							s.viewsSetNotice(s.tr("已删除专职 Bot：", "Deleted Bot: ") + delName)
						})
					} else {
						s.consoleMutedGhostBtn("cset-bot-del", s.tr("删除 Bot", "Delete Bot"), true, func() {
							s.armDeleteConfirm(csetConfirmKey)
						})
					}
				})
			})

			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(10), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(4)).Children(func() {
					ui.Text(s.tr("名称", "Name")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
					s.bindInput("botcfg:name", &bu.cfgName, nil).
						OnSubmit(saveSpec).Key("cset-bot-name").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
				})
				ui.Column().Style(style.Width(176), style.MinWidth(140), style.Gap(4)).Children(func() {
					ui.Text("@Handle").Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
					s.bindInput("botcfg:handle", &bu.cfgHandle, nil).
						OnSubmit(saveSpec).Key("cset-bot-handle").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
				})
			})

			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(s.tr("一句话职责（供团队 list_bots 自动发现）", "Role (for list_bots discovery)")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				s.bindInput("botcfg:role", &bu.cfgRole, nil).
					Placeholder(s.tr("如：负责 Go 并发与架构评审", "e.g. Go concurrency & architecture reviewer")).
					OnSubmit(saveSpec).Key("cset-bot-role").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
			})

			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(s.tr("独立默认工作目录", "Working Folder")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				s.bindInput("botcfg:workdir", &bu.cfgWorkDir, nil).
					Placeholder(s.tr("留空则使用默认工作区", "Empty = default workspace")).
					OnSubmit(saveSpec).Key("cset-bot-wd").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
			})

			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).Children(func() {
				ui.Text(s.tr("专属模型", "Dedicated Model")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					for _, mod := range []string{"", "deepseek-v4-flash", "deepseek-v4-pro"} {
						mod := mod
						sel := bp.Model == mod
						lbl := mod
						if lbl == "" {
							lbl = s.tr("继承全局默认", "Inherit Default")
						}
						bg, fg, fw := lk.TonalBg, theme.Ink2, style.Weight(500)
						hoverBg := lk.RowHover
						if sel {
							bg, fg, fw = lk.SelBg, lk.SelFg, style.Weight(600)
							hoverBg = bg
						}
						ui.Row().Key("cset-bot-mod-"+lbl).Style(
							style.Height(28), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(hoverBg)),
							style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
						}).OnClick(func() {
							v := mod
							_, _ = s.UpdateBotProfileAndSession(bp.ID, botroster.UpdateBotPatch{Model: &v})
						})
					}
				})
			})

			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
				ui.Text(s.tr("专属指令（Instructions）", "Specialist Instructions")).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink3))
				s.bindArea("botcfg:prompt", &bu.cfgPrompt, nil).Lines(4, 10).
					Placeholder(s.tr("定义该专职 Bot 的领域规范、检查清单或回答风格…", "Domain rules, checklists, or output format…")).
					Key("cset-bot-prompt").Style(style.Width(style.Fill), style.MinWidth(0), s.consoleInputStyle())
			})

			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Justify(style.End), style.Gap(8), style.Wrap(true)).Children(func() {
				s.consolePrimaryBtn("cset-bot-save", s.tr("保存 Bot 配置", "Save Bot Profile"), saveSpec)
			})
		})

		// Card B: Spacious Per-Bot MCP & Skill Configuration with Filter & Search
		packs := s.collectCapabilityPacks()
		alwaysCnt, catalogCnt, offCnt := s.countBotPackStates(bp, packs)
		capFilter := bu.settingsCapFilter
		if capFilter == "" {
			capFilter = "all"
		}
		s.consoleCard("c-set-bot-caps", func() {
			ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(8)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(s.tr("MCP 与 Skill 能力开关", "Per-Bot MCP & Skill Capabilities")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					ui.Text(fmt.Sprintf(
						s.tr("已配置 %d 常驻 · %d 按需加载 · %d 关闭（切换在下一轮生效，不打断当前轮 KV 缓存）。",
							"%d always · %d on-demand · %d off (applies cleanly between turns)."),
						alwaysCnt, catalogCnt, offCnt,
					)).Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
				})

				filterIDs := []string{"all", "mcp", "skill"}
				filterIdx := 0
				for i, id := range filterIDs {
					if id == capFilter {
						filterIdx = i
						break
					}
				}
				ui.Row().Style(
					style.Width(style.Fill), style.MinWidth(0),
					style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(8), style.Wrap(true),
				).Children(func() {
					s.consoleFilterChips("cset-bot-cap-filter", []string{
						s.tr("全部", "All"),
						"MCP",
						"Skill",
					}, filterIdx, func(i int) {
						bu.settingsCapFilter = filterIDs[i]
						s.invalidate()
					})
					ui.Row().Style(
						style.Width(196), style.MinWidth(140), style.Height(30), style.Padding(0, 10), style.Radius(999), style.Gap(6),
						style.Align(style.Center), style.Background(lk.Field),
					).Children(func() {
						ui.Icon(iconSearch).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
						s.bindInput("bot:set:capq", &bu.settingsCapQuery, func(string) { s.invalidate() }).
							Placeholder(s.tr("搜索 MCP 或 Skill…", "Filter MCP / Skill…")).
							Key("cset-bot-capq").Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.Background(style.Transparent), style.BorderWidth(0))
					})
				})
			})

			q := strings.ToLower(strings.TrimSpace(bu.settingsCapQuery))
			var filtered []botroster.CapabilityPackSpec
			for _, p := range packs {
				if capFilter != "all" && p.Kind != capFilter {
					continue
				}
				if q != "" && !strings.Contains(strings.ToLower(p.Name+" "+p.Summary), q) {
					continue
				}
				filtered = append(filtered, p)
			}

			if len(filtered) == 0 {
				ui.Text(s.tr("没有匹配的 MCP 或 Skill 项。", "No matching MCP servers or skills.")).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.Padding(8, 2))
				return
			}

			s.consoleList("cset-bot-cap-list", len(filtered), func(i int) {
				p := filtered[i]
				curState := p.State
				if p.Kind == "mcp" {
					if st, has := bp.MCPStates[p.Name]; has {
						curState = st
					}
				} else {
					if st, has := bp.SkillStates[p.Name]; has {
						curState = st
					}
				}
				s.consoleRow("cset-bcap-"+p.Kind+"-"+p.Name, nil, func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(p.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							s.consolePill(strings.ToUpper(p.Kind), lk.TonalBg, theme.Ink2)
						})
						if sum := strings.TrimSpace(p.Summary); sum != "" {
							ui.Text(oneLine(sum, 72)).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.SingleLine(true))
						}
					})
					ui.Row().Style(style.Gap(4), style.NoShrink(true)).Children(func() {
						for _, opt := range []struct {
							st  botroster.CapabilityState
							lbl string
						}{
							{botroster.StateAlways, s.tr("常驻", "Always")},
							{botroster.StateCatalog, s.tr("按需", "On-Demand")},
							{botroster.StateOff, s.tr("关闭", "Off")},
						} {
							opt := opt
							sel := curState == opt.st
							bg, fg, fw := lk.TonalBg, theme.Ink2, style.Weight(500)
							if sel {
								bg, fg, fw = lk.SelBg, lk.SelFg, style.Weight(600)
							}
							ui.Row().Key(fmt.Sprintf("cset-bcap-%s-%s-%s", p.Kind, p.Name, opt.st)).Style(
								style.Height(26), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
								style.Background(bg), style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(p.Name + " " + opt.lbl).Children(func() {
								ui.Text(opt.lbl).Style(style.FontSize(11), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
							}).OnClick(func() {
								var patch botroster.UpdateBotPatch
								if p.Kind == "mcp" {
									patch.MCPStates = map[string]botroster.CapabilityState{p.Name: opt.st}
								} else {
									patch.SkillStates = map[string]botroster.CapabilityState{p.Name: opt.st}
								}
								_, _ = s.UpdateBotProfileAndSession(bp.ID, patch)
							})
						}
					})
				})
			})
		})
	}

	newLbl := s.tr("+ 新建专职 Bot", "+ New Bot")
	if bu.settingsNewOpen {
		newLbl = s.tr("收起新建", "Cancel")
	}

	if s.useMasterDetailLayout(lk) {
		ui.Row().Key("c-set-bots-split").Style(
			style.Width(style.Fill), style.MinWidth(0), style.Gap(16), style.Align(style.Start),
		).Children(func() {
			// Left Master Bot List Pane (fixed 236px, single adaptive lk.Tile container)
			ui.Column().Key("c-set-bots-roster").Style(
				style.Width(236), style.NoShrink(true),
				style.Padding(14, 10), style.Radius(lk.ROuter), style.Gap(8),
				style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
			).Children(func() {
				// Header + compact "+ 新建专职 Bot" CTA
				ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(0, 6), style.Gap(8)).Children(func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
						ui.Text(s.tr("Bots 团队与能力设置", "Bots Team & Capability Settings")).Style(
							style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink),
							style.Grow(1), style.MinWidth(0), style.LineHeight(1.3),
						)
						ui.Text(fmt.Sprintf("%d", len(allBots))).Style(
							style.FontSize(lk.Type.Caption), style.FontWeight(500), style.TextColor(theme.Ink3), style.NoShrink(true),
						)
					})

					btnBg, btnFg := accent.Primary, accent.OnPrimary
					btnHover := accent.Primary.Alpha(0.90)
					if bu.settingsNewOpen {
						btnBg, btnFg = lk.TonalBg, theme.Ink
						btnHover = lk.RowHover
					}
					ui.Row().Key("cset-bot-new-btn").Style(
						style.Width(style.Fill), style.Height(30), style.Padding(0, 12), style.Radius(999),
						style.Align(style.Center), style.Justify(style.Center), style.Gap(6),
						style.Background(btnBg), style.Hover(style.Background(btnHover)),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(newLbl).Children(func() {
						ui.Text(newLbl).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(btnFg), style.SingleLine(true))
					}).OnClick(toggleNewForm)
				})

				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider))

				// Vertical Bot List
				ui.Column().Key("cset-bot-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(4)).Children(func() {
					for _, b := range allBots {
						b := b
						act := !bu.settingsNewOpen && b.ID == selectedID
						pal := botAvatarPalette(b.AvatarSeed)
						bg, hoverBg := style.Transparent, lk.RowHover
						fg, subFg, fw := theme.Ink, theme.Ink3, style.Weight(500)
						barCol := style.Transparent
						if act {
							bg, hoverBg = lk.SelBg, lk.SelBg
							fg, subFg, fw = lk.SelFg, lk.SelFg.Alpha(0.76), style.Weight(600)
							barCol = lk.Accent.Primary
						}
						lbl := b.Name
						if b.IsMain {
							lbl = fmt.Sprintf("%s (%s)", b.Name, s.tr("主聊天", "Main"))
						}
						ui.Row().Key("cset-bpill-"+b.ID).Style(
							style.Width(style.Fill), style.MinWidth(0), style.Padding(8, 10, 8, 6),
							style.Radius(lk.RInner), style.Gap(8), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(hoverBg)),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Box().Style(
								style.Width(3), style.Height(24), style.Radius(999),
								style.Background(barCol), style.NoShrink(true),
							)
							ui.Box().Style(
								style.Width(8), style.Height(8), style.Radius(4),
								style.Background(pal.Primary), style.NoShrink(true),
							)
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(5)).Children(func() {
									ui.Text(b.Name).Style(
										style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg),
										style.SingleLine(true), style.Grow(1), style.MinWidth(0),
									)
									if b.IsMain {
										tagBg, tagFg := lk.TonalBg, theme.Ink3
										if act {
											tagBg, tagFg = lk.Tile.Alpha(0.70), lk.SelFg
										}
										ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(tagBg), style.NoShrink(true)).Children(func() {
											ui.Text(s.tr("主聊天", "Main")).Style(style.FontSize(10), style.FontWeight(500), style.TextColor(tagFg), style.SingleLine(true))
										})
									}
								})
								ui.Text(botModelSubtitle(b)).Style(
									style.FontSize(lk.Type.Caption), style.TextColor(subFg), style.SingleLine(true),
								)
							})
						}).OnClick(func() {
							bu.settingsNewOpen = false
							bu.settingsBotID = b.ID
							bu.cfgBotID = ""
							s.invalidate()
						})
					}
				})
			})

			// Right Detail Pane (Grow(1), MinWidth(0))
			ui.Column().Key("c-set-bots-detail").Style(
				style.Grow(1), style.MinWidth(0), style.Gap(14),
			).Children(func() {
				renderSelectedBotDetail()
			})
		})
		return
	}

	// Compact / narrow floating card fallback: top wrapping selector card + detail below
	ui.Column().Key("c-set-bots-compact").Style(
		style.Width(style.Fill), style.MinWidth(0), style.Gap(12),
	).Children(func() {
		s.consoleCard("c-set-bots-roster", func() {
			ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(2)).Children(func() {
					ui.Text(s.tr("Bots 团队与能力设置", "Bots Team & Capability Settings")).Style(
						style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					ui.Text(s.tr("集中管理每个专职 Bot 的模型、工作目录、专属指令及独立 MCP / Skill 开关。", "Manage each specialist Bot's model, working folder, instructions, and per-Bot MCP / Skill switches.")).Style(
						style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3),
					)
				})
				s.consolePrimaryBtn("cset-bot-new-btn", newLbl, toggleNewForm)
			})

			ui.Row().Key("cset-bot-pills").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6), style.Wrap(true), style.Padding(4, 0, 0, 0)).Children(func() {
				for _, b := range allBots {
					b := b
					act := !bu.settingsNewOpen && b.ID == selectedID
					pal := botAvatarPalette(b.AvatarSeed)
					bg, hoverBg := lk.TonalBg, lk.RowHover
					fg, fw := theme.Ink2, style.Weight(500)
					if act {
						bg, hoverBg = lk.SelBg, lk.SelBg
						fg, fw = lk.SelFg, style.Weight(600)
					}
					lbl := b.Name
					if b.IsMain {
						lbl = fmt.Sprintf("%s (%s)", b.Name, s.tr("主聊天", "Main"))
					}
					ui.Row().Key("cset-bpill-"+b.ID).Style(
						style.Height(30), style.Padding(0, 11), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(hoverBg)),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Box().Style(style.Width(7), style.Height(7), style.Radius(4), style.Background(pal.Primary), style.NoShrink(true))
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						bu.settingsNewOpen = false
						bu.settingsBotID = b.ID
						bu.cfgBotID = ""
						s.invalidate()
					})
				}
			})
		})
		renderSelectedBotDetail()
	})
}

func (s *Shell) renderRightDrawerGroupConfig(groupID string) {
	grp, ok := s.botSvc.Rooms.GetGroup(groupID)
	if !ok {
		return
	}
	accent := s.consoleAccent()
	allBots := s.botSvc.Roster.List(false)

	ui.Column().Key("c-grpcfg-card").Style(
		style.Padding(12), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(grp.Name).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("未 @点名 时的响应策略", "Un-mentioned Invite Policy")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		ui.Row().Style(style.Gap(6)).Children(func() {
			for _, m := range []botroom.RoomMode{botroom.ModeAdmin, botroom.ModeEveryone} {
				m := m
				sel := grp.Mode == m
				bg, fg := theme.SurfaceLow, theme.Ink2
				if sel {
					bg, fg = accent.Container, accent.OnContainer
				}
				lbl := "Admin"
				if m == botroom.ModeEveryone {
					lbl = s.tr("Everyone · 全员轮询", "Everyone")
				}
				ui.Box().Key("c-grpcfg-m-"+string(m)).Style(
					style.Padding(4, 10), style.Radius(999), style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg))
				}).OnClick(func() {
					_, _ = s.botSvc.Rooms.SetGroupMode(grp.ID, m)
					s.invalidate()
				})
			}
		})

		ui.Text(s.tr("群成员", "Group Members")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		for _, b := range allBots {
			b := b
			inGroup := slices.Contains(grp.MemberIDs, b.ID)
			ui.Row().Key("c-grpcfg-mem-"+b.ID).Style(
				style.Padding(6, 8), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceLow), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(b.Name).Children(func() {
				ui.Text(b.Name + " (@" + b.Handle + ")").Style(style.FontSize(12), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				tag := s.tr("移出", "Remove")
				if !inGroup {
					tag = s.tr("邀请", "Invite")
				}
				s.consolePill(tag, accent.Container, accent.OnContainer)
			}).OnClick(func() {
				if inGroup {
					_, _ = s.botSvc.Rooms.RemoveMember(grp.ID, b.ID)
				} else {
					_, _ = s.botSvc.Rooms.InviteMember(grp.ID, b.ID)
				}
				s.invalidate()
			})
		}
	})
}
