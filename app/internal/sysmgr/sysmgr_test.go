package sysmgr

import (
	"strings"
	"testing"
)

func TestMCPStoreCRUDAndBuiltInProtection(t *testing.T) {
	dir := t.TempDir()
	st := NewMCPStore(dir)

	list, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) != 1 || list[0].Name != "lite" || !list[0].Builtin {
		t.Fatalf("expected built-in lite server, got %+v", list)
	}

	if err := st.Upsert(MCPServer{Name: "lite", URL: "http://127.0.0.1:9999"}); err == nil {
		t.Fatal("expected reserved lite name error")
	}

	if err := st.Upsert(MCPServer{
		Name:        "github",
		Command:     "npx",
		Args:        []string{"-y", "@modelcontextprotocol/server-github"},
		Exposure:    "codemode",
		Description: "GitHub tools",
	}); err != nil {
		t.Fatalf("Upsert github: %v", err)
	}

	if err := st.SetExposure("github", "direct"); err != nil {
		t.Fatalf("SetExposure: %v", err)
	}
	if err := st.SetEnabled("github", false); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}

	list, err = st.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 servers, got %+v (err=%v)", list, err)
	}
	gh := list[1]
	if gh.Name != "github" || gh.EffectiveExposure() != "direct" || gh.IsEnabled() {
		t.Fatalf("unexpected github server state: %+v", gh)
	}

	if err := st.Delete("github"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	list, _ = st.List()
	if len(list) != 1 {
		t.Fatalf("expected only built-in after delete, got %+v", list)
	}
}

func TestSkillStoreCRUDAndPromptAssembly(t *testing.T) {
	dir := t.TempDir()
	st := NewSkillStore(dir)

	list, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(list) < 2 || !list[0].Builtin {
		t.Fatalf("expected built-in skills, got %+v", list)
	}

	sk, err := st.Save("Weekly Report", "---\nname: Weekly Report\ndescription: Format concise status updates\n---\nAlways use 3 bullets: Done, Next, Risks.")
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if sk.ID != "weekly-report" || sk.Name != "Weekly Report" {
		t.Fatalf("unexpected saved skill: %+v", sk)
	}

	sec := st.UserPromptSection(nil)
	if !strings.Contains(sec, "Weekly Report") || !strings.Contains(sec, "Done, Next, Risks") {
		t.Errorf("prompt section missing skill body:\n%s", sec)
	}
	if strings.Contains(sec, "description:") {
		t.Errorf("frontmatter should be stripped from prompt section:\n%s", sec)
	}

	if disabledSec := st.UserPromptSection(map[string]bool{"weekly-report": true}); disabledSec != "" {
		t.Errorf("disabled skill should not appear in prompt section, got %q", disabledSec)
	}

	if err := st.Delete("weekly-report"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
}
