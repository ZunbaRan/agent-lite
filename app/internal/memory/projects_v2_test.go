package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProjectV2_NotesTailAndQuarterlyRollover(t *testing.T) {
	tmp := t.TempDir()
	st := Open(tmp)
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.Local)
	st.SetClock(func() time.Time { return now })

	// Lower rollover threshold in test for speed.
	oldThresh, oldKeep := notesRolloverThreshold, notesKeepTail
	notesRolloverThreshold = 10
	notesKeepTail = 4
	defer func() {
		notesRolloverThreshold = oldThresh
		notesKeepTail = oldKeep
	}()

	if _, err := st.CreateProjectSpace("roll-proj", "Rollover Project", "matter", ""); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	for i := 1; i <= 12; i++ {
		now = now.Add(time.Minute)
		if err := st.AppendProjectNote("roll-proj", "user", "main", "milestone entry #"+strings.Repeat("x", 1)+string(rune('A'+i-1))); err != nil {
			t.Fatalf("AppendProjectNote %d: %v", i, err)
		}
	}

	// Archive file 2026-Q4.md must exist with older entries.
	archPath := filepath.Join(tmp, "projects", "roll-proj", "notes_archive", "2026-Q4.md")
	archBytes, err := os.ReadFile(archPath)
	if err != nil {
		t.Fatalf("expected quarterly rollover archive at %s: %v", archPath, err)
	}
	if !strings.Contains(string(archBytes), "entry #xA") {
		t.Fatalf("expected earliest entry in archive, got:\n%s", string(archBytes))
	}

	// Tail-first ReadRecentNotes(limit=3) returns only latest 3 entries (J, K, L).
	recent, err := st.ReadRecentNotes("roll-proj", 3, "")
	if err != nil {
		t.Fatalf("ReadRecentNotes: %v", err)
	}
	if !strings.Contains(recent, "entry #xL") || strings.Contains(recent, "entry #xA") {
		t.Fatalf("tail-first read unexpected:\n%s", recent)
	}

	// Keyword query searches across notes_archive/ too.
	found, err := st.ReadRecentNotes("roll-proj", 5, "entry #xA")
	if err != nil {
		t.Fatalf("ReadRecentNotes(query): %v", err)
	}
	if !strings.Contains(found, "entry #xA") {
		t.Fatalf("expected archived match for query, got:\n%s", found)
	}
}

func TestProjectV2_ExternalMounts_Links_Rules_Subpages_And_Purge(t *testing.T) {
	tmp := t.TempDir()
	st := Open(filepath.Join(tmp, "workspace"))
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.Local)
	st.SetClock(func() time.Time { return now })

	// Write USER.md to verify PurgeProject NEVER touches personal preferences.
	if _, err := st.Write("user", "", "# User Profile\n- Prefer concise Chinese replies\n"); err != nil {
		t.Fatalf("Write USER.md: %v", err)
	}

	// Create two projects: star-sea (target to purge) and linked-deal (references star-sea).
	if _, err := st.CreateProjectSpace("star-sea", "星海并购案", "deal", "Cross-border M&A"); err != nil {
		t.Fatalf("create star-sea: %v", err)
	}
	if _, err := st.CreateProjectSpace("linked-deal", "关联融资案", "deal", "Financing"); err != nil {
		t.Fatalf("create linked-deal: %v", err)
	}

	// 1. Add source to star-sea and cross-link from linked-deal without duplicating file.
	if _, err := st.AddProjectSource("star-sea", "spa_v1.md", []byte("Price is 500M.")); err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}
	links, err := st.LinkProjectSource("linked-deal", "star-sea", "spa_v1.md", "主并购协议")
	if err != nil || len(links) != 1 || links[0].RelPath != "sources/spa_v1.md" {
		t.Fatalf("LinkProjectSource unexpected: links=%+v err=%v", links, err)
	}

	// 2. Bind an external local Mac folder without copying files.
	extDir := filepath.Join(tmp, "mac-local-folder")
	_ = os.MkdirAll(extDir, 0o700)
	_ = os.WriteFile(filepath.Join(extDir, "raw.pdf"), []byte("pdf"), 0o600)
	mounts, err := st.BindExternalFolder("star-sea", extDir, "本地尽调目录")
	if err != nil || len(mounts) != 1 {
		t.Fatalf("BindExternalFolder: mounts=%+v err=%v", mounts, err)
	}

	// 3. Set AGENTS.md rules + issues.md subpage and verify ReadProjectContextDigest surfaces them.
	if _, err := st.SetProjectRules("star-sea", "全稿使用繁体中文，适用香港法。"); err != nil {
		t.Fatalf("SetProjectRules: %v", err)
	}
	h, err := st.WriteProjectSubpage("star-sea", "issues", "# Issues\n- Indemnity cap", "")
	if err != nil || h == "" {
		t.Fatalf("WriteProjectSubpage: h=%q err=%v", h, err)
	}
	digest := st.ReadProjectContextDigest("star-sea")
	for _, want := range []string{"[project_rules]", "适用香港法", "[external_folders]", extDir, "issues.md"} {
		if !strings.Contains(digest, want) {
			t.Fatalf("digest missing %q:\n%s", want, digest)
		}
	}

	// 4. Populate state.db & PersonalWiki with star-sea traces.
	sdb, err := OpenSessionDB(filepath.Join(tmp, "workspace", "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()
	_, _ = sdb.RecordMessage(SessionLogEntry{
		SessionID: "main", SessionKind: "main", Role: "user",
		Content: "星海并购案的尽调发现重大税负问题。", CreatedAt: now,
	})
	_, _ = sdb.RecordMessage(SessionLogEntry{
		SessionID: "main", SessionKind: "main", Role: "user",
		Content: "明天下午三点开团队周会。", CreatedAt: now,
	})
	pw := st.PersonalWiki()
	_, _ = pw.WritePage("client-notes", WikiFrontmatter{Name: "client-notes", Domain: "Clients"},
		"- 星海并购案估值 5 亿 (source: project:star-sea)\n- 一般习惯：周会控制在 30 分钟内\n", "")

	// 5. Execute compliance PurgeProject.
	receipt, err := st.PurgeProject("star-sea", sdb)
	if err != nil {
		t.Fatalf("PurgeProject: %v", err)
	}
	if len(receipt.RemovedDirs) != 1 || receipt.RedactedDBRows < 1 || receipt.CleanedSourceLinks != 1 || receipt.CleanedWikiPages != 1 {
		t.Fatalf("unexpected purge receipt: %+v", receipt)
	}
	// Verify project dir gone, external Mac folder untouched, broken link removed from linked-deal.
	if _, err := os.Stat(filepath.Join(tmp, "workspace", "projects", "star-sea")); !os.IsNotExist(err) {
		t.Fatalf("expected star-sea directory deleted")
	}
	if _, err := os.Stat(filepath.Join(extDir, "raw.pdf")); err != nil {
		t.Fatalf("external local Mac folder must NEVER be deleted by PurgeProject: %v", err)
	}
	if rem := st.ListSourceLinks("linked-deal"); len(rem) != 0 {
		t.Fatalf("expected broken source links cleaned from linked-deal, got %+v", rem)
	}
	// Verify state.db redacted star-sea while keeping unrelated rows.
	hits, _ := sdb.SearchSessions("星海并购案", SessionSearchOpts{Limit: 5})
	if len(hits) != 0 {
		t.Fatalf("expected star-sea redacted from state.db, got %+v", hits)
	}
	keptHits, _ := sdb.SearchSessions("团队周会", SessionSearchOpts{Limit: 5})
	if len(keptHits) != 1 {
		t.Fatalf("expected unrelated state.db row preserved, got %+v", keptHits)
	}
	// Verify PersonalWiki scrubbed star-sea line while keeping unrelated line AND USER.md untouched!
	pg, _ := pw.ReadPage("client-notes")
	if strings.Contains(pg.Raw, "星海并购案") || !strings.Contains(pg.Raw, "30 分钟内") {
		t.Fatalf("unexpected scrubbed personal wiki:\n%s", pg.Raw)
	}
	userTxt, _, _ := st.Read("user", "")
	if !strings.Contains(userTxt, "Prefer concise Chinese replies") {
		t.Fatalf("USER.md must NEVER be modified by PurgeProject, got:\n%s", userTxt)
	}
	// Audit log exists.
	if b, err := os.ReadFile(receipt.AuditLogPath); err != nil || !strings.Contains(string(b), "star-sea") {
		t.Fatalf("expected purge_audit.jsonl entry, err=%v body=%s", err, string(b))
	}
}

func TestProjectV2_PassiveHit_And_AmbiguityGuard(t *testing.T) {
	tmp := t.TempDir()
	st := Open(tmp)
	_, _ = st.CreateProjectSpace("xinghai-ma", "星海并购案", "deal", "")
	_, _ = st.CreateProjectSpace("xinghai-fin", "星海融资案", "deal", "")
	_, _ = st.CreateProjectSpace("apollo-launch", "Apollo Launch", "general", "")

	// 1. Unique single-project passive hit.
	m1 := st.MatchPassiveProjects("帮我查一下 Apollo Launch 的进度", nil)
	if len(m1) != 1 || m1[0].ID != "apollo-launch" {
		t.Fatalf("expected single passive match apollo-launch, got %+v", m1)
	}

	// 2. Ambiguous token matching two projects -> returns BOTH (hard guard!).
	m2 := st.MatchPassiveProjects("星海的合同改好了发你", nil)
	if len(m2) != 2 {
		t.Fatalf("expected 2 ambiguous matches for 星海, got %+v", m2)
	}

	// 3. Exact full title disambiguates cleanly -> returns ONLY that one!
	m3 := st.MatchPassiveProjects("星海并购案的合同改好了发你", nil)
	if len(m3) != 1 || m3[0].ID != "xinghai-ma" {
		t.Fatalf("expected exact disambiguated match xinghai-ma, got %+v", m3)
	}

	// 4. Already mounted project is excluded from passive hit.
	m4 := st.MatchPassiveProjects("Apollo Launch 进度", []string{"apollo-launch"})
	if len(m4) != 0 {
		t.Fatalf("expected mounted project excluded, got %+v", m4)
	}
}

func TestProjectV2_SevenDaySuggestionCooldown(t *testing.T) {
	tmp := t.TempDir()
	st := Open(tmp)
	now := time.Date(2026, 12, 8, 9, 0, 0, 0, time.Local)
	st.SetClock(func() time.Time { return now })

	st.RecordProjectSuggestionDismissed("星海尽调")
	if cooling, _ := st.IsProjectSuggestionCoolingDown("星海尽调"); !cooling {
		t.Fatalf("expected cooldown active immediately after dismissal")
	}
	now = now.Add(6*24*time.Hour + 23*time.Hour)
	if cooling, _ := st.IsProjectSuggestionCoolingDown("星海尽调"); !cooling {
		t.Fatalf("expected cooldown still active at day 6.9")
	}
	now = now.Add(2 * time.Hour)
	if cooling, _ := st.IsProjectSuggestionCoolingDown("星海尽调"); cooling {
		t.Fatalf("expected cooldown expired after 7 days")
	}
}
