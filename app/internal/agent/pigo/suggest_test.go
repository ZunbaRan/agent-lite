package pigo

import "testing"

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
