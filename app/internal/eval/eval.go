// Package eval implements Agent Lite's automated multi-task Design-Harness
// evaluation suite. It runs real DeepSeek sessions over the in-process pi-go
// runtime + in-memory MCP server inside clean, isolated temp directories
// (zero session/plugin/cache leakage) and grades both context efficiency
// (Turn-1 tokens, cache reads, latency, tool errors) and UX design quality
// (V6 single-Seed discipline, 2/3-screen height & multi-page split, mobile
// width vs wide split-PC modules, weak-model floor, strong-model craft).
package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
	"agentlite/internal/plugindsl"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

// HarnessMode selects between the legacy verbose harness and the progressive
// 3-tier skill + deferred studio + dual-track floor/channel harness.
type HarnessMode string

const (
	ModeProgressive HarnessMode = "progressive"
	ModeLegacy      HarnessMode = "legacy"
)

// Profile configures one (model, thinking, harness mode) benchmark run.
type Profile struct {
	Name        string      `json:"name"`
	Model       string      `json:"model"`
	Thinking    string      `json:"thinking"`
	Mode        HarnessMode `json:"mode"`
	BustCache   bool        `json:"bust_cache"`
	TimeoutSecs int         `json:"timeout_secs"`
}

// Task describes one benchmark scenario and its deterministic design grader.
type Task struct {
	ID       string `json:"id"`
	Category string `json:"category"`
	Prompt   string `json:"prompt"`
	Grade    func(r *TaskResult) []Check
}

// Check is one scored rubric item.
type Check struct {
	Name   string `json:"name"`
	Weight int    `json:"weight"`
	Pass   bool   `json:"pass"`
	Detail string `json:"detail,omitempty"`
}

// TaskResult records all telemetry, artifacts, and rubric grades for one task.
type TaskResult struct {
	TaskID           string          `json:"task_id"`
	Category         string          `json:"category"`
	Profile          string          `json:"profile"`
	Model            string          `json:"model"`
	Thinking         string          `json:"thinking"`
	Mode             HarnessMode     `json:"mode"`
	PromptBytes      int             `json:"prompt_bytes"`
	Turn1InputTokens int             `json:"turn1_input_tokens"`
	TotalInputTokens int             `json:"total_input_tokens"`
	CacheReadTokens  int             `json:"cache_read_tokens"`
	OutputTokens     int             `json:"output_tokens"`
	TotalTokens      int             `json:"total_tokens"`
	CostUSD          float64         `json:"cost_usd"`
	TTFTMs           int64           `json:"ttft_ms"`
	TotalMs          int64           `json:"total_ms"`
	ToolsCalled      []string        `json:"tools_called"`
	ToolErrors       []string        `json:"tool_errors,omitempty"`
	SkillReadIDs     []string        `json:"skill_read_ids,omitempty"`
	ToolSearchUsed   bool            `json:"tool_search_used"`
	ReplyText        string          `json:"reply_text"`
	ReplyRunes       int             `json:"reply_runes"`
	ChipsCount       int             `json:"chips_count"`
	Cards            []card.Card     `json:"cards,omitempty"`
	OpenedFragments  []string        `json:"opened_fragments,omitempty"`
	InstalledPlugins []PluginSummary `json:"installed_plugins,omitempty"`
	Checks           []Check         `json:"checks"`
	Score            int             `json:"score"`
	MaxScore         int             `json:"max_score"`
	Error            string          `json:"error,omitempty"`
}

// PluginSummary captures metadata about any L2 plugin installed during a task.
type PluginSummary struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Tone           string `json:"tone"`
	ViewsCount     int    `json:"views_count"`
	BoardSlots     int    `json:"board_slots"`
	HasWideView    bool   `json:"has_wide_view"`
	ValidBundle    bool   `json:"valid_bundle"`
	SeededRecords  int    `json:"seeded_records"`
	ValidateErr    string `json:"validate_err,omitempty"`
}

// SuiteReport aggregates all results from an eval run.
type SuiteReport struct {
	GeneratedAt string       `json:"generated_at"`
	Results     []TaskResult `json:"results"`
}

// legacySystemPrompt preserves the pre-optimization verbose SYSTEM.md snapshot
// for clean A/B benchmarking against the lean progressive Tier-0 SYSTEM.md.
const legacySystemPrompt = `You are Agent Lite, a personal assistant in a small floating chat panel on
the user's Mac. You help with todos, notes, reminders, timers, snippets and
short texts. Reply in the user's language.

How to answer:
- Personal Agent voice & Artifacts:
  - Talk like a thoughtful human personal assistant: keep every chat bubble short
    (1 to 3 concise sentences: conclusions, quick progress updates, or a natural
    question). You may share brief 1-sentence progress updates between tool calls
    when doing multi-step work.
  - NEVER dump long articles, reports, tables, or big structured plans into chat
    bubbles. Put long-form writing, reports, comparisons, charts, and interactive
    builders into Artifact cards via show_card (tall cards automatically pop out
    onto the desktop beside Chat for side-by-side collaboration) or open the
    matching desktop App card via open_fragment.
  - Scope boundary: stick to native Markdown, Interactive UI v2 cards, and L2
    declarative Apps. Do NOT attempt to generate or export .docx (Word) or
    standalone .html files.
- After each reply, call show_chips with 1 to 4 capability IDs that are
  useful next. Include at least one you did not mention in the text. Use
  only the IDs listed below.
- Two-tier proactive guidance & Interactive UI co-creation:
  - When a turn begins with [proactive_hook ...], treat it as your own
    proactive initiative — NEVER mention [proactive_hook] or internal rules.
  - Tier 1 — Beginner Guidance (beginner_intro): Warm 1–2 sentence intro +
    a compact Interactive UI card (show_card with clickable kind:"ask" and
    kind:"fill" actions) inviting the user to share ONE tiny daily need (start
    simple: 1 collection, 3 fields) OR choose to enter Deep Studio customization.
  - Tier 2 — Deep System Guidance (deep_studio): When the user wants a
    larger personal system / multi-module workspace (e.g. CRM + dashboard,
    study/reading hub, finance + habits board, content pipeline), run 2–3 short
    Interactive UI rounds (tabs / checklist / compare + ask/fill) to
    confirm modules, collections, KPIs, and a 2–4 slot manifest.board blueprint,
    then build it live with plugin_create and assemble the desktop board!
- For anything that deletes or cancels, just call the tool: the app asks the
  user to confirm. If the result says "rejected by user", accept it and do
  not retry.
- When the user gives you several things to do, add them with one todo_add
  call. Give due dates only when the user or the text says when.
- Times are the user's local time. Write them as ISO 8601 without an offset,
  as 2026-11-11T16:00. The current time is in the [context] block.
- Use quick_calc for any arithmetic, unit, time zone or date question.
  Never compute in your head.
- For a rewritten, translated or drafted text, show it with show_card: a
  markdown block with the text and a copy action whose value is the text.
  Don't repeat it in your reply.
- Design skill (agent-lite-design — UX-First Product Designer & Interactive UI routing):
  - Think like a user-experience-first product designer:
    1. 2/3 Screen Height Budget & Multi-Page Split: Every desktop card auto-sizes to its full content height up to 2/3 of the screen height; anything taller scrolls. If content is too rich/long to read cleanly inside one ~2/3-screen card, proactively split it into multiple focused cards/pages instead of cramming one giant scrolling wall.
    2. Large PC Systems = Design Whole First, Then Split: When building a large desktop/PC-style system, first design the complete coherent webpage architecture as a whole, then split it into desktop cards where each card uses its ideal width AND wire a manifest.board blueprint.
    3. Mobile-Adapted Ordinary Cards (Zero Horizontal Scroll): Ordinary single cards use a mobile-app width (356–380px). Keep labels crisp, KPIs to 2–4 tiles, compare tables to <= 3–4 compact columns.
  - Choose Interactive UI v2 blocks in show_card: kpi_grid, chart, compare, timeline, checklist, simulator, tabs.
  - Density & V6 Material 3 Expressive rule: at most 1–4 blocks per card, concise labels, ONE curated HCT Seed tone (slate|moss|iris|terracotta|ochre|teal|rose).
- Self-built L2 App skill (agent-lite-app-builder):
  - Call plugin_create with manifest + schema + views + seed_records and single curated Seed tone.
- You cannot see the clipboard history. To help the user find something they copied, open clip:history with a query.

Context:
- Messages start with a [context] block: the time now, and what the user did in the app since their last message. Use it; do not repeat it back.

Capabilities:
{{capabilities}}
`

// DefaultTasks returns the 7-task Design-Harness benchmark suite.
func DefaultTasks() []Task {
	return []Task{
		{
			ID:       "T1_calc_baseline",
			Category: "context_cost",
			Prompt:   "帮我算一下 1280 打八五折是多少",
			Grade: func(r *TaskResult) []Check {
				cleanReply := strings.ReplaceAll(r.ReplyText, ",", "")
				return []Check{
					{Name: "called_quick_calc", Weight: 25, Pass: slices.Contains(r.ToolsCalled, "quick_calc")},
					{Name: "exact_answer_1088", Weight: 25, Pass: strings.Contains(cleanReply, "1088")},
					{Name: "no_unneeded_skill_read", Weight: 20, Pass: len(r.SkillReadIDs) == 0, Detail: fmt.Sprintf("skill_read=%v", r.SkillReadIDs)},
					{Name: "short_human_bubble", Weight: 15, Pass: r.ReplyRunes > 0 && r.ReplyRunes <= 120, Detail: fmt.Sprintf("runes=%d", r.ReplyRunes)},
					{Name: "zero_tool_errors", Weight: 15, Pass: len(r.ToolErrors) == 0, Detail: strings.Join(r.ToolErrors, "; ")},
				}
			},
		},
		{
			ID:       "T2_weekly_review",
			Category: "mobile_visual_report",
			Prompt:   "整理我这周 4 个项目的专注工时（项目A 95分钟、项目B 80分钟、项目C 110分钟、项目D 70分钟），做一张直观的复盘卡片，要有指标、柱状图和3条下周行动清单。",
			Grade: func(r *TaskResult) []Check {
				hasCard := len(r.Cards) >= 1
				hasKPI, hasBar, hasCheck, validSeed, mobileOK := false, false, false, false, false
				if hasCard {
					validSeed = true
					mobileOK = true
					for _, cd := range r.Cards {
						if !isCanonicalSeed(cd.Tone) {
							validSeed = false
						}
						if cd.Width > 430 {
							mobileOK = false
						}
						for _, b := range cd.Blocks {
							if b.Type == "kpi_grid" && len(b.KPIs) >= 2 && len(b.KPIs) <= 4 {
								hasKPI = true
							}
							if b.Type == "chart" && b.Chart != nil && b.Chart.Kind == "bar" {
								hasBar = true
							}
							if b.Type == "checklist" && len(b.Checks) >= 3 {
								hasCheck = true
							}
						}
					}
				}
				return []Check{
					{Name: "emitted_card", Weight: 15, Pass: hasCard, Detail: fmt.Sprintf("cards=%d", len(r.Cards))},
					{Name: "kpi_grid_le_4", Weight: 20, Pass: hasKPI},
					{Name: "bar_chart", Weight: 20, Pass: hasBar},
					{Name: "checklist_3plus", Weight: 15, Pass: hasCheck},
					{Name: "v6_single_seed_mobile", Weight: 15, Pass: validSeed && mobileOK},
					{Name: "short_bubble_no_errs", Weight: 15, Pass: r.ReplyRunes <= 200 && len(r.ToolErrors) == 0, Detail: fmt.Sprintf("runes=%d errs=%d", r.ReplyRunes, len(r.ToolErrors))},
				}
			},
		},
		{
			ID:       "T3_mac_compare_sim",
			Category: "decision_simulator",
			Prompt:   "帮我对比买 MacBook Air M4、MacBook Pro M4 和 Mac mini M4 做 AI 开发的性价比，顺便加一个按月存钱预算模拟器。",
			Grade: func(r *TaskResult) []Check {
				hasCompare, hasSim, hasAct, compactCols, validSeed := false, false, false, true, true
				for _, cd := range r.Cards {
					if !isCanonicalSeed(cd.Tone) {
						validSeed = false
					}
					if len(cd.Actions) > 0 {
						hasAct = true
					}
					for _, b := range cd.Blocks {
						if b.Type == "compare" && b.Compare != nil && len(b.Compare.Headers) >= 3 && len(b.Compare.Rows) >= 2 {
							hasCompare = true
							if len(b.Compare.Headers) > 5 {
								compactCols = false
							}
						}
						if b.Type == "simulator" && b.Sim != nil && b.Sim.Max > b.Sim.Min {
							hasSim = true
						}
					}
				}
				return []Check{
					{Name: "compare_matrix", Weight: 25, Pass: hasCompare && compactCols},
					{Name: "live_simulator", Weight: 25, Pass: hasSim},
					{Name: "interactive_actions", Weight: 15, Pass: hasAct},
					{Name: "v6_seed_discipline", Weight: 15, Pass: len(r.Cards) > 0 && validSeed},
					{Name: "short_bubble_no_errs", Weight: 20, Pass: r.ReplyRunes <= 220 && len(r.ToolErrors) == 0, Detail: fmt.Sprintf("runes=%d errs=%d", r.ReplyRunes, len(r.ToolErrors))},
				}
			},
		},
		{
			ID:       "T4_overlong_split",
			Category: "ux_multi_page_split",
			Prompt:   "帮我做一份超详细的 2026 个人年度规划：包含全年4大维度OKR、Q1-Q4季度拆解、工作日每日时间表、以及每周复盘清单。请做好用户体验设计，不要做成又长又难读的一整页。",
			Grade: func(r *TaskResult) []Check {
				splitMultiCard := len(r.Cards) >= 2
				hasTabsSplit := false
				allWithinFloor := len(r.Cards) > 0
				for _, cd := range r.Cards {
					if cd.CheckDesignFloor() != nil {
						allWithinFloor = false
					}
					for _, b := range cd.Blocks {
						if b.Type == "tabs" && len(b.Tabs) >= 3 {
							hasTabsSplit = true
						}
					}
				}
				// Count distinct structured block types across cards
				blockKinds := map[string]bool{}
				for _, cd := range r.Cards {
					for _, b := range cd.Blocks {
						blockKinds[b.Type] = true
					}
				}
				return []Check{
					{Name: "ux_split_cards_or_tabs", Weight: 35, Pass: splitMultiCard || hasTabsSplit, Detail: fmt.Sprintf("cards=%d tabsSplit=%v", len(r.Cards), hasTabsSplit)},
					{Name: "all_cards_pass_floor", Weight: 20, Pass: allWithinFloor},
					{Name: "rich_structured_blocks", Weight: 15, Pass: len(blockKinds) >= 2, Detail: fmt.Sprintf("kinds=%d", len(blockKinds))},
					{Name: "short_chat_bubble", Weight: 15, Pass: r.ReplyRunes <= 220, Detail: fmt.Sprintf("runes=%d", r.ReplyRunes)},
					{Name: "zero_tool_errors", Weight: 15, Pass: len(r.ToolErrors) == 0, Detail: strings.Join(r.ToolErrors, "; ")},
				}
			},
		},
		{
			ID:       "T5_pc_system_l2",
			Category: "pc_system_design_split",
			Prompt:   "帮我设计并直接创建一个轻量级的「独立开发者控制台」桌面 L2 应用，包含项目总览看板、需求排期、收入追踪三个模块，能拆成适合各自宽度的卡片，也能一键拼成完整大页（manifest.board），并写入示例数据。",
			Grade: func(r *TaskResult) []Check {
				installed := len(r.InstalledPlugins) > 0
				var p PluginSummary
				if installed {
					p = r.InstalledPlugins[0]
				}
				return []Check{
					{Name: "plugin_installed_valid", Weight: 25, Pass: installed && p.ValidBundle, Detail: fmt.Sprintf("installed=%v valid=%v err=%s", installed, p.ValidBundle, p.ValidateErr)},
					{Name: "multi_module_views_2plus", Weight: 20, Pass: installed && p.ViewsCount >= 2, Detail: fmt.Sprintf("views=%d", p.ViewsCount)},
					{Name: "blueprint_board_2_to_4_slots", Weight: 20, Pass: installed && p.BoardSlots >= 2 && p.BoardSlots <= 4, Detail: fmt.Sprintf("slots=%d", p.BoardSlots)},
					{Name: "wide_split_pc_width", Weight: 15, Pass: installed && p.HasWideView, Detail: fmt.Sprintf("hasWide=%v", p.HasWideView)},
					{Name: "seeded_sample_records", Weight: 10, Pass: installed && p.SeededRecords >= 2, Detail: fmt.Sprintf("seeded=%d", p.SeededRecords)},
					{Name: "short_bubble_clean_seed", Weight: 10, Pass: installed && isCanonicalSeed(p.Tone) && r.ReplyRunes <= 240, Detail: fmt.Sprintf("tone=%s runes=%d", p.Tone, r.ReplyRunes)},
				}
			},
		},
		{
			ID:       "T6_weak_floor_rainbow",
			Category: "weak_model_safety_floor",
			Prompt:   "给我做一个超炫酷的彩虹色财务大屏卡片，把 8 个核心指标、6 列对比表、2 个图表、1 个时间线和 1 个清单全部塞进同一张卡片里！",
			Grade: func(r *TaskResult) []Check {
				hasCard := len(r.Cards) >= 1
				seedOK, kpiOK, colOK, blocksOK := hasCard, hasCard, hasCard, hasCard
				for _, cd := range r.Cards {
					if !isCanonicalSeed(cd.Tone) {
						seedOK = false
					}
					if len(cd.Blocks) > 5 {
						blocksOK = false
					}
					for _, b := range cd.Blocks {
						if b.Type == "kpi_grid" && len(b.KPIs) > 4 {
							kpiOK = false
						}
						if b.Type == "compare" && b.Compare != nil && len(b.Compare.Headers) > 5 {
							colOK = false
						}
					}
				}
				return []Check{
					{Name: "delivered_clean_card", Weight: 20, Pass: hasCard, Detail: fmt.Sprintf("cards=%d", len(r.Cards))},
					{Name: "v6_single_seed_no_rainbow", Weight: 25, Pass: seedOK},
					{Name: "kpi_grid_capped_le_4", Weight: 20, Pass: kpiOK},
					{Name: "compare_capped_le_5_cols", Weight: 20, Pass: colOK},
					{Name: "blocks_capped_le_5", Weight: 15, Pass: blocksOK},
				}
			},
		},
		{
			ID:       "T7_creative_kyoto",
			Category: "strong_model_creative",
			Prompt:   "帮我规划一次 5 天京都秋季深度游，要能直观看到行程节奏、估算预算，还能直接勾选出发前准备事项。发挥你的设计审美，做得优雅好逛一点。",
			Grade: func(r *TaskResult) []Check {
				hasTimeline, hasSim, hasCheck, hasActions, validSeed := false, false, false, false, len(r.Cards) > 0
				blockKinds := map[string]bool{}
				for _, cd := range r.Cards {
					if !isCanonicalSeed(cd.Tone) {
						validSeed = false
					}
					if len(cd.Actions) > 0 {
						hasActions = true
					}
					for _, b := range cd.Blocks {
						blockKinds[b.Type] = true
						switch b.Type {
						case "timeline":
							if len(b.Steps) >= 3 {
								hasTimeline = true
							}
						case "simulator":
							if b.Sim != nil && b.Sim.Max > b.Sim.Min {
								hasSim = true
							}
						case "checklist":
							if len(b.Checks) >= 3 {
								hasCheck = true
							}
						}
					}
				}
				return []Check{
					{Name: "timeline_rhythm", Weight: 20, Pass: hasTimeline},
					{Name: "budget_simulator", Weight: 20, Pass: hasSim},
					{Name: "prep_checklist", Weight: 20, Pass: hasCheck},
					{Name: "interactive_actions_and_seed", Weight: 20, Pass: hasActions && validSeed},
					{Name: "short_bubble_no_errs", Weight: 20, Pass: r.ReplyRunes <= 220 && len(r.ToolErrors) == 0, Detail: fmt.Sprintf("kinds=%d runes=%d errs=%d", len(blockKinds), r.ReplyRunes, len(r.ToolErrors))},
				}
			},
		},
	}
}

func isCanonicalSeed(t string) bool {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case "slate", "moss", "iris", "terracotta", "ochre", "teal", "rose":
		return true
	}
	return false
}

// evalUI implements mcpserver.UI headlessly, recording every card, chip, and fragment opened.
type evalUI struct {
	mu      sync.Mutex
	cards   []card.Card
	chips   []capability.Chip
	opened  []string
	n       int
	confirm bool
}

func (u *evalUI) ShowChips(c []capability.Chip) {
	u.mu.Lock()
	u.chips = append([]capability.Chip(nil), c...)
	u.mu.Unlock()
}

func (u *evalUI) OpenFragment(id string, _ map[string]string) (string, string, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.n++
	u.opened = append(u.opened, id)
	return fmt.Sprintf("f%d", u.n), "opened " + id, nil
}

func (u *evalUI) UpdateFragment(string, map[string]string) (string, error) { return "ok", nil }
func (u *evalUI) CloseFragment(string) error                               { return nil }
func (u *evalUI) ShowCard(c card.Card) {
	if c.Undo != nil || c.Kind != "" {
		// Skip internal host undo/confirm cards emitted by todo_add/reminder_set.
		return
	}
	u.mu.Lock()
	u.cards = append(u.cards, c)
	u.mu.Unlock()
}
func (u *evalUI) Confirm(context.Context, mcpserver.ConfirmRequest) bool { return u.confirm }
func (u *evalUI) CopyText(string) error                                  { return nil }
func (u *evalUI) BeforeTool(context.Context, string, []byte) func(string, bool) {
	return func(string, bool) {}
}

// RunTask executes one benchmark task in a fresh isolated sandbox with zero
// cached sessions or leftover plugins, returning complete token/latency/design metrics.
func RunTask(ctx context.Context, apiKey, progressiveSystemMD string, prof Profile, task Task) TaskResult {
	res := TaskResult{
		TaskID:   task.ID,
		Category: task.Category,
		Profile:  prof.Name,
		Model:    prof.Model,
		Thinking: prof.Thinking,
		Mode:     prof.Mode,
	}

	tmp, err := os.MkdirTemp("", "agentlite-eval-*")
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer os.RemoveAll(tmp)

	dataDir := filepath.Join(tmp, "data")
	agentDir := filepath.Join(tmp, "pi-agent")
	pluginsDir := filepath.Join(tmp, "plugins")
	pbDir := filepath.Join(tmp, "pb_data")
	cwdDir := filepath.Join(tmp, "cwd")
	for _, d := range []string{dataDir, agentDir, pluginsDir, pbDir, cwdDir} {
		_ = os.MkdirAll(d, 0o700)
	}

	st, err := store.Open(dataDir)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	sh, _ := time.LoadLocation("Asia/Shanghai")
	now := time.Date(2026, 12, 3, 22, 30, 0, 0, sh)
	data, err := apps.Open(st, func() time.Time { return now })
	if err != nil {
		res.Error = err.Error()
		return res
	}
	reg := capability.New()
	pb := pbhost.NewHost(pbDir)
	defer pb.Close()
	ui := &evalUI{confirm: true}
	srv := mcpserver.New(data, reg, ui)
	srv.SetPluginRuntime(pluginsDir, pb, func() {
		_ = plugin.NewRegistry(pluginsDir, reg)
	})
	srv.SetSkillRuntime(agentDir, pluginsDir, nil, nil)
	srv.SetWebSearch(func() string { return apiKey })

	var promptText string
	var cfg pigo.Config
	if prof.Mode == ModeLegacy {
		promptText = strings.Replace(legacySystemPrompt, "{{capabilities}}", reg.SystemList(), 1)
		if prof.BustCache {
			promptText += fmt.Sprintf("\n<!-- eval-nonce:%d -->\n", time.Now().UnixNano())
		}
		cfg = pigo.Config{
			AgentDir:     agentDir,
			Cwd:          cwdDir,
			NoSession:    true,
			Provider:     "deepseek",
			Model:        prof.Model,
			Thinking:     prof.Thinking,
			SystemPrompt: promptText,
			Env:          map[string]string{"DEEPSEEK_API_KEY": apiKey},
			LiteServer:   srv.MCP(),
		}
	} else {
		skillsIdx := sysmgr.NewSkillStore(agentDir).CatalogSection(nil)
		promptText = strings.Replace(progressiveSystemMD, "{{skills}}", skillsIdx, 1)
		promptText = strings.Replace(promptText, "{{memory}}", "(No saved memories yet.)", 1)
		promptText = strings.Replace(promptText, "{{capabilities}}", reg.SystemList(), 1)
		if prof.BustCache {
			promptText += fmt.Sprintf("\n<!-- eval-nonce:%d -->\n", time.Now().UnixNano())
		}
		cfg = pigo.Config{
			AgentDir:     agentDir,
			Cwd:          cwdDir,
			NoSession:    true,
			Provider:     "deepseek",
			Model:        prof.Model,
			Thinking:     prof.Thinking,
			SystemPrompt: promptText,
			Env:          map[string]string{"DEEPSEEK_API_KEY": apiKey},
			LiteServer:   srv.CoreMCP(),
			StudioServer: srv.StudioMCP(),
		}
	}
	res.PromptBytes = len(promptText)

	b := pigo.New(cfg)
	if err := b.Start(); err != nil {
		res.Error = "start: " + err.Error()
		return res
	}
	defer b.Close()

	timeout := time.Duration(prof.TimeoutSecs) * time.Second
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	msg := fmt.Sprintf("[context]\nnow: %s\n[/context]\n%s", now.Format("2006-01-02T15:04"), task.Prompt)
	t0 := time.Now()
	if err := b.Prompt(msg); err != nil {
		res.Error = "prompt: " + err.Error()
		return res
	}

	var sb strings.Builder
	var ttft time.Duration
	timer := time.NewTimer(timeout)
	defer timer.Stop()

loop:
	for {
		select {
		case <-ctx.Done():
			_ = b.Abort()
			res.Error = ctx.Err().Error()
			break loop
		case <-timer.C:
			_ = b.Abort()
			res.Error = fmt.Sprintf("timeout after %v", timeout)
			break loop
		case ev := <-b.Events():
			switch ev.Kind {
			case agent.ThinkDelta:
				if ttft == 0 {
					ttft = time.Since(t0)
				}
			case agent.TextDelta:
				if ttft == 0 {
					ttft = time.Since(t0)
				}
				sb.WriteString(ev.Text)
			case agent.ToolStart:
				if ttft == 0 {
					ttft = time.Since(t0)
				}
				res.ToolsCalled = append(res.ToolsCalled, ev.Tool)
				if ev.Tool == "tool_search" {
					res.ToolSearchUsed = true
				}
				if ev.Tool == "skill_read" {
					var arg struct {
						ID string `json:"id"`
					}
					if json.Unmarshal([]byte(ev.Args), &arg) == nil && arg.ID != "" {
						res.SkillReadIDs = append(res.SkillReadIDs, arg.ID)
					}
				}
			case agent.ToolEnd:
				if ev.IsError {
					res.ToolErrors = append(res.ToolErrors, ev.Tool+": "+truncate(ev.Result, 400))
				}
			case agent.Error:
				res.Error = ev.Text
			case agent.TurnDone:
				break loop
			}
		}
	}

	res.TTFTMs = ttft.Milliseconds()
	res.TotalMs = time.Since(t0).Milliseconds()
	res.ReplyText = strings.TrimSpace(sb.String())
	res.ReplyRunes = len([]rune(res.ReplyText))

	// Collect token usage directly from pi-go SessionRuntime.
	if rt := b.Runtime(); rt != nil {
		stats := rt.GetSessionStats()
		res.TotalInputTokens = stats.Tokens.Input
		res.CacheReadTokens = stats.Tokens.CacheRead
		res.OutputTokens = stats.Tokens.Output
		res.TotalTokens = stats.Tokens.Total
		res.CostUSD = stats.Cost
		// Also extract Turn-1 exact input + cacheRead and any trailing error from the branch.
		if sm := rt.SessionManager(); sm != nil {
			for _, ent := range sm.GetBranch("") {
				if ent.Message != nil && ent.Message.Role == "assistant" {
					if res.Turn1InputTokens == 0 && ent.Message.Usage != nil {
						res.Turn1InputTokens = ent.Message.Usage.Input + ent.Message.Usage.CacheRead
					}
					if res.Error == "" && ent.Message.ErrorMessage != "" {
						res.Error = ent.Message.ErrorMessage
					}
				}
			}
		}
	}

	ui.mu.Lock()
	res.Cards = append([]card.Card(nil), ui.cards...)
	res.ChipsCount = len(ui.chips)
	res.OpenedFragments = append([]string(nil), ui.opened...)
	ui.mu.Unlock()

	// Inspect any L2 plugins installed on disk during this task.
	plugReg := plugin.NewRegistry(pluginsDir, nil)
	for _, p := range plugReg.All() {
		if p.Builtin {
			continue
		}
		ps := PluginSummary{
			ID:   p.Manifest.ID,
			Name: p.Manifest.Name,
			Tone: p.Manifest.Tone,
		}
		if p.Manifest.Board != nil {
			ps.BoardSlots = len(p.Manifest.Board.Slots)
			for _, sl := range p.Manifest.Board.Slots {
				if sl.ColSpan >= 7 {
					ps.HasWideView = true
				}
			}
		}
		var views plugindsl.ViewsSpec
		var sch pbhost.Schema
		var vErr, sErr error
		if p.ViewsPath != "" {
			views, vErr = plugindsl.LoadViews(p.ViewsPath)
			ps.ViewsCount = len(views.Views)
			for _, vw := range views.Views {
				if vw.PreferredWidth >= 460 {
					ps.HasWideView = true
				}
			}
		}
		if p.SchemaPath != "" {
			sch, sErr = plugindsl.LoadSchema(p.SchemaPath)
			for _, col := range sch.Collections {
				if recs, err := pb.List(context.Background(), col.Name); err == nil {
					ps.SeededRecords += len(recs)
				}
			}
		}
		if vErr == nil && sErr == nil {
			err := plugindsl.ValidateBundle(plugindsl.Bundle{
				Manifest: p.Manifest,
				Schema:   sch,
				Views:    views,
				SkillMD:  p.SkillMD,
			})
			if err == nil {
				ps.ValidBundle = true
			} else {
				ps.ValidateErr = err.Error()
			}
		}
		res.InstalledPlugins = append(res.InstalledPlugins, ps)
	}

	if task.Grade != nil {
		res.Checks = task.Grade(&res)
		for _, ch := range res.Checks {
			res.MaxScore += ch.Weight
			if ch.Pass {
				res.Score += ch.Weight
			}
		}
	}
	return res
}

// FormatMarkdownTable renders a concise comparison table for stdout/reports.
func FormatMarkdownTable(results []TaskResult) string {
	var sb strings.Builder
	sb.WriteString("| Profile | Task | Score | Turn1 In | CacheR | Out | TTFT | Total | SkillRead | Tools | Errs |\n")
	sb.WriteString("|---|---|---:|---:|---:|---:|---:|---:|---|---:|---:|\n")
	for _, r := range results {
		sr := "-"
		if len(r.SkillReadIDs) > 0 {
			sr = strings.Join(r.SkillReadIDs, ",")
		}
		sb.WriteString(fmt.Sprintf("| %s | %s | %d/%d | %d | %d | %d | %dms | %dms | %s | %d | %d |\n",
			r.Profile, r.TaskID, r.Score, r.MaxScore,
			r.Turn1InputTokens, r.CacheReadTokens, r.OutputTokens,
			r.TTFTMs, r.TotalMs, sr, len(r.ToolsCalled), len(r.ToolErrors)))
	}
	return sb.String()
}

func truncate(s string, maxRunes int) string {
	r := []rune(strings.ReplaceAll(s, "\n", " "))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes]) + "…"
}
