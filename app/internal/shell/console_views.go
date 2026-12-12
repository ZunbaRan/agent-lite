package shell

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== DEVELOPER-OWNED BUSINESS EXTENSION REGISTRY ====================
// These slots are authored and maintained strictly by the developer (NOT user
// no-code builders or AI self-generated layouts). Each business module plugs
// cleanly into bounded slots in Projects and File Space while the universal base
// shell stays untouched.

type consoleDomainModule struct {
	ID      string
	Name    string
	Badge   string
	Glyph   string // single CJK monogram for Quiet M3E project badge
	Seed    string // 6-7px micro-dot accent only (Quiet M3E, NO wash blobs)
	Summary string
}

type consoleBusinessFolder struct {
	ID          string
	DomainID    string
	Name        string
	UploadGuide string
	AgentGuide  string
}

var consoleDomainModules = []consoleDomainModule{
	{ID: "product-dev", Name: "产品研发", Badge: "产品研发", Glyph: "研", Seed: theme.SeedSlate, Summary: "挂载研发迭代指标、三栏看板、代码 PR 影响面与发布检查单"},
	{ID: "client-delivery", Name: "客户交付", Badge: "客户交付", Glyph: "交", Seed: theme.SeedTeal, Summary: "挂载四阶段里程碑进度、交付物签收台账与阻塞催签协同"},
	{ID: "growth-campaign", Name: "增长与内容", Badge: "增长与内容", Glyph: "增", Seed: theme.SeedMoss, Summary: "挂载增长漏斗指标、多渠道内容排期矩阵与品牌素材口径检查"},
	{ID: "general", Name: "通用底座", Badge: "通用底座", Glyph: "通", Seed: theme.SeedSlate, Summary: "纯通用底座与严格隔离模式（概览、文件、规则与待办清单）"},
}

var consoleBusinessFolders = []consoleBusinessFolder{
	{
		ID:          "bm-arch",
		DomainID:    "product-dev",
		Name:        "产品架构与规范",
		UploadGuide: "沉淀接口契约、扩展槽边界说明、设计规范与核心架构决策记录（ADR）。",
		AgentGuide:  "评审 PR 或规划新模块时先核对本目录契约，发现破坏性变更立即标红预警。",
	},
	{
		ID:          "bm-release",
		DomainID:    "product-dev",
		Name:        "发布检查单与契约",
		UploadGuide: "上传版本发布清单、回归测试基线与灰度回滚预案模板。",
		AgentGuide:  "准备发版或生成 Release Notes 前逐条校验本目录必过项，缺项写入待办提醒。",
	},
	{
		ID:          "bm-delivery",
		DomainID:    "client-delivery",
		Name:        "标准交付与验收模板",
		UploadGuide: "放置标准 SLA、私有化部署清单与客户终验签字单模板。",
		AgentGuide:  "起草客户交付件前自动对齐本目录模板结构，缺失验收项自动写入待办提醒。",
	},
	{
		ID:          "bm-client-case",
		DomainID:    "client-delivery",
		Name:        "客户方案与签字底稿",
		UploadGuide: "归档已签署的实施范围说明书（SOW）、里程碑确认函与客户环境清单。",
		AgentGuide:  "起草催签或阶段汇报时必须核对本目录最新 SOW 条款，禁止擅自承诺未签约范围。",
	},
	{
		ID:          "bm-brand",
		DomainID:    "growth-campaign",
		Name:        "品牌 Logo 与 VI",
		UploadGuide: "上传最新矢量 SVG / 透明 PNG Logo、品牌色板与字体规范，统一全员对外物料视觉源头。",
		AgentGuide:  "生成海报、官网文案或对外 PPT 时，优先引用本目录最新版本，禁止自行捏造 Logo 或配色。",
	},
	{
		ID:          "bm-marketing",
		DomainID:    "growth-campaign",
		Name:        "营销素材与案例",
		UploadGuide: "存放已过审的客户案例页、主视觉 banner、产品截图与标准对外介绍口径。",
		AgentGuide:  "撰写推广文案或客户方案时仅引用已过审案例，涉及数据指标须附原文件名出处。",
	},
}

func findConsoleDomain(kind string) consoleDomainModule {
	for _, m := range consoleDomainModules {
		if m.ID == kind {
			return m
		}
	}
	return consoleDomainModules[len(consoleDomainModules)-1]
}

// ==================== MERGE-SAFE PER-SHELL VIEWS STATE ====================
// All Bucket C UI state lives here (NOT on consoleState in console.go) so
// parallel swarm branches merge cleanly with zero struct conflicts.

type clientDeliverableItem struct {
	ID     string
	Title  string
	Owner  string
	Status string // "signed" | "pending" | "draft"
}

type growthContentItem struct {
	ID      string
	Channel string
	Title   string
	Asset   string
	Status  string // "approved" | "review" | "scheduled"
}

type viewsExtState struct {
	// Transient quiet feedback banner inside console views
	notice string

	// Domain registry enablement (controlled from Settings -> 业务模块边界)
	domainEnabled map[string]bool

	// Projects list & detail state
	newProjScope          string
	projectScopes         map[string]string // projID -> "shared" | "personal" | "isolated"
	projectDomainOverride map[string]string // projID -> domain module ID (in-place preview/config)
	projectMembers        map[string][]string
	inviteOpen            bool
	inviteDraft           string
	projNoteDraft         string
	projAddSrcOpen        bool
	projSrcName           string
	projSrcBody           string
	projSelectedSrc       string
	projRulesEditing      bool
	projRulesLoadedFor    string
	projRulesDraft        string
	projTodoDraft         string
	clientMilestones      map[string][]bool
	clientDeliverables    map[string][]clientDeliverableItem
	growthRows            map[string][]growthContentItem

	// Universal File Space state
	fsSearch       string
	fsUploadOpen   bool
	fsUploadName   string
	fsUploadFolder string
	fsUploadNote   string
	fsNotes        map[string]string // rel path -> note/purpose
	fsPromoted     map[string]bool   // rel path -> promoted from Resources

	// Inbox state
	inboxFilter     string // "all" | "approval" | "a2a" | "triage"
	inboxExpandedID string
	inboxReplyID    string
	inboxReplyDraft string
	inboxLocalReply map[string]string // fallback reply body for items without ThreadID/ExternalID

	// Hub: Tasks state
	taskAddOpen bool
	taskTitle   string
	taskKind    string // "cron" | "interval" | "once"
	taskSpec    string
	taskPrompt  string

	// Hub: Calendar state
	calViewMode string // "list" | "day"
	calAddOpen  bool
	calTitle    string
	calDate     string
	calTime     string
	calCat      string

	// Hub: Skills state
	skillQuery string

	// Hub: Resources (Artifacts) state
	resFilter     string // "all" | "doc" | "table" | "code" | "card"
	resPreviewKey string
	resPromoted   map[string]string // artifact key -> target folder ID

	// Settings 4-tab state
	settingsTab     string // "domains" | "team" | "rules" | "connectors"
	addRuleOpen     bool
	addRuleTier     string // "optional" | "personal"
	addRuleTitle    string
	addRuleBody     string
	agentNameDraft  string
	agentNameLoaded bool
	peerAddrDraft   string
	a2aDiscovering  bool
}

var (
	consoleViewsExtMu sync.Mutex
	consoleViewsExt   = map[*Shell]*viewsExtState{}
)

func viewsExt(s *Shell) *viewsExtState {
	consoleViewsExtMu.Lock()
	defer consoleViewsExtMu.Unlock()
	st, ok := consoleViewsExt[s]
	if !ok {
		st = &viewsExtState{
			domainEnabled: map[string]bool{
				"product-dev":     true,
				"client-delivery": true,
				"growth-campaign": true,
				"general":         true,
			},
			newProjScope:          "shared",
			projectScopes:         map[string]string{},
			projectDomainOverride: map[string]string{},
			projectMembers:        map[string][]string{},
			clientMilestones:      map[string][]bool{},
			clientDeliverables:    map[string][]clientDeliverableItem{},
			growthRows:            map[string][]growthContentItem{},
			fsUploadFolder:        "base-common",
			fsNotes:               map[string]string{},
			fsPromoted:            map[string]bool{},
			inboxFilter:           "all",
			inboxLocalReply:       map[string]string{},
			taskKind:              "cron",
			taskSpec:              "0 9 * * 1-5",
			calViewMode:           "list",
			calCat:                "meeting",
			resFilter:             "all",
			resPromoted:           map[string]string{},
			settingsTab:           "domains",
			addRuleTier:           "personal",
		}
		consoleViewsExt[s] = st
	}
	return st
}

func (s *Shell) viewsSetNotice(msg string) {
	ve := viewsExt(s)
	ve.notice = msg
	s.toast(msg)
	s.invalidate()
}

func (ve *viewsExtState) isDomainEnabled(domainID string) bool {
	if domainID == "general" || domainID == "" {
		return true
	}
	on, ok := ve.domainEnabled[domainID]
	if !ok {
		return true
	}
	return on
}

func (ve *viewsExtState) projectScope(p memory.ProjectMeta) string {
	if sc, ok := ve.projectScopes[p.ID]; ok && sc != "" {
		return sc
	}
	if p.Kind == "general" {
		return "isolated"
	}
	return "shared"
}

func (ve *viewsExtState) projectDomain(p memory.ProjectMeta) consoleDomainModule {
	if ov, ok := ve.projectDomainOverride[p.ID]; ok && ov != "" {
		return findConsoleDomain(ov)
	}
	return findConsoleDomain(p.Kind)
}

func (ve *viewsExtState) membersFor(p memory.ProjectMeta) []string {
	if ms, ok := ve.projectMembers[p.ID]; ok && len(ms) > 0 {
		return ms
	}
	switch ve.projectScope(p) {
	case "personal", "isolated":
		return []string{"我"}
	default:
		return []string{"林", "陈", "周"}
	}
}

func (s *Shell) scopeLabel(scope string) string {
	switch scope {
	case "personal":
		return s.tr("个人", "Personal")
	case "isolated":
		return s.tr("严格隔离", "Isolated")
	default:
		return s.tr("团队共享", "Team Shared")
	}
}

// ==================== SHARED QUIET M3E PAGE WRAPPER & HELPERS ====================

func (s *Shell) consolePage(key, title, subtitle string, rightActions func(), body func()) {
	ve := viewsExt(s)
	ui.ScrollView().Key(key).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
		ui.Column().Style(
			style.MaxWidth(1040), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			style.Padding(24, 28, 36, 28), style.Gap(18),
		).Children(func() {
			ui.Row().Style(style.Align(style.End), style.Gap(12)).Children(func() {
				ui.Column().Style(style.Gap(4), style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Text(title).Style(
						style.Font(theme.Display), style.FontSize(22), style.FontWeight(600),
						style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
					)
					if subtitle != "" {
						ui.Text(subtitle).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
					}
				})
				if rightActions != nil {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(rightActions)
				}
			})
			if ve.notice != "" {
				accent := s.consoleAccent()
				ui.Row().Key("cv-notice").Style(
					style.Padding(8, 12), style.Radius(12), style.Gap(8), style.Align(style.Center),
					style.Background(accent.Container),
				).Children(func() {
					ui.Text(ve.notice).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.OnContainer), style.Grow(1))
					ui.Box().Key("cv-notice-x").Style(
						style.Padding(2, 7), style.Radius(999), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("关闭提示", "Dismiss")).Children(func() {
						ui.Text("×").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(accent.OnContainer))
					}).OnClick(func() {
						ve.notice = ""
						s.invalidate()
					})
				})
			}
			body()
		})
	})
}

// consoleCard renders an MD3 Outlined card (SurfaceLowest + Outline border, zero shadow).
func (s *Shell) consoleCard(key string, body func()) ui.Element {
	el := ui.Column().Key(key).Style(
		style.Padding(16, 18), style.Radius(16), style.Gap(10),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
	)
	el.Children(body)
	return el
}

// consoleFilledCard renders an MD3 Filled card (SurfaceLow, zero border, zero shadow).
func (s *Shell) consoleFilledCard(key string, body func()) ui.Element {
	el := ui.Column().Key(key).Style(
		style.Padding(16, 18), style.Radius(16), style.Gap(10),
		style.Background(theme.SurfaceLow),
	)
	el.Children(body)
	return el
}

// consolePrimaryBtn renders an MD3 Filled button (Primary + Full radius).
func (s *Shell) consolePrimaryBtn(key, label string, onClick func()) ui.Element {
	accent := s.consoleAccent()
	return ui.Row().Key(key).Style(
		style.Height(32), style.Padding(0, 16), style.Radius(999), style.Align(style.Center),
		style.Background(accent.Primary),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.OnPrimary), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleTintedBtn renders an MD3 Tonal button (SecContainer + OnSecContainer + Full radius).
func (s *Shell) consoleTintedBtn(key, label string, onClick func()) ui.Element {
	return ui.Row().Key(key).Style(
		style.Height(30), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
		style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.OnSecContainer), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleQuietBtn renders an MD3 Outlined button (transparent + Outline border + Full radius).
func (s *Shell) consoleQuietBtn(key, label string, onClick func()) ui.Element {
	return ui.Row().Key(key).Style(
		style.Height(30), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleGhostBtn renders an MD3 Text button (transparent + Primary text + state layer on hover).
func (s *Shell) consoleGhostBtn(key, label string, onClick func()) ui.Element {
	accent := s.consoleAccent()
	return ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.Hover(style.Background(theme.SurfaceHigh)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(accent.Primary), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleToggleSwitch renders a genuine MD3 36x20 toggle switch (zero shadow).
func (s *Shell) consoleToggleSwitch(key, label string, on bool, onToggle func()) {
	accent := s.consoleAccent()
	trackSt := style.Of(
		style.Width(36), style.Height(20), style.Padding(3), style.Radius(999),
		style.Align(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true),
	)
	thumbSz := float32(12)
	thumbCol := theme.Ink3
	if on {
		trackSt = style.Of(trackSt, style.Background(accent.Primary), style.Justify(style.End))
		thumbSz = 14
		thumbCol = theme.PureWhite
	} else {
		trackSt = style.Of(trackSt, style.Background(theme.SurfaceHighest), style.BorderWidth(1), style.BorderColor(theme.Ink3), style.Justify(style.Start))
	}
	ui.Row().Key(key).Style(trackSt).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
		ui.Box().Style(
			style.Width(thumbSz), style.Height(thumbSz), style.Radius(thumbSz/2),
			style.Background(thumbCol),
		)
	}).OnClick(onToggle)
}

func (s *Shell) consolePill(label string, bg, fg style.Color) {
	ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(bg), style.NoShrink(true)).Children(func() {
		ui.Text(label).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	})
}

func (s *Shell) consoleMonogram(dm consoleDomainModule) {
	s.consoleMonogramGlyph(dm.Glyph, dm.Seed)
}

func (s *Shell) consoleMonogramGlyph(glyph, seedName string) {
	seed := theme.Seed(seedName)
	ui.Box().Style(
		style.Width(28), style.Height(28), style.Radius(8),
		style.Background(seed.Container),
		style.Position(style.Relative), style.NoShrink(true),
	).Children(func() {
		ui.Text(glyph).Style(
			style.Font(theme.Display), style.FontSize(13), style.FontWeight(600),
			style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin),
		)
		// Quiet M3E 7px corner seed dot with subtle ring
		ui.Box().Style(
			style.Position(style.Absolute), style.Right(-2), style.Top(-2),
			style.Width(8), style.Height(8), style.Radius(4),
			style.Background(seed.Primary), style.BorderWidth(1.5), style.BorderColor(theme.SurfaceLowest),
		)
	})
}

func (s *Shell) consoleAvatarStack(members []string) {
	ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		for i, m := range members {
			if i >= 4 {
				ui.Box().Style(
					style.Width(22), style.Height(22), style.Radius(11),
					style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Text(fmt.Sprintf("+%d", len(members)-4)).Style(style.FontSize(9), style.FontWeight(600), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
				})
				break
			}
			initial := m
			rs := []rune(strings.TrimSpace(m))
			if len(rs) > 0 {
				initial = string(rs[0])
			}
			ui.Box().Key(fmt.Sprintf("av-%d-%s", i, m)).Style(
				style.Width(22), style.Height(22), style.Radius(11),
				style.Background(theme.SurfaceContainer),
			).Children(func() {
				ui.Text(initial).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
			})
		}
	})
}

func (s *Shell) consoleInputStyle() style.Attr {
	return style.Of(
		style.Height(34), style.Padding(0, 12), style.Radius(12),
		style.Background(theme.SurfaceContainer), style.BorderWidth(0),
		style.FontSize(12.5),
	)
}

// ==================== VIEW 1: PROJECTS LIST + SCOPE FILTER ====================

func (s *Shell) consoleProjectsView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	var allProjects []memory.ProjectMeta
	if s.mem != nil {
		allProjects = s.mem.ListProjects(false)
	}

	cntAll, cntShared, cntPersonal, cntIsolated := len(allProjects), 0, 0, 0
	for _, p := range allProjects {
		switch ve.projectScope(p) {
		case "personal":
			cntPersonal++
		case "isolated":
			cntIsolated++
		default:
			cntShared++
		}
	}

	filter := s.console.projectFilter
	if filter == "" {
		filter = "all"
	}
	var projects []memory.ProjectMeta
	for _, p := range allProjects {
		if filter == "all" || ve.projectScope(p) == filter {
			projects = append(projects, p)
		}
	}

	projSub := s.tr("统一通用项目底座，按预置业务模块呈现专属工作区，支持个人、团队共享与严格隔离。", "Universal project workspace with built-in domain modules for personal, shared, and isolated work.")
	if s.console.xrayMode {
		projSub = s.tr("统一通用项目底座，按开发者预置的业务扩展槽（project.businessPanel）呈现专属工作区。", "Universal project base with developer-owned project.businessPanel extension slots.")
	}
	s.consolePage("c-projects", s.tr("项目", "Projects"),
		projSub,
		func() {
			// Tight-wrapping Scope Filter Segmented Control (MD3 SecContainer indicator, zero shadow)
			ui.Row().Key("c-proj-filter-bar").Style(
				style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999),
				style.Background(theme.SurfaceContainer), style.Align(style.Center), style.NoShrink(true),
			).Children(func() {
				ftab := func(id, lbl string, n int) {
					active := filter == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					st := style.Of(
						style.Height(26), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
						style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer), style.NoShrink(true),
					)
					text := fmt.Sprintf("%s (%d)", lbl, n)
					ui.Row().Key("pf-"+id).Style(st).Role(ui.RoleButton).Label(text).Children(func() {
						ui.Text(text).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.console.projectFilter = id
						s.invalidate()
					})
				}
				ftab("all", s.tr("全部", "All"), cntAll)
				ftab("shared", s.tr("团队共享", "Team Shared"), cntShared)
				ftab("personal", s.tr("个人", "Personal"), cntPersonal)
				ftab("isolated", s.tr("严格隔离", "Isolated"), cntIsolated)
			})
			ui.Row().Key("c-new-proj-btn").Style(
				style.Height(32), style.Padding(0, 16), style.Radius(999), style.Align(style.Center),
				style.Background(accent.Primary), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("新建项目", "New Project")).Children(func() {
				ui.Text(s.tr("+ 新建项目", "+ New Project")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.OnPrimary), style.SingleLine(true))
			}).OnClick(func() {
				s.console.newProjOpen = !s.console.newProjOpen
				s.invalidate()
			})
		},
		func() {

			// Inline New Project Creator Card (NO local filesystem path picker!)
			if s.console.newProjOpen {
				s.consoleCard("c-newproj-form", func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("新建项目空间", "Create Project Space")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Spacer()
						ui.Text(s.tr("系统自动分配隔离工作区，无需选择本地路径", "Auto-allocated workspace copy · no local path picker")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					})
					ui.Row().Style(style.Gap(10)).Children(func() {
						s.bindInput("console:newproj:name", &s.console.newProjName, nil).
							Placeholder(s.tr("项目名称（如：Nova v2.0 改版）", "Project title")).
							Key("np-name-in").Style(style.Grow(1), s.consoleInputStyle())
						s.bindInput("console:newproj:desc", &s.console.newProjDesc, nil).
							Placeholder(s.tr("一句话目标说明（可选）", "Short summary (optional)")).
							Key("np-desc-in").Style(style.Grow(1), s.consoleInputStyle())
					})
					// Scope Selector: 团队共享 / 个人项目 / 严格隔离
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("可见与隔离范围：", "Scope:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						for _, sc := range []struct{ id, lbl string }{
							{"shared", s.tr("团队共享", "Team Shared")},
							{"personal", s.tr("个人项目", "Personal")},
							{"isolated", s.tr("严格隔离", "Strict Isolation")},
						} {
							sc := sc
							active := ve.newProjScope == sc.id
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("npsc-"+sc.id).Style(
								style.Padding(4, 10), style.Radius(8), style.Background(bg),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(sc.lbl).Children(func() {
								ui.Text(sc.lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								ve.newProjScope = sc.id
								s.invalidate()
							})
						}
					})
					// Business Module Selector
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("业务模块槽：", "Domain module:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						for _, dm := range consoleDomainModules {
							dm := dm
							active := s.console.newProjKind == dm.ID
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("npk-"+dm.ID).Style(
								style.Padding(4, 10), style.Radius(8), style.Background(bg),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(dm.Name).Children(func() {
								ui.Text(dm.Name).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								s.console.newProjKind = dm.ID
								s.invalidate()
							})
						}
						ui.Spacer()
						s.consoleQuietBtn("np-cancel", s.tr("取消", "Cancel"), func() {
							s.console.newProjOpen = false
							s.invalidate()
						})
						s.consolePrimaryBtn("np-create", s.tr("创建", "Create"), func() {
							title := strings.TrimSpace(s.strSig("console:newproj:name", &s.console.newProjName).Peek())
							desc := strings.TrimSpace(s.strSig("console:newproj:desc", &s.console.newProjDesc).Peek())
							if title == "" || s.mem == nil {
								return
							}
							id := fmt.Sprintf("proj-%d", time.Now().UnixNano()%1000000)
							meta, err := s.mem.CreateProjectSpace(id, title, s.console.newProjKind, desc)
							if err == nil {
								ve.projectScopes[meta.ID] = ve.newProjScope
								s.setStr("console:newproj:name", &s.console.newProjName, "")
								s.setStr("console:newproj:desc", &s.console.newProjDesc, "")
								s.console.newProjOpen = false
								s.console.activeProjectID = meta.ID
								s.console.projectDetailTab = "business"
								s.consoleSwitchView(cViewProjectDetail)
							}
						})
					})
				})
			}

			if len(projects) == 0 {
				s.consoleFilledCard("c-proj-empty", func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(28, 16), style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Box().Style(style.Width(42), style.Height(42), style.Radius(12), style.Background(accent.Container)).Children(func() {
							ui.Icon(lucide.Folder()).Style(style.FontSize(20), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
						})
						ui.Text(s.tr("当前筛选条件下暂无项目", "No projects match this filter")).Style(style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("创建项目空间以集中沉淀资料、规则、成员分工与专属业务工作区。", "Create a project space to unify files, rules, team members, and domain tools.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
						ui.Row().Style(style.Gap(8), style.Margin(4, 0, 0, 0)).Children(func() {
							s.consoleTintedBtn("c-proj-empty-cta", s.tr("+ 新建第一个项目", "+ Create First Project"), func() {
								s.console.newProjOpen = true
								s.invalidate()
							})
							if filter != "all" {
								s.consoleQuietBtn("c-proj-empty-all", s.tr("查看全部项目", "Show All"), func() {
									s.console.projectFilter = "all"
									s.invalidate()
								})
							}
						})
					})
				})
				return
			}

			// 2-column MD3 Outlined Equal-Height Project Grid (zero shadow)
			for i := 0; i < len(projects); i += 2 {
				ui.Row().Key(fmt.Sprintf("prow-%d", i)).Style(style.Gap(14), style.Width(style.Fill), style.Align(style.Stretch)).Children(func() {
					for j := i; j < min(i+2, len(projects)); j++ {
						p := projects[j]
						dm := ve.projectDomain(p)
						sc := ve.projectScope(p)
						members := ve.membersFor(p)
						glyph := dm.Glyph
						if sc == "isolated" {
							glyph = "密"
						}

						ui.Column().Key("pcard-"+p.ID).Style(
							style.Grow(1), style.MinWidth(0), style.Padding(16, 18), style.Radius(16), style.Gap(10),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Hover(style.Background(theme.SurfaceLow)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(p.Title).Children(func() {
							// Row 1: Monogram + Scope & Domain badges + file count
							ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
								s.consoleMonogramGlyph(glyph, dm.Seed)
								scBg, scFg := accent.Container, accent.OnContainer
								if sc == "personal" || sc == "isolated" {
									scBg, scFg = theme.Paper2, theme.Ink2
								}
								s.consolePill(s.scopeLabel(sc), scBg, scFg)
								s.consolePill(dm.Badge, theme.Paper2, theme.Ink2)
								ui.Spacer()
								ui.Text(fmt.Sprintf(s.tr("%d 资料", "%d files"), p.SourceCount)).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
							})

							// Row 2: Dedicated project title
							ui.Text(p.Title).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))

							// Row 3: Concise description (clamped cleanly)
							desc := p.Description
							if strings.TrimSpace(desc) == "" {
								desc = dm.Summary
							}
							ui.Text(consoleExcerpt(desc, 72)).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))

							ui.Spacer()
							ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
							ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(2, 0, 0, 0)).Children(func() {
								ui.Text(s.tr("更新于 ", "Updated ")+p.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
								ui.Spacer()
								s.consoleAvatarStack(members)
							})
						}).OnClick(func() {
							s.console.activeProjectID = p.ID
							s.console.projectDetailTab = "business"
							s.consoleSwitchView(cViewProjectDetail)
						})
					}
					if i+1 == len(projects) {
						ui.Box().Style(style.Grow(1))
					}
				})
			}
		},
	)
}

// ==================== VIEW 2: PROJECT DETAIL ====================

func (s *Shell) consoleProjectDetailView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	var p memory.ProjectMeta
	if s.mem != nil && s.console.activeProjectID != "" {
		if m, err := s.mem.GetProject(s.console.activeProjectID); err == nil {
			p = m
		}
	}
	if p.ID == "" {
		s.consoleSwitchView(cViewProjects)
		return
	}
	dm := ve.projectDomain(p)
	sc := ve.projectScope(p)
	members := ve.membersFor(p)

	openProjectChat := func() {
		s.startSideChat(p.Title, p.ID)
		s.consoleSwitchView(cViewChat)
	}

	s.consolePage("c-proj-detail", p.Title,
		fmt.Sprintf("%s · %s · Slot project.businessPanel ← module:%s", s.scopeLabel(sc), dm.Name, dm.ID),
		func() {
			s.consoleQuietBtn("pd-back-proj", s.tr("← 返回项目列表", "← Projects"), func() {
				s.consoleSwitchView(cViewProjects)
			})
			s.consoleQuietBtn("pd-chat", s.tr("进入项目对话", "Project Chat"), openProjectChat)
			s.consolePrimaryBtn("pd-wb", s.tr("在工作台打开", "Open in Workbench"), func() {
				rec := s.StartWorkbenchSession(p.Title)
				_ = s.MountProject(rec.ID, p.ID)
			})
		},
		func() {
			// Project Meta Strip: Scope Badge + Member Stack + Invite + In-place Domain Switcher
			s.consoleCard("pd-meta-strip", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					s.consoleMonogram(dm)
					scBg, scFg := accent.Container, accent.OnContainer
					if sc == "isolated" {
						scBg, scFg = theme.WaitBg, theme.WaitFg
					} else if sc == "personal" {
						scBg, scFg = theme.Paper2, theme.Ink2
					}
					s.consolePill(s.scopeLabel(sc), scBg, scFg)
					s.consoleAvatarStack(members)
					s.consoleQuietBtn("pd-invite-btn", s.tr("+ 邀请成员", "+ Invite"), func() {
						ve.inviteOpen = !ve.inviteOpen
						s.invalidate()
					})
					ui.Spacer()
					// In-place Domain Switcher
					ui.Row().Key("pd-domain-sw").Style(style.Gap(4), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("业务槽切换：", "Slot:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
						for _, m := range consoleDomainModules {
							m := m
							active := dm.ID == m.ID
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("pd-sw-"+m.ID).Style(
								style.Padding(4, 9), style.Radius(8), style.Background(bg),
								style.Cursor(style.CursorPointer), style.NoShrink(true),
							).Role(ui.RoleButton).Label(m.Name).Children(func() {
								ui.Text(m.Name).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
							}).OnClick(func() {
								ve.projectDomainOverride[p.ID] = m.ID
								s.viewsSetNotice(fmt.Sprintf(s.tr("已切换项目业务槽至「%s」", "Switched business slot to %s"), m.Name))
							})
						}
					})
				})
				if ve.inviteOpen {
					addMember := func() {
						name := strings.TrimSpace(s.strSig("console:proj:invite", &ve.inviteDraft).Peek())
						if name == "" {
							return
						}
						cur := append([]string(nil), ve.membersFor(p)...)
						if !slices.Contains(cur, name) {
							cur = append(cur, name)
							ve.projectMembers[p.ID] = cur
						}
						s.setStr("console:proj:invite", &ve.inviteDraft, "")
						ve.inviteOpen = false
						s.viewsSetNotice(fmt.Sprintf(s.tr("已邀请 %s 加入项目「%s」协作空间", "Invited %s to %s"), name, p.Title))
					}
					ui.Row().Key("pd-invite-form").Style(style.Gap(8), style.Align(style.Center), style.Padding(6, 0, 0, 0)).Children(func() {
						s.bindInput("console:proj:invite", &ve.inviteDraft, nil).
							Placeholder(s.tr("输入成员姓名或局域网 Agent 名称，回车邀请…", "Member or peer Agent name…")).
							OnSubmit(addMember).Key("pd-invite-in").Style(style.Grow(1), s.consoleInputStyle())
						s.consolePrimaryBtn("pd-invite-ok", s.tr("确认邀请", "Send Invite"), addMember)
					})
				}
			})

			// 4 Segmented Detail Tabs (MD3 SecContainer Full pills)
			ui.Row().Style(style.Height(34), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				tab := func(id, lbl string) {
					active := s.console.projectDetailTab == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					ui.Box().Key("pdtab-"+id).Style(
						style.Padding(5, 14), style.Radius(999), style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						s.console.projectDetailTab = id
						s.invalidate()
					})
				}
				tab("business", s.tr("业务面板", "Business Slot"))
				tab("collab", s.tr("协作与会话", "Collaboration"))
				tab("files", s.tr("项目文件", "Files"))
				tab("rules", s.tr("规则与概览", "Rules & Overview"))
			})

			switch s.console.projectDetailTab {
			case "collab":
				s.consoleProjectCollabTab(p, openProjectChat)
			case "files":
				s.consoleProjectFilesTab(p)
			case "rules":
				s.consoleProjectRulesTab(p)
			default:
				s.consoleRenderBusinessSlot(p, dm)
			}
		},
	)
}

func (s *Shell) consoleProjectCollabTab(p memory.ProjectMeta, openProjectChat func()) {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	notesText := ""
	if s.mem != nil {
		if txt, err := s.mem.ReadRecentNotes(p.ID, 12, ""); err == nil {
			notesText = strings.TrimSpace(txt)
		}
	}

	var linked []SessionRecord
	for _, r := range s.sess.records {
		if r.Project == p.ID || slices.Contains(r.MountedProjects, p.ID) {
			linked = append(linked, r)
		}
	}

	s.consoleCard("pd-collab-notes", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("团队协作轨迹（notes.md）", "Team Collaboration Timeline")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consolePrimaryBtn("pd-collab-go", s.tr("去对话推进", "Continue in Chat"), openProjectChat)
		})
		appendNote := func() {
			txt := strings.TrimSpace(s.strSig("console:proj:note", &ve.projNoteDraft).Peek())
			if txt == "" || s.mem == nil {
				return
			}
			_ = s.mem.AppendProjectNote(p.ID, "我", "console", txt)
			s.setStr("console:proj:note", &ve.projNoteDraft, "")
			s.viewsSetNotice(s.tr("已记录协作进展至项目轨迹", "Appended note to project timeline"))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("console:proj:note", &ve.projNoteDraft, nil).
				Placeholder(s.tr("记录一条阶段结论或交接备注，回车写入…", "Log a collaboration note…")).
				OnSubmit(appendNote).Key("pd-note-in").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleQuietBtn("pd-note-add", s.tr("记录进展", "Add Note"), appendNote)
		})
		if notesText == "" {
			notesText = s.tr("暂无项目协作轨迹记录。", "No timeline notes yet.")
		}
		ui.Box().Style(style.Padding(12, 14), style.Radius(12), style.Background(theme.Paper2)).Children(func() {
			ui.Text(notesText).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.6), style.TextColor(theme.Ink2))
		})
	})

	s.consoleCard("pd-collab-sess", func() {
		ui.Text(fmt.Sprintf(s.tr("已关联对话与工作台会话（%d）", "Linked Sessions (%d)"), len(linked))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
		if len(linked) == 0 {
			ui.Text(s.tr("当前尚未关联会话，点击上方「去对话推进」或「在工作台打开」即可自动挂载本项目。", "No sessions mounted to this project yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		for _, r := range linked {
			r := r
			kindLbl := s.tr("对话", "Chat")
			if r.Kind == "workbench" {
				kindLbl = s.tr("工作台", "Workbench")
			} else if r.ID == mainSessionID {
				kindLbl = s.tr("主聊天", "Main")
			}
			ui.Row().Key("pdls-"+r.ID).Style(
				style.Padding(9, 12), style.Radius(10), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Paper2), style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(r.Title).Children(func() {
				s.consolePill(kindLbl, accent.Container, accent.OnContainer)
				ui.Text(r.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				ui.Text(r.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				ui.Text(s.tr("进入 →", "Open →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
			}).OnClick(func() {
				s.switchSession(r.ID)
				s.consoleSwitchView(cViewChat)
			})
		}
	})
}

func (s *Shell) consoleProjectFilesTab(p memory.ProjectMeta) {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	sources, _ := s.mem.LoadProjectSources(p.ID)
	names := make([]string, 0, len(sources))
	for k := range sources {
		names = append(names, k)
	}
	sort.Strings(names)

	s.consoleCard("pd-files", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("项目源文件（通用底座层 · %d）", "Project Sources (%d)"), len(names))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consolePrimaryBtn("pd-addsrc-btn", s.tr("+ 添加源文件", "+ Add Source"), func() {
				ve.projAddSrcOpen = !ve.projAddSrcOpen
				s.invalidate()
			})
		})

		if ve.projAddSrcOpen {
			ui.Column().Key("pd-addsrc-form").Style(
				style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				s.bindInput("console:proj:srcname", &ve.projSrcName, nil).
					Placeholder(s.tr("文件名（如：api-contract.md）", "Filename (e.g. spec.md)")).
					Key("pd-src-name").Style(style.Width(style.Fill), s.consoleInputStyle())
				s.bindArea("console:proj:srcbody", &ve.projSrcBody, nil).Lines(3, 6).
					Placeholder(s.tr("输入或粘贴源文件内容…", "Paste source file content…")).
					Key("pd-src-body").Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line), style.Font(mono), style.FontSize(12))
				ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
					s.consoleQuietBtn("psrc-cancel", s.tr("取消", "Cancel"), func() {
						ve.projAddSrcOpen = false
						s.invalidate()
					})
					s.consolePrimaryBtn("pd-src-save", s.tr("保存源文件", "Save Source"), func() {
						fn := strings.TrimSpace(s.strSig("console:proj:srcname", &ve.projSrcName).Peek())
						body := s.strSig("console:proj:srcbody", &ve.projSrcBody).Peek()
						if fn == "" || s.mem == nil {
							return
						}
						if _, err := s.mem.AddProjectSource(p.ID, fn, []byte(body)); err != nil {
							s.viewsSetNotice(err.Error())
							return
						}
						s.setStr("console:proj:srcname", &ve.projSrcName, "")
						s.setStr("console:proj:srcbody", &ve.projSrcBody, "")
						ve.projAddSrcOpen = false
						ve.projSelectedSrc = filepath.Base(fn)
						s.viewsSetNotice(s.tr("已添加项目源文件：", "Added source file: ") + filepath.Base(fn))
					})
				})
			})
		}

		if len(names) == 0 {
			ui.Text(s.tr("当前项目暂无挂载源文件，点击右上角「+ 添加源文件」或在文件空间中归档资料。", "No source files attached yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
		} else {
			for _, name := range names {
				name := name
				content := sources[name]
				selected := ve.projSelectedSrc == name
				bg := theme.Paper2
				if selected {
					bg = accent.Container
				}
				ui.Row().Key("pds-"+name).Style(
					style.Padding(9, 12), style.Radius(10), style.Background(bg),
					style.Align(style.Center), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(name).Children(func() {
					ui.Text(name).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					ui.Text(fmt.Sprintf("%d chars", len(content))).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					ui.Text(s.tr("预览", "Preview")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary), style.Padding(0, 0, 0, 10))
				}).OnClick(func() {
					if ve.projSelectedSrc == name {
						ve.projSelectedSrc = ""
					} else {
						ve.projSelectedSrc = name
					}
					s.invalidate()
				})
			}
		}

		if ve.projSelectedSrc != "" {
			if body, ok := sources[ve.projSelectedSrc]; ok {
				ui.Column().Key("pd-src-prev").Style(
					style.Padding(12, 14), style.Radius(12), style.Gap(6),
					style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("文件预览 · ", "Preview · ")+ve.projSelectedSrc).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Spacer()
						s.consoleQuietBtn("pd-src-prev-x", s.tr("收起", "Close"), func() {
							ve.projSelectedSrc = ""
							s.invalidate()
						})
					})
					if len(body) > 2000 {
						body = body[:2000] + "\n…"
					}
					ui.Text(body).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
				})
			}
		}
	})
}

func (s *Shell) consoleProjectRulesTab(p memory.ProjectMeta) {
	ve := viewsExt(s)
	rules := strings.TrimSpace(s.mem.ReadProjectRules(p.ID))
	if ve.projRulesLoadedFor != p.ID {
		ve.projRulesLoadedFor = p.ID
		ve.projRulesEditing = false
		s.setStr("console:proj:rules", &ve.projRulesDraft, rules)
	}

	s.consoleCard("pd-rules", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("项目记忆规则（RULES.md / AGENTS.md）", "Project Rules (RULES.md)")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			if !ve.projRulesEditing {
				s.consolePrimaryBtn("pd-rules-edit", s.tr("编辑规则", "Edit Rules"), func() {
					s.setStr("console:proj:rules", &ve.projRulesDraft, rules)
					ve.projRulesEditing = true
					s.invalidate()
				})
			}
		})

		if ve.projRulesEditing {
			s.bindArea("console:proj:rules", &ve.projRulesDraft, nil).Lines(5, 10).
				Placeholder(s.tr("输入项目专属约束（不可覆盖全局强制红线）…", "Enter project-scoped rules…")).
				Key("pd-rules-ta").Style(style.Width(style.Fill), style.Padding(10, 12), style.Radius(10), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line), style.Font(mono), style.FontSize(12))
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				s.consoleQuietBtn("prul-cancel", s.tr("取消", "Cancel"), func() {
					ve.projRulesEditing = false
					s.invalidate()
				})
				s.consolePrimaryBtn("pd-rules-save", s.tr("保存规则", "Save Rules"), func() {
					draft := s.strSig("console:proj:rules", &ve.projRulesDraft).Peek()
					if _, err := s.mem.SetProjectRules(p.ID, draft); err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					ve.projRulesEditing = false
					s.sess.scopeSent = false
					s.viewsSetNotice(s.tr("已保存项目规则（RULES.md）", "Saved project rules"))
				})
			})
		} else {
			display := rules
			if display == "" {
				display = s.tr("尚未配置专属项目规则；默认遵循团队通用底座记忆策略与全局强制红线。", "No custom project rules configured yet.")
			}
			ui.Box().Style(style.Padding(12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
				ui.Text(display).Style(style.Font(mono), style.FontSize(12), style.LineHeight(1.6), style.TextColor(theme.Ink2))
			})
		}
	})
}

// ==================== VIEW 3: RICH DOMAIN-SPECIFIC BUSINESS PANELS ====================

func (s *Shell) consoleRenderBusinessSlot(p memory.ProjectMeta, dm consoleDomainModule) {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	var projTodos []apps.Todo
	openTodos, doneTodos := 0, 0
	if s.data != nil && s.data.Todos != nil {
		for _, td := range s.data.Todos.List(apps.FilterAll) {
			if td.ProjectID == p.ID {
				projTodos = append(projTodos, td)
				if td.Done {
					doneTodos++
				} else {
					openTodos++
				}
			}
		}
	}

	addProjectTodo := func(title string) {
		title = strings.TrimSpace(title)
		if title == "" || s.data == nil || s.data.Todos == nil {
			return
		}
		added, _, err := s.data.Todos.Add(apps.NewTodo{Title: title})
		if err == nil && len(added) > 0 {
			zero := 0
			_, _ = s.data.Todos.SetScheduleMeta(added[0].ID, nil, nil, p.ID, "", &zero)
		}
		s.setStr("console:proj:todo", &ve.projTodoDraft, "")
		s.invalidate()
	}

	// Header Card for project.businessPanel slot
	s.consoleCard("pd-biz-slot", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(fmt.Sprintf("%s · %s", dm.Name, s.tr("开发者扩展业务槽", "Business Panel Slot"))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.Paper2)).Children(func() {
				ui.Text("project.businessPanel:"+dm.ID).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
			})
		})

		switch dm.ID {
		case "product-dev":
			s.consoleBizProductDevPersisted(p, projTodos, openTodos, doneTodos, addProjectTodo)
		case "client-delivery":
			s.consoleBizClientDeliveryPersisted(p)
		case "growth-campaign":
			s.consoleBizGrowthCampaignPersisted(p)
		default:
			s.consoleBizGeneral(p, projTodos, openTodos, doneTodos, addProjectTodo)
		}

		// Footer subtle domain description
		ui.Row().Style(style.Align(style.Center), style.Padding(4, 0, 0, 0)).Children(func() {
			ui.Text(dm.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Grow(1))
			ui.Text(fmt.Sprintf(s.tr("挂载状态：已启用 (%s)", "Slot active (%s)"), dm.ID)).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.Primary))
		})
	})
}

func (s *Shell) consoleKPITile(k, lbl, val, meta string) {
	ui.Column().Key(k).Style(style.Grow(1), style.MinWidth(0), style.Padding(12, 14), style.Radius(12), style.Background(theme.Paper2), style.Gap(3)).Children(func() {
		ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		ui.Text(val).Style(style.Font(theme.Display), style.FontSize(22), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink2))
	})
}

func (s *Shell) consoleBizProductDev(p memory.ProjectMeta, projTodos []apps.Todo, openTodos, doneTodos int, addProjectTodo func(string)) {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	var colTodo, colDoing, colDone []apps.Todo
	for _, td := range projTodos {
		switch {
		case td.Done:
			colDone = append(colDone, td)
		case td.Progress >= 50:
			colDoing = append(colDoing, td)
		default:
			colTodo = append(colTodo, td)
		}
	}

	// 4 KPI tiles
	ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		s.consoleKPITile("pd-k1", s.tr("关联资料", "Sources"), fmt.Sprint(p.SourceCount), s.tr("架构契约与文档", "Indexed docs"))
		s.consoleKPITile("pd-k2", s.tr("待开发 / 联调", "In Flight"), fmt.Sprint(openTodos), fmt.Sprintf(s.tr("开发中 %d 项", "%d in progress"), len(colDoing)))
		s.consoleKPITile("pd-k3", s.tr("已验收完成", "Accepted"), fmt.Sprint(doneTodos), s.tr("本迭代达标", "Verified"))
		s.consoleKPITile("pd-k4", s.tr("知识页", "Wiki Pages"), fmt.Sprint(p.WikiPages), fmt.Sprintf(s.tr("外部挂载 %d", "%d mounts"), p.ExternalMounts))
	})

	// Quick add研发任务 into Kanban
	submitTask := func() {
		addProjectTodo(s.strSig("console:proj:todo", &ve.projTodoDraft).Peek())
	}
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		s.bindInput("console:proj:todo", &ve.projTodoDraft, nil).
			Placeholder(s.tr("+ 添加研发需求到「待开发」看板，回车创建…", "+ Add dev task to backlog…")).
			OnSubmit(submitTask).Key("kb-add-in").Style(style.Grow(1), s.consoleInputStyle())
		s.consolePrimaryBtn("kb-add-btn", s.tr("加入看板", "Add Task"), submitTask)
	})

	// 3-Column Interactive Kanban: 待开发 | 开发中 · 联调 | 已验收
	ui.Row().Key("pd-kanban").Style(style.Gap(10), style.Width(style.Fill), style.Align(style.Start)).Children(func() {
		renderCol := func(key, title string, items []apps.Todo, stage int) {
			ui.Column().Key(key).Style(
				style.Grow(1), style.MinWidth(0), style.Padding(10, 12), style.Radius(12), style.Gap(8),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					s.consolePill(fmt.Sprint(len(items)), theme.Elevated, theme.Ink2)
				})
				if len(items) == 0 {
					ui.Text(s.tr("暂无事项", "Empty")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Padding(4, 0))
				}
				for _, td := range items {
					td := td
					ui.Column().Key("kbc-"+td.ID).Style(
						style.Padding(9, 10), style.Radius(10), style.Gap(6),
						style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Text(td.Title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Spacer()
							switch stage {
							case 0:
								s.consoleQuietBtn("kbm-"+td.ID, s.tr("进入联调 →", "Start →"), func() {
									p50 := 50
									_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &p50)
									s.invalidate()
								})
							case 1:
								s.consoleQuietBtn("kbm-"+td.ID, s.tr("验收通过 ✓", "Accept ✓"), func() {
									p100 := 100
									_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &p100)
									_, _, _ = s.data.Todos.SetDone([]string{td.ID}, true)
									s.invalidate()
								})
							default:
								s.consoleQuietBtn("kbm-"+td.ID, s.tr("重开", "Reopen"), func() {
									p0 := 0
									_, _, _ = s.data.Todos.SetDone([]string{td.ID}, false)
									_, _ = s.data.Todos.SetScheduleMeta(td.ID, nil, nil, p.ID, "", &p0)
									s.invalidate()
								})
							}
						})
					})
				}
			})
		}
		renderCol("kb-0", s.tr("待开发", "Backlog"), colTodo, 0)
		renderCol("kb-1", s.tr("开发中 · 联调", "In Progress"), colDoing, 1)
		renderCol("kb-2", s.tr("已验收", "Accepted"), colDone, 2)
	})

	// PR & Agent Auto-Review Table
	ui.Column().Key("pd-pr-table").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("PR 与 Agent 自动预审台账", "PR & Agent Auto-Review")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Text(s.tr("自动核对架构契约与破坏性变更", "Checked against architecture contracts")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
		})
		type prRow struct {
			id, title, risk, status string
		}
		rows := []prRow{
			{"PR #412", s.tr("计费字段迁移与权限边界检查", "Billing schema migration & ACL check"), s.tr("需人工确认", "Needs review"), "warn"},
			{"PR #418", s.tr("控制台扩展槽渲染与状态隔离", "Console business slot isolation"), s.tr("预审通过", "Passed"), "ok"},
		}
		for _, r := range rows {
			r := r
			ui.Row().Key("pr-"+r.id).Style(
				style.Padding(8, 10), style.Radius(9), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Text(r.id).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary), style.NoShrink(true))
				ui.Text(r.title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				if r.status == "ok" {
					s.consolePill(r.risk, theme.OkBg, theme.OkFg)
				} else {
					s.consolePill(r.risk, theme.WaitBg, theme.WaitFg)
				}
				s.consoleQuietBtn("pr-wb-"+r.id, s.tr("在工作台深审", "Deep Review"), func() {
					rec := s.StartWorkbenchSession(fmt.Sprintf("%s · %s", r.id, p.Title))
					_ = s.MountProject(rec.ID, p.ID)
					s.console.wbRightOpen = true
					s.console.wbRightTab = "diff"
					s.refreshWorkbenchDiff()
					s.invalidate()
				})
			})
		}
	})
}

func (s *Shell) consoleBizClientDelivery(p memory.ProjectMeta) {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	stages := []string{
		s.tr("1. 需求调研", "1. Discovery"),
		s.tr("2. 方案设计", "2. Solution"),
		s.tr("3. 部署联调", "3. Deployment"),
		s.tr("4. 终验签字", "4. Sign-off"),
	}
	ms, ok := ve.clientMilestones[p.ID]
	if !ok || len(ms) != 4 {
		ms = []bool{true, true, false, false}
		ve.clientMilestones[p.ID] = ms
	}

	delivs, ok := ve.clientDeliverables[p.ID]
	if !ok {
		delivs = []clientDeliverableItem{
			{ID: "d1", Title: s.tr("实施范围说明书（SOW v1.2）", "Statement of Work (SOW v1.2)"), Owner: "林", Status: "signed"},
			{ID: "d2", Title: s.tr("私有化部署与安全核验报告", "On-Prem Deployment & Security Report"), Owner: "陈", Status: "pending"},
			{ID: "d3", Title: s.tr("客户终验签字单与 SLA 附件", "Final Acceptance & SLA Sign-off"), Owner: "周", Status: "draft"},
		}
		ve.clientDeliverables[p.ID] = delivs
	}

	// 4-Stage Interactive Milestone Stepper
	ui.Column().Key("cd-stepper").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(10),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		doneCnt := 0
		for _, v := range ms {
			if v {
				doneCnt++
			}
		}
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("交付里程碑推进（点击切换阶段状态）", "Delivery Milestone Stepper")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consolePill(fmt.Sprintf("%d / 4 %s", doneCnt, s.tr("已完成", "Done")), accent.Container, accent.OnContainer)
		})
		ui.Row().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
			for i, lbl := range stages {
				i, lbl := i, lbl
				done := ms[i]
				bg, fg := theme.Elevated, theme.Ink2
				badgeTxt := s.tr("进行中", "Active")
				if done {
					bg, fg = accent.Container, accent.OnContainer
					badgeTxt = s.tr("✓ 已达成", "✓ Done")
				}
				ui.Column().Key(fmt.Sprintf("cd-ms-%d", i)).Style(
					style.Grow(1), style.MinWidth(0), style.Padding(10, 12), style.Radius(10), style.Gap(4),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
					ui.Text(badgeTxt).Style(style.FontSize(11), style.TextColor(fg))
				}).OnClick(func() {
					ms[i] = !ms[i]
					s.invalidate()
				})
			}
		})
	})

	// Deliverable & Sign-off Checklist
	ui.Column().Key("cd-delivs").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(s.tr("交付物与客户签收台账", "Deliverables & Sign-off Checklist")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		for idx := range delivs {
			idx := idx
			d := delivs[idx]
			stLbl, stBg, stFg := s.tr("准备中", "Draft"), theme.Paper2, theme.Ink2
			if d.Status == "signed" {
				stLbl, stBg, stFg = s.tr("已签收", "Signed"), theme.OkBg, theme.OkFg
			} else if d.Status == "pending" {
				stLbl, stBg, stFg = s.tr("待签字", "Pending Sign-off"), theme.WaitBg, theme.WaitFg
			}
			ui.Row().Key("cdd-"+d.ID).Style(
				style.Padding(9, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(d.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("负责人：", "Owner: ")+d.Owner).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				})
				ui.Box().Key("cdd-st-"+d.ID).Style(
					style.Padding(3, 9), style.Radius(999), style.Background(stBg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(stLbl).Children(func() {
					ui.Text(stLbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(stFg))
				}).OnClick(func() {
					switch delivs[idx].Status {
					case "draft":
						delivs[idx].Status = "pending"
					case "pending":
						delivs[idx].Status = "signed"
					default:
						delivs[idx].Status = "draft"
					}
					s.invalidate()
				})
				s.consoleQuietBtn("cdd-sync-"+d.ID, s.tr("同步跟进", "Log Follow-up"), func() {
					if s.mem != nil {
						_ = s.mem.AppendProjectNote(p.ID, "我", "client-delivery", fmt.Sprintf("同步跟进交付物《%s》（当前状态：%s）", d.Title, stLbl))
					}
					s.viewsSetNotice(s.tr("已写入交付跟进记录：", "Logged follow-up: ") + d.Title)
				})
				s.consolePrimaryBtn("cdd-nudge-"+d.ID, s.tr("一键起草催签", "Draft Sign-off"), func() {
					prompt := fmt.Sprintf(s.tr("请基于项目「%s」的标准验收模板，为交付物《%s》起草一封礼貌、清晰的客户签字确认催签邮件。", "Draft a polite sign-off reminder for deliverable %q in project %q."), p.Title, d.Title)
					s.switchSession(mainSessionID)
					s.setStr("console:input", &s.console.inputDraft, prompt)
					s.consoleSwitchView(cViewChat)
				})
			})
		}
	})
}

func (s *Shell) consoleBizGrowthCampaign(p memory.ProjectMeta) {
	ve := viewsExt(s)
	rows, ok := ve.growthRows[p.ID]
	if !ok {
		rows = []growthContentItem{
			{ID: "g1", Channel: s.tr("公众号", "WeChat"), Title: s.tr("Nova v2.0 桌面工作台发布长文", "Nova v2.0 Desktop Launch Post"), Asset: "bm-brand / Logo", Status: "approved"},
			{ID: "g2", Channel: s.tr("小红书", "RedNote"), Title: s.tr("安静高效的 AI 团队协作实录", "Quiet Team AI Workflow Reel"), Asset: "bm-marketing / UI截图", Status: "review"},
			{ID: "g3", Channel: s.tr("官网落地页", "Landing"), Title: s.tr("Q2 企业私有化场景案例更新", "Q2 Enterprise Case Study"), Asset: "bm-marketing / 客户案例", Status: "scheduled"},
		}
		ve.growthRows[p.ID] = rows
	}

	approvedCnt := 0
	for _, r := range rows {
		if r.Status == "approved" {
			approvedCnt++
		}
	}

	// 4 Growth Funnel KPI Tiles
	ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		s.consoleKPITile("gc-k1", s.tr("曝光触达", "Reach"), "48.2K", s.tr("较上周 +18%", "+18% WoW"))
		s.consoleKPITile("gc-k2", s.tr("内容转化率", "Conversion"), "4.6%", s.tr("落地页试用意向", "Trial signup"))
		s.consoleKPITile("gc-k3", s.tr("品牌素材复用", "Asset Reuse"), "92%", s.tr("100% 匹配 VI 规范", "VI compliant"))
		s.consoleKPITile("gc-k4", s.tr("已过审排期", "Approved"), fmt.Sprintf("%d / %d", approvedCnt, len(rows)), s.tr("多渠道协同发布", "Multi-channel"))
	})

	// Multi-channel Content Schedule & Asset Review Matrix
	ui.Column().Key("gc-matrix").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("多渠道内容排期与素材过审矩阵", "Content Schedule & Asset Review Matrix")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consoleQuietBtn("gc-jump-brand", s.tr("品牌 Logo 与 VI →", "Brand Assets →"), func() {
				s.console.fileSpaceScope = "team"
				s.console.fileSpaceFolder = "bm-brand"
				s.consoleSwitchView(cViewFiles)
			})
			s.consoleQuietBtn("gc-jump-mkt", s.tr("营销素材与案例 →", "Marketing Assets →"), func() {
				s.console.fileSpaceScope = "team"
				s.console.fileSpaceFolder = "bm-marketing"
				s.consoleSwitchView(cViewFiles)
			})
		})
		for idx := range rows {
			idx := idx
			r := rows[idx]
			stLbl, stBg, stFg := s.tr("待过审", "In Review"), theme.WaitBg, theme.WaitFg
			if r.Status == "approved" {
				stLbl, stBg, stFg = s.tr("已过审", "Approved"), theme.OkBg, theme.OkFg
			} else if r.Status == "scheduled" {
				stLbl, stBg, stFg = s.tr("已排期", "Scheduled"), s.consoleAccent().Container, s.consoleAccent().OnContainer
			}
			ui.Row().Key("gcr-"+r.ID).Style(
				style.Padding(9, 10), style.Radius(10), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				s.consolePill(r.Channel, theme.Paper2, theme.Ink2)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(r.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("引用素材：", "Asset: ")+r.Asset).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
				})
				ui.Box().Key("gcr-st-"+r.ID).Style(
					style.Padding(3, 9), style.Radius(999), style.Background(stBg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(stLbl).Children(func() {
					ui.Text(stLbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(stFg))
				}).OnClick(func() {
					switch rows[idx].Status {
					case "review":
						rows[idx].Status = "approved"
					case "approved":
						rows[idx].Status = "scheduled"
					default:
						rows[idx].Status = "review"
					}
					s.invalidate()
				})
			})
		}
	})
}

func (s *Shell) consoleBizGeneral(p memory.ProjectMeta, projTodos []apps.Todo, openTodos, doneTodos int, addProjectTodo func(string)) {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	// Strict Isolation / Universal Base Notice
	ui.Column().Key("gen-notice").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(4),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			s.consolePill(s.tr("严格隔离 · 通用底座", "Strict Isolation · Universal Base"), theme.WaitBg, theme.WaitFg)
			ui.Text(s.tr("不挂载任何业务扩展面板，上下文与记忆文件保持独立隔离。", "No vertical business module mounted; context stays strictly isolated.")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
		})
	})

	// 4 quiet base KPIs
	ui.Row().Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
		s.consoleKPITile("gn-k1", s.tr("关联资料", "Sources"), fmt.Sprint(p.SourceCount), s.tr("已建立语义索引", "Indexed"))
		s.consoleKPITile("gn-k2", s.tr("知识页", "Wiki Pages"), fmt.Sprint(p.WikiPages), s.tr("自动沉淀概览", "Auto-compiled"))
		s.consoleKPITile("gn-k3", s.tr("待办事项", "Open Todos"), fmt.Sprint(openTodos), fmt.Sprintf(s.tr("已完成 %d 项", "%d done"), doneTodos))
		s.consoleKPITile("gn-k4", s.tr("外部挂载", "Mounts"), fmt.Sprint(p.ExternalMounts), s.tr("只读目录映射", "Read-only"))
	})

	// Interactive Project Checklist backed by s.data.Todos
	submitItem := func() {
		addProjectTodo(s.strSig("console:proj:todo", &ve.projTodoDraft).Peek())
	}
	ui.Column().Key("gen-checklist").Style(
		style.Padding(12, 14), style.Radius(12), style.Gap(8),
		style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("项目检查清单（%d）", "Project Checklist (%d)"), len(projTodos))).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("console:proj:todo", &ve.projTodoDraft, nil).
				Placeholder(s.tr("+ 添加一条项目检查项，回车保存…", "+ Add checklist item…")).
				OnSubmit(submitItem).Key("gen-td-in").Style(style.Grow(1), s.consoleInputStyle())
			s.consolePrimaryBtn("gen-td-add", s.tr("添加", "Add"), submitItem)
		})
		if len(projTodos) == 0 {
			ui.Text(s.tr("暂无检查项，可在上方快速添加。", "No checklist items yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, td := range projTodos {
			td := td
			ui.Row().Key("gtd-"+td.ID).Style(
				style.Padding(8, 10), style.Radius(9), style.Gap(8), style.Align(style.Center),
				style.Background(theme.Elevated), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(td.Title).Children(func() {
				chkBg := theme.Paper2
				if td.Done {
					chkBg = accent.Primary
				}
				ui.Box().Style(style.Width(16), style.Height(16), style.Radius(5), style.Background(chkBg), style.BorderWidth(1), style.BorderColor(theme.Line)).Children(func() {
					if td.Done {
						ui.Icon(iconCheck).Style(style.FontSize(10), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin))
					}
				})
				fg := theme.Ink
				if td.Done {
					fg = theme.Ink3
				}
				ui.Text(td.Title).Style(style.FontSize(12.5), style.TextColor(fg), style.Grow(1))
			}).OnClick(func() {
				_, _, _ = s.data.Todos.SetDone([]string{td.ID}, !td.Done)
				s.invalidate()
			})
		}
	})
}

// ==================== VIEW 4: UNIVERSAL FILE SPACE (SEPARATE FROM ARTIFACTS) ====================

func (s *Shell) fileFolderOf(rel string) string {
	norm := filepath.ToSlash(rel)
	if strings.HasPrefix(norm, "personal_files/") {
		return "personal"
	}
	if strings.HasPrefix(norm, "file_space/") {
		rest := strings.TrimPrefix(norm, "file_space/")
		if idx := strings.IndexByte(rest, '/'); idx > 0 {
			return rest[:idx]
		}
	}
	return "base-common"
}

func (s *Shell) consoleFilesView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	if s.console.fileSpaceScope == "" {
		s.console.fileSpaceScope = "team"
	}
	if s.console.fileSpaceFolder == "" {
		s.console.fileSpaceFolder = "all"
	}

	// Build enabled business folders list respecting Settings -> domain.registry
	var enabledFolders []consoleBusinessFolder
	enabledFolderSet := map[string]bool{}
	for _, bf := range consoleBusinessFolders {
		if ve.isDomainEnabled(bf.DomainID) {
			enabledFolders = append(enabledFolders, bf)
			enabledFolderSet[bf.ID] = true
		}
	}

	var activeBiz *consoleBusinessFolder
	if strings.HasPrefix(s.console.fileSpaceFolder, "bm-") && !enabledFolderSet[s.console.fileSpaceFolder] {
		s.console.fileSpaceFolder = "all"
	}
	for i := range enabledFolders {
		if enabledFolders[i].ID == s.console.fileSpaceFolder {
			activeBiz = &enabledFolders[i]
			break
		}
	}

	isInternalSystemFile := func(norm string) bool {
		base := filepath.Base(norm)
		switch base {
		case "purge_audit.jsonl", "INDEX.md", "USER.md", "MEMORY.md", "AGENTS.md", "SOUL.md", "SYSTEM.md", "workbench_scripts.md":
			return true
		}
		if strings.HasPrefix(norm, "org/") || strings.HasPrefix(norm, "events/") || strings.HasPrefix(norm, "daily/") {
			return true
		}
		return false
	}

	allEntries := s.listWorkspaceFiles(200)
	var teamEntries, personalEntries []wsFileEntry
	folderCounts := map[string]int{}
	for _, ef := range allEntries {
		norm := filepath.ToSlash(ef.rel)
		// Keep Artifacts & internal runtime memory files strictly separated from File Space
		if strings.HasPrefix(norm, "artifacts/") || strings.Contains(norm, "/deliverables/") || isInternalSystemFile(norm) {
			continue
		}
		fid := s.fileFolderOf(ef.rel)
		if fid == "personal" {
			personalEntries = append(personalEntries, ef)
			continue
		}
		// Skip files belonging to disabled business folders
		if strings.HasPrefix(fid, "bm-") && !enabledFolderSet[fid] {
			continue
		}
		teamEntries = append(teamEntries, ef)
		folderCounts[fid]++
	}
	folderCounts["all"] = len(teamEntries)

	q := strings.ToLower(strings.TrimSpace(s.strSig("console:fs:search", &ve.fsSearch).Peek()))
	filterEntries := func(src []wsFileEntry, folder string) []wsFileEntry {
		var out []wsFileEntry
		for _, ef := range src {
			if folder != "" && folder != "all" {
				if s.fileFolderOf(ef.rel) != folder {
					continue
				}
			}
			if q != "" {
				note := strings.ToLower(ve.fsNotes[filepath.ToSlash(ef.rel)])
				if !strings.Contains(strings.ToLower(ef.rel), q) && !strings.Contains(note, q) {
					continue
				}
			}
			out = append(out, ef)
		}
		return out
	}

	openUploadFor := func(targetFolder string) {
		ve.fsUploadOpen = true
		if targetFolder != "" && targetFolder != "all" {
			ve.fsUploadFolder = targetFolder
		} else {
			ve.fsUploadFolder = "base-common"
		}
		s.invalidate()
	}

	renderUploadForm := func(isPersonal bool) {
		if !ve.fsUploadOpen {
			return
		}
		s.consoleCard("fs-upload-form", func() {
			title := s.tr("上传团队资料到工作区", "Upload Team File")
			if isPersonal {
				title = s.tr("上传私密资料到个人空间", "Upload Private File")
			}
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Spacer()
				s.consoleQuietBtn("fs-up-cancel", s.tr("取消", "Cancel"), func() {
					ve.fsUploadOpen = false
					s.invalidate()
				})
			})
			ui.Row().Style(style.Gap(10)).Children(func() {
				s.bindInput("console:fs:upname", &ve.fsUploadName, nil).
					Placeholder(s.tr("文件名（如：brand-palette.md）", "Filename (e.g. guide.md)")).
					Key("fs-up-name").Style(style.Grow(1), s.consoleInputStyle())
				if !isPersonal {
					// Target folder selector pills
					ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
						pick := func(fid, lbl string) {
							act := ve.fsUploadFolder == fid
							bg, fg := theme.Paper2, theme.Ink2
							if act {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("fsupf-"+fid).Style(style.Padding(4, 8), style.Radius(7), style.Background(bg), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(lbl).Children(func() {
								ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
							}).OnClick(func() {
								ve.fsUploadFolder = fid
								s.invalidate()
							})
						}
						pick("base-common", s.tr("通用资料", "General"))
						for _, bf := range enabledFolders {
							pick(bf.ID, bf.Name)
						}
					})
				}
			})
			s.bindArea("console:fs:upnote", &ve.fsUploadNote, nil).Lines(2, 5).
				Placeholder(s.tr("文件内容或用途说明…", "File content or purpose note…")).
				Key("fs-up-note").Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line), style.FontSize(12))
			ui.Row().Style(style.Justify(style.End)).Children(func() {
				s.consolePrimaryBtn("fs-up-save", s.tr("确认上传", "Upload File"), func() {
					fn := filepath.Base(strings.TrimSpace(s.strSig("console:fs:upname", &ve.fsUploadName).Peek()))
					body := s.strSig("console:fs:upnote", &ve.fsUploadNote).Peek()
					if fn == "" || fn == "." || fn == "/" || s.mem == nil {
						return
					}
					var dir string
					if isPersonal {
						dir = filepath.Join(s.mem.Root(), "personal_files")
					} else {
						tgt := ve.fsUploadFolder
						if tgt == "" || tgt == "all" {
							tgt = "base-common"
						}
						dir = filepath.Join(s.mem.Root(), "file_space", tgt)
					}
					if err := os.MkdirAll(dir, 0o700); err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					dst := filepath.Join(dir, fn)
					if err := os.WriteFile(dst, []byte(body), 0o600); err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					if rel, err := filepath.Rel(s.mem.Root(), dst); err == nil {
						ve.fsNotes[filepath.ToSlash(rel)] = strings.TrimSpace(body)
					}
					s.setStr("console:fs:upname", &ve.fsUploadName, "")
					s.setStr("console:fs:upnote", &ve.fsUploadNote, "")
					ve.fsUploadOpen = false
					s.viewsSetNotice(s.tr("已上传资料：", "Uploaded file: ") + fn)
				})
			})
		})
	}

	renderSearchAndList := func(entries []wsFileEntry, listKey string) {
		// Compact Search Toolbar (left 260px search box + right live count)
		ui.Row().Key("fs-search-row").Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Row().Style(
				style.Width(270), style.Height(34), style.Padding(0, 12), style.Radius(999), style.Gap(7), style.Align(style.Center),
				style.Background(theme.SurfaceContainer),
			).Children(func() {
				ui.Icon(iconSearch).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
				s.bindInput("console:fs:search", &ve.fsSearch, func(string) { s.invalidate() }).
					Placeholder(s.tr("搜索文件名或说明…", "Search files…")).
					Key("fs-search-in").Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0))
				if q != "" {
					ui.Box().Key("fs-search-clr").Style(style.Padding(1, 5), style.Radius(5), style.Hover(style.Background(theme.Paper2)), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label("×").Children(func() {
						ui.Text("×").Style(style.FontSize(12), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						s.setStr("console:fs:search", &ve.fsSearch, "")
						s.invalidate()
					})
				}
			})
			ui.Spacer()
			ui.Text(fmt.Sprintf(s.tr("共 %d 份资料 · 已纳入 Agent 检索", "%d files indexed for Agent"), len(entries))).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.NoShrink(true))
		})

		// Show selected file preview right above the list so users see it immediately!
		if s.console.selectedFilePath != "" {
			s.consoleCard("fs-prev", func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(filepath.Base(s.console.selectedFilePath)).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					s.consoleQuietBtn("fs-prev-close", s.tr("关闭预览", "Close"), func() {
						s.console.selectedFilePath = ""
						s.invalidate()
					})
				})
				ui.Box().Style(style.Padding(12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
					ui.Text(s.console.filePreviewBody).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
				})
			})
		}

		s.consoleCard(listKey, func() {
			if len(entries) == 0 {
				ui.Column().Style(style.Width(style.Fill), style.Padding(20, 12), style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Icon(lucide.Folder()).Style(style.FontSize(20), style.TextColor(theme.Ink3))
					ui.Text(s.tr("当前目录暂无团队资料", "No files in this folder yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("点击右上角「+ 上传资料」归档团队规范、素材或案例，Agent 会自动索引供全员引用。", "Upload team guides, assets, or references for Agent retrieval.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				return
			}
			for _, ef := range entries {
				ef := ef
				normRel := filepath.ToSlash(ef.rel)
				promoted := ve.fsPromoted[normRel]
				note := ve.fsNotes[normRel]

				ui.Row().Key("fsrow-"+ef.rel).Style(
					style.Padding(9, 10), style.Radius(10), style.Gap(10), style.Align(style.Center),
					style.Hover(style.Background(theme.Paper2)),
				).Children(func() {
					ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(ef.rel), "."))
					if ext == "" {
						ext = "TXT"
					}
					if len(ext) > 5 {
						ext = ext[:5]
					}
					ui.Box().Style(style.MinWidth(40), style.Height(30), style.Padding(0, 6), style.Radius(8), style.Background(theme.Paper2), style.NoShrink(true)).Children(func() {
						ui.Text(ext).Style(style.Font(mono), style.FontSize(9.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(ef.rel).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							if promoted {
								s.consolePill(s.tr("来自资源库", "Promoted"), theme.OkBg, theme.OkFg)
							}
						})
						meta := fmt.Sprintf("%s · %s", ef.sizeStr, ef.mod.Format("01-02 15:04"))
						if note != "" {
							meta = oneLine(note, 64) + " · " + meta
						}
						ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					s.consoleTintedBtn("fs-cite-"+ef.rel, s.tr("在对话中引用", "Cite in Chat"), func() {
						ref := "@" + normRel + " "
						cur := strings.TrimSpace(s.strSig("console:input", &s.console.inputDraft).Peek())
						if cur != "" {
							ref = cur + " " + ref
						}
						s.switchSession(mainSessionID)
						s.setStr("console:input", &s.console.inputDraft, ref)
						s.consoleSwitchView(cViewChat)
					})
					s.consoleGhostBtn("fs-open-"+ef.rel, s.tr("预览", "Preview"), func() {
						s.console.selectedFilePath = ef.abs
						raw, _ := os.ReadFile(ef.abs)
						txt := string(raw)
						if len(txt) > 1600 {
							txt = txt[:1600] + "\n…"
						}
						s.console.filePreviewBody = txt
						s.invalidate()
					})
				})
			}
		})
	}

	s.consolePage("c-files", s.tr("文件空间", "File Space"),
		s.tr("团队公共资料与个人云盘管理，按已启用的业务目录提供上传与调用指引。", "Team and personal file management with built-in domain guides."),
		func() {
			// Team / Personal segmented switcher (MD3 SecContainer indicator, zero shadow)
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				seg := func(id, lbl string) {
					active := s.console.fileSpaceScope == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					st := style.Of(
						style.Height(26), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
						style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					)
					ui.Row().Key("fs-sc-"+id).Style(st).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						s.console.fileSpaceScope = id
						s.console.selectedFilePath = ""
						s.invalidate()
					})
				}
				seg("team", s.tr("团队空间", "Team Space"))
				seg("personal", s.tr("个人空间", "Personal"))
			})
			s.consolePrimaryBtn("fs-up-btn", s.tr("+ 上传资料", "+ Upload"), func() {
				openUploadFor(s.console.fileSpaceFolder)
			})
		},
		func() {
			// PERSONAL SCOPE: Distinct single-column private drive
			if s.console.fileSpaceScope == "personal" {
				s.consoleFilledCard("fs-personal-banner", func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
						s.consolePill(s.tr("严格私有", "Strictly Private"), theme.WaitBg, theme.WaitFg)
						ui.Text(s.tr("个人私密文件空间 — 仅本人与本地 Agent 在个人会话中可见，与团队共享目录完全物理隔离。", "Personal private drive — completely separated from Team Space.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.Grow(1))
					})
				})
				renderUploadForm(true)
				renderSearchAndList(filterEntries(personalEntries, "personal"), "fs-personal-list")
				return
			}

			// TEAM SCOPE: Left Directory Tree (Filled SurfaceLow sidebar) + Right Guide & List
			ui.Row().Style(style.Gap(16), style.Width(style.Fill), style.Align(style.Start)).Children(func() {
				ui.Column().Key("fs-side").Style(
					style.Width(252), style.Padding(12), style.Radius(16), style.Gap(4),
					style.Background(theme.SurfaceLow),
					style.NoShrink(true),
				).Children(func() {
					ui.Text(s.tr("通用底座目录", "Base Folders")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3), style.Padding(2, 6, 4, 6))
					folderBtn := func(id, label string, cnt int) {
						active := s.console.fileSpaceFolder == id
						bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
						if active {
							bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
						}
						ui.Row().Key("fsf-"+id).Style(
							style.Padding(7, 11), style.Radius(999), style.Gap(8), style.Align(style.Center),
							style.Background(bg), style.Hover(style.Background(func() style.Color {
								if active {
									return bg
								}
								return theme.SurfaceHigh
							}())), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(label).Children(func() {
							ui.Icon(lucide.Folder()).Style(style.FontSize(13), style.TextColor(fg), style.NoShrink(true))
							ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true), style.Grow(1), style.MinWidth(0))
							ui.Text(fmt.Sprint(cnt)).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true))
						}).OnClick(func() {
							s.console.fileSpaceFolder = id
							s.invalidate()
						})
					}
					folderBtn("all", s.tr("全部文件", "All Files"), folderCounts["all"])
					folderBtn("base-common", s.tr("通用资料目录", "General Docs"), folderCounts["base-common"])

					ui.Box().Style(style.Height(1), style.Margin(6, 4), style.Background(theme.Line))
					bizDirHdr := s.tr("业务指引目录", "Guided Business Folders")
					if s.console.xrayMode {
						bizDirHdr = s.tr("业务指引目录 · files.businessFolders", "Business Folders · files.businessFolders")
					}
					ui.Text(bizDirHdr).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3), style.Padding(2, 6, 4, 6))

					// Group enabled business folders by Domain Module (clean neutral headers, zero rainbow dots!)
					for _, dm := range consoleDomainModules {
						if dm.ID == "general" || !ve.isDomainEnabled(dm.ID) {
							continue
						}
						var group []consoleBusinessFolder
						for _, bf := range enabledFolders {
							if bf.DomainID == dm.ID {
								group = append(group, bf)
							}
						}
						if len(group) == 0 {
							continue
						}
						ui.Row().Key("fsg-"+dm.ID).Style(style.Gap(5), style.Align(style.Center), style.Padding(6, 6, 2, 6)).Children(func() {
							ui.Text(dm.Name).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink3), style.Grow(1))
							ui.Text(s.tr("业务指引", "Guide")).Style(style.FontSize(10), style.TextColor(theme.Ink3.Alpha(0.75)))
						})
						for _, bf := range group {
							folderBtn(bf.ID, bf.Name, folderCounts[bf.ID])
						}
					}

					ui.Box().Style(style.Height(1), style.Margin(8, 4, 6, 4), style.Background(theme.Line))
					ui.Row().Key("fs-mount-cloud").Style(
						style.Padding(7, 11), style.Radius(999), style.Gap(6), style.Align(style.Center),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("+ 挂载外部云盘", "+ Mount Cloud Drive")).Children(func() {
						ui.Icon(lucide.Plug()).Style(style.FontSize(13), style.TextColor(accent.Primary))
						ui.Text(s.tr("+ 挂载外部云盘", "+ Mount Cloud Drive")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.Primary))
					}).OnClick(func() {
						ve.settingsTab = "connectors"
						s.consoleSwitchView(cViewSettings)
					})
				})

				// Right Content: Filled Guide Card (SurfaceLow) + Upload + Search + Outlined File List
				ui.Column().Key("fs-main").Style(style.Grow(1), style.MinWidth(0), style.Gap(14)).Children(func() {
					s.consoleFilledCard("fs-guide", func() {
						if activeBiz != nil {
							dm := findConsoleDomain(activeBiz.DomainID)
							ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
								ui.Text(activeBiz.Name).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(dm.Name+s.tr(" · 业务指引", " · Guide"), accent.Container, accent.OnContainer)
								ui.Spacer()
								s.consoleTintedBtn("fs-up-dir", s.tr("+ 上传到此目录", "+ Upload Here"), func() {
									openUploadFor(activeBiz.ID)
								})
							})
							ui.Row().Style(style.Gap(10), style.Width(style.Fill), style.Align(style.Stretch)).Children(func() {
								guideBox := func(k, hd, body string) {
									ui.Column().Key(k).Style(
										style.Grow(1), style.MinWidth(0), style.Padding(12, 14), style.Radius(12),
										style.Background(theme.SurfaceLowest), style.Gap(4),
									).Children(func() {
										ui.Text(hd).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
										ui.Text(body).Style(style.FontSize(12), style.LineHeight(1.55), style.TextColor(theme.Ink2))
									})
								}
								guideBox("gb-h", s.tr("给人看的上传指引", "Human Upload Guide"), activeBiz.UploadGuide)
								guideBox("gb-a", s.tr("给 Agent 看的调用约束", "Agent Retrieval Policy"), activeBiz.AgentGuide)
							})
						} else {
							ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
								ui.Text(s.tr("工作区文件索引", "Workspace File Index")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
								ui.Spacer()
								if s.mem != nil {
									s.consoleQuietBtn("fs-reveal-finder", s.tr("在 Finder 中打开", "Reveal in Finder"), func() {
										if runtime.GOOS == "darwin" {
											_ = exec.Command("open", s.mem.Root()).Start()
										}
									})
								}
							})
							ui.Text(s.tr("实时映射团队工作区资料，支持语义检索与引用；Agent 产出的交付件请前往顶部「⌄ → 资源库」。", "Live team workspace files indexed for retrieval; deliverables live in ⌄ → Artifacts.")).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
						}
					})

					renderUploadForm(false)
					renderSearchAndList(filterEntries(teamEntries, s.console.fileSpaceFolder), "fs-list")
				})
			})
		},
	)
}

// ==================== VIEW 5: INBOX & TODOS (待办) ====================

func (s *Shell) consoleInboxView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	var allInbox []apps.InboxItem
	if s.data != nil && s.data.Inbox != nil {
		allInbox = s.data.Inbox.List("", "")
	}
	var todos []apps.Todo
	if s.data != nil && s.data.Todos != nil {
		todos = s.data.Todos.List(apps.FilterAll)
	}
	var projects []memory.ProjectMeta
	if s.mem != nil {
		projects = s.mem.ListProjects(false)
	}

	cntAll, cntApproval, cntA2A, cntTriage := len(allInbox), 0, 0, 0
	for _, it := range allInbox {
		switch it.Kind {
		case apps.InboxApproval:
			cntApproval++
		case apps.InboxA2A:
			cntA2A++
		default:
			cntTriage++
		}
	}

	var inboxItems []apps.InboxItem
	for _, it := range allInbox {
		switch ve.inboxFilter {
		case "approval":
			if it.Kind != apps.InboxApproval {
				continue
			}
		case "a2a":
			if it.Kind != apps.InboxA2A {
				continue
			}
		case "triage":
			if it.Kind != apps.InboxTriage && it.Kind != apps.InboxDeadline {
				continue
			}
		}
		inboxItems = append(inboxItems, it)
	}

	addTodo := func() {
		txt := strings.TrimSpace(s.strSig("console:newtodo", &s.console.newTodoDraft).Peek())
		if txt == "" || s.data == nil || s.data.Todos == nil {
			return
		}
		_, _, _ = s.data.Todos.Add(apps.NewTodo{Title: txt})
		s.setStr("console:newtodo", &s.console.newTodoDraft, "")
		s.invalidate()
	}

	cleanInboxSource := func(src, from string) string {
		if f := strings.TrimSpace(from); f != "" {
			return f
		}
		if idx := strings.Index(src, "("); idx > 0 {
			return strings.TrimSpace(src[:idx])
		}
		return strings.TrimSpace(src)
	}

	s.consolePage("c-inbox", s.tr("待办", "Inbox"),
		s.tr("集中处理 Agent 待确认动作、跨人协作请求与个人待办。", "Action approvals, team collaboration requests, and personal todos in one calm queue."),
		func() {
			// 4 Filter Tabs (MD3 SecContainer indicator, zero shadow)
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				ft := func(id, lbl string, n int) {
					act := ve.inboxFilter == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					st := style.Of(
						style.Height(26), style.Padding(0, 11), style.Radius(999), style.Align(style.Center),
						style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if act {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					)
					text := fmt.Sprintf("%s (%d)", lbl, n)
					ui.Row().Key("ibxf-"+id).Style(st).Role(ui.RoleButton).Label(text).Children(func() {
						ui.Text(text).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						ve.inboxFilter = id
						s.invalidate()
					})
				}
				ft("all", s.tr("全部", "All"), cntAll)
				ft("approval", s.tr("待确认动作", "Approvals"), cntApproval)
				ft("a2a", s.tr("跨人协作", "A2A"), cntA2A)
				ft("triage", s.tr("待归档", "Triage"), cntTriage)
			})
		},
		func() {
			// Quick Add Todo Bar (Outlined pill bar, zero shadow)
			ui.Row().Key("c-add-todo").Style(
				style.Padding(7, 10, 7, 14), style.Radius(999), style.Gap(10), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Icon(iconPlus).Style(style.FontSize(14), style.TextColor(theme.Ink3), style.NoShrink(true))
				s.bindInput("console:newtodo", &s.console.newTodoDraft, nil).
					Placeholder(s.tr("快速添加一条待办事项，回车保存…", "Add a todo item…")).
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							addTodo()
							return true
						}
						return false
					}).
					OnSubmit(addTodo).
					Key("td-add-in").Label(s.tr("快速添加待办", "Quick add todo")).Style(
					style.Grow(1), style.MinWidth(0), style.FontSize(13),
					style.Background(style.Transparent), style.BorderWidth(0), style.Padding(4, 0),
				)
				s.consoleTintedBtn("td-add", s.tr("添加待办", "Add Todo"), addTodo)
			})

			// Top-level independent MD3 Outlined Inbox cards (zero shadow)
			ui.Column().Key("ibx-sec").Style(style.Gap(10), style.Width(style.Fill)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Padding(4, 2, 0, 2)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("协同收件箱 (%d)", "Collaboration Inbox (%d)"), len(inboxItems))).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink2))
				})

				if len(inboxItems) == 0 {
					s.consoleFilledCard("ibx-empty", func() {
						ui.Text(s.tr("当前分类下没有待处理的协作或审批事项。", "No items in this filter.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					})
				} else {
					for _, it := range inboxItems {
						it := it
						expanded := ve.inboxExpandedID == it.ID
						replying := ve.inboxReplyID == it.ID

						kindLbl, kindBg, kindFg := s.tr("待归档", "Triage"), theme.SurfaceContainer, theme.Ink2
						switch it.Kind {
						case apps.InboxApproval:
							kindLbl, kindBg, kindFg = s.tr("待确认动作", "Approval"), theme.WaitBg, theme.WaitFg
						case apps.InboxA2A:
							kindLbl, kindBg, kindFg = s.tr("跨人协作", "A2A"), accent.Container, accent.OnContainer
						case apps.InboxDeadline:
							kindLbl, kindBg, kindFg = s.tr("截止提醒", "Deadline"), theme.ErrBg, theme.ErrFg
						}

						ui.Column().Key("ibxi-"+it.ID).Style(
							style.Padding(13, 16), style.Radius(16), style.Gap(8),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
						).Children(func() {
							ui.Row().Style(style.Gap(12), style.Align(style.Center)).Children(func() {
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
									// Title first, category pill right after (fast scannability!)
									ui.Row().Style(style.Gap(7), style.Align(style.Center)).Children(func() {
										if it.Unread {
											ui.Box().Style(style.Width(6), style.Height(6), style.Radius(3), style.Background(accent.Primary), style.NoShrink(true))
										}
										ui.Text(it.Title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
										s.consolePill(kindLbl, kindBg, kindFg)
									})
									if it.Body != "" && !expanded {
										ui.Text(oneLine(it.Body, 96)).Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink2), style.SingleLine(true))
									}
									sender := cleanInboxSource(it.Source, it.FromName)
									meta := sender
									if it.ProjectID != "" {
										if meta != "" {
											meta += " · "
										}
										meta += "#" + it.ProjectID
									}
									if !it.CreatedAt.IsZero() {
										if meta != "" {
											meta += " · "
										}
										meta += it.CreatedAt.Format("01-02 15:04")
									}
									if meta != "" {
										ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
									}
								})

								// Calm, low-noise row actions (ghost links + single soft-tinted resolve, zero blue button wall!)
								ui.Row().Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
									s.consoleGhostBtn("ibx-det-"+it.ID, func() string {
										if expanded {
											return s.tr("收起", "Hide")
										}
										return s.tr("详情", "Details")
									}(), func() {
										if expanded {
											ve.inboxExpandedID = ""
										} else {
											ve.inboxExpandedID = it.ID
											if s.data != nil && s.data.Inbox != nil {
												s.data.Inbox.MarkRead(it.ID)
											}
										}
										s.invalidate()
									})

									switch it.Status {
									case apps.InboxDone:
										s.consolePill(s.tr("✓ 已处理", "✓ Done"), theme.OkBg, theme.OkFg)
									case apps.InboxSnoozed:
										s.consolePill(s.tr("已延后", "Snoozed"), theme.Paper2, theme.Ink3)
										s.consoleGhostBtn("ibx-unsnooze-"+it.ID, s.tr("恢复", "Restore"), func() {
											_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxPending, "Restored")
											s.invalidate()
										})
									default:
										s.consoleGhostBtn("ibx-rep-btn-"+it.ID, s.tr("回复", "Reply"), func() {
											if replying {
												ve.inboxReplyID = ""
											} else {
												ve.inboxReplyID = it.ID
											}
											s.invalidate()
										})
										s.consoleGhostBtn("ibx-snz-"+it.ID, s.tr("稍后", "Snooze"), func() {
											_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxSnoozed, "Snoozed in Console")
											s.invalidate()
										})
										s.consoleTintedBtn("ibx-res-"+it.ID, s.tr("确认处理", "Resolve"), func() {
											_, _ = s.data.Inbox.SetStatus(it.ID, apps.InboxDone, "Resolved in Console")
											s.invalidate()
										})
									}
								})
							})

							// Inline Reply Input
							if replying {
								sendReply := func() {
									body := strings.TrimSpace(s.strSig("console:ibx:reply", &ve.inboxReplyDraft).Peek())
									if body == "" {
										return
									}
									ve.inboxLocalReply[it.ID] = body
									if s.data != nil && s.data.Inbox != nil {
										s.data.Inbox.RecordReply(it.ThreadID, it.ExternalID, body)
									}
									if it.Kind == apps.InboxA2A && s.a2aNode != nil && s.a2aNode.Status().Running && it.FromAddr != "" {
										target, subj, tid, ext := it.FromAddr, "Re: "+it.Title, it.ThreadID, it.ExternalID
										go func() {
											ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
											defer cancel()
											_, _, _ = s.a2aNode.Send(ctx, target, subj, body, "reply", tid, ext)
										}()
									}
									s.setStr("console:ibx:reply", &ve.inboxReplyDraft, "")
									ve.inboxReplyID = ""
									ve.inboxExpandedID = it.ID
									s.viewsSetNotice(s.tr("已发送回复并记录至协同轨迹", "Reply recorded"))
								}
								ui.Row().Key("ibx-rep-row-"+it.ID).Style(style.Gap(8), style.Align(style.Center)).Children(func() {
									s.bindInput("console:ibx:reply", &ve.inboxReplyDraft, nil).
										Placeholder(s.tr("输入回复内容，回车发送…", "Write a reply…")).
										OnSubmit(sendReply).Key("ibx-rep-in").Style(style.Grow(1), s.consoleInputStyle())
									s.consolePrimaryBtn("ibx-rep-send-"+it.ID, s.tr("发送回复", "Send Reply"), sendReply)
								})
							}

							// Flat inline detail section separated by a single 1px hairline (ZERO nested white-in-gray-in-white boxes!)
							if expanded {
								ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))
								ui.Column().Key("ibx-detail-"+it.ID).Style(style.Gap(8), style.Padding(2, 0, 0, 0)).Children(func() {
									if it.Body != "" {
										ui.Text(it.Body).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink))
									}
									if it.Source != "" {
										ui.Text(s.tr("来源通道：", "Channel: ")+it.Source).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
									}
									replyText := it.ReplyBody
									if replyText == "" {
										replyText = ve.inboxLocalReply[it.ID]
									}
									if replyText != "" {
										ui.Column().Style(style.Padding(8, 10), style.Radius(10), style.Background(theme.SurfaceLow), style.Gap(2)).Children(func() {
											ui.Text(s.tr("回复记录", "Reply History")).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
											ui.Text(replyText).Style(style.FontSize(12), style.TextColor(theme.Ink2))
										})
									}
									if it.Resolution != "" {
										ui.Text(s.tr("处理备注：", "Resolution: ")+it.Resolution).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
									}
									if len(projects) > 0 {
										ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
											ui.Text(s.tr("归属项目：", "Assign Project:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
											for _, pr := range projects {
												pr := pr
												act := it.ProjectID == pr.ID
												bg, fg := theme.Paper2, theme.Ink2
												if act {
													bg, fg = accent.Container, accent.OnContainer
												}
												ui.Box().Key("ibx-asg-"+it.ID+"-"+pr.ID).Style(
													style.Padding(3, 9), style.Radius(7), style.Background(bg), style.Cursor(style.CursorPointer),
												).Role(ui.RoleButton).Label(pr.Title).Children(func() {
													ui.Text(pr.Title).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg))
												}).OnClick(func() {
													_, _ = s.data.Inbox.AssignProject(it.ID, pr.ID)
													s.viewsSetNotice(fmt.Sprintf(s.tr("已归属到项目「%s」", "Assigned to %s"), pr.Title))
												})
											}
										})
									}
								})
							}
						})
					}
				}
			})

			// Todos Section
			s.consoleCard("todos-sec", func() {
				ui.Text(fmt.Sprintf(s.tr("个人待办清单 (%d)", "Todo List (%d)"), len(todos))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				if len(todos) == 0 {
					ui.Text(s.tr("暂无待办，可在上方输入框快速创建。", "No todos yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				} else {
					for _, td := range todos {
						td := td
						ui.Row().Key("ctd-"+td.ID).Style(
							style.Padding(9, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
							style.Background(theme.SurfaceLow), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(td.Title).Children(func() {
							chkBg := theme.Elevated
							if td.Done {
								chkBg = accent.Primary
							}
							ui.Box().Style(style.Width(18), style.Height(18), style.Radius(6), style.Background(chkBg), style.BorderWidth(1), style.BorderColor(theme.Line), style.NoShrink(true)).Children(func() {
								if td.Done {
									ui.Icon(iconCheck).Style(style.FontSize(11), style.TextColor(theme.PureWhite), style.Margin(style.AutoMargin))
								}
							})
							fg := theme.Ink
							if td.Done {
								fg = theme.Ink3
							}
							ui.Text(td.Title).Style(style.FontSize(13), style.TextColor(fg), style.Grow(1))
							if td.ProjectID != "" {
								s.consolePill("#"+td.ProjectID, theme.Elevated, theme.Ink2)
							}
							if lbl := td.DueLabel(s.data.Now()); lbl != "" {
								ui.Text(lbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
							}
						}).OnClick(func() {
							_, _, _ = s.data.Todos.SetDone([]string{td.ID}, !td.Done)
							s.invalidate()
						})
					}
				}
			})
		},
	)
}

// ==================== VIEW 6: HUB VIEWS (IDEAS / TASKS / CALENDAR / SKILLS / ARTIFACTS) ====================

func (s *Shell) consoleIdeasView() {
	accent := s.consoleAccent()
	var ideas []apps.Idea
	if s.data != nil && s.data.Ideas != nil {
		ideas = s.data.Ideas.List("")
	}
	s.consolePage("c-ideas", s.tr("点子", "Ideas"),
		s.tr("Agent 后台主动扫描工作区生成的行动建议，支持一键转待办、忽略或交给 Agent 执行。", "Proactive workspace ideas: convert to todo, dismiss, or execute in 1 click."),
		nil,
		func() {
			if len(ideas) == 0 {
				s.consoleCard("c-ideas-empty", func() {
					ui.Text(s.tr("暂无新点子建议", "No active ideas right now")).Style(style.FontSize(13), style.TextColor(theme.Ink2))
				})
				return
			}
			for _, id := range ideas {
				id := id
				stLbl, stBg, stFg := s.tr("待采纳", "Active"), accent.Container, accent.OnContainer
				switch id.Status {
				case apps.IdeaConverted:
					stLbl, stBg, stFg = s.tr("已转待办", "Converted"), theme.OkBg, theme.OkFg
				case apps.IdeaActed:
					stLbl, stBg, stFg = s.tr("已执行", "Acted"), theme.OkBg, theme.OkFg
				case apps.IdeaDismissed:
					stLbl, stBg, stFg = s.tr("已忽略", "Dismissed"), theme.Paper3, theme.Ink3
				}

				s.consoleCard("cid-"+id.ID, func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
								ui.Text(id.Title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(stLbl, stBg, stFg)
								if id.ProjectID != "" {
									s.consolePill("#"+id.ProjectID, theme.Paper2, theme.Ink2)
								}
							})
							if id.Rationale != "" {
								ui.Text(id.Rationale).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
							}
							if id.Source != "" {
								ui.Text(s.tr("来源依据：", "Source: ")+id.Source).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							}
						})

						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							if id.Status == apps.IdeaActive {
								s.consoleQuietBtn("idea-todo-"+id.ID, s.tr("一键转待办", "To Todo"), func() {
									if s.data != nil && s.data.Todos != nil {
										added, _, err := s.data.Todos.Add(apps.NewTodo{Title: id.Title})
										if err == nil && len(added) > 0 && id.ProjectID != "" {
											_, _ = s.data.Todos.SetScheduleMeta(added[0].ID, nil, nil, id.ProjectID, "", nil)
										}
									}
									if s.data != nil && s.data.Ideas != nil {
										_, _ = s.data.Ideas.SetStatus(id.ID, apps.IdeaConverted)
									}
									s.viewsSetNotice(s.tr("已转为个人待办：", "Converted to todo: ") + id.Title)
								})
								s.consoleQuietBtn("idea-dis-"+id.ID, s.tr("忽略", "Dismiss"), func() {
									if s.data != nil && s.data.Ideas != nil {
										_, _ = s.data.Ideas.SetStatus(id.ID, apps.IdeaDismissed)
									}
									s.viewsSetNotice(s.tr("已忽略该点子（7 天内不再重复提示）", "Idea dismissed"))
								})
							}
							s.consolePrimaryBtn("idea-run-"+id.ID, s.tr("交给 Agent 执行", "Run Idea"), func() {
								if s.data != nil && s.data.Ideas != nil {
									_, _ = s.data.Ideas.SetStatus(id.ID, apps.IdeaActed)
								}
								s.switchSession(mainSessionID)
								s.consoleSwitchView(cViewChat)
								prompt := id.SuggestedPrompt
								if prompt == "" {
									prompt = id.Title
								}
								s.send(prompt, "console-idea")
							})
						})
					})
				})
			}
		},
	)
}

func (s *Shell) consoleTasksView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	var scheds []apps.ScheduledTask
	if s.data != nil && s.data.Schedules != nil {
		scheds = s.data.Schedules.List(true)
	}

	s.consolePage("c-tasks", s.tr("任务与周期任务", "Tasks & Schedules"),
		s.tr("管理自动触发的定时任务、间隔监控与后台执行队列。", "Scheduled automations and background execution tasks."),
		func() {
			s.consolePrimaryBtn("task-new-btn", s.tr("+ 新建任务", "+ New Task"), func() {
				ve.taskAddOpen = !ve.taskAddOpen
				s.invalidate()
			})
		},
		func() {
			if ve.taskAddOpen {
				s.consoleCard("c-task-form", func() {
					ui.Text(s.tr("创建定时或周期任务", "Create Scheduled Task")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Row().Style(style.Gap(10)).Children(func() {
						s.bindInput("console:task:title", &ve.taskTitle, nil).
							Placeholder(s.tr("任务标题（如：每日站会纪要汇总）", "Task title")).
							Key("task-in-title").Style(style.Grow(1), s.consoleInputStyle())
						s.bindInput("console:task:spec", &ve.taskSpec, nil).
							Placeholder(s.tr("Cron（如 0 9 * * 1-5）或间隔（如 30m）", "Cron or interval")).
							Key("task-in-spec").Style(style.Width(220), s.consoleInputStyle())
					})
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("触发方式：", "Kind:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						for _, kd := range []struct{ id, lbl, defSpec string }{
							{"cron", s.tr("周期 Cron", "Cron"), "0 9 * * 1-5"},
							{"interval", s.tr("固定间隔", "Interval"), "30m"},
							{"once", s.tr("一次性任务", "One-shot"), "+1h"},
						} {
							kd := kd
							act := ve.taskKind == kd.id
							bg, fg := theme.Paper2, theme.Ink2
							if act {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("tkk-"+kd.id).Style(style.Padding(4, 10), style.Radius(8), style.Background(bg), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(kd.lbl).Children(func() {
								ui.Text(kd.lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								ve.taskKind = kd.id
								s.setStr("console:task:spec", &ve.taskSpec, kd.defSpec)
								s.invalidate()
							})
						}
					})
					s.bindInput("console:task:prompt", &ve.taskPrompt, nil).
						Placeholder(s.tr("执行指令 Prompt（可选，留空则发送桌面提醒）", "Agent prompt (optional)")).
						Key("task-in-prompt").Style(style.Width(style.Fill), s.consoleInputStyle())
					ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
						s.consoleQuietBtn("task-cancel", s.tr("取消", "Cancel"), func() {
							ve.taskAddOpen = false
							s.invalidate()
						})
						s.consolePrimaryBtn("task-create-ok", s.tr("创建任务", "Save Task"), func() {
							title := strings.TrimSpace(s.strSig("console:task:title", &ve.taskTitle).Peek())
							spec := strings.TrimSpace(s.strSig("console:task:spec", &ve.taskSpec).Peek())
							prompt := strings.TrimSpace(s.strSig("console:task:prompt", &ve.taskPrompt).Peek())
							if title == "" || s.data == nil || s.data.Schedules == nil {
								return
							}
							ns := apps.NewSchedule{Title: title, Prompt: prompt}
							switch ve.taskKind {
							case "interval":
								ns.Kind = apps.ScheduleInterval
								dur, err := time.ParseDuration(spec)
								if err != nil || dur < 10*time.Second {
									dur = 30 * time.Minute
								}
								ns.Interval = dur
							case "once":
								ns.Kind = apps.ScheduleOnce
								at := s.data.Now().Add(time.Hour)
								ns.RunAt = &at
							default:
								ns.Kind = apps.ScheduleCron
								if spec == "" {
									spec = "0 9 * * 1-5"
								}
								ns.CronExpr = spec
							}
							if _, err := s.data.Schedules.Add(ns); err != nil {
								s.viewsSetNotice(err.Error())
								return
							}
							s.setStr("console:task:title", &ve.taskTitle, "")
							s.setStr("console:task:prompt", &ve.taskPrompt, "")
							ve.taskAddOpen = false
							s.viewsSetNotice(s.tr("已创建定时任务：", "Scheduled task created: ") + title)
						})
					})
				})
			}

			s.consoleCard("c-sched-card", func() {
				ui.Text(fmt.Sprintf(s.tr("周期与后台任务（%d）", "Scheduled Tasks (%d)"), len(scheds))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				if len(scheds) == 0 {
					ui.Text(s.tr("暂无周期任务，点击右上角「+ 新建任务」创建。", "No scheduled tasks")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					return
				}
				for _, sc := range scheds {
					sc := sc
					kindLbl := s.tr("周期任务", "Cron")
					switch sc.Kind {
					case apps.ScheduleInterval:
						kindLbl = s.tr("间隔轮询", "Interval")
					case apps.ScheduleOnce:
						kindLbl = s.tr("一次性任务", "One-shot")
					}
					statusLbl, stBg, stFg := s.tr("运行中", "Active"), theme.OkBg, theme.OkFg
					if sc.Completed {
						statusLbl, stBg, stFg = s.tr("已完成", "Completed"), theme.Paper3, theme.Ink3
					} else if !sc.Enabled || sc.Paused {
						statusLbl, stBg, stFg = s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg
					}

					ui.Row().Key("csc-"+sc.ID).Style(
						style.Padding(10, 12), style.Radius(11), style.Gap(10), style.Align(style.Center),
						style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
					).Children(func() {
						ui.Column().Style(style.Gap(3), style.Grow(1), style.MinWidth(0)).Children(func() {
							ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
								s.consolePill(kindLbl, accent.Container, accent.OnContainer)
								ui.Text(sc.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(statusLbl, stBg, stFg)
							})
							spec := sc.CronExpr
							if spec == "" && sc.IntervalSeconds > 0 {
								spec = fmt.Sprintf("every %ds", sc.IntervalSeconds)
							}
							if spec == "" {
								spec = string(sc.Kind)
							}
							meta := fmt.Sprintf("%s · %s %d", spec, s.tr("已运行", "Runs"), sc.RunCount)
							if sc.LastSummary != "" {
								meta += " · " + oneLine(sc.LastSummary, 60)
							} else if sc.LastStatus != "" {
								meta += " · " + sc.LastStatus
							}
							ui.Text(meta).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
						})
						if !sc.Completed {
							pauseLbl := s.tr("暂停", "Pause")
							if sc.Paused {
								pauseLbl = s.tr("恢复", "Resume")
							}
							s.consoleQuietBtn("sc-tog-"+sc.ID, pauseLbl, func() {
								_, _ = s.data.Schedules.SetPaused(sc.ID, !sc.Paused)
								s.invalidate()
							})
							s.consoleQuietBtn("sc-run-"+sc.ID, s.tr("立即运行", "Run Now"), func() {
								if _, err := s.data.Schedules.TriggerNow(sc.ID); err == nil {
									s.viewsSetNotice(s.tr("已立即触发任务：", "Triggered now: ") + sc.Title)
								}
							})
						}
						s.consoleQuietBtn("sc-del-"+sc.ID, s.tr("删除", "Delete"), func() {
							_ = s.data.Schedules.Delete(sc.ID)
							s.invalidate()
						})
					})
				}
			})
		},
	)
}

func (s *Shell) consoleCalendarView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	var events []apps.CalendarEvent
	if s.data != nil && s.data.Calendar != nil {
		events = s.data.Calendar.List()
	}
	now := time.Now()
	if s.data != nil {
		now = s.data.Now()
	}
	if ve.calDate == "" {
		ve.calDate = now.Format("2006-01-02")
	}
	if ve.calTime == "" {
		ve.calTime = now.Add(time.Hour).Format("15:00")
	}

	s.consolePage("c-cal", s.tr("日程", "Calendar"),
		s.tr("查看项目里程碑、专注时段与会议安排。", "Milestones, focus blocks, and meetings."),
		func() {
			// View mode toggle: List / Day-grouped (MD3 SecContainer Full pills)
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				vt := func(id, lbl string) {
					act := ve.calViewMode == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					ui.Box().Key("cal-vm-"+id).Style(
						style.Height(26), style.Padding(4, 11), style.Radius(999), style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if act {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						ve.calViewMode = id
						s.invalidate()
					})
				}
				vt("list", s.tr("列表视图", "List"))
				vt("day", s.tr("按日分组", "By Day"))
			})
			s.consolePrimaryBtn("cal-new-btn", s.tr("+ 新建日程", "+ New Event"), func() {
				ve.calAddOpen = !ve.calAddOpen
				s.invalidate()
			})
		},
		func() {
			if ve.calAddOpen {
				s.consoleCard("c-cal-form", func() {
					ui.Text(s.tr("新建日程安排", "Create Calendar Event")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Row().Style(style.Gap(8)).Children(func() {
						s.bindInput("console:cal:title", &ve.calTitle, nil).
							Placeholder(s.tr("日程名称（如：产品评审会）", "Event title")).
							Key("cal-in-t").Style(style.Grow(1), s.consoleInputStyle())
						s.bindInput("console:cal:date", &ve.calDate, nil).
							Placeholder("YYYY-MM-DD").
							Key("cal-in-d").Style(style.Width(120), s.consoleInputStyle())
						s.bindInput("console:cal:time", &ve.calTime, nil).
							Placeholder("15:00").
							Key("cal-in-tm").Style(style.Width(84), s.consoleInputStyle())
					})
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("分类：", "Category:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						for _, cat := range []struct{ id, lbl string }{
							{"meeting", s.tr("会议", "Meeting")},
							{"milestone", s.tr("里程碑", "Milestone")},
							{"focus", s.tr("专注", "Focus")},
							{"deadline", s.tr("截止", "Deadline")},
							{"personal", s.tr("个人", "Personal")},
						} {
							cat := cat
							act := ve.calCat == cat.id
							bg, fg := theme.Paper2, theme.Ink2
							if act {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("cal-cat-"+cat.id).Style(style.Padding(4, 9), style.Radius(7), style.Background(bg), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(cat.lbl).Children(func() {
								ui.Text(cat.lbl).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								ve.calCat = cat.id
								s.invalidate()
							})
						}
						ui.Spacer()
						s.consoleQuietBtn("cal-cancel", s.tr("取消", "Cancel"), func() {
							ve.calAddOpen = false
							s.invalidate()
						})
						s.consolePrimaryBtn("cal-save-btn", s.tr("保存日程", "Save"), func() {
							title := strings.TrimSpace(s.strSig("console:cal:title", &ve.calTitle).Peek())
							dStr := strings.TrimSpace(s.strSig("console:cal:date", &ve.calDate).Peek())
							tStr := strings.TrimSpace(s.strSig("console:cal:time", &ve.calTime).Peek())
							if title == "" || s.data == nil || s.data.Calendar == nil {
								return
							}
							startAt, err := time.ParseInLocation("2006-01-02 15:04", dStr+" "+tStr, now.Location())
							if err != nil {
								startAt = now.Add(time.Hour).Truncate(time.Minute)
							}
							if _, err := s.data.Calendar.Add(apps.NewCalendarEvent{
								Title:    title,
								StartAt:  startAt,
								EndAt:    startAt.Add(time.Hour),
								Category: ve.calCat,
							}); err != nil {
								s.viewsSetNotice(err.Error())
								return
							}
							s.setStr("console:cal:title", &ve.calTitle, "")
							ve.calAddOpen = false
							s.viewsSetNotice(s.tr("已添加日程：", "Added event: ") + title)
						})
					})
				})
			}

			renderEventRow := func(ev apps.CalendarEvent) {
				catBg, catFg := theme.Paper3, theme.Ink2
				switch ev.Category {
				case "deadline":
					catBg, catFg = theme.ErrBg, theme.ErrFg
				case "milestone":
					catBg, catFg = theme.WaitBg, theme.WaitFg
				case "focus":
					catBg, catFg = theme.OkBg, theme.OkFg
				case "meeting":
					catBg, catFg = accent.Container, accent.OnContainer
				}
				ui.Row().Key("cev-"+ev.ID).Style(
					style.Padding(10, 12), style.Radius(10), style.Gap(10), style.Background(theme.Paper2), style.Align(style.Center),
				).Children(func() {
					ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
						ui.Text(ev.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(ev.StartAt.Format("01-02 15:04")+" – "+ev.EndAt.Format("15:04")).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
					if ev.Category != "" {
						catLbl := ev.Category
						switch strings.ToLower(ev.Category) {
						case "meeting":
							catLbl = s.tr("会议", "Meeting")
						case "deadline":
							catLbl = s.tr("截止", "Deadline")
						case "milestone":
							catLbl = s.tr("里程碑", "Milestone")
						case "focus":
							catLbl = s.tr("专注", "Focus")
						}
						s.consolePill(catLbl, catBg, catFg)
					}
					s.consoleQuietBtn("cev-del-"+ev.ID, s.tr("删除", "Delete"), func() {
						_, _ = s.data.Calendar.Delete([]string{ev.ID})
						s.invalidate()
					})
				})
			}

			s.consoleCard("c-cal-list", func() {
				if len(events) == 0 {
					ui.Text(s.tr("近期暂无日程安排，点击右上角「+ 新建日程」或在主聊天中直接说「帮我约明天下午 3 点产品评审」。", "No upcoming calendar events yet.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
					return
				}
				if ve.calViewMode == "day" {
					var dayOrder []string
					grouped := map[string][]apps.CalendarEvent{}
					for _, ev := range events {
						dk := ev.StartAt.Format("2006-01-02 (Mon)")
						if _, ok := grouped[dk]; !ok {
							dayOrder = append(dayOrder, dk)
						}
						grouped[dk] = append(grouped[dk], ev)
					}
					for _, dk := range dayOrder {
						ui.Text(dk).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(accent.Primary), style.Padding(6, 2, 2, 2))
						for _, ev := range grouped[dk] {
							renderEventRow(ev)
						}
					}
				} else {
					for _, ev := range events {
						renderEventRow(ev)
					}
				}
			})
		},
	)
}

func inferSkillDomain(sk sysmgr.Skill) consoleDomainModule {
	hay := strings.ToLower(sk.ID + " " + sk.Name + " " + sk.Description)
	switch {
	case strings.Contains(hay, "app-builder") || strings.Contains(hay, "code") || strings.Contains(hay, "dev") || strings.Contains(hay, "diff"):
		return findConsoleDomain("product-dev")
	case strings.Contains(hay, "design") || strings.Contains(hay, "brand") || strings.Contains(hay, "growth") || strings.Contains(hay, "marketing"):
		return findConsoleDomain("growth-campaign")
	case strings.Contains(hay, "client") || strings.Contains(hay, "delivery") || strings.Contains(hay, "crm"):
		return findConsoleDomain("client-delivery")
	default:
		return findConsoleDomain("general")
	}
}

func friendlySkillDesc(s *Shell, sk sysmgr.Skill) string {
	low := strings.ToLower(sk.ID + " " + sk.Name)
	switch {
	case strings.Contains(low, "design"):
		return s.tr("统一结构化卡片与多块信息布局的视觉与排版规范。", "Visual & layout system for structured multi-block cards.")
	case strings.Contains(low, "app-builder") || strings.Contains(low, "self-built"):
		return s.tr("按需搭建并校验自定义桌面小程序与看板组件。", "Build and validate custom desktop tools and board apps.")
	case strings.Contains(low, "desktop"):
		return s.tr("观察 macOS 窗口内容并协助执行自动化桌面操作。", "Observe macOS windows and automate desktop tasks.")
	case strings.Contains(low, "browser"):
		return s.tr("自动浏览网页、提取信息并完成多步页面交互。", "Browse websites, extract data, and automate page flows.")
	case strings.Contains(low, "clipboard") || strings.Contains(low, "safety"):
		return s.tr("安全读取剪贴板并识别高风险操作前的确认边界。", "Safely inspect clipboard content with confirmation gates.")
	case strings.Contains(low, "greeting"):
		return s.tr("结合当前桌面焦点与待办，生成简短自然的问候与提示。", "Context-aware greetings referencing active work and inbox.")
	}
	if strings.TrimSpace(sk.Description) != "" {
		return consoleExcerpt(sk.Description, 74)
	}
	return s.tr("自定义工作流技能。", "Custom workflow skill.")
}

func (s *Shell) consoleSkillsView() {
	ve := viewsExt(s)
	s.consolePage("c-skills", s.tr("技能", "Skills"),
		s.tr("平台内置与团队共享的专业工作流技能，随业务模块自动装配。", "Built-in and team workflow skills assembled automatically across modules."),
		nil,
		func() {
			if s.skStore == nil {
				return
			}
			allSkills, _ := s.skStore.List()
			disabled := map[string]bool{}
			if s.settings != nil {
				for _, id := range s.settings.get().DisabledSkills {
					disabled[id] = true
				}
			}

			q := strings.ToLower(strings.TrimSpace(s.strSig("console:sk:q", &ve.skillQuery).Peek()))
			var skills []sysmgr.Skill
			for _, sk := range allSkills {
				if q != "" {
					hay := strings.ToLower(sk.ID + " " + sk.Name + " " + sk.Description)
					if !strings.Contains(hay, q) {
						continue
					}
				}
				skills = append(skills, sk)
			}

			// Compact Search Bar + live counter (SurfaceContainer pill)
			ui.Row().Key("c-sk-search").Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Row().Style(
					style.Width(280), style.Height(34), style.Padding(0, 12), style.Radius(999), style.Gap(7), style.Align(style.Center),
					style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Icon(iconSearch).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
					s.bindInput("console:sk:q", &ve.skillQuery, func(string) { s.invalidate() }).
						Placeholder(s.tr("搜索技能名称或说明…", "Search skills…")).
						Key("sk-q-in").Style(style.Grow(1), style.MinWidth(0), style.FontSize(12), style.Background(style.Transparent), style.BorderWidth(0), style.Padding(0))
				})
				ui.Spacer()
				ui.Text(fmt.Sprintf(s.tr("已加载 %d / %d 项技能", "%d / %d skills"), len(skills), len(allSkills))).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})

			if len(skills) == 0 {
				s.consoleFilledCard("c-sk-empty", func() {
					ui.Text(s.tr("未找到匹配的技能", "No matching skills")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				})
				return
			}

			// 2-Column Equal-Height MD3 Outlined Skill Card Grid (zero shadow)
			for i := 0; i < len(skills); i += 2 {
				ui.Row().Key(fmt.Sprintf("skrow-%d", i)).Style(style.Gap(14), style.Width(style.Fill), style.Align(style.Stretch)).Children(func() {
					for j := i; j < min(i+2, len(skills)); j++ {
						sk := skills[j]
						on := !disabled[sk.ID]
						dm := inferSkillDomain(sk)

						ui.Column().Key("csk-"+sk.ID).Style(
							style.Grow(1), style.MinWidth(0), style.Padding(16, 18), style.Radius(16), style.Gap(8),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
						).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
								ui.Text(sk.Name).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
								s.consoleToggleSwitch("csk-tog-"+sk.ID, sk.Name, on, func() {
									s.toggleSkillEnabled(sk.ID)
								})
							})
							ui.Text(friendlySkillDesc(s, sk)).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
							ui.Spacer()
							ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Padding(2, 0, 0, 0)).Children(func() {
								s.consolePill(dm.Badge, theme.Paper2, theme.Ink2)
								srcLbl := s.tr("用户自定义", "User")
								if sk.Builtin {
									srcLbl = s.tr("内置技能", "Built-in")
								}
								s.consolePill(srcLbl, theme.Paper2, theme.Ink3)
							})
						})
					}
					if i+1 == len(skills) {
						ui.Box().Style(style.Grow(1))
					}
				})
			}
		},
	)
}

func classifyFileArtifact(f apps.FileArtifact) string {
	ext := strings.ToLower(strings.TrimPrefix(f.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(f.Name), "."))
	}
	switch ext {
	case "csv", "tsv", "xlsx", "xls", "json":
		return "table"
	case "go", "ts", "tsx", "js", "jsx", "py", "rs", "diff", "patch", "sql", "sh", "html", "css", "yaml", "yml":
		return "code"
	default:
		return "doc"
	}
}

func (s *Shell) consoleResourcesView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)

	var cards []apps.CardArtifact
	var files []apps.FileArtifact
	if s.data != nil && s.data.Artifacts != nil {
		cards = s.data.Artifacts.ListCards("", "")
		if s.mem != nil {
			files = s.data.Artifacts.ListFiles(s.mem.Root(), "", "")
		}
	}

	cntDoc, cntTable, cntCode, cntCard := 0, 0, 0, len(cards)
	for _, f := range files {
		switch classifyFileArtifact(f) {
		case "table":
			cntTable++
		case "code":
			cntCode++
		default:
			cntDoc++
		}
	}
	cntAll := len(cards) + len(files)

	promoteToFileSpace := func(artKey, filename, body, targetFolder string) {
		if s.mem == nil {
			return
		}
		if targetFolder == "" {
			targetFolder = "base-common"
		}
		dir := filepath.Join(s.mem.Root(), "file_space", targetFolder)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			s.viewsSetNotice(err.Error())
			return
		}
		base := filepath.Base(strings.TrimSpace(filename))
		if base == "" || base == "." || base == "/" {
			base = "artifact.md"
		}
		dst := filepath.Join(dir, base)
		if err := os.WriteFile(dst, []byte(body), 0o600); err != nil {
			s.viewsSetNotice(err.Error())
			return
		}
		if rel, err := filepath.Rel(s.mem.Root(), dst); err == nil {
			ve.fsPromoted[filepath.ToSlash(rel)] = true
			ve.fsNotes[filepath.ToSlash(rel)] = s.tr("由资源库产物沉淀", "Promoted from Artifacts")
		}
		ve.resPromoted[artKey] = targetFolder
		s.viewsSetNotice(s.tr("已沉淀至团队文件空间：", "Promoted to File Space: ") + base)
	}

	s.consolePage("c-resources", s.tr("资源库（Artifacts）", "Artifacts"),
		s.tr("Agent 生成的结构化卡片与正式交付产物；原始素材与资料库请前往顶部「文件」。", "Agent deliverables and interactive cards, kept strictly separate from File Space."),
		func() {
			s.consoleQuietBtn("res-open-files", s.tr("前往文件空间 →", "Open File Space →"), func() {
				s.consoleSwitchView(cViewFiles)
			})
		},
		func() {
			// Type Filter Tabs: MD3 SecContainer Full pills
			ui.Row().Key("res-filter-bar").Style(style.Height(34), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				ft := func(id, lbl string, n int) {
					act := ve.resFilter == id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					text := fmt.Sprintf("%s (%d)", lbl, n)
					ui.Box().Key("resf-"+id).Style(
						style.Padding(5, 12), style.Radius(999), style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if act {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(text).Children(func() {
						ui.Text(text).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						ve.resFilter = id
						s.invalidate()
					})
				}
				ft("all", s.tr("全部", "All"), cntAll)
				ft("doc", s.tr("文档", "Docs"), cntDoc)
				ft("table", s.tr("表格与数据", "Tables"), cntTable)
				ft("code", s.tr("代码与 Diff", "Code & Diff"), cntCode)
				ft("card", s.tr("卡片", "Cards"), cntCard)
			})

			showCards := ve.resFilter == "all" || ve.resFilter == "card"
			var filtFiles []apps.FileArtifact
			if ve.resFilter != "card" {
				for _, f := range files {
					if ve.resFilter == "all" || classifyFileArtifact(f) == ve.resFilter {
						filtFiles = append(filtFiles, f)
					}
				}
			}

			s.consoleCard("c-art-cards", func() {
				ui.Text(fmt.Sprintf(s.tr("交互产物卡片（%d）· 交付文件（%d）", "Cards (%d) · Deliverable Files (%d)"), len(cards), len(files))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				empty := (!showCards || len(cards) == 0) && len(filtFiles) == 0
				if empty {
					ui.Text(s.tr("当前分类暂无沉淀产物，对话中生成的交付文档与卡片会自动汇总到这里。", "No artifacts in this category.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				}

				if showCards {
					for _, c := range cards {
						c := c
						akey := "card:" + c.ID
						promFolder, isProm := ve.resPromoted[akey]
						ui.Row().Key("cac-"+c.ID).Style(
							style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Background(theme.Paper2), style.Align(style.Center),
						).Children(func() {
							s.consolePill(s.tr("卡片", "Card"), accent.Container, accent.OnContainer)
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Text(c.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
								ui.Text(c.UpdatedAt.Format("01-02 15:04")+" · "+strings.Join(c.BlockTypes, ", ")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
							})
							s.consoleQuietBtn("cac-prev-"+c.ID, s.tr("预览", "Preview"), func() {
								if ve.resPreviewKey == akey {
									ve.resPreviewKey = ""
								} else {
									ve.resPreviewKey = akey
								}
								s.invalidate()
							})
							if isProm {
								s.consoleQuietBtn("cac-go-"+c.ID, s.tr("✓ 已沉淀 · 查看", "✓ Promoted"), func() {
									s.console.fileSpaceScope = "team"
									s.console.fileSpaceFolder = promFolder
									s.consoleSwitchView(cViewFiles)
								})
							} else {
								s.consolePrimaryBtn("cac-prom-"+c.ID, s.tr("沉淀至文件空间", "Promote to Files"), func() {
									var sb strings.Builder
									fmt.Fprintf(&sb, "# %s\n\n- Exported from Artifact Card `%s`\n- Blocks: %s\n", c.Title, c.ID, strings.Join(c.BlockTypes, ", "))
									for _, blk := range c.Card.Blocks {
										if blk.Text != "" {
											fmt.Fprintf(&sb, "\n## %s\n%s\n", blk.Type, blk.Text)
										}
										for _, pair := range blk.Pairs {
											fmt.Fprintf(&sb, "- %s: %s\n", pair[0], pair[1])
										}
									}
									fn := memory.SanitizeSlug(c.Title)
									if fn == "" {
										fn = c.ID
									}
									promoteToFileSpace(akey, fn+".md", sb.String(), "base-common")
								})
							}
						})
					}
				}

				for _, f := range filtFiles {
					f := f
					akey := "file:" + f.ID
					kind := classifyFileArtifact(f)
					kindLbl := s.tr("文档", "Doc")
					targetFolder := "base-common"
					if kind == "table" {
						kindLbl = s.tr("表格与数据", "Table")
					} else if kind == "code" {
						kindLbl = s.tr("代码与 Diff", "Code")
						targetFolder = "bm-arch"
					}
					promFolder, isProm := ve.resPromoted[akey]
					ui.Row().Key("caf-"+f.ID).Style(
						style.Padding(9, 12), style.Radius(10), style.Gap(8), style.Background(theme.Paper2), style.Align(style.Center),
					).Children(func() {
						s.consolePill(kindLbl, theme.Elevated, theme.Ink2)
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(f.Name).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(f.Source+" · "+f.ModTime.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
						})
						s.consoleQuietBtn("caf-prev-"+f.ID, s.tr("预览", "Preview"), func() {
							if ve.resPreviewKey == akey {
								ve.resPreviewKey = ""
							} else {
								ve.resPreviewKey = akey
							}
							s.invalidate()
						})
						if isProm {
							s.consoleQuietBtn("caf-go-"+f.ID, s.tr("✓ 已沉淀 · 查看", "✓ Promoted"), func() {
								s.console.fileSpaceScope = "team"
								s.console.fileSpaceFolder = promFolder
								s.consoleSwitchView(cViewFiles)
							})
						} else {
							s.consolePrimaryBtn("caf-prom-"+f.ID, s.tr("沉淀至文件空间", "Promote to Files"), func() {
								raw, _ := os.ReadFile(f.Path)
								promoteToFileSpace(akey, f.Name, string(raw), targetFolder)
							})
						}
					})
				}
			})

			// Inline Artifact Preview Panel
			if ve.resPreviewKey != "" {
				s.consoleCard("c-art-preview", func() {
					prevTitle := s.tr("产物预览", "Artifact Preview")
					prevBody := ""
					if strings.HasPrefix(ve.resPreviewKey, "card:") {
						cid := strings.TrimPrefix(ve.resPreviewKey, "card:")
						for _, c := range cards {
							if c.ID == cid {
								prevTitle = c.Title
								var sb strings.Builder
								fmt.Fprintf(&sb, "Tone: %s | Blocks: %s\n", c.Tone, strings.Join(c.BlockTypes, ", "))
								for _, b := range c.Card.Blocks {
									fmt.Fprintf(&sb, "\n[%s]\n", b.Type)
									if b.Text != "" {
										fmt.Fprintf(&sb, "%s\n", b.Text)
									}
									for _, pair := range b.Pairs {
										fmt.Fprintf(&sb, "- %s: %s\n", pair[0], pair[1])
									}
								}
								prevBody = strings.TrimSpace(sb.String())
								break
							}
						}
					} else if strings.HasPrefix(ve.resPreviewKey, "file:") {
						fid := strings.TrimPrefix(ve.resPreviewKey, "file:")
						for _, f := range files {
							if f.ID == fid {
								prevTitle = f.Name
								raw, _ := os.ReadFile(f.Path)
								prevBody = string(raw)
								if len(prevBody) > 2000 {
									prevBody = prevBody[:2000] + "\n…"
								}
								break
							}
						}
					}
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(s.tr("产物预览 · ", "Preview · ")+prevTitle).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Spacer()
						s.consoleQuietBtn("art-prev-x", s.tr("关闭预览", "Close"), func() {
							ve.resPreviewKey = ""
							s.invalidate()
						})
					})
					ui.Box().Style(style.Padding(12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
						ui.Text(prevBody).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
					})
				})
			}
		},
	)
}

// ==================== VIEW 7: SETTINGS (FULL 4-TAB LAYOUT) ====================

func (s *Shell) consoleSettingsView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	if ve.settingsTab == "" {
		ve.settingsTab = "domains"
	}

	// Full-height left-right split layout inside the white content pane (zero vertical divider!)
	ui.Row().Key("c-settings").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
		// Left full-height Settings Navigation Rail (200px, MD3 SecContainer capsule indicator)
		ui.Column().Key("c-set-nav").Style(
			style.Width(200), style.Height(style.Fill), style.Padding(20, 12), style.Gap(4),
			style.Background(theme.SurfaceLowest), style.NoShrink(true),
		).Children(func() {
			ui.Text(s.tr("设置", "Settings")).Style(
				style.Font(theme.Display), style.FontSize(18), style.FontWeight(600),
				style.TextColor(theme.Ink), style.Padding(0, 12, 10, 12),
			)
			navItem := func(id, lbl string, ico *ui.SVG) {
				act := ve.settingsTab == id
				bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
				if act {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Row().Key("settab-"+id).Style(
					style.Height(36), style.Padding(0, 12), style.Radius(999), style.Gap(8), style.Align(style.Center),
					style.Background(bg), style.Hover(style.Background(func() style.Color {
						if act {
							return bg
						}
						return theme.SurfaceHigh
					}())), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Icon(ico).Style(style.FontSize(14), style.TextColor(fg), style.NoShrink(true))
					ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				}).OnClick(func() {
					ve.settingsTab = id
					s.invalidate()
				})
			}
			navItem("appearance", s.tr("常规与外观", "Appearance"), lucide.Sun())
			navItem("domains", s.tr("业务模块边界", "Business Modules"), lucide.Layers())
			navItem("channels", s.tr("渠道与守护", "Channels & Dreams"), lucide.Cable())
			navItem("team", s.tr("团队与成员", "Team & A2A"), lucide.Users())
			navItem("rules", s.tr("全局与个人规则", "Global & Rules"), iconRule)
			navItem("connectors", s.tr("连接器", "Connectors"), lucide.Plug())
		})

		// Right independent scrollable content area (max-width 760px)
		ui.ScrollView().Key("c-set-scroll").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill)).Children(func() {
			ui.Column().Key("c-set-body").Style(
				style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
				style.Padding(24, 28, 40, 20), style.Gap(16),
			).Children(func() {
				if ve.notice != "" {
					ui.Row().Key("cv-notice").Style(
						style.Padding(9, 14), style.Radius(12), style.Gap(8), style.Align(style.Center),
						style.Background(accent.Container),
					).Children(func() {
						ui.Text(ve.notice).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.OnContainer), style.Grow(1))
						ui.Box().Key("cv-notice-x").Style(
							style.Padding(2, 7), style.Radius(999), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(s.tr("关闭提示", "Dismiss")).Children(func() {
							ui.Text("×").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(accent.OnContainer))
						}).OnClick(func() {
							ve.notice = ""
							s.invalidate()
						})
					})
				}
				switch ve.settingsTab {
				case "appearance":
					s.consoleSettingsAppearanceTab()
				case "channels":
					s.consoleSettingsChannelsDreamsTab()
				case "team":
					s.consoleSettingsTeamTab()
				case "rules":
					s.consoleSettingsRulesTab()
				case "connectors":
					s.consoleSettingsConnectorsTab()
				default:
					s.consoleSettingsDomainsTab()
				}
			})
		})
	})
}

func (s *Shell) consoleSettingsAppearanceTab() {
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}

	s.consoleCard("c-set-ui", func() {
		ui.Text(s.tr("外观与启动形态", "Appearance & Launch Mode")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("自定义桌面客户端主题皮肤与默认打开形态。", "Choose theme skin and default launch mode.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))

		ui.Row().Style(style.Align(style.Center), style.Padding(4, 0)).Children(func() {
			ui.Text(s.tr("视觉皮肤", "Theme Skin")).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				for _, sk := range []struct{ id, lbl string }{
					{theme.SkinPaper, s.tr("纸面", "Paper")},
					{theme.SkinDark, s.tr("深墨", "Dark")},
					{theme.SkinGlass, s.tr("磨砂", "Glass")},
				} {
					sk := sk
					active := theme.Skin() == sk.id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					segSt := style.Of(
						style.Height(26), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
						style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					)
					ui.Row().Key("set-sk-"+sk.id).Style(segSt).Role(ui.RoleButton).Label(sk.lbl).Children(func() {
						ui.Text(sk.lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						theme.SetSkin(sk.id)
						if s.settings != nil {
							s.settings.update(func(x *Settings) { x.Theme = sk.id })
						}
						s.themeSig().Set(theme.Pieces())
						s.invalidate()
					})
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

		ui.Row().Style(style.Align(style.Center), style.Padding(4, 0)).Children(func() {
			ui.Text(s.tr("默认呼出形态", "Default Mode")).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(theme.Ink))
			ui.Spacer()
			ui.Row().Style(style.Height(32), style.Padding(3), style.Gap(2), style.Radius(999), style.Background(theme.SurfaceContainer), style.Align(style.Center)).Children(func() {
				for _, md := range []struct{ id, lbl string }{
					{ModeLite, s.tr("轻浮窗", "Lite")},
					{ModePanel, s.tr("侧边对话卡", "Panel")},
					{ModeConsole, s.tr("桌面控制台", "Console")},
				} {
					md := md
					active := st.Mode == md.id
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if active {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					segSt := style.Of(
						style.Height(26), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
						style.Background(bg),
						style.Hover(style.Background(func() style.Color {
							if active {
								return bg
							}
							return theme.SurfaceHigh
						}())),
						style.Cursor(style.CursorPointer),
					)
					ui.Row().Key("set-md-"+md.id).Style(segSt).Role(ui.RoleButton).Label(md.lbl).Children(func() {
						ui.Text(md.lbl).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						if s.settings != nil {
							s.settings.update(func(x *Settings) { x.Mode = md.id })
						}
						s.invalidate()
					})
				}
			})
		})
	})
}

func (s *Shell) consoleSettingsDomainsTab() {
	ve := viewsExt(s)

	// Interactive Module Toggles (dynamically controls File Space business folders!)
	s.consoleCard("c-set-domains", func() {
		ui.Text(s.tr("业务模块开关", "Domain Modules")).Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("启停业务模块会实时联动「项目」与「文件空间」中的专属指引目录。", "Toggling a domain module updates Projects and File Space guided folders in real time.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		for _, dm := range consoleDomainModules {
			dm := dm
			on := ve.isDomainEnabled(dm.ID)
			locked := dm.ID == "general"
			ui.Row().Key("set-dom-"+dm.ID).Style(
				style.Padding(10, 12), style.Radius(12), style.Gap(12), style.Align(style.Center),
				style.Background(theme.SurfaceLow),
			).Children(func() {
				s.consoleMonogram(dm)
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(dm.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(dm.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
				})
				if locked {
					s.consolePill(s.tr("底座常驻", "Base"), theme.SurfaceContainer, theme.Ink3)
				} else {
					s.consoleToggleSwitch("dom-tog-"+dm.ID, dm.Name, on, func() {
						ve.domainEnabled[dm.ID] = !on
						s.invalidate()
					})
				}
			})
		}
	})

	// Developer-Owned Extension Slot Registry (clean fixed-width left column + X-Ray toggle)
	s.consoleCard("c-set-slots", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
				ui.Text(s.tr("开发者扩展边界", "Developer Extension Slots")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("仅供研发对照的槽位注册表与页面透视开关。", "Slot registry & X-Ray inspector for developers.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			xrayBg, xrayFg := theme.SurfaceContainer, theme.Ink2
			xrayLbl := s.tr("扩展边界透视", "X-Ray Slot Highlight")
			if s.console.xrayMode {
				xrayBg, xrayFg = theme.SecContainer, theme.OnSecContainer
			}
			ui.Row().Key("set-xray-toggle").Style(
				style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(xrayBg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(xrayLbl).Children(func() {
				ui.Icon(lucide.ScanEye()).Style(style.FontSize(13), style.TextColor(xrayFg))
				ui.Text(xrayLbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(xrayFg))
			}).OnClick(func() {
				s.console.xrayMode = !s.console.xrayMode
				if s.console.xrayMode {
					s.consoleToast(s.tr("已开启架构透视 · 虚线标出业务扩展槽位", "X-Ray enabled · extension slots highlighted"))
				} else {
					s.consoleToast(s.tr("已关闭架构透视", "X-Ray disabled"))
				}
				s.invalidate()
			})
		})
		for _, sl := range []struct{ id, desc string }{
			{"project.businessPanel", s.tr("项目详情业务面板槽（产品研发 / 客户交付 / 增长与内容 / 通用底座）", "Domain-specific Project Detail panel")},
			{"files.businessFolders", s.tr("文件空间业务指引目录槽（给人看的上传指引 + 给 Agent 看的调用约束）", "Guided folders in File Space")},
			{"workbench.artifactViewer", s.tr("工作台右侧分屏产物与 Diff 预览槽", "Workbench right split-pane viewer")},
			{"chat.actionCard", s.tr("高风险动作确认卡槽（串联审批门）", "High-risk action confirmation gate")},
			{"domain.registry", s.tr("业务模块注册与启停边界（控制项目与文件空间的挂载可见性）", "Domain module enable/disable registry")},
		} {
			ui.Row().Key("sl-"+sl.id).Style(style.Padding(8, 12), style.Radius(10), style.Background(theme.SurfaceLow), style.Align(style.Center), style.Gap(12)).Children(func() {
				ui.Text(sl.id).Style(style.Width(196), style.Font(mono), style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink), style.NoShrink(true))
				ui.Text(sl.desc).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			})
		}
	})
}

func (s *Shell) consoleSettingsTeamTab() {
	ve := viewsExt(s)
	st := Settings{}
	if s.settings != nil {
		st = s.settings.get()
	}
	if !ve.agentNameLoaded {
		ve.agentNameLoaded = true
		s.setStr("console:set:agentname", &ve.agentNameDraft, st.EffectiveAgentName())
	}

	node := s.A2ANode()
	snap := node.Status()
	peers := node.Peers()

	// Local Agent Identity + LAN A2A Status Card
	s.consoleCard("c-set-a2a", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("局域网 A2A 协同节点", "LAN A2A Collaboration Node")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					if snap.Running {
						s.consolePill(s.tr("在线 · ", "Online · ")+snap.ListenAddr, theme.OkBg, theme.OkFg)
					} else {
						s.consolePill(s.tr("离线", "Offline"), theme.Paper3, theme.Ink3)
					}
				})
				ui.Text(fmt.Sprintf(s.tr("Agent ID: %s · 发现端口 %d · 在线同伴 %d / %d", "Agent ID: %s · Discovery %d · Online peers %d/%d"),
					snap.Identity.AgentID, snap.DiscoveryPort, snap.OnlinePeers, snap.TotalPeers)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
			})
			togLbl := s.tr("开启 LAN A2A", "Enable LAN A2A")
			if snap.Running {
				togLbl = s.tr("停止节点", "Stop Node")
			}
			s.consolePrimaryBtn("a2a-toggle-btn", togLbl, func() {
				if _, err := s.SetA2AEnabled(!snap.Running, 0); err != nil {
					s.viewsSetNotice(err.Error())
				} else {
					s.invalidate()
				}
			})
		})

		// Agent Display Name editor
		saveIdentity := func() {
			name := strings.TrimSpace(s.strSig("console:set:agentname", &ve.agentNameDraft).Peek())
			if name == "" {
				return
			}
			if s.settings != nil {
				s.settings.update(func(x *Settings) { x.AgentName = name })
			}
			s.syncA2AIdentity()
			s.viewsSetNotice(s.tr("已更新对外 Agent 身份名称：", "Updated Agent identity: ") + name)
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("对外名称：", "Agent Name:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			s.bindInput("console:set:agentname", &ve.agentNameDraft, nil).
				Placeholder(s.tr("如：小陆的助理", "Agent display name")).
				OnSubmit(saveIdentity).Key("a2a-name-in").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleQuietBtn("a2a-name-save", s.tr("保存身份", "Save Identity"), saveIdentity)
		})
	})

	// Peers Discovery & Directory Card
	s.consoleCard("c-set-peers", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("团队成员与局域网同伴（%d）", "Team & LAN Peers (%d)"), len(peers))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			discLbl := s.tr("扫描发现同伴", "Discover Peers")
			if ve.a2aDiscovering {
				discLbl = s.tr("扫描中…", "Scanning…")
			}
			s.consolePrimaryBtn("a2a-disc-btn", discLbl, func() {
				if ve.a2aDiscovering {
					return
				}
				ve.a2aDiscovering = true
				s.invalidate()
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
					defer cancel()
					found := node.Discover(ctx, 0)
					s.onMain(func() {
						ve.a2aDiscovering = false
						s.viewsSetNotice(fmt.Sprintf(s.tr("扫描完成，当前发现 %d 个同伴节点", "Discovery finished: %d peer(s)"), len(found)))
					})
				}()
			})
		})

		probePeer := func() {
			addr := strings.TrimSpace(s.strSig("console:set:peeraddr", &ve.peerAddrDraft).Peek())
			if addr == "" {
				return
			}
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				p, err := node.ProbePeer(ctx, addr, true)
				s.onMain(func() {
					if err != nil {
						s.viewsSetNotice(err.Error())
					} else {
						s.setStr("console:set:peeraddr", &ve.peerAddrDraft, "")
						s.viewsSetNotice(s.tr("已添加同伴：", "Added peer: ") + p.AgentName)
					}
				})
			}()
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("console:set:peeraddr", &ve.peerAddrDraft, nil).
				Placeholder(s.tr("手动探测跨网段同伴（ip:port，如 192.168.1.50:19820）", "Probe peer ip:port…")).
				OnSubmit(probePeer).Key("a2a-probe-in").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleQuietBtn("a2a-probe-btn", s.tr("手动连接", "Probe"), probePeer)
		})

		if len(peers) == 0 {
			ui.Text(s.tr("尚未发现其他局域网成员节点，点击「扫描发现同伴」或输入对方 ip:port 连接。", "No LAN peers discovered yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		} else {
			for _, peer := range peers {
				peer := peer
				online := peer.Status == "online"
				ui.Row().Key("peer-"+peer.Addr).Style(
					style.Padding(9, 12), style.Radius(10), style.Gap(10), style.Align(style.Center),
					style.Background(theme.Paper2),
				).Children(func() {
					dotCol := theme.Ink3
					if online {
						dotCol = theme.OkFg
					}
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dotCol), style.NoShrink(true))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(peer.AgentName).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(fmt.Sprintf("%s · %dms", peer.Addr, peer.LatencyMs)).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
					})
					s.consoleQuietBtn("peer-rm-"+peer.Addr, s.tr("移除", "Remove"), func() {
						node.RemovePeer(peer.Addr)
						s.invalidate()
					})
				})
			}
		}
	})
}

func (s *Shell) consoleSettingsRulesTab() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	if s.mem == nil {
		s.consoleCard("c-set-rules-nil", func() {
			ui.Text(s.tr("记忆工作区尚未初始化。", "Memory workspace unavailable.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
		})
		return
	}
	snap := s.mem.ListRules()

	// Pinned inline Add Rule form at top so opening it never scrolls Save off-screen
	if ve.addRuleOpen {
		s.consoleCard("set-rule-form", func() {
			formTitle := s.tr("新增个人规则（追加至 USER.md）", "Add Personal Rule (USER.md)")
			if ve.addRuleTier == "optional" {
				formTitle = s.tr("新增 L2 团队可选规则", "Add L2 Optional Rule")
			}
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(formTitle).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Spacer()
				s.consoleQuietBtn("rule-cancel", s.tr("取消", "Cancel"), func() {
					ve.addRuleOpen = false
					s.invalidate()
				})
			})
			if ve.addRuleTier == "optional" {
				s.bindInput("console:rule:title", &ve.addRuleTitle, nil).
					Placeholder(s.tr("规则名称（如：对外邮件口径规范）", "Rule title")).
					Key("rule-in-t").Style(style.Width(style.Fill), s.consoleInputStyle())
			}
			s.bindArea("console:rule:body", &ve.addRuleBody, nil).Lines(2, 4).
				Placeholder(s.tr("输入规则条目（服从 L1 强制红线）…", "Rule content…")).
				Key("rule-in-b").Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(10), style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line), style.FontSize(12))
			ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
				s.consolePrimaryBtn("rule-save-btn", s.tr("保存规则", "Save Rule"), func() {
					content := strings.TrimSpace(s.strSig("console:rule:body", &ve.addRuleBody).Peek())
					if content == "" {
						return
					}
					if ve.addRuleTier == "optional" {
						t := strings.TrimSpace(s.strSig("console:rule:title", &ve.addRuleTitle).Peek())
						if t == "" {
							return
						}
						if _, err := s.mem.SetOptionalRule("", t, content, true); err != nil {
							s.viewsSetNotice(err.Error())
							return
						}
						s.setStr("console:rule:title", &ve.addRuleTitle, "")
						s.setStr("console:rule:body", &ve.addRuleBody, "")
						ve.addRuleOpen = false
						s.sess.scopeSent = false
						s.viewsSetNotice(s.tr("已新增并启用 L2 规则：", "Added optional rule: ") + t)
						return
					}
					if conflicts := memory.CheckRuleConflict(content); len(conflicts) > 0 {
						s.viewsSetNotice(strings.Join(conflicts, "; "))
						return
					}
					next := content
					if !strings.HasPrefix(next, "-") && !strings.HasPrefix(next, "#") {
						next = "- " + next
					}
					if strings.TrimSpace(snap.Personal.Content) != "" {
						next = strings.TrimRight(snap.Personal.Content, "\n") + "\n" + next
					}
					if _, err := s.mem.Write("user", "", next+"\n"); err != nil {
						s.viewsSetNotice(err.Error())
						return
					}
					s.setStr("console:rule:body", &ve.addRuleBody, "")
					ve.addRuleOpen = false
					s.sess.scopeSent = false
					s.viewsSetNotice(s.tr("已保存个人规则至 USER.md", "Saved personal rule to USER.md"))
				})
			})
		})
	}

	// Layer 1: Mandatory Locked Rules
	s.consoleCard("c-set-rules-l1", func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Icon(lucide.Lock()).Style(style.FontSize(14), style.TextColor(accent.Primary))
			ui.Text(s.tr("L1 · 全局强制规则（锁定不可绕过）", "L1 · Global Mandatory Rules (Locked)")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
			s.consolePill(s.tr("锁定", "Locked"), accent.Container, accent.OnContainer)
		})
		ui.Box().Style(style.Padding(10, 12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
			ui.Text(snap.Mandatory.Content).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
		})
	})

	// Layer 2: Optional Toggleable Domain Rules
	s.consoleCard("c-set-rules-l2", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("L2 · 团队可选规则（%d）", "L2 · Optional Rules (%d)"), len(snap.Optional))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consoleQuietBtn("set-add-opt", s.tr("+ 新增可选规则", "+ Add Optional"), func() {
				ve.addRuleOpen = true
				ve.addRuleTier = "optional"
				s.invalidate()
			})
		})
		if len(snap.Optional) == 0 {
			ui.Text(s.tr("暂无团队可选规则，可点击右上角添加。", "No optional rules yet.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}
		for _, opt := range snap.Optional {
			opt := opt
			ui.Row().Key("sopt-"+opt.Slug).Style(
				style.Padding(9, 12), style.Radius(10), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Paper2),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(opt.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(oneLine(opt.Content, 110)).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
				})
				s.consoleToggleSwitch("sopt-tog-"+opt.Slug, opt.Title, opt.Enabled, func() {
					_, _ = s.mem.ToggleOptionalRule(opt.Slug, !opt.Enabled)
					s.sess.scopeSent = false
					s.invalidate()
				})
			})
		}
	})

	// Layer 3: Personal Rules (USER.md) + Add Personal/Optional Rule Form
	s.consoleCard("c-set-rules-l3", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("L3 · 个人规则（USER.md）", "L3 · Personal Rules (USER.md)")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consolePrimaryBtn("set-add-pers", s.tr("+ 添加个人规则", "+ Add Personal Rule"), func() {
				ve.addRuleOpen = true
				ve.addRuleTier = "personal"
				s.invalidate()
			})
		})
		body := snap.Personal.Content
		if body == "" {
			body = s.tr("尚未配置个人规则偏好。", "No personal rules yet.")
		}
		ui.Box().Style(style.Padding(10, 12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
			ui.Text(body).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
		})
	})
}

func (s *Shell) consoleSettingsConnectorsTab() {
	accent := s.consoleAccent()
	s.consoleCard("c-set-conns", func() {
		ui.Text(s.tr("外部数据源与云盘连接器", "External Connectors")).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("遵循最小权限原则：默认以只读模式接入，可随时暂停、断开或调整读写授权。", "Least-privilege by default (read-only). Pause, resume, or disconnect anytime.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))

		if s.connStore == nil {
			ui.Text(s.tr("当前运行环境未启用连接器存储。", "Connector store not initialized.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
			return
		}
		conns := s.connStore.List()
		for _, c := range conns {
			c := c
			stLbl, stBg, stFg := s.tr("未连接", "Disconnected"), theme.Paper3, theme.Ink3
			switch c.Status {
			case sysmgr.ConnConnected:
				stLbl, stBg, stFg = s.tr("已连接", "Connected"), theme.OkBg, theme.OkFg
			case sysmgr.ConnPaused:
				stLbl, stBg, stFg = s.tr("已暂停", "Paused"), theme.WaitBg, theme.WaitFg
			}
			permLbl := s.tr("只读", "Read-only")
			if c.Permission == sysmgr.PermReadWrite {
				permLbl = s.tr("读写", "Read/Write")
			}

			ui.Row().Key("sconn-"+c.ID).Style(
				style.Padding(11, 13), style.Radius(12), style.Gap(10), style.Align(style.Center),
				style.Background(theme.Paper2), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
						ui.Text(c.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						s.consolePill(stLbl, stBg, stFg)
						if c.Status != sysmgr.ConnDisconnected {
							s.consolePill(permLbl, accent.Container, accent.OnContainer)
						}
					})
					ui.Text(c.Description).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
				})

				ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
					switch c.Status {
					case sysmgr.ConnDisconnected:
						s.consoleTintedBtn("conn-on-"+c.ID, s.tr("连接 (只读)", "Connect"), func() {
							_, _ = s.connStore.Connect(c.ID, nil)
							s.viewsSetNotice(s.tr("已以只读模式连接：", "Connected (read-only): ") + c.Name)
						})
					case sysmgr.ConnConnected:
						nextPerm := sysmgr.PermReadWrite
						permBtnLbl := s.tr("升为读写", "Allow Write")
						if c.Permission == sysmgr.PermReadWrite {
							nextPerm = sysmgr.PermReadOnly
							permBtnLbl = s.tr("切回只读", "Read-only")
						}
						s.consoleQuietBtn("conn-perm-"+c.ID, permBtnLbl, func() {
							_, _ = s.connStore.SetPermission(c.ID, nextPerm)
							s.invalidate()
						})
						s.consoleQuietBtn("conn-pause-"+c.ID, s.tr("暂停", "Pause"), func() {
							_, _ = s.connStore.Pause(c.ID)
							s.invalidate()
						})
						s.consoleQuietBtn("conn-off-"+c.ID, s.tr("断开", "Disconnect"), func() {
							_, _ = s.connStore.Disconnect(c.ID)
							s.invalidate()
						})
					case sysmgr.ConnPaused:
						s.consolePrimaryBtn("conn-res-"+c.ID, s.tr("恢复连接", "Resume"), func() {
							_, _ = s.connStore.Resume(c.ID)
							s.invalidate()
						})
						s.consoleQuietBtn("conn-off-"+c.ID, s.tr("断开", "Disconnect"), func() {
							_, _ = s.connStore.Disconnect(c.ID)
							s.invalidate()
						})
					}
				})
			})
		}
	})
}
