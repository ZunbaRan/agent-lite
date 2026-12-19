package shell

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestWorkflowSolidifyAndSanitizedTraceExport(t *testing.T) {
	e := newEnv(t)

	fakeSk := "sk" + "-fakeUnitTestDeepSeekKey1234567890"
	fakeGH := "ghp" + "_fakeUnitTestGitHubToken123456789"
	fakeGL := "glpat" + "-fakeUnitTestGitLabToken987654321"
	fakeNtn := "ntn" + "_fakeUnitTestNotionToken99887766"
	fakeSlack := "xoxb" + "-0000000000-fakeUnitTestSlackToken"
	fakeLin := "lin_api" + "_fakeUnitTestLinearKey1234567890"
	fakeWeComKey := "fakewecomkey1234567890"
	fakeWeComURL := "https://qyapi.weixin.qq.com/cgi-bin/webhook/send?key=" + fakeWeComKey
	fakeJWT := "eyJhbGciOiJIUzI1NiJ9." + "fakeUnitTestPayload"

	// Seed a connector secret in ConnectorStore to ensure it never leaks into traces.
	if e.s.connStore != nil {
		_, _ = e.s.connStore.UpdateConfig("notion", map[string]string{
			"api_token": fakeNtn,
		})
		_, _ = e.s.connStore.Connect("notion", nil)
	}

	rawSecrets := []string{
		fakeSk,
		fakeGH,
		fakeGL,
		fakeNtn,
		fakeSlack,
		fakeLin,
		fakeWeComKey,
		fakeJWT,
	}

	// Seed active session turns containing secrets in both user message and tool step args.
	now := time.Now()
	e.s.chat.msgs = []*message{
		{
			id:        1,
			role:      roleUser,
			text:      "帮我拉取内网 GitLab MR 并同步到企业微信群，测试 token 是 " + fakeGL + " 和 " + fakeSk,
			createdAt: now.Add(-10 * time.Second),
		},
		{
			id:   2,
			role: roleStep,
			steps: []stepItem{
				{
					kind:   "tool",
					tool:   "connector_manage",
					doneL:  "Check gitlab & wechat connectors",
					args:   `{"action":"list","api_key":"` + fakeGH + `"}`,
					result: `{"status":"connected","auth":"Bearer ` + fakeJWT + `"}`,
					dur:    45 * time.Millisecond,
					done:   true,
				},
				{
					kind:   "tool",
					tool:   "connector_execute",
					doneL:  "Send WeCom summary",
					args:   `{"connector_id":"wechat","webhook":"` + fakeWeComURL + `","slack":"` + fakeSlack + `","linear":"` + fakeLin + `"}`,
					result: `{"ok":true}`,
					dur:    120 * time.Millisecond,
					done:   true,
				},
			},
		},
		{
			id:        3,
			role:      roleAgent,
			text:      "已完成内网 GitLab MR 巡检并将评审摘要推送至企业微信群。",
			model:     "deepseek-v4-flash",
			elapsed:   950 * time.Millisecond,
			createdAt: now,
		},
	}

	if !e.s.sessionHasUserTurn(mainSessionID) {
		t.Fatalf("expected sessionHasUserTurn(main) == true")
	}

	// 1. Export sanitized trace and verify zero secrets remain.
	outDir := t.TempDir()
	tracePath, err := e.s.ExportSanitizedSessionTrace(mainSessionID, outDir)
	if err != nil {
		t.Fatalf("ExportSanitizedSessionTrace: %v", err)
	}
	rawBytes, err := os.ReadFile(tracePath)
	if err != nil {
		t.Fatalf("read exported trace: %v", err)
	}
	bodyStr := string(rawBytes)
	for _, secret := range rawSecrets {
		if strings.Contains(bodyStr, secret) {
			t.Fatalf("exported trace leaked secret %q:\n%s", secret, bodyStr)
		}
	}

	var parsed SanitizedSessionTrace
	if err := json.Unmarshal(rawBytes, &parsed); err != nil {
		t.Fatalf("invalid trace JSON: %v", err)
	}
	if len(parsed.ToolChain) != 2 || parsed.ToolChain[0] != "connector_manage" || parsed.ToolChain[1] != "connector_execute" {
		t.Fatalf("unexpected ToolChain: %+v", parsed.ToolChain)
	}

	// 2. Solidify session as reusable personal SKILL.md and ensure secrets are scrubbed there too.
	sk, err := e.s.SolidifySessionAsSkill(mainSessionID)
	if err != nil {
		t.Fatalf("SolidifySessionAsSkill: %v", err)
	}
	if sk.ID == "" || !strings.Contains(sk.Content, "connector_manage") || !strings.Contains(sk.Content, "connector_execute") {
		t.Fatalf("unexpected solidified skill: %+v", sk)
	}
	if strings.Contains(sk.Content, fakeGL) || strings.Contains(sk.Content, fakeSk) {
		t.Fatalf("solidified SKILL.md leaked raw token:\n%s", sk.Content)
	}

	// 3. Solidify session as recurring FeedSource.
	src, err := e.s.SolidifySessionAsFeed(mainSessionID, "workday_morning")
	if err != nil {
		t.Fatalf("SolidifySessionAsFeed: %v", err)
	}
	if src.ID == "" || src.ScheduleID == "" {
		t.Fatalf("expected FeedSource with ScheduleID, got %+v", src)
	}
}
