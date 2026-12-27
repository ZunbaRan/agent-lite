package shell

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/control"
	"agentlite/internal/store"
	"agentlite/internal/theme"
)

func TestMachineIdentitySetupAnd3x3RoutingGuards(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	// 1. Unset AgentName defaults to ResolveMachineAgentName().
	var empty Settings
	mach := ResolveMachineAgentName()
	if mach == "" {
		t.Fatal("ResolveMachineAgentName returned empty")
	}
	if got := empty.EffectiveAgentName(); got != mach {
		t.Fatalf("EffectiveAgentName() = %q, want machine name %q", got, mach)
	}

	// 2. First-run setup card renders pre-filled Chief Agent name input and saves both name + API key.
	dir, _ := store.Open(t.TempDir())
	data, _ := apps.Open(dir, nil)
	s, err := New(Options{
		Data:     data,
		Registry: capability.New(),
		Bus:      bus.New(),
		Backend:  agent.NewFake(),
		Dir:      dir,
		HasKey:   false,
		PiOK:     true,
		OnKey:    func(k string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.BotService() != nil {
		defer s.BotService().Close()
	}

	pt := ui.NewTester(s.PanelView, panelW, panelH)
	pt.Frame()
	if !pt.HasText("为主 Agent 起个名字") && !pt.HasText("Name your Chief Agent") {
		t.Fatalf("setup card missing Chief Agent name prompt: %v", pt.Texts())
	}
	s.setStr("chat:setupAgentName", &s.chat.setupAgentName, "Studio-Chief")
	if err := pt.Click("DeepSeek API key"); err != nil {
		t.Fatalf("click api key: %v", err)
	}
	pt.Type("sk-test-setup-identity-123456")
	if err := pt.Click("Save"); err != nil {
		t.Fatalf("click Save: %v", err)
	}
	pt.Frame()
	if got := s.Settings().EffectiveAgentName(); got != "Studio-Chief" {
		t.Fatalf("expected setup to persist Chief name Studio-Chief, got %q", got)
	}

	// Clearing AgentName reverts EffectiveAgentName back to machine name.
	s.applyAgentNameSetting("")
	if got := s.Settings().EffectiveAgentName(); got != mach {
		t.Fatalf("expected cleared AgentName to revert to machine name %q, got %q", mach, got)
	}

	// 3. 3x3 Window/Functional Mode safety guards for "bot" and "bot_group".
	_, botRec, err := s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "法务审查Bot",
		Handle: "legal_bot",
		Role:   "Contract compliance",
	})
	if err != nil {
		t.Fatalf("CreateSpecialistBotSession: %v", err)
	}
	_, grpRec, err := s.CreateBotGroupSession(botroom.CreateGroupRequest{
		Name:      "合规协同群",
		Mode:      botroom.ModeAdmin,
		MemberIDs: []string{"main", botRec.BotID},
	})
	if err != nil {
		t.Fatalf("CreateBotGroupSession: %v", err)
	}

	// Floating Chat drawer & Muse regular side sessions must NOT leak specialist Bots or Groups!
	for _, r := range s.botSideSessions() {
		if r.Kind == "bot" || r.Kind == "bot_group" {
			t.Fatalf("botSideSessions leaked %s (%s) into Floating Chat!", r.ID, r.Kind)
		}
	}
	for _, r := range s.regularSideSessions() {
		if r.Kind == "bot" || r.Kind == "bot_group" {
			t.Fatalf("regularSideSessions leaked %s (%s) into Muse side chats!", r.ID, r.Kind)
		}
	}

	// Switching from "bot" -> Lite anchors back to "main" while preserving bot draft.
	s.ShowConsole("test")
	s.switchSession(botRec.ID)
	s.SetDraftText(botRec.ID, "待审核的保密协议草稿")
	switched, prev := s.EnsureLiteSafeSession()
	if !switched || prev != botRec.ID || s.activeSessID() != mainSessionID {
		t.Fatalf("EnsureLiteSafeSession failed on bot session: switched=%v prev=%q active=%q", switched, prev, s.activeSessID())
	}
	if got := s.DraftForSession(botRec.ID).Text; got != "待审核的保密协议草稿" {
		t.Fatalf("bot session draft lost across Lite guard: %q", got)
	}

	// Switching from "bot_group" -> Floating Chat anchors back to "main".
	s.switchSession(grpRec.ID)
	switched, prev = s.EnsureChatSafeSession()
	if !switched || prev != grpRec.ID || s.activeSessID() != mainSessionID {
		t.Fatalf("EnsureChatSafeSession failed on bot_group session: switched=%v prev=%q active=%q", switched, prev, s.activeSessID())
	}
}

func TestBoardMultiBotUIAndLiveControlBridgeParity(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	e := newEnv(t)
	if e.s.BotService() != nil {
		defer e.s.BotService().Close()
	}
	e.s.applyAgentNameSetting("MacStudio总管")
	e.s.ShowConsole("test")

	feBot, feRec, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:         "前端专家",
		Handle:       "fe_pro",
		Role:         "MD3E GPU UI specialist",
		SystemPrompt: "Crisp MD3E tonal surfaces.",
	})
	if err != nil {
		t.Fatal(err)
	}
	grp, grpRec, err := e.s.CreateBotGroupSession(botroom.CreateGroupRequest{
		Name:      "架构评审室",
		Mode:      botroom.ModeEveryone,
		MemberIDs: []string{"main", feBot.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed group ledger with invite + visible @mention (0 wake) + [PASS] (suppressed) + call/result trace.
	svc := e.s.BotService()
	_, _ = svc.Rooms.PostUserInvite(grp.ID, "Lu", "请评审 Issue #3 架构")
	vis, _ := svc.Rooms.PostBotVisible(grp.ID, feBot.ID, "UI 方案通过，同步 @MacStudio总管 确认")
	if len(vis.WakeTargets) != 0 {
		t.Fatalf("expected 0 wake targets on visible @mention")
	}
	_, _ = svc.Rooms.PostBotVisible(grp.ID, "main", "[PASS]")
	_, disp, err := svc.Rooms.DelegateInGroup(grp.ID, "main", []string{feBot.ID}, "核查 CoreMCP 字节预算", "")
	if err != nil {
		t.Fatalf("DelegateInGroup: %v", err)
	}
	_, _, _ = svc.Rooms.SettleGroupCall(grp.ID, feBot.ID, disp[0].CallID, "main", "CoreMCP 严格保持 11450B <= 11500B")

	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)

	// 1. Subrail renders main agent name + Bots section items (including groups).
	subTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"MacStudio总管", "Bots", "前端专家", "架构评审室"} {
		if !strings.Contains(subTxt, want) {
			t.Fatalf("Board subrail missing %q in: %s", want, subTxt)
		}
	}

	// 2. Switch to specialist Bot -> click `MCP · N / Skill · M` capsule -> opens dedicated Settings -> Bots tab!
	e.s.switchSession(feRec.ID)
	e.s.invalidate()
	settle(ct)
	var capLabel string
	for _, txt := range ct.Texts() {
		if strings.HasPrefix(txt, "MCP · ") {
			capLabel = txt
			break
		}
	}
	if capLabel == "" {
		t.Fatalf("missing MCP · N / Skill · M summary capsule in specialist Bot header: %v", ct.Texts())
	}
	if err := ct.Click(capLabel); err != nil {
		t.Fatalf("click capability summary capsule: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewSettings || viewsExt(e.s).settingsTab != "bots" {
		t.Fatalf("expected dedicated Settings -> bots tab, got view=%q tab=%q", e.s.console.view, viewsExt(e.s).settingsTab)
	}
	botSetTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Bots 团队与能力设置", "基础身份、模型与工作目录", "MCP 与 Skill 能力开关"} {
		if !strings.Contains(botSetTxt, want) {
			t.Fatalf("Settings -> Bots tab missing %q in: %s", want, botSetTxt)
		}
	}
	// Verify selecting Main Chat in Settings -> Bots NEVER exposes or lets user edit Main Bot's prompt!
	botUIExt(e.s).settingsBotID = botroster.MainBotID
	botUIExt(e.s).cfgBotID = ""
	e.s.invalidate()
	settle(ct)
	mainSetTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(mainSetTxt, "主聊天内置系统提示词与协调规则不对外公开") {
		t.Fatalf("expected Main Chat locked prompt notice, got: %s", mainSetTxt)
	}
	if strings.Contains(mainSetTxt, "Chief Coordinator") || strings.Contains(mainSetTxt, "专属指令（Instructions）") {
		t.Fatalf("Main Chat internal prompt/role leaked into Settings -> Bots UI: %s", mainSetTxt)
	}

	e.s.consoleSwitchView(cViewChat)
	e.s.switchSession(feRec.ID)
	settle(ct)

	// Test /new-part rollover on specialist Bot preserves logical address.
	origSess, _ := svc.Roster.ResolveLogicalSession(botroster.FormatForegroundAddr(feBot.ID))
	if !e.s.handleBotNewPartCommand(&feRec, "/new-part 阶段一完成") {
		t.Fatal("expected /new-part handled")
	}
	nextSess, ok := svc.Roster.ResolveLogicalSession(botroster.FormatForegroundAddr(feBot.ID))
	if !ok || nextSess == origSess {
		t.Fatalf("expected new underlying session after /new-part, orig=%q next=%q", origSess, nextSess)
	}

	// 3. Switch to Group room -> verify multi-Bot bubble + coordination trace strip renders and [PASS] is hidden!
	e.s.switchSession(grpRec.ID)
	e.s.invalidate()
	settle(ct)
	grpTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"请评审 Issue #3 架构", "UI 方案通过", "协同委派", "协同回执"} {
		if !strings.Contains(grpTxt, want) {
			t.Fatalf("Group stream missing %q in: %s", want, grpTxt)
		}
	}
	if strings.Contains(grpTxt, "[PASS]") {
		t.Fatalf("[PASS] silent abstention leaked as visible bubble in group UI: %s", grpTxt)
	}

	// 4. Verify live ControlBridge IPC parity against the running Shell!
	bridge := NewControlBridge(e.s, "", "")
	cli := control.NewInProcessClient(bridge, control.TransportLive, nil)
	defer cli.Close()

	var idResp control.IdentityResponse
	if _, err := cli.Do(context.Background(), http.MethodGet, "/v1/identity", nil, &idResp); err != nil || idResp.EffectiveName != "MacStudio总管" {
		t.Fatalf("ControlBridge GET /v1/identity = %+v err=%v", idResp, err)
	}
	var botsResp control.BotsListResponse
	if _, err := cli.Do(context.Background(), http.MethodGet, "/v1/bots", nil, &botsResp); err != nil || botsResp.Count < 2 {
		t.Fatalf("ControlBridge GET /v1/bots = %+v err=%v", botsResp, err)
	}
	var statusSnap map[string]any
	if _, err := cli.Do(context.Background(), http.MethodGet, "/v1/coord/status", nil, &statusSnap); err != nil {
		t.Fatalf("ControlBridge GET /v1/coord/status failed: %v", err)
	}
}

func TestConsoleBotsMasterDetailSwitchingAndCreation(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run(skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e := newEnv(t)
			if e.s.BotService() != nil {
				defer e.s.BotService().Close()
			}
			e.s.applyAgentNameSetting("Agent Lite")
			e.s.ShowConsole("test")

			_, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
				Name:         "架构评审官",
				Handle:       "arch_reviewer",
				Role:         "System design & concurrency reviewer",
				SystemPrompt: "Review concurrency safety first.",
				Model:        "deepseek-v4-pro",
			})
			if err != nil {
				t.Fatalf("create arch bot: %v", err)
			}
			_, _, err = e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
				Name:         "测试猎手",
				Handle:       "test_hunter",
				Role:         "Automated QA & regression specialist",
				SystemPrompt: "Find edge cases and write crisp tests.",
			})
			if err != nil {
				t.Fatalf("create test bot: %v", err)
			}

			ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 960)
			e.s.OpenBotSettings("")
			settle(ct)

			// Verify left list + right detail side-by-side layout.
			leftArch, ok := ct.Find("架构评审官")
			if !ok {
				t.Fatalf("missing 架构评审官 in left Bot list")
			}
			leftHunter, ok := ct.Find("测试猎手")
			if !ok {
				t.Fatalf("missing 测试猎手 in left Bot list")
			}
			// Vertical list: 测试猎手 sits below 架构评审官
			if leftHunter.Y <= leftArch.Y {
				t.Fatalf("expected vertical left Bot list: arch=%+v hunter=%+v", leftArch, leftHunter)
			}

			saveBtn, ok := ct.Find("保存 Bot 配置")
			if !ok {
				t.Fatalf("missing 保存 Bot 配置 in right detail pane")
			}
			openChatBtn, ok := ct.Find("进入对话 →")
			if !ok {
				t.Fatalf("missing 进入对话 → in right detail pane")
			}
			if saveBtn.X <= leftArch.X+leftArch.W || openChatBtn.X <= leftArch.X+leftArch.W {
				t.Fatalf("expected master-detail side-by-side split: left=%+v save=%+v openChat=%+v", leftArch, saveBtn, openChatBtn)
			}
			for _, pair := range []struct {
				name string
				r    ui.Rect
			}{
				{"进入对话 →", openChatBtn},
				{"保存 Bot 配置", saveBtn},
			} {
				if pair.r.X+pair.r.W > float32(consoleDefaultW) {
					t.Fatalf("Bot detail button %q overflows viewport %d: %+v", pair.name, consoleDefaultW, pair.r)
				}
			}

			// Switch to 测试猎手 via left list click and verify right detail updates.
			if err := ct.Click("测试猎手"); err != nil {
				t.Fatalf("click 测试猎手 in left list: %v", err)
			}
			settle(ct)
			if got := botUIExt(e.s).cfgHandle; got != "test_hunter" {
				t.Fatalf("expected right detail switched to test_hunter, got cfgHandle=%q", got)
			}

			// Switch to Main Chat via left list click and verify locked notice appears without leaking prompt.
			if err := ct.Click("Agent Lite (主聊天)"); err != nil {
				t.Fatalf("click Main Chat in left list: %v", err)
			}
			settle(ct)
			mainTxt := strings.Join(ct.Texts(), " | ")
			if !strings.Contains(mainTxt, "主聊天内置系统提示词与协调规则不对外公开") {
				t.Fatalf("expected Main Chat locked prompt notice after clicking left list item, got: %s", mainTxt)
			}
			if strings.Contains(mainTxt, "专属指令（Instructions）") {
				t.Fatalf("Main Chat leaked specialist instructions editor")
			}

			// Click "+ 新建专职 Bot" in left pane -> create form renders in right detail pane.
			if err := ct.Click("+ 新建专职 Bot"); err != nil {
				t.Fatalf("click + 新建专职 Bot: %v", err)
			}
			settle(ct)
			createBtn, ok := ct.Find("创建并配置")
			if !ok {
				t.Fatalf("expected 创建并配置 button in right detail creation form")
			}
			if createBtn.X <= leftArch.X+leftArch.W || createBtn.X+createBtn.W > float32(consoleDefaultW) {
				t.Fatalf("create Bot button invalid geometry: left=%+v create=%+v", leftArch, createBtn)
			}
			bu := botUIExt(e.s)
			e.s.setStr("bot:new:name", &bu.newBotName, "文档编辑")
			e.s.setStr("bot:new:handle", &bu.newBotHandle, "doc_writer")
			e.s.setStr("bot:new:role", &bu.newBotRole, "Technical docs")
			if err := ct.Click("创建并配置"); err != nil {
				t.Fatalf("click 创建并配置: %v", err)
			}
			settle(ct)
			if bu.settingsNewOpen {
				t.Fatalf("expected new Bot form closed after creation")
			}
			if _, ok := ct.Find("文档编辑"); !ok {
				t.Fatalf("newly created Bot 文档编辑 missing from left list")
			}
			if bu.cfgHandle != "doc_writer" {
				t.Fatalf("expected newly created Bot selected in right detail, got cfgHandle=%q", bu.cfgHandle)
			}
		})
	}
}

func TestConsoleBotsCompactLayoutDegradation(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	if e.s.BotService() != nil {
		defer e.s.BotService().Close()
	}
	_, _, err := e.s.CreateSpecialistBotSession(botroster.CreateBotRequest{
		Name:   "架构评审官",
		Handle: "arch_pro",
		Role:   "Architecture",
	})
	if err != nil {
		t.Fatalf("create specialist bot: %v", err)
	}

	const narrowW = 420
	ct := ui.NewTester(func() {
		withLookCtx(theme.LookCtx{Host: theme.HostCard, Width: narrowW, Seed: theme.SeedSlate, Skin: theme.SkinPaper}, 0, func() {
			e.s.renderWithSurfaceHost(HostFloatingCard, func() {
				e.s.consoleSettingsBotsTab()
			})
		})
	}, narrowW, 960)
	settle(ct)

	pill, ok := ct.Find("架构评审官")
	if !ok {
		t.Fatalf("missing compact Bot pill")
	}
	saveBtn, ok := ct.Find("保存 Bot 配置")
	if !ok {
		t.Fatalf("missing detail 保存 Bot 配置 in compact layout")
	}
	if saveBtn.Y <= pill.Y {
		t.Fatalf("expected compact fallback to stack Bot detail below selector: pill=%+v save=%+v", pill, saveBtn)
	}
	if saveBtn.X+saveBtn.W > narrowW {
		t.Fatalf("compact Bot detail button overflows narrow width %d: %+v", narrowW, saveBtn)
	}
}

type closeTrackingBackend struct {
	agent.Backend
	closed atomic.Int32
}

func (b *closeTrackingBackend) Close() error {
	b.closed.Add(1)
	return b.Backend.Close()
}

func TestCoordTaskBackendReleaseAndBotUIStateCleanup(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	dir, _ := store.Open(t.TempDir())
	data, _ := apps.Open(dir, nil)
	created := map[string]*closeTrackingBackend{}
	s, err := New(Options{
		Data:     data,
		Registry: capability.New(),
		Bus:      bus.New(),
		Backend:  agent.NewFake(),
		BackendFactory: func(sessionID, _, _ string) (agent.Backend, error) {
			tb := &closeTrackingBackend{Backend: agent.NewFake()}
			created[sessionID] = tb
			return tb, nil
		},
		Dir:    dir,
		HasKey: true,
		PiOK:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.BotService() != nil {
		defer s.BotService().Close()
	}

	// Allocate both a one-shot task-* backend and a persistent room-* backend.
	unlock := botUIExt(s).lockCoordSession("task-work-123")
	taskBackend := s.roomBackendForGroupMember("task-work-123")
	if taskBackend == nil {
		t.Fatal("expected non-nil task backend")
	}
	s.releaseCoordTaskBackend("task-work-123")
	unlock()

	roomBackend := s.roomBackendForGroupMember("room-grp1-bot1")
	if roomBackend == nil {
		t.Fatal("expected non-nil room backend")
	}

	bu := botUIExt(s)
	bu.roomBackendMu.Lock()
	_, taskStillCached := bu.roomBackends["task-work-123"]
	_, roomStillCached := bu.roomBackends["room-grp1-bot1"]
	bu.roomBackendMu.Unlock()
	if taskStillCached {
		t.Fatal("ephemeral task-work-123 backend remained in roomBackends after settlement")
	}
	if !roomStillCached {
		t.Fatal("persistent room-grp1-bot1 backend should stay cached until closeBotRoomBackends")
	}
	if created["task-work-123"].closed.Load() != 1 {
		t.Fatalf("expected task-work-123 backend Close() called once, got %d", created["task-work-123"].closed.Load())
	}

	bu.coordSessMu.Lock()
	lockEntries := len(bu.coordSessLocks)
	bu.coordSessMu.Unlock()
	if lockEntries != 0 {
		t.Fatalf("expected coordSessLocks cleaned up when unlocked, got %d entries", lockEntries)
	}

	// Teardown should close remaining room-* backends and remove s from botUIStates.
	s.closeBotRoomBackends()
	if created["room-grp1-bot1"].closed.Load() != 1 {
		t.Fatalf("expected room-grp1-bot1 backend Close() called once on teardown, got %d", created["room-grp1-bot1"].closed.Load())
	}
	botUIMu.Lock()
	_, leakedState := botUIStates[s]
	botUIMu.Unlock()
	if leakedState {
		t.Fatal("botUIStates leaked *Shell entry after closeBotRoomBackends")
	}
}
