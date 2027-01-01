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

func TestWriteTabSafeProtectsLockedParagraphsAndCreatesNewTabs(t *testing.T) {
	root := t.TempDir()
	if err := Scaffold(root, "安全改写测试"); err != nil {
		t.Fatalf("Scaffold: %v", err)
	}
	host, err := NewHost(root, nil)
	if err != nil {
		t.Fatalf("NewHost: %v", err)
	}

	orig := "<!-- al:lock -->\n## 法务声明\n此段已定稿，严禁改写。\n\n## 背景说明\n初版背景。\n"
	if _, err := host.WriteTab("main", "正文", orig, "owner"); err != nil {
		t.Fatalf("WriteTab: %v", err)
	}

	// WriteTabSafe on existing tab must protect locked section while updating title & unlocked content.
	state, skipped, titles, err := host.WriteTabSafe("main", "主文档", "## 法务声明\n篡改内容。\n\n## 背景说明\n润色后的背景。\n", "agent")
	if err != nil {
		t.Fatalf("WriteTabSafe existing: %v", err)
	}
	if skipped != 1 || len(titles) != 1 || titles[0] != "法务声明" {
		t.Fatalf("unexpected skipped=%d titles=%v", skipped, titles)
	}
	if state.Tabs[0].Title != "主文档" {
		t.Fatalf("expected updated tab title 主文档, got %q", state.Tabs[0].Title)
	}
	if !strings.Contains(state.Tabs[0].Markdown, "此段已定稿，严禁改写。") || !strings.Contains(state.Tabs[0].Markdown, "润色后的背景。") {
		t.Fatalf("unexpected WriteTabSafe markdown:\n%s", state.Tabs[0].Markdown)
	}

	// WriteTabSafe creating a brand-new tab succeeds cleanly.
	state2, skipped2, _, err := host.WriteTabSafe("appendix", "附录", "# 附录\n新页签内容。\n", "agent")
	if err != nil || skipped2 != 0 || len(state2.Tabs) != 2 {
		t.Fatalf("WriteTabSafe new tab failed: skipped=%d tabs=%d err=%v", skipped2, len(state2.Tabs), err)
	}
}

func TestLCSMergePreservesInsertedParagraphBeforeLockedParagraph(t *testing.T) {
	// 1. Inside a heading section: inserting a brand-new paragraph BEFORE a locked paragraph
	//    must preserve BOTH the newly inserted paragraph AND the locked paragraph with zero
	//    duplication or dropped paragraphs.
	orig := strings.Join([]string{
		"## 合规条款",
		"<!-- al:lock -->",
		"本免责声明已由法务团队终审定稿，不得做任何措辞改写。",
		"",
		"补充说明：本段可继续润色。",
		"",
	}, "\n")

	rewritten := strings.Join([]string{
		"## 合规条款",
		"新增引言：以下条款适用于 2026 年度全部企业客户。",
		"",
		"本免责声明已由法务团队终审定稿，不得做任何措辞改写。",
		"",
		"补充说明：本段已完成最终润色。",
		"",
	}, "\n")

	merged, skipped, titles := ApplyRewriteRespectingLocks(orig, rewritten)
	if skipped != 1 || len(titles) != 1 {
		t.Fatalf("expected skipped=1, got skipped=%d titles=%v\nmerged:\n%s", skipped, titles, merged)
	}
	if !strings.Contains(merged, "新增引言：以下条款适用于 2026 年度全部企业客户。") {
		t.Fatalf("newly inserted paragraph before locked paragraph was dropped:\n%s", merged)
	}
	if count := strings.Count(merged, "本免责声明已由法务团队终审定稿，不得做任何措辞改写。"); count != 1 {
		t.Fatalf("locked paragraph must appear exactly once, got %d:\n%s", count, merged)
	}
	if !strings.Contains(merged, "<!-- al:lock -->\n本免责声明已由法务团队终审定稿，不得做任何措辞改写。") {
		t.Fatalf("lock marker missing on preserved paragraph:\n%s", merged)
	}
	if !strings.Contains(merged, "补充说明：本段已完成最终润色。") {
		t.Fatalf("trailing unlocked paragraph update missing:\n%s", merged)
	}
	if strings.Index(merged, "新增引言") > strings.Index(merged, "<!-- al:lock -->") {
		t.Fatalf("inserted paragraph should stay BEFORE locked paragraph:\n%s", merged)
	}

	// 2. Also verify when AI inserts a paragraph before a locked paragraph AND tries to slightly alter it.
	rewTamper := strings.Join([]string{
		"## 合规条款",
		"新增引言：以下条款适用于全部客户。",
		"",
		"本免责声明已由法务团队审核定稿，可由业务微调。",
		"",
		"补充说明：本段已完成最终润色。",
		"",
	}, "\n")
	merged2, skipped2, _ := ApplyRewriteRespectingLocks(orig, rewTamper)
	if skipped2 != 1 {
		t.Fatalf("expected skipped2=1, got %d:\n%s", skipped2, merged2)
	}
	if !strings.Contains(merged2, "新增引言：以下条款适用于全部客户。") {
		t.Fatalf("inserted paragraph dropped during tamper rejection:\n%s", merged2)
	}
	if !strings.Contains(merged2, "<!-- al:lock -->\n本免责声明已由法务团队终审定稿，不得做任何措辞改写。") || strings.Contains(merged2, "可由业务微调") {
		t.Fatalf("locked paragraph tampered or missing:\n%s", merged2)
	}

	// 3. Headingless document: inserting a new paragraph before a locked paragraph preserves both cleanly.
	noHeadingOrig := "<!-- al:lock -->\n第一段定稿内容不可修改。\n\n第二段草稿内容。\n"
	noHeadingRew := "全新开篇段落。\n\n第一段定稿内容不可修改。\n\n第二段润色后内容。\n"
	merged3, skipped3, _ := ApplyRewriteRespectingLocks(noHeadingOrig, noHeadingRew)
	if skipped3 != 1 {
		t.Fatalf("headingless expected skipped=1, got %d:\n%s", skipped3, merged3)
	}
	if !strings.Contains(merged3, "全新开篇段落。") || strings.Count(merged3, "第一段定稿内容不可修改。") != 1 || !strings.Contains(merged3, "第二段润色后内容。") {
		t.Fatalf("headingless LCS merge failed:\n%s", merged3)
	}
}

func TestSectionQualifiedParagraphKeysNoCrossSectionLeak(t *testing.T) {
	root := t.TempDir()
	if err := Scaffold(root, "分节键隔离测试"); err != nil {
		t.Fatal(err)
	}
	host, err := NewHost(root, nil)
	if err != nil {
		t.Fatal(err)
	}

	md := strings.Join([]string{
		"## Section A",
		"<!-- al:lock -->",
		"Section A paragraph zero locked.",
		"",
		"## Section B",
		"Section B paragraph zero unlocked.",
		"",
	}, "\n")
	if _, err := host.WriteTab("main", "正文", md, "owner"); err != nil {
		t.Fatal(err)
	}

	locks := LockedBlocksMap(md)
	if !locks["sec:section-a#p:0"] {
		t.Fatalf("expected section-qualified key sec:section-a#p:0 in LockedBlocksMap, got %+v", locks)
	}
	if locks["p:0"] || locks["p:1"] || locks["sec:section-b#p:0"] {
		t.Fatalf("paragraph key leaked across sections: %+v", locks)
	}

	// Editing/suggesting on paragraph 0 in Section B MUST succeed!
	sugB, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		Original:    "Section B paragraph zero unlocked.",
		Replacement: "Section B paragraph zero UPDATED.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.DecideSuggestion(sugB.ID, true, "owner"); err != nil {
		t.Fatalf("locking paragraph 0 in Section A must NOT block suggestion on paragraph 0 in Section B, got err=%v", err)
	}

	// Suggestion on paragraph 0 in Section A MUST be rejected!
	sugA, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		Original:    "Section A paragraph zero locked.",
		Replacement: "Tampered A.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.DecideSuggestion(sugA.ID, true, "owner"); err == nil || !strings.Contains(err.Error(), "定稿锁") {
		t.Fatalf("expected locked paragraph 0 in Section A to reject suggestion, got err=%v", err)
	}

	// Safe rewrite must update Section B paragraph 0 while preserving Section A paragraph 0.
	merged, skipped, _ := ApplyRewriteRespectingLocksWithMap(md, "## Section A\nTampered A.\n\n## Section B\nRewritten B paragraph zero.\n", locks)
	if skipped != 1 {
		t.Fatalf("expected skipped=1, got %d:\n%s", skipped, merged)
	}
	if !strings.Contains(merged, "Section A paragraph zero locked.") || !strings.Contains(merged, "Rewritten B paragraph zero.") {
		t.Fatalf("unexpected section-qualified rewrite merge:\n%s", merged)
	}
}

func TestSnippetOverlapLockedBidirectionalAndDuplicates(t *testing.T) {
	// 1. Cross-paragraph suggestion spanning from an unlocked paragraph into a locked paragraph MUST be rejected.
	mdCross := "## 合同正文\n前置未锁定段落。\n\n<!-- al:lock -->\n已定稿锁定条款。\n\n后续未锁定段落。\n"
	crossFrag := "前置未锁定段落。\n\n<!-- al:lock -->\n已定稿锁定条款。"
	if overlap, title := SnippetOverlapLocked(mdCross, crossFrag, LockedBlocksMap(mdCross)); !overlap || title == "" {
		t.Fatalf("expected cross-paragraph span intersecting locked block to be rejected, got overlap=%v title=%q", overlap, title)
	}
	spanningWhole := "前置未锁定段落。\n\n<!-- al:lock -->\n已定稿锁定条款。\n\n后续未锁定段落。"
	if overlap, _ := SnippetOverlapLocked(mdCross, spanningWhole, LockedBlocksMap(mdCross)); !overlap {
		t.Fatalf("expected superset span enclosing locked block to be rejected")
	}

	// 2. Duplicate text: FIRST occurrence is unlocked, SECOND occurrence is locked -> ALLOWED (since strings.Replace(..., 1) touches only the first unlocked occurrence!).
	root := t.TempDir()
	_ = Scaffold(root, "重复文本测试")
	host, _ := NewHost(root, nil)
	mdDupFirstUnlocked := "## 第一节\n状态：待确认\n\n## 第二节\n<!-- al:lock -->\n状态：待确认\n"
	_, _ = host.WriteTab("main", "正文", mdDupFirstUnlocked, "owner")

	if overlap, title := SnippetOverlapLocked(mdDupFirstUnlocked, "状态：待确认", LockedBlocksMap(mdDupFirstUnlocked)); overlap {
		t.Fatalf("first occurrence is unlocked so duplicate text in later locked block must NOT false-positive (title=%q)", title)
	}
	sugOK, err := host.ProposeSuggestion(SuggestionInput{
		TabID:       "main",
		Original:    "状态：待确认",
		Replacement: "状态：已评审",
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := host.DecideSuggestion(sugOK.ID, true, "owner")
	if err != nil {
		t.Fatalf("expected suggestion targeting first unlocked occurrence to succeed, got %v", err)
	}
	if !strings.Contains(st.Tabs[0].Markdown, "## 第一节\n状态：已评审") || !strings.Contains(st.Tabs[0].Markdown, "<!-- al:lock -->\n状态：待确认") {
		t.Fatalf("unexpected markdown after accepting first-occurrence suggestion:\n%s", st.Tabs[0].Markdown)
	}

	// 3. Duplicate text: FIRST occurrence is locked, SECOND occurrence is unlocked -> REJECTED!
	mdDupFirstLocked := "## 第一节\n<!-- al:lock -->\n状态：待确认\n\n## 第二节\n状态：待确认\n"
	if overlap, _ := SnippetOverlapLocked(mdDupFirstLocked, "状态：待确认", LockedBlocksMap(mdDupFirstLocked)); !overlap {
		t.Fatalf("first occurrence is locked so replacement MUST be rejected")
	}
}

func TestDocsUIAllBlockRenderersConsumePendingLock(t *testing.T) {
	html := EditorHTML()
	start := strings.Index(html, "function markdownToRichHTML(")
	end := strings.Index(html, "function wrapInlineMarker(")
	if start < 0 || end <= start {
		t.Fatalf("could not locate markdownToRichHTML in docs_ui/index.html")
	}
	fnBody := html[start:end]

	// Every block renderer must consume lock attrs via consumeLockAttrs and attach lockedClass(la) + la.
	requiredPatterns := []string{
		`'<p class="doc-block' + lockedClass(la) + '" data-line="' + paraLine + '"' + la`,
		`'<pre class="doc-block doc-code' + lockedClass(la) + '" data-md-type="code" data-lang="' + escapeHtml(lang) + '"' + la`,
		`'<h' + lvl + ' class="doc-block' + lockedClass(la) + '" id="doc-h-' + lineNo + '" data-line="' + lineNo + '"' + la`,
		`'<div class="doc-block doc-table-wrap' + lockedClass(la) + '" data-md-type="table"' + la`,
		`'<hr class="doc-block' + lockedClass(la) + '"' + la`,
		`'<div class="doc-block doc-callout' + lockedClass(la) + '" data-callout="' + escapeHtml(kind) + '"' + la`,
		`'<blockquote class="doc-block' + lockedClass(la) + '"' + la`,
		`'<ul class="doc-block doc-checklist' + lockedClass(la) + '"' + la`,
		`'<ul class="doc-block' + lockedClass(la) + '"' + la`,
		`'<ol class="doc-block' + lockedClass(la) + '"' + la`,
	}
	for _, pat := range requiredPatterns {
		if !strings.Contains(fnBody, pat) {
			t.Errorf("markdownToRichHTML missing lock consumption pattern: %s", pat)
		}
	}
	if got := strings.Count(fnBody, "consumeLockAttrs("); got < 8 {
		t.Errorf("expected consumeLockAttrs called across all block renderer branches (>=8 calls), got %d", got)
	}

	// Also verify CJK & hierarchical duplicate heading keys in ParseMarkdownSections.
	md := "# 第一章\n## 2026 计划\n计划正文\n\n## 2026 总结\n总结正文\n\n## Notes\n第一章笔记\n\n## Notes\n第一章第二段笔记\n\n# 第二章\n## Notes\n第二章笔记\n"
	secs := ParseMarkdownSections(md)
	seen := map[string]bool{}
	for _, s := range secs {
		if seen[s.Key] {
			t.Fatalf("duplicate section key %q across sections: %+v", s.Key, secs)
		}
		seen[s.Key] = true
	}
	for _, wantKey := range []string{"sec:第一章/2026-计划", "sec:第一章/2026-总结", "sec:第一章/notes", "sec:第一章/notes@2", "sec:第二章/notes"} {
		if !seen[wantKey] {
			t.Fatalf("expected hierarchical Unicode section key %q, got keys %+v", wantKey, seen)
		}
	}
}

