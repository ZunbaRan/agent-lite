package shell

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

const exploreCards = 8

type cardRecallScope struct {
	session, mounts, worktree string
}

func (s *Shell) currentRecallScope() cardRecallScope {
	mounts, worktree := s.sessionSigs(s.activeSession())
	return cardRecallScope{s.activeSessID(), mounts, worktree}
}

// Use the live desktop as the only index. Never retain titles, draft contents,
// clipboard text or fragment pointers in the switcher's navigation state.
func (s *Shell) canRecall(f *fragment, st Settings) bool {
	if f == nil || f.inBoard != "" || isSplashID(f.id) || slices.Contains(st.HiddenGroups, cardGroupFor(st, f.id)) {
		return false
	}
	if f.recallScope.session != "" && f.recallScope != s.currentRecallScope() {
		return false
	}
	id := strings.TrimPrefix(f.id, "surface:app:")
	if len(st.DisabledApps) > 0 && (slices.Contains(st.DisabledApps, id) || slices.Contains(st.DisabledApps, f.appKey()) || slices.Contains(st.DisabledApps, s.canonicalAppID(id))) {
		return false
	}
	if len(st.DisabledApps) > 0 && s.plugins != nil {
		if p, found := s.plugins.ByView(id); found && slices.Contains(st.DisabledApps, p.Manifest.PrimaryView) {
			return false
		}
	}
	if sid, ok := ParseSurfaceFragmentID(id); ok {
		if target, ok := strings.CutPrefix(sid, "module:"); ok {
			for _, page := range s.moduleRegistry().ActivePages() {
				if page.Module.ID+"/"+page.Page.ID == target {
					return !slices.Contains(st.DisabledApps, page.Module.ID)
				}
			}
			return false
		}
		if project, ok := strings.CutPrefix(sid, "project:"); ok {
			return slices.Contains(normalizedMounts(s.activeSession()), project)
		}
		if artID, ok := strings.CutPrefix(sid, "artifact:"); ok {
			if artID == "" || s.artifactSvc == nil {
				return false
			}
			a, err := s.artifactSvc.Get(artID)
			return err == nil && (a.SessionID == "" || a.SessionID == s.activeSessID())
		}
	}
	return true
}

// A breadcrumb ancestor is history, not another open tab.
func (s *Shell) recallListed(f *fragment, st Settings) bool {
	return s.canRecall(f, st) && (!f.parked() || !f.hierarchical() || f.page.pinned || f.stowed)
}

func (s *Shell) recallCount() int {
	if len(s.frags.open) == 0 {
		return 0
	}
	st := s.settings.get()
	n := 0
	for _, f := range s.frags.open {
		if s.recallListed(f, st) {
			n++
		}
	}
	return n
}

func (s *Shell) cardRecallButton(lite bool) {
	ui.Dynamic(func() {
		_ = s.revSig().Get()
		_ = s.themeSig().Get()
		n := s.recallCount()
		label := fmt.Sprintf(s.tr("卡片 %d", "Cards %d"), n)
		bg, fg := theme.SecContainer, theme.OnSecContainer
		if n == 0 {
			bg, fg = theme.SurfaceContainer, theme.Ink2
		}
		bottom := float32(0)
		if !lite {
			bottom = 5
		}
		ui.Row().Key("card-recall").Style(
			style.Height(26), style.Margin(0, 0, bottom, 0), style.Padding(0, 8), style.Radius(13),
			style.Gap(4), style.NoShrink(true), style.Align(style.Center),
			style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(label).Tooltip(s.tr("找回打开或收起的卡片", "Return to an open or stowed card")).Children(func() {
			ui.Icon(lucide.Layers()).Style(style.FontSize(13), style.TextColor(fg))
			ui.Text(label).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(fg), style.NoWrap(true))
		}).OnClick(func() { s.openExploreTab(exploreCards) })
	})
}

func (s *Shell) recallCard(inst string) {
	f := s.frags.byInst(inst)
	// An item may have closed, changed scope or been hidden since rendering.
	if !s.canRecall(f, s.settings.get()) {
		s.invalidate()
		return
	}
	s.hideExplore()
	s.focusCard(f)
}

func (s *Shell) recallItem(f *fragment) exploreActionItem {
	inst := f.inst
	app := s.canonicalAppID(strings.TrimPrefix(f.id, "surface:app:"))
	title, group := f.title(), ""
	switch {
	case f.pinnedCard != nil:
		app, group = "pinned", s.tr("对话卡片", "Chat cards")
		if strings.TrimSpace(title) == "" {
			title = s.tr("未命名卡片", "Untitled card")
		}
		title += " · " + f.opened.Format("15:04:05")
	case f.id == "surface:calendar":
		group = s.tr("日程", "Calendar")
		title = s.tr("总览", "Overview")
	case f.id == "calendar:gantt":
		group = s.tr("日程", "Calendar")
		title = fmt.Sprintf(s.tr("甘特图 · %d 天", "Gantt · %d days"), f.ganttDays())
	case f.id == "calendar:view":
		group = s.tr("日程", "Calendar")
		title = s.tr("月历 · ", "Month · ") + f.selectedCalDay(s.data.Now()).Format("2006-01-02")
	case f.id == "builtin:setting" || app == "settings" || strings.HasPrefix(f.id, "surface:setting"):
		app, group = "settings", s.tr("设置", "Settings")
	case strings.HasPrefix(f.id, "surface:artifact:"):
		app, group = "artifacts", s.tr("成果", "Artifacts")
	case strings.HasPrefix(f.id, "surface:module:"):
		app, _, _ = strings.Cut(strings.TrimPrefix(f.id, "surface:"), "/")
		if spec, ok := f.lookupOwnSurface(); ok {
			group = spec.Subtitle
		}
	case f.appKey() == "trace":
		group = s.tr("执行轨迹", "Trace")
	case f.id == "builtin:inbox":
		title = s.tr("收件箱", "Inbox")
	}
	if key := f.appKey(); key != "" {
		app = key
	}
	if group == "" && s.plugins != nil {
		if p, ok := s.plugins.ByView(f.id); ok && !p.Builtin {
			group = p.Manifest.Name
		}
	}
	if app == "" {
		app = f.id
	}
	badge := s.tr("已打开", "Open")
	if f.page.pane != nil && f.page.pane.detached {
		badge = s.tr("独立窗口", "Detached")
	}
	if f.parked() {
		badge = s.tr("标签页", "Tab")
	}
	if f.stowed || f.autoStow || (f.parked() && f.pane().current.autoStow) {
		badge = s.tr("已收起", "Stowed")
	}
	if f.page.pinned {
		badge = s.tr("已固定 · ", "Pinned · ") + badge
	}
	return exploreActionItem{
		key: "recall:" + inst, category: "recall", title: title, sub: group, recallGroup: app,
		badge: badge, seed: f.id, icon: s.appIcon(f.id), run: func() { s.recallCard(inst) },
	}
}

// Group by app in last-focus order. Freeze the order for this visit, so
// background opens cannot move a row out from underneath the pointer.
func (s *Shell) recallItems(q string) []exploreActionItem {
	if len(s.frags.open) == 0 {
		return nil
	}
	st := s.settings.get()
	cards := slices.Clone(s.frags.open)
	order := s.explore.cardOrder
	slices.SortStableFunc(cards, func(a, b *fragment) int {
		if a.page.pinned != b.page.pinned {
			if a.page.pinned {
				return -1
			}
			return 1
		}
		if order != nil {
			return cmp.Compare(order[b.inst], order[a.inst])
		}
		return cmp.Compare(b.z, a.z)
	})
	terms := strings.Fields(strings.ToLower(q))
	var groups []string
	var arrivals []exploreActionItem
	byApp := map[string][]exploreActionItem{}
	for _, f := range cards {
		if !s.recallListed(f, st) {
			continue
		}
		it := s.recallItem(f)
		text := strings.ToLower(it.title + " " + it.sub + " " + it.badge)
		if slices.ContainsFunc(terms, func(t string) bool { return !strings.Contains(text, t) }) {
			continue
		}
		if f.page.pinned {
			it.recallGroup = "pin:" + it.recallGroup
		}
		if order != nil && order[f.inst] == 0 && !f.page.pinned {
			// Keep new cards after all existing rows, including siblings of
			// an already visible app. Regroup them on the next visit.
			arrivals = append(arrivals, it)
			continue
		}
		if _, ok := byApp[it.recallGroup]; !ok {
			groups = append(groups, it.recallGroup)
		}
		byApp[it.recallGroup] = append(byApp[it.recallGroup], it)
	}
	var out []exploreActionItem
	for _, g := range groups {
		out = append(out, byApp[g]...)
	}
	return append(out, arrivals...)
}

func (s *Shell) recallList(q string) {
	items := s.recallItems(q)
	if len(items) == 0 {
		msg := s.tr("还没有打开的卡片", "No open cards")
		if q != "" {
			msg = s.tr("没有匹配的卡片", "No matching cards")
		}
		ui.Text(msg).Style(style.FontSize(14), style.TextColor(theme.Ink2), style.Padding(12))
	}
	ui.Column().Key("recall-list").Style(style.Gap(7)).Children(func() {
		for i, it := range items {
			bg := theme.SurfaceLowest
			if s.explore.sel == i {
				bg = theme.SecContainer
			}
			ui.Row().Key(it.key).Style(style.Background(bg), style.Align(style.Center), style.Padding(9, 12),
				style.Gap(10), style.Radius(14), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.SurfaceHigh)),
			).Role(ui.RoleButton).Label(it.title + " · " + it.badge).Children(func() {
				kit.CloverIcon("ico-"+it.key, theme.Seed(it.seed), it.icon, 26)
				if it.sub != "" && it.sub != it.title {
					ui.Text(it.sub+"  ›").Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
				}
				ui.Text(it.title).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
				statusPill(it.badge, theme.SurfaceContainer, theme.Ink2)
				ui.Icon(lucide.ChevronRight()).Style(style.FontSize(14), style.TextColor(theme.Ink3))
			}).OnClick(it.run)
		}
	})
	if q == "" {
		s.recallShortcuts(len(items) == 0)
	}
	ui.Row().Style(style.Gap(7), style.Wrap(true)).Children(func() {
		mini("recall-manage", s.tr("管理窗口布局", "Manage layout")).OnClick(func() { s.hideExplore(); s.openManage() })
		if q != "" {
			return
		}
		n := 0
		st := s.settings.get()
		for _, f := range s.frags.open {
			if s.showing(f) && s.canRecall(f, st) {
				n++
			}
		}
		if n == 0 {
			return
		}
		mini("recall-stow", fmt.Sprintf(s.tr("收起 %d 个卡片窗口", "Stow %d card windows"), n)).OnClick(func() { s.hideExplore(); s.stowCardWindows(false) })
		if s.panelShowing() {
			mini("recall-stow-chat", s.tr("连同对话一起收起", "Stow cards and chat")).OnClick(func() { s.hideExplore(); s.stowAll() })
		}
	})
}

// Only keep identifiers for built-in destinations. Never cache a fragment,
// query, draft, event, file name, preview or project in the closed list.
func (s *Shell) rememberClosed(f *fragment) {
	id := f.id
	if id == "builtin:setting" {
		id = settingPageID(f.params["key"])
	}
	switch {
	case f.appIsResult(), f.isSplashCard(), f.recallScope.session != "", !s.recallListed(f, s.settings.get()):
		return
	case strings.HasPrefix(id, "surface:setting:"), strings.HasPrefix(id, "surface:settings:"):
		if _, ok := s.LookupSurface(id); !ok {
			return
		}
	case id == "calendar:gantt", id == "surface:calendar":
	default:
		app := s.canonicalAppID(id)
		if app == "" || s.primaryViewFor(app) != id || strings.HasPrefix(f.appKey(), "plugin:") {
			return
		}
	}
	list := slices.DeleteFunc(s.frags.closed, func(v string) bool { return v == id })
	s.frags.closed = append([]string{id}, list[:min(4, len(list))]...)
}

func (s *Shell) recallShortcuts(empty bool) {
	seen := map[string]bool{}
	section := func(label string, ids []string) {
		var links []cardLink
		for _, id := range ids {
			if id == "" || seen[id] || s.frags.byID(id) != nil || !s.pageAllowed(id) {
				continue
			}
			f := &fragment{s: s, id: id}
			links = append(links, cardLink{id, f.title()})
			seen[id] = true
			if len(links) == 5 {
				break
			}
		}
		if len(links) == 0 {
			return
		}
		ui.Column().Style(style.Gap(6)).Children(func() {
			fine(label)
			ui.Row().Style(style.Wrap(true), style.Gap(6)).Children(func() {
				for _, c := range links {
					mini("resume-"+c.id, c.title).OnClick(func() {
						if !s.pageAllowed(c.id) {
							return
						}
						s.hideExplore()
						s.openFragment(c.id, nil, "user")
					})
				}
			})
		})
	}
	section(s.tr("最近关闭", "Recently closed"), s.frags.closed)
	if empty {
		var frequent []string
		for _, app := range s.settings.get().RecentApps {
			switch app {
			case "todo", "calendar", "timer", "note", "clip", "snippet", "reminder", "today", "settings", "inbox", "ideas", "bg-tasks":
				frequent = append(frequent, s.primaryViewFor(app))
			}
		}
		section(s.tr("常用应用", "Quick access"), append(frequent, "today:brief", "todo:list", "calendar:view", "reminder:list", "builtin:settings"))
	}
}

func (s *Shell) toolbarCardCount() {
	n := s.recallCount()
	text := countWord(n, "card", "cards")
	ui.Row().Key("toolbar-cards").Style(style.Padding(3, 6), style.Radius(9), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.White.Alpha(.15)))).Role(ui.RoleButton).Label(text).Children(func() {
		ui.Text(text).Style(style.FontSize(11.5), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(theme.White), style.NoWrap(true))
	}).OnClick(func() {
		if s.frags.pileExpanded != "" {
			s.collapseHandle()
		}
		s.openExploreTab(exploreCards)
	})
}
