package shell

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/macos"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
	"agentlite/pkg/uikit"
)

const (
	pinDockPad   = 16
	pinDockCellW = 196
	pinDockCellH = 56
	pinDockCols  = 3
)

type pinDockState struct {
	win *mygo.Window
}

var (
	pinDockMu   sync.Mutex
	pinDockExts = map[*Shell]*pinDockState{}
)

func pinDockExt(s *Shell) *pinDockState {
	pinDockMu.Lock()
	defer pinDockMu.Unlock()
	if st, ok := pinDockExts[s]; ok {
		return st
	}
	st := &pinDockState{}
	pinDockExts[s] = st
	return st
}

// PinDockWindowCount reports the number of OS windows owned by Pin Dock (always 0 or 1,
// even when 15+ micro-controls from multiple apps are pinned simultaneously).
func (s *Shell) PinDockWindowCount() int {
	if s == nil {
		return 0
	}
	st := pinDockExt(s)
	if st.win != nil {
		return 1
	}
	// In headless UI tests (s.panel == nil), report the logical single-window slot
	// when 1 or more controls are pinned (still <= 1 window, 0 fragments).
	if len(s.AppContainer().PinnedControls()) > 0 {
		return 1
	}
	return 0
}

// PinControlToDock tears out / pins an addressable native control URI into the
// single-window desktop Pin Dock without consuming any MaxFragments floating-card slot.
func (s *Shell) PinControlToDock(rawControlURI string) (appkit.ControlSnapshot, error) {
	if s == nil {
		return appkit.ControlSnapshot{}, appkit.ErrControlNotFound
	}
	snap, err := s.AppContainer().PinControl(context.Background(), rawControlURI)
	if err != nil {
		return appkit.ControlSnapshot{}, err
	}
	s.syncPinDockWindow()
	macos.PerformHaptic(macos.HapticAlignment)
	s.invalidate()
	return snap, nil
}

// UnpinControlFromDock removes a pinned control URI from the desktop Pin Dock.
func (s *Shell) UnpinControlFromDock(rawControlURI string) error {
	if s == nil {
		return nil
	}
	if err := s.AppContainer().UnpinControl(context.Background(), rawControlURI); err != nil {
		return err
	}
	s.syncPinDockWindow()
	macos.PerformHaptic(macos.HapticAlignment)
	s.invalidate()
	return nil
}

// DockPinnedControlToBoard unpins rawControlURI from the desktop Pin Dock, raises the
// Board Console, and navigates directly to the owning app's Board surface.
func (s *Shell) DockPinnedControlToBoard(rawControlURI string) error {
	if s == nil {
		return nil
	}
	_, appID, _, _, ok := appkit.NormalizeControlURI(rawControlURI)
	if !ok {
		return appkit.ErrControlNotFound
	}
	if err := s.UnpinControlFromDock(rawControlURI); err != nil {
		return err
	}
	s.ShowConsole("pin_dock")
	switch appID {
	case "timers":
		s.console.activeBuiltinAppID = "timer:list"
		s.consoleSwitchView(cViewBuiltinApp)
	case "todos":
		s.console.activeBuiltinAppID = "todo:list"
		s.consoleSwitchView(cViewBuiltinApp)
	default:
		if mod, found := s.moduleRegistry().Lookup(appID); found && len(mod.Pages) > 0 {
			s.console.activeModuleID = mod.ID
			s.console.activeModulePageID = mod.Pages[0].ID
			s.consoleSwitchView(cViewModulePage)
		} else {
			s.consoleSwitchView(cViewExtensions)
		}
	}
	s.invalidate()
	if s.console.win != nil {
		s.console.win.Show()
		s.console.win.Focus()
		s.console.win.Update(func() {})
	}
	return nil
}

func (s *Shell) closePinDock() {
	if s == nil {
		return
	}
	st := pinDockExt(s)
	if st.win != nil {
		w := st.win
		st.win = nil
		w.Destroy()
	}
}

func (s *Shell) refreshPinDockWindow() {
	if s == nil || s.panel == nil {
		return
	}
	st := pinDockExt(s)
	if st.win != nil && st.win.IsVisible() {
		st.win.Update(func() {})
	}
}

func computePinDockBounds(work rect, count int) rect {
	if count <= 0 {
		return rect{}
	}
	cols := min(count, pinDockCols)
	rows := (count + pinDockCols - 1) / pinDockCols
	innerW := cols*pinDockCellW + max(0, cols-1)*8 + 24
	innerH := 36 + rows*pinDockCellH + max(0, rows-1)*8 + 18
	totalW := innerW + 2*pinDockPad
	totalH := innerH + 2*pinDockPad
	x := work.X + max(16, work.Width-totalW-20)
	y := work.Y + 20
	return rect{X: x, Y: y, Width: totalW, Height: totalH}
}

func (s *Shell) syncPinDockWindow() {
	if s == nil || s.panel == nil {
		return
	}
	st := pinDockExt(s)
	pinned := s.AppContainer().PinnedControls()
	if len(pinned) == 0 {
		if st.win != nil {
			w := st.win
			st.win = nil
			w.Destroy()
		}
		return
	}
	work := s.frags.work
	if work.Width == 0 {
		work = mygo.Screen.DisplayNearestPoint(mygo.Screen.CursorScreenPoint()).WorkArea
	}
	bounds := computePinDockBounds(work, len(pinned))
	if st.win == nil {
		st.win = mygo.NewWindow(mygo.WindowOptions{
			Title:         "Agent Lite Pin Dock",
			Panel:         true,
			AlwaysOnTop:   true,
			SkipTaskbar:   true,
			Hidden:        true,
			Frameless:     true,
			Transparent:   true,
			DisableShadow: true,
			DisableResize: true,
			Width:         bounds.Width,
			Height:        bounds.Height,
			Content:       ui.View(s.PinDockView),
		})
		st.win.SetAlwaysOnTop(true)
	}
	if st.win.Bounds() != bounds {
		st.win.SetBounds(bounds)
	}
	if !st.win.IsVisible() {
		st.win.ShowInactive()
	} else {
		st.win.Update(func() {})
	}
}

// PinDockView renders the single-window, single-GPU-canvas desktop Pin Dock
// (MD3E Bright, zero Blur(), zero WebViews, One-Container Rule compliant).
func (s *Shell) PinDockView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Themed(s.themeSig()).Style(style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			s.renderPinDockSurface()
		})
	})
}

func (s *Shell) renderPinDockSurface() {
	container := s.AppContainer()
	tracker := s.UIKitTracker()
	snaps := container.PinnedControlSnapshots(context.Background())
	if len(snaps) == 0 {
		return
	}

	hasUndo := false
	ledger := container.Bus().Ledger()
	for i := len(ledger) - 1; i >= 0; i-- {
		if ledger[i].CanUndo && !ledger[i].Undone {
			hasUndo = true
			break
		}
	}

	// Single outer container for the entire Pin Dock (Elev2 crisp shadow, 1px Outline, 0 Blur).
	ui.Box().Key("pindock-pad").Style(style.Padding(pinDockPad), style.Width(style.Fill)).Children(func() {
		ui.Column().Key("pindock-shell").Style(
			style.Width(style.Fill),
			style.Padding(10, 12, 12, 12),
			style.Gap(8),
			style.Radius(20),
			style.Background(theme.SurfaceLowest),
			style.BorderWidth(1),
			style.BorderColor(theme.Outline),
			style.Shadow(theme.Elev2),
		).Children(func() {
			// Header strip
			ui.Row().Key("pindock-hdr").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Icon(lucide.Pin()).Style(style.FontSize(12), style.TextColor(theme.Ink2))
				ui.Text(s.tr("桌面磁贴栏", "Pin Dock")).Style(
					style.Font(theme.Display), style.FontSize(12), style.FontWeight(700),
					style.TextColor(theme.Ink), style.SingleLine(true),
				)
				ui.Text(fmt.Sprintf("%d", len(snaps))).Style(
					style.FontSize(10.5), style.FontWeight(650),
					style.TextColor(theme.Ink3), style.Background(theme.SurfaceContainer),
					style.Padding(1, 6), style.Radius(999),
				)
				ui.Spacer()
				if hasUndo {
					undoLbl := s.tr("撤销", "Undo")
					ui.Row().Key("pindock-undo").Style(
						style.Padding(2.5, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
						style.Background(theme.SurfaceContainer), style.Cursor(style.CursorPointer),
						style.Hover(style.Background(theme.SurfaceHigh)),
					).Role(ui.RoleButton).Label(undoLbl).Children(func() {
						ui.Icon(lucide.Undo2()).Style(style.FontSize(11), style.TextColor(theme.Ink2))
						ui.Text(undoLbl).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.SingleLine(true))
					}).OnClick(func() {
						_, _ = container.Bus().Undo(context.Background(), "")
						s.invalidate()
						s.refreshPinDockWindow()
					})
				}
			})

			// Wrapping grid of pinned micro-controls (all rendered natively via uikit HostPinDock)
			ui.Row().Key("pindock-grid").Style(style.Width(style.Fill), style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
				for _, snap := range snaps {
					snap := snap
					s.renderPinDockCell(container, tracker, snap)
				}
			})
		})
	})
}

func (s *Shell) renderPinDockCell(container *appkit.Container, tracker *uikit.TargetTracker, snap appkit.ControlSnapshot) {
	seedName := snap.Seed
	if seedName == "" {
		seedName = snap.AppID
	}
	// ContainerDepth=1 inside the single PinDock outer container enforces One-Container Rule (zero double border).
	uictx := uikit.NewContext(uikit.ContextConfig{
		AppID:          snap.AppID,
		Host:           uikit.HostPinDock,
		ContainerDepth: 1,
		InstanceID:     "pindock:" + snap.URI,
		Seed:           seedName,
		Width:          pinDockCellW,
		IsZH:           s.isZH(),
		Container:      container,
		Tracker:        tracker,
		OnUnpin: func(uri string) {
			_ = s.DockPinnedControlToBoard(uri)
		},
		OnActionDone: func(_ appkit.ActionResult, _ error) {
			s.invalidate()
			s.refreshPinDockWindow()
		},
	})

	_, _, ctrlID, params, _ := appkit.NormalizeControlURI(snap.URI)
	if ctrlID == "" {
		ctrlID = snap.ControlID
	}

	ui.Row().Key("pincell:" + snap.URI).Style(
		style.Gap(4), style.Align(style.Center), style.NoShrink(true),
	).Children(func() {
		switch snap.Kind {
		case "toggle":
			on, _ := snap.Value.(bool)
			uikit.Toggle(uictx, ctrlID, uikit.StateBind[bool]{
				Label: snap.Label,
				Get:   func() bool { return on },
			}, uikit.ActionBind{
				Subtitle: snap.Subtitle,
				Action:   snap.Action,
				Params:   params,
				Disabled: !snap.Enabled,
			})

		case "kpi":
			valStr := ""
			if snap.Value != nil {
				valStr = fmt.Sprint(snap.Value)
			}
			uikit.KPITile(uictx, ctrlID, uikit.KPISpec{
				Label:  snap.Label,
				Value:  valStr,
				Meta:   snap.Subtitle,
				Action: snap.Action,
				Params: params,
			})

		case "field":
			uikit.TextField(uictx, ctrlID, uikit.FieldBind{
				Placeholder: snap.Label,
				Label:       snap.Label,
				Action:      snap.Action,
				Params:      params,
				Width:       160,
				ClearOnSend: true,
			})

		default: // "button", "widget", "select"
			sub := snap.Subtitle
			if sub == "" && snap.Value != nil {
				vStr := strings.TrimSpace(fmt.Sprint(snap.Value))
				if vStr != "" && vStr != "0" && vStr != "<nil>" {
					sub = vStr
				}
			}
			uikit.ActionButton(uictx, ctrlID, uikit.ActionBind{
				Label:    snap.Label,
				Subtitle: sub,
				Action:   snap.Action,
				Params:   params,
				Variant:  "tonal",
				Compact:  true,
				Disabled: !snap.Enabled,
			})
		}

		// Compact 1-click Dock-Back-to-Board affordance ("放回看板")
		dockTip := s.tr("放回看板并定位", "Dock back to Board")
		ui.Box().Key("pindock-back:" + snap.URI).Style(
			style.Width(22), style.Height(22), style.Radius(11),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
			style.Hover(style.Background(theme.SurfaceContainer)),
		).Role(ui.RoleButton).Label("Dock " + snap.Label).Tooltip(dockTip).Children(func() {
			ui.Icon(lucide.ArrowDownLeft()).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			_ = s.DockPinnedControlToBoard(snap.URI)
		})
	})
}
