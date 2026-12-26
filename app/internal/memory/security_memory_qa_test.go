package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestP0_8_StrictProjectIsolation(t *testing.T) {
	dir := t.TempDir()
	st := Open(dir)
	sdb, err := OpenSessionDB(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	// Create one normal project and one strictly isolated project.
	pub, err := st.CreateProjectSpace("public-deal", "公开项目Alpha", "deal", "Normal shared deal")
	if err != nil {
		t.Fatalf("create public: %v", err)
	}
	sec, err := st.CreateProjectSpace("secret-merger", "绝密并购案Omega", "deal", "Top secret acquisition")
	if err != nil {
		t.Fatalf("create secret: %v", err)
	}
	if err := st.SetProjectScope(sec.ID, "isolated"); err != nil {
		t.Fatalf("SetProjectScope: %v", err)
	}
	if !st.IsProjectIsolated(sec.ID) {
		t.Fatalf("expected %s to be isolated", sec.ID)
	}
	if st.IsProjectIsolated(pub.ID) {
		t.Fatalf("expected %s not to be isolated", pub.ID)
	}
	isoSet := st.IsolatedProjectIDs()
	if !isoSet[sec.ID] || isoSet[pub.ID] {
		t.Fatalf("unexpected IsolatedProjectIDs: %+v", isoSet)
	}

	// Write confidential facts into the isolated project's wiki and a bound side session.
	secWiki, err := st.ProjectWiki(sec.ID)
	if err != nil {
		t.Fatalf("ProjectWiki: %v", err)
	}
	_, err = secWiki.AppendFact("valuation", WikiFrontmatter{
		Name: "valuation", Domain: "Deal", Description: "绝密并购案Omega 估值底价",
	}, "- 绝密并购案Omega 底价为 9876 万美元 (source: cfo.md)")
	if err != nil {
		t.Fatalf("AppendFact: %v", err)
	}

	past := time.Now().Add(-10 * time.Minute)
	_, err = sdb.RecordMessage(SessionLogEntry{
		SessionID: "side-secret", SessionKind: "side", SessionTitle: "绝密并购",
		BoundProjects: []string{sec.ID}, Role: "user",
		Content: "绝密并购案Omega 的暗号是 ZEBRA9988，估值底价 9876 万美元", CreatedAt: past,
	})
	if err != nil {
		t.Fatalf("RecordMessage secret: %v", err)
	}
	_, err = sdb.RecordMessage(SessionLogEntry{
		SessionID: "side-public", SessionKind: "side", SessionTitle: "公开讨论",
		BoundProjects: []string{pub.ID}, Role: "user",
		Content: "公开项目Alpha 的进度一切正常，暗号 ZEBRA9988 对比测试", CreatedAt: past,
	})
	if err != nil {
		t.Fatalf("RecordMessage public: %v", err)
	}

	// 1. Passive routing in Main Chat (unmounted) MUST ignore isolated project.
	dec := st.AnalyzeProjectRouting(ProjectRoutingRequest{
		UserText:        "查一下绝密并购案Omega 的估值底价",
		SessionKind:     "main",
		MountedProjects: nil,
	})
	if dec.Kind == RoutePassiveHit || dec.Kind == RouteSwitchHint || dec.Kind == RouteAmbiguity {
		for _, m := range dec.MatchedProjects {
			if m.ID == sec.ID {
				t.Fatalf("isolated project leaked into AnalyzeProjectRouting: %+v", dec)
			}
		}
	}
	if hits := st.MatchPassiveProjects("绝密并购案Omega", nil); len(hits) != 0 {
		t.Fatalf("isolated project leaked into MatchPassiveProjects: %+v", hits)
	}

	// 2. BuildAutoRecall in Main Chat MUST exclude isolated project wiki & transcripts.
	eng := NewAutoWikiEngine(st, sdb, AutoWikiConfig{})
	mainRecall := eng.BuildAutoRecall("绝密并购案Omega ZEBRA9988 9876", nil)
	if strings.Contains(mainRecall, "9876") || strings.Contains(mainRecall, "绝密并购案Omega") {
		t.Fatalf("isolated project leaked into Main Chat auto_recall:\n%s", mainRecall)
	}

	// 3. Inside the isolated project's own mounted session, routing and project wiki work!
	secDec := st.AnalyzeProjectRouting(ProjectRoutingRequest{
		UserText:        "更新绝密并购案Omega 的估值",
		SessionKind:     "side",
		MountedProjects: []string{sec.ID},
	})
	if secDec.Kind != RouteMountedStay {
		t.Fatalf("expected RouteMountedStay inside isolated project's own session, got %+v", secDec)
	}
	secRecall := eng.BuildAutoRecall("绝密并购案Omega 9876", []string{sec.ID})
	if !strings.Contains(secRecall, "9876") {
		t.Fatalf("expected isolated project recall inside its own mounted session, got:\n%s", secRecall)
	}
}

func TestP0_11_SecretPatternCoversAll8Formats(t *testing.T) {
	dir := t.TempDir()
	st := Open(dir)
	sdb, err := OpenSessionDB(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	secrets := []struct {
		name string
		val  string
	}{
		{"openai_proj", "key=sk-proj-abc1234567890XYZ_98765"},
		{"anthropic", "key=sk-ant-api03-abcdef1234567890xyz"},
		{"github_classic", "token: ghp_1234567890abcdefghij123456"},
		{"github_pat", "token: github_pat_11ABCDEF0123456789_abcdef012345"},
		{"slack_bot", "slack xoxb-1234567890-1234567890-abcdef1234"},
		{"google_api", "AIzaSyDaGmWKa4JsXZ-HjGw7ISLn_3namBGqe"},
		{"aws_access_key", "aws AKIAIOSFODNN7EXAMPLE"},
		{"stripe_live_sk", "stripe sk_live_51H7abc1234567890123456"},
		{"stripe_live_rk", "stripe rk_live_51H7abc1234567890123456"},
		{"bearer_jwt", "Authorization: Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0In0.sig"},
		{"pem_private_key", "-----BEGIN RSA PRIVATE KEY-----"},
	}

	for _, tc := range secrets {
		if _, err := st.Write("daily", "2026-12-13", tc.val); err == nil {
			t.Errorf("secret %s (%q) was NOT rejected by Store.Write", tc.name, tc.val)
		}
		if _, err := st.PersonalWiki().AppendFact("sec-test", WikiFrontmatter{Name: "sec-test"}, tc.val); !errors.Is(err, ErrSecretRejected) {
			t.Errorf("secret %s (%q) was NOT rejected by WikiStore.AppendFact (err=%v)", tc.name, tc.val, err)
		}
		// The transcript keeps the turn but never the credential itself.
		id, err := sdb.RecordMessage(SessionLogEntry{SessionID: "main", Role: "user", Content: tc.val})
		if err != nil || id == 0 {
			t.Errorf("turn with secret %s (%q) was not recorded redacted (id=%d err=%v)", tc.name, tc.val, id, err)
			continue
		}
		var stored, searchText string
		if err := sdb.db.QueryRow(`SELECT content, search_text FROM session_messages WHERE id = ?`, id).Scan(&stored, &searchText); err != nil {
			t.Fatalf("read back %s: %v", tc.name, err)
		}
		secret := secretPattern.FindString(tc.val)
		if secret == "" || strings.Contains(stored, secret) || strings.Contains(searchText, secret) || secretPattern.MatchString(stored) {
			t.Errorf("secret %s leaked into state.db: content=%q", tc.name, stored)
		}
		if !strings.Contains(stored, RedactedSecret) {
			t.Errorf("secret %s: want %s in stored content, got %q", tc.name, RedactedSecret, stored)
		}
	}

	// Normal hyphenated text must NOT false-positive.
	safe := "Please review task-implementation-plan and disk-space-allocation-report today."
	if _, err := st.Write("daily", "2026-12-13", safe); err != nil {
		t.Fatalf("safe text falsely rejected: %v", err)
	}
}

func TestP1_6_UTF8SafeTruncationMemory(t *testing.T) {
	// 1. truncateUTF8Bytes preserves valid UTF-8 on every byte boundary.
	zh := strings.Repeat("中文测试字符边界安全", 200)
	for _, limit := range []int{1, 2, 3, 4, 5, 17, 64, 950, 1200, 1800} {
		got := truncateUTF8Bytes(zh, limit)
		if !utf8.ValidString(got) {
			t.Fatalf("truncateUTF8Bytes(limit=%d) produced invalid UTF-8", limit)
		}
		if len(got) > limit {
			t.Fatalf("truncateUTF8Bytes(limit=%d) exceeded byte limit: %d", limit, len(got))
		}
	}

	// 2. WikiStore SKILL.md description truncation > 950 bytes with CJK.
	dir := t.TempDir()
	w := OpenWiki(filepath.Join(dir, "wiki"), "zh-wiki", strings.Repeat("汉字描述", 400))
	sk, err := w.ReadPage("SKILL")
	if err != nil {
		t.Fatalf("ReadPage SKILL: %v", err)
	}
	if !utf8.ValidString(sk.Raw) {
		t.Fatalf("SKILL.md contains invalid UTF-8 after truncation")
	}

	// 3. AutoWikiEngine BuildAutoRecall truncation with CJK.
	st := Open(dir)
	sdb, _ := OpenSessionDB(filepath.Join(dir, "state.db"))
	defer sdb.Close()
	_, _ = st.PersonalWiki().AppendFact("long-zh", WikiFrontmatter{
		Name: "long-zh", Domain: "Test", Description: "超长中文测试页面",
	}, "- "+strings.Repeat("这是一段非常长的中文记忆内容用于验证截断不会产生乱码", 60))
	eng := NewAutoWikiEngine(st, sdb, AutoWikiConfig{MaxRecallChars: 55})
	rec := eng.BuildAutoRecall("超长中文测试页面", nil)
	if rec == "" || !utf8.ValidString(rec) {
		t.Fatalf("BuildAutoRecall produced empty or invalid UTF-8: %q", rec)
	}
}

func TestP1_7_8_10_MemoryLifecycleAndPurge(t *testing.T) {
	dir := t.TempDir()
	st := Open(dir)

	// 1. Wiki near-duplicate dedup + ResolveConflict + CompileWiki self-conflict prevention.
	pw := st.PersonalWiki()
	_, err := pw.AppendFact("profile", WikiFrontmatter{Name: "profile", Domain: "Profile"}, "- 用户偏好简洁的中文回答 (source: auto-dream:2026-12-01)")
	if err != nil {
		t.Fatalf("AppendFact 1: %v", err)
	}
	_, err = pw.AppendFact("profile", WikiFrontmatter{Name: "profile", Domain: "Profile"}, "- 用户偏好简洁的中文回答 (source: auto-dream:2026-12-05)")
	if err != nil {
		t.Fatalf("AppendFact 2: %v", err)
	}
	pg, _ := pw.ReadPage("profile")
	if strings.Count(pg.Body, "用户偏好简洁的中文回答") != 1 {
		t.Fatalf("expected near-duplicate profile bullet to be deduped, got:\n%s", pg.Body)
	}

	// BuildDreamProposal syncs wiki/profile.md into USER.md with 0 daily files!
	prop, err := st.BuildDreamProposal()
	if err != nil {
		t.Fatalf("BuildDreamProposal: %v", err)
	}
	if !strings.Contains(prop.ProposedUserMD, "用户偏好简洁的中文回答") {
		t.Fatalf("expected BuildDreamProposal to sync wiki/profile.md into ProposedUserMD, got:\n%s", prop.ProposedUserMD)
	}

	// ApplyDreamProposal respects editing lock on user:.
	st.SetEditing("user", "", true)
	if _, err := st.ApplyDreamProposal(prop.ID); !errors.Is(err, ErrEditingLocked) {
		t.Fatalf("expected ErrEditingLocked when USER.md is open in editor, got: %v", err)
	}
	st.SetEditing("user", "", false)

	// ApplyDreamProposal verifies live USER.md matches prop.OriginalUserMD.
	if _, err := st.Write("user", "", "# User Profile\n- Concurrent manual edit\n"); err != nil {
		t.Fatalf("Write user: %v", err)
	}
	if _, err := st.ApplyDreamProposal(prop.ID); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict after concurrent USER.md edit, got: %v", err)
	}

	// Fresh proposal succeeds and writes synced profile fact into live USER.md.
	prop2, err := st.BuildDreamProposal()
	if err != nil {
		t.Fatalf("BuildDreamProposal 2: %v", err)
	}
	if _, err := st.ApplyDreamProposal(prop2.ID); err != nil {
		t.Fatalf("ApplyDreamProposal 2: %v", err)
	}
	liveUser, _, _ := st.Read("user", "")
	if !strings.Contains(liveUser, "用户偏好简洁的中文回答") {
		t.Fatalf("expected applied USER.md to include synced profile fact, got:\n%s", liveUser)
	}

	// Self-conflict prevention in CompileWiki & ResolveConflict on WikiStore.
	w2 := OpenWiki(filepath.Join(dir, "w2"), "w2", "test")
	callN := 0
	mockLLM := func(ctx context.Context, sys, usr string, maxTok int) (string, error) {
		callN++
		if callN == 1 {
			return `{"summary":"s","pages":[{"slug":"alpha","domain":"D","description":"Alpha","facts":["- Alpha fact 1"]},{"slug":"beta","domain":"D","description":"Beta","facts":["- Beta fact 1"]}]}`, nil
		}
		// Organizer emits one self-conflict (alpha vs alpha) and one real cross-page conflict (alpha vs beta).
		return `{"conflicts":[{"slug":"alpha","conflict_line":"CONFLICT: [[alpha]] says 1; [[alpha]] says 2"},{"slug":"alpha","conflict_line":"CONFLICT: [[alpha]] says 1; [[beta]] says 2"}]}`, nil
	}
	rep, err := CompileWiki(context.Background(), w2, mockLLM, CompileInput{
		Kind:    CompileKindCorpus,
		Sources: map[string]string{"doc.md": "hello"},
	})
	if err != nil {
		t.Fatalf("CompileWiki: %v", err)
	}
	if rep.ConflictsAdded != 1 {
		t.Fatalf("expected self-conflict skipped and only 1 real conflict added, got %d", rep.ConflictsAdded)
	}
	resolved, err := w2.ResolveConflict("alpha", "Confirmed value is 2 per CFO")
	if err != nil {
		t.Fatalf("ResolveConflict: %v", err)
	}
	if resolved.Conflicts != 0 || !strings.Contains(resolved.Body, "Confirmed value is 2") {
		t.Fatalf("expected conflict cleared and resolution recorded, got conflicts=%d body=%s", resolved.Conflicts, resolved.Body)
	}

	// Subdirectory SetEditing lock uses cleanSlug.
	w2.SetEditing("legal/spa-terms", true)
	if !w2.IsEditing("legal/spa-terms") {
		t.Fatalf("expected IsEditing true for subdir slug")
	}
	if _, err := w2.AppendFact("legal/spa-terms", WikiFrontmatter{Name: "spa-terms"}, "- clause"); !errors.Is(err, ErrEditingLocked) {
		t.Fatalf("expected ErrEditingLocked for locked subdir slug, got %v", err)
	}
	w2.SetEditing("legal/spa-terms", false)

	// PurgeProject scrubs daily/*.md, events/, and context_receipts.jsonl while keeping USER.md.
	pMeta, err := st.CreateProjectSpace("client-zeta", "泽塔客户案", "matter", "Zeta legal matter")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	_, _ = st.Write("daily", "2026-12-13", "# 2026-12-13\n- 泽塔客户案 讨论纪要\n- 普通团队午餐\n")
	_, _ = st.Write("event", "client-zeta", "# 泽塔客户案\n- 机密细节\n")
	_, _ = st.Write("event", "other-ev", "# Other\n- 提到 泽塔客户案 一句\n- 无关事项保留\n")
	_ = st.RecordContextReceipt(ContextReceipt{
		SessionID:       "main",
		PromptPreview:   "查询 泽塔客户案",
		MountedProjects: []string{pMeta.ID},
	})
	_ = st.RecordContextReceipt(ContextReceipt{
		SessionID:     "main",
		PromptPreview: "普通无关提问",
	})
	if _, err := st.PurgeProject(pMeta.ID, nil); err != nil {
		t.Fatalf("PurgeProject: %v", err)
	}
	dailyAfter, _, _ := st.Read("daily", "2026-12-13")
	if strings.Contains(dailyAfter, "泽塔客户案") || !strings.Contains(dailyAfter, "普通团队午餐") {
		t.Fatalf("daily not properly scrubbed:\n%s", dailyAfter)
	}
	if _, err := os.Stat(filepath.Join(dir, "events", "client-zeta")); !os.IsNotExist(err) {
		t.Fatalf("matching event dir events/client-zeta was not removed")
	}
	otherEv, _, _ := st.Read("event", "other-ev")
	if strings.Contains(otherEv, "泽塔客户案") || !strings.Contains(otherEv, "无关事项保留") {
		t.Fatalf("other event not properly scrubbed:\n%s", otherEv)
	}
	receiptsRaw, _ := os.ReadFile(filepath.Join(dir, "context_receipts.jsonl"))
	if strings.Contains(string(receiptsRaw), "client-zeta") || strings.Contains(string(receiptsRaw), "泽塔客户案") {
		t.Fatalf("context_receipts.jsonl still contains purged project:\n%s", string(receiptsRaw))
	}
	if !strings.Contains(string(receiptsRaw), "普通无关提问") {
		t.Fatalf("unrelated context receipt was unexpectedly deleted")
	}
}

func TestP2_SessionDB_WindowZeroAndDeleteSession(t *testing.T) {
	dir := t.TempDir()
	sdb, err := OpenSessionDB(filepath.Join(dir, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	base := time.Now().Add(-1 * time.Hour)
	_, _ = sdb.RecordMessage(SessionLogEntry{SessionID: "s1", Role: "user", Content: "preceding turn alpha", CreatedAt: base})
	_, _ = sdb.RecordMessage(SessionLogEntry{SessionID: "s1", Role: "assistant", Content: "target needle QUARTZ77", CreatedAt: base.Add(time.Minute)})
	_, _ = sdb.RecordMessage(SessionLogEntry{SessionID: "s1", Role: "user", Content: "following turn beta", CreatedAt: base.Add(2 * time.Minute)})

	hits, err := sdb.SearchSessions("QUARTZ77", SessionSearchOpts{Limit: 5, Window: 0})
	if err != nil || len(hits) != 1 {
		t.Fatalf("expected 1 hit, got %d err=%v", len(hits), err)
	}
	if len(hits[0].Before) != 0 || len(hits[0].After) != 0 {
		t.Fatalf("expected Window: 0 preserved (no neighbors), got Before=%v After=%v", hits[0].Before, hits[0].After)
	}

	n, err := sdb.DeleteSession("s1")
	if err != nil || n != 3 {
		t.Fatalf("expected DeleteSession to remove 3 rows, got n=%d err=%v", n, err)
	}
	after, _ := sdb.SearchSessions("QUARTZ77", SessionSearchOpts{Limit: 5})
	if len(after) != 0 {
		t.Fatalf("expected 0 hits after DeleteSession, got %d", len(after))
	}
}
