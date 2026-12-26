package memory

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPhase1EventL0L1L2AndDeterministicIndex(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	fixed := time.Date(2026, 12, 5, 16, 40, 0, 0, time.FixedZone("CST", 8*3600))
	st.SetClock(func() time.Time { return fixed })

	// 1. Lean skeleton: USER.md + INDEX.md + events/ + daily/ + archive/ (NO empty shell inbox/artifacts).
	for _, rel := range []string{"USER.md", "INDEX.md", "events", "daily", "archive"} {
		if _, err := os.Stat(filepath.Join(root, rel)); err != nil {
			t.Fatalf("missing initialized path %s: %v", rel, err)
		}
	}
	for _, emptyShell := range []string{"inbox", "artifacts", "projects"} {
		if _, err := os.Stat(filepath.Join(root, emptyShell)); err == nil {
			t.Errorf("should not pre-create empty shell directory %s", emptyShell)
		}
	}

	// 2. INDEX.md is Go-managed (LLM cannot overwrite it directly).
	if _, err := st.Write("index", "", "corrupted"); err == nil {
		t.Fatal("expected Write to INDEX.md to be rejected")
	}

	// 3. Secret guardrail blocks API keys.
	if _, err := st.Append("daily", "today", "key is sk-1234567890abcdef123456"); err == nil {
		t.Fatal("expected secret guardrail to reject API key")
	}

	// 4. CreateEvent writes L1 OVERVIEW.md and deterministically updates L0 INDEX.md.
	ev, err := st.CreateEvent("Agent Lite 上下文架构", "落地 OpenViking L0/L1/L2 + 边界异步提炼")
	if err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	if ev.Name != "agent-lite-上下文架构" {
		t.Fatalf("unexpected slug %q", ev.Name)
	}
	idxText, _, err := st.Read("index", "")
	if err != nil || !strings.Contains(idxText, "[agent-lite-上下文架构]") {
		t.Fatalf("INDEX.md missing created event: %q (err=%v)", idxText, err)
	}

	// 5. Append to event writes to L2 notes.md without bloating L1 OVERVIEW.md.
	if _, err := st.Append("event", ev.Name, "确认 DeepSeek KV-Cache 50 倍价差，INDEX 不放 SYSTEM.md"); err != nil {
		t.Fatalf("Append event note: %v", err)
	}
	notesText, _, err := st.Read("event", ev.Name+"/notes")
	if err != nil || !strings.Contains(notesText, "KV-Cache") {
		t.Fatalf("expected L2 notes.md content, got %q (err=%v)", notesText, err)
	}

	// 6. StaticUserPrompt contains ONLY USER.md (no dynamic INDEX.md -> protects KV-Cache!).
	staticPrompt := st.StaticUserPrompt()
	if strings.Contains(staticPrompt, "agent-lite-上下文架构") {
		t.Errorf("StaticUserPrompt must not include dynamic events (KV-Cache protection): %q", staticPrompt)
	}
	digest := st.ActiveIndexDigest(20)
	if !strings.Contains(digest, "agent-lite-上下文架构") {
		t.Errorf("ActiveIndexDigest missing active event: %q", digest)
	}

	// 7. Optimistic lock & UI edit lock protect against async lost updates.
	st.SetEditing("event", ev.Name, true)
	if _, err := st.WriteIfUnchanged("event", ev.Name, "", "overwrite attempt"); err == nil {
		t.Fatal("expected WriteIfUnchanged to respect UI editing lock")
	}
	st.SetEditing("event", ev.Name, false)

	// 8. L1-prioritized Search ranks event OVERVIEW/notes cleanly.
	hits := st.Search("KV-Cache 上下文架构", 5)
	if len(hits) == 0 {
		t.Fatal("expected search hits")
	}
	if hits[0].Scope != "event" && hits[0].Scope != "event_notes" {
		t.Errorf("expected top hit from event tier, got %+v", hits[0])
	}

	// 9. Archiving event moves directory AND deterministically removes it from INDEX.md (zero drift!).
	if err := st.ArchiveEvent(ev.Name); err != nil {
		t.Fatalf("ArchiveEvent: %v", err)
	}
	idxAfter, _, _ := st.Read("index", "")
	if strings.Contains(idxAfter, "[agent-lite-上下文架构]") {
		t.Errorf("INDEX.md should no longer list archived event: %q", idxAfter)
	}
	sum := st.List()
	if len(sum.Events) != 0 || len(sum.Archives) != 1 {
		t.Errorf("expected 0 active events and 1 archive, got events=%d archives=%d", len(sum.Events), len(sum.Archives))
	}
}

func TestApplyDistillPlanGuardrails(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	fixed := time.Date(2026, 12, 5, 16, 45, 0, 0, time.FixedZone("CST", 8*3600))
	st.SetClock(func() time.Time { return fixed })

	// 1. When allowNewEvent=false, unsolicited create_event downgrades safely to daily catch-all.
	msg, err := st.ApplyDistillPlan(DistillPlan{
		Action:     "create_event",
		EventSlug:  "random-one-off",
		EventTitle: "Random One Off",
		Note:       "查了一次东京时间",
	}, false)
	if err != nil || !strings.Contains(msg, "daily") {
		t.Fatalf("expected downgrade to daily, got msg=%q err=%v", msg, err)
	}
	if len(st.List().Events) != 0 {
		t.Fatalf("should not create zombie event when allowNewEvent=false")
	}

	// 2. When allowNewEvent=true, creates event L1 OVERVIEW + L2 notes + deduped USER.md fact.
	msg, err = st.ApplyDistillPlan(DistillPlan{
		Action:         "create_event",
		EventSlug:      "feishu-sync",
		EventTitle:     "飞书工作流同步",
		OverviewUpdate: "# 飞书工作流同步\n\n- 状态：进行中\n- 决定用飞书 CLI 读取消息",
		Note:           "敲定了使用飞书 CLI 同步消息转桌面待办",
		UserFact:       "偏好使用飞书作为主要办公沟通工具",
	}, true)
	if err != nil || !strings.Contains(msg, "feishu-sync") {
		t.Fatalf("expected created event, got msg=%q err=%v", msg, err)
	}
	userTxt, _, _ := st.Read("user", "")
	if !strings.Contains(userTxt, "飞书") {
		t.Errorf("expected durable user fact saved in USER.md: %q", userTxt)
	}

	// 3. Updating while user has OVERVIEW.md open in editor preserves user's OVERVIEW while safely appending L2 note!
	st.SetEditing("event", "feishu-sync", true)
	_, err = st.ApplyDistillPlan(DistillPlan{
		Action:         "update_event",
		EventSlug:      "feishu-sync",
		OverviewUpdate: "# OVERWRITE ATTEMPT",
		Note:           "补充：增加按群组过滤选项",
	}, false)
	if err != nil {
		t.Fatalf("ApplyDistillPlan update: %v", err)
	}
	ovTxt, _, _ := st.Read("event", "feishu-sync")
	if strings.Contains(ovTxt, "OVERWRITE ATTEMPT") {
		t.Errorf("OVERVIEW.md must not be overwritten while editing lock is active")
	}
	notesTxt, _, _ := st.Read("event", "feishu-sync/notes")
	if !strings.Contains(notesTxt, "按群组过滤") {
		t.Errorf("L2 notes.md should still safely append while OVERVIEW is locked: %q", notesTxt)
	}

	// 4. Read-Modify-Merge guardrails: preserves original H1 title & rejects destructive shrinkage.
	st.SetEditing("event", "feishu-sync", false)
	richOV := "# 飞书工作流同步\n\n## 当前结论与方案\n- 核心架构：使用飞书 CLI 定时拉取消息并转成桌面待办\n- 关键约束：不接触剪贴板，所有权限需经用户确认\n- 里程碑：12月18日前完成联调与灰度发布\n- 预算与资源：单人两周迭代完成，复用现有 MCP 框架\n"
	if _, err := st.Write("event", "feishu-sync", richOV); err != nil {
		t.Fatalf("Write rich overview: %v", err)
	}
	// Tiny side-chat summary with a different heading must NOT wipe richOV!
	if _, err := st.ApplyDistillPlanWithMerge(DistillPlan{
		Action:         "update_event",
		EventSlug:      "feishu-sync",
		OverviewUpdate: "# 临时旁聊标题\n\n- 只讨论了按钮颜色",
		Note:           "补充了按钮颜色方案",
	}, false, true); err != nil {
		t.Fatalf("ApplyDistillPlanWithMerge shrink: %v", err)
	}
	afterShrink, _, _ := st.Read("event", "feishu-sync")
	if !strings.Contains(afterShrink, "12月18日前完成联调") {
		t.Errorf("anti-shrinkage guardrail failed; rich OVERVIEW was overwritten: %q", afterShrink)
	}
	// Full merged overview must preserve original H1 title even if model changed heading.
	mergedOV := "# 被改掉的标题\n\n## 当前结论与方案\n- 核心架构：使用飞书 CLI 定时拉取消息并转成桌面待办\n- 关键约束：不接触剪贴板，所有权限需经用户确认\n- 里程碑：12月18日前完成联调与灰度发布\n- 预算与资源：单人两周迭代完成，复用现有 MCP 框架\n- 新增决定：支持按群组过滤与高优提醒\n"
	if _, err := st.ApplyDistillPlanWithMerge(DistillPlan{
		Action:         "update_event",
		EventSlug:      "feishu-sync",
		OverviewUpdate: mergedOV,
		Note:           "支持按群组过滤与高优提醒",
	}, false, true); err != nil {
		t.Fatalf("ApplyDistillPlanWithMerge full: %v", err)
	}
	afterMerge, _, _ := st.Read("event", "feishu-sync")
	if !strings.HasPrefix(afterMerge, "# 飞书工作流同步\n") || !strings.Contains(afterMerge, "支持按群组过滤") {
		t.Errorf("preserveExistingTitle failed: %q", afterMerge)
	}

	// 5. Short-window L2 duplicate note suppression (exact & lightly-rephrased) + no double ### headers.
	if _, err := st.Append("event", "feishu-sync/notes", "支持按群组过滤与高优提醒"); err != nil {
		t.Fatalf("Append dup: %v", err)
	}
	notesAfterDup, _, _ := st.Read("event", "feishu-sync/notes")
	if strings.Count(notesAfterDup, "支持按群组过滤与高优提醒") != 1 {
		t.Errorf("expected duplicate L2 note to be suppressed; got:\n%s", notesAfterDup)
	}

	// Pre-formatted "### ..." heading must NOT be wrapped by another bare "### timestamp" heading.
	prefmt := "### 2026-12-05 16:45 · 敲定报名与茶歇\n- 报名上限 40 人\n- 茶歇 32 份瑞幸加轻食共 509 元，留 91 元缓冲"
	if _, err := st.Append("event", "feishu-sync/notes", prefmt); err != nil {
		t.Fatalf("Append prefmt: %v", err)
	}
	// Lightly rephrased boundary summary of the exact same decision must be deduplicated!
	rephrased := "本次旁聊敲定报名上限 40 人，茶歇采购 32 份瑞幸与轻食总计 509 元并保留 91 元缓冲。"
	if _, err := st.Append("event", "feishu-sync/notes", rephrased); err != nil {
		t.Fatalf("Append rephrased: %v", err)
	}
	notesFinal, _, _ := st.Read("event", "feishu-sync/notes")
	if strings.Contains(notesFinal, "### 2026-12-05 16:45\n### 2026-12-05 16:45") {
		t.Errorf("must not nest double ### timestamp headings:\n%s", notesFinal)
	}
	if strings.Contains(notesFinal, "本次旁聊敲定") {
		t.Errorf("lightly-rephrased duplicate L2 summary should be deduplicated:\n%s", notesFinal)
	}
}

func TestSlugHygieneAndOverviewLineCap(t *testing.T) {
	st := Open(t.TempDir())

	// 1. Truncation to 48 runes must never leave a dangling trailing hyphen.
	sl := SanitizeSlug("/var/folders/19/k4c21tcd5gn762c2tbny9wh40000gn/T/bg-1/result.md")
	if strings.HasSuffix(sl, "-") || strings.HasPrefix(sl, "-") {
		t.Fatalf("SanitizeSlug left dangling hyphen: %q", sl)
	}

	// 2. Path-like event names must be rejected cleanly (preventing bg worker path pollution).
	for _, bad := range []string{
		"/var/folders/19/foo/result.md",
		"deliverables/xinghe-risk",
		"../escape",
		`C:\temp\report`,
	} {
		if _, err := st.Write("event", bad, "# Bad"); err == nil {
			t.Errorf("Write(event, %q) should have rejected path-like slug", bad)
		}
		if _, err := st.Append("event", bad, "- note"); err == nil {
			t.Errorf("Append(event, %q) should have rejected path-like slug", bad)
		}
	}

	// 3. Single-segment "<slug>/notes" shortcut must continue working.
	if _, err := st.Append("event", "launch-demo/notes", "- confirmed"); err != nil {
		t.Fatalf("Append(event, launch-demo/notes) failed: %v", err)
	}

	// 4. OVERVIEW.md > 60 lines and USER.md > 40 lines must be rejected.
	var bigOV strings.Builder
	for i := 0; i < MaxOverviewLines+5; i++ {
		bigOV.WriteString("- line\n")
	}
	if _, err := st.Write("event", "launch-demo", bigOV.String()); err == nil {
		t.Errorf("Write(event) should reject OVERVIEW.md > %d lines", MaxOverviewLines)
	}
	var bigUser strings.Builder
	for i := 0; i < MaxUserLines+5; i++ {
		bigUser.WriteString("- pref\n")
	}
	if _, err := st.Write("user", "", bigUser.String()); err == nil {
		t.Errorf("Write(user) should reject USER.md > %d lines", MaxUserLines)
	}

	// 5. Archived events must still be searchable via Search() and readable via Read("archive", "<slug>/notes").
	if _, err := st.Write("event", "q3-beta", "# Q3 深圳内测\n- 到场 48 人，花费 32,400 元"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("event", "q3-beta/notes", "- 反馈：离线唤醒延迟偏高"); err != nil {
		t.Fatal(err)
	}
	if err := st.ArchiveEvent("q3-beta"); err != nil {
		t.Fatal(err)
	}
	hits := st.Search("深圳内测", 5)
	if len(hits) == 0 || hits[0].Scope != "archive" || hits[0].Name != "q3-beta" {
		t.Fatalf("expected archived event in Search hits, got %+v", hits)
	}
	arNotes, _, err := st.Read("archive", "q3-beta/notes")
	if err != nil || !strings.Contains(arNotes, "离线唤醒延迟") {
		t.Fatalf("expected archived notes readable, got %q err=%v", arNotes, err)
	}
}

func TestL0KeyEntitiesAndRichPreview(t *testing.T) {
	st := Open(t.TempDir())

	// 1. Explicit key-entity line is hoisted into Entry.Entities, INDEX.md, and ActiveIndexDigest,
	//    while boilerplate metadata (状态/创建时间/更新时间) is skipped.
	kyotoOV := strings.Join([]string{
		"# 春节京都家庭行",
		"",
		"- 创建时间：2026-12-01",
		"- **状态**: 筹备中",
		"- 关键实体：父母、京都、关西机场、柏悦酒店",
		"- 去程：2/10 10:20 浦东→关西",
		"- 住宿：京都柏悦 ¥14,800",
	}, "\n")
	if _, err := st.Write("event", "kyoto-family-trip", kyotoOV); err != nil {
		t.Fatal(err)
	}

	// 2. Without an explicit entity line, multi-fact synthesis skips noise and merges top facts.
	tokyoOV := strings.Join([]string{
		"# 1月东京商务出差",
		"",
		"- Status: active",
		"- 更新时间: 2026-12-06",
		"---",
		"- 客户：三井物产（丸之内总部）",
		"- 报销上限：¥18,000",
	}, "\n")
	if _, err := st.Write("event", "tokyo-biz-trip", tokyoOV); err != nil {
		t.Fatal(err)
	}

	idxTxt, _, err := st.Read("index", "")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(idxTxt, "[父母、京都、关西机场、柏悦酒店]") || !strings.Contains(idxTxt, "浦东→关西") {
		t.Errorf("INDEX.md should include extracted key entities + core fact, got:\n%s", idxTxt)
	}
	if strings.Contains(idxTxt, "状态: 筹备中") || strings.Contains(idxTxt, "Status: active") {
		t.Errorf("INDEX.md should skip low-signal status boilerplate, got:\n%s", idxTxt)
	}
	if !strings.Contains(idxTxt, "三井物产") || !strings.Contains(idxTxt, "¥18,000") {
		t.Errorf("INDEX.md should synthesize multi-fact preview when no entity tag is present, got:\n%s", idxTxt)
	}

	digest := st.ActiveIndexDigest(10)
	if !strings.Contains(digest, "[父母、京都、关西机场、柏悦酒店]") || !strings.Contains(digest, "三井物产") {
		t.Errorf("ActiveIndexDigest missing enriched L0 preview:\n%s", digest)
	}
	today := time.Now().Format("2006-01-02")
	if !strings.Contains(digest, "("+today+")") {
		t.Errorf("ActiveIndexDigest should include updated date (%s) matching INDEX.md:\n%s", today, digest)
	}

	// 3. Entity-boosted Search cleanly disambiguates two Japan trips by entity clue.
	hits := st.Search("柏悦酒店 父母", 5)
	if len(hits) == 0 || hits[0].Name != "kyoto-family-trip" {
		t.Fatalf("expected kyoto-family-trip ranked #1 for entity query, got %+v", hits)
	}

	// 4. Full multilingual support: English Entities line + Japanese/Korean/French native slugs.
	enOV := "# Q4 Board Deck\n\n- Status: drafting\n- Entities: Acme Corp, Tokyo, Sarah Chen\n- Deadline: 2026-12-20\n"
	if _, err := st.Write("event", "q4-board-deck", enOV); err != nil {
		t.Fatal(err)
	}
	digestEN := st.ActiveIndexDigest(10)
	if !strings.Contains(digestEN, "[q4-board-deck] Q4 Board Deck") || !strings.Contains(digestEN, "[Acme Corp, Tokyo, Sarah Chen]") {
		t.Errorf("ActiveIndexDigest missing English title/entities:\n%s", digestEN)
	}
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"京都 旅行 プラン", "京都-旅行-プラン"},
		{"서울 출장 계획", "서울-출장-계획"},
		{"Résumé Été 2026", "résumé-été-2026"},
	} {
		if got := SanitizeSlug(tc.in); got != tc.want {
			t.Errorf("SanitizeSlug(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestStaticUserPromptKeepsNewestFactsPastLineCap(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	var b strings.Builder
	b.WriteString("# 用户画像\n")
	for i := 2; i <= 49; i++ {
		fmt.Fprintf(&b, "- 偏好第 %d 条\n", i)
	}
	if err := os.WriteFile(filepath.Join(root, "USER.md"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Append("user", "", "最新事实：周报改用英文"); err != nil {
		t.Fatalf("Append: %v", err)
	}

	got := st.StaticUserPrompt()
	if !strings.Contains(got, "最新事实：周报改用英文") {
		t.Fatalf("the fact appended as line 50 is missing from the prompt:\n%s", got)
	}
	if !strings.Contains(got, "# 用户画像") {
		t.Fatalf("the profile's title was dropped:\n%s", got)
	}
	if n := strings.Count(got, "\n") + 1; n > MaxUserLines {
		t.Fatalf("prompt has %d lines, cap is %d", n, MaxUserLines)
	}
	if !strings.Contains(got, "earlier lines omitted") {
		t.Fatalf("no marker for the omitted lines:\n%s", got)
	}

	// Under the cap nothing is cut or marked.
	short := "# 用户画像\n- a\n- b"
	if out := boundUserProfile(short, MaxUserLines); out != short {
		t.Fatalf("boundUserProfile changed a short profile: %q", out)
	}
}
