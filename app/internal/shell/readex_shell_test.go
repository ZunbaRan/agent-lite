package shell

import (
	"math"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/readex"
	"agentlite/internal/uilab"
)

func TestSideTaskForkPreservesParentRuntimeProfileAndBlocksOrchestrationTools(t *testing.T) {
	e := newEnv(t)
	defer e.s.closeReadex()

	// 1. Freeze parent main session system prompt and fork a Readex card child session.
	const frozenMainPrompt = "FROZEN_MAIN_KV_PREFIX_V1"
	e.s.SetSessionFrozenSystemPrompt(mainSessionID, frozenMainPrompt)

	childMain, err := e.s.forkChildSession(childForkSpec{
		ParentID:          mainSessionID,
		Title:             "Fresnel Brewster Angle Follow-up",
		Surface:           "readex",
		ReadexWorkspaceID: "rxws-test-1",
	})
	if err != nil || childMain == nil {
		t.Fatalf("forkChildSession from main failed: %v", err)
	}
	if got := e.s.SessionRuntimeProfile(childMain.ID); got != "main" {
		t.Fatalf("expected child forked from main to inherit RuntimeProfile 'main', got %q", got)
	}
	if got := e.s.SessionFrozenSystemPrompt(childMain.ID); got != frozenMainPrompt {
		t.Fatalf("expected child to inherit exact frozen SystemPrompt for KV-Cache prefix hit, got %q", got)
	}
	// Readex card sessions must NOT pollute the /btw side-task drawer list.
	for _, rec := range e.s.sideTasksForParent(mainSessionID) {
		if rec.ID == childMain.ID {
			t.Fatalf("Readex card session %q leaked into /btw sideTasksForParent list", childMain.ID)
		}
	}
	// Guard must block recursive orchestration tools while permitting read/quick_calc.
	if blocked, reason := e.s.CheckChildSessionToolPolicy(childMain.ID, "chat_session"); !blocked || reason == "" {
		t.Fatalf("expected CheckChildSessionToolPolicy to block chat_session on forked child")
	}
	if blocked, reason := e.s.CheckChildSessionToolPolicy(childMain.ID, "mcp__agent_lite__bot_admin"); !blocked || reason == "" {
		t.Fatalf("expected CheckChildSessionToolPolicy to block bot_admin on forked child")
	}
	if blocked, reason := e.s.CheckChildSessionToolPolicy(childMain.ID, "quick_calc"); blocked || reason != "" {
		t.Fatalf("expected quick_calc allowed on forked child, got block: %s", reason)
	}

	// 2. Fork from a Workbench session: child must inherit "workbench" RuntimeProfile + frozen prompt.
	e.s.StartWorkbenchSession("Physics Paper Workbench")
	wbID := e.s.activeSessID()
	const frozenWBPrompt = "FROZEN_WORKBENCH_KV_PREFIX_V1"
	e.s.SetSessionFrozenSystemPrompt(wbID, frozenWBPrompt)

	childWB, err := e.s.forkChildSession(childForkSpec{
		ParentID: wbID,
		Title:    "Side Proof Check",
	})
	if err != nil || childWB == nil {
		t.Fatalf("forkChildSession from workbench failed: %v", err)
	}
	if got := e.s.SessionRuntimeProfile(childWB.ID); got != "workbench" {
		t.Fatalf("expected child forked from workbench to inherit RuntimeProfile 'workbench', got %q", got)
	}
	if got := e.s.SessionFrozenSystemPrompt(childWB.ID); got != frozenWBPrompt {
		t.Fatalf("expected workbench child to inherit frozen SystemPrompt, got %q", got)
	}
}

func TestInlineReadexFenceStreamsPreservesSliderAcrossTurnDoneAndLoopsViewState(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	defer e.s.closeReadex()

	sessID := e.s.activeSessID()

	// Start a Workbench streaming turn containing TeX math + an interactive ```readex <Lab>.
	e.s.traceBegin("解释菲涅尔反射与折射角", "")
	uMsg := e.s.addMsg(&message{role: roleUser, text: "解释菲涅尔反射与折射角", done: true})
	e.s.markStreamUserMsg(uMsg.id)
	e.s.markWbUserSend()
	e.s.chat.running = true
	e.s.turnStart = time.Now().Add(-300 * time.Millisecond)
	e.s.beginStreamTurn()
	e.s.invalidate()
	settle(ct)

	streamChunks := []string{
		"根据斯涅尔定律 $\\sin\\theta_t = \\frac{1}{n}\\sin\\theta_i$，下面可实时拖动角度观察：\n\n",
		"```readex\n<Lab title=\"斯涅尔折射实验\">\n",
		"  <Slider name=\"theta\" label=\"入射角\" min=\"0\" max=\"89\" step=\"1\" value=\"45\" unit=\"°\" />\n",
		"  <Let name=\"rad\" value=\"theta * pi / 180\" />\n",
		"  <Value label=\"sin(θ)\" value=\"sin(rad)\" digits=\"3\" tone=\"primary\" />\n",
		"  <Plot title=\"正弦曲线\" x=\"a\" from=\"0\" to=\"89\"><Curve y=\"sin(a*pi/180)\" label=\"sin\" /></Plot>\n",
		"  <Diagram title=\"光路示意\" xrange=\"-1,1\" yrange=\"-1,1\"><Arrow x1=\"-sin(rad)\" y1=\"cos(rad)\" x2=\"0\" y2=\"0\" label=\"入射\" /></Diagram>\n",
		"  <Scene3D title=\"球面波前\" azimuth=\"30\" elevation=\"20\"><Point3D x=\"sin(rad)\" y=\"0\" z=\"cos(rad)\" label=\"P\" /></Scene3D>\n",
	}
	for _, ch := range streamChunks {
		e.s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: ch})
		settle(ct)
	}

	joinedMid := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joinedMid, "斯涅尔折射实验") || !strings.Contains(joinedMid, "入射角") {
		t.Fatalf("expected live streaming <Lab> controls mounted before fence closes, got: %s", joinedMid)
	}

	// Simulate user dragging slider mid-stream (theta: 45 -> 82) while fence is still open!
	var streamingAgentMsg *message
	for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
		if e.s.chat.msgs[i].role == roleAgent {
			streamingAgentMsg = e.s.chat.msgs[i]
			break
		}
	}
	if streamingAgentMsg == nil {
		t.Fatalf("expected active streaming agent message")
	}
	oldMsgKey := readexMsgKey(streamingAgentMsg)
	st := e.s.readexState()
	dirtyMid := st.reg.DirtyLabsForSession(sessID)
	if len(dirtyMid) != 0 {
		t.Fatalf("expected 0 dirty labs before user interaction")
	}

	// Locate the mounted LabInstance and set theta = 82 during active stream.
	inst := st.reg.Sync(sessID, oldMsgKey, "line-3", uilab.Compile("<Lab title=\"斯涅尔折射实验\"><Slider name=\"theta\" min=\"0\" max=\"89\" step=\"1\" value=\"45\" unit=\"°\" /></Lab>", true))
	inst.SetValue("theta", uilab.NumberValue(82))
	st.bumpLabSignal(inst.Key, true)
	settle(ct)

	// Finish closing the fence + trailing display formula + TurnDone with persistent EntryID!
	e.s.applyEvent(agent.Event{
		Kind: agent.TextDelta,
		Text: "</Lab>\n```\n\n$$R(\\theta_i) = \\frac{1}{2}(R_s + R_p)$$\n",
	})
	e.s.applyEvent(agent.Event{Kind: agent.TurnDone, EntryID: "entry-rx-42"})
	settle(ct)

	// 1. After TurnDone (markdown.Stream -> static markdown.View + EntryID rekey),
	// user's slider value (82°) and removable composer pill MUST survive intact!
	joinedDone := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(joinedDone, "82°") {
		t.Fatalf("expected user slider value 82° preserved across Stream->View and EntryID rekey, got: %s", joinedDone)
	}
	dirtyAfter := st.reg.DirtyLabsForSession(sessID)
	if len(dirtyAfter) != 1 || dirtyAfter[0].MsgKey != "entry-rx-42" {
		t.Fatalf("expected dirty lab rekeyed to entry-rx-42, got: %+v", dirtyAfter)
	}

	// 2. Next user prompt must automatically prepend [view_state]...[/view_state] on the wire
	// while keeping the user's visible chat bubble clean!
	beforePrompts := len(e.fake.PromptsCopy())
	e.s.dispatchAttachmentsWithContext("在这个掠射角下为什么反射这么强？", "console", false, nil, nil, true, "")
	settle(ct)

	deadline := time.Now().Add(2 * time.Second)
	for len(e.fake.PromptsCopy()) <= beforePrompts && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	prompts := e.fake.PromptsCopy()
	if len(prompts) <= beforePrompts {
		t.Fatalf("expected follow-up prompt dispatched to backend")
	}
	sentWire := prompts[len(prompts)-1]
	if !strings.Contains(sentWire, "[view_state]") || !strings.Contains(sentWire, "theta=82°") || !strings.Contains(sentWire, "0.990") {
		t.Fatalf("expected [view_state] with theta=82° and sin(θ)=0.990 on wire, got:\n%s", sentWire)
	}
	// Visible user bubble must NOT contain raw [view_state] wire tags.
	lastUser := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	for i := len(e.s.chat.msgs) - 1; i >= 0; i-- {
		if e.s.chat.msgs[i].role == roleUser {
			lastUser = e.s.chat.msgs[i]
			break
		}
	}
	if strings.Contains(lastUser.text, "[view_state]") {
		t.Fatalf("raw [view_state] leaked into visible user chat bubble: %s", lastUser.text)
	}
	if e.s.hasDirtySessionViewState(sessID) {
		t.Fatalf("expected dirty [view_state] cleared after consumption")
	}
}

func TestReadexDualPaneWorkspaceAndFloatingCardsZeroScrollShift(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	defer e.s.closeReadex()

	// Add backendFactory so forked floating cards receive dedicated Fake backends.
	cardBackends := map[string]*agent.Fake{}
	e.s.backendFactory = func(sessID, _, _ string) (agent.Backend, error) {
		f := agent.NewFake()
		cardBackends[sessID] = f
		return f, nil
	}

	// Open the Readex Dual-Pane Workspace Board page (auto-seeds showcase workspace).
	ct.Resize(1280, 560)
	e.s.openModuleBoardPage(readexModuleID, readexPageID)
	settle(ct)

	ws, tabs, ok := e.s.ensureActiveReadexWorkspace()
	if !ok || len(tabs) == 0 {
		t.Fatalf("expected seeded Readex showcase workspace with LabTab")
	}
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Intelligent UI", "菲涅尔流形、生态瓶折射与 AgX 色管推导", "双栏", "14.15%"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected Readex workspace UI to render %q, got: %s", want, joined)
		}
	}

	// Scroll the right reading pane down to Y = 140 and verify it stays strictly locked
	// across card spawning, streaming tokens, card collapsing/focusing, and snapshot restoration!
	docScroll := e.s.consoleScrollState("rx-doc:" + ws.ID)
	targetY := float32(140)
	if maxY := docScroll.MaxY(); maxY > 0 && maxY < targetY {
		targetY = maxY
	}
	docScroll.ScrollTo(0, targetY)
	settle(ct)
	lockedY := docScroll.Y()
	if lockedY <= 0 {
		t.Fatalf("expected reading pane scrollable (MaxY=%.1f, Y=%.1f)", docScroll.MaxY(), lockedY)
	}

	assertZeroScrollShift := func(step string) {
		t.Helper()
		if got := docScroll.Y(); math.Abs(float64(got-lockedY)) > 0.5 {
			t.Fatalf("reading pane scroll shifted during %s: want %.1f, got %.1f", step, lockedY, got)
		}
	}

	// 1. Adjust lab slider (theta -> 80) and spawn Card #1 with parameter snapshot.
	st := e.s.readexState()
	activeTab := tabs[0]
	labInst := st.reg.Sync("readex-ws-"+ws.ID, "labtab-"+activeTab.ID, activeTab.ID, uilab.Compile(activeTab.Source, false))
	labInst.SetValue("theta", uilab.NumberValue(80))
	st.bumpLabSignal(labInst.Key, false)
	settle(ct)
	assertZeroScrollShift("slider drag to 80°")

	e.s.spawnReadexParamCard(ws, activeTab, labInst.Snapshot(), "掠射角 80 度时为什么必须开 AgX？")
	settle(ct)
	assertZeroScrollShift("spawn floating follow-up card #1")

	cards, err := e.s.ReadexService().ListCards(ws.ID, false)
	if err != nil || len(cards) != 1 {
		t.Fatalf("expected 1 floating follow-up card, got %d (err=%v)", len(cards), err)
	}
	card1 := cards[0]

	// Stream response tokens into Card #1 via applySessionEvent (zero full-window invalidations!).
	e.s.applySessionEvent(card1.SessionID, agent.Event{Kind: agent.TextDelta, Text: "在 $\\theta_i = 80^\\circ$ 时，菲涅尔项趋近高光峰值，"})
	settle(ct)
	assertZeroScrollShift("card #1 streaming delta 1")

	e.s.applySessionEvent(card1.SessionID, agent.Event{Kind: agent.TextDelta, Text: "AgX 在对数域平滑压缩高光避免死白截断。"})
	e.s.applySessionEvent(card1.SessionID, agent.Event{Kind: agent.TurnDone, EntryID: "card1-e1"})
	settle(ct)
	assertZeroScrollShift("card #1 TurnDone")

	// 2. Spawn Card #2 from a clicked formula -> Card #1 auto-collapses into a capsule, Card #2 opens.
	e.s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
		Title:      "公式追问：蒙特卡洛收敛阶",
		Question:   "为什么误差上界是 1/(2*sqrt(n))？",
		SourceKind: readex.SourceFormula,
		QuoteText:  `\| (A - A_n) f \|_2 \le \frac{1}{2\sqrt{n}} \| f \|_2`,
	})
	settle(ct)
	assertZeroScrollShift("spawn formula card #2 & auto-collapse card #1")

	cards, _ = e.s.ReadexService().ListCards(ws.ID, false)
	if len(cards) != 2 {
		t.Fatalf("expected 2 cards in stack, got %d", len(cards))
	}

	// 3. Change lab theta away to 15°, re-focus Card #1, and restore Card #1's snapshot (theta -> 80°)!
	labInst.SetValue("theta", uilab.NumberValue(15))
	st.bumpLabSignal(labInst.Key, false)
	_, _ = e.s.ReadexService().FocusCard(ws.ID, card1.ID, true)
	st.bumpWorkspaceRev()
	settle(ct)
	assertZeroScrollShift("focus card #1")

	snap1, err := e.s.ReadexService().GetSnapshot(card1.SnapshotID)
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	e.s.restoreReadexSnapshotValues(ws, tabs, snap1)
	settle(ct)
	assertZeroScrollShift("restore card #1 parameter snapshot")

	restoredTheta, ok := labInst.GetValue("theta")
	if !ok || math.Abs(restoredTheta.AsFloat()-80) > 1e-6 {
		t.Fatalf("expected snapshot restore to reset theta=80, got %+v", restoredTheta)
	}
}

func TestNormalizeDigitLeadingInlineMathPreservesCurrencyAndCode(t *testing.T) {
	in := strings.Join([]string{
		"空气进入玻璃，由 $1\\cdot\\sin\\theta_i=n\\sin\\theta_t$，反射 $39.1\\%$；行列式恒为 $1$。",
		"Prices range from $100 to $200 per seat, or $100/$200 tier, and `$1\\cdot x$` stays code.",
		"```python",
		"x = \"$1\\cdot y$\"",
		"```",
	}, "\n")
	got := normalizeDigitLeadingInlineMath(in)
	for _, want := range []string{
		`\(1\cdot\sin\theta_i=n\sin\theta_t\)`,
		`\(39.1\%\)`,
		`\(1\)`,
		`Prices range from $100 to $200 per seat, or $100/$200 tier`,
		"`$1\\cdot x$`",
		`x = "$1\cdot y$"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in normalized output, got:\n%s", want, got)
		}
	}
}

func TestReadexGalleryProvenanceAndInPlaceUpdateAction(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	defer e.s.closeReadex()

	ct.Resize(1280, 720)
	e.s.openModuleBoardPage(readexModuleID, readexPageID)
	settle(ct)

	// 1. Single seeded showcase workspace clearly identifies itself as a Built-in Sample ("内置示例") and renders "← 精读列表 (1)" + "✦ 迭代本篇"
	ws1, _, ok := e.s.ensureActiveReadexWorkspace()
	if !ok {
		t.Fatal("expected seeded showcase workspace")
	}
	texts1 := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"← 精读列表 (1)", "内置示例", "✦ 迭代本篇"} {
		if !strings.Contains(texts1, want) {
			t.Fatalf("expected %q in Readex toolbar, got: %s", want, texts1)
		}
	}

	// 2. Create a second Readex workspace bound to active session via module action -> verify Gallery renders both with provenance!
	resCreate, err := e.s.handleReadexModuleAction(t.Context(), "create", map[string]any{
		"title":        "全反射与临界角推导",
		"doc_markdown": "# 全反射临界角\n\n当 $\\sin\\theta_c = 1/n$ 时发生全反射。",
		"lab_title":    "临界角仿真",
		"lab_source":   `<Lab title="临界角仿真"><Slider name="n" label="折射率" min="1.1" max="2.5" step="0.05" value="1.5" /><Value label="sin(θ_c)" value="1/n" digits="3" /></Lab>`,
	})
	if err != nil || !resCreate.OK {
		t.Fatalf("readex create failed: err=%v res=%+v", err, resCreate)
	}
	ws2 := resCreate.Data["workspace"].(readex.Workspace)
	settle(ct)

	// Navigate back to Gallery list (as when clicking "← 精读列表 (2)") -> verify both cards and provenance appear
	st := e.s.readexState()
	st.boardDetailOpen = false
	st.boardGalleryForced = true
	st.bumpWorkspaceRev()
	settle(ct)
	galTexts := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"2 篇精读", "全反射与临界角推导", "菲涅尔流形", "来源会话", "内置示例"} {
		if !strings.Contains(galTexts, want) {
			t.Fatalf("expected %q in Readex Gallery view, got: %s", want, galTexts)
		}
	}

	// 3. Agent updates ws2 in-place via action="update" -> verify title, Markdown, and Lab hot-refresh!
	st.activeWorkspaceID = ws2.ID
	st.boardDetailOpen = true
	st.boardGalleryForced = false
	st.bumpWorkspaceRev()
	settle(ct)

	_, err = e.s.handleReadexModuleAction(t.Context(), "update", map[string]any{
		"workspace_id": ws2.ID,
		"title":        "全反射与光纤数值孔径推导 v2",
		"doc_markdown": "# 光纤数值孔径 NA\n\n数值孔径满足 $\\mathrm{NA} = \\sqrt{n_1^2 - n_2^2}$。",
		"lab_title":    "数值孔径实验台",
		"lab_source":   `<Lab title="数值孔径实验台"><Slider name="n1" label="纤芯折射率" min="1.4" max="1.8" step="0.01" value="1.50" /><Value label="n1²" value="n1*n1" digits="2" /></Lab>`,
	})
	if err != nil {
		t.Fatalf("readex update failed: %v", err)
	}
	settle(ct)
	updatedTexts := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"全反射与光纤数值孔径推导 v2", "数值孔径实验台", "2.25"} {
		if !strings.Contains(updatedTexts, want) {
			t.Fatalf("expected in-place updated Readex workspace to show %q, got: %s", want, updatedTexts)
		}
	}
	_ = ws1
}


