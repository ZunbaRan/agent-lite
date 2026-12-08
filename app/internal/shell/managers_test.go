package shell

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/sysmgr"
)

func TestMCPManagerCardAddAndToggle(t *testing.T) {
	e := newEnv(t)
	f := e.s.openFragment("builtin:mcp", nil, "test")
	tt := ui.NewTester(f.view, 360, 560)
	settle(tt)

	if !tt.HasText("lite") || !tt.HasText("Built-in") {
		t.Fatalf("expected built-in lite server; texts=%q", tt.Texts())
	}

	if err := tt.Click("+ Add"); err != nil {
		t.Fatalf("click + Add: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Server name"); err != nil {
		t.Fatalf("focus Server name: %v", err)
	}
	tt.Type("github")
	if err := tt.Click("URL or command"); err != nil {
		t.Fatalf("focus URL or command: %v", err)
	}
	tt.Type("https://mcp.example.com/github")
	tt.Frame()

	if err := tt.Click("Save server"); err != nil {
		t.Fatalf("click Save server: %v", err)
	}
	tt.Frame()

	servers, err := e.s.mcpStore.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(servers) != 2 || servers[1].Name != "github" || servers[1].URL != "https://mcp.example.com/github" {
		t.Fatalf("expected saved github server, got %+v", servers)
	}
	if !tt.HasText("github") {
		t.Errorf("saved server not shown in UI; texts=%q", tt.Texts())
	}
}

func TestSkillsManagerCardCreateAndView(t *testing.T) {
	e := newEnv(t)
	f := e.s.openFragment("builtin:skills", nil, "test")
	tt := ui.NewTester(f.view, 360, 560)
	settle(tt)

	if !tt.HasText("视觉与卡片设计规范") && !tt.HasText("Agent Lite Design") {
		t.Fatalf("expected built-in skill; texts=%q", tt.Texts())
	}

	if err := tt.Click("+ 新建"); err != nil {
		t.Fatalf("click + 新建: %v", err)
	}
	tt.Frame()

	// Spatial Card-Chain: clicking "+ 新建" opens Card 3 (independent detail sidecar)
	// without replacing the Skills list card in-place.
	if kind, itemID, _ := e.s.SidecarOpen(); kind != "skill" || itemID != "new" {
		t.Fatalf("expected skill sidecar to open for new skill, got kind=%q itemID=%q", kind, itemID)
	}
	st := ui.NewTester(e.s.sidecarView, sidecarW, sidecarH)
	settle(st)
	if err := st.Click("Skill name"); err != nil {
		t.Fatalf("focus Skill name in sidecar: %v", err)
	}
	st.Type("standup-notes")
	if err := st.Click("Skill instructions"); err != nil {
		t.Fatalf("focus Skill instructions in sidecar: %v", err)
	}
	st.Type("Summarize yesterday, today, and blockers.")
	st.Frame()

	if err := st.Click("Save skill"); err != nil {
		t.Fatalf("click Save skill in sidecar: %v", err)
	}
	st.Frame()

	skills, err := e.s.skStore.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var found *sysmgr.Skill
	for i := range skills {
		if skills[i].ID == "standup-notes" {
			found = &skills[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("expected standup-notes skill saved, got %+v", skills)
	}
}

func TestAppsManagerCardOpensTargetApp(t *testing.T) {
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Language = LangEN })
	f := e.s.openFragment("builtin:apps", nil, "test")
	tt := ui.NewTester(f.view, 360, 620)
	settle(tt)

	if !tt.HasText("Todos") || !tt.HasText("Today") {
		t.Fatalf("expected built-in apps listed; texts=%q", tt.Texts())
	}
	if err := tt.Click("System"); err != nil {
		t.Fatalf("click System tab: %v", err)
	}
	tt.Frame()
	if !tt.HasText("MCP Servers") || !tt.HasText("Skills") {
		t.Fatalf("expected system manager cards under System tab; texts=%q", tt.Texts())
	}
	if err := tt.Click("Open"); err != nil {
		t.Fatalf("click Open: %v", err)
	}
	tt.Frame()
	// Manual click opens Card 1 (Splash Landing Page); clicking its CTA spawns Card 2 (builtin:mcp).
	sp := e.s.frags.byID("splash:mcp-manager")
	if sp == nil {
		t.Fatalf("expected MCP Servers splash card (Card 1) to open from Apps Manager")
	}
	spt := ui.NewTester(sp.view, 376, 536)
	settle(spt)
	if err := spt.Click("Open MCP Servers"); err != nil {
		t.Fatalf("click splash CTA: %v (texts=%q)", err, spt.Texts())
	}
	spt.Frame()
	if e.s.frags.byID("builtin:mcp") == nil {
		t.Fatalf("expected MCP Servers functional card (Card 2) to open from Splash CTA")
	}
}

func TestExternalPluginAutoDiscoveredAndOpenedInShell(t *testing.T) {
	e := newEnv(t)
	e.s.settings.update(func(x *Settings) { x.Language = LangEN })
	pdir := filepath.Join(e.s.plugins.Dir(), "habits")
	if err := os.MkdirAll(pdir, 0o700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"id":"habits","name":"Habit Tracker","description":"Track daily habits","kind":"l2","tone":"mint","primary_view":"habits:main","collections":["habits"]}`
	if err := os.WriteFile(filepath.Join(pdir, "manifest.json"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "skill.md"), []byte("Check off daily streaks."), 0o600); err != nil {
		t.Fatal(err)
	}

	// Rescan via Apps Manager -> Custom tab shows the newly dropped plugin -> Open renders its card via pkg/kit.
	af := e.s.openFragment("builtin:apps", nil, "test")
	at := ui.NewTester(af.view, 360, 620)
	settle(at)
	if err := at.Click("Refresh"); err != nil {
		t.Fatalf("click Refresh: %v", err)
	}
	at.Frame()
	if err := at.Click("Custom"); err != nil {
		t.Fatalf("click Custom tab: %v", err)
	}
	at.Frame()
	if !at.HasText("Habit Tracker") {
		t.Fatalf("expected Habit Tracker under Custom tab; texts=%q", at.Texts())
	}
	if err := at.Click("Open"); err != nil {
		t.Fatalf("click Open on custom plugin: %v", err)
	}
	at.Frame()
	// Manual click on a custom plugin opens Card 1 (splash:habits); clicking CTA spawns Card 2 (habits:main).
	sp := e.s.frags.byID("splash:habits")
	if sp == nil {
		t.Fatalf("expected splash:habits (Card 1) to open on manual click")
	}
	spt := ui.NewTester(sp.view, 376, 536)
	settle(spt)
	if err := spt.Click("Open Habit Tracker"); err != nil {
		t.Fatalf("click custom splash CTA: %v (texts=%q)", err, spt.Texts())
	}
	spt.Frame()

	pf := e.s.frags.byID("habits:main")
	if pf == nil {
		t.Fatalf("expected habits:main fragment to open")
	}
	pt := ui.NewTester(pf.view, 350, 460)
	settle(pt)
	for _, want := range []string{"Habit Tracker", "L2", "Check off daily streaks."} {
		if !pt.HasText(want) {
			t.Errorf("external plugin card missing %q; texts=%q", want, pt.Texts())
		}
	}
}
