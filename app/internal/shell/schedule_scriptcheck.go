package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/scriptcheck"
)

type shellScriptCheckState struct {
	mu          sync.Mutex
	store       *scriptcheck.StateStore
	inFlight    map[string]bool
	cronTiers   map[string]string
	webSearchFn func(ctx context.Context, query string) (any, error)
	webFetchFn  func(ctx context.Context, rawURL string) (string, error)
}

// ScriptCheckStateStore lazily opens and returns the pure-Go SQLite KV cursor
// store (<dataDir>/scriptcheck_state.db) shared across scheduled runs and dry-runs.
func (s *Shell) ScriptCheckStateStore() *scriptcheck.StateStore {
	if s == nil {
		return nil
	}
	s.scriptCheck.mu.Lock()
	defer s.scriptCheck.mu.Unlock()
	if s.scriptCheck.store != nil {
		return s.scriptCheck.store
	}
	dbPath := ":memory:"
	switch {
	case s.dir != nil && strings.TrimSpace(s.dir.Path()) != "":
		dbPath = filepath.Join(s.dir.Path(), "scriptcheck_state.db")
	case s.data != nil && s.data.Schedules != nil && strings.TrimSpace(s.data.Schedules.DirPath()) != "":
		dbPath = filepath.Join(s.data.Schedules.DirPath(), "scriptcheck_state.db")
	case s.mem != nil && strings.TrimSpace(s.mem.Root()) != "":
		dbPath = filepath.Join(s.mem.Root(), "scriptcheck_state.db")
	}
	st, err := scriptcheck.OpenStateStore(dbPath)
	if err != nil {
		st, _ = scriptcheck.OpenStateStore(":memory:")
	}
	s.scriptCheck.store = st
	return st
}

func (s *Shell) closeScriptCheckStateStore() {
	if s == nil {
		return
	}
	s.scriptCheck.mu.Lock()
	st := s.scriptCheck.store
	s.scriptCheck.store = nil
	s.scriptCheck.mu.Unlock()
	if st != nil {
		_ = st.Close()
	}
}

func (s *Shell) deleteScheduleScriptState(scheduleID string) {
	if s == nil || strings.TrimSpace(scheduleID) == "" {
		return
	}
	if st := s.ScriptCheckStateStore(); st != nil {
		_ = st.DeleteScheduleState(scheduleID)
	}
}

// SetScriptCheckWebHooks allows tests or custom embeddings to override web_fetch
// and web_search handlers inside check_script runs.
func (s *Shell) SetScriptCheckWebHooks(
	webFetch func(ctx context.Context, rawURL string) (string, error),
	webSearch func(ctx context.Context, query string) (any, error),
) {
	if s == nil {
		return
	}
	s.scriptCheck.mu.Lock()
	s.scriptCheck.webFetchFn = webFetch
	s.scriptCheck.webSearchFn = webSearch
	s.scriptCheck.mu.Unlock()
}

func (s *Shell) beginScriptInFlight(scheduleID string) bool {
	if scheduleID == "" {
		return true
	}
	s.scriptCheck.mu.Lock()
	defer s.scriptCheck.mu.Unlock()
	if s.scriptCheck.inFlight == nil {
		s.scriptCheck.inFlight = map[string]bool{}
	}
	if s.scriptCheck.inFlight[scheduleID] {
		return false
	}
	s.scriptCheck.inFlight[scheduleID] = true
	return true
}

func (s *Shell) endScriptInFlight(scheduleID string) {
	if scheduleID == "" {
		return
	}
	s.scriptCheck.mu.Lock()
	delete(s.scriptCheck.inFlight, scheduleID)
	s.scriptCheck.mu.Unlock()
}

func (s *Shell) setCronWakeTier(sessionID, tier string) {
	if !strings.HasPrefix(sessionID, "cron-") {
		return
	}
	s.scriptCheck.mu.Lock()
	if s.scriptCheck.cronTiers == nil {
		s.scriptCheck.cronTiers = map[string]string{}
	}
	s.scriptCheck.cronTiers[sessionID] = strings.ToUpper(strings.TrimSpace(tier))
	s.scriptCheck.mu.Unlock()
}

func (s *Shell) consumeCronWakeTier(sessionID string) string {
	if !strings.HasPrefix(sessionID, "cron-") {
		return ""
	}
	s.scriptCheck.mu.Lock()
	defer s.scriptCheck.mu.Unlock()
	if s.scriptCheck.cronTiers == nil {
		return ""
	}
	t := s.scriptCheck.cronTiers[sessionID]
	delete(s.scriptCheck.cronTiers, sessionID)
	return t
}

func (s *Shell) resolveDeepSeekWebAPIKey() string {
	if s != nil && s.settings != nil {
		if k := strings.TrimSpace(s.settings.get().DeepSeekAPIKey); k != "" {
			return k
		}
	}
	return strings.TrimSpace(os.Getenv("DEEPSEEK_API_KEY"))
}

func (s *Shell) buildScriptCheckHostTools(targetSession string, mountedProjects []string) scriptcheck.HostTools {
	wsRoot := ""
	if strings.TrimSpace(targetSession) != "" {
		wsRoot = strings.TrimSpace(s.ActiveWorkDirForSession(targetSession))
	}
	if wsRoot == "" && s.mem != nil {
		wsRoot = s.mem.Root()
	}

	s.scriptCheck.mu.Lock()
	customFetch := s.scriptCheck.webFetchFn
	customSearch := s.scriptCheck.webSearchFn
	s.scriptCheck.mu.Unlock()

	webSearch := customSearch
	if webSearch == nil {
		webSearch = func(ctx context.Context, query string) (any, error) {
			return scriptcheck.DeepSeekWebSearch(ctx, s.resolveDeepSeekWebAPIKey(), "", nil, query)
		}
	}

	return scriptcheck.BuildHostTools(scriptcheck.HostToolsConfig{
		Data:            s.data,
		Memory:          s.mem,
		WorkspaceRoot:   wsRoot,
		MountedProjects: mountedProjects,
		WebFetch:        customFetch,
		WebSearch:       webSearch,
	})
}

// scheduleCheckScriptFired dispatches a mode="check_script" schedule asynchronously
// off the UI thread so network/file pre-checks never stall rendering.
func (s *Shell) scheduleCheckScriptFired(sc apps.ScheduledTask) {
	go func() {
		_, _ = s.RunScheduleCheckSync(context.Background(), sc)
	}()
}

// RunScheduleCheckSync executes one scheduled check_script run end-to-end:
//   - wake: false -> L0 Silent (0 LLM tokens, 0 chat bubbles, PrefixMutations()==0,
//     commits SQLite state cursor immediately, records CheckCount++ & status="noop").
//   - wake: true -> appends wakeup message to target session tail, commits SQLite
//     state cursor ONLY after wakeup delivery succeeds (rolls back on delivery failure),
//     records WakeCount++, and completes watch synchronously when completeWatch==true.
//   - error/timeout -> discards state cursor, increments ConsecutiveErrors, and on
//     3 consecutive errors auto-pauses the schedule and emits 1 L2 Inbox + Ambient alert.
func (s *Shell) RunScheduleCheckSync(ctx context.Context, sc apps.ScheduledTask) (scriptcheck.Result, error) {
	if s == nil {
		return scriptcheck.Result{}, errors.New("shell is nil")
	}
	if !s.beginScriptInFlight(sc.ID) {
		return scriptcheck.Result{}, fmt.Errorf("check script for schedule %q is already running", sc.ID)
	}
	defer s.endScriptInFlight(sc.ID)

	// Refresh latest schedule telemetry snapshot if persisted in s.data.Schedules.
	if s.data != nil && s.data.Schedules != nil && sc.ID != "" {
		if fresh, ok := s.data.Schedules.Get(sc.ID); ok {
			sc = fresh
		}
	}

	exec := scriptcheck.NewExecutor(s.ScriptCheckStateStore())
	res, err := exec.Run(ctx, scriptcheck.RunRequest{
		ScheduleID: sc.ID,
		Script:     sc.CheckScript,
		Timeout:    sc.EffectiveScriptTimeout(),
		DryRun:     false,
		Task: scriptcheck.TaskMeta{
			ID:          sc.ID,
			Title:       sc.Title,
			Kind:        string(sc.Kind),
			LastCheckAt: sc.LastCheckAt,
			CheckCount:  sc.CheckCount,
			WakeCount:   sc.WakeCount,
		},
		Tools: s.buildScriptCheckHostTools(sc.TargetSession, sc.MountedProjects),
	})

	// 1. Script runtime error, syntax error, sandbox violation, or wall-clock timeout.
	if err != nil {
		errMsg := oneLine(err.Error(), 240)
		var tripped bool
		var updated apps.ScheduledTask
		if s.data != nil && s.data.Schedules != nil && sc.ID != "" {
			updated, tripped, _ = s.data.Schedules.RecordCheckError(sc.ID, errMsg)
		}
		if s.usage != nil {
			s.usage.log("schedule_check_error", map[string]any{
				"id":      sc.ID,
				"tripped": tripped,
				"error":   errMsg,
			})
		}
		if tripped {
			s.emitCheckScriptCircuitBreakerAlert(updated, errMsg)
		} else {
			s.onMain(func() { s.invalidate() })
		}
		return res, err
	}

	// 2. Wake == false -> L0 Silent (0 LLM tokens, 0 bubbles, immediate state commit).
	if !res.Wake {
		if s.data != nil && s.data.Schedules != nil && sc.ID != "" {
			s.data.Schedules.RecordCheckNoop(sc.ID, "0-token pre-check: no change")
		}
		if s.usage != nil {
			s.usage.log("schedule_check_noop", map[string]any{
				"id":         sc.ID,
				"tool_calls": res.ToolCalls,
				"ms":         res.Duration.Milliseconds(),
			})
		}
		s.onMain(func() { s.invalidate() })
		return res, nil
	}

	// 3. Wake == true -> deliver tail wakeup to target session BEFORE committing cursor!
	if deliverErr := s.deliverCheckScriptWakeup(sc, res); deliverErr != nil {
		// Cursor NOT committed -> rolls back automatically so next trigger re-hits!
		if s.data != nil && s.data.Schedules != nil && sc.ID != "" {
			s.data.Schedules.RecordCheckDeliveryFailure(sc.ID, oneLine(deliverErr.Error(), 240))
		}
		if s.usage != nil {
			s.usage.log("schedule_check_delivery_failed", map[string]any{
				"id":    sc.ID,
				"error": oneLine(deliverErr.Error(), 240),
			})
		}
		s.onMain(func() { s.invalidate() })
		return res, fmt.Errorf("wakeup delivery failed (cursor rolled back): %w", deliverErr)
	}

	// Wakeup delivery succeeded -> now commit KV cursor to SQLite!
	if res.CommitState != nil {
		if cerr := res.CommitState(); cerr != nil {
			if s.data != nil && s.data.Schedules != nil && sc.ID != "" {
				s.data.Schedules.RecordRunSummary(sc.ID, "state_commit_error", "", cerr.Error())
			}
			return res, fmt.Errorf("commit check script cursor after wake: %w", cerr)
		}
	}
	if s.data != nil && s.data.Schedules != nil && sc.ID != "" {
		s.data.Schedules.RecordCheckWake(sc.ID, oneLine(res.Prompt, 160), res.CompleteWatch)
	}
	if s.usage != nil {
		s.usage.log("schedule_check_wake", map[string]any{
			"id":             sc.ID,
			"tier":           res.Tier,
			"complete_watch": res.CompleteWatch,
			"tool_calls":     res.ToolCalls,
		})
	}
	s.onMain(func() {
		s.pulseUntil = time.Now().Add(4 * time.Second)
		s.pulseRun++
		if s.bus != nil {
			// Empty Text keeps the user-prompt [context] queue unpolluted.
			s.bus.Publish(bus.Event{Name: "schedule:task:fired"})
		}
		s.refreshBadge()
		s.invalidate()
	})
	return res, nil
}

func (s *Shell) deliverCheckScriptWakeup(sc apps.ScheduledTask, res scriptcheck.Result) error {
	// In single-backend mode, never hijack an active workbench or side chat;
	// return an error so the KV cursor rolls back and retries on the next tick.
	if s.backendFactory == nil && !s.isMainSession() {
		return errors.New("isolated runtime unavailable while workbench/side session is active")
	}
	// Unattended wakeups count against the daily spend cap; refusing here
	// rolls the check-script cursor back so it retries once budget is back.
	if err := s.unattendedSpendGate(); err != nil {
		return err
	}
	targetSess := s.scheduleExecutionSession(sc)
	b := s.backendForSession(targetSess)
	if b == nil {
		return fmt.Errorf("no backend configured for session %q", targetSess)
	}
	if b.Status() == agent.Offline {
		return fmt.Errorf("backend for session %q is offline", targetSess)
	}

	var projPrefix string
	if len(sc.MountedProjects) > 0 {
		if strings.HasPrefix(targetSess, "cron-") {
			projPrefix = fmt.Sprintf("\n[mounted_projects: %s]", strings.Join(sc.MountedProjects, ","))
		} else {
			for _, p := range sc.MountedProjects {
				_ = s.MountProject(targetSess, p)
			}
		}
	}

	tier := strings.ToUpper(strings.TrimSpace(res.Tier))
	if tier != "PUSH" {
		tier = "AMBIENT"
	}

	var body strings.Builder
	fmt.Fprintf(&body, "[scheduled_check_wakeup: %s | id:%s | kind:%s | tier:%s]%s\n", sc.Title, sc.ID, sc.Kind, tier, projPrefix)
	if basePrompt := strings.TrimSpace(sc.Prompt); basePrompt != "" {
		fmt.Fprintf(&body, "[Task instructions]\n%s\n\n[Check script finding]\n%s", basePrompt, res.Prompt)
	} else {
		body.WriteString(res.Prompt)
	}
	if !res.CompleteWatch && sc.Category == "watch" && strings.TrimSpace(sc.Condition) != "" {
		fmt.Fprintf(&body, "\n[Watch condition: %s — if fully satisfied, call schedule_manage(action:\"complete_watch\", id:%q).]", sc.Condition, sc.ID)
	}
	if tier == "PUSH" {
		body.WriteString("\n[Delivery tier: PUSH — report concisely in 1–3 sentences (and optional show_card if helpful) so the user is notified promptly.]")
	} else {
		body.WriteString("\n[Delivery tier: AMBIENT — prefix your concise summary with [AMBIENT] for quiet Ambient/Inbox delivery unless urgent user action is required; output NO_REPLY if no user-facing note is needed.]")
	}

	isEphemeralCron := strings.HasPrefix(targetSess, "cron-")
	if isEphemeralCron {
		s.setCronWakeTier(targetSess, tier)
	}
	s.waitSessionReady(targetSess)
	if err := b.Prompt(body.String()); err != nil {
		if isEphemeralCron {
			s.consumeCronWakeTier(targetSess)
			s.cleanupCronSession(targetSess, s.backend)
		}
		return err
	}
	return nil
}

func (s *Shell) emitCheckScriptCircuitBreakerAlert(sc apps.ScheduledTask, errSummary string) {
	title := fmt.Sprintf(
		s.tr("预检脚本连续失败已自动暂停：%s", "Check script auto-paused after %d errors: %s"),
		 func() []any {
			if s.uiChinese {
				return []any{sc.Title}
			}
			return []any{apps.MaxConsecutiveScriptErrors, sc.Title}
		}()...,
	)
	body := fmt.Sprintf(
		s.tr(
			"定时任务「%s」连续 %d 次预检异常或超时，已自动暂停以防后台死循环。\n最近错误：%s",
			"Scheduled task %q failed %d consecutive check runs and has been auto-paused.\nLast error: %s",
		),
		sc.Title, sc.ConsecutiveErrors, errSummary,
	)
	if s.data != nil && s.data.Inbox != nil {
		projID := ""
		if len(sc.MountedProjects) > 0 {
			projID = sc.MountedProjects[0]
		}
		_, _ = s.data.Inbox.Add(apps.NewInboxItem{
			ExternalID: fmt.Sprintf("check-cb:%s:%d", sc.ID, sc.CheckCount),
			Kind:       apps.InboxTriage,
			Title:      title,
			Body:       body,
			Source:     s.tr("预检熔断保护 · ", "Check Script Circuit Breaker · ") + sc.Title,
			ProjectID:  projID,
		})
	}
	ambientLine := fmt.Sprintf(
		s.tr("定时任务「%s」连续 %d 次预检失败已自动暂停：%s", "Auto-paused check script %q (%d errors): %s"),
		sc.Title, sc.ConsecutiveErrors, errSummary,
	)
	s.onMain(func() {
		s.recordAmbientNote(ambientLine)
		s.refreshBadge()
		s.invalidate()
	})
}

// TestCheckScript executes a dry-run of scriptSrc (DryRun: true) without
// persisting any KV cursor mutations, modifying schedule telemetry, or waking any model.
func (s *Shell) TestCheckScript(
	ctx context.Context,
	scheduleID, title, kind, scriptSrc string,
	timeoutMs int,
	mountedProjects []string,
) (scriptcheck.Result, error) {
	if s == nil {
		return scriptcheck.Result{}, errors.New("shell is nil")
	}
	meta := scriptcheck.TaskMeta{
		ID:    strings.TrimSpace(scheduleID),
		Title: strings.TrimSpace(title),
		Kind:  strings.TrimSpace(kind),
	}
	targetSess := mainSessionID
	if meta.ID != "" && s.data != nil && s.data.Schedules != nil {
		if sc, ok := s.data.Schedules.Get(meta.ID); ok {
			if strings.TrimSpace(scriptSrc) == "" {
				scriptSrc = sc.CheckScript
			}
			if meta.Title == "" {
				meta.Title = sc.Title
			}
			if meta.Kind == "" {
				meta.Kind = string(sc.Kind)
			}
			if timeoutMs <= 0 {
				timeoutMs = sc.ScriptTimeoutMs
			}
			if len(mountedProjects) == 0 {
				mountedProjects = sc.MountedProjects
			}
			if strings.TrimSpace(sc.TargetSession) != "" {
				targetSess = sc.TargetSession
			}
			meta.LastCheckAt = sc.LastCheckAt
			meta.CheckCount = sc.CheckCount
			meta.WakeCount = sc.WakeCount
		}
	}
	if meta.Title == "" {
		meta.Title = "Dry-Run Check"
	}
	if meta.Kind == "" {
		meta.Kind = string(apps.ScheduleInterval)
	}
	exec := scriptcheck.NewExecutor(s.ScriptCheckStateStore())
	return exec.Run(ctx, scriptcheck.RunRequest{
		ScheduleID: meta.ID,
		Script:     scriptSrc,
		Timeout:    time.Duration(apps.NormalizeScriptTimeoutMs(timeoutMs)) * time.Millisecond,
		DryRun:     true,
		Task:       meta,
		Tools:      s.buildScriptCheckHostTools(targetSess, mountedProjects),
	})
}
