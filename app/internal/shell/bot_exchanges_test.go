package shell

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/botcoord"
	"agentlite/internal/botpool"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

func TestBotPillsForEachSideOfACall(t *testing.T) {
	list := []botcoord.Exchange{
		{ID: "req:1", CallID: "1", Kind: botcoord.ExchangeRequest, FromBotID: "main", ToBotID: "bot-a", OriginSession: "main", Status: "done", At: 10},
		{ID: "rev:1", Kind: botcoord.ExchangeRevise, FromBotID: "main", ToBotID: "bot-a", OriginSession: "main", Status: "done", At: 20},
		{ID: "res:1", CallID: "1", Kind: botcoord.ExchangeReply, FromBotID: "bot-a", ToBotID: "main", OriginSession: "main", Status: "done", At: 30},
		{ID: "req:2", CallID: "2", Kind: botcoord.ExchangeRequest, FromBotID: "main", ToBotID: "bot-a", OriginSession: "wb-1", Status: "open", At: 40},
		// A call from before the origin was recorded, made by a specialist.
		{ID: "req:3", CallID: "3", Kind: botcoord.ExchangeRequest, FromBotID: "bot-b", ToBotID: "bot-a", OriginSession: "main", Status: "open", At: 50},
	}
	keys := func(pills []botPill) string {
		var out []string
		for _, p := range pills {
			out = append(out, p.key)
		}
		return strings.Join(out, " ")
	}
	for _, tc := range []struct {
		sess, bot string
		own       bool
		want      string
	}{
		{"main", "main", true, "req:1 rev:1 res:1"},
		{"wb-1", "main", false, "req:2"},
		{"side-9", "main", false, ""},
		{"bot-sess-bot-a", "bot-a", true, "req:1 rev:1 req:2 req:3"},
		{"bot-sess-bot-b", "bot-b", true, ""},
	} {
		if got := keys(botPillsFor(list, tc.sess, tc.bot, tc.own)); got != tc.want {
			t.Errorf("%s shows %q, want %q", tc.sess, got, tc.want)
		}
	}
}

func TestMergeBotPillsByTime(t *testing.T) {
	at := func(sec int64) time.Time { return time.Unix(sec, 0) }
	visible := func(m *message) bool { return m.role != roleStep }
	msgs := []*message{
		{id: 1, role: roleUser, createdAt: at(100)},
		{id: 2, role: roleStep, createdAt: at(110)},
		{id: 3, role: roleAgent, createdAt: at(200)},
	}
	pills := []botPill{
		{key: "a", kind: botPillAsked, peer: "main", count: 1, at: at(50)},
		{key: "b", kind: botPillAsked, peer: "main", count: 1, at: at(105)},
		{key: "c", kind: botPillAsked, peer: "main", count: 1, at: at(120)}, // only a hidden step in between
		{key: "d", kind: botPillAsked, peer: "bot-b", count: 1, at: at(130)},
		{key: "e", kind: botPillSent, peer: "bot-b", count: 1, at: at(300)},
		{key: "f", kind: botPillSent, peer: "bot-b", count: 1, at: at(301)},
	}
	show := func(folded bool) string {
		var out []string
		for _, it := range mergeBotPills(msgs, pills, folded, visible) {
			switch {
			case it.pill != nil:
				out = append(out, it.pill.key+strings.Repeat("+", it.pill.count-1))
			case visible(it.msg):
				out = append(out, map[int]string{1: "user", 3: "agent"}[it.msg.id])
			}
		}
		return strings.Join(out, " ")
	}
	if got := show(false); got != "a user b+ d agent e f" {
		t.Errorf("timeline: %s", got)
	}
	if got := show(true); got != "user b+ d agent e f" {
		t.Errorf("with older messages folded away: %s", got)
	}
	if pills[1].count != 1 {
		t.Error("merging changed its input")
	}
}

func TestBotPillsAndPairInspector(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	ct := sidebarTester(t, e)
	svc := e.s.BotService()
	bot, rec, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{Name: "前端专家", Handle: "fe_pro"})
	if err != nil {
		t.Fatal(err)
	}
	const hero = "进入工作台模式"
	texts := func() string {
		settle(ct)
		return strings.Join(ct.Texts(), " | ")
	}

	d, err := svc.MessageBot(botpool.WithOriginSession(context.Background(), mainSessionID), "main", "main", bot.ID, "检查按钮圆角", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	// The change alone refreshes the view; nothing here asks for it.
	if got := texts(); !strings.Contains(got, "已发消息给") || strings.Contains(got, "收到消息：") || strings.Contains(got, hero) {
		t.Fatalf("after dispatch: %s", got)
	}
	full := strings.Repeat("圆角统一为十四像素。", 300) + "结尾"
	if _, err := svc.Coord.SettleCall(botcoord.SettleRequest{CallID: d.CallID, ResultText: full}); err != nil {
		t.Fatal(err)
	}
	if got := texts(); !strings.Contains(got, "已发消息给") || !strings.Contains(got, "收到消息：") {
		t.Fatalf("after settling: %s", got)
	}

	// Drawing again does not read the database again.
	bu := botUIExt(e.s)
	bu.exchanges[0].Text = "cached"
	e.s.invalidate()
	settle(ct)
	if bu.exchanges[0].Text != "cached" {
		t.Fatal("a redraw without a change queried the coordinator")
	}
	bu.exchangesKnown = false

	// The specialist's chat has no messages of its own, only what it was asked.
	e.s.switchSession(rec.ID)
	e.s.invalidate()
	if got := texts(); !strings.Contains(got, "1 条消息，来自") || strings.Contains(got, hero) {
		t.Fatalf("specialist chat: %s", got)
	}
	if _, ok := ct.Find("Bot 信息：前端专家"); !ok {
		t.Fatal("no header pill in the specialist chat")
	}

	mainName := e.s.botProfileOrStub(botroster.MainBotID).Name
	clickSidebar(t, ct, "1 条消息，来自 "+mainName)
	if st := bu.inspector; !st.open || st.a != bot.ID || st.b != botroster.MainBotID {
		t.Fatalf("inspector: %+v", st)
	}
	got := texts()
	more := "显示全部 · 3002 字"
	for _, want := range []string{"⇄", "检查按钮圆角", "已完成", more} {
		if !strings.Contains(got, want) {
			t.Fatalf("inspector has no %q: %s", want, got)
		}
	}
	if strings.Contains(got, "结尾") || strings.Contains(got, "spilled") {
		t.Fatalf("the long reply is not folded: %s", got)
	}
	clickSidebar(t, ct, more)
	if got := texts(); !strings.Contains(got, "结尾") || !strings.Contains(got, "收起") {
		t.Fatalf("the full reply is not shown: %s", got)
	}

	clickSidebar(t, ct, "关闭弹窗")
	if e.s.botInspectorOpen() {
		t.Fatal("the inspector did not close")
	}
}

func TestInspectorStatusOfOpenAndFailedCalls(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	ct := sidebarTester(t, e)
	svc := e.s.BotService()
	bot, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{Name: "前端专家", Handle: "fe_pro"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := svc.MessageBot(context.Background(), "main", "main", bot.ID, "检查按钮圆角", "", true, false)
	if err != nil {
		t.Fatal(err)
	}
	e.s.openBotInspector(botroster.MainBotID, bot.ID)
	settle(ct)
	if !ct.HasText("进行中") {
		t.Fatalf("open call: %q", ct.Texts())
	}
	if e.s.botMotion(e.s.botProfileOrStub(bot.ID)) != mascotWorking {
		t.Fatal("the asked Bot is not shown at work")
	}
	if _, err := svc.Coord.SettleCall(botcoord.SettleRequest{CallID: d.CallID, Status: "failed", ResultText: "没有输出"}); err != nil {
		t.Fatal(err)
	}
	settle(ct)
	if !ct.HasText("失败") || ct.HasText("进行中") {
		t.Fatalf("failed call: %q", ct.Texts())
	}
	if e.s.botMotion(e.s.botProfileOrStub(bot.ID)) != mascotIdle {
		t.Fatal("the Bot still looks busy")
	}
}

// lateEnv runs specialists on fakes that answer when release is closed, and
// records every prompt by session.
func lateEnv(t *testing.T) (e *env, release chan struct{}, prompts func(sessID string) []string) {
	t.Helper()
	e = newEnv(t)
	e.s.ShowConsole("test")
	release = make(chan struct{})
	var mu sync.Mutex
	got := map[string][]string{}
	record := func(sessID, prompt string) {
		mu.Lock()
		got[sessID] = append(got[sessID], prompt)
		mu.Unlock()
	}
	e.s.backendFactory = func(sessID, _, _ string) (agent.Backend, error) {
		fb := agent.NewFake()
		fb.Reply = func(prompt string) []agent.Event {
			record(sessID, prompt)
			if strings.HasPrefix(sessID, "task-") {
				<-release
			}
			return []agent.Event{{Kind: agent.TextDelta, Text: "圆角没有问题"}}
		}
		return fb, nil
	}
	e.fake.Reply = func(prompt string) []agent.Event {
		record(mainSessionID, prompt)
		return []agent.Event{{Kind: agent.TextDelta, Text: "好的"}}
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				e.s.runOnUI(func() { e.s.runQueued() })
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
		_ = e.s.BotService().Close()
	})
	return e, release, func(sessID string) []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), got[sessID]...)
	}
}

func TestLateReceiptStartsATurnWhereItWasAsked(t *testing.T) {
	e, release, prompts := lateEnv(t)
	var (
		bot botroster.BotProfile
		wb  SessionRecord
		err error
	)
	e.s.runOnUI(func() {
		bot, _, err = e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{Name: "前端专家", Handle: "fe_pro"})
		wb = e.s.StartWorkbenchSession("圆角排查")
	})
	if err != nil {
		t.Fatal(err)
	}
	// Nobody waits for this blocking call, as after the tool call timed out.
	if _, err := e.s.BotService().MessageBot(botpool.WithOriginSession(context.Background(), wb.ID),
		"main", "main", bot.ID, "检查按钮圆角", "", true, true); err != nil {
		t.Fatal(err)
	}
	close(release)

	receipts := func(sessID string) (n int) {
		for _, p := range prompts(sessID) {
			if strings.HasPrefix(p, receiptTurnTag) && strings.Contains(p, "圆角没有问题") {
				n++
			}
		}
		return n
	}
	waitUntil(t, 5*time.Second, func() bool { return receipts(wb.ID) > 0 }, "the receipt")
	time.Sleep(100 * time.Millisecond)
	if n := receipts(wb.ID); n != 1 {
		t.Errorf("the workbench got the receipt %d times", n)
	}
	if n := len(prompts(mainSessionID)); n != 0 {
		t.Errorf("the main chat got %d prompts for a call it did not make", n)
	}
	e.s.runOnUI(func() {
		for _, sid := range []string{wb.ID, mainSessionID} {
			if again := e.s.drainBotForegroundInboxPrefix(sid); again != "" {
				t.Errorf("%s would get it once more: %s", sid, again)
			}
		}
	})
}

func TestReceiptThatTheToolCallReturnedIsNotRepeated(t *testing.T) {
	e, release, prompts := lateEnv(t)
	svc := e.s.BotService()
	var (
		bot botroster.BotProfile
		err error
	)
	e.s.runOnUI(func() {
		bot, _, err = e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{Name: "前端专家", Handle: "fe_pro"})
	})
	if err != nil {
		t.Fatal(err)
	}
	d, err := svc.MessageBot(context.Background(), "main", "main", bot.ID, "检查按钮圆角", "", true, true)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []botpool.SettledCallView, 1)
	go func() {
		views, _ := svc.WaitCallsSettled(context.Background(), []string{d.CallID})
		done <- views
	}()
	waitUntil(t, 5*time.Second, func() bool { return svc.SyncWaiting(d.CallID) }, "the tool call to wait")
	close(release)
	select {
	case views := <-done:
		if len(views) != 1 || views[0].ResultSummary != "圆角没有问题" {
			t.Fatalf("the tool call got %+v", views)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the tool call never got its result")
	}
	time.Sleep(100 * time.Millisecond)
	if got := prompts(mainSessionID); len(got) != 0 {
		t.Errorf("the result was delivered again: %q", got)
	}
}

func TestInspectorClosesWithTheOtherOverlays(t *testing.T) {
	e := newEnv(t)
	_ = sidebarTester(t, e)
	e.s.openBotInspector(botroster.MainBotID, "bot-gone")
	if !e.s.botInspectorOpen() {
		t.Fatal("not open")
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if !ct.HasText("bot-gone") {
		t.Fatalf("a deleted Bot has no name: %q", ct.Texts())
	}
	ct.Key(0, ui.KeyEscape)
	settle(ct)
	if e.s.botInspectorOpen() {
		t.Fatal("Escape did not close it")
	}
}
