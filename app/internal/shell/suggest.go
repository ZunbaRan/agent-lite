package shell

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/capability"
	"agentlite/internal/theme"
	"agentlite/pkg/kit"
)

// Composer suggestions (PROTOTYPE_V2 §1 + Cursor-style live recommendations):
// shown on every turn (context-aware follow-ups once a chat has started) and
// continuously re-ranked & synthesized as the user types, with Tab ghost
// completion and ↑↓ keyboard selection.

type suggestion struct {
	chip           capability.Chip
	prompt         string // a free prompt, when there is no chip
	fill           bool   // fills the input instead of sending ("Add a todo: ")
	label          string
	why            string
	tone           theme.Tone
	seed           string
	pre, hit, post string
}

// common prompts join the live recommendation pool while typing (EN + ZH).
var common = []struct {
	text, app, why string
	fill           bool
}{
	{"What do I have to do today?", "todo", "today", false},
	{"Add a todo: ", "todo", "fill", true},
	{"Show open todos", "todo", "todos", false},
	{"Delete all finished todos", "todo", "clean", false},
	{"Remind me in 10 minutes to ", "reminder", "fill", true},
	{"Remind me in 30 minutes to ", "reminder", "fill", true},
	{"Remind me tomorrow morning to ", "reminder", "fill", true},
	{"Show my reminders", "reminder", "reminders", false},
	{"Save a note: ", "note", "fill", true},
	{"Show my notes", "note", "notes", false},
	{"Search my notes for ", "note", "fill", true},
	{"Start a 25 minute focus timer", "timer", "focus", false},
	{"Start a 5 minute break timer", "timer", "break", false},
	{"Show my timers", "timer", "timers", false},
	{"Review today", "today", "brief", false},
	{"Summarize what we just discussed", "agent", "recap", false},
	{"Turn the last reply into todos", "todo", "action", false},
	{"Save the last reply as a note", "note", "save", false},
	{"Give me concrete next steps", "agent", "next", false},
	{"Rewrite this more concisely: ", "snippet", "fill", true},
	{"Translate to English: ", "agent", "fill", true},
	{"添加待办：", "todo", "待办", true},
	{"查看未完成待办", "todo", "待办", false},
	{"清理已完成待办", "todo", "清理", false},
	{"10分钟后提醒我", "reminder", "提醒", true},
	{"30分钟后提醒我", "reminder", "提醒", true},
	{"查看我的提醒", "reminder", "提醒", false},
	{"记一条笔记：", "note", "笔记", true},
	{"把刚才的内容存成笔记", "note", "笔记", false},
	{"开启 25 分钟专注计时", "timer", "计时", false},
	{"帮我总结一下刚才的对话", "agent", "总结", false},
	{"把刚才的回复拆成待办事项", "todo", "拆解", false},
	{"翻译成中文：", "agent", "翻译", true},
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.In(r, unicode.Han) {
			return true
		}
	}
	return false
}

// latestTurnText returns the combined lowercased text of the last user/agent
// turn so follow-up suggestions adapt to what the conversation is about.
func (s *Shell) latestTurnText() (userText, agentText string) {
	for i := len(s.chat.msgs) - 1; i >= 0; i-- {
		m := s.chat.msgs[i]
		if m.role == roleAgent && agentText == "" && strings.TrimSpace(m.text) != "" {
			agentText = m.text
		}
		if m.role == roleUser && userText == "" && strings.TrimSpace(m.text) != "" {
			userText = m.text
		}
		if userText != "" && agentText != "" {
			break
		}
	}
	return userText, agentText
}

// contextualFollowUps synthesizes relevant next-step prompts from the latest
// conversation turn so every turn offers fresh, context-aware suggestions.
func (s *Shell) contextualFollowUps(add func(suggestion)) {
	if len(s.chat.msgs) == 0 {
		return
	}
	if s.chat.turnHadChips {
		for _, ch := range s.chat.chips {
			why := ch.Why
			if why == "" {
				why = "next"
			}
			add(suggestion{chip: ch, label: ch.Label, why: why, tone: toneOf(ch.ID)})
		}
	}
	uText, aText := s.latestTurnText()
	ctx := strings.ToLower(uText + " " + aText)
	zh := containsCJK(uText + aText)

	addPrompt := func(label, app, why string, fill bool) {
		add(suggestion{prompt: strings.TrimSpace(label), fill: fill, label: label, why: why, tone: theme.ToneFor(app), seed: app})
	}
	switch {
	case strings.Contains(ctx, "remind") || strings.Contains(ctx, "提醒"):
		if zh {
			addPrompt("查看我的提醒", "reminder", "相关", false)
			addPrompt("30分钟后提醒我", "reminder", "继续", true)
			addPrompt("把刚才的提醒转成待办", "todo", "联动", false)
		} else {
			addPrompt("Show my reminders", "reminder", "related", false)
			addPrompt("Remind me in 30 minutes to ", "reminder", "follow-up", true)
			addPrompt("Turn that into a todo", "todo", "action", false)
		}
	case strings.Contains(ctx, "todo") || strings.Contains(ctx, "task") || strings.Contains(ctx, "待办"):
		if zh {
			addPrompt("查看未完成待办", "todo", "相关", false)
			addPrompt("添加待办：", "todo", "继续", true)
			addPrompt("开启 25 分钟专注计时", "timer", "联动", false)
		} else {
			addPrompt("Show open todos", "todo", "related", false)
			addPrompt("Add a todo: ", "todo", "follow-up", true)
			addPrompt("Start a 25 minute focus timer", "timer", "focus", false)
		}
	case strings.Contains(ctx, "note") || strings.Contains(ctx, "笔记"):
		if zh {
			addPrompt("查看我的笔记", "note", "相关", false)
			addPrompt("把刚才的内容存成笔记", "note", "保存", false)
			addPrompt("把刚才的回复拆成待办事项", "todo", "拆解", false)
		} else {
			addPrompt("Show my notes", "note", "related", false)
			addPrompt("Save the last reply as a note", "note", "save", false)
			addPrompt("Turn the last reply into todos", "todo", "action", false)
		}
	case strings.Contains(ctx, "timer") || strings.Contains(ctx, "focus") || strings.Contains(ctx, "计时"):
		if zh {
			addPrompt("查看计时器", "timer", "相关", false)
			addPrompt("开启 5 分钟休息计时", "timer", "继续", false)
		} else {
			addPrompt("Show my timers", "timer", "related", false)
			addPrompt("Start a 5 minute break timer", "timer", "break", false)
		}
	default:
		if zh {
			addPrompt("帮我总结一下刚才的对话", "agent", "总结", false)
			addPrompt("把刚才的回复拆成待办事项", "todo", "拆解", false)
			addPrompt("把刚才的内容存成笔记", "note", "保存", false)
		} else {
			addPrompt("Summarize what we just discussed", "agent", "recap", false)
			addPrompt("Turn the last reply into todos", "todo", "action", false)
			addPrompt("Save the last reply as a note", "note", "save", false)
			addPrompt("Give me concrete next steps", "agent", "next", false)
		}
	}
}

// matchSuggestion scores candidate label against query q, returning score > 0
// and the highlighted (pre, hit, post) split.
func matchSuggestion(label, q string) (score int, pre, hit, post string) {
	low := strings.ToLower(label)
	if i := strings.Index(low, q); i >= 0 {
		pre, hit, post = label[:i], label[i:i+len(q)], label[i+len(q):]
		switch {
		case i == 0:
			return 100, pre, hit, post
		case i > 0 && (low[i-1] == ' ' || low[i-1] == ':' || strings.HasSuffix(low[:i], "：")):
			return 82, pre, hit, post
		default:
			return 68, pre, hit, post
		}
	}
	// Multi-token match: all whitespace-separated words appear in the label.
	fields := strings.Fields(q)
	if len(fields) > 1 {
		firstIdx, firstLen := -1, 0
		all := true
		for _, tok := range fields {
			idx := strings.Index(low, tok)
			if idx < 0 {
				all = false
				break
			}
			if firstIdx < 0 || idx < firstIdx {
				firstIdx, firstLen = idx, len(tok)
			}
		}
		if all && firstIdx >= 0 {
			return 54, label[:firstIdx], label[firstIdx : firstIdx+firstLen], label[firstIdx+firstLen:]
		}
	}
	// Fuzzy rune subsequence match (Cursor-style quick jump, e.g. "rmd" → "Remind").
	qRunes := []rune(q)
	if len(qRunes) >= 2 {
		lRunes := []rune(low)
		qi, startR, endR := 0, -1, 0
		for li, r := range lRunes {
			if r == qRunes[qi] {
				if startR < 0 {
					startR = li
				}
				endR = li + 1
				qi++
				if qi == len(qRunes) {
					orig := []rune(label)
					return 36, string(orig[:startR]), string(orig[startR:endR]), string(orig[endR:])
				}
			}
		}
	}
	return 0, "", "", label
}

// suggestions are the list for the current input, and the ghost text that
// completes it. Adapts to both conversation context and live typing.
func (s *Shell) suggestions() ([]suggestion, string) {
	draft := s.chat.input
	trimmed := strings.TrimSpace(draft)
	q := strings.ToLower(trimmed)
	var pool []suggestion
	seen := map[string]bool{}
	add := func(x suggestion) {
		k := strings.ToLower(strings.TrimSpace(x.label))
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		pool = append(pool, x)
	}
	addChip := func(ch capability.Chip, why string) {
		add(suggestion{chip: ch, label: ch.Label, why: why, tone: toneOf(ch.ID), seed: ch.ID})
	}

	if q == "" {
		// In an active conversation, prioritize contextual follow-ups first;
		// before the first turn, show ranked right-now actions.
		if len(s.chat.msgs) > 0 {
			s.contextualFollowUps(add)
		}
		for _, ch := range s.ranked {
			addChip(ch, ch.Why)
		}
		out := pool[:min(4, len(pool))]
		for i := range out {
			out[i].post = out[i].label
		}
		return out, ""
	}

	// Build rich live-typing candidate pool: contextual follow-ups, ranked
	// chips, all zero-arg capabilities, and bilingual common templates.
	if len(s.chat.msgs) > 0 {
		s.contextualFollowUps(add)
	}
	for _, ch := range s.ranked {
		addChip(ch, ch.Why)
	}
	for _, cp := range s.reg.All() {
		if len(cp.Needs) > 0 {
			continue
		}
		if ch, err := s.reg.Chip(cp.ID, "", nil, "suggest"); err == nil {
			addChip(ch, "action")
		}
	}
	for _, cm := range common {
		add(suggestion{prompt: strings.TrimSpace(cm.text), fill: cm.fill, label: cm.text, why: cm.why, tone: theme.ToneFor(cm.app)})
	}

	type scored struct {
		x     suggestion
		score int
		order int
	}
	var hits []scored
	for i, x := range pool {
		sc, pre, hit, post := matchSuggestion(x.label, q)
		if sc > 0 {
			x.pre, x.hit, x.post = pre, hit, post
			hits = append(hits, scored{x: x, score: sc, order: i})
		}
	}
	slices.SortStableFunc(hits, func(a, b scored) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return a.order - b.order
	})

	var list []suggestion
	for _, h := range hits {
		list = append(list, h.x)
		if len(list) == 4 {
			break
		}
	}

	// Cursor-style dynamic prompt continuations: when the user types free-form
	// text that doesn't fill the list with static templates, synthesize live
	// contextual refiners built right on top of what they typed.
	if len([]rune(trimmed)) >= 2 && len(list) < 4 {
		zh := containsCJK(trimmed)
		var dyn []struct {
			suffix, app, why string
		}
		if zh {
			dyn = []struct{ suffix, app, why string }{
				{" — 拆成待办事项", "todo", "待办"},
				{" — 整理并存成笔记", "note", "笔记"},
				{" — 给我分步执行方案", "agent", "方案"},
			}
		} else {
			dyn = []struct{ suffix, app, why string }{
				{" — break into todos", "todo", "todos"},
				{" — save as a note", "note", "note"},
				{" — step-by-step plan", "agent", "plan"},
			}
		}
		for _, d := range dyn {
			if len(list) == 4 {
				break
			}
			full := trimmed + d.suffix
			list = append(list, suggestion{
				prompt: full,
				label:  full,
				why:    d.why,
				tone:   theme.ToneFor(d.app),
				hit:    trimmed,
				post:   d.suffix,
			})
		}
	}

	ghost := ""
	if len(list) > 0 && len(list[0].label) > len(draft) && strings.HasPrefix(strings.ToLower(list[0].label), strings.ToLower(draft)) {
		ghost = list[0].label[len(draft):]
	}
	return list, ghost
}

// pickSuggestion runs a suggestion as if typed.
func (s *Shell) pickSuggestion(x suggestion) {
	s.chat.sel = -1
	if x.fill {
		s.chat.input = x.label
		s.focusInput, s.lite.focus = true, true
		return
	}
	s.chat.input, s.chat.hasAnswer = "", false
	if x.prompt != "" {
		s.send(x.prompt, "suggestion")
		return
	}
	s.runChip(x.chip)
}

// sugsOpen reports whether the suggestions show: the input has (or just
// had) focus, nothing runs, and Esc didn't close them.
func (s *Shell) sugsOpen() bool {
	focus := s.chat.focusIn || time.Since(s.chat.blurAt) < 200*time.Millisecond
	return focus && !s.chat.sugClosed && !s.chat.running && !s.needsSetup() && s.chat.status != "offline"
}

// sugsView draws the list: a heading, then white rows that turn ink when
// hovered or picked with the arrow keys. dark is the heading's color on
// the desktop (Lite mode).
func (s *Shell) sugsView(c *ui.Context, key string, list []suggestion, ghost string, onDesk bool) {
	typing := strings.TrimSpace(s.chat.input) != ""
	compact := !onDesk && len(s.chat.msgs) > 0
	head := "Suggested for right now"
	switch {
	case typing:
		head = "Suggestions"
		if ghost != "" {
			head += " · Tab completes"
		}
	case compact:
		head = "Next steps"
	}
	gap := float32(6)
	if compact {
		gap = 4
	}
	ui.Column(c.Key(key)).Gap(gap).Children(func() {
		hc := theme.Ink3
		if onDesk {
			hc = ui.Hex("#E9E4F2")
		}
		h := ui.Text(c.Key("sugs-h"), strings.ToUpper(head)).FontSize(10.5).FontWeight(700).LetterSpacing(0.63).TextColor(hc).Padding(0, 0, 0, 4)
		if onDesk && s.lite.run > 0 {
			if s.lite.closing {
				k := h.Keyframes("sugh", []ui.Keyframe{{Value: 1}, {At: 105 * time.Millisecond, Value: 0, Ease: curveIn}}, ui.KeyframeOptions{Run: s.lite.run})
				h.Translate(0, 14*(1-k)).Opacity(k)
			} else {
				hDelay := time.Duration(len(list))*30*time.Millisecond + 30*time.Millisecond
				k := h.Keyframes("sugh", []ui.Keyframe{{Value: 0}, {At: 260 * time.Millisecond, Value: 1, Ease: curveOut}}, ui.KeyframeOptions{Run: s.lite.run, Delay: hDelay})
				h.Translate(0, 10*(1-k)).Opacity(k)
			}
		} else if !onDesk && !typing {
			s.enter(c, h, key+":h:"+head, poseFadeUp, ui.Pose{}, curve(curveOut, 260))
		}
		for i, x := range list {
			x := x
			isOpen := x.prompt == "" && x.chip.Kind == capability.Open
			// V6 Option B rule: Row surface, hover, border, and tags stay 100% locked
			// to Agent Lite's own Iris Seed; ONLY the 26px left Clover badge carries
			// the target App's Seed color (Raycast / Spotlight launcher discipline).
			agentSeed := theme.Seed(theme.SeedIris)
			appSeedKey := x.seed
			if appSeedKey == "" {
				appSeedKey = x.chip.ID
			}
			appSeed := theme.Seed(appSeedKey)
			bg := theme.Paper2
			border := ui.Transparent
			if onDesk {
				bg = theme.Elevated
				border = theme.Line
			}
			// Outer slot uses a single bidirectional Keyframes key "sugm"
			// (0 → 1 open bottom-to-top, 1 → 0 close top-to-bottom) so every
			// open and every outside-click close animates cleanly.
			slot := ui.Box(c.Key("sugslot-" + x.label)).TransformOrigin(0.92, 1)
			if onDesk && s.lite.run > 0 {
				if s.lite.closing {
					// Snappy reverse stagger (top → bottom) ahead of the capsule.
					k := slot.Keyframes("sugm", []ui.Keyframe{
						{Value: 1},
						{At: 135 * time.Millisecond, Value: 0, Ease: curveIn},
					}, ui.KeyframeOptions{Run: s.lite.run, Delay: 15*time.Millisecond + time.Duration(i)*34*time.Millisecond})
					slot.Translate(0, 38*(1-k)).Scale(0.76+0.24*k, 0.76+0.24*k).Opacity(k)
				} else {
					step := len(list) - 1 - i
					k := slot.Keyframes("sugm", []ui.Keyframe{
						{Value: 0},
						{At: 420 * time.Millisecond, Value: 1, Ease: curveSpring},
					}, ui.KeyframeOptions{Run: s.lite.run, Delay: 35*time.Millisecond + time.Duration(step)*32*time.Millisecond})
					op := min(float32(1), max(float32(0), k*2.2))
					slot.Translate(0, 32*(1-k)).Scale(0.78+0.22*k, 0.78+0.22*k).Opacity(op)
				}
			}
			slot.Children(func() {
				padV, padR, padL, rad, icoSize, fontSize := float32(7), float32(10), float32(8), float32(15), float32(26), float32(13)
				if compact {
					padV, padR, padL, rad, icoSize, fontSize = 5, 8, 6, 12, 22, 12
				}
				row := ui.Row(c.Key("sug"+x.label)).Gap(9).Padding(padV, padR, padV, padL).Radius(rad).Background(bg).
					Border(1, border).AlignItems(ui.Center).Cursor(ui.CursorPointer).Label(x.label).Role(ui.RoleButton)
				if onDesk {
					row.Shadow(0, 8, 20, -12, ui.RGBA(0, 0, 0, 0.28))
				}
				fg := theme.Ink
				tagBg, tagFg := theme.Elevated, theme.Ink2
				to := ui.Pose{}
				hovered := !s.lite.closing && (row.Hovered() || i == s.chat.sel)
				if hovered {
					row.Background(agentSeed.Container).Border(1, agentSeed.Primary.Alpha(0.28))
					to = ui.Pose{X: 3}
					tagFg = agentSeed.Primary
				}
				if row.Pressed() && !s.lite.closing {
					to = ui.Pose{Scale: 0.97}
				}
				if onDesk || typing {
					row.AnimatePose(to, snap)
				} else if !hovered {
					s.enter(c, row, key+":"+x.label, poseSugIn, to, stagger(curve(curveSpring, 420), 0, 32*time.Millisecond, i))
				} else {
					row.AnimatePose(to, snap)
				}
				if row.Children(func() {
					ico := iconSpark
					if isOpen {
						ico = iconWindow
					}
					kit.CloverIcon(c, "ico", appSeed, ico, icoSize)
					ui.Row(c).Grow(1).Shrink(1).MinWidth(0).Children(func() {
						if x.pre != "" {
							ui.Text(c, x.pre).FontSize(fontSize).FontWeight(550).TextColor(fg).SingleLine()
						}
						if x.hit != "" {
							ui.Text(c, x.hit).FontSize(fontSize).FontWeight(800).TextColor(fg).Underline().DecorationColor(agentSeed.Primary).DecorationThickness(2).SingleLine()
						}
						ui.Text(c, x.post).FontSize(fontSize).FontWeight(550).TextColor(fg).SingleLine().Shrink(1)
					})
					if x.why != "" {
						ui.Box(c.Key("why")).Padding(2, 8).Radius(999).Background(tagBg).Children(func() {
							ui.Text(c, x.why).FontSize(10).FontWeight(700).TextColor(tagFg).SingleLine()
						})
					}
				}).Clicked() && !s.lite.closing {
					s.pickSuggestion(x)
					if !x.fill && s.liteVisible() && x.prompt == "" && x.chip.Kind == capability.Open {
						s.hideLite()
					}
				}
			})
		}
	})
}

// sugKeys handles the keys of an open list: ↑ ↓ move, Tab completes, Esc
// closes the list (the caller closes the window on a second Esc).
func (s *Shell) sugKeys(c *ui.Context, list []suggestion, ghost string) {
	if len(list) == 0 {
		return
	}
	c.OnShortcut(0, ui.KeyDown, func() { s.chat.sel = min(s.chat.sel+1, len(list)-1) })
	c.OnShortcut(0, ui.KeyUp, func() { s.chat.sel = max(s.chat.sel-1, -1) })
	if ghost != "" {
		c.OnShortcut(0, ui.KeyTab, func() {
			s.chat.input += ghost
			s.chat.sel = -1
		})
	}
}

// ghostOver draws the ghost completion behind an input: the typed text in
// clear, the rest in gray, at the input's text position.
func ghostOver(c *ui.Context, draft, ghost string, size float32, left float32) {
	if ghost == "" || draft == "" {
		return
	}
	ui.Row(c.Key("ghost")).Absolute().Top(0).Bottom(0).Left(left).Right(0).AlignItems(ui.Center).PassThrough().ClipX().Children(func() {
		ui.Text(c, draft).FontSize(size).TextColor(ui.Transparent).NoWrap()
		ui.Text(c, ghost).FontSize(size).TextColor(ui.Hex("#A09AAA")).NoWrap()
	})
}

// tabKey is the small "Tab" key next to a ghost completion.
func tabKey(c *ui.Context) {
	k := ui.Text(c.Key("tabk"), "Tab").Font(mono).FontSize(10).FontWeight(700).Background(theme.Paper2).Radius(5).Padding(1, 5).TextColor(theme.Ink2)
	k.AnimatePose(ui.Pose{}, curve(curveSpring, 300))
}
