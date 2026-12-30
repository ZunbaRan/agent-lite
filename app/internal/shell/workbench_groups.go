package shell

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
)

// ==================== WORKBENCH SESSIONS BY FOLDER ====================

// workbenchGroup is the workbench sessions of one local folder.
type workbenchGroup struct {
	key    string // device (when it is not this one) and path
	path   string
	device string // name of another device the folder is on
	label  string // the folder's name, with its parent when two share one
	unread int
	items  []SessionRecord
}

// workbenchFolder is the folder a workbench session works in, "" when it uses
// the default workspace. It reads no file system: it runs for every row.
func (s *Shell) workbenchFolder(rec *SessionRecord) string {
	for _, dir := range []string{rec.WorkDir, s.bizWorkbenchDir(rec.ID), rec.WorktreePath} {
		if dir = strings.TrimSpace(dir); dir != "" {
			return filepath.Clean(dir)
		}
	}
	return ""
}

// groupWorkbenches splits sessions, newest first, into those without a folder
// and one group per folder, the group with the latest activity first. place
// returns a session's folder and, for one on another device, that device.
func groupWorkbenches(recs []SessionRecord, place func(*SessionRecord) (path, deviceID, deviceName string)) (loose []SessionRecord, groups []workbenchGroup) {
	index := map[string]int{}
	for _, rec := range recs {
		path, devID, devName := place(&rec)
		if path == "" {
			loose = append(loose, rec)
			continue
		}
		key := devID + "|" + path
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			groups = append(groups, workbenchGroup{key: key, path: path, device: devName, label: folderBase(path)})
		}
		groups[i].items = append(groups[i].items, rec)
		if rec.Unread {
			groups[i].unread++
		}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		return groups[i].items[0].UpdatedAt.After(groups[j].items[0].UpdatedAt)
	})
	names := map[string]int{}
	for _, g := range groups {
		names[g.label]++
	}
	for i := range groups {
		g := &groups[i]
		if names[g.label] > 1 {
			if parent := folderBase(filepath.Dir(g.path)); parent != g.label {
				g.label += " — " + parent
			}
		}
		if g.device != "" {
			g.label += " · " + g.device
		}
	}
	return loose, groups
}

// folderBase is the last element of a path of any device, so a Windows path
// is cut on a Mac too.
func folderBase(path string) string {
	trimmed := strings.TrimRight(path, `/\`)
	if i := strings.LastIndexAny(trimmed, `/\`); i >= 0 {
		trimmed = trimmed[i+1:]
	}
	if trimmed == "" {
		return path
	}
	return trimmed
}

// renderWorkbenchList draws the sessions under the 工作台 header: those
// without a folder first, then a collapsible group per folder.
func (s *Shell) renderWorkbenchList(recs []SessionRecord, q string) {
	self := ""
	for i := range recs {
		if recs[i].BoundDevice != "" {
			if dev := s.connectedDevice(); dev != nil {
				self = dev.DeviceIdentity().DeviceID
			}
			break
		}
	}
	loose, groups := groupWorkbenches(recs, func(rec *SessionRecord) (string, string, string) {
		path := s.workbenchFolder(rec)
		if rec.BoundDevice == "" || rec.BoundDevice == self {
			return path, "", ""
		}
		return path, rec.BoundDevice, s.boundDeviceName(rec)
	})
	s.unfoldActiveWorkbench(groups)

	ui.Column().Key("c-wb-items").Style(style.Padding(1, 0, 3, 18), style.Gap(2)).Children(func() {
		for _, rec := range loose {
			s.renderWorkbenchRow(rec, q)
		}
		for _, g := range groups {
			open := q != "" || !s.console.wbFolded[g.key]
			s.renderWorkbenchGroupHeader(g, open)
			if open {
				ui.Column().Key("c-wbg-items-"+g.key).Style(style.Padding(0, 0, 2, 12), style.Gap(2)).Children(func() {
					for _, rec := range g.items {
						s.renderWorkbenchRow(rec, q)
					}
				})
			}
		}
	})
}

// unfoldActiveWorkbench opens the group of a session once when it becomes the
// active one. The user can fold the group again and it stays folded.
func (s *Shell) unfoldActiveWorkbench(groups []workbenchGroup) {
	active := s.sess.activeID
	if active == s.console.wbFoldSeen {
		return
	}
	s.console.wbFoldSeen = active
	for _, g := range groups {
		for _, rec := range g.items {
			if rec.ID == active {
				delete(s.console.wbFolded, g.key)
				return
			}
		}
	}
}

func (s *Shell) renderWorkbenchGroupHeader(g workbenchGroup, open bool) {
	accent := s.consoleAccent()
	toggle := func() {
		if s.console.wbFolded == nil {
			s.console.wbFolded = map[string]bool{}
		}
		if s.console.wbFolded[g.key] {
			delete(s.console.wbFolded, g.key)
		} else {
			s.console.wbFolded[g.key] = true
		}
		s.invalidate()
	}
	ui.Row().Key("c-wbg-hd-"+g.key).Group().Style(
		style.Padding(0, 6, 0, 0), style.Radius(999), style.Gap(2), style.Align(style.Center),
		style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).OnClick(toggle).Children(func() {
		ui.Row().Key("c-wbg-toggle").Style(
			style.Grow(1), style.MinWidth(0), style.Gap(6), style.Align(style.Center),
			style.Padding(4, 4, 4, 8), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("文件夹 %s", "Folder %s"), g.label)).Tooltip(g.path).Children(func() {
			ico := lucide.Folder()
			if open {
				ico = lucide.FolderOpen()
			}
			ui.Icon(ico).Style(style.FontSize(12), style.TextColor(theme.Ink3), style.NoShrink(true))
			ui.Text(g.label).Style(
				style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink3),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			if !open {
				ids := make([]string, 0, len(g.items))
				for _, rec := range g.items {
					ids = append(ids, rec.ID)
				}
				s.renderCollapsedRunningBadge("c-wbg-running-"+g.key, s.runningCountAmong(ids))
			}
			if !open && g.unread > 0 {
				ui.Box().Key("c-wbg-unread").Style(
					style.Padding(1, 6), style.Radius(999), style.Background(accent.Container), style.NoShrink(true),
				).Children(func() {
					ui.Text(fmt.Sprint(g.unread)).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(accent.OnContainer))
				})
			}
		}).OnClick(toggle)
		if g.device == "" { // the folder of another device cannot be opened here
			ui.Box().Key("c-wbg-new").Style(
				style.Width(20), style.Height(20), style.Radius(999),
				style.Opacity(0), style.GroupHover(style.Opacity(1)),
				style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("在 %s 中新建工作台", "New workbench in %s"), g.label)).Children(func() {
				ui.Icon(iconPlus).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			}).OnClick(func() { s.openNewWorkbenchModal(g.path) })
		}
		chev := iconNext
		if open {
			chev = lucide.ChevronDown()
		}
		ui.Box().Key("c-wbg-chev").Style(
			style.Width(18), style.Height(18), style.Radius(999), style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Children(func() {
			ui.Icon(chev).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
		}).OnClick(toggle)
	})
}

// renderWorkbenchRow draws one workbench session of the subrail, or its rename
// field, followed by its child sessions.
func (s *Shell) renderWorkbenchRow(wb SessionRecord, q string) {
	accent := s.consoleAccent()
	active := s.sess.activeID == wb.ID
	renaming := s.console.renamingSessID == wb.ID
	bg, fg := style.Transparent, theme.Ink2
	if active {
		bg, fg = theme.SecContainer, theme.OnSecContainer
	}
	wbShared := len(normalizedMounts(&wb)) > 0

	if renaming {
		saveRename := func() {
			val := strings.TrimSpace(s.strSig("console:wb-rename", &s.console.renameDraft).Peek())
			if val == "" {
				val = strings.TrimSpace(s.console.renameDraft)
			}
			if val != "" {
				s.renameWorkbenchSession(wb.ID, val)
			} else {
				s.console.renamingSessID = ""
				s.invalidate()
			}
		}
		ui.Row().Key("c-wbs-renrow-"+wb.ID).Style(
			style.Padding(4, 6), style.Radius(10), style.Gap(4), style.Align(style.Center),
			style.Background(theme.SurfaceContainer),
		).Children(func() {
			s.bindInput("console:wb-rename", &s.console.renameDraft, nil).
				Placeholder(s.tr("新名称…", "New name…")).
				OnSubmit(saveRename).
				Key("c-wb-ren-in-"+wb.ID).
				Style(
					style.Grow(1), style.MinWidth(0), style.Height(24), style.Padding(0, 6),
					style.Radius(6), style.FontSize(12), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(accent.Primary),
				)
			ui.Box().Key("c-wbs-ren-ok-"+wb.ID).Style(
				style.Width(20), style.Height(20), style.Radius(999),
				style.Background(accent.Primary), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("保存名称", "Save name")).Children(func() {
				ui.Icon(iconCheck).Style(style.FontSize(11), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
			}).OnClick(saveRename)
			ui.Box().Key("c-wbs-ren-x-"+wb.ID).Style(
				style.Width(20), style.Height(20), style.Radius(999),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("取消重命名", "Cancel rename")).Children(func() {
				ui.Icon(iconClose).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				s.console.renamingSessID = ""
				s.invalidate()
			})
		})
		return
	}

	openWB := func() {
		s.switchSession(wb.ID)
		s.consoleSwitchView(cViewChat)
		s.wbInvalidateGitCache()
		s.refreshWorkbenchDiff()
	}
	wbSlot := s.registerQuickSidebarTarget(wb.ID)
	wbRow := ui.Row().Key("c-wbs-"+wb.ID).Group().Style(
		style.Padding(0, 6, 0, 0), style.Radius(999), style.Gap(2), style.Align(style.Center),
		style.Background(bg), style.Hover(style.Background(func() style.Color {
			if active {
				return bg
			}
			return theme.SurfaceHigh
		}())),
		style.Cursor(style.CursorPointer),
		staggeredSidebarRowMotion(0),
	).OnClick(openWB)
	s.attachSidebarLamp("sr:wb:"+wb.ID, 999, wbRow)
	wbRow.Children(func() {
		ui.Row().Key("c-wbs-open-"+wb.ID).Style(
			style.Grow(1), style.MinWidth(0), style.Gap(5), style.Align(style.Center),
			style.Padding(6, 4, 6, 10), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(wb.Title).Children(func() {
			ui.Text(wb.Title).Style(
				style.FontSize(12.5), style.FontWeight(func() style.Weight {
					if active {
						return 600
					}
					return 500
				}()), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			s.renderSessionBadge(&wb)
			s.renderRowLiveDot(wb.ID)
			if wbShared {
				ui.Box().Key("c-th-shared-"+wb.ID).Style(
					style.Width(6), style.Height(6), style.Radius(3),
					style.Background(theme.Seed(theme.SeedTeal).Primary), style.NoShrink(true),
				).Tooltip(s.tr("已关联项目空间", "Linked to project"))
			}
			if wb.Unread {
				ui.Box().Key("c-th-unread-"+wb.ID).Style(
					style.Width(6), style.Height(6), style.Radius(3),
					style.Background(accent.Primary), style.NoShrink(true),
				)
			}
		}).OnClick(openWB)

		ui.Box().Key("c-wbs-ren-"+wb.ID).Style(
			style.Width(20), style.Height(20), style.Radius(999),
			style.Opacity(0), style.GroupHover(style.Opacity(1)),
			style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("重命名工作台 %s", "Rename workbench %s"), wb.Title)).Tooltip(s.tr("重命名", "Rename")).Children(func() {
			ui.Icon(lucide.Pencil()).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			s.console.renamingSessID = wb.ID
			s.setStr("console:wb-rename", &s.console.renameDraft, wb.Title)
			s.invalidate()
		})
		s.renderHoldCmdBadge(wbSlot)
		wbConfirmKey := "wb:" + wb.ID
		if !s.isDeleteConfirmArmed(wbConfirmKey) {
			ui.Box().Key("c-wbs-del-"+wb.ID).Style(
				style.Width(20), style.Height(20), style.Radius(999),
				style.Opacity(0), style.GroupHover(style.Opacity(1)),
				style.Hover(style.Opacity(1), style.Background(theme.SurfaceContainer)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(fmt.Sprintf(s.tr("删除工作台 %s", "Delete workbench %s"), wb.Title)).Tooltip(s.tr("删除", "Delete")).Children(func() {
				ui.Icon(iconTrash).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				s.armDeleteConfirm(wbConfirmKey)
			})
		}
	})
	if s.isDeleteConfirmArmed("wb:" + wb.ID) {
		s.renderSidebarDeleteConfirmBar("c-wbs-del-"+wb.ID, s.worktreeDeleteWarning(wb), func() {
			s.console.deleteConfirmKey = ""
			backupPath, err := s.deleteWorkbenchSession(wb.ID)
			if err != nil {
				s.consoleToast(s.tr("删除工作台失败：", "Failed to delete workbench: ") + err.Error())
				return
			}
			if backupPath != "" {
				s.consoleToast(fmt.Sprintf(s.tr("已删除工作台（未提交改动已备份至 %s）", "Workbench deleted (backup saved: %s)"), backupPath))
			} else {
				s.consoleToast(s.tr("已删除工作台会话", "Workbench deleted"))
			}
		})
	}
	s.renderSidebarChildTree(wb.ID, 1, q)
}
