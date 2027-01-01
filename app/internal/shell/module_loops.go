package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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

// loopsViewSnapshot is an immutable, pre-hydrated in-memory ViewModel snapshot
// so 120Hz MyGo render frames, spatial cards, and project tabs execute 0 SQLite queries.
type loopsViewSnapshot struct {
	projects           []loop.ProjectRef
	nonVaultProjects   []loop.ProjectRef
	projByID           map[string]loop.ProjectRef
	overviews          []loop.LoopOverview
	overviewsByLoop    map[string]loop.LoopOverview
	loopsByID          map[string]loop.Loop
	insightsByLoop     map[string]map[string][]loop.Insight
	insightsByID       map[string]loop.Insight
	runsByLoop         map[string][]loop.RunRecord
	factsByLoop        map[string][]loop.Fact
	projHasExplicit    map[string]bool
	projActiveCnt      map[string]int
	candidatesByTarget map[string][]loop.LoopCandidate
	candidatesByItem   map[string]loop.LoopCandidate
}

type loopsShellState struct {
	mu          sync.Mutex
	svc         *loop.Service
	store       *loop.Store
	reconciler  *loopProposalReconciler
	stopCh      chan struct{}
	tickerStart bool
	closed      bool

	snap   atomic.Pointer[loopsViewSnapshot]
	runMu  sync.Mutex
	runIDs map[string]bool

	revSig *ui.Signal[uint64]

	// Navigation & selection state (mutated on UI thread; read-copied via navMu for off-thread MCP defaults)
	navMu              sync.RWMutex
	filterProjectID    string // "" => all accessible projects
	showAllFilterProjs bool
	activeLoopID       string
	loopSubTab         string // "tasks" | "facts" | "rubric" | "activity"
	taskFilter         string // "active" | "resolved" | "dismissed" | "snoozed" | "queued"
	activeInsightID    string
	insightSubTab      string // "solutions" | "timeline" | "evidence"
	deleteLoopArmedID  string

	// Modals & popovers (scoped to originating surface so floating cards never spawn ghost modals on the Board)
	addModalOpen         bool
	addModalSurface      string
	addManualMode        bool
	addPromptDraft       string
	addTitleDraft        string
	addIconDraft         string
	addDomainDraft         string
	addPackIDDraft         string
	addTemplateIDDraft     string
	addPackVerDraft        string
	addRubricDraft         string
	addMustReportDraft     []string
	addMetricsDraft        []modules.LoopMetricDefSpec
	addObjectiveDraft      string
	addSchedulePreset      string
	addSemanticChoice      string // "" => scope-coupled DefaultSemanticMode; "on" / "off" => explicit user choice
	addConfirmScopeGate    bool
	addScopeAll            bool
	addSelectedProjs     map[string]bool
	archiveMenuInsightID   string
	expandedCandDiff       map[string]bool
	recentPromotedByTarget map[string]loop.LoopCandidate

	editingSolID        string
	editingSolSurface   string
	editSolTitleDraft   string
	editSolSummaryDraft string
	editSolSpecDraft    string
	editSolFileDraft    string

	rubricDrafts       map[string]string
	metricModal        bool
	metricModalSurface string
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

func (st *loopsShellState) getActiveIDs() (loopID, insightID string) {
	st.navMu.RLock()
	defer st.navMu.RUnlock()
	return st.activeLoopID, st.activeInsightID
}

func (st *loopsShellState) setActiveIDs(loopID, insightID string) {
	st.navMu.Lock()
	st.activeLoopID = loopID
	st.activeInsightID = insightID
	st.navMu.Unlock()
}

func (st *loopsShellState) setLoopRunning(loopID string, on bool) {
	st.runMu.Lock()
	if st.runIDs == nil {
		st.runIDs = map[string]bool{}
	}
	if on {
		st.runIDs[loopID] = true
	} else {
		delete(st.runIDs, loopID)
	}
	st.runMu.Unlock()
}

func (st *loopsShellState) isLoopRunning(loopID string) bool {
	st.runMu.Lock()
	defer st.runMu.Unlock()
	if loopID == "" {
		return len(st.runIDs) > 0
	}
	return st.runIDs[loopID]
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
			runIDs:            map[string]bool{},
			loopSubTab:        "tasks",
			taskFilter:        loop.InsightActive,
			insightSubTab:     "solutions",
			addSchedulePreset:      "workday_morning",
			addSemanticChoice:      "",
			addIconDraft:           "🔄",
			addScopeAll:            true,
			addSelectedProjs:       map[string]bool{},
			expandedCandDiff:       map[string]bool{},
			recentPromotedByTarget: map[string]loop.LoopCandidate{},
			rubricDrafts:           map[string]string{},
			mSourceKind:       "table_rows",
			mOp:               "count",
			copilotOpen:       true,
		}
		loopsStates[s] = st
	}
	return st
}

// buildLoopsSnapshot hydrates the complete ViewModel off the UI render path.
func (s *Shell) buildLoopsSnapshot() *loopsViewSnapshot {
	snap := &loopsViewSnapshot{
		projByID:           map[string]loop.ProjectRef{},
		overviewsByLoop:    map[string]loop.LoopOverview{},
		loopsByID:          map[string]loop.Loop{},
		insightsByLoop:     map[string]map[string][]loop.Insight{},
		insightsByID:       map[string]loop.Insight{},
		runsByLoop:         map[string][]loop.RunRecord{},
		factsByLoop:        map[string][]loop.Fact{},
		projHasExplicit:    map[string]bool{},
		projActiveCnt:      map[string]int{},
		candidatesByTarget: map[string][]loop.LoopCandidate{},
		candidatesByItem:   map[string]loop.LoopCandidate{},
	}
	svc := s.LoopsService()
	if svc == nil {
		return snap
	}
	projects := svc.AccessibleProjects()
	snap.projects = projects
	for _, p := range projects {
		snap.projByID[p.ID] = p
		if !p.Isolated {
			snap.nonVaultProjects = append(snap.nonVaultProjects, p)
		}
	}
	overviews, err := svc.ListOverviews("")
	if err != nil {
		return snap
	}
	snap.overviews = overviews
	allFacts, _ := svc.Store().ListFacts("", "")

	for _, ov := range overviews {
		lid := ov.Loop.ID
		snap.overviewsByLoop[lid] = ov
		snap.loopsByID[lid] = ov.Loop
		for _, pid := range ov.Loop.ProjectIDs {
			snap.projHasExplicit[pid] = true
		}

		byStatus := map[string][]loop.Insight{}
		allIns, _ := svc.Store().ListInsights(lid, "")
		for _, ins := range allIns {
			byStatus[ins.Status] = append(byStatus[ins.Status], ins)
			snap.insightsByID[ins.ID] = ins
			if ins.Status == loop.InsightActive {
				for _, pid := range ins.ProjectIDs {
					snap.projHasExplicit[pid] = true
					snap.projActiveCnt[pid]++
				}
			}
		}
		snap.insightsByLoop[lid] = byStatus
		runs, _ := svc.Store().ListRuns(lid, 25)
		snap.runsByLoop[lid] = runs

		var lFacts []loop.Fact
		for _, fc := range allFacts {
			if p, ok := snap.projByID[fc.ProjectID]; ok {
				if ov.Loop.CoversProjectRef(p) {
					lFacts = append(lFacts, fc)
				}
			} else if ov.Loop.CoversProject(fc.ProjectID) {
				lFacts = append(lFacts, fc)
			}
		}
		snap.factsByLoop[lid] = lFacts
	}
	if activeCands, cerr := svc.Store().ListActiveLoopCandidates(); cerr == nil {
		for _, c := range activeCands {
			if c.TargetKey != "" {
				key := canonicalTargetKey(c.TargetKey)
				snap.candidatesByTarget[key] = append(snap.candidatesByTarget[key], c)
			}
			if c.ItemID != "" {
				snap.candidatesByItem[c.ItemID] = c
			}
		}
	}
	return snap
}

func sameLoopProjects(a, b []loop.ProjectRef) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Title != b[i].Title || a[i].Dir != b[i].Dir ||
			a[i].Kind != b[i].Kind || a[i].Isolated != b[i].Isolated || a[i].ProposeOnSave != b[i].ProposeOnSave {
			return false
		}
	}
	return true
}

func (s *Shell) getLoopsSnapshot() *loopsViewSnapshot {
	st := s.loopsState()
	if cur := st.snap.Load(); cur != nil {
		if sameLoopProjects(cur.projects, s.collectAccessibleLoopProjects()) {
			return cur
		}
	}
	built := s.buildLoopsSnapshot()
	if st.filterProjectID != "" {
		if _, exists := built.projByID[st.filterProjectID]; !exists {
			st.filterProjectID = ""
		}
	}
	st.snap.Store(built)
	return built
}

func (s *Shell) cachedLoopInsight(insightID string) (loop.Insight, bool) {
	if s == nil || insightID == "" {
		return loop.Insight{}, false
	}
	st := s.loopsState()
	if cur := st.snap.Load(); cur != nil {
		ins, ok := cur.insightsByID[insightID]
		return ins, ok
	}
	return loop.Insight{}, false
}

// touchLoopsUI triggers a pure UI reactive redraw using the cached snapshot (0 SQLite queries!).
func (s *Shell) touchLoopsUI() {
	if s == nil {
		return
	}
	st := s.loopsState()
	if st.snap.Load() == nil {
		st.snap.Store(s.buildLoopsSnapshot())
	}
	st.revSig.Set(st.revSig.Peek() + 1)
	s.invalidate()
}

// bumpLoopsRev triggers a UI state redraw on the cached ViewModel snapshot.
func (s *Shell) bumpLoopsRev() {
	s.touchLoopsUI()
}

// reloadLoopsDataOnUI rebuilds the ViewModel snapshot after a DB write and triggers UI redraw.
func (s *Shell) reloadLoopsDataOnUI() {
	if s == nil {
		return
	}
	st := s.loopsState()
	st.snap.Store(s.buildLoopsSnapshot())
	st.revSig.Set(st.revSig.Peek() + 1)
	s.invalidate()
}

// bumpLoopsRevOnUI is kept as an alias for reloadLoopsDataOnUI on mutating handlers.
func (s *Shell) bumpLoopsRevOnUI() {
	s.reloadLoopsDataOnUI()
}

// bumpLoopsRevFromBG refreshes the snapshot off-thread and marshals signal updates via s.onMain.
func (s *Shell) bumpLoopsRevFromBG() {
	if s == nil {
		return
	}
	st := s.loopsState()
	st.snap.Store(s.buildLoopsSnapshot())
	s.onMain(func() {
		st.revSig.Set(st.revSig.Peek() + 1)
	})
}

// runLoopFromUI runs RunLoop asynchronously on live desktop windows (0ms UI block)
// and synchronously in headless ui.NewTester unit tests for deterministic assertions.
func (s *Shell) runLoopFromUI(svc *loop.Service, loopID string, onDone func(loop.RunRecord, error)) {
	if svc == nil || loopID == "" {
		return
	}
	if s.panel == nil {
		rec, err := svc.RunLoop(context.Background(), loopID, true)
		s.bumpLoopsRevOnUI()
		if onDone != nil {
			onDone(rec, err)
		}
		return
	}
	st := s.loopsState()
	if st.isLoopRunning(loopID) {
		return
	}
	st.setLoopRunning(loopID, true)
	st.revSig.Set(st.revSig.Peek() + 1)
	s.invalidate()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		rec, err := svc.RunLoop(ctx, loopID, true)
		cancel()
		snap := s.buildLoopsSnapshot()
		s.onMain(func() {
			st.setLoopRunning(loopID, false)
			st.snap.Store(snap)
			st.revSig.Set(st.revSig.Peek() + 1)
			if onDone != nil {
				onDone(rec, err)
			}
		})
	}()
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
	if st.closed {
		return nil
	}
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
	svc.SetLLM(s.loopsLLMFunc)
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
		// Note: project.EffectiveScope defaults local "general" projects to "isolated"
		// ("never syncs to a Team Server"). Only explicit "vault" projects are marked
		// Isolated here: wildcard "all projects" Loops exclude vaults automatically, and
		// DefaultSemanticMode defaults AI model egress OFF whenever scope is open-ended
		// ("all projects") or includes any vault project unless explicitly enabled.
		isolated := strings.EqualFold(strings.TrimSpace(p.Scope), "vault") ||
			strings.EqualFold(strings.TrimSpace(p.Kind), "vault") ||
			strings.EqualFold(strings.TrimSpace(viewsExt(s).projectScopes[p.ID]), "vault")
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
			Isolated:      isolated,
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
	vaultMap := map[string]bool{}
	for _, p := range s.collectAccessibleLoopProjects() {
		if p.Isolated {
			vaultMap[p.ID] = true
		}
	}
	for _, pid := range l.ProjectIDs {
		if vaultMap[pid] {
			// Vault projects never publish document quotes or titles into the global Feed!
			return
		}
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
			if vaultMap[ev.ProjectID] {
				continue
			}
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

// loopsToast replaces older plain status toasts so rapid Loop actions never stack
// 3 overlapping banners over the top navigation bar.
func (s *Shell) loopsToast(msg string) {
	if s == nil {
		return
	}
	gems := uxGems(s)
	for i := len(gems.toasts) - 1; i >= 0; i-- {
		if gems.toasts[i].action == "" {
			s.dismissCalmToast(gems.toasts[i], false)
		}
	}
	s.consoleToast(msg)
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

- Loops 运行在用户本机，默认跨本机非私密可访问项目（个人本地项目、局域网共享项目、已加入的云端项目）执行只读增量巡检；私密金库项目需用户显式勾选后方可单独巡检。
- 通过 ` + "`loop_manage`" + `（或 ` + "`module_control`" + ` 调用 ` + "`loops`" + ` 动作）查看巡检卡片、微调方案 A/B 草稿或追加 ` + "`RUBRIC.md`" + ` 评审规则。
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
				SurfaceWidth:   400,
				SurfaceHeight:  640,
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
		lid := strArg("loop_id")
		iid := strArg("insight_id")
		snap := s.buildLoopsSnapshot()
		s.onMain(func() {
			st := s.loopsState()
			st.snap.Store(snap)
			if lid != "" && iid == "" {
				// Clear stale insight selection when opening a specific Loop (L-30).
				st.setActiveIDs(lid, "")
			} else if iid != "" {
				if lid == "" {
					if ins, ok := snap.insightsByID[iid]; ok {
						lid = ins.LoopID
					}
				}
				st.setActiveIDs(lid, iid)
			}
			s.openModuleBoardPage(loopsModuleID, loopsPageID)
			st.revSig.Set(st.revSig.Peek() + 1)
		})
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

func decodeStringSliceArg(raw any) ([]string, bool) {
	if raw == nil {
		return nil, true
	}
	switch v := raw.(type) {
	case []string:
		var out []string
		for _, item := range v {
			if t := strings.TrimSpace(item); t != "" {
				out = append(out, t)
			}
		}
		return out, true
	case []any:
		var out []string
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out, true
	default:
		return nil, false
	}
}

func (s *Shell) ManageLoopTool(ctx context.Context, op string, args map[string]any, readOnlyGuard bool) (any, error) {
	if !s.isLoopsEnabled() {
		return nil, errors.New("loops module is disabled")
	}
	svc := s.LoopsService()
	if svc == nil {
		return nil, errors.New("loops service unavailable")
	}
	str := func(k string) string {
		v, _ := args[k].(string)
		return strings.TrimSpace(v)
	}
	st := s.loopsState()
	curLoopID, curInsID := st.getActiveIDs()

	switch op {
	case "list_packs":
		return s.AvailableLoopPacks(), nil
	case "list_loops":
		return svc.ListOverviews(str("project_id"))
	case "get_loop":
		lid := firstNonEmptyLoopStr(str("loop_id"), curLoopID)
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
		iid := firstNonEmptyLoopStr(str("insight_id"), curInsID)
		// Strict read-only purity for background workers: never scan disk or write solutions (L-03 / P2-3)!
		if readOnlyGuard {
			return svc.Store().GetInsight(iid)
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
		if rawPIDs, exists := args["project_ids"]; exists && rawPIDs != nil {
			pids, ok := decodeStringSliceArg(rawPIDs)
			if !ok {
				return nil, errors.New("invalid project_ids: expected array of project ID strings")
			}
			draft.ProjectIDs = pids
		}
		draft.SemanticMode = loop.DefaultSemanticMode(draft.ProjectIDs, svc.AccessibleProjects())
		if sm := str("semantic_mode"); sm == loop.SemanticModeOn || sm == loop.SemanticModeOff {
			draft.SemanticMode = sm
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
		s.bumpLoopsRevFromBG()
		return map[string]any{"loop": created, "initial_run": runRec}, nil

	case "run_loop":
		lid := firstNonEmptyLoopStr(str("loop_id"), curLoopID)
		rec, err := svc.RunLoop(ctx, lid, true)
		s.bumpLoopsRevFromBG()
		return rec, err

	case "revise_solution":
		sid := str("solution_id")
		sol, err := svc.Store().ReviseSolution(sid, str("title"), str("summary"), str("spec_md"), str("draft_content"), "", "human")
		if err != nil {
			return nil, err
		}
		if sol.LatestChangeSet != nil {
			if cs, cerr := svc.StartSolution(sol.ID); cerr == nil {
				s.StageChangeSetCandidates(cs)
			}
		}
		s.bumpLoopsRevFromBG()
		return svc.Store().GetSolution(sid)

	case "update_rubric":
		lid := firstNonEmptyLoopStr(str("loop_id"), curLoopID)
		rub := strings.TrimSpace(str("rubric_md"))
		if rub == "" {
			return nil, errors.New("rubric_md cannot be empty")
		}
		mode := str("rubric_mode")
		updated, err := svc.Store().UpdateLoopMeta(lid, func(l *loop.Loop) error {
			if mode == "replace" {
				l.RubricMD = rub
				return nil
			}
			// Default mode is safe append so agent calls never wipe existing team rules (L-25)!
			line := rub
			if !strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "#") {
				line = "- " + line
			}
			cur := strings.TrimSpace(l.RubricMD)
			if cur == "" {
				l.RubricMD = "# 团队巡检偏好规则\n" + line
			} else if !strings.Contains(cur, line) {
				l.RubricMD = cur + "\n" + line
			}
			return nil
		})
		if err == nil {
			snap := s.buildLoopsSnapshot()
			s.onMain(func() {
				delete(st.rubricDrafts, lid)
				st.snap.Store(snap)
				st.revSig.Set(st.revSig.Peek() + 1)
			})
		}
		return updated, err

	case "set_semantic_mode":
		lid := firstNonEmptyLoopStr(str("loop_id"), curLoopID)
		sm := str("semantic_mode")
		if sm != loop.SemanticModeOn && sm != loop.SemanticModeOff {
			return nil, errors.New("semantic_mode must be 'on' or 'off'")
		}
		updated, err := svc.Store().UpdateLoopMeta(lid, func(l *loop.Loop) error {
			l.SemanticMode = sm
			return nil
		})
		s.bumpLoopsRevFromBG()
		return updated, err

	case "start_solution":
		cs, err := svc.StartSolution(str("solution_id"))
		if err == nil {
			s.StageChangeSetCandidates(cs)
		}
		s.bumpLoopsRevFromBG()
		return cs, err

	case "repropose":
		cs, err := svc.ReproposeChangeSet(str("changeset_id"))
		if err == nil {
			s.StageChangeSetCandidates(cs)
		}
		s.bumpLoopsRevFromBG()
		return cs, err

	default:
		return nil, fmt.Errorf("unknown loop_manage operation %q", op)
	}
}

// ==================== SAFE INTERNAL DELIVERABLE ACTIONS ====================

// resolveMountedTarget resolves `mounted_<N>/<rel>` external folder paths safely,
// enforcing canonical root containment and regular-file checks (P0-1 & P1-2).
func (s *Shell) resolveMountedTarget(projectID, targetPath string) (mountRoot, absTarget string, isMounted bool, err error) {
	if !strings.HasPrefix(targetPath, "mounted_") {
		return "", "", false, nil
	}
	slashIdx := strings.IndexByte(targetPath, '/')
	if slashIdx <= len("mounted_") {
		return "", "", true, errors.New("invalid external folder path")
	}
	idxStr := targetPath[len("mounted_"):slashIdx]
	mountIdx, convErr := strconv.Atoi(idxStr)
	if convErr != nil || mountIdx < 1 {
		return "", "", true, errors.New("invalid external folder index")
	}
	relPart := strings.TrimSpace(targetPath[slashIdx+1:])
	if relPart == "" || strings.HasPrefix(relPart, "/") || strings.HasPrefix(relPart, "_") {
		return "", "", true, errors.New("forbidden external folder relative path")
	}
	cleaned := filepath.ToSlash(filepath.Clean(filepath.FromSlash(relPart)))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/_") {
		return "", "", true, errors.New("path traversal rejected on external folder")
	}

	var extDirs []string
	if s.mem != nil {
		for _, m := range s.mem.ListExternalFolders(projectID) {
			if strings.TrimSpace(m.Path) != "" {
				extDirs = append(extDirs, m.Path)
			}
		}
	}
	cfg := s.GetClaudeProjectConfig(projectID)
	if af := strings.TrimSpace(cfg.ActiveLocalFolder); af != "" && !slices.Contains(extDirs, af) {
		extDirs = append(extDirs, af)
	}
	if mountIdx > len(extDirs) {
		return "", "", true, errors.New("external mounted folder is no longer attached")
	}

	rawRoot := extDirs[mountIdx-1]
	canonRoot, rerr := filepath.EvalSymlinks(rawRoot)
	if rerr != nil {
		return "", "", true, fmt.Errorf("external folder unreachable: %w", rerr)
	}
	canonRoot, _ = filepath.Abs(canonRoot)

	candidate := filepath.Join(canonRoot, filepath.FromSlash(cleaned))
	parentCanon, perr := filepath.EvalSymlinks(filepath.Dir(candidate))
	if perr != nil {
		return "", "", true, fmt.Errorf("target directory invalid: %w", perr)
	}
	parentCanon, _ = filepath.Abs(parentCanon)
	relCheck, cerr := filepath.Rel(canonRoot, parentCanon)
	if cerr != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) {
		return "", "", true, errors.New("symlink escape rejected on external folder")
	}
	finalTarget := filepath.Join(parentCanon, filepath.Base(candidate))
	if lst, lerr := os.Lstat(finalTarget); lerr == nil {
		if lst.Mode()&os.ModeSymlink != 0 {
			return "", "", true, errors.New("refusing to write through symlink in external folder")
		}
		if !lst.Mode().IsRegular() {
			return "", "", true, errors.New("refusing to write non-regular file in external folder")
		}
	}
	return canonRoot, finalTarget, true, nil
}

func writeAtomicRegularFile(absTarget string, data []byte) error {
	perm := os.FileMode(0o644)
	if st, err := os.Lstat(absTarget); err == nil && st.Mode().IsRegular() {
		perm = st.Mode().Perm()
	}
	dir := filepath.Dir(absTarget)
	tmp, err := os.CreateTemp(dir, ".loops-write-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return err
	}
	if err := os.Rename(tmpName, absTarget); err != nil {
		cleanup()
		return err
	}
	return nil
}

// ApplyOrProposeChangeSet executes a human-approved internal document revision:
//   - Local project or editable shared project: runs 3-way MergeChangeItem against
//     current disk bytes and writes via projectStore().PutFile with the verified
//     live expectedHash (zero raw os.WriteFile escape fallback!).
//   - Mounted external folder (`mounted_<N>/...`): resolves and verifies canonical
//     mount containment before atomic write.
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
	if cs.Status == loop.ChangeSetApplied || cs.Status == loop.ChangeSetProposed {
		return nil
	}
	s.StageChangeSetCandidates(cs)

	wrotePrivateNote := false
	submittedProposal := false

	for i := range cs.Items {
		it := &cs.Items[i]
		if it.State == "applied" || it.State == "proposed" {
			continue
		}
		if it.Kind == loop.DeliverCopyPack || it.Kind == loop.DeliverThreadHandoff {
			continue
		}
		if it.ProjectID == "" || it.TargetPath == "" {
			return errors.New("待审变更缺少目标项目或文件路径")
		}

		ext := strings.ToLower(filepath.Ext(it.TargetPath))
		isBinaryOrStudio := it.Kind == loop.DeliverOfficePatch || it.Kind == loop.DeliverStudioPatch || ext == ".docx" || ext == ".xlsx" || ext == ".pptx"
		if cand, cerr := svc.Store().GetLoopCandidateByItem(it.ID); cerr == nil && (isBinaryOrStudio || cand.Surface != "") {
			if cand.State == loop.CandidateStatePending {
				if perr := s.PromoteLoopCandidate(cand.ID); perr != nil {
					return perr
				}
				if refreshed, rerr := svc.Store().GetChangeSet(cs.ID); rerr == nil {
					for _, rit := range refreshed.Items {
						if rit.ID == it.ID && rit.State == "proposed" {
							submittedProposal = true
						}
					}
				}
				continue
			}
		}
		if isBinaryOrStudio && it.EditOpsJSON != "" {
			rt, rterr := s.resolveLoopItemDiskPath(it.ProjectID, it.TargetPath)
			if rterr != nil {
				return rterr
			}
			rawLive, rerr := os.ReadFile(rt.absFile)
			if rerr != nil {
				return rerr
			}
			var ops []loop.StructuredEdit
			if err := json.Unmarshal([]byte(it.EditOpsJSON), &ops); err != nil || len(ops) == 0 {
				return errors.New("结构化修订指令为空")
			}
			var patched []byte
			switch ext {
			case ".docx":
				patched, rerr = loop.PatchDOCXBytes(rawLive, ops)
			case ".xlsx":
				patched, rerr = loop.PatchXLSXBytes(rawLive, ops)
			case ".pptx":
				patched, rerr = loop.PatchPPTXBytes(rawLive, ops)
			default:
				rerr = errors.New("不支持的二进制产物格式")
			}
			if rerr != nil {
				return rerr
			}
			if rt.isMounted {
				if err := writeAtomicRegularFile(rt.absFile, patched); err != nil {
					return err
				}
			} else {
				ctxR, cancelR := teamCtx(10 * time.Second)
				_, expHash, _ := s.projectStore().ReadFile(ctxR, it.ProjectID, it.TargetPath)
				cancelR()
				ctxW, cancelW := teamCtx(10 * time.Second)
				_, werr := s.projectStore().PutFile(ctxW, it.ProjectID, it.TargetPath, patched, expHash)
				cancelW()
				if werr != nil {
					return werr
				}
			}
			_, _ = svc.Store().UpdateChangeItemOutcome(it.ID, "applied", "", "", "")
			continue
		}

		if it.ProposedContent == "" {
			return errors.New("修订内容为空，拒绝覆盖目标文件")
		}

		// Path A: External mounted folder (`mounted_<N>/...`)
		_, absMounted, isMounted, merr := s.resolveMountedTarget(it.ProjectID, it.TargetPath)
		if isMounted {
			if merr != nil {
				return merr
			}
			liveBytes, rerr := os.ReadFile(absMounted)
			if rerr != nil && !os.IsNotExist(rerr) {
				return rerr
			}
			merged, conflict := loop.MergeChangeItem(*it, string(liveBytes))
			if conflict {
				it.State = "conflict"
				it.DiffPreview = merged
				cs.Status = loop.ChangeSetStale
				_, _ = svc.Store().SaveChangeSet(cs)
				s.bumpLoopsRevOnUI()
				return errors.New("目标文件已被同时修改且存在同行冲突，已在预览区标出冲突块")
			}
			if err := writeAtomicRegularFile(absMounted, []byte(merged)); err != nil {
				return err
			}
			_, _ = svc.Store().UpdateChangeItemOutcome(it.ID, "applied", "", "", "")
			continue
		}

		// Path B: Project file governed by projectStore() (enforces cleanRelPath, safeJoin, _meta guard, and Team RBAC)
		ctx, cancel := teamCtx(10 * time.Second)
		liveBytes, expectedHash, gerr := s.projectStore().ReadFile(ctx, it.ProjectID, it.TargetPath)
		cancel()
		if gerr != nil {
			if errors.Is(gerr, project.ErrNotFound) {
				liveBytes = nil
				expectedHash = ""
			} else {
				return gerr
			}
		}

		merged, conflict := loop.MergeChangeItem(*it, string(liveBytes))
		if conflict {
			it.State = "conflict"
			it.DiffPreview = merged
			cs.Status = loop.ChangeSetStale
			_, _ = svc.Store().SaveChangeSet(cs)
			s.bumpLoopsRevOnUI()
			return errors.New("目标文件已被同时修改且存在同行冲突，已在预览区标出冲突块")
		}

		ctxW, cancelW := teamCtx(10 * time.Second)
		_, werr := s.projectStore().PutFile(ctxW, it.ProjectID, it.TargetPath, []byte(merged), expectedHash)
		cancelW()

		var propErr *project.ProposedError
		var confErr *project.ConflictError
		switch {
		case errors.As(werr, &propErr):
			if propErr.PrivatePath != "" && propErr.Proposal.ID == "" {
				wrotePrivateNote = true
				_, _ = svc.Store().UpdateChangeItemOutcome(it.ID, "saved_private", "", "", "")
				continue
			}
			submittedProposal = true
			_, _ = svc.Store().UpdateChangeItemOutcome(it.ID, "proposed", propErr.Proposal.ID, "", "")
			s.KickLoopProposalSync(it.ProjectID)
			continue
		case errors.As(werr, &confErr) && confErr.ProposalID != "":
			submittedProposal = true
			_, _ = svc.Store().UpdateChangeItemOutcome(it.ID, "proposed", confErr.ProposalID, "", "")
			s.KickLoopProposalSync(it.ProjectID)
			continue
		case werr != nil:
			return werr
		}
		_, _ = svc.Store().UpdateChangeItemOutcome(it.ID, "applied", "", "", "")
	}

	s.bumpLoopsRevOnUI()
	switch {
	case submittedProposal:
		s.loopsToast(s.tr("已作为项目提案提交审核", "Submitted as project proposal"))
	case wrotePrivateNote:
		s.loopsToast(s.tr("当前为只读权限，修订草稿已保存至你的个人私密笔记", "Saved revision to your private project notes"))
	default:
		s.loopsToast(s.tr("已采纳修订并写入项目文件", "Revision applied to project"))
	}
	return nil
}

// CopySolutionActionPack copies the latest synthesized Markdown brief & drafts to clipboard
// without clobbering applied or proposed file ChangeSet history (L-22 & L-34).
func (s *Shell) CopySolutionActionPack(solutionID string) error {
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
	l, _ := svc.Store().GetLoop(ins.LoopID)
	text := loop.BuildActionPackForSolution(l, ins, sol)
	s.copyText(text)

	if sol.DeliverableKind == loop.DeliverCopyPack {
		if cs, cerr := svc.StartSolution(sol.ID); cerr == nil && cs.Status == loop.ChangeSetInReview {
			cs.Status = loop.ChangeSetHandedOff
			for i := range cs.Items {
				if cs.Items[i].Kind == loop.DeliverCopyPack {
					cs.Items[i].State = "copied"
				}
			}
			_, _ = svc.Store().SaveChangeSet(cs)
		}
	}
	s.bumpLoopsRevOnUI()
	s.loopsToast(s.tr("已复制最新行动执行包到剪贴板", "Copied action brief to clipboard"))
	return nil
}

// HandoffSolutionToThread launches an isolated Project thread pre-loaded with the
// latest verified Evidence citations and chosen Option specification (L-22 & L-48).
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
	l, _ := svc.Store().GetLoop(ins.LoopID)
	targetPID := sol.TargetProjectID
	if targetPID == "" && len(ins.ProjectIDs) > 0 {
		targetPID = ins.ProjectIDs[0]
	}
	prompt := loop.BuildActionPackForSolution(l, ins, sol)

	if targetPID != "" && s.mem != nil {
		if _, perr := s.mem.GetProject(targetPID); perr == nil {
			th, serr := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
				ProjectID: targetPID,
				Title:     "Loop 方案执行：" + sol.Title,
				Prompt:    prompt,
				Target:    ProjTargetLocal,
			})
			if serr != nil {
				s.copyText(prompt)
				s.loopsToast("创建项目会话失败（" + serr.Error() + "），已将方案复制到剪贴板")
				return serr
			}
			if sol.LatestChangeSet == nil || (sol.LatestChangeSet.Status != loop.ChangeSetApplied && sol.LatestChangeSet.Status != loop.ChangeSetProposed) {
				if cs, cerr := svc.StartSolution(sol.ID); cerr == nil {
					cs.ThreadID = th.SessionID
					cs.Status = loop.ChangeSetHandedOff
					_, _ = svc.Store().SaveChangeSet(cs)
				}
			}
			s.console.activeProjectID = targetPID
			cpUI(s).rightTab = "tasks"
			cpUI(s).openThreadID = th.SessionID
			s.consoleSwitchView(cViewProjectDetail)
			s.bumpLoopsRevOnUI()
			s.loopsToast(s.tr("已转入项目任务线程执行", "Handed off to project thread"))
			return nil
		}
	}

	s.copyText(prompt)
	s.consoleSwitchView(cViewChat)
	s.loopsToast(s.tr("已复制方案上下文并切至对话工作区", "Copied plan context to chat"))
	return nil
}

// projectHasExplicitLoops performs an O(1) memory snapshot lookup on 120Hz render frames
// (avoiding opening SQLite on fresh projects unless loops.db exists on disk).
func (s *Shell) projectHasExplicitLoops(pid string) (has bool, activeCount int) {
	if s == nil || pid == "" || !s.isLoopsEnabled() {
		return false, 0
	}
	st := s.loopsState()
	if cur := st.snap.Load(); cur != nil {
		return cur.projHasExplicit[pid], cur.projActiveCnt[pid]
	}
	st.mu.Lock()
	initialized := st.svc != nil
	closed := st.closed
	st.mu.Unlock()
	if closed {
		return false, 0
	}
	if !initialized {
		if s.dir == nil || strings.TrimSpace(s.dir.Path()) == "" {
			return false, 0
		}
		if _, err := os.Stat(filepath.Join(s.dir.Path(), "loops", "loops.db")); err != nil {
			return false, 0
		}
	}
	snap := s.getLoopsSnapshot()
	return snap.projHasExplicit[pid], snap.projActiveCnt[pid]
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
	if st.tickerStart || st.closed {
		st.mu.Unlock()
		return
	}
	st.tickerStart = true
	stopCh := make(chan struct{})
	st.stopCh = stopCh
	st.mu.Unlock()

	go func() {
		ticker := time.NewTicker(60 * time.Second)
		propTicker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		defer propTicker.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-propTicker.C:
				if !s.isLoopsEnabled() {
					continue
				}
				st.mu.Lock()
				svc := st.svc
				st.mu.Unlock()
				if svc != nil && len(svc.Store().ProjectsWithPendingProposals()) > 0 {
					s.KickAllPendingLoopProposals(false)
				}
			case <-ticker.C:
				if !s.isLoopsEnabled() {
					continue
				}
				svc := s.LoopsService()
				if svc == nil {
					continue
				}
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
				recs := svc.RunDueLoops(ctx)
				cancel()
				if len(recs) > 0 {
					s.bumpLoopsRevFromBG()
				}
				s.KickAllPendingLoopProposals(false)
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
	delete(loopsStates, s)
	loopsStatesMu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	st.closed = true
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
