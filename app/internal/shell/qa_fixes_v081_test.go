package shell

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/card"
	"agentlite/internal/macos"
	"agentlite/internal/memory"
)

func TestV081_CardLongListTabsStackingAndCopyText(t *testing.T) {
	cd := &card.Card{
		Title: "Agent Lite v0.8.1 体验核对",
		Blocks: []card.Block{
			{
				Type: "list",
				Items: []card.Item{
					{
						Title: "① 多行描述不会挤爆标题或裁切右边界",
						Meta:  "当右侧摘要超过十二个字符时自动切换为上下两行布局，并保持全文可划选复制",
					},
					{
						Title: "② 短标签仍保留右侧徽章",
						Meta:  "已修复",
					},
				},
			},
			{
				Type: "tabs",
				Tabs: []card.TabPane{
					{
						Label: "核心改造",
						Items: []card.Item{
							{
								Title: "状态数据库写入修复",
								Meta:  "TurnDone 现在会正确提取本轮助手回复并写入 SQLite FTS5，彻底修复零命中问题",
							},
						},
					},
					{
						Label: "待观察",
						Pairs: [][2]string{{"大卡片拆分阈值", "10 KB / 8 blocks"}},
					},
				},
			},
			{
				Type: "compare",
				Compare: &card.CompareSpec{
					Headers: []string{"评估维度", "修复前状态", "修复后表现"},
					Rows: [][]string{
						{"卡片文字划选", "仅 markdown 可选", "全组件可选 + 顶栏一键复制"},
					},
				},
			},
		},
	}

	e := newEnv(t)
	e.s.addMsg(&message{role: roleCard, card: cd, done: true})
	pt := ui.NewTester(e.s.PanelView, panelW, 760)
	settle(pt)
	for _, want := range []string{
		"Agent Lite v0.8.1 体验核对",
		"① 多行描述不会挤爆标题或裁切右边界",
		"当右侧摘要超过十二个字符时自动切换为上下两行布局",
		"状态数据库写入修复",
		"全组件可选 + 顶栏一键复制",
	} {
		if !pt.HasText(want) {
			t.Errorf("rendered card missing %q; texts=%q", want, pt.Texts())
		}
	}

	plain := formatCardPlainText(cd)
	for _, want := range []string{
		"Agent Lite v0.8.1 体验核对",
		"① 多行描述不会挤爆标题或裁切右边界",
		"状态数据库写入修复",
		"评估维度 | 修复前状态 | 修复后表现",
		"大卡片拆分阈值: 10 KB / 8 blocks",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("formatCardPlainText missing %q\nfull:\n%s", want, plain)
		}
	}

	// Verify naturalCardSize expands width automatically for wide compare/tabs/long-list cards.
	f := &fragment{s: e.s, pinnedCard: cd}
	w, _ := e.s.naturalCardSize(f, rect{Width: 1440, Height: 900})
	if w < 480 {
		t.Errorf("naturalCardSize width = %d, want >= 480 for compare/tabs/long-list card", w)
	}
}

func TestV081_TurnDoneRecordsAssistantReplyToStateDB(t *testing.T) {
	e := newEnv(t)
	e.fake.Reply = func(prompt string) []agent.Event {
		return []agent.Event{
			{Kind: agent.TextDelta, Text: "量子架构评审结论：已确认采用三原语极简设计与本地 Knowledge-Wiki。"},
		}
	}

	e.s.send("帮我记一下刚才的架构评审结论", "user")
	e.pump(t)

	if e.s.sessDB == nil {
		t.Fatalf("expected sessDB to be initialized")
	}
	hits, err := e.s.sessDB.SearchSessions("三原语极简设计", memory.SessionSearchOpts{Limit: 10})
	if err != nil {
		t.Fatalf("sessDB.SearchSessions failed: %v", err)
	}
	foundAssistant := false
	for _, h := range hits {
		if h.Role == "assistant" && strings.Contains(h.Content, "三原语极简设计") {
			foundAssistant = true
			break
		}
	}
	if !foundAssistant {
		t.Fatalf("expected assistant reply indexed into state.db, got hits=%+v", hits)
	}
}

func TestV081_CompactionQueueBuffersAndAutoFlushes(t *testing.T) {
	// Case A: Prompt sent while s.sess.compacting == true is buffered and flushed on MarkPostCompaction.
	e := newEnv(t)
	e.s.sess.compacting = true
	e.s.send("压缩完帮我汇总今日待办", "user")

	if len(e.fake.Prompts) != 0 {
		t.Fatalf("expected prompt buffered while compacting, got prompts=%v", e.fake.Prompts)
	}
	if len(e.s.sess.compactionQueue) != 1 {
		t.Fatalf("expected 1 queued prompt, got %d", len(e.s.sess.compactionQueue))
	}
	hasCalmNotice := false
	for _, m := range e.s.chat.msgs {
		if m.role == roleNotice && !m.isErr && strings.Contains(m.text, "正在整理上下文") {
			hasCalmNotice = true
		}
		if m.isErr && strings.Contains(strings.ToLower(m.text), "compaction") {
			t.Fatalf("must never show raw English compaction error: %q", m.text)
		}
	}
	if !hasCalmNotice {
		t.Fatalf("expected calm localized notice while compacting")
	}

	e.s.MarkPostCompaction()
	e.s.runQueued()
	e.pump(t)
	if len(e.fake.Prompts) != 1 || !strings.Contains(e.fake.Prompts[0], "压缩完帮我汇总今日待办") {
		t.Fatalf("expected queued prompt auto-flushed on MarkPostCompaction, got %v", e.fake.Prompts)
	}

	// Case B: Backend returns "compaction is in progress" error asynchronously -> roll back user bubble, buffer, flush cleanly.
	e2 := newEnv(t)
	failOnce := true
	e2.fake.PromptErr = func(prompt string) error {
		if failOnce {
			failOnce = false
			return errors.New("compaction is in progress")
		}
		return nil
	}
	e2.s.send("测试后端压缩排队恢复", "user")

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e2.s.runQueued()
		if len(e2.s.sess.compactionQueue) == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(e2.s.sess.compactionQueue) != 1 {
		t.Fatalf("expected async compaction error to enqueue prompt, queue=%+v", e2.s.sess.compactionQueue)
	}
	for _, m := range e2.s.chat.msgs {
		if m.isErr {
			t.Fatalf("unexpected error notice for compaction busy: %q", m.text)
		}
	}
	// Trigger post-compaction flush; verify no duplicate user bubble and prompt delivered.
	e2.s.MarkPostCompaction()
	e2.s.runQueued()
	e2.pump(t)
	userBubbles := 0
	for _, m := range e2.s.chat.msgs {
		if m.role == roleUser && m.text == "测试后端压缩排队恢复" {
			userBubbles++
		}
	}
	if userBubbles != 1 {
		t.Fatalf("expected exactly 1 user bubble after rollback+flush, got %d", userBubbles)
	}
}

func TestV081_PermissionGuidedContextualGreeting(t *testing.T) {
	// 1. First use without permissions -> shows inline permission guidance card first (does not greet yet).
	e := newEnv(t)
	e.s.enforcePermGate = true
	e.s.testPerms = macos.PermissionStatus{} // none granted
	e.s.observeContextFn = func() DesktopContextSnapshot {
		return DesktopContextSnapshot{
			CapturedAt: e.s.data.Now(),
			TimeOfDay:  "14:00",
			Perms:      e.s.currentPermissions(),
			FrontApp:   "Google Chrome",
			BrowserPage: macos.BrowserPage{
				Browser: "Google Chrome",
				Title:   "Lawrence 2.0 PRD - 飞书云文档",
				URL:     "https://wiselawai.feishu.cn/docx/KxrsdIkNgoQqSXxeofGcutWwn0E",
			},
			MemoryBrief: "Projects: Lawrence 2.0 (lawrence-2)",
			OpenTodos:   []string{"完成 v0.8.1 体验修复"},
		}
	}

	e.s.maybeProactiveOnOpen()
	hasPermCard := false
	for _, m := range e.s.chat.msgs {
		if m.setup == "permissions" {
			hasPermCard = true
		}
	}
	if !hasPermCard {
		t.Fatalf("expected inline permissions guidance card on first open without permissions")
	}
	if len(e.fake.Prompts) != 0 {
		t.Fatalf("must wait for permission guidance before greeting, got prompts=%v", e.fake.Prompts)
	}

	// 2. User grants Screen Recording -> completing permission guidance fires contextual active greeting with browser + memory!
	e.s.testPerms.ScreenRecording = true
	e.s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
	e.s.completePermissionGuidance()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.pro.guidedThisSession {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.pump(t)
	if len(e.fake.Prompts) != 1 {
		t.Fatalf("expected 1 contextual greeting prompt after grant, got %d", len(e.fake.Prompts))
	}
	gp := e.fake.Prompts[0]
	for _, want := range []string{"[proactive_hook mode=context_greeting]", "Lawrence 2.0 PRD", "完成 v0.8.1 体验修复", "Lawrence 2.0"} {
		if !strings.Contains(gp, want) {
			t.Errorf("contextual greeting prompt missing %q:\n%s", want, gp)
		}
	}

	// 3. User sends "hello" when already guided -> enriches greeting with [contextual_greeting_context] observing browser/memory.
	e.s.send("hello", "user")
	e.pump(t)
	if len(e.fake.Prompts) != 2 {
		t.Fatalf("expected 2nd prompt for hello greeting, got %d", len(e.fake.Prompts))
	}
	hp := e.fake.Prompts[1]
	for _, want := range []string{"[contextual_greeting_context]", "Lawrence 2.0 PRD", "hello"} {
		if !strings.Contains(hp, want) {
			t.Errorf("hello greeting prompt missing %q:\n%s", want, hp)
		}
	}

	// 4. First use when user says "你好" WITHOUT permissions -> guides permission first;
	//    if user declines ("暂不开启"), marks PermPromptSeen and gracefully falls back to memory-only greeting,
	//    and subsequent new session does NOT nag again.
	e2 := newEnv(t)
	e2.s.enforcePermGate = true
	e2.s.testPerms = macos.PermissionStatus{} // none granted
	if _, _, err := e2.s.data.Todos.Add(apps.NewTodo{Title: "核对周五发版清单"}); err != nil {
		t.Fatalf("todo add: %v", err)
	}
	e2.s.send("你好", "user")
	if len(e2.fake.Prompts) != 0 {
		t.Fatalf("expected permission guidance before replying to first-use greeting")
	}
	if e2.s.pro.pendingUserGreeting != "你好" {
		t.Fatalf("expected pendingUserGreeting=%q, got %q", "你好", e2.s.pro.pendingUserGreeting)
	}

	// User skips permission grant ("用户引导了还是不开，那么就没办法了").
	e2.s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
	e2.s.completePermissionGuidance()
	e2.pump(t)
	if len(e2.fake.Prompts) != 1 {
		t.Fatalf("expected fallback greeting after declining permissions, got %d", len(e2.fake.Prompts))
	}
	fb := e2.fake.Prompts[0]
	for _, want := range []string{"[contextual_greeting_context]", "not granted", "核对周五发版清单", "你好"} {
		if !strings.Contains(fb, want) {
			t.Errorf("fallback greeting missing %q:\n%s", want, fb)
		}
	}

	// Opening a new Side Chat after declining must NOT show permissions card again, and should directly greet.
	e2.s.startSideChat("新旁聊测试", "")
	for _, m := range e2.s.chat.msgs {
		if m.setup == "permissions" {
			t.Fatalf("must NOT re-show permissions card after user already declined")
		}
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e2.s.runQueued()
		if e2.s.pro.guidedThisSession {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	e2.pump(t)
	if len(e2.fake.Prompts) < 2 || !strings.Contains(e2.fake.Prompts[1], "[proactive_hook mode=context_greeting]") {
		t.Fatalf("expected new Side Chat to trigger contextual active greeting directly, got %v", e2.fake.Prompts)
	}
}

func TestV081_LiteOptionACompactCapsules(t *testing.T) {
	if liteW != 400 || liteBarH != 48 {
		t.Fatalf("expected compact Option A dimensions liteW=400 liteBarH=48, got %dx%d", liteW, liteBarH)
	}
	e := newEnv(t)
	e.s.chat.focusIn = true
	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 520)
	settle(lt)
	// Idle Lite mode should render compact wrap chips without the floating black "现在可以试试" header pill.
	if lt.HasText("现在可以试试") || lt.HasText("SUGGESTED FOR RIGHT NOW") {
		t.Fatalf("Option A idle Lite must not render the floating header tag, got texts=%q", lt.Texts())
	}
	// Clicking an idle chip still executes normally.
	sugs, _ := e.s.suggestions()
	if len(sugs) == 0 {
		t.Fatalf("expected idle suggestions")
	}
	if !lt.HasText(sugs[0].label) {
		t.Fatalf("expected compact chip label %q in LiteView, got %q", sugs[0].label, lt.Texts())
	}
}

