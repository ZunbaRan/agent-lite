package shell

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/theme"
)

// inlineCardRef anchors a popped desktop fragment card (opened via open_fragment)
// right inside the chat stream above the agent's reply bubble, so the user can
// reopen or refocus the card in one click even after closing or stowing it.
type inlineCardRef struct {
	fragID   string
	params   map[string]string
	inst     string
	title    string
	category string
	subtitle string
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	maps.Copy(out, in)
	return out
}

func sameStringMap(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func parseOpenFragmentStepArgs(rawArgs string) (id string, params map[string]string, ok bool) {
	rawArgs = strings.TrimSpace(rawArgs)
	if rawArgs == "" {
		return "", nil, false
	}
	var payload struct {
		ID     string            `json:"id"`
		Params map[string]string `json:"params"`
	}
	if err := json.Unmarshal([]byte(rawArgs), &payload); err != nil {
		return "", nil, false
	}
	id = strings.TrimSpace(payload.ID)
	if id == "" {
		return "", nil, false
	}
	return id, cloneStringMap(payload.Params), true
}

// buildInlineCardRef resolves localized title, category badge, and concise
// subtitle for a fragment opened by the Agent (works both live with f != nil
// and during session restore with f == nil).
func (s *Shell) buildInlineCardRef(f *fragment, rawID string, params map[string]string) *inlineCardRef {
	fragID := strings.TrimSpace(rawID)
	if f != nil && strings.TrimSpace(f.id) != "" {
		fragID = f.id
	}
	if fragID == "" {
		return nil
	}
	clonedParams := cloneStringMap(params)
	if f != nil && len(clonedParams) == 0 && len(f.params) > 0 {
		clonedParams = cloneStringMap(f.params)
	}

	ref := &inlineCardRef{
		fragID: fragID,
		params: clonedParams,
	}
	if f != nil {
		ref.inst = f.inst
		it := s.recallItem(f)
		ref.title = strings.TrimSpace(it.title)
		ref.category = strings.TrimSpace(it.sub)
	}

	// Enrich setting micro-cards (e.g. builtin:setting?key=smart_suggest or surface:setting:...)
	settingKey := ""
	if fragID == "builtin:setting" && clonedParams != nil {
		settingKey = strings.TrimSpace(clonedParams["key"])
	} else if k, ok := strings.CutPrefix(fragID, "surface:setting:"); ok {
		settingKey = strings.TrimSpace(k)
	}
	if settingKey != "" {
		if snap, ok := s.GetSettingSnapshot(settingKey); ok {
			if strings.TrimSpace(snap.Title) != "" {
				ref.title = strings.TrimSpace(snap.Title)
			}
			if strings.TrimSpace(snap.Subtitle) != "" {
				ref.subtitle = strings.TrimSpace(snap.Subtitle)
			}
		}
		if ref.category == "" {
			ref.category = s.tr("设置", "Settings")
		}
	}

	// Enrich surface:* cards (projects, modules, artifacts, settings, etc.)
	if sid, ok := ParseSurfaceFragmentID(fragID); ok {
		if spec, found := s.LookupSurface(sid); found {
			if ref.title == "" && strings.TrimSpace(spec.Title) != "" {
				ref.title = strings.TrimSpace(spec.Title)
			}
			if ref.subtitle == "" && strings.TrimSpace(spec.Subtitle) != "" {
				ref.subtitle = strings.TrimSpace(spec.Subtitle)
			}
		}
	}

	// Fallback title & category when hydrating from persisted session history (f == nil).
	if ref.title == "" {
		if s.reg != nil {
			if c, ok := s.reg.Get(fragID); ok && strings.TrimSpace(c.Label) != "" {
				ref.title = strings.TrimSpace(c.Label)
			}
		}
	}
	if ref.title == "" && s.plugins != nil {
		if p, ok := s.plugins.ByView(fragID); ok && strings.TrimSpace(p.Manifest.Name) != "" {
			ref.title = strings.TrimSpace(p.Manifest.Name)
			if ref.category == "" && !p.Builtin {
				ref.category = s.tr("自建应用", "Custom App")
			}
		}
	}
	if ref.title == "" {
		switch fragID {
		case "builtin:settings":
			ref.title = s.tr("全部设置", "Settings")
			ref.category = s.tr("设置", "Settings")
		case "builtin:setting":
			ref.title = s.tr("快捷设置", "Quick Setting")
			ref.category = s.tr("设置", "Settings")
		case "builtin:permissions":
			ref.title = s.tr("系统权限授权", "Mac Permissions")
			ref.category = s.tr("系统", "System")
		case "builtin:workspace":
			ref.title = s.tr("工作区与会话", "Workspace & Sessions")
			ref.category = s.tr("工作区", "Workspace")
		case "builtin:artifacts":
			ref.title = s.tr("成果库", "Artifacts")
			ref.category = s.tr("成果", "Artifacts")
		case "builtin:tasks":
			ref.title = s.tr("后台任务", "Background Tasks")
			ref.category = s.tr("任务", "Tasks")
		case "builtin:rules":
			ref.title = s.tr("规则与治理", "Rules & Governance")
			ref.category = s.tr("规则", "Rules")
		case "builtin:connectors":
			ref.title = s.tr("连接器", "Connectors")
			ref.category = s.tr("连接器", "Connectors")
		case "builtin:inbox":
			ref.title = s.tr("收件箱", "Inbox")
			ref.category = s.tr("消息", "Inbox")
		case "builtin:a2a":
			ref.title = s.tr("局域网助理协作", "LAN A2A")
			ref.category = s.tr("协作", "A2A")
		case "builtin:ideas":
			ref.title = s.tr("灵感收件箱", "Ideas")
			ref.category = s.tr("灵感", "Ideas")
		case "disk:analyzer":
			ref.title = s.tr("磁盘与工作雷达", "Disk Analyzer")
			ref.category = s.tr("系统", "System")
		case "todo:list":
			ref.title = s.tr("待办清单", "Todos")
			ref.category = s.tr("待办", "Todos")
		case "calendar:view":
			ref.title = s.tr("日历", "Calendar")
			ref.category = s.tr("日程", "Calendar")
		case "calendar:gantt":
			ref.title = s.tr("项目甘特图", "Gantt Timeline")
			ref.category = s.tr("日程", "Calendar")
		case "clip:history":
			ref.title = s.tr("剪贴板历史", "Clipboard History")
			ref.category = s.tr("剪贴板", "Clipboard")
		default:
			ref.title = fragID
		}
	}
	if ref.category == "" {
		switch {
		case strings.HasPrefix(fragID, "todo:"):
			ref.category = s.tr("待办", "Todos")
		case strings.HasPrefix(fragID, "calendar:"):
			ref.category = s.tr("日程", "Calendar")
		case strings.HasPrefix(fragID, "note:"):
			ref.category = s.tr("笔记", "Notes")
		case strings.HasPrefix(fragID, "reminder:"):
			ref.category = s.tr("提醒", "Reminders")
		case strings.HasPrefix(fragID, "timer:"):
			ref.category = s.tr("计时器", "Timer")
		case strings.HasPrefix(fragID, "surface:setting") || fragID == "builtin:setting" || fragID == "builtin:settings":
			ref.category = s.tr("设置", "Settings")
		case strings.HasPrefix(fragID, "surface:module:"):
			ref.category = s.tr("工作模块", "Module")
		case strings.HasPrefix(fragID, "surface:artifact:"):
			ref.category = s.tr("成果", "Artifacts")
		default:
			ref.category = s.tr("卡片", "Card")
		}
	}
	return ref
}

// recordAgentFragmentCardRef inserts a compact clickable card bubble into the
// active chat stream whenever the Agent pops a desktop card via open_fragment.
// Deduplicates consecutive identical references within the same turn.
func (s *Shell) recordAgentFragmentCardRef(f *fragment, rawID string, params map[string]string) {
	ref := s.buildInlineCardRef(f, rawID, params)
	if ref == nil {
		return
	}
	// Deduplicate within the current turn (scanning backwards only until the last user message).
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m == nil {
			continue
		}
		if m.role == roleUser {
			break
		}
		if m.role == roleCard && m.cardRef != nil &&
			m.cardRef.fragID == ref.fragID && sameStringMap(m.cardRef.params, ref.params) {
			m.cardRef.inst = ref.inst
			m.cardRef.title = ref.title
			m.cardRef.category = ref.category
			if ref.subtitle != "" {
				m.cardRef.subtitle = ref.subtitle
			}
			s.invalidate()
			return
		}
	}
	s.addMsg(&message{role: roleCard, cardRef: ref, done: true})
	s.invalidate()
}

// findLiveFragmentForRef locates the live desktop fragment backing ref, if still open/stowed.
func (s *Shell) findLiveFragmentForRef(ref *inlineCardRef) *fragment {
	if ref == nil {
		return nil
	}
	if ref.inst != "" {
		if f := s.frags.byInst(ref.inst); f != nil {
			return f
		}
	}
	if f := s.frags.byID(ref.fragID); f != nil {
		if ref.fragID != "builtin:setting" || ref.params["key"] == "" ||
			normalizeSettingKey(f.params["key"]) == normalizeSettingKey(ref.params["key"]) {
			return f
		}
	}
	if ref.fragID == "builtin:setting" && ref.params["key"] != "" {
		if f := s.frags.byID(settingPageID(ref.params["key"])); f != nil {
			return f
		}
	}
	return nil
}

// reopenInlineCardRef brings an existing/stowed card to the front or reopens a
// closed card with its exact original fragment ID and params.
func (s *Shell) reopenInlineCardRef(ref *inlineCardRef) {
	if ref == nil || ref.fragID == "" {
		return
	}
	if live := s.findLiveFragmentForRef(ref); live != nil {
		f := s.openFragment(live.id, cloneStringMap(ref.params), "user")
		if f != nil {
			ref.inst = f.inst
		}
		return
	}
	f := s.openFragment(ref.fragID, cloneStringMap(ref.params), "user")
	if f != nil {
		ref.inst = f.inst
	}
}

// inlineCardRefLiveState returns a concise localized status hint and whether
// the target card is currently visible on the desktop.
func (s *Shell) inlineCardRefLiveState(ref *inlineCardRef) (status string, visible bool) {
	live := s.findLiveFragmentForRef(ref)
	if live == nil {
		return s.tr("点击重新打开卡片", "Click to reopen card"), false
	}
	if live.stowed || live.autoStow {
		return s.tr("已收起 · 点击恢复", "Stowed · Click to restore"), false
	}
	return s.tr("已打开 · 点击聚焦", "Open · Click to focus"), true
}

// renderInlineCardRefBubble renders a compact, clickable mini-card pill inside
// the chat stream (aligned flush with the AI reply bubble directly beneath it).
func (s *Shell) renderInlineCardRefBubble(m *message, alignToAgentAvatar bool) {
	if m == nil || m.cardRef == nil {
		return
	}
	ref := m.cardRef
	seed := theme.Seed(ref.fragID)
	ico := s.appIcon(ref.fragID)
	title := strings.TrimSpace(ref.title)
	if title == "" {
		title = ref.fragID
	}

	outerStyle := style.Of(style.Width(style.Fill), style.Align(style.Start))
	if alignToAgentAvatar {
		outerStyle = style.Of(outerStyle, style.Padding(0, 0, 0, 42))
	}

	tip := title
	if strings.TrimSpace(ref.subtitle) != "" {
		tip += " · " + strings.TrimSpace(ref.subtitle)
	}

	ui.Row().Key(fmt.Sprintf("cm-cardref-%d", m.id)).Style(outerStyle).Children(func() {
		cardEl := ui.Row().Key(fmt.Sprintf("cm-cardref-btn-%d", m.id)).Group().Role(ui.RoleButton).Label(title).
			Tooltip(tip).
			Style(
				style.Width(244), style.MaxWidth(style.Percent(100)), style.Padding(9, 13, 9, 10), style.Gap(10),
				style.Radius(14), style.Align(style.Center), style.Cursor(style.CursorPointer),
				style.Overflow(style.Clip),
				style.Background(theme.SurfaceLowest),
				style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceLow), style.BorderColor(theme.Ink3.Alpha(0.38))),
			).OnClick(func() {
				s.reopenInlineCardRef(ref)
			})
		s.enter(cardEl, fmt.Sprintf("c:cardref:%d", m.id), style.Transform{Y: 6, Scale: 0.985}, style.Transform{}, ui.Animation{
			Spring: ui.SpringOptions{Duration: 220 * time.Millisecond, Bounce: 0.04},
		})
		cardEl.Children(func() {
			// Left tinted icon tile
			ui.Box().Style(
				style.Width(32), style.Height(32), style.Radius(9), style.NoShrink(true),
				style.Background(seed.Container),
			).Children(func() {
				ui.Icon(ico).Style(style.FontSize(15), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
			})

			// Middle title + category pill + reactive status/subtitle (ellipsized inside fixed width)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2), style.Overflow(style.Clip)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.MinWidth(0)).Children(func() {
					ui.Text(title).Style(
						style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
						style.SingleLine(true), style.Shrink(1), style.MinWidth(0),
					)
					if ref.category != "" {
						ui.Row().Style(
							style.Padding(1, 7), style.Radius(999), style.Gap(4), style.Align(style.Center),
							style.NoShrink(true), style.Background(theme.SurfaceContainer),
						).Children(func() {
							ui.Dynamic(func() {
								_ = s.revSig().Get()
								_, vis := s.inlineCardRefLiveState(ref)
								dotCol := theme.Ink3.Alpha(0.45)
								if vis {
									dotCol = seed.Primary
								}
								ui.Box().Style(style.Width(5), style.Height(5), style.Radius(3), style.Background(dotCol), style.NoShrink(true))
							})
							ui.Text(ref.category).Style(style.FontSize(10.5), style.FontWeight(550), style.TextColor(theme.Ink2), style.NoWrap(true))
						})
					}
				})

				ui.Dynamic(func() {
					_ = s.revSig().Get()
					stateText, vis := s.inlineCardRefLiveState(ref)
					sub := stateText
					if ref.subtitle != "" {
						if vis {
							sub = ref.subtitle
						} else {
							sub = stateText + " · " + ref.subtitle
						}
					}
					ui.Text(sub).Style(
						style.Width(style.Fill), style.FontSize(11.5), style.TextColor(theme.Ink3),
						style.SingleLine(true), style.MinWidth(0),
					)
				})
			})

			// Right open/reopen arrow
			ui.Icon(lucide.ArrowUpRight()).Style(
				style.FontSize(14), style.TextColor(theme.Ink3), style.NoShrink(true),
				style.GroupHover(style.TextColor(theme.Ink)),
			)
		})
	})
}
