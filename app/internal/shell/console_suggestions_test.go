package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

type stubNextSuggester struct {
	items []agent.NextStep
	calls int
}

func (s *stubNextSuggester) SuggestNext(_ context.Context, _ agent.SuggestContext) (agent.NextSuggestions, error) {
	s.calls++
	return agent.NextSuggestions{Items: s.items}, nil
}

func (s *stubNextSuggester) CompleteDraft(_ context.Context, _ string, _ agent.SuggestContext) (string, error) {
	return "", nil
}

func (s *stubNextSuggester) DecideProactive(_ context.Context, _ agent.ProactiveContext) (agent.ProactiveDecision, error) {
	return agent.ProactiveDecision{}, nil
}

func TestConsoleComposerSuggestions_DynamicAndVanishOnTyping(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e, _ := newConsoleViewsTestEnv(t)
	e.s.uiChinese = true
	ct := ui.NewTester(e.s.ConsoleView, 1240, 820)

	// Add a real open todo and a real project so empty-session starters reflect live context.
	if _, _, err := e.s.data.Todos.Add(apps.NewTodo{Title: "核对 UAT 联调清单"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.s.mem.CreateProjectSpace("uat-proj", "UAT 跨机联调项目", "general", ""); err != nil {
		t.Fatal(err)
	}
	e.s.invalidate()
	settle(ct)

	texts := strings.Join(ct.Texts(), " | ")
	// Hardcoded legacy strings must never appear.
	for _, legacy := range []string{"汇总今天待办与优先项", "打开一个工作台会话做代码评审", "检查所有项目进展"} {
		if strings.Contains(texts, legacy) {
			t.Fatalf("legacy hardcoded suggestion %q still rendered: %s", legacy, texts)
		}
	}
	// Live todo & project titles should appear in dynamic starters.
	for _, want := range []string{"核对 UAT 联调清单", "UAT 跨机联调项目"} {
		if !strings.Contains(texts, want) {
			t.Fatalf("expected dynamic context starter mentioning %q, got: %s", want, texts)
		}
	}

	// Typing even 1 character immediately hides all composer suggestion pills!
	e.s.setConsoleDraft("你")
	settle(ct)
	typingTexts := strings.Join(ct.Texts(), " | ")
	for _, gone := range []string{"推进待办", "接下来该推进什么"} {
		if strings.Contains(typingTexts, gone) {
			t.Fatalf("expected suggestion %q to vanish immediately when user starts typing, got: %s", gone, typingTexts)
		}
	}

	// Clearing the draft back to empty restores the idle suggestions.
	e.s.setConsoleDraft("")
	settle(ct)
	clearedTexts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(clearedTexts, "核对 UAT 联调清单") {
		t.Fatalf("expected suggestions to reappear when input is cleared, got: %s", clearedTexts)
	}

	// After a conversation turn finishes, Layer 1 LLM contextual follow-ups replace
	// empty starters and bump revealSeq for the float-in animation.
	sug := &stubNextSuggester{
		items: []agent.NextStep{
			{Prompt: "验证密码重置后旧设备令牌失效", Tag: "验证", App: "agent"},
			{Prompt: "检查 UAT 服务端 systemd 日志", Tag: "日志", App: "agent"},
		},
	}
	e.s.suggester = sug
	prevSeq := e.s.sug.revealSeq

	e.s.consoleSendIM("我们刚完成了团队服务器的用户管理联调")
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "用户管理与多端密码登录已经部署完成。"})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		settle(ct)
		if strings.Contains(strings.Join(ct.Texts(), " | "), "验证密码重置后旧设备令牌失效") {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	afterTurn := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"验证密码重置后旧设备令牌失效", "检查 UAT 服务端 systemd 日志"} {
		if !strings.Contains(afterTurn, want) {
			t.Fatalf("expected contextual LLM follow-up %q after TurnDone, got: %s", want, afterTurn)
		}
	}
	if e.s.sug.revealSeq <= prevSeq {
		t.Fatalf("expected revealSeq to increment for float-in animation (prev=%d cur=%d)", prevSeq, e.s.sug.revealSeq)
	}

	// Typing again hides the post-turn contextual suggestions immediately.
	e.s.setConsoleDraft("好")
	settle(ct)
	if strings.Contains(strings.Join(ct.Texts(), " | "), "验证密码重置后旧设备令牌失效") {
		t.Fatalf("post-turn suggestion should vanish as soon as user types")
	}
}
