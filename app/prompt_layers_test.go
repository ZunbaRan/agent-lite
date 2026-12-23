package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/promptlayer"
	"agentlite/internal/shell"
	"agentlite/internal/store"
)

type layerTestEnv struct {
	agentDir, pluginsDir, settingPath string
	dir                               *store.Dir
	mem                               *memory.Store
	reg                               *project.LocalRegistry
}

func newLayerTestEnv(t *testing.T) layerTestEnv {
	t.Helper()
	tmp := t.TempDir()
	dir, err := store.Open(tmp)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	if err := mem.EnsureInitialized(); err != nil {
		t.Fatalf("EnsureInitialized: %v", err)
	}
	return layerTestEnv{
		agentDir:    filepath.Join(tmp, "pi-agent"),
		pluginsDir:  filepath.Join(tmp, "plugins"),
		settingPath: filepath.Join(tmp, "setting.json"),
		dir:         dir,
		mem:         mem,
		reg: project.NewLocalRegistry(mem, project.LocalHooks{
			Me: func() project.Member { return project.Member{Handle: "leo", DisplayName: "Leo"} },
		}),
	}
}

func (e layerTestEnv) writeUserProfile(t *testing.T, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(e.mem.Root(), "USER.md"), []byte(body), 0o600); err != nil {
		t.Fatalf("write USER.md: %v", err)
	}
}

// anchor freezes the project's current prefix revision, as creating a project
// chat does, and returns the session anchor for it.
func (e layerTestEnv) anchor(t *testing.T, projectID, layout, kind string) shell.SessionAnchor {
	t.Helper()
	block, err := e.reg.Local().Prefix(context.Background(), projectID, "")
	if err != nil {
		t.Fatalf("Prefix(%s): %v", projectID, err)
	}
	return shell.SessionAnchor{ProjectID: projectID, Layout: layout, PrefixRev: block.Rev, Kind: kind}
}

func (e layerTestEnv) layers(t *testing.T, a shell.SessionAnchor, profile string) projectPromptLayers {
	t.Helper()
	l, err := buildProjectPromptLayers(a, profile, e.agentDir, e.pluginsDir, e.settingPath, e.dir, e.mem, capability.New(), nil, e.reg)
	if err != nil {
		t.Fatalf("buildProjectPromptLayers: %v", err)
	}
	return l
}

// TestVaultPromptHasNoUserProfile: nothing a p2v session sends to the model
// contains USER.md, neither the system prompt nor the member profile, while a
// v1 session of the same workspace still carries it.
func TestVaultPromptHasNoUserProfile(t *testing.T) {
	e := newLayerTestEnv(t)
	const secret = "SECRET_USER_FACT_7731 prefers aisle seats"
	e.writeUserProfile(t, "# User\n- "+secret+"\n")

	vault, err := e.mem.CreateProjectSpace("vault-deal", "Vault Deal", "matter", "Confidential acquisition")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if err := e.mem.SetProjectScope(vault.ID, "isolated"); err != nil {
		t.Fatalf("SetProjectScope: %v", err)
	}

	v1 := buildSystemPrompt("bot", e.agentDir, e.pluginsDir, e.settingPath, e.dir, e.mem, capability.New(), nil)
	if !strings.Contains(v1, secret) {
		t.Fatalf("sanity: the v1 prompt must carry USER.md")
	}

	a := e.anchor(t, vault.ID, promptlayer.LayoutP2Vault, "side")
	l := e.layers(t, a, "bot")
	profile := l.MemberProfile()
	for name, text := range map[string]string{"system prompt": l.SystemPrompt, "member profile": profile, "project update": l.ProjectUpdate()} {
		if strings.Contains(text, secret) {
			t.Fatalf("vault %s leaks USER.md:\n%s", name, text)
		}
	}
	if strings.Contains(profile, "User profile (USER.md)") || strings.Contains(profile, "Personal additions") {
		t.Fatalf("vault member profile must omit the personal sections:\n%s", profile)
	}
	if !strings.Contains(profile, "you are working with: @leo (Leo) | role in project: owner") || !strings.Contains(profile, "project_dir: "+vault.Dir) {
		t.Fatalf("vault member profile lacks the member/project header:\n%s", profile)
	}
	if !strings.Contains(l.SystemPrompt, `<project_context id="vault-deal">`) || !strings.Contains(l.SystemPrompt, promptlayer.CanonicalMemoryPlaceholder) {
		t.Fatalf("vault system prompt must be canonical L1 + the project block")
	}

	// A project that turned isolated after its thread was created with layout
	// p2 is treated as a vault for the member profile too.
	a.Layout = promptlayer.LayoutP2
	late := e.layers(t, a, "bot")
	if got := late.MemberProfile(); strings.Contains(got, secret) {
		t.Fatalf("member profile of a now-isolated project leaks USER.md:\n%s", got)
	}
}

// TestProjectPromptLayersCanonicalAndFrozen: in p2 the system prompt is
// exactly canonical L1 + "\n\n" + the frozen block, it does not depend on
// USER.md, and USER.md reaches the model through the member profile only.
func TestProjectPromptLayersCanonicalAndFrozen(t *testing.T) {
	e := newLayerTestEnv(t)
	e.writeUserProfile(t, "# User\n- PROFILE_ALPHA\n")
	nova, err := e.mem.CreateProjectSpace("nova", "Nova", "research", "Launch plan")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if err := e.mem.SetProjectScope(nova.ID, "shared"); err != nil {
		t.Fatalf("SetProjectScope: %v", err)
	}
	if _, err := e.mem.AddProjectSource(nova.ID, "api-contract.md", []byte("# API\nFROZEN_SOURCE_FACT v1 fields\n")); err != nil {
		t.Fatalf("AddProjectSource: %v", err)
	}

	for _, profile := range []string{"bot", "workbench"} {
		kind := "side"
		if profile == "workbench" {
			kind = "workbench"
		}
		a := e.anchor(t, nova.ID, promptlayer.LayoutP2, kind)
		a.WorkDir = "/code/nova"
		l := e.layers(t, a, profile)

		l1 := buildSystemPromptLayout(profile, e.agentDir, e.pluginsDir, e.settingPath, e.dir, e.mem, capability.New(), nil, true)
		block, err := e.reg.Local().Prefix(context.Background(), nova.ID, a.PrefixRev)
		if err != nil {
			t.Fatalf("load frozen revision: %v", err)
		}
		if l.SystemPrompt != l1+"\n\n"+block.Text {
			t.Fatalf("%s: system prompt is not canonical L1 + \\n\\n + L2", profile)
		}
		if strings.Contains(l1, "PROFILE_ALPHA") || strings.Contains(l1, "{{") {
			t.Fatalf("%s: canonical L1 carries USER.md or an unfilled placeholder", profile)
		}
		if !strings.Contains(l.SystemPrompt, "FROZEN_SOURCE_FACT") {
			t.Fatalf("%s: the in-context source is missing from the frozen block", profile)
		}
		mp := l.MemberProfile()
		if !strings.Contains(mp, "PROFILE_ALPHA") {
			t.Fatalf("%s: member profile must carry USER.md:\n%s", profile, mp)
		}
		if hasWD := strings.Contains(mp, "workdir: /code/nova"); hasWD != (profile == "workbench") {
			t.Fatalf("%s: workdir line presence = %v", profile, hasWD)
		}

		// USER.md changes: the system prompt of a rebuilt session is identical
		// (same L1, same frozen revision); only the member profile moves.
		e.writeUserProfile(t, "# User\n- PROFILE_BETA\n")
		again := e.layers(t, a, profile)
		if again.SystemPrompt != l.SystemPrompt {
			t.Fatalf("%s: system prompt changed with USER.md", profile)
		}
		if got := l.MemberProfile(); !strings.Contains(got, "PROFILE_BETA") || strings.Contains(got, "PROFILE_ALPHA") {
			t.Fatalf("%s: member profile must follow USER.md:\n%s", profile, got)
		}
		e.writeUserProfile(t, "# User\n- PROFILE_ALPHA\n")

		// Nothing changed in the project since the revision: no update block.
		if upd := l.ProjectUpdate(); upd != "" {
			t.Fatalf("%s: unexpected project update:\n%s", profile, upd)
		}
	}

	// The project changes after the thread froze its revision: the frozen
	// block stays, and the change is reported through [project_update].
	a := e.anchor(t, nova.ID, promptlayer.LayoutP2, "side")
	l := e.layers(t, a, "bot")
	if _, err := e.mem.AddProjectSource(nova.ID, "late.md", []byte("LATE_FACT arrives after the freeze\n")); err != nil {
		t.Fatalf("AddProjectSource late: %v", err)
	}
	future := time.Now().Add(3 * time.Second)
	if err := os.Chtimes(filepath.Join(nova.Dir, "sources", "late.md"), future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	if err := e.mem.AppendProjectNote(nova.ID, "mei", "chat", "field names are final"); err != nil {
		t.Fatalf("AppendProjectNote: %v", err)
	}
	if strings.Contains(e.layers(t, a, "bot").SystemPrompt, "LATE_FACT") {
		t.Fatalf("a later project change must not alter the frozen system prompt")
	}
	upd := l.ProjectUpdate()
	for _, want := range []string{`[project_update id="nova" since_rev="` + a.PrefixRev + `"]`, "sources/late.md", "field names are final", "[/project_update]"} {
		if !strings.Contains(upd, want) {
			t.Fatalf("project update missing %q:\n%s", want, upd)
		}
	}
	if n := len(strings.Split(upd, "\n")); n > promptlayer.ProjectUpdateMaxLines {
		t.Fatalf("project update has %d lines, cap is %d", n, promptlayer.ProjectUpdateMaxLines)
	}

	// A revision that was never stored cannot be honoured.
	bad := a
	bad.PrefixRev = "000000000000"
	if _, err := buildProjectPromptLayers(bad, "bot", e.agentDir, e.pluginsDir, e.settingPath, e.dir, e.mem, capability.New(), nil, e.reg); err == nil {
		t.Fatalf("expected an error for an unknown prefix revision")
	}
}

type fakeDistiller struct {
	in   memory.DistillInput
	plan memory.DistillPlan
}

func (f *fakeDistiller) DistillMemory(_ context.Context, in memory.DistillInput) (memory.DistillPlan, error) {
	f.in = in
	return f.plan, nil
}

// TestProjectCompactionDistillsIntoProject: boundary distillation of a
// project-mode session writes the project and nothing personal.
func TestProjectCompactionDistillsIntoProject(t *testing.T) {
	e := newLayerTestEnv(t)
	const userBody = "# User\n- PRIVATE_PREF\n"
	e.writeUserProfile(t, userBody)
	nova, err := e.mem.CreateProjectSpace("nova", "Nova", "research", "Launch plan")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	inf, err := e.reg.Local().Info(context.Background(), nova.ID)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	oldOverview, _ := project.ReadOverview(nova.Dir)
	dailyBefore, _ := filepath.Glob(filepath.Join(e.mem.Root(), "daily", "*.md"))

	d := &fakeDistiller{plan: memory.DistillPlan{
		Action:         "update_event",
		Note:           "DECISION_42: ship the v2 API on Friday",
		OverviewUpdate: "Goal: ship v2. STATUS_GREEN",
		UserFact:       "USER_FACT_MUST_NOT_LAND",
	}}
	tgt := project.MemoryTarget{Mode: project.MemoryProject, Project: nova.ID, Role: project.RoleOwner}
	runProjectCompactionMemory(e.mem, d, tgt, inf, "side-1", "Nova chat", "long compaction summary")

	if d.in.UserProfile != "" {
		t.Fatalf("the distiller must not be given USER.md in project mode, got %q", d.in.UserProfile)
	}
	if d.in.Transcript != "long compaction summary" || d.in.AllowNewEvent {
		t.Fatalf("unexpected distill input: %+v", d.in)
	}
	notes, _ := os.ReadFile(filepath.Join(nova.Dir, "notes.md"))
	if !strings.Contains(string(notes), "DECISION_42") || !strings.Contains(string(notes), "· agent · distill") {
		t.Fatalf("note not appended to the project with source distill:\n%s", notes)
	}
	newOverview, _ := project.ReadOverview(nova.Dir)
	if !strings.Contains(newOverview, "STATUS_GREEN") {
		t.Fatalf("overview not updated:\n%s", newOverview)
	}
	if first := strings.SplitN(strings.TrimSpace(oldOverview), "\n", 2)[0]; strings.HasPrefix(first, "# ") && !strings.HasPrefix(newOverview, first) {
		t.Fatalf("overview lost its title line %q:\n%s", first, newOverview)
	}
	if got, _ := os.ReadFile(filepath.Join(e.mem.Root(), "USER.md")); string(got) != userBody {
		t.Fatalf("USER.md changed by project distillation:\n%s", got)
	}
	if dailyAfter, _ := filepath.Glob(filepath.Join(e.mem.Root(), "daily", "*.md")); len(dailyAfter) != len(dailyBefore) {
		t.Fatalf("project distillation wrote a personal daily log: %v", dailyAfter)
	}

	// A viewer's thread writes nothing.
	before, _ := os.ReadFile(filepath.Join(nova.Dir, "notes.md"))
	viewer := tgt
	viewer.Role = project.RoleViewer
	runProjectCompactionMemory(e.mem, d, viewer, inf, "side-1", "Nova chat", "another summary")
	if after, _ := os.ReadFile(filepath.Join(nova.Dir, "notes.md")); string(after) != string(before) {
		t.Fatalf("a viewer's compaction must not write the project")
	}
}
