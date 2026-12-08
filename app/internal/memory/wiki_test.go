package memory

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWikiStore_Frontmatter_CAS_EditLock_Limits(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "wiki")
	w := OpenWiki(dir, "personal-memory", "Test knowledge wiki.")

	pg, err := w.WritePage("xinghai-deal", WikiFrontmatter{
		Domain:      "Deals",
		Description: "Xinghai Capital Hong Kong M&A summary.",
	}, "- Liability cap is HK$5M (source: cfo-email.md, 2026-12-06)", "")
	if err != nil {
		t.Fatalf("WritePage: %v", err)
	}
	if pg.Frontmatter.Name != "xinghai-deal" || pg.Hash == "" {
		t.Fatalf("unexpected page metadata: %+v", pg)
	}

	// Optimistic CAS failure when hash is stale.
	_, err = w.WritePage("xinghai-deal", pg.Frontmatter, pg.Body+"\n- Extra", "stale-hash")
	if !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict, got %v", err)
	}
	// CAS succeeds with matching hash.
	pg2, err := w.WritePage("xinghai-deal", pg.Frontmatter, pg.Body+"\n- Governing law: Hong Kong", pg.Hash)
	if err != nil {
		t.Fatalf("CAS WritePage failed: %v", err)
	}
	if pg2.Hash == pg.Hash {
		t.Fatalf("expected hash to change")
	}

	// UI edit lock blocks background writes.
	w.SetEditing("xinghai-deal", true)
	_, err = w.AppendFact("xinghai-deal", pg.Frontmatter, "- Should fail while editing")
	if !errors.Is(err, ErrEditingLocked) {
		t.Fatalf("expected ErrEditingLocked, got %v", err)
	}
	w.SetEditing("xinghai-deal", false)

	// 100KB cap enforced.
	huge := strings.Repeat("a", MaxWikiPageBytes+10)
	_, err = w.WritePage("too-big", WikiFrontmatter{Description: "too big"}, huge, "")
	if !errors.Is(err, ErrPageTooLarge) {
		t.Fatalf("expected ErrPageTooLarge, got %v", err)
	}

	// Secret guard enforced.
	_, err = w.AppendFact("xinghai-deal", pg.Frontmatter, "- API key sk-1234567890abcdefghijklmnop")
	if !errors.Is(err, ErrSecretRejected) {
		t.Fatalf("expected ErrSecretRejected, got %v", err)
	}

	// _index.md and SKILL.md exist and contain expected navigation.
	idx, err := w.ReadPage("_index")
	if err != nil || !strings.Contains(idx.Raw, "[[xinghai-deal]]") {
		t.Fatalf("expected [[xinghai-deal]] in _index.md, got err=%v raw=%q", err, idx.Raw)
	}
	sk, err := w.ReadPage("SKILL")
	if err != nil || !strings.Contains(sk.Raw, "_index.md") || !strings.Contains(sk.Raw, "CONFLICT:") {
		t.Fatalf("unexpected SKILL.md: err=%v raw=%q", err, sk.Raw)
	}
}

func TestWikiStore_MergeAndStub_LinkRepointing(t *testing.T) {
	w := OpenWiki(filepath.Join(t.TempDir(), "wiki"), "merge-test", "Merge test.")
	_, _ = w.AppendFact("spa-cap", WikiFrontmatter{Domain: "Clauses", Description: "Liability cap"}, "- Cap HK$5M (source: email)")
	_, _ = w.AppendFact("liability-cap", WikiFrontmatter{Domain: "Clauses", Description: "Duplicate cap page"}, "- Closing date 2026-12-28 (source: spa-v2)")
	_, _ = w.AppendFact("deal-overview", WikiFrontmatter{Domain: "Overview", Description: "Deal overview"}, "- See [[spa-cap]] for indemnity cap details.")

	repointed, err := w.MergeAndStub("spa-cap", "liability-cap", false)
	if err != nil {
		t.Fatalf("MergeAndStub: %v", err)
	}
	if repointed != 1 {
		t.Fatalf("expected 1 repointed file, got %d", repointed)
	}
	ov, _ := w.ReadPage("deal-overview")
	if !strings.Contains(ov.Raw, "[[liability-cap]]") || strings.Contains(ov.Raw, "[[spa-cap]]") {
		t.Fatalf("expected link repointed to [[liability-cap]], got:\n%s", ov.Raw)
	}
	pruned, err := w.PruneStubs()
	if err != nil || pruned != 1 {
		t.Fatalf("expected 1 pruned stub, got pruned=%d err=%v", pruned, err)
	}
	merged, err := w.ReadPage("liability-cap")
	if err != nil || !strings.Contains(merged.Body, "Cap HK$5M") || !strings.Contains(merged.Body, "2026-12-28") {
		t.Fatalf("expected both facts preserved after merge, got:\n%s", merged.Body)
	}
}

func TestCompileWiki_CorpusAndTranscript(t *testing.T) {
	store := Open(t.TempDir())
	meta, err := store.CreateProjectSpace("xinghai-ma", "Xinghai Capital M&A", "deal", "HK SPA review")
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	_, err = store.AddProjectSource(meta.ID, "spa_v1.md", []byte("Section 8.2: Liability cap is HK$3,000,000."))
	if err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}
	_, err = store.AddProjectSource(meta.ID, "analyst_note.md", []byte("CFO confirmed liability cap raised to HK$5,000,000 on 2026-12-06."))
	if err != nil {
		t.Fatalf("AddProjectSource 2: %v", err)
	}
	sources, err := store.LoadProjectSources(meta.ID)
	if err != nil || len(sources) != 2 {
		t.Fatalf("expected 2 sources, got %d err=%v", len(sources), err)
	}

	calls := 0
	fakeLLM := func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		calls++
		if strings.Contains(sys, "Knowledge-Wiki Analyzer") {
			return `{
				"summary": "Extracted liability cap and SPA governance",
				"pages": [
					{"slug": "spa-indemnity", "domain": "Clauses", "description": "SPA liability cap", "facts": ["- Liability cap HK$5M (was HK$3M until 2026-12-06, per analyst_note.md)"]},
					{"slug": "indemnity-dup", "domain": "Clauses", "description": "Duplicate indemnity note", "facts": ["- CONFLICT: spa_v1.md says HK$3M; analyst_note.md says HK$5M"]}
				]
			}`, nil
		}
		return `{
			"merges": [{"from_slug": "indemnity-dup", "to_slug": "spa-indemnity", "reason": "same clause"}],
			"conflicts": [],
			"changes": ["merged indemnity-dup into spa-indemnity"]
		}`, nil
	}

	pw, err := store.ProjectWiki(meta.ID)
	if err != nil {
		t.Fatalf("ProjectWiki: %v", err)
	}
	rep, err := CompileWiki(context.Background(), pw, fakeLLM, CompileInput{
		Kind:        CompileKindCorpus,
		SourceLabel: "project:" + meta.ID,
		Sources:     sources,
	})
	if err != nil {
		t.Fatalf("CompileWiki corpus: %v", err)
	}
	if rep.MergesApplied != 1 || rep.StubsPruned != 1 || rep.IndexEntries != 1 {
		t.Fatalf("unexpected compile report: %+v", rep)
	}
	pg, err := pw.ReadPage("spa-indemnity")
	if err != nil || pg.Conflicts != 1 {
		t.Fatalf("expected 1 conflict marker preserved on merged page, got err=%v conflicts=%d body=%s", err, pg.Conflicts, pg.Body)
	}
	idx, _ := pw.ReadPage("_index")
	if !strings.Contains(idx.Raw, "[CONFLICT:1]") {
		t.Fatalf("expected [CONFLICT:1] badge in _index.md, got:\n%s", idx.Raw)
	}

	// Digest for tail injection should include project path & wiki index.
	digest := store.ReadProjectContextDigest(meta.ID)
	if !strings.Contains(digest, "xinghai-ma") || !strings.Contains(digest, "[[spa-indemnity]]") {
		t.Fatalf("unexpected project digest:\n%s", digest)
	}
}

func TestSessionDB_FTS5_CJK_SideChatTags_And_Redact(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "state.db")
	sdb, err := OpenSessionDB(dbPath)
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()

	base := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	_, err = sdb.RecordMessage(SessionLogEntry{
		SessionID: "main", SessionKind: "main", SessionTitle: "Main",
		BoundProjects: []string{"xinghai-ma"}, Role: "user",
		Content: "星海并购案的赔偿上限已经和陈总谈定为 500 万港币，适用香港法。", CreatedAt: base,
	})
	if err != nil {
		t.Fatalf("RecordMessage main: %v", err)
	}
	_, err = sdb.RecordMessage(SessionLogEntry{
		SessionID: "main", SessionKind: "main", SessionTitle: "Main",
		BoundProjects: []string{"xinghai-ma"}, Role: "assistant",
		Content: "已记录赔偿上限 500 万港币与香港法管辖。", CreatedAt: base.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("RecordMessage main reply: %v", err)
	}
	_, err = sdb.RecordMessage(SessionLogEntry{
		SessionID: "side-99", SessionKind: "side", SessionTitle: "脑暴草稿",
		Role: "user", Promoted: false,
		Content: "假设赔偿上限压到 200 万港币试探一下，这只是未定稿草稿。", CreatedAt: base.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("RecordMessage side: %v", err)
	}
	_, err = sdb.RecordMessage(SessionLogEntry{
		SessionID: "main", SessionKind: "main", SessionTitle: "Main",
		Role: "user", Content: "Beta Corp EBITDA adjustment is $4.2M per Q3 report.", CreatedAt: base.Add(3 * time.Minute),
	})
	if err != nil {
		t.Fatalf("RecordMessage english: %v", err)
	}

	// Chinese search hits both main & side, with explicit side-chat advisory!
	hits, err := sdb.SearchSessions("赔偿上限", SessionSearchOpts{Limit: 10})
	if err != nil {
		t.Fatalf("SearchSessions CJK: %v", err)
	}
	if len(hits) < 2 {
		t.Fatalf("expected >=2 CJK hits, got %d", len(hits))
	}
	foundSideAdvisory := false
	foundMainClean := false
	for _, h := range hits {
		if h.SessionKind == "side" && strings.Contains(h.Advisory, "UNPROMOTED") {
			foundSideAdvisory = true
		}
		if h.SessionKind == "main" && h.Advisory == "" {
			foundMainClean = true
		}
	}
	if !foundSideAdvisory || !foundMainClean {
		t.Fatalf("expected both side advisory and clean main hit, got %+v", hits)
	}

	// Promoting side chat clears the unpromoted advisory.
	if err := sdb.MarkSessionPromoted("side-99", []string{"xinghai-ma"}); err != nil {
		t.Fatalf("MarkSessionPromoted: %v", err)
	}
	sideHits, err := sdb.SearchSessions("200 万", SessionSearchOpts{SessionKind: "side"})
	if err != nil || len(sideHits) != 1 || sideHits[0].Advisory != "" || !sideHits[0].Promoted {
		t.Fatalf("expected promoted side hit with empty advisory, got %+v err=%v", sideHits, err)
	}

	// English search works.
	enHits, err := sdb.SearchSessions("EBITDA", SessionSearchOpts{})
	if err != nil || len(enHits) != 1 || !strings.Contains(enHits[0].Content, "$4.2M") {
		t.Fatalf("expected English hit, got %+v err=%v", enHits, err)
	}

	// Surgical redaction removes Xinghai messages while preserving Beta Corp.
	n, err := sdb.RedactByKeyword("星海")
	if err != nil || n == 0 {
		t.Fatalf("expected redaction rows > 0, got n=%d err=%v", n, err)
	}
	enAfter, _ := sdb.SearchSessions("EBITDA", SessionSearchOpts{})
	if len(enAfter) != 1 {
		t.Fatalf("surgical redaction should preserve unrelated client Beta Corp")
	}
}
