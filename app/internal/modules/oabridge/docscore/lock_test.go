package docscore

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestApplyRewriteRespectingLocksSectionAndParagraphPreservation(t *testing.T) {
	original := strings.Join([]string{
		"<!-- al:lock -->",
		"## 核心结论",
		"2026 年 Q4 营收增长 42%，净利润保持正现金流。",
		"",
		"## 风险分析",
		"获客周期偏长，需要优化漏斗转化。",
		"",
		"## 法务合规",
		"<!-- al:lock -->",
		"本免责声明已由法务团队终审定稿，不得做任何措辞改写。",
		"",
		"补充说明：本段仍可继续润色。",
		"",
	}, "\n")

	rewritten := strings.Join([]string{
		"## 核心结论",
		"AI 试图擅自篡改已经定稿的核心结论。",
		"",
		"## 风险分析",
		"经过润色：建议缩短获客周期并引入自动化线索评分。",
		"",
		"## 法务合规",
		"AI 试图篡改法务终审声明。",
		"",
		"补充说明：本段已完成专业措辞润色。",
		"",
	}, "\n")

	merged, skippedCount, skippedTitles := ApplyRewriteRespectingLocks(original, rewritten)
	if skippedCount != 2 {
		t.Fatalf("expected skippedCount=2, got %d (titles=%v)\nmerged:\n%s", skippedCount, skippedTitles, merged)
	}
	if !strings.Contains(merged, "<!-- al:lock -->\n## 核心结论\n2026 年 Q4 营收增长 42%，净利润保持正现金流。") {
		t.Fatalf("locked section 核心结论 was not preserved byte-identically:\n%s", merged)
	}
	if strings.Contains(merged, "AI 试图擅自篡改") {
		t.Fatalf("locked section should not contain rewritten content:\n%s", merged)
	}
	if !strings.Contains(merged, "经过润色：建议缩短获客周期并引入自动化线索评分。") {
		t.Fatalf("unlocked section 风险分析 should adopt rewritten content:\n%s", merged)
	}
	if !strings.Contains(merged, "<!-- al:lock -->\n本免责声明已由法务团队终审定稿，不得做任何措辞改写。") {
		t.Fatalf("locked paragraph inside unlocked section was not preserved byte-identically:\n%s", merged)
	}
	if strings.Contains(merged, "AI 试图篡改法务终审声明") {
		t.Fatalf("locked paragraph should not be overwritten:\n%s", merged)
	}
	if !strings.Contains(merged, "补充说明：本段已完成专业措辞润色。") {
		t.Fatalf("unlocked sibling paragraph should be updated:\n%s", merged)
	}

	notice := FormatSkippedLocksNotice(skippedCount, skippedTitles)
	if !strings.Contains(notice, "🛡 已跳过 2 个定稿锁定段") {
		t.Fatalf("unexpected notice: %q", notice)
	}
}

func TestApplyRewriteRespectingLocksRestoresDeletedLockedBlock(t *testing.T) {
	original := "<!-- al:lock -->\n## 不可删除章节\n保留原话。\n\n## 草稿章节\n旧草稿。\n"
	rewritten := "## 草稿章节\n新草稿。\n"

	merged, skipped, titles := ApplyRewriteRespectingLocks(original, rewritten)
	if skipped != 1 || len(titles) != 1 || titles[0] != "不可删除章节" {
		t.Fatalf("expected 1 skipped locked section, got skipped=%d titles=%v", skipped, titles)
	}
	if !strings.Contains(merged, "<!-- al:lock -->\n## 不可删除章节\n保留原话。") {
		t.Fatalf("deleted locked block was not restored:\n%s", merged)
	}
	if !strings.Contains(merged, "新草稿。") {
		t.Fatalf("unlocked block update missing:\n%s", merged)
	}
}

func TestDocHostLockAPIProtectionAndUIMarkers(t *testing.T) {
	root := t.TempDir()
	if err := Scaffold(root, "定稿锁文档"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	host, err := NewHost(root, nil)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	initial := "## 背景\n定稿背景内容。\n\n## 计划\n待完善计划。\n"
	if _, err := host.WriteTab("main", "正文", initial, "owner"); err != nil {
		t.Fatalf("WriteTab: %v", err)
	}

	// Lock section 0 ("背景") via _api/doc/lock
	lockReqBody, _ := json.Marshal(map[string]any{"tabId": "main", "blockIndex": 0})
	req := httptest.NewRequest(http.MethodPost, "/_api/doc/lock", bytes.NewReader(lockReqBody))
	rec := httptest.NewRecorder()
	handled, _, err := host.ServeAPI("_api/doc/lock", rec, req, "owner", "Owner", true)
	if !handled || err != nil || rec.Code != http.StatusOK {
		t.Fatalf("_api/doc/lock failed: handled=%v err=%v code=%d body=%s", handled, err, rec.Code, rec.Body.String())
	}

	state, err := host.ReadState()
	if err != nil {
		t.Fatalf("ReadState: %v", err)
	}
	if !strings.Contains(state.Tabs[0].Markdown, "<!-- al:lock -->") {
		t.Fatalf("expected <!-- al:lock --> marker in tab markdown, got:\n%s", state.Tabs[0].Markdown)
	}
	if len(state.Tabs[0].LockedBlocks) == 0 {
		t.Fatalf("expected LockedBlocks metadata populated on TabState")
	}

	// Proposing and accepting a suggestion targeting the locked block must be blocked!
	sug, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		Original:    "定稿背景内容。",
		Replacement: "试图覆盖定稿内容。",
	})
	if err != nil {
		t.Fatalf("ProposeSuggestion: %v", err)
	}
	if _, derr := host.DecideSuggestion(sug.ID, true, "owner"); derr == nil || !strings.Contains(derr.Error(), "定稿锁") {
		t.Fatalf("expected DecideSuggestion to refuse modifying locked paragraph, got err=%v", derr)
	}

	// _api/doc/rewrite-safe must preserve locked section while updating unlocked section
	rwBody, _ := json.Marshal(map[string]any{
		"tabId":     "main",
		"rewritten": "## 背景\n被AI改掉的背景。\n\n## 计划\n已完成细化的 Q2 计划。\n",
	})
	rwReq := httptest.NewRequest(http.MethodPost, "/_api/doc/rewrite-safe", bytes.NewReader(rwBody))
	rwRec := httptest.NewRecorder()
	handled, _, err = host.ServeAPI("_api/doc/rewrite-safe", rwRec, rwReq, "owner", "Owner", true)
	if !handled || err != nil || rwRec.Code != http.StatusOK {
		t.Fatalf("_api/doc/rewrite-safe failed: handled=%v err=%v code=%d body=%s", handled, err, rwRec.Code, rwRec.Body.String())
	}
	var rwResp struct {
		OK            bool     `json:"ok"`
		SkippedCount  int      `json:"skippedCount"`
		SkippedTitles []string `json:"skippedTitles"`
		Notice        string   `json:"notice"`
	}
	if err := json.Unmarshal(rwRec.Body.Bytes(), &rwResp); err != nil {
		t.Fatalf("decode rewrite-safe: %v", err)
	}
	if !rwResp.OK || rwResp.SkippedCount != 1 || !strings.Contains(rwResp.Notice, "已跳过 1 个定稿锁定段") {
		t.Fatalf("unexpected rewrite-safe response: %+v", rwResp)
	}
	after, _ := host.ReadState()
	if !strings.Contains(after.Tabs[0].Markdown, "定稿背景内容。") || !strings.Contains(after.Tabs[0].Markdown, "已完成细化的 Q2 计划。") {
		t.Fatalf("unexpected markdown after safe rewrite:\n%s", after.Tabs[0].Markdown)
	}

	// Verify docs_ui HTML preserves block lock toggle without introducing forbidden words.
	html := EditorHTML()
	for _, tok := range []string{"🔒 定稿锁", "toggle-block-lock-btn", "al:lock", "doc-locked"} {
		if !strings.Contains(html, tok) {
			t.Errorf("docs EditorHTML missing token %q", tok)
		}
	}
}
