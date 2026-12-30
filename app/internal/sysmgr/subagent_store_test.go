package sysmgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubagentStoreBuiltinsOverrideRestoreAndCustomCRUD(t *testing.T) {
	dir := t.TempDir()
	st := NewSubagentStore(dir)

	// 1. Default 6 built-in subagents match pi-go BuiltinAgents() with real prompts
	list, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	wantBuiltins := []string{"scout", "reviewer", "oracle", "planner", "worker", "delegate"}
	if len(list) != len(wantBuiltins) {
		t.Fatalf("expected %d built-in profiles, got %d", len(wantBuiltins), len(list))
	}
	for i, name := range wantBuiltins {
		if list[i].Name != name || !list[i].Builtin || list[i].Overridden || !list[i].IsEnabled() {
			t.Fatalf("unexpected builtin[%d]: %+v", i, list[i])
		}
		if strings.TrimSpace(list[i].SystemPrompt) == "" {
			t.Fatalf("builtin %q should expose its real system prompt", name)
		}
	}
	oracle, ok := st.Get("oracle")
	if !ok || oracle.EffectiveContext() != SubagentContextFork || !oracle.IsReadOnly() {
		t.Fatalf("expected oracle fork + read-only, got %+v", oracle)
	}
	worker, ok := st.Get("worker")
	if !ok || worker.IsReadOnly() {
		t.Fatalf("expected worker to be read-write, got %+v", worker)
	}
	delegate, ok := st.Get("delegate")
	if !ok || !delegate.InheritTools || delegate.EffectivePromptMode() != SubagentPromptAppend {
		t.Fatalf("expected delegate inheritTools + append mode, got %+v", delegate)
	}

	// 2. Override built-in "scout" (fork context, disabled=true, custom prompt)
	scout := list[0]
	scout.Description = "Custom forked recon scout"
	scout.Context = SubagentContextFork
	scout.Tools = []string{"read", "grep", "find", "ls"}
	scout.Model = "deepseek-v4-pro"
	scout.Thinking = "medium"
	scout.Disabled = true
	scout.SystemPrompt = "Focus on Go packages and return exact line numbers."

	savedScout, err := st.Save(scout)
	if err != nil {
		t.Fatalf("Save builtin override: %v", err)
	}
	if !savedScout.Builtin || !savedScout.Overridden || savedScout.Source != "override" {
		t.Fatalf("expected overridden builtin metadata, got %+v", savedScout)
	}
	scoutFile := filepath.Join(dir, "agents", "scout.md")
	rawBytes, err := os.ReadFile(scoutFile)
	if err != nil {
		t.Fatalf("read scout.md: %v", err)
	}
	rawMD := string(rawBytes)
	for _, snippet := range []string{
		`name: "scout"`,
		`description: "Custom forked recon scout"`,
		`tools: read, grep, find, ls`,
		`model: "deepseek-v4-pro"`,
		`thinking: medium`,
		`context: fork`,
		`disabled: true`,
		`Focus on Go packages and return exact line numbers.`,
	} {
		if !strings.Contains(rawMD, snippet) {
			t.Fatalf("scout.md missing %q:\n%s", snippet, rawMD)
		}
	}

	reloadedScout, ok := st.Get("scout")
	if !ok || !reloadedScout.Overridden || !reloadedScout.Disabled || reloadedScout.EffectiveContext() != SubagentContextFork {
		t.Fatalf("unexpected reloaded overridden scout: %+v", reloadedScout)
	}
	if err := st.Delete("scout"); err == nil {
		t.Fatalf("expected Delete on built-in subagent to fail")
	}

	// 3. Restore built-in "scout" to default -> deletes override file
	restored, err := st.RestoreDefault("scout")
	if err != nil {
		t.Fatalf("RestoreDefault(scout): %v", err)
	}
	if restored.Overridden || restored.Disabled || restored.EffectiveContext() != SubagentContextFresh {
		t.Fatalf("expected restored default scout, got %+v", restored)
	}
	if _, err := os.Stat(scoutFile); !os.IsNotExist(err) {
		t.Fatalf("expected scout.md override file to be removed, stat err=%v", err)
	}

	// 4. Create & delete custom user subagent
	custom, err := st.Save(SubagentProfile{
		Name:                  "Security Auditor",
		Description:           "Audits auth boundaries, secrets, and SSRF risks",
		Tools:                 []string{"read", "grep", "find", "ls"},
		Context:               SubagentContextFork,
		Thinking:              "high",
		InheritProjectContext: true,
		MaxTurns:              14,
		SystemPrompt:          "You are a security auditor. Never modify files.",
	})
	if err != nil {
		t.Fatalf("Save custom subagent: %v", err)
	}
	if custom.Name != "security-auditor" || custom.Builtin || custom.Source != "user" {
		t.Fatalf("unexpected custom subagent: %+v", custom)
	}
	list, err = st.List()
	if err != nil || len(list) != 7 {
		t.Fatalf("expected 7 profiles (6 built-ins + 1 custom), got %d (err=%v)", len(list), err)
	}
	if err := st.Delete("security-auditor"); err != nil {
		t.Fatalf("Delete custom subagent: %v", err)
	}
	list, _ = st.List()
	if len(list) != 6 {
		t.Fatalf("expected 6 profiles after deleting custom subagent, got %d", len(list))
	}
}

func TestSubagentStoreCoreRoleOverridesRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st := NewSubagentStore(dir)

	roles, err := st.ListCoreRoles()
	if err != nil || len(roles) != 4 {
		t.Fatalf("ListCoreRoles: len=%d err=%v", len(roles), err)
	}

	updated, err := st.SaveCoreRole("bg-worker", CoreRoleOverride{
		Description:  "后台深度报告专员",
		Context:      SubagentContextFork,
		Model:        "deepseek-v4-pro",
		Thinking:     "high",
		SystemPrompt: "Always attach a concise verification checklist.",
	})
	if err != nil {
		t.Fatalf("SaveCoreRole: %v", err)
	}
	if !updated.Overridden || updated.Model != "deepseek-v4-pro" || updated.Context != SubagentContextFork {
		t.Fatalf("unexpected updated core role: %+v", updated)
	}
	if _, err := os.Stat(st.RoleOverridesPath()); err != nil {
		t.Fatalf("expected role_overrides.json on disk: %v", err)
	}

	restored, err := st.RestoreCoreRoleDefault("bg-worker")
	if err != nil {
		t.Fatalf("RestoreCoreRoleDefault: %v", err)
	}
	if restored.Overridden || restored.Model != "" {
		t.Fatalf("expected restored core role default, got %+v", restored)
	}
	if _, err := os.Stat(st.RoleOverridesPath()); !os.IsNotExist(err) {
		t.Fatalf("expected empty role_overrides.json to be cleaned up, err=%v", err)
	}
}
