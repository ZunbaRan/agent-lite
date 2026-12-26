package shell

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
)

type fakeSuggester struct {
	mu             sync.Mutex
	nextCalls      int
	draftCalls     int
	proactiveCalls int
	lastCtx        agent.SuggestContext
	lastProCtx     agent.ProactiveContext
	nextResult     agent.NextSuggestions
	draftSuffix    string
	proDecision    agent.ProactiveDecision
}

func (f *fakeSuggester) SuggestNext(_ context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextCalls++
	f.lastCtx = sctx
	return f.nextResult, nil
}

func (f *fakeSuggester) CompleteDraft(_ context.Context, draft string, sctx agent.SuggestContext) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.draftCalls++
	f.lastCtx = sctx
	return f.draftSuffix, nil
}

func (f *fakeSuggester) DecideProactive(_ context.Context, pctx agent.ProactiveContext) (agent.ProactiveDecision, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.proactiveCalls++
	f.lastProCtx = pctx
	return f.proDecision, nil
}

func TestLayer0NoMechanicalSuffixSlashMentionAndHistory(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangEN)

	// 1. Free-form Chinese question that matches nothing must stay QUIET
	// (no mechanical "— 拆成待办事项" suffix spam!).
	e.s.chat.input = "你都有什么功能"
	list, ghost := e.s.suggestions()
	if len(list) != 0 || ghost != "" {
		t.Fatalf("expected silent Layer 0 on unmatched free-form query, got list=%+v ghost=%q", list, ghost)
	}

	// 2. Explicit `/` triggers commands & installed apps.
	e.s.chat.input = "/tod"
	list, _ = e.s.suggestions()
	if len(list) == 0 {
		t.Fatalf("expected /tod to match todo/today commands, got empty list")
	}

	// 3. Explicit `@` mentions open desktop cards and inserts cleanly in-place.
	e.s.openFragment("todo:list", nil, "user")
	e.s.chat.input = "帮我看看 @To"
	list, ghost = e.s.suggestions()
	if len(list) == 0 || !strings.HasPrefix(list[0].label, "@Todos") {
		t.Fatalf("expected @To to suggest @Todos, got list=%+v ghost=%q", list, ghost)
	}
	e.s.pickSuggestion(list[0])
	if e.s.chat.input != "帮我看看 @Todos " {
		t.Fatalf("after picking @mention, input = %q, want %q", e.s.chat.input, "帮我看看 @Todos ")
	}

	// 4. Sent user prompts persist in RecentPrompts and surface with prefix ghost completion.
	e.s.settings.recordPrompt("查看本周咖啡消费统计")
	e.s.chat.input = "查看本周咖啡"
	list, ghost = e.s.suggestions()
	if len(list) == 0 || list[0].label != "查看本周咖啡消费统计" || ghost != "消费统计" {
		t.Fatalf("expected history prompt prefix completion, got list=%+v ghost=%q", list, ghost)
	}
}

func TestLayer1AndLayer2SmartSuggestionsAndToggle(t *testing.T) {
	e := newEnv(t)
	fs := &fakeSuggester{
		nextResult: agent.NextSuggestions{
			Ghost: "补记今天上午在星巴克喝的拿铁 32 元",
			Items: []agent.NextStep{
				{Prompt: "看看本周咖啡总花费图表", Tag: "图表", App: "terracotta"},
				{Prompt: "打开咖啡打卡卡片", Tag: "打开", App: "terracotta"},
			},
		},
		draftSuffix: "有没有安排好的提醒或待办",
	}
	e.s.suggester = fs
	e.s.sug.debounceDur = 15 * time.Millisecond

	// Complete a turn so Layer 1 fires asynchronously.
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{{Kind: agent.TextDelta, Text: "已建好咖啡打卡应用。"}}
	}
	e.s.send("帮我建一个咖啡打卡应用", "typed")
	e.pump(t)

	// Wait briefly for Layer 1 goroutine to enqueue its onMain callback.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.sug.nextGhost != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.sug.nextGhost != "补记今天上午在星巴克喝的拿铁 32 元" {
		t.Fatalf("Layer 1 nextGhost = %q, want expected ghost prompt", e.s.sug.nextGhost)
	}

	// Empty-box suggestions include Layer 1 items and empty-box ghost prompt; Tab fills it!
	e.s.chat.input = ""
	e.s.lite.focus = true
	tt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(tt)
	if !tt.HasText("补记今天上午在星巴克喝的拿铁 32 元") {
		t.Fatalf("empty-box ghost prompt not rendered: %q", tt.Texts())
	}
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if e.s.chat.input != "补记今天上午在星巴克喝的拿铁 32 元" {
		t.Fatalf("Tab did not accept Layer 1 ghost prompt: input=%q", e.s.chat.input)
	}

	// Layer 2: typing unmatched free-form text triggers debounced inline ghost completion
	// WITHOUT popping a dropdown list.
	e.s.setChatInput("帮我看看明天下午")
	e.s.onDraftChanged()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.sug.draftGhost != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	list, ghost := e.s.suggestions()
	if len(list) != 0 {
		t.Fatalf("Layer 2 must keep dropdown empty on unmatched free-form text, got %d items", len(list))
	}
	if ghost != "有没有安排好的提醒或待办" {
		t.Fatalf("Layer 2 inline ghost = %q, want %q", ghost, "有没有安排好的提醒或待办")
	}
	tt.Frame()
	tt.Key(0, ui.KeyTab)
	tt.Frame()
	if e.s.chat.input != "帮我看看明天下午有没有安排好的提醒或待办" {
		t.Fatalf("Tab did not accept Layer 2 inline ghost: input=%q", e.s.chat.input)
	}

	// Disabling SmartSuggest suppresses both Layer 1 and Layer 2.
	off := false
	e.s.settings.update(func(x *Settings) { x.SmartSuggest = &off })
	e.s.clearSmartSuggestions(true)
	e.s.chat.input = "帮我看看后天"
	e.s.onDraftChanged()
	time.Sleep(40 * time.Millisecond)
	e.s.runQueued()
	if e.s.sug.draftGhost != "" {
		t.Fatalf("expected no Layer 2 ghost when SmartSuggest=false, got %q", e.s.sug.draftGhost)
	}
}

// madeNone is a suggester whose model answered that nothing follows.
type madeNone struct{ fakeSuggester }

func (f *madeNone) SuggestNextMade(ctx context.Context, sctx agent.SuggestContext) (agent.NextSuggestions, bool, error) {
	res, err := f.fakeSuggester.SuggestNext(ctx, sctx)
	return res, true, err
}

// A model that answered with no replies said nothing follows: the panel
// shows no follow-ups either, never the static templates. Without that
// answer (an older suggester, a failed call) the panel keeps its own.
func TestLayer1MadeWithNoItemsShowsNoStaticFollowUps(t *testing.T) {
	followUps := func(e *env) []string {
		var out []string
		e.s.contextualFollowUps(func(sg suggestion) { out = append(out, sg.label) })
		return out
	}
	turn := func(e *env) {
		e.fake.Reply = func(string) []agent.Event {
			return []agent.Event{{Kind: agent.TextDelta, Text: "提醒已经设好了。"}}
		}
		e.s.send("提醒我明天下午三点开会", "typed")
		e.pump(t)
	}

	e := newEnv(t)
	fs := &madeNone{}
	e.s.suggester = fs
	turn(e)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !e.s.sug.nextMade {
		e.s.runQueued()
		time.Sleep(5 * time.Millisecond)
	}
	if !e.s.sug.nextMade || len(e.s.sug.nextItems) != 0 {
		t.Fatalf("an empty model answer must be recorded as made with no items (made=%v items=%d)", e.s.sug.nextMade, len(e.s.sug.nextItems))
	}
	if e.s.panelPendingNextSugs() {
		t.Fatalf("a made answer ends the hold window: nothing more is coming")
	}
	if got := followUps(e); len(got) != 0 {
		t.Fatalf("Made with 0 items must give no follow-ups, got %q", got)
	}
	// A new turn starts from not-made again.
	e.s.clearSmartSuggestions(true)
	if e.s.sug.nextMade {
		t.Fatalf("clearing the suggestions must forget the answer")
	}

	// No suggester at all: the panel's own follow-ups are still there.
	e2 := newEnv(t)
	turn(e2)
	if e2.s.sug.nextMade {
		t.Fatalf("no model, nothing made")
	}
	if got := followUps(e2); len(got) == 0 {
		t.Fatalf("without a model's answer the panel keeps its local follow-ups")
	}
}
