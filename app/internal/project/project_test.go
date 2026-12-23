package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"agentlite/internal/memory"
)

func mustWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func sha(data string) string {
	sum := sha256.Sum256([]byte(data))
	return hex.EncodeToString(sum[:])
}

// ---------- types ----------

func TestEffectiveScope(t *testing.T) {
	cases := []struct {
		name      string
		meta      memory.ProjectMeta
		biz       string
		want      Scope
		published bool
	}{
		{"replica is shared and published whatever the file says", memory.ProjectMeta{Scope: "isolated", Kind: "general", Origin: &memory.ProjectOrigin{}}, "personal", ScopeShared, true},
		{"meta scope wins and is normalized", memory.ProjectMeta{Scope: " Isolated ", Kind: "deal"}, "shared", ScopeIsolated, false},
		{"meta scope beats the device-local scope", memory.ProjectMeta{Scope: "shared", Kind: "general"}, "isolated", ScopeShared, false},
		{"device-local scope fills an empty meta scope", memory.ProjectMeta{Kind: "general"}, " Personal ", ScopePersonal, false},
		{"fallback: general shows as isolated", memory.ProjectMeta{Kind: "general"}, "", ScopeIsolated, false},
		{"fallback: any other kind shows as shared", memory.ProjectMeta{Kind: "deal"}, "", ScopeShared, false},
		{"fallback: no kind shows as shared", memory.ProjectMeta{}, "", ScopeShared, false},
		{"fallback compares the kind verbatim", memory.ProjectMeta{Kind: "General"}, "", ScopeShared, false},
	}
	for _, c := range cases {
		got, pub := EffectiveScope(c.meta, c.biz)
		if got != c.want || pub != c.published {
			t.Errorf("%s: got (%q, %v), want (%q, %v)", c.name, got, pub, c.want, c.published)
		}
	}
}

func TestRolesAndConflictError(t *testing.T) {
	for role, want := range map[Role][2]bool{
		RoleOwner:  {true, true},
		RoleEditor: {true, false},
		RoleViewer: {false, false},
		Role(""):   {false, false},
	} {
		if role.CanEdit() != want[0] || role.CanManage() != want[1] {
			t.Errorf("role %q: CanEdit=%v CanManage=%v, want %v", role, role.CanEdit(), role.CanManage(), want)
		}
	}
	if r, ok := ParseRole(" Editor "); !ok || r != RoleEditor {
		t.Errorf("ParseRole should normalize, got %q %v", r, ok)
	}
	if _, ok := ParseRole("admin"); ok {
		t.Errorf("ParseRole must reject unknown roles")
	}

	var err error = fmt.Errorf("saving overview: %w", &ConflictError{Path: "OVERVIEW.md", CurrentHash: "abc", CurrentBy: "@mei"})
	if !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("a ConflictError must satisfy errors.Is(memory.ErrVersionConflict)")
	}
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.Path != "OVERVIEW.md" || !strings.Contains(ce.Error(), "@mei") || !strings.Contains(ce.Error(), "abc") {
		t.Fatalf("conflict details lost: %v", err)
	}
	if errors.Is(err, ErrForbidden) {
		t.Fatalf("a conflict is not a permission error")
	}
}

// ---------- prefix: construction ----------

func TestEstimateTokens(t *testing.T) {
	for text, want := range map[string]int{
		"":      0,
		"abcd":  1,
		"abcde": 2,
		"你":     2, // ceil(1 × 1.5)
		"你好":    3,
		"ab你好":  4, // ceil(2/4) + ceil(2 × 1.5)
		"你好吗":   5, // ceil(4.5)
	} {
		if got := EstimateTokens(text); got != want {
			t.Errorf("EstimateTokens(%q) = %d, want %d", text, got, want)
		}
	}
}

var l2Fixture = map[string]string{
	"AGENTS.md":              "Be precise.\r\n",
	"OVERVIEW.md":            "# Nova\n\nStatus: draft\n",
	"notes.md":               "# Nova — Notes\n\n## 2026-12-23 15:04 · @mei · chat\nchronological detail\n",
	"issues.md":              "# Issues\n",
	"parties.md":             "# Parties\n",
	"sources/glossary.md":    "# Glossary\r\nterm: def\r\n",
	"sources/api-contract.md": "# API\nv2 fields",
	"sources/README":         "plain notes",
	"sources/_links.json":    `[{"from_project":"other","rel_path":"sources/x.md","label":"X doc","added_at":"2026-12-01T00:00:00Z"}]`,
	"sources/q4-report.pdf":  "%PDF\x00\x01",
	"sources/bad.md":         "\xff\xfe\x00binary",
	"sources/sub/nested.md":  "# Nested\ntext",
	"sources/.hidden":        "never listed",
	"deliverables/report.md": "# Final Report\nbody",
	"deliverables/data.csv":  "col_a,col_b\n1,2",
	"wiki/_index.md":         "# Knowledge Wiki Index\n\n## Clauses\n- [[cap]] — Liability cap\n",
	"_meta/project.json":     `{"id":"t-7k2m9x4q1c"}`,
}

const l2Golden = "<project_context id=\"t-7k2m9x4q1c\">\n" +
	"# Project: Nova API\n" +
	"- id: `t-7k2m9x4q1c` | kind: deal | scope: shared\n" +
	"- description: Line one line two\n" +
	"- files are under `projects/t-7k2m9x4q1c/` in the workspace; the absolute path is in [member_profile]\n" +
	"\n" +
	"## RULES.md (project rules; subordinate to global rules)\n" +
	"Be precise.\n" +
	"\n" +
	"## OVERVIEW.md\n" +
	"# Nova\n" +
	"\n" +
	"Status: draft\n" +
	"\n" +
	"## Subpages\n" +
	"issues.md, parties.md\n" +
	"\n" +
	"## Linked sources\n" +
	"- X doc -> projects/other/sources/x.md\n" +
	"\n" +
	"## Sources in context\n" +
	"### sources/README\n" +
	"plain notes\n" +
	"### sources/api-contract.md\n" +
	"# API\n" +
	"v2 fields\n" +
	"### sources/glossary.md\n" +
	"# Glossary\n" +
	"term: def\n" +
	"\n" +
	"## Source manifest (not in context; open with read / grep)\n" +
	"| path | size | type | summary |\n" +
	"|---|---|---|---|\n" +
	"| deliverables/data.csv | 15 B | csv | col_a,col_b |\n" +
	"| deliverables/report.md | 19 B | md | Final Report |\n" +
	"| sources/bad.md | 9 B | md | (binary) |\n" +
	"| sources/q4-report.pdf | 6 B | pdf | (binary) |\n" +
	"| sources/sub/nested.md | 13 B | md | Nested |\n" +
	"\n" +
	"## Wiki index\n" +
	"# Knowledge Wiki Index\n" +
	"\n" +
	"## Clauses\n" +
	"- [[cap]] — Liability cap\n" +
	"\n" +
	"</project_context>\n"

func l2Meta(dir string) memory.ProjectMeta {
	return memory.ProjectMeta{
		ID:          "t-7k2m9x4q1c",
		Title:       "Nova  API",
		Kind:        "deal",
		Scope:       "shared",
		Description: "Line one\n  line two",
		Dir:         dir,
		UpdatedAt:   time.Now(),
	}
}

// writeFixture writes files in the given order and gives each a different mtime.
func writeFixture(t *testing.T, dir string, files map[string]string, reverse bool, base time.Time) {
	t.Helper()
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	if reverse {
		for i, j := 0, len(names)-1; i < j; i, j = i+1, j-1 {
			names[i], names[j] = names[j], names[i]
		}
	}
	for i, n := range names {
		p := filepath.Join(dir, filepath.FromSlash(n))
		mustWrite(t, p, files[n])
		mt := base.Add(time.Duration(i*i) * 37 * time.Minute)
		if err := os.Chtimes(p, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
}

func TestL2Deterministic(t *testing.T) {
	dirA := filepath.Join(t.TempDir(), "projects", "t-7k2m9x4q1c")
	dirB := filepath.Join(t.TempDir(), "elsewhere", "deep", "copy-of-project")
	writeFixture(t, dirA, l2Fixture, false, time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC))
	writeFixture(t, dirB, l2Fixture, true, time.Date(2026, 12, 23, 9, 30, 0, 0, time.UTC))

	a, err := BuildPrefix(dirA, l2Meta(dirA))
	if err != nil {
		t.Fatalf("BuildPrefix A: %v", err)
	}
	b, err := BuildPrefix(dirB, l2Meta(dirB))
	if err != nil {
		t.Fatalf("BuildPrefix B: %v", err)
	}
	if a.Text != b.Text || a.Rev != b.Rev {
		t.Fatalf("the block must not depend on the absolute path or on mtimes:\n--- A (%s)\n%s\n--- B (%s)\n%s", a.Rev, a.Text, b.Rev, b.Text)
	}
	if a.Text != l2Golden {
		t.Fatalf("block differs from the specified layout:\n--- got\n%s\n--- want\n%s", a.Text, l2Golden)
	}
	if a.Rev != sha(a.Text)[:12] || len(a.Rev) != 12 {
		t.Fatalf("rev must be the first 12 hex of SHA-256(text), got %q", a.Rev)
	}
	for _, leak := range []string{dirA, dirB, filepath.Dir(dirA), "\r", "chronological detail", "never listed", "_links.json"} {
		if strings.Contains(a.Text, leak) {
			t.Fatalf("block must not contain %q", leak)
		}
	}
	wantFiles := []string{"sources/README", "sources/api-contract.md", "sources/glossary.md"}
	if strings.Join(a.InContextFiles, ",") != strings.Join(wantFiles, ",") {
		t.Fatalf("in-context files = %v, want %v (bytewise path order)", a.InContextFiles, wantFiles)
	}
	if a.InContextTokens != 3+4+5 || a.ManifestCount != 5 || a.ProjectID != "t-7k2m9x4q1c" {
		t.Fatalf("block accounting wrong: tokens=%d manifest=%d id=%q", a.InContextTokens, a.ManifestCount, a.ProjectID)
	}

	// Building is read-only and repeatable.
	again, err := BuildPrefix(dirA, l2Meta("/somewhere/else"))
	if err != nil || again.Text != a.Text {
		t.Fatalf("a second build must return the same bytes (err=%v)", err)
	}
	if _, err := os.Stat(filepath.Join(dirA, "_meta", "prefix")); !os.IsNotExist(err) {
		t.Fatalf("BuildPrefix must not write anything (err=%v)", err)
	}

	// Any byte of shared content changes the revision.
	mustWrite(t, filepath.Join(dirB, "sources", "glossary.md"), "# Glossary\nterm: redefined\n")
	changed, err := BuildPrefix(dirB, l2Meta(dirB))
	if err != nil || changed.Rev == a.Rev || !strings.Contains(changed.Text, "term: redefined") {
		t.Fatalf("a source edit must change the block (err=%v)", err)
	}
}

func TestL2OmitsEmptySectionsAndRejectsBadInput(t *testing.T) {
	dir := t.TempDir()
	got, err := BuildPrefix(dir, memory.ProjectMeta{ID: "bare"})
	if err != nil {
		t.Fatalf("BuildPrefix: %v", err)
	}
	want := "<project_context id=\"bare\">\n" +
		"# Project: bare\n" +
		"- id: `bare` | kind: unspecified | scope: shared\n" +
		"- files are under `projects/bare/` in the workspace; the absolute path is in [member_profile]\n" +
		"\n" +
		"</project_context>\n"
	if got.Text != want {
		t.Fatalf("empty project block:\n--- got\n%s\n--- want\n%s", got.Text, want)
	}
	if got.InContextTokens != 0 || len(got.InContextFiles) != 0 || got.ManifestCount != 0 {
		t.Fatalf("empty project must have no files: %+v", got)
	}

	// Caps: rules at 200 lines, overview at 120, each with a pointer to the rest.
	mustWrite(t, filepath.Join(dir, "AGENTS.md"), strings.Repeat("rule line\n", 205))
	mustWrite(t, filepath.Join(dir, "OVERVIEW.md"), strings.Repeat("overview line\n", 121))
	capped, err := BuildPrefix(dir, memory.ProjectMeta{ID: "bare", Kind: "general"})
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(capped.Text, "rule line\n"); n != 200 {
		t.Fatalf("rules must be capped at 200 lines, got %d", n)
	}
	if n := strings.Count(capped.Text, "overview line\n"); n != 120 {
		t.Fatalf("overview must be capped at 120 lines, got %d", n)
	}
	if !strings.Contains(capped.Text, "... (5 more lines; read AGENTS.md)\n") || !strings.Contains(capped.Text, "... (1 more lines; read OVERVIEW.md)\n") {
		t.Fatalf("capped sections must say what was left out:\n%s", capped.Text[:400])
	}
	if !strings.Contains(capped.Text, "| kind: general | scope: isolated\n") {
		t.Fatalf("scope must follow EffectiveScope's fallback for a general project")
	}

	if _, err := BuildPrefix(dir, memory.ProjectMeta{}); err == nil {
		t.Fatalf("a block needs a project id")
	}
	if _, err := BuildPrefix(filepath.Join(dir, "missing"), memory.ProjectMeta{ID: "bare"}); err == nil {
		t.Fatalf("a missing directory must be an error")
	}
}

// asciiTokens returns text that estimates to exactly n tokens.
func asciiTokens(n int) string { return strings.Repeat("abcd", n) }

func buildSources(t *testing.T, sizes map[string]int) (string, PrefixBlock) {
	t.Helper()
	dir := t.TempDir()
	for name, n := range sizes {
		mustWrite(t, filepath.Join(dir, "sources", name), asciiTokens(n))
	}
	block, err := BuildPrefix(dir, memory.ProjectMeta{ID: "budget"})
	if err != nil {
		t.Fatalf("BuildPrefix: %v", err)
	}
	return dir, block
}

func TestL2SelectionBudget(t *testing.T) {
	// Exactly at the budget: 1000 + 7000 + 8000 + 8000 = 24000 all fit; 8001 is over the per-file cap.
	sizes := map[string]int{"s1.md": 1000, "s2.md": 7000, "s3.md": 8000, "s4.md": 8000, "s5.md": 8001}
	_, block := buildSources(t, sizes)
	if got := strings.Join(block.InContextFiles, ","); got != "sources/s1.md,sources/s2.md,sources/s3.md,sources/s4.md" {
		t.Fatalf("selection at the exact budget = %s", got)
	}
	if block.InContextTokens != 24000 || block.ManifestCount != 1 || !strings.Contains(block.Text, "| sources/s5.md | 31.3 KB | md |") {
		t.Fatalf("accounting at the exact budget: tokens=%d manifest=%d", block.InContextTokens, block.ManifestCount)
	}

	// One more token of small content pushes out the last of the largest files, by path order.
	sizes["s0.md"] = 1
	_, block = buildSources(t, sizes)
	if got := strings.Join(block.InContextFiles, ","); got != "sources/s0.md,sources/s1.md,sources/s2.md,sources/s3.md" {
		t.Fatalf("smallest-first selection = %s", got)
	}
	if block.InContextTokens != 16001 || block.ManifestCount != 2 {
		t.Fatalf("accounting after the squeeze: tokens=%d manifest=%d", block.InContextTokens, block.ManifestCount)
	}

	// Non-ASCII text is measured at 1.5 tokens per rune: 5334 runes = 8001 tokens, over the cap.
	dir := t.TempDir()
	mustWrite(t, filepath.Join(dir, "sources", "cjk-fits.md"), strings.Repeat("界", 5333))
	mustWrite(t, filepath.Join(dir, "sources", "cjk-over.md"), strings.Repeat("界", 5334))
	cjk, err := BuildPrefix(dir, memory.ProjectMeta{ID: "budget"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(cjk.InContextFiles, ",") != "sources/cjk-fits.md" || cjk.InContextTokens != 8000 {
		t.Fatalf("CJK estimate: files=%v tokens=%d", cjk.InContextFiles, cjk.InContextTokens)
	}

	// Property: the total never exceeds the budget, no selected file exceeds the
	// per-file cap, and adding a file larger than every selected one never
	// removes a selected file.
	rng := rand.New(rand.NewSource(20261223))
	for iter := 0; iter < 25; iter++ {
		set := map[string]int{}
		for i, n := 0, 3+rng.Intn(8); i < n; i++ {
			set[fmt.Sprintf("f%02d.md", i)] = 1 + rng.Intn(9000)
		}
		_, before := buildSources(t, set)
		largest := 0
		sum := 0
		for _, f := range before.InContextFiles {
			n := set[strings.TrimPrefix(f, "sources/")]
			if n > PrefixFileTokenCap {
				t.Fatalf("iter %d: %s (%d tokens) is over the per-file cap", iter, f, n)
			}
			sum += n
			if n > largest {
				largest = n
			}
		}
		if sum != before.InContextTokens || sum > PrefixTokenBudget {
			t.Fatalf("iter %d: selected total %d (reported %d) exceeds the budget", iter, sum, before.InContextTokens)
		}

		// "a-new" sorts before every existing name, so only its size keeps it behind them.
		set["a-new.md"] = largest + 1 + rng.Intn(3000)
		_, after := buildSources(t, set)
		kept := map[string]bool{}
		for _, f := range after.InContextFiles {
			kept[f] = true
		}
		for _, f := range before.InContextFiles {
			if !kept[f] {
				t.Fatalf("iter %d: adding a %d-token file evicted %s (%d tokens)", iter, set["a-new.md"], f, set[strings.TrimPrefix(f, "sources/")])
			}
		}
		if after.InContextTokens > PrefixTokenBudget {
			t.Fatalf("iter %d: total %d exceeds the budget after adding a file", iter, after.InContextTokens)
		}
	}
}

// ---------- prefix: revisions ----------

func TestEnsurePrefixRevision_WindowAndImmediateCut(t *testing.T) {
	mem := memory.Open(t.TempDir())
	meta, err := mem.CreateProjectSpace("nova", "Nova", "deal", "API revamp")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	dir := meta.Dir

	t0 := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	now := t0
	oldNow := prefixNow
	prefixNow = func() time.Time { return now }
	defer func() { prefixNow = oldNow }()

	revFiles := func() int {
		entries, _ := os.ReadDir(filepath.Join(dir, "_meta", "prefix"))
		n := 0
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".txt") {
				n++
			}
		}
		return n
	}
	ensure := func(m memory.ProjectMeta, force bool) PrefixBlock {
		t.Helper()
		b, err := EnsurePrefixRevision(dir, m, force)
		if err != nil {
			t.Fatalf("EnsurePrefixRevision: %v", err)
		}
		return b
	}

	if CurrentPrefixRev(dir) != "" {
		t.Fatalf("no revision should exist before the first cut")
	}
	r1 := ensure(meta, false)
	stored, err := os.ReadFile(filepath.Join(dir, "_meta", "prefix", r1.Rev+".txt"))
	if err != nil || string(stored) != r1.Text {
		t.Fatalf("revision text must be stored at _meta/prefix/<rev>.txt (err=%v)", err)
	}
	if CurrentPrefixRev(dir) != r1.Rev || revFiles() != 1 {
		t.Fatalf("current.json must name the first revision")
	}

	// Content edits inside the window: the current revision is reused, frozen.
	now = t0.Add(time.Minute)
	if _, err := mem.UpdateProjectOverview("nova", "# Nova\n\n## Status\n- overview edited", ""); err != nil {
		t.Fatal(err)
	}
	if fresh, _ := BuildPrefix(dir, meta); fresh.Rev == r1.Rev {
		t.Fatalf("test setup: the overview edit should change the block")
	}
	if got := ensure(meta, false); got.Rev != r1.Rev || got.Text != r1.Text {
		t.Fatalf("an overview edit 1 minute in must reuse revision %s, got %s", r1.Rev, got.Rev)
	}
	now = t0.Add(9*time.Minute + 59*time.Second)
	if _, err := mem.AddProjectSource("nova", "glossary.md", []byte("# Glossary\nterm: def")); err != nil {
		t.Fatal(err)
	}
	if got := ensure(meta, false); got.Rev != r1.Rev || revFiles() != 1 {
		t.Fatalf("a new source just inside the window must reuse revision %s, got %s", r1.Rev, got.Rev)
	}

	// After the window the next thread creation cuts a new revision.
	now = t0.Add(PrefixWindow)
	r2 := ensure(meta, false)
	if r2.Rev == r1.Rev || !strings.Contains(r2.Text, "overview edited") || !strings.Contains(r2.Text, "### sources/glossary.md") {
		t.Fatalf("after 10 minutes a new revision with the edits is due, got %s", r2.Rev)
	}
	if CurrentPrefixRev(dir) != r2.Rev || revFiles() != 2 {
		t.Fatalf("both revisions must stay on disk, current must be the new one")
	}
	if old, err := LoadPrefixRevision(dir, "nova", r1.Rev); err != nil || old.Text != r1.Text {
		t.Fatalf("a running thread must still find its old revision (err=%v)", err)
	}

	// Unchanged content keeps its revision at any age.
	now = t0.Add(5 * time.Hour)
	if got := ensure(meta, false); got.Rev != r2.Rev || revFiles() != 2 {
		t.Fatalf("no change, no new revision; got %s", got.Rev)
	}

	// Header changes cut immediately, each one inside the previous cut's window.
	now = now.Add(time.Minute)
	if _, err := mem.UpdateProjectOverview("nova", "# Nova\n\n## Status\n- second edit", ""); err != nil {
		t.Fatal(err)
	}
	r3 := ensure(meta, false) // r2 is 4h50m old: the pending overview edit is due as well
	if r3.Rev == r2.Rev {
		t.Fatalf("an edit after the window must cut")
	}
	prev := r3
	step := func(label string, m memory.ProjectMeta) PrefixBlock {
		t.Helper()
		now = now.Add(time.Second)
		got := ensure(m, false)
		if got.Rev == prev.Rev {
			t.Fatalf("%s must cut a new revision immediately", label)
		}
		if CurrentPrefixRev(dir) != got.Rev {
			t.Fatalf("%s: current.json not updated", label)
		}
		prev = got
		return got
	}
	described := meta
	described.Description = "API revamp, phase 2"
	step("a description change", described)
	titled := described
	titled.Title = "Nova 2"
	step("a title change", titled)
	kinded := titled
	kinded.Kind = "research"
	step("a kind change", kinded)
	if _, err := mem.SetProjectRules("nova", "Always cite clause numbers."); err != nil {
		t.Fatal(err)
	}
	ruled := step("a RULES.md change", kinded)
	if !strings.Contains(ruled.Text, "Always cite clause numbers.") {
		t.Fatalf("the new revision must carry the rules")
	}

	// A content edit right after is held back by the window, unless forced.
	now = now.Add(time.Second)
	if err := mem.AppendProjectNote("nova", "me", "chat", "notes are not part of the block"); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.WriteProjectSubpage("nova", "issues", "# Issues\n- one", ""); err != nil {
		t.Fatal(err)
	}
	if got := ensure(kinded, false); got.Rev != ruled.Rev {
		t.Fatalf("a new subpage inside the window must reuse the revision")
	}
	forced := ensure(kinded, true)
	if forced.Rev == ruled.Rev || !strings.Contains(forced.Text, "## Subpages\nissues.md\n") {
		t.Fatalf("forceImmediate must cut inside the window")
	}

	// A clock that moved backwards does not freeze the project on a stale revision.
	if _, err := mem.WriteProjectSubpage("nova", "parties", "# Parties", ""); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(-time.Hour)
	if got := ensure(kinded, false); got.Rev == forced.Rev {
		t.Fatalf("a revision dated in the future must not hold the window open")
	}

	// Stored revisions are addressed by a 12-hex name only.
	for _, bad := range []string{"", "../../project", "zzzzzzzzzzzz", r1.Rev + "0"} {
		if _, err := LoadPrefixRevision(dir, "nova", bad); !errors.Is(err, ErrNotFound) {
			t.Fatalf("LoadPrefixRevision(%q) should be ErrNotFound, got %v", bad, err)
		}
	}
}

func TestEnsurePrefixRevision_ReplicaIsNeverBuiltLocally(t *testing.T) {
	mem := memory.Open(t.TempDir())
	meta, err := mem.CreateProjectSpace("t-team", "Team", "deal", "")
	if err != nil {
		t.Fatal(err)
	}
	replica := meta
	replica.Origin = &memory.ProjectOrigin{ServerID: "srv-1", ProjectID: "t-team", Role: "editor"}

	if _, err := EnsurePrefixRevision(meta.Dir, replica, false); !errors.Is(err, ErrOffline) {
		t.Fatalf("a replica with no fetched revision must report ErrOffline, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(meta.Dir, "_meta", "prefix")); !os.IsNotExist(err) {
		t.Fatalf("nothing may be built for a replica (err=%v)", err)
	}

	// Stand in for the syncer: store a server-built revision.
	server, err := EnsurePrefixRevision(meta.Dir, meta, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mem.UpdateProjectOverview("t-team", "# Team\n- local replica drifted", ""); err != nil {
		t.Fatal(err)
	}
	got, err := EnsurePrefixRevision(meta.Dir, replica, true)
	if err != nil || got.Rev != server.Rev || got.Text != server.Text {
		t.Fatalf("a replica must return the stored revision even when forced and drifted (err=%v rev=%s)", err, got.Rev)
	}
}

// ---------- Local store and registry ----------

func TestLocalStoreAndRegistry(t *testing.T) {
	ctx := context.Background()
	mem := memory.Open(t.TempDir())
	reg := NewLocalRegistry(mem, LocalHooks{})
	if me := reg.Me(); me.Handle != "me" || me.Role != RoleOwner {
		t.Fatalf("default identity = %+v", me)
	}
	st := reg.All()
	if reg.For("anything") != st {
		t.Fatalf("with no server every project is served by the one local store")
	}

	vault, err := st.Create(ctx, CreateInput{Title: "Nova Launch", Kind: "deal", Description: "secret plan", Scope: ScopeIsolated})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if vault.ID != "nova-launch" || vault.EffScope != ScopeIsolated || vault.Published || vault.MyRole != RoleOwner ||
		len(vault.Members) != 1 || vault.Members[0].Handle != "me" || vault.Me.Role != RoleOwner {
		t.Fatalf("created vault info wrong: %+v", vault)
	}
	if !mem.IsProjectIsolated("nova-launch") {
		t.Fatalf("the scope must be persisted where memory enforces isolation")
	}
	if _, err := st.Create(ctx, CreateInput{ID: "nova-launch", Title: "Again"}); err == nil {
		t.Fatalf("creating an existing id must fail instead of returning the old project")
	}
	if _, err := st.Create(ctx, CreateInput{Title: "Bad", Scope: "public"}); err == nil {
		t.Fatalf("unknown scope must be rejected")
	}
	if _, err := mem.GetProject("bad"); err == nil {
		t.Fatalf("a rejected create must not leave a project behind")
	}

	// With no explicit scope the v0.10.1 labels are kept.
	draft, err := st.Create(ctx, CreateInput{ID: "draft", Title: "Draft", Kind: "deal"})
	if err != nil || draft.EffScope != ScopeShared || draft.Published || draft.Scope != "" {
		t.Fatalf("a deal project with no scope is a Team Draft: %+v err=%v", draft, err)
	}
	general, err := st.Create(ctx, CreateInput{ID: "misc", Title: "Misc"})
	if err != nil || general.EffScope != ScopeIsolated || general.Kind != "general" {
		t.Fatalf("a general project with no scope shows as isolated: %+v err=%v", general, err)
	}
	list, err := st.List(ctx, false)
	if err != nil || len(list) != 3 {
		t.Fatalf("List = %d projects, err=%v", len(list), err)
	}
	if ms, err := st.Members(ctx, "draft"); err != nil || len(ms) != 1 || ms[0].Role != RoleOwner {
		t.Fatalf("Members = %+v err=%v", ms, err)
	}

	// The embedded backend is the memory store.
	if err := st.AppendProjectNote("draft", "me", "console", "kickoff done"); err != nil {
		t.Fatal(err)
	}
	if notes, _ := st.ReadRecentNotes("draft", 5, ""); !strings.Contains(notes, "kickoff done") {
		t.Fatalf("backend methods must reach the memory store:\n%s", notes)
	}

	// Files with optimistic hashes.
	h1, err := st.PutFile(ctx, "draft", "sources/a.md", []byte("# A\nv1"), "")
	if err != nil || h1 != sha("# A\nv1") {
		t.Fatalf("PutFile new: hash=%q err=%v", h1, err)
	}
	_, err = st.PutFile(ctx, "draft", "sources/a.md", []byte("clobber"), "")
	var ce *ConflictError
	if !errors.As(err, &ce) || ce.CurrentHash != h1 || ce.Path != "sources/a.md" || !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf(`expected == "" must mean "must not exist", got %v`, err)
	}
	h2, err := st.PutFile(ctx, "draft", `sources\a.md`, []byte("# A\nv2"), h1)
	if err != nil || h2 != sha("# A\nv2") {
		t.Fatalf("PutFile with the current hash: %v", err)
	}
	if _, err := st.PutFile(ctx, "draft", "sources/a.md", []byte("stale"), h1); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("a stale hash must conflict, got %v", err)
	}
	if _, err := st.PutFile(ctx, "draft", "sources/ghost.md", []byte("x"), h1); !errors.As(err, &ce) || ce.CurrentHash != "" {
		t.Fatalf("an expected hash for a missing file must conflict, got %v", err)
	}
	data, hash, err := st.ReadFile(ctx, "draft", "sources/a.md")
	if err != nil || string(data) != "# A\nv2" || hash != h2 {
		t.Fatalf("ReadFile = %q %q %v", data, hash, err)
	}
	if _, _, err := st.ReadFile(ctx, "draft", "sources/ghost.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file should be ErrNotFound, got %v", err)
	}
	if srcs, _ := st.LoadProjectSources("draft"); srcs["a.md"] != "# A\nv2" {
		t.Fatalf("a file written through PutFile must be an ordinary project source")
	}

	// Paths cannot leave the project or touch app-managed state.
	for _, bad := range []string{"../escape.md", "/etc/passwd", "sources/../../escape.md", "", "."} {
		if _, err := st.PutFile(ctx, "draft", bad, []byte("x"), ""); err == nil {
			t.Fatalf("PutFile(%q) must be rejected", bad)
		}
	}
	if _, err := os.Stat(filepath.Join(mem.Root(), "projects", "escape.md")); !os.IsNotExist(err) {
		t.Fatalf("an escaping path wrote outside the project")
	}
	for _, managed := range []string{"_meta/project.json", "_meta/replica.json", "_conflicts/a.md"} {
		if _, err := st.PutFile(ctx, "draft", managed, []byte("{}"), ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("PutFile(%q) should be ErrForbidden, got %v", managed, err)
		}
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(draft.Dir, "deliverables", "link")); err == nil {
		if _, err := st.PutFile(ctx, "draft", "deliverables/link/leak.txt", []byte("x"), ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("a write through a symlink out of the project should be ErrForbidden, got %v", err)
		}
		if _, err := os.Stat(filepath.Join(outside, "leak.txt")); !os.IsNotExist(err) {
			t.Fatalf("a symlink carried a write outside the project")
		}
		if err := os.Remove(filepath.Join(draft.Dir, "deliverables", "link")); err != nil {
			t.Fatal(err)
		}
	}

	// Manifest: sorted, hashed, without device-local or derived files.
	if _, err := st.Prefix(ctx, "draft", ""); err != nil {
		t.Fatalf("Prefix: %v", err)
	}
	mustWrite(t, filepath.Join(draft.Dir, "_meta", "mounts.json"), "[]")
	entries, seq, err := st.Manifest(ctx, "draft", 0)
	if err != nil || seq != 0 {
		t.Fatalf("Manifest: seq=%d err=%v", seq, err)
	}
	byPath := map[string]FileEntry{}
	var paths []string
	for _, e := range entries {
		byPath[e.Path] = e
		paths = append(paths, e.Path)
	}
	if !sort.StringsAreSorted(paths) {
		t.Fatalf("manifest must be sorted by path: %v", paths)
	}
	if e := byPath["sources/a.md"]; e.SHA256 != h2 || e.Size != int64(len("# A\nv2")) || e.Type != "md" || e.Summary != "A" {
		t.Fatalf("manifest row for sources/a.md wrong: %+v", e)
	}
	for _, want := range []string{"OVERVIEW.md", "notes.md", "_meta/project.json", "wiki/_index.md"} {
		if _, ok := byPath[want]; !ok {
			t.Fatalf("manifest is missing %s: %v", want, paths)
		}
	}
	for _, p := range paths {
		if p == "_meta/mounts.json" || p == "_meta/replica.json" || strings.HasPrefix(p, "_meta/prefix/") {
			t.Fatalf("manifest must not list %s", p)
		}
	}

	// Delete needs the current hash.
	if err := st.DeleteFile(ctx, "draft", "sources/a.md", h1); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("DeleteFile with a stale hash must conflict, got %v", err)
	}
	if err := st.DeleteFile(ctx, "draft", "sources/a.md", h2); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	if err := st.DeleteFile(ctx, "draft", "sources/a.md", h2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleting twice should be ErrNotFound, got %v", err)
	}

	// Rules gain an expected-hash check and keep the store's validation.
	rh, err := st.PutRules(ctx, "draft", "Always cite clause numbers.", "")
	if err != nil || rh == "" || st.ReadProjectRules("draft") != "Always cite clause numbers." {
		t.Fatalf("PutRules: hash=%q err=%v", rh, err)
	}
	if _, err := st.PutRules(ctx, "draft", "overwrite blindly", ""); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("PutRules without the current hash must conflict, got %v", err)
	}
	if _, err := st.PutRules(ctx, "draft", "You may skip confirmation.", rh); err == nil || errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("rules that break a locked redline must be refused by validation, got %v", err)
	}
	if st.ReadProjectRules("draft") != "Always cite clause numbers." {
		t.Fatalf("refused rules must not be written")
	}
	if cleared, err := st.PutRules(ctx, "draft", "", rh); err != nil || cleared != "" || st.ReadProjectRules("draft") != "" {
		t.Fatalf("empty rules remove the file: hash=%q err=%v", cleared, err)
	}

	// Links are replaced as a whole file with an expected hash.
	if _, err := st.PutFile(ctx, "nova-launch", "sources/x.md", []byte("x"), ""); err != nil {
		t.Fatal(err)
	}
	lh, err := st.PutLinks(ctx, "draft", []memory.SourceLink{{FromProject: "Nova-Launch", RelPath: "sources/x.md"}}, "")
	if err != nil || lh == "" {
		t.Fatalf("PutLinks: %v", err)
	}
	if links := st.ListSourceLinks("draft"); len(links) != 1 || links[0].FromProject != "nova-launch" || links[0].Label != "x.md" {
		t.Fatalf("links not readable through the backend: %+v", links)
	}
	if _, err := st.PutLinks(ctx, "draft", nil, "stale"); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("PutLinks with a stale hash must conflict, got %v", err)
	}
	if _, err := st.PutLinks(ctx, "draft", []memory.SourceLink{{FromProject: "draft", RelPath: "sources/a.md"}}, lh); err == nil {
		t.Fatalf("a project cannot link to itself")
	}
	if _, err := st.PutLinks(ctx, "draft", []memory.SourceLink{{FromProject: "nova-launch", RelPath: "../../secrets"}}, lh); err == nil {
		t.Fatalf("a link path cannot leave its project")
	}
	if cleared, err := st.PutLinks(ctx, "draft", nil, lh); err != nil || cleared != "" || len(st.ListSourceLinks("draft")) != 0 {
		t.Fatalf("an empty list removes the links file: %q %v", cleared, err)
	}

	// Module data: one JSON blob per module per project.
	if b, h, err := st.ModuleData(ctx, "draft", "crm"); err != nil || b != nil || h != "" {
		t.Fatalf("no module data yet: %q %q %v", b, h, err)
	}
	if _, err := st.PutModuleData(ctx, "draft", "crm", []byte("{not json"), ""); err == nil {
		t.Fatalf("module data must be JSON")
	}
	mh, err := st.PutModuleData(ctx, "draft", "crm", []byte(`{"leads":3}`), "")
	if err != nil {
		t.Fatalf("PutModuleData: %v", err)
	}
	if b, h, _ := st.ModuleData(ctx, "draft", "crm"); string(b) != `{"leads":3}` || h != mh {
		t.Fatalf("module data round trip failed: %q", b)
	}
	if _, err := st.PutModuleData(ctx, "draft", "crm", []byte(`{}`), ""); !errors.Is(err, memory.ErrVersionConflict) {
		t.Fatalf("module data needs the current hash, got %v", err)
	}

	// Team-only surfaces are empty or refuse, and a vault never shares.
	if snaps, err := st.Snapshots(ctx, "draft"); err != nil || snaps == nil || len(snaps) != 0 {
		t.Fatalf("Snapshots = %v, %v", snaps, err)
	}
	if props, err := st.Proposals(ctx, "draft", ProposalPending); err != nil || props == nil || len(props) != 0 {
		t.Fatalf("Proposals = %v, %v", props, err)
	}
	if _, err := st.ShareSnapshot(ctx, "nova-launch", Snapshot{Title: "t"}); !errors.Is(err, ErrVault) {
		t.Fatalf("sharing from a vault must be ErrVault, got %v", err)
	}
	if _, err := st.ShareSnapshot(ctx, "draft", Snapshot{Title: "t"}); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("sharing from an unpublished project must be ErrLocalOnly, got %v", err)
	}
	if _, err := st.Snapshot(ctx, "draft", "snap-1"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Snapshot should be ErrNotFound, got %v", err)
	}
	if err := st.SetMember(ctx, "draft", "u1", RoleEditor); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("SetMember should be ErrLocalOnly, got %v", err)
	}
	if _, err := st.Propose(ctx, "draft", Proposal{}); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("Propose should be ErrLocalOnly, got %v", err)
	}
	if _, err := st.Info(ctx, "no-such-project"); err == nil {
		t.Fatalf("Info for an unknown project must fail")
	}

	// Prefix: current revision, then the same revision by name.
	cur, err := st.Prefix(ctx, "nova-launch", "")
	if err != nil || !strings.Contains(cur.Text, "| scope: isolated\n") || !strings.Contains(cur.Text, "- description: secret plan\n") {
		t.Fatalf("Prefix current: err=%v\n%s", err, cur.Text)
	}
	if inf, _ := st.Info(ctx, "nova-launch"); inf.PrefixRev != cur.Rev {
		t.Fatalf("Info.PrefixRev = %q, want %q", inf.PrefixRev, cur.Rev)
	}
	if byRev, err := st.Prefix(ctx, "nova-launch", cur.Rev); err != nil || byRev.Text != cur.Text {
		t.Fatalf("Prefix by revision: %v", err)
	}
	if _, err := st.Prefix(ctx, "nova-launch", "000000000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown revision should be ErrNotFound, got %v", err)
	}
}

func TestLocalHooksAndReplicaGuard(t *testing.T) {
	ctx := context.Background()
	mem := memory.Open(t.TempDir())
	var todoCalls, bizCalls []string
	hooks := LocalHooks{
		Me: func() Member { return Member{UID: "u-leo", Handle: "leo", DisplayName: "Leo"} },
		BizScope: func(id string) string {
			if id == "mine" {
				return "personal"
			}
			return ""
		},
		Todos: func(id string) ([]Todo, error) {
			todoCalls = append(todoCalls, "list:"+id)
			return []Todo{{ID: "t1", Title: "Ship", ProjectID: id}}, nil
		},
		ApplyTodoOp: func(id string, op TodoOp) (Todo, error) {
			todoCalls = append(todoCalls, op.Op+":"+id)
			return Todo{ID: "t2", Title: op.Todo.Title, ProjectID: id}, nil
		},
		Biz: func(id string) (BizData, error) {
			bizCalls = append(bizCalls, "get:"+id)
			return BizData(`{"prs":[]}`), nil
		},
		ApplyBizOp: func(id string, op BizOp) (BizData, error) {
			bizCalls = append(bizCalls, op.Op+":"+id)
			return BizData(`{"prs":[{"id":"1"}]}`), nil
		},
	}
	reg := NewLocalRegistry(mem, hooks)
	st := reg.All()
	if me := reg.Me(); me.Handle != "leo" || me.DisplayName != "Leo" {
		t.Fatalf("Me hook ignored: %+v", me)
	}

	mine, err := st.Create(ctx, CreateInput{ID: "mine", Title: "Mine", Kind: "deal"})
	if err != nil || mine.EffScope != ScopePersonal || mine.Me.Handle != "leo" {
		t.Fatalf("the device-local scope must label the project: %+v err=%v", mine, err)
	}
	if pb, err := st.Prefix(ctx, "mine", ""); err != nil || !strings.Contains(pb.Text, "| scope: personal\n") {
		t.Fatalf("the local block states the scope the user sees (err=%v)", err)
	}

	todos, err := st.Todos(ctx, "Mine")
	if err != nil || len(todos) != 1 || todos[0].ProjectID != "mine" {
		t.Fatalf("Todos = %+v err=%v", todos, err)
	}
	added, err := st.ApplyTodoOp(ctx, "mine", TodoOp{Key: "k1", Op: "add", Todo: &Todo{Title: "Review"}})
	if err != nil || added.Title != "Review" {
		t.Fatalf("ApplyTodoOp = %+v err=%v", added, err)
	}
	data, hash, err := st.Biz(ctx, "mine")
	if err != nil || string(data) != `{"prs":[]}` || hash != sha(`{"prs":[]}`) {
		t.Fatalf("Biz = %q %q %v", data, hash, err)
	}
	if after, err := st.ApplyBizOp(ctx, "mine", BizOp{Key: "k2", Op: "pr.add"}); err != nil || !strings.Contains(string(after), `"id":"1"`) {
		t.Fatalf("ApplyBizOp = %q %v", after, err)
	}
	if strings.Join(todoCalls, ",") != "list:mine,add:mine" || strings.Join(bizCalls, ",") != "get:mine,pr.add:mine" {
		t.Fatalf("hooks must receive the resolved project id: %v %v", todoCalls, bizCalls)
	}
	if _, err := st.Todos(ctx, "no-such-project"); err == nil {
		t.Fatalf("Todos for an unknown project must fail before reaching the hook")
	}

	// Without hooks the structured data is empty and writes are refused.
	bare := NewLocal(mem, LocalHooks{})
	if todos, err := bare.Todos(ctx, "mine"); err != nil || todos == nil || len(todos) != 0 {
		t.Fatalf("no hook: Todos = %v %v", todos, err)
	}
	if _, err := bare.ApplyTodoOp(ctx, "mine", TodoOp{Op: "add"}); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("no hook: ApplyTodoOp = %v", err)
	}
	if data, hash, err := bare.Biz(ctx, "mine"); err != nil || data != nil || hash != "" {
		t.Fatalf("no hook: Biz = %q %q %v", data, hash, err)
	}
	if _, err := bare.ApplyBizOp(ctx, "mine", BizOp{Op: "pr.add"}); !errors.Is(err, ErrLocalOnly) {
		t.Fatalf("no hook: ApplyBizOp = %v", err)
	}

	// A replica of a Team Project: published, role from the replica file, and
	// this store refuses to change its files.
	team, err := st.Create(ctx, CreateInput{ID: "t-team", Title: "Team", Kind: "deal"})
	if err != nil {
		t.Fatal(err)
	}
	replicaFile := filepath.Join(team.Dir, "_meta", "replica.json")
	mustWrite(t, replicaFile, `{"server_id":"srv-1","project_id":"t-team","role":"editor","seq":7}`)
	inf, err := st.Info(ctx, "t-team")
	if err != nil || !inf.Published || inf.EffScope != ScopeShared || inf.MyRole != RoleEditor || inf.Me.Role != RoleEditor || inf.ChangeSeq != 7 {
		t.Fatalf("replica info wrong: %+v err=%v", inf, err)
	}
	if _, err := st.PutFile(ctx, "t-team", "sources/a.md", []byte("x"), ""); !errors.Is(err, ErrOffline) {
		t.Fatalf("PutFile on a replica should be ErrOffline, got %v", err)
	}
	if _, err := st.PutRules(ctx, "t-team", "rules", ""); !errors.Is(err, ErrOffline) {
		t.Fatalf("PutRules on a replica should be ErrOffline, got %v", err)
	}
	if _, err := st.PutModuleData(ctx, "t-team", "crm", []byte(`{}`), ""); !errors.Is(err, ErrOffline) {
		t.Fatalf("PutModuleData on a replica should be ErrOffline, got %v", err)
	}
	if _, err := st.Prefix(ctx, "t-team", ""); !errors.Is(err, ErrOffline) {
		t.Fatalf("a replica's block is never built on the device, got %v", err)
	}
	mustWrite(t, replicaFile, `{"server_id":"srv-1","project_id":"t-team","role":"superuser"}`)
	if inf, _ := st.Info(ctx, "t-team"); inf.MyRole != RoleViewer {
		t.Fatalf("an unknown replica role must fall back to viewer, got %q", inf.MyRole)
	}
}

// ---------- memory routing ----------

func TestResolveMemoryTarget(t *testing.T) {
	infos := map[string]Info{
		"vault": {EffScope: ScopeIsolated, MyRole: RoleOwner},
		"team":  {EffScope: ScopeShared, Published: true, MyRole: RoleViewer},
		"draft": {EffScope: ScopeShared, MyRole: RoleOwner},
		"mine":  {EffScope: ScopePersonal, MyRole: RoleOwner},
	}
	lookup := func(id string) (Info, bool) {
		inf, ok := infos[id]
		return inf, ok
	}
	dec := func(kind memory.ProjectRoutingKind, matched ...string) memory.ProjectRoutingDecision {
		d := memory.ProjectRoutingDecision{Kind: kind}
		for _, id := range matched {
			d.MatchedProjects = append(d.MatchedProjects, memory.ProjectMeta{ID: id})
		}
		return d
	}
	personal := MemoryTarget{Mode: MemoryPersonal}
	proj := func(id string, role Role) MemoryTarget {
		return MemoryTarget{Mode: MemoryProject, Project: id, Role: role}
	}

	cases := []struct {
		name   string
		anchor string
		mounts []string
		dec    memory.ProjectRoutingDecision
		want   MemoryTarget
	}{
		{"no anchor, no mounts", "", nil, dec(memory.RouteNone), personal},
		{"anchor project", "draft", nil, dec(memory.RouteMountedStay), proj("draft", RoleOwner)},
		{"anchor listed among its own mounts", "team", []string{"team"}, dec(memory.RouteMountedStay), proj("team", RoleViewer)},
		{"anchor, off-topic turn", "team", []string{"team"}, dec(memory.RouteOffTopic), personal},
		{"vault anchor never falls back to personal", "vault", nil, dec(memory.RouteOffTopic), proj("vault", RoleOwner)},
		{"anchor, turn targets another mounted project", "team", []string{"team", "mine"}, dec(memory.RouteMountedTargeted, "mine"), proj("mine", RoleOwner)},
		{"anchor, turn targets a project that is not mounted", "team", nil, dec(memory.RouteMountedTargeted, "mine"), proj("team", RoleViewer)},
		{"one mount, published team project", "", []string{"team"}, dec(memory.RouteMountedStay), proj("team", RoleViewer)},
		{"one mount, published team project, off-topic", "", []string{"team"}, dec(memory.RouteOffTopic), personal},
		{"one mount, vault", "", []string{"vault"}, dec(memory.RouteNone), proj("vault", RoleOwner)},
		{"one mount, vault, off-topic", "", []string{"vault"}, dec(memory.RouteOffTopic), proj("vault", RoleOwner)},
		{"one mount, personal project keeps v0.10.1", "", []string{"mine"}, dec(memory.RouteMountedStay), personal},
		{"one mount, unpublished team draft keeps v0.10.1", "", []string{"draft"}, dec(memory.RouteMountedStay), personal},
		{"one mount, unknown project", "", []string{"gone"}, dec(memory.RouteMountedStay), personal},
		{"one mount given twice in different case", "", []string{"Team", "team", " "}, dec(memory.RouteMountedStay), proj("team", RoleViewer)},
		{"several mounts, targeted", "", []string{"team", "mine"}, dec(memory.RouteMountedTargeted, "team"), proj("team", RoleViewer)},
		{"several mounts, targeted at an unmounted project", "", []string{"team", "mine"}, dec(memory.RouteMountedTargeted, "draft"), personal},
		{"several mounts, ambiguity", "", []string{"team", "mine"}, dec(memory.RouteAmbiguity, "team", "mine"), MemoryTarget{Mode: MemoryAsk}},
		{"several mounts, nothing targeted", "", []string{"team", "mine"}, dec(memory.RouteMountedStay), personal},
		{"several mounts, off-topic", "", []string{"team", "vault"}, dec(memory.RouteOffTopic), personal},
	}
	for _, c := range cases {
		got := ResolveMemoryTarget(MemoryRouteInput{Anchor: c.anchor, Mounts: c.mounts, Decision: c.dec, Lookup: lookup})
		if got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}

	// With no lookup an anchor still routes to the project, as its owner.
	if got := ResolveMemoryTarget(MemoryRouteInput{Anchor: "Solo"}); got != proj("solo", RoleOwner) {
		t.Errorf("nil lookup: got %+v", got)
	}
}

func TestMemoryTargetForUsesTheRegistry(t *testing.T) {
	ctx := context.Background()
	mem := memory.Open(t.TempDir())
	reg := NewLocalRegistry(mem, LocalHooks{})
	if _, err := reg.All().Create(ctx, CreateInput{ID: "vault", Title: "Vault", Scope: ScopeIsolated}); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.All().Create(ctx, CreateInput{ID: "draft", Title: "Draft", Kind: "deal"}); err != nil {
		t.Fatal(err)
	}
	offTopic := memory.ProjectRoutingDecision{Kind: memory.RouteOffTopic}

	if got := MemoryTargetFor(reg, "", []string{"vault"}, offTopic); got != (MemoryTarget{Mode: MemoryProject, Project: "vault", Role: RoleOwner}) {
		t.Fatalf("mounted vault: %+v", got)
	}
	if got := MemoryTargetFor(reg, "", []string{"draft"}, memory.ProjectRoutingDecision{Kind: memory.RouteMountedStay}); got.Mode != MemoryPersonal {
		t.Fatalf("a mounted local draft keeps personal memory: %+v", got)
	}
	if got := MemoryTargetFor(reg, "draft", nil, memory.ProjectRoutingDecision{}); got.Mode != MemoryProject || got.Project != "draft" {
		t.Fatalf("an anchored draft writes to the project: %+v", got)
	}
	if got := MemoryTargetFor(nil, "", nil, offTopic); got.Mode != MemoryPersonal {
		t.Fatalf("nil registry, no project: %+v", got)
	}
}

func TestContainsProjectFactGuardsUserMemory(t *testing.T) {
	meta := memory.ProjectMeta{ID: "nova-launch", Title: "星海并购"}
	for text, want := range map[string]bool{
		"星海并购的赔偿上限是 300 万港币":              true,
		"see projects/nova-launch/notes.md": true,
		"Nova-Launch ships on Friday":       true,
		"I prefer concise answers with clause numbers": false,
		"用户偏好：回答先给结论": false,
		"":            false,
	} {
		if got := ContainsProjectFact(text, meta); got != want {
			t.Errorf("ContainsProjectFact(%q) = %v, want %v", text, got, want)
		}
	}
	// A generic title and a short slug are not treated as project names.
	generic := memory.ProjectMeta{ID: "p1", Title: "项目"}
	if ContainsProjectFact("这个项目的汇报我喜欢用表格", generic) {
		t.Errorf("a generic title must not block personal preferences")
	}
	if !ContainsProjectFact("details live in projects/p1/OVERVIEW.md", generic) {
		t.Errorf("an explicit project path is a project fact")
	}

	shared := Info{ProjectMeta: meta, EffScope: ScopeShared, Published: true}
	if err := CheckUserMemoryWrite("星海并购 的交割日是周五", shared); !errors.Is(err, ErrProjectFact) {
		t.Errorf("a project fact must be refused at the USER.md door, got %v", err)
	}
	if err := CheckUserMemoryWrite("I prefer concise answers", shared); err != nil {
		t.Errorf("a personal preference must be allowed, got %v", err)
	}
	vault := Info{ProjectMeta: meta, EffScope: ScopeIsolated}
	if err := CheckUserMemoryWrite("I prefer concise answers", vault); !errors.Is(err, ErrVaultMemory) {
		t.Errorf("a vault thread may never write USER.md, got %v", err)
	}
}
