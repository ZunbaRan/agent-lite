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
