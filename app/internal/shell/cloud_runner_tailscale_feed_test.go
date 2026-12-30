package shell

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/botroster"
	"agentlite/internal/control"
	"agentlite/internal/theme"
)

func TestMultiIPTailscaleFailoverAndImpostorRejection(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1220, 2200)
	dataDir := useTestTeamServer(t, e.s)
	e.s.team.inline = true
	ctx := context.Background()

	// 1. Start the real Team Server (simulating the backup / Tailscale endpoint).
	realSrv, bootCode := startStandaloneTestServer(t, "TailscaleTeam")

	// 2. Allocate a closed TCP port to simulate an unreachable office LAN IP (like 10.10.10.44:19880).
	closedLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadPrimaryURL := "http://" + closedLn.Addr().String()
	_ = closedLn.Close()

	// 3. Start an impostor HTTP server with a DIFFERENT server_id and track if it ever receives an Authorization header!
	var impostorGotBearer atomic.Bool
	impostorSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
			impostorGotBearer.Store(true)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": control.ServerInfo{
				ServerID: "srv-impostor-wrong-id",
				Name:     "CoffeeShopImpostor",
				Version:  control.AppVersion,
			},
		})
	}))
	defer impostorSrv.Close()

	// Join when primary LAN URL is dead, via AlternateURLs!
	dev, _ := e.s.teamCore()
	joined, err := dev.ServerJoin(ctx, control.ServerJoinRequest{
		URL:           deadPrimaryURL,
		AlternateURLs: []string{realSrv.LocalURL()},
		Code:          bootCode,
		DisplayName:   "Lu",
		Handle:        "lu",
	})
	if err != nil {
		t.Fatalf("ServerJoin via backup URL failed: %v", err)
	}
	if !joined.Connected || !joined.Reachable || joined.ActiveURL != realSrv.LocalURL() {
		t.Fatalf("expected failover to %s, got: %+v", realSrv.LocalURL(), joined)
	}

	// Add impostorSrv alongside realSrv in AlternateURLs and probe reachability:
	// impostorSrv MUST be rejected during unauthenticated /v2/info check and NEVER receive our bearer token!
	if _, err := dev.SetAlternateURLs([]string{impostorSrv.URL, realSrv.LocalURL()}); err != nil {
		t.Fatalf("SetAlternateURLs: %v", err)
	}
	probed := dev.ProbeReachability(ctx)
	if !probed.Reachable || probed.ActiveURL != realSrv.LocalURL() {
		t.Fatalf("expected realSrv to win probe, got: %+v", probed)
	}
	if impostorGotBearer.Load() {
		t.Fatal("SECURITY: bearer token was leaked to impostor server with mismatched server_id!")
	}
	if cfg := control.LoadServerClient(dataDir); len(cfg.AlternateURLs) != 2 {
		t.Fatalf("expected 2 stored alternate URLs, got: %+v", cfg.AlternateURLs)
	}

	// Render Settings -> Team & Devices and verify Backup / Tailscale UI & per-endpoint pills render cleanly.
	e.s.NavigateToConsoleSetting("team", "", cViewChat)
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"备用 / Tailscale", "Tailscale", "保存并测速", "当前生效", "不可达"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("Team settings UI missing %q; got: %s", want, txt)
		}
	}
}

func TestCloudProjectAndBotImmediateOfflineBannerSendBlockAndImmutableRunner(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1280, 1100)
	useTestTeamServer(t, e.s)
	e.s.team.inline = true

	// Connect to Team Server and create a Cloud Project + a Local Project + a Cloud Specialist Bot.
	srv := joinTestServerAsAdmin(t, e.s, "CloudHQ", "Lu", "lu")
	e.s.teamProjects()

	cloudProj, onServer, err := e.s.teamCreateShared("team", "Cloud Project 协同实演", "general", "纯云端项目")
	if err != nil || !onServer {
		t.Fatalf("teamCreateShared: onServer=%v err=%v", onServer, err)
	}
	localProj, err := e.s.mem.CreateProjectSpace("proj-local-only", "本地专属项目", "general", "纯本地项目")
	if err != nil {
		t.Fatal(err)
	}

	cloudBot, cloudBotRec, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "云端巡检架构师",
		Handle: "cloud_arch",
		Role:   "云端沙箱代码审计",
		Runner: botroster.RunnerCloud,
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession(cloud): %v", err)
	}
	if !cloudBot.IsCloudRunner() || !isSyncedRec(&cloudBotRec) {
		t.Fatalf("expected cloud runner bot session on HomeServer, got bot=%+v rec=%+v", cloudBot, cloudBotRec)
	}

	// Verify Local Project detail NEVER shows "发布到团队服务器" (no Local -> Cloud conversion!).
	e.s.console.activeProjectID = localProj.ID
	e.s.console.projectDetailTab = "overview"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	localTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(localTxt, "发布到团队服务器") {
		t.Fatalf("Local project must NEVER offer local-to-cloud publish button; got: %s", localTxt)
	}

	// While server is online, entering Cloud Project shows icon-only Cloud indicator (no "Cloud" text pill) and NO offline banner.
	e.s.console.activeProjectID = cloudProj.ID
	e.s.console.projectDetailTab = "cockpit"
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	onlineTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(onlineTxt, "云端网络不可达") {
		t.Fatalf("unexpected offline banner while server is running: %s", onlineTxt)
	}

	// Now STOP the Team Server to simulate `10.10.10.44:19880` going unreachable!
	_ = srv.Stop()
	e.s.team.ui.connChecked = false
	e.s.invalidate()
	settle(ct)

	offlineTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"云端网络不可达", "配置备用 / Tailscale 地址 →"} {
		if !strings.Contains(offlineTxt, want) {
			t.Fatalf("Cloud Project offline view missing %q; got: %s", want, offlineTxt)
		}
	}

	// Attempting to send to the Cloud Project Coordinator while offline MUST fail immediately (zero 15s hang!).
	if sendErr := e.s.SendToProjectCoordinator(cloudProj.ID, "测试离线拦截", false); sendErr == nil || !strings.Contains(sendErr.Error(), "不可达") {
		t.Fatalf("expected immediate offline block from SendToProjectCoordinator, got: %v", sendErr)
	}

	// Switching to the Cloud Specialist Bot while offline ALSO shows the immediate unreachable banner and blocks send!
	e.s.switchSession(cloudBotRec.ID)
	e.s.consoleSwitchView(cViewChat)
	settle(ct)
	botOfflineTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(botOfflineTxt, "云端网络不可达") {
		t.Fatalf("Cloud Bot chat missing immediate unreachable banner; got: %s", botOfflineTxt)
	}
	msgBefore := len(e.s.chat.msgs)
	e.s.send("离线发给云端 Bot", "test")
	if len(e.s.chat.msgs) <= msgBefore || !e.s.chat.msgs[len(e.s.chat.msgs)-1].isErr {
		t.Fatalf("expected immediate offline error notice on Cloud Bot send, msgs=%+v", e.s.chat.msgs)
	}
}

func TestFeedLanOfficeDrawerLightboxAndOverflowMenu(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, 1280, 1100)
	settle(ct)

	src, err := e.data.Feeds.AddSource(apps.NewFeedSource{
		Name:      "开源沙箱与组网周报",
		Icon:      "🛡️",
		Target:    "关注 sandbox-runtime 与 Tailscale 进展 https://github.com/anthropics/sandbox-runtime",
		Frequency: "daily",
		TimeOfDay: "09:00",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.data.Feeds.AddPost(apps.NewFeedPost{
		SourceID:   src.ID,
		SourceName: src.Name,
		SourceIcon: src.Icon,
		Title:      "Anthropic 开源轻量级 OS 进程沙箱 srt",
		Overview:   "无需容器即可在 macOS Seatbelt 与 Linux Bubblewrap 下隔离命令与网络。",
		Body:       "## 对比表\n| 平台 | 机制 |\n| --- | --- |\n| macOS | Seatbelt |\n\n详见官方仓库说明 [1]。",
		Takeaways:  []string{"默认拦截跨目录读写", "内置域名白名单代理"},
		Images:     []string{"/tmp/nonexistent-diagram-1.png", "/tmp/nonexistent-diagram-2.png"},
		Sources: []apps.FeedCitation{
			{Title: "anthropics/sandbox-runtime", URL: "https://github.com/anthropics/sandbox-runtime", Domain: "github.com"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	e.s.consoleSwitchView(cViewFeed)
	settle(ct)

	// 1. Open LanOffice "筛选与关注主题" right slide-over drawer.
	if err := ct.Click("筛选与关注主题"); err != nil {
		t.Fatalf("click 筛选与关注主题: %v", err)
	}
	settle(ct)
	drawerTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"筛选与关注主题", "全部动态", "正在关注的主题 · 1", "开源沙箱与组网周报"} {
		if !strings.Contains(drawerTxt, want) {
			t.Fatalf("Topics slide-over drawer missing %q; got: %s", want, drawerTxt)
		}
	}
	_ = ct.Click("关闭")
	settle(ct)

	// 2. Open `⋯` overflow menu on the Feed card.
	if err := ct.Click("更多操作"); err != nil {
		t.Fatalf("click 更多操作: %v", err)
	}
	settle(ct)
	menuTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"标为已读", "复制 Markdown", "转入对话深聊", "删除"} {
		if !strings.Contains(menuTxt, want) {
			t.Fatalf("Feed card overflow menu missing %q; got: %s", want, menuTxt)
		}
	}

	// 3. Open in-app Lightbox from gallery tile (`1 / 2` counter).
	if err := ct.Click("查看大图：Image 1"); err != nil {
		t.Fatalf("open lightbox: %v", err)
	}
	settle(ct)
	lbTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(lbTxt, "1 / 2") || !strings.Contains(lbTxt, "查看原图") {
		t.Fatalf("Lightbox missing counter or Open Original action; got: %s", lbTxt)
	}
	_ = ct.Click("下一张")
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "2 / 2") {
		t.Fatalf("Lightbox failed to advance to 2 / 2")
	}
	_ = ct.Click("关闭大图")
	settle(ct)

	// 4. Open Slide-Over Reader and verify Markdown table + inline [1] citation pill!
	if err := ct.Click("1 条证据 · 阅读全文"); err != nil {
		t.Fatalf("open slide-over reader: %v", err)
	}
	settle(ct)
	rTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Seatbelt", "[1] github.com", "anthropics/sandbox-runtime"} {
		if !strings.Contains(rTxt, want) {
			t.Fatalf("Slide-over reader missing %q; got: %s", want, rTxt)
		}
	}
}
