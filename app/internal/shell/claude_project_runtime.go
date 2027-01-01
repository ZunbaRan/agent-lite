package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"agentlite/internal/applog"
	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/worktree"
)

// ==================== CLAUDE PROJECT ORCHESTRATOR RUNTIME ====================
//
// Powers the live Coordinator (Main Chat) -> Sub-Thread execution engine:
//   - 1-to-1 persistent Coordinator session ("proj-coord-<slug>") per Project.
//   - Cloud ("cloud" ☁️, runs on connected server when available) vs Local ("local" 💻,
//     runs on this Mac in trusted/bound folder, or queues waiting for device wake).
//   - Automatic 3-state sub-thread lifecycle: Working -> Waiting on you / Idle -> Resolved.
//   - Proactive [项目子线程回调] wakeup into Coordinator + Needs-You summary & IM push.
//   - /btw <task> & /fork [title] slash commands right inside Project Main Chat.

const (
	RelProjectCoordinator = "project_coordinator"
	RelProjectThread      = "project_thread"
)

var projThreadSeq atomic.Uint64

func isClaudeProjectInternalRelation(rel string) bool {
	return rel == RelProjectCoordinator || rel == RelProjectThread
}

// ProjectTrustedRootsForSession returns the additional sandbox-approved local
// folder roots configured on a Claude Project ("Folders Agent can use without asking").
func (s *Shell) ProjectTrustedRootsForSession(sessionID string) []string {
	if s == nil {
		return nil
	}
	projID := s.projectGrantForSession(sessionID)
	if projID == "" {
		return nil
	}
	cfg := s.GetClaudeProjectConfig(projID)
	if !cfg.Environment.LocalComputerEnabled {
		return nil
	}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		expanded := filepath.Clean(expandHomeTilde(p))
		if !slices.Contains(out, expanded) {
			out = append(out, expanded)
		}
	}
	for _, f := range cfg.Environment.TrustedFolders {
		add(f)
	}
	add(cfg.ActiveLocalFolder)
	for _, rp := range cfg.Environment.Repos {
		add(rp.LocalPath)
	}
	return out
}

// SessionExtraEnv returns per-project secret environment variables (from
// Project Settings -> Environment) to inject into a session's pi-go runtime.
// Only sessions created for the project get them, and a Team Project has none.
func (s *Shell) SessionExtraEnv(sessionID string) map[string]string {
	if s == nil {
		return nil
	}
	projID := s.projectGrantForSession(sessionID)
	if projID == "" {
		return nil
	}
	return s.GetProjectEnvVars(projID)
}

// EnsureProjectCoordinatorSession guarantees the 1-to-1 persistent Main Chat
// (Coordinator) session exists for projectID. Must be called on the UI thread
// (or via runOnUI).
func (s *Shell) EnsureProjectCoordinatorSession(projectID string) *SessionRecord {
	if s == nil {
		return nil
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return nil
	}
	cfg := s.GetClaudeProjectConfig(slug)
	coordID := cfg.CoordinatorSessionID
	if coordID == "" {
		coordID = "proj-coord-" + slug
	}

	projTitle := slug
	if s.mem != nil {
		for _, pm := range s.mem.ListProjects(true) {
			if pm.ID == slug {
				projTitle = pm.Title
				break
			}
		}
	}

	team := s.isPrimaryServerTeamProject(slug)
	lanPeer := project.TeamProjectID(slug) && !team
	existing := s.sessionByID(coordID)
	if team && existing != nil && isSyncedRec(existing) {
		// Each member's desktop Main Chat (My Lead) runs locally on their client
		// so it can orchestrate BOTH cloud sandbox sub-threads and local Mac
		// sub-threads (with full multimodal image paste and local permission tiers).
		if existing.MsgCount > 0 {
			nextID := fmt.Sprintf("proj-coord-%s-%d", slug, time.Now().Unix())
			oldID := existing.ID
			now := time.Now()
			cfg, _ = s.UpdateClaudeProjectConfig(slug, func(c *ClaudeProjectConfig) {
				c.Threads[oldID] = ClaudeThreadState{
					SessionID: oldID,
					Title:     "主控对话（旧云端记录）",
					Status:    ProjThreadResolved,
					Target:    ProjTargetCloud,
					CreatedAt: now,
					UpdatedAt: now,
				}
				c.CoordinatorSessionID = nextID
			})
			coordID = nextID
			existing = nil
		} else {
			s.closeSessionRuntime(existing.ID)
			existing.Home, existing.SyncMode, existing.ServerID = "", "", ""
			s.saveSessions()
		}
	}
	if existing != nil {
		changed := false
		if lanPeer && isSyncedRec(existing) && existing.ServerID == "" {
			// Heal a LAN-peer project coordinator that was previously mis-tagged
			// as server-homed when a separate primary Team Server was also configured.
			s.closeSessionRuntime(existing.ID)
			existing.Home, existing.SyncMode = "", ""
			stripErr := func(msgs []*message) []*message {
				return slices.DeleteFunc(msgs, func(m *message) bool {
					return m != nil && strings.Contains(m.text, "not found: team project ")
				})
			}
			if s.activeSessID() == existing.ID {
				s.chat.msgs = stripErr(s.chat.msgs)
			}
			if st := s.sess.cache[existing.ID]; st != nil {
				st.msgs = stripErr(st.msgs)
			}
			changed = true
		}
		if cfg.CoordinatorModel != "" && existing.Model != cfg.CoordinatorModel {
			existing.Model = cfg.CoordinatorModel
			changed = true
		}
		if cfg.CoordinatorThinking != "" && existing.Thinking != cfg.CoordinatorThinking {
			existing.Thinking = wbClampThinkingForModel(existing.Model, cfg.CoordinatorThinking)
			changed = true
		}
		if changed {
			s.saveSessions()
		}
		return existing
	}

	effModel, effThink := s.EffectiveSessionModelThinking("")
	if cfg.CoordinatorModel != "" {
		effModel = cfg.CoordinatorModel
	}
	if cfg.CoordinatorThinking != "" {
		effThink = wbClampThinkingForModel(effModel, cfg.CoordinatorThinking)
	} else {
		effThink = wbClampThinkingForModel(effModel, effThink)
	}

	now := time.Now()
	rec := SessionRecord{
		ID:              coordID,
		Kind:            "workbench",
		RelationKind:    RelProjectCoordinator,
		Title:           projTitle + " · Coordinator",
		Project:         slug,
		MountedProjects: []string{slug},
		WorkDir:         s.resolveProjectDefaultWorkDir(slug, cfg),
		Model:           effModel,
		Thinking:        effThink,
		PermissionMode:  "auto-safe",
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	_ = s.anchorRecordToProject(&rec, slug)

	if s.sess.cache == nil {
		s.sess.cache = map[string]*cachedChatState{}
	}
	if s.sess.cache[coordID] == nil {
		s.sess.cache[coordID] = &cachedChatState{}
	}
	s.sess.records = append([]SessionRecord{rec}, s.sess.records...)
	s.saveSessions()
	if s.mem != nil {
		_, _ = s.mem.SessionDir(coordID)
	}
	return s.sessionByID(coordID)
}

func veScopeOf(s *Shell, slug string) string {
	if s == nil || s.mem == nil {
		return "personal"
	}
	if project.TeamProjectID(slug) {
		return string(project.ScopeShared)
	}
	if s.isolatedProjectSet()[slug] {
		return "isolated"
	}
	return "personal"
}

func (s *Shell) resolveProjectDefaultWorkDir(slug string, cfg ClaudeProjectConfig) string {
	if f := strings.TrimSpace(cfg.ActiveLocalFolder); f != "" {
		exp := expandHomeTilde(f)
		if fi, err := os.Stat(exp); err == nil && fi.IsDir() {
			return exp
		}
	}
	for _, rp := range cfg.Environment.Repos {
		if lp := strings.TrimSpace(rp.LocalPath); lp != "" {
			exp := expandHomeTilde(lp)
			if fi, err := os.Stat(exp); err == nil && fi.IsDir() {
				return exp
			}
		}
	}
	for _, tf := range cfg.Environment.TrustedFolders {
		exp := expandHomeTilde(strings.TrimSpace(tf))
		if exp != "" {
			if fi, err := os.Stat(exp); err == nil && fi.IsDir() {
				return exp
			}
		}
	}
	if s.mem != nil {
		projDir := filepath.Join(s.mem.Root(), "projects", slug)
		_ = os.MkdirAll(projDir, 0o700)
		return projDir
	}
	return ""
}

// buildClaudeProjectContextBlock generates the live [claude_project_orchestrator]
// or [claude_project_subthread] context block injected via chatScopePrefixFor.
func (s *Shell) buildClaudeProjectContextBlock(rec *SessionRecord) string {
	if s == nil || rec == nil || !isClaudeProjectInternalRelation(rec.RelationKind) {
		return ""
	}
	projID := s.projectIDForSession(rec.ID)
	if projID == "" {
		return ""
	}
	cfg := s.GetClaudeProjectConfig(projID)
	rules := ""
	if s.mem != nil {
		rules = strings.TrimSpace(s.mem.ReadProjectRules(projID))
	}
	autoMem := s.ReadProjectAutoMemory(projID)

	var sb strings.Builder
	if rec.RelationKind == RelProjectCoordinator {
		sb.WriteString("[claude_project_coordinator]\n")
		fmt.Fprintf(&sb, "project_id: %s | role: Main Chat (The Orchestrator)\n", projID)
		if strings.TrimSpace(cfg.InitialGoal) != "" {
			fmt.Fprintf(&sb, "initial_goal: %s\n", oneLine(cfg.InitialGoal, 300))
		}
		if len(cfg.Environment.Repos) > 0 {
			var rps []string
			for _, r := range cfg.Environment.Repos {
				lbl := strings.TrimSpace(r.URL)
				if lbl == "" {
					lbl = r.LocalPath
				}
				if r.Branch != "" {
					lbl += "@" + r.Branch
				}
				if lbl != "" {
					rps = append(rps, lbl)
				}
			}
			if len(rps) > 0 {
				fmt.Fprintf(&sb, "bound_repositories: %s\n", strings.Join(rps, ", "))
			}
		}
		if strings.TrimSpace(cfg.ActiveLocalFolder) != "" {
			fmt.Fprintf(&sb, "active_local_folder: %s\n", cfg.ActiveLocalFolder)
		}
		sb.WriteString("orchestration_guide:\n")
		sb.WriteString("- You are the Project Assistant (Orchestrator). Keep your own conversation clean, concise, and plain-spoken (in Chinese say「后台任务」「等你决定」「文件」, avoiding internal terms like「子线程」「Idle」「需要你拍板」).\n")
		sb.WriteString("- When the user gives concrete tasks, multiple items/links, or asks to run work in the background, call tool_search(\"project_thread\") once and use `project_thread(action: \"spawn\", title: \"...\", prompt: \"...\", target: \"cloud\"|\"local\")` to run each task as an independent background task.\n")
		sb.WriteString("- When a background task finishes or pauses for approval ([项目后台任务回调]), summarize clearly for the user; if user approval or a decision is needed, call `project_thread(action: \"set_status\", session_id: \"...\", status: \"waiting\", wait_reason: \"...\")` and list it under a concise `等你决定` section.\n")
		sb.WriteString("- Before starting or spawning a piece of work, check `project_thread(action: \"work_list\")` and claim it with `project_thread(action: \"work_claim\", item_id: \"...\", title: \"...\", touches: [\"path/or/glob\"])`. On a conflict do not do the work: name the holder to the user. Finish with `work_release`.\n")
		if s.isPrimaryServerTeamProject(projID) {
			sb.WriteString("- This is a Team Server Project: project files (projects/" + projID + "/), MEMORY.md, the Co-Creation Room, and work claims are shared across the team via Team Server, while this Main Chat is private to you. You can dispatch BOTH `target: \"cloud\"` threads (running 24/7 in the Team Server sandbox) AND `target: \"local\"` threads (running on this member's own Mac to read/process local files or toolchains and write deliverables into projects/" + projID + "/, which syncs automatically to Team Server), or combine local + cloud threads in stages.\n")
		} else if project.TeamProjectID(projID) {
			sb.WriteString("- This is a LAN Co-Creation Project: this Main Chat and its sub-threads run locally on this Mac (always use target \"local\"), while project files, MEMORY.md, the Co-Creation Room, proposals, snapshots, and work claims are shared live with LAN peers.\n")
		}
		if cfg.AutoMemory {
			sb.WriteString("- Whenever the user gives a durable correction or project-wide preference, persist it via `project_thread(action: \"memory_append\", prompt: \"...\")`.\n")
		}
	} else {
		sb.WriteString("[claude_project_thread]\n")
		th := cfg.Threads[rec.ID]
		target := th.Target
		if target == "" {
			target = ProjTargetLocal
		}
		fmt.Fprintf(&sb, "project_id: %s | thread_id: %s | target: %s | parent_coordinator: %s\n", projID, rec.ID, target, cfg.CoordinatorSessionID)
		sb.WriteString("- Execute your assigned task focused and end-to-end. If you finish a draft that requires explicit user approval before publishing/mutating external state, end your reply with `[WAIT_ON_USER: <1-line reason>]` so the Project Threads board highlights you under `Waiting on you`.\n")
	}
	if claims := workClaimsContext(s.knownWorkItems(projID), time.Now()); claims != "" {
		sb.WriteString("active_work_claims:\n" + claims)
	}
	if rules != "" {
		sb.WriteString("project_instructions:\n")
		sb.WriteString(truncateRunes(rules, 2400, "\n…") + "\n")
	}
	if cfg.AutoMemory && autoMem != "" {
		sb.WriteString("project_auto_memory (MEMORY.md):\n")
		sb.WriteString(budgetAutoMemory(autoMem, autoMemoryBudget) + "\n")
	}
	return sb.String()
}

// ==================== MCP ProjectThreadController IMPLEMENTATION ====================

func (s *Shell) resolveCallerProjectID(callerSessionID, explicitProjectID string) (string, error) {
	if slug := memory.SanitizeSlug(explicitProjectID); slug != "" {
		return slug, nil
	}
	var resolved string
	s.runOnUI(func() {
		resolved = s.projectIDForSession(callerSessionID)
		if resolved == "" && s.console.activeProjectID != "" {
			resolved = s.console.activeProjectID
		}
	})
	if resolved == "" {
		return "", fmt.Errorf("project_id could not be inferred; pass project_id explicitly")
	}
	return resolved, nil
}

func (s *Shell) threadItemFromState(projectID string, st ClaudeThreadState, rec *SessionRecord) mcpserver.ProjectThreadItem {
	msgCount := 0
	upd := st.UpdatedAt
	workDir := st.WorkDir
	title := st.Title
	status := st.Status
	if rec != nil {
		msgCount = rec.MsgCount
		if rec.UpdatedAt.After(upd) {
			upd = rec.UpdatedAt
		}
		if workDir == "" {
			workDir = rec.WorkDir
		}
		if strings.TrimSpace(rec.Title) != "" {
			title = rec.Title
		}
		if s.isSessionRunningLocked(rec.ID) && status != ProjThreadResolved && status != ProjThreadWaiting {
			status = ProjThreadWorking
		}
	}
	if status == "" {
		status = ProjThreadIdle
	}
	snoozeStr := ""
	if st.SnoozeUntil != nil && !st.SnoozeUntil.IsZero() {
		snoozeStr = st.SnoozeUntil.Format(time.RFC3339)
	}
	updStr := ""
	if !upd.IsZero() {
		updStr = upd.Format(time.RFC3339)
	}
	return mcpserver.ProjectThreadItem{
		SessionID:       st.SessionID,
		ProjectID:       projectID,
		Title:           title,
		Status:          status,
		Target:          st.Target,
		WorkDir:         workDir,
		WaitReason:      st.WaitReason,
		LastSummary:     st.LastSummary,
		QueuedForDevice: st.QueuedForDevice,
		SnoozeUntil:     snoozeStr,
		MsgCount:        msgCount,
		UpdatedAt:       updStr,
	}
}

// SpawnProjectThread spawns an independent Project Sub-Thread ("cloud" or "local")
// under projectID's Coordinator, automatically starting execution (or queueing
// if target=="local" while local computer execution is paused/offline).
func (s *Shell) SpawnProjectThread(ctx context.Context, req mcpserver.ProjectThreadSpawnRequest) (mcpserver.ProjectThreadItem, error) {
	return s.spawnProjectThread(req, promptMedia{})
}

func (s *Shell) spawnProjectThread(req mcpserver.ProjectThreadSpawnRequest, media promptMedia) (mcpserver.ProjectThreadItem, error) {
	return s.spawnProjectThreadForRun(req, media, "")
}

func (s *Shell) spawnProjectThreadForRun(req mcpserver.ProjectThreadSpawnRequest, media promptMedia, runID string) (mcpserver.ProjectThreadItem, error) {
	promptText := strings.TrimSpace(req.Prompt)
	if promptText == "" {
		return mcpserver.ProjectThreadItem{}, fmt.Errorf("prompt is required")
	}
	projID, err := s.resolveCallerProjectID(req.CallerSessionID, req.ProjectID)
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}

	cfg := s.GetClaudeProjectConfig(projID)
	target, err := s.resolveProjectThreadTarget(projID, cfg, req)
	if err != nil {
		return mcpserver.ProjectThreadItem{}, err
	}

	if !media.empty() && target == ProjTargetCloud {
		return mcpserver.ProjectThreadItem{}, errors.New(s.cloudAttachmentText())
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = oneLine(promptText, 32)
	}

	childID := fmt.Sprintf("pthread-%s-%s-%d", projID, time.Now().Format("150405"), projThreadSeq.Add(1))
	workDir := expandHomeTilde(strings.TrimSpace(req.WorkDir))
	if workDir == "" && target == ProjTargetLocal {
		workDir = s.resolveProjectDefaultWorkDir(projID, cfg)
	} else if workDir == "" && s.mem != nil {
		workDir = filepath.Join(s.mem.Root(), "projects", projID)
		_ = os.MkdirAll(workDir, 0o700)
	}
	var tree worktree.Info
	if target == ProjTargetLocal {
		var release func()
		if tree, release, err = s.isolateThreadWorkDir(projID, childID, workDir); err != nil {
			return mcpserver.ProjectThreadItem{}, err
		}
		defer release() // by then the thread is on the board and counts itself
		if tree.Path != "" {
			workDir = tree.Path
		}
	}

	var (
		item         mcpserver.ProjectThreadItem
		shouldRunNow bool
		wirePrompt   string
		userMsg      *message
	)
	// Local target while "Your computer" is toggled Off: queue cleanly until re-enabled/online!
	queuedOffline := target == ProjTargetLocal && !cfg.Environment.LocalComputerEnabled
	if queuedOffline {
		// The queue outlives the app, and holds text: images wait as files.
		if media, err = s.mediaAsFiles(childID, media); err != nil {
			return mcpserver.ProjectThreadItem{}, err
		}
	}

	s.runOnUI(func() {
		coord := s.EnsureProjectCoordinatorSession(projID)
		parentID := cfg.CoordinatorSessionID
		if coord != nil {
			parentID = coord.ID
		}

		effModel, effThink := s.EffectiveSessionModelThinking(parentID)
		if strings.TrimSpace(cfg.ThreadModel) != "" {
			effModel = strings.TrimSpace(cfg.ThreadModel)
		}
		if strings.TrimSpace(cfg.ThreadThinking) != "" {
			effThink = wbClampThinkingForModel(effModel, cfg.ThreadThinking)
		} else {
			effThink = wbClampThinkingForModel(effModel, effThink)
		}

		now := time.Now()
		rec := SessionRecord{
			ID:              childID,
			Kind:            "workbench",
			Title:           title,
			ParentID:        parentID,
			RelationKind:    RelProjectThread,
			CallbackMode:    "supervise",
			Project:         projID,
			MountedProjects: []string{projID},
			WorkDir:         workDir,
			WorktreePath:    tree.Path,
			WorktreeBranch:  tree.Branch,
			Model:           effModel,
			Thinking:        effThink,
			PermissionMode:  string(s.projectThreadPermission(coord, req.CallerSessionID)),
			MsgCount:        1,
			Preview:         oneLine(promptText, 80),
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		_ = s.anchorRecordToProject(&rec, projID)

		// A cloud thread is server-homed. Should the connection be gone by
		// now, its first message reports that; it never runs on this Mac.
		if target == ProjTargetCloud {
			rec.Home = control.HomeServer
			rec.SyncMode = control.SyncModeServer
		}
		StripPersonalRunnerOnFork(&rec) // /fork comes through here

		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		userMsg = &message{
			id:        s.nextMsgID(),
			role:      roleUser,
			text:      promptText,
			done:      true,
			createdAt: now,
		}
		s.reserveUserMedia(userMsg, media.imgs, media.files)
		s.sess.cache[childID] = &cachedChatState{
			msgs:    []*message{userMsg},
			running: !queuedOffline,
		}
		s.sess.records = append([]SessionRecord{rec}, s.sess.records...)
		s.saveSessions()
		if s.mem != nil {
			_, _ = s.mem.SessionDir(childID)
		}

		if runID != "" {
			// Register before dispatch, including for fast local replies.
			s.linkRoomTaskRunThread(projID, runID, childID)
			if project.TeamProjectID(projID) {
				s.liveFor(projID, runID, childID)
			}
		}
		thState := ClaudeThreadState{
			RoomTaskRunID: runID,
			SessionID:     childID,
			Title:         title,
			Status:        ProjThreadWorking,
			Target:        target,
			WorkDir:       workDir,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if queuedOffline {
			thState.Status = ProjThreadWaiting
			thState.QueuedForDevice = "this-mac"
			thState.QueuedPrompt = media.wirePrefix() + promptText
			thState.WaitReason = s.tr("等待本机执行环境开启（Your computer 已暂停）", "Waiting for Your Computer executor to come online")
			s.sess.cache[childID].msgs = append(s.sess.cache[childID].msgs, &message{
				id:        s.nextMsgID(),
				role:      roleNotice,
				text:      thState.WaitReason,
				done:      true,
				createdAt: now,
			})
		} else {
			shouldRunNow = true
			s.armSuperviseCallback(childID, "supervise")
			prefix := s.chatScopePrefixFor(childID)
			orchCtx := s.buildClaudeProjectContextBlock(&rec)
			wirePrompt = prefix + orchCtx + media.wirePrefix() + promptText
			if !media.empty() {
				userMsg.mediaWrites++
			}
		}

		_, _ = s.UpdateClaudeProjectConfig(projID, func(c *ClaudeProjectConfig) {
			c.Threads[childID] = thState
		})
		item = s.threadItemFromState(projID, thState, &rec)
		s.invalidate()
	})

	if shouldRunNow {
		go s.dispatchMediaToSessionRuntime(childID, wirePrompt, false, true, false, userMsg, media)
	}
	applog.Info("project", "spawn_thread", "project", projID, "session", childID, "target", target)
	return item, nil
}

// SendProjectThreadMessage posts a follow-up / approval message into an
// existing Project Sub-Thread and transitions it back to Working.
func (s *Shell) SendProjectThreadMessage(ctx context.Context, req mcpserver.ProjectThreadSendRequest) (mcpserver.ProjectThreadItem, error) {
	return s.sendProjectThreadMessage(req, promptMedia{})
}

func (s *Shell) sendProjectThreadMessage(req mcpserver.ProjectThreadSendRequest, media promptMedia) (mcpserver.ProjectThreadItem, error) {
	sessID := strings.TrimSpace(req.SessionID)
	promptText := strings.TrimSpace(req.Prompt)
	if sessID == "" || promptText == "" {
		return mcpserver.ProjectThreadItem{}, fmt.Errorf("session_id and prompt are required")
	}

	var (
		item       mcpserver.ProjectThreadItem
		sendErr    error
		wasRunning bool
		wirePrompt string
		userMsg    *message
	)

	s.runOnUI(func() {
		rec := s.sessionByID(sessID)
		if rec == nil {
			sendErr = fmt.Errorf("project thread %q not found", sessID)
			return
		}
		projID := s.projectIDForSession(sessID)
		if projID == "" {
			projID, _ = s.resolveCallerProjectID(req.CallerSessionID, req.ProjectID)
		}
		if projID == "" {
			sendErr = fmt.Errorf("thread %q is not associated with a project", sessID)
			return
		}
		if !media.empty() && s.isCloudSession(rec) {
			sendErr = errors.New(s.cloudAttachmentText())
			return
		}

		if sendErr = s.taskControlError(sessID); sendErr != nil {
			return
		}
		wasRunning = s.isSessionRunningLocked(sessID)
		now := time.Now()
		userMsg = &message{
			id:        s.nextMsgID(),
			role:      roleUser,
			text:      promptText,
			done:      true,
			createdAt: now,
		}
		s.reserveUserMedia(userMsg, media.imgs, media.files)
		if !media.empty() {
			userMsg.mediaWrites++
		}
		if s.activeSessID() == sessID {
			s.chat.msgs = append(s.chat.msgs, userMsg)
			s.chat.running = true
			if wasRunning {
				s.chat.queuedCount++
			} else {
				s.beginStreamTurn()
			}
		} else {
			if s.sess.cache == nil {
				s.sess.cache = map[string]*cachedChatState{}
			}
			st := s.sess.cache[sessID]
			if st == nil {
				st = &cachedChatState{}
				s.sess.cache[sessID] = st
			}
			st.msgs = append(st.msgs, userMsg)
			st.running = true
			if wasRunning {
				st.queuedCount++
			}
		}
		rec.MsgCount++
		rec.Preview = oneLine(promptText, 80)
		rec.UpdatedAt = now
		s.saveSessions()

		s.armSuperviseCallback(sessID, "supervise")
		wirePrompt = s.chatScopePrefixFor(sessID) + s.buildClaudeProjectContextBlock(rec) + media.wirePrefix() + promptText

		var updatedState ClaudeThreadState
		_, _ = s.UpdateClaudeProjectConfig(projID, func(c *ClaudeProjectConfig) {
			th := c.Threads[sessID]
			th.SessionID = sessID
			if th.Title == "" {
				th.Title = rec.Title
			}
			if th.Target == "" {
				th.Target = ProjTargetLocal
			}
			th.Status = ProjThreadWorking
			th.WaitReason = ""
			th.QueuedForDevice = ""
			th.QueuedPrompt = ""
			th.SnoozeUntil = nil
			th.UpdatedAt = now
			c.Threads[sessID] = th
			updatedState = th
		})
		item = s.threadItemFromState(projID, updatedState, rec)
		s.invalidate()
	})

	if sendErr != nil {
		return mcpserver.ProjectThreadItem{}, sendErr
	}
	go s.dispatchMediaToSessionRuntime(sessID, wirePrompt, wasRunning, false, false, userMsg, media)
	return item, nil
}

// ListProjectThreads returns all sub-threads of projectID bucketed into
// Waiting on you, Working, Idle, and (optionally) Resolved.
func (s *Shell) ListProjectThreads(ctx context.Context, callerSessionID, projectID string, includeResolved bool) (mcpserver.ProjectThreadListResult, error) {
	projID, err := s.resolveCallerProjectID(callerSessionID, projectID)
	if err != nil {
		return mcpserver.ProjectThreadListResult{}, err
	}
	s.wakeExpiredSnoozedProjectThreads(projID)

	var res mcpserver.ProjectThreadListResult
	res.ProjectID = projID
	s.runOnUI(func() {
		cfg := s.GetClaudeProjectConfig(projID)
		type pair struct {
			item mcpserver.ProjectThreadItem
			upd  time.Time
		}
		var all []pair
		seen := make(map[string]bool, len(cfg.Threads))
		for id, th := range cfg.Threads {
			seen[id] = true
			rec := s.sessionByID(id)
			it := s.threadItemFromState(projID, th, rec)
			upd := th.UpdatedAt
			if rec != nil && rec.UpdatedAt.After(upd) {
				upd = rec.UpdatedAt
			}
			all = append(all, pair{item: it, upd: upd})
		}
		// Surface synced sub-threads anchored to projID that were spawned on the
		// server or from another device signed into the same account.
		for i := range s.sess.records {
			rec := &s.sess.records[i]
			if seen[rec.ID] || rec.ID == cfg.CoordinatorSessionID || rec.RelationKind == RelProjectCoordinator {
				continue
			}
			if !isSyncedRec(rec) || memory.SanitizeSlug(rec.AnchorProject) != projID {
				continue
			}
			tgt := ProjTargetCloud
			if rec.SyncMode == control.SyncModeDevice {
				tgt = ProjTargetLocal
			}
			synthetic := ClaudeThreadState{
				SessionID: rec.ID,
				Title:     rec.Title,
				Status:    ProjThreadIdle,
				Target:    tgt,
				WorkDir:   rec.WorkDir,
				CreatedAt: rec.CreatedAt,
				UpdatedAt: rec.UpdatedAt,
			}
			it := s.threadItemFromState(projID, synthetic, rec)
			all = append(all, pair{item: it, upd: rec.UpdatedAt})
		}
		sort.SliceStable(all, func(i, j int) bool {
			return all[i].upd.After(all[j].upd)
		})
		for _, p := range all {
			switch p.item.Status {
			case ProjThreadWaiting:
				res.Waiting = append(res.Waiting, p.item)
			case ProjThreadWorking:
				res.Working = append(res.Working, p.item)
			case ProjThreadResolved:
				if includeResolved {
					res.Resolved = append(res.Resolved, p.item)
				}
			default:
				res.Idle = append(res.Idle, p.item)
			}
		}
	})
	return res, nil
}

// ReadProjectThread reads status and recent messages of a project sub-thread.
func (s *Shell) ReadProjectThread(ctx context.Context, callerSessionID, sessionID string, limit int) (mcpserver.ChatSessionReadResult, error) {
	return s.ReadChatSession(ctx, sessionID, limit)
}

// SetProjectThreadStatus transitions a project sub-thread to waiting, idle,
// resolved, or snoozed.
func (s *Shell) SetProjectThreadStatus(ctx context.Context, req mcpserver.ProjectThreadStatusRequest) (mcpserver.ProjectThreadItem, error) {
	sessID := strings.TrimSpace(req.SessionID)
	if sessID == "" {
		return mcpserver.ProjectThreadItem{}, fmt.Errorf("session_id is required")
	}
	projID := s.projectIDForSession(sessID)
	if projID == "" {
		var err error
		projID, err = s.resolveCallerProjectID(req.CallerSessionID, req.ProjectID)
		if err != nil {
			return mcpserver.ProjectThreadItem{}, err
		}
	}

	var item mcpserver.ProjectThreadItem
	s.runOnUI(func() {
		rec := s.sessionByID(sessID)
		now := time.Now()
		var updated ClaudeThreadState
		_, _ = s.UpdateClaudeProjectConfig(projID, func(c *ClaudeProjectConfig) {
			th := c.Threads[sessID]
			th.SessionID = sessID
			if th.Title == "" && rec != nil {
				th.Title = rec.Title
			}
			if th.Target == "" {
				th.Target = ProjTargetLocal
			}
			switch strings.ToLower(strings.TrimSpace(req.Status)) {
			case ProjThreadWaiting, "needs_you", "waiting_on_you":
				th.Status = ProjThreadWaiting
				if strings.TrimSpace(req.WaitReason) != "" {
					th.WaitReason = strings.TrimSpace(req.WaitReason)
				}
			case ProjThreadResolved, "done", "archive":
				th.Status = ProjThreadResolved
				th.WaitReason = ""
				th.SnoozeUntil = nil
			case ProjThreadIdle:
				th.Status = ProjThreadIdle
				th.WaitReason = ""
			}
			if req.SnoozeMinutes > 0 {
				wakeAt := now.Add(time.Duration(req.SnoozeMinutes) * time.Minute)
				th.SnoozeUntil = &wakeAt
				if th.Status == "" || th.Status == ProjThreadWaiting {
					th.Status = ProjThreadIdle
				}
			}
			th.UpdatedAt = now
			c.Threads[sessID] = th
			updated = th
		})
		if updated.Status == ProjThreadWaiting || updated.Status == ProjThreadIdle || updated.Status == ProjThreadResolved {
			if s.activeSessID() == sessID {
				s.chat.running = false
			} else if st := s.sess.cache[sessID]; st != nil {
				st.running = false
			}
		}
		item = s.threadItemFromState(projID, updated, rec)
		s.invalidate()
	})
	return item, nil
}

// AppendProjectMemoryNote writes a durable lesson to projects/<slug>/MEMORY.md.
// A Team Project's lesson is appended to the server's memory log, where notes
// of several members never conflict; the server renders the file from it.
func (s *Shell) AppendProjectMemoryNote(ctx context.Context, callerSessionID, projectID, note string) (string, error) {
	projID, err := s.resolveCallerProjectID(callerSessionID, projectID)
	if err != nil {
		return "", err
	}
	if project.TeamProjectID(projID) {
		thread := ""
		s.runOnUI(func() {
			if s.projectIDForSession(callerSessionID) == projID {
				thread = strings.TrimSpace(callerSessionID)
			}
		})
		err = s.appendTeamMemory(ctx, projID, thread, note)
	} else {
		err = s.AppendProjectAutoMemory(projID, note)
	}
	if err != nil {
		return "", err
	}
	summary := oneLine(strings.TrimSpace(note), 96)
	s.onMain(func() {
		if summary != "" {
			if coord := s.EnsureProjectCoordinatorSession(projID); coord != nil {
				s.appendCoordinatorSystemNote(coord.ID, s.tr("📝 已记住：", "📝 Remembered: ")+summary)
			}
		}
		s.invalidate()
	})
	return fmt.Sprintf("Recorded lesson in projects/%s/MEMORY.md", projID), nil
}

// ResumeQueuedLocalProjectThreads flushes any local threads that were queued
// while "Your computer" was paused/offline as soon as local execution is enabled.
func (s *Shell) ResumeQueuedLocalProjectThreads(projectID string) int {
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return 0
	}
	cfg := s.GetClaudeProjectConfig(slug)
	if !cfg.Environment.LocalComputerEnabled {
		return 0
	}
	type pendingItem struct {
		sessID string
		prompt string
	}
	type pendingRun struct {
		sessID string
		wire   string
	}
	var toRun []pendingRun
	s.runOnUI(func() {
		now := time.Now()
		var woken []pendingItem
		_, _ = s.UpdateClaudeProjectConfig(slug, func(c *ClaudeProjectConfig) {
			for id, th := range c.Threads {
				if th.QueuedForDevice == "" || strings.TrimSpace(th.QueuedPrompt) == "" {
					continue
				}
				if s.sessionByID(id) == nil {
					continue
				}
				prompt := th.QueuedPrompt
				th.QueuedForDevice = ""
				th.QueuedPrompt = ""
				th.Status = ProjThreadWorking
				th.WaitReason = ""
				th.UpdatedAt = now
				c.Threads[id] = th
				woken = append(woken, pendingItem{sessID: id, prompt: prompt})
			}
		})
		for _, w := range woken {
			rec := s.sessionByID(w.sessID)
			if rec == nil {
				continue
			}
			if st := s.sess.cache[w.sessID]; st != nil {
				st.running = true
			}
			s.armSuperviseCallback(w.sessID, "supervise")
			wire := s.chatScopePrefixFor(w.sessID) + s.buildClaudeProjectContextBlock(rec) + w.prompt
			toRun = append(toRun, pendingRun{sessID: w.sessID, wire: wire})
		}
		if len(toRun) > 0 {
			s.invalidate()
		}
	})
	for _, r := range toRun {
		go s.dispatchToSessionRuntime(r.sessID, r.wire, false, true)
	}
	return len(toRun)
}

func (s *Shell) wakeExpiredSnoozedProjectThreads(projectID string) {
	cfg := s.GetClaudeProjectConfig(projectID)
	now := time.Now()
	hasExpired := false
	for _, th := range cfg.Threads {
		if th.SnoozeUntil != nil && !now.Before(*th.SnoozeUntil) && th.Status != ProjThreadResolved {
			hasExpired = true
			break
		}
	}
	if !hasExpired {
		return
	}
	_, _ = s.UpdateClaudeProjectConfig(projectID, func(c *ClaudeProjectConfig) {
		for id, th := range c.Threads {
			if th.SnoozeUntil != nil && !now.Before(*th.SnoozeUntil) && th.Status != ProjThreadResolved {
				th.SnoozeUntil = nil
				th.Status = ProjThreadWaiting
				if th.WaitReason == "" {
					th.WaitReason = s.tr("提醒时间已到，请继续处理此线程", "Snoozed reminder elapsed — ready for your attention")
				}
				th.UpdatedAt = now
				c.Threads[id] = th
			}
		}
	})
}

// ==================== TURN COMPLETION & NEEDS-YOU DETECTION ====================

func detectWaitOnUserReason(reply string, hasPendingConfirm bool, errText string) (waiting bool, reason string) {
	if hasPendingConfirm {
		return true, "等待你批准工具或目录访问权限"
	}
	if strings.TrimSpace(errText) != "" {
		return true, "执行出错: " + oneLine(errText, 96)
	}
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return false, ""
	}
	if idx := strings.LastIndex(trimmed, "[WAIT_ON_USER:"); idx >= 0 {
		tail := trimmed[idx+len("[WAIT_ON_USER:"):]
		if end := strings.IndexByte(tail, ']'); end >= 0 {
			r := strings.TrimSpace(tail[:end])
			if r != "" {
				return true, oneLine(r, 110)
			}
		}
	}
	// Check last non-empty line for an explicit approval prompt.
	lines := strings.Split(trimmed, "\n")
	lastLine := ""
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			lastLine = l
			break
		}
	}
	// A question mark alone does not count: most replies end by offering more.
	low := strings.ToLower(lastLine)
	for _, kw := range []string{
		"reply \"approve\"", "reply 'approve'", "say approve", "waiting on you",
		"回复 approve", "回复“批准”", "等待你确认", "请确认是否", "需要你拍板",
	} {
		if strings.Contains(low, kw) {
			return true, oneLine(lastLine, 110)
		}
	}
	return false, ""
}

// onClaudeProjectTurnFinishedLocked runs on the UI thread at TurnDone for both
// Project Sub-Threads and Project Coordinators.
func (s *Shell) onClaudeProjectTurnFinishedLocked(sessID string, aborted bool, errText string) {
	rec := s.sessionByID(sessID)
	if rec == nil || !isClaudeProjectInternalRelation(rec.RelationKind) {
		return
	}
	projID := s.projectIDForSession(sessID)
	if projID == "" {
		return
	}

	msgs := s.sessionMsgsLocked(sessID)
	lastReply := ""
	hasPendingConfirm := false
	for i := len(msgs) - 1; i >= 0; i-- {
		m := msgs[i]
		if m == nil {
			continue
		}
		if m.confirm != nil && m.confirm.state == confirmPending {
			hasPendingConfirm = true
		}
		if lastReply == "" && m.role == roleAgent && strings.TrimSpace(m.text) != "" {
			lastReply = strings.TrimSpace(m.text)
		}
	}

	// 1. Coordinator turn finished -> push reply out to any bound IM channels!
	if rec.RelationKind == RelProjectCoordinator {
		if !aborted && lastReply != "" {
			s.notifyProjectChannelsCoordinatorReply(projID, lastReply)
		}
		return
	}

	// 2. Project Sub-Thread turn finished -> update status (Waiting on you vs Idle),
	//    notify IM channel per NotifyPolicy, and fire [项目子线程回调] to Coordinator!
	waiting, waitReason := detectWaitOnUserReason(lastReply, hasPendingConfirm, errText)
	nextStatus := ProjThreadIdle
	if waiting {
		nextStatus = ProjThreadWaiting
	}
	summary := oneLine(strings.ReplaceAll(lastReply, "[WAIT_ON_USER:", ""), 140)
	if summary == "" && errText != "" {
		summary = "执行出错: " + oneLine(errText, 120)
	} else if summary == "" && aborted {
		summary = "已中止"
	}

	now := time.Now()
	cfg, _ := s.UpdateClaudeProjectConfig(projID, func(c *ClaudeProjectConfig) {
		th := c.Threads[sessID]
		th.SessionID = sessID
		if th.Title == "" {
			th.Title = rec.Title
		}
		if th.Target == "" {
			th.Target = ProjTargetLocal
		}
		if th.Status != ProjThreadResolved {
			th.Status = nextStatus
		}
		th.WaitReason = waitReason
		if summary != "" {
			th.LastSummary = summary
		}
		th.UpdatedAt = now
		c.Threads[sessID] = th
	})

	if l := s.taskLive[sessID]; l != nil && l.foreignDone != nil {
		s.consumeSuperviseCallback(sessID)
		return // No personal coordinator, IM channel, or project-wide summary.
	}
	// Notify bound channels (Feishu / Telegram) according to NotifyPolicy.
	if !aborted {
		if cfg.NotifyPolicy == ProjNotifyEveryReply || (cfg.NotifyPolicy == ProjNotifyNeedsYou && nextStatus == ProjThreadWaiting) {
			s.notifyProjectChannelsThreadEvent(projID, rec.Title, sessID, nextStatus, waitReason, summary)
		}
	}

	// Complete any Co-Creation Room TaskRun linked to this sub-thread.
	s.completeLinkedRoomTaskRunAsync(projID, sessID, aborted, errText != "", nextStatus == ProjThreadWaiting, summary)

	if !s.consumeSuperviseCallback(sessID) {
		return
	}
	if !cfg.CoordinatorEnabled || s.quitting {
		return
	}
	coordID := strings.TrimSpace(cfg.CoordinatorSessionID)
	if coordID == "" || s.sessionByID(coordID) == nil {
		return
	}

	stateLabel := "已完成"
	if nextStatus == ProjThreadWaiting {
		stateLabel = "等你决定: " + waitReason
	}
	cbText := fmt.Sprintf(
		"[项目后台任务回调] 后台任务「%s」（ID: %s）本轮执行结束。\n当前状态: %s\n最新进展摘要: %s\n\n请用 1-3 句简洁自然的中文向用户汇报进展（若处于「等你决定」状态，请在「等你决定」下列出任务名称与待确认事项；避免使用“子线程 / Idle”等工程术语）。",
		rec.Title, rec.ID, stateLabel, summary,
	)
	// When a local sub-thread finishes inside a Team Project, flush its replica
	// changes to the server BEFORE waking the Coordinator so a follow-up cloud
	// sub-thread immediately sees any deliverables written locally.
	if !isSyncedRec(rec) && s.isTeamProject(projID) {
		if t := s.teamProjects(); t != nil && t.AnyConnected() {
			go func(pid, cid, msg string) {
				ctx, cancel := teamCtx(15 * time.Second)
				_ = t.Sync(ctx, pid)
				cancel()
				s.onMain(func() {
					if !s.quitting && s.sessionByID(cid) != nil {
						s.startCallbackTurnLocked(cid, msg)
					}
				})
			}(projID, coordID, cbText)
			return
		}
	}
	s.startCallbackTurnLocked(coordID, cbText)
}

// ==================== MAIN CHAT SLASH COMMANDS (/btw, /fork) ====================

// TryHandleProjectCoordinatorCommand handles /btw <task> and /fork [title]
// directly inside a Project's Main Chat without polluting Coordinator context.
func (s *Shell) TryHandleProjectCoordinatorCommand(projectID, rawInput string) (handled bool, feedback string) {
	trimmed := strings.TrimSpace(rawInput)
	if !strings.HasPrefix(trimmed, "/") {
		return false, ""
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return false, ""
	}

	low := strings.ToLower(trimmed)
	switch {
	case isBtwCommand(trimmed):
		task := strings.TrimSpace(trimmed[4:])
		if task == "" {
			return true, s.tr("用法：/btw <顺手拆出去独立执行的子线程任务>", "Usage: /btw <side task to run in a separate project thread>")
		}
		feedback, _ = s.spawnBtwThread(slug, task, promptMedia{})
		return true, feedback

	case low == "/fork" || strings.HasPrefix(low, "/fork "):
		customTitle := strings.TrimSpace(trimmed[5:])
		coord := s.EnsureProjectCoordinatorSession(slug)
		if coord == nil {
			return true, s.tr("主控会话未就绪", "Coordinator session not ready")
		}
		msgs := s.sessionMsgsLocked(coord.ID)
		var ctxLines []string
		start := 0
		if len(msgs) > 6 {
			start = len(msgs) - 6
		}
		for _, m := range msgs[start:] {
			if m == nil || strings.TrimSpace(m.text) == "" || m.role == roleStep {
				continue
			}
			who := "Assistant"
			if m.role == roleUser {
				who = "User"
			}
			ctxLines = append(ctxLines, who+": "+oneLine(m.text, 220))
		}
		if customTitle == "" {
			customTitle = s.tr("分叉探索方案", "Forked Exploration")
		}
		// The seed is text only: a fork starts with its own runner.
		seedPrompt := "基于主控对话的当前上下文分叉探索新方案。\n\n近期背景:\n" + strings.Join(ctxLines, "\n") + "\n\n请先总结当前分叉起点并给出下一步可执行方案。"
		item, err := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
			ProjectID: slug,
			Title:     customTitle,
			Prompt:    seedPrompt,
		})
		if err != nil {
			return true, s.tr("分叉子线程失败：", "Failed to fork thread: ") + err.Error()
		}
		s.appendCoordinatorSystemNote(coord.ID, fmt.Sprintf(
			s.tr("已分叉新子线程「%s」，可在右侧「线程」面板独立推进。", "Forked new thread %q in the Threads panel."),
			item.Title,
		))
		return true, fmt.Sprintf(s.tr("已分叉子线程：%s", "Forked thread: %s"), item.Title)
	}
	return false, ""
}

func isBtwCommand(text string) bool {
	return len(text) >= 4 && strings.EqualFold(text[:4], "/btw") && (len(text) == 4 || strings.ContainsAny(text[4:5], " \t\n"))
}

// spawnBtwThread runs task in a thread of its own and notes it in Main Chat.
// feedback says what happened, for the user, also when it failed.
func (s *Shell) spawnBtwThread(slug, task string, media promptMedia) (feedback string, err error) {
	item, err := s.spawnProjectThread(mcpserver.ProjectThreadSpawnRequest{
		ProjectID: slug,
		Title:     oneLine(task, 28),
		Prompt:    task,
	}, media)
	if err != nil {
		return s.tr("创建子线程失败：", "Failed to spawn thread: ") + err.Error(), err
	}
	if coord := s.EnsureProjectCoordinatorSession(slug); coord != nil {
		s.appendCoordinatorSystemNote(coord.ID, fmt.Sprintf(
			s.tr("↗ 已放到后台单独做：「%s」，你可以继续在这里聊其他事。", "↗ Running %q in background."),
			item.Title,
		))
	}
	return fmt.Sprintf(s.tr("已开始后台任务：%s", "Started background task: %s"), item.Title), nil
}

func (s *Shell) appendCoordinatorSystemNote(coordID, note string) {
	now := time.Now()
	msg := &message{
		id:        s.nextMsgID(),
		role:      roleNotice,
		text:      note,
		done:      true,
		createdAt: now,
	}
	if s.activeSessID() == coordID {
		s.chat.msgs = append(s.chat.msgs, msg)
	} else {
		if s.sess.cache == nil {
			s.sess.cache = map[string]*cachedChatState{}
		}
		st := s.sess.cache[coordID]
		if st == nil {
			st = &cachedChatState{}
			s.sess.cache[coordID] = st
		}
		st.msgs = append(st.msgs, msg)
	}
	s.invalidate()
}

// SendToProjectCoordinator dispatches a user message directly into projectID's
// Main Chat (Coordinator) without requiring activeSessID to switch away from
// whatever standalone Chat/Workbench tab the user had open.
func (s *Shell) SendToProjectCoordinator(projectID, text string, steer bool) error {
	return s.sendToProjectCoordinator(projectID, text, steer, promptMedia{})
}

func (s *Shell) sendToProjectCoordinator(projectID, text string, steer bool, media promptMedia) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	slug := memory.SanitizeSlug(projectID)
	if slug == "" {
		return fmt.Errorf("invalid project id")
	}

	if handled, _ := s.TryHandleProjectCoordinatorCommand(slug, text); handled {
		return nil
	}

	var (
		coordID    string
		wasRunning bool
		wirePrompt string
		userMsg    *message
		sendErr    error
	)
	s.runOnUI(func() {
		coord := s.EnsureProjectCoordinatorSession(slug)
		if coord == nil {
			return
		}
		if ok, msg := s.checkCloudSendAllowed(s.isCloudSession(coord) || s.isPrimaryServerTeamProject(slug)); !ok {
			s.viewsSetNotice(msg)
			s.consoleToast(s.tr("云端服务器不可达，当前无法发送对话", "Cloud server unreachable — cannot send message"))
			s.invalidate()
			sendErr = errors.New(msg)
			return
		}
		if !media.empty() && s.isCloudSession(coord) {
			sendErr = errors.New(s.cloudAttachmentText())
			return
		}
		coordID = coord.ID
		wasRunning = s.isSessionRunningLocked(coordID)
		now := time.Now()
		userMsg = &message{
			id:        s.nextMsgID(),
			role:      roleUser,
			text:      text,
			done:      true,
			createdAt: now,
		}
		s.reserveUserMedia(userMsg, media.imgs, media.files)
		if !media.empty() {
			userMsg.mediaWrites++
		}
		if s.activeSessID() == coordID {
			s.chat.msgs = append(s.chat.msgs, userMsg)
			s.chat.running = true
			if wasRunning && !steer {
				s.chat.queuedCount++
			} else if !wasRunning {
				s.beginStreamTurn()
			}
		} else {
			if s.sess.cache == nil {
				s.sess.cache = map[string]*cachedChatState{}
			}
			st := s.sess.cache[coordID]
			if st == nil {
				st = &cachedChatState{}
				s.sess.cache[coordID] = st
			}
			st.msgs = append(st.msgs, userMsg)
			st.running = true
			if wasRunning && !steer {
				st.queuedCount++
			}
		}
		coord.MsgCount++
		coord.Preview = oneLine(text, 80)
		coord.UpdatedAt = now
		s.saveSessions()

		wirePrompt = s.chatScopePrefixFor(coordID) + s.buildClaudeProjectContextBlock(coord) + media.wirePrefix() + text
		s.invalidate()
	})
	if sendErr != nil {
		return sendErr
	}
	if coordID == "" {
		return fmt.Errorf("coordinator session unavailable")
	}
	go s.dispatchMediaToSessionRuntime(coordID, wirePrompt, wasRunning, false, steer && wasRunning, userMsg, media)
	return nil
}
