package shell

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/applog"
	"agentlite/internal/bus"
	"agentlite/internal/macos"
	"agentlite/internal/theme"
)


// ErrSideTaskDepthLimit is returned when attempting to spawn a Side Task from
// another Side Task (strict 1-level parent-child depth limit).
var ErrSideTaskDepthLimit = errors.New("side task depth limit reached: cannot spawn a side task from another side task")

// sideTasksForParent returns all BTW-drawer child Side Task sessions belonging
// to parentID (excluding Readex floating follow-up cards), sorted newest-first.
func (s *Shell) sideTasksForParent(parentID string) []SessionRecord {
	if parentID == "" {
		parentID = s.sess.activeID
		if parentID == "" {
			parentID = mainSessionID
		}
	}
	var out []SessionRecord
	for _, r := range s.sess.records {
		if r.RelationKind == "side_task" && r.SideSurface == "" && r.ParentID == parentID {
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

type childForkSpec struct {
	ParentID          string
	FromEntryID       string
	Title             string
	Surface           string // "" = BTW split drawer, "readex" = Readex floating follow-up card
	ReadexWorkspaceID string
}

// StartSideTask creates a 1-level-deep child Side Task forked from parentID's
// current leaf history (preserving byte-identical JSONL prefix for KV-Cache hits),
// spawns its own concurrent backend runtime, and opens the right-hand Side Task
// Split Pane inside Console.
func (s *Shell) StartSideTask(parentID, title string) (*SessionRecord, error) {
	return s.StartSideTaskFromEntry(parentID, title, "")
}

// StartSideTaskFromEntry creates a 1-level-deep child Side Task forked from
// fromEntryID (or the parent's current leaf when fromEntryID == "").
func (s *Shell) StartSideTaskFromEntry(parentID, title, fromEntryID string) (*SessionRecord, error) {
	res, err := s.forkChildSession(childForkSpec{
		ParentID:    parentID,
		FromEntryID: fromEntryID,
		Title:       title,
		Surface:     "",
	})
	if err != nil {
		return nil, err
	}
	s.console.sideTaskPaneOpen = true
	s.console.activeSideTaskID = res.ID
	s.console.rightDrawerOpen = true
	s.console.rightDrawerTab = "btw"
	s.saveSessions()
	s.invalidate()
	return res, nil
}

// forkChildSession creates and binds a 1-level-deep child session inheriting
// the parent's exact RuntimeProfile, frozen SystemPrompt, and JSONL transcript
// prefix up to FromEntryID without mutating drawer UI state.
func (s *Shell) forkChildSession(spec childForkSpec) (*SessionRecord, error) {
	s.ensureConsoleState()
	parentID := strings.TrimSpace(spec.ParentID)
	if parentID == "" {
		parentID = s.sess.activeID
		if parentID == "" {
			parentID = mainSessionID
		}
	}
	parent := s.sessionByID(parentID)
	if parent == nil {
		return nil, fmt.Errorf("parent session %q not found", parentID)
	}
	if parent.RelationKind == "side_task" {
		return nil, ErrSideTaskDepthLimit
	}

	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	title := strings.TrimSpace(spec.Title)
	if title == "" {
		n := len(s.sideTasksForParent(parentID)) + 1
		title = fmt.Sprintf(s.tr("侧边任务 %d", "Side Task %d"), n)
	}

	prefix := "stask"
	if spec.Surface == "readex" {
		prefix = "rxcard"
	}
	childID := fmt.Sprintf("%s-%d", prefix, now.UnixNano())
	for n := 1; s.sessionByID(childID) != nil; n++ {
		childID = fmt.Sprintf("%s-%d-%d", prefix, now.UnixNano(), n)
	}

	var childSessDir string
	if s.mem != nil {
		childSessDir, _ = s.mem.SessionDir(childID)
	}
	parentFile := strings.TrimSpace(parent.SessionFile)
	parentFileExists := false
	if parentFile != "" {
		if fi, statErr := os.Stat(parentFile); statErr == nil && !fi.IsDir() {
			parentFileExists = true
		}
	}
	parentWorkDir := strings.TrimSpace(parent.WorkDir)
	if parentWorkDir == "" && s.mem != nil {
		parentWorkDir = s.mem.Root()
	}

	fromEntryID := strings.TrimSpace(spec.FromEntryID)
	// Non-destructively fork parent's JSONL at fromEntryID (or current leaf) so
	// the child inherits byte-identical history (KV-Cache prefix sharing) without
	// mutating the parent runtime. When parentID is a cold post-restart or idle
	// session whose dedicated runtime has not bound parent.SessionFile yet, fork
	// directly from parent.SessionFile on disk instead of hitting an empty runtime.
	tryFork := func(entryID string) (string, error) {
		hasLiveParent := parentID == mainSessionID || s.backendFactory == nil || isSyncedRec(parent) || s.hasDedicatedRuntime(parentID)
		if hasLiveParent {
			parentBackend := s.backendForSession(parentID)
			parentBoundToFile := true
			if parentFileExists {
				if sc, ok := parentBackend.(agent.SessionController); ok && sc != nil {
					cur := strings.TrimSpace(sc.CurrentSessionFile())
					bound, wasBound := s.sessionBackendBound(parentID)
					if (!wasBound || filepath.Clean(bound) != filepath.Clean(parentFile)) &&
						(cur == "" || filepath.Clean(cur) != filepath.Clean(parentFile)) {
						parentBoundToFile = false
					}
				}
			}
			if parentBoundToFile {
				if tree, ok := parentBackend.(agent.SessionTreeController); ok && tree != nil {
					return tree.ForkSessionAt(entryID, title)
				}
			}
		}
		if parentFileExists {
			return pigo.ForkSessionFileAt(parentFile, childSessDir, parentWorkDir, entryID, title)
		}
		if !hasLiveParent {
			parentBackend := s.backendForSession(parentID)
			if tree, ok := parentBackend.(agent.SessionTreeController); ok && tree != nil {
				return tree.ForkSessionAt(entryID, title)
			}
		}
		return "", nil
	}

	var childPath string
	var forkErr error
	actualFromEntryID := fromEntryID
	if p, err := tryFork(fromEntryID); err != nil {
		forkErr = err
		// If the recorded entry ID was rotated or compacted out of the parent
		// session, fall back to the parent's current leaf so we still inherit its
		// conversation context instead of dropping to an empty session.
		if fromEntryID != "" && strings.Contains(err.Error(), "not found") {
			if pLeaf, leafErr := tryFork(""); leafErr == nil && strings.TrimSpace(pLeaf) != "" {
				childPath = strings.TrimSpace(pLeaf)
				forkErr = nil
				actualFromEntryID = ""
			}
		}
	} else if strings.TrimSpace(p) != "" {
		childPath = strings.TrimSpace(p)
	}

	parentProfile := strings.TrimSpace(parent.RuntimeProfile)
	if parentProfile == "" {
		if parent.ID == mainSessionID || parent.Kind == "main" {
			parentProfile = "main"
		} else if strings.TrimSpace(parent.Kind) != "" {
			parentProfile = strings.ToLower(strings.TrimSpace(parent.Kind))
		} else {
			parentProfile = "side"
		}
	}
	if frozen := s.SessionFrozenSystemPrompt(parentID); frozen != "" {
		s.SetSessionFrozenSystemPrompt(childID, frozen)
	}

	childBotID := ""
	if parentProfile == "bot" {
		childBotID = parent.BotID
	}

	child := SessionRecord{
		ID:                childID,
		Kind:              "side",
		BotID:             childBotID,
		Title:             title,
		Project:           parent.Project,
		MountedProjects:   slices.Clone(normalizedMounts(parent)),
		SessionFile:       childPath,
		ParentID:          parentID,
		RelationKind:      "side_task",
		ForkedFromEntryID: actualFromEntryID,
		ForkedFromTitle:   parent.Title,
		WorkDir:           parent.WorkDir,
		Model:             parent.Model,
		Thinking:          parent.Thinking,
		PermissionMode:    parent.PermissionMode,
		CreatedAt:         now,
		UpdatedAt:         now,
		// The child continues the parent's transcript, so it keeps the parent's
		// frozen prompt layout and runtime profile for Turn-1 KV-Cache reuse.
		AnchorProject:     parent.AnchorProject,
		PromptLayout:      parent.PromptLayout,
		PrefixRev:         parent.PrefixRev,
		RuntimeProfile:    parentProfile,
		SideSurface:       spec.Surface,
		ReadexWorkspaceID: spec.ReadexWorkspaceID,
	}
	s.sess.records = append(s.sess.records, child)
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	s.sess.cache[childID] = &cachedChatState{}
	if forkErr != nil {
		if spec.Surface == "readex" {
			// Readex cards inject the document section and lab snapshot directly
			// into their prompt; avoid polluting the Q&A card with internal errors.
			applog.Warn("readex", "card_fork_fallback_standalone", "parent", parentID, "entry", fromEntryID, "err", forkErr)
		} else {
			msg := s.tr("继承父会话上下文失败，已以独立上下文启动：", "Failed to inherit parent context; started fresh: ") + forkErr.Error()
			s.sess.cache[childID].msgs = append(s.sess.cache[childID].msgs, &message{
				id:        s.nextMsgID(),
				role:      roleNotice,
				text:      msg,
				isErr:     true,
				done:      true,
				createdAt: now,
			})
			if spec.Surface == "" {
				s.consoleToast(msg)
			}
		}
	}

	// Spawn dedicated concurrent backend and bind it to the forked JSONL snapshot.
	childBackend := s.backendForSession(childID)
	if childPath != "" {
		if sc, ok := childBackend.(agent.SessionController); ok && sc != nil {
			_, _ = sc.SwitchSession(childPath)
			s.markSessionBackendBound(childID, childPath)
		}
	} else if sc, ok := childBackend.(agent.SessionController); ok && sc != nil && s.backendFactory != nil {
		if f, err := sc.NewSessionFile(title); err == nil && f != "" {
			s.markSessionBackendBound(childID, f)
			if rec := s.sessionByID(childID); rec != nil {
				rec.SessionFile = f
				child.SessionFile = f
			}
		}
	}
	if childBackend != nil {
		effModel, effThinking := s.EffectiveSessionModelThinking(childID)
		if effModel != "" || effThinking != "" {
			_ = childBackend.SetModel(effModel, effThinking)
		}
	}
	s.saveSessions()

	res := child
	return &res, nil
}

// SendSideTaskPrompt sends a prompt directly to a Side Task's dedicated backend,
// appending a compact KV-Cache-safe [side_task_scope] tail note on its first
// turn and updating s.sess.cache[sideID] live so the parent's s.chat.msgs is
// never clobbered.
func (s *Shell) SendSideTaskPrompt(sideID, text string) {
	text = strings.TrimSpace(text)
	if text == "" || strings.TrimSpace(sideID) == "" {
		return
	}
	rec := s.sessionByID(sideID)
	if rec == nil {
		return
	}
	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	st := s.sess.cache[sideID]
	if st == nil {
		st = &cachedChatState{}
		s.sess.cache[sideID] = st
	}

	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	st.msgs = append(st.msgs, &message{
		id:        s.nextMsgID(),
		role:      roleUser,
		text:      text,
		done:      true,
		createdAt: now,
	})

	firstTurn := !st.scopeSent
	ctxPrefix := bus.FormatNow(now) + s.lockSessionLangPrefixFor(sideID) + s.chatScopePrefixFor(sideID)
	wire := ctxPrefix + text
	if firstTurn {
		parentTitle := rec.ForkedFromTitle
		if p := s.sessionByID(rec.ParentID); p != nil && strings.TrimSpace(p.Title) != "" {
			parentTitle = p.Title
		}
		wire = wire + fmt.Sprintf(
			"\n\n[side_task_scope: id=%s | parent=%s | title=%s — focused child side-task inheriting parent context; keep replies concise and easy to quote back into the parent thread.]",
			sideID, parentTitle, rec.Title,
		)
	}

	st.running = true
	s.activityBegin(sideID)
	s.setStr("console:sidetask-input", &s.console.sideTaskDraft, "")
	s.recordSessionActivityFor(sideID, true, text)
	s.invalidate()

	targetBackend := s.backendForSession(sideID)
	if targetBackend == nil {
		st.running = false
		s.activitySyncRun(sideID)
		s.invalidate()
		return
	}
	go func() {
		s.waitSessionReady(sideID)
		if err := targetBackend.Prompt(wire); err != nil {
			s.onMain(func() {
				if cst := s.sess.cache[sideID]; cst != nil {
					cst.running = false
					s.activitySyncRun(sideID)
					cst.msgs = append(cst.msgs, &message{
						id:        s.nextMsgID(),
						role:      roleNotice,
						text:      s.tr("侧边任务发送失败：", "Side task send failed: ") + err.Error(),
						isErr:     true,
						done:      true,
						createdAt: time.Now(),
					})
				}
				s.invalidate()
			})
		}
	}()
}

// QuoteSideTaskToParent attaches a numbered sideTaskAnnotation pill from a Side
// Task into the parent session's composer and tucks the split pane cleanly.
func (s *Shell) QuoteSideTaskToParent(sideID, excerpt string) {
	rec := s.sessionByID(sideID)
	title := s.tr("侧边任务", "Side Task")
	parentID := s.sess.activeID
	if rec != nil {
		if strings.TrimSpace(rec.Title) != "" {
			title = rec.Title
		}
		if rec.ParentID != "" {
			parentID = rec.ParentID
		}
	}
	excerpt = strings.TrimSpace(excerpt)
	if excerpt == "" {
		if st := s.sess.cache[sideID]; st != nil {
			for i := len(st.msgs) - 1; i >= 0; i-- {
				if st.msgs[i].role == roleAgent && strings.TrimSpace(st.msgs[i].text) != "" {
					excerpt = strings.TrimSpace(st.msgs[i].text)
					break
				}
			}
		}
	}
	if excerpt == "" {
		return
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	ann := sideTaskAnnotation{
		ID:            fmt.Sprintf("ann-%d-%d", now.UnixNano(), len(s.chat.sideTaskAnnotations)+1),
		SideSessionID: sideID,
		Title:         title,
		Excerpt:       excerpt,
	}
	activeID := s.sess.activeID
	if activeID == "" {
		activeID = mainSessionID
	}
	if parentID == "" || parentID == activeID {
		s.chat.sideTaskAnnotations = append(s.chat.sideTaskAnnotations, ann)
	} else {
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		pst := s.sess.cache[parentID]
		if pst == nil {
			pst = &cachedChatState{}
			s.sess.cache[parentID] = pst
		}
		pst.sideTaskAnnotations = append(pst.sideTaskAnnotations, ann)
	}
	s.console.sideTaskPaneOpen = false
	s.consoleToast(s.tr("已引用侧边任务结论到主输入框", "Quoted side task into parent composer"))
	s.invalidate()
}

// PromoteSideTaskToSession converts a child Side Task into a top-level
// Workbench session in the left sidebar, preserving both inherited parent
// history and all Side Task Q&A turns with unique non-zero IDs, and switches
// straight to it.
func (s *Shell) PromoteSideTaskToSession(sideID string) {
	rec := s.sessionByID(sideID)
	if rec == nil {
		return
	}
	parentID := rec.ParentID
	forkedFromEntry := strings.TrimSpace(rec.ForkedFromEntryID)

	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	childSt := s.sess.cache[sideID]
	if childSt == nil {
		childSt = &cachedChatState{}
		s.sess.cache[sideID] = childSt
	}
	existingChildMsgs := slices.Clone(childSt.msgs)

	// 1. Try reconstructing the authoritative full transcript (inherited parent
	//    turns + completed side-task turns) from the child backend's JSONL.
	var merged []*message
	childBackend := s.backendForSession(sideID)
	if sc, ok := childBackend.(agent.SessionController); ok && sc != nil {
		if sm := sc.SessionMessages(); len(sm) > 0 {
			for _, m := range s.sessionMessagesToMsgs(sm) {
				m.id = s.nextMsgID()
				merged = append(merged, m)
			}
		}
	}

	// 2. If the backend didn't return hydrated parent+child messages (e.g. cold/mock
	//    or un-flushed turns), clone inherited parent messages up to forkedFromEntry.
	if len(merged) == 0 && parentID != "" {
		var parentMsgs []*message
		activeID := s.sess.activeID
		if activeID == "" {
			activeID = mainSessionID
		}
		if parentID == activeID {
			parentMsgs = s.chat.msgs
		} else if pst := s.sess.cache[parentID]; pst != nil {
			parentMsgs = pst.msgs
		}
		for _, pm := range parentMsgs {
			if pm == nil {
				continue
			}
			cp := *pm
			cp.id = s.nextMsgID()
			if len(pm.steps) > 0 {
				cp.steps = slices.Clone(pm.steps)
			}
			if len(pm.ctx) > 0 {
				cp.ctx = slices.Clone(pm.ctx)
			}
			if len(pm.hooks) > 0 {
				cp.hooks = slices.Clone(pm.hooks)
			}
			merged = append(merged, &cp)
			if forkedFromEntry != "" && pm.entryID == forkedFromEntry {
				break
			}
		}
	}

	// 3. Ensure every child Side Task Q&A message (including in-flight or newly
	//    completed turns not yet reflected in SessionMessages) is preserved with
	//    unique non-zero IDs.
	for _, cm := range existingChildMsgs {
		if cm == nil {
			continue
		}
		alreadyPresent := false
		for _, mm := range merged {
			if mm == nil || mm.role != cm.role {
				continue
			}
			if cm.entryID != "" && mm.entryID == cm.entryID {
				alreadyPresent = true
				break
			}
			if (cm.role == roleUser || cm.role == roleAgent) &&
				strings.TrimSpace(mm.text) != "" &&
				strings.TrimSpace(mm.text) == strings.TrimSpace(cm.text) {
				alreadyPresent = true
				break
			}
		}
		if alreadyPresent {
			continue
		}
		cp := *cm
		cp.id = s.nextMsgID()
		if len(cm.steps) > 0 {
			cp.steps = slices.Clone(cm.steps)
		}
		if len(cm.hooks) > 0 {
			cp.hooks = slices.Clone(cm.hooks)
		}
		merged = append(merged, &cp)
	}

	childSt.msgs = merged
	childSt.scopeSent = len(merged) > 0 || childSt.scopeSent

	// Recompute persisted MsgCount and Preview from merged history.
	msgCount := 0
	preview := ""
	for _, m := range merged {
		if m == nil {
			continue
		}
		if m.role == roleUser || (m.role == roleAgent && !m.provisional) {
			msgCount++
			if clean := strings.TrimSpace(strings.ReplaceAll(m.text, "\n", " ")); clean != "" {
				if r := []rune(clean); len(r) > 68 {
					clean = string(r[:68]) + "…"
				}
				preview = clean
			}
		}
	}
	if msgCount > 0 {
		rec.MsgCount = msgCount
	}
	if preview != "" {
		rec.Preview = preview
	}

	// Mark the child backend bound before switchSession so switchSession never
	// calls SwitchSession/NewSessionFile and aborts or wipes the promoted thread.
	s.markSessionBackendBound(sideID, rec.SessionFile)

	rec.ParentID = ""
	rec.RelationKind = ""
	rec.RuntimeProfile = ""
	rec.SideSurface = ""
	rec.ReadexWorkspaceID = ""
	rec.Kind = "workbench"
	if s.data != nil {
		rec.UpdatedAt = s.data.Now()
	} else {
		rec.UpdatedAt = time.Now()
	}
	s.console.sideTaskPaneOpen = false
	s.console.activeSideTaskID = ""
	if s.console.rightDrawerTab == "btw" {
		s.console.rightDrawerTab = "cites"
	}
	s.saveSessions()
	s.switchSession(sideID)
	s.consoleSwitchView(cViewChat)
	s.consoleToast(s.tr("已升级为独立工作台会话", "Promoted to independent workbench session"))
	s.invalidate()
}

// CleanupSideTask closes a Side Task's isolated runtime and removes its record
// and cached messages cleanly.
func (s *Shell) CleanupSideTask(sideID string) {
	if sideID == "" || sideID == mainSessionID {
		return
	}
	idx := slices.IndexFunc(s.sess.records, func(r SessionRecord) bool { return r.ID == sideID })
	if idx < 0 {
		return
	}
	rec := s.sess.records[idx]
	parentID := rec.ParentID
	s.closeSessionRuntime(sideID)
	s.ClearSessionFrozenSystemPrompt(sideID)
	s.sess.records = slices.Delete(s.sess.records, idx, idx+1)
	delete(s.sess.cache, sideID)
	if rec.SessionFile != "" {
		_ = os.Remove(rec.SessionFile)
	}
	if s.console.activeSideTaskID == sideID {
		rem := s.sideTasksForParent(parentID)
		if len(rem) > 0 {
			s.console.activeSideTaskID = rem[0].ID
		} else {
			s.console.activeSideTaskID = ""
			s.console.sideTaskPaneOpen = false
			if s.console.rightDrawerTab == "btw" {
				s.console.rightDrawerTab = "cites"
			}
		}
	}
	s.saveSessions()
	s.invalidate()
}

// ---------- AppShot & Shared Composer Attachment / Queue Strips ----------

// triggerAppShot captures the frontmost external macOS window via AppShot
// without blocking the UI thread and attaches it to s.chat.pendingImages.
func (s *Shell) triggerAppShot() {
	s.captureAppShotAsync()
}

func (s *Shell) notifyAppShotToast(msg string) {
	if s.IsConsoleVisible() {
		s.consoleToast(msg)
		return
	}
	s.toast(msg)
}

// captureAppShotAsync captures the frontmost external macOS window via AppShot
// without blocking the UI thread and attaches it to s.chat.pendingImages.
func (s *Shell) captureAppShotAsync() {
	s.notifyAppShotToast(s.tr("正在抓取前台窗口截图…", "Capturing foreground AppShot…"))
	go func() {
		shot, err := macos.CaptureForegroundAppShot("Agent Lite")
		s.onMain(func() {
			if err != nil {
				msg := s.tr("抓取窗口失败：", "AppShot failed: ") + err.Error()
				if errors.Is(err, os.ErrPermission) {
					msg = s.tr("需要「屏幕录制」权限才能抓取前台窗口截图", "Screen Recording permission is required for AppShot")
				} else if errors.Is(err, macos.ErrNoForegroundWindow) {
					msg = s.tr("未检测到可抓取的前台窗口", "No foreground window available for AppShot")
				}
				s.notifyAppShotToast(msg)
				return
			}
			if !shot.HasImage() {
				s.notifyAppShotToast(s.tr("未能获取到有效 PNG 截图", "AppShot returned no PNG image"))
				return
			}
			lbl := "AppShot"
			if strings.TrimSpace(shot.AppName) != "" {
				lbl = "AppShot · " + strings.TrimSpace(shot.AppName)
			}
			s.chat.pendingImages = append(s.chat.pendingImages, agent.ImageAttachment{
				Data:        base64.StdEncoding.EncodeToString(shot.ImagePNG),
				MimeType:    "image/png",
				Label:       lbl,
				AppName:     strings.TrimSpace(shot.AppName),
				WindowTitle: strings.TrimSpace(shot.WindowTitle),
				AXSummary:   strings.TrimSpace(shot.AXSummary),
			})
			effModel, _ := s.EffectiveSessionModelThinking(s.sess.activeID)
			if !modelSupportsImages(effModel) {
				s.notifyAppShotToast(fmt.Sprintf(
					s.tr("已附加 %s（当前模型 %s 为纯文本模式，已保留窗口标题与文本摘要）", "Attached %s (%s is text-only; window title & AX summary preserved)"),
					lbl, effModel,
				))
			} else {
				s.notifyAppShotToast(fmt.Sprintf(s.tr("已附加 %s", "Attached %s"), lbl))
			}
			s.invalidate()
		})
	}()
}

// modelSupportsImages reports whether model accepts multimodal image inputs.
func modelSupportsImages(model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return true
	}
	return m == "deepseek-v4-flash" || m == "deepseek-flash" || strings.Contains(m, "vision") || strings.Contains(m, "flash")
}

// pendingImagesStrip renders compact Quiet M3E pills for s.chat.pendingImages
// and s.chat.pendingFiles above Mode 1 Lite bar and Mode 2 Chat Panel composer.
func (s *Shell) pendingImagesStrip(keyPrefix string, floating bool) {
	if !s.hasPendingAttachments() {
		return
	}
	height := float32(96)
	if floating {
		height = 64
	}
	ui.Row().Key(keyPrefix+"-pimg-strip").Role(ui.RoleScroll).Label(s.tr("待发送附件", "Pending attachments")).Style(
		style.MaxHeight(height), style.Overflow(style.Scroll), style.NoShrink(true), style.Width(style.Fill),
		style.Gap(6), style.Wrap(true), style.Align(style.Center), style.Padding(0, 2),
	).Children(func() {
		for idx, img := range s.chat.pendingImages {
			idx, img := idx, img
			lbl := strings.TrimSpace(img.Label)
			if lbl == "" {
				lbl = fmt.Sprintf("Image #%d", idx+1)
			}
			tip := lbl
			if img.FilePath != "" {
				tip = img.FilePath
			}
			pillSt := style.Of(
				style.Padding(4, 9), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.MaxWidth(260),
			)
			if floating {
				pillSt = style.Of(pillSt, style.Shadow(theme.Elev1))
			}
			ui.Row().Key(fmt.Sprintf("%s-pimg-%d", keyPrefix, idx)).Style(pillSt).Tooltip(tip).Children(func() {
				s.composerThumb(img)
				ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
				ui.Box().Key(fmt.Sprintf("%s-pimg-rm-%d", keyPrefix, idx)).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("移除图片 ", "Remove image ") + lbl).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.pendingImages) {
						s.chat.pendingImages = slices.Delete(s.chat.pendingImages, idx, idx+1)
						s.syncPendingAttachmentsToDraft()
						s.invalidate()
					}
				})
			})
		}

		for idx, fp := range s.chat.pendingFiles {
			idx, fp := idx, fp
			name := filepath.Base(fp)
			ico := lucide.FileText()
			if info, err := os.Stat(fp); err == nil && info.IsDir() {
				ico = lucide.Folder()
			}
			pillSt := style.Of(
				style.Padding(4, 9), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.MaxWidth(260),
			)
			if floating {
				pillSt = style.Of(pillSt, style.Shadow(theme.Elev1))
			}
			ui.Row().Key(fmt.Sprintf("%s-pfile-%d", keyPrefix, idx)).Style(pillSt).Tooltip(fp).Children(func() {
				ui.Icon(ico).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.NoShrink(true))
				ui.Text(name).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
				ui.Box().Key(fmt.Sprintf("%s-pfile-rm-%d", keyPrefix, idx)).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("移除文件 ", "Remove file ") + name).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.pendingFiles) {
						s.chat.pendingFiles = slices.Delete(s.chat.pendingFiles, idx, idx+1)
						s.syncPendingAttachmentsToDraft()
						s.invalidate()
					}
				})
			})
		}
	})
}

// consoleComposerMetaStrip renders Quiet M3E pills above the composer for:
// - Queued follow-up indicator ("已排队等待本轮结束") while running
// - Attached Side Task annotations (#1, #2…) with remove buttons
// - Attached AppShot / pending images and local file paths with remove buttons
func (s *Shell) consoleComposerMetaStrip() {
	hasQueue := s.chat.running && s.chat.queuedCount > 0
	hasAnns := len(s.chat.sideTaskAnnotations) > 0
	hasImgs := len(s.chat.pendingImages) > 0
	hasFiles := len(s.chat.pendingFiles) > 0
	if !hasQueue && !hasAnns && !hasImgs && !hasFiles {
		return
	}
	accent := s.consoleAccent()

	ui.Row().Key("c-comp-meta-strip").Style(
		style.MaxHeight(96), style.Overflow(style.Scroll), style.NoShrink(true), style.Width(style.Fill),
		style.Gap(6), style.Wrap(true), style.Align(style.Center), style.Padding(0, 2),
	).Children(func() {
		if hasQueue {
			qLbl := s.tr("已排队等待本轮结束", "Queued for next turn")
			if s.chat.queuedCount > 1 {
				qLbl = fmt.Sprintf(s.tr("已排队 %d 条等待本轮结束", "%d queued for next turn"), s.chat.queuedCount)
			}
			ui.Row().Key("c-queue-badge").Style(
				style.Padding(3, 9), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				ui.Icon(lucide.Clock()).Style(style.FontSize(11.5), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Text(qLbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
			})
		}

		for idx, ann := range s.chat.sideTaskAnnotations {
			idx, ann := idx, ann
			ui.Row().Key("c-st-ann-"+ann.ID).Style(
				style.Padding(3, 8, 3, 6), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(accent.Container), style.MaxWidth(280),
			).Children(func() {
				ui.Box().Style(style.Padding(0, 5), style.Radius(999), style.Background(accent.Primary), style.NoShrink(true)).Children(func() {
					ui.Text(fmt.Sprintf("#%d", idx+1)).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnPrimary))
				})
				ui.Text(ann.Title+" · "+consoleExcerpt(ann.Excerpt, 28)).Style(
					style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.OnContainer),
					style.SingleLine(true), style.Grow(1), style.MinWidth(0),
				)
				ui.Box().Key("c-st-ann-rm-"+ann.ID).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("移除引用 #%d", "Remove quote #%d"), idx+1)).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.sideTaskAnnotations) {
						s.chat.sideTaskAnnotations = slices.Delete(s.chat.sideTaskAnnotations, idx, idx+1)
						s.invalidate()
					}
				})
			})
		}

		for idx, img := range s.chat.pendingImages {
			idx, img := idx, img
			lbl := strings.TrimSpace(img.Label)
			if lbl == "" {
				lbl = fmt.Sprintf("Image #%d", idx+1)
			}
			ui.Row().Key(fmt.Sprintf("c-pimg-%d", idx)).Style(
				style.Padding(3, 8), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Icon(lucide.Camera()).Style(style.FontSize(11.5), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
				ui.Box().Key(fmt.Sprintf("c-pimg-rm-%d", idx)).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("移除图片 ", "Remove image ") + lbl).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.pendingImages) {
						s.chat.pendingImages = slices.Delete(s.chat.pendingImages, idx, idx+1)
						s.syncPendingAttachmentsToDraft()
						s.invalidate()
					}
				})
			})
		}

		for idx, fp := range s.chat.pendingFiles {
			idx, fp := idx, fp
			name := filepath.Base(fp)
			ico := lucide.FileText()
			if info, err := os.Stat(fp); err == nil && info.IsDir() {
				ico = lucide.Folder()
			}
			ui.Row().Key(fmt.Sprintf("c-pfile-%d", idx)).Style(
				style.Padding(3, 8), style.Radius(10), style.Gap(5), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.MaxWidth(280),
			).Tooltip(fp).Children(func() {
				ui.Icon(ico).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.NoShrink(true))
				ui.Text(name).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.MinWidth(0))
				ui.Box().Key(fmt.Sprintf("c-pfile-rm-%d", idx)).Style(
					style.Width(16), style.Height(16), style.Radius(8),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("移除文件 ", "Remove file ") + name).Children(func() {
					ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					if idx >= 0 && idx < len(s.chat.pendingFiles) {
						s.chat.pendingFiles = slices.Delete(s.chat.pendingFiles, idx, idx+1)
						s.syncPendingAttachmentsToDraft()
						s.invalidate()
					}
				})
			})
		}
	})
}

// ---------- Right-Hand Side Task Split Pane UI (Quiet M3E Bright) ----------

// consoleSideTaskPane renders the right-hand Side Task Split Pane (used in
// Workbench mode). In IM Chat, consoleSideTaskBody is embedded dynamically as the
// "支线" tab inside consoleRightDrawer so no standalone topbar button is needed.
func (s *Shell) consoleSideTaskPane() {
	accent := s.consoleAccent()
	parentID := s.sess.activeID
	if parentID == "" {
		parentID = mainSessionID
	}
	tasks := s.sideTasksForParent(parentID)

	ui.Row().Key("c-stask-wrap").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Key("c-stask-pane").Style(
			style.Width(style.Fill), style.Height(style.Fill),
			style.Background(theme.SurfaceLow), style.NoShrink(true),
		).Children(func() {
			// Header
			ui.Row().Key("c-stask-hd").Style(
				style.Padding(10, 12), style.Gap(6), style.Align(style.Center), style.NoShrink(true),
			).Children(func() {
				ui.Icon(lucide.Columns2()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Text(s.tr("支线", "BTW")).Style(
					style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
				)
				if len(tasks) > 0 {
					ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
						ui.Text(fmt.Sprint(len(tasks))).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(accent.OnContainer))
					})
				}
				ui.Spacer()
				iconBtn("c-stask-close", s.tr("关闭支线", "Close BTW"), iconClose, iconStyle{
					size: 26, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(func() {
					s.console.sideTaskPaneOpen = false
					s.invalidate()
				})
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			s.consoleSideTaskBody()
		})
	})
}

// consoleSideTaskBody renders the tabs strip, message stream, and composer for
// active /btw side tasks — shared cleanly by both consoleRightDrawer ("支线" tab)
// and consoleSideTaskPane.
func (s *Shell) consoleSideTaskBody() {
	accent := s.consoleAccent()
	parentID := s.sess.activeID
	if parentID == "" {
		parentID = mainSessionID
	}
	tasks := s.sideTasksForParent(parentID)

	activeID := s.console.activeSideTaskID
	found := false
	for _, t := range tasks {
		if t.ID == activeID {
			found = true
			break
		}
	}
	if !found {
		if len(tasks) > 0 {
			activeID = tasks[0].ID
			s.console.activeSideTaskID = activeID
		} else {
			activeID = ""
		}
	}

	stSig := s.strSig("console:sidetask-input", &s.console.sideTaskDraft)

	ui.Column().Key("c-stask-body").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
		// Tabs strip + compact "+ 新建" when parent has active Side Tasks
		if len(tasks) > 0 {
			ui.Row().Key("c-stask-tabs").Style(
				style.Padding(8, 12, 6, 12), style.Gap(5), style.Wrap(true), style.Align(style.Center), style.NoShrink(true),
			).Children(func() {
				for _, t := range tasks {
					t := t
					act := t.ID == activeID
					bg, fg, fw := theme.SurfaceContainer, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					ui.Row().Key("c-stask-tab-"+t.ID).Style(
						style.Height(26), style.Padding(0, 10), style.Radius(999), style.Gap(5), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(func() style.Color {
							if act {
								return bg
							}
							return theme.SurfaceHigh
						}())), style.Cursor(style.CursorPointer), style.NoShrink(true),
					).Role(ui.RoleButton).Label(t.Title).Children(func() {
						ui.Text(consoleExcerpt(t.Title, 16)).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.console.activeSideTaskID = t.ID
						if rec := s.sessionByID(t.ID); rec != nil {
							rec.Unread = false
						}
						s.invalidate()
					})
				}
				ui.Row().Key("c-stask-new").Style(
					style.Height(26), style.Padding(0, 8), style.Radius(999), style.Gap(3), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("+ 新建侧边任务", "+ New Side Task")).Children(func() {
					ui.Icon(iconPlus).Style(style.FontSize(11), style.TextColor(theme.Ink2))
					ui.Text(s.tr("新建", "New")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
				}).OnClick(func() {
					if _, err := s.StartSideTask(parentID, ""); err != nil {
						s.consoleToast(err.Error())
					}
				})
			})
			ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
		}

			if activeID == "" {
				// Empty state
				ui.Column().Key("c-stask-empty").Style(
					style.Grow(1), style.Padding(28, 18), style.Gap(10), style.Align(style.Center), style.Justify(style.Center),
				).Children(func() {
					ui.Box().Style(style.Width(40), style.Height(40), style.Radius(12), style.Background(theme.SurfaceLowest)).Children(func() {
						ui.Icon(lucide.Columns2()).Style(style.FontSize(18), style.TextColor(accent.Primary), style.Margin(style.AutoMargin))
					})
					ui.Text(s.tr("在侧边拆分一条独立支线", "Explore a side question in parallel")).Style(
						style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					ui.Text(s.tr("自动继承当前对话上下文，独立并发推理不打断主线，随时引用结论回主输入框或升级为独立工作台。", "Inherits parent history for instant KV-Cache reuse without polluting your main thread. Quote answers back or promote anytime.")).Style(
						style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink2),
					)
					ui.Row().Key("c-stask-empty-new").Style(
						style.Height(34), style.Padding(0, 14), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Background(accent.Primary), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("新建侧边任务", "New Side Task")).Children(func() {
						ui.Icon(iconPlus).Style(style.FontSize(13), style.TextColor(accent.OnPrimary))
						ui.Text(s.tr("新建侧边任务", "New Side Task")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(accent.OnPrimary))
					}).OnClick(func() {
						if _, err := s.StartSideTask(parentID, ""); err != nil {
							s.consoleToast(err.Error())
						}
					})
				})
				return
			}

			// Active Side Task quick toolbar (Promote & Cleanup)
			ui.Row().Key("c-stask-bar").Style(
				style.Padding(6, 12), style.Gap(6), style.Align(style.Center), style.NoShrink(true),
			).Children(func() {
				ui.Text(s.tr("↳ 继承父上下文 · 独立并发", "↳ Inherited parent context")).Style(
					style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1), style.SingleLine(true),
				)
				ui.Box().Key("c-stask-promote").Style(
					style.Padding(3, 8), style.Radius(999), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("升级为独立会话", "Promote to Session")).Children(func() {
					ui.Text(s.tr("升级为独立会话", "Promote")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
				}).OnClick(func() {
					s.PromoteSideTaskToSession(activeID)
				})
				ui.Box().Key("c-stask-cleanup").Style(
					style.Padding(3, 8), style.Radius(999), style.Background(style.Transparent),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("清理", "Cleanup")).Children(func() {
					ui.Text(s.tr("清理", "Cleanup")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.TomatoD))
				}).OnClick(func() {
					s.CleanupSideTask(activeID)
				})
			})

			// Message stream reading s.sess.cache[activeID]
			st := s.sess.cache[activeID]
			ui.ScrollView().Key("c-stask-scroll").TrackScroll(s.consoleScrollState("stask:"+activeID)).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Padding(10, 12, 16, 12), style.Gap(10)).Children(func() {
					if st == nil || len(st.msgs) == 0 {
						ui.Column().Style(
							style.Padding(14, 12), style.Radius(14), style.Gap(4),
							style.Background(theme.SurfaceLowest),
						).Children(func() {
							ui.Text(s.tr("已继承父会话上下文", "Parent context inherited")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(s.tr("直接提问需要旁查的问题，结果可一键引用回主输入框。", "Ask a focused side question here; quote the answer back into your main thread anytime.")).Style(
								style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink2),
							)
						})
					} else {
						for i, m := range st.msgs {
							m := m
							if m == nil {
								continue
							}
							switch m.role {
							case roleUser:
								ui.Row().Key(fmt.Sprintf("c-stm-%d", i)).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
									ui.Box().Style(
										style.MaxWidth(280), style.Padding(8, 12), style.Radius(14, 4, 14, 14),
										style.Background(accent.Container),
									).Children(func() {
										ui.Text(m.text).Selectable().Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(accent.OnContainer))
									})
								})
							case roleAgent:
								ui.Column().Key(fmt.Sprintf("c-stm-%d", i)).Style(
									style.Width(style.Fill), style.Padding(10, 12), style.Radius(14), style.Gap(8),
									style.Background(theme.SurfaceLowest),
								).Children(func() {
									markdown.View(m.text, s.markdownOptsForSurface(activeID, m, s.imMarkdownOpts(), widgetSurfaceSummary))
									s.renderMessagePartsForSessionSized(activeID, m, true, widgetSurfaceSummary)
									if m.done && strings.TrimSpace(m.text) != "" {
										ui.Row().Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
											ui.Box().Key(fmt.Sprintf("c-st-quote-%d", i)).Style(
												style.Padding(3, 9), style.Radius(999), style.Background(theme.SecContainer),
												style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
											).Role(ui.RoleButton).Label(s.tr("引用回主输入框", "Quote to Parent")).Children(func() {
												ui.Text(s.tr("引用回主输入框", "Quote to Parent")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.OnSecContainer))
											}).OnClick(func() {
												s.QuoteSideTaskToParent(activeID, m.text)
											})
											ui.Box().Key(fmt.Sprintf("c-st-prom-%d", i)).Style(
												style.Padding(3, 8), style.Radius(999), style.Background(theme.SurfaceLow),
												style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
											).Role(ui.RoleButton).Label(s.tr("升级为独立会话", "Promote to Session")).Children(func() {
												ui.Text(s.tr("升级为独立会话", "Promote")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
											}).OnClick(func() {
												s.PromoteSideTaskToSession(activeID)
											})
											ui.Box().Key(fmt.Sprintf("c-st-clean-%d", i)).Style(
												style.Padding(3, 8), style.Radius(999), style.Background(style.Transparent),
												style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
											).Role(ui.RoleButton).Label(s.tr("清理", "Cleanup")).Children(func() {
												ui.Text(s.tr("清理", "Cleanup")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
											}).OnClick(func() {
												s.CleanupSideTask(activeID)
											})
										})
									}
								})
							case roleNotice:
								fg := theme.Ink2
								if m.isErr {
									fg = theme.TomatoD
								}
								ui.Box().Key(fmt.Sprintf("c-stm-%d", i)).Style(style.Padding(6, 10), style.Radius(10), style.Background(theme.SurfaceContainer)).Children(func() {
									ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(fg))
								})
							}
						}
					}
					if st != nil && st.running {
						ui.Row().Key("c-stask-busy").Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 2)).Children(func() {
							s.renderAgentActivityOrb("c-stask-busy-orb", activeID, 18)
							lbl := s.tr("侧边推理中…", "Running side task…")
							if strings.TrimSpace(st.tool) != "" {
								lbl = st.tool
							}
							ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
						})
					}
				})
			})

			// Independent compact composer at bottom
			ui.Box().Key("c-stask-comp-wrap").Style(style.Padding(8, 12, 12, 12), style.NoShrink(true)).Children(func() {
				ui.Row().Key("c-stask-comp").Style(
					style.Padding(6, 8, 6, 12), style.Radius(20), style.Gap(6), style.Align(style.End),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Shadow(theme.Elev1),
				).Children(func() {
					ui.TextArea(stSig).Lines(1, 3).Placeholder(
						s.tr("在侧边子会话提问… Enter 发送", "Ask side task… Enter to send"),
					).OnChange(func() {
						s.console.sideTaskDraft = stSig.Peek()
					}).OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							txt := strings.TrimSpace(k.Text())
							if txt != "" {
								k.SetText("")
								s.SendSideTaskPrompt(activeID, txt)
							}
							return true
						}
						return false
					}).Style(
						style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.FontSize(12.5), style.LineHeight(1.4),
						style.Background(style.Transparent), style.BorderWidth(0), style.Padding(4, 0),
					)

					ui.Box().Key("c-stask-send").Style(
						style.Width(28), style.Height(28), style.Radius(14),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
						style.Dynamic(func() style.Attr {
							_ = s.revSig().Get()
							_ = s.themeSig().Get()
							curSt := s.sess.cache[activeID]
							if curSt != nil && curSt.running {
								return style.Of(
									style.Background(theme.Ink.Alpha(0.10)),
									style.Hover(style.Background(theme.Ink.Alpha(0.16))),
								)
							}
							if strings.TrimSpace(stSig.Get()) == "" {
								return style.Of(
									style.Background(theme.Ink.Alpha(0.08)),
									style.Cursor(style.CursorDefault),
								)
							}
							return style.Background(accent.Primary)
						}),
					).Role(ui.RoleButton).Label(func() string {
						_ = s.revSig().Get()
						if curSt := s.sess.cache[activeID]; curSt != nil && curSt.running {
							return s.tr("停止侧边任务", "Stop Side Task")
						}
						return s.tr("发送侧边任务", "Send Side Task")
					}).Children(func() {
						ui.Dynamic(func() {
							_ = s.revSig().Get()
							_ = s.themeSig().Get()
							curSt := s.sess.cache[activeID]
							if curSt != nil && curSt.running {
								ui.Icon(iconStop).Key("c-stask-ico-stop").Style(style.FontSize(10.5), style.TextColor(theme.TomatoD), style.Margin(style.AutoMargin))
								return
							}
							fg := accent.OnPrimary
							if strings.TrimSpace(stSig.Get()) == "" {
								fg = theme.Ink.Alpha(0.38)
							}
							ui.Icon(iconSend).Key("c-stask-ico-send").Style(style.FontSize(12.5), style.TextColor(fg), style.Margin(style.AutoMargin))
						})
					}).OnClick(func() {
						if curSt := s.sess.cache[activeID]; curSt != nil && curSt.running {
							if b := s.backendForSession(activeID); b != nil {
								go func() { _ = b.Abort() }()
							}
							curSt.running = false
							s.activitySyncRun(activeID)
							s.consoleToast(s.tr("已停止侧边任务", "Side task stopped"))
							s.invalidate()
							return
						}
						txt := strings.TrimSpace(stSig.Peek())
						if txt == "" {
							txt = strings.TrimSpace(s.console.sideTaskDraft)
						}
						if txt != "" {
							s.SendSideTaskPrompt(activeID, txt)
						}
					})
				})
			})
	})
}
