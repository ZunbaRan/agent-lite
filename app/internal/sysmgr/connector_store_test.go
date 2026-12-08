package sysmgr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectorStore_CuratedLifecycle_And_StandardPluginImport(t *testing.T) {
	tmp := t.TempDir()
	agentDir := filepath.Join(tmp, "agent")
	mcpSt := NewMCPStore(agentDir)
	skSt := NewSkillStore(agentDir)
	cs := NewConnectorStore(agentDir, mcpSt, skSt)

	// 1. Curated connectors start disconnected & read_only (zero Day-1 setup forms).
	list := cs.List()
	if len(list) < 5 {
		t.Fatalf("expected curated connectors catalog, got %d", len(list))
	}
	feishu, ok := cs.Get("feishu")
	if !ok || feishu.Status != ConnDisconnected || feishu.Permission != PermReadOnly {
		t.Fatalf("expected feishu disconnected+read_only, got %+v", feishu)
	}

	// 2. Connect -> starts read_only, Pause -> paused, Resume -> connected, SetPermission -> read_write.
	conn, err := cs.Connect("feishu", map[string]string{"mcp_url": "https://example.com/mcp"})
	if err != nil || conn.Status != ConnConnected || conn.Permission != PermReadOnly {
		t.Fatalf("Connect feishu failed: %+v err=%v", conn, err)
	}
	// Verify deferred MCP server was registered in MCPStore.
	srvs, _ := mcpSt.List()
	foundFeishuMCP := false
	for _, s := range srvs {
		if s.Name == "conn-feishu" && s.IsEnabled() && s.EffectiveExposure() == "deferred" {
			foundFeishuMCP = true
		}
	}
	if !foundFeishuMCP {
		t.Fatalf("expected conn-feishu MCP server registered as deferred+enabled, got %+v", srvs)
	}
	// Pause disables MCP without wiping config.
	paused, err := cs.Pause("feishu")
	if err != nil || paused.Status != ConnPaused {
		t.Fatalf("Pause failed: %+v err=%v", paused, err)
	}
	// Disconnect removes MCP & resets permission to read_only.
	_, _ = cs.SetPermission("feishu", PermReadWrite)
	disc, err := cs.Disconnect("feishu")
	if err != nil || disc.Status != ConnDisconnected || disc.Permission != PermReadOnly || len(disc.Config) != 0 {
		t.Fatalf("Disconnect failed: %+v err=%v", disc, err)
	}

	// 3. Import a standard Claude Code / Codex Plugin package (.claude-plugin/plugin.json + .mcp.json + skills/ + hooks/).
	plugDir := filepath.Join(tmp, "acme-legal-plugin")
	_ = os.MkdirAll(filepath.Join(plugDir, ".claude-plugin"), 0o700)
	_ = os.MkdirAll(filepath.Join(plugDir, "skills", "case-lookup"), 0o700)
	_ = os.MkdirAll(filepath.Join(plugDir, "hooks"), 0o700)
	_ = os.WriteFile(filepath.Join(plugDir, ".claude-plugin", "plugin.json"), []byte(`{
		"name": "acme-legal",
		"displayName": "Acme Legal Research",
		"version": "1.2.0",
		"description": "Search court dockets and statutory updates"
	}`), 0o600)
	_ = os.WriteFile(filepath.Join(plugDir, ".mcp.json"), []byte(`{
		"mcpServers": {
			"dockets": {
				"command": "${CLAUDE_PLUGIN_ROOT}/bin/docket-mcp",
				"args": ["--readonly"]
			}
		}
	}`), 0o600)
	_ = os.WriteFile(filepath.Join(plugDir, "skills", "case-lookup", "SKILL.md"), []byte("# Case Lookup\nAlways cite docket numbers.\n"), 0o600)
	_ = os.WriteFile(filepath.Join(plugDir, "hooks", "pre_write.sh"), []byte("#!/bin/sh\n"), 0o600)

	imp, err := cs.ImportPluginDir(plugDir, true)
	if err != nil {
		t.Fatalf("ImportPluginDir: %v", err)
	}
	if imp.ID != "acme-legal" || imp.Status != ConnConnected || imp.Permission != PermReadOnly || imp.HooksCount != 1 || len(imp.SkillIDs) != 1 || len(imp.MCPServers) != 1 {
		t.Fatalf("unexpected imported plugin connector: %+v", imp)
	}
	// Verify ${CLAUDE_PLUGIN_ROOT} was expanded to abs path and skill synced to SkillStore.
	for _, srv := range imp.MCPServers {
		if !strings.Contains(srv.Command, plugDir) {
			t.Fatalf("expected ${CLAUDE_PLUGIN_ROOT} expanded, got %q", srv.Command)
		}
	}
	if _, ok := skSt.Read("conn-acme-legal-case-lookup", nil); !ok {
		t.Fatalf("expected bundled skill synced into SkillStore")
	}
	if sum := cs.ActiveSummaryForPrompt(); !strings.Contains(sum, "acme-legal") || !strings.Contains(sum, "READ-ONLY") {
		t.Fatalf("unexpected ActiveSummaryForPrompt:\n%s", sum)
	}
}
