package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBuildDreamProposal_NonDestructivePreviewAndDedup(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	fixedNow := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return fixedNow })

	userMD := strings.Join([]string{
		"# 用户画像与偏好",
		"",
		"## Communication",
		"- Prefer concise direct answers",
		"- prefer   concise, direct answers!",
		"- 沟通风格：简洁直接、少废话",
		"* 沟通风格: 简洁直接、少废话。",
		"",
		"## Engineering",
		"- Always write unit tests with race detection enabled for core packages",
		"- Always write unit tests with race detection enabled for core packages!",
		"- [deprecated] Old v1 workflow (2025-01-15)",
		"- Prefer pure-Go SQLite over CGO dependencies",
	}, "\n") + "\n"

	if _, err := st.Write("user", "", userMD); err != nil {
		t.Fatalf("write USER.md: %v", err)
	}

	// Create 3 daily notes with recurring topics (#sqlite-wal, [[release-pipeline]],
	// repeated heading "Latency Budget") plus an already-existing wiki page ("existing-topic").
	if _, err := st.Write("daily", "2026-12-10", strings.Join([]string{
		"# 2026-12-10 杂事与日志",
		"- [09:00] Benchmarked #sqlite-wal throughput under concurrent writers",
		"- [11:00] Discussed [[release-pipeline]] canary rollout gates",
		"- [12:00] Noted #existing-topic updates",
		"## Latency Budget",
		"- Keep P95 dream consolidation under 10ms",
	}, "\n")); err != nil {
		t.Fatalf("write daily 1: %v", err)
	}
	if _, err := st.Write("daily", "2026-12-11", strings.Join([]string{
		"# 2026-12-11 杂事与日志",
		"- [10:30] Tuned #sqlite-wal busy_timeout to 5000ms",
		"- [14:00] Automated [[release-pipeline]] checksum signing",
		"- [15:00] Reviewed #existing-topic roadmap",
		"- [16:00] Single-day mention #one-off-tag should not be promoted",
		"## Latency Budget",
		"- Verified dream preview runs in < 2ms with zero LLM calls",
	}, "\n")); err != nil {
		t.Fatalf("write daily 2: %v", err)
	}
	// An older (>30d) daily note to verify StaleCount picks it up without modifying it.
	if _, err := st.Write("daily", "2026-10-01", "# 2026-10-01 杂事与日志\n- [09:00] Old log entry\n"); err != nil {
		t.Fatalf("write old daily: %v", err)
	}

	// Pre-populate an existing wiki page so dream skips promoting it.
	wikiDir := filepath.Join(root, "wiki")
	if err := os.MkdirAll(wikiDir, 0o700); err != nil {
		t.Fatal(err)
	}
	existingWikiRaw := "---\nname: existing-topic\ndescription: Already documented\n---\n\n# Existing Topic\n"
	if err := os.WriteFile(filepath.Join(wikiDir, "existing-topic.md"), []byte(existingWikiRaw), 0o600); err != nil {
		t.Fatal(err)
	}

	beforeUser, _, err := st.Read("user", "")
	if err != nil {
		t.Fatalf("read USER.md before dream: %v", err)
	}

	start := time.Now()
	prop, err := st.BuildDreamProposal()
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("BuildDreamProposal: %v", err)
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("BuildDreamProposal took %v; expected fast zero-LLM execution", elapsed)
	}

	// 1. Live USER.md and wiki/ MUST remain 100% untouched before Apply.
	afterUser, _, err := st.Read("user", "")
	if err != nil {
		t.Fatalf("read USER.md after dream: %v", err)
	}
	if afterUser != beforeUser {
		t.Fatalf("live USER.md was mutated during BuildDreamProposal!\nbefore:\n%s\nafter:\n%s", beforeUser, afterUser)
	}
	if _, err := os.Stat(filepath.Join(wikiDir, "sqlite-wal.md")); !os.IsNotExist(err) {
		t.Fatalf("wiki/sqlite-wal.md should not exist before Apply")
	}

	// 2. Verify proposal fields & deduplication preserving section headings and ordering.
	if prop.Status != DreamStatusPending {
		t.Fatalf("Status = %q, want %q", prop.Status, DreamStatusPending)
	}
	if prop.DuplicatesRemoved != 3 {
		t.Fatalf("DuplicatesRemoved = %d, want 3\nproposed:\n%s", prop.DuplicatesRemoved, prop.ProposedUserMD)
	}
	if prop.StaleCount < 2 {
		t.Errorf("StaleCount = %d, want >= 2 (deprecated USER line + >30d daily note)", prop.StaleCount)
	}
	if prop.OriginalUserMD != beforeUser {
		t.Errorf("OriginalUserMD mismatch")
	}
	for _, mustKeep := range []string{
		"# 用户画像与偏好",
		"## Communication",
		"- Prefer concise direct answers",
		"- 沟通风格：简洁直接、少废话",
		"## Engineering",
		"- Always write unit tests with race detection enabled for core packages",
		"- Prefer pure-Go SQLite over CGO dependencies",
	} {
		if !strings.Contains(prop.ProposedUserMD, mustKeep) {
			t.Errorf("ProposedUserMD missing expected line %q:\n%s", mustKeep, prop.ProposedUserMD)
		}
	}
	if strings.Count(prop.ProposedUserMD, "简洁直接") != 1 {
		t.Errorf("expected CJK duplicate removed, got:\n%s", prop.ProposedUserMD)
	}
	if strings.Index(prop.ProposedUserMD, "## Communication") > strings.Index(prop.ProposedUserMD, "## Engineering") {
		t.Errorf("section ordering was not preserved:\n%s", prop.ProposedUserMD)
	}

	// 3. Verify recurring topics promoted and existing/one-off topics excluded.
	gotSlugs := map[string]DreamTopic{}
	for _, tp := range prop.PromotedTopics {
		gotSlugs[tp.Slug] = tp
	}
	for _, wantSlug := range []string{"sqlite-wal", "release-pipeline", "latency-budget"} {
		tp, ok := gotSlugs[wantSlug]
		if !ok {
			t.Errorf("expected promoted topic %q, got %+v", wantSlug, prop.PromotedTopics)
			continue
		}
		if tp.Mentions < 2 || len(tp.Snippets) < 2 {
			t.Errorf("topic %q expected >=2 mentions & snippets, got %+v", wantSlug, tp)
		}
	}
	if _, ok := gotSlugs["existing-topic"]; ok {
		t.Errorf("existing-topic already has a wiki page and should not be promoted")
	}
	if _, ok := gotSlugs["one-off-tag"]; ok {
		t.Errorf("one-off-tag only appeared in 1 daily note and should not be promoted")
	}

	// 4. Verify proposal persisted under .dream_proposals/<id>.json and visible via ListDreamProposals.
	propFile := filepath.Join(root, ".dream_proposals", prop.ID+".json")
	if _, err := os.Stat(propFile); err != nil {
		t.Fatalf("expected proposal JSON at %s: %v", propFile, err)
	}
	listed, err := st.ListDreamProposals()
	if err != nil || len(listed) != 1 || listed[0].ID != prop.ID {
		t.Fatalf("ListDreamProposals = %+v (err=%v)", listed, err)
	}
}

func TestApplyDreamProposal_CreatesBackupUpdatesUserAndPromotesWiki(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	fixedNow := time.Date(2026, 12, 12, 12, 30, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return fixedNow })

	origUser := "# User Profile\n\n## Habits\n- Review PRs before noon\n- review prs before noon.\n- Keep notes in Markdown\n"
	if _, err := st.Write("user", "", origUser); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write("daily", "2026-12-10", "# 2026-12-10\n- Working on #vector-index compaction\n- Exploring [[zero-copy-io]] design\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write("daily", "2026-12-11", "# 2026-12-11\n- Shipped #vector-index benchmark\n- Benchmarked [[zero-copy-io]] ring buffer\n"); err != nil {
		t.Fatal(err)
	}

	prop, err := st.BuildDreamProposal()
	if err != nil {
		t.Fatalf("BuildDreamProposal: %v", err)
	}
	if prop.DuplicatesRemoved != 1 {
		t.Fatalf("expected 1 duplicate removed, got %d", prop.DuplicatesRemoved)
	}

	// Simulate an existing wiki page created concurrently BEFORE Apply -> Apply must NOT overwrite it!
	wikiDir := filepath.Join(root, "wiki")
	if err := os.MkdirAll(wikiDir, 0o700); err != nil {
		t.Fatal(err)
	}
	handwritten := "---\nname: zero-copy-io\ndescription: Handwritten page\n---\n\n# Handcrafted Notes\nDo not clobber me.\n"
	if err := os.WriteFile(filepath.Join(wikiDir, "zero-copy-io.md"), []byte(handwritten), 0o600); err != nil {
		t.Fatal(err)
	}

	backupPath, err := st.ApplyDreamProposal(prop.ID)
	if err != nil {
		t.Fatalf("ApplyDreamProposal: %v", err)
	}

	// 1. Backup must exist under .dream_backups/USER-*.md with original live USER.md contents.
	if !strings.HasPrefix(backupPath, filepath.Join(root, ".dream_backups", "USER-")) {
		t.Fatalf("unexpected backupPath %q", backupPath)
	}
	bakBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	if string(bakBytes) != origUser {
		t.Fatalf("backup content mismatch:\ngot:\n%s\nwant:\n%s", string(bakBytes), origUser)
	}

	// 2. Live USER.md must now equal ProposedUserMD.
	liveUser, _, err := st.Read("user", "")
	if err != nil {
		t.Fatal(err)
	}
	if liveUser != prop.ProposedUserMD {
		t.Fatalf("live USER.md mismatch:\ngot:\n%s\nwant:\n%s", liveUser, prop.ProposedUserMD)
	}
	if strings.Contains(liveUser, "review prs before noon.") {
		t.Errorf("duplicate line still present after apply:\n%s", liveUser)
	}

	// 3. New promoted topic page created cleanly under wiki/vector-index.md.
	promotedBytes, err := os.ReadFile(filepath.Join(wikiDir, "vector-index.md"))
	if err != nil {
		t.Fatalf("expected wiki/vector-index.md created: %v", err)
	}
	if !strings.Contains(string(promotedBytes), "name: vector-index") || !strings.Contains(string(promotedBytes), "benchmark") {
		t.Errorf("unexpected promoted wiki page content:\n%s", string(promotedBytes))
	}

	// 4. Pre-existing wiki/zero-copy-io.md MUST NOT be overwritten.
	existingAfter, err := os.ReadFile(filepath.Join(wikiDir, "zero-copy-io.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(existingAfter) != handwritten {
		t.Fatalf("ApplyDreamProposal overwrote existing wiki page!\ngot:\n%s", string(existingAfter))
	}

	// 5. Proposal status is now applied and cannot be applied again or discarded.
	reloaded, err := st.GetDreamProposal(prop.ID)
	if err != nil || reloaded.Status != DreamStatusApplied {
		t.Fatalf("reloaded proposal = %+v (err=%v)", reloaded, err)
	}
	if _, err := st.ApplyDreamProposal(prop.ID); err == nil {
		t.Fatalf("expected error re-applying already applied proposal")
	}
	if err := st.DiscardDreamProposal(prop.ID); err == nil {
		t.Fatalf("expected error discarding already applied proposal")
	}
}

func TestDiscardDreamProposal_LeavesLiveFilesUntouched(t *testing.T) {
	root := t.TempDir()
	st := Open(root)

	origUser := "# User Profile\n- Keep it simple\n- keep it simple!\n"
	if _, err := st.Write("user", "", origUser); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write("daily", "2026-12-10", "# 2026-12-10\n- Note about #cache-tuning\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write("daily", "2026-12-11", "# 2026-12-11\n- More on #cache-tuning\n"); err != nil {
		t.Fatal(err)
	}

	prop, err := st.BuildDreamProposal()
	if err != nil {
		t.Fatalf("BuildDreamProposal: %v", err)
	}
	if err := st.DiscardDreamProposal(prop.ID); err != nil {
		t.Fatalf("DiscardDreamProposal: %v", err)
	}

	// Live USER.md unchanged.
	liveUser, _, err := st.Read("user", "")
	if err != nil {
		t.Fatal(err)
	}
	if liveUser != origUser {
		t.Fatalf("live USER.md changed after discard:\ngot:\n%s\nwant:\n%s", liveUser, origUser)
	}
	// No wiki directory or backups created.
	if _, err := os.Stat(filepath.Join(root, "wiki", "cache-tuning.md")); !os.IsNotExist(err) {
		t.Fatalf("expected no wiki page created on discard")
	}
	if _, err := os.Stat(filepath.Join(root, ".dream_backups")); !os.IsNotExist(err) {
		t.Fatalf("expected no backup directory created on discard")
	}
	// Proposal marked discarded and cannot be applied.
	reloaded, err := st.GetDreamProposal(prop.ID)
	if err != nil || reloaded.Status != DreamStatusDiscarded {
		t.Fatalf("reloaded proposal = %+v (err=%v)", reloaded, err)
	}
	if _, err := st.ApplyDreamProposal(prop.ID); err == nil {
		t.Fatalf("expected error applying discarded proposal")
	}
}

func TestDreamProposals_ListOrderNearDedupAndValidation(t *testing.T) {
	root := t.TempDir()
	st := Open(root)

	now := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })

	userMD := strings.Join([]string{
		"# Preferences",
		"- Always prefer concise direct responses without filler words",
		"- Always prefer concise, direct responses without extra filler words",
		"- Keep Go backend binaries self-contained with zero CGO",
	}, "\n") + "\n"
	if _, err := st.Write("user", "", userMD); err != nil {
		t.Fatal(err)
	}

	p1, err := st.BuildDreamProposal()
	if err != nil {
		t.Fatal(err)
	}
	if p1.DuplicatesRemoved != 1 {
		t.Fatalf("expected 1 near-duplicate removed, got %d\nproposed:\n%s", p1.DuplicatesRemoved, p1.ProposedUserMD)
	}

	now = now.Add(5 * time.Minute)
	p2, err := st.BuildDreamProposal()
	if err != nil {
		t.Fatal(err)
	}

	list, err := st.ListDreamProposals()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != p2.ID || list[1].ID != p1.ID {
		t.Fatalf("expected newest-first proposal order [%s, %s], got %+v", p2.ID, p1.ID, list)
	}

	// Path traversal and missing IDs must fail safely.
	for _, badID := range []string{"", "../USER", "a/b", "nonexistent-id"} {
		if _, err := st.ApplyDreamProposal(badID); err == nil {
			t.Errorf("ApplyDreamProposal(%q) expected error", badID)
		}
		if err := st.DiscardDreamProposal(badID); err == nil {
			t.Errorf("DiscardDreamProposal(%q) expected error", badID)
		}
	}
}
