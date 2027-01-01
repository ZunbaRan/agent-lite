package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

// ==================== NATIVE AUTO SKILL SUGGESTION CARD ====================
//
// Proposes an inline, non-intrusive SKILL.md confirmation bubble right below an
// assistant turn when a multi-step tool workflow completes. All per-session and
// per-message state lives in skillSugExt(s) so chat.go's Shell & message structs
// stay untouched.

// SuggestedSkillDraft holds a secret-sanitized SKILL.md draft ready to preview
// or persist into s.skStore.
type SuggestedSkillDraft struct {
	SkillID     string  `json:"skill_id"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Content     string  `json:"content"`
	IsUpdate    bool    `json:"is_update"`
	Worthiness  float64 `json:"worthiness"`
}

type skillSuggestionEntry struct {
	sessionID   string
	msgID       int
	stage       string // "suggested" | "saved" | "dismissed" | "closed"
	previewOpen bool
	interacted  bool
	saveErr     string
	draft       SuggestedSkillDraft
}

type skillSuggestionSession struct {
	dismissed              bool
	lastSuggestedToolCalls int
	activeMsgID            int
}

type skillSugKey struct {
	sessionID string
	msgID     int
}

type skillSugState struct {
	mu                    sync.Mutex
	sessions              map[string]*skillSuggestionSession
	cards                 map[skillSugKey]*skillSuggestionEntry
	consecutiveDismissals int
	backoffSkipsRemaining int
}

var (
	skillSugExtMu sync.Mutex
	skillSugExts  = map[*Shell]*skillSugState{}
)

func skillSugExt(s *Shell) *skillSugState {
	skillSugExtMu.Lock()
	defer skillSugExtMu.Unlock()
	st, ok := skillSugExts[s]
	if !ok {
		st = &skillSugState{
			sessions: map[string]*skillSuggestionSession{},
			cards:    map[skillSugKey]*skillSuggestionEntry{},
		}
		skillSugExts[s] = st
	}
	return st
}

func (s *Shell) resolveSkillSugSessionID(sessionID string) string {
	sid := strings.TrimSpace(sessionID)
	if sid == "" && s != nil {
		sid = strings.TrimSpace(s.activeSessID())
	}
	if sid == "" {
		sid = mainSessionID
	}
	return sid
}

func (s *Shell) ensureSkillStore() *sysmgr.SkillStore {
	if s == nil {
		return nil
	}
	if s.skStore != nil {
		return s.skStore
	}
	dir := strings.TrimSpace(s.agentDir)
	if dir == "" && s.dir != nil {
		dir = s.dir.Path()
	}
	if dir == "" {
		return nil
	}
	s.skStore = sysmgr.NewSkillStore(dir)
	return s.skStore
}

func isTrivialSuggestionTool(tool string) bool {
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "", "think", "show_chips":
		return true
	}
	return false
}

// inspectTraceToolActivity returns cumulative non-trivial tool calls, distinct
// non-trivial step count, and up to 6 sanitized step summaries for SKILL.md.
func inspectTraceToolActivity(trace SanitizedSessionTrace, turnToolCalls int) (cumCalls, distinctNonTrivial int, stepSummaries []string) {
	seenDistinct := map[string]bool{}
	seenSummary := map[string]bool{}

	for _, t := range trace.Turns {
		if t.Role != "tool_steps" {
			continue
		}
		for _, st := range t.Steps {
			tool := strings.TrimSpace(st.Tool)
			if tool == "" {
				tool = strings.TrimSpace(st.Kind)
			}
			if isTrivialSuggestionTool(tool) {
				continue
			}
			cumCalls++
			if st.IsError {
				continue
			}
			target := strings.TrimSpace(SanitizeTraceText(st.Label))
			if target == "" {
				target = oneLine(SanitizeTraceText(st.ArgsPreview), 64)
			}
			sig := strings.ToLower(tool) + "|" + strings.ToLower(target)
			if target == "" {
				sig = fmt.Sprintf("%s#%d", strings.ToLower(tool), len(seenDistinct)+1)
			}
			if !seenDistinct[sig] {
				seenDistinct[sig] = true
				distinctNonTrivial++
			}
			line := "`" + tool + "`"
			if target != "" && !strings.EqualFold(target, tool) {
				line += " — " + oneLine(target, 90)
			}
			if !seenSummary[line] && len(stepSummaries) < 6 {
				seenSummary[line] = true
				stepSummaries = append(stepSummaries, line)
			}
		}
	}

	// Account for non-trivial tools recorded in trace.ToolChain when cold/summary traces omit individual step structs.
	nonTrivialChain := 0
	for _, tc := range trace.ToolChain {
		if isTrivialSuggestionTool(tc) {
			continue
		}
		nonTrivialChain++
		sig := strings.ToLower(strings.TrimSpace(tc)) + "|chain"
		if distinctNonTrivial < nonTrivialChain && !seenDistinct[sig] {
			seenDistinct[sig] = true
		}
	}
	if cumCalls < nonTrivialChain {
		cumCalls = nonTrivialChain
	}
	if distinctNonTrivial < nonTrivialChain {
		distinctNonTrivial = nonTrivialChain
	}
	if cumCalls < turnToolCalls {
		cumCalls = turnToolCalls
	}
	return cumCalls, distinctNonTrivial, stepSummaries
}

// MaybeScheduleSkillSuggestion evaluates Agent Lite's automatic skill extraction trigger
// rules at the end of an assistant turn and attaches an inline confirmation card
// to (sessionID, msgID) when the workflow is rich enough to solidify.
func (s *Shell) MaybeScheduleSkillSuggestion(sessionID string, msgID int, turnToolCalls int) {
	if s == nil || msgID <= 0 {
		return
	}
	sid := s.resolveSkillSugSessionID(sessionID)
	ext := skillSugExt(s)

	ext.mu.Lock()
	sess := ext.sessions[sid]
	if sess == nil {
		sess = &skillSuggestionSession{}
		ext.sessions[sid] = sess
	}
	if sess.dismissed {
		ext.mu.Unlock()
		return
	}
	lastCalls := sess.lastSuggestedToolCalls
	ext.mu.Unlock()

	trace, err := s.BuildSanitizedSessionTrace(sid)
	if err != nil {
		return
	}

	cumCalls, distinctSteps, stepSummaries := inspectTraceToolActivity(trace, turnToolCalls)

	// Skill suggestion trigger rules:
	// 1. Cumulative tool chain >= 4 (or >= 4 cumulative calls across >= 2 distinct non-trivial steps),
	//    OR current turn ran >= 3 tool calls across >= 2 distinct non-trivial steps.
	qualifies := len(trace.ToolChain) >= 4 ||
		(cumCalls >= 4 && distinctSteps >= 2) ||
		(turnToolCalls >= 3 && distinctSteps >= 2)
	if !qualifies {
		return
	}

	// 2. Must at least double cumulative tool calls since the previous suggestion in this session.
	if lastCalls > 0 && cumCalls < lastCalls*2 {
		return
	}

	draft, ok := s.buildSuggestedSkillDraft(trace, stepSummaries)
	if !ok {
		return
	}

	key := skillSugKey{sessionID: sid, msgID: msgID}
	ext.mu.Lock()
	// Re-check dismissal & global consecutive-dismissal backoff atomically.
	if sess.dismissed {
		ext.mu.Unlock()
		return
	}
	if ext.backoffSkipsRemaining > 0 {
		ext.backoffSkipsRemaining--
		ext.mu.Unlock()
		return
	}
	// Supersede any older unacted "suggested" bubble in the same session so the thread never stacks multiple prompts.
	if sess.activeMsgID > 0 && sess.activeMsgID != msgID {
		if prev := ext.cards[skillSugKey{sessionID: sid, msgID: sess.activeMsgID}]; prev != nil && prev.stage == "suggested" {
			prev.stage = "closed"
		}
	}
	sess.lastSuggestedToolCalls = max(cumCalls, 1)
	sess.activeMsgID = msgID
	ext.cards[key] = &skillSuggestionEntry{
		sessionID: sid,
		msgID:     msgID,
		stage:     "suggested",
		draft:     draft,
	}
	ext.mu.Unlock()

	s.invalidate()

	// Optional non-blocking async LLM refinement when wikiLLM is available.
	if s.wikiLLM != nil {
		s.refineSkillSuggestionAsync(sid, msgID, trace, stepSummaries)
	}
}

func (s *Shell) buildSuggestedSkillDraft(trace SanitizedSessionTrace, stepSummaries []string) (SuggestedSkillDraft, bool) {
	var userPrompts []string
	var lastAssistant string
	for _, t := range trace.Turns {
		switch t.Role {
		case "user":
			if txt := strings.TrimSpace(SanitizeTraceText(t.Text)); txt != "" {
				userPrompts = append(userPrompts, oneLine(txt, 220))
			}
		case "assistant":
			if txt := strings.TrimSpace(SanitizeTraceText(t.Text)); txt != "" && !t.IsError {
				lastAssistant = oneLine(txt, 280)
			}
		}
	}
	if len(userPrompts) == 0 {
		return SuggestedSkillDraft{}, false
	}

	rawTitle := strings.TrimSpace(SanitizeTraceText(trace.SessionTitle))
	if rawTitle == "" || rawTitle == "Main Chat" || rawTitle == "主聊天" || rawTitle == "New Chat" {
		rawTitle = oneLine(userPrompts[0], 30)
	}
	rawTitle = strings.Trim(rawTitle, " \t\r\n\"'`")
	if rawTitle == "" {
		rawTitle = s.tr("自动化工作流", "Automated Workflow")
	}

	skillID := deriveWorkflowSkillID(rawTitle, userPrompts[0])
	isUpdate := false

	if skStore := s.ensureSkillStore(); skStore != nil {
		if existing, err := skStore.List(); err == nil {
			builtinIDs := map[string]bool{}
			for _, sk := range existing {
				if sk.Builtin {
					builtinIDs[sk.ID] = true
					continue
				}
				if sk.ID == skillID ||
					strings.EqualFold(strings.TrimSpace(sk.Name), rawTitle) ||
					(sysmgr.NormalizeSkillID(rawTitle) != "" && sk.ID == sysmgr.NormalizeSkillID(rawTitle)) {
					skillID = sk.ID
					rawTitle = sk.Name
					isUpdate = true
					break
				}
			}
			if !isUpdate && builtinIDs[skillID] {
				skillID = "user-" + skillID
			}
		}
	}

	var cleanChain []string
	for _, tc := range trace.ToolChain {
		if !isTrivialSuggestionTool(tc) {
			cleanChain = append(cleanChain, SanitizeTraceText(tc))
		}
	}
	desc := fmt.Sprintf(
		s.tr("可复用多步流程：%s", "Reusable multi-step workflow: %s"),
		oneLine(userPrompts[0], 72),
	)
	if len(cleanChain) > 0 {
		desc = fmt.Sprintf(
			s.tr("通过 %s 完成「%s」的标准执行流程", "Reusable %s workflow for: %s"),
			strings.Join(cleanChain[:min(3, len(cleanChain))], "/"),
			oneLine(userPrompts[0], 56),
		)
	}

	content := renderSuggestedSkillMarkdown(s, rawTitle, desc, userPrompts, cleanChain, stepSummaries, lastAssistant)
	return SuggestedSkillDraft{
		SkillID:     skillID,
		Name:        rawTitle,
		Description: desc,
		Content:     content,
		IsUpdate:    isUpdate,
		Worthiness:  0.85,
	}, true
}

func renderSuggestedSkillMarkdown(
	s *Shell,
	name, desc string,
	userPrompts, toolChain, stepSummaries []string,
	lastAssistant string,
) string {
	name = strings.ReplaceAll(SanitizeTraceText(strings.TrimSpace(name)), "\n", " ")
	desc = strings.ReplaceAll(SanitizeTraceText(strings.TrimSpace(desc)), "\n", " ")

	var sb strings.Builder
	sb.WriteString("---\n")
	fmt.Fprintf(&sb, "name: %q\n", name)
	fmt.Fprintf(&sb, "description: %q\n", desc)
	sb.WriteString("---\n\n")
	fmt.Fprintf(&sb, "# %s\n\n", name)

	sb.WriteString(s.tr("## 适用场景\n", "## When to Use\n"))
	if len(userPrompts) > 0 {
		fmt.Fprintf(&sb, s.tr("- 当用户提出类似任务时启用：`%s`\n", "- Trigger when the user asks for a workflow like: `%s`\n"), SanitizeTraceText(userPrompts[0]))
	}
	if len(userPrompts) > 1 {
		limit := min(4, len(userPrompts))
		for i := 1; i < limit; i++ {
			fmt.Fprintf(&sb, s.tr("- 常见补充约束：%s\n", "- Follow-up constraint: %s\n"), SanitizeTraceText(userPrompts[i]))
		}
	}

	sb.WriteString(s.tr("\n## 标准执行步骤\n", "\n## Workflow Steps\n"))
	if len(stepSummaries) > 0 {
		for i, step := range stepSummaries {
			fmt.Fprintf(&sb, "%d. %s\n", i+1, SanitizeTraceText(step))
		}
	} else if len(toolChain) > 0 {
		fmt.Fprintf(&sb, s.tr("1. 按验证过的工具链路依次执行：`%s`。\n", "1. Execute along the verified tool chain: `%s`.\n"), strings.Join(toolChain, "` → `"))
	} else {
		sb.WriteString(s.tr("1. 先确认输入上下文与目标输出结构。\n", "1. Confirm input context and target output format first.\n"))
	}
	nextStep := max(len(stepSummaries), 1) + 1
	fmt.Fprintf(&sb, s.tr("%d. 涉及文件修改或外部连接器调用时，保持最小变更并校验结果。\n", "%d. Keep mutations minimal and verify outputs before concluding.\n"), nextStep)

	if lastAssistant != "" {
		sb.WriteString(s.tr("\n## 交付参考\n", "\n## Output Reference\n"))
		sb.WriteString("> ")
		sb.WriteString(SanitizeTraceText(lastAssistant))
		sb.WriteString("\n")
	}
	return sb.String()
}

func (s *Shell) refineSkillSuggestionAsync(sessionID string, msgID int, trace SanitizedSessionTrace, stepSummaries []string) {
	llm := s.wikiLLM
	if llm == nil {
		return
	}
	var prompts []string
	var lastReply string
	for _, t := range trace.Turns {
		if t.Role == "user" && strings.TrimSpace(t.Text) != "" && len(prompts) < 3 {
			prompts = append(prompts, oneLine(SanitizeTraceText(t.Text), 160))
		} else if t.Role == "assistant" && strings.TrimSpace(t.Text) != "" && !t.IsError {
			lastReply = oneLine(SanitizeTraceText(t.Text), 220)
		}
	}
	sysPrompt := `You evaluate whether a completed multi-step AI agent workflow is reusable as a personal SKILL.md.
Reply ONLY with a single JSON object:
{"worthy": true, "name": "Concise Skill Title (<=26 chars)", "description": "One-line trigger & capability summary (<=80 chars)"}
Set "worthy": false only if the conversation was trivial one-off Q&A with no repeatable procedure.`
	userInput := fmt.Sprintf("Tools: %s\nUser prompts: %s\nSteps: %s",
		strings.Join(trace.ToolChain, " -> "),
		strings.Join(prompts, " | "),
		strings.Join(stepSummaries, "; "),
	)

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		raw, err := llm(ctx, sysPrompt, userInput, 220)
		if err != nil {
			return
		}
		trimmed := strings.TrimSpace(raw)
		start := strings.IndexByte(trimmed, '{')
		end := strings.LastIndexByte(trimmed, '}')
		if start < 0 || end <= start {
			return
		}
		var parsed struct {
			Worthy      *bool  `json:"worthy"`
			Name        string `json:"name"`
			Description string `json:"description"`
		}
		if json.Unmarshal([]byte(trimmed[start:end+1]), &parsed) != nil {
			return
		}

		ext := skillSugExt(s)
		key := skillSugKey{sessionID: sessionID, msgID: msgID}
		changed := false

		ext.mu.Lock()
		entry := ext.cards[key]
		if entry != nil && entry.stage == "suggested" && !entry.interacted {
			if parsed.Worthy != nil && !*parsed.Worthy {
				entry.stage = "closed"
				changed = true
			} else {
				newName := oneLine(SanitizeTraceText(strings.TrimSpace(parsed.Name)), 36)
				newDesc := oneLine(SanitizeTraceText(strings.TrimSpace(parsed.Description)), 100)
				if newName != "" && !entry.draft.IsUpdate {
					entry.draft.Name = newName
					changed = true
				}
				if newDesc != "" {
					entry.draft.Description = newDesc
					changed = true
				}
				if changed {
					entry.draft.Content = renderSuggestedSkillMarkdown(
						s,
						entry.draft.Name,
						entry.draft.Description,
						prompts,
						trace.ToolChain,
						stepSummaries,
						lastReply,
					)
				}
			}
		}
		ext.mu.Unlock()

		if changed {
			s.onMain(func() {
				s.invalidate()
			})
		}
	}()
}

// ActiveSkillSuggestionDraft returns the currently visible suggested/saved draft
// for (sessionID, msgID), if any.
func (s *Shell) ActiveSkillSuggestionDraft(sessionID string, msgID int) (SuggestedSkillDraft, string, bool) {
	if s == nil || msgID <= 0 {
		return SuggestedSkillDraft{}, "", false
	}
	sid := s.resolveSkillSugSessionID(sessionID)
	ext := skillSugExt(s)
	ext.mu.Lock()
	defer ext.mu.Unlock()
	entry := ext.cards[skillSugKey{sessionID: sid, msgID: msgID}]
	if entry == nil || (entry.stage != "suggested" && entry.stage != "saved") {
		return SuggestedSkillDraft{}, "", false
	}
	return entry.draft, entry.stage, true
}

// RenderInlineSkillSuggestion renders Agent Lite's inline confirmation card/bubble
// right below the assistant message when a skill suggestion is attached to
// (sessionID, msgID), or renders nothing at all otherwise.
func (s *Shell) RenderInlineSkillSuggestion(sessionID string, msgID int) {
	if s == nil || msgID <= 0 {
		return
	}
	sid := s.resolveSkillSugSessionID(sessionID)
	ext := skillSugExt(s)
	key := skillSugKey{sessionID: sid, msgID: msgID}

	ext.mu.Lock()
	entry := ext.cards[key]
	if entry == nil || (entry.stage != "suggested" && entry.stage != "saved") {
		ext.mu.Unlock()
		return
	}
	snap := *entry
	ext.mu.Unlock()

	lk := curLook()
	cardKey := fmt.Sprintf("sk-sug-%s-%d", sysmgr.NormalizeSkillID(sid), msgID)
	borderCol := lk.TileBorder
	if borderCol.A == 0 {
		borderCol = theme.Outline
	}

	ui.Column().Key(cardKey).Style(
		style.Width(style.Fill),
		style.MaxWidth(640),
		style.Radius(12),
		style.BorderWidth(1),
		style.BorderColor(borderCol),
		style.Padding(10, 14),
		style.Gap(8),
		style.Background(lk.Tile),
	).Children(func() {
		if snap.stage == "saved" {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Icon(lucide.CircleCheck()).Style(style.FontSize(15), style.TextColor(theme.OkFg), style.NoShrink(true))
				ui.Text(s.tr("已保存为个人 Skill", "Saved as Personal Skill")).
					Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(snap.draft.Name).Style(
					style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2),
					style.Grow(1), style.MinWidth(80), style.SingleLine(true),
				)
				s.consoleQuietBtn(cardKey+"-view", s.tr("查看 Skill →", "View Skill →"), func() {
					s.NavigateToConsoleSetting("skills", "", s.console.view)
				})
				ui.Row().Key(cardKey+"-close").Style(
					style.Width(24), style.Height(24), style.Radius(999),
					style.Align(style.Center), style.Justify(style.Center),
					style.Hover(style.Background(lk.RowHover)),
					style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Role(ui.RoleButton).Label(s.tr("关闭", "Close")).Children(func() {
					ui.Text("×").Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink3))
				}).OnClick(func() {
					ext.mu.Lock()
					if cur := ext.cards[key]; cur != nil {
						cur.stage = "closed"
					}
					ext.mu.Unlock()
					s.invalidate()
				})
			})
			return
		}

		// Stage: "suggested"
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(13), style.TextColor(lk.Accent.Primary), style.NoShrink(true))
			ui.Text(s.tr("建议提炼为 Skill", "Suggested Skill")).
				Style(style.FontSize(11), style.FontWeight(600), style.TextColor(lk.Accent.Primary))
			ui.Spacer()
			if snap.draft.IsUpdate {
				s.consolePill(s.tr("更新", "Update"), lk.Accent.Container, lk.Accent.OnContainer)
			} else {
				s.consolePill(s.tr("新建", "New"), lk.TonalBg, lk.TonalFg)
			}
		})

		ui.Column().Style(style.Width(style.Fill), style.Gap(3)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
				ui.Text(snap.draft.Name).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(snap.draft.SkillID).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
			})
			ui.Text(snap.draft.Description).Style(
				style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink2),
			)
		})

		if snap.previewOpen {
			ui.Column().Key(cardKey+"-preview-box").Style(
				style.Width(style.Fill), style.Padding(8, 10), style.Radius(8),
				style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(lk.Divider),
			).Children(func() {
				ui.Text(strings.TrimSpace(snap.draft.Content)).Style(
					style.Font(mono), style.FontSize(11), style.LineHeight(1.45), style.TextColor(theme.Ink2),
				)
			})
		}

		if snap.saveErr != "" {
			ui.Text(snap.saveErr).Key(cardKey+"-err").Style(style.FontSize(11.5), style.TextColor(theme.ErrFg))
		}

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			saveLbl := s.tr("创建 Skill", "Create Skill")
			if snap.draft.IsUpdate {
				saveLbl = s.tr("更新 Skill", "Update Skill")
			}
			s.consolePrimaryBtn(cardKey+"-save", saveLbl, func() {
				skStore := s.ensureSkillStore()
				if skStore == nil {
					ext.mu.Lock()
					if cur := ext.cards[key]; cur != nil {
						cur.saveErr = s.tr("技能目录未配置，无法保存", "Skill store unavailable")
					}
					ext.mu.Unlock()
					s.invalidate()
					return
				}
				saved, err := skStore.Save(snap.draft.SkillID, snap.draft.Content)
				ext.mu.Lock()
				if cur := ext.cards[key]; cur != nil {
					cur.interacted = true
					if err != nil {
						cur.saveErr = err.Error()
					} else {
						cur.saveErr = ""
						cur.stage = "saved"
						cur.draft.SkillID = saved.ID
						cur.draft.Name = saved.Name
						ext.consecutiveDismissals = 0
						ext.backoffSkipsRemaining = 0
					}
				}
				ext.mu.Unlock()
				if err == nil {
					s.reloadAgentAsync("skill-extracted")
				}
				s.invalidate()
			})

			previewLbl := s.tr("预览 SKILL.md", "Preview SKILL.md")
			if snap.previewOpen {
				previewLbl = s.tr("收起", "Collapse")
			}
			s.consoleQuietBtn(cardKey+"-preview", previewLbl, func() {
				ext.mu.Lock()
				if cur := ext.cards[key]; cur != nil {
					cur.interacted = true
					cur.previewOpen = !cur.previewOpen
				}
				ext.mu.Unlock()
				s.invalidate()
			})

			s.consoleQuietBtn(cardKey+"-dismiss", s.tr("忽略", "Dismiss"), func() {
				ext.mu.Lock()
				if cur := ext.cards[key]; cur != nil {
					cur.interacted = true
					cur.stage = "dismissed"
				}
				if sess := ext.sessions[sid]; sess != nil {
					sess.dismissed = true
				} else {
					ext.sessions[sid] = &skillSuggestionSession{dismissed: true}
				}
				ext.consecutiveDismissals++
				if ext.consecutiveDismissals >= 2 {
					shift := min(ext.consecutiveDismissals-1, 4)
					ext.backoffSkipsRemaining = 1 << shift
				}
				ext.mu.Unlock()
				s.invalidate()
			})
		})
	})
}
