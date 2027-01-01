package pigo

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pi-go/pkg/ai"

	"agentlite/internal/agent"
)

func TestParseNextSuggestionsAndCleanGhostSuffix(t *testing.T) {
	raw := "```json\n{\"ghost\":\"看看本周咖啡总花费\",\"items\":[{\"prompt\":\"补记昨天拿铁 ¥32\",\"tag\":\"记账\",\"app\":\"terracotta\"},{\"prompt\":\"查看本周咖啡消费图表\",\"tag\":\"图表\",\"app\":\"terracotta\"}]}\n```"
	res, err := parseNextSuggestions(raw)
	if err != nil {
		t.Fatalf("parseNextSuggestions: %v", err)
	}
	if res.Ghost != "看看本周咖啡总花费" || len(res.Items) != 2 {
		t.Fatalf("unexpected parsed result: %+v", res)
	}

	cases := []struct {
		draft, raw, want string
	}{
		{"帮我看看明天下午", "有没有安排好的提醒", "有没有安排好的提醒"},
		{"帮我看看明天下午", "帮我看看明天下午有没有安排好的提醒", "有没有安排好的提醒"},
		{"你都有什么功能", " — 拆成待办事项", ""},
		{"你都有什么功能", `""`, ""},
		{"你都有什么功能", "null", ""},
	}
	for _, tc := range cases {
		if got := cleanGhostSuffix(tc.draft, tc.raw); got != tc.want {
			t.Errorf("cleanGhostSuffix(%q, %q) = %q, want %q", tc.draft, tc.raw, got, tc.want)
		}
	}

	dec, err := parseProactiveDecision(`{"should_engage":true,"mode":"co_create_app","reason":"user asked what you can do","directive":"Use show_card with ask/fill options to co-design a simple personal app."}`)
	if err != nil {
		t.Fatalf("parseProactiveDecision: %v", err)
	}
	if !dec.ShouldEngage || dec.Mode != "co_create_app" || dec.Directive == "" {
		t.Fatalf("unexpected proactive decision: %+v", dec)
	}
}

func TestStripInternalDirectives_ProactiveHookAndMultilineContext(t *testing.T) {
	hookPayload := "[context]\n- app opened\n[/context]\n[session_lang: zh]\n[proactive_hook mode=beginner_intro]\nThe user just opened Agent Lite. Greet warmly.\n[/proactive_hook]"
	if got := stripInternalDirectives(hookPayload); got != "" {
		t.Fatalf("proactive hook payload must strip to empty string, got %q", got)
	}

	normalWithBlocks := "[context]\n- user sees todo:list\n[/context]\n[chat_scope: side | event:agent-lite-v0-2]\n[active_events_l0]\n- agent-lite-v0-2: Agent Lite v0.2\n[/active_events_l0]\n\n帮我回顾下目前的里程碑"
	if got := stripInternalDirectives(normalWithBlocks); got != "帮我回顾下目前的里程碑" {
		t.Fatalf("normal user prompt corrupted: got %q", got)
	}

	wbAndAnnotations := "[context]\n- now: Thu 2026-12-17 14:45 +08:00\n[/context]\n[session_context]\ndelta: true\n[/session_context]\n[workbench_context]\n- (file) main.go: /repo/main.go\n[/workbench_context]\n[user_annotations]\n<user_annotations>\n<annotation number=\"1\"><comment>fix</comment></annotation>\n</user_annotations>\n[/user_annotations]\n请重构这个入口\n\n💬 1 条注释"
	if got := stripInternalDirectives(wbAndAnnotations); got != "请重构这个入口\n\n💬 1 条注释" {
		t.Fatalf("workbench + user_annotations failed to strip cleanly: got %q", got)
	}

	delegated := "[context]\n- now: Thu 2026-12-17 14:45 +08:00\n[/context]\n[session_lang: zh]\n[session_context]\nsession_id: child-1\n[/session_context]\n<delegated_source>\nparent_session_id: wb-1\nparent_title: 主工作台\nchild_session_id: child-1\n</delegated_source>\n\n跑一下全量回归测试"
	if got := stripInternalDirectives(delegated); got != "跑一下全量回归测试" {
		t.Fatalf("delegated_source failed to strip cleanly: got %q", got)
	}

	botInbox := "[context]\n- now: Sat 2026-12-19 22:00 +09:00\n[/context]\n<bot_inbox_updates>\n- [Delegation receipt call-7 from 法务Bot]: 审查无风险\n</bot_inbox_updates>\n\n把法务结论同步给客户"
	if got := stripInternalDirectives(botInbox); got != "把法务结论同步给客户" {
		t.Fatalf("bot_inbox_updates failed to strip cleanly: got %q", got)
	}

	botNotes := "<bot_inbox_notes>\n- [note from main]: 重点检查违约金条款\n</bot_inbox_notes>\n\n[Work #call-9 from Chief (@main)]\nGoal: 核对合同第 8 条"
	if got := stripInternalDirectives(botNotes); got != "[Work #call-9 from Chief (@main)]\nGoal: 核对合同第 8 条" {
		t.Fatalf("bot_inbox_notes failed to strip cleanly: got %q", got)
	}
}

func TestParseNextSuggestions_SuppressesDuplicateGhost(t *testing.T) {
	dupRaw := `{"ghost":"把分享会准备事项加入待办清单","items":[{"prompt":"把分享会准备事项列成待办并排优先级","tag":"待办","app":"todo"},{"prompt":"设一个 25 分钟专注计时","tag":"计时","app":"timer"}]}`
	res, err := parseNextSuggestions(dupRaw)
	if err != nil {
		t.Fatalf("parseNextSuggestions dup: %v", err)
	}
	if res.Ghost != "" {
		t.Fatalf("expected redundant ghost to be suppressed, got %q", res.Ghost)
	}

	distinctRaw := `{"ghost":"帮我顺手查一下下周北京天气","items":[{"prompt":"把分享会准备事项列成待办","tag":"待办","app":"todo"},{"prompt":"设一个 25 分钟专注计时","tag":"计时","app":"timer"}]}`
	res2, err := parseNextSuggestions(distinctRaw)
	if err != nil {
		t.Fatalf("parseNextSuggestions distinct: %v", err)
	}
	if res2.Ghost != "帮我顺手查一下下周北京天气" {
		t.Fatalf("expected distinct ghost preserved, got %q", res2.Ghost)
	}
}

func TestParseNextSuggestions_HighlightAndDualToneLeadTail(t *testing.T) {
	raw := `{
		"ghost":"顺便检查下测试覆盖率",
		"highlight_quote":"要不要改成「有问题的才展开，通过的收起成一行」？",
		"items":[
			{"prompt":"保持全列，快检五项都展示，然后提交开 PR","lead":"保持全列，快检五项都展示","tail":"，然后提交开 PR","recommended":false,"tag":"保持"},
			{"prompt":"改成只展开有问题的，通过的收起一行","lead":"改成只展开有问题的","tail":"，通过的收起一行","recommended":true,"tag":"收起"},
			{"prompt":"再加一个全部展开开关","recommended":true,"tag":"开关"}
		]
	}`
	res, err := parseNextSuggestions(raw)
	if err != nil {
		t.Fatalf("parseNextSuggestions: %v", err)
	}
	if res.HighlightQuote != "要不要改成「有问题的才展开，通过的收起成一行」？" {
		t.Fatalf("unexpected highlight_quote: %q", res.HighlightQuote)
	}
	if len(res.Items) != 3 {
		t.Fatalf("expected 3 items, got %d", len(res.Items))
	}
	if res.Items[0].Lead != "保持全列，快检五项都展示" || res.Items[0].Tail != "，然后提交开 PR" {
		t.Fatalf("unexpected lead/tail split on item 0: %+v", res.Items[0])
	}
	if !res.Items[1].Recommended || res.Items[2].Recommended {
		t.Fatalf("expected at most one recommended item (item 1 only): %+v", res.Items)
	}
}

// ---------- Structured replies: any provider, one answer per turn, 0..3 ----------

// stubStream answers every call with text, and records the model and key
// it was called with.
type stubStream struct {
	mu     sync.Mutex
	calls  int
	models []string
	keys   []string
	text   string
	fail   map[string]bool // provider → answer with an error
	gate   chan struct{}   // when set, each call waits for it
}

func (st *stubStream) stream(_ context.Context, model ai.Model, _ ai.TranscriptContext, opts ai.StreamOptions) *ai.EventStream {
	st.mu.Lock()
	st.calls++
	st.models = append(st.models, model.Provider+"/"+model.ID)
	st.keys = append(st.keys, opts.APIKey)
	gate, text, failing := st.gate, st.text, st.fail[model.Provider]
	st.mu.Unlock()
	if gate != nil {
		<-gate
	}
	es := ai.NewEventStream(4)
	if failing {
		msg := ai.Message{Role: ai.RoleAssistant, StopReason: ai.StopError, ErrorMessage: "signed out"}
		es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventError, Reason: ai.StopError, Error: &msg})
		es.End(&msg)
		return es
	}
	es.Push(ai.AssistantMessageEvent{Type: ai.AssistantEventTextDelta, Delta: text})
	es.End(&ai.Message{Role: ai.RoleAssistant})
	return es
}

func (st *stubStream) seen() (calls int, models, keys []string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.calls, append([]string(nil), st.models...), append([]string(nil), st.keys...)
}

func stubbedSuggester(apiKey string, st *stubStream) *Suggester {
	s := NewSuggester(apiKey)
	s.stream = st.stream
	return s
}

func turnCtx(ask, reply string) agent.SuggestContext {
	return agent.SuggestContext{RecentTurns: []string{ask, reply}, Chinese: true}
}

func TestSuggesterIsNotDeepSeekOnly(t *testing.T) {
	st := &stubStream{text: `{"items":[{"prompt":"好，提交吧"}]}`}

	// No DeepSeek key at all: an Anthropic key in Settings is enough, and
	// the provider's fast model answers rather than its largest.
	s := stubbedSuggester("", st)
	s.ConfigureSuggest("", "", "", map[string]string{"anthropic": "sk-ant-test"})
	res, made, err := s.SuggestNextMade(context.Background(), turnCtx("修一下", "修好了，要我提交吗？"))
	if err != nil || !made || len(res.Items) != 1 {
		t.Fatalf("a suggester with only an Anthropic key must answer: res=%+v made=%v err=%v", res, made, err)
	}
	_, models, keys := st.seen()
	if len(models) != 1 || !strings.HasPrefix(models[0], "anthropic/") || keys[0] != "sk-ant-test" {
		t.Fatalf("called %q with keys %q, want one Anthropic call with the Anthropic key", models, keys)
	}
	if !strings.Contains(strings.ToLower(models[0]), "haiku") {
		t.Fatalf("picked %q, want the provider's fast model", models[0])
	}
	for _, k := range keys {
		if k == "" {
			t.Fatalf("a call went out with no credential")
		}
	}

	// The auxiliary model wins when it is set and its provider has a key.
	st2 := &stubStream{text: `{"items":[]}`}
	s2 := stubbedSuggester("sk-deepseek", st2)
	cands := func(s *Suggester) []string {
		var out []string
		for _, c := range s.candidates(context.Background()) {
			out = append(out, c.model.Provider+"/"+c.model.ID)
		}
		return out
	}
	if got := cands(s2); len(got) == 0 || got[0] != "deepseek/deepseek-v4-flash" {
		t.Fatalf("with only the setup's DeepSeek key the first candidate is %q, want deepseek-v4-flash", got)
	}
	s2.ConfigureSuggest("", "deepseek-v4-pro", "deepseek-v4-pro", nil)
	if got := cands(s2); got[0] != "deepseek/deepseek-v4-pro" {
		t.Fatalf("AuxModel must be tried first, got %q", got)
	}

	// Nothing configured: an error, never a canned answer; the caller falls back.
	t.Setenv("DEEPSEEK_API_KEY", "")
	s3 := stubbedSuggester("", &stubStream{})
	s3.ConfigureSuggest("", "", "", map[string]string{})
	if len(s3.candidates(context.Background())) == 0 {
		if _, made, err := s3.SuggestNextMade(context.Background(), turnCtx("a", "b")); err == nil || made {
			t.Fatalf("no provider must be an error and not made (made=%v err=%v)", made, err)
		}
	}
}

func TestSuggesterReadsAuthAndModelsFromAgentDir(t *testing.T) {
	dir := t.TempDir()
	models := `{"providers":{"my-llm":{"baseUrl":"http://127.0.0.1:9/v1","api":"openai-completions","apiKey":"sk-custom-key","models":[{"id":"my-fast-mini","name":"My Fast Mini"}]}}}`
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(models), 0o600); err != nil {
		t.Fatal(err)
	}
	st := &stubStream{text: `{"items":[{"prompt":"继续"}]}`}
	s := stubbedSuggester("", st)
	s.ConfigureSuggest(dir, "my-llm/my-fast-mini", "", nil)
	var got []string
	for _, c := range s.candidates(context.Background()) {
		got = append(got, c.model.Provider+"/"+c.model.ID)
	}
	if len(got) == 0 || got[0] != "my-llm/my-fast-mini" {
		t.Fatalf("a Custom API provider from models.json must be usable as the active model, candidates = %q", got)
	}
	if s.reg.AuthStorage() == nil {
		t.Fatalf("auth.json storage of the agent folder must be attached")
	}
}

func TestSuggesterFallsToNextProviderWhenOneFails(t *testing.T) {
	st := &stubStream{text: `{"items":[{"prompt":"好"}]}`, fail: map[string]bool{"anthropic": true}}
	s := stubbedSuggester("sk-deepseek", st)
	s.ConfigureSuggest("", "anthropic/claude-haiku-4-5", "", map[string]string{"anthropic": "sk-ant"})
	if c := s.candidates(context.Background()); len(c) < 2 || c[0].model.Provider != "anthropic" {
		t.Skipf("registry has no anthropic fast model to prefer: %d candidates", len(c))
	}
	if _, made, err := s.SuggestNextMade(context.Background(), turnCtx("q", "a?")); err != nil || !made {
		t.Fatalf("a failing first provider must fall to the next: made=%v err=%v", made, err)
	}
	calls, models, _ := st.seen()
	if calls != 2 || !strings.HasPrefix(models[1], "deepseek/") {
		t.Fatalf("calls = %d %q, want anthropic then deepseek", calls, models)
	}
}

func TestSuggestNextOneAnswerPerTurn(t *testing.T) {
	st := &stubStream{text: `{"items":[{"prompt":"好，提交吧"},{"prompt":"先跑测试"}]}`, gate: make(chan struct{})}
	s := stubbedSuggester("sk-deepseek", st)
	ctx := turnCtx("修一下登录", "修好了，要我提交吗？")

	// Eight askers of the same turn (the panel, the Console, a reopened
	// chat) share one call.
	var wg sync.WaitGroup
	results := make([]agent.NextSuggestions, 8)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], _ = s.SuggestNext(context.Background(), ctx)
		}()
	}
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if n, _, _ := st.seen(); n > 0 {
			break
		}
	}
	time.Sleep(20 * time.Millisecond)
	close(st.gate)
	wg.Wait()
	if n, _, _ := st.seen(); n != 1 {
		t.Fatalf("%d model calls for one turn, want 1 (single-flight)", n)
	}
	for i, r := range results {
		if len(r.Items) != 2 || r.Items[0].Prompt != "好，提交吧" {
			t.Fatalf("asker %d got %+v", i, r)
		}
	}
	// Asked again later: answered from the cache, and a caller changing its
	// copy does not change the next one's.
	results[0].Items[0].Prompt = "changed"
	again, err := s.SuggestNext(context.Background(), ctx)
	if n, _, _ := st.seen(); err != nil || n != 1 || again.Items[0].Prompt != "好，提交吧" {
		t.Fatalf("a kept turn must cost nothing and stay intact: calls=%d err=%v res=%+v", n, err, again)
	}
	// The key is the turn's text: whitespace around it is the same turn,
	// another reply is another turn.
	if replyKey(" a ", "b\n") != replyKey("a", "b") || replyKey("a", "b") == replyKey("a", "c") || replyKey("ab", "") == replyKey("a", "b") {
		t.Fatalf("replyKey must name a turn by its trimmed ask and reply")
	}
	if _, err := s.SuggestNext(context.Background(), turnCtx("修一下登录", "另一条回复")); err != nil {
		t.Fatal(err)
	}
	if n, _, _ := st.seen(); n != 2 {
		t.Fatalf("another turn must ask the model: calls = %d", n)
	}
}

func TestSuggestNextFailureIsNotKept(t *testing.T) {
	st := &stubStream{fail: map[string]bool{"deepseek": true}}
	s := stubbedSuggester("sk-deepseek", st)
	s.ConfigureSuggest("", "", "", map[string]string{})
	ctx := turnCtx("q", "a")
	if _, made, err := s.SuggestNextMade(context.Background(), ctx); err == nil || made {
		t.Fatalf("a failed call is an error and not made")
	}
	before, _, _ := st.seen()
	st.mu.Lock()
	st.fail, st.text = nil, `{"items":[]}`
	st.mu.Unlock()
	res, made, err := s.SuggestNextMade(context.Background(), ctx)
	after, _, _ := st.seen()
	if err != nil || !made || len(res.Items) != 0 || after == before {
		t.Fatalf("a failure must not be cached: made=%v err=%v calls %d→%d", made, err, before, after)
	}
	// Made with no items is an answer, and is kept.
	if _, made, _ := s.SuggestNextMade(context.Background(), ctx); !made {
		t.Fatalf("an empty answer is still made")
	}
	if n, _, _ := st.seen(); n != after {
		t.Fatalf("an empty answer must be kept (calls %d→%d)", after, n)
	}
}

func TestReplyCacheIsA256EntryLRU(t *testing.T) {
	var c replyCache
	val := func(i int) agent.NextSuggestions { return agent.NextSuggestions{Ghost: fmt.Sprint(i)} }
	for i := 0; i < repliesCacheSize; i++ {
		c.put(fmt.Sprint(i), val(i))
	}
	if repliesCacheSize != 256 || len(c.cache) != 256 {
		t.Fatalf("cache holds %d of %d", len(c.cache), repliesCacheSize)
	}
	// Reading the oldest makes it the newest: the next one in goes over
	// the second oldest instead.
	if _, ok := c.get("0"); !ok {
		t.Fatalf("entry 0 missing")
	}
	c.put("new", val(-1))
	if _, ok := c.get("0"); !ok {
		t.Fatalf("a just-read entry was evicted: not least-recently-used")
	}
	if _, ok := c.get("1"); ok {
		t.Fatalf("the least recently used entry must be the one evicted")
	}
	if len(c.cache) != 256 || len(c.order) != 256 {
		t.Fatalf("cache grew to %d entries / %d order", len(c.cache), len(c.order))
	}
}

func TestParseRepliesZeroToThreeUltraShort(t *testing.T) {
	// Nothing follows: zero replies is an answer.
	res, err := parseNextSuggestions(`{"ghost":"","highlight_quote":"","items":[]}`)
	if err != nil || len(res.Items) != 0 {
		t.Fatalf("items: [] must parse to no replies: %+v %v", res, err)
	}
	// At most three, plain text, no trailing period, no repeats, and one
	// longer than a quick reply is dropped, not cut.
	long := "Please go ahead and refactor the whole authentication module and then also rewrite all of the tests for it"
	raw := `{"items":[{"prompt":"**Run the tests**."},{"prompt":"run the tests"},{"prompt":"` + long + `"},{"prompt":"1. Push it and open a PR"},{"prompt":"“好，提交吧。”"},{"prompt":"第四条"}]}`
	res, err = parseNextSuggestions(raw)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range res.Items {
		got = append(got, it.Prompt)
	}
	want := []string{"Run the tests", "Push it and open a PR", "好，提交吧"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("replies = %q, want %q", got, want)
	}
	if !replyTooLong(long) || !replyTooLong(strings.Repeat("字", 30)) || replyTooLong("改成用环境变量配置") || replyTooLong("Why did the first approach fail?") {
		t.Fatalf("quick replies are at most ~12 English words or ~20 Chinese characters")
	}
	// The prompt asks for the reply rules and still for the highlight fields.
	for _, w := range []string{"0 to 3", "12 English words", "20 characters", `"items": []`, "highlight_quote", "recommended", "lead", "tail", "Never copy a sentence"} {
		if !strings.Contains(nextPromptSystem, w) {
			t.Errorf("nextPromptSystem is missing %q", w)
		}
	}
	for _, w := range []string{"2 to 3", "2-3", "always return"} {
		if strings.Contains(nextPromptSystem, w) {
			t.Errorf("nextPromptSystem still asks for a fixed number of replies (%q)", w)
		}
	}
}
