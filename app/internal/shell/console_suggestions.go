package shell

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

// consoleSugItem represents one contextual suggestion chip above the Board/IM
// or Workbench composer (Amp-style: circular send arrow, bold lead + muted tail,
// optional recommended flag for the hand-drawn green curved pointer arrow).
type consoleSugItem struct {
	label       string
	lead        string
	tail        string
	prompt      string
	fill        bool
	recommended bool
	chip        capability.Chip
}

// projectDisplayTitle resolves a mounted or stored project ID into its user-facing title.
func (s *Shell) projectDisplayTitle(id string) string {
	id = strings.TrimSpace(id)
	if id == "" {
		return ""
	}
	if s.mem != nil {
		resolved := s.mem.ResolveProjectAlias(id)
		if p, err := s.mem.GetProject(resolved); err == nil && strings.TrimSpace(p.Title) != "" {
			return strings.TrimSpace(p.Title)
		}
	}
	return id
}

// consoleComposerSuggestions computes up to 3 context-aware suggestions for the
// active chat session (IM Chat or Workbench):
//   - After conversation turns: Layer 1 async LLM contextual follow-ups first,
//     then agent show_chips, then turn-content-derived follow-ups.
//   - On a brand-new / empty IM chat: dynamically grounded in the active
//     session's role (specialist Bot, Bot Group, mounted Project) or live
//     workspace state (open todos, active projects, specialist bots, time of day).
//   - On Workbench: returns follow-ups ONLY after a completed assistant reply
//     (keeping blank/user-only workbenches clean).
func (s *Shell) consoleComposerSuggestions() []consoleSugItem {
	if s.chat.running || s.console.attachMenuOpen || s.needsSetup() {
		return nil
	}
	wb := s.isWorkbenchSessionActive()
	if wb && s.latestCompletedAgentMsgID() == 0 {
		return nil
	}

	var out []consoleSugItem
	seen := map[string]bool{}
	add := func(it consoleSugItem) {
		if len(out) >= 3 {
			return
		}
		lbl := strings.TrimSpace(it.label)
		if lbl == "" {
			return
		}
		key := strings.ToLower(lbl)
		if seen[key] {
			return
		}
		seen[key] = true
		it.label = lbl
		if it.prompt == "" && it.chip.ID == "" {
			it.prompt = lbl
		}
		if it.lead == "" {
			it.lead, it.tail = splitLeadTail(it.label)
		}
		out = append(out, it)
	}

	if len(s.chat.msgs) > 0 {
		// While async Layer 1 LLM SuggestNext is in flight right after TurnDone or
		// session restore, hold briefly so stale fallback chips don't double-jump.
		if s.panelPendingNextSugs() {
			return nil
		}
		if s.settings.get().smartSuggestEnabled() && len(s.sug.nextItems) > 0 {
			for _, it := range s.sug.nextItems {
				add(consoleSugItem{
					label:       it.Prompt,
					lead:        it.Lead,
					tail:        it.Tail,
					prompt:      it.Prompt,
					recommended: it.Recommended,
				})
			}
			if len(out) > 0 {
				return out
			}
		}
		// made: the model answered for this turn. With no replies it said
		// nothing follows, so only what the agent itself offered as chips
		// shows, and never a local guess.
		made := s.settings.get().smartSuggestEnabled() && s.sug.nextMade
		if s.chat.turnHadChips && len(s.chat.chips) > 0 {
			for _, ch := range s.chat.chips {
				lbl := s.localizeChipLabel(ch)
				add(consoleSugItem{label: lbl, chip: ch})
			}
			if len(out) > 0 {
				return out
			}
		}
		if made {
			return nil
		}
		s.deriveTurnContextualSuggestions(add)
		return out
	}

	if wb {
		return nil
	}
	s.deriveEmptySessionSuggestions(add)
	return out
}

// deriveTurnContextualSuggestions is the pills' only local fallback, for
// a turn no model wrote replies for (none configured, offline, the call
// failed): what the assistant itself offered to do next in its reply
// ("需要的话我可以…", "要不要我…", "Want me to …"), as the user would ask
// for it (ReplyOffers), without the ones that read as code. There are no
// canned templates: a reply that offers nothing gets no pills.
func (s *Shell) deriveTurnContextualSuggestions(add func(consoleSugItem)) {
	_, aText := s.latestTurnText()
	offers := OfferReplies(aText)
	hasHighlight := len(offers) > 0 && s.activeHighlightQuote(aText) != ""
	for i, o := range offers {
		add(consoleSugItem{label: o, prompt: o, recommended: i == 0 && hasHighlight})
	}
}

// deriveEmptySessionSuggestions generates live workspace-grounded starter pills
// when an IM chat has 0 messages (tailored to Bot role, Group, Mounted Project,
// or live Todos / Projects / Bots / Time of Day).
func (s *Shell) deriveEmptySessionSuggestions(add func(consoleSugItem)) {
	rec := s.activeSession()

	// 1. Specialist Bot 1-on-1 chat: ground starters in this Bot's actual specialty.
	if rec != nil && rec.Kind == "bot" && rec.BotID != "" {
		b := s.botProfileOrStub(rec.BotID)
		roleLow := strings.ToLower(b.Name + " " + b.Role + " " + b.SystemPrompt)
		switch {
		case containsAny(roleLow, "bug", "排查", "缺陷", "测试", "qa", "猎手"):
			add(consoleSugItem{label: s.tr("帮你结构化记录并排查一个新发现的异常", "Log and root-cause a newly observed bug")})
			add(consoleSugItem{label: s.tr("梳理当前改动最容易踩坑的边界用例", "List high-risk edge cases for recent changes")})
			add(consoleSugItem{label: s.tr("按严重级别盘点近期需要优先修复的问题", "Triage top issues by severity")})
		case containsAny(roleLow, "架构", "评审", "代码", "arch", "review"):
			add(consoleSugItem{label: s.tr("评审一段设计方案的并发与扩展性风险", "Review concurrency and scaling risks in a design")})
			add(consoleSugItem{label: s.tr("对比两种实现路径的复杂度与取舍", "Compare trade-offs between two implementation approaches")})
			add(consoleSugItem{label: s.tr("帮我制定模块重构的安全拆分步骤", "Plan safe incremental refactoring steps")})
		case containsAny(roleLow, "文档", "写作", "文案", "doc", "纪要"):
			add(consoleSugItem{label: s.tr("把零散要点整理成结构清晰的方案文档", "Turn rough notes into a structured spec")})
			add(consoleSugItem{label: s.tr("帮我润色一段对外沟通或汇报文字", "Polish a draft message or status update")})
			add(consoleSugItem{label: s.tr("提炼一份长材料里的关键结论", "Distill key takeaways from long material")})
		default:
			if role := strings.TrimSpace(b.Role); role != "" {
				add(consoleSugItem{label: fmt.Sprintf(s.tr("围绕「%s」帮我推进一项任务", "Help me with a task in %q"), oneLine(role, 14))})
			}
			add(consoleSugItem{label: fmt.Sprintf(s.tr("介绍一下 %s 最擅长的协作方式", "Show how %s can help best"), oneLine(b.Name, 12))})
			add(consoleSugItem{label: s.tr("帮我把当前目标拆成可执行步骤", "Break my current goal into concrete steps")})
		}
		return
	}

	// 2. Multi-Bot Group chat.
	if rec != nil && rec.Kind == "bot_group" {
		add(consoleSugItem{label: s.tr("请各位从各自专业视角评估当前方案的风险", "Have each bot assess risks from their specialty")})
		add(consoleSugItem{label: s.tr("围绕一个目标分工拆解执行步骤", "Split a goal into tasks across specialists")})
		add(consoleSugItem{label: s.tr("汇总各方建议并给出统一结论", "Synthesize everyone's input into one decision")})
		return
	}

	// 3. Project-mounted conversation: reference the actual mounted project by name.
	mounts := normalizedMounts(rec)
	if len(mounts) > 0 {
		title := oneLine(s.projectDisplayTitle(mounts[0]), 16)
		add(consoleSugItem{label: fmt.Sprintf(s.tr("梳理「%s」当前进展与卡点", "Review progress and blockers in %q"), title)})
		add(consoleSugItem{label: fmt.Sprintf(s.tr("检索「%s」资料并整理下一步待办", "Search %q notes and list next todos"), title)})
		add(consoleSugItem{label: s.tr("把今天要推进的事项排个优先级", "Prioritize what to move forward today")})
		return
	}

	// 4. Main Chat / unmounted new chat: ground in real live todos, projects, bots & time of day.
	if s.data != nil && s.data.Todos != nil {
		open := s.data.Todos.List(apps.FilterOpen)
		if len(open) == 1 && strings.TrimSpace(open[0].Title) != "" {
			add(consoleSugItem{label: fmt.Sprintf(s.tr("推进待办「%s」", "Work on todo %q"), oneLine(open[0].Title, 16))})
		} else if len(open) > 1 {
			add(consoleSugItem{label: fmt.Sprintf(s.tr("梳理当前 %d 项未完成待办的优先级", "Prioritize my %d open todos"), len(open))})
		}
	}

	if s.mem != nil {
		projs := s.mem.ListProjects(false)
		if len(projs) > 0 {
			slices.SortFunc(projs, func(a, b memory.ProjectMeta) int {
				return b.UpdatedAt.Compare(a.UpdatedAt)
			})
			top := oneLine(projs[0].Title, 16)
			if top != "" {
				add(consoleSugItem{label: fmt.Sprintf(s.tr("看看「%s」接下来该推进什么", "Check next steps for project %q"), top)})
			}
		}
	}

	if s.botSvc != nil && s.botSvc.Roster != nil {
		for _, b := range s.botSvc.Roster.List(false) {
			if !b.IsMain && !b.Stopped && strings.TrimSpace(b.Handle) != "" {
				add(consoleSugItem{
					label:  fmt.Sprintf(s.tr("让 @%s 协同处理一项专项任务", "Delegate a task to @%s"), b.Handle),
					prompt: fmt.Sprintf("@%s ", b.Handle),
					fill:   true,
				})
				break
			}
		}
	}

	hour := 12
	if s.data != nil {
		hour = s.data.Now().Hour()
	}
	switch {
	case hour < 12:
		add(consoleSugItem{label: s.tr("规划今天最值得优先推进的三件事", "Plan the top 3 priorities for today")})
	case hour < 18:
		add(consoleSugItem{label: s.tr("快速理清手头事项与下午推进节奏", "Organize current tasks for the afternoon")})
	default:
		add(consoleSugItem{label: s.tr("复盘今日进展并整理明日待办清单", "Recap today's progress and tomorrow's todos")})
	}
	add(consoleSugItem{label: s.tr("帮我把一个想法快速拆成行动清单", "Turn an idea into a concrete action checklist")})
	add(consoleSugItem{label: s.tr("记录一条灵感或备忘到笔记", "Capture a quick thought into notes")})
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

// Suggested reply pills: a click sends at once; a right-click offers to
// send or to edit first, and the tooltip says so.
func (s *Shell) sugPillHint() string {
	return s.tr("点击直接发送 · 右键先编辑", "Click to send. Right-click to edit first.")
}

// sugText is what a pill sends, or puts in the composer to edit.
func (it consoleSugItem) sugText() string {
	if t := strings.TrimSpace(it.prompt); t != "" {
		return t
	}
	return strings.TrimSpace(it.label)
}

// editConsoleSuggestion puts a pill's reply in the composer instead of
// sending it, and gives the composer the focus with the caret at the end.
func (s *Shell) editConsoleSuggestion(it consoleSugItem) {
	text := it.sugText()
	if text == "" {
		return
	}
	s.setConsoleDraft(text)
	s.gemFocusComposer()
	s.focusInput = true
	s.invalidate()
}

// primaryConsoleSuggestion is the reply the empty composer offers as its
// placeholder and Tab fills in: the recommended pill, else the first. It
// is none while the pills are hidden (a turn running, an attachment
// pending, a quote of an older message) and for pills that only fill.
func (s *Shell) primaryConsoleSuggestion() (string, bool) {
	if s.chat.running || s.hasPendingAttachments() || s.replyingToOlderMessage() {
		return "", false
	}
	first := ""
	for _, it := range s.consoleComposerSuggestions() {
		if it.fill || it.chip.ID != "" {
			continue
		}
		t := it.sugText()
		if t == "" {
			continue
		}
		if it.recommended {
			return t, true
		}
		if first == "" {
			first = t
		}
	}
	return first, first != ""
}

// sugTabHint ends the composer's placeholder when it shows a suggestion.
const sugTabHint = "   Tab ⇥"

// composerPlaceholder is the empty composer's placeholder: the primary
// suggestion with the Tab hint when pills are showing, else rest.
func (s *Shell) composerPlaceholder(rest string) string {
	if t, ok := s.primaryConsoleSuggestion(); ok {
		return t + sugTabHint
	}
	return rest
}

// composerTabFill is Tab in an empty composer: it fills in the primary
// suggestion, caret at the end. It reports whether it did.
func (s *Shell) composerTabFill(k ui.TextKey) bool {
	if k.Key != ui.KeyTab || k.Mods != 0 || k.Text() != "" {
		return false
	}
	t, ok := s.primaryConsoleSuggestion()
	if !ok {
		return false
	}
	k.SetText(t)
	s.setConsoleDraft(t)
	s.gemFocusComposer()
	s.invalidate()
	return true
}

func (s *Shell) activateConsoleSuggestion(it consoleSugItem) {
	if it.fill {
		s.setConsoleDraft(it.prompt)
		s.focusInput = true
		s.invalidate()
		return
	}
	if it.chip.ID != "" {
		s.runChip(it.chip)
		s.invalidate()
		return
	}
	if strings.TrimSpace(it.prompt) != "" {
		s.consoleSendIM(it.prompt)
	}
}

// replyingToOlderMessage reports whether the user clicked Reply on an earlier
// message rather than the latest completed assistant turn (so stale latest-turn
// suggestions & pointer arrow should step out of the way).
func (s *Shell) replyingToOlderMessage() bool {
	if strings.TrimSpace(s.console.replyQuoteText) == "" || s.console.replyQuoteMsgID == 0 {
		return false
	}
	latestID := s.latestCompletedAgentMsgID()
	return latestID == 0 || s.console.replyQuoteMsgID != latestID
}

// renderSuggestionChipRow renders Amp-style dual-tone "(↑) Bold Lead + Muted Tail"
// suggested reply pills with an optional curved hand-drawn green arrow pointing
// straight at the recommended choice.
func (s *Shell) renderSuggestionChipRow(prefix string, sugs []consoleSugItem) {
	if len(sugs) == 0 {
		return
	}
	seq := s.sug.revealSeq
	revealAt := s.sug.revealAt

	// Identify the single recommended pill (only when replying to an actual assistant turn).
	recIdx := -1
	if len(s.chat.msgs) > 0 && s.latestCompletedAgentMsgID() > 0 {
		for i, sug := range sugs {
			if sug.recommended && !sug.fill {
				recIdx = i
				break
			}
		}
	}

	pillSizes := make([]ui.Reader[ui.Size], len(sugs))

	ui.Column().Key(fmt.Sprintf("%s-col-%d", prefix, seq)).Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
		var wireArrow func()
		if recIdx >= 0 {
			wireArrow = s.renderSuggestionPointerArrow(fmt.Sprintf("%s-arrow-%d", prefix, seq), recIdx, pillSizes, revealAt)
		}
		row := ui.Row().Key(fmt.Sprintf("%s-sugs-%d", prefix, seq)).Style(style.Gap(8), style.Wrap(true))
		row.Children(func() {
			arrowCol := calloutArrowColor()
			for i, sug := range sugs {
				sug := sug
				borderCol := theme.Outline
				if i == recIdx {
					borderCol = arrowCol.Alpha(0.45)
				}
				chip := ui.Row().Key(fmt.Sprintf("%s-chip-%d-%d-%s", prefix, seq, i, sug.label)).Style(
					style.Height(32), style.MaxWidth(336), style.MinWidth(0),
					style.Padding(0, 13, 0, 7), style.Radius(999), style.Gap(7), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(borderCol),
					style.Hover(style.Background(theme.SurfaceHigh)),
					style.Pressed(style.Scale(0.97)),
					style.Cursor(style.CursorPointer),
				)
				switch {
				case sug.fill:
					if len([]rune(sug.label)) > 20 {
						chip.Tooltip(sug.label)
					}
				case len([]rune(sug.label)) > 20:
					chip.Tooltip(sug.label + "\n" + s.sugPillHint())
				default:
					chip.Tooltip(s.sugPillHint())
				}
				if !sug.fill {
					chip.ContextMenu(func(m *ui.Menu) {
						m.Item(s.tr("发送", "Send")).OnClick(func() { s.activateConsoleSuggestion(sug) })
						m.Item(s.tr("编辑", "Edit")).OnClick(func() { s.editConsoleSuggestion(sug) })
					})
				}
				if s.panel != nil {
					delay := time.Duration(i) * 45 * time.Millisecond
					chip.Style(
						style.Enter(style.Opacity(0), style.Pose(style.Transform{Y: 10, Scale: 0.96})),
						style.Exit(style.Opacity(0), style.Pose(style.Transform{Y: 4, Scale: 0.98})),
						ui.Animate(&ui.Transition{
							Opacity:      true,
							Pose:         true,
							Animation:    ui.Animation{Duration: 250 * time.Millisecond, Delay: delay, Ease: ui.EaseOut},
							ExitDuration: 120 * time.Millisecond,
							ExitEase:     curveOut,
						}),
					)
				}
				pillSizes[i] = chip.Size()
				chip.Role(ui.RoleButton).Label(sug.label).Children(func() {
					// Amp-style circular send arrow badge signaling instant 1-click send.
					if !sug.fill {
						ui.Box().Style(
							style.Width(18), style.Height(18), style.Radius(999),
							style.Background(theme.Ink), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.ArrowUp()).Style(style.FontSize(11), style.TextColor(theme.SurfaceLowest), style.Margin(style.AutoMargin))
						})
					} else {
						ui.Box().Style(
							style.Width(18), style.Height(18), style.Radius(999),
							style.Background(theme.SurfaceContainer), style.NoShrink(true),
						).Children(func() {
							ui.Icon(lucide.CornerDownRight()).Style(style.FontSize(10.5), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
						})
					}
					if sug.lead != "" && sug.tail != "" {
						ui.Row().Style(style.Align(style.Center), style.Gap(0), style.Shrink(1), style.MinWidth(0)).Children(func() {
							ui.Text(sug.lead).Style(
								style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink),
								style.SingleLine(true), style.NoShrink(true),
							)
							ui.Text(sug.tail).Style(
								style.FontSize(12.5), style.FontWeight(400), style.TextColor(theme.Ink3),
								style.SingleLine(true), style.Shrink(1), style.MinWidth(0),
							)
						})
					} else {
						ui.Text(sug.label).Style(
							style.FontSize(12.5), style.FontWeight(550), style.TextColor(theme.Ink),
							style.SingleLine(true), style.Shrink(1), style.MinWidth(0), style.Margin(style.AutoMargin, 0),
						)
					}
				}).OnClick(func() {
					s.activateConsoleSuggestion(sug)
				})
			}
		})
		if wireArrow != nil {
			wireArrow()
		}
	})
}

// renderConsoleComposerSuggestions renders context-aware suggestion chips (plus
// Amp-style curved green arrow on recommended picks) above the Board/IM composer
// with a staggered float-up entrance animation, and hides them immediately as
// soon as the user starts typing in the input box.
//
// Holding a calm 32px shelf prevents the chat viewport and input capsule from
// jumping vertically on the first keystroke, on Send, or on TurnDone.
func (s *Shell) renderConsoleComposerSuggestions(inSig *ui.Signal[string]) {
	ui.Box().Key("c-chat-sugs-slot").Style(
		style.Width(style.Fill), style.MinHeight(32), style.NoShrink(true),
	).Children(func() {
		ui.Show(func() bool {
			_ = s.revSig().Get()
			_ = s.streamBusySig().Get()
			draft := ""
			if inSig != nil {
				draft = inSig.Get()
			} else {
				draft = s.console.inputDraft
			}
			if s.chat.running || s.console.attachMenuOpen || s.needsSetup() {
				return false
			}
			// Hide immediately when the user types, attaches a file, or quotes an older turn.
			if draft != "" || s.hasPendingAttachments() || s.replyingToOlderMessage() {
				return false
			}
			return len(s.consoleComposerSuggestions()) > 0
		}, func() {
			sugs := s.consoleComposerSuggestions()
			if len(sugs) == 0 {
				return
			}
			outer := ui.Box().Key("c-chat-sugs-wrap").Style(style.Width(style.Fill), style.NoShrink(true))
			if s.panel != nil {
				outer.Style(
					style.Enter(style.Opacity(0)),
					style.Exit(style.Opacity(0)),
					ui.Animate(&ui.Transition{
						Opacity:      true,
						Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut},
						ExitDuration: 130 * time.Millisecond,
						ExitEase:     curveOut,
					}),
				)
			}
			outer.Children(func() {
				s.renderSuggestionChipRow("c-chat", sugs)
			})
		})
	})
}

// renderWorkbenchComposerSuggestions renders the same Amp-style curved green
// pointer arrow + dual-tone suggested replies above the Workbench composer
// after a completed assistant reply, vanishing immediately on typing.
func (s *Shell) renderWorkbenchComposerSuggestions(inSig *ui.Signal[string]) {
	ui.Show(func() bool {
		_ = s.revSig().Get()
		_ = s.streamBusySig().Get()
		draft := ""
		if inSig != nil {
			draft = inSig.Get()
		} else {
			draft = s.console.inputDraft
		}
		if s.chat.running || s.console.attachMenuOpen || s.needsSetup() {
			return false
		}
		if draft != "" || s.hasPendingAttachments() || s.replyingToOlderMessage() {
			return false
		}
		return len(s.consoleComposerSuggestions()) > 0
	}, func() {
		sugs := s.consoleComposerSuggestions()
		if len(sugs) == 0 {
			return
		}
		outer := ui.Box().Key("c-wb-sugs-wrap").Style(style.Width(style.Fill), style.NoShrink(true))
		if s.panel != nil {
			outer.Style(
				style.Enter(style.Opacity(0)),
				style.Exit(style.Opacity(0)),
				ui.Animate(&ui.Transition{
					Opacity:      true,
					Animation:    ui.Animation{Duration: 200 * time.Millisecond, Ease: ui.EaseOut},
					ExitDuration: 130 * time.Millisecond,
					ExitEase:     curveOut,
				}),
			)
		}
		outer.Children(func() {
			s.renderSuggestionChipRow("c-wb", sugs)
		})
	})
}
