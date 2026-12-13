package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/card"
	"agentlite/internal/theme"
)

func renderConsoleCardHarness(s *Shell, msgs ...*message) func() {
	return func() {
		ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.Surface)).Children(func() {
					ui.Column().Style(
						style.MaxWidth(760), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
						style.Padding(16, 20), style.Gap(14),
					).Children(func() {
						for _, m := range msgs {
							s.consoleRenderCardMessage(m)
						}
					})
				})
			})
		})
	}
}

func TestConsoleCardMultiTabCapabilityManualAndCollapse(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangZH)
	e.s.ShowConsole("test")

	cd := &card.Card{
		Title: "我的完整能力说明书",
		Tone:  "slate",
		Blocks: []card.Block{
			{
				Type: "tabs",
				Tabs: []card.TabPane{
					{
						Label: "日常",
						Text:  "处理每日待办、提醒、日程与信息整理。",
						Items: []card.Item{
							{Title: "智能待办与提醒", Meta: "自然语言建单，自动按优先级排序"},
						},
					},
					{
						Label: "动手",
						Text:  "直接操作本地文件、运行命令、编写并测试代码。",
						Items: []card.Item{
							{Title: "终端与脚本执行", Meta: "自动跑单测与构建校验"},
						},
						Pairs: [][2]string{
							{"工作区模式", "支持隔离工作台与 Diff 审阅"},
						},
					},
					{
						Label: "桌面",
						Text:  "理解当前窗口上下文并配合浮窗轻卡片工作。",
					},
					{
						Label: "联网与后台",
						Text:  "网页检索、定时巡检与后台任务归档。",
					},
					{
						Label: "协作与扩展",
						Text:  "项目空间、团队规则、技能插件与 A2A 协同。",
					},
					{
						Label: "底线",
						Text:  "高风险动作必须经你二次确认，绝不读取剪贴板历史。",
						Pairs: [][2]string{
							{"隐私红线", "API Key 仅存于系统钥匙串"},
						},
					},
				},
			},
		},
	}
	msg := &message{id: 101, role: roleCard, card: cd, done: true}

	tt := ui.NewTester(renderConsoleCardHarness(e.s, msg), 820, 760)
	settle(tt)

	// 1. Default EXPANDED: title, 6-tab pill, all 6 tab labels, and Tab #1 body visible immediately.
	joined := strings.Join(tt.Texts(), " | ")
	for _, want := range []string{
		"我的完整能力说明书", "6 个分页",
		"日常", "动手", "桌面", "联网与后台", "协作与扩展", "底线",
		"处理每日待办、提醒、日程与信息整理。", "智能待办与提醒", "收起",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("initial expanded multi-tab card missing %q; texts=%s", want, joined)
		}
	}
	if strings.Contains(joined, "自动跑单测与构建校验") || strings.Contains(joined, "API Key 仅存于系统钥匙串") {
		t.Fatalf("inactive tab contents should not render while tab #1 is active")
	}
	// Never auto-pop a floating window while rendering inline in Console.
	if len(e.s.frags.open) != 0 {
		t.Fatalf("expected 0 floating fragments opened automatically, got %d", len(e.s.frags.open))
	}

	// 2. Click Tab #2 ("动手") -> switches cleanly inline and shows Tab #2's exact blocks.
	if err := tt.Click("动手"); err != nil {
		t.Fatalf("click tab #2 (动手): %v", err)
	}
	settle(tt)
	tab2Txt := strings.Join(tt.Texts(), " | ")
	for _, want := range []string{"直接操作本地文件、运行命令、编写并测试代码。", "终端与脚本执行", "自动跑单测与构建校验", "支持隔离工作台与 Diff 审阅"} {
		if !strings.Contains(tab2Txt, want) {
			t.Fatalf("tab #2 missing %q; texts=%s", want, tab2Txt)
		}
	}
	if got := cd.EnsureState().Tabs[0]; got != 1 {
		t.Fatalf("persisted active tab index = %d, want 1", got)
	}

	// 3. Click Tab #6 ("底线") -> renders Tab #6's exact blocks.
	if err := tt.Click("底线"); err != nil {
		t.Fatalf("click tab #6 (底线): %v", err)
	}
	settle(tt)
	tab6Txt := strings.Join(tt.Texts(), " | ")
	for _, want := range []string{"高风险动作必须经你二次确认，绝不读取剪贴板历史。", "隐私红线", "API Key 仅存于系统钥匙串"} {
		if !strings.Contains(tab6Txt, want) {
			t.Fatalf("tab #6 missing %q; texts=%s", want, tab6Txt)
		}
	}
	if got := cd.EnsureState().Tabs[0]; got != 5 {
		t.Fatalf("persisted active tab index = %d, want 5", got)
	}

	// 4. Collapse toggle ("收起") hides body while preserving header & collapsed preview.
	if err := tt.Click("收起"); err != nil {
		t.Fatalf("click 收起: %v", err)
	}
	settle(tt)
	collapsedTxt := strings.Join(tt.Texts(), " | ")
	if !strings.Contains(collapsedTxt, "我的完整能力说明书") || !strings.Contains(collapsedTxt, "展开") {
		t.Fatalf("collapsed card missing title or 展开 toggle; texts=%s", collapsedTxt)
	}
	if strings.Contains(collapsedTxt, "API Key 仅存于系统钥匙串") {
		t.Fatalf("collapsed card should hide active tab body; texts=%s", collapsedTxt)
	}

	// 5. Re-expand ("展开") restores Tab #6 ("底线") with zero state loss.
	if err := tt.Click("展开"); err != nil {
		t.Fatalf("click 展开: %v", err)
	}
	settle(tt)
	reexpandedTxt := strings.Join(tt.Texts(), " | ")
	if !strings.Contains(reexpandedTxt, "API Key 仅存于系统钥匙串") || !strings.Contains(reexpandedTxt, "收起") {
		t.Fatalf("re-expanded card lost tab #6 state; texts=%s", reexpandedTxt)
	}

	// 6. Quiet header controls: "查看资源库" switches Console view; "在浮窗打开" opens pinned window sharing tab state.
	if err := tt.Click("查看资源库"); err != nil {
		t.Fatalf("click 查看资源库: %v", err)
	}
	settle(tt)
	if e.s.console.view != cViewResources {
		t.Fatalf("expected console view %q after clicking 查看资源库, got %q", cViewResources, e.s.console.view)
	}

	if err := tt.Click("在浮窗打开"); err != nil {
		t.Fatalf("click 在浮窗打开: %v", err)
	}
	settle(tt)
	if !e.s.isCardPinned(cd) {
		t.Fatalf("expected card to be pinned after clicking 在浮窗打开")
	}
}

func TestConsoleCardRichBlocksAndInteractiveControls(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangZH)

	cd := &card.Card{
		Title: "Q2 交付健康度总览",
		Tone:  "teal",
		Blocks: []card.Block{
			{Type: "markdown", Text: "本周核心交付指标稳步提升，无阻塞缺陷。"},
			{Type: "callout", Text: "发布前请确认灰度回滚预案已同步团队。"},
			{Type: "kv", Pairs: [][2]string{
				{"负责人", "林知远"},
				{"发布窗口", "周五 16:00"},
			}},
			{Type: "list", Items: []card.Item{
				{Title: "完成原生卡片内联渲染", Meta: "已完成"},
				{Title: "回归测试覆盖所有交互块", Meta: "包含表格、清单与公式模拟器"},
			}},
			{Type: "kpi_grid", KPIs: []card.KPI{
				{Label: "按期率", Value: "96.4%", Delta: "+4.2%", Tone: "ok"},
				{Label: "平均响应", Value: "140ms", Delta: "-18ms", Tone: "ok"},
			}},
			{Type: "compare", Compare: &card.CompareSpec{
				Headers:      []string{"维度", "旧版占位", "内联完整卡"},
				Rows:         [][]string{{"多分页支持", "缺失", "6 分页即时切换"}, {"交互动作", "不可点击", "原生执行"}},
				HighlightCol: 2,
			}},
			{Type: "timeline", Steps: []card.TimelineStep{
				{Time: "T-2d", Title: "完成视觉走查", Detail: "Quiet M3E 亮色规范对齐", Status: "done"},
				{Time: "Today", Title: "上线控制台内联卡片", Status: "active"},
			}},
			{Type: "checklist", Checks: []card.CheckItem{
				{Label: "核验深色模式对比度", Done: false, Meta: "必查"},
			}},
			{Type: "simulator", Sim: &card.SimSpec{
				Label: "并发用户", Unit: "人", Min: 10, Max: 100, Step: 10, Default: 20,
				OutputLabel: "预计吞吐", OutputUnit: "QPS",
				Formula: "linear", Base: 100, Factor: 5,
			}},
			{Type: "divider"},
			{Type: "chart", Chart: &card.ChartSpec{
				Kind:   "bar",
				Labels: []string{"W1", "W2", "W3"},
				Series: []card.ChartSeries{{Name: "完成数", Values: []float64{12, 18, 25}}},
				Unit:   "项",
				Height: 150,
			}},
		},
	}
	msg := &message{id: 202, role: roleCard, card: cd, done: true}

	tt := ui.NewTester(renderConsoleCardHarness(e.s, msg), 820, 1800)
	settle(tt)

	joined := strings.Join(tt.Texts(), " | ")
	for _, want := range []string{
		"Q2 交付健康度总览",
		"本周核心交付指标稳步提升，无阻塞缺陷。",
		"发布前请确认灰度回滚预案已同步团队。",
		"负责人", "林知远", "周五 16:00",
		"完成原生卡片内联渲染", "已完成", "包含表格、清单与公式模拟器",
		"96.4%", "140ms",
		"维度", "内联完整卡", "6 分页即时切换",
		"完成视觉走查", "上线控制台内联卡片",
		"核验深色模式对比度",
		"预计吞吐 200QPS",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rich card missing %q; texts=%s", want, joined)
		}
	}

	// Interactive checklist toggle updates card state cleanly.
	ckKey := card.CheckKey(7, 0)
	if cd.EnsureState().Checks[ckKey] {
		t.Fatalf("expected checklist item initially unchecked")
	}
	if err := tt.Click("核验深色模式对比度"); err != nil {
		t.Fatalf("click checklist item: %v", err)
	}
	settle(tt)
	if !cd.EnsureState().Checks[ckKey] {
		t.Fatalf("expected checklist item to become checked after click")
	}

	// Interactive simulator '+' increments 20 -> 30 (100 + 30*5 = 250QPS).
	if err := tt.Click("+"); err != nil {
		t.Fatalf("click simulator +: %v", err)
	}
	settle(tt)
	if !tt.HasText("预计吞吐 250QPS") {
		t.Fatalf("expected simulator output 预计吞吐 250QPS after +, got texts=%q", tt.Texts())
	}

	// Verify Dark skin settles cleanly with zero idle animations.
	theme.SetSkin(theme.SkinDark)
	e.s.themeSig().Set(theme.Pieces())
	settle(tt)
	if !tt.HasText("Q2 交付健康度总览") {
		t.Fatalf("dark skin render missing card title")
	}
}

func TestConsoleCardActionsAndUndo(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.setLanguage(LangZH)
	e.s.ShowConsole("test")

	undone := false
	cd := &card.Card{
		Title: "会议纪要草稿",
		Blocks: []card.Block{
			{Type: "markdown", Text: "已整理 3 条核心结论与下一步行动项。"},
		},
		Actions: []card.Action{
			{ID: "copy-summary", Label: "复制纪要", Kind: "copy", Value: "核心结论：本周五发布 v2.0"},
			{ID: "fill-draft", Label: "继续补充", Kind: "fill", Prompt: "帮我补充风险项："},
			{ID: "ask-plan", Label: "生成跟进任务", Kind: "ask", Prompt: "把以上结论拆成 3 条待办"},
		},
		Undo: func() { undone = true },
	}
	msg := &message{id: 303, role: roleCard, card: cd, done: true}

	tt := ui.NewTester(renderConsoleCardHarness(e.s, msg), 820, 640)
	settle(tt)

	// 1. Copy action
	if err := tt.Click("复制"); err != nil {
		t.Fatalf("click 复制: %v", err)
	}
	settle(tt)
	if e.s.copiedCard != cd {
		t.Fatalf("expected copiedCard to point to cd after clicking 复制")
	}
	if !tt.HasText("已复制") {
		t.Fatalf("expected 复制 button to flip to 已复制; texts=%q", tt.Texts())
	}

	// 2. Fill action prefills Console composer draft without sending a prompt.
	if err := tt.Click("继续补充"); err != nil {
		t.Fatalf("click 继续补充 (fill): %v", err)
	}
	settle(tt)
	if got := e.s.console.inputDraft; got != "帮我补充风险项：" {
		t.Fatalf("console.inputDraft = %q, want %q", got, "帮我补充风险项：")
	}
	if len(e.fake.Prompts) != 0 {
		t.Fatalf("fill action must not dispatch model prompt, got %d", len(e.fake.Prompts))
	}

	// 3. Undo action invokes cd.Undo and marks card Faded.
	if err := tt.Click("撤销"); err != nil {
		t.Fatalf("click 撤销: %v", err)
	}
	settle(tt)
	if !undone || !cd.Faded {
		t.Fatalf("expected Undo callback invoked and cd.Faded=true, got undone=%v faded=%v", undone, cd.Faded)
	}

	// 4. Ask action dispatches the prompt through Shell.send.
	if err := tt.Click("生成跟进任务"); err != nil {
		t.Fatalf("click 生成跟进任务 (ask): %v", err)
	}
	settle(tt)
	foundUserMsg := false
	for _, m := range e.s.chat.msgs {
		if m.role == roleUser && strings.Contains(m.text, "把以上结论拆成 3 条待办") {
			foundUserMsg = true
			break
		}
	}
	if !foundUserMsg {
		t.Fatalf("expected ask action to append user message with prompt")
	}

	// 5. Undo-only operational receipt renders compactly and handles Undo.
	receiptUndone := false
	receipt := &card.Card{Title: "已添加待办", Undo: func() { receiptUndone = true }}
	rMsg := &message{id: 304, role: roleCard, card: receipt, done: true}
	rt := ui.NewTester(renderConsoleCardHarness(e.s, rMsg), 820, 240)
	settle(rt)
	if !rt.HasText("已添加待办") || !rt.HasText("撤销") {
		t.Fatalf("undo receipt missing title or button; texts=%q", rt.Texts())
	}
	if err := rt.Click("撤销"); err != nil {
		t.Fatalf("click receipt 撤销: %v", err)
	}
	settle(rt)
	if !receiptUndone || !receipt.Faded || !rt.HasText("已撤销") {
		t.Fatalf("expected receipt undone cleanly; undone=%v faded=%v texts=%q", receiptUndone, receipt.Faded, rt.Texts())
	}
}
