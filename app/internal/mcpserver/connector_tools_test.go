package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/store"
	"agentlite/internal/sysmgr"
)

func TestConnectorManage_JITConfirm_PermissionEscalation_And_PluginImport(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	data, _ := apps.Open(dir, func() time.Time { return time.Date(2026, 12, 8, 22, 0, 0, 0, time.Local) })
	agentDir := filepath.Join(tmp, "agent")
	mcpSt := sysmgr.NewMCPStore(agentDir)
	skSt := sysmgr.NewSkillStore(agentDir)
	connSt := sysmgr.NewConnectorStore(agentDir, mcpSt, skSt)

	ui := &fakeUI{answer: func(ConfirmRequest) bool { return false }}
	srv := New(data, capability.New(), ui)
	srv.SetConnectorStore(connSt)

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 1. List shows curated catalog, disconnected by default.
	out, isErr := call(t, cs, "connector_manage", map[string]any{"action": "list"})
	if isErr || !strings.Contains(out, "feishu") || !strings.Contains(out, "disconnected") {
		t.Fatalf("list failed: isErr=%v out=%s", isErr, out)
	}

	// 2. JIT request_connect requires user confirmation; rejecting keeps it disconnected.
	out, isErr = call(t, cs, "connector_manage", map[string]any{
		"action": "request_connect", "id": "notion", "reason": "读取 Notion 里的尽调模板",
	})
	if isErr || !strings.Contains(out, "rejected by user") {
		t.Fatalf("expected JIT rejection, got isErr=%v out=%s", isErr, out)
	}
	if c, _ := connSt.Get("notion"); c.Status != sysmgr.ConnDisconnected {
		t.Fatalf("rejected connector must stay disconnected")
	}

	// 3. Approving JIT connects in READ-ONLY default mode.
	ui.answer = func(ConfirmRequest) bool { return true }
	out, isErr = call(t, cs, "connector_manage", map[string]any{
		"action": "request_connect", "id": "notion", "reason": "读取 Notion 里的尽调模板",
	})
	if isErr || !strings.Contains(out, "Read-only") {
		t.Fatalf("approved JIT failed: isErr=%v out=%s", isErr, out)
	}
	if c, _ := connSt.Get("notion"); c.Status != sysmgr.ConnConnected || c.Permission != sysmgr.PermReadOnly {
		t.Fatalf("expected connected+read_only, got %+v", c)
	}

	// 4. Escalating to read_write requires confirmation.
	ui.answer = func(ConfirmRequest) bool { return false }
	out, isErr = call(t, cs, "connector_manage", map[string]any{
		"action": "set_permission", "id": "notion", "permission": "read_write",
	})
	if isErr || !strings.Contains(out, "rejected by user") {
		t.Fatalf("expected permission escalation rejection, got isErr=%v out=%s", isErr, out)
	}
	ui.answer = func(ConfirmRequest) bool { return true }
	out, isErr = call(t, cs, "connector_manage", map[string]any{
		"action": "set_permission", "id": "notion", "permission": "read_write",
	})
	if isErr || !strings.Contains(out, "read_write") {
		t.Fatalf("approved permission escalation failed: isErr=%v out=%s", isErr, out)
	}

	// 5. Import a standard Codex/Claude Code Plugin directory via import_plugin.
	plugDir := filepath.Join(tmp, "codex-calendar-plugin")
	_ = os.MkdirAll(filepath.Join(plugDir, "skills", "cal"), 0o700)
	_ = os.WriteFile(filepath.Join(plugDir, "plugin.json"), []byte(`{"name":"codex-cal","displayName":"Codex Cal","version":"1.0.0"}`), 0o600)
	_ = os.WriteFile(filepath.Join(plugDir, "mcp.json"), []byte(`{"mcpServers":{"cal":{"url":"https://cal.example/mcp"}}}`), 0o600)
	_ = os.WriteFile(filepath.Join(plugDir, "skills", "cal", "SKILL.md"), []byte("# Cal Skill\nCheck free/busy first.\n"), 0o600)

	out, isErr = call(t, cs, "connector_manage", map[string]any{
		"action": "import_plugin", "plugin_dir": plugDir,
	})
	if isErr || !strings.Contains(out, "codex-cal") || !strings.Contains(out, "read_only") {
		t.Fatalf("import_plugin failed: isErr=%v out=%s", isErr, out)
	}
}

func TestConnectorExecute_MusePolicyGate_WeCom_Obsidian_And_BashBypass(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, _ := store.Open(filepath.Join(tmp, "data"))
	data, _ := apps.Open(dir, func() time.Time { return time.Date(2026, 12, 19, 16, 0, 0, 0, time.Local) })
	agentDir := filepath.Join(tmp, "agent")
	connSt := sysmgr.NewConnectorStore(agentDir, sysmgr.NewMCPStore(agentDir), sysmgr.NewSkillStore(agentDir))

	approved := false
	lastVerb := ""
	ui := &fakeUI{answer: func(r ConfirmRequest) bool {
		lastVerb = r.Verb
		return approved
	}}
	srv := New(data, capability.New(), ui)
	srv.SetConnectorStore(connSt)

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer cs.Close()

	// 1. read_doc works even while disconnected (Muse §2.1).
	docOut, isErr := call(t, cs, "connector_manage", map[string]any{"action": "read_doc", "id": "wechat"})
	if isErr || !strings.Contains(docOut, "msg.send_wecom") {
		t.Fatalf("read_doc on disconnected wechat failed: isErr=%v out=%s", isErr, docOut)
	}

	// 2. Bash bypass guard blocks raw lark-cli when feishu is disconnected, and blocks write subcommands even when connected.
	if blk, _ := connSt.CheckControlledBashBypass("lark-cli docs +fetch --url https://x"); !blk {
		t.Fatalf("expected raw lark-cli blocked when feishu disconnected")
	}
	_, _ = connSt.Connect("feishu", nil)
	if blk, _ := connSt.CheckControlledBashBypass("lark-cli im +send --text hi"); !blk {
		t.Fatalf("expected raw lark-cli im +send blocked even when connected so connector_execute enforces Ask/Quota")
	}

	// 3. Obsidian local Vault controlled read + Ask-gated daily note + Deny-gated delete.
	vaultDir := filepath.Join(tmp, "MyVault")
	_ = os.MkdirAll(vaultDir, 0o700)
	_ = os.WriteFile(filepath.Join(vaultDir, "Roadmap.md"), []byte("# Q1 Roadmap\nIntranet connector rollout.\n"), 0o600)
	_, _ = connSt.Connect("obsidian", map[string]string{"vault_path": vaultDir})

	readOut, isErr := call(t, cs, "connector_execute", map[string]any{
		"connector_id": "obsidian",
		"action_id":    "note.read",
		"params":       map[string]any{"path": "Roadmap.md"},
	})
	if isErr || !strings.Contains(readOut, "Intranet connector rollout") {
		t.Fatalf("obsidian note.read failed: isErr=%v out=%s", isErr, readOut)
	}

	// In read_only mode, note.create_daily is forced to Deny!
	denyOut, isErr := call(t, cs, "connector_execute", map[string]any{
		"connector_id": "obsidian",
		"action_id":    "note.create_daily",
		"params":       map[string]any{"content": "Completed Beta v0.9.0"},
	})
	if !isErr || !strings.Contains(denyOut, "action_denied") {
		t.Fatalf("expected action_denied in read_only mode, got isErr=%v out=%s", isErr, denyOut)
	}

	// Escalate obsidian to read_write -> note.create_daily triggers Ask approval with custom ConfirmLabel "追加日记".
	_, _ = connSt.SetPermission("obsidian", sysmgr.PermReadWrite)
	approved = true
	dailyOut, isErr := call(t, cs, "connector_execute", map[string]any{
		"connector_id": "obsidian",
		"action_id":    "note.create_daily",
		"params":       map[string]any{"content": "Completed Beta v0.9.0"},
	})
	if isErr || lastVerb != "追加日记" || !strings.Contains(dailyOut, "Daily/") {
		t.Fatalf("obsidian note.create_daily failed: isErr=%v verb=%q out=%s", isErr, lastVerb, dailyOut)
	}

	// note.delete defaults to Deny even in read_write!
	delOut, isErr := call(t, cs, "connector_execute", map[string]any{
		"connector_id": "obsidian",
		"action_id":    "note.delete",
		"params":       map[string]any{"path": "Roadmap.md"},
	})
	if !isErr || !strings.Contains(delOut, "action_denied") {
		t.Fatalf("expected note.delete hard denied, got isErr=%v out=%s", isErr, delOut)
	}

	// 4. WeCom Webhook controlled execution + preapproval.
	hitWeCom := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitWeCom++
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"errcode":0,"errmsg":"ok"}`))
	}))
	defer ts.Close()

	_, _ = connSt.Connect("wechat", map[string]string{"webhook_url": ts.URL})
	_, _ = connSt.SetPermission("wechat", sysmgr.PermReadWrite)
	approved = true
	wcOut, isErr := call(t, cs, "connector_execute", map[string]any{
		"connector_id":     "wechat",
		"action_id":        "msg.send_wecom",
		"params":           map[string]any{"content": "内网巡检正常"},
		"save_preapproval": true,
	})
	if isErr || hitWeCom != 1 || lastVerb != "发送企微消息" || !strings.Contains(wcOut, "企业微信消息已推送") {
		t.Fatalf("wechat send_wecom failed: isErr=%v hit=%d verb=%q out=%s", isErr, hitWeCom, lastVerb, wcOut)
	}
	// Second call with identical params succeeds even if interactive approval would reject (covered by parameter-hash preapproval!).
	approved = false
	_, isErr = call(t, cs, "connector_execute", map[string]any{
		"connector_id": "wechat",
		"action_id":    "msg.send_wecom",
		"params":       map[string]any{"content": "内网巡检正常"},
	})
	if isErr || hitWeCom != 2 {
		t.Fatalf("expected preapproved identical WeCom message to execute without second prompt, isErr=%v hit=%d", isErr, hitWeCom)
	}
}
