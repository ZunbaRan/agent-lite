package shell

import (
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/botroster"
	"agentlite/internal/sandbox"
	"agentlite/internal/theme"
)

// ==================== ONE ANSWER TO "WHAT MAY THIS SESSION DO?" ====================

// EffectiveSessionPermission is the permission tier sessionID runs with. It is
// the only place that resolves it: the sandbox, the ACP runtime, the prompt's
// [session_context] and every chip read it here. inherited reports that the
// session has no tier of its own.
func (s *Shell) EffectiveSessionPermission(sessionID string) (mode sandbox.Mode, inherited bool) {
	if s == nil {
		return sandbox.ModeAutoSafe, true
	}
	return s.effectivePermission(s.sessionByID(sessionID))
}

func (s *Shell) effectivePermission(rec *SessionRecord) (mode sandbox.Mode, inherited bool) {
	if rec != nil {
		if strings.TrimSpace(rec.PermissionMode) != "" {
			return sandbox.ParseMode(rec.PermissionMode), false
		}
		// A Project's sessions run unattended: "approve local work" on this Mac
		// does not open them up, only a tier picked for the project does.
		if rec.RelationKind == RelProjectCoordinator || rec.RelationKind == RelProjectThread {
			return sandbox.ModeAutoSafe, true
		}
	}
	if s.settings != nil && s.settings.get().EffectiveAutoApproveLocal() {
		return sandbox.ModeFull, true
	}
	return sandbox.ModeAutoSafe, true
}

func permissionRank(m sandbox.Mode) int {
	switch m {
	case sandbox.ModeFull:
		return 2
	case sandbox.ModeAutoSafe:
		return 1
	}
	return 0
}

// projectThreadPermission is the tier a new thread of coord starts with: the
// Coordinator's, but never more than the session that spawned it has.
func (s *Shell) projectThreadPermission(coord *SessionRecord, callerSessionID string) sandbox.Mode {
	mode, _ := s.effectivePermission(coord)
	if id := strings.TrimSpace(callerSessionID); id != "" {
		if caller := s.sessionByID(id); caller != nil {
			if m, _ := s.effectivePermission(caller); permissionRank(m) < permissionRank(mode) {
				mode = m
			}
		}
	}
	return mode
}

// SetSessionPermissionMode gives sessionID a tier of its own, effective from
// its next tool call. Must be called on the UI thread.
func (s *Shell) SetSessionPermissionMode(sessionID string, mode sandbox.Mode) {
	id := normalizeSessID(sessionID)
	mode = sandbox.ParseMode(string(mode))
	rec := s.sessionByID(id)
	if rec == nil && id == mainSessionID {
		now := time.Now()
		s.sess.records = append([]SessionRecord{{
			ID: mainSessionID, Kind: "main", Title: s.tr("主工作区", "Main Workspace"), CreatedAt: now, UpdatedAt: now,
		}}, s.sess.records...)
		rec = s.sessionByID(id)
	}
	if rec == nil {
		return
	}
	if s.isCloudSession(rec) {
		s.consoleToast(s.cloudPermissionTip())
		return
	}
	before, _ := s.effectivePermission(rec)
	if rec.Kind == "bot" && rec.BotID != "" && s.botSvc != nil {
		// The roster owns a Bot's settings and writes them over its session.
		val := string(mode)
		if _, err := s.UpdateBotProfileAndSession(rec.BotID, botroster.UpdateBotPatch{PermissionMode: &val}); err != nil {
			s.consoleToast(s.tr("切换执行权限失败：", "Couldn't switch permission: ") + err.Error())
			return
		}
		rec = s.sessionByID(id)
	}
	if rec != nil {
		rec.PermissionMode = string(mode)
	}
	s.saveSessions()
	if permissionRank(mode) < permissionRank(before) {
		s.RevokeSandboxGrants(id)
	}
	s.SyncBackendsACPConfig()
	s.invalidate()
}

// ==================== CHIP ====================

// Where a permission chip sits, and so where its options open.
const (
	permAtChat      = "chat" // Board header
	permAtPanel     = "panel"
	permAtLite      = "lite"
	permAtWorkbench = "wb"
	permAtCoord     = "cp-main"
	permAtThread    = "cp-sub"
)

type permissionTier struct {
	mode       sandbox.Mode
	name, desc string
	icon       *ui.SVG
}

func (s *Shell) permissionTiers() []permissionTier {
	return []permissionTier{
		{sandbox.ModeAsk, s.tr("逐步确认", "Ask"),
			s.tr("写文件、跑命令前都先问你", "Asks before every write and command"), lucide.Lock()},
		{sandbox.ModeAutoSafe, s.tr("安全自动", "Auto-Safe"),
			s.tr("工作目录内自动执行，越界或高风险操作先问你", "Works freely in its folders, asks before anything outside or risky"), lucide.ShieldCheck()},
		{sandbox.ModeFull, "Full Access",
			s.tr("本机操作不再询问，仅拦截灾难性命令", "Never asks on this Mac; only catastrophic commands are blocked"), lucide.Zap()},
	}
}

func (s *Shell) permissionTier(mode sandbox.Mode) permissionTier {
	tiers := s.permissionTiers()
	for _, t := range tiers {
		if t.mode == mode {
			return t
		}
	}
	return tiers[0]
}

func (s *Shell) cloudPermissionTip() string {
	return s.tr("此会话在云端服务器的隔离沙箱中运行，本机执行权限不适用", "Runs in the server's isolated sandbox; permissions of this Mac don't apply")
}

// permPopOpen reports whether the options of the chip at anchor are open.
func (s *Shell) permPopOpen(anchor string) bool {
	return anchor != "" && iaExt(s).permPopAnchor == anchor
}

func (s *Shell) closePermPop() bool {
	was := iaExt(s).permPopAnchor != ""
	iaExt(s).permPopAnchor = ""
	return was
}

func (s *Shell) togglePermPop(anchor string) {
	open := s.permPopOpen(anchor)
	s.closeConsolePopovers()
	wb := wbExt(s)
	wb.modelPopOpen, wb.ctxPickerOpen, wb.ctxAutoOpened, wb.slashPopOpen, wb.slashAutoOpened = false, false, false, false, false
	cpUI(s).coordModelOpen = false
	if !open {
		iaExt(s).permPopAnchor = anchor
	}
	s.invalidate()
}

// permissionChip shows the tier sessID runs with and opens its options. On a
// cloud session it is a badge only. iconOnly, if set, hides the name.
func (s *Shell) permissionChip(anchor, sessID string, iconOnly func() bool) {
	rec := s.sessionByID(sessID)
	if rec != nil && rec.Kind == "bot_group" {
		return // each Bot in a room runs with a tier of its own
	}
	name := func(text string, fg style.Color) {
		label := func() {
			ui.Text(text).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
		}
		if iconOnly == nil {
			label()
			return
		}
		ui.Show(func() bool { return !iconOnly() }, label)
	}
	pill := style.Of(
		style.Height(24), style.Padding(0, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
		style.NoShrink(true),
	)
	if s.isCloudSession(rec) {
		lbl := s.tr("云端沙箱", "Cloud Sandbox")
		ui.Row().Key("perm-chip-"+anchor).Style(pill, style.Background(theme.SurfaceLow)).
			Role(ui.RoleImage).Label(lbl).Tooltip(s.cloudPermissionTip()).Children(func() {
			ui.Icon(lucide.Cloud()).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
			name(lbl, theme.Ink3)
		})
		return
	}
	mode, _ := s.effectivePermission(rec)
	tier := s.permissionTier(mode)
	bg, hover, fg := theme.SurfaceLow, theme.SurfaceHigh, theme.Ink2
	if mode == sandbox.ModeFull {
		bg, hover, fg = theme.WaitBg, theme.WaitBg, theme.WaitFg
	}
	if s.permPopOpen(anchor) {
		bg, hover, fg = theme.SecContainer, theme.SecContainer, theme.OnSecContainer
	}
	ui.Row().Key("perm-chip-"+anchor).KeepFocus().Style(pill,
		style.Background(bg), style.Hover(style.Background(hover)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(s.permissionChipLabel(tier)).
		Tooltip(s.permissionChipLabel(tier) + " · " + tier.desc).Children(func() {
		ui.Icon(tier.icon).Style(style.FontSize(12), style.TextColor(fg), style.NoShrink(true))
		name(tier.name, fg)
	}).OnClick(func() { s.togglePermPop(anchor) })
}

func (s *Shell) permissionChipLabel(t permissionTier) string {
	return s.tr("执行权限：", "Permission: ") + t.name
}

// permissionIconButton is the chip as a round button, for the Lite capsule.
func (s *Shell) permissionIconButton(anchor, sessID string, size float32) {
	rec := s.sessionByID(sessID)
	if rec != nil && rec.Kind == "bot_group" {
		return
	}
	if s.isCloudSession(rec) {
		ui.Box().Key("perm-chip-"+anchor).Style(style.Width(size), style.Height(size), style.NoShrink(true)).
			Role(ui.RoleImage).Label(s.tr("云端沙箱", "Cloud Sandbox")).Tooltip(s.cloudPermissionTip()).Children(func() {
			ui.Icon(lucide.Cloud()).Style(style.FontSize(13), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
		})
		return
	}
	mode, _ := s.effectivePermission(rec)
	tier := s.permissionTier(mode)
	st := iconStyle{size: size, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13,
		on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: s.permPopOpen(anchor)}
	if mode == sandbox.ModeFull && !st.isOn {
		st.isOn, st.on, st.onFg = true, theme.WaitBg, theme.WaitFg
	}
	iconBtn("perm-chip-"+anchor, s.permissionChipLabel(tier), tier.icon, st).KeepFocus().
		OnClick(func() { s.togglePermPop(anchor) })
}

// permissionOptions lists the three tiers for sessID; picking one applies it
// and closes them.
func (s *Shell) permissionOptions(anchor, sessID string) {
	mode, inherited := s.EffectiveSessionPermission(sessID)
	for _, t := range s.permissionTiers() {
		on := t.mode == mode
		bg, hover, fg, sub := style.Transparent, theme.SurfaceHigh, theme.Ink, theme.Ink3
		if on {
			bg, hover, fg, sub = theme.SecContainer, theme.SecContainer, theme.OnSecContainer, theme.OnSecContainer
		}
		ui.Row().Key(anchor+"-perm-"+string(t.mode)).KeepFocus().Style(
			style.Width(style.Fill), style.Padding(7, 10), style.Radius(10), style.Gap(9), style.Align(style.Center),
			style.Background(bg), style.Hover(style.Background(hover)), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(t.name + " · " + t.desc).Children(func() {
			icon := fg
			if t.mode == sandbox.ModeFull {
				icon = theme.WaitFg
			}
			ui.Icon(t.icon).Style(style.FontSize(14), style.TextColor(icon), style.NoShrink(true))
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(t.name).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
					if on && inherited {
						ui.Text(s.tr("默认", "Default")).Style(style.FontSize(10), style.TextColor(sub), style.SingleLine(true))
					}
				})
				ui.Text(t.desc).Style(style.FontSize(11), style.LineHeight(1.35), style.TextColor(sub))
			})
			if on {
				ui.Icon(lucide.Check()).Style(style.FontSize(13), style.TextColor(fg), style.NoShrink(true))
			}
		}).OnClick(func() {
			s.closePermPop()
			s.SetSessionPermissionMode(sessID, t.mode)
			if anchor == permAtWorkbench {
				s.wbAppendLog("info", "permission_mode -> "+string(t.mode))
			}
			s.invalidate()
		})
	}
}

// permissionPopover floats the options, placed by at.
func (s *Shell) permissionPopover(anchor, sessID string, at style.Attr) {
	ui.Column().Key(anchor+"-perm-pop").Role(ui.RoleGroup).Label(s.tr("执行权限", "Permission")).Style(
		style.Padding(6), style.Gap(2), style.Radius(16), style.Overflow(style.Scroll),
		style.Background(theme.SurfaceContainer), style.Shadow(theme.PopShadow), at,
	).OnClick(func() {}).Children(func() { s.permissionOptions(anchor, sessID) })
}

// permissionCard is the options as a card in the flow, for the windows too
// small to float them over: the Panel and Lite.
func (s *Shell) permissionCard(anchor, sessID string, margin style.Attr) {
	ui.Column().Key(anchor+"-perm-pop").Role(ui.RoleGroup).Label(s.tr("执行权限", "Permission")).Style(
		margin, style.Padding(6), style.Gap(2), style.Radius(16), style.NoShrink(true),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline), style.Shadow(theme.Elev2),
	).Children(func() { s.permissionOptions(anchor, sessID) })
}
