package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/memory"
	"agentlite/internal/shell"
	"agentlite/internal/store"
)

func TestBuildSystemPrompt_DualProfilesAndSlimness(t *testing.T) {
	tmp := t.TempDir()
	agentDir := filepath.Join(tmp, "pi-agent")
	pluginsDir := filepath.Join(tmp, "plugins")
	settingPath := filepath.Join(tmp, "setting.json")
	dir, err := store.Open(tmp)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	mem := memory.Open(filepath.Join(tmp, "workspace"))
	_ = mem.EnsureInitialized()
	_ = os.WriteFile(filepath.Join(mem.Root(), "USER.md"), []byte("# User\nPrefers concise replies.\n"), 0o600)

	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatalf("apps.Open: %v", err)
	}
	reg := capability.New()
	sh, err := shell.New(shell.Options{
		Data:         data,
		Registry:     reg,
		Bus:          bus.New(),
		Dir:          dir,
		SettingsPath: settingPath,
		AgentDir:     agentDir,
		PluginsDir:   pluginsDir,
		Memory:       mem,
		HasKey:       true,
		PiOK:         true,
	})
	if err != nil {
		t.Fatalf("shell.New: %v", err)
	}

	botPrompt := buildSystemPrompt("bot", agentDir, pluginsDir, settingPath, dir, mem, reg, sh)
	wbPrompt := buildSystemPrompt("workbench", agentDir, pluginsDir, settingPath, dir, mem, reg, sh)

	// Workbench profile must be materially slimmer than Bot profile.
	if len(wbPrompt) >= len(botPrompt) {
		t.Fatalf("expected workbench prompt (%d B) to be smaller than bot prompt (%d B)", len(wbPrompt), len(botPrompt))
	}

	// Both profiles must document Artifacts v2 & inline annotations and drop stale tool_search directives.
	for name, p := range map[string]string{"bot": botPrompt, "workbench": wbPrompt} {
		for _, want := range []string{"send_file", "send_media", "user_annotations", "Prefers concise replies."} {
			if !strings.Contains(p, want) {
				t.Fatalf("%s prompt missing %q", name, want)
			}
		}
		for _, stale := range []string{`tool_search("chat_session")`, `tool_search("module_control")`, `tool_search("project_space")`} {
			if strings.Contains(p, stale) {
				t.Fatalf("%s prompt still contains stale %s", name, stale)
			}
		}
	}

	// Workbench prompt must include permission_mode & workbench_context and omit bot-only A2A/mobile-app bloat.
	for _, want := range []string{"permission_mode", "[workbench_context]", "chat_session"} {
		if !strings.Contains(wbPrompt, want) {
			t.Fatalf("workbench prompt missing %q", want)
		}
	}
	for _, excluded := range []string{"[A2A Inbox Wakeup]", "Spatial Card-Chain", "Installed Modules (read-only via module_control):"} {
		if strings.Contains(wbPrompt, excluded) {
			t.Fatalf("workbench prompt should omit bot-only section %q", excluded)
		}
	}

	// Bot prompt must NOT dump full inline module SkillMarkdown (only compact catalog).
	if strings.Contains(botPrompt, "- Declared Actions:") || strings.Contains(botPrompt, "- Skill Guide:") {
		t.Fatalf("bot prompt leaked verbose inline ModuleSkillPromptSnippet instead of compact catalog")
	}
}
