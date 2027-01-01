package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/mcpserver"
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
