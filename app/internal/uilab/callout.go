package uilab

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	mdparser "github.com/egoist/mygo/ui/markdown/parser"

	"agentlite/internal/mathtex"
	"agentlite/internal/theme"
)

// CalloutJumpLabel is the text of the chip on a callout that has an anchor.
const CalloutJumpLabel = "定位章节 →"

func normalizeCalloutTone(raw string) string {
	switch NormalizeTone(raw, "") {
	case "primary":
		return "primary"
	case "ok":
		return "success"
	case "warn":
		return "warning"
	case "danger":
		return "danger"
	default:
		return "info"
	}
}

func calloutSeed(tone string) theme.SeedPalette {
	switch tone {
	case "primary":
		return theme.Seed(theme.SeedIris)
	case "success":
		return theme.Seed(theme.SeedMoss)
	case "warning":
		return theme.Seed(theme.SeedOchre)
	case "danger":
		return theme.Seed(theme.SeedTerracotta)
	default:
		return theme.Seed(theme.SeedSlate)
	}
}

// SetOnJumpAnchor sets the function called when the user clicks a callout that
// has an anchor. Pass nil to remove it.
func (inst *LabInstance) SetOnJumpAnchor(fn func(anchor string)) {
	if inst == nil {
		return
	}
	inst.mu.Lock()
	inst.onJumpAnchor = fn
	inst.mu.Unlock()
}

// jumpToAnchor calls the jump callback outside the lock, so that the callback
// may use the instance.
func (inst *LabInstance) jumpToAnchor(anchor string) {
	if inst == nil || anchor == "" {
		return
	}
	inst.mu.RLock()
	fn := inst.onJumpAnchor
	inst.mu.RUnlock()
	if fn != nil {
		fn(anchor)
	}
}

// ActiveCalloutAnchors returns the distinct non-empty anchors of the callouts
// whose when condition currently holds, in document order. It evaluates only
// the callouts, not the plots and scenes, so it is cheap to call on each drag.
func (inst *LabInstance) ActiveCalloutAnchors() []string {
	if inst == nil {
		return nil
	}
	inst.mu.RLock()
	compiled := inst.LastCompiled
	inst.mu.RUnlock()
	if compiled == nil {
		return nil
	}
	callouts := collectCallouts(compiled.children, nil)
	if len(callouts) == 0 {
		return nil
	}
	lite := *compiled
	lite.children = callouts

	var anchors []string
	seen := map[string]bool{}
	for _, c := range Evaluate(&lite, inst.ValuesCopy()).Callouts {
		if c.Anchor != "" && !seen[c.Anchor] {
			seen[c.Anchor] = true
			anchors = append(anchors, c.Anchor)
		}
	}
	return anchors
}

func collectCallouts(nodes []compiledNode, out []compiledNode) []compiledNode {
	for _, n := range nodes {
		switch n.kind {
		case NodeCallout:
			out = append(out, n)
		case NodeRow:
			out = collectCallouts(n.row.children, out)
		case NodeTabs:
			for _, tb := range n.tabs.tabs {
				out = collectCallouts(tb.children, out)
			}
		}
	}
	return out
}

// RenderCallout draws a visible callout as a tonal banner. With an anchor, the
// banner shows the jump chip and a click anywhere on it calls the function set
// with SetOnJumpAnchor. A Lab renderer calls it for each NodeCallout.
func RenderCallout(inst *LabInstance, c EvalCallout) {
	if strings.TrimSpace(c.Text) == "" && c.Anchor == "" {
		return
	}
	seed := calloutSeed(c.Tone)
	attrs := []style.Attr{
		style.Width(style.Fill), style.Padding(10, 14), style.Gap(10), style.Radius(14),
		style.Align(style.Center), style.Background(seed.Container), style.NoShrink(true),
	}
	if c.Anchor != "" {
		attrs = append(attrs,
			style.Cursor(style.CursorPointer),
			style.Hover(style.Background(seed.Container.MixOklab(seed.Primary, 0.10))),
		)
	}
	banner := ui.Row().Key(fmt.Sprintf("lab-callout-%d", c.Offset)).Style(attrs...).Children(func() {
		ui.Box().Style(style.Width(8), style.Height(8), style.Radius(999), style.Background(seed.Primary), style.NoShrink(true))
		txtCol := ui.Column().Style(style.Grow(1), style.MinWidth(0))
		if c.Anchor != "" {
			txtCol.IgnoreInput(true)
		}
		txtCol.Children(func() {
			renderCalloutText(c.Text, seed.OnContainer)
		})
		if c.Anchor != "" {
			ui.Box().Style(
				style.Padding(4, 10), style.Radius(999), style.Background(seed.Primary), style.NoShrink(true),
			).Children(func() {
				ui.Text(CalloutJumpLabel).Style(
					style.FontSize(12), style.FontWeight(600), style.TextColor(seed.OnPrimary), style.SingleLine(true),
				)
			})
		}
	})
	if c.Anchor != "" {
		anchor := c.Anchor
		banner.Role(ui.RoleButton).Label(CalloutJumpLabel + " " + anchor).Focusable().OnClick(func() {
			inst.jumpToAnchor(anchor)
		})
	}
}

func renderCalloutText(text string, color style.Color) {
	if !strings.Contains(text, "$") {
		ui.Text(text).Style(style.FontSize(13), style.FontWeight(500), style.TextColor(color))
		return
	}
	markdown.View(text, &markdown.Options{
		Extensions: mdparser.Default | mdparser.ExtDollarMath,
		InlineMath: func(tex string, size float32) (markdown.InlineObject, bool) {
			return mathtex.InlineObject(tex, size, func() style.Color { return color })
		},
		Math: func(tex string) {
			mathtex.BlockElement(tex, 15, color, nil)
		},
	})
}
