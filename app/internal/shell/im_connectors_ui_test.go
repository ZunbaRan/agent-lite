package shell

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/imbridge"
	"agentlite/internal/mcpserver"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func mustClick(t *testing.T, ct *ui.Tester, key string) {
	t.Helper()
	if err := ct.Click(key); err != nil {
		t.Fatalf("click %q failed: %v", key, err)
	}
	settle(ct)
}

func waitForUIResult(t *testing.T, ct *ui.Tester, check func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		settle(ct)
		if check() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; texts=%v", desc, ct.Texts())
}

func TestExtensionsIMTelegramAndFeishuFlows(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	// Mock Telegram + Feishu HTTP API servers so clicking "测试连接" exercises real HTTP clients!
	tgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot777:TG_LIVE_TOKEN/getMe" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"ok": true,
				"result": map[string]any{
					"id":         777,
					"is_bot":     true,
					"first_name": "Agent Lite TG",
					"username":   "agentlite_test_bot",
				},
			})
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 401, "description": "Unauthorized"})
	}))
	defer tgSrv.Close()

	fsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/open-apis/auth/v3/tenant_access_token/internal" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":                0,
				"msg":                 "ok",
				"tenant_access_token": "t-feishu-ok",
				"expire":              7200,
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer fsSrv.Close()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)

	// 1. Open Extensions -> IM tab and verify DS-Bot-style platform cards
	e.s.openExtensionsTab("im")
	settle(ct)
	txt := collectText(ct)
	if !strings.Contains(txt, "选择平台") || !strings.Contains(txt, "Telegram") || !strings.Contains(txt, "飞书 / Lark") {
		t.Fatalf("IM tab missing platform cards; got: %s", txt)
	}

	// 2. Click Telegram platform card -> opens focused secondary config page
	mustClick(t, ct, "Telegram")
	if !strings.Contains(collectText(ct), "返回 IM 平台") {
		t.Fatalf("expected Telegram secondary config page with back button")
	}

	st := extUI(e.s)
	// Point Telegram BaseURL at our local httptest server and fill credentials
	e.s.setStr("ext:tg:base", &st.tgBaseURL, tgSrv.URL)
	e.s.setStr("ext:tg:token", &st.tgToken, "777:TG_LIVE_TOKEN")
	e.s.setStr("ext:tg:chats", &st.tgAllowedChats, "1001, 2002")
	e.s.setStr("ext:tg:poll", &st.tgPollInterval, "3")
	settle(ct)

	// Toggle reveal token button
	mustClick(t, ct, "显示")
	if !st.tgShowToken {
		t.Fatalf("expected tgShowToken=true after clicking reveal")
	}

	// Click Test Connection -> verifies real Telegram getMe call returns @agentlite_test_bot
	mustClick(t, ct, "测试连接")
	waitForUIResult(t, ct, func() bool {
		return strings.Contains(st.tgNotice, "@agentlite_test_bot")
	}, "Telegram TestConnection success notice")

	// Enable Telegram switch and click Save
	mustClick(t, ct, "启用 Telegram")
	mustClick(t, ct, "保存")

	saved := e.s.settings.get()
	if !saved.Telegram.Enabled || saved.Telegram.BotToken != "777:TG_LIVE_TOKEN" || len(saved.Telegram.AllowedChatIDs) != 2 || saved.Telegram.PollIntervalSec != 3 {
		t.Fatalf("Telegram settings not persisted properly: %+v", saved.Telegram)
	}

	// Navigate back -> verify "已连接" pill shows up
	mustClick(t, ct, "← 返回 IM 平台")
	if !strings.Contains(collectText(ct), "已连接") {
		t.Fatalf("expected 已连接 status after saving Telegram")
	}

	// 3. Click Feishu / Lark card -> switch to Lark domain, test live tenant_access_token, save
	mustClick(t, ct, "飞书 / Lark")
	mustClick(t, ct, "Lark 国际版 (open.larksuite.com)")
	e.s.setStr("ext:fs:apibase", &st.fsAPIBase, fsSrv.URL)
	e.s.setStr("ext:fs:appid", &st.fsAppID, "cli_lark_app")
	e.s.setStr("ext:fs:secret", &st.fsAppSecret, "sec_lark_secret")
	e.s.setStr("ext:fs:chatid", &st.fsDefaultChatID, "oc_chat_88")
	e.s.setStr("ext:fs:listen", &st.fsListenAddr, "127.0.0.1:0")
	settle(ct)

	mustClick(t, ct, "测试连接")
	waitForUIResult(t, ct, func() bool {
		return strings.Contains(st.fsNotice, "tenant_access_token verified")
	}, "Feishu TestConnection success notice")

	mustClick(t, ct, "启用飞书桥接")
	mustClick(t, ct, "保存")
	defer e.s.stopFeishuBridge()

	saved = e.s.settings.get()
	if !saved.Feishu.Enabled || saved.Feishu.Domain != "lark" || saved.Feishu.AppID != "cli_lark_app" || saved.Feishu.DefaultChatID != "oc_chat_88" {
		t.Fatalf("Feishu settings not persisted properly: %+v", saved.Feishu)
	}
}

func TestExtensionsConnectorsGitHubEmailAndMCPTools(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	// Mock GitHub REST API v3 server
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ghp_ui_test" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/user":
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "login": "octocat", "name": "Octo"})
		case "/users/octocat/repos":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 10, "name": "demo", "full_name": "octocat/demo", "stargazers_count": 9},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)

	// 1. Open Extensions -> Connectors tab and verify prominent "推荐" section with GitHub & 邮箱
	e.s.openExtensionsTab("connectors")
	settle(ct)
	txt := collectText(ct)
	if !strings.Contains(txt, "推荐") || !strings.Contains(txt, "GitHub") || !strings.Contains(txt, "邮箱") {
		t.Fatalf("Connectors tab missing Recommended GitHub/Email cards; got: %s", txt)
	}

	// 2. Configure GitHub via focused secondary page
	mustClick(t, ct, "GitHub")
	st := extUI(e.s)
	if !st.ghReadOnly {
		t.Fatalf("expected GitHub ReadOnly to default to true")
	}
	e.s.setStr("ext:gh:base", &st.ghBaseURL, ghSrv.URL)
	e.s.setStr("ext:gh:token", &st.ghToken, "ghp_ui_test")
	e.s.setStr("ext:gh:owner", &st.ghDefaultOwner, "octocat")
	settle(ct)

	mustClick(t, ct, "测试连接")
	waitForUIResult(t, ct, func() bool {
		return strings.Contains(st.ghNotice, "@octocat")
	}, "GitHub TestConnection success notice")

	mustClick(t, ct, "启用 GitHub")
	mustClick(t, ct, "保存")

	saved := e.s.settings.get()
	if !saved.GitHub.Enabled || saved.GitHub.Token != "ghp_ui_test" || saved.GitHub.DefaultOwner != "octocat" || !saved.GitHub.ReadOnly {
		t.Fatalf("GitHub settings not persisted: %+v", saved.GitHub)
	}

	// 3. Return to Connectors and open 邮箱 secondary config page
	mustClick(t, ct, "← 返回连接器")
	mustClick(t, ct, "邮箱")

	// Test DS-Bot preset pills auto-fill IMAP/SMTP hosts & ports
	mustClick(t, ct, "QQ 邮箱")
	if st.emIMAPHost != "imap.qq.com" || st.emIMAPPort != "993" || st.emSMTPHost != "smtp.qq.com" || st.emSMTPPort != "465" {
		t.Fatalf("QQ preset did not auto-fill properly: imap=%s:%s smtp=%s:%s", st.emIMAPHost, st.emIMAPPort, st.emSMTPHost, st.emSMTPPort)
	}

	mustClick(t, ct, "Outlook")
	if st.emIMAPHost != "outlook.office365.com" || st.emSMTPHost != "smtp.office365.com" || st.emSMTPPort != "587" {
		t.Fatalf("Outlook preset did not auto-fill properly: imap=%s:%s smtp=%s:%s", st.emIMAPHost, st.emIMAPPort, st.emSMTPHost, st.emSMTPPort)
	}

	mustClick(t, ct, "飞书邮箱")
	if st.emIMAPHost != "imap.feishu.cn" || st.emSMTPHost != "smtp.feishu.cn" {
		t.Fatalf("Feishu preset did not auto-fill properly: imap=%s smtp=%s", st.emIMAPHost, st.emSMTPHost)
	}

	// Hook Email TestConnection for UI verification and save
	st.testEmailFn = func(_ context.Context, cfg sysmgr.EmailConnectorConfig) (sysmgr.EmailTestResult, error) {
		return sysmgr.EmailTestResult{
			Email:      cfg.Email,
			Preset:     cfg.Preset,
			IMAPOK:     true,
			SMTPOK:     true,
			InboxCount: 7,
			Detail:     "IMAP + SMTP verified for " + cfg.Email,
		}, nil
	}
	e.s.setStr("ext:em:email", &st.emEmail, "lu@feishu.cn")
	e.s.setStr("ext:em:pass", &st.emPassword, "app-code-123")
	settle(ct)

	mustClick(t, ct, "测试连接")
	waitForUIResult(t, ct, func() bool {
		return strings.Contains(st.emNotice, "lu@feishu.cn")
	}, "Email TestConnection success notice")

	mustClick(t, ct, "启用邮箱")
	mustClick(t, ct, "保存")

	saved = e.s.settings.get()
	if !saved.Email.Enabled || saved.Email.Email != "lu@feishu.cn" || saved.Email.IMAPHost != "imap.feishu.cn" || !saved.Email.ReadOnly {
		t.Fatalf("Email settings not persisted: %+v", saved.Email)
	}

	// 4. Verify MCP github_connector & email_connector tools read persisted setting.json live!
	settingsPath := filepath.Join(e.s.dir.Path(), "setting.json")
	srv := mcpserver.New(e.s.data, e.s.reg, e.s.UI())
	srv.SetConnectorSettingsPath(settingsPath)

	ctx := context.Background()
	ctT, stT := mcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(ctx, stT, nil); err != nil {
		t.Fatalf("mcp connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "ui-test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ctT, nil)
	if err != nil {
		t.Fatalf("mcp client connect: %v", err)
	}
	defer cs.Close()

	// github_connector list_repos works immediately using saved setting.json!
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "github_connector",
		Arguments: map[string]any{"action": "list_repos"},
	})
	if err != nil || res.IsError {
		t.Fatalf("github_connector list_repos failed: err=%v res=%+v", err, res)
	}
	if tc, ok := res.Content[0].(*mcp.TextContent); !ok || !strings.Contains(tc.Text, "octocat/demo") {
		t.Fatalf("unexpected github_connector output: %+v", res.Content)
	}

	// github_connector create_issue is blocked because ReadOnly=true!
	resRO, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "github_connector",
		Arguments: map[string]any{"action": "create_issue", "repo": "demo", "title": "blocked"},
	})
	if err != nil || !resRO.IsError {
		t.Fatalf("expected create_issue to fail in read-only mode, got err=%v res=%+v", err, resRO)
	}

	// email_connector status reflects persisted Email config
	resEm, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name:      "email_connector",
		Arguments: map[string]any{"action": "status"},
	})
	if err != nil || resEm.IsError {
		t.Fatalf("email_connector status failed: err=%v res=%+v", err, resEm)
	}
	if tc, ok := resEm.Content[0].(*mcp.TextContent); !ok || !strings.Contains(tc.Text, "lu@feishu.cn") || !strings.Contains(tc.Text, "read_only") {
		t.Fatalf("unexpected email_connector status: %+v", resEm.Content)
	}

	// 5. Disconnect Email clears persisted credentials cleanly
	mustClick(t, ct, "断开连接")
	if e.s.settings.get().Email.Enabled || e.s.settings.get().Email.Email != "" {
		t.Fatalf("expected Email credentials cleared after disconnect: %+v", e.s.settings.get().Email)
	}

	// Ensure unused import guard doesn't trip
	_ = imbridge.DefaultTelegramBaseURL
}
