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
	highlight string
	items     []agent.NextStep
	calls     int
}

func (s *stubNextSuggester) SuggestNext(_ context.Context, _ agent.SuggestContext) (agent.NextSuggestions, error) {
	s.calls++
	return agent.NextSuggestions{
		HighlightQuote: s.highlight,
		Items:          s.items,
	}, nil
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

func TestHighlightCallout_ApplyMarkAndLocalExtractor(t *testing.T) {
	// 1. Verbatim match inside prose + protects fenced & inline code blocks.
	src := "前面是代码说明：\n```go\n// 要不要改成「有问题的才展开，通过的收起成一行」？\n```\n正文里问一句：要不要改成「有问题的才展开，通过的收起成一行」？"
	q := "要不要改成「有问题的才展开，通过的收起成一行」？"
	got := applyHighlightMark(src, q)
	if !strings.Contains(got, "正文里问一句：<mark>"+q+"</mark>") {
		t.Fatalf("expected prose occurrence highlighted, got:\n%s", got)
	}
	if strings.Contains(got, "// <mark>") {
		t.Fatalf("must never inject <mark> inside fenced code block:\n%s", got)
	}

	// 2. Inline code span protection.
	inlineSrc := "代码里的 `请点击 Install & Authorize` 保持原样。请点击 Install & Authorize 完成授权。"
	gotInline := applyHighlightMark(inlineSrc, "请点击 Install & Authorize")
	if strings.Contains(gotInline, "`<mark>") || !strings.Contains(gotInline, "原样。<mark>请点击 Install & Authorize</mark>") {
		t.Fatalf("inline code span not protected properly:\n%s", gotInline)
	}

	// 3. Local extractor catches buried decision/action sentences and stays quiet on plain summaries.
	buried := "第一段背景说明。\n\nPlease click \"Install & Authorize\" in the Chrome tab I left open.\n\n第三段补充细节。"
	if ext := extractLocalHighlightQuote(buried); ext != `Please click "Install & Authorize" in the Chrome tab I left open.` {
		t.Fatalf("expected buried action extracted, got %q", ext)
	}
	plain := "已经完成了全部 51 个测试包的回归验证，编译产物已覆盖安装到本机。"
	if ext := extractLocalHighlightQuote(plain); ext != "" {
		t.Fatalf("plain summary must not be highlighted, got %q", ext)
	}

	// 4. Dual-tone lead/tail splitter.
	lead, tail := splitLeadTail("保持全列，快检五项都展示，然后提交开 PR")
	if lead != "保持全列" || tail != "，快检五项都展示，然后提交开 PR" {
		t.Fatalf("unexpected CN split: lead=%q tail=%q", lead, tail)
	}
	enLead, enTail := splitLeadTail("I sent all three emails today, tell the ideas thread")
	if enLead != "I sent all three emails today" || enTail != ", tell the ideas thread" {
		t.Fatalf("unexpected EN split: lead=%q tail=%q", enLead, enTail)
	}
}

func TestHighlightCallout_RenderedInChatAndWorkbench(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run("skin="+skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e, _ := newConsoleViewsTestEnv(t)
			e.s.uiChinese = true
			e.s.StartWorkbenchSession("Amp Highlight QA")
			ct := ui.NewTester(e.s.ConsoleView, 1240, 860)

			sug := &stubNextSuggester{
				highlight: "要不要改成「有问题的才展开，通过的收起成一行」？",
				items: []agent.NextStep{
					{Prompt: "保持全列，快检五项都展示，然后提交开 PR", Lead: "保持全列，快检五项都展示", Tail: "，然后提交开 PR"},
					{Prompt: "改成只展开有问题的，通过的收起一行", Lead: "改成只展开有问题的", Tail: "，通过的收起一行", Recommended: true},
				},
			}
			e.s.suggester = sug

			reply := "一个细节想听你一句：快检段现在五项全列，通过的也列。用户多的时候会不会嫌长？要不要改成「有问题的才展开，通过的收起成一行」？"
			e.s.consoleSendIM("帮我看一下快检段怎么展示更好")
			e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: reply})
			e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) {
				settle(ct)
				if e.s.sug.highlightQuote != "" && len(e.s.sug.nextItems) == 2 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			settle(ct)

			// Original m.text must remain unmutated while rendered Markdown injects <mark>.
			var lastAgent *message
			for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
				if e.s.chat.msgs[i].role == roleAgent {
					lastAgent = e.s.chat.msgs[i]
					break
				}
			}
			if lastAgent == nil || strings.Contains(lastAgent.text, "<mark>") {
				t.Fatalf("m.text must stay pure Markdown, got %+v", lastAgent)
			}
			marked := e.s.highlightedAgentText(lastAgent)
			if !strings.Contains(marked, "<mark>"+sug.highlight+"</mark>") {
				t.Fatalf("expected <mark> around highlight quote, got %q", marked)
			}

			// Both dual-tone pills appear above the Workbench composer.
			txt := strings.Join(ct.Texts(), " | ")
			for _, want := range []string{"保持全列，快检五项都展示", "，然后提交开 PR", "改成只展开有问题的", "，通过的收起一行"} {
				if !strings.Contains(txt, want) {
					t.Fatalf("[%s] missing dual-tone pill segment %q in workbench: %s", skin, want, txt)
				}
			}

			// Typing 1 character hides both the curved arrow and suggested replies immediately.
			e.s.setConsoleDraft("改")
			settle(ct)
			afterType := strings.Join(ct.Texts(), " | ")
			if strings.Contains(afterType, "保持全列，快检五项都展示") {
				t.Fatalf("[%s] workbench suggestions should vanish immediately on typing", skin)
			}
		})
	}
}
