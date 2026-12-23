package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/store"
)

// anchorEnv is a Shell with per-session backends. The factory records the
// anchor each session had at the moment its backend was spawned.
type anchorEnv struct {
	s       *Shell
	mem     *memory.Store
	spawned map[string]SessionAnchor
}

func newAnchorEnv(t *testing.T) *anchorEnv {
	t.Helper()
	tmp := t.TempDir()
	dir, err := store.Open(filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	// Side chat IDs come from the clock's nanoseconds, so the test clock moves
	// on every reading: each new chat gets its own ID.
	now := time.Date(2026, 12, 23, 9, 0, 0, 0, time.Local)
	data, err := apps.Open(dir, func() time.Time {
		now = now.Add(1234567 * time.Nanosecond)
		return now
	})
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	if err := mem.EnsureInitialized(); err != nil {
		t.Fatalf("EnsureInitialized: %v", err)
	}
	if err := os.WriteFile(filepath.Join(mem.Root(), "USER.md"), []byte("# User\n- Prefers concise replies.\n"), 0o600); err != nil {
		t.Fatalf("write USER.md: %v", err)
	}

	e := &anchorEnv{mem: mem, spawned: map[string]SessionAnchor{}}
	factory := func(sessionID, sessionDir, bgArtifactDir string) (agent.Backend, error) {
		e.spawned[sessionID] = e.s.SessionAnchor(sessionID)
		return agent.NewFake(), nil
	}
	s, err := New(Options{
		Data:           data,
		Registry:       capability.New(),
		Bus:            bus.New(),
		Backend:        agent.NewFake(),
		Dir:            dir,
		Memory:         mem,
		BackendFactory: factory,
		HasKey:         true,
		PiOK:           true,
	})
	if err != nil {
		t.Fatalf("shell.New: %v", err)
	}
	t.Cleanup(s.closeAllSessionRuntimes)
	e.s = s
	return e
}

func (e *anchorEnv) project(t *testing.T, id, title, kind, scope string) memory.ProjectMeta {
	t.Helper()
	p, err := e.mem.CreateProjectSpace(id, title, kind, "test project")
	if err != nil {
		t.Fatalf("CreateProjectSpace(%s): %v", id, err)
	}
	if err := e.mem.SetProjectScope(p.ID, scope); err != nil {
		t.Fatalf("SetProjectScope(%s): %v", id, err)
	}
	return p
}

func TestProjectChatIsAnchoredBeforeBackendSpawn(t *testing.T) {
	e := newAnchorEnv(t)
	s := e.s
	nova := e.project(t, "nova", "Nova", "research", "shared")
	vault := e.project(t, "vault-deal", "Vault Deal", "matter", "isolated")

	// "进入项目对话": the record is anchored, and the factory already sees the
	// anchor when it spawns the backend.
	s.startSideChat(nova.Title, nova.ID)
	rec := s.activeSession()
	if rec == nil || rec.Kind != "side" {
		t.Fatalf("expected an active side chat, got %+v", rec)
	}
	if rec.AnchorProject != nova.ID || rec.PromptLayout != promptlayer.LayoutP2 || rec.PrefixRev == "" {
		t.Fatalf("project chat not anchored: %+v", *rec)
	}
	if rec.PrefixRev != project.CurrentPrefixRev(nova.Dir) {
		t.Fatalf("PrefixRev %q is not the project's current revision %q", rec.PrefixRev, project.CurrentPrefixRev(nova.Dir))
	}
	if rec.Project != nova.ID || len(rec.MountedProjects) != 1 || rec.MountedProjects[0] != nova.ID {
		t.Fatalf("anchored chat must keep the project mounted: %+v", *rec)
	}
	at, ok := e.spawned[rec.ID]
	if !ok {
		t.Fatalf("the backend of %s was never spawned", rec.ID)
	}
	if !at.Anchored() || at.ProjectID != nova.ID || at.Layout != promptlayer.LayoutP2 || at.PrefixRev != rec.PrefixRev {
		t.Fatalf("the factory ran before the record was anchored: %+v", at)
	}
	if tgt, inf := s.MemoryTargetForSession(rec.ID); tgt.Mode != project.MemoryProject || tgt.Project != nova.ID || inf.ID != nova.ID {
		t.Fatalf("an anchored chat must write its memory to the project, got %+v", tgt)
	}

	// An isolated project gets the vault layout.
	s.startSideChat(vault.Title, vault.ID)
	vrec := s.activeSession()
	if vrec.AnchorProject != vault.ID || vrec.PromptLayout != promptlayer.LayoutP2Vault {
		t.Fatalf("vault chat must use layout p2v: %+v", *vrec)
	}
	if at := e.spawned[vrec.ID]; at.Layout != promptlayer.LayoutP2Vault {
		t.Fatalf("the factory must see layout p2v, got %+v", at)
	}

	// A chat created without a project stays v1 in every respect.
	s.startSideChat("free chat", "")
	free := s.activeSession()
	if free.AnchorProject != "" || free.PromptLayout != "" || free.PrefixRev != "" {
		t.Fatalf("an unbound chat must stay v1: %+v", *free)
	}
	if at := e.spawned[free.ID]; at.Anchored() {
		t.Fatalf("an unbound chat must not be anchored: %+v", at)
	}
	if tgt, _ := s.MemoryTargetForSession(free.ID); tgt.Mode != project.MemoryPersonal {
		t.Fatalf("an unbound chat writes personal memory, got %+v", tgt)
	}
	if tgt, _ := s.MemoryTargetForSession(mainSessionID); tgt.Mode != project.MemoryPersonal {
		t.Fatalf("Main Chat writes personal memory, got %+v", tgt)
	}
	// A v1 record serializes exactly as before: none of the new keys appear.
	b, err := json.Marshal(*free)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"anchor_project", "prompt_layout", "prefix_rev", "home", "sync_mode", "server_id", "bound_device", "forked_from"} {
		if strings.Contains(string(b), `"`+key+`"`) {
			t.Fatalf("v1 record serializes new key %q: %s", key, b)
		}
	}

	// "在工作台打开": anchored before spawn, with the project mounted.
	wb := s.StartWorkbenchSessionForProject(nova.Title, nova.ID)
	if wb.Kind != "workbench" || wb.AnchorProject != nova.ID || wb.PromptLayout != promptlayer.LayoutP2 || wb.PrefixRev == "" {
		t.Fatalf("project workbench not anchored: %+v", wb)
	}
	if len(wb.MountedProjects) != 1 || wb.MountedProjects[0] != nova.ID {
		t.Fatalf("project workbench must mount the project: %+v", wb)
	}
	if at := e.spawned[wb.ID]; !at.Anchored() || at.Kind != "workbench" {
		t.Fatalf("the workbench factory ran before anchoring: %+v", at)
	}
	plain := s.StartWorkbenchSession("plain workbench")
	if plain.AnchorProject != "" || plain.PromptLayout != "" || len(plain.MountedProjects) != 0 {
		t.Fatalf("a plain workbench must stay v1: %+v", plain)
	}

	// A project mounted later is a dynamic mount: the thread stays v1 and a
	// personal (unpublished) project keeps writing personal memory.
	if err := s.MountProject(free.ID, nova.ID); err != nil {
		t.Fatalf("MountProject: %v", err)
	}
	if r := s.sessionByID(free.ID); r.PromptLayout != "" || r.AnchorProject != "" {
		t.Fatalf("a dynamic mount must not anchor the thread: %+v", *r)
	}
	if tgt, _ := s.MemoryTargetForSession(free.ID); tgt.Mode != project.MemoryPersonal {
		t.Fatalf("a dynamically mounted local project keeps personal memory, got %+v", tgt)
	}

	// The setting turns the layout off for new project threads.
	off := false
	s.settings.update(func(st *Settings) { st.ProjectPrefixLayout = &off })
	s.startSideChat(nova.Title, nova.ID)
	legacy := s.activeSession()
	if legacy.PromptLayout != "" || legacy.AnchorProject != "" {
		t.Fatalf("project-prefix-layout=off must keep new project chats on v1: %+v", *legacy)
	}
	if len(legacy.MountedProjects) != 1 || legacy.MountedProjects[0] != nova.ID {
		t.Fatalf("a v1 project chat still mounts its project: %+v", *legacy)
	}
	wbOff := s.StartWorkbenchSessionForProject(nova.Title, nova.ID)
	if wbOff.PromptLayout != "" || len(wbOff.MountedProjects) != 1 || wbOff.MountedProjects[0] != nova.ID {
		t.Fatalf("with the layout off a project workbench is a v1 workbench with the project mounted: %+v", wbOff)
	}
}

func TestVaultMountRuleRefusesNewMountOnBoundV1Session(t *testing.T) {
	e := newAnchorEnv(t)
	s := e.s
	nova := e.project(t, "nova", "Nova", "research", "shared")
	vault := e.project(t, "vault-deal", "Vault Deal", "matter", "isolated")
	other := e.project(t, "vault-two", "Vault Two", "matter", "isolated")

	// Main Chat runs with USER.md in its prefix: a vault cannot be mounted.
	err := s.MountProject(mainSessionID, vault.ID)
	if err == nil || !strings.Contains(err.Error(), "保密项目需在独立会话中打开") {
		t.Fatalf("expected the vault mount to be refused, got %v", err)
	}
	if got := s.SessionMountedProjects(mainSessionID); len(got) != 0 {
		t.Fatalf("a refused mount must not be recorded: %v", got)
	}
	// Other projects mount as before.
	if err := s.MountProject(mainSessionID, nova.ID); err != nil {
		t.Fatalf("mounting a shared project must still work: %v", err)
	}
	// A "general" project that never had a scope set is only labelled
	// isolated (that is what the agent creates): it mounts as it always did,
	// keeps personal memory, and a chat opened for it uses layout p2.
	misc, err := e.mem.CreateProjectSpace("misc", "Misc", "general", "no explicit scope")
	if err != nil {
		t.Fatalf("CreateProjectSpace misc: %v", err)
	}
	if err := s.MountProject(mainSessionID, misc.ID); err != nil {
		t.Fatalf("a label-only isolated project must still mount onto Main: %v", err)
	}
	if err := s.UnmountProject(mainSessionID, nova.ID); err != nil {
		t.Fatal(err)
	}
	if tgt, _ := s.MemoryTargetForSession(mainSessionID); tgt.Mode != project.MemoryPersonal {
		t.Fatalf("Main with a label-only isolated project keeps personal memory, got %+v", tgt)
	}
	if err := s.UnmountProject(mainSessionID, misc.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.MountProject(mainSessionID, nova.ID); err != nil {
		t.Fatal(err)
	}
	s.startSideChat(misc.Title, misc.ID)
	if r := s.activeSession(); r.AnchorProject != misc.ID || r.PromptLayout != promptlayer.LayoutP2 {
		t.Fatalf("a label-only isolated project is anchored with layout p2, got %+v", *r)
	}

	// A mount persisted before the rule existed keeps working.
	main := s.sessionByID(mainSessionID)
	if main == nil {
		t.Fatal("no main session record")
	}
	main.MountedProjects = append(main.MountedProjects, vault.ID)
	if err := s.MountProject(mainSessionID, vault.ID); err != nil {
		t.Fatalf("a pre-existing vault mount must keep working: %v", err)
	}
	if got := s.SessionMountedProjects(mainSessionID); len(got) != 2 {
		t.Fatalf("pre-existing mounts must be kept: %v", got)
	}

	// A running v1 side chat is refused too.
	s.startSideChat("free chat", "")
	free := s.activeSession()
	if err := s.MountProject(free.ID, vault.ID); err == nil {
		t.Fatalf("expected the vault mount onto a running v1 side chat to be refused")
	}

	// A thread anchored to a vault has no USER.md in its prefix, so the rule
	// does not apply to it.
	s.startSideChat(vault.Title, vault.ID)
	vrec := s.activeSession()
	if vrec.PromptLayout != promptlayer.LayoutP2Vault {
		t.Fatalf("expected a p2v thread, got %+v", *vrec)
	}
	if err := s.MountProject(vrec.ID, other.ID); err != nil {
		t.Fatalf("mounting onto a vault-anchored thread must work: %v", err)
	}

	// Without a personal profile there is nothing to protect.
	if err := os.WriteFile(filepath.Join(e.mem.Root(), "USER.md"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.MountProject(free.ID, vault.ID); err != nil {
		t.Fatalf("with an empty USER.md the mount must be allowed: %v", err)
	}
}

func TestScopeHelpersUseEffectiveScope(t *testing.T) {
	e := newAnchorEnv(t)
	s := e.s
	shared := e.project(t, "nova", "Nova", "research", "shared")
	vault := e.project(t, "vault-deal", "Vault Deal", "matter", "isolated")
	// No stored scope at all: labelled by Kind, but never isolated by it.
	general, err := e.mem.CreateProjectSpace("misc", "Misc", "general", "no explicit scope")
	if err != nil {
		t.Fatal(err)
	}
	deal, err := e.mem.CreateProjectSpace("deal-x", "Deal X", "deal", "no explicit scope")
	if err != nil {
		t.Fatal(err)
	}

	ve := viewsExt(s)
	get := func(id string) memory.ProjectMeta {
		t.Helper()
		p, err := e.mem.GetProject(id)
		if err != nil {
			t.Fatalf("GetProject(%s): %v", id, err)
		}
		return p
	}
	for id, want := range map[string]string{shared.ID: "shared", vault.ID: "isolated", deal.ID: "shared"} {
		if got := ve.projectScope(get(id)); got != want {
			t.Fatalf("projectScope(%s) = %q, want %q", id, got, want)
		}
	}
	if g := get(general.ID); strings.TrimSpace(g.Scope) == "" {
		if got := ve.projectScope(g); got != "isolated" {
			t.Fatalf("a general project without a scope is labelled isolated, got %q", got)
		}
	}
	// The device-local label still wins for a local project.
	ve.projectScopes[shared.ID] = "personal"
	if got := ve.projectScope(get(shared.ID)); got != "personal" {
		t.Fatalf("the console_biz.json label must win, got %q", got)
	}
	delete(ve.projectScopes, shared.ID)

	iso := s.isolatedProjectSet()
	if !iso[vault.ID] || iso[shared.ID] || iso[deal.ID] {
		t.Fatalf("unexpected isolated set: %v", iso)
	}
	if g := get(general.ID); strings.TrimSpace(g.Scope) == "" && iso[general.ID] {
		t.Fatalf("the Kind fallback must not isolate a project: %v", iso)
	}
}

func TestFilesBudgetPreview(t *testing.T) {
	e := newAnchorEnv(t)
	nova := e.project(t, "nova", "Nova", "research", "shared")
	if _, err := e.mem.AddProjectSource(nova.ID, "api-contract.md", []byte("# API\n"+strings.Repeat("field naming rules apply here. ", 40))); err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}
	// Too large for the per-file cap: listed, read on demand.
	if _, err := e.mem.AddProjectSource(nova.ID, "huge-log.md", []byte(strings.Repeat("log line with several words in it\n", 4000))); err != nil {
		t.Fatalf("AddProjectSource huge: %v", err)
	}
	meta, err := e.mem.GetProject(nova.ID)
	if err != nil {
		t.Fatal(err)
	}
	b := computeFilesBudget(meta.Dir, meta)
	if !b.OK {
		t.Fatalf("budget preview failed")
	}
	if !b.InContext["sources/api-contract.md"] || b.InContext["sources/huge-log.md"] {
		t.Fatalf("unexpected in-context set: %v", b.InContext)
	}
	if b.Tokens <= 0 || b.Tokens > project.PrefixTokenBudget || b.OnDemand != 1 {
		t.Fatalf("unexpected budget: %+v", b)
	}
	// Looking at the tab must not cut a prefix revision.
	if rev := project.CurrentPrefixRev(meta.Dir); rev != "" {
		t.Fatalf("the preview stored a prefix revision %q", rev)
	}

	zh, en := filesBudgetText(filesBudget{Tokens: 8240, OnDemand: 3, OK: true})
	if zh != "上下文内资料 8.2K / 24K tokens · 其余 3 个文件按需读取" {
		t.Fatalf("unexpected zh budget line: %q", zh)
	}
	if en != "In context 8.2K / 24K tokens · 3 other files read on demand" {
		t.Fatalf("unexpected en budget line: %q", en)
	}

	sources, _ := e.mem.LoadProjectSources(nova.ID)
	cached := e.s.projectFilesBudget(meta, sources)
	if cached.Tokens != b.Tokens || cached.OnDemand != b.OnDemand || !cached.InContext["sources/api-contract.md"] {
		t.Fatalf("cached budget differs: %+v vs %+v", cached, b)
	}
}
