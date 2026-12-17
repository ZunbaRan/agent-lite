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
	if !strings.Contains(txt, "任务") || !strings.Contains(txt, "扩展") {
		t.Fatalf("expected hub popover to include 任务 and 扩展, got: %s", txt)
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

	// Open "更多模块" again and switch to 扩展 -> Hooks
	if err := ct.Click("更多模块"); err != nil {
		t.Fatalf("click 更多模块 second time: %v", err)
	}
	settle(ct)
	if err := ct.Click("扩展"); err != nil {
		t.Fatalf("click 扩展: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewExtensions {
		t.Fatalf("expected view %q, got %q", cViewExtensions, e.s.console.view)
	}
	if err := ct.Click("Hooks"); err != nil {
		t.Fatalf("click Hooks tab inside Extensions: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "Hooks") {
		t.Fatalf("hooks view did not render inside Extensions")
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

	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"飞书 Bot 渠道桥接", "macOS 后台常驻守护", "局域网 A2A 配对密钥", "Safe Memory Dreams"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("missing expected settings card %q in: %s", want, txt)
		}
	}

	// 1. A2A Pairing Token: click 随机生成 and verify persisted + synced to A2A node
	_ = e.s.A2ANode()
	if err := ct.Click("随机生成"); err != nil {
		t.Fatalf("click 随机生成: %v", err)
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

	// 3. Safe Memory Dreams: click 生成整理提案（不改原文件）, verify async proposal completes & live USER.md untouched, then Apply with backup
	settle(ct)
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
	if err := ct.Click("审阅并应用（自动备份）"); err != nil {
		t.Fatalf("click 审阅并应用: %v", err)
	}
	settle(ct)
	rawAfter, _ := os.ReadFile(filepath.Join(memDir, "USER.md"))
	if strings.Count(string(rawAfter), "偏好中文回复") != 1 {
		t.Fatalf("expected duplicate line removed after apply, got:\n%s", string(rawAfter))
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
