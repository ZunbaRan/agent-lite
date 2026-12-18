package uikit

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
	"agentlite/pkg/kit"
)

// ActionBind configures an ActionButton or Toggle's ActionBus binding.
type ActionBind struct {
	Label      string
	Subtitle   string
	Action     string            // action name or action://<app>/<name>
	Args       map[string]any    // static arguments passed to ActionBus
	Params     map[string]string // optional control URI query params (e.g. record=<id>)
	Variant    string            // "primary" | "tonal" | "ghost"
	Disabled   bool
	Detachable bool
	Compact    bool
	OnClick    func() // optional extra UI callback after ActionBus dispatch
}

// StateBind provides two-way read/write state access for stateful controls.
type StateBind[T any] struct {
	Label string
	Get   func() T
	Set   func(T)
}

// FieldBind configures an addressable TextField with automatic 2s typing yield.
type FieldBind struct {
	Placeholder string
	Label       string
	Action      string // optional action triggered on Enter
	ArgKey      string // payload key for Action (defaults to "text" or control ID)
	ExtraArgs   map[string]any
	Params      map[string]string
	Width       float32
	Grow        float32
	ClearOnSend bool
	OnChange    func(val string)
	OnSubmit    func(val string)
}

// KPISpec configures an addressable KPITile.
type KPISpec struct {
	Label    string
	Value    string
	Suffix   string
	Meta     string
	Points   []float32
	Active   bool
	Action   string
	Args     map[string]any
	Params   map[string]string
	OnClick  func()
}

func resolveActionURI(ctx *Context, raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	appID := ""
	if ctx != nil {
		appID = ctx.AppID
	}
	if _, _, canon, ok := appkit.ResolveActionURI(appID, raw); ok {
		return canon
	}
	return strings.TrimSpace(raw)
}

// drawAgentFXOverlay paints a crisp MD3E Bright expanding ripple ring and accent
// border highlight over r when an active-session AgentFX event targets controlURI.
// Zero frames are requested when idle.
func drawAgentFXOverlay(ctx *Context, controlURI, actionURI string, p *ui.Painter, r ui.Rect, radius float32) {
	if ctx == nil || ctx.Tracker == nil {
		return
	}
	ctx.Tracker.RegisterTarget(controlURI, ctx.AppID, actionURI, ctx.Host, r)
	ripProg, hlAlpha, _, active := ctx.Tracker.ActiveFX(controlURI, p.Now())
	if !active {
		return
	}
	lk := ctx.LiveLook()
	accent := lk.Accent.Primary
	if lk.E < 0.5 {
		accent = lk.Identity.Primary
	}
	if hlAlpha > 0 {
		p.Fill(r, accent.Alpha(0.11*hlAlpha), radius)
		ring := roundedRectOutlinePath(r.X+1, r.Y+1, max(2, r.W-2), max(2, r.H-2), radius)
		p.StrokePath(ring, 2.0, accent.Alpha(0.78*hlAlpha))
	}
	if ripProg >= 0 && ripProg < 1 {
		cx := r.X + r.W*0.5
		cy := r.Y + r.H*0.5
		maxR := max(r.W, r.H) * 0.62
		curR := 6 + (maxR-6)*ripProg
		alpha := (1 - ripProg) * 0.55
		circle := circleOutlinePath(cx, cy, curR)
		p.FillPath(circle, accent.Alpha(alpha*0.32))
		p.StrokePath(circle, 2.0, accent.Alpha(alpha))
	}
	p.RepaintAfter(16 * time.Millisecond)
}

func circleOutlinePath(cx, cy, rad float32) *ui.Path {
	var path ui.Path
	const steps = 48
	for i := 0; i <= steps; i++ {
		ang := float64(i) / steps * 2 * math.Pi
		x := cx + float32(float64(rad)*math.Cos(ang))
		y := cy + float32(float64(rad)*math.Sin(ang))
		if i == 0 {
			path.MoveTo(x, y)
		} else {
			path.LineTo(x, y)
		}
	}
	path.Close()
	return &path
}

func roundedRectOutlinePath(x, y, w, h, rad float32) *ui.Path {
	r := min(rad, min(w, h)*0.5)
	var path ui.Path
	if r <= 0.5 {
		path.MoveTo(x, y)
		path.LineTo(x+w, y)
		path.LineTo(x+w, y+h)
		path.LineTo(x, y+h)
		path.Close()
		return &path
	}
	corners := [4][3]float64{
		{float64(x + w - r), float64(y + r), -math.Pi / 2},
		{float64(x + w - r), float64(y + h - r), 0},
		{float64(x + r), float64(y + h - r), math.Pi / 2},
		{float64(x + r), float64(y + r), math.Pi},
	}
	const arcSteps = 8
	first := true
	for _, c := range corners {
		for s := 0; s <= arcSteps; s++ {
			ang := c[2] + float64(s)/arcSteps*(math.Pi/2)
			px := float32(c[0] + float64(r)*math.Cos(ang))
			py := float32(c[1] + float64(r)*math.Sin(ang))
			if first {
				path.MoveTo(px, py)
				first = false
			} else {
				path.LineTo(px, py)
			}
		}
	}
	path.Close()
	return &path
}

// PinScope wraps an arbitrary sub-region of a page as an independently addressable,
// tear-out-able native micro-widget ("surface:control:<app_id>:<control_id>"),
// enforcing the One-Container Rule across HostBoard, HostFloatingCard, and HostPinDock.
func PinScope(ctx *Context, controlID string, spec PinSpec, body func(child *Context)) ui.Element {
	if ctx == nil {
		ctx = NewContext(ContextConfig{})
	}
	lk := ctx.LiveLook()
	chrome := ctx.ResolveContainerChrome()
	controlURI := appkit.ControlURI(ctx.AppID, controlID, nil)

	isPinned := ctx.Container != nil && ctx.Container.IsPinned(controlURI)
	canPin := spec.Detachable && (ctx.OnPin != nil || ctx.OnUnpin != nil)

	st := style.Of(style.Width(style.Fill), style.Gap(lk.GapTight))
	rad := float32(0)
	if chrome.HasOuterFrame {
		rad = chrome.Radius
		st = style.Of(
			st,
			style.Padding(chrome.PadV, chrome.PadH),
			style.Radius(chrome.Radius),
			style.Background(chrome.Background),
			style.BorderWidth(chrome.BorderWidth),
			style.BorderColor(chrome.BorderColor),
		)
	}

	box := ui.Column().Key("pinscope:" + controlID).Style(st).
		OnHover(func(in bool) {
			if ctx.Tracker != nil {
				ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
			}
		}).
		Draw(func(p *ui.Painter, r ui.Rect) {
			drawAgentFXOverlay(ctx, controlURI, "", p, r, max(10, rad))
		})

	childCtx := ctx.Child()
	box.Children(func() {
		showHeader := (spec.Label != "" && chrome.HasOuterFrame) ||
			(canPin && ctx.Host == HostBoard && (chrome.ShowPinAffordance || spec.ShowPinButton))
		if showHeader {
			ui.Row().Key("pinhdr:" + controlID).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				if spec.Label != "" {
					ui.Box().Style(style.Width(7), style.Height(7), style.Radius(3.5), style.Background(lk.Identity.Primary), style.NoShrink(true))
					ui.Text(spec.Label).Style(
						style.Font(theme.Display), style.FontSize(lk.Type.Heading), style.FontWeight(650),
						style.TextColor(theme.Ink), style.SingleLine(true), style.Grow(1), style.MinWidth(0),
					)
				} else {
					ui.Spacer()
				}
				if canPin && ctx.Host == HostBoard {
					pinLbl := ctx.Tr("贴到桌面", "Pin to desktop")
					if isPinned {
						pinLbl = ctx.Tr("已贴桌面 · 取消", "Pinned · Unpin")
					}
					pinBtn := ui.Row().Key("pinbtn:" + controlID).Style(
						style.Padding(3, 8), style.Radius(999), style.Gap(4), style.Align(style.Center),
						style.Background(lk.TonalBg), style.Cursor(style.CursorPointer), style.NoShrink(true),
						style.Hover(style.Background(lk.SelBg)),
					).Role(ui.RoleButton).Label(pinLbl)
					pinBtn.Children(func() {
						ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(11), style.TextColor(lk.TonalFg))
						ui.Text(pinLbl).Style(style.FontSize(lk.Type.Caption), style.FontWeight(600), style.TextColor(lk.TonalFg), style.SingleLine(true))
					})
					pinBtn.OnClick(func() {
						if isPinned {
							if ctx.OnUnpin != nil {
								ctx.OnUnpin(controlURI)
							}
						} else if ctx.OnPin != nil {
							ps := spec
							if ps.DefaultW <= 0 {
								ps.DefaultW = 220
							}
							if ps.DefaultH <= 0 {
								ps.DefaultH = 72
							}
							ctx.OnPin(controlURI, ps)
						}
					})
				}
			})
		}
		if body != nil {
			body(childCtx)
		}
	})
	return box
}

// ActionButton renders an addressable MD3E Bright button wired to ActionBus
// with live TargetTracker geometry registration and AgentFX ripple feedback.
func ActionButton(ctx *Context, id string, bind ActionBind) ui.Element {
	if ctx == nil {
		ctx = NewContext(ContextConfig{})
	}
	lk := ctx.LiveLook()
	controlURI := appkit.ControlURI(ctx.AppID, id, bind.Params)
	actionURI := resolveActionURI(ctx, bind.Action)

	variant := strings.ToLower(strings.TrimSpace(bind.Variant))
	if variant == "" {
		if ctx.Host == HostPinDock {
			variant = "tonal"
		} else {
			variant = "primary"
		}
	}

	var bg, hoverBg, fg style.Color
	rad := float32(999)
	switch variant {
	case "primary":
		bg = lk.Accent.Primary
		if ctx.Host == HostPinDock || lk.E >= 0.5 {
			bg = lk.Identity.Primary
			fg = lk.Identity.OnPrimary
		} else {
			fg = lk.Accent.OnPrimary
		}
		hoverBg = bg.Alpha(0.88)
	case "ghost":
		bg = style.Transparent
		hoverBg = lk.RowHover
		fg = theme.Ink2
		rad = lk.RInner
	default: // "tonal"
		bg = lk.TonalBg
		hoverBg = lk.SelBg
		fg = lk.TonalFg
		if ctx.Host == HostPinDock {
			rad = 14
		} else {
			rad = lk.RInner
		}
	}

	padV, padH := float32(7), float32(14)
	if bind.Compact || ctx.Host == HostPinDock {
		padV, padH = 6, 11
	}

	st := style.Of(
		style.Padding(padV, padH),
		style.Radius(rad),
		style.Gap(6),
		style.Align(style.Center),
		style.Justify(style.Center),
		style.Background(bg),
		style.Origin(0.5, 0.5),
	)
	if bind.Disabled {
		st = style.Of(st, style.Opacity(0.46))
	} else {
		st = style.Of(
			st,
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(hoverBg)),
			style.Pressed(style.Scale(0.96)),
		)
	}

	label := bind.Label
	if label == "" {
		label = id
	}

	btn := ui.Row().Key("actbtn:" + id).Style(st).Role(ui.RoleButton).Label(label).
		OnHover(func(in bool) {
			if ctx.Tracker != nil {
				ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
			}
		}).
		Draw(func(p *ui.Painter, r ui.Rect) {
			drawAgentFXOverlay(ctx, controlURI, actionURI, p, r, rad)
		})

	btn.Children(func() {
		if bind.Subtitle != "" && ctx.Host == HostPinDock {
			ui.Column().Style(style.MinWidth(0), style.Gap(1), style.Align(style.Start)).Children(func() {
				ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true))
				ui.Text(bind.Subtitle).Style(style.FontSize(lk.Type.Caption-0.5), style.TextColor(fg.Alpha(0.76)), style.SingleLine(true))
			})
		} else {
			ui.Text(label).Style(style.FontSize(lk.Type.Meta), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true))
			if bind.Subtitle != "" {
				ui.Text(bind.Subtitle).Style(
					style.Font(theme.Display), style.FontSize(lk.Type.Caption), style.FontWeight(700),
					style.TextColor(fg.Alpha(0.82)), style.SingleLine(true),
				)
			}
		}
	})

	if !bind.Disabled {
		btn.OnClick(func() {
			if actionURI != "" && ctx.Bus != nil {
				_, _ = ctx.DispatchAction(actionURI, bind.Args, controlURI)
			}
			if bind.OnClick != nil {
				bind.OnClick()
			}
		})
	}
	return btn
}

// Toggle renders a V6 M3 Expressive morphing switch/checkbox (rounded square when off
// ↔ full capsule circle in Seed Primary when on) with TargetTracker & ActionBus integration.
func Toggle(ctx *Context, id string, state StateBind[bool], action ActionBind) ui.Element {
	if ctx == nil {
		ctx = NewContext(ContextConfig{})
	}
	lk := ctx.LiveLook()
	controlURI := appkit.ControlURI(ctx.AppID, id, action.Params)
	actionURI := resolveActionURI(ctx, action.Action)

	on := false
	if state.Get != nil {
		on = state.Get()
	}

	accent := lk.Identity
	rad := float32(7)
	boxBg := theme.SurfaceLowest
	borderCol := accent.Primary.Alpha(0.58)
	if on {
		rad = 11
		boxBg = accent.Primary
		borderCol = accent.Primary
	}

	lbl := state.Label
	if lbl == "" {
		lbl = action.Label
	}
	if lbl == "" {
		lbl = id
	}

	wrap := ui.Row().Key("toggle:" + id).Style(
		style.Gap(8), style.Align(style.Center), style.Cursor(style.CursorPointer),
		style.Padding(3, 4), style.Radius(lk.RInner),
		style.Hover(style.Background(lk.RowHover)),
	).Role(ui.RoleCheckBox).Checked(on).Label(lbl).
		OnHover(func(in bool) {
			if ctx.Tracker != nil {
				ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
			}
		}).
		Draw(func(p *ui.Painter, r ui.Rect) {
			drawAgentFXOverlay(ctx, controlURI, actionURI, p, r, lk.RInner)
		})

	wrap.Children(func() {
		ui.Box().Key(" indicator:" + id).Style(
			style.Width(22), style.Height(22), style.Radius(rad), style.NoShrink(true),
			style.Background(boxBg), style.BorderWidth(2), style.BorderColor(borderCol),
			style.Origin(0.5, 0.5),
			ui.Animate(&ui.Transition{Pose: true, Colors: true}),
		).Children(func() {
			if on {
				ui.Icon(lucide.Check()).Style(style.FontSize(12), style.TextColor(accent.OnPrimary), style.Margin(style.AutoMargin))
			}
		})
		if state.Label != "" || action.Label != "" {
			ui.Column().Style(style.MinWidth(0), style.Gap(1)).Children(func() {
				text := state.Label
				if text == "" {
					text = action.Label
				}
				ui.Text(text).Style(style.FontSize(lk.Type.Body), style.FontWeight(550), style.TextColor(theme.Ink), style.SingleLine(true))
				if action.Subtitle != "" {
					ui.Text(action.Subtitle).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
				}
			})
		}
	})

	if !action.Disabled {
		wrap.OnClick(func() {
			next := !on
			if state.Set != nil {
				state.Set(next)
			}
			if actionURI != "" && ctx.Bus != nil {
				args := map[string]any{"value": next}
				for k, v := range action.Args {
					args[k] = v
				}
				_, _ = ctx.DispatchAction(actionURI, args, controlURI)
			}
			if action.OnClick != nil {
				action.OnClick()
			}
		})
	}
	return wrap
}

// TextField renders an MD3E Bright text input backed by ctx.StateBag with automatic
// 2-second NotifyUserTyping() human-first yield protection.
func TextField(ctx *Context, id string, bind FieldBind) *ui.TextInputElement {
	if ctx == nil {
		ctx = NewContext(ContextConfig{})
	}
	lk := ctx.LiveLook()
	controlURI := appkit.ControlURI(ctx.AppID, id, bind.Params)
	actionURI := resolveActionURI(ctx, bind.Action)

	draftKey := "draft:" + id
	sigKey := "sig:" + id
	var sig *ui.Signal[string]
	if rawSig, ok := ctx.StateBag.GetAny(sigKey); ok {
		sig, _ = rawSig.(*ui.Signal[string])
	}
	curVal := ctx.StateBag.GetString(draftKey)
	if sig == nil || sig.Peek() != curVal {
		sig = ui.NewSignal(curVal)
		ctx.StateBag.SetAny(sigKey, sig)
	}

	lbl := bind.Label
	if lbl == "" {
		lbl = bind.Placeholder
	}
	if lbl == "" {
		lbl = id
	}

	grow := bind.Grow
	if grow <= 0 {
		grow = 1
	}

	inp := ui.TextInput(sig).Placeholder(bind.Placeholder)
	inp.OnChange(func() {
		val := sig.Peek()
		ctx.StateBag.SetString(draftKey, val)
		if ctx.Tracker != nil {
			ctx.Tracker.NotifyUserTyping(controlURI)
		}
		if bind.OnChange != nil {
			bind.OnChange(val)
		}
	})
	inp.OnSubmit(func() {
		val := strings.TrimSpace(sig.Peek())
		if val == "" {
			return
		}
		if actionURI != "" && ctx.Bus != nil {
			argKey := strings.TrimSpace(bind.ArgKey)
			if argKey == "" {
				argKey = "text"
			}
			args := map[string]any{argKey: val}
			for k, v := range bind.ExtraArgs {
				args[k] = v
			}
			if _, err := ctx.DispatchAction(actionURI, args, controlURI); err == nil && bind.ClearOnSend {
				sig.Set("")
				ctx.StateBag.SetString(draftKey, "")
			}
		}
		if bind.OnSubmit != nil {
			bind.OnSubmit(val)
			if bind.ClearOnSend {
				sig.Set("")
				ctx.StateBag.SetString(draftKey, "")
			}
		}
	})
	el := inp.Key("field:" + id).Label(lbl)
	sizeSt := style.Of(style.Grow(grow), style.MinWidth(0))
	if bind.Width > 0 {
		sizeSt = style.Of(style.Width(bind.Width), style.MinWidth(0))
	}
	el.Style(
		sizeSt,
		style.Height(34), style.Padding(0, 12), style.Radius(lk.RField),
		style.FontSize(lk.Type.Body), style.TextColor(theme.Ink),
		style.PlaceholderColor(theme.Ink3),
		style.Background(lk.Field),
		style.BorderWidth(1), style.BorderColor(lk.Divider),
		style.Focused(style.BorderColor(lk.Identity.Primary), style.Background(theme.SurfaceLowest)),
	)
	el.OnHover(func(in bool) {
		if ctx.Tracker != nil {
			ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
		}
	})
	el.Draw(func(p *ui.Painter, r ui.Rect) {
		drawAgentFXOverlay(ctx, controlURI, actionURI, p, r, lk.RField)
	})
	return inp
}

// KPITile renders an addressable MD3E Bright metric tile that adapts cleanly
// across HostBoard, HostFloatingCard, and HostPinDock without double borders.
func KPITile(ctx *Context, id string, spec KPISpec) ui.Element {
	if ctx == nil {
		ctx = NewContext(ContextConfig{})
	}
	lk := ctx.LiveLook()
	controlURI := appkit.ControlURI(ctx.AppID, id, spec.Params)
	actionURI := resolveActionURI(ctx, spec.Action)

	clickable := actionURI != "" || spec.OnClick != nil

	if ctx.Host == HostPinDock {
		st := style.Of(
			style.Padding(6, 11), style.Radius(14), style.Gap(6),
			style.Align(style.Center), style.Background(lk.TonalBg),
		)
		if clickable {
			st = style.Of(st, style.Cursor(style.CursorPointer), style.Hover(style.Background(lk.SelBg)))
		}
		cell := ui.Row().Key("kpi:" + id).Style(st).
			OnHover(func(in bool) {
				if ctx.Tracker != nil {
					ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
				}
			}).
			Draw(func(p *ui.Painter, r ui.Rect) {
				drawAgentFXOverlay(ctx, controlURI, actionURI, p, r, 14)
			})
		if clickable {
			cell = cell.Role(ui.RoleButton).Label(fmt.Sprintf("%s %s", spec.Label, spec.Value))
		}
		cell.Children(func() {
			ui.Text(spec.Label).Style(style.FontSize(lk.Type.Caption), style.FontWeight(550), style.TextColor(theme.Ink2), style.SingleLine(true))
			ui.Text(spec.Value + spec.Suffix).Style(
				style.Font(theme.Display), style.FontSize(lk.Type.Body+1), style.FontWeight(750),
				style.FontFeatures("tnum"), style.TextColor(lk.Identity.Primary), style.SingleLine(true),
			)
		})
		if clickable {
			cell.OnClick(func() {
				if actionURI != "" && ctx.Bus != nil {
					_, _ = ctx.DispatchAction(actionURI, spec.Args, controlURI)
				}
				if spec.OnClick != nil {
					spec.OnClick()
				}
			})
		}
		return cell
	}

	if len(spec.Points) >= 2 && ctx.ContainerDepth >= 1 {
		wrap := ui.Row().Key("kpi:" + id).Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).
			OnHover(func(in bool) {
				if ctx.Tracker != nil {
					ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
				}
			}).
			Draw(func(p *ui.Painter, r ui.Rect) {
				drawAgentFXOverlay(ctx, controlURI, actionURI, p, r, 16)
			})
		wrap.Children(func() {
			kit.SparklineKPI("sp:"+id, lk.Identity, spec.Label, spec.Value, spec.Suffix, spec.Meta, spec.Points)
		})
		return wrap
	}

	// Respect One-Container Rule: borderless tonal surface when nested inside an outer tile/card.
	bg := lk.TonalBg
	borderW := float32(0)
	borderCol := style.Transparent
	if ctx.Host == HostBoard && ctx.ContainerDepth == 0 {
		bg = lk.Tile
		borderW = lk.TileBorderW
		borderCol = lk.TileBorder
	}
	st := style.Of(
		style.Grow(1), style.Basis(0), style.MinWidth(0),
		style.Padding(10, 12), style.Gap(3), style.Radius(lk.RInner+2),
		style.Background(bg), style.BorderWidth(borderW), style.BorderColor(borderCol),
	)
	if clickable {
		st = style.Of(st, style.Cursor(style.CursorPointer), style.Hover(style.Background(lk.RowHover.Over(bg))))
	}
	tile := ui.Column().Key("kpi:" + id).Style(st).
		OnHover(func(in bool) {
			if ctx.Tracker != nil {
				ctx.Tracker.SetHovered(controlURI, ctx.Host, in)
			}
		}).
		Draw(func(p *ui.Painter, r ui.Rect) {
			drawAgentFXOverlay(ctx, controlURI, actionURI, p, r, lk.RInner+2)
		})
	if clickable {
		tile = tile.Role(ui.RoleButton).Label(spec.Label)
	}
	tile.Children(func() {
		ui.Text(spec.Label).Style(style.FontSize(lk.Type.Caption), style.FontWeight(600), style.TextColor(theme.Ink3), style.SingleLine(true))
		valFg := theme.Ink
		if spec.Active {
			valFg = lk.Identity.Primary
		}
		ui.Row().Style(style.Align(style.Baseline), style.Gap(2)).Children(func() {
			ui.Text(spec.Value).Style(
				style.Font(theme.Display), style.FontSize(lk.Type.Title+3), style.FontWeight(750),
				style.LetterSpacing(-0.4), style.FontFeatures("tnum"), style.TextColor(valFg), style.SingleLine(true),
			)
			if spec.Suffix != "" {
				ui.Text(spec.Suffix).Style(style.FontSize(lk.Type.Caption), style.FontWeight(650), style.TextColor(theme.Ink2), style.SingleLine(true))
			}
		})
		if spec.Meta != "" {
			ui.Text(spec.Meta).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
		}
	})
	if clickable {
		tile.OnClick(func() {
			if actionURI != "" && ctx.Bus != nil {
				_, _ = ctx.DispatchAction(actionURI, spec.Args, controlURI)
			}
			if spec.OnClick != nil {
				spec.OnClick()
			}
		})
	}
	return tile
}
