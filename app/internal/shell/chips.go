package shell

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/theme"
)

// Bottom App Launcher Bar: renders directly under the Chat panel inside the
// panel's single transparent window. Dedicated strictly to opening desktop
// Apps (built-in + custom L2), dynamically matching what the user types with
// stable keys so typing NEVER replays entrance animations.

const (
	chipsW   = 470
	chipsPad = 16 // room for their shadows in standalone tests
	chipsGap = 16
)

// chipsShown reports whether the bottom App launcher bar should show under the panel.
// Shown ONLY while the user is actively typing a matching app name so idle chat
// stays uncluttered and relies on a single unified pastel NEXT STEPS stream.
func (s *Shell) chipsShown() bool {
	return s.panel != nil && s.panel.IsVisible() && !s.panelClosing &&
		strings.TrimSpace(s.chat.input) != "" &&
		len(s.appLauncherChips()) > 0 && !s.chat.running &&
		!s.needsSetup() && s.chat.status != agent.Offline
}

func (s *Shell) hideChipsAnimated() {
	s.invalidate()
}

// updateChips notifies reactive views so the bottom App launcher bar refreshes
// cleanly without replaying bouncy entrance animations on keystrokes.
func (s *Shell) updateChips() {
	s.invalidate()
}

// appMatchAliases maps app IDs to bilingual search hints so typing Chinese or
// English keywords (e.g. "待办", "笔记", "计时", "读书") immediately matches
// the right desktop App in the bottom launcher bar.
func appMatchAliases(id, label string) string {
	low := strings.ToLower(id + " " + label)
	var extra string
	switch {
	case strings.HasPrefix(id, "today:"):
		extra = "今日 今天 概览 日程 brief today review"
	case strings.HasPrefix(id, "todo:"):
		extra = "待办 任务 清单 todo task"
	case strings.HasPrefix(id, "note:"):
		extra = "笔记 记录 文档 note memo"
	case strings.HasPrefix(id, "reminder:"):
		extra = "提醒 闹钟 reminder alert"
	case strings.HasPrefix(id, "timer:"):
		extra = "计时 专注 番茄 timer focus"
	case strings.HasPrefix(id, "clip:"):
		extra = "剪贴板 复制 clip history"
	case strings.HasPrefix(id, "snippet:"):
		extra = "片段 模板 常用语 snippet"
	case id == "builtin:apps":
		extra = "应用 插件 app plugin"
	case id == "builtin:mcp":
		extra = "mcp 服务 工具 server"
	case id == "builtin:skills":
		extra = "技能 规范 skill"
	case id == "builtin:tasks":
		extra = "后台 任务 进度 异步 background task worker"
	case id == "builtin:settings":
		extra = "设置 配置 偏好 setting"
	case id == "builtin:catalog":
		extra = "全部 能力 清单 everything catalog"
	}
	return low + " " + extra
}

// appLauncherChips returns up to 4 desktop App open buttons for the bottom bar.
// When the input is empty, it shows the top ranked / custom Apps; while typing,
// it live-filters all installed Open Apps to match the user's draft.
func (s *Shell) appLauncherChips() []capability.Chip {
	var pool []capability.Chip
	seen := map[string]bool{}
	add := func(ch capability.Chip) {
		if ch.Kind != capability.Open || ch.ID == "" || seen[ch.ID] {
			return
		}
		seen[ch.ID] = true
		pool = append(pool, ch)
	}
	// 1. Prioritize Open-App chips from current turn / ranker.
	for _, ch := range s.chat.chips {
		add(ch)
	}
	for _, ch := range s.ranked {
		add(ch)
	}
	// 2. Include user's custom L2 Apps first so self-built apps are always easy to reach.
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Builtin || p.Manifest.PrimaryView == "" {
				continue
			}
			if ch, err := s.reg.Chip(p.Manifest.PrimaryView, p.Manifest.Name, nil, "launcher"); err == nil {
				add(ch)
			}
		}
	}
	// 3. Include all remaining zero-arg Open capabilities.
	for _, cp := range s.reg.All() {
		if cp.Kind != capability.Open || len(cp.Needs) > 0 {
			continue
		}
		if ch, err := s.reg.Chip(cp.ID, "", nil, "launcher"); err == nil {
			add(ch)
		}
	}

	q := strings.TrimSpace(s.chat.input)
	if q == "" {
		if len(pool) > 4 {
			return pool[:4]
		}
		return pool
	}

	// While typing, match against Open Apps (supports Chinese & English keywords).
	var matched []capability.Chip
	for _, ch := range pool {
		hay := appMatchAliases(ch.ID, ch.Label)
		if apps.Matches(hay, q) || strings.Contains(hay, strings.ToLower(q)) {
			matched = append(matched, ch)
			if len(matched) == 4 {
				break
			}
		}
	}
	return matched
}

// chipsInline renders the bottom App Launcher buttons directly inside PanelView.
// Stable keys ("appchip:" + ch.ID) prevent keystroke animation re-triggers.
func (s *Shell) chipsInline() {
	list := s.appLauncherChips()
	if len(list) == 0 {
		return
	}
	ui.Row().Key("chips").Style(style.Wrap(true), style.Gap(8), style.Justify(style.End)).Children(func() {
		for i, ch := range list {
			ch := ch
			s.chipView(i, ch, "appchip:"+ch.ID).OnClick(func() {
				if !s.panelClosing {
					s.runChip(ch)
				}
			})
		}
	})
}

func (s *Shell) chipsView() {
	c := ui.Current()
	s.attachView(c)
	c.SetTheme(theme.Pieces())
	c.Root().Style(style.Background(style.Transparent))
	ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.Transparent)).Children(func() {
		ui.Dynamic(func() {
			_ = s.revSig().Get()
			list := s.chat.chips
			if len(list) == 0 {
				list = s.appLauncherChips()
			}
			ui.Row().Key("chips").Style(style.Wrap(true), style.Gap(10), style.Justify(style.End), style.Padding(chipsPad)).Children(func() {
				for i, ch := range list {
					ch := ch
					s.chipView(i, ch, fmt.Sprintf("appchip:%s", ch.ID)).OnClick(func() {
						s.runChip(ch)
					})
				}
			})
		})
	})
}

// chipView renders one tactile App Launcher pill without replaying deal-in
// animations on keystrokes.
func (s *Shell) chipView(i int, ch capability.Chip, id string) ui.Element {
	seed := theme.Seed(ch.ID)
	if p, ok := s.plugins.ByView(ch.ID); ok && !p.Builtin && p.Manifest.Tone != "" {
		seed = theme.Seed(p.Manifest.Tone)
	}
	bg, fg := seed.Primary, seed.OnPrimary
	if ch.Kind == capability.Ask {
		bg, fg = theme.Paper, theme.Ink
	}
	r := float32(-2.5)
	if i%2 == 1 {
		r = 2.5
	}
	chip := ui.Row().Key(id).Style(
		style.Height(38), style.Padding(0, 14, 0, 11), style.Gap(8), style.Radius(14),
		style.Align(style.Center), style.Cursor(style.CursorPointer),
		style.Background(bg),
		style.Shadow(style.BoxShadow{X: 0, Y: 12, Blur: 22, Spread: -14, Color: style.RGBA(0, 0, 0, 0.65)}),
		style.Hover(
			style.Y(-4), style.Rotate(r),
			style.Shadow(style.BoxShadow{X: 0, Y: 18, Blur: 28, Spread: -14, Color: style.RGBA(0, 0, 0, 0.78)}),
		),
		style.Pressed(style.Scale(0.94)),
		ui.Animate(&ui.Transition{Pose: true, Shadow: true, Animation: snap}),
	).Label(ch.Label).Role(ui.RoleButton).Focusable()
	return chip.Children(func() {
		if ch.Kind == capability.Ask {
			ui.Icon(iconSpark).Style(style.FontSize(14), style.TextColor(seed.Primary))
		} else {
			ui.Icon(s.appIcon(ch.ID)).Style(style.FontSize(14), style.TextColor(fg))
		}
		ui.Text(ch.Label).Style(style.FontSize(13), style.FontWeight(650), style.TextColor(fg), style.SingleLine(true))
	})
}
