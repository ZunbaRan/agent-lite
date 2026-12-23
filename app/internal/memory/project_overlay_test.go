package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestMain lets CI run the whole memory suite a second time behind a
// pass-through overlay (spec 5.3 gate):
//
//	MEMORY_PASSTHROUGH_OVERLAY=1 go test ./internal/memory
func TestMain(m *testing.M) {
	if os.Getenv("MEMORY_PASSTHROUGH_OVERLAY") == "1" {
		openHook = func(s *Store) { s.SetProjectOverlay(passThroughOverlay{s: s}) }
	}
	os.Exit(m.Run())
}

// passThroughOverlay owns nothing: no directories, no listed slugs, and a
// Mutator that hands back the store itself.
type passThroughOverlay struct{ s *Store }

func (passThroughOverlay) Dir(string) (string, bool, bool) { return "", false, false }
func (passThroughOverlay) List(bool) []string              { return nil }
func (o passThroughOverlay) Mutator(string) (ProjectBackend, bool) {
	return o.s, true
}

// fakeOverlay is a configurable overlay for tests.
type fakeOverlay struct {
	dirs     map[string]string
	archived map[string]bool
	listed   []string
	mutators map[string]ProjectBackend
}

func (o *fakeOverlay) Dir(slug string) (string, bool, bool) {
	d, ok := o.dirs[slug]
	return d, o.archived[slug], ok
}

func (o *fakeOverlay) List(includeArchived bool) []string {
	var out []string
	for _, s := range o.listed {
		if o.archived[s] && !includeArchived {
			continue
		}
		out = append(out, s)
	}
	return out
}

func (o *fakeOverlay) Mutator(slug string) (ProjectBackend, bool) {
	b, ok := o.mutators[slug]
	return b, ok
}

// recordingBackend counts the writes routed to it and forwards them.
type recordingBackend struct {
	ProjectBackend
	calls []string
}

func (r *recordingBackend) UpdateProjectOverview(projectID, content, expectedHash string) (string, error) {
	r.calls = append(r.calls, "UpdateProjectOverview:"+projectID)
	return r.ProjectBackend.UpdateProjectOverview(projectID, content, expectedHash)
}

func (r *recordingBackend) AppendProjectNote(projectID, author, source, note string) error {
	r.calls = append(r.calls, "AppendProjectNote:"+projectID)
	// A server-side backend stamps the author itself.
	return r.ProjectBackend.AppendProjectNote(projectID, "@stamped", source, note)
}

func (r *recordingBackend) AddProjectSource(projectID, filename string, data []byte) (string, error) {
	r.calls = append(r.calls, "AddProjectSource:"+projectID)
	return r.ProjectBackend.AddProjectSource(projectID, filename, data)
}

func (r *recordingBackend) SetProjectRules(projectID, content string) (string, error) {
	r.calls = append(r.calls, "SetProjectRules:"+projectID)
	return "", errors.New("rules are owner-only")
}

// runProjectScenario drives every ProjectBackend method and returns a
// transcript with machine-specific paths replaced.
func runProjectScenario(t *testing.T, st *Store, ext string) []string {
	t.Helper()
	now := time.Date(2026, 12, 23, 15, 4, 0, 0, time.UTC)
	st.SetClock(func() time.Time { return now })

	var log []string
	rec := func(label string, v any, err error) {
		line := fmt.Sprintf("%s => %v | err=%v", label, v, err)
		line = strings.ReplaceAll(line, st.Root(), "<root>")
		line = strings.ReplaceAll(line, ext, "<ext>")
		log = append(log, line)
	}

	m, err := st.CreateProjectSpace("par-proj", "Parity Project", "deal", "Line one\nline two")
	rec("create", m.ID+"|"+m.Title+"|"+m.Kind, err)
	m2, err := st.CreateProjectSpace("par-other", "Other Project", "", "")
	rec("create2", m2.ID+"|"+m2.Kind, err)

	rec("scope", nil, st.SetProjectScope("par-proj", "shared"))
	rec("scope-bad", nil, st.SetProjectScope("par-proj", "bogus"))

	p, err := st.AddProjectSource("par-proj", "spec.md", []byte("# Spec\nalpha"))
	rec("source", p, err)
	p, err = st.AddProjectSource("par-proj", "spec.md", []byte("# Spec v2\nbeta"))
	rec("source-dup", p, err)
	p, err = st.AddProjectSource("par-other", "shared.txt", []byte("shared body"))
	rec("source-other", p, err)

	h, err := st.UpdateProjectOverview("par-proj", "# Parity Project\n\n## Status\n- drafted", "")
	rec("overview", h, err)
	_, err = st.UpdateProjectOverview("par-proj", "stale write", "deadbeef")
	rec("overview-conflict", errors.Is(err, ErrVersionConflict), nil)
	h, err = st.UpdateProjectOverview("par-proj", "# Parity Project\n\n## Status\n- reviewed", h)
	rec("overview-cas", h, err)

	rec("note", nil, st.AppendProjectNote("par-proj", "@mei", "chat", "naming settled"))
	notes, err := st.ReadRecentNotes("par-proj", 5, "")
	rec("notes", notes, err)

	rp, err := st.SetProjectRules("par-proj", "Always cite clause numbers.")
	rec("rules", rp, err)
	rec("rules-read", st.ReadProjectRules("par-proj"), nil)

	sh, err := st.WriteProjectSubpage("par-proj", "issues", "# Issues\n- none", "")
	rec("subpage", sh, err)
	body, bh, err := st.ReadProjectSubpage("par-proj", "issues")
	rec("subpage-read", body+"|"+bh, err)

	mounts, err := st.BindExternalFolder("par-proj", ext, "specs")
	rec("bind", len(mounts), err)
	rec("mounts", st.ListExternalFolders("par-proj")[0].Label, nil)
	mounts, err = st.UnbindExternalFolder("par-proj", ext)
	rec("unbind", len(mounts), err)

	links, err := st.LinkProjectSource("par-proj", "par-other", "shared.txt", "")
	rec("link", len(links), err)
	if ls := st.ListSourceLinks("par-proj"); len(ls) == 1 {
		rec("links", ls[0].FromProject+"/"+ls[0].RelPath+"/"+ls[0].Label, nil)
	} else {
		rec("links", len(ls), nil)
	}

	srcs, err := st.LoadProjectSources("par-proj")
	var names []string
	for n := range srcs {
		names = append(names, n)
	}
	sort.Strings(names)
	rec("load-sources", names, err)

	pw, err := st.ProjectWiki("par-proj")
	rec("wiki", pw != nil, err)
	rec("digest", st.ReadProjectContextDigest("par-proj"), nil)

	got, err := st.GetProject("par-proj")
	rec("get", fmt.Sprintf("%s|%s|%s|src=%d|rules=%v|links=%d|origin=%v", got.ID, got.Scope, got.Dir, got.SourceCount, got.HasRules, got.LinkedSources, got.Origin != nil), err)

	ids := func(includeArchived bool) []string {
		var out []string
		for _, p := range st.ListProjects(includeArchived) {
			out = append(out, fmt.Sprintf("%s:%v", p.ID, p.Archived))
		}
		return out
	}
	rec("list", ids(false), nil)
	rec("archive", nil, st.ArchiveProjectSpace("par-other"))
	rec("list-active", ids(false), nil)
	rec("list-all", ids(true), nil)

	receipt, err := st.PurgeProject("par-proj", nil)
	rec("purge", fmt.Sprintf("%s|%v|links=%d", receipt.ProjectID, receipt.RemovedDirs, receipt.CleanedSourceLinks), err)
	rec("list-after-purge", ids(true), nil)
	return log
}

func TestProjectOverlay_PassThroughParity(t *testing.T) {
	plain := Open(t.TempDir())
	plain.SetProjectOverlay(nil)
	want := runProjectScenario(t, plain, t.TempDir())

	over := Open(t.TempDir())
	over.SetProjectOverlay(passThroughOverlay{s: over})
	got := runProjectScenario(t, over, t.TempDir())

	if len(want) != len(got) {
		t.Fatalf("transcript length differs: plain=%d overlay=%d", len(want), len(got))
	}
	for i := range want {
		if want[i] != got[i] {
			t.Fatalf("step %d differs behind a pass-through overlay:\nplain:   %s\noverlay: %s", i, want[i], got[i])
		}
	}
	// The scenario must have exercised real behaviour, not a run of errors.
	joined := strings.Join(want, "\n")
	for _, must := range []string{
		"overview-conflict => true",
		"@mei · chat",
		"rules-read => Always cite clause numbers.",
		"links => par-other/sources/shared.txt/shared.txt",
		"list-all => [par-proj:false par-other:true]",
		"purge => par-proj|[<root>/projects/par-proj]|links=0",
	} {
		if !strings.Contains(joined, must) {
			t.Fatalf("scenario transcript is missing %q:\n%s", must, joined)
		}
	}
}

func TestProjectOverlay_MutatorReceivesWrites(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	if _, err := st.CreateProjectSpace("t-team", "Team Project", "deal", ""); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if _, err := st.CreateProjectSpace("mine", "My Project", "deal", ""); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	// The backend writes through a second handle on the same workspace, the way
	// a remote client applies its own write to the replica.
	raw := Open(root)
	raw.SetProjectOverlay(nil)
	backend := &recordingBackend{ProjectBackend: raw}
	st.SetProjectOverlay(&fakeOverlay{mutators: map[string]ProjectBackend{"t-team": backend}})

	if _, err := st.UpdateProjectOverview("t-team", "# Team\n- shared edit", ""); err != nil {
		t.Fatalf("UpdateProjectOverview through overlay: %v", err)
	}
	if err := st.AppendProjectNote("T-Team", "client-supplied", "chat", "hello team"); err != nil {
		t.Fatalf("AppendProjectNote through overlay: %v", err)
	}
	if _, err := st.AddProjectSource("t-team", "a.md", []byte("a")); err != nil {
		t.Fatalf("AddProjectSource through overlay: %v", err)
	}
	if _, err := st.SetProjectRules("t-team", "Be brief."); err == nil || !strings.Contains(err.Error(), "owner-only") {
		t.Fatalf("the backend's refusal must reach the caller, got %v", err)
	}
	// A slug the overlay does not own stays on the local path.
	if err := st.AppendProjectNote("mine", "me", "chat", "private note"); err != nil {
		t.Fatalf("AppendProjectNote local: %v", err)
	}

	want := []string{"UpdateProjectOverview:t-team", "AppendProjectNote:t-team", "AddProjectSource:t-team", "SetProjectRules:t-team"}
	if strings.Join(backend.calls, ",") != strings.Join(want, ",") {
		t.Fatalf("backend calls = %v, want %v", backend.calls, want)
	}
	notes, err := st.ReadRecentNotes("t-team", 5, "")
	if err != nil || !strings.Contains(notes, "@stamped · chat") || strings.Contains(notes, "client-supplied") {
		t.Fatalf("the read path must see the backend's write with its stamped author, got err=%v\n%s", err, notes)
	}
	if rules := st.ReadProjectRules("t-team"); rules != "" {
		t.Fatalf("refused rules write must not land, got %q", rules)
	}
	mine, _ := st.ReadRecentNotes("mine", 5, "")
	if !strings.Contains(mine, "me · chat") {
		t.Fatalf("local project note should keep the caller's author:\n%s", mine)
	}
}

func TestProjectOverlay_DirAndListOutsideRoot(t *testing.T) {
	root := t.TempDir()
	shared := t.TempDir()
	st := Open(root)
	ov := &fakeOverlay{
		dirs:     map[string]string{"t-team": filepath.Join(shared, "t-team"), "t-old": filepath.Join(shared, "t-old")},
		archived: map[string]bool{"t-old": true},
		listed:   []string{"t-team", "t-old", "t-team", "local-one", "t-ghost"},
	}
	st.SetProjectOverlay(ov)

	meta, err := st.CreateProjectSpace("t-team", "Team Project", "deal", "")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if meta.Dir != filepath.Join(shared, "t-team") {
		t.Fatalf("overlay-owned project must be created in the overlay dir, got %s", meta.Dir)
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "t-team")); !os.IsNotExist(err) {
		t.Fatalf("nothing may be created under <root>/projects for an overlay-owned slug (err=%v)", err)
	}
	if _, err := st.CreateProjectSpace("t-old", "Old Team Project", "deal", ""); err != nil {
		t.Fatalf("CreateProjectSpace t-old: %v", err)
	}
	if _, err := st.CreateProjectSpace("local-one", "Local One", "deal", ""); err != nil {
		t.Fatalf("CreateProjectSpace local: %v", err)
	}
	// A stale local directory with an overlay-owned slug must not be listed twice.
	if err := os.MkdirAll(filepath.Join(root, "projects", "t-team", "sources"), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := st.AddProjectSource("t-team", "contract.md", []byte("# Contract\nclause 1")); err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}
	if _, err := os.Stat(filepath.Join(shared, "t-team", "sources", "contract.md")); err != nil {
		t.Fatalf("source should land in the overlay dir: %v", err)
	}
	srcs, err := st.LoadProjectSources("t-team")
	if err != nil || srcs["contract.md"] == "" {
		t.Fatalf("LoadProjectSources must read the overlay dir, got %v err=%v", srcs, err)
	}
	if err := st.AppendProjectNote("t-team", "@leo", "chat", "from overlay dir"); err != nil {
		t.Fatalf("AppendProjectNote: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(shared, "t-team", "notes.md")); err != nil || !strings.Contains(string(b), "from overlay dir") {
		t.Fatalf("note should be in the overlay dir, err=%v", err)
	}
	pw, err := st.ProjectWiki("t-team")
	if err != nil || pw.Root() != filepath.Join(shared, "t-team", "wiki") {
		t.Fatalf("ProjectWiki must open the overlay dir's wiki, err=%v", err)
	}
	if got := st.ProjectDir("t-team"); got != filepath.Join(shared, "t-team") {
		t.Fatalf("ProjectDir = %s", got)
	}
	got, err := st.GetProject("t-team")
	if err != nil || got.SourceCount != 1 || got.Dir != filepath.Join(shared, "t-team") {
		t.Fatalf("GetProject = %+v err=%v", got, err)
	}
	old, err := st.GetProject("t-old")
	if err != nil || !old.Archived {
		t.Fatalf("overlay archived flag must reach the meta, got %+v err=%v", old, err)
	}

	count := func(includeArchived bool) map[string]int {
		out := map[string]int{}
		for _, p := range st.ListProjects(includeArchived) {
			out[p.ID]++
		}
		return out
	}
	active := count(false)
	if active["t-team"] != 1 || active["local-one"] != 1 || active["t-old"] != 0 || active["t-ghost"] != 0 || len(active) != 2 {
		t.Fatalf("active listing wrong: %v", active)
	}
	all := count(true)
	if all["t-team"] != 1 || all["local-one"] != 1 || all["t-old"] != 1 || len(all) != 3 {
		t.Fatalf("full listing wrong: %v", all)
	}
	for _, p := range st.ListProjects(false) {
		if p.ID == "t-team" && p.Dir != filepath.Join(shared, "t-team") {
			t.Fatalf("listed t-team must come from the overlay dir, got %s", p.Dir)
		}
	}
}

func TestProjectOrigin_LoadedFromReplicaFileOnly(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	if _, err := st.CreateProjectSpace("t-7k2m", "Nova", "deal", "API revamp"); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	dir := filepath.Join(root, "projects", "t-7k2m")
	metaPath := filepath.Join(dir, "_meta", "project.json")

	if m, _ := st.GetProject("t-7k2m"); m.Origin != nil {
		t.Fatalf("a plain local project must have no origin, got %+v", m.Origin)
	}
	before, err := os.ReadFile(metaPath)
	if err != nil {
		t.Fatal(err)
	}

	replica := `{"server_id":"srv-1","server_url":"http://10.0.0.5:19880","project_id":"t-7k2m","role":"editor","seq":42,"synced_at":"2026-12-23T15:04:00Z","pinned":true}`
	if err := os.WriteFile(filepath.Join(dir, "_meta", "replica.json"), []byte(replica), 0o600); err != nil {
		t.Fatal(err)
	}

	m, err := st.GetProject("t-7k2m")
	if err != nil || m.Origin == nil {
		t.Fatalf("origin should load from replica.json, meta=%+v err=%v", m, err)
	}
	o := m.Origin
	if o.ServerID != "srv-1" || o.ServerURL != "http://10.0.0.5:19880" || o.ProjectID != "t-7k2m" || o.Role != "editor" || o.Seq != 42 || !o.Pinned ||
		!o.SyncedAt.Equal(time.Date(2026, 12, 23, 15, 4, 0, 0, time.UTC)) {
		t.Fatalf("origin fields wrong: %+v", o)
	}
	listed := st.ListProjects(false)
	if len(listed) != 1 || listed[0].Origin == nil || listed[0].Origin.Seq != 42 {
		t.Fatalf("ListProjects must carry the origin too: %+v", listed)
	}
	after, _ := os.ReadFile(metaPath)
	if string(before) != string(after) {
		t.Fatalf("reading a replica must not rewrite project.json")
	}

	// A write that re-serializes the meta must leave the origin out.
	if err := st.SetProjectScope("t-7k2m", "shared"); err != nil {
		t.Fatalf("SetProjectScope: %v", err)
	}
	persisted, _ := os.ReadFile(metaPath)
	if strings.Contains(string(persisted), `"origin"`) || strings.Contains(string(persisted), "srv-1") {
		t.Fatalf("origin leaked into project.json:\n%s", persisted)
	}
	if m, _ := st.GetProject("t-7k2m"); m.Origin == nil || m.Scope != "shared" {
		t.Fatalf("after the scope write: scope=%q origin=%v", m.Scope, m.Origin)
	}

	// An origin planted in project.json is ignored once replica.json is gone.
	planted := strings.Replace(string(persisted), "{", `{"origin":{"server_id":"evil","project_id":"t-7k2m"},`, 1)
	if err := os.WriteFile(metaPath, []byte(planted), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "_meta", "replica.json")); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.GetProject("t-7k2m"); m.Origin != nil {
		t.Fatalf("origin must come only from replica.json, got %+v", m.Origin)
	}

	// The marker file alone makes a replica, even when its body is damaged.
	if err := os.WriteFile(filepath.Join(dir, "_meta", "replica.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.GetProject("t-7k2m"); m.Origin == nil || m.Origin.ProjectID != "t-7k2m" {
		t.Fatalf("a damaged replica.json should still mark the project as a replica, got %+v", m.Origin)
	}
}

func TestReadProjectContextDigest_PrintsDescription(t *testing.T) {
	st := Open(t.TempDir())
	if _, err := st.CreateProjectSpace("nova", "Nova", "deal", "API revamp for Q1.\n\n  Owner:\tplatform team  "); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if _, err := st.CreateProjectSpace("bare", "Bare", "deal", ""); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	digest := st.ReadProjectContextDigest("nova")
	lines := strings.Split(digest, "\n")
	if len(lines) < 2 || !strings.HasPrefix(lines[0], "- Project `nova` (Nova)") {
		t.Fatalf("unexpected first line:\n%s", digest)
	}
	if strings.TrimSpace(lines[1]) != "- Description: API revamp for Q1. Owner: platform team" {
		t.Fatalf("description must be the second line, collapsed to one line, got %q", lines[1])
	}
	if bare := st.ReadProjectContextDigest("bare"); strings.Contains(bare, "Description:") {
		t.Fatalf("no description line when the description is empty:\n%s", bare)
	}
}

func TestMaybeAutoCompileProjects_SkipsReplicas(t *testing.T) {
	tmp := t.TempDir()
	st := Open(tmp)
	sdb, err := OpenSessionDB(filepath.Join(tmp, "state.db"))
	if err != nil {
		t.Fatalf("OpenSessionDB: %v", err)
	}
	defer sdb.Close()
	eng := NewAutoWikiEngine(st, sdb, AutoWikiConfig{})

	for _, id := range []string{"local-proj", "t-replica"} {
		if _, err := st.CreateProjectSpace(id, "Project "+id, "deal", ""); err != nil {
			t.Fatalf("CreateProjectSpace %s: %v", id, err)
		}
	}
	if _, err := st.AddProjectSource("local-proj", "a.md", []byte("LOCALTOKEN liability cap is 3M.")); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddProjectSource("t-replica", "b.md", []byte("REPLICATOKEN liability cap is 5M.")); err != nil {
		t.Fatal(err)
	}
	replicaFile := filepath.Join(tmp, "projects", "t-replica", "_meta", "replica.json")
	if err := os.WriteFile(replicaFile, []byte(`{"server_id":"srv-1","project_id":"t-replica","role":"viewer"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var prompts []string
	fakeLLM := func(ctx context.Context, sys, user string, maxTokens int) (string, error) {
		prompts = append(prompts, user)
		if strings.Contains(sys, "Knowledge-Wiki Analyzer") {
			return `{"summary":"Compiled","pages":[{"slug":"liability-cap","domain":"Clauses","description":"Liability cap clause","facts":["- Liability cap as stated in the source"]}]}`, nil
		}
		return `{"merges":[],"conflicts":[],"changes":[]}`, nil
	}

	reports, err := eng.MaybeAutoCompileProjects(context.Background(), fakeLLM)
	if err != nil || len(reports) != 1 {
		t.Fatalf("expected exactly the local project to compile, got %d reports err=%v", len(reports), err)
	}
	all := strings.Join(prompts, "\n")
	if !strings.Contains(all, "LOCALTOKEN") {
		t.Fatalf("the local project's source should have been compiled")
	}
	if strings.Contains(all, "REPLICATOKEN") {
		t.Fatalf("a replica's sources must never be sent to the local compiler")
	}
	replicaWiki, err := st.ProjectWiki("t-replica")
	if err != nil {
		t.Fatal(err)
	}
	if n := len(replicaWiki.ListPages()); n != 0 {
		t.Fatalf("replica wiki must stay untouched, has %d pages", n)
	}

	// The skip is keyed on the origin: without replica.json the same directory compiles.
	if err := os.Remove(replicaFile); err != nil {
		t.Fatal(err)
	}
	prompts = nil
	reports, err = eng.MaybeAutoCompileProjects(context.Background(), fakeLLM)
	if err != nil || len(reports) != 1 || !strings.Contains(strings.Join(prompts, "\n"), "REPLICATOKEN") {
		t.Fatalf("once it is a plain local project it should compile, got %d reports err=%v", len(reports), err)
	}
}

func TestProjectAliasResolution(t *testing.T) {
	root := t.TempDir()
	st := Open(root)
	if _, err := st.CreateProjectSpace("t-new", "Published", "deal", ""); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if _, err := st.GetProject("proj-old"); err == nil {
		t.Fatalf("unknown id must not resolve before an alias exists")
	}
	if err := os.WriteFile(filepath.Join(root, "project_aliases.json"), []byte(`{"proj-old":"t-new","loop-a":"loop-b","loop-b":"loop-a","dangling":"t-gone"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	m, err := st.GetProject("proj-old")
	if err != nil || m.ID != "t-new" {
		t.Fatalf("alias should resolve to the re-keyed project, got %+v err=%v", m, err)
	}
	if err := st.AppendProjectNote("proj-old", "me", "chat", "written through the old id"); err != nil {
		t.Fatalf("AppendProjectNote via alias: %v", err)
	}
	notes, _ := st.ReadRecentNotes("t-new", 5, "")
	if !strings.Contains(notes, "written through the old id") {
		t.Fatalf("write through an alias should land in the current project:\n%s", notes)
	}
	if _, err := os.Stat(filepath.Join(root, "projects", "proj-old")); !os.IsNotExist(err) {
		t.Fatalf("an aliased write must not recreate the old directory (err=%v)", err)
	}
	if got := st.ResolveProjectAlias("Proj-Old"); got != "t-new" {
		t.Fatalf("ResolveProjectAlias = %q", got)
	}
	for _, id := range []string{"loop-a", "dangling", "never-seen"} {
		if got := st.ResolveProjectAlias(id); got != id {
			t.Fatalf("%q has no existing target and must resolve to itself, got %q", id, got)
		}
	}

	// A real directory always wins over an alias entry.
	if _, err := st.CreateProjectSpace("proj-old", "Recreated", "deal", ""); err != nil {
		t.Fatal(err)
	}
	if m, _ := st.GetProject("proj-old"); m.ID != "proj-old" || m.Title != "Recreated" {
		t.Fatalf("existing project must not be shadowed by an alias, got %+v", m)
	}

	// An installed resolver is consulted as well.
	st.SetProjectAliasResolver(func(id string) string {
		if id == "legacy" {
			return "t-new"
		}
		return ""
	})
	if m, err := st.GetProject("legacy"); err != nil || m.ID != "t-new" {
		t.Fatalf("resolver alias failed: %+v err=%v", m, err)
	}
}
