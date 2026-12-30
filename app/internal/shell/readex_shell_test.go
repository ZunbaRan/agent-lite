package shell

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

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
	for _, want := range []string{"Intelligent UI", "菲涅尔流形、生态瓶折射与 AgX 色管推导", "+ 实验台", "14.15%"} {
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

	// 1. Single seeded showcase workspace clearly identifies itself as a Built-in Sample ("内置示例") and renders "← 精读列表 (1)" with the composer's "✦ 改写" mode
	ws1, _, ok := e.s.ensureActiveReadexWorkspace()
	if !ok {
		t.Fatal("expected seeded showcase workspace")
	}
	texts1 := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"← 精读列表 (1)", "内置示例", "✦ 改写"} {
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

	// 4. Tear out Intelligent UI into a standalone 1180x780 floating desktop window and dock back cleanly.
	surfaceID := "module:" + readexModuleID + "/" + readexPageID
	if err := ct.Click("弹出卡片 " + surfaceID); err != nil {
		t.Fatalf("click Intelligent UI tear-out button: %v", err)
	}
	settle(ct)
	if !e.s.IsSurfaceTornOut(surfaceID) {
		t.Fatal("expected Intelligent UI surface marked torn out")
	}
	w, h := cardSize(SurfaceFragmentID(surfaceID))
	if w != 1180 || h != 780 {
		t.Fatalf("Intelligent UI standalone window default size = %dx%d, want 1180x780", w, h)
	}
	frag := e.s.frags.byID(SurfaceFragmentID(surfaceID))
	if frag == nil {
		t.Fatal("expected open fragment for torn-out Intelligent UI")
	}
	ft := ui.NewTester(frag.view, float32(w), float32(h))
	settle(ft)
	fragTxt := strings.Join(ft.Texts(), " | ")
	for _, want := range []string{"Intelligent UI", "全反射与光纤数值孔径推导 v2", "数值孔径实验台"} {
		if !strings.Contains(fragTxt, want) {
			t.Fatalf("torn-out Intelligent UI window missing %q; got: %s", want, fragTxt)
		}
	}
	if err := ct.Click("放回看板 " + surfaceID); err != nil {
		t.Fatalf("click dock-back button on Board: %v", err)
	}
	settle(ct)
	if e.s.IsSurfaceTornOut(surfaceID) {
		t.Fatal("expected Intelligent UI docked back into Board")
	}
	_ = ws1
}

const readexUXLabSource = `<Lab id="osc" title="振子实验台">
  <Slider name="g" label="阻尼" min="0" max="2" step="0.1" value="0.5" />
  <Slider name="w" label="频率" min="1" max="10" step="1" value="4" />
  <Value label="乘积" value="g * w" digits="2" />
  <Callout when="g >= 1" anchor="临界阻尼" tone="warning">进入临界与过阻尼区（g={g}）</Callout>
</Lab>`

// openReadexUXWorkspace opens a small workspace with one lab on the Board.
func openReadexUXWorkspace(t *testing.T) (*env, *ui.Tester, readex.Workspace, readex.LabTab) {
	t.Helper()
	e, ct := setupWorkbenchTestEnv(t)
	t.Cleanup(e.s.closeReadex)
	e.s.backendFactory = func(string, string, string) (agent.Backend, error) { return agent.NewFake(), nil }
	ct.Resize(1280, 760)

	doc := "# 阻尼振子\n\n振幅按指数衰减，见 [强阻尼](lab://set?g=1.5&w=6)。\n\n" +
		strings.Repeat("能量逐周期耗散，包络线随时间下降。\n\n", 30) +
		"## 二、临界阻尼\n\n临界阻尼时系统最快回到平衡。\n\n" +
		strings.Repeat("此后不再振荡，只剩单调衰减。\n\n", 30)
	svc := e.s.ReadexService()
	ws, err := svc.CreateWorkspace(readex.Workspace{Title: "阻尼振子", DocTitle: "阻尼振子", DocMarkdown: doc, LayoutMode: readex.LayoutSplit})
	if err != nil {
		t.Fatal(err)
	}
	tab, err := svc.UpsertLabTab(readex.LabTab{WorkspaceID: ws.ID, Title: "振子实验台", Source: readexUXLabSource})
	if err != nil {
		t.Fatal(err)
	}
	if ws, err = svc.SetWorkspaceLayout(ws.ID, readex.LayoutSplit, tab.ID); err != nil {
		t.Fatal(err)
	}
	st := e.s.readexState()
	st.activeWorkspaceID, st.boardDetailOpen = ws.ID, true
	e.s.openModuleBoardPage(readexModuleID, readexPageID)
	settle(ct)
	return e, ct, ws, tab
}

func mustFind(t *testing.T, ct *ui.Tester, label string) ui.Rect {
	t.Helper()
	r, ok := ct.Find(label)
	if !ok {
		t.Fatalf("%q is not shown; texts: %s", label, strings.Join(ct.Texts(), " | "))
	}
	return r
}

func dragBy(ct *ui.Tester, from ui.Point, dx, dy float32) {
	ct.PressButton(from, 0, 1)
	ct.MoveTo(ui.Point{X: from.X + dx/2, Y: from.Y + dy/2})
	ct.MoveTo(ui.Point{X: from.X + dx, Y: from.Y + dy})
	ct.ReleaseButton(ui.Point{X: from.X + dx, Y: from.Y + dy}, 0)
	settle(ct)
}

func onlyReadexCard(t *testing.T, e *env, wsID string) readex.FollowUpCard {
	t.Helper()
	cards, err := e.s.ReadexService().ListCards(wsID)
	if err != nil || len(cards) != 1 {
		t.Fatalf("want 1 card, got %d (err=%v)", len(cards), err)
	}
	return cards[0]
}

func readexCardByID(t *testing.T, e *env, id string) readex.FollowUpCard {
	t.Helper()
	c, err := e.s.ReadexService().GetCard(id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func setReadexLabValue(e *env, ws readex.Workspace, tab readex.LabTab, name string, v float64) *uilab.LabInstance {
	inst := e.s.readexLabInstance(ws.ID, tab)
	inst.SetValue(name, uilab.NumberValue(v))
	e.s.readexState().bumpLabSignal(inst.Key, false)
	return inst
}

func TestReadexComposerAttachesLiveLabValues(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)
	if ct.HasText("🎛") || !ct.HasText("+ 附带实验参数") {
		t.Fatal("untouched lab values must not be attached")
	}

	setReadexLabValue(e, ws, tab, "g", 0.8)
	settle(ct)
	if !ct.HasText("🎛 g=0.8") {
		t.Fatalf("moving a slider should attach its values: %s", strings.Join(ct.Texts(), " | "))
	}
	setReadexLabValue(e, ws, tab, "g", 1.1)
	settle(ct)
	if !ct.HasText("🎛 g=1.1") {
		t.Fatal("the attached chip should follow the slider")
	}
	mustClick(t, ct, "不附带实验参数")
	setReadexLabValue(e, ws, tab, "g", 1.2)
	settle(ct)
	if ct.HasText("🎛") {
		t.Fatal("a detached chip must stay off for this draft")
	}
	mustClick(t, ct, "+ 附带实验参数")

	e.s.setStr("rx:composer:"+ws.ID, nil, "为什么衰减变快了？")
	settle(ct)
	mustClick(t, ct, "发送 ↵")
	card := onlyReadexCard(t, e, ws.ID)
	if card.Placement != readex.PlacementDocked || card.SourceKind != readex.SourceParams || card.SnapshotID == "" {
		t.Fatalf("want a docked card with a snapshot, got %+v", card)
	}
	snap, err := e.s.ReadexService().GetSnapshot(card.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	if vals, _ := snap.Values(); vals["g"] != 1.2 {
		t.Fatalf("snapshot should hold the values asked at, got %v", vals)
	}
}

func TestReadexComposerRewritesInPlaceAndUndoRestoresLab(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)
	svc := e.s.ReadexService()
	inst := setReadexLabValue(e, ws, tab, "g", 1.4)
	e.s.scheduleSaveWorkspaceLabValues(tab.ID, inst) // still pending when the rewrite is sent
	view := e.s.console.view

	mustClick(t, ct, "改写模式")
	if !ct.HasText("↗ 去会话") || ct.HasText("🎛") {
		t.Fatal("rewrite mode should offer the chat and drop the lab chip")
	}
	e.s.setStr("rx:composer:"+ws.ID, nil, "补充过阻尼的情形")
	settle(ct)
	mustClick(t, ct, "开始改写 ↵")
	if e.s.console.view != view {
		t.Fatalf("a rewrite must not leave the page: view %q -> %q", view, e.s.console.view)
	}
	if ct.HasText("↗ 去会话") {
		t.Fatal("the composer should go back to asking after a rewrite")
	}
	if cards, _ := svc.ListCards(ws.ID); len(cards) != 0 {
		t.Fatalf("a rewrite is not a question, got %d cards", len(cards))
	}
	if revs, _ := svc.ListRevisions(ws.ID); len(revs) != 1 {
		t.Fatalf("want 1 revision saved before the rewrite, got %d", len(revs))
	}

	if _, err := e.s.handleReadexModuleAction(t.Context(), "update", map[string]any{
		"workspace_id": ws.ID,
		"doc_markdown": "# 新正文\n\n过阻尼时没有振荡。",
		"lab_source":   strings.Replace(readexUXLabSource, "乘积", "新读数", 1),
	}); err != nil {
		t.Fatal(err)
	}
	setReadexLabValue(e, ws, tab, "g", 0.1)
	settle(ct)
	if !ct.HasText("过阻尼时没有振荡") {
		t.Fatal("the rewrite should show in place")
	}
	if ct.HasText("↶ 撤销") {
		t.Fatal("destructive undo button must be replaced by version selector")
	}

	// Open version selector at v2 and switch back to v1.
	mustClick(t, ct, "切换版本 v2")
	mustClick(t, ct, "切换到 v1")
	got, err := svc.GetWorkspace(ws.ID)
	if err != nil || got.DocMarkdown != ws.DocMarkdown {
		t.Fatalf("switching to v1 should bring the v1 text back (err=%v): %q", err, truncateRunes(got.DocMarkdown, 40, "…"))
	}
	if v, _ := inst.GetValue("g"); math.Abs(v.AsFloat()-1.4) > 1e-9 {
		t.Fatalf("switching to v1 should restore the live lab to g=1.4, got %v", v.AsFloat())
	}
	if ct.HasText("新读数") {
		t.Fatal("switching to v1 should restore the v1 lab source")
	}
	if !ct.HasText("v1 / v2") {
		t.Fatal("viewing an older version should show v1 / v2 in the version pill")
	}

	// Switch forward to v2 again: v2's document, lab source, and live slider value (g=0.1) are preserved!
	mustClick(t, ct, "切换版本 v1")
	mustClick(t, ct, "切换到 v2")
	gotV2, err := svc.GetWorkspace(ws.ID)
	if err != nil || !strings.Contains(gotV2.DocMarkdown, "过阻尼时没有振荡") {
		t.Fatalf("switching back to v2 should preserve v2 text (err=%v): %q", err, gotV2.DocMarkdown)
	}
	if !ct.HasText("新读数") {
		t.Fatal("switching back to v2 should preserve v2 lab source")
	}
	if v, _ := inst.GetValue("g"); math.Abs(v.AsFloat()-0.1) > 1e-9 {
		t.Fatalf("switching back to v2 should preserve v2 live slider g=0.1, got %v", v.AsFloat())
	}
}

func TestReadexSelectionPopoverPinsCardToPassage(t *testing.T) {
	e, ct, ws, _ := openReadexUXWorkspace(t)
	scroll := e.s.consoleScrollState("rx-doc:" + ws.ID)
	scroll.ScrollTo(0, 200)
	settle(ct)

	const passage = "能量逐周期耗散，包络线随时间下降。"
	stage := mustFind(t, ct, "拖动调整左右分栏，双击复原") // the divider starts at the same Y as the text
	var mid ui.Point
	for _, a := range ct.AccessAll() { // a paragraph well inside the view
		if a.Name == passage && a.Bounds.H > 10 && a.Bounds.Y > stage.Y+150 {
			mid = ui.Point{X: a.Bounds.X + 4, Y: a.Bounds.Center().Y}
			break
		}
	}
	if mid.Y == 0 {
		t.Fatal("no paragraph in view")
	}
	ct.PressButton(mid, 0, 1)
	ct.MoveTo(ui.Point{X: mid.X + 120, Y: mid.Y})
	ct.ReleaseButton(ui.Point{X: mid.X + 120, Y: mid.Y}, 0)
	settle(ct)
	p := e.s.readexState().popoverSig.Peek()
	if p == nil || p.Kind != readex.SourceSelection || !strings.Contains(passage, p.Quote) {
		t.Fatalf("selecting text should open the question box, got %+v", p)
	}
	if want := mid.Y - stage.Y + 200; p.AnchorY > want || p.AnchorY < want-40 {
		t.Fatalf("anchor %.0f is not at the passage near %.0f", p.AnchorY, want)
	}
	if !ct.HasText("解释 ↵") {
		t.Fatalf("an empty question should offer to explain: %s", strings.Join(ct.Texts(), " | "))
	}
	ct.Type("为什么")
	settle(ct)
	if !ct.HasText("提问 ↵") || ct.HasText("解释 ↵") {
		t.Fatal("typing should land in the box and turn the button into a question")
	}
	ct.Key(0, ui.KeyEnter)
	settle(ct)
	if e.s.readexState().popoverSig.Peek() != nil {
		t.Fatal("asking should close the box")
	}
	card := onlyReadexCard(t, e, ws.ID)
	if card.Placement != readex.PlacementAnchored || card.QuoteText != p.Quote || card.AnchorY != float64(p.AnchorY) {
		t.Fatalf("want a card pinned to the passage, got %+v", card)
	}
	if got := scroll.Y(); math.Abs(float64(got-200)) > 0.5 {
		t.Fatalf("the text moved: scroll %.1f, want 200", got)
	}

	// The card follows its passage.
	e.s.focusReadexCard(ws.ID, card.ID)
	settle(ct)
	before := mustFind(t, ct, "折叠为胶囊").Y
	scroll.ScrollTo(0, 240)
	settle(ct)
	if after := mustFind(t, ct, "折叠为胶囊").Y; before-after < 1 || before-after > 41 {
		t.Fatalf("an anchored card should scroll with the text: y %.0f -> %.0f", before, after)
	}

	e.s.readexState().popoverSig.Set(&readexPopover{Scope: ws.ID, Kind: readex.SourceFormula, Quote: "x"})
	settle(ct)
	ct.Key(0, ui.KeyEscape)
	settle(ct)
	if e.s.readexState().popoverSig.Peek() != nil {
		t.Fatal("Esc should close the box")
	}
}

func TestReadexCardsDragFloatAndGoHome(t *testing.T) {
	e, ct, ws, _ := openReadexUXWorkspace(t)
	svc := e.s.ReadexService()
	docked := e.s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{Title: "停靠卡", SourceKind: readex.SourceGeneral})
	anchored := e.s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
		Title: "段落卡", SourceKind: readex.SourceSelection, QuoteText: "振幅", Placement: readex.PlacementAnchored, AnchorY: 120,
	})
	settle(ct)
	if c := readexCardByID(t, e, docked); c.State != readex.CardCollapsed {
		t.Fatalf("opening a card should fold the docked one, got %q", c.State)
	}

	// A small wobble is still a click.
	at := mustFind(t, ct, "追问卡：停靠卡").Center()
	dragBy(ct, at, 2, 1)
	if c := readexCardByID(t, e, docked); c.Placement != readex.PlacementDocked || c.State != readex.CardOpen {
		t.Fatalf("a press moving 2px should open the card in place, got %+v", c)
	}
	_, _ = svc.SetCardState(docked, readex.CardCollapsed)
	_, _ = svc.SetCardState(anchored, readex.CardCollapsed)
	e.s.readexState().bumpWorkspaceRev()
	settle(ct)

	// Pull the anchored bubble out over the lab, then open it there.
	dragBy(ct, mustFind(t, ct, "追问卡：段落卡").Center(), -770, 160)
	c := readexCardByID(t, e, anchored)
	if c.Placement != readex.PlacementFloating || c.State != readex.CardCollapsed || c.AnchorY != 120 {
		t.Fatalf("dragging should float the capsule without opening it, got %+v", c)
	}
	if r := mustFind(t, ct, "追问卡：段落卡"); r.X > mustFind(t, ct, "拖动调整左右分栏，双击复原").X {
		t.Fatalf("the capsule should show over the lab, got x=%.0f", r.X)
	}
	mustClick(t, ct, "追问卡：段落卡")
	if c = readexCardByID(t, e, anchored); c.State != readex.CardOpen {
		t.Fatal("a floating capsule should open on click")
	}

	// Opening another card leaves the floating one open.
	mustClick(t, ct, "追问卡：停靠卡")
	if c = readexCardByID(t, e, anchored); c.State != readex.CardOpen {
		t.Fatal("a floating card must not fold when another opens")
	}

	// Drag the open card by its header; double-click sends it back.
	head := mustFind(t, ct, "收回原处")
	grip := ui.Point{X: head.X - 20, Y: head.Center().Y}
	was := c
	dragBy(ct, grip, 50, -30)
	if c = readexCardByID(t, e, anchored); math.Abs(c.FloatX-was.FloatX-50) > 1.5 || math.Abs(c.FloatY-was.FloatY+30) > 1.5 {
		t.Fatalf("header drag moved (%.0f,%.0f) -> (%.0f,%.0f), want +50,-30", was.FloatX, was.FloatY, c.FloatX, c.FloatY)
	}
	head = mustFind(t, ct, "收回原处")
	grip = ui.Point{X: head.X - 20, Y: head.Center().Y}
	ct.ClickCount(grip, 1)
	ct.ClickCount(grip, 2)
	settle(ct)
	if c = readexCardByID(t, e, anchored); c.Placement != readex.PlacementAnchored || c.AnchorY != 120 {
		t.Fatalf("double-click should put the card back beside its passage, got %+v", c)
	}
}

func TestReadexLabLinkAppliesAndRestores(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)
	inst := setReadexLabValue(e, ws, tab, "g", 0.3)
	want := func(g, w float64) {
		t.Helper()
		gv, _ := inst.GetValue("g")
		wv, _ := inst.GetValue("w")
		if math.Abs(gv.AsFloat()-g) > 1e-9 || math.Abs(wv.AsFloat()-w) > 1e-9 {
			t.Fatalf("lab is at g=%v w=%v, want %v and %v", gv.AsFloat(), wv.AsFloat(), g, w)
		}
	}
	settle(ct)
	link, ok := ct.AccessByRole(ui.RoleLink, "强阻尼")
	if !ok {
		t.Fatal("the lab link is not shown as a link")
	}
	ct.ClickAt(link.Bounds.Center())
	settle(ct)
	want(1.5, 6)
	if !ct.HasText("已应用文中实验参数") {
		t.Fatal("following a lab link should offer to restore")
	}
	mustClick(t, ct, "还原刚才参数")
	want(0.3, 4)
	if ct.HasText("已应用文中实验参数") {
		t.Fatal("restoring should clear the bar")
	}

	// A link naming another lab opens it before setting its values.
	other, err := e.s.ReadexService().UpsertLabTab(readex.LabTab{
		WorkspaceID: ws.ID, Title: "第二实验台", Order: 1,
		Source: `<Lab id="second" title="第二实验台"><Slider name="k" label="系数" min="0" max="9" step="1" value="1" /></Lab>`,
	})
	if err != nil {
		t.Fatal(err)
	}
	v := e.s.newReadexPane(ws, []readex.LabTab{tab, other}, spatialScope{s: e.s})
	v.followLabLink("lab://second/set?k=7")
	settle(ct)
	if got, _ := e.s.ReadexService().GetWorkspace(ws.ID); got.ActiveLabID != other.ID {
		t.Fatalf("active lab is %q, want the linked one %q", got.ActiveLabID, other.ID)
	}
	if k, _ := e.s.readexLabInstance(ws.ID, other).GetValue("k"); k.AsFloat() != 7 {
		t.Fatalf("k=%v, want 7", k.AsFloat())
	}
}

func TestReadexDividerSnapsAndRestores(t *testing.T) {
	e, ct, ws, _ := openReadexUXWorkspace(t)
	layout := func() string {
		got, err := e.s.ReadexService().GetWorkspace(ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.LayoutMode
	}
	const divider = "拖动调整左右分栏，双击复原"
	first := mustFind(t, ct, divider)
	dragBy(ct, first.Center(), 100, 0)
	moved := mustFind(t, ct, divider)
	if math.Abs(float64(moved.X-first.X-100)) > 1.5 || layout() != readex.LayoutSplit {
		t.Fatalf("divider moved %.0f, want 100; layout %q", moved.X-first.X, layout())
	}
	ct.ClickCount(moved.Center(), 2)
	settle(ct)
	if back := mustFind(t, ct, divider); math.Abs(float64(back.X-first.X)) > 1.5 {
		t.Fatalf("double-click should restore the split: x %.0f, want %.0f", back.X, first.X)
	}

	dragBy(ct, first.Center(), -500, 0)
	if layout() != readex.LayoutReading || ct.HasText("乘积") {
		t.Fatalf("dragging to the left edge should fold the lab, layout %q", layout())
	}
	mustClick(t, ct, "恢复双栏：显示实验台")
	if back := mustFind(t, ct, divider); layout() != readex.LayoutSplit || math.Abs(float64(back.X-first.X)) > 1.5 {
		t.Fatalf("restoring gives layout %q, divider at %.0f, want %.0f", layout(), back.X, first.X)
	}
	dragBy(ct, first.Center(), 650, 0)
	if layout() != readex.LayoutLab || ct.HasText("能量逐周期耗散") {
		t.Fatalf("dragging to the right edge should fold the text, layout %q", layout())
	}
	if !ct.HasText("改写模式") {
		t.Fatal("the composer should move under the lab")
	}
}

func TestReadexReadingPaneFullWidthUntilAnchored(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)
	svc := e.s.ReadexService()
	st := e.s.readexState()

	// A paragraph long enough to wrap fills the column, so it measures it.
	passage := strings.Repeat("能量逐周期耗散包络线随时间下降", 20)
	if _, err := svc.UpdateWorkspaceDoc(ws.ID, ws.DocTitle, passage+"\n\n"+ws.DocMarkdown, "", ""); err != nil {
		t.Fatal(err)
	}
	prose := func() ui.Rect {
		t.Helper()
		var widest ui.Rect
		for _, a := range ct.AccessAll() {
			if a.Name == passage && a.Bounds.W > widest.W {
				widest = a.Bounds
			}
		}
		if widest.W == 0 {
			t.Fatalf("the long paragraph is not shown; texts: %s", strings.Join(ct.Texts(), " | "))
		}
		return widest
	}
	rightGap := func(windowW float32) float32 {
		r := prose()
		return windowW - r.X - r.W
	}

	// The lab's callout names a section: only the thin tick lane is kept.
	st.bumpWorkspaceRev()
	settle(ct)
	withTicks := rightGap(1280)
	if withTicks > 90 {
		t.Fatalf("text without anchored cards leaves %.0fpx on its right", withTicks)
	}
	hasTicks := func() bool {
		return e.s.newReadexPane(ws, []readex.LabTab{tab}, spatialScope{s: e.s}).railHasTicks()
	}
	if !hasTicks() {
		t.Fatal("a callout that names a section needs the tick lane")
	}

	// Without such a callout there is no lane either.
	tab.Source = strings.Replace(tab.Source, ` anchor="临界阻尼"`, "", 1)
	if _, err := svc.UpsertLabTab(tab); err != nil {
		t.Fatal(err)
	}
	st.bumpWorkspaceRev()
	settle(ct)
	full := prose()
	if got := rightGap(1280); hasTicks() || got > withTicks+1 {
		t.Fatalf("an empty rail should take no room: gap %.0f, with ticks %.0f", got, withTicks)
	}

	card, err := svc.CreateCard(readex.FollowUpCard{
		WorkspaceID: ws.ID, Title: "段落卡", SourceKind: readex.SourceSelection, QuoteText: "振幅",
		State: readex.CardCollapsed, Placement: readex.PlacementAnchored, AnchorY: 120,
	})
	if err != nil {
		t.Fatal(err)
	}
	st.bumpWorkspaceRev()
	settle(ct)
	label := "追问卡：" + card.Title
	if r := mustFind(t, ct, label); r.W > 30 {
		t.Fatalf("a narrow pane should show a bubble, got one %.0fpx wide", r.W)
	}
	if lost := full.W - prose().W; lost > 50 {
		t.Fatalf("a bubble took %.0fpx from the text", lost)
	}

	ct.Resize(1680, 820)
	settle(ct)
	capsule, text := mustFind(t, ct, label), prose()
	if capsule.W < 150 {
		t.Fatalf("a wide pane should show a capsule, got one %.0fpx wide", capsule.W)
	}
	if text.W < 650 {
		t.Fatalf("the text is %.0fpx wide beside a capsule, want at least 650", text.W)
	}
	if text.X+text.W > capsule.X+1 {
		t.Fatalf("the text ends at %.0f, under the capsule at %.0f", text.X+text.W, capsule.X)
	}

	// An open card lies over the text, which gets the margin back.
	if _, err := svc.SetCardState(card.ID, readex.CardOpen); err != nil {
		t.Fatal(err)
	}
	st.bumpWorkspaceRev()
	settle(ct)
	if got := prose().W; got < text.W+100 {
		t.Fatalf("with no resting card the text should widen: %.0f -> %.0f", text.W, got)
	}
}

func TestReadexTopBarShowsRewriteBeforeSessionRuns(t *testing.T) {
	e, ct, ws, _ := openReadexUXWorkspace(t)
	const label = "正在迭代本篇"
	if ct.HasText(label) {
		t.Fatal("nothing is being rewritten yet")
	}
	e.s.beginReadexHandoff(ws.ID)
	settle(ct)
	if !ct.HasText(label) {
		t.Fatalf("a sent rewrite should show in the top bar: %s", strings.Join(ct.Texts(), " | "))
	}
	st := e.s.readexState()
	if !st.endWorkspaceHandoff(ws.ID) || st.isWorkspaceIterating(ws.ID) {
		t.Fatal("ending the handoff should clear it")
	}
	st.handoffSig.Set(st.handoffSig.Peek() + 1)
	settle(ct)
	if ct.HasText(label) {
		t.Fatal("the top bar should settle once the handoff is over")
	}
}

func TestReadexCalloutJumpShowsHeading(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)
	scroll := e.s.consoleScrollState("rx-doc:" + ws.ID)
	if ct.HasText("进入临界与过阻尼区") {
		t.Fatal("conditional callout must stay hidden while g < 1")
	}
	setReadexLabValue(e, ws, tab, "g", 1.2)
	settle(ct)
	if !ct.HasText("进入临界与过阻尼区（g=1.2）") {
		t.Fatalf("conditional callout should appear live when g crosses 1: %s", strings.Join(ct.Texts(), " | "))
	}
	mustClick(t, ct, uilab.CalloutJumpLabel+" 临界阻尼")
	if scroll.Y() < 200 {
		t.Fatalf("a callout should scroll to its heading, Y=%.0f", scroll.Y())
	}
	if h := mustFind(t, ct, "二、临界阻尼"); h.Y < 0 || h.Y > 400 {
		t.Fatalf("heading at y=%.0f, want it in view", h.Y)
	}
}

func TestReadexCardInsightGoesBackIntoWorkspace(t *testing.T) {
	e, ct, ws, tab := openReadexUXWorkspace(t)
	inst := setReadexLabValue(e, ws, tab, "g", 0.7)
	id := e.s.spawnReadexParamCard(ws, tab, inst.Snapshot(), "")
	settle(ct)
	if ct.HasText("✦ 并入本篇") {
		t.Fatal("there is nothing to merge before the first answer")
	}
	card := readexCardByID(t, e, id)
	if e.s.sess.cache[card.SessionID] == nil {
		e.s.sess.cache[card.SessionID] = &cachedChatState{}
	}
	e.s.sess.cache[card.SessionID].msgs = append(e.s.sess.cache[card.SessionID].msgs,
		&message{id: 9000, role: roleUser, text: "为什么衰减", done: true},
		&message{id: 9001, role: roleAgent, text: "因为能量耗散。", done: true},
	)
	e.s.notifyReadexCardSessionEvent(card.SessionID)
	settle(ct)

	mustClick(t, ct, "存为预设")
	got, err := e.s.ReadexService().GetLabTab(tab.ID)
	if err != nil {
		t.Fatal(err)
	}
	c := uilab.Compile(got.Source, false)
	if len(c.Presets) != 1 || len(c.Controls) != 2 {
		t.Fatalf("want the lab with 1 preset, got %d presets, %d controls:\n%s", len(c.Presets), len(c.Controls), got.Source)
	}
	inst.SetValue("g", uilab.NumberValue(0.1))
	e.s.readexLabInstance(ws.ID, got).ApplyPreset(c.Presets[0])
	if v, _ := inst.GetValue("g"); math.Abs(v.AsFloat()-0.7) > 1e-9 {
		t.Fatalf("the preset should bring back g=0.7, got %v", v.AsFloat())
	}

	mustClick(t, ct, "✦ 并入本篇")
	if !readexCardByID(t, e, id).WrittenIn || !ct.HasText("✓ 已并入") {
		t.Fatal("merging should mark the card")
	}
	if revs, _ := e.s.ReadexService().ListRevisions(ws.ID); len(revs) != 2 {
		t.Fatalf("want a revision for the preset and one for the merge, got %d", len(revs))
	}
}

func TestReadexDocHelpers(t *testing.T) {
	ws := readex.Workspace{Title: "阻尼 振子", DocTitle: "别名", DocMarkdown: "# 阻尼振子\n\n正文"}
	if got := readexDocBody(ws); got != "正文" {
		t.Errorf("a heading repeating the title should go, got %q", got)
	}
	ws.DocMarkdown = "# 阻尼振子的能量\n\n正文"
	if got := readexDocBody(ws); got != ws.DocMarkdown {
		t.Errorf("a heading saying more must stay, got %q", got)
	}

	heads := []string{"一、内积", "二、收敛界与 AgX 色管", "Results"}
	for anchor, want := range map[string]int{"#results": 2, "收敛界与AgX色管": 1, "一、内积（引言）": 0, "没有": -1, "": -1} {
		if got := matchReadexHeading(heads, anchor); got != want {
			t.Errorf("anchor %q -> %d, want %d", anchor, got, want)
		}
	}

	tops := readexCapsuleTops([]float32{10, 12, 200}, 40)
	if tops[0] != 10 || tops[1] != 50 || tops[2] != 200 {
		t.Errorf("capsules at %v", tops)
	}
	for _, c := range []struct{ y, want float32 }{{100, 100}, {450, 192}, {500, 192}, {520, 212}} {
		if got := readexOpenCardTop(c.y, 300, 500); got != c.want {
			t.Errorf("open card for a passage at %v sits at %v, want %v", c.y, got, c.want)
		}
	}
}

func TestReadexFloatingCardDragAndResizeZeroWorkspaceRebuilds(t *testing.T) {
	e, ct, ws, _ := openReadexUXWorkspace(t)
	svc := e.s.ReadexService()

	id := e.s.spawnReadexFollowUpCard(ws, readexCardSpawnSpec{
		Title:      "每月定投是什么意思呢",
		SourceKind: readex.SourceSelection,
		QuoteText:  "振幅",
		Placement:  readex.PlacementFloating,
	})
	_, err := svc.SetCardPlacement(id, readex.PlacementFloating, 180, 90, 120)
	if err != nil {
		t.Fatal(err)
	}
	st := e.s.readexState()
	st.bumpWorkspaceRev()
	settle(ct)

	// 1. Dragging an already-floating open card MUST NOT bump wsRevSig (which
	// previously rebuilt the workspace and collapsed card height to 90px for 1 frame).
	revBeforeDrag := st.wsRevSig.Peek()
	head := mustFind(t, ct, "收回原处")
	grip := ui.Point{X: head.X - 24, Y: head.Center().Y}
	beforeCard := readexCardByID(t, e, id)
	dragBy(ct, grip, 64, 42)
	settle(ct)

	if gotRev := st.wsRevSig.Peek(); gotRev != revBeforeDrag {
		t.Fatalf("dragging an already-floating card must NOT trigger wsRevSig rebuild (flash regression): %d -> %d", revBeforeDrag, gotRev)
	}
	afterDrag := readexCardByID(t, e, id)
	if math.Abs(afterDrag.FloatX-(beforeCard.FloatX+64)) > 2 || math.Abs(afterDrag.FloatY-(beforeCard.FloatY+42)) > 2 {
		t.Fatalf("expected floating card dragged by (+64,+42) from (%.0f,%.0f), got (%.0f,%.0f)",
			beforeCard.FloatX, beforeCard.FloatY, afterDrag.FloatX, afterDrag.FloatY)
	}

	// 2. Stretching via the bottom-right resize handle widens and heightens the
	// floating card live with ZERO wsRevSig rebuilds and persists FloatW/FloatH.
	rszHandle := mustFind(t, ct, "调整卡片尺寸")
	revBeforeResize := st.wsRevSig.Peek()
	dragBy(ct, rszHandle.Center(), 140, 110)
	settle(ct)

	if gotRev := st.wsRevSig.Peek(); gotRev != revBeforeResize {
		t.Fatalf("resizing floating card must NOT trigger wsRevSig rebuild: %d -> %d", revBeforeResize, gotRev)
	}
	afterResize := readexCardByID(t, e, id)
	if afterResize.FloatW < float64(readexCardDefaultW)+120 || afterResize.FloatH < 260 {
		t.Fatalf("expected stretched FloatW >= %.0f and FloatH >= 260 persisted in SQLite, got FloatW=%.1f FloatH=%.1f",
			readexCardDefaultW+120, afterResize.FloatW, afterResize.FloatH)
	}

	// 3. Double-clicking the bottom-right resize grip resets custom W/H back to auto-fit (0, 0).
	rszHandle2 := mustFind(t, ct, "调整卡片尺寸")
	ct.ClickCount(rszHandle2.Center(), 1)
	ct.ClickCount(rszHandle2.Center(), 2)
	settle(ct)
	afterReset := readexCardByID(t, e, id)
	if afterReset.FloatW != 0 || afterReset.FloatH != 0 {
		t.Fatalf("expected double-click on resize grip to reset FloatW/FloatH to 0, got %.1fx%.1f",
			afterReset.FloatW, afterReset.FloatH)
	}
	if writes := ct.OwnedWrites(); len(writes) > 0 {
		t.Fatalf("unexpected signal writes during component body/effect: %v", writes)
	}
}

func TestReadexFollowUpCardForksColdWorkbenchParentAfterRestart(t *testing.T) {
	e, ct := setupWorkbenchTestEnv(t)
	defer e.s.closeReadex()

	tmpDir := t.TempDir()
	parentFile := filepath.Join(tmpDir, "wb-cold-parent.jsonl")
	parentJSONL := strings.Join([]string{
		`{"type":"session","version":3,"id":"01a2c4ff-3ea7-7842-93bb-ddcb25339bb6","timestamp":"2026-12-30T03:29:51Z","cwd":"/tmp"}`,
		`{"type":"message","id":"u1000001","parentId":null,"timestamp":"2026-12-30T03:29:55Z","message":{"role":"user","content":"美股怎么入门"}}`,
		`{"type":"message","id":"984190d4","parentId":"u1000001","timestamp":"2026-12-30T03:29:59Z","message":{"role":"assistant","content":[{"type":"text","text":"先弄清楚合规渠道"}]}}`,
		`{"type":"message","id":"u2000002","parentId":"984190d4","timestamp":"2026-12-30T03:35:00Z","message":{"role":"user","content":"后续另一轮问题"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(parentFile, []byte(parentJSONL), 0o600); err != nil {
		t.Fatalf("write parent jsonl: %v", err)
	}

	// Configure multi-session backendFactory whose fresh runtimes are unbound
	// (mimicking a fresh pigo.Backend before SwitchSession is called).
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		return newMockRichBackend(sessID, sDir), nil
	}

	const coldParentID = "wb-cold-restart"
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:             coldParentID,
		Kind:           "workbench",
		RuntimeProfile: "workbench",
		Title:          "工作台会话 1",
		SessionFile:    parentFile,
		WorkDir:        tmpDir,
		CreatedAt:      time.Now(),
		UpdatedAt:      time.Now(),
	})

	svc := e.s.ReadexService()
	ws, err := svc.CreateWorkspace(readex.Workspace{
		Title:         "美股入门测算台",
		DocTitle:      "美股入门测算台",
		DocMarkdown:   "# 美股入门\n\n场外 QDII 指数基金与跨境理财通。",
		BaseSessionID: coldParentID,
		BaseEntryID:   "984190d4",
		LayoutMode:    readex.LayoutSplit,
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	st := e.s.readexState()
	st.activeWorkspaceID = ws.ID
	st.boardDetailOpen = true
	st.boardGalleryForced = false
	st.bumpWorkspaceRev()
	e.s.openModuleBoardPage(readexModuleID, readexPageID)
	settle(ct)

	// 1. Cold parent session (never opened since app restart): asking a follow-up
	// question in Readex must fork parentFile at "984190d4" directly from disk
	// without spawning an unbound parent runtime or showing a fork failure notice.
	e.s.setStr("rx:composer:"+ws.ID, nil, "拥有香港身份证怎么开美股账户？")
	settle(ct)
	mustClick(t, ct, "发送 ↵")
	settle(ct)

	if ct.HasText("继承父会话上下文失败") || ct.HasText("not found") {
		t.Fatalf("cold parent session fork must not show failure banner; texts: %s", strings.Join(ct.Texts(), " | "))
	}
	if e.s.hasDedicatedRuntime(coldParentID) {
		t.Fatalf("cold parent session should fork directly from disk without spawning an idle unbound parent runtime")
	}
	card1 := onlyReadexCard(t, e, ws.ID)
	childRec1 := e.s.sessionByID(card1.SessionID)
	if childRec1 == nil || childRec1.SessionFile == "" {
		t.Fatalf("expected forked child SessionFile on card1, got %+v", childRec1)
	}
	raw1, err := os.ReadFile(childRec1.SessionFile)
	if err != nil {
		t.Fatalf("read forked child1 jsonl: %v", err)
	}
	if !strings.Contains(string(raw1), `"id":"984190d4"`) || strings.Contains(string(raw1), `"id":"u2000002"`) {
		t.Fatalf("expected child1 jsonl branched at 984190d4 (excluding later u2000002), got:\n%s", string(raw1))
	}

	// 2. Even if an unbound runtime was already spawned for coldParentID (before
	// SwitchSession bound parentFile), forking still reads parentFile on disk!
	_ = e.s.backendForSession(coldParentID)
	childRec2, err := e.s.forkChildSession(childForkSpec{
		ParentID:          coldParentID,
		FromEntryID:       "984190d4",
		Title:             "Unbound Runtime Fallback",
		Surface:           "readex",
		ReadexWorkspaceID: ws.ID,
	})
	if err != nil || childRec2 == nil {
		t.Fatalf("forkChildSession with unbound runtime failed: %v", err)
	}
	if msgs := e.s.sess.cache[childRec2.ID].msgs; len(msgs) != 0 {
		t.Fatalf("expected zero error notices on child2, got %+v", msgs[0])
	}
	raw2, err := os.ReadFile(childRec2.SessionFile)
	if err != nil || !strings.Contains(string(raw2), `"id":"984190d4"`) {
		t.Fatalf("expected child2 jsonl to inherit 984190d4 from disk, err=%v", err)
	}

	// 3. Stale/rotated BaseEntryID gracefully falls back to parent's current leaf ("u2000002").
	childRec3, err := e.s.forkChildSession(childForkSpec{
		ParentID:          coldParentID,
		FromEntryID:       "rotated-away-entry",
		Title:             "Rotated Entry Leaf Fallback",
		Surface:           "readex",
		ReadexWorkspaceID: ws.ID,
	})
	if err != nil || childRec3 == nil {
		t.Fatalf("forkChildSession with rotated entry failed: %v", err)
	}
	raw3, err := os.ReadFile(childRec3.SessionFile)
	if err != nil || !strings.Contains(string(raw3), `"id":"u2000002"`) {
		t.Fatalf("expected stale entry fallback to inherit parent current leaf u2000002, err=%v", err)
	}
}
