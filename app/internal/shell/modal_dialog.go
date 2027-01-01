package shell

import (
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

// ==================== MODAL DIALOG CARD (弹窗卡片) ====================
//
// Creating or adding something never pushes the page down. A "+ 新…" or
// "+ 添加…" button opens a centred dialog card over the view it belongs to
// (or the view's side inspector, where it has one), and the list under it
// does not move by a pixel.
//
// A view asks for its dialog where the form used to be drawn, with
// consoleModalDialog. The dialog is not drawn there: it waits until the
// nearest host around it (a view's root, which has Position Relative, built
// with consoleModalRoot) has drawn its page, and is drawn there as an
// overlay. So a form deep inside a scroll view still covers the whole pane.
// Asked for outside every host (a floating card's reactive body, a view
// mounted alone), it is drawn in a layer over the window instead.
//
//	root := ui.Column().Key("x-root").Style(…, modalHostStyle())
//	s.consoleModalRoot("x-root", root, func() {
//		…the page…
//		if st.addOpen {
//			s.consoleModalDialog("x-add", "新建…", "", 480, closeIt, func() { …fields, 取消, 保存… })
//		}
//	})

const (
	modalScrimZ   = 60
	modalRadius   = 18
	modalPad      = 20
	modalBodyMaxH = 560
)

// modalEntry is one dialog waiting for its host.
type modalEntry struct {
	s                    *Shell
	key, title, subtitle string
	width                float32
	onClose              func()
	body                 func()
	footer               func()
}

// modalQueue is the dialogs asked for in the build under way and not drawn
// yet. Views are built on the main thread, one at a time.
var modalQueue []modalEntry

// modalState is the dialogs a Shell has on screen.
type modalState struct {
	// shown is every dialog on screen: its key → how to close it. A dialog
	// drawn for the first time is not in it yet, and plays its entrance.
	shown map[string]func()
	// hostOf is the host a shown dialog was drawn in, so that a host can
	// forget the ones it no longer draws.
	hostOf map[string]string
	// Window-layer dialogs: the run that drew each one last (drawn), and
	// when that run's scope went away (gone).
	gen   int
	drawn map[string]int
	gone  map[string]time.Time
}

// modalWindowHost is the host of a dialog drawn over the window.
const modalWindowHost = "\x00window"

// modalHostDepth counts the hosts whose page is being built.
var modalHostDepth int

var (
	modalStateMu sync.Mutex
	modalStates  = map[*Shell]*modalState{}
)

func modalExt(s *Shell) *modalState {
	modalStateMu.Lock()
	defer modalStateMu.Unlock()
	st, ok := modalStates[s]
	if !ok {
		st = &modalState{
			shown: map[string]func(){}, hostOf: map[string]string{},
			drawn: map[string]int{}, gone: map[string]time.Time{},
		}
		modalStates[s] = st
	}
	return st
}

// modalHostStyle is what a dialog's host needs: its overlay children are
// placed against it.
func modalHostStyle() style.Attr { return style.Position(style.Relative) }

// consoleModalDialog asks for a centred dialog card over the view being
// built: a scrim that closes it on a click, a header with the title, an
// optional subtitle and ×, and body in a scrolling column drawn with the
// Settings kit (radius-6 buttons, 1px-bordered fields). The nearest
// host draws it (consoleModalRoot).
func (s *Shell) consoleModalDialog(key, title, subtitle string, width float32, onClose func(), body func()) {
	s.consoleModalDialogWithFooter(key, title, subtitle, width, onClose, body, nil)
}

func (s *Shell) consoleModalDialogWithFooter(key, title, subtitle string, width float32, onClose func(), body func(), footer func()) {
	e := modalEntry{s: s, key: key, title: title, subtitle: subtitle, width: width, onClose: onClose, body: body, footer: footer}
	if modalHostDepth == 0 {
		s.renderModalWindowLayer(e)
		return
	}
	for i := range modalQueue {
		if modalQueue[i].s == s && modalQueue[i].key == key {
			modalQueue[i] = e
			return
		}
	}
	modalQueue = append(modalQueue, e)
}

// consoleModalRoot builds a view's root as a dialog host: body is the page,
// and the dialogs the page asked for are drawn over root as its last
// children. root needs modalHostStyle(); hostKey names the host (its root's
// key). Hosts nest: a dialog goes to the innermost one around it.
func (s *Shell) consoleModalRoot(hostKey string, root ui.Element, body func()) ui.Element {
	return root.Children(func() {
		start := len(modalQueue)
		modalHostDepth++
		func() {
			defer func() { modalHostDepth-- }()
			body()
		}()
		s.flushModalDialogs(hostKey, start)
	})
}

// takeModalQueue takes the dialogs waiting since start out of the queue.
func takeModalQueue(start int) []modalEntry {
	start = min(max(start, 0), len(modalQueue))
	if start == len(modalQueue) {
		return nil
	}
	mine := append([]modalEntry(nil), modalQueue[start:]...)
	modalQueue = modalQueue[:start]
	return mine
}

// withModalWindowLayer runs the body of a reactive scope (lookDynamic). The
// scope runs again on its own, without the view's root around it, so no
// host outside it may draw its dialogs: they are drawn over the window.
func withModalWindowLayer(fn func()) {
	saved := modalHostDepth
	modalHostDepth = 0
	defer func() { modalHostDepth = saved }()
	fn()
}

// renderModalWindowLayer draws a dialog asked for outside every host (a
// floating card's reactive body, a view mounted alone) in a layer over the
// window: a floating card's window is the card.
func (s *Shell) renderModalWindowLayer(e modalEntry) {
	st := modalExt(s)
	_, was := st.shown[e.key]
	if at, gone := st.gone[e.key]; gone {
		// The scope that drew it was rebuilt a moment ago: the same dialog,
		// not a new one. Longer ago, it was closed and is opening again.
		was = was && time.Since(at) < 250*time.Millisecond
		delete(st.gone, e.key)
	}
	st.shown[e.key] = e.onClose
	st.hostOf[e.key] = modalWindowHost
	st.gen++
	gen := st.gen
	st.drawn[e.key] = gen
	ui.Overlay(func() {
		ui.OnCleanup(func() {
			if st.drawn[e.key] == gen {
				st.gone[e.key] = time.Now()
			}
		})
		s.renderModalDialog(e, !was, true)
	})
}

// sweepModalWindowLayer forgets the window-layer dialogs whose scope went
// away without drawing them again. Call it between builds only.
func (st *modalState) sweepModalWindowLayer() {
	for k := range st.gone {
		delete(st.gone, k)
		if st.hostOf[k] == modalWindowHost {
			delete(st.hostOf, k)
			delete(st.shown, k)
			delete(st.drawn, k)
		}
	}
}

// flushModalDialogs draws the dialogs waiting since start, and forgets the
// ones this host drew before and no longer does.
func (s *Shell) flushModalDialogs(hostKey string, start int) {
	st := modalExt(s)
	mine := takeModalQueue(start)
	drawn := map[string]bool{}
	for _, e := range mine {
		drawn[e.key] = true
		_, was := st.shown[e.key]
		st.shown[e.key] = e.onClose
		st.hostOf[e.key] = hostKey
		s.renderModalDialog(e, !was, false)
	}
	for k, h := range st.hostOf {
		if h == hostKey && !drawn[k] {
			delete(st.hostOf, k)
			delete(st.shown, k)
			s.deleteConsoleScrollState("modal:" + k)
		}
	}
}

// renderModalDialog draws one dialog: the scrim and the card. windowLayer
// is a dialog drawn over the window, not over a host: a floating card's
// window has clear room around the card, which the scrim leaves alone.
func (s *Shell) renderModalDialog(e modalEntry, entering, windowLayer bool) {
	var inset, scrimR float32
	if windowLayer && s.panel != nil {
		inset, scrimR = float32(cardPad), 16
	}
	scrimPad := float32(20)
	bodyMaxH := float32(modalBodyMaxH)
	if e.footer != nil {
		bodyMaxH -= 62
	}
	if c := safeCurrentUIContext(); c != nil {
		if h := c.Size().Peek().Height; h > 0 {
			availH := h
			isCard := s.currentSurfaceHost() == HostFloatingCard
			if isCard && s.panel != nil {
				availH -= float32(2 * cardPad)
			}
			if isCard {
				availH -= 46 // floating card chrome titlebar
				scrimPad = 10
			}
			headReserve := float32(70)
			if e.subtitle != "" {
				headReserve = 104
			}
			if e.footer != nil {
				headReserve += 62
			}
			if capH := availH - 2*scrimPad - headReserve; capH < bodyMaxH {
				bodyMaxH = max(120, capH)
			}
		}
	}
	closeIt := func() {
		if e.onClose != nil {
			e.onClose()
		}
	}
	live := s.panel != nil // entrances only with windows: tests see the dialog at once
	scrim := ui.Box().Key(e.key+"-scrim").Style(
		style.Position(style.Absolute), style.Top(inset), style.Left(inset), style.Right(inset), style.Bottom(inset),
		style.Radius(scrimR), style.ZIndex(modalScrimZ), style.Background(style.RGBA(15, 18, 24, 0.36)), style.Padding(scrimPad),
		style.Align(style.Center), style.Justify(style.Center),
	)
	if entering && live {
		scrim.Style(style.Enter(style.Opacity(0)), ui.Animate(&ui.Transition{Opacity: true, Animation: curve(curveOut, 120)}))
	}
	scrim.OnClick(closeIt).Children(func() {
		// Esc closes the dialog wherever it shows (the Console, a floating
		// card, a view mounted alone). The last one made is the first asked,
		// so the dialog goes before anything under it.
		ui.Shortcut(0, ui.KeyEscape, closeIt)
		card := ui.Column().Key(e.key).Style(
			style.Width(e.width), style.MaxWidth(style.Fill), style.MaxHeight(style.Percent(100)),
			style.Radius(modalRadius), style.Overflow(style.Clip),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(curLook().TileBorder),
			style.Shadow(theme.Elev3),
		)
		if entering && live {
			card.Style(
				style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 6})),
				ui.Animate(&ui.Transition{Opacity: true, Pose: true, Animation: curve(curveOut, 160)}),
			)
		}
		card.OnClick(func() {}).Children(func() {
			ui.Row().Key(e.key+"-head").Style(
				style.Padding(16, 14, 10, modalPad), style.Gap(10), style.Align(style.Start), style.NoShrink(true),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(3), style.Padding(2, 0, 0, 0)).Children(func() {
					ui.Text(e.title).Style(style.Font(theme.Display), style.FontSize(15.5), style.FontWeight(600), style.TextColor(theme.Ink))
					if e.subtitle != "" {
						ui.Text(e.subtitle).Style(style.FontSize(sgTextDesc), style.LineHeight(1.45), style.TextColor(theme.Ink3))
					}
				})
				iconBtn(e.key+"-close", s.tr("关闭弹窗", "Close dialog"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(closeIt)
			})
			ui.ScrollView().Key(e.key+"-sv").TrackScroll(s.consoleScrollState("modal:"+e.key)).Style(
				style.Width(style.Fill), style.Shrink(1), style.MinHeight(0), style.MaxHeight(bodyMaxH),
			).Children(func() {
				bottomPad := float32(18)
				if e.footer != nil {
					bottomPad = 12
				}
				ui.Column().Key(e.key+"-body").Style(
					style.Width(style.Fill), style.Padding(4, modalPad, bottomPad, modalPad), style.Gap(12),
				).Children(func() {
					sgOutsideGroup(func() { withContainerDepth(1, e.body) })
				})
			})
			if e.footer != nil {
				ui.Row().Key(e.key+"-pinned-foot").Style(
					style.Width(style.Fill), style.NoShrink(true),
					style.Padding(10, modalPad, 14, modalPad),
					style.Gap(sgInlineX), style.Align(style.Center), style.Justify(style.End),
					style.BorderWidth(1, 0, 0, 0), style.BorderColor(theme.Line),
					style.Background(theme.SurfaceLowest),
				).Children(func() {
					sgOutsideGroup(func() { withContainerDepth(1, e.footer) })
				})
			}
		})
	})
}

// modalFooter is a dialog's last row: its buttons at the right, sgInlineX
// apart.
func modalFooter(fn func()) ui.Element {
	return ui.Row().Style(
		style.Width(style.Fill), style.Gap(sgInlineX), style.Align(style.Center), style.Justify(style.End),
		style.Padding(4, 0, 0, 0),
	).Children(fn)
}

// modalFieldLabel is the caption over a dialog's field.
func modalFieldLabel(label string) {
	ui.Text(label).Style(style.FontSize(sgTextDesc), style.FontWeight(500), style.TextColor(theme.Ink2))
}

// modalAreaStyle is a dialog's Quiet-M3E filled multi-line field.
func modalAreaStyle() style.Attr {
	lk := curLook()
	return style.Of(
		style.Width(style.Fill), style.Padding(9, sgInputPadX), style.Radius(lk.RField),
		style.Background(lk.Field), style.BorderWidth(1), style.BorderColor(style.Transparent),
		style.FontSize(lk.Type.Body), style.TextColor(theme.Ink),
		style.Focused(style.Background(theme.SurfaceLowest), style.BorderColor(lk.Accent.Primary.Alpha(0.45))),
	)
}

// anyCreationModalOpen reports whether a creation dialog is open: one on
// screen, or one whose flag is set and shows at the next build.
func (s *Shell) anyCreationModalOpen() bool {
	st := modalExt(s)
	st.sweepModalWindowLayer()
	if len(st.shown) > 0 {
		return true
	}
	for _, f := range s.creationModalFlags() {
		if *f {
			return true
		}
	}
	// The calendar's new-event form opens in the side inspector (左右开);
	// Esc closes it as it closes a dialog.
	return calWorkspaceUI(s).inspectorMode == "new"
}

// closeCreationModals closes every creation dialog: each one on screen the
// way its × does (so an edit in progress is dropped cleanly), then every
// flag.
func (s *Shell) closeCreationModals() {
	st := modalExt(s)
	st.sweepModalWindowLayer()
	closers := make([]func(), 0, len(st.shown))
	for k, fn := range st.shown {
		s.deleteConsoleScrollState("modal:" + k)
		if fn != nil {
			closers = append(closers, fn)
		}
	}
	st.shown = map[string]func(){}
	st.hostOf = map[string]string{}
	s.suppressInv++
	for _, fn := range closers {
		fn()
	}
	s.suppressInv--
	for _, f := range s.creationModalFlags() {
		*f = false
	}
	// What an open form was editing goes with it.
	cpUI(s).deleteArmed = false
	viewsExt(s).rulesEditOptSlug = ""
	autoViewExt(s).editingID = ""
	feedUI(s).editingSourceID = ""
	legal := legalUI(s)
	legal.dlFormCaseID, legal.evFormCaseID = "", ""
	if cu := calWorkspaceUI(s); cu.inspectorMode == "new" {
		cu.inspectorMode = ""
	}
}

// creationModalFlags is the open flag of every creation dialog.
func (s *Shell) creationModalFlags() []*bool {
	cp, ve, ia := cpUI(s), viewsExt(s), iaExt(s)
	biz, legal := bizExt(s), legalUI(s)
	return []*bool{
		// Project Cockpit
		&cp.newThreadOpen, &cp.schedNewOpen, &cp.localDirOpen, &cp.settingsOpen,
		// Projects, Project Detail, Files, Tasks, Rules, Calendar
		&s.console.newProjOpen, &ve.inviteOpen, &ve.projAddSrcOpen, &ve.fsUploadOpen,
		&ve.taskAddOpen, &ve.addRuleOpen, &ve.calAddOpen,
		// Settings: connectors, MCP servers, provider accounts
		&ia.customConnOpen, &ia.mcpAddOpen, &providerUI(s).acpAddingProfile,
		// Hooks, Automations, Feed, Meetings, Skill Recorder
		&hooksViewExt(s).addOpen, &autoViewExt(s).addOpen, &feedUI(s).addOpen,
		&calWorkspaceUI(s).audioPathOpen, &recordReplayExt(s).modalOpen,
		// Business panels and the Legal hub
		&biz.prAddOpen, &biz.msAddOpen, &biz.delivAddOpen, &biz.contentAddOpen,
		&legal.newCaseOpen,
	}
}
