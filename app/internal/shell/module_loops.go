package shell

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/loop"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/modules"
	"agentlite/internal/project"
)

const (
	loopsModuleID = "loops"
	loopsPageID   = "loops-hub"
)

func init() {
	registerBuiltinModuleInstaller(func(s *Shell) {
		s.RegisterModule(s.loopsModuleWithShell())
	})
}

type loopsCopilotMsg struct {
	Role string
	Text string
	At   string
}

type loopsShellState struct {
	mu          sync.Mutex
	svc         *loop.Service
	store       *loop.Store
	stopCh      chan struct{}
	tickerStart bool

	revSig *ui.Signal[uint64]

	// Navigation & selection state
	filterProjectID string // "" => all accessible projects
	activeLoopID    string
	loopSubTab      string // "tasks" | "rubric" | "activity"
	taskFilter      string // "active" | "resolved" | "dismissed"
	activeInsightID string
	insightSubTab   string // "solutions" | "timeline" | "evidence"

	// Modals & popovers
	addModalOpen      bool
	addManualMode     bool
	addPromptDraft    string
	addTitleDraft     string
	addIconDraft      string
	addObjectiveDraft string
	addSchedulePreset string
	addScopeAll       bool
	addSelectedProjs  map[string]bool

	archiveMenuInsightID string
	editingSolID         string
	editSolTitleDraft    string
	editSolSummaryDraft  string
	editSolSpecDraft     string
	editSolFileDraft     string

	rubricDrafts map[string]string
	metricModal  bool
	mNameDraft   string
	mUnitDraft   string
	mSourceKind  string
	mOp          string
	mFieldDraft  string
	mValDraft    string

	// Right-hand Context-Aware Loops Co-Pilot drawer
	copilotOpen  bool
	copilotInput string
	copilotLog   []loopsCopilotMsg
}

var (
	loopsStatesMu sync.Mutex
	loopsStates   = map[*Shell]*loopsShellState{}
)

func (s *Shell) loopsState() *loopsShellState {
	loopsStatesMu.Lock()
	defer loopsStatesMu.Unlock()
	st := loopsStates[s]
	if st == nil {
		st = &loopsShellState{
			revSig:            ui.NewSignal(uint64(0)),
			loopSubTab:        "tasks",
			taskFilter:        loop.InsightActive,
			insightSubTab:     "solutions",
			addSchedulePreset: "workday_morning",
			addIconDraft:      "🔄",
			addScopeAll:       true,
			addSelectedProjs:  map[string]bool{},
			rubricDrafts:      map[string]string{},
			mSourceKind:       "table_rows",
			mOp:               "count",
			copilotOpen:       true,
		}
		loopsStates[s] = st
	}
	return st
}

func (s *Shell) bumpLoopsRev() {
	if s == nil {
		return
	}
	st := s.loopsState()
	st.revSig.Set(st.revSig.Peek() + 1)
	s.invalidate()
}

func (s *Shell) isLoopsEnabled() bool {
	if s == nil {
		return false
	}
	mod, ok := s.moduleRegistry().Lookup(loopsModuleID)
	if !ok {
		return true
	}
	return mod.Enabled
}

// LoopsService lazily opens `<DataDir>/loops/loops.db` on this computer and wires
// accessible project enumeration plus Feed digest notifications.
func (s *Shell) LoopsService() *loop.Service {
	if s == nil {
		return nil
	}
	st := s.loopsState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.svc != nil {
		return st.svc
	}

	var dir string
	if s.dir != nil && strings.TrimSpace(s.dir.Path()) != "" {
		dir = filepath.Join(s.dir.Path(), "loops")
	} else if root := strings.TrimSpace(s.modulesDataRoot()); root != "" {
		dir = filepath.Join(filepath.Dir(root), "loops")
	} else if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		dir = filepath.Join(s.mem.Root(), "_loops_local")
	} else {
		tmp, err := os.MkdirTemp("", "agent-lite-loops-*")
		if err != nil {
			dir = filepath.Join(os.TempDir(), "agent-lite-loops")
		} else {
			dir = tmp
		}
	}
	_ = os.MkdirAll(dir, 0o700)

	store, err := loop.OpenStore(filepath.Join(dir, "loops.db"))
	if err != nil {
		return nil
	}
	svc := loop.NewService(store, func() []loop.ProjectRef {
		return s.collectAccessibleLoopProjects()
	})
	svc.SetDigestHook(func(l loop.Loop, run loop.RunRecord, metrics []loop.MetricSpec, newInsights []loop.Insight) {
		s.publishLoopDigestToFeed(l, run, metrics, newInsights)
	})
	st.store = store
	st.svc = svc
	return svc
}

func (s *Shell) collectAccessibleLoopProjects() []loop.ProjectRef {
	if s == nil || s.mem == nil {
		return nil
	}
	projects := s.mem.ListProjects(false)
	out := make([]loop.ProjectRef, 0, len(projects))
	for _, p := range projects {
		if p.Archived {
			continue
		}
		dir := p.Dir
		if strings.TrimSpace(dir) == "" {
			dir = filepath.Join(s.mem.Root(), "projects", p.ID)
		}
		var extDirs []string
		for _, m := range s.mem.ListExternalFolders(p.ID) {
			if strings.TrimSpace(m.Path) != "" {
				extDirs = append(extDirs, m.Path)
			}
		}
		cfg := s.GetClaudeProjectConfig(p.ID)
		if af := strings.TrimSpace(cfg.ActiveLocalFolder); af != "" && !slices.Contains(extDirs, af) {
			extDirs = append(extDirs, af)
		}
		scope := string(viewsExt(s).projectScope(p))
		if scope == "" {
			scope = "personal"
		}
		proposeOnly := false
		if s.isTeamProject(p.ID) {
			if t := s.teamProjects(); t != nil {
				if role, ok := t.Role(p.ID); ok && !role.CanEdit() {
					proposeOnly = true
				}
			}
		}
		out = append(out, loop.ProjectRef{
			ID:            p.ID,
			Title:         p.Title,
			Kind:          p.Kind,
			Scope:         scope,
			Dir:           dir,
			ExternalDirs:  extDirs,
			ProposeOnSave: proposeOnly,
		})
	}
	return out
}

// AvailableLoopPacks merges built-in pan-business packs with any user-installed
// declarative `.almod` v3 `loop_pack` modules.
func (s *Shell) AvailableLoopPacks() []loop.PackCatalogEntry {
	out := loop.BuiltinLoopPacks()
	if s == nil {
		return out
	}
	for _, mod := range s.moduleRegistry().All() {
		if !mod.Enabled || mod.SourcePath == "" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(mod.SourcePath, "module.json"))
		if err != nil {
			continue
		}
		m, err := modules.ParseManifest(raw)
		if err != nil || m.LoopPack == nil {
			continue
		}
		if modules.ValidateManifest(m, nil) != nil {
			continue
		}
		spec := *m.LoopPack
		for i := range spec.Templates {
			if spec.Templates[i].Rubric != "" && spec.Templates[i].RubricMarkdown == "" {
				if rb, rerr := os.ReadFile(filepath.Join(mod.SourcePath, filepath.FromSlash(spec.Templates[i].Rubric))); rerr == nil {
					spec.Templates[i].RubricMarkdown = string(rb)
				}
			}
		}
		out = append(out, loop.PackCatalogEntry{
			ID:          m.ID,
			Name:        m.Name,
			Version:     m.Version,
			Description: m.Description,
			Seed:        m.Seed,
			Builtin:     false,
			Spec:        spec,
		})
	}
	return out
}

func (s *Shell) publishLoopDigestToFeed(l loop.Loop, run loop.RunRecord, metrics []loop.MetricSpec, newInsights []loop.Insight) {
	if s == nil || s.data == nil || s.data.Feeds == nil {
		return
	}
	var takeaways []string
	for _, m := range metrics {
		if m.LatestRes != nil {
			line := fmt.Sprintf("指标「%s」：%s", m.Def.Name, m.LatestRes.FormattedValue)
			if m.LatestRes.FormattedDelta != "" {
				line += "（较上轮 " + m.LatestRes.FormattedDelta + "）"
			}
			takeaways = append(takeaways, line)
		}
	}
	var body strings.Builder
	body.WriteString(run.Summary + "\n\n")
	if l.HealthReason != "" {
		body.WriteString("> " + l.HealthReason + "\n\n")
	}
	var cites []apps.FeedCitation
	for i, ins := range newInsights {
		takeaways = append(takeaways, fmt.Sprintf("[%s] %s", strings.ToUpper(ins.Priority), ins.Title))
		body.WriteString(fmt.Sprintf("### %d. %s\n%s\n\n", i+1, ins.Title, ins.Body))
		for _, ev := range ins.Evidence {
			cites = append(cites, apps.FeedCitation{
				Title:   ev.ProjectTitle + " / " + ev.LocatorLabel,
				URL:     "agentlite://loops/" + l.ID + "/insights/" + ins.ID,
				Domain:  "Loops",
				Snippet: ev.Excerpt,
			})
		}
	}
	title := fmt.Sprintf("%s %s · 发现 %d 项新巡检建议", l.Icon, l.Title, len(newInsights))
	if len(newInsights) == 0 {
		title = fmt.Sprintf("%s %s · 指标异动简报", l.Icon, l.Title)
	}
	_, _ = s.data.Feeds.AddPost(apps.NewFeedPost{
		SourceID:   "loop:" + l.ID,
		SourceName: "Loops · " + l.Title,
		SourceIcon: l.Icon,
		Title:      title,
		Overview:   firstNonEmptyLoopStr(l.HealthReason, run.Summary),
		Body:       body.String(),
		Takeaways:  takeaways,
		Sources:    cites,
		Tags:       []string{"Loops", l.Domain},
	})
}

func firstNonEmptyLoopStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// ==================== MODULE REGISTRATION & CONTROL ====================

const loopsBuiltinSkillMarkdown = `---
name: loops
description: 操控 Agent Lite 本机跨项目泛业务巡检模组（Loops）：查看跨项目指标、证据链诊断、A/B 对比方案、修订 RUBRIC.md 品味规则及生成内部待审变更集。
---

# Agent Lite Loops 模组指南

- Loops 运行在用户本机，可跨本机所有可访问项目（个人本地项目、局域网共享项目、已加入的云端项目）执行只读增量巡检。
- 通过 ` + "`loop_manage`" + `（或 ` + "`module_control`" + ` 调用 ` + "`loops`" + ` 动作）查看巡检卡片、微调方案 A/B 草稿或更新 ` + "`RUBRIC.md`" + ` 评审规则。
- 所有变更采纳均需用户在 Loops 界面内确认，首期不触碰任何外部第三方软件写接口。
`

func (s *Shell) loopsModuleWithShell() AgentLiteModule {
	return AgentLiteModule{
		ID:            loopsModuleID,
		Name:          "Loops",
		Version:       "1.0.0",
		Author:        "Agent Lite Official",
		Seed:          "teal",
		Builtin:       true,
		Enabled:       true,
		Description:   "本机跨项目泛业务持续巡检与治理模组：支持多项目文档/台账/合同只读增量巡检、0-Token 休眠门禁、Fact Register 确定性业务指标、原文哈希证据链核验、A/B 对比方案博弈，以及项目提案 Diff / Studio 候选修订 / 一键复制行动包 / 转入会话四种纯内部安全交付。",
		SkillName:     loopsModuleID,
		SkillMarkdown: loopsBuiltinSkillMarkdown,
		Actions: []ModuleActionSpec{
			{Name: "list", Description: "列出所有本机 Loops 及其指标与待办概览", ReadOnly: true, ExposeToAgent: true},
			{Name: "get", Description: "读取指定 Loop 的指标与全部活跃建议", ReadOnly: true, ExposeToAgent: true, ParamsHint: `{"loop_id":"..."}`},
			{Name: "open", Description: "在主舞台打开 Loops 模组面板", ReadOnly: false, ExposeToAgent: true, ParamsHint: `{"loop_id":"...","insight_id":"..."}`},
			{Name: "create", Description: "按一句话目标或模板创建新的跨项目 Loop 并立即执行基线体检", ReadOnly: false, ExposeToAgent: true, ParamsHint: `{"prompt":"...","project_ids":[]}`},
			{Name: "run", Description: "手动触发指定 Loop 巡检", ReadOnly: false, ExposeToAgent: true, ParamsHint: `{"loop_id":"..."}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:             loopsPageID,
				Title:          "Loops",
				Subtitle:       "跨项目持续业务巡检 · 确定性指标 · 证据链与 A/B 方案拍板",
				Board:          true,
				FullBleed:      true,
				SurfaceEnabled: true,
				SurfaceWidth:   1180,
				SurfaceHeight:  780,
				RenderPage:     func(sh *Shell) { sh.renderLoopsBoardPage() },
			},
		},
		HandleAction: func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return s.handleLoopsModuleAction(ctx, action, payload)
		},
	}
}

func (s *Shell) handleLoopsModuleAction(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
	if !s.isLoopsEnabled() {
		return ModuleActionResult{}, errors.New("loops module is disabled")
	}
	strArg := func(k string) string {
		v, _ := payload[k].(string)
		return strings.TrimSpace(v)
	}
	switch strings.ToLower(strings.TrimSpace(action)) {
	case "list", "status":
		out, err := s.ManageLoopTool(ctx, "list_loops", payload, true)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: "Loops 列表", Data: map[string]any{"overviews": out}}, nil

	case "get":
		out, err := s.ManageLoopTool(ctx, "get_loop", payload, true)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: "Loop 详情", Data: map[string]any{"detail": out}}, nil

	case "open":
		st := s.loopsState()
		if lid := strArg("loop_id"); lid != "" {
			st.activeLoopID = lid
		}
		if iid := strArg("insight_id"); iid != "" {
			st.activeInsightID = iid
		}
		s.openModuleBoardPage(loopsModuleID, loopsPageID)
		s.bumpLoopsRev()
		return ModuleActionResult{OK: true, Message: "已打开 Loops"}, nil

	case "create":
		out, err := s.ManageLoopTool(ctx, "create_loop", payload, false)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: "已创建并执行 Loop", Data: map[string]any{"result": out}}, nil

	case "run":
		out, err := s.ManageLoopTool(ctx, "run_loop", payload, false)
		if err != nil {
			return ModuleActionResult{}, err
		}
		return ModuleActionResult{OK: true, Message: "已完成巡检", Data: map[string]any{"run": out}}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unsupported loops action %q", action)
	}
}

// Compile-time check that *Shell implements mcpserver.LoopController.
var _ mcpserver.LoopController = (*Shell)(nil)

func (s *Shell) ManageLoopTool(ctx context.Context, op string, args map[string]any, readOnlyGuard bool) (any, error) {
	svc := s.LoopsService()
	if svc == nil {
		return nil, errors.New("loops service unavailable")
	}
	str := func(k string) string {
		v, _ := args[k].(string)
		return strings.TrimSpace(v)
	}
	switch op {
	case "list_packs":
		return s.AvailableLoopPacks(), nil
	case "list_loops":
		return svc.ListOverviews(str("project_id"))
	case "get_loop":
		lid := str("loop_id")
		if lid == "" {
			lid = s.loopsState().activeLoopID
		}
		l, err := svc.Store().GetLoop(lid)
		if err != nil {
			return nil, err
		}
		ov, err := svc.BuildOverview(l)
		if err != nil {
			return nil, err
		}
		insights, _ := svc.Store().ListInsights(l.ID, "")
		return map[string]any{"overview": ov, "insights": insights}, nil
	case "get_insight":
		iid := str("insight_id")
		if iid == "" {
			iid = s.loopsState().activeInsightID
		}
		return svc.EnsureSolutions(iid)
	}

	if readOnlyGuard {
		return nil, errors.New("operation disallowed in read-only mode")
	}

	switch op {
	case "create_loop":
		prompt := firstNonEmptyLoopStr(str("prompt"), str("title"))
		draft, mdefs := loop.SynthesizeCustomLoopFromPrompt(prompt)
		if t := str("title"); t != "" {
			draft.Title = t
		}
		if pids, ok := args["project_ids"].([]string); ok && len(pids) > 0 {
			draft.ProjectIDs = pids
		}
		var specs []loop.MetricSpec
		for _, d := range mdefs {
			specs = append(specs, loop.MetricSpec{Def: d})
		}
		created, err := svc.Store().CreateLoop(draft, specs)
		if err != nil {
			return nil, err
		}
		runRec, _ := svc.RunLoop(ctx, created.ID, true)
		s.bumpLoopsRev()
		return map[string]any{"loop": created, "initial_run": runRec}, nil

	case "run_loop":
		lid := str("loop_id")
		if lid == "" {
			lid = s.loopsState().activeLoopID
		}
		rec, err := svc.RunLoop(ctx, lid, true)
		s.bumpLoopsRev()
		return rec, err

	case "revise_solution":
		sid := str("solution_id")
		sol, err := svc.Store().ReviseSolution(sid, str("title"), str("summary"), str("spec_md"), str("draft_content"), "", "human")
		if err != nil {
			return nil, err
		}
		if sol.LatestChangeSet != nil {
			_, _ = svc.StartSolution(sol.ID)
		}
		s.bumpLoopsRev()
		return svc.Store().GetSolution(sid)

	case "update_rubric":
		lid := str("loop_id")
		if lid == "" {
			lid = s.loopsState().activeLoopID
		}
		rub := str("rubric_md")
		updated, err := svc.Store().UpdateLoopMeta(lid, func(l *loop.Loop) error {
			l.RubricMD = rub
			return nil
		})
		s.bumpLoopsRev()
		return updated, err

	case "start_solution":
		cs, err := svc.StartSolution(str("solution_id"))
		s.bumpLoopsRev()
		return cs, err

	default:
		return nil, fmt.Errorf("unknown loop_manage operation %q", op)
	}
}

// ==================== INTERNAL DELIVERABLE ACTIONS ====================

// ApplyOrProposeChangeSet executes a human-approved internal document revision:
//   - Local project or editable shared project: runs 3-way MergeChangeItem against
//     current disk bytes and writes via projectStore().PutFile (or local file write).
//   - Viewer on a shared Team/LAN project: automatically submits a project.Proposal!
func (s *Shell) ApplyOrProposeChangeSet(csID string) error {
	svc := s.LoopsService()
	if svc == nil {
		return errors.New("loops service unavailable")
	}
	cs, err := svc.Store().GetChangeSet(csID)
	if err != nil {
		return err
	}

	appliedStatus := loop.ChangeSetApplied
	for i := range cs.Items {
		it := &cs.Items[i]
		if it.ProjectID == "" || it.TargetPath == "" || it.ProposedContent == "" {
			it.State = "applied"
			continue
		}
		pmeta, perr := s.mem.GetProject(it.ProjectID)
		if perr != nil {
			return perr
		}
		projDir := pmeta.Dir
		if strings.TrimSpace(projDir) == "" {
			projDir = filepath.Join(s.mem.Root(), "projects", pmeta.ID)
		}
		absPath := filepath.Join(projDir, filepath.FromSlash(it.TargetPath))
		liveBytes, _ := os.ReadFile(absPath)
		merged, conflict := loop.MergeChangeItem(*it, string(liveBytes))
		if conflict {
			it.State = "conflict"
			it.DiffPreview = merged
			cs.Status = loop.ChangeSetStale
			_, _ = svc.Store().SaveChangeSet(cs)
			s.bumpLoopsRev()
			return errors.New("目标文件已被同时修改且存在同行冲突，已在预览区标出冲突块")
		}

		ctx, cancel := teamCtx(10 * time.Second)
		_, werr := s.projectStore().PutFile(ctx, it.ProjectID, it.TargetPath, []byte(merged), "")
		cancel()

		var propErr *project.ProposedError
		if errors.As(werr, &propErr) {
			it.State = "proposed"
			it.ProposalID = propErr.Proposal.ID
			appliedStatus = loop.ChangeSetProposed
			continue
		}
		if werr != nil {
			// Fallback for arbitrary project markdown/csv paths outside SharedPath whitelist on local projects:
			if !s.isTeamProject(it.ProjectID) {
				if err := os.MkdirAll(filepath.Dir(absPath), 0o700); err != nil {
					return err
				}
				if err := os.WriteFile(absPath, []byte(merged), 0o600); err != nil {
					return err
				}
			} else {
				return werr
			}
		}
		it.State = "applied"
	}

	cs.Status = appliedStatus
	if _, err := svc.Store().SaveChangeSet(cs); err != nil {
		return err
	}
	if appliedStatus == loop.ChangeSetApplied {
		_, _ = svc.Store().DismissInsight(cs.InsightID, loop.SignalAlreadyKnown, "applied", "已采纳修订变更集 "+cs.ID)
	}
	s.bumpLoopsRev()
	if appliedStatus == loop.ChangeSetProposed {
		s.consoleToast(s.tr("已作为项目提案提交审核", "Submitted as project proposal"))
	} else {
		s.consoleToast(s.tr("已采纳修订并写入项目文件", "Revision applied to project"))
	}
	return nil
}

// CopySolutionActionPack copies the full Markdown brief & drafts to clipboard
// and records handed_off on the ChangeSet.
func (s *Shell) CopySolutionActionPack(solutionID string) error {
	svc := s.LoopsService()
	if svc == nil {
		return errors.New("loops service unavailable")
	}
	sol, err := svc.Store().GetSolution(solutionID)
	if err != nil {
		return err
	}
	cs, err := svc.StartSolution(sol.ID)
	if err != nil {
		return err
	}
	text := sol.CopyPackMD
	if text == "" && len(cs.Items) > 0 {
		text = cs.Items[0].CopyPackMD
	}
	s.copyText(text)
	cs.Status = loop.ChangeSetHandedOff
	for i := range cs.Items {
		if cs.Items[i].Kind == loop.DeliverCopyPack {
			cs.Items[i].State = "copied"
		}
	}
	_, _ = svc.Store().SaveChangeSet(cs)
	s.bumpLoopsRev()
	s.consoleToast(s.tr("已复制行动执行包到剪贴板", "Copied action brief to clipboard"))
	return nil
}

// HandoffSolutionToThread launches an isolated Project thread (or switches to
// main chat draft if no target project is attached) pre-loaded with the verified
// Evidence citations and chosen Option specification.
func (s *Shell) HandoffSolutionToThread(solutionID string) error {
	svc := s.LoopsService()
	if svc == nil {
		return errors.New("loops service unavailable")
	}
	sol, err := svc.Store().GetSolution(solutionID)
	if err != nil {
		return err
	}
	ins, err := svc.Store().GetInsight(sol.InsightID)
	if err != nil {
		return err
	}
	targetPID := sol.TargetProjectID
	if targetPID == "" && len(ins.ProjectIDs) > 0 {
		targetPID = ins.ProjectIDs[0]
	}
	prompt := sol.CopyPackMD
	if strings.TrimSpace(prompt) == "" {
		prompt = fmt.Sprintf("请基于以下已核实的业务巡检证据，协助执行【方案 %s：%s】：\n\n%s\n\n%s",
			sol.Label, sol.Title, ins.Body, sol.SpecMD)
	}

	if targetPID != "" && s.mem != nil {
		if _, perr := s.mem.GetProject(targetPID); perr == nil {
			th, serr := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
				ProjectID: targetPID,
				Title:     "Loop 方案执行：" + sol.Title,
				Prompt:    prompt,
				Target:    ProjTargetLocal,
			})
			if serr == nil {
				if cs, cerr := svc.StartSolution(sol.ID); cerr == nil {
					cs.ThreadID = th.SessionID
					cs.Status = loop.ChangeSetHandedOff
					_, _ = svc.Store().SaveChangeSet(cs)
				}
				s.console.activeProjectID = targetPID
				cpUI(s).rightTab = "tasks"
				cpUI(s).openThreadID = th.SessionID
				s.consoleSwitchView(cViewProjectDetail)
				s.bumpLoopsRev()
				s.consoleToast(s.tr("已转入项目任务线程执行", "Handed off to project thread"))
				return nil
			}
		}
	}

	s.copyText(prompt)
	s.consoleSwitchView(cViewChat)
	s.consoleToast(s.tr("已复制方案上下文并切至对话工作区", "Copied plan context to chat"))
	return nil
}

// projectHasExplicitLoops reports whether 1+ active Loops explicitly include pid
// or already surfaced active Insights referencing pid.
func (s *Shell) projectHasExplicitLoops(pid string) (has bool, activeCount int) {
	if s == nil || pid == "" {
		return false, 0
	}
	st := s.loopsState()
	st.mu.Lock()
	initialized := st.svc != nil
	st.mu.Unlock()
	if !initialized {
		// Avoid opening SQLite on every fresh project render unless Loops exists on disk.
		if s.dir == nil || strings.TrimSpace(s.dir.Path()) == "" {
			return false, 0
		}
		if _, err := os.Stat(filepath.Join(s.dir.Path(), "loops", "loops.db")); err != nil {
			return false, 0
		}
	}
	svc := s.LoopsService()
	if svc == nil {
		return false, 0
	}
	loops, err := svc.Store().ListLoops()
	if err != nil || len(loops) == 0 {
		return false, 0
	}
	for _, l := range loops {
		if slices.Contains(l.ProjectIDs, pid) {
			has = true
		}
		if l.CoversProject(pid) {
			ins, _ := svc.Store().ListInsights(l.ID, loop.InsightActive)
			for _, it := range ins {
				if slices.Contains(it.ProjectIDs, pid) {
					has = true
					activeCount++
				}
			}
		}
	}
	return has, activeCount
}

var _ = memory.ProjectMeta{}

// StartLoopsScheduler runs a lightweight background ticker on the user's computer
// to trigger due scheduled Loops (consuming 0 tokens whenever the cursor gate is closed).
func (s *Shell) StartLoopsScheduler() {
	if s == nil {
		return
	}
	st := s.loopsState()
	st.mu.Lock()
	if st.tickerStart {
		st.mu.Unlock()
		return
	}
	st.tickerStart = true
	stopCh := make(chan struct{})
	st.stopCh = stopCh
	st.mu.Unlock()

	go func() {
		ticker := time.NewTicker(60 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-ticker.C:
				if !s.isLoopsEnabled() {
					continue
				}
				svc := s.LoopsService()
				if svc == nil {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
				recs := svc.RunDueLoops(ctx)
				cancel()
				if len(recs) > 0 {
					s.bumpLoopsRev()
				}
			}
		}
	}()
}

func (s *Shell) closeLoops() {
	if s == nil {
		return
	}
	loopsStatesMu.Lock()
	st := loopsStates[s]
	loopsStatesMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	if st.stopCh != nil {
		close(st.stopCh)
		st.stopCh = nil
		st.tickerStart = false
	}
	store := st.store
	st.store = nil
	st.svc = nil
	st.mu.Unlock()
	if store != nil {
		_ = store.Close()
	}
}
