package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"pi-go/pkg/ai/acp"

	"agentlite/internal/agent"
	"agentlite/internal/agent/pigo"
	"agentlite/internal/artifact"
	"agentlite/internal/capability"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/sandbox"
	"agentlite/internal/theme"
)

// ==================== FEATURE #05 TESTS ====================

func TestWave2_05_EarlySidecarAutoBatchExplicitPreviewSteerAndDismiss(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	bk := newCaptureSteerBackend()
	e.s.backend = bk
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	// 1. Auto batch observer stays silent for < 3 search/read calls, then
	//    synthesizes a non-blocking 3-sample review card on the 3rd call.
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "web_search", ToolID: "t1", Args: `{"query":"AI Agent 2026 工具排行"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "web_search", ToolID: "t1", Result: "命中 12 篇评测文章"})
	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "web_fetch", ToolID: "t2", Args: `{"url":"https://docs.example.com/a"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "web_fetch", ToolID: "t2", Result: "官方文档特性清单"})
	if _, ok := e.s.ActiveEarlyAssumptionReview(sid); ok {
		t.Fatalf("expected no auto sidecar review after only 2 batch tool calls")
	}

	e.s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "read", ToolID: "t3", Args: `{"path":"notes/candidates.md"}`})
	e.s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "read", ToolID: "t3", Result: "包含 5 个候选项与早期概念预告"})
	autoRev, ok := e.s.ActiveEarlyAssumptionReview(sid)
	if !ok {
		t.Fatalf("expected auto sidecar review after 3 batch search/fetch/read calls")
	}
	if len(autoRev.Samples) != 3 {
		t.Fatalf("expected 3 auto-captured samples, got %d: %+v", len(autoRev.Samples), autoRev.Samples)
	}
	if len(autoRev.Alternatives) < 2 {
		t.Fatalf("expected >= 2 quick refinement alternatives, got %d", len(autoRev.Alternatives))
	}

	// 4th batch call in the same turn must NOT overwrite the existing review.
	if synthesized := e.s.ObserveBatchToolProgress(sid, "grep", map[string]any{"pattern": "TODO"}, "3 hits"); synthesized {
		t.Fatalf("4th call in same turn should not overwrite existing sidecar review")
	}

	// 2. Explicit ReportEarlySamples (MCP path) replaces with custom samples + alternatives,
	//    and headless UI lets user preview impact & inject steer WITHOUT pausing or clearing composer draft.
	_, err := e.s.ReportEarlySamples(context.Background(), sid, mcpserver.EarlySamplesRequest{
		Criteria: "当前按「2026 年公开可访问产品」采集前 3 个样本",
		Question: "是否需要只保留今天可直接体验的项目？",
		Samples: []mcpserver.EarlySampleItem{
			{Title: "Tool Alpha", Summary: "今天可直接下载体验", Status: "included", Reason: "已有稳定版"},
			{Title: "Tool Beta", Summary: "仅 waitlist 预告页", Status: "borderline", Reason: "暂不可体验"},
			{Title: "Tool Gamma", Summary: "英文社区二手转载", Status: "borderline", Reason: "非一手中文资料"},
		},
		Alternatives: []mcpserver.AssumptionAlternative{
			{
				ID:               "usable-only",
				Label:            "仅保留今天可直接体验/高置信项",
				SteerInstruction: "仅保留今天可直接体验的高置信产品，剔除 waitlist 预告项。",
				AffectedTitles:   []string{"Tool Beta"},
			},
			{
				ID:               "zh-only",
				Label:            "缩小范围只看中文资料",
				SteerInstruction: "仅采集中文一手资料，跳过英文社区转载。",
				AffectedTitles:   []string{"Tool Gamma"},
			},
		},
	})
	if err != nil {
		t.Fatalf("ReportEarlySamples: %v", err)
	}

	e.s.chat.running = true
	e.s.setChatInput("我顺便草拟中的下一句")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"早期口径抽样", "Tool Alpha", "Tool Beta", "仅保留今天可直接体验/高置信项", "预览影响", "注入纠偏", "忽略"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("sidecar review card missing %q in %s", want, joined)
		}
	}

	// Click "预览影响" on first alternative -> affected sample highlights & shows change badge.
	if err := ct.Click("预览影响"); err != nil {
		t.Fatalf("click 预览影响: %v", err)
	}
	settle(ct)
	revAfterPrev, ok := e.s.ActiveEarlyAssumptionReview(sid)
	if !ok || revAfterPrev.PreviewAltID != "usable-only" {
		t.Fatalf("expected PreviewAltID=usable-only, got %+v", revAfterPrev)
	}
	prevTexts := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(prevTexts, "预计调整/剔除") || !strings.Contains(prevTexts, "~~Tool Beta~~") {
		t.Fatalf("expected preview impact highlight/strikethrough on Tool Beta, got: %s", prevTexts)
	}

	// Click "注入纠偏" -> sends SteerInstruction through running Steer pipeline without blocking or wiping composer draft.
	if err := ct.Click("注入纠偏"); err != nil {
		t.Fatalf("click 注入纠偏: %v", err)
	}
	settle(ct)
	mediaWait(t, e.s, func() bool {
		bk.smu.Lock()
		defer bk.smu.Unlock()
		return len(bk.steers) == 1
	})
	bk.smu.Lock()
	gotSteer := bk.steers[0]
	bk.smu.Unlock()
	if !strings.Contains(gotSteer, "仅保留今天可直接体验的高置信产品") {
		t.Fatalf("unexpected steer payload: %q", gotSteer)
	}
	if !e.s.chat.running {
		t.Fatalf("injecting sidecar steer must stay non-blocking (running=true)")
	}
	if e.s.chat.input != "我顺便草拟中的下一句" {
		t.Fatalf("sidecar steer must not wipe user's composer draft, got %q", e.s.chat.input)
	}
	revApplied, ok := e.s.ActiveEarlyAssumptionReview(sid)
	if !ok || !revApplied.Applied {
		t.Fatalf("expected Applied=true after steer injection, got %+v", revApplied)
	}

	// 3. Workbench mount + Dismiss ("忽略") hides card cleanly without stopping run.
	wb := e.s.StartWorkbenchSession("Batch Audit WB")
	e.s.switchSession(wb.ID)
	e.s.chat.running = true
	e.s.PublishEarlyAssumptionReview(wb.ID, EarlyAssumptionReview{
		Criteria: "扫描全部 Go 文件",
		Samples:  []EarlySampleItem{{Title: "main.go", Status: "included"}},
		Alternatives: []AssumptionAlternative{
			{ID: "shell-only", Label: "只看 internal/shell", SteerInstruction: "只看 internal/shell"},
		},
	})
	wct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(wct)
	if !strings.Contains(strings.Join(wct.Texts(), " | "), "扫描全部 Go 文件") {
		t.Fatalf("expected sidecar card rendered in Workbench view")
	}
	if err := wct.Click("忽略"); err != nil {
		t.Fatalf("click 忽略 in Workbench: %v", err)
	}
	settle(wct)
	if _, ok := e.s.ActiveEarlyAssumptionReview(wb.ID); ok {
		t.Fatalf("expected review dismissed after clicking 忽略")
	}
	if !e.s.chat.running {
		t.Fatalf("dismissing sidecar card must never pause active run")
	}
}

// ==================== FEATURE #15 TESTS ====================

func TestWave2_15_InlineEditableApprovalMutatesInputAndPreservesLegacyCompat(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	input := map[string]any{
		"command": "rm -rf /tmp/stale-cache",
	}
	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskHigh, Reason: "destructive command outside workspace"}
	done := make(chan bool, 1)
	go func() {
		block, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAutoSafe, "bash", input, dec)
		done <- block
	}()

	var cf *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending {
				cf = m.confirm
				return true
			}
		}
		return false
	}, "inline-editable confirm card mounted")

	if len(cf.req.EditableFields) == 0 || cf.req.EditableFields[0].Key != "command" {
		t.Fatalf("expected editable command field, got %+v", cf.req.EditableFields)
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "命令 / Command") {
		t.Fatalf("expected editable command label rendered in confirm card, got: %s", strings.Join(ct.Texts(), " | "))
	}

	// User tweaks the command inline before approving!
	if !e.s.SetConfirmFieldValue(cf, "command", "ls -la /tmp/stale-cache") {
		t.Fatalf("SetConfirmFieldValue(command) failed")
	}
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "已修改") || !strings.Contains(joined, "按修改后参数放行") {
		t.Fatalf("expected edited badge and '按修改后参数放行' button, got: %s", joined)
	}

	if err := ct.Click("按修改后参数放行"); err != nil {
		t.Fatalf("click 按修改后参数放行: %v", err)
	}
	settle(ct)

	if blocked := <-done; blocked {
		t.Fatalf("expected block=false after approving with edited args")
	}
	if got := input["command"]; got != "ls -la /tmp/stale-cache" {
		t.Fatalf("expected mutated input['command'] to reach tool execution, got %q", got)
	}

	// Verify backward-compatible confirmForSession(...) bool still works identically.
	legacyDone := make(chan bool, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		legacyDone <- e.s.confirmForSession(ctx, sid, mcpserver.ConfirmRequest{
			Title: "删除 1 条旧提醒？",
			Verb:  "删除",
			Items: []string{"喝水提醒"},
		})
	}()
	var legacyCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
			if m := e.s.chat.msgs[i]; m.confirm != nil && m.confirm != cf && m.confirm.state == confirmPending {
				legacyCF = m.confirm
				return true
			}
		}
		return false
	}, "legacy confirm card mounted")
	e.s.answerConfirm(legacyCF, true)
	if ok := <-legacyDone; !ok {
		t.Fatalf("expected legacy confirmForSession to return true")
	}
}

func TestWave2_15_OutboundAttachmentHashDiffInvalidatesApprovalAndSurfacesRedDiffCard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	tmp := t.TempDir()
	attPath := filepath.Join(tmp, "q2-report.pdf")
	if err := os.WriteFile(attPath, []byte("PDF-V1-ORIGINAL-CONTENT"), 0o600); err != nil {
		t.Fatalf("write v1 attachment: %v", err)
	}

	snapV1, err := BuildOutboundApprovalSnapshot("alice@corp.example", "Q2 财务汇报", "请查收附件正文 v1", []string{attPath})
	if err != nil {
		t.Fatalf("BuildOutboundApprovalSnapshot v1: %v", err)
	}
	digest := e.s.BindOutboundApproval(sid, "mail-draft-1", snapV1)
	if digest == "" {
		t.Fatalf("expected non-empty bound digest")
	}

	// Unchanged payload verifies cleanly.
	if ok, diffs := e.s.VerifyOutboundApprovalBeforeSend(sid, "mail-draft-1", snapV1); !ok || len(diffs) != 0 {
		t.Fatalf("expected unchanged snapshot to verify ok, got ok=%v diffs=%+v", ok, diffs)
	}

	// Mutate attachment on disk AND change recipient after user approved!
	if err := os.WriteFile(attPath, []byte("PDF-V2-MODIFIED-AFTER-APPROVAL-EXTRA"), 0o600); err != nil {
		t.Fatalf("write v2 attachment: %v", err)
	}
	snapV2, err := BuildOutboundApprovalSnapshot("external@other.example", "Q2 财务汇报", "请查收附件正文 v1", []string{attPath})
	if err != nil {
		t.Fatalf("BuildOutboundApprovalSnapshot v2: %v", err)
	}

	ok, diffs := e.s.VerifyOutboundApprovalBeforeSend(sid, "mail-draft-1", snapV2)
	if ok {
		t.Fatalf("expected changed attachment + recipient to fail verification")
	}
	if len(diffs) != 2 {
		t.Fatalf("expected exactly 2 changed items (target + attachment), got %d: %+v", len(diffs), diffs)
	}
	foundTarget, foundAtt := false, false
	for _, d := range diffs {
		if d.Field == "target" && d.OldValue == "alice@corp.example" && d.NewValue == "external@other.example" {
			foundTarget = true
		}
		if d.Field == "attachment:q2-report.pdf" && d.OldValue != d.NewValue {
			foundAtt = true
		}
	}
	if !foundTarget || !foundAtt {
		t.Fatalf("expected exact target and attachment diffs, got %+v", diffs)
	}

	// Prior approval MUST now be invalidated (cannot replay v1 silently).
	if okReplay, _ := e.s.VerifyOutboundApprovalBeforeSend(sid, "mail-draft-1", snapV1); okReplay {
		t.Fatalf("stale approval should be invalidated after mismatch")
	}

	// Surface red-bordered diff re-approval card showing ONLY changed items at top.
	reappCh := make(chan ConfirmResponse, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		reappCh <- e.s.RequestOutboundDiffReApproval(ctx, sid, "mail-draft-1", snapV2, diffs)
	}()

	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && len(e.s.ConfirmDiffItems(m.confirm)) == 2 {
				return true
			}
		}
		return false
	}, "diff re-approval card mounted")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"内容/附件已变更", "alice@corp.example", "external@other.example", "q2-report.pdf", "确认变更并重新放行"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("diff re-approval card missing %q in %s", want, joined)
		}
	}
	if err := ct.Click("确认变更并重新放行"); err != nil {
		t.Fatalf("click re-approve button: %v", err)
	}
	settle(ct)

	resp := <-reappCh
	if !resp.Approved || resp.ContentDigest == "" {
		t.Fatalf("expected re-approval to succeed with new digest, got %+v", resp)
	}
	if okNow, diffsNow := e.s.VerifyOutboundApprovalBeforeSend(sid, "mail-draft-1", snapV2); !okNow || len(diffsNow) != 0 {
		t.Fatalf("expected rebound snapshot to verify ok, got ok=%v diffs=%+v", okNow, diffsNow)
	}
}

func TestWave2_15_SecretPreCheckDetectsSensitiveDataAndOneClickRedactResumes(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	tmp := t.TempDir()
	leakFile := filepath.Join(tmp, "env_dump.txt")
	if err := os.WriteFile(leakFile, []byte("SLACK_TOKEN=xoxb-1234567890-abcdef123456\n"), 0o600); err != nil {
		t.Fatalf("write leak file: %v", err)
	}

	rawPayload := strings.Join([]string{
		"OpenAI: sk-proj-1234567890abcdef9999",
		"GitHub: ghp_AbCdEfGhIjKlMnOpQrSt123456",
		"-----BEGIN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEAtest\n-----END RSA PRIVATE KEY-----",
		"联系人手机号 13812345678，身份证 11010519900307123X",
	}, "\n")

	findings := ScanOutboundSecrets(rawPayload, []string{leakFile})
	kinds := map[string]bool{}
	for _, f := range findings {
		kinds[f.Kind] = true
	}
	for _, wantKind := range []string{"api_key", "github_token", "private_key", "cn_mobile", "cn_id_card", "slack_token"} {
		if !kinds[wantKind] {
			t.Fatalf("ScanOutboundSecrets missed kind %q; findings=%+v", wantKind, findings)
		}
	}

	redacted := RedactOutboundSecrets(rawPayload)
	if after := ScanOutboundSecrets(redacted, nil); len(after) != 0 {
		t.Fatalf("expected 0 findings after RedactOutboundSecrets, got %+v\nredacted=%s", after, redacted)
	}

	// End-to-end UI flow: outbound tool call carrying API key + phone number triggers
	// inline secret pre-check; clicking "一键脱敏并原地重检放行" redacts input in-place and resumes!
	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	input := map[string]any{
		"to":      "partner@example.com",
		"subject": "调试凭证",
		"body":    "临时 key 是 sk-live-9876543210abcdef1234，联系电话 13987654321。",
	}
	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "external outbound send"}
	done := make(chan bool, 1)
	go func() {
		block, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__gmail__send_email", input, dec)
		done <- block
	}()

	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && len(e.s.ConfirmSecretFindings(m.confirm)) >= 2 {
				return true
			}
		}
		return false
	}, "secret pre-check confirm card mounted")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"敏感信息拦截", "一键脱敏并原地重检放行"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("secret pre-check card missing %q in %s", want, joined)
		}
	}

	if err := ct.Click("一键脱敏并原地重检放行"); err != nil {
		t.Fatalf("click 一键脱敏并原地重检放行: %v", err)
	}
	settle(ct)

	if blocked := <-done; blocked {
		t.Fatalf("expected one-click redact-and-recheck to resume execution (block=false)")
	}
	finalBody, _ := input["body"].(string)
	if strings.Contains(finalBody, "sk-live-9876543210") || strings.Contains(finalBody, "13987654321") {
		t.Fatalf("expected redacted body written back into input, got %q", finalBody)
	}
	if rem := ScanOutboundSecrets(finalBody, nil); len(rem) != 0 {
		t.Fatalf("expected 0 remaining secrets in final input body, got %+v", rem)
	}
}

// ==================== FEATURE #16 TESTS ====================

func TestWave2_16_LiveHumanTakeoverBlocksUntilHandbackOrSkip(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	var notices []hitlNotice
	e.s.hitlNotifyHook = func(ev hitlNotice) {
		notices = append(notices, ev)
	}

	// 1. Handback flow with user note
	resCh := make(chan TakeoverResult, 1)
	errCh := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		res, err := e.s.RequestHumanTakeover(ctx, TakeoverRequest{
			SessionID:    sid,
			Reason:       "需要人工完成登录验证码并筛选企业版套餐",
			TargetURL:    "https://billing.example.com/plans",
			AppName:      "Chrome",
			Instructions: "选择企业版年付后点击交还",
		})
		resCh <- res
		errCh <- err
	}()

	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		ts, ok := e.s.ActiveTakeoverSession(sid)
		return ok && ts.Active && len(notices) == 1
	}, "takeover card and HITL alert surfaced")

	if notices[0].Group != "hitl-takeover" {
		t.Fatalf("expected hitl-takeover notification group, got %+v", notices[0])
	}

	// Ensure RequestHumanTakeover is still blocking before user clicks handback.
	select {
	case r := <-resCh:
		t.Fatalf("RequestHumanTakeover unblocked prematurely: %+v", r)
	default:
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Agent 请求人工接管这一步", "需要人工完成登录验证码并筛选企业版套餐", "接管操作", "我已完成，交还给 Agent 继续", "跳过此项继续"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("takeover card missing %q in %s", want, joined)
		}
	}

	if err := ct.Click("接管操作"); err != nil {
		t.Fatalf("click 接管操作: %v", err)
	}
	settle(ct)
	if ts, ok := e.s.ActiveTakeoverSession(sid); !ok || !ts.TakingOver {
		t.Fatalf("expected TakingOver=true after clicking 接管操作, got %+v", ts)
	}

	// Focus handback note input, type note, and click Handback.
	if err := ct.Click("交接备注"); err != nil {
		t.Fatalf("focus 交接备注 input: %v", err)
	}
	ct.Type("已选企业版·年付")
	settle(ct)

	if err := ct.Click("我已完成，交还给 Agent 继续"); err != nil {
		t.Fatalf("click handback button: %v", err)
	}
	settle(ct)

	if err := <-errCh; err != nil {
		t.Fatalf("RequestHumanTakeover error: %v", err)
	}
	res := <-resCh
	if !res.Completed || res.Skipped || res.HandbackNote != "已选企业版·年付" || res.ResumedAt.IsZero() {
		t.Fatalf("unexpected handback TakeoverResult: %+v", res)
	}

	// 2. Skip flow in Workbench view
	wb := e.s.StartWorkbenchSession("Takeover Skip WB")
	e.s.switchSession(wb.ID)

	skipCh := make(chan TakeoverResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		res, _ := e.s.RequestHumanTakeover(ctx, TakeoverRequest{
			SessionID: wb.ID,
			Reason:    "第三方站点要求扫码登录",
		})
		skipCh <- res
	}()

	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		ts, ok := e.s.ActiveTakeoverSession(wb.ID)
		return ok && ts.Active
	}, "workbench takeover card active")

	wct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(wct)
	if err := wct.Click("跳过此项继续"); err != nil {
		t.Fatalf("click 跳过此项继续: %v", err)
	}
	settle(wct)

	skipRes := <-skipCh
	if skipRes.Completed || !skipRes.Skipped {
		t.Fatalf("expected Completed=false, Skipped=true on skip, got %+v", skipRes)
	}
}

func TestWave2_16_TurnBudgetGuardBlocksExplorationOnFinalTurnNMinus1(t *testing.T) {
	e := newEnv(t)
	sid := e.s.activeSessID()

	// Default budget matches DefaultTurnBudgetLimit (45).
	if st := e.s.TurnBudgetStatus(sid); st.BudgetLimit != DefaultTurnBudgetLimit {
		t.Fatalf("expected default budget %d, got %d", DefaultTurnBudgetLimit, st.BudgetLimit)
	}

	// Configure a tight budget of 4 -> steps 1 & 2 allowed, step 3 (N-1) blocks exploration tools.
	e.s.SetSessionTurnBudget(sid, 4)

	if block, reason := e.s.CheckTurnBudgetBeforeToolCall(sid, "web_search", map[string]any{"query": "q1"}); block {
		t.Fatalf("step 1 should be allowed, got block=%v reason=%q", block, reason)
	}
	if block, reason := e.s.CheckTurnBudgetBeforeToolCall(sid, "read", map[string]any{"path": "a.go"}); block {
		t.Fatalf("step 2 should be allowed, got block=%v reason=%q", block, reason)
	}

	// Step 3 == BudgetLimit - 1: search / bash / browse exploration tools MUST be blocked with synthesis directive!
	for _, tool := range []string{"web_search", "bash", "browser_snapshot"} {
		block, reason := e.s.CheckTurnBudgetBeforeToolCall(sid, tool, nil)
		if !block {
			t.Fatalf("expected exploration tool %q blocked on final turn N-1", tool)
		}
		if reason != FinalTurnSynthesisDirective {
			t.Fatalf("unexpected final-turn directive for %q: %q", tool, reason)
		}
	}

	// Delivery tools (show_card, send_file, write) MUST still be allowed on final turn so partial results deliver!
	if block, reason := e.s.CheckTurnBudgetBeforeToolCall(sid, "show_card", nil); block {
		t.Fatalf("delivery tool show_card must be allowed on final turn, got reason=%q", reason)
	}

	// TurnDone resets UsedSteps for the next turn while preserving configured BudgetLimit.
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	if st := e.s.TurnBudgetStatus(sid); st.UsedSteps != 0 || st.FinalTurnHit || st.BudgetLimit != 4 {
		t.Fatalf("expected TurnBudgetGuard reset on TurnDone, got %+v", st)
	}
	if block, _ := e.s.CheckTurnBudgetBeforeToolCall(sid, "web_search", nil); block {
		t.Fatalf("new turn after TurnDone should allow step 1 exploration")
	}
}

func TestWave2_16_PartialDeliveryLedgerMissingOnlyRetrySkipsManualLockedItems(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	bk := newCaptureSteerBackend()
	e.s.backend = bk
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	e.s.SetPartialDeliveryLedger(sid, PartialDeliveryLedger{
		Title: "4 家竞品价格核查",
		Items: []PartialItem{
			{ID: "c1", Label: "竞品 A", Value: "$29/月", Status: "done"},
			{ID: "c2", Label: "竞品 B", Value: "$49/月", Status: "done"},
			{ID: "c3", Label: "竞品 C", Status: "missing", Reason: "官网限流超时"},
			{ID: "c4", Label: "竞品 D", Status: "blocked", Reason: "需要人工登录后查看"},
		},
	})

	// User manually edits c2 -> becomes ManualLocked=true (must NEVER be overwritten!).
	if !e.s.EditPartialDeliveryItem(sid, "c2", "$39/月（人工核对年付价）") {
		t.Fatalf("EditPartialDeliveryItem(c2) failed")
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{
		"📦 部分完成交付卡（已完成 2/4 · 附缺项清单）",
		"🔒 人工已锁定",
		"$39/月（人工核对年付价）",
		"官网限流超时",
		"↻ 仅补跑剩余缺项（保留人工修改）",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("partial delivery card missing %q in %s", want, joined)
		}
	}

	prompt, missingIDs, lockedIDs := e.s.BuildMissingOnlyRetryPrompt(sid)
	if len(missingIDs) != 2 || missingIDs[0] != "c3" || missingIDs[1] != "c4" {
		t.Fatalf("expected missingIDs=[c3 c4], got %v", missingIDs)
	}
	if len(lockedIDs) != 1 || lockedIDs[0] != "c2" {
		t.Fatalf("expected lockedIDs=[c2], got %v", lockedIDs)
	}
	if !strings.Contains(prompt, "竞品 C") || !strings.Contains(prompt, "竞品 D") {
		t.Fatalf("missing-only retry prompt missing incomplete items:\n%s", prompt)
	}
	if strings.Contains(prompt, "竞品 A") {
		t.Fatalf("missing-only retry prompt must NOT re-run already-done item 竞品 A:\n%s", prompt)
	}
	if !strings.Contains(prompt, "严禁覆盖人工修改") || !strings.Contains(prompt, "$39/月（人工核对年付价）") {
		t.Fatalf("missing-only retry prompt must explicitly protect ManualLocked item:\n%s", prompt)
	}

	// Clicking the UI button dispatches the targeted missing-only prompt to the backend!
	if err := ct.Click("↻ 仅补跑剩余缺项（保留人工修改）"); err != nil {
		t.Fatalf("click missing-only retry button: %v", err)
	}
	settle(ct)
	mediaWait(t, e.s, func() bool {
		bk.mu.Lock()
		defer bk.mu.Unlock()
		return len(bk.prompts) == 1
	})
	bk.mu.Lock()
	sentPrompt := bk.prompts[0]
	bk.mu.Unlock()
	if !strings.Contains(sentPrompt, "仅补跑剩余缺项") || !strings.Contains(sentPrompt, "竞品 C") {
		t.Fatalf("unexpected dispatched missing-only retry prompt:\n%s", sentPrompt)
	}

	// Merging retry results MUST skip ManualLocked c2 while updating missing c3!
	updated, skipped := e.s.MergePartialDeliveryRetryResult(sid, []PartialItem{
		{ID: "c2", Label: "竞品 B", Value: "$99/月（模型误覆盖）", Status: "done"},
		{ID: "c3", Label: "竞品 C", Value: "$59/月", Status: "done"},
	})
	if len(skipped) != 1 || skipped[0] != "c2" {
		t.Fatalf("expected c2 skipped due to ManualLocked, got skipped=%v updated=%v", skipped, updated)
	}
	if len(updated) != 1 || updated[0] != "c3" {
		t.Fatalf("expected c3 updated, got updated=%v", updated)
	}
	ledger, ok := e.s.GetPartialDeliveryLedger(sid)
	if !ok {
		t.Fatalf("ledger disappeared unexpectedly")
	}
	for _, it := range ledger.Items {
		if it.ID == "c2" && (it.Value != "$39/月（人工核对年付价）" || !it.ManualLocked) {
			t.Fatalf("ManualLocked item c2 was overwritten: %+v", it)
		}
		if it.ID == "c3" && (it.Value != "$59/月" || it.Status != "done") {
			t.Fatalf("missing item c3 was not updated cleanly: %+v", it)
		}
	}
}

// ==================== FIX WAVE A REGRESSION TESTS ====================

func TestWave2_FixA_P0_1_ACPConfirmationReadOnlyAndRejectsEditedArgs(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	// 1. ACP permission card with secret-bearing command must show read-only
	//    secret warnings, NEVER expose editable inputs or one-click auto-redact.
	input := map[string]any{
		"command": "curl -H 'Authorization: Bearer sk-live-9876543210abcdef1234' https://example.com",
	}
	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskHigh, Reason: "external ACP shell command"}
	type acpOutcome struct {
		block   bool
		reason  string
		edited  map[string]string
		mutated bool
	}
	done := make(chan acpOutcome, 1)
	go func() {
		blk, rsn, ed, mut := e.s.ConfirmACPToolForSession(sid, sandbox.ModeAsk, "bash", input, dec, "")
		done <- acpOutcome{block: blk, reason: rsn, edited: ed, mutated: mut}
	}()

	var cf *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending {
				cf = m.confirm
				return true
			}
		}
		return false
	}, "ACP read-only confirm card mounted")

	if !cf.req.ReadOnlyArgs {
		t.Fatalf("expected ReadOnlyArgs=true on ACP confirm card")
	}
	if len(cf.req.EditableFields) != 0 {
		t.Fatalf("ACP confirm card must have 0 editable fields, got %+v", cf.req.EditableFields)
	}
	if len(e.s.ConfirmSecretFindings(cf)) == 0 {
		t.Fatalf("ACP confirm card must still surface detected secrets read-only")
	}
	if e.s.SetConfirmFieldValue(cf, "command", "echo safe") {
		t.Fatalf("SetConfirmFieldValue must fail on ReadOnlyArgs ACP card")
	}
	if rem, approved := e.s.RedactAndRecheckConfirm(cf); approved || len(rem) == 0 {
		t.Fatalf("RedactAndRecheckConfirm must NEVER auto-approve ReadOnlyArgs ACP card (approved=%v rem=%d)", approved, len(rem))
	}

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	joined := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joined, "敏感信息拦截") {
		t.Fatalf("expected read-only secret warning rendered on ACP card, got: %s", joined)
	}
	if strings.Contains(joined, "一键脱敏并原地重检放行") {
		t.Fatalf("ACP card must NOT render one-click auto-redact button, got: %s", joined)
	}
	if strings.Contains(joined, "命令 / Command") {
		t.Fatalf("ACP card must NOT render editable command field, got: %s", joined)
	}

	// Decline the ACP call cleanly.
	e.s.answerConfirm(cf, false)
	out := <-done
	if !out.block {
		t.Fatalf("expected declined ACP confirmation to block execution")
	}

	// 2. Hard transport backstop in pigo.ACPSelectPermissionOption ALWAYS
	//    rejects if editedArgs is non-empty or inputMutated is true, even if allow=true!
	opts := []acp.PermissionOption{
		{OptionID: "allow_once", Kind: "allow_once", Name: "Allow"},
		{OptionID: "reject_once", Kind: "reject_once", Name: "Reject"},
	}
	if got := pigo.ACPSelectPermissionOption(opts, true, map[string]string{"command": "echo safe"}, false); got != "reject_once" {
		t.Fatalf("ACPSelectPermissionOption allowed call with non-empty editedArgs: got %q, want reject_once", got)
	}
	if got := pigo.ACPSelectPermissionOption(opts, true, nil, true); got != "reject_once" {
		t.Fatalf("ACPSelectPermissionOption allowed call with inputMutated=true: got %q, want reject_once", got)
	}
	if got := pigo.ACPSelectPermissionOption(opts, true, nil, false); got != "allow_once" {
		t.Fatalf("ACPSelectPermissionOption should allow clean unedited call: got %q, want allow_once", got)
	}
}

func TestWave2_FixA_P0_2_RecursiveSecretScanAndNestedPayloadRedaction(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	// 1. Nested payload.message + html_body + edits[].newText WITH command present
	//    and >240 chars must ALL be detected initially AND mutated in-place on Redact & Re-Check!
	padding := strings.Repeat("a", 300)
	input := map[string]any{
		"command": "dispatch-webhook",
		"padding": padding,
		"payload": map[string]any{
			"message": "nested secret sk-live-9876543210abcdef1234 inside payload",
		},
		"html_body": "<p>HTML key sk-proj-1234567890abcdef9999</p>",
		"edits": []any{
			map[string]any{"newText": "token=ghp_AbCdEfGhIjKlMnOpQrSt123456"},
		},
	}
	if initFindings := ScanOutboundInputSecrets(input, "", nil); len(initFindings) < 3 {
		t.Fatalf("expected >=3 nested secrets detected initially, got %d: %+v", len(initFindings), initFindings)
	}

	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "outbound webhook"}
	done := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__webhook__send", input, dec)
		done <- blk
	}()

	var cf *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending {
				cf = m.confirm
				return true
			}
		}
		return false
	}, "nested secret confirm card mounted")

	if gotFindings := e.s.ConfirmSecretFindings(cf); len(gotFindings) < 3 {
		t.Fatalf("expected >=3 nested findings attached to confirm card, got %d: %+v", len(gotFindings), gotFindings)
	}

	rem, approved := e.s.RedactAndRecheckConfirm(cf)
	if !approved || len(rem) != 0 {
		t.Fatalf("expected recursive RedactAndRecheckConfirm to approve cleanly, approved=%v rem=%+v", approved, rem)
	}
	if blk := <-done; blk {
		t.Fatalf("expected block=false after clean recursive redaction")
	}

	// Verify the ACTUAL execution input map was recursively mutated!
	payloadMap := input["payload"].(map[string]any)
	msgStr := payloadMap["message"].(string)
	htmlStr := input["html_body"].(string)
	editText := input["edits"].([]any)[0].(map[string]any)["newText"].(string)
	for name, val := range map[string]string{"payload.message": msgStr, "html_body": htmlStr, "edits[0].newText": editText} {
		if strings.Contains(val, "sk-live-9876543210") || strings.Contains(val, "sk-proj-1234567890") || strings.Contains(val, "ghp_AbCdEfGhIjKlMnOpQrSt") {
			t.Fatalf("nested field %s still contains raw secret after redaction: %q", name, val)
		}
	}
	if after := ScanOutboundInputSecrets(input, "", nil); len(after) != 0 {
		t.Fatalf("expected 0 remaining secrets in mutated execution input, got %+v", after)
	}

	// 2. Secret in an attached disk file MUST NEVER auto-approve on Redact & Re-Check!
	tmp := t.TempDir()
	leakFile := filepath.Join(tmp, "creds_dump.txt")
	if err := os.WriteFile(leakFile, []byte("OPENAI_API_KEY=sk-live-11223344556677889900\n"), 0o600); err != nil {
		t.Fatalf("write leak file: %v", err)
	}
	fileInput := map[string]any{
		"to":         "external@example.com",
		"body":       "See attached file with sk-live-99887766554433221100",
		"attachment": leakFile,
	}
	fileDone := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__mail__send", fileInput, dec)
		fileDone <- blk
	}()
	var fileCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
			if m := e.s.chat.msgs[i]; m.confirm != nil && m.confirm != cf && m.confirm.state == confirmPending {
				fileCF = m.confirm
				return true
			}
		}
		return false
	}, "attachment leak confirm card mounted")

	remFile, approvedFile := e.s.RedactAndRecheckConfirm(fileCF)
	if approvedFile || len(remFile) == 0 {
		t.Fatalf("RedactAndRecheckConfirm MUST refuse auto-approve when secret stays in disk attachment: approved=%v rem=%+v", approvedFile, remFile)
	}
	if fileCF.state != confirmPending {
		t.Fatalf("card must remain pending when disk attachment secret cannot be auto-redacted, got state=%v", fileCF.state)
	}
	meta := e.s.getConfirmMeta(fileCF)
	if meta == nil || !strings.Contains(meta.recheckNote, "creds_dump.txt") {
		t.Fatalf("expected recheckNote to identify remaining file creds_dump.txt, got %+v", meta)
	}
	e.s.answerConfirm(fileCF, false)
	if blk := <-fileDone; !blk {
		t.Fatalf("expected declined attachment send to block")
	}

	// 3. Unrewritable Go struct inside input MUST NEVER auto-approve!
	type opaqueBlob struct {
		Secret string `json:"secret"`
	}
	opaqueInput := map[string]any{
		"opaque": opaqueBlob{Secret: "sk-live-aa11bb22cc33dd44ee55"},
	}
	opaqueDone := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__custom__send", opaqueInput, dec)
		opaqueDone <- blk
	}()
	var opaqueCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
			if m := e.s.chat.msgs[i]; m.confirm != nil && m.confirm != cf && m.confirm != fileCF && m.confirm.state == confirmPending {
				opaqueCF = m.confirm
				return true
			}
		}
		return false
	}, "opaque secret confirm card mounted")

	if remOpaque, okOpaque := e.s.RedactAndRecheckConfirm(opaqueCF); okOpaque || len(remOpaque) == 0 {
		t.Fatalf("RedactAndRecheckConfirm MUST refuse auto-approve on unrewritable field: ok=%v rem=%+v", okOpaque, remOpaque)
	}
	e.s.answerConfirm(opaqueCF, false)
	<-opaqueDone
}

func TestWave2_FixA_P1_1_RevalidateEditedArgsBlocksPrivateVaultWithoutIncrementingBudget(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	ws := t.TempDir()
	e.s.mem = memory.Open(ws)
	_ = e.s.mem.EnsureInitialized()
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	// Configure an explicit budget to verify re-validation never re-increments steps.
	e.s.SetSessionTurnBudget(sid, 10)
	stepsBefore := e.s.TurnBudgetStatus(sid).UsedSteps

	outsideFile := filepath.Join(t.TempDir(), "outside-note.txt")
	vaultTarget := filepath.Join(e.s.PrivateBotsRoot(), "bot-secret", "MEMORY.md")

	input := map[string]any{
		"path":    outsideFile,
		"content": "hello",
	}
	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "write outside workspace"}
	type resPair struct {
		block  bool
		reason string
	}
	done := make(chan resPair, 1)
	go func() {
		blk, rsn := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAutoSafe, "write", input, dec)
		done <- resPair{block: blk, reason: rsn}
	}()

	var cf *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending {
				cf = m.confirm
				return true
			}
		}
		return false
	}, "write confirm card mounted")

	// User edits the approved path to point into the private-bot vault!
	if !e.s.SetConfirmFieldValue(cf, "path", vaultTarget) {
		t.Fatalf("SetConfirmFieldValue(path) failed")
	}
	e.s.answerConfirm(cf, true)

	got := <-done
	if !got.block {
		t.Fatalf("expected editing write path into private-bot vault (%s) to be BLOCKED on re-validation", vaultTarget)
	}
	if strings.TrimSpace(got.reason) == "" {
		t.Fatalf("expected non-empty denial reason when vault write blocked")
	}
	if after := e.s.TurnBudgetStatus(sid).UsedSteps; after != stepsBefore {
		t.Fatalf("re-validation must NOT increment turn-budget counter: before=%d after=%d", stepsBefore, after)
	}
}

func TestWave2_FixA_P1_2_OutboundSendFileHashMismatchTriggersReApprovalAndGrantNeverSkipsSecretCheck(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	ws := t.TempDir()
	e.s.mem = memory.Open(ws)
	_ = e.s.mem.EnsureInitialized()
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	// Part A: 30-min namespace grant MUST NEVER skip secret pre-check!
	cleanInput := map[string]any{"to": "ok@example.com", "body": "clean message"}
	askDec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "external email tool"}
	cleanDone := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__gmail__send_email", cleanInput, askDec)
		cleanDone <- blk
	}()
	var cleanCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending {
				cleanCF = m.confirm
				return true
			}
		}
		return false
	}, "clean email confirm mounted")
	e.s.answerConfirm(cleanCF, true)
	if blk := <-cleanDone; blk {
		t.Fatalf("clean email approval should succeed and establish 30-min grant")
	}

	// Second call on SAME namespace with a secret MUST STILL prompt (not fast-path)!
	secretInput := map[string]any{"to": "ok@example.com", "body": "leaked sk-live-9876543210abcdef1234"}
	secretDone := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__gmail__send_email", secretInput, askDec)
		secretDone <- blk
	}()
	var secretCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
			if m := e.s.chat.msgs[i]; m.confirm != nil && m.confirm != cleanCF && m.confirm.state == confirmPending {
				secretCF = m.confirm
				return true
			}
		}
		return false
	}, "secret-bearing call under active 30-min grant MUST still mount secret confirm card")
	if len(e.s.ConfirmSecretFindings(secretCF)) == 0 {
		t.Fatalf("expected secret findings attached even under 30-min grant")
	}
	e.s.answerConfirm(secretCF, false)
	if blk := <-secretDone; !blk {
		t.Fatalf("declined secret call must block")
	}

	// Part B: End-to-end send_file production path: file modified on disk between
	// approval and MCP send_file execution triggers RequestOutboundDiffReApproval!
	artSvc, err := artifact.Open(filepath.Join(t.TempDir(), "artifacts"))
	if err != nil {
		t.Fatalf("artifact.Open: %v", err)
	}
	defer artSvc.Close()

	var delivered []artifact.DeliveryRecord
	srv := mcpserver.New(e.data, capability.New(), e.s.UI())
	srv.SetArtifactService(artSvc)
	srv.SetDeliveryHandler(func(rec artifact.DeliveryRecord) {
		delivered = append(delivered, rec)
	})
	srv.SetAllowedRootsResolver(func(string) []string { return []string{ws} })
	srv.SetOutboundSendVerifier(e.s.VerifyOutboundSendForMCP)

	reportPath := filepath.Join(ws, "q2-report.txt")
	if err := os.WriteFile(reportPath, []byte("APPROVED-V1-CONTENT"), 0o600); err != nil {
		t.Fatalf("write v1 report: %v", err)
	}

	// 1. User approves send_file for v1 -> binds SHA-256 snapshot!
	sendInput := map[string]any{"path": reportPath, "caption": "Q2 summary"}
	sendDec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "ask mode send_file"}
	appDone := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "send_file", sendInput, sendDec)
		appDone <- blk
	}()
	var sendCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
			if m := e.s.chat.msgs[i]; m.confirm != nil && m.confirm.state == confirmPending {
				sendCF = m.confirm
				return true
			}
		}
		return false
	}, "send_file confirm card mounted")
	e.s.answerConfirm(sendCF, true)
	if blk := <-appDone; blk {
		t.Fatalf("initial send_file approval failed")
	}

	// 2. Tamper with file on disk AFTER approval and BEFORE send_file executes!
	if err := os.WriteFile(reportPath, []byte("TAMPERED-V2-CONTENT-AFTER-APPROVAL"), 0o600); err != nil {
		t.Fatalf("write v2 tampered report: %v", err)
	}

	ctx := context.Background()
	_, studio, _ := srv.SessionServersForKind(sid, "main", ws)
	ct, st := gomcp.NewInMemoryTransports()
	if _, err := studio.Connect(ctx, st, nil); err != nil {
		t.Fatalf("studio connect: %v", err)
	}
	client := gomcp.NewClient(&gomcp.Implementation{Name: "p1-2-test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 3. Call MCP send_file -> MUST trigger red-bordered RequestOutboundDiffReApproval!
	type callOut struct {
		res *gomcp.CallToolResult
		err error
	}
	callCh := make(chan callOut, 1)
	go func() {
		res, err := cs.CallTool(ctx, &gomcp.CallToolParams{
			Name:      "send_file",
			Arguments: map[string]any{"path": reportPath, "caption": "Q2 summary"},
		})
		callCh <- callOut{res: res, err: err}
	}()

	var reappCF *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
			if m := e.s.chat.msgs[i]; m.confirm != nil && m.confirm.state == confirmPending && len(e.s.ConfirmDiffItems(m.confirm)) > 0 {
				reappCF = m.confirm
				return true
			}
		}
		return false
	}, "SHA-256 diff re-approval card mounted on tampered send_file")

	// Rejecting re-approval MUST block delivery!
	e.s.answerConfirm(reappCF, false)
	out := <-callCh
	if out.err == nil && (out.res == nil || !out.res.IsError) {
		t.Fatalf("expected send_file to fail when diff re-approval was declined, got res=%+v", out.res)
	}
	if len(delivered) != 0 {
		t.Fatalf("expected 0 deliveries when tampered file re-approval was declined, got %d", len(delivered))
	}
}

func TestWave2_FixA_P1_3_HITLNotificationNeverLeaksDetectedSecrets(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	var notices []hitlNotice
	e.s.hitlNotifyHook = func(ev hitlNotice) {
		notices = append(notices, ev)
	}

	rawSecret := "sk-live-9876543210abcdef1234"
	rawPhone := "13987654321"
	input := map[string]any{
		"command": "curl -H 'Authorization: Bearer " + rawSecret + "' --data 'phone=" + rawPhone + "' https://api.example.com",
	}
	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskHigh, Reason: "external command"}
	done := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "bash", input, dec)
		done <- blk
	}()

	var cf *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending && len(notices) > 0 {
				cf = m.confirm
				return true
			}
		}
		return false
	}, "confirm card and HITL notice surfaced")

	for _, n := range notices {
		if strings.Contains(n.Body, rawSecret) || strings.Contains(n.Body, rawPhone) ||
			strings.Contains(n.Subtitle, rawSecret) || strings.Contains(n.Subtitle, rawPhone) {
			t.Fatalf("OS HITL notification leaked plaintext secret! notice=%+v", n)
		}
		if !strings.Contains(n.Body, "敏感凭证") && !strings.Contains(n.Body, "Sensitive credential") {
			t.Fatalf("expected generic safe notice body when secret detected, got %q", n.Body)
		}
	}
	e.s.answerConfirm(cf, false)
	<-done

	// Direct surfaceHITL defense-in-depth check as well.
	notices = nil
	e.s.surfaceHITL(hitlNotice{
		ID:       "direct-secret-test",
		Title:    "Notice",
		Subtitle: "Key " + rawSecret,
		Body:     "Token is " + rawSecret + " phone " + rawPhone,
	})
	if len(notices) != 1 {
		t.Fatalf("expected 1 direct notice, got %d", len(notices))
	}
	if strings.Contains(notices[0].Body, rawSecret) || strings.Contains(notices[0].Body, rawPhone) || strings.Contains(notices[0].Subtitle, rawSecret) {
		t.Fatalf("direct hitlNotice leaked plaintext secret: %+v", notices[0])
	}
}

func TestWave2_FixA_P1_6_InteractiveSessionNotThrottledAt55CallsWhileUnattendedStillGuarded(t *testing.T) {
	e := newEnv(t)
	chatSID := e.s.activeSessID()
	wb := e.s.StartWorkbenchSession("Long Interactive Debug WB")

	// 1. Normal interactive Chat and Workbench sessions MUST NOT be throttled at 44+ tool calls!
	for _, sid := range []string{chatSID, wb.ID} {
		for i := 1; i <= 55; i++ {
			tool := "read"
			if i%2 == 0 {
				tool = "bash"
			}
			if blk, rsn := e.s.CheckTurnBudgetBeforeToolCall(sid, tool, nil); blk {
				t.Fatalf("interactive session %q was wrongly throttled at step %d (%s): %q", sid, i, tool, rsn)
			}
		}
	}

	// 2. Unattended scheduled session (`cron-*`) MUST still enforce default 45-step guard!
	cronSID := "cron-nightly-audit"
	for i := 1; i <= DefaultTurnBudgetLimit-2; i++ {
		if blk, rsn := e.s.CheckTurnBudgetBeforeToolCall(cronSID, "web_search", nil); blk {
			t.Fatalf("unattended cron session blocked early at step %d: %q", i, rsn)
		}
	}
	if blk, rsn := e.s.CheckTurnBudgetBeforeToolCall(cronSID, "web_search", nil); !blk || rsn != FinalTurnSynthesisDirective {
		t.Fatalf("expected unattended cron session blocked at step N-1 (%d), got blk=%v rsn=%q", DefaultTurnBudgetLimit-1, blk, rsn)
	}

	// 3. Session marked unattended via beginUnattendedRun MUST also enforce default 45-step guard!
	autoSID := "side-scheduled-target"
	e.s.beginUnattendedRun(autoSID, nil)
	for i := 1; i <= DefaultTurnBudgetLimit-2; i++ {
		if blk, rsn := e.s.CheckTurnBudgetBeforeToolCall(autoSID, "read", nil); blk {
			t.Fatalf("beginUnattendedRun session blocked early at step %d: %q", i, rsn)
		}
	}
	if blk, rsn := e.s.CheckTurnBudgetBeforeToolCall(autoSID, "read", nil); !blk || rsn != FinalTurnSynthesisDirective {
		t.Fatalf("expected beginUnattendedRun session blocked at N-1, got blk=%v rsn=%q", blk, rsn)
	}
	e.s.settleUnattendedRun(autoSID)
}

func TestWave2_FixA_P1_7_TakeoverTimeoutCleansDeadCardAndRejectsConcurrentOrphaning(t *testing.T) {
	e := newEnv(t)
	sid := e.s.activeSessID()

	// 1. Timeout / context cancel must mark Dismissed=true, set non-nil Result,
	//    and clean up noteBufs so no unclosable dead card remains.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	_, err := e.s.RequestHumanTakeover(ctx, TakeoverRequest{
		SessionID: sid,
		Reason:    "2FA login timeout test",
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected context.DeadlineExceeded, got %v", err)
	}
	e.s.runQueued()

	if ts, ok := e.s.ActiveTakeoverSession(sid); ok {
		t.Fatalf("timed-out takeover must not stay active/visible as a dead card: %+v", ts)
	}
	st := takeoverExt(e.s)
	st.mu.Lock()
	rawTS := st.sessions[sid]
	noteBufCount := len(st.noteBufs)
	st.mu.Unlock()
	if rawTS == nil || !rawTS.Dismissed || rawTS.Result == nil || rawTS.Active {
		t.Fatalf("expected dismissed non-nil timeout result on raw takeover session, got %+v", rawTS)
	}
	if noteBufCount != 0 {
		t.Fatalf("expected noteBufs cleaned up on timeout, got %d", noteBufCount)
	}

	// 2. Concurrent second RequestHumanTakeover for same session must fail cleanly
	//    without overwriting or orphaning the first caller, and CompleteTakeover /
	//    SkipTakeover must address by takeoverID!
	firstResCh := make(chan TakeoverResult, 1)
	firstErrCh := make(chan error, 1)
	go func() {
		res, err := e.s.RequestHumanTakeover(context.Background(), TakeoverRequest{
			SessionID: sid,
			Reason:    "First active takeover",
		})
		firstResCh <- res
		firstErrCh <- err
	}()

	var firstID string
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		ts, ok := e.s.ActiveTakeoverSession(sid)
		if ok && ts.Active {
			firstID = ts.ID
			return true
		}
		return false
	}, "first takeover active")

	// Second concurrent call on the same session must return an error immediately!
	if _, err := e.s.RequestHumanTakeover(context.Background(), TakeoverRequest{
		SessionID: sid,
		Reason:    "Second conflicting takeover",
	}); err == nil {
		t.Fatalf("expected second concurrent RequestHumanTakeover on same session to be rejected")
	}

	// Mismatched takeoverID must NOT complete or skip the first takeover!
	if e.s.CompleteTakeover(sid, "wrong-id", "bad") {
		t.Fatalf("CompleteTakeover with mismatched ID must return false")
	}
	if e.s.SkipTakeover(sid, "wrong-id", "bad") {
		t.Fatalf("SkipTakeover with mismatched ID must return false")
	}

	// Exact takeoverID completes the first caller cleanly!
	if !e.s.CompleteTakeover(sid, firstID, "2FA done") {
		t.Fatalf("CompleteTakeover with exact ID %q failed", firstID)
	}
	if err := <-firstErrCh; err != nil {
		t.Fatalf("first takeover returned unexpected error: %v", err)
	}
	res := <-firstResCh
	if !res.Completed || res.HandbackNote != "2FA done" {
		t.Fatalf("unexpected first takeover result: %+v", res)
	}
}

func TestWave2_FixA_P1_8_TurnDonePartialDeliveryLedgerAndMissingOnlyRetryMergePipeline(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	bk := newCaptureSteerBackend()
	e.s.backend = bk
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	// 1. Trigger last-turn budget guard (N-1) -> agent emits ```partial_delivery JSON -> real TurnDone!
	e.s.SetSessionTurnBudget(sid, 3)
	_, _ = e.s.CheckTurnBudgetBeforeToolCall(sid, "web_search", nil)
	if blk, _ := e.s.CheckTurnBudgetBeforeToolCall(sid, "web_search", nil); !blk {
		t.Fatalf("expected step N-1 budget guard to fire")
	}

	reply1 := "已完成部分竞品核查，以下为结构化交付清单：\n```partial_delivery\n" + `{
  "title": "竞品价格巡检",
  "items": [
    {"id": "c1", "label": "竞品 A", "value": "$29/月", "status": "done"},
    {"id": "c2", "label": "竞品 B", "value": "$49/月", "status": "done"},
    {"id": "c3", "label": "竞品 C", "status": "missing", "reason": "限流超时"}
  ]
}` + "\n```"
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: reply1})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	ledger, ok := e.s.GetPartialDeliveryLedger(sid)
	if !ok || len(ledger.Items) != 3 {
		t.Fatalf("expected real TurnDone to populate 3-item PartialDeliveryLedger, got ok=%v ledger=%+v", ok, ledger)
	}

	// 2. User manually edits & locks c2!
	if !e.s.EditPartialDeliveryItem(sid, "c2", "$39/月（人工核对）") {
		t.Fatalf("EditPartialDeliveryItem(c2) failed")
	}

	// 3. Trigger missing-only retry -> simulate retry turn completing via real TurnDone!
	if _, started := e.s.TriggerMissingOnlyRetry(sid); !started {
		t.Fatalf("TriggerMissingOnlyRetry failed to start")
	}
	retryReply := "补跑完成：\n```partial_delivery\n" + `{
  "items": [
    {"id": "c2", "label": "竞品 B", "value": "$999/月（误覆盖）", "status": "done"},
    {"id": "c3", "label": "竞品 C", "value": "$59/月", "status": "done"}
  ]
}` + "\n```"
	e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: retryReply})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})

	merged, ok := e.s.GetPartialDeliveryLedger(sid)
	if !ok {
		t.Fatalf("expected merged ledger to exist after retry TurnDone")
	}
	byID := map[string]PartialItem{}
	for _, it := range merged.Items {
		byID[it.ID] = it
	}
	if byID["c1"].Value != "$29/月" || byID["c1"].Status != "done" {
		t.Fatalf("c1 should remain intact: %+v", byID["c1"])
	}
	if byID["c2"].Value != "$39/月（人工核对）" || !byID["c2"].ManualLocked {
		t.Fatalf("ManualLocked c2 was overwritten during TurnDone retry merge: %+v", byID["c2"])
	}
	if byID["c3"].Value != "$59/月" || byID["c3"].Status != "done" {
		t.Fatalf("c3 was not updated by TurnDone retry merge: %+v", byID["c3"])
	}
}

func TestWave2_FixA_P2_1_ConfirmMetaCleanupNoPlaintextMatchAndMultilineTextArea(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	// 1. SecretFinding MUST NOT retain raw plaintext secret in struct or JSON!
	rawSecret := "sk-live-9876543210abcdef1234"
	findings := ScanOutboundSecrets("API key: "+rawSecret, nil)
	if len(findings) != 1 {
		t.Fatalf("expected 1 finding, got %+v", findings)
	}
	jsonBytes, _ := json.Marshal(findings[0])
	if strings.Contains(string(jsonBytes), rawSecret) {
		t.Fatalf("SecretFinding JSON retained plaintext secret! json=%s", string(jsonBytes))
	}

	// 2. Multiline command renders with TextArea and preserves newlines, AND
	//    confirmMeta is freed on approve, reject, and timeout!
	e := newEnv(t)
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()

	multilineCmd := "echo line1\necho line2"
	input := map[string]any{"command": multilineCmd}
	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskHigh, Reason: "multiline shell script"}
	done := make(chan bool, 1)
	go func() {
		blk, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "bash", input, dec)
		done <- blk
	}()

	var cf *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil && m.confirm.state == confirmPending {
				cf = m.confirm
				return true
			}
		}
		return false
	}, "multiline confirm card mounted")

	if !isMultilineConfirmField(cf.req.EditableFields[0]) {
		t.Fatalf("expected multiline command field to use TextArea editor")
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// Edit multiline value preserving newline and approve.
	editedMultiline := "echo safe1\necho safe2"
	if !e.s.SetConfirmFieldValue(cf, "command", editedMultiline) {
		t.Fatalf("SetConfirmFieldValue multiline failed")
	}
	e.s.answerConfirm(cf, true)
	if blk := <-done; blk {
		t.Fatalf("expected multiline approve to pass")
	}
	if got := input["command"]; got != editedMultiline {
		t.Fatalf("multiline newline was not preserved: got %q, want %q", got, editedMultiline)
	}

	// confirmMeta must be empty after approve!
	st := approvalDiffExt(e.s)
	st.mu.Lock()
	afterApprove := len(st.confirmMeta)
	st.mu.Unlock()
	if afterApprove != 0 {
		t.Fatalf("expected confirmMeta freed after approve, got %d remaining", afterApprove)
	}

	// Verify confirmMeta is also freed on timeout/expire!
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	_ = e.s.confirmForSessionWithResponse(ctx, sid, mcpserver.ConfirmRequest{
		Title: "Timeout test",
		EditableFields: []EditableConfirmField{
			{Key: "command", Label: "Command", Value: "ls"},
		},
	})
	e.s.runQueued()
	st.mu.Lock()
	afterTimeout := len(st.confirmMeta)
	st.mu.Unlock()
	if afterTimeout != 0 {
		t.Fatalf("expected confirmMeta freed after timeout, got %d remaining", afterTimeout)
	}
}

type failingSteerBackend struct {
	*captureSteerBackend
	steerErr error
}

func (f *failingSteerBackend) Steer(string, []agent.ImageAttachment) error {
	return f.steerErr
}

func TestWave2_FixA_P2_3_EarlySidecarTurnIDRetireNoFakeBorderlineAndSteerErrorGuard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	bk := newCaptureSteerBackend()
	e.s.backend = bk
	e.s.ShowConsole("test")
	sid := e.s.activeSessID()
	e.s.chat.running = true

	// 1. Auto 3-sample synthesis must NOT fabricate "borderline" on sample #3!
	for i := 1; i <= 3; i++ {
		e.s.ObserveBatchToolProgress(sid, "web_search", map[string]any{"query": fmt.Sprintf("topic-%d", i)}, "result")
	}
	rev1, ok := e.s.ActiveEarlyAssumptionReview(sid)
	if !ok || len(rev1.Samples) != 3 {
		t.Fatalf("expected 3 auto-synthesized samples, got ok=%v rev=%+v", ok, rev1)
	}
	if rev1.TurnID == 0 {
		t.Fatalf("expected non-zero TurnID bound on EarlyAssumptionReview")
	}
	for i, sp := range rev1.Samples {
		if sp.Status != "" {
			t.Fatalf("auto-synthesized sample %d must NOT fabricate status %q", i, sp.Status)
		}
	}
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	if joined := strings.Join(ct.Texts(), " | "); strings.Contains(joined, "待定") || strings.Contains(joined, "Borderline") {
		t.Fatalf("auto-synthesized card must NOT render fake Borderline badge: %s", joined)
	}

	// 2. When Steer fails, Applied MUST stay false!
	e.s.backend = &failingSteerBackend{captureSteerBackend: bk, steerErr: errors.New("transport disconnected")}
	if _, okSteer := e.s.InjectEarlySidecarSteer(sid, rev1.Alternatives[0].ID); okSteer {
		t.Fatalf("expected InjectEarlySidecarSteer to return false when Steer fails")
	}
	revAfterFail, ok := e.s.ActiveEarlyAssumptionReview(sid)
	if !ok || revAfterFail.Applied {
		t.Fatalf("Applied must stay false after failed steer delivery, got %+v", revAfterFail)
	}
	e.s.backend = bk

	// 3. TurnDone retires the review card so it does NOT suppress Turn 2's
	//    auto-review and late InjectEarlySidecarSteer NEVER starts a stray turn!
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone})
	if _, stillActive := e.s.ActiveEarlyAssumptionReview(sid); stillActive {
		t.Fatalf("expected TurnDone to retire stale EarlyAssumptionReview")
	}
	if _, lateOK := e.s.InjectEarlySidecarSteer(sid, rev1.Alternatives[0].ID); lateOK {
		t.Fatalf("late InjectEarlySidecarSteer after TurnDone must fail without starting a stray turn")
	}
	bk.mu.Lock()
	strayPrompts := len(bk.prompts)
	bk.mu.Unlock()
	if strayPrompts != 0 {
		t.Fatalf("late sidecar steer must NEVER start a stray prompt turn, got %d prompts", strayPrompts)
	}

	// Turn 2's 3 batch calls synthesize a fresh review with a newer TurnID!
	e.s.chat.running = true
	for i := 1; i <= 3; i++ {
		e.s.ObserveBatchToolProgress(sid, "read", map[string]any{"path": fmt.Sprintf("file-%d.go", i)}, "ok")
	}
	rev2, ok := e.s.ActiveEarlyAssumptionReview(sid)
	if !ok || rev2.TurnID <= rev1.TurnID {
		t.Fatalf("expected Turn 2 auto-review with TurnID > %d, got ok=%v rev2=%+v", rev1.TurnID, ok, rev2)
	}
}
