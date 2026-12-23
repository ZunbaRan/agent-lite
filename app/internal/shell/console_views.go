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
	"agentlite/internal/card"
	"agentlite/internal/memory"
	"agentlite/internal/project"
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
	{ID: "product-dev", Name: "产品研发", Badge: "产品研发", Glyph: "研", Seed: theme.SeedSlate, Summary: "研发迭代指标、三栏看板、代码 PR 影响面与发布检查单"},
	{ID: "client-delivery", Name: "客户交付", Badge: "客户交付", Glyph: "交", Seed: theme.SeedTeal, Summary: "四阶段里程碑进度、交付物签收台账与阻塞催签协同"},
	{ID: "growth-campaign", Name: "增长与内容", Badge: "增长与内容", Glyph: "增", Seed: theme.SeedMoss, Summary: "增长漏斗指标、多渠道内容排期矩阵与品牌素材口径检查"},
	{ID: "general", Name: "通用项目", Badge: "通用项目", Glyph: "通", Seed: theme.SeedSlate, Summary: "通用项目空间（概览、文件、规则与待办清单）"},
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

type viewsExtState struct {
	// Transient quiet feedback banner inside console views
	notice     string
	noticeView string
	noticeGen  uint64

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
	projDeleteConfirmID   string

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

	// Hub: Ideas state
	ideasTab string // "active" | "dismissed"

	// Hub: Calendar state
	calViewMode    string // "grid" | "list" | "day"
	calMonth       time.Time
	calSelectedDay string // YYYY-MM-DD
	calAddOpen     bool
	calTitle       string
	calDate        string
	calTime        string
	calCat         string

	// Hub: Skills state
	skillQuery string

	// Hub: Resources (Artifacts) state
	resFilter        string // "all" | "apps" | "card" | "doc" | "table"
	resCardsExpanded bool   // interactive cards section collapsed by default
	resPreviewKey    string
	resPromoted      map[string]string // artifact key -> target folder ID

	// Settings 4-tab state
	settingsTab         string // "domains" | "team" | "rules" | "connectors"
	addRuleOpen         bool
	addRuleTier         string // "optional" | "personal"
	addRuleTitle        string
	addRuleBody         string
	rulesL1RawOpen      bool
	rulesEditOptSlug    string
	rulesEditOptEnabled bool
	rulesL3RawOpen      bool
	rulesL3RawDraft     string
	rulesEditPersLine   int // -1 when not editing an individual personal rule card
	rulesEditPersDraft  string
	agentNameDraft      string
	agentNameLoaded     bool
	peerAddrDraft       string
	a2aDiscovering      bool
}

var (
	consoleViewsExtMu sync.Mutex
	consoleViewsExt   = map[*Shell]*viewsExtState{}
)

func viewsExt(s *Shell) *viewsExtState {
	consoleViewsExtMu.Lock()
	st, ok := consoleViewsExt[s]
	consoleViewsExtMu.Unlock()
	if ok {
		return st
	}
	domainEnabled, projectScopes, projectDomainOverride, projectMembers := s.bizLoadMetaMaps()
	consoleViewsExtMu.Lock()
	defer consoleViewsExtMu.Unlock()
	if st, ok = consoleViewsExt[s]; ok {
		return st
	}
	st = &viewsExtState{
		domainEnabled:         domainEnabled,
		newProjScope:          "shared",
		projectScopes:         projectScopes,
		projectDomainOverride: projectDomainOverride,
		projectMembers:        projectMembers,
		fsUploadFolder:        "base-common",
		fsNotes:               map[string]string{},
		fsPromoted:            map[string]bool{},
		inboxFilter:           "all",
		inboxLocalReply:       map[string]string{},
		taskKind:              "cron",
		taskSpec:              "0 9 * * 1-5",
		calViewMode:           "grid",
		calCat:                "meeting",
		resFilter:             "all",
		resPromoted:           map[string]string{},
		settingsTab:           "models",
		addRuleTier:           "personal",
		rulesEditPersLine:     -1,
	}
	consoleViewsExt[s] = st
	return st
}

func (s *Shell) viewsSetNotice(msg string) {
	ve := viewsExt(s)
	ve.notice = msg
	ve.noticeView = s.console.view
	ve.noticeGen++
	gen := ve.noticeGen
	s.toast(msg)
	s.invalidate()
	if s.panel != nil && msg != "" {
		time.AfterFunc(4500*time.Millisecond, func() {
			s.onMain(func() {
				if ve.noticeGen == gen {
					ve.notice = ""
					ve.noticeView = ""
					s.invalidate()
				}
			})
		})
	}
}

func (s *Shell) viewsClearNotice() {
	consoleViewsExtMu.Lock()
	ve, ok := consoleViewsExt[s]
	consoleViewsExtMu.Unlock()
	if !ok || ve == nil {
		return
	}
	if ve.notice != "" {
		ve.notice = ""
		ve.noticeView = ""
		ve.noticeGen++
	}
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
	// The label a local project shows is unchanged: the scope kept in
	// console_biz.json still wins over the stored one, and
	// project.EffectiveScope supplies the rest (a Team Project replica is
	// shared; no scope at all falls back on Kind).
	meta := p
	if sc, ok := ve.projectScopes[p.ID]; ok && strings.TrimSpace(sc) != "" && p.Origin == nil {
		meta.Scope = sc
	}
	scope, _ := project.EffectiveScope(meta, "")
	return string(scope)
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
	lk := curLook()
	floating := s.currentSurfaceHost() == HostFloatingCard
	pad := style.Padding(lk.PadPageV, lk.PadPageH, lk.PadPageV+8, lk.PadPageH)
	if floating {
		pad = style.Padding(lk.PadPageV, lk.PadPageH, 16, lk.PadPageH)
	}
	gap := style.Gap(lk.Gap)
	ui.ScrollView().Key(key).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(lk.Canvas)).Children(func() {
		ui.Column().Style(
			style.MaxWidth(1140), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			pad, gap,
		).Children(func() {
			if floating {
				if rightActions != nil {
					ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(rightActions)
				}
			} else {
				ui.Row().Style(style.Align(style.End), style.Gap(12)).Children(func() {
					ui.Column().Style(style.Gap(4), style.Grow(1), style.MinWidth(0)).Children(func() {
						ui.Row().Style(style.Gap(9), style.Align(style.Center)).Children(func() {
							ui.Box().Key(key + "-id-dot").Style(
								style.Width(7), style.Height(7), style.Radius(3.5),
								style.Background(lk.Identity.Primary), style.NoShrink(true),
							)
							ui.Text(title).Style(
								style.Font(theme.Display), style.FontSize(lk.Type.Display), style.FontWeight(600),
								style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
							)
						})
						if subtitle != "" {
							ui.Text(subtitle).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink3))
						}
					})
					if rightActions != nil {
						ui.Row().Style(style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							rightActions()
						})
					}
				})
			}
			if ve.notice != "" && (ve.noticeView == "" || ve.noticeView == s.console.view) {
				ui.Row().Key("cv-notice").Style(
					style.Padding(8, 12), style.Radius(lk.RInner), style.Gap(8), style.Align(style.Center),
					style.Background(lk.TonalBg),
				).Children(func() {
					ui.Text(ve.notice).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(lk.TonalFg), style.Grow(1))
					ui.Box().Key("cv-notice-x").Style(
						style.Padding(2, 7), style.Radius(999), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(s.tr("关闭提示", "Dismiss")).Children(func() {
						ui.Text("×").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(lk.TonalFg))
					}).OnClick(func() {
						ve.notice = ""
						ve.noticeView = ""
						s.invalidate()
					})
				})
			}
			body()
		})
	})
}

// consoleCard enforces the One-Container Rule: depth 0 renders as a full Tile
// matching curLook(); nested depth >= 1 flattens into a borderless divider section.
func (s *Shell) consoleCard(key string, body func()) ui.Element {
	lk := curLook()
	bg, borderW, borderC, radius, padV, padH, flat := tileChrome(lk, curContainerDepth())
	if flat {
		el := ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(0))
		el.Children(func() {
			ui.Box().Style(style.Height(1), style.Width(style.Fill), style.Background(lk.Divider))
			ui.Column().Style(style.Padding(padV, 0), style.Gap(10), style.Width(style.Fill)).Children(func() {
				withContainerDepth(1, body)
			})
		})
		return el
	}
	cardSt := style.Of(
		style.Width(style.Fill),
		style.Padding(padV, padH), style.Radius(radius), style.Gap(10),
		style.Background(bg), style.BorderWidth(borderW), style.BorderColor(borderC),
	)
	if inBentoStretchedCell {
		cardSt = style.Of(cardSt, style.Grow(1))
	}
	el := ui.Column().Key(key).Style(cardSt)
	el.Children(func() {
		withContainerDepth(1, body)
	})
	return el
}

// consoleFilledCard follows the same One-Container Rule as consoleCard so
// depth-0 sections stay unified with the active Calm/Expressive Look dialect.
func (s *Shell) consoleFilledCard(key string, body func()) ui.Element {
	return s.consoleCard(key, body)
}

// consolePrimaryBtn renders an adaptive Filled button (lk.Accent.Primary + pill radius).
func (s *Shell) consolePrimaryBtn(key, label string, onClick func()) ui.Element {
	lk := curLook()
	return ui.Row().Key(key).Style(
		style.Height(32), style.Padding(0, 16), style.Radius(999), style.Align(style.Center),
		style.Background(lk.Accent.Primary), style.Hover(style.Background(lk.Accent.Primary.Alpha(0.90))),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(lk.Accent.OnPrimary), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleTintedBtn renders an adaptive Tonal button (soft Accent.Container + OnContainer + pill radius).
func (s *Shell) consoleTintedBtn(key, label string, onClick func()) ui.Element {
	lk := curLook()
	bg := lk.Accent.Container.Over(lk.Tile)
	fg := lk.Accent.OnContainer
	hoverBg := bg.Mix(theme.Ink, 0.06)
	return ui.Row().Key(key).Style(
		style.Height(30), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
		style.Background(bg), style.Hover(style.Background(hoverBg)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleQuietBtn renders an adaptive Outlined button (transparent + calm/expressive border).
func (s *Shell) consoleQuietBtn(key, label string, onClick func()) ui.Element {
	lk := curLook()
	bdCol := theme.Outline
	fg := theme.Ink2
	if lk.E >= 0.5 {
		bdCol = lk.Identity.Primary.Alpha(0.30)
		fg = lk.Identity.OnContainer
	}
	return ui.Row().Key(key).Style(
		style.Height(30), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(bdCol),
		style.Hover(style.Background(lk.RowHover)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleGhostBtn renders an adaptive Text button (transparent + lk.Accent.Primary text).
func (s *Shell) consoleGhostBtn(key, label string, onClick func()) ui.Element {
	lk := curLook()
	return ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.Hover(style.Background(lk.RowHover)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(lk.Accent.Primary), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleMutedGhostBtn renders a low-emphasis ghost button for dismissive or
// destructive row actions (e.g. 忽略 / 删除) so they never out-compete the row CTA.
func (s *Shell) consoleMutedGhostBtn(key, label string, danger bool, onClick func()) ui.Element {
	lk := curLook()
	hoverBg := lk.RowHover
	if danger {
		hoverBg = theme.ErrBg
	}
	return ui.Row().Key(key).Style(
		style.Height(26), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
		style.Background(style.Transparent), style.Hover(style.Background(hoverBg)),
		style.Cursor(style.CursorPointer), style.NoShrink(true),
	).Role(ui.RoleButton).Label(label).Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
	}).OnClick(onClick)
}

// consoleToggleSwitch renders a genuine MD3 36x20 toggle switch using curLook().Accent.
func (s *Shell) consoleToggleSwitch(key, label string, on bool, onToggle func()) {
	lk := curLook()
	trackSt := style.Of(
		style.Width(36), style.Height(20), style.Padding(3), style.Radius(999),
		style.Align(style.Center), style.Cursor(style.CursorPointer), style.NoShrink(true),
	)
	thumbSz := float32(12)
	thumbCol := theme.Ink3
	if on {
		trackSt = style.Of(trackSt, style.Background(lk.Accent.Primary), style.Justify(style.End))
		thumbSz = 14
		thumbCol = lk.Accent.OnPrimary
	} else {
		trackSt = style.Of(trackSt, style.Background(theme.SurfaceHighest), style.BorderWidth(1), style.BorderColor(theme.Outline), style.Justify(style.Start))
	}
	ui.Row().Key(key).Style(trackSt).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
		ui.Box().Style(
			style.Width(thumbSz), style.Height(thumbSz), style.Radius(thumbSz/2),
			style.Background(thumbCol),
		)
	}).OnClick(onToggle)
}

func (s *Shell) consolePill(label string, bg, fg style.Color) {
	lk := curLook()
	ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(bg), style.NoShrink(true)).Children(func() {
		ui.Text(label).Style(style.FontSize(lk.Type.Caption), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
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
	lk := curLook()
	return style.Of(
		style.Height(34), style.Padding(0, 12), style.Radius(lk.RField),
		style.Background(lk.Field), style.BorderWidth(0),
		style.FontSize(lk.Type.Body),
	)
}

// ==================== VIEW 1: PROJECTS LIST + SCOPE FILTER ====================

func (s *Shell) consoleProjectsView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	teamOn := s.teamConnected()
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

	projSub := s.tr("按项目类型呈现专属工作区，支持个人、团队共享与严格隔离。", "Project workspaces organized by type for personal, shared, and isolated work.")
	if s.console.xrayMode {
		projSub = s.tr("统一通用项目底座，按开发者预置的业务扩展槽（project.businessPanel）呈现专属工作区。", "Universal project base with developer-owned project.businessPanel extension slots.")
	}
	s.consolePage("c-projects", s.tr("项目", "Projects"),
		projSub,
		func() {
			// Adaptive Scope Filter Segmented Control
			projFilterIDs := []string{"all", "shared", "personal", "isolated"}
			projFilterIdx := 0
			for i, id := range projFilterIDs {
				if filter == id {
					projFilterIdx = i
					break
				}
			}
			s.consoleSegmented("c-proj-filter-bar", []string{
				fmt.Sprintf("%s (%d)", s.tr("全部", "All"), cntAll),
				fmt.Sprintf("%s (%d)", s.tr("团队共享", "Team Shared"), cntShared),
				fmt.Sprintf("%s (%d)", s.tr("个人", "Personal"), cntPersonal),
				fmt.Sprintf("%s (%d)", s.tr("严格隔离", "Isolated"), cntIsolated),
			}, projFilterIdx, func(i int) {
				s.console.projectFilter = projFilterIDs[i]
				s.invalidate()
			})
			s.consolePrimaryBtn("c-new-proj-btn", s.tr("+ 新建项目", "+ New Project"), func() {
				s.console.newProjOpen = !s.console.newProjOpen
				s.invalidate()
			}).Label(s.tr("新建项目", "New Project"))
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
					if teamOn && ve.newProjScope == "shared" {
						s.teamCreateNowToggle()
					}
					// Project Type Selector (fixed at creation; includes developer-installed Module categories)
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
						ui.Text(s.tr("项目类型：", "Type:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						type typeOpt struct{ id, name string }
						opts := make([]typeOpt, 0, len(consoleDomainModules)+4)
						for _, dm := range consoleDomainModules {
							opts = append(opts, typeOpt{dm.ID, dm.Name})
						}
						for _, mc := range s.moduleRegistry().ActiveProjectCategories() {
							opts = append(opts, typeOpt{mc.ID, mc.Label})
						}
						for _, dm := range opts {
							dm := dm
							active := s.console.newProjKind == dm.id
							bg, fg := theme.Paper2, theme.Ink2
							if active {
								bg, fg = accent.Container, accent.OnContainer
							}
							ui.Box().Key("npk-"+dm.id).Style(
								style.Padding(4, 10), style.Radius(8), style.Background(bg),
								style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(dm.name).Children(func() {
								ui.Text(dm.name).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
							}).OnClick(func() {
								s.console.newProjKind = dm.id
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
							if title == "" {
								s.viewsSetNotice(s.tr("请输入项目名称", "Please enter a project title"))
								return
							}
							if s.mem == nil {
								s.viewsSetNotice(s.tr("记忆工作区尚未初始化", "Memory workspace unavailable"))
								return
							}
							// "团队共享" with a server connected is created there, unless
							// the user asked for a local draft.
							meta, onServer, err := s.teamCreateShared(ve.newProjScope, title, s.console.newProjKind, desc)
							if err != nil {
								s.viewsSetNotice(s.tr("创建项目失败：", "Failed to create project: ") + s.teamErrText(err))
								return
							}
							if !onServer {
								id := fmt.Sprintf("proj-%d", time.Now().UnixNano()%1000000)
								meta, err = s.mem.CreateProjectSpace(id, title, s.console.newProjKind, desc)
								if err != nil {
									s.viewsSetNotice(s.tr("创建项目失败：", "Failed to create project: ") + err.Error())
									return
								}
								ve.projectScopes[meta.ID] = ve.newProjScope
								_ = s.bizSetProjectScope(meta.ID, ve.newProjScope)
							}
							s.setStr("console:newproj:name", &s.console.newProjName, "")
							s.setStr("console:newproj:desc", &s.console.newProjDesc, "")
							s.console.newProjOpen = false
							s.console.activeProjectID = meta.ID
							s.console.projectDetailTab = "business"
							ve.projDeleteConfirmID = ""
							s.consoleSwitchView(cViewProjectDetail)
						})
					})
				})
			}

			if filter == "all" || filter == "shared" {
				s.teamJoinableSection()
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

			renderProjectGrid := func(keyPfx string, list []memory.ProjectMeta) {
				tiles := make([]BentoTile, 0, len(list))
				for _, p := range list {
					p := p
					tiles = append(tiles, BentoTile{
						ID:       p.ID,
						PrefCols: 1,
						MinCols:  1,
						RowSpan:  1,
						Render: func(BentoPlacement) {
							lk := curLook()
							dm := ve.projectDomain(p)
							sc := ve.projectScope(p)
							members := s.projectMembersFor(p)
							glyph, badgeLabel, projSeed := s.resolveProjectIdentity(p)
							if sc == "isolated" {
								glyph = "密"
							}

							ui.Column().Key("pcard-"+p.ID).Style(
								style.Width(style.Fill), style.Grow(1), style.MinWidth(0),
								style.Padding(lk.PadTileV, lk.PadTileH), style.Radius(lk.ROuter), style.Gap(10),
								style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder),
								style.Hover(style.Background(lk.RowHover.Over(lk.Tile))), style.Cursor(style.CursorPointer),
							).Role(ui.RoleButton).Label(p.Title).Children(func() {
								// Row 1: Monogram + Scope & Type badges + file count
								ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
									s.consoleMonogramGlyph(glyph, projSeed)
									scBg, scFg := lk.Accent.Container.Over(lk.Tile), lk.Accent.OnContainer
									if sc == "personal" || sc == "isolated" {
										scBg, scFg = theme.SurfaceContainer, theme.Ink2
									}
									s.consolePill(s.scopeLabel(sc), scBg, scFg)
									if sc == "shared" && p.Origin == nil && teamOn {
										s.consolePill(s.tr("未发布", "Not Published"), theme.WaitBg, theme.WaitFg)
									}
									if badgeLabel != "" && (dm.ID != "general" || badgeLabel != dm.Badge) {
										s.consolePill(badgeLabel, theme.SurfaceContainer, theme.Ink2)
									}
									ui.Spacer()
									ui.Text(fmt.Sprintf(s.tr("%d 文件", "%d files"), p.SourceCount)).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.NoShrink(true))
								})

								// Row 2: Dedicated project title
								ui.Text(p.Title).Style(style.FontSize(lk.Type.Title-1), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))

								// Row 3: Concise description (clamped cleanly)
								desc := p.Description
								if strings.TrimSpace(desc) == "" {
									desc = dm.Summary
								}
								ui.Text(consoleExcerpt(desc, 72)).Style(style.FontSize(lk.Type.Meta+0.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))

								ui.Spacer()
								ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(lk.Divider))
								ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Padding(2, 0, 0, 0)).Children(func() {
									ui.Text(s.tr("更新于 ", "Updated ")+p.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
									ui.Spacer()
									s.consoleAvatarStack(members)
								})
							}).OnClick(func() {
								s.console.activeProjectID = p.ID
								s.console.projectDetailTab = "business"
								s.consoleSwitchView(cViewProjectDetail)
							})
						},
					})
				}
				// Adaptive Bento grid: 3 cols on Ultra (>=1024), 2 cols on Medium/Wide (480–1023), 1 col on Compact (<480).
				// NoStretchTrailing + MaxTileWidth keeps every project card equal-width and prevents
				// cards from ballooning endlessly when the outer window widens.
				maxCols := 2
				if bentoTierForWidth(s.currentSurfaceWidth()) == BentoUltra {
					maxCols = 3
				}
				s.renderBentoGrid(keyPfx, BentoSpec{
					Gap:               14,
					MaxCols:           maxCols,
					NoStretchTrailing: true,
					MaxTileWidth:      380,
					Tiles:             tiles,
				})
			}

			// If developer-installed Agent Lite Modules define Project Categories,
			// group and arrange project cards accordingly; otherwise render flat grid.
			if modCats := s.moduleRegistry().ActiveProjectCategories(); len(modCats) > 0 {
				grouped := map[string][]memory.ProjectMeta{}
				var ungrouped []memory.ProjectMeta
				catIDs := map[string]bool{}
				for _, mc := range modCats {
					catIDs[mc.ID] = true
				}
				for _, p := range projects {
					if catIDs[p.Kind] {
						grouped[p.Kind] = append(grouped[p.Kind], p)
					} else {
						ungrouped = append(ungrouped, p)
					}
				}
				for i, mc := range modCats {
					grp := grouped[mc.ID]
					if len(grp) == 0 {
						continue
					}
					ui.Row().Key(fmt.Sprintf("pcat-hd-%d-%s", i, mc.ID)).Style(style.Align(style.Center), style.Gap(6), style.Padding(6, 2, 0, 2)).Children(func() {
						lk := curLook()
						ui.Text(mc.Label).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(fmt.Sprint(len(grp))).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(theme.Ink3))
						if mc.Description != "" {
							ui.Text(mc.Description).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3), style.Padding(0, 0, 0, 4))
						}
					})
					renderProjectGrid(fmt.Sprintf("prow-%d-%s", i, mc.ID), grp)
				}
				if len(ungrouped) > 0 {
					ui.Text(s.tr("其他项目", "Other Projects")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Padding(6, 2, 0, 2))
					renderProjectGrid("prow-other", ungrouped)
				}
			} else {
				renderProjectGrid("prow", projects)
			}
		},
	)
}

// ==================== VIEW 2: PROJECT DETAIL ====================

func (s *Shell) consoleProjectDetailView() {
	s.consoleProjectDetailFor(s.console.activeProjectID)
}

func (s *Shell) consoleProjectDetailFor(projectID string) {
	s.consoleProjectDetailIn(projectID, s.moduleSurfaceContext(HostBoard, nil))
}

func (s *Shell) consoleProjectDetailIn(projectID string, rc moduleRenderCtx) {
	ve := viewsExt(s)
	var p memory.ProjectMeta
	if s.mem != nil && projectID != "" {
		if m, err := s.mem.GetProject(projectID); err == nil {
			p = m
		}
	}
	if p.ID == "" {
		if s.currentSurfaceHost() == HostFloatingCard {
			fine(s.tr("该项目不存在或已归档。", "Project not found or archived."))
			return
		}
		s.consoleSwitchView(cViewProjects)
		return
	}
	dm := ve.projectDomain(p)
	sc := ve.projectScope(p)
	members := s.projectMembersFor(p)
	isTeam := s.isTeamProject(p.ID)
	projGlyph, projLabel, projSeed := s.resolveProjectIdentity(p)
	if sc == "isolated" {
		projGlyph = "密"
	}

	openProjectChat := func() {
		s.startSideChat(p.Title, p.ID)
		s.consoleSwitchView(cViewChat)
	}

	projSub := s.scopeLabel(sc)
	if projLabel != "" && (dm.ID != "general" || projLabel != dm.Badge) {
		projSub = fmt.Sprintf("%s · %s", s.scopeLabel(sc), projLabel)
	}
	s.consolePage("c-proj-detail", p.Title,
		projSub,
		func() {
			s.consoleQuietBtn("pd-back-proj", s.tr("← 返回项目列表", "← Projects"), func() {
				ve.projDeleteConfirmID = ""
				s.consoleSwitchView(cViewProjects)
			})
			s.consoleQuietBtn("pd-delete", s.tr("删除 / 归档", "Delete / Archive"), func() {
				if ve.projDeleteConfirmID == p.ID {
					ve.projDeleteConfirmID = ""
				} else {
					ve.projDeleteConfirmID = p.ID
				}
				s.invalidate()
			})
			s.consoleQuietBtn("pd-chat", s.tr("进入项目对话", "Project Chat"), openProjectChat)
			s.consolePrimaryBtn("pd-wb", s.tr("在工作台打开", "Open in Workbench"), func() {
				// Anchored to the project before the backend starts; falls back to
				// a plain workbench with the project mounted when that is not possible.
				s.StartWorkbenchSessionForProject(p.Title, p.ID)
			})
		},
		func() {
			// Inline Delete / Archive Project confirmation bar
			if ve.projDeleteConfirmID == p.ID {
				s.consoleCard("pd-del-confirm", func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
							ui.Text(fmt.Sprintf(s.tr("管理项目「%s」", "Manage project %q"), p.Title)).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
							ui.Text(s.tr("「归档」会保留资料但移出活跃列表；「永久删除」会彻底清除项目资料、业务台账并从关联会话卸载。", "Archive hides the project while keeping files; Permanent Delete purges project files, business records, and detaches it from sessions.")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
						})
						s.consoleQuietBtn("pd-del-cancel", s.tr("取消", "Cancel"), func() {
							ve.projDeleteConfirmID = ""
							s.invalidate()
						})
						s.consoleTintedBtn("pd-archive-ok", s.tr("归档项目", "Archive"), func() {
							if s.mem == nil {
								return
							}
							if err := s.mem.ArchiveProjectSpace(p.ID); err != nil {
								s.viewsSetNotice(s.tr("归档失败：", "Archive failed: ") + s.teamErrText(err))
								return
							}
							s.UnmountProjectFromAllSessions(p.ID)
							ve.projDeleteConfirmID = ""
							s.console.activeProjectID = ""
							s.consoleSwitchView(cViewProjects)
							s.viewsSetNotice(s.tr("已归档项目：", "Archived project: ") + p.Title)
						})
						ui.Row().Key("pd-del-ok").Style(
							style.Height(30), style.Padding(0, 14), style.Radius(999), style.Align(style.Center),
							style.Background(theme.ErrBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
						).Role(ui.RoleButton).Label(s.tr("确认永久删除", "Confirm Delete")).Children(func() {
							ui.Text(s.tr("确认永久删除", "Confirm Delete")).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
						}).OnClick(func() {
							if s.mem == nil {
								return
							}
							if _, err := s.mem.PurgeProject(p.ID, s.sessDB); err != nil {
								s.viewsSetNotice(s.tr("删除失败：", "Delete failed: ") + s.teamErrText(err))
								return
							}
							s.UnmountProjectFromAllSessions(p.ID)
							_ = s.bizDeleteProject(p.ID)
							delete(ve.projectScopes, p.ID)
							delete(ve.projectDomainOverride, p.ID)
							delete(ve.projectMembers, p.ID)
							ve.projDeleteConfirmID = ""
							s.console.activeProjectID = ""
							s.consoleSwitchView(cViewProjects)
							s.viewsSetNotice(s.tr("已永久删除项目：", "Deleted project: ") + p.Title)
						})
					})
				})
			}

			// Project Meta Strip: Scope Badge + Type Badge + Member Stack + Invite
			// (Project type is fixed at creation — no post-hoc business slot switching.)
			s.consoleCard("pd-meta-strip", func() {
				lk := curLook()
				ui.Row().Style(style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
					s.consoleMonogramGlyph(projGlyph, projSeed)
					scBg, scFg := lk.Accent.Container.Over(lk.Tile), lk.Accent.OnContainer
					if sc == "isolated" {
						scBg, scFg = theme.WaitBg, theme.WaitFg
					} else if sc == "personal" {
						scBg, scFg = theme.SurfaceContainer, theme.Ink2
					}
					s.consolePill(s.scopeLabel(sc), scBg, scFg)
					if projLabel != "" && (dm.ID != "general" || projLabel != dm.Badge) {
						s.consolePill(projLabel, theme.SurfaceContainer, theme.Ink2)
					}
					s.consoleAvatarStack(members)
					s.teamMetaControls(p, sc)
					ui.Spacer()
					s.consoleQuietBtn("pd-invite-btn", s.tr("+ 邀请成员", "+ Invite"), func() {
						if isTeam {
							// Members of a Team Project are the server's users:
							// the owner picks them in the member manager.
							tp := teamProj(s)
							if inf, ok := s.teamProjectInfo(p.ID); !ok || !inf.MyRole.CanManage() {
								s.viewsSetNotice(s.tr("仅项目所有者可以管理成员", "Only an owner can manage members"))
								return
							}
							if tp.membersOpen == p.ID {
								tp.membersOpen = ""
							} else {
								tp.membersOpen = p.ID
							}
							s.invalidate()
							return
						}
						ve.inviteOpen = !ve.inviteOpen
						s.invalidate()
					})
				})
				s.teamMemberManager(p)
				if ve.inviteOpen && !isTeam {
					addMember := func() {
						name := strings.TrimSpace(s.strSig("console:proj:invite", &ve.inviteDraft).Peek())
						if name == "" {
							return
						}
						cur := append([]string(nil), ve.membersFor(p)...)
						if !slices.Contains(cur, name) {
							cur = append(cur, name)
							ve.projectMembers[p.ID] = cur
							_ = s.bizSetProjectMembers(p.ID, cur)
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

			// Inline 4-Tab Segmented Control (tight-wrapped, not full-width)
			pdTabIDs := []string{"business", "collab", "files", "rules"}
			pdTabIdx := 0
			for i, id := range pdTabIDs {
				if s.console.projectDetailTab == id {
					pdTabIdx = i
					break
				}
			}
			ui.Row().Style(style.AlignSelf(style.Start)).Children(func() {
				s.consoleSegmented("pd-tabs", []string{
					s.tr("概览", "Overview"),
					s.tr("会话", "Threads"),
					s.tr("文件", "Files"),
					s.tr("规则", "Rules"),
				}, pdTabIdx, func(i int) {
					s.console.projectDetailTab = pdTabIDs[i]
					s.invalidate()
				})
			})

			switch s.console.projectDetailTab {
			case "collab":
				s.consoleProjectCollabTab(p, openProjectChat)
			case "files":
				s.consoleProjectFilesTab(p)
			case "rules":
				s.consoleProjectRulesTab(p)
			default:
				s.consoleRenderBusinessSlot(p, dm, rc)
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
		if r.Project == p.ID || r.AnchorProject == p.ID || slices.Contains(r.MountedProjects, p.ID) {
			linked = append(linked, r)
		}
	}
	collab, isTeam := s.collabFor(p.ID)
	cu := &teamProj(s).cu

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
			// The author of a note in a Team Project is stamped by the
			// server from the signed-in user (@handle); "我" is what a local
			// project records.
			err := s.mem.AppendProjectNote(p.ID, "我", "console", txt)
			if note, ok := s.proposedNotice(err); ok {
				s.setStr("console:proj:note", &ve.projNoteDraft, "")
				s.collabStale(p.ID)
				s.viewsSetNotice(note)
				return
			}
			if err != nil {
				s.viewsSetNotice(s.tr("记录失败：", "Could not add the note: ") + s.teamErrText(err))
				return
			}
			s.setStr("console:proj:note", &ve.projNoteDraft, "")
			s.viewsSetNotice(s.tr("已记录协作进展至项目轨迹", "Appended note to project timeline"))
		}
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("console:proj:note", &ve.projNoteDraft, nil).
				Placeholder(s.tr("记录一条阶段结论或交接备注，回车写入…", "Log a collaboration note…")).
				OnSubmit(appendNote).Key("pd-note-in").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleQuietBtn("pd-note-add", s.tr("记录进展", "Add Note"), appendNote)
		})
		if notesText == "" || strings.HasSuffix(notesText, "has no timeline notes yet.") {
			notesText = s.tr("暂无项目协作轨迹记录。", "No timeline notes yet.")
		}
		ui.Box().Style(style.Padding(12, 14), style.Radius(12), style.Background(theme.Paper2)).Children(func() {
			ui.Text(notesText).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.6), style.TextColor(theme.Ink2))
		})
		if isTeam {
			s.collabWriteMode(p)
		}
	})

	if isTeam {
		s.collabProposalsCard(p, collab)
	}

	s.consoleCard("pd-collab-sess", func() {
		heading := fmt.Sprintf(s.tr("已关联对话与工作台会话（%d）", "Linked Sessions (%d)"), len(linked))
		if isTeam {
			heading = fmt.Sprintf(s.tr("我的私有会话（%d）", "My Private Threads (%d)"), len(linked))
		}
		ui.Text(heading).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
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
			sessionRow := func() {
				fill := style.Of()
				if isTeam { // beside the share button; alone it fills the column already
					fill = style.Of(style.Grow(1), style.MinWidth(0))
				}
				ui.Row().Key("pdls-"+r.ID).Style(fill,
					style.Padding(9, 12), style.Radius(10), style.Gap(10), style.Align(style.Center),
					style.Background(theme.Paper2), style.Hover(style.Background(theme.Paper3)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(r.Title).Children(func() {
					s.consolePill(kindLbl, accent.Container, accent.OnContainer)
					if isTeam {
						badge := s.sessionBadge(&r)
						if badge == "" {
							badge = s.tr("仅本机", "Local Only")
						}
						s.consolePill(badge, theme.SurfaceContainer, theme.Ink2)
					}
					ui.Text(r.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
					ui.Text(r.UpdatedAt.Format("01-02 15:04")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					ui.Text(s.tr("进入 →", "Open →")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary))
				}).OnClick(func() {
					s.switchSession(r.ID)
					s.consoleSwitchView(cViewChat)
				})
			}
			if !isTeam {
				sessionRow()
				continue
			}
			ui.Row().Key("pdlr-"+r.ID).Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
				sessionRow()
				if r.MsgCount > 0 {
					s.consoleQuietBtn("pd-share-"+r.ID, s.tr("分享快照", "Share Snapshot"), func() { s.openShareForm(r, p.ID) }).
						Label(s.tr("分享快照 ", "Share Snapshot ") + r.Title)
				}
			})
			if cu.shareSession == r.ID {
				s.collabShareForm(p)
			}
		}
	})

	if isTeam {
		s.collabSnapshotsCard(p, collab)
	}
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
	// What a new project thread carries in its frozen context (24K-token budget).
	budget := s.projectFilesBudget(p, sources)
	s.collabArtifactsCard(p)

	s.consoleCard("pd-files", func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("项目文件（%d）", "Project Files (%d)"), len(names))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			s.consolePrimaryBtn("pd-addsrc-btn", s.tr("+ 添加源文件", "+ Add Source"), func() {
				ve.projAddSrcOpen = !ve.projAddSrcOpen
				s.invalidate()
			})
		})
		if budget.OK {
			zh, en := filesBudgetText(budget)
			ui.Text(s.tr(zh, en)).Key("pd-files-budget").Style(style.FontSize(12), style.TextColor(theme.Ink3))
		}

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
						_, err := s.mem.AddProjectSource(p.ID, fn, []byte(body))
						note, proposed := s.proposedNotice(err)
						if err != nil && !proposed {
							s.viewsSetNotice(s.teamErrText(err))
							return
						}
						s.setStr("console:proj:srcname", &ve.projSrcName, "")
						s.setStr("console:proj:srcbody", &ve.projSrcBody, "")
						ve.projAddSrcOpen = false
						if proposed {
							s.collabStale(p.ID)
							s.viewsSetNotice(note)
							return
						}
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
					if budget.InContext["sources/"+name] {
						ui.Box().Style(style.Width(8))
						statusPill(s.tr("在上下文中", "In context"), theme.Elevated, accent.Primary)
					}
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
					body = truncateRunes(body, 2000, "\n…")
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
					_, err := s.mem.SetProjectRules(p.ID, draft)
					if note, ok := s.proposedNotice(err); ok {
						ve.projRulesEditing = false
						s.collabStale(p.ID)
						s.viewsSetNotice(note)
						return
					}
					if err != nil {
						s.viewsSetNotice(s.teamErrText(err))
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
				display = s.tr("尚未配置专属项目规则；默认遵循全局记忆策略与项目隔离规则。", "No custom project rules configured yet.")
			}
			ui.Box().Style(style.Padding(12), style.Radius(10), style.Background(theme.Paper2)).Children(func() {
				ui.Text(display).Style(style.Font(mono), style.FontSize(12), style.LineHeight(1.6), style.TextColor(theme.Ink2))
			})
		}
	})
}

// ==================== VIEW 3: RICH DOMAIN-SPECIFIC BUSINESS PANELS ====================

func (s *Shell) consoleRenderBusinessSlot(p memory.ProjectMeta, dm consoleDomainModule, rc moduleRenderCtx) {
	ve := viewsExt(s)

	// A Team Project shows its shared todos.json; a local project shows the
	// personal todos tagged with it.
	projTodos := s.projectTodos(p)
	openTodos, doneTodos := 0, 0
	for _, td := range projTodos {
		if td.Done {
			doneTodos++
		} else {
			openTodos++
		}
	}

	addProjectTodo := func(title string) {
		if strings.TrimSpace(title) == "" {
			return
		}
		s.projectTodoAdd(p, title)
		s.setStr("console:proj:todo", &ve.projTodoDraft, "")
		s.invalidate()
	}

	// Project Overview / Module Panel (zero developer-slot jargon unless X-Ray mode is enabled)
	s.consoleCard("pd-biz-slot", func() {
		if s.isConsoleXray() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(dm.Name).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink2))
				ui.Spacer()
				ui.Box().Style(style.Padding(2, 8), style.Radius(6), style.Background(theme.Paper2)).Children(func() {
					ui.Text("project.businessPanel:"+dm.ID).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
				})
			})
		}

		// If a developer-installed Agent Lite Module handles this project's kind or category, delegate to it cleanly.
		if mod, ok := s.moduleRegistry().Lookup(p.Kind); ok && mod.RenderProjectPanel != nil {
			mod.RenderProjectPanel(s, p)
			return
		}
		for _, m := range s.moduleRegistry().All() {
			if !m.Enabled || m.RenderProjectPanel == nil {
				continue
			}
			for _, cat := range m.Categories {
				if cat.ID == p.Kind {
					m.RenderProjectPanel(s, p)
					return
				}
			}
		}

		if mod, panel, ok := s.moduleRegistry().ResolveProjectPanel(p.Kind); ok {
			s.renderExternalProjectPanel(rc, mod, panel, p.ID)
			return
		}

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
	})
}

func (s *Shell) consoleKPITile(k, lbl, val, meta string) {
	lk := curLook()
	ui.Column().Key(k).Style(
		style.Grow(1), style.MinWidth(0), style.Padding(12, 14), style.Radius(lk.RInner),
		style.Background(lk.Tile), style.BorderWidth(lk.TileBorderW), style.BorderColor(lk.TileBorder), style.Gap(3),
	).Children(func() {
		ui.Text(lbl).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3), style.SingleLine(true))
		ui.Text(val).Style(style.Font(theme.Display), style.FontSize(lk.Type.Title+4), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
		ui.Text(meta).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
	})
}

func (s *Shell) consoleBizGeneral(p memory.ProjectMeta, projTodos []apps.Todo, openTodos, doneTodos int, addProjectTodo func(string)) {
	lk := curLook()
	ve := viewsExt(s)
	members := s.projectMembersFor(p)

	// Clean Project Summary (from OVERVIEW.md when available)
	overview := ""
	if s.mem != nil {
		if raw, err := os.ReadFile(filepath.Join(s.mem.Root(), "projects", p.ID, "OVERVIEW.md")); err == nil {
			overview = strings.TrimSpace(string(raw))
		}
	}

	// Interactive Project Checklist backed by s.data.Todos
	submitItem := func() {
		addProjectTodo(s.strSig("console:proj:todo", &ve.projTodoDraft).Peek())
	}

	s.consoleMetrics("gen-metrics-"+p.ID, []metricItem{
		{
			Label: s.tr("挂载资料", "Source Files"),
			Value: fmt.Sprint(p.SourceCount),
			Meta:  s.tr("点击查看文件", "View files"),
			OnClick: func() {
				s.console.projectDetailTab = "files"
				s.invalidate()
			},
		},
		{
			Label: s.tr("待办完成", "Todos Done"),
			Value: fmt.Sprintf("%d/%d", doneTodos, len(projTodos)),
			Meta:  fmt.Sprintf(s.tr("待完成 %d 项", "%d open"), openTodos),
		},
		{
			Label: s.tr("待推进项", "Open Items"),
			Value: fmt.Sprint(openTodos),
			Meta:  s.scopeLabel(ve.projectScope(p)),
		},
		{
			Label: s.tr("协作人数", "Members"),
			Value: fmt.Sprint(len(members)),
			Meta:  s.tr("更新于 ", "Updated ") + p.UpdatedAt.Format("01-02"),
		},
	})

	var tiles []BentoTile
	if overview != "" {
		tiles = append(tiles, BentoTile{
			ID: "overview",
			Render: func(BentoPlacement) {
				s.consoleCard("gen-overview", func() {
					ui.Text(s.tr("项目概览", "Project Overview")).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(truncateRunes(overview, 600, "…")).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.55), style.TextColor(theme.Ink2))
				})
			},
		})
	}

	tiles = append(tiles, BentoTile{
		ID: "checklist",
		Render: func(BentoPlacement) {
			s.consoleCard("gen-checklist", func() {
				s.consoleSectionHeader(
					fmt.Sprintf(s.tr("项目待办（%d/%d）", "Project Todos (%d/%d)"), doneTodos, len(projTodos)),
					-1,
					func() {
						if openTodos > 0 {
							ui.Text(fmt.Sprintf(s.tr("待完成 %d 项", "%d open"), openTodos)).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
						}
					},
				)
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					s.bindInput("console:proj:todo", &ve.projTodoDraft, nil).
						Placeholder(s.tr("+ 添加一条项目待办，回车保存…", "+ Add project todo…")).
						OnSubmit(submitItem).Key("gen-td-in").Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
					s.consolePrimaryBtn("gen-td-add", s.tr("添加", "Add"), submitItem)
				})
				if len(projTodos) == 0 {
					ui.Text(s.tr("暂无待办项，可在上方快速添加。", "No todos yet.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
				} else {
					s.consoleList("gen-td-list", len(projTodos), func(i int) {
						td := projTodos[i]
						s.consoleRow("gtd-"+td.ID, func() {
							s.projectTodoSet(p, td, td.Progress, !td.Done)
						}, func() {
							chkBg := style.Transparent
							chkBd := theme.Outline
							if td.Done {
								chkBg = lk.Accent.Primary
								chkBd = lk.Accent.Primary
							}
							ui.Box().Style(style.Width(16), style.Height(16), style.Radius(5), style.Background(chkBg), style.BorderWidth(1), style.BorderColor(chkBd), style.NoShrink(true)).Children(func() {
								if td.Done {
									ui.Icon(iconCheck).Style(style.FontSize(10), style.TextColor(lk.Accent.OnPrimary), style.Margin(style.AutoMargin))
								}
							})
							fg := theme.Ink
							if td.Done {
								fg = theme.Ink3
							}
							ui.Text(td.Title).Style(style.FontSize(lk.Type.Body), style.TextColor(fg), style.Grow(1))
						}).Role(ui.RoleButton).Label(td.Title)
					})
				}
			})
		},
	})

	var areas map[BentoTier][]string
	if overview != "" {
		areas = map[BentoTier][]string{
			BentoUltra:   {"overview overview checklist checklist"},
			BentoWide:    {"overview checklist checklist"},
			BentoMedium:  {"overview overview", "checklist checklist"},
			BentoCompact: {"overview", "checklist"},
		}
	} else {
		areas = map[BentoTier][]string{
			BentoUltra:   {"checklist checklist checklist checklist"},
			BentoWide:    {"checklist checklist checklist"},
			BentoMedium:  {"checklist checklist"},
			BentoCompact: {"checklist"},
		}
	}

	s.renderBentoGrid("pd-gen-bento-"+p.ID, BentoSpec{
		Gap:   12,
		Areas: areas,
		Tiles: tiles,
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

	allEntries := s.listWorkspaceRootFiles(200)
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
					ext = truncateRunes(ext, 5, "")
					ui.Box().Style(style.MinWidth(40), style.Height(30), style.Padding(0, 6), style.Radius(8), style.Background(theme.Paper2), style.NoShrink(true)).Children(func() {
						ui.Text(ext).Style(style.Font(mono), style.FontSize(9.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
					})
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
							ui.Text(ef.rel).Style(style.Font(mono), style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
							if promoted {
								s.consolePill(s.tr("来自成果库", "Promoted"), theme.OkBg, theme.OkFg)
							}
						})
						meta := fmt.Sprintf("%s · %s", ef.sizeStr, ef.mod.Format("01-02 15:04"))
						if note != "" {
							meta = oneLine(note, 64) + " · " + meta
						}
						ui.Text(meta).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					s.consoleTintedBtn("fs-cite-"+ef.rel, s.tr("在对话中引用", "Cite in Chat"), func() {
						s.switchSession(mainSessionID)
						cur := strings.TrimSpace(s.consoleDraftFor(mainSessionID))
						if live := strings.TrimSpace(s.strSig("console:input", &s.console.inputDraft).Peek()); s.console.draftSessID == mainSessionID && live != "" {
							cur = live
						}
						ref := "@" + normRel + " "
						if cur != "" {
							ref = cur + " " + ref
						}
						s.setConsoleDraftFor(mainSessionID, ref)
						s.consoleSwitchView(cViewChat)
					})
					s.consoleGhostBtn("fs-open-"+ef.rel, s.tr("预览", "Preview"), func() {
						s.console.selectedFilePath = ef.abs
						raw, _ := os.ReadFile(ef.abs)
						txt := truncateRunes(string(raw), 1600, "\n…")
						s.console.filePreviewBody = txt
						s.invalidate()
					})
				})
			}
		})
	}

	s.consolePage("c-files", s.tr("文件", "Files"),
		s.tr("团队公共资料与个人云盘管理，按已启用的业务目录提供上传与调用指引。", "Team and personal file management with built-in domain guides."),
		func() {
			// Team / Personal segmented switcher
			fsIdx := 0
			if s.console.fileSpaceScope == "personal" {
				fsIdx = 1
			}
			s.consoleSegmented("fs-scope-seg", []string{
				s.tr("团队空间", "Team Space"),
				s.tr("个人空间", "Personal"),
			}, fsIdx, func(i int) {
				if i == 0 {
					s.console.fileSpaceScope = "team"
				} else {
					s.console.fileSpaceScope = "personal"
				}
				s.console.selectedFilePath = ""
				s.invalidate()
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
						ia := iaExt(s)
						ia.highlightSettingID = ""
						ia.lastBreadcrumbItem = ""
						ia.settingsQuery = ""
						s.setStr("console:set:query", &ia.settingsQuery, "")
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
							ui.Text(s.tr("实时映射团队工作区资料，支持语义检索与引用；Agent 产出的交付件请前往顶部「⌄ → 成果库」。", "Live team workspace files indexed for retrieval; deliverables live in ⌄ → Artifacts.")).Style(style.FontSize(12.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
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
			// 4 Filter Tabs
			ibxIDs := []string{"all", "approval", "a2a", "triage"}
			ibxIdx := 0
			for i, id := range ibxIDs {
				if ve.inboxFilter == id {
					ibxIdx = i
					break
				}
			}
			s.consoleSegmented("ibx-filter-seg", []string{
				fmt.Sprintf("%s (%d)", s.tr("全部", "All"), cntAll),
				fmt.Sprintf("%s (%d)", s.tr("待确认动作", "Approvals"), cntApproval),
				fmt.Sprintf("%s (%d)", s.tr("跨人协作", "A2A"), cntA2A),
				fmt.Sprintf("%s (%d)", s.tr("待归档", "Triage"), cntTriage),
			}, ibxIdx, func(i int) {
				ve.inboxFilter = ibxIDs[i]
				s.invalidate()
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
									if strings.HasPrefix(it.ExternalID, "feishu:") {
										s.setStr("console:ibx:reply", &ve.inboxReplyDraft, "")
										ve.inboxReplyID = ""
										ve.inboxExpandedID = it.ID
										if s.feishuBridge != nil {
											chatID, replyBody := strings.TrimSpace(it.ThreadID), body
											s.viewsSetNotice(s.tr("正在发送回复至飞书…", "Sending reply to Feishu…"))
											go func() {
												ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
												defer cancel()
												err := s.feishuBridge.SendText(ctx, "chat_id", chatID, replyBody)
												s.onMain(func() {
													if err != nil {
														s.viewsSetNotice(s.tr("飞书回复发送失败：", "Feishu reply failed: ") + err.Error())
													} else {
														s.viewsSetNotice(s.tr("已发送回复至飞书会话", "Reply sent to Feishu chat"))
													}
												})
											}()
										} else {
											s.viewsSetNotice(s.tr("飞书渠道未连接，回复已记录在本地", "Feishu bridge unavailable; reply saved locally"))
										}
										return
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
	ve := viewsExt(s)
	if ve.ideasTab == "" {
		ve.ideasTab = "active"
	}
	var allIdeas []apps.Idea
	if s.data != nil && s.data.Ideas != nil {
		allIdeas = s.data.Ideas.List("")
	}
	var activeIdeas, dismissedIdeas []apps.Idea
	for _, it := range allIdeas {
		if it.Status == apps.IdeaDismissed {
			dismissedIdeas = append(dismissedIdeas, it)
		} else {
			activeIdeas = append(activeIdeas, it)
		}
	}
	shown := activeIdeas
	if ve.ideasTab == "dismissed" {
		shown = dismissedIdeas
	}

	s.consolePage("c-ideas", s.tr("点子", "Ideas"),
		s.tr("Agent 后台主动扫描工作区生成的行动建议；已忽略的条目收纳在「已忽略」中，可随时彻底删除。", "Proactive workspace ideas; dismissed items are tucked away and can be permanently deleted."),
		func() {
			ideasIdx := 0
			if ve.ideasTab == "dismissed" {
				ideasIdx = 1
			}
			s.consoleSegmented("ideas-tabs", []string{
				fmt.Sprintf("%s (%d)", s.tr("待处理", "Active"), len(activeIdeas)),
				fmt.Sprintf("%s (%d)", s.tr("已忽略", "Dismissed"), len(dismissedIdeas)),
			}, ideasIdx, func(i int) {
				if i == 0 {
					ve.ideasTab = "active"
				} else {
					ve.ideasTab = "dismissed"
				}
				s.invalidate()
			})
		},
		func() {
			lk := curLook()
			if len(shown) == 0 {
				s.consoleCard("c-ideas-empty", func() {
					msg := s.tr("暂无新点子建议", "No active ideas right now")
					if ve.ideasTab == "dismissed" {
						msg = s.tr("暂无已忽略的点子", "No dismissed ideas")
					}
					ui.Text(msg).Style(style.FontSize(lk.Type.Body), style.TextColor(theme.Ink3))
				})
				return
			}
			s.consoleCard("c-ideas-card", func() {
				s.consoleList("c-ideas-list", len(shown), func(i int) {
					id := shown[i]
					stLbl, stBg, stFg := s.tr("待采纳", "Active"), lk.TonalBg, lk.TonalFg
					switch id.Status {
					case apps.IdeaConverted:
						stLbl, stBg, stFg = s.tr("已转待办", "Converted"), theme.OkBg, theme.OkFg
					case apps.IdeaActed:
						stLbl, stBg, stFg = s.tr("已执行", "Acted"), theme.OkBg, theme.OkFg
					case apps.IdeaDismissed:
						stLbl, stBg, stFg = s.tr("已忽略", "Dismissed"), lk.TonalBg, theme.Ink3
					}
					s.consoleRow("cid-"+id.ID, nil, func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
								ui.Text(id.Title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
								s.consolePill(stLbl, stBg, stFg)
								if id.ProjectID != "" {
									s.consolePill("#"+id.ProjectID, lk.TonalBg, theme.Ink3)
								}
							})
							if id.Rationale != "" {
								ui.Text(id.Rationale).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink2))
							}
							if id.Source != "" {
								ui.Text(s.tr("来源依据：", "Source: ")+id.Source).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
							}
						})

						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
							if id.Status == apps.IdeaDismissed {
								s.consoleTintedBtn("idea-restore-"+id.ID, s.tr("恢复", "Restore"), func() {
									if s.data != nil && s.data.Ideas != nil {
										_, _ = s.data.Ideas.SetStatus(id.ID, apps.IdeaActive)
									}
									s.viewsSetNotice(s.tr("已恢复点子：", "Restored idea: ") + id.Title)
								})
								ui.Row().Key("idea-del-"+id.ID).Style(
									style.Height(30), style.Padding(0, 12), style.Radius(999), style.Align(style.Center),
									style.Background(theme.ErrBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(s.tr("删除", "Delete")).Children(func() {
									ui.Text(s.tr("删除", "Delete")).Style(style.FontSize(lk.Type.Meta), style.FontWeight(600), style.TextColor(theme.ErrFg), style.SingleLine(true))
								}).OnClick(func() {
									if s.data != nil && s.data.Ideas != nil {
										_ = s.data.Ideas.Delete(id.ID)
									}
									s.viewsSetNotice(s.tr("已彻底删除点子：", "Permanently deleted: ") + id.Title)
								})
								return
							}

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
								s.consoleMutedGhostBtn("idea-dis-"+id.ID, s.tr("忽略", "Dismiss"), false, func() {
									if s.data != nil && s.data.Ideas != nil {
										_, _ = s.data.Ideas.SetStatus(id.ID, apps.IdeaDismissed)
									}
									s.viewsSetNotice(s.tr("已移入「已忽略」（7 天内不再重复提示）", "Moved to Dismissed"))
								})
							}
							s.consoleTintedBtn("idea-run-"+id.ID, s.tr("交给 Agent 执行", "Run Idea"), func() {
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
			})
			_ = accent
		},
	)
}

// parseOnceTaskSpec parses a user-provided one-shot schedule spec such as
// "+15m", "30m", "2026-12-20 14:30", "15:30", "明天 9点", or "10分钟后",
// falling back to now+1h only when empty or unparseable.
func parseOnceTaskSpec(spec string, now time.Time) time.Time {
	s := strings.TrimSpace(spec)
	if s == "" {
		return now.Add(time.Hour)
	}
	// 1. Duration offset: "+15m", "30m", "+2h30m", "45s"
	durStr := strings.TrimSpace(strings.TrimPrefix(s, "+"))
	if dur, err := time.ParseDuration(durStr); err == nil && dur > 0 {
		return now.Add(dur)
	}
	// 2. Explicit timestamp formats
	for _, layout := range []string{
		time.RFC3339,
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02 15:04",
	} {
		if t, err := time.ParseInLocation(layout, s, now.Location()); err == nil {
			return t
		}
	}
	// 3. Natural-language date/time via apps.ParseDate ("15:30", "明天 9点", "in 20m", "10分钟后")
	if pd, ok := apps.ParseDate(s, now); ok && !pd.At.IsZero() {
		at := pd.At
		if !pd.HasTime {
			// Default date-only specs to 09:00 local time.
			at = time.Date(at.Year(), at.Month(), at.Day(), 9, 0, 0, 0, now.Location())
		}
		if at.Before(now) && pd.HasTime && at.Year() == now.Year() && at.Month() == now.Month() && at.Day() == now.Day() {
			at = at.AddDate(0, 0, 1)
		}
		return at
	}
	return now.Add(time.Hour)
}

func (s *Shell) consoleTasksView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	var scheds []apps.ScheduledTask
	if s.data != nil && s.data.Schedules != nil {
		scheds = s.data.Schedules.List(true)
	}

	s.consolePage("c-tasks", s.tr("后台任务", "Background Tasks"),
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
						specPh := s.tr("Cron（如 0 9 * * 1-5）或间隔（如 30m）", "Cron or interval")
						if ve.taskKind == "once" {
							specPh = s.tr("如 +30m / 15:30 / 明天 9点 / 2026-12-20 10:00", "+30m, 15:30, tomorrow 9am, or YYYY-MM-DD HH:MM")
						}
						s.bindInput("console:task:spec", &ve.taskSpec, nil).
							Placeholder(specPh).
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
								at := parseOnceTaskSpec(spec, s.data.Now())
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
								if _, err := s.triggerAutomationNow(sc.ID); err == nil {
									s.viewsSetNotice(s.tr("已立即触发任务：", "Triggered now: ") + sc.Title)
								} else {
									s.viewsSetNotice(err.Error())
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
	if ve.calViewMode == "" {
		ve.calViewMode = "grid"
	}
	if ve.calMonth.IsZero() {
		ve.calMonth = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	}
	if ve.calSelectedDay == "" {
		ve.calSelectedDay = now.Format("2006-01-02")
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
			// View mode toggle: Calendar Grid / List / By Day
			calModes := []string{"grid", "list", "day"}
			calIdx := 0
			for i, m := range calModes {
				if ve.calViewMode == m {
					calIdx = i
					break
				}
			}
			s.consoleSegmented("cal-vm-seg", []string{
				s.tr("日历视图", "Calendar"),
				s.tr("列表视图", "List"),
				s.tr("按日分组", "By Day"),
			}, calIdx, func(i int) {
				ve.calViewMode = calModes[i]
				s.invalidate()
			})
			s.consolePrimaryBtn("cal-new-btn", s.tr("+ 新建日程", "+ New Event"), func() {
				ve.calAddOpen = !ve.calAddOpen
				s.invalidate()
			})
		},
		func() {
			// Adaptive Calendar Summary Metrics
			todayStr := now.Format("2006-01-02")
			monthPrefix := ve.calMonth.Format("2006-01")
			todayCnt, monthCnt, meetingCnt, milestoneCnt := 0, 0, 0, 0
			for _, ev := range events {
				dk := ev.StartAt.Format("2006-01-02")
				if dk == todayStr {
					todayCnt++
				}
				if strings.HasPrefix(dk, monthPrefix) {
					monthCnt++
				}
				switch strings.ToLower(ev.Category) {
				case "meeting":
					meetingCnt++
				case "milestone", "deadline":
					milestoneCnt++
				}
			}
			s.consoleMetrics("cal-summary-metrics", []metricItem{
				{
					Label:  s.tr("今日日程", "Today"),
					Value:  fmt.Sprint(todayCnt),
					Meta:   now.Format("01-02 Mon"),
					Active: ve.calSelectedDay == todayStr,
					OnClick: func() {
						ve.calMonth = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
						ve.calSelectedDay = todayStr
						s.invalidate()
					},
				},
				{
					Label: s.tr("本月日程", "This Month"),
					Value: fmt.Sprint(monthCnt),
					Meta:  ve.calMonth.Format("2006-01"),
				},
				{
					Label: s.tr("会议安排", "Meetings"),
					Value: fmt.Sprint(meetingCnt),
					Meta:  fmt.Sprintf(s.tr("全部 %d 项", "%d total"), len(events)),
				},
				{
					Label: s.tr("里程碑 / 截止", "Milestones"),
					Value: fmt.Sprint(milestoneCnt),
					Meta:  s.tr("关键节点跟踪", "Key checkpoints"),
				},
			})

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
				lk := curLook()
				catBg, catFg := lk.TonalBg, theme.Ink2
				switch ev.Category {
				case "deadline":
					catBg, catFg = theme.ErrBg, theme.ErrFg
				case "milestone":
					catBg, catFg = theme.WaitBg, theme.WaitFg
				case "focus":
					catBg, catFg = theme.OkBg, theme.OkFg
				case "meeting":
					catBg, catFg = lk.Accent.Container, lk.Accent.OnContainer
				}
				s.consoleRow("cev-"+ev.ID, nil, func() {
					ui.Column().Style(style.Gap(2), style.Grow(1), style.MinWidth(0)).Children(func() {
						ui.Text(ev.Title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(ev.StartAt.Format("01-02 15:04")+" – "+ev.EndAt.Format("15:04")).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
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
						case "personal":
							catLbl = s.tr("个人", "Personal")
						}
						s.consolePill(catLbl, catBg, catFg)
					}
					s.consoleGhostBtn("cev-del-"+ev.ID, s.tr("删除", "Delete"), func() {
						_, _ = s.data.Calendar.Delete([]string{ev.ID})
						s.invalidate()
					})
				})
			}

			if ve.calViewMode == "grid" {
				// Index events by YYYY-MM-DD
				byDay := map[string][]apps.CalendarEvent{}
				for _, ev := range events {
					dk := ev.StartAt.Format("2006-01-02")
					byDay[dk] = append(byDay[dk], ev)
				}
				firstDay := time.Date(ve.calMonth.Year(), ve.calMonth.Month(), 1, 0, 0, 0, 0, now.Location())
				// Monday = 0 ... Sunday = 6
				offset := (int(firstDay.Weekday()) + 6) % 7
				gridStart := firstDay.AddDate(0, 0, -offset)
				todayKey := now.Format("2006-01-02")

				s.consoleCard("c-cal-grid", func() {
					// Month header bar
					ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						s.consoleQuietBtn("cal-prev-m", "‹", func() {
							ve.calMonth = firstDay.AddDate(0, -1, 0)
							s.invalidate()
						})
						ui.Text(fmt.Sprintf(s.tr("%d 年 %d 月", "%s %d"), firstDay.Year(), int(firstDay.Month()))).Style(
							style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink),
						)
						s.consoleQuietBtn("cal-next-m", "›", func() {
							ve.calMonth = firstDay.AddDate(0, 1, 0)
							s.invalidate()
						})
						s.consoleQuietBtn("cal-today", s.tr("今天", "Today"), func() {
							ve.calMonth = time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
							ve.calSelectedDay = todayKey
							s.invalidate()
						})
						ui.Spacer()
						ui.Text(fmt.Sprintf(s.tr("已选中：%s", "Selected: %s"), ve.calSelectedDay)).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					})

					// Weekday header row
					wds := []string{
						s.tr("一", "Mon"), s.tr("二", "Tue"), s.tr("三", "Wed"),
						s.tr("四", "Thu"), s.tr("五", "Fri"), s.tr("六", "Sat"), s.tr("日", "Sun"),
					}
					ui.Row().Style(style.Gap(6), style.Width(style.Fill)).Children(func() {
						for _, wd := range wds {
							ui.Box().Style(style.Grow(1), style.MinWidth(0), style.Padding(4, 0), style.Align(style.Center)).Children(func() {
								ui.Text(wd).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink3))
							})
						}
					})

					// 6-week monthly grid
					for w := 0; w < 6; w++ {
						weekStart := gridStart.AddDate(0, 0, w*7)
						if w == 5 && weekStart.Month() != firstDay.Month() {
							break
						}
						ui.Row().Key(fmt.Sprintf("cal-wk-%d", w)).Style(style.Gap(6), style.Width(style.Fill)).Children(func() {
							for d := 0; d < 7; d++ {
								day := weekStart.AddDate(0, 0, d)
								dk := day.Format("2006-01-02")
								inMonth := day.Month() == firstDay.Month()
								isToday := dk == todayKey
								isSel := dk == ve.calSelectedDay
								dayEvs := byDay[dk]

								cellBg := theme.SurfaceLow
								cellBorder := theme.Line
								if !inMonth {
									cellBg = theme.Surface
								}
								if isSel {
									cellBg = theme.SurfaceLowest
									cellBorder = accent.Primary
								}
								numFg := theme.Ink
								if !inMonth {
									numFg = theme.Ink3
								}
								ui.Column().Key("cal-cell-"+dk).Style(
									style.Grow(1), style.MinWidth(0), style.Height(78),
									style.Padding(6, 7), style.Radius(10), style.Gap(3),
									style.Background(cellBg), style.BorderWidth(1), style.BorderColor(cellBorder),
									style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
									style.Overflow(style.Clip),
								).Role(ui.RoleButton).Label(dk).Children(func() {
									ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
										if isToday {
											ui.Box().Style(
												style.Width(20), style.Height(20), style.Radius(10),
												style.Background(accent.Primary),
											).Children(func() {
												ui.Text(fmt.Sprint(day.Day())).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
											})
										} else {
											ui.Text(fmt.Sprint(day.Day())).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(numFg))
										}
										ui.Spacer()
										if len(dayEvs) > 0 {
											ui.Text(fmt.Sprint(len(dayEvs))).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.Primary))
										}
									})
									maxShow := min(len(dayEvs), 2)
									for _, ev := range dayEvs[:maxShow] {
										ui.Box().Style(
											style.Width(style.Fill), style.Padding(1, 5), style.Radius(5),
											style.Background(accent.Container),
										).Children(func() {
											ui.Text(oneLine(ev.Title, 10)).Style(style.FontSize(10), style.FontWeight(500), style.TextColor(accent.OnContainer), style.SingleLine(true))
										})
									}
								}).OnClick(func() {
									ve.calSelectedDay = dk
									ve.calDate = dk
									s.setStr("console:cal:date", &ve.calDate, dk)
									s.invalidate()
								})
							}
						})
					}
				})

				// Selected day agenda below the monthly grid
				selEvs := byDay[ve.calSelectedDay]
				s.consoleCard("c-cal-day-agenda", func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("%s 日程（%d）", "%s Events (%d)"), ve.calSelectedDay, len(selEvs))).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Spacer()
						s.consoleQuietBtn("cal-add-sel", s.tr("+ 在当日新建", "+ Add on day"), func() {
							ve.calDate = ve.calSelectedDay
							s.setStr("console:cal:date", &ve.calDate, ve.calSelectedDay)
							ve.calAddOpen = true
							s.invalidate()
						})
					})
					if len(selEvs) == 0 {
						ui.Text(s.tr("当天暂无日程安排。", "No events scheduled on this day.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
					} else {
						for _, ev := range selEvs {
							renderEventRow(ev)
						}
					}
				})
				return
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
				enabledCount := 0
				for _, sk := range allSkills {
					if !disabled[sk.ID] {
						enabledCount++
					}
				}
				cntLbl := fmt.Sprintf(s.tr("已启用 %d / %d 项技能", "%d / %d enabled"), enabledCount, len(allSkills))
				if q != "" {
					cntLbl += fmt.Sprintf(s.tr(" · 匹配 %d", " · %d matched"), len(skills))
				}
				ui.Spacer()
				ui.Text(cntLbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})

			if len(skills) == 0 {
				s.consoleFilledCard("c-sk-empty", func() {
					ui.Text(s.tr("未找到匹配的技能", "No matching skills")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
				})
				return
			}

			// Flat adaptive Skill List inside ONE container card
			lk := curLook()
			s.consoleCard("c-skills-card", func() {
				s.consoleList("c-skills-list", len(skills), func(i int) {
					sk := skills[i]
					on := !disabled[sk.ID]
					dm := inferSkillDomain(sk)
					s.consoleRow("csk-"+sk.ID, nil, func() {
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
								ui.Text(sk.Name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
								s.consolePill(dm.Badge, lk.TonalBg, theme.Ink2)
								srcLbl := s.tr("用户自定义", "User")
								if sk.Builtin {
									srcLbl = s.tr("内置技能", "Built-in")
								}
								s.consolePill(srcLbl, lk.TonalBg, theme.Ink3)
							})
							ui.Text(friendlySkillDesc(s, sk)).Style(style.FontSize(lk.Type.Meta), style.LineHeight(1.45), style.TextColor(theme.Ink2))
						})
						s.consoleToggleSwitch("csk-tog-"+sk.ID, sk.Name, on, func() {
							if s.settings != nil {
								s.settings.update(func(x *Settings) {
									if idx := slices.Index(x.DisabledSkills, sk.ID); idx >= 0 {
										x.DisabledSkills = append(x.DisabledSkills[:idx], x.DisabledSkills[idx+1:]...)
									} else {
										x.DisabledSkills = append(x.DisabledSkills, sk.ID)
									}
								})
							}
							s.reloadAgentAsync(s.tr("已更新技能配置：", "Updated skill: ") + sk.Name)
							s.invalidate()
						})
					})
				})
			})
		},
	)
}

// isExcludedArtifactFile returns true for transient process-state files such as
// Git diffs and patches, which belong in the Workbench Diff panel rather than
// formal deliverable Artifacts.
func isExcludedArtifactFile(f apps.FileArtifact) bool {
	ext := strings.ToLower(strings.TrimPrefix(f.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(f.Name), "."))
	}
	return ext == "diff" || ext == "patch"
}

func classifyFileArtifact(f apps.FileArtifact) string {
	ext := strings.ToLower(strings.TrimPrefix(f.Ext, "."))
	if ext == "" {
		ext = strings.ToLower(strings.TrimPrefix(filepath.Ext(f.Name), "."))
	}
	switch ext {
	case "csv", "tsv", "xlsx", "xls", "json":
		return "table"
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
			for _, f := range s.data.Artifacts.ListFiles(s.mem.Root(), "", "") {
				if !isExcludedArtifactFile(f) {
					files = append(files, f)
				}
			}
		}
	}

	cntDoc, cntTable, cntCard := 0, 0, len(cards)
	for _, f := range files {
		if classifyFileArtifact(f) == "table" {
			cntTable++
		} else {
			cntDoc++
		}
	}
	builtinApps := s.builtinAppSurfaceSpecs()
	cntApps := len(builtinApps)
	cntAll := len(cards) + len(files) + cntApps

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
			ve.fsNotes[filepath.ToSlash(rel)] = s.tr("由成果库沉淀", "Promoted from Artifacts")
		}
		ve.resPromoted[artKey] = targetFolder
		s.viewsSetNotice(s.tr("已沉淀至文件：", "Promoted to Files: ") + base)
	}

	if ve.resFilter == "code" {
		ve.resFilter = "all"
	}

	s.consolePage("c-resources", s.tr("成果库", "Artifacts"),
		s.tr("Agent 生成的正式文档、表格、交互卡片与内置应用；原始素材与资料库请前往「文件」。", "Formal docs, tables, interactive cards & built-in apps; raw source files live in Files."),
		func() {
			s.consoleQuietBtn("res-open-files", s.tr("前往文件 →", "Open Files →"), func() {
				s.consoleSwitchView(cViewFiles)
			})
		},
		func() {
			// Adaptive Artifacts Summary Metrics
			s.consoleMetrics("res-summary-metrics", []metricItem{
				{
					Label:  s.tr("内置工具应用", "Built-in Apps"),
					Value:  fmt.Sprint(cntApps),
					Meta:   s.tr("一键停靠看板", "Dock into Board"),
					Active: ve.resFilter == "apps",
					OnClick: func() {
						ve.resFilter = "apps"
						s.invalidate()
					},
				},
				{
					Label:  s.tr("交互产物卡片", "Interactive Cards"),
					Value:  fmt.Sprint(cntCard),
					Meta:   s.tr("对话沉淀卡片", "Captured in chat"),
					Active: ve.resFilter == "card",
					OnClick: func() {
						ve.resFilter = "card"
						s.invalidate()
					},
				},
				{
					Label:  s.tr("正式交付文档", "Deliverable Docs"),
					Value:  fmt.Sprint(cntDoc),
					Meta:   s.tr("报告与方案", "Reports & briefs"),
					Active: ve.resFilter == "doc",
					OnClick: func() {
						ve.resFilter = "doc"
						s.invalidate()
					},
				},
				{
					Label:  s.tr("结构化数据表", "Data Tables"),
					Value:  fmt.Sprint(cntTable),
					Meta:   s.tr("CSV / JSON / 表格", "CSV & spreadsheets"),
					Active: ve.resFilter == "table",
					OnClick: func() {
						ve.resFilter = "table"
						s.invalidate()
					},
				},
			})

			// Type Filter Tabs: unified 5-tab taxonomy across Board & Floating Card
			resIDs := []string{"all", "apps", "card", "doc", "table"}
			resIdx := 0
			for i, id := range resIDs {
				if ve.resFilter == id {
					resIdx = i
					break
				}
			}
			ui.Row().Style(style.AlignSelf(style.Start)).Children(func() {
				s.consoleSegmented("res-filter-bar", []string{
					fmt.Sprintf("%s (%d)", s.tr("全部", "All"), cntAll),
					fmt.Sprintf("%s (%d)", s.tr("应用", "Apps"), cntApps),
					fmt.Sprintf("%s (%d)", s.tr("卡片", "Cards"), cntCard),
					fmt.Sprintf("%s (%d)", s.tr("文档", "Docs"), cntDoc),
					fmt.Sprintf("%s (%d)", s.tr("表格", "Tables"), cntTable),
				}, resIdx, func(i int) {
					ve.resFilter = resIDs[i]
					s.invalidate()
				})
			})

			showApps := ve.resFilter == "all" || ve.resFilter == "apps"
			showCards := ve.resFilter == "all" || ve.resFilter == "card"
			var filtFiles []apps.FileArtifact
			if ve.resFilter != "card" && ve.resFilter != "apps" {
				for _, f := range files {
					if ve.resFilter == "all" || classifyFileArtifact(f) == ve.resFilter {
						filtFiles = append(filtFiles, f)
					}
				}
			}

			// Built-in Apps section: flat equal-width borderless 2-column grid (1-col on Compact)
			// inside a single outer card (strict One-Container Rule, no nested boxes or stretched odd tails).
			if showApps && len(builtinApps) > 0 {
				s.consoleCard("c-res-builtin-apps", func() {
					lk := curLook()
					s.consoleSectionHeader(s.tr("内置应用", "Built-in Apps"), len(builtinApps), nil)
					cols := 2
					if lk.Density == theme.DensityCompact {
						cols = 1
					}
					renderAppRow := func(sp SurfaceSpec) {
						appSeed := theme.Seed(theme.CanonicalSeed(sp.TargetParam))
						s.consoleRow("cres-app-"+sp.TargetParam, func() {
							_ = s.DockSurfaceToBoard(sp.ID)
						}, func() {
							ui.Box().Style(
								style.Width(32), style.Height(32), style.Radius(lk.RInner),
								style.Background(appSeed.Container.Over(lk.Tile)),
								style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
							).Children(func() {
								ui.Icon(s.appIcon(sp.TargetParam)).Style(style.FontSize(15), style.TextColor(appSeed.OnContainer))
							})
							ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
								ui.Text(sp.Title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
								ui.Text(sp.Subtitle).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
							})
							s.consoleQuietBtn("cres-app-dock-"+sp.TargetParam, s.tr("打开", "Open"), func() {
								_ = s.DockSurfaceToBoard(sp.ID)
							})
						})
					}
					if cols == 1 {
						s.consoleList("cres-apps-list", len(builtinApps), func(i int) {
							renderAppRow(builtinApps[i])
						})
					} else {
						rowCount := (len(builtinApps) + 1) / 2
						s.consoleList("cres-apps-grid", rowCount, func(r int) {
							ui.Row().Key(fmt.Sprintf("cres-apps-r-%d", r)).Style(style.Width(style.Fill), style.Gap(16), style.Align(style.Center)).Children(func() {
								left := builtinApps[r*2]
								ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
									renderAppRow(left)
								})
								if r*2+1 < len(builtinApps) {
									right := builtinApps[r*2+1]
									ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
										renderAppRow(right)
									})
								} else {
									ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
								}
							})
						})
					}
				})
			}

			// Interactive Artifact Cards section — collapsed by default when browsing "全部",
			// auto-expanded when user explicitly selects the "卡片" filter tab.
			if showCards {
				cardsOpen := ve.resCardsExpanded || ve.resFilter == "card"
				s.consoleCard("c-art-cards", func() {
					chev := iconNext
					if cardsOpen {
						chev = lucide.ChevronDown()
					}
					ui.Row().Key("c-art-cards-toggle").Style(
						style.Align(style.Center), style.Gap(8), style.Padding(2, 0),
						style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("交互产物卡片（%d）", "Interactive Cards (%d)"), len(cards))).Children(func() {
						ui.Icon(chev).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.NoShrink(true))
						ui.Text(fmt.Sprintf(s.tr("交互产物卡片（%d）", "Interactive Cards (%d)"), len(cards))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
						toggleLbl := s.tr("展开", "Expand")
						if cardsOpen {
							toggleLbl = s.tr("收起", "Collapse")
						}
						ui.Text(toggleLbl).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					}).OnClick(func() {
						if ve.resFilter == "card" {
							ve.resFilter = "all"
							ve.resCardsExpanded = false
						} else {
							ve.resCardsExpanded = !ve.resCardsExpanded
						}
						s.invalidate()
					})

					if cardsOpen {
						if len(cards) == 0 {
							ui.Text(s.tr("暂无交互产物卡片，对话中生成的卡片会自动汇总到这里。", "No interactive cards yet.")).Style(style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink3))
						} else {
							lk := curLook()
							s.consoleList("cac-list", len(cards), func(i int) {
								c := cards[i]
								akey := "card:" + c.ID
								promFolder, isProm := ve.resPromoted[akey]
								s.consoleRow("cac-"+c.ID, nil, func() {
									s.consolePill(s.tr("卡片", "Card"), lk.TonalBg, lk.TonalFg)
									ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
										ui.Text(c.Title).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
										ui.Text(c.UpdatedAt.Format("01-02 15:04")+" · "+strings.Join(c.BlockTypes, ", ")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
									})
									s.consoleQuietBtn("cac-loc-"+c.ID, s.tr("定位", "Locate"), func() {
										s.locateArtifactCard(c)
									})
									s.consoleQuietBtn("cac-prev-"+c.ID, s.tr("预览", "Preview"), func() {
										s.previewArtifactCard(c)
									})
									if isProm {
										s.consoleQuietBtn("cac-go-"+c.ID, s.tr("✓ 已沉淀 · 查看", "✓ Promoted"), func() {
											s.console.fileSpaceScope = "team"
											s.console.fileSpaceFolder = promFolder
											s.consoleSwitchView(cViewFiles)
										})
									} else {
										s.consoleTintedBtn("cac-prom-"+c.ID, s.tr("沉淀至文件", "Save to Files"), func() {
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
							})
						}
					}
				})
			}

			// Formal Deliverable Files section (Docs & Tables)
			if ve.resFilter != "card" && ve.resFilter != "apps" {
				s.consoleCard("c-art-files", func() {
					lk := curLook()
					s.consoleSectionHeader(s.tr("交付文件", "Deliverable Files"), len(filtFiles), nil)
					if len(filtFiles) == 0 {
						ui.Text(s.tr("当前分类暂无交付文件，对话中生成的文档与表格会自动汇总到这里。", "No deliverable files in this category.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
					} else {
						s.consoleList("caf-list", len(filtFiles), func(i int) {
							f := filtFiles[i]
							akey := "file:" + f.ID
							kind := classifyFileArtifact(f)
							kindLbl := s.tr("文档", "Doc")
							targetFolder := "base-common"
							if kind == "table" {
								kindLbl = s.tr("表格", "Table")
							}
							promFolder, isProm := ve.resPromoted[akey]
							s.consoleRow("caf-"+f.ID, nil, func() {
								s.consolePill(kindLbl, lk.TonalBg, theme.Ink2)
								ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
									ui.Text(f.Name).Style(style.Font(mono), style.FontSize(lk.Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
									ui.Text(f.Source+" · "+f.ModTime.Format("01-02 15:04")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
								})
								s.consoleQuietBtn("caf-loc-"+f.ID, s.tr("定位", "Locate"), func() {
									s.locateArtifactFile(f)
								})
								s.consoleQuietBtn("caf-prev-"+f.ID, s.tr("预览", "Preview"), func() {
									s.previewArtifactFile(f)
								})
								if isProm {
									s.consoleQuietBtn("caf-go-"+f.ID, s.tr("✓ 已沉淀 · 查看", "✓ Promoted"), func() {
										s.console.fileSpaceScope = "team"
										s.console.fileSpaceFolder = promFolder
										s.consoleSwitchView(cViewFiles)
									})
								} else {
									s.consoleTintedBtn("caf-prom-"+f.ID, s.tr("沉淀至文件", "Save to Files"), func() {
										raw, _ := os.ReadFile(f.Path)
										promoteToFileSpace(akey, f.Name, string(raw), targetFolder)
									})
								}
							})
						})
					}
				})
			}
			_ = accent
		},
	)
}

func (s *Shell) previewArtifactCard(c apps.CardArtifact) {
	cp := c.Card
	if strings.TrimSpace(cp.Title) == "" {
		cp.Title = c.Title
	}
	cp.PoppedOut = false
	cp.State = nil
	s.pinCard(&cp)
}

func (s *Shell) previewArtifactFile(f apps.FileArtifact) {
	raw, err := os.ReadFile(f.Path)
	body := string(raw)
	if err != nil {
		body = err.Error()
	}
	if len(body) > 12000 {
		body = truncateRunes(body, 12000, "\n\n...(truncated)")
	}
	s.pinCard(&card.Card{
		Title:  f.Name,
		Tone:   theme.SeedMoss,
		Blocks: []card.Block{{Type: "markdown", Text: body}},
		Actions: []card.Action{
			{ID: "copy", Label: s.tr("复制", "Copy"), Kind: "copy", Value: body},
		},
	})
}

func (s *Shell) locateArtifactCard(c apps.CardArtifact) {
	if sid := strings.TrimSpace(c.SessionID); sid != "" && s.sessionByID(sid) != nil {
		rec := s.sessionByID(sid)
		s.switchSession(sid)
		s.consoleSwitchView(cViewChat)
		if rec != nil && rec.Kind == "workbench" {
			s.wbInvalidateGitCache()
			s.refreshWorkbenchDiff()
		}
		if rec != nil && strings.TrimSpace(rec.Title) != "" {
			s.consoleToast(fmt.Sprintf(s.tr("已定位至「%s」", "Located in %q"), rec.Title))
		} else {
			s.consoleToast(s.tr("已定位至产出该卡片的会话", "Located source conversation"))
		}
		return
	}
	if pid := strings.TrimSpace(c.ProjectID); pid != "" {
		s.console.activeProjectID = pid
		s.consoleSwitchView(cViewProjectDetail)
		s.consoleToast(fmt.Sprintf(s.tr("已定位至项目 #%s", "Located in project #%s"), pid))
		return
	}
	s.switchSession(mainSessionID)
	s.consoleSwitchView(cViewChat)
	s.consoleToast(s.tr("原会话已不存在，已跳转至主聊天", "Source session unavailable; opened Main Chat"))
}

func (s *Shell) locateArtifactFile(f apps.FileArtifact) {
	if pid := strings.TrimSpace(f.ProjectID); pid != "" {
		s.console.activeProjectID = pid
		s.console.projectDetailTab = "files"
		s.consoleSwitchView(cViewProjectDetail)
		s.consoleToast(fmt.Sprintf(s.tr("已定位至项目 #%s 文件", "Located in project #%s files"), pid))
		return
	}
	if strings.TrimSpace(f.Path) != "" && runtime.GOOS == "darwin" && s.panel != nil {
		_ = exec.Command("open", "-R", f.Path).Start()
		s.consoleToast(s.tr("已在 Finder 中定位该文件", "Revealed in Finder"))
		return
	}
	s.consoleSwitchView(cViewFiles)
	s.consoleToast(s.tr("已跳转至文件视图", "Opened Files"))
}

// ==================== VIEW 7: SETTINGS (FULL 4-TAB LAYOUT) ====================

func (s *Shell) consoleSettingsView() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	ia := iaExt(s)
	if ve.settingsTab == "" {
		ve.settingsTab = "models"
	}

	// Full-height left-right split layout inside the white content pane (zero vertical divider!)
	ui.Row().Key("c-settings").Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
		// Left full-height fixed 1D Settings Navigation Rail (212px, MD3 SecContainer capsule indicator)
		ui.ScrollView().Key("c-set-nav-scroll").Style(style.Width(212), style.Height(style.Fill), style.NoShrink(true)).Children(func() {
			ui.Column().Key("c-set-nav").Style(
				style.Width(style.Fill), style.Padding(20, 12), style.Gap(3),
				style.Background(theme.SurfaceLowest),
			).Children(func() {
				ui.Text(s.tr("设置", "Settings")).Style(
					style.Font(theme.Display), style.FontSize(17.5), style.FontWeight(600),
					style.TextColor(theme.Ink), style.Padding(0, 12, 10, 12),
				)
				navItem := func(id, lbl string, ico *ui.SVG) {
					act := ve.settingsTab == id && strings.TrimSpace(ia.settingsQuery) == ""
					bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
					if act {
						bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
					}
					hoverBg := theme.SurfaceHigh
					if act {
						hoverBg = bg
					}
					st := style.Of(
						style.Height(36), style.Padding(0, 12), style.Radius(999), style.Gap(8), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(hoverBg)), style.Cursor(style.CursorPointer),
					)
					ui.Row().Key("settab-"+id).Style(st).Role(ui.RoleButton).Label(lbl).Children(func() {
						ui.Icon(ico).Style(style.FontSize(14), style.TextColor(fg), style.NoShrink(true))
						ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					}).OnClick(func() {
						ve.settingsTab = id
						ia.highlightSettingID = ""
						ia.lastBreadcrumbItem = ""
						ia.settingsQuery = ""
						s.setStr("console:set:query", &ia.settingsQuery, "")
						s.invalidate()
					})
				}
				// Fixed 1D canonical order — predictable muscle memory, never reorders
				navItem("models", s.tr("模型", "Models"), lucide.Cpu())
				navItem("appearance", s.tr("通用", "General"), lucide.Sun())
				navItem("shortcuts", s.tr("快捷键", "Shortcuts"), lucide.Keyboard())
				navItem("connectors", s.tr("连接器", "Connectors"), lucide.Plug())
				navItem("privacy", s.tr("权限与隐私", "Permissions & Privacy"), lucide.ShieldCheck())
				ui.Box().Key("settab-div").Style(style.Height(1), style.Margin(6, 10), style.Background(theme.Line))
				navItem("bots", "Bots", lucide.Bot())
				navItem("channels", s.tr("消息渠道", "Channels"), lucide.Cable())
				navItem("team", s.tr("团队", "Team"), lucide.Users())
				navItem("rules", s.tr("规则", "Rules"), iconRule)
			})
		})

		// Right column: Sticky Header (Back + Breadcrumb + Filter) + Independent ScrollView
		ui.Column().Key("c-set-right").Style(style.Grow(1), style.MinWidth(0), style.Height(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
			s.consoleSettingsStickyHeader()
			maxBodyW := settingsTabMaxWidth(ve.settingsTab)
			bodyGap := float32(14)
			if ve.settingsTab == "connectors" || ve.settingsTab == "rules" {
				bodyGap = 18
			}
			ui.ScrollView().Key("c-set-scroll").Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill), style.Background(theme.SurfaceLowest)).Children(func() {
				ui.Column().Key("c-set-body").Style(
					style.MaxWidth(maxBodyW), style.Width(style.Fill),
					style.Padding(14, 28, 44, 28), style.Gap(bodyGap),
				).Children(func() {
					s.consoleSettingsTopControls()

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
					_ = accent

					if strings.TrimSpace(ia.settingsQuery) != "" {
						return
					}

					switch ve.settingsTab {
					case "models":
						s.consoleSettingsModelsTab()
					case "appearance":
						s.consoleSettingsAppearanceTab()
					case "shortcuts":
						s.consoleSettingsShortcutsTab()
					case "privacy":
						s.consoleSettingsPrivacyTab()
					case "channels":
						s.consoleSettingsChannelsDreamsTab()
					case "team":
						s.consoleSettingsTeamTab()
					case "rules":
						s.consoleSettingsRulesTab()
					case "connectors":
						s.consoleSettingsConnectorsTab()
					case "bots":
						s.consoleSettingsBotsTab()
					case "domains":
						s.consoleSettingsDomainsTab()
					default:
						s.consoleSettingsModelsTab()
					}
				})
			})
		})
	})
}

func (s *Shell) consoleSettingsAppearanceTab() {
	host := s.currentSurfaceHost()
	s.renderSettingItem("theme-skin", host)
	s.renderSettingItem("language", host)
	s.renderSettingItem("make-room", host)
	s.renderSettingItem("floating-ball", host)
	s.renderSettingItem("update-alerts", host)
	s.renderSettingItem("developer-mode", host)
}

func (s *Shell) consoleSettingsDomainsTab() {
	host := s.currentSurfaceHost()
	s.renderSettingItem("domain-modules", host)

	// Developer-Owned Extension Slot Registry (clean fixed-width left column + X-Ray toggle)
	s.consoleCard("c-set-slots", func() {
		lk := curLook()
		ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(1)).Children(func() {
				ui.Text(s.tr("开发者扩展边界", "Developer Extension Slots")).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("仅供研发对照的槽位注册表与页面透视开关。", "Slot registry & X-Ray inspector for developers.")).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink3))
			})
			xrayBg, xrayFg := lk.Track, theme.Ink2
			xrayLbl := s.tr("扩展边界透视", "X-Ray Slot Highlight")
			if s.console.xrayMode {
				xrayBg, xrayFg = lk.Accent.Container.Over(lk.Tile), lk.Accent.OnContainer
			}
			ui.Row().Key("set-xray-toggle").Style(
				style.Height(30), style.Padding(0, 12), style.Radius(999), style.Gap(5), style.Align(style.Center),
				style.Background(xrayBg), style.Hover(style.Background(lk.RowHover.Over(xrayBg))), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(xrayLbl).Children(func() {
				ui.Icon(lucide.ScanEye()).Style(style.FontSize(13), style.TextColor(xrayFg))
				ui.Text(xrayLbl).Style(style.FontSize(lk.Type.Meta), style.FontWeight(500), style.TextColor(xrayFg))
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
		slots := []struct{ id, desc string }{
			{"project.businessPanel", s.tr("项目详情业务面板槽（产品研发 / 客户交付 / 增长与内容 / 通用底座）", "Domain-specific Project Detail panel")},
			{"files.businessFolders", s.tr("文件空间业务指引目录槽（给人看的上传指引 + 给 Agent 看的调用约束）", "Guided folders in File Space")},
			{"workbench.artifactViewer", s.tr("工作台右侧分屏产物与 Diff 预览槽", "Workbench right split-pane viewer")},
			{"chat.actionCard", s.tr("高风险动作确认卡槽（串联审批门）", "High-risk action confirmation gate")},
			{"domain.registry", s.tr("业务模块注册与启停边界（控制项目与文件空间的挂载可见性）", "Domain module enable/disable registry")},
		}
		s.consoleList("set-slots-list", len(slots), func(i int) {
			sl := slots[i]
			s.consoleRow("sl-"+sl.id, nil, func() {
				ui.Text(sl.id).Style(style.Width(196), style.Font(mono), style.FontSize(lk.Type.Caption+0.5), style.FontWeight(600), style.TextColor(theme.Ink), style.NoShrink(true))
				ui.Text(sl.desc).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink2), style.Grow(1), style.MinWidth(0))
			})
		})
	})
}

func (s *Shell) consoleSettingsTeamTab() {
	ve := viewsExt(s)
	node := s.A2ANode()
	peers := node.Peers()

	// Team server: host one on this Mac, and connect to one (team_server_gui.go)
	s.renderTeamServerCards(s.currentSurfaceHost())

	// Local Agent Identity + LAN A2A Status Card (unified setting item renderer)
	s.renderSettingItem("a2a-name", s.currentSurfaceHost())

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

type parsedMandatoryRule struct {
	Code    string // e.g. "L1-01"
	Title   string
	Tag     string
	Summary string
	Raw     string
	Seed    string
}

type parsedPersonalRule struct {
	LineIdx   int
	Section   string
	Title     string
	Body      string
	CleanText string
}

func stripMarkdownListPrefix(line string) (prefix, rest string) {
	trimmed := strings.TrimSpace(line)
	for _, p := range []string{"- ", "* ", "• ", "+ "} {
		if strings.HasPrefix(trimmed, p) {
			return p, strings.TrimSpace(strings.TrimPrefix(trimmed, p))
		}
	}
	// Numbered list like "1. foo" or "2) foo"
	i := 0
	for i < len(trimmed) && trimmed[i] >= '0' && trimmed[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(trimmed) && (trimmed[i] == '.' || trimmed[i] == ')') && trimmed[i+1] == ' ' {
		return trimmed[:i+2], strings.TrimSpace(trimmed[i+2:])
	}
	return "", trimmed
}

func splitRuleTitleAndBody(text string) (title, body string) {
	t := strings.TrimSpace(text)
	// Pattern 1: **Bold Title** rest
	if strings.HasPrefix(t, "**") {
		if end := strings.Index(t[2:], "**"); end > 0 {
			cand := strings.TrimSpace(t[2 : 2+end])
			rem := strings.TrimSpace(t[2+end+2:])
			rem = strings.TrimLeft(rem, ":：-— ")
			if cand != "" && rem != "" {
				return cand, strings.TrimSpace(rem)
			}
		}
	}
	// Pattern 2: Short Label：Body or Label: Body (avoid splitting URLs)
	for _, sep := range []string{"：", ": "} {
		if idx := strings.Index(t, sep); idx > 0 {
			cand := strings.TrimSpace(t[:idx])
			rem := strings.TrimSpace(t[idx+len(sep):])
			if rem != "" && len([]rune(cand)) <= 16 && !strings.Contains(cand, "http") {
				return cand, rem
			}
		}
	}
	// Pattern 3: Placeholder label with trailing colon (e.g. "长期约束：")
	if strings.HasSuffix(t, "：") || strings.HasSuffix(t, ":") {
		cand := strings.TrimSpace(strings.TrimRight(t, "：:"))
		if cand != "" && len([]rune(cand)) <= 16 && !strings.Contains(cand, "http") {
			return cand, ""
		}
	}
	return "", t
}

func parseMandatoryRules(raw string, zh bool) []parsedMandatoryRule {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	curSection := ""
	var out []parsedMandatoryRule
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "#") {
			hd := strings.TrimSpace(strings.TrimLeft(t, "#"))
			if strings.HasPrefix(t, "##") && hd != "" {
				curSection = hd
			}
			continue
		}
		_, item := stripMarkdownListPrefix(t)
		if item == "" {
			continue
		}
		idx := len(out) + 1
		code := fmt.Sprintf("L1-%02d", idx)
		low := strings.ToLower(item)
		var r parsedMandatoryRule
		switch {
		case strings.Contains(low, "destructive actions") || strings.Contains(low, "irreversible external sends"):
			r = parsedMandatoryRule{
				Code: code,
				Seed: theme.SeedTerracotta,
				Raw:  item,
			}
			if zh {
				r.Title = "高危与外发二次确认"
				r.Tag = "审批红线"
				r.Summary = "破坏性操作、合规清理与不可逆对外发送前，必须先获得你的明确确认。"
			} else {
				r.Title = "Confirm High-Risk Actions"
				r.Tag = "Approval Gate"
				r.Summary = item
			}
		case strings.Contains(low, "api keys") || strings.Contains(low, "raw clipboard"):
			r = parsedMandatoryRule{
				Code: code,
				Seed: theme.SeedSlate,
				Raw:  item,
			}
			if zh {
				r.Title = "凭证与隐私零泄露"
				r.Tag = "安全隔离"
				r.Summary = "严禁存储或泄露 API 密钥、访问凭证、敏感凭据及原始剪贴板历史。"
			} else {
				r.Title = "Zero Secret Leakage"
				r.Tag = "Secrets"
				r.Summary = item
			}
		case strings.Contains(low, "contract clauses") || strings.Contains(low, "verbatim transcripts"):
			r = parsedMandatoryRule{
				Code: code,
				Seed: theme.SeedTeal,
				Raw:  item,
			}
			if zh {
				r.Title = "引用事实先核验原文"
				r.Tag = "事实溯源"
				r.Summary = "引用具体合同条款、金额、日期或法务结论前，必须核对原始文件或逐字记录。"
			} else {
				r.Title = "Verify Citations Against Source"
				r.Tag = "Evidence"
				r.Summary = item
			}
		case strings.Contains(low, "lower-tier rules") || strings.Contains(low, "strictly subordinated"):
			r = parsedMandatoryRule{
				Code: code,
				Seed: theme.SeedIris,
				Raw:  item,
			}
			if zh {
				r.Title = "L1 最高优先级锁定"
				r.Tag = "层级约束"
				r.Summary = "所有下层规则（团队可选规则、个人偏好、项目规则及单轮指令）均严格服从本强制红线。"
			} else {
				r.Title = "L1 Priority Supremacy"
				r.Tag = "Hierarchy"
				r.Summary = item
			}
		default:
			title, body := splitRuleTitleAndBody(item)
			if title == "" {
				if zh {
					title = fmt.Sprintf("强制条款 #%d", idx)
				} else {
					title = fmt.Sprintf("Mandatory Rule #%d", idx)
				}
			}
			tag := curSection
			if tag == "" {
				if zh {
					tag = "强制红线"
				} else {
					tag = "Mandatory"
				}
			}
			r = parsedMandatoryRule{
				Code:    code,
				Title:   title,
				Tag:     tag,
				Summary: body,
				Raw:     item,
				Seed:    theme.SeedSlate,
			}
		}
		out = append(out, r)
	}
	return out
}

func parsePersonalRules(raw string) []parsedPersonalRule {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	curSection := ""
	var out []parsedPersonalRule
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		if strings.HasPrefix(t, "#") {
			hd := strings.TrimSpace(strings.TrimLeft(t, "#"))
			if hd != "" {
				curSection = hd
			}
			continue
		}
		_, clean := stripMarkdownListPrefix(t)
		if clean == "" {
			continue
		}
		title, body := splitRuleTitleAndBody(clean)
		out = append(out, parsedPersonalRule{
			LineIdx:   i,
			Section:   curSection,
			Title:     title,
			Body:      body,
			CleanText: clean,
		})
	}
	return out
}

func updatePersonalRuleLine(raw string, lineIdx int, newBody string) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	if lineIdx < 0 || lineIdx >= len(lines) {
		return raw
	}
	prefix, _ := stripMarkdownListPrefix(lines[lineIdx])
	cleanNew := strings.TrimSpace(newBody)
	if prefix != "" && !strings.HasPrefix(cleanNew, "-") && !strings.HasPrefix(cleanNew, "*") && !strings.HasPrefix(cleanNew, "#") {
		lines[lineIdx] = prefix + cleanNew
	} else {
		lines[lineIdx] = cleanNew
	}
	return strings.TrimRight(strings.Join(lines, "\n"), "\n") + "\n"
}

func deletePersonalRuleLine(raw string, lineIdx int) string {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	if lineIdx < 0 || lineIdx >= len(lines) {
		return raw
	}
	next := make([]string, 0, len(lines)-1)
	for i, ln := range lines {
		if i == lineIdx {
			continue
		}
		next = append(next, ln)
	}
	res := strings.TrimSpace(strings.Join(next, "\n"))
	if res == "" {
		return ""
	}
	return res + "\n"
}

func (s *Shell) consoleSettingsRulesTab() {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	lk := curLook()
	host := s.currentSurfaceHost()

	if s.mem == nil {
		ui.Column().Key("c-set-rules-nil").Style(settingsGridCardStyle(lk, false)).Children(func() {
			ui.Text(s.tr("记忆工作区尚未初始化。", "Memory workspace unavailable.")).Style(style.FontSize(12.5), style.TextColor(theme.Ink3))
		})
		return
	}
	snap := s.mem.ListRules()

	// Pinned inline Add / Edit Rule form at top so opening it never scrolls Save off-screen
	if ve.addRuleOpen {
		formTitle := s.tr("新增个人规则（追加至 USER.md）", "Add Personal Rule (USER.md)")
		if ve.addRuleTier == "optional" {
			if ve.rulesEditOptSlug != "" {
				formTitle = s.tr("编辑 L2 团队可选规则", "Edit L2 Optional Rule")
			} else {
				formTitle = s.tr("新增 L2 团队可选规则", "Add L2 Optional Rule")
			}
		}
		ui.Column().Key("set-rule-form").Style(
			style.Width(style.Fill), style.Padding(14, 16), style.Radius(lk.ROuter), style.Gap(10),
			style.Background(lk.Tile), style.BorderWidth(1.2), style.BorderColor(lk.Accent.Primary.Alpha(0.40)),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(formTitle).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Spacer()
				s.consoleQuietBtn("rule-cancel", s.tr("取消", "Cancel"), func() {
					ve.addRuleOpen = false
					ve.rulesEditOptSlug = ""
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
				Key("rule-in-b").Style(style.Width(style.Fill), style.Padding(8, 10), style.Radius(lk.RField), style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(lk.Divider), style.FontSize(12))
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
						enabled := true
						if ve.rulesEditOptSlug != "" {
							enabled = ve.rulesEditOptEnabled
						}
						if _, err := s.mem.SetOptionalRule(ve.rulesEditOptSlug, t, content, enabled); err != nil {
							s.viewsSetNotice(err.Error())
							return
						}
						wasEdit := ve.rulesEditOptSlug != ""
						s.setStr("console:rule:title", &ve.addRuleTitle, "")
						s.setStr("console:rule:body", &ve.addRuleBody, "")
						ve.addRuleOpen = false
						ve.rulesEditOptSlug = ""
						s.sess.scopeSent = false
						if wasEdit {
							s.viewsSetNotice(s.tr("已更新 L2 规则：", "Updated optional rule: ") + t)
						} else {
							s.viewsSetNotice(s.tr("已新增并启用 L2 规则：", "Added optional rule: ") + t)
						}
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

	// ==================== LAYER 1: GLOBAL MANDATORY RULES (LOCKED CARD GRID) ====================
	l1Cards := parseMandatoryRules(snap.Mandatory.Content, s.uiChinese)
	ui.Column().Key("c-set-rules-l1").Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		ui.Row().Key("c-set-rules-l1-hd").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(3)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(7), style.Wrap(true)).Children(func() {
					ui.Icon(lucide.Lock()).Style(style.FontSize(14), style.TextColor(accent.Primary), style.NoShrink(true))
					ui.Text(s.tr("L1 · 全局强制规则（锁定不可绕过）", "L1 · Global Mandatory Rules (Locked)")).Style(
						style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					s.consolePill(s.tr("锁定", "Locked"), accent.Container.Over(lk.Tile), accent.OnContainer)
				})
				ui.Text(s.tr("最高优先级安全与合规红线（org/AGENTS.md），任何下层规则或单轮指令均无法覆盖。",
					"Highest-priority safety & compliance redlines (org/AGENTS.md), enforced above all lower tiers.")).
					Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink3))
			})
			rawLbl := s.tr("查看原文", "View Raw")
			if ve.rulesL1RawOpen {
				rawLbl = s.tr("隐藏原文", "Hide Raw")
			}
			s.consoleGhostBtn("rules-l1-raw-tog", rawLbl, func() {
				ve.rulesL1RawOpen = !ve.rulesL1RawOpen
				s.invalidate()
			})
		})

		s.renderSettingsCardGrid("rules-l1-grid", host, 560, len(l1Cards), func(i int) {
			rc := l1Cards[i]
			cardLook := curLook()
			seed := theme.Seed(rc.Seed)
			tagBg, tagFg := theme.SurfaceContainer, theme.Ink2

			ui.Column().Key(fmt.Sprintf("rule-l1-card-%d", i)).Style(settingsGridCardStyle(cardLook, false)).Children(func() {
				withContainerDepth(1, func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(7)).Children(func() {
						ui.Box().Style(
							style.Width(28), style.Height(28), style.Radius(8),
							style.Background(seed.Container.Over(cardLook.Tile)), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.ShieldCheck()).Style(style.FontSize(14), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
						})
						ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
							ui.Text(rc.Title).Style(
								style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true),
							)
							ui.Text(rc.Code).Style(
								style.Font(mono), style.FontSize(10.5), style.FontWeight(500), style.TextColor(seed.Primary), style.SingleLine(true),
							)
						})
						s.consolePill(consoleExcerpt(rc.Tag, 12), tagBg, tagFg)
					})
					ui.Text(rc.Summary).Style(
						style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2),
					)
					ui.Spacer()
				})
			})
		}, nil)

		if ve.rulesL1RawOpen && strings.TrimSpace(snap.Mandatory.Content) != "" {
			ui.Column().Key("rules-l1-raw-box").Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(lk.RInner), style.Gap(6),
				style.Background(theme.CodeBlockBg), style.BorderWidth(1), style.BorderColor(theme.CodeBlockEdge),
			).Children(func() {
				ui.Text("org/AGENTS.md").Style(style.Font(mono), style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink3))
				ui.Text(snap.Mandatory.Content).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.55), style.TextColor(theme.Ink2))
			})
		}
	})

	// ==================== LAYER 2: OPTIONAL TOGGLEABLE RULES (CARD GRID) ====================
	s.renderSettingItem("rules-optional", host)

	// ==================== LAYER 3: PERSONAL RULES (USER.md CARD GRID) ====================
	persCards := parsePersonalRules(snap.Personal.Content)
	ui.Column().Key("c-set-rules-l3").Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		ui.Row().Key("c-set-rules-l3-hd").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(3)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(7), style.Wrap(true)).Children(func() {
					ui.Icon(lucide.Sparkles()).Style(style.FontSize(14), style.TextColor(lk.Accent.Primary), style.NoShrink(true))
					ui.Text(s.tr("L3 · 个人规则（USER.md）", "L3 · Personal Rules (USER.md)")).Style(
						style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink),
					)
					if len(persCards) > 0 {
						cntFg := theme.Ink3
						if theme.IsDark() {
							cntFg = theme.Ink2
						}
						s.consolePill(fmt.Sprintf(s.tr("%d 条偏好", "%d rules"), len(persCards)), theme.SurfaceContainer, cntFg)
					}
				})
				ui.Text(s.tr("个人写作风格、输出偏好与长期工作约束，点击卡片可直接编辑或删改，完整同步至 USER.md。",
					"Personal preferences and standing constraints synced directly with USER.md. Click any card to edit.")).
					Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink3))
			})
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				rawBtnLbl := s.tr("编辑全文", "Edit Raw")
				if ve.rulesL3RawOpen {
					rawBtnLbl = s.tr("收起全文", "Close Raw")
				}
				s.consoleQuietBtn("set-edit-user-raw", rawBtnLbl, func() {
					ve.rulesL3RawOpen = !ve.rulesL3RawOpen
					if ve.rulesL3RawOpen {
						s.setStr("console:rule:l3raw", &ve.rulesL3RawDraft, snap.Personal.Content)
					}
					s.invalidate()
				})
				s.consolePrimaryBtn("set-add-pers", s.tr("+ 添加个人规则", "+ Add Personal Rule"), func() {
					ve.addRuleOpen = true
					ve.addRuleTier = "personal"
					ve.rulesEditOptSlug = ""
					ve.rulesEditPersLine = -1
					s.setStr("console:rule:body", &ve.addRuleBody, "")
					s.invalidate()
				})
			})
		})

		if ve.rulesL3RawOpen {
			ui.Column().Key("rules-l3-raw-editor").Style(
				style.Width(style.Fill), style.Padding(14, 16), style.Radius(lk.ROuter), style.Gap(10),
				style.Background(lk.Tile), style.BorderWidth(1), style.BorderColor(lk.Accent.Primary.Alpha(0.35)),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text("USER.md · "+s.tr("完整 Markdown 编辑", "Full Markdown Editor")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					s.consolePrimaryBtn("rules-l3-raw-save", s.tr("保存 USER.md", "Save USER.md"), func() {
						body := strings.TrimSpace(s.strSig("console:rule:l3raw", &ve.rulesL3RawDraft).Peek())
						if body != "" {
							if conflicts := memory.CheckRuleConflict(body); len(conflicts) > 0 {
								s.viewsSetNotice(strings.Join(conflicts, "; "))
								return
							}
							body += "\n"
						}
						if _, err := s.mem.Write("user", "", body); err != nil {
							s.viewsSetNotice(err.Error())
							return
						}
						ve.rulesL3RawOpen = false
						ve.rulesEditPersLine = -1
						s.sess.scopeSent = false
						s.viewsSetNotice(s.tr("已保存 USER.md 全文", "Saved USER.md"))
					})
				})
				s.bindArea("console:rule:l3raw", &ve.rulesL3RawDraft, nil).Lines(5, 10).
					Placeholder(s.tr("直接编辑 USER.md 内容…", "Edit raw USER.md…")).
					Key("rules-l3-raw-in").Style(
					style.Width(style.Fill), style.Padding(10, 12), style.Radius(lk.RField),
					style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(lk.Divider),
					style.Font(mono), style.FontSize(11.5),
				)
			})
		}

		if len(persCards) == 0 {
			ui.Row().Key("spers-empty").Style(
				style.Width(style.Fill), style.Padding(16, 18), style.Radius(lk.ROuter), style.Gap(12), style.Align(style.Center),
				style.Background(lk.Tile), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
			).Children(func() {
				seed := theme.Seed(theme.SeedIris)
				ui.Box().Style(
					style.Width(36), style.Height(36), style.Radius(10),
					style.Background(seed.Container.Over(lk.Tile)), style.NoShrink(true),
				).Children(func() {
					ui.Icon(lucide.Sparkles()).Style(style.FontSize(16), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
					ui.Text(s.tr("尚未配置个人规则偏好", "No Personal Rules Yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("记录你的汇报格式、称呼偏好或长期工作习惯，每次新会话都会自动生效。", "Capture your preferred tone, report format, or standing habits for every new session.")).
						Style(style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink3))
				})
				s.consoleTintedBtn("spers-empty-add", s.tr("添加第一条偏好", "Add First Preference"), func() {
					ve.addRuleOpen = true
					ve.addRuleTier = "personal"
					ve.rulesEditOptSlug = ""
					s.setStr("console:rule:body", &ve.addRuleBody, "")
					s.invalidate()
				})
			})
			return
		}

		s.renderSettingsCardGrid("rules-l3-grid", host, 560, len(persCards), func(i int) {
			pr := persCards[i]
			cardLook := curLook()
			seed := theme.Seed(theme.SeedIris)
			isEditing := ve.rulesEditPersLine == pr.LineIdx
			secLbl := pr.Section
			if secLbl == "" {
				secLbl = fmt.Sprintf(s.tr("偏好 #%d", "Rule #%d"), i+1)
			}

			ui.Column().Key(fmt.Sprintf("spers-card-%d", pr.LineIdx)).Style(settingsGridCardStyle(cardLook, isEditing)).Children(func() {
				withContainerDepth(1, func() {
					// Top row: category badge + compact edit/delete actions
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Gap(6), style.Wrap(true)).Children(func() {
						s.consolePill(consoleExcerpt(secLbl, 14), seed.Container.Over(cardLook.Tile), seed.OnContainer)
						if !isEditing {
							ui.Row().Style(style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
								s.consoleCardGhostBtn(fmt.Sprintf("spers-edit-%d", pr.LineIdx), s.tr("编辑", "Edit"), func() {
									ve.rulesEditPersLine = pr.LineIdx
									s.setStr("console:rule:persedit", &ve.rulesEditPersDraft, pr.CleanText)
									s.invalidate()
								}).Label(fmt.Sprintf(s.tr("编辑个人规则 %d", "Edit Personal Rule %d"), i+1))
								s.consoleCardMutedGhostBtn(fmt.Sprintf("spers-del-%d", pr.LineIdx), s.tr("删除", "Delete"), true, func() {
									nextBody := deletePersonalRuleLine(snap.Personal.Content, pr.LineIdx)
									if _, err := s.mem.Write("user", "", nextBody); err != nil {
										s.viewsSetNotice(err.Error())
										return
									}
									if ve.rulesEditPersLine == pr.LineIdx {
										ve.rulesEditPersLine = -1
									}
									s.sess.scopeSent = false
									s.viewsSetNotice(s.tr("已从 USER.md 移除该个人规则", "Removed personal rule from USER.md"))
								}).Label(fmt.Sprintf(s.tr("删除个人规则 %d", "Delete Personal Rule %d"), i+1))
							})
						}
					})

					if isEditing {
						s.bindArea("console:rule:persedit", &ve.rulesEditPersDraft, nil).Lines(2, 4).
							Placeholder(s.tr("编辑个人规则内容…", "Edit personal rule…")).
							Key(fmt.Sprintf("spers-in-%d", pr.LineIdx)).Style(
							style.Width(style.Fill), style.Padding(8, 10), style.Radius(cardLook.RField),
							style.Background(cardLook.Field), style.BorderWidth(1), style.BorderColor(cardLook.Divider),
							style.FontSize(12),
						)
						ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Justify(style.End)).Children(func() {
							s.consoleQuietBtn(fmt.Sprintf("spers-cancel-%d", pr.LineIdx), s.tr("取消", "Cancel"), func() {
								ve.rulesEditPersLine = -1
								s.invalidate()
							})
							s.consolePrimaryBtn(fmt.Sprintf("spers-save-%d", pr.LineIdx), s.tr("保存修改", "Save"), func() {
								updated := strings.TrimSpace(s.strSig("console:rule:persedit", &ve.rulesEditPersDraft).Peek())
								if updated == "" {
									return
								}
								if conflicts := memory.CheckRuleConflict(updated); len(conflicts) > 0 {
									s.viewsSetNotice(strings.Join(conflicts, "; "))
									return
								}
								nextBody := updatePersonalRuleLine(snap.Personal.Content, pr.LineIdx, updated)
								if _, err := s.mem.Write("user", "", nextBody); err != nil {
									s.viewsSetNotice(err.Error())
									return
								}
								ve.rulesEditPersLine = -1
								s.sess.scopeSent = false
								s.viewsSetNotice(s.tr("已更新个人规则至 USER.md", "Updated personal rule in USER.md"))
							})
						})
					} else {
						// Clickable body for quick inline editing
						ui.Column().Key(fmt.Sprintf("spers-body-%d", pr.LineIdx)).Style(
							style.Width(style.Fill), style.Gap(4), style.Cursor(style.CursorPointer),
						).Children(func() {
							if pr.Title != "" {
								ui.Text(pr.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
								if pr.Body != "" {
									ui.Text(pr.Body).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
								} else {
									ui.Text(s.tr("点击补充具体约束内容…", "Click to add details…")).Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
								}
							} else {
								ui.Text(pr.Body).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink))
							}
						}).OnClick(func() {
							ve.rulesEditPersLine = pr.LineIdx
							s.setStr("console:rule:persedit", &ve.rulesEditPersDraft, pr.CleanText)
							s.invalidate()
						})
					}
					ui.Spacer()
				})
			})
		}, nil)
	})
}

func (s *Shell) consoleSettingsConnectorsTab() {
	ia := iaExt(s)
	host := s.currentSurfaceHost()
	sub := ia.connSubTab
	if sub == "" {
		sub = "all"
	}

	// Persistent sub-view filter chips
	connSubIDs := []string{"all", "conns", "mcp"}
	connSubIdx := 0
	for i, id := range connSubIDs {
		if sub == id {
			connSubIdx = i
			break
		}
	}
	s.consoleFilterChips("cset-conn-sub", []string{
		s.tr("全部", "All"),
		s.tr("连接器", "Connectors"),
		"MCP",
	}, connSubIdx, func(i int) {
		ia.connSubTab = connSubIDs[i]
		ia.highlightSettingID = ""
		ia.lastBreadcrumbItem = ""
		s.invalidate()
	})

	if sub == "mcp" {
		s.renderSettingItem("mcp-list", host)
		return
	}

	s.renderSettingItem("conn-feishu", host)

	// Unified External MCP Servers section directly inside Settings -> Connectors
	if sub == "all" {
		s.renderSettingItem("mcp-list", host)
	}
}
