package shell

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/imbridge"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

func TestRound2ConsoleHubHooksAndAutomationsRouting(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1400)
	settle(ct)

	// Open "更多模块" hub dropdown
	if err := ct.Click("更多模块"); err != nil {
		t.Fatalf("click 更多模块: %v", err)
	}
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(txt, "任务") {
		t.Fatalf("expected hub popover to include 任务, got: %s", txt)
	}
	if _, ok := ct.Find("扩展"); ok {
		t.Fatalf("the retired 扩展 view is still in the hub popover: %s", txt)
	}

	// Switch to 任务 (Tasks: 一次性任务 / 周期任务)
	if err := ct.Click("任务"); err != nil {
		t.Fatalf("click 任务: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewAutomations {
		t.Fatalf("expected view %q, got %q", cViewAutomations, e.s.console.view)
	}
	taskTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(taskTxt, "一次性任务") || !strings.Contains(taskTxt, "周期任务") {
		t.Fatalf("tasks view did not render one-shot/recurring tabs: %s", taskTxt)
	}

	// Whatever still asks for the retired Extensions view gets Settings, and
	// Hooks is one of its pages under 更多.
	e.s.consoleSwitchView(cViewExtensions)
	settle(ct)
	if e.s.console.view != cViewSettings {
		t.Fatalf("expected view %q, got %q", cViewSettings, e.s.console.view)
	}
	if err := ct.Click("Hooks"); err != nil {
		t.Fatalf("click Hooks in the Settings nav: %v", err)
	}
	settle(ct)
	if got := viewsExt(e.s).settingsTab; got != "hooks" {
		t.Fatalf("expected settings/hooks, got %q", got)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "已配置 Hooks") {
		t.Fatalf("hooks page did not render inside Settings: %s", strings.Join(ct.Texts(), " | "))
	}
}

func TestRound2SettingsChannelsLaunchdA2ATokenAndDreams(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	defer e.s.stopFeishuBridge()

	// Seed USER.md with duplicate lines so Memory Dreams finds a real dedup proposal
	memDir := t.TempDir()
	e.s.mem = memory.Open(memDir)
	origUserMD := "# User\n- 偏好中文回复\n- 偏好中文回复\n- 关注 Agent Lite 桌面端\n"
	if err := os.WriteFile(filepath.Join(memDir, "USER.md"), []byte(origUserMD), 0o600); err != nil {
		t.Fatalf("write USER.md: %v", err)
	}

	// Redirect launchd plist dir to a temp directory so test never touches ~/Library/LaunchAgents
	cd := chDreamsExt(e.s)
	cd.launchdPlistDir = t.TempDir()

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1400)
	settle(ct)

	// Navigate to Settings -> 消息渠道
	e.s.consoleSwitchView(cViewSettings)
	settle(ct)
	if err := ct.Click("消息渠道"); err != nil {
		t.Fatalf("click 消息渠道: %v", err)
	}
	settle(ct)

	// 消息渠道 is the six chat platforms and nothing else: the daemon, the
	// A2A token and Memory Dreams each moved to the page they belong to.
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Telegram", "飞书 / Lark", "微信", "钉钉", "Discord", "邮件"} {
		if _, ok := ct.Find(want); !ok {
			t.Fatalf("消息渠道 is missing the %q tab: %s", want, txt)
		}
	}
	for _, gone := range []string{"飞书 Bot 渠道桥接", "macOS 后台常驻守护", "局域网 A2A 配对密钥", "长期记忆去重与整理"} {
		if strings.Contains(txt, gone) {
			t.Fatalf("%q must not be on 消息渠道 any more: %s", gone, txt)
		}
	}

	// 1. A2A Pairing Token lives on 团队与设备 (under 更多): click 随机生成, verify persisted + synced to A2A node
	_ = e.s.A2ANode()
	if err := ct.Click("更多"); err != nil {
		t.Fatalf("open 更多: %v", err)
	}
	settle(ct)
	if err := ct.Click("团队与设备"); err != nil {
		t.Fatalf("open 团队与设备: %v", err)
	}
	settle(ct)
	if teamTxt := strings.Join(ct.Texts(), " | "); !strings.Contains(teamTxt, "局域网 A2A 配对密钥") || !strings.Contains(teamTxt, "对外名称") {
		t.Fatalf("团队与设备 should hold the pairing token beside the A2A identity: %s", teamTxt)
	}
	if err := ct.Click("随机生成"); err != nil {
		// 团队与设备 now includes Team Server & LAN cards above A2A; enlarge viewport height in headless test so 随机生成 is in view.
		ct.Resize(1280, 2400)
		settle(ct)
		if err2 := ct.Click("随机生成"); err2 != nil {
			t.Fatalf("click 随机生成: %v", err2)
		}
	}
	settle(ct)
	tok := e.s.Settings().A2APairingToken
	if !strings.HasPrefix(tok, "agl-") {
		t.Fatalf("expected generated pairing token with agl- prefix, got %q", tok)
	}
	if got := e.s.A2ANode().PairingToken(); got != tok {
		t.Fatalf("A2A node pairing token mismatch: got %q want %q", got, tok)
	}

	// 2. Feishu Bridge: start on ephemeral localhost port & verify inbound routing to Inbox & My Attention
	if err := e.s.applyFeishuConfig(imbridge.FeishuConfig{
		Enabled:    true,
		ListenAddr: "127.0.0.1:0",
	}, true); err != nil {
		t.Fatalf("applyFeishuConfig: %v", err)
	}
	st := e.s.feishuBridgeStatus()
	if !st.Running || st.ListenAddr == "" {
		t.Fatalf("expected Feishu bridge running, got %+v", st)
	}
	payload := map[string]any{
		"schema": "2.0",
		"header": map[string]any{
			"event_id":   "ev-r2-1",
			"event_type": "im.message.receive_v1",
		},
		"event": map[string]any{
			"sender": map[string]any{
				"sender_id": map[string]any{"open_id": "ou_test_user"},
			},
			"message": map[string]any{
				"message_id":   "om_r2_1",
				"chat_id":      "oc_chat_1",
				"chat_type":    "p2p",
				"message_type": "text",
				"content":      `{"text":"请帮我整理本周发布清单"}`,
			},
		},
	}
	body, _ := json.Marshal(payload)
	resp, err := http.Post("http://"+st.ListenAddr+"/feishu/events", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post feishu inbound event: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from feishu bridge, got %d", resp.StatusCode)
	}
	// Wait briefly for async onMsg goroutine to persist to Inbox
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(e.s.data.Inbox.List("", "")) > 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	inboxItems := e.s.data.Inbox.List("", "")
	if len(inboxItems) == 0 || !strings.Contains(inboxItems[0].Body, "发布清单") {
		t.Fatalf("expected Feishu inbound message in Inbox, got %+v", inboxItems)
	}
	if e.s.attentionCount() == 0 {
		t.Fatalf("expected Feishu inbound message surfaced in My Attention")
	}

	// 3. Safe Memory Dreams lives on 记忆: click 生成整理提案（不改原文件）, verify async proposal completes & live USER.md untouched, then Apply with backup
	settle(ct)
	if err := ct.Click("记忆"); err != nil {
		t.Fatalf("open 记忆: %v", err)
	}
	settle(ct)
	if e.s.pendingDreamCount() != 0 {
		t.Fatalf("no proposal yet, but the nav counts %d", e.s.pendingDreamCount())
	}
	if err := ct.Click("生成整理提案（不改原文件）"); err != nil {
		t.Fatalf("click 生成整理提案: %v", err)
	}
	dreamDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(dreamDeadline) {
		settle(ct)
		if strings.Contains(strings.Join(ct.Texts(), " | "), "审阅并应用（自动备份）") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	rawBefore, _ := os.ReadFile(filepath.Join(memDir, "USER.md"))
	if string(rawBefore) != origUserMD {
		t.Fatalf("USER.md was mutated before approval!")
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "审阅并应用（自动备份）") {
		t.Fatalf("expected pending dream proposal actions in UI")
	}
	if e.s.pendingDreamCount() == 0 {
		t.Fatal("a proposal waiting for review should count on the 记忆 nav row")
	}
	if err := ct.Click("审阅并应用（自动备份）"); err != nil {
		t.Fatalf("click 审阅并应用: %v", err)
	}
	settle(ct)
	rawAfter, _ := os.ReadFile(filepath.Join(memDir, "USER.md"))
	if strings.Count(string(rawAfter), "偏好中文回复") != 1 {
		t.Fatalf("expected duplicate line removed after apply, got:\n%s", string(rawAfter))
	}
	if e.s.pendingDreamCount() != 0 {
		t.Fatalf("applied, but the nav still counts %d", e.s.pendingDreamCount())
	}
}

func TestRound2LiteAndPanelAppShotEntryAndPendingPills(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	e.s.chat.pendingImages = []agent.ImageAttachment{{
		Data:     "iVBORw0KGgo=",
		MimeType: "image/png",
		Label:    "AppShot · Finder",
	}}

	// Mode 1 Lite
	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 220)
	settle(lt)
	if !strings.Contains(strings.Join(lt.Texts(), " | "), "AppShot · Finder") {
		t.Fatalf("expected pending image pill above Lite bar")
	}
	// Lite capsule keeps the clean '+' upload entry without AppShot camera clutter.
	if _, ok := lt.Find("上传文件/图片"); !ok {
		t.Fatalf("expected upload '+' button in Mode 1 Lite capsule")
	}
	if _, ok := lt.Find("AppShot 抓取前台窗口截图"); ok {
		t.Fatalf("unexpected AppShot camera button in Mode 1 Lite capsule")
	}

	// Mode 2 Chat Panel
	pt := ui.NewTester(e.s.PanelView, panelW+2*panelPad, panelH+panelChipsH+2*panelPad)
	settle(pt)
	if !strings.Contains(strings.Join(pt.Texts(), " | "), "AppShot · Finder") {
		t.Fatalf("expected pending image pill above Panel composer")
	}
	if _, ok := pt.Find("上传文件/图片"); !ok {
		t.Fatalf("expected upload '+' button in Mode 2 Panel composer")
	}
	if _, ok := pt.Find("AppShot 抓取前台窗口截图"); ok {
		t.Fatalf("unexpected AppShot camera button in Mode 2 Panel composer")
	}

	// Remove pending image pill cleanly
	if err := pt.Click("移除图片 AppShot · Finder"); err != nil {
		t.Fatalf("click remove pending image: %v", err)
	}
	settle(pt)
	if len(e.s.chat.pendingImages) != 0 {
		t.Fatalf("expected pendingImages empty after removal, got %d", len(e.s.chat.pendingImages))
	}
}

func TestRound2ChannelsDreamsQuietM3ECompliance(t *testing.T) {
	src, err := os.ReadFile("channels_dreams.go")
	if err != nil {
		t.Fatalf("read channels_dreams.go: %v", err)
	}
	content := string(src)
	if regexp.MustCompile(`FontWeight\((?:700|800|900)\)`).MatchString(content) {
		t.Fatalf("channels_dreams.go violates Quiet M3E: FontWeight > 600")
	}
	if regexp.MustCompile(`style\.Hex\(`).MatchString(content) {
		t.Fatalf("channels_dreams.go violates Quiet M3E: hardcoded style.Hex")
	}
	if regexp.MustCompile(`style\.BoxShadow\{`).MatchString(content) {
		t.Fatalf("channels_dreams.go violates Quiet M3E: hand-written BoxShadow")
	}
}

func TestChannelsTabStripLayoutAndNoOverflow(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	platforms := []string{"Telegram", "飞书 / Lark", "微信", "钉钉", "Discord", "邮件"}

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run(skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e := newEnv(t)
			defer e.s.closeChannels()
			chDreamsExt(e.s).launchdPlistDir = t.TempDir()

			ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 2000)
			e.s.consoleSwitchView(cViewSettings)
			settle(ct)
			if err := ct.Click("消息渠道"); err != nil {
				t.Fatalf("click 消息渠道: %v", err)
			}
			settle(ct)

			// One horizontal strip of six tabs right of the Settings nav: no
			// second sidebar inside the page.
			var prev ui.Rect
			for i, p := range platforms {
				r, ok := ct.Find(p)
				if !ok {
					t.Fatalf("missing channel tab %q", p)
				}
				if r.X < sgNavW || r.X+r.W > float32(consoleDefaultW) {
					t.Fatalf("tab %q is outside the page: %+v", p, r)
				}
				if i > 0 && (r.Y != prev.Y || r.X < prev.X+prev.W) {
					t.Fatalf("tabs %q and %q are not side by side: %+v %+v", platforms[i-1], p, prev, r)
				}
				prev = r
			}

			// Each tab shows that platform's page under the strip.
			for _, p := range platforms {
				if err := ct.Click(p); err != nil {
					t.Fatalf("click tab %q: %v", p, err)
				}
				settle(ct)
				tab, _ := ct.Find(p)
				btns := []string{"测试连接", "保存"}
				if p == "微信" { // it pairs by QR alone: there is nothing to test
					btns = btns[1:]
				}
				for _, lbl := range btns {
					r, ok := ct.Find(lbl)
					if !ok || r.Y <= tab.Y || r.X < sgNavW || r.X+r.W > float32(consoleDefaultW) {
						t.Fatalf("%s: button %q missing, above the strip or clipped: ok=%v %+v", p, lbl, ok, r)
					}
				}
				// The live QR card belongs to the two platforms that pair by scan.
				_, qr := ct.Find("扫码登录")
				if want := p == "飞书 / Lark" || p == "微信"; qr != want {
					t.Fatalf("%s: QR card shown=%v, want %v", p, qr, want)
				}
			}
			// A connected platform carries the green dot on its tab; the others do not.
			if _, ok := ct.Find("Telegram 已连接"); ok {
				t.Fatal("Telegram shows as connected before it is configured")
			}
			e.s.settings.update(func(x *Settings) {
				x.Telegram.Enabled, x.Telegram.BotToken, x.Telegram.AllowedUserIDs = true, "777:T", []string{"1"}
			})
			e.s.invalidate()
			settle(ct)
			if _, ok := ct.Find("Telegram 已连接"); !ok {
				t.Fatalf("a configured Telegram should carry the dot: %s", strings.Join(ct.Texts(), " | "))
			}
			if _, ok := ct.Find("钉钉 已连接"); ok {
				t.Fatal("钉钉 carries a dot without being configured")
			}

			// With the daemon off, one line links to 通用 · 后台运行, where the
			// launchd card now lives.
			if err := ct.Click("通用 · 后台运行 →"); err != nil {
				t.Fatalf("follow the background link: %v", err)
			}
			settle(ct)
			if got := viewsExt(e.s).settingsTab; got != "appearance" || !e.s.isSettingHighlighted("channels-launchd") {
				t.Fatalf("the link should open 通用 on the launchd card, got tab=%q highlight=%q", got, iaExt(e.s).highlightSettingID)
			}
			inst, ok := ct.Find("安装常驻守护")
			if !ok || inst.X < sgNavW || inst.X+inst.W > float32(consoleDefaultW) {
				t.Fatalf("launchd install button missing or clipped on 通用: ok=%v %+v", ok, inst)
			}
			if _, ok := ct.Find("测试连接"); ok {
				t.Fatal("a channel page is still on screen under 通用")
			}

			// An old portal that names the channels page for the launchd card
			// lands on 通用 too, and says so.
			e.s.NavigateToConsoleSetting("channels", "channels-launchd", cViewOverview)
			settle(ct)
			if got := viewsExt(e.s).settingsTab; got != "appearance" {
				t.Fatalf("channels-launchd should open 通用, got %q", got)
			}
			if !strings.Contains(strings.Join(ct.Texts(), " | "), "已定位") {
				t.Fatalf("expected 已定位 after NavigateToConsoleSetting(channels-launchd)")
			}

			// Once the daemon is installed and loaded the line goes away.
			cd := chDreamsExt(e.s)
			cd.launchdStatus.Installed, cd.launchdStatus.Loaded = true, true
			e.s.NavigateToConsoleSetting("channels", "", cViewOverview)
			settle(ct)
			if _, ok := ct.Find("通用 · 后台运行 →"); ok {
				t.Fatal("the background line should go once the daemon keeps the app running")
			}
		})
	}
}

func TestChannelsNarrowFloatingCardKeepsTheStrip(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	defer e.s.closeChannels()
	chDreamsExt(e.s).launchdPlistDir = t.TempDir()

	// Render inside a narrow HostFloatingCard (420px wide -> DensityCompact)
	const narrowW = 420
	ct := ui.NewTester(func() {
		withLookCtx(theme.LookCtx{Host: theme.HostCard, Width: narrowW, Seed: theme.SeedSlate, Skin: theme.SkinPaper}, 0, func() {
			e.s.renderWithSurfaceHost(HostFloatingCard, func() {
				e.s.renderSettingsCategoryTab("channels")
			})
		})
	}, narrowW, 2000)
	settle(ct)

	first, ok1 := ct.Find("Telegram")
	last, ok2 := ct.Find("邮件")
	if !ok1 || !ok2 || first.Y != last.Y || first.X < 0 || last.X+last.W > narrowW {
		t.Fatalf("the six tabs must stay on one row inside %dpx: first=%+v last=%+v", narrowW, first, last)
	}
	saveBtn, ok := ct.Find("保存")
	if !ok {
		t.Fatalf("missing the platform page in the narrow card")
	}
	if saveBtn.Y <= first.Y {
		t.Fatalf("the page must sit below the strip: tab=%+v save=%+v", first, saveBtn)
	}
	if saveBtn.X+saveBtn.W > narrowW {
		t.Fatalf("narrow page button overflows width %d: %+v", narrowW, saveBtn)
	}
	if err := ct.Click("钉钉"); err != nil {
		t.Fatalf("switch tab in the narrow card: %v", err)
	}
	settle(ct)
	if extUI(e.s).imPage != "dingtalk" {
		t.Fatalf("tab click in the narrow card picked %q", extUI(e.s).imPage)
	}
}
