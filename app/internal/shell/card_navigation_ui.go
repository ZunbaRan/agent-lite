package shell

import (
	"slices"
	"strings"

	"agentlite/internal/theme"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

type cardLink struct{ id, title string }

func (f *fragment) settingLocation() (tab, item string) {
	if f.id == "builtin:setting" {
		item = normalizeSettingItemID(normalizeSettingKey(f.params["key"]))
	}
	if sid, ok := ParseSurfaceFragmentID(f.id); ok {
		if cat, ok := strings.CutPrefix(sid, "settings:"); ok {
			return cat, ""
		}
		if key, ok := strings.CutPrefix(sid, "setting:"); ok {
			item = key
		}
	}
	if item != "" {
		if spec, ok := f.lookupOwnSurface(); ok {
			return spec.Category, item
		}
		for _, d := range f.s.consoleSettingCatalog() {
			if d.ID == item {
				return d.Tab, item
			}
		}
	}
	return "", item
}

// The hierarchy comes from app registration, never from the user's click path.
func (f *fragment) cardPath() []cardLink {
	s := f.s
	here := cardLink{f.id, f.title()}
	switch f.appKey() {
	case "calendar":
		home := cardLink{"calendar:view", s.tr("日程", "Calendar")}
		if f.id == "calendar:view" {
			here.title = s.tr("月历", "Month")
		}
		if f.id == "calendar:gantt" {
			here.title = s.tr("甘特图", "Gantt")
		}
		if f.id == "surface:calendar" {
			here.title = s.tr("总览", "Overview")
		}
		route := []cardLink{home, here}
		if f.page.event != "" {
			route = append(route, cardLink{"", s.tr("日程详情", "Event details")})
		}
		return route
	case "trace":
		root := cardLink{"builtin:trace", s.tr("执行轨迹", "Trace")}
		if f.id == root.id {
			return []cardLink{root}
		}
		if f.id == "builtin:diff" && s.frags.byID("builtin:detail") != nil && s.trace.detail == s.trace.diff {
			return []cardLink{root, {"builtin:detail", s.tr("详情", "Details")}, here}
		}
		return []cardLink{root, here}
	case "settings":
		root := cardLink{"builtin:settings", s.tr("设置", "Settings")}
		if f.id == root.id {
			return []cardLink{root}
		}
		parts := []cardLink{root}
		tab, item := f.settingLocation()
		if tab != "" {
			parts = append(parts, cardLink{SurfaceFragmentID("settings:" + tab), s.settingsTabLabel(tab)})
		}
		if item != "" || tab == "" {
			parts = append(parts, here)
		}
		return parts
	}
	if strings.HasPrefix(f.id, "surface:module:") {
		if spec, ok := f.lookupOwnSurface(); ok {
			mod, _, _ := strings.Cut(spec.TargetParam, "/")
			for _, page := range s.moduleRegistry().ActivePages() {
				if page.Module.ID == mod {
					rootID := SurfaceFragmentID("module:" + mod + "/" + page.Page.ID)
					if rootID == f.id || strings.EqualFold(page.Module.Name, here.title) {
						return []cardLink{here}
					}
					return []cardLink{{rootID, page.Module.Name}, here}
				}
			}
		}
	}
	if s.plugins != nil {
		if p, ok := s.plugins.ByView(f.id); ok && !p.Builtin {
			for _, cap := range p.Manifest.Capabilities {
				if (cap.Fragment == f.id || cap.ID == f.id) && cap.Label != "" {
					here.title = cap.Label
					break
				}
			}
			if p.Manifest.PrimaryView != "" && p.Manifest.PrimaryView != f.id {
				return []cardLink{{p.Manifest.PrimaryView, p.Manifest.Name}, here}
			}
		}
	}
	return []cardLink{here}
}

func (f *fragment) pageLinks() []cardLink {
	s := f.s
	var items []cardLink
	add := func(id, title string) {
		if id == "" || title == "" || slices.ContainsFunc(items, func(c cardLink) bool { return c.id == id }) {
			return
		}
		if !s.pageAllowed(id) {
			return
		}
		items = append(items, cardLink{id, title})
	}
	switch f.appKey() {
	case "calendar":
		add("calendar:view", s.tr("月历", "Month"))
		add("calendar:gantt", s.tr("甘特图", "Gantt"))
		if s.frags.byID("surface:calendar") != nil {
			add("surface:calendar", s.tr("总览", "Overview"))
		}
	case "trace":
		add("builtin:trace", s.tr("执行轨迹", "Trace"))
		add("builtin:tools", s.tr("工具与钩子", "Tools & hooks"))
	case "settings":
		tab, _ := f.settingLocation()
		if tab == "" {
			for _, cat := range canonicalSettingsCategories {
				add(SurfaceFragmentID("settings:"+cat), s.settingsTabLabel(cat))
			}
		} else {
			for _, d := range s.consoleSettingCatalog() {
				if d.Tab == tab {
					add(SurfaceFragmentID("setting:"+d.ID), d.Title)
				}
			}
		}
	default:
		if strings.HasPrefix(f.appKey(), "module:") {
			for _, pg := range s.moduleRegistry().ActivePages() {
				if f.appKey() == "module:"+pg.Module.ID {
					add(SurfaceFragmentID(f.appKey()+"/"+pg.Page.ID), pg.Page.Title)
				}
			}
		} else if s.plugins != nil {
			if p, ok := s.plugins.ByView(f.id); ok && !p.Builtin {
				add(p.Manifest.PrimaryView, p.Manifest.Name)
				for _, c := range p.Manifest.Capabilities {
					if v, ok := s.plugins.ByView(c.Fragment); ok && v.Manifest.ID == p.Manifest.ID {
						add(c.Fragment, c.Label)
					}
				}
			}
		}
	}
	return items
}

func (f *fragment) togglePageMenu(menu string) {
	if f.page.menu == menu {
		menu = ""
	}
	f.page.menu = menu
	f.s.invalidate()
}

func (s *Shell) requestPageClose(f *fragment) {
	if f.page.event != "" {
		f.travel(false)
		return
	}
	if f.hasPageDraft() {
		f.page.menu = "confirm"
		s.invalidate()
		return
	}
	s.closeFragment(f, "user")
}

func (f *fragment) navArrows() {
	s := f.s
	for _, forward := range []bool{false, true} {
		dst, _ := f.nextVisit(forward)
		if !forward && f.page.event != "" {
			dst = f
		}
		if forward && f.page.resumeEvent != "" {
			dst = f
		}
		if dst == nil {
			continue
		}
		label, icon, key := s.tr("返回 ", "Back to "), lucide.ArrowLeft(), "page-back"
		if forward {
			label, icon, key = s.tr("前进 ", "Forward to "), lucide.ArrowRight(), "page-next"
		}
		name := dst.title()
		if forward && f.page.resumeEvent != "" {
			name = s.tr("日程详情", "Event details")
		}
		iconBtn(key, label+name, icon, iconStyle{size: 23, iconPx: 14, fg: theme.Ink2, hover: theme.SurfaceHigh}).OnClick(func() { f.travel(forward) })
	}
}

func (f *fragment) pageTitle() {
	s := f.s
	path := f.cardPath()
	width := f.liveSizeSig().Peek()[0]
	if width == 0 {
		width, _ = cardSize(f.id)
	}
	compact := width < 430 && len(path) > 2
	ui.Row().Key("page-path").Style(style.Grow(1), style.MinWidth(0), style.Gap(3), style.Align(style.Center)).Children(func() {
		for i, c := range path {
			if width < 360 && len(path) > 2 && i == 0 {
				continue
			}
			if i > 0 && !(width < 360 && len(path) > 2 && i == 1) {
				ui.Icon(lucide.ChevronRight()).Style(style.FontSize(10), style.TextColor(theme.Ink3))
			}
			if i == len(path)-1 {
				ui.Text(c.title).Key("page-current").Style(style.Font(theme.Display), style.FontWeight(600), style.FontSize(14), style.TextColor(theme.Ink), style.MinWidth(0), style.SingleLine(true)).Tooltip(c.title)
				break
			}
			label := c.title
			folded := compact && i != 0
			if folded {
				label = "…"
			}
			ui.Box().Key("path-"+c.id+"-"+c.title).Style(style.Padding(4, 2), style.Radius(6), style.Cursor(style.CursorPointer), style.Hover(style.Background(theme.SurfaceHigh)), style.NoShrink(true)).Role(ui.RoleButton).Focusable().Label(c.title).Tooltip(c.title).Children(func() {
				ui.Text(label).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
			}).OnClick(func() {
				if folded {
					f.togglePageMenu("path")
					return
				}
				if f.page.event != "" && c.id == f.id {
					f.travel(false)
					return
				}
				f.visit(c.id)
			})
		}
		if f.appKey() == "settings" || (f.appKey() != "" && len(f.pageLinks()) > 1) {
			iconBtn("page-choices", s.tr("切换页面", "Switch page"), lucide.ChevronDown(), iconStyle{size: 20, iconPx: 13, fg: theme.Ink2, hover: theme.SurfaceHigh}).OnClick(func() { f.togglePageMenu("pages") })
		}
	})
}

func (f *fragment) pageActions() {
	s := f.s
	if f.appIsResult() {
		return
	}
	iconBtn("page-menu", s.tr("卡片操作", "Card actions"), lucide.Ellipsis(), iconStyle{size: 24, iconPx: 15, fg: theme.Ink2, hover: theme.SurfaceHigh}).OnClick(func() { f.togglePageMenu("actions") })
}

// Keep transient actions out of the page layout. Only long lists of destinations
// scroll. The transparent layer consumes the first click outside the popover.
func (f *fragment) pageMenu() {
	menu := f.page.menu
	if menu == "" {
		return
	}
	s := f.s
	ui.Box().Key("dismiss-page-menu").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0), style.ZIndex(70)).OnClick(func() { f.togglePageMenu(menu) })
	placement := style.Right(28)
	if menu == "pages" || menu == "path" {
		placement = style.Left(18)
	}
	ui.Column().Key("page-menu-"+menu).Style(style.Position(style.Absolute), style.Top(39), placement, style.ZIndex(71),
		style.Width(194), style.Padding(5), style.Radius(13), style.Shadow(theme.Elev2), style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Ink.Alpha(.10))).Children(func() {
		item := func(key, title string, icon *ui.SVG, run func()) {
			ui.Row().Key(key).Style(style.Align(style.Center), style.Gap(9), style.Height(28), style.Padding(0, 9), style.Radius(8), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Focusable().Label(title).Children(func() {
				if icon != nil {
					ui.Icon(icon).Style(style.FontSize(14), style.TextColor(theme.Ink2))
				}
				ui.Text(title).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.MinWidth(0), style.SingleLine(true)).Tooltip(title)
			}).OnClick(func() { f.page.menu = ""; run(); s.invalidate() })
		}
		switch menu {
		case "confirm":
			fine(s.tr("当前页还有未保存的输入", "Unsaved changes"))
			item("cancel", s.tr("继续编辑", "Keep editing"), lucide.Pencil(), func() {})
			item("keep", s.tr("保留草稿并收起", "Keep draft and stow"), lucide.PanelTopClose(), func() { s.stowPage(f) })
			item("discard", s.tr("放弃草稿并关闭", "Discard and close"), lucide.Trash(), func() { s.closeFragment(f, "user") })
		case "path", "pages":
			links := f.pageLinks()
			if menu == "path" {
				links = f.cardPath()
			}
			list := func() {
				for _, c := range links {
					if c.id == "" || !s.pageAllowed(c.id) {
						continue
					}
					var icon *ui.SVG
					if (c.id == f.id || s.frags.byID(c.id) == f) && f.page.event == "" {
						icon = lucide.Check()
					}
					item("page-"+c.id+"-"+c.title, c.title, icon, func() {
						if c.id == f.id && f.page.event != "" {
							f.travel(false)
						} else {
							f.visit(c.id)
						}
					})
				}
			}
			limit := min(8, max(3, (f.liveSizeSig().Peek()[1]-65)/28))
			if len(links) > limit {
				ui.ScrollView().Key("page-list").Style(style.Height(float32(limit * 28))).Children(func() { ui.Column().Children(list) })
			} else {
				list()
			}
		case "actions":
			if f.pane().detached && s.mainSibling(f) != nil {
				item("merge", s.tr("合并回", "Merge into ")+f.cardPath()[0].title, lucide.Combine(), func() { s.mergePage(f) })
			} else if len(f.peers()) > 0 || f.splitCompanion() != "" {
				item("detach", s.tr("独立打开", "Open separately"), lucide.ArrowUpRight(), func() { s.detachPage(f, nil) })
			}
			pin, icon := s.tr("在卡片列表中置顶", "Pin to top of cards"), lucide.Pin()
			if f.page.pinned {
				pin, icon = s.tr("取消置顶", "Unpin"), lucide.PinOff()
			}
			item("pin", pin, icon, func() { f.page.pinned = !f.page.pinned })
			open, stowed := s.siblingStates(f)
			stow := s.tr("收起卡片", "Stow card")
			if open || stowed {
				stow = s.tr("收起当前页", "Stow this page")
			}
			item("stow", stow, lucide.PanelTopClose(), func() { s.stowPage(f) })
			if open || stowed {
				ui.Box().Style(style.Margin(3, 7), style.Height(1), style.Background(theme.Ink.Alpha(.10)))
				if open {
					item("stow-app", s.tr("收起整个应用", "Stow app"), lucide.LayersArrowDown(), func() { s.stowApp(f, true) })
				}
				if stowed {
					item("restore-app", s.tr("恢复已收起的页面", "Restore stowed pages"), lucide.LayersArrowUp(), func() { s.stowApp(f, false) })
				}
			}
		}
	})
}

func (f *fragment) pageTabs() {
	s := f.s
	if f.appKey() == "" || f.hierarchical() || f.page.event != "" {
		return
	}
	links := f.pageLinks()
	if len(links) < 2 {
		return
	}
	ui.Row().Key("page-tabs").Style(style.Margin(0, 12, 3, 12), style.Gap(4), style.Padding(3), style.Background(theme.SurfaceLow), style.Radius(12), style.NoShrink(true), style.Wrap(true)).Children(func() {
		for _, c := range links {
			current := c.id == f.id
			bg, fg := style.Transparent, theme.Ink2
			if current {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}
			label := c.title
			if target := s.frags.byID(c.id); target != nil && target.page.pane != f.page.pane {
				label += " ↗"
			}
			tab := ui.Row().Key("tab-"+c.id).Style(style.Grow(1), style.Padding(5, 12), style.Radius(10), style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.Align(style.Center)).Role(ui.RoleTab).Checked(current).Focusable().Label(label)
			tab.Children(func() {
				ui.Text(label).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.Margin(style.AutoMargin), style.SingleLine(true))
			})
			f.bindTabDrag(tab, c.id)
		}
	})
}

func (f *fragment) bindTabDrag(tab ui.Element, id string) {
	s := f.s
	g := &f.page.gesture
	tab.OnPointer(func(e ui.PointerEvent) {
		if e.Button != 0 {
			return
		}
		switch e.Kind {
		case ui.PointerPress:
			*g = tabGesture{id: id, start: e.Window}
		case ui.PointerCancel:
			*g = tabGesture{}
		case ui.PointerRelease:
			if g.id != id {
				return
			}
			dx, dy := e.Window.X-g.start.X, e.Window.Y-g.start.Y
			if dx*dx+dy*dy < 28*28 {
				return
			}
			g.dragged = true
			at := mygo.Point{X: int(e.Window.X), Y: int(e.Window.Y)}
			if f.win != nil {
				b := f.win.Bounds()
				at.X += b.X
				at.Y += b.Y
			}
			target := s.frags.byID(id)
			if target == nil {
				target = f.visit(id)
			}
			if target == nil {
				return
			}
			if target.pane().detached {
				s.dropOnSibling(target, at)
				return
			}
			s.detachPage(target, &at)
		}
	}).OnClick(func() {
		if g.id != id || !g.dragged {
			f.visit(id)
		}
		*g = tabGesture{}
	})
}

func (s *Shell) dropOnSibling(f *fragment, pt mygo.Point) bool {
	other := s.mainSibling(f)
	if other == nil || !s.showing(other) || other.placed == nil {
		return false
	}
	r := *other.placed
	if pt.X < r.X || pt.X > r.X+r.Width || pt.Y < r.Y || pt.Y > r.Y+90 {
		return false
	}
	s.mergePage(f)
	return true
}
