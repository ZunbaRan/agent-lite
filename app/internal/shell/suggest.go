package shell

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/theme"
)

// Three-layer hybrid Suggestion Engine:
//
//   Layer 0 (0 ms, local deterministic):
//     - Explicit `/` commands & skills, `@` open-card / installed-app mentions
//     - User's real recent prompt history (persisted in settings.json)
//     - Ranked capabilities & bilingual starter templates
//     - Zero-match silence: free-form text that matches nothing hides the
//       dropdown instead of concatenating awkward mechanical suffixes.
//
//   Layer 1 (Claude Code style, turn-end async LLM):
//     - After each turn finishes, an async non-thinking Flash call produces
//       1 empty-box ghost prompt (Tab fills) + 2-3 context-aware next steps.
//
//   Layer 2 (Perplexity / Copilot style, debounced 350ms inline ghost text):
//     - When the user types >= 3 chars with no Layer 0 match and pauses 350ms,
//       an async cancellable Flash call predicts a quiet inline suffix after
//       the cursor (Tab accepts, any keystroke cancels, never pops noisy cards).

type suggestion struct {
	chip           capability.Chip
	prompt         string // a free prompt, when there is no chip
	fill           bool   // fills the input instead of sending ("Add a todo: ")
	replaceFrom    int    // when > 0 or mention, replaces trailing token (e.g. "@cof" -> "@咖啡打卡 ")
	label          string
	why            string
	tone           theme.Tone
	seed           string
	pre, hit, post string
}

type cachedSessionSugs struct {
	sig            string
	ghost          string
	highlightQuote string
	items          []agent.NextStep
	made           bool // the model answered for this turn (even with no items)
}

// suggestConfigurer is a Suggester that works with any configured
// provider (pigo.Suggester): told where auth.json and models.json are,
// which model is active, the auxiliary model, and Settings' API keys.
type suggestConfigurer interface {
	ConfigureSuggest(agentDir, model, auxModel string, keys map[string]string)
}

// madeSuggester is a Suggester that says whether the model answered.
type madeSuggester interface {
	SuggestNextMade(ctx context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, bool, error)
}

// configureSuggester points the suggester at the user's providers before
// a call. Keys go from Settings to the suggester in memory only: they are
// never logged, written or shown.
func (s *Shell) configureSuggester() {
	c, ok := s.suggester.(suggestConfigurer)
	if !ok || s.settings == nil {
		return
	}
	st := s.settings.get()
	model, _ := s.wbEffectiveModelThinking(s.activeSession())
	c.ConfigureSuggest(s.agentDir, model, st.AuxModel, map[string]string{
		"deepseek":   st.DeepSeekAPIKey,
		"anthropic":  st.AnthropicAPIKey,
		"google":     st.GoogleAPIKey,
		"openrouter": st.OpenRouterAPIKey,
	})
}

// suggestNextMade asks for a turn's replies. made says the model
// answered: with no items it means nothing follows, and the pills show
// none. An error, or a suggester that cannot say, is not made, and only
// then do the pills fall back to what the reply itself offered.
func suggestNextMade(ctx context.Context, sg agent.Suggester, sctx agent.SuggestContext) (agent.NextSuggestions, bool, error) {
	if m, ok := sg.(madeSuggester); ok {
		return m.SuggestNextMade(ctx, sctx)
	}
	res, err := sg.SuggestNext(ctx, sctx)
	return res, err == nil, err
}

type smartSuggestState struct {
	// Layer 1: turn-end contextual next prompt, highlight quote & follow-ups
	nextGhost      string
	highlightQuote string
	nextItems      []agent.NextStep
	nextMade       bool // the model answered for the latest turn: zero items then means zero pills
	nextGen        uint64
	nextCancel     context.CancelFunc
	revealSeq      uint64
	revealAt       time.Time
	sessionSugs    map[string]cachedSessionSugs

	// Live measured window-DIP anchor of the active highlighted phrase in the
	// latest assistant message bubble, allowing the curved green pointer arrow
	// to dynamically bridge from the highlighted sentence down to the recommended pill.
	hlMsgID      int
	hlLeftWinX   float32
	hlRightWinX  float32
	hlBottomWinY float32

	// Layer 2: debounced inline draft ghost completion
	draftFor    string
	draftGhost  string
	draftGen    uint64
	draftTimer  *time.Timer
	draftCancel context.CancelFunc

	debounceDur time.Duration // defaults to 350ms; tests may set smaller
}

func (s *Shell) suggestDebounce() time.Duration {
	if s.sug.debounceDur > 0 {
		return s.sug.debounceDur
	}
	return 350 * time.Millisecond
}

// buildSuggestContext gathers privacy-safe context for Layer 1 & Layer 2.
// Clipboard history is NEVER included.
func (s *Shell) buildSuggestContext() agent.SuggestContext {
	var turns []string
	// Collect up to the last 4 messages (2 turns). Keep older turns compact,
	// and preserve up to 900 runes of the latest assistant reply so SuggestNext
	// can pinpoint a buried decision question or user-action sentence verbatim.
	start := max(0, len(s.chat.msgs)-4)
	lastAgentIdx := -1
	for i := len(s.chat.msgs) - 1; i >= start; i-- {
		m := s.chat.msgs[i]
		if m != nil && m.role == roleAgent && !m.provisional && strings.TrimSpace(m.text) != "" {
			lastAgentIdx = i
			break
		}
	}
	zh := s.uiChinese
	for idx := start; idx < len(s.chat.msgs); idx++ {
		m := s.chat.msgs[idx]
		if m.role != roleUser && m.role != roleAgent {
			continue
		}
		if m.role == roleAgent && m.provisional {
			continue
		}
		txt := strings.TrimSpace(m.text)
		if txt == "" && m.card != nil {
			txt = "[card: " + m.card.Title + "]"
		}
		if txt == "" {
			continue
		}
		if containsCJK(txt) {
			zh = true
		}
		prefix := "User: "
		limit := 140
		if m.role == roleAgent {
			prefix = "Assistant: "
			if idx == lastAgentIdx {
				limit = 900
			}
		}
		turns = append(turns, prefix+oneLine(txt, limit))
	}
	var openCards []string
	for _, f := range s.frags.open {
		if !f.stowed {
			openCards = append(openCards, f.title())
		}
	}
	if rec := s.activeSession(); rec != nil {
		for _, pid := range normalizedMounts(rec) {
			if title := s.projectDisplayTitle(pid); title != "" {
				openCards = append(openCards, "Project: "+title)
			}
		}
		if rec.Kind == "bot" && rec.BotID != "" {
			b := s.botProfileOrStub(rec.BotID)
			if b.Name != "" {
				role := oneLine(b.Role, 48)
				if role != "" {
					openCards = append(openCards, fmt.Sprintf("Specialist Bot: %s (@%s — %s)", b.Name, b.Handle, role))
				} else {
					openCards = append(openCards, fmt.Sprintf("Specialist Bot: %s (@%s)", b.Name, b.Handle))
				}
			}
		}
	}
	var appNames []string
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Manifest.Name != "" {
				appNames = append(appNames, p.Manifest.Name)
			}
		}
	}
	var completed []string
	if n := len(s.trace.turns); n > 0 {
		last := s.trace.turns[n-1]
		for _, ev := range last.events {
			if ev.kind != evTool || ev.status != stOK {
				continue
			}
			entry := ev.name
			if sum := oneLine(ev.result, 64); sum != "" {
				entry += ": " + sum
			}
			completed = append(completed, entry)
			if len(completed) >= 6 {
				break
			}
		}
	}
	now := s.data.Now().Format("Mon 15:04")
	return agent.SuggestContext{
		RecentTurns:    turns,
		CompletedTools: completed,
		OpenCards:      openCards,
		Apps:           appNames,
		Theme:          s.settings.get().Theme,
		Now:            now,
		Chinese:        zh,
	}
}

// clearSmartSuggestions cancels in-flight Layer 2 (and optionally Layer 1) calls.
func (s *Shell) clearSmartSuggestions(clearNext bool) {
	if s.sug.draftTimer != nil {
		s.sug.draftTimer.Stop()
		s.sug.draftTimer = nil
	}
	if s.sug.draftCancel != nil {
		s.sug.draftCancel()
		s.sug.draftCancel = nil
	}
	s.sug.draftGen++
	s.sug.draftFor = ""
	s.sug.draftGhost = ""
	if clearNext {
		if s.sug.nextCancel != nil {
			s.sug.nextCancel()
			s.sug.nextCancel = nil
		}
		s.sug.nextGen++
		s.sug.nextGhost = ""
		s.sug.highlightQuote = ""
		s.sug.nextItems = nil
		s.sug.nextMade = false
		s.sug.hlMsgID = 0
	}
}

func (s *Shell) sessionSugSignature() string {
	uText, aText := s.latestTurnText()
	return fmt.Sprintf("%d|%s|%s", len(s.chat.msgs), oneLine(uText, 80), oneLine(aText, 80))
}

// syncSessionSuggestions restores cached Layer 1 suggestions & highlight quote
// for the active session if they match the current transcript tail, or triggers
// an async contextual refresh when entering an existing multi-turn conversation.
func (s *Shell) syncSessionSuggestions() {
	s.sug.hlMsgID = 0
	if len(s.chat.msgs) == 0 {
		s.sug.nextGhost = ""
		s.sug.highlightQuote = ""
		s.sug.nextItems = nil
		s.sug.nextMade = false
		s.sug.revealSeq++
		s.sug.revealAt = time.Now()
		return
	}
	sessID := s.activeSessID()
	sig := s.sessionSugSignature()
	if s.sug.sessionSugs != nil {
		if cached, ok := s.sug.sessionSugs[sessID]; ok && cached.sig == sig && (cached.made || len(cached.items) > 0 || cached.highlightQuote != "") {
			s.sug.nextGhost = cached.ghost
			s.sug.highlightQuote = cached.highlightQuote
			s.sug.nextItems = slices.Clone(cached.items)
			s.sug.nextMade = cached.made
			s.sug.revealSeq++
			s.sug.revealAt = time.Now()
			return
		}
	}
	s.sug.nextGhost = ""
	s.sug.highlightQuote = ""
	s.sug.nextItems = nil
	s.sug.nextMade = false
	s.sug.revealSeq++
	s.sug.revealAt = time.Now()
	if !s.chat.running {
		s.armNextSugsHold()
		s.refreshNextSuggestions()
	}
}

// refreshNextSuggestions triggers Layer 1 asynchronously at the end of a turn
// (or when opening an uncached existing conversation) in both Chat and Workbench.
func (s *Shell) refreshNextSuggestions() {
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() || len(s.chat.msgs) == 0 {
		return
	}
	if s.sug.nextCancel != nil {
		s.sug.nextCancel()
		s.sug.nextCancel = nil
	}
	s.sug.nextGen++
	gen := s.sug.nextGen
	sessID := s.activeSessID()
	sig := s.sessionSugSignature()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	s.sug.nextCancel = cancel
	sctx := s.buildSuggestContext()
	s.configureSuggester()
	suggester := s.suggester
	go func() {
		defer cancel()
		res, made, err := suggestNextMade(ctx, suggester, sctx)
		if err != nil || !made {
			// No model answered: the pills fall back to what the reply itself
			// offered (ReplyOffers) once the hold window has passed.
			return
		}
		if len(res.Items) > 3 {
			res.Items = res.Items[:3]
		}
		s.onMain(func() {
			// Kept even with no items: the model said nothing follows, and a
			// reopened chat shows none without asking again.
			if s.sug.sessionSugs == nil {
				s.sug.sessionSugs = map[string]cachedSessionSugs{}
			}
			s.sug.sessionSugs[sessID] = cachedSessionSugs{
				sig:            sig,
				ghost:          res.Ghost,
				highlightQuote: res.HighlightQuote,
				items:          slices.Clone(res.Items),
				made:           true,
			}
			if s.sug.nextGen != gen || s.activeSessID() != sessID || s.chat.running || !s.settings.get().smartSuggestEnabled() {
				return
			}
			s.sug.nextGhost = res.Ghost
			s.sug.highlightQuote = res.HighlightQuote
			s.sug.nextItems = res.Items
			s.sug.nextMade = true
			s.sug.revealSeq++
			s.sug.revealAt = time.Now()
			s.invalidate()
		})
	}()
}

func endsWithTerminalPunct(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	r := []rune(s)
	switch r[len(r)-1] {
	case '?', '？', '.', '。', '!', '！':
		return true
	}
	return false
}

// onDraftChanged runs on every keystroke: immediately cancels any stale Layer 2
// completion and schedules a fresh 350ms debounced call when appropriate.
func (s *Shell) onDraftChanged() {
	s.clearSmartSuggestions(false)
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() || s.chat.running {
		return
	}
	draft := s.chat.input
	trimmed := strings.TrimSpace(draft)
	if len([]rune(trimmed)) < 3 || strings.HasPrefix(trimmed, "/") || strings.Contains(trimmed, "@") || endsWithTerminalPunct(trimmed) {
		return
	}
	// If Layer 0 already produced a local prefix ghost, don't call the LLM.
	if _, localGhost := s.localSuggestions(draft); localGhost != "" {
		return
	}

	gen := s.sug.draftGen
	sctx := s.buildSuggestContext()
	suggester := s.suggester
	delay := s.suggestDebounce()
	s.sug.draftTimer = time.AfterFunc(delay, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
		s.onMain(func() {
			if s.sug.draftGen != gen {
				cancel()
				return
			}
			s.sug.draftCancel = cancel
		})
		suffix, err := suggester.CompleteDraft(ctx, draft, sctx)
		cancel()
		if err != nil || suffix == "" {
			return
		}
		s.onMain(func() {
			if s.sug.draftGen != gen || s.chat.input != draft || s.chat.running || !s.settings.get().smartSuggestEnabled() {
				return
			}
			s.sug.draftFor = draft
			s.sug.draftGhost = suffix
			s.invalidate()
		})
	})
}

// common prompts join the Layer 0 deterministic pool while typing (EN + ZH).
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

// latestTurnText returns the combined text of the last user/agent turn.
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

// contextualFollowUps fills empty-box follow-ups: Layer 1 LLM next steps take
// top priority when available, followed by agent chips and lightweight local fallbacks.
func (s *Shell) contextualFollowUps(add func(suggestion)) {
	if len(s.chat.msgs) == 0 {
		return
	}
	// Layer 1: LLM context-aware next steps first.
	if s.settings.get().smartSuggestEnabled() && len(s.sug.nextItems) > 0 {
		for _, it := range s.sug.nextItems {
			app := it.App
			if app == "" {
				app = "agent"
			}
			why := s.localizeWhy(it.Tag)
			if why == "" {
				why = s.tr("下一步", "next")
			}
			add(suggestion{
				prompt: it.Prompt,
				label:  it.Prompt,
				why:    why,
				tone:   theme.ToneFor(app),
				seed:   app,
			})
		}
	}
	if s.chat.turnHadChips && len(s.sug.nextItems) == 0 {
		for _, ch := range s.chat.chips {
			why := ch.Why
			if why == "" {
				why = s.tr("推荐", "next")
			}
			lbl := ch.Label
			if cp, ok := s.reg.Get(ch.ID); ok {
				lbl, _ = s.capDisplay(cp)
			}
			add(suggestion{chip: ch, label: lbl, why: why, tone: toneOf(ch.ID), seed: ch.ID})
		}
	}
	// If Layer 1 or agent chips already gave us enough fresh items, skip static fallbacks.
	// A model that answered with none said nothing follows: no templates then either.
	if len(s.sug.nextItems) >= 2 || (s.sug.nextMade && s.settings.get().smartSuggestEnabled()) {
		return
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
		} else {
			addPrompt("Show my reminders", "reminder", "related", false)
			addPrompt("Remind me in 30 minutes to ", "reminder", "follow-up", true)
		}
	case strings.Contains(ctx, "todo") || strings.Contains(ctx, "task") || strings.Contains(ctx, "待办"):
		if zh {
			addPrompt("查看未完成待办", "todo", "相关", false)
			addPrompt("开启 25 分钟专注计时", "timer", "联动", false)
		} else {
			addPrompt("Show open todos", "todo", "related", false)
			addPrompt("Start a 25 minute focus timer", "timer", "focus", false)
		}
	case strings.Contains(ctx, "note") || strings.Contains(ctx, "笔记"):
		if zh {
			addPrompt("查看我的笔记", "note", "相关", false)
			addPrompt("把刚才的内容存成笔记", "note", "保存", false)
		} else {
			addPrompt("Show my notes", "note", "related", false)
			addPrompt("Save the last reply as a note", "note", "save", false)
		}
	case strings.Contains(ctx, "timer") || strings.Contains(ctx, "focus") || strings.Contains(ctx, "计时"):
		if zh {
			addPrompt("查看计时器", "timer", "相关", false)
			addPrompt("开启 5 分钟休息计时", "timer", "继续", false)
		} else {
			addPrompt("Show my timers", "timer", "related", false)
			addPrompt("Start a 5 minute break timer", "timer", "break", false)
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
	if len(qRunes) >= 2 && len(qRunes) <= 10 {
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

// slashSuggestions handles explicit `/` command & skill lookup (Cursor-style).
func (s *Shell) slashSuggestions(draft string) ([]suggestion, string) {
	q := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(draft), "/"))
	var pool []suggestion
	seen := map[string]bool{}
	add := func(x suggestion) {
		k := strings.ToLower(x.label)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
		pool = append(pool, x)
	}
	// Top slash item: jump straight into Spotlight "探索" hub (⌘K).
	add(suggestion{
		chip:  capability.Chip{ID: "explore", Kind: capability.Open, Label: s.tr("探索", "Explore")},
		label: s.tr("/explore · 探索应用、历史聊天与本机文件 (⌘K)", "/explore · Explore apps, history & local files (⌘K)"),
		why:   "explore",
		tone:  seedTone(theme.SeedIris),
		seed:  theme.SeedIris,
	})
	// Curated 1-click playbooks so clicking `/` solves blank-canvas anxiety.
	for _, pb := range s.explorePlaybooks() {
		add(suggestion{
			prompt: pb.Prompt,
			label:  "/" + pb.Tag + " · " + pb.Title,
			why:    "playbook",
			tone:   seedTone(pb.Seed),
			seed:   pb.Seed,
		})
	}
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Manifest.PrimaryView == "" {
				continue
			}
			ch, err := s.reg.Chip(p.Manifest.PrimaryView, "", nil, "slash")
			if err == nil {
				add(suggestion{
					chip:  ch,
					label: "/" + p.Manifest.ID + " · " + p.Manifest.Name,
					why:   "app",
					tone:  theme.ToneFor(p.Manifest.ID),
					seed:  p.Manifest.Tone,
				})
			}
		}
	}
	for _, cp := range s.reg.All() {
		if len(cp.Needs) > 0 {
			continue
		}
		if ch, err := s.reg.Chip(cp.ID, "", nil, "slash"); err == nil {
			add(suggestion{
				chip:  ch,
				label: "/" + cp.ID + " · " + cp.Label,
				why:   "cmd",
				tone:  toneOf(cp.ID),
				seed:  cp.ID,
			})
		}
	}
	if s.skStore != nil {
		if skills, err := s.skStore.List(); err == nil {
			for _, sk := range skills {
				if sk.Name == "" {
					continue
				}
				add(suggestion{
					prompt: "/" + sk.Name + " ",
					fill:   true,
					label:  "/" + sk.Name,
					why:    "skill",
					tone:   theme.ToneFor("skills"),
					seed:   theme.SeedIris,
				})
			}
		}
	}
	return rankSuggestions(pool, q, draft, 6)
}

// mentionSuggestions handles `@` desktop card & installed app context mentions.
func (s *Shell) mentionSuggestions(draft string) ([]suggestion, string, bool) {
	atIdx := strings.LastIndex(draft, "@")
	if atIdx < 0 {
		return nil, "", false
	}
	// Only trigger when `@` is at start of input or preceded by whitespace,
	// and has no space after it yet.
	if atIdx > 0 && !unicode.IsSpace(rune(draft[atIdx-1])) {
		return nil, "", false
	}
	token := draft[atIdx+1:]
	if strings.ContainsAny(token, " \t\n") {
		return nil, "", false
	}
	q := strings.ToLower(token)
	var pool []suggestion
	seen := map[string]bool{}
	add := func(name, seed, why string) {
		name = strings.TrimSpace(name)
		k := strings.ToLower(name)
		if name == "" || seen[k] {
			return
		}
		seen[k] = true
		lbl := "@" + name
		pool = append(pool, suggestion{
			prompt:      lbl + " ",
			fill:        true,
			replaceFrom: atIdx,
			label:       lbl,
			why:         why,
			tone:        theme.ToneFor(seed),
			seed:        seed,
		})
	}
	for _, f := range s.frags.open {
		if !f.stowed {
			add(f.title(), f.id, "open")
		}
	}
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			add(p.Manifest.Name, p.Manifest.Tone, "app")
		}
	}
	list, _ := rankSuggestions(pool, q, "@"+token, 4)
	ghost := ""
	if len(list) > 0 && strings.HasPrefix(strings.ToLower(list[0].label), "@"+q) && len(list[0].label) > len("@"+token) {
		ghost = list[0].label[len("@"+token):] + " "
	}
	return list, ghost, true
}

func rankSuggestions(pool []suggestion, q, draft string, limit int) ([]suggestion, string) {
	if q == "" {
		out := pool[:min(limit, len(pool))]
		for i := range out {
			out[i].post = out[i].label
		}
		return out, ""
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
		if len(list) == limit {
			break
		}
	}
	ghost := ""
	if len(list) > 0 && len(list[0].label) > len(draft) && strings.HasPrefix(strings.ToLower(list[0].label), strings.ToLower(draft)) {
		ghost = list[0].label[len(draft):]
	}
	return list, ghost
}

// localSuggestions runs Layer 0 deterministic matching (0ms, zero tokens).
func (s *Shell) localSuggestions(draft string) ([]suggestion, string) {
	trimmed := strings.TrimSpace(draft)
	q := strings.ToLower(trimmed)

	// 1. Explicit `/` commands & skills.
	if strings.HasPrefix(trimmed, "/") {
		return s.slashSuggestions(draft)
	}
	// 2. Explicit `@` open card / app mentions.
	if list, ghost, ok := s.mentionSuggestions(draft); ok {
		return list, ghost
	}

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
		lbl := s.localizeChipLabel(ch)
		add(suggestion{chip: ch, label: lbl, why: s.localizeWhy(why), tone: toneOf(ch.ID), seed: ch.ID})
	}

	if q == "" {
		seenApp := map[string]bool{}
		addTracked := func(x suggestion) {
			appKey := strings.SplitN(x.chip.ID, ":", 2)[0]
			if appKey == "" {
				appKey = x.seed
			}
			// Keep the 4 empty-state slots diverse: avoid showing two overlapping
			// todo items (e.g. "查看未完成待办" + "待办清单") side-by-side.
			if appKey == "todo" && seenApp[appKey] {
				return
			}
			if appKey != "" {
				seenApp[appKey] = true
			}
			add(x)
		}
		if len(s.chat.msgs) > 0 {
			s.contextualFollowUps(addTracked)
		}
		for _, ch := range s.ranked {
			appKey := strings.SplitN(ch.ID, ":", 2)[0]
			if appKey == "todo" && seenApp[appKey] {
				continue
			}
			seenApp[appKey] = true
			addChip(ch, ch.Why)
		}
		out := pool[:min(4, len(pool))]
		for i := range out {
			out[i].post = out[i].label
		}
		return out, ""
	}

	// Live-typing deterministic pool: user's real prompt history, contextual
	// follow-ups, ranked chips, zero-arg capabilities, and curated templates.
	// Zero mechanical suffix concatenation — if nothing matches, stay quiet.
	for _, hp := range s.settings.get().RecentPrompts {
		why := "recent"
		if containsCJK(hp) {
			why = "最近"
		}
		add(suggestion{prompt: hp, label: hp, why: why, tone: theme.ToneFor("agent"), seed: theme.SeedIris})
	}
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
		add(suggestion{prompt: strings.TrimSpace(cm.text), fill: cm.fill, label: cm.text, why: cm.why, tone: theme.ToneFor(cm.app), seed: cm.app})
	}

	return rankSuggestions(pool, q, draft, 6)
}

// suggestions combines Layer 0 (local deterministic), Layer 1 (turn-end LLM
// ghost prompt + contextual next steps), and Layer 2 (debounced inline ghost
// completion) into one unified result.
func (s *Shell) suggestions() ([]suggestion, string) {
	draft := s.chat.input
	list, ghost := s.localSuggestions(draft)

	// Layer 1: empty-box ghost prompt (Claude Code style) when SmartSuggest is enabled.
	if strings.TrimSpace(draft) == "" && ghost == "" && s.settings.get().smartSuggestEnabled() && s.sug.nextGhost != "" {
		ghost = s.sug.nextGhost
	}

	// Layer 2: debounced inline LLM sentence completion when Layer 0 has no prefix ghost.
	if strings.TrimSpace(draft) != "" && ghost == "" && s.settings.get().smartSuggestEnabled() &&
		s.sug.draftGhost != "" && s.sug.draftFor == draft {
		ghost = s.sug.draftGhost
	}

	return list, ghost
}

// pickSuggestion runs a suggestion as if typed.
func (s *Shell) pickSuggestion(x suggestion) {
	s.chat.sel = -1
	if x.fill {
		if x.replaceFrom > 0 || strings.HasPrefix(x.label, "@") {
			prefix := ""
			if x.replaceFrom >= 0 && x.replaceFrom <= len(s.chat.input) {
				prefix = s.chat.input[:x.replaceFrom]
			}
			val := x.prompt
			if val == "" {
				val = x.label
			}
			s.setChatInput(prefix + val)
		} else {
			s.setChatInput(x.label)
		}
		s.clearSmartSuggestions(false)
		s.focusInput, s.lite.focus = true, true
		s.invalidate()
		return
	}
	s.setChatInput("")
	s.chat.hasAnswer = false
	if x.chip.ID == "explore" {
		s.openExplore()
		return
	}
	if x.prompt != "" {
		s.send(x.prompt, "suggestion")
		return
	}
	s.runChip(x.chip)
	s.invalidate()
}

// sugsOpen reports whether the suggestions show: the input has (or just
// had) focus, nothing runs, and Esc didn't close them.
func (s *Shell) sugsOpen() bool {
	focus := s.chat.focusIn || time.Since(s.chat.blurAt) < 200*time.Millisecond
	return focus && !s.chat.sugClosed && !s.chat.running && !s.needsSetup() && s.chat.status != "offline"
}

// nextStepBubbles renders contextual follow-up suggestions as calm Quiet M3E
// outlined pills flowing naturally right underneath the last message (or empty
// greeting) inside the scrollable Chat stream.
func (s *Shell) nextStepBubbles(list []suggestion, emptyState bool) {
	if len(list) == 0 {
		return
	}
	slate := theme.Seed(theme.SeedSlate)
	colSt := style.Of(style.Gap(8), style.Padding(2, 0, 2, 0))
	if emptyState {
		colSt = style.Of(colSt, style.Align(style.Center), style.Margin(6, 0, 0, 0))
	}
	ui.Column().Key("nsbub-col").Style(colSt).Children(func() {
		if emptyState {
			h := ui.Text(s.tr("现在可以试试", "SUGGESTED FOR RIGHT NOW")).Key("ns-h").Style(style.FontSize(10.5), style.FontWeight(600), style.LetterSpacing(0.5), style.TextColor(theme.Ink3))
			s.enter(h, "p:ns:h:empty", poseFadeUp, style.Transform{}, curve(curveOut, 260))
		}
		rowSt := style.Of(style.Wrap(true), style.Gap(7))
		if emptyState {
			rowSt = style.Of(rowSt, style.Justify(style.Center))
		}
		ui.Row().Key("nswrap").Style(rowSt).Children(func() {
			for i, x := range list {
				x := x
				isOpen := x.prompt == "" && x.chip.Kind == capability.Open
				sel := i == s.chat.sel

				pillSt := style.Of(
					style.Gap(6), style.Padding(7, 13, 7, 10), style.Radius(999),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Align(style.Center), style.Cursor(style.CursorPointer),
					style.Hover(style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.28))),
					style.Pressed(style.Scale(0.96)),
				)
				fg := theme.Ink
				icoFg := theme.Ink3
				if !isOpen {
					icoFg = slate.Primary
				}
				if sel {
					pillSt = style.Of(
						pillSt,
						style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.32)),
					)
					fg = theme.OnSecContainer
					icoFg = slate.Primary
				}
				pill := ui.Row().Key("nsb-" + x.label).Group().Style(pillSt).Label(x.label).Role(ui.RoleButton)
				s.enter(pill, fmt.Sprintf("p:nsb:%d:%s", s.chipsRound, x.label), poseSugIn, style.Transform{}, stagger(curve(curveSpring, 420), 20*time.Millisecond, 38*time.Millisecond, i))
				pill.Children(func() {
					ico := iconSpark
					if isOpen {
						ico = s.appIcon(x.chip.ID)
					}
					ui.Icon(ico).Style(style.FontSize(12), style.TextColor(icoFg), style.GroupHover(style.TextColor(slate.Primary)))
					ui.Text(x.label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(fg), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.SingleLine(true))
				}).OnClick(func() {
					s.pickSuggestion(x)
				})
			}
		})
	})
}

// sugsView draws the suggestion list. On the desktop (Lite mode), idle
// suggestions use Option A's ultra-light right-aligned wrapping pill chips
// (no floating black header tag, no 490px wide strips, no noisy right tags);
// while typing in Lite mode, matches collapse into a single unified compact
// card sharing one light ground shadow.
func (s *Shell) sugsView(key string, list []suggestion, ghost string, onDesk bool) {
	typing := strings.TrimSpace(s.chat.input) != ""
	if onDesk && !typing {
		s.liteChipSugsView(key, list)
		return
	}
	if onDesk && typing {
		s.liteTypingSugsView(key, list, ghost)
		return
	}
	compact := len(s.chat.msgs) > 0
	head := s.tr("现在可以试试", "Suggested for right now")
	switch {
	case typing && strings.HasPrefix(strings.TrimSpace(s.chat.input), "/"):
		head = s.tr("命令与技能", "Commands & skills")
	case typing && strings.Contains(s.chat.input, "@"):
		head = s.tr("引用桌面窗口", "Mention desktop context")
	case typing:
		head = s.tr("智能建议", "Suggestions")
		if ghost != "" {
			head += s.tr(" · 按 Tab 补全", " · Tab completes")
		}
	case compact:
		head = s.tr("接下来可以", "Next steps")
	}
	gap := float32(6)
	if compact {
		gap = 4
	}
	ui.Column().Key(key).Style(style.Gap(gap)).Children(func() {
		slate := theme.Seed(theme.SeedSlate)
		hSt := style.Of(style.FontSize(10.5), style.FontWeight(600), style.LetterSpacing(0.55), style.TextColor(theme.Ink3), style.Padding(0, 0, 0, 4))
		h := ui.Text(strings.ToUpper(head)).Key("sugs-h").Style(hSt)
		if !typing {
			s.enter(h, key+":h:"+head, poseFadeUp, style.Transform{}, curve(curveOut, 260))
		}
		for i, x := range list {
			x := x
			isOpen := x.prompt == "" && x.chip.Kind == capability.Open
			ui.Box().Key("sugslot-" + x.label).Children(func() {
				padV, padR, padL, rad, icoSize, fontSize := float32(7), float32(10), float32(8), float32(12), float32(24), float32(13)
				if compact {
					padV, padR, padL, rad, icoSize, fontSize = 5, 8, 6, 10, 22, 12
				}
				sel := i == s.chat.sel
				rowSt := style.Of(
					style.Gap(9), style.Padding(padV, padR, padV, padL), style.Radius(rad),
					style.Background(theme.SurfaceLow),
					style.Align(style.Center), style.Cursor(style.CursorPointer),
				)
				to := style.Transform{}
				tagFg := theme.Ink2
				if sel {
					rowSt = style.Of(rowSt, style.Background(theme.SecContainer))
					to = style.Transform{X: 2}
					tagFg = theme.OnSecContainer
				}
				rowSt = style.Of(
					rowSt,
					style.Hover(style.Background(theme.SecContainer), style.X(2)),
					style.Pressed(style.Scale(0.98)),
				)
				row := ui.Row().Key("sug" + x.label).Group().Style(rowSt).Label(x.label).Role(ui.RoleButton)
				if !typing && !sel {
					s.enter(row, key+":"+x.label, poseSugIn, to, stagger(curve(curveSpring, 420), 0, 32*time.Millisecond, i))
				} else {
					row.Style(style.Pose(to), snapMotion())
				}
				row.Children(func() {
					ico := iconSpark
					icoBg, icoFg := theme.SecContainer, slate.Primary
					if sel {
						icoBg = theme.SurfaceLowest
					}
					if isOpen {
						ico = s.appIcon(x.chip.ID)
						icoBg, icoFg = theme.SurfaceContainer, theme.Ink2
					}
					ui.Box().Style(style.Width(icoSize), style.Height(icoSize), style.Radius(icoSize/2), style.Background(icoBg), style.NoShrink(true)).Children(func() {
						ui.Icon(ico).Style(style.FontSize(12), style.TextColor(icoFg), style.Margin(style.AutoMargin))
					})
					ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
						if x.pre != "" {
							ui.Text(x.pre).Style(style.FontSize(fontSize), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
						}
						if x.hit != "" {
							ui.Text(x.hit).Style(style.FontSize(fontSize), style.FontWeight(600), style.TextColor(theme.Ink), style.Underline(true), style.DecorationColor(slate.Primary), style.DecorationThickness(1.5), style.SingleLine(true))
						}
						ui.Text(x.post).Style(style.FontSize(fontSize), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.Shrink(1))
					})
					if x.why != "" {
						ui.Box().Key("why").Style(style.Padding(2, 8), style.Radius(999), style.Background(theme.SurfaceContainer)).Children(func() {
							ui.Text(x.why).Style(style.FontSize(10), style.FontWeight(500), style.TextColor(tagFg), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.SingleLine(true))
						})
					}
				}).OnClick(func() {
					s.pickSuggestion(x)
				})
			})
		}
	})
}

// liteChipSugsView renders Option A idle Lite suggestions: right-aligned,
// content-sized compact Quiet M3E pill chips with subtle Elev1 shadow.
func (s *Shell) liteChipSugsView(key string, list []suggestion) {
	slate := theme.Seed(theme.SeedSlate)
	ui.Row().Key(key).Style(style.Wrap(true), style.Justify(style.End), style.Gap(6), style.Origin(0.92, 1)).Children(func() {
		for i, x := range list {
			x := x
			isOpen := x.prompt == "" && x.chip.Kind == capability.Open
			slotKey := "lchip-" + x.label
			if s.lite.run > 0 && s.lite.closing {
				slotKey = fmt.Sprintf("lchip-%d-out-%s", s.lite.run, x.label)
			}
			slotSt := style.Of(style.Origin(0.92, 1))
			if s.lite.run > 0 && s.lite.closing {
				k := ui.Keyframes([]ui.Keyframe{
					{Value: 1},
					{At: 130 * time.Millisecond, Value: 0, Ease: curveIn},
				}, ui.KeyframeOptions{Delay: 12*time.Millisecond + time.Duration(i)*28*time.Millisecond})
				slotSt = style.Of(
					slotSt,
					ui.LivePose(func() style.Transform {
						v := k.Get()
						return style.Transform{Y: 28 * (1 - v), Scale: 0.78 + 0.22*v}
					}),
					ui.LiveOpacity(k),
				)
			}
			slot := ui.Box().Key(slotKey).Style(slotSt)
			if s.lite.run > 0 && !s.lite.closing {
				step := len(list) - 1 - i
				// Play entrance strictly ONCE per Lite open run so hover or unrelated
				// invalidations never replay the chip pop-in animation.
				s.enter(slot, fmt.Sprintf("l:sugchip:%d:%s", s.lite.run, x.label), style.Transform{Y: 24, Scale: 0.82}, style.Transform{}, stagger(curve(curveSpring, 380), 28*time.Millisecond, 26*time.Millisecond, step))
			}
			slot.Children(func() {
				sel := !s.lite.closing && i == s.chat.sel
				chipSt := style.Of(
					style.Height(32), style.Padding(0, 11, 0, 7), style.Gap(6), style.Radius(999),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Align(style.Center), style.Cursor(style.CursorPointer),
					style.Shadow(theme.Elev1),
				)
				if sel {
					chipSt = style.Of(chipSt, style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.32)))
				}
				if !s.lite.closing {
					chipSt = style.Of(
						chipSt,
						style.Hover(style.Background(theme.SecContainer), style.BorderColor(slate.Primary.Alpha(0.32)), style.Y(-1)),
						style.Pressed(style.Scale(0.96)),
						snapMotion(),
					)
				}
				ui.Row().Key("sug" + x.label).Group().Style(chipSt).Label(x.label).Role(ui.RoleButton).Children(func() {
					ico := iconSpark
					icoBg, icoFg := theme.SecContainer, slate.Primary
					if sel {
						icoBg = theme.SurfaceLowest
					}
					if isOpen {
						ico = s.appIcon(x.chip.ID)
						icoBg, icoFg = theme.SurfaceContainer, theme.Ink2
					}
					ui.Box().Style(style.Width(19), style.Height(19), style.Radius(9.5), style.Background(icoBg), style.NoShrink(true)).Children(func() {
						ui.Icon(ico).Style(style.FontSize(10.5), style.TextColor(icoFg), style.Margin(style.AutoMargin))
					})
					ui.Text(x.label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.GroupHover(style.TextColor(theme.OnSecContainer)), style.SingleLine(true))
				}).OnClick(func() {
					if s.lite.closing {
						return
					}
					s.pickSuggestion(x)
					if !x.fill && s.liteVisible() && x.prompt == "" && x.chip.Kind == capability.Open {
						s.hideLite()
					}
				})
			})
		}
	})
}

// liteTypingSugsView renders a single unified compact Quiet M3E popover above
// the Lite capsule while the user is actively typing (§7.6: SurfaceContainer,
// Radius 16, Elev2, zero border).
func (s *Shell) liteTypingSugsView(key string, list []suggestion, ghost string) {
	slate := theme.Seed(theme.SeedSlate)
	ui.Column().Key(key).Style(
		style.Radius(16), style.Background(theme.SurfaceContainer),
		style.Shadow(theme.Elev2),
		style.Padding(5), style.Gap(2),
	).Children(func() {
		for i, x := range list {
			x := x
			isOpen := x.prompt == "" && x.chip.Kind == capability.Open
			sel := !s.lite.closing && i == s.chat.sel
			rowSt := style.Of(
				style.Gap(8), style.Padding(6, 9, 6, 7), style.Radius(10),
				style.Background(style.Transparent),
				style.Align(style.Center), style.Cursor(style.CursorPointer),
			)
			if sel {
				rowSt = style.Of(rowSt, style.Background(theme.SecContainer))
			}
			if !s.lite.closing {
				rowSt = style.Of(rowSt, style.Hover(style.Background(theme.SurfaceHigh)), style.Pressed(style.Scale(0.98)))
			}
			ui.Row().Key("sug" + x.label).Group().Style(rowSt).Label(x.label).Role(ui.RoleButton).Children(func() {
				ico := iconSpark
				icoBg, icoFg := theme.SurfaceLowest, slate.Primary
				if isOpen {
					ico = s.appIcon(x.chip.ID)
					icoBg, icoFg = theme.SurfaceLowest, theme.Ink2
				}
				ui.Box().Style(style.Width(20), style.Height(20), style.Radius(6), style.Background(icoBg), style.NoShrink(true)).Children(func() {
					ui.Icon(ico).Style(style.FontSize(11), style.TextColor(icoFg), style.Margin(style.AutoMargin))
				})
				ui.Row().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0)).Children(func() {
					if x.pre != "" {
						ui.Text(x.pre).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
					}
					if x.hit != "" {
						ui.Text(x.hit).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Underline(true), style.DecorationColor(slate.Primary), style.DecorationThickness(1.5), style.SingleLine(true))
					}
					ui.Text(x.post).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true), style.Shrink(1))
				})
				if i == 0 && ghost != "" {
					tabKey()
				}
			}).OnClick(func() {
				if s.lite.closing {
					return
				}
				s.pickSuggestion(x)
				if !x.fill && s.liteVisible() && x.prompt == "" && x.chip.Kind == capability.Open {
					s.hideLite()
				}
			})
		}
	})
}

// acceptGhost appends the current inline ghost completion (Layer 0, 1, or 2)
// into s.chat.input and clears pending completion state.
func (s *Shell) acceptGhost() bool {
	if s.chat.running || s.needsSetup() {
		return false
	}
	_, ghost := s.suggestions()
	if ghost == "" {
		return false
	}
	next := s.chat.input + ghost
	s.setChatInput(next)
	s.chat.sel = -1
	s.clearSmartSuggestions(false)
	if strings.TrimSpace(next) == s.sug.nextGhost {
		s.sug.nextGhost = ""
	}
	s.invalidate()
	return true
}

// ghostOver draws the ghost completion behind an input using the exact top/left
// padding (8px top) and font size of the TextArea so baselines align pixel-for-pixel.
func ghostOver(draft, ghost string, size float32, left float32) {
	if ghost == "" {
		return
	}
	ui.Row().Key("ghost").Style(style.Position(style.Absolute), style.Top(8), style.Left(left), style.Right(0), style.Align(style.Baseline), style.Overflow(style.ClipX)).PassThrough(true).Children(func() {
		if draft != "" {
			ui.Text(draft).Style(style.FontSize(size), style.TextColor(style.Transparent), style.NoWrap(true))
		}
		ui.Text(ghost).Style(style.FontSize(size), style.TextColor(theme.Ink3), style.NoWrap(true))
	})
}

// tabKey is the small "Tab" key next to a ghost completion.
func tabKey() {
	ui.Text("Tab").Key("tabk").Style(style.Font(mono), style.FontSize(10), style.FontWeight(500), style.Background(theme.SurfaceContainer), style.Radius(5), style.Padding(1, 5), style.TextColor(theme.Ink2))
}
