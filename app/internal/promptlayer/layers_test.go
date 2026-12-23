package promptlayer

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/memory"
	"agentlite/internal/project"
)

func TestLayoutForScope(t *testing.T) {
	if got := LayoutForScope(project.ScopeIsolated); got != LayoutP2Vault {
		t.Fatalf("isolated layout = %q, want %q", got, LayoutP2Vault)
	}
	for _, sc := range []project.Scope{project.ScopePersonal, project.ScopeShared} {
		if got := LayoutForScope(sc); got != LayoutP2 {
			t.Fatalf("%s layout = %q, want %q", sc, got, LayoutP2)
		}
	}
	if IsProjectLayout(LayoutV1) || !IsProjectLayout(LayoutP2) || !IsProjectLayout(LayoutP2Vault) {
		t.Fatal("IsProjectLayout must be true for p2 and p2v only")
	}
	if got := JoinPrefix("L1", "L2"); got != "L1\n\nL2" {
		t.Fatalf("JoinPrefix = %q", got)
	}
}

func TestBuildMemberProfileP2(t *testing.T) {
	got := BuildMemberProfile(MemberProfileOpts{
		Layout:       LayoutP2,
		Handle:       "@leo",
		DisplayName:  "Leo",
		Role:         "editor",
		ProjectDir:   "/data/projects/nova",
		PrivateNotes: "/data/workspace/project_state/nova/private_notes.md",
		ExternalFolders: []ExternalFolder{
			{Label: "specs", Path: "/Users/leo/Documents/nova-specs"},
			{Path: "/Users/leo/Documents/contracts"},
			{Label: "skipped"},
		},
		WorkDir:           "/Users/leo/code/nova",
		UserProfile:       "\nPrefers concise replies.\n\n",
		PersonalAdditions: "- plugin:crm — CRM\n",
	})
	want := strings.Join([]string{
		"[member_profile]",
		"you are working with: @leo (Leo) | role in project: editor",
		"project_dir: /data/projects/nova",
		"private_notes: /data/workspace/project_state/nova/private_notes.md",
		"external_folders:",
		"- specs: /Users/leo/Documents/nova-specs",
		"- contracts: /Users/leo/Documents/contracts",
		"workdir: /Users/leo/code/nova",
		"",
		"## User profile (USER.md)",
		"Prefers concise replies.",
		"",
		"## Personal additions",
		"- plugin:crm — CRM",
		"[/member_profile]",
	}, "\n")
	if got != want {
		t.Fatalf("member profile mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
	if !ContainsMemberProfile("x\n" + got + "\ny") {
		t.Fatal("ContainsMemberProfile must find the rendered block")
	}
	if ContainsMemberProfile("no profile here") {
		t.Fatal("ContainsMemberProfile matched text without a block")
	}
}

func TestBuildMemberProfileMinimal(t *testing.T) {
	got := BuildMemberProfile(MemberProfileOpts{Layout: LayoutP2})
	want := strings.Join([]string{
		"[member_profile]",
		"you are working with: @me",
		"",
		"## User profile (USER.md)",
		"(No saved user preferences yet.)",
		"[/member_profile]",
	}, "\n")
	if got != want {
		t.Fatalf("minimal member profile mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestBuildMemberProfileVaultOmitsPersonalSections(t *testing.T) {
	const secret = "Allergic to peanuts; salary 99k."
	const catalog = "- plugin:private-ledger — Ledger"
	got := BuildMemberProfile(MemberProfileOpts{
		Layout:            LayoutP2Vault,
		Handle:            "leo",
		Role:              "owner",
		ProjectDir:        "/data/projects/vault",
		UserProfile:       secret,
		PersonalAdditions: catalog,
	})
	want := strings.Join([]string{
		"[member_profile]",
		"you are working with: @leo | role in project: owner",
		"project_dir: /data/projects/vault",
		"[/member_profile]",
	}, "\n")
	if got != want {
		t.Fatalf("vault member profile mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
	for _, leak := range []string{secret, catalog, "USER.md", "Personal additions"} {
		if strings.Contains(got, leak) {
			t.Fatalf("vault member profile leaks %q:\n%s", leak, got)
		}
	}
}

func TestBuildProjectUpdateEmptyWhenNothingChanged(t *testing.T) {
	if got := BuildProjectUpdate(ProjectUpdateOpts{ProjectID: "nova", SinceRev: "3f9a1c2b77e0", Role: "editor"}); got != "" {
		t.Fatalf("expected empty update, got %q", got)
	}
}

func TestBuildProjectUpdateFormat(t *testing.T) {
	day := time.Date(2026, 12, 23, 14, 0, 0, 0, time.UTC)
	got := BuildProjectUpdate(ProjectUpdateOpts{
		ProjectID: "t-7k2m9x4q1c",
		SinceRev:  "3f9a1c2b77e0",
		Role:      "editor",
		Since:     day,
		Changed: []ChangedFile{
			{Path: "OVERVIEW.md", By: "mei", At: day.Add(20 * time.Minute)},
			{Path: "sources/api-contract.md", By: "@automation", At: day.Add(5 * time.Minute)},
			{Path: "sources/late.md", At: day.Add(26 * time.Hour)},
		},
		Notes: []NoteLine{
			{At: day.Add(22 * time.Minute), By: "mei", Source: "chat", Text: "接口 v2 字段命名定稿，\n见 issues.md"},
		},
	})
	want := strings.Join([]string{
		`[project_update id="t-7k2m9x4q1c" since_rev="3f9a1c2b77e0"]`,
		"role: editor",
		"changed: OVERVIEW.md (@mei, 14:20), sources/api-contract.md (@automation, 14:05), sources/late.md (12-24 16:00)",
		"new notes:",
		"- 14:22 @mei · chat: 接口 v2 字段命名定稿， 见 issues.md",
		"[/project_update]",
	}, "\n")
	if got != want {
		t.Fatalf("project update mismatch\n got:\n%s\nwant:\n%s", got, want)
	}
}

func TestBuildProjectUpdateCappedAtTwentyLines(t *testing.T) {
	day := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	opts := ProjectUpdateOpts{ProjectID: "nova", SinceRev: "aaaaaaaaaaaa", Role: "owner", Since: day}
	for i := 0; i < 30; i++ {
		opts.Changed = append(opts.Changed, ChangedFile{Path: fmt.Sprintf("sources/f%02d.md", i), At: day})
	}
	for i := 0; i < 50; i++ {
		opts.Notes = append(opts.Notes, NoteLine{At: day.Add(time.Duration(i) * time.Minute), By: "leo", Source: "chat", Text: fmt.Sprintf("note-%02d", i)})
	}
	got := BuildProjectUpdate(opts)
	lines := strings.Split(got, "\n")
	if len(lines) != ProjectUpdateMaxLines {
		t.Fatalf("expected exactly %d lines, got %d:\n%s", ProjectUpdateMaxLines, len(lines), got)
	}
	if lines[len(lines)-1] != "[/project_update]" {
		t.Fatalf("block must end with the closing tag, got %q", lines[len(lines)-1])
	}
	if !strings.Contains(lines[2], "+22 more") {
		t.Fatalf("changed line must summarise the overflow, got %q", lines[2])
	}
	// The newest notes survive the cap; the oldest are dropped.
	if !strings.Contains(got, "note-49") || strings.Contains(got, "note-00") {
		t.Fatalf("cap must keep the newest notes:\n%s", got)
	}
	// A long note is clipped to one bounded line.
	long := BuildProjectUpdate(ProjectUpdateOpts{ProjectID: "nova", SinceRev: "aaaaaaaaaaaa", Notes: []NoteLine{{At: day, Text: strings.Repeat("字", 500)}}})
	for _, l := range strings.Split(long, "\n") {
		if n := len([]rune(l)); n > 200 {
			t.Fatalf("note line not clipped (%d runes)", n)
		}
	}
}

func TestCollectProjectUpdateReportsOnlyChangesAfterRevision(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) string {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	overview := write("OVERVIEW.md", "# Nova\nGoal: ship v2.\n")
	stale := write("sources/old.md", "old source\n")
	meta := memory.ProjectMeta{ID: "nova", Title: "Nova", Kind: "research", Scope: "shared", Dir: dir}
	block, err := project.EnsurePrefixRevision(dir, meta, false)
	if err != nil {
		t.Fatalf("EnsurePrefixRevision: %v", err)
	}

	// Nothing changed yet: the files predate the revision.
	now := time.Now()
	since := now.Add(-time.Hour)
	before := now.Add(-2 * time.Hour)
	for _, p := range []string{overview, stale} {
		if err := os.Chtimes(p, before, before); err != nil {
			t.Fatal(err)
		}
	}
	revFile := filepath.Join(dir, "_meta", "prefix", block.Rev+".txt")
	if err := os.Chtimes(revFile, since, since); err != nil {
		t.Fatalf("chtimes revision file: %v", err)
	}
	got, ok := project.PrefixRevisionTime(dir, block.Rev)
	if !ok || got.Sub(since).Abs() > 2*time.Second {
		t.Fatalf("PrefixRevisionTime = %v, %v; want about %v", got, ok, since)
	}
	quiet := CollectProjectUpdate(dir, "nova", block.Rev, "owner", "leo")
	if len(quiet.Changed) != 0 || len(quiet.Notes) != 0 {
		t.Fatalf("expected no changes, got %+v", quiet)
	}
	if out := BuildProjectUpdate(quiet); out != "" {
		t.Fatalf("expected empty update, got:\n%s", out)
	}

	// A source edited after the cut and a note written after it are reported;
	// the older note and bookkeeping files are not.
	write("sources/api-contract.md", "v2 fields\n")
	write("_meta/ignored.json", "{}")
	write("wiki/_index.md", "# index\n")
	oldNote := before.Format("2006-01-02 15:04")
	newNote := now.Format("2006-01-02 15:04")
	write("notes.md", "# Nova notes\n\n## "+oldNote+" · leo · chat\nold decision\n\n## "+newNote+" · mei · distill\nfield names final\nsee issues.md\n")

	upd := CollectProjectUpdate(dir, "nova", block.Rev, "owner", "leo")
	if len(upd.Changed) != 1 || upd.Changed[0].Path != "sources/api-contract.md" || upd.Changed[0].By != "leo" {
		t.Fatalf("unexpected changed files: %+v", upd.Changed)
	}
	if len(upd.Notes) != 1 || upd.Notes[0].By != "mei" || upd.Notes[0].Source != "distill" || upd.Notes[0].Text != "field names final see issues.md" {
		t.Fatalf("unexpected notes: %+v", upd.Notes)
	}
	out := BuildProjectUpdate(upd)
	for _, want := range []string{
		`[project_update id="nova" since_rev="` + block.Rev + `"]`,
		"role: owner",
		"changed: sources/api-contract.md (@leo, ",
		"@mei · distill: field names final see issues.md",
		"[/project_update]",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("update missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "old decision") || strings.Contains(out, "ignored.json") || strings.Contains(out, "_index.md") {
		t.Fatalf("update reports something it must not:\n%s", out)
	}
	// The same project state renders the same block: a turn with nothing new
	// has nothing to append.
	if again := BuildProjectUpdate(CollectProjectUpdate(dir, "nova", block.Rev, "owner", "leo")); again != out {
		t.Fatalf("update is not deterministic:\n%s\n---\n%s", out, again)
	}

	// An unknown revision reports nothing.
	if u := CollectProjectUpdate(dir, "nova", "000000000000", "owner", "leo"); len(u.Changed) != 0 || len(u.Notes) != 0 {
		t.Fatalf("unknown revision must report nothing, got %+v", u)
	}
}
