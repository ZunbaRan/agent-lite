package shell

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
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

	// 1. The old Extensions → IM entry opens 设置 → 消息渠道 with its platform tabs
	e.s.openExtensionsTab("im")
	settle(ct)
	txt := collectText(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "channels" {
		t.Fatalf("im should open settings/channels, got %s/%s", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	if strings.Contains(txt, "选择平台") || !strings.Contains(txt, "Telegram") || !strings.Contains(txt, "飞书 / Lark") {
		t.Fatalf("消息渠道 should show the platform tabs with no picker step; got: %s", txt)
	}

	// 2. The Telegram tab shows its page in place: no second-level page, no back button
	mustClick(t, ct, "Telegram")
	if got := collectText(ct); !strings.Contains(got, "Telegram 机器人") || strings.Contains(got, "返回 IM 平台") {
		t.Fatalf("expected the Telegram page under the strip, without a back button; got: %s", got)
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

	// Saved, the bridge starts polling. This server answers getMe only, so
	// the page reports the live trouble and the tab carries no green dot:
	// the dot means "connected now", not "configured".
	waitForUIResult(t, ct, func() bool {
		e.s.invalidate()
		settle(ct)
		return strings.Contains(collectText(ct), "连接异常")
	}, "the live connection state on the Telegram page")
	if _, dot := ct.Find("Telegram 已连接"); dot {
		t.Fatal("a channel that cannot poll must not carry the connected dot")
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

// Every platform's page saves what is typed, shows it again when reopened,
// never shows a secret, and forgets everything on disconnect.
func TestEveryChannelPageSavesAndDisconnects(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	dead := httptest.NewServer(http.NotFoundHandler())
	defer dead.Close()
	const secret = "TOPSECRETVALUE"
	for _, c := range []struct {
		platform, card, enable string
		more                   []string // other switches and pills to click
		drafts                 map[string]string
		want                   func(x Settings) bool
		gone                   func(x Settings) bool
	}{
		{
			platform: imbridge.PlatformTelegram, card: "Telegram", enable: "启用 Telegram", more: []string{"流式草稿", "连接时删除已有 Webhook"},
			drafts: map[string]string{"ext:tg:token": secret, "ext:tg:users": "11，12", "ext:tg:chats": "-5", "ext:tg:base": dead.URL},
			want: func(x Settings) bool {
				c := x.Telegram
				return c.Enabled && c.BotToken == secret && slices.Equal(c.AllowedUserIDs, []string{"11", "12"}) && slices.Equal(c.AllowedChatIDs, []string{"-5"}) &&
					c.StreamingDrafts != nil && !*c.StreamingDrafts && c.DeleteWebhook
			},
			gone: func(x Settings) bool { return !x.Telegram.Enabled && x.Telegram.BotToken == "" },
		},
		{
			platform: imbridge.PlatformFeishu, card: "飞书 / Lark", enable: "启用飞书桥接", more: []string{"事件回调 Webhook", "流式卡片"},
			drafts: map[string]string{"ext:fs:appid": "cli_1", "ext:fs:secret": secret, "ext:fs:openids": "ou_1", "ext:fs:vtok": "vt", "ext:fs:listen": "127.0.0.1:0", "ext:fs:apibase": dead.URL},
			want: func(x Settings) bool {
				c := x.Feishu
				return c.Enabled && c.AppSecret == secret && c.TransportMode == "webhook" && slices.Equal(c.AllowedOpenIDs, []string{"ou_1"}) &&
					c.StreamingCards != nil && !*c.StreamingCards
			},
			gone: func(x Settings) bool { return !x.Feishu.Enabled && x.Feishu.AppSecret == "" },
		},
		{
			platform: imbridge.PlatformDingTalk, card: "钉钉", enable: "启用钉钉",
			drafts: map[string]string{"ext:dt:clientid": "ding1", "ext:dt:secret": secret, "ext:dt:users": "staff1", "ext:dt:chats": "cid1"},
			want: func(x Settings) bool {
				c := x.DingTalk
				return c.Enabled && c.ClientID == "ding1" && c.ClientSecret == secret && slices.Equal(c.AllowedUserIDs, []string{"staff1"}) && slices.Equal(c.AllowedChatIDs, []string{"cid1"})
			},
			gone: func(x Settings) bool { return !x.DingTalk.Enabled && x.DingTalk.ClientSecret == "" },
		},
		{
			platform: imbridge.PlatformDiscord, card: "Discord", enable: "启用 Discord",
			drafts: map[string]string{"ext:dc:token": secret, "ext:dc:users": "1", "ext:dc:guilds": "2", "ext:dc:channels": "3"},
			want: func(x Settings) bool {
				c := x.Discord
				return c.Enabled && c.BotToken == secret && slices.Equal(c.AllowedUserIDs, []string{"1"}) && slices.Equal(c.AllowedGuildIDs, []string{"2"}) && slices.Equal(c.AllowedChannelIDs, []string{"3"})
			},
			gone: func(x Settings) bool { return !x.Discord.Enabled && x.Discord.BotToken == "" },
		},
		{
			platform: imbridge.PlatformEmail, card: "邮件", enable: "启用邮件渠道", more: []string{"QQ 邮箱", "自动回复"},
			drafts: map[string]string{"ext:ml:email": "me@example.com", "ext:ml:pass": secret, "ext:ml:senders": "boss@example.com"},
			want: func(x Settings) bool {
				c := x.EmailChannel
				return c.Email == "me@example.com" && c.Password == secret && c.IMAPHost == "imap.qq.com" && c.IMAPPort == 993 && c.SMTPPort == 465 &&
					c.AutoReply && slices.Equal(c.AllowedSenders, []string{"boss@example.com"}) && x.Email.Password == ""
			},
			gone: func(x Settings) bool { return !x.EmailChannel.Enabled && x.EmailChannel.Password == "" },
		},
	} {
		t.Run(c.platform, func(t *testing.T) {
			e, _ := newConsoleViewsTestEnv(t)
			defer e.s.closeChannels()
			// Where the page has no field for a server, the settings name one
			// that answers nothing; saving must keep it.
			e.s.settings.update(func(x *Settings) {
				x.DingTalk.APIBase = dead.URL
				x.Discord.APIBase, x.Discord.GatewayURL = dead.URL, "ws"+strings.TrimPrefix(dead.URL, "http")
			})
			ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2400)
			e.s.openExtensionsTab("im")
			settle(ct)
			mustClick(t, ct, c.card)
			if c.platform != imbridge.PlatformEmail { // its test server cannot be named here, so it stays off
				mustClick(t, ct, c.enable)
				mustClick(t, ct, "保存")
				if x := e.s.settings.get(); c.want(x) || channelConnected(x, c.platform) {
					t.Fatal("saved as on without credentials")
				}
			}
			for _, l := range c.more {
				mustClick(t, ct, l)
			}
			st := extUI(e.s)
			for key, v := range c.drafts {
				e.s.setStr(key, st.channelForm(c.platform).field(key).ptr, v)
			}
			settle(ct)

			st.testChannelFn = func(_ context.Context, platform string, x Settings) (string, error) {
				if platform != c.platform {
					t.Errorf("tested %s", platform)
				}
				return "reached", nil
			}
			mustClick(t, ct, "测试连接")
			waitForUIResult(t, ct, func() bool { return strings.Contains(collectText(ct), "reached") }, "the test result")

			mustClick(t, ct, "保存")
			x := e.s.settings.get()
			if !c.want(x) || x.DingTalk.APIBase != dead.URL || x.Discord.APIBase != dead.URL {
				t.Fatalf("not saved: %+v", channelsConfigOf(x))
			}
			// Leave for another platform's tab and come back.
			other := "钉钉"
			if c.card == other {
				other = "Discord"
			}
			mustClick(t, ct, other)
			if strings.Contains(collectText(ct), c.enable) {
				t.Fatalf("%s is still on screen under the %s tab", c.card, other)
			}
			mustClick(t, ct, c.card)
			for key, v := range c.drafts {
				if got := *st.channelForm(c.platform).field(key).ptr; got != strings.ReplaceAll(v, "，", ", ") {
					t.Fatalf("%s reopened as %q", key, got)
				}
			}
			if strings.Contains(collectText(ct), secret) {
				t.Fatal("a secret is on screen")
			}
			mustClick(t, ct, "断开连接")
			if x = e.s.settings.get(); !c.gone(x) {
				t.Fatalf("not forgotten: %+v", channelsConfigOf(x))
			}
			if _, on := e.s.channelStatus(c.platform); on {
				t.Fatal("still running")
			}
		})
	}
}

func TestEmailChannelNeedsAllowedSenders(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	defer e.s.closeChannels()
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2400)
	e.s.openExtensionsTab("im")
	settle(ct)
	mustClick(t, ct, "邮件")
	st := extUI(e.s)
	e.s.setStr("ext:ml:email", &st.mlEmail, "me@example.com")
	e.s.setStr("ext:ml:pass", &st.mlPassword, "x")
	mustClick(t, ct, "Gmail")
	mustClick(t, ct, "启用邮件渠道")
	mustClick(t, ct, "保存")
	if e.s.settings.get().EmailChannel.Enabled || st.mlError == "" {
		t.Fatalf("turned on for everybody: %+v", e.s.settings.get().EmailChannel)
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

	// 1. The old Extensions → Connectors entry opens 设置 → 连接器, which lists GitHub & 邮箱工具
	e.s.openExtensionsTab("connectors")
	ct.Resize(consoleDefaultW, 3200)
	settle(ct)
	txt := collectText(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "connectors" {
		t.Fatalf("connectors should open settings/connectors, got %s/%s", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	if !strings.Contains(txt, "GitHub") || !strings.Contains(txt, "邮箱工具") {
		t.Fatalf("连接器 missing the GitHub / 邮箱工具 rows; got: %s", txt)
	}

	// 2. Configure GitHub in place: its row opens the credentials form
	mustClick(t, ct, "GitHub / GitHub Enterprise")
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

	// Saved and on: the row sits under 已连接 now.
	if _, ok := ct.Find("已连接"); !ok {
		t.Fatalf("a saved GitHub connector should be listed under 已连接; got: %s", collectText(ct))
	}

	// 3. Open the 邮箱工具 row; it replaces the open GitHub form, and points
	// at 消息渠道 for the email chat channel
	mustClick(t, ct, "邮箱工具")
	if got := collectText(ct); !strings.Contains(got, "邮件对话渠道请前往 消息渠道") || strings.Contains(got, "启用 GitHub") {
		t.Fatalf("expected the 邮箱工具 form alone, with its cross-link; got: %s", got)
	}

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
