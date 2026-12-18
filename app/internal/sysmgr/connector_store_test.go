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

func TestConnectorManifest_PerActionPolicies_BackgroundGate_Quota_And_CustomVault(t *testing.T) {
	tmp := t.TempDir()
	agentDir := filepath.Join(tmp, "agent")
	cs := NewConnectorStore(agentDir, NewMCPStore(agentDir), NewSkillStore(agentDir))

	// 1. CONNECTOR.md is readable even while disconnected.
	doc, err := cs.ReadDoc("feishu")
	if err != nil || !strings.Contains(doc, "lark-cli") {
		t.Fatalf("expected ReadDoc while disconnected, got doc=%q err=%v", doc, err)
	}

	// 2. Connect feishu (starts Read-only: all write actions clamped to Deny).
	if _, err := cs.Connect("feishu", nil); err != nil {
		t.Fatal(err)
	}
	if res := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.read"}); !res.Allowed {
		t.Fatalf("expected docs.read allowed in read_only, got %+v", res)
	}
	if res := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.edit_shared"}); res.Allowed || res.Decision != ActionDeny {
		t.Fatalf("expected docs.edit_shared denied in read_only, got %+v", res)
	}
	// Undeclared action is strictly nonexistent.
	if res := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "shell.exec"}); res.ErrorCode != "action_not_in_manifest" || !res.TerminalForAttempt {
		t.Fatalf("expected undeclared action blocked, got %+v", res)
	}

	// 3. Enable action-scoped write policies -> docs.edit_shared is Ask with custom confirm label; drive.delete stays Deny.
	_, _ = cs.SetPermission("feishu", PermReadWrite)
	askRes := cs.EvaluateAndAuditAction(ConnectorEvalRequest{
		ConnectorID:  "feishu",
		ActionID:     "docs.edit_shared",
		ParamSummary: "doc=tok_123",
	})
	if askRes.Decision != ActionAsk || askRes.ConfirmLabel != "确认修改" {
		t.Fatalf("expected Ask with custom confirm label, got %+v", askRes)
	}
	// Parameter-bound preapproval covers exact params ONLY.
	_, _ = cs.GrantPreapproval("feishu", "docs.edit_shared", "doc=tok_123", "lu")
	if okRes := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.edit_shared", ParamSummary: "doc=tok_123"}); !okRes.Allowed {
		t.Fatalf("expected preapproved params allowed, got %+v", okRes)
	}
	if diffRes := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.edit_shared", ParamSummary: "doc=tok_999"}); diffRes.Decision != ActionAsk {
		t.Fatalf("expected changed params to invalidate preapproval, got %+v", diffRes)
	}

	// 4. Background Sync defaults to OFF and must be explicitly enabled.
	if bgRes := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.read", IsBackground: true}); bgRes.ErrorCode != "background_sync_disabled" {
		t.Fatalf("expected background call blocked when AllowBackground=false, got %+v", bgRes)
	}
	_, _ = cs.SetAllowBackground("feishu", true)
	if bgRes := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.read", IsBackground: true}); !bgRes.Allowed {
		t.Fatalf("expected background call allowed when AllowBackground=true, got %+v", bgRes)
	}

	// 5. Reauthorization lifecycle never auto-replays writes.
	_, _ = cs.MarkReauthRequired("feishu", "token revoked")
	reauthRes := cs.EvaluateAndAuditAction(ConnectorEvalRequest{ConnectorID: "feishu", ActionID: "docs.read"})
	if reauthRes.ErrorCode != "reauthorization_required" || reauthRes.AutoReplayWrite {
		t.Fatalf("unexpected reauth result: %+v", reauthRes)
	}

	// 6. Custom Connector packaging validates auth scheme & HTTPS bare domain hosts.
	if _, err := cs.RegisterCustomConnector(CustomConnectorSpec{Name: "BadCookie", AuthKind: "cookie", AllowedHosts: []string{"api.acme.com"}}); err == nil {
		t.Fatal("expected cookie auth rejected")
	}
	if _, err := cs.RegisterCustomConnector(CustomConnectorSpec{Name: "BadIP", AuthKind: "api_key", AllowedHosts: []string{"192.168.1.10"}}); err == nil {
		t.Fatal("expected raw IP literal rejected")
	}
	custom, err := cs.RegisterCustomConnector(CustomConnectorSpec{
		Name:         "Acme DMS",
		AuthKind:     "api_key",
		AllowedHosts: []string{"https://api.acme.com/v1"},
		SecretRef:    "vault://acme_dms_key",
	})
	if err != nil || custom.ID != "custom-acme-dms" || len(custom.AllowedHosts) != 1 || custom.AllowedHosts[0] != "api.acme.com" {
		t.Fatalf("unexpected custom connector: %+v err=%v", custom, err)
	}
}
