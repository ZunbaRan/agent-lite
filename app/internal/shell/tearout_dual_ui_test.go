package shell

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/modules/oabridge/canvascore"
	"agentlite/internal/modules/oabridge/designcore"
	"agentlite/internal/modules/oabridge/sheetscore"
	"agentlite/internal/modules/oabridge/slidescore"
	"agentlite/internal/modules/oabridge/wbcore"
	"agentlite/internal/readex"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func TestMobileAppSettingsDrillDownAndSpatialCompactShells(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	s := e.s
	s.mcpStore = sysmgr.NewMCPStore(t.TempDir())
	_ = s.mcpStore.Upsert(sysmgr.MCPServer{Name: "figma-dev", Command: "npx", Args: []string{"-y", "figma-mcp"}, Exposure: "direct"})

	// 1. All 19 Settings tabs tear out as 400x640 smartphone-app cards with zero "查看单项设置" clutter.
	if len(canonicalSettingsCategories) != 19 {
		t.Fatalf("expected 19 canonical settings tabs, got %d", len(canonicalSettingsCategories))
	}
	for _, cat := range canonicalSettingsCategories {
		sid := "settings:" + cat
		w, h := surfaceDefaultSize(sid)
		if w != 400 || h != 640 {
			t.Fatalf("settings tab %q size = %dx%d, want 400x640", sid, w, h)
		}
	}

	// Tear out settings:mcp at 400x640: verify mobile List -> Detail drill-down with card-local "← 返回列表"
	// and verify Board's mcpSelectedName is NOT mutated by tapping inside the card.
	iaExt(s).mcpSelectedName = "lite"
	mcpFrag, err := s.TearOutSurface("settings:mcp")
	if err != nil {
		t.Fatalf("TearOutSurface(settings:mcp): %v", err)
	}
	mt := ui.NewTester(mcpFrag.view, 400, 640)
	settle(mt)
	listTexts := strings.Join(mt.Texts(), " | ")
	if strings.Contains(listTexts, "查看单项设置") {
		t.Fatalf("settings card must not show legacy '查看单项设置' button: %s", listTexts)
	}
	if !strings.Contains(listTexts, "figma-dev") || strings.Contains(listTexts, "返回列表") {
		t.Fatalf("expected initial 400px MCP card to start on List screen, got: %s", listTexts)
	}
	if err := mt.Click("figma-dev"); err != nil {
		t.Fatalf("click figma-dev in 400px MCP card: %v", err)
	}
	settle(mt)
	detTexts := strings.Join(mt.Texts(), " | ")
	if !strings.Contains(detTexts, "返回列表") || !strings.Contains(detTexts, "figma-dev") {
		t.Fatalf("expected MCP card detail drill-down with 返回列表, got: %s", detTexts)
	}
	if iaExt(s).mcpSelectedName != "lite" {
		t.Fatalf("tapping in MCP card mutated Board mcpSelectedName to %q, want 'lite'", iaExt(s).mcpSelectedName)
	}
	if err := mt.Click("← 返回列表"); err != nil {
		t.Fatalf("click ← 返回列表 in MCP card: %v", err)
	}
	settle(mt)
	if strings.Contains(strings.Join(mt.Texts(), " | "), "返回列表") {
		t.Fatalf("expected MCP card back on List screen after clicking ← 返回列表")
	}

	// 2. Per-skill draft isolation + note:<id>, session:<id>, and cross-session artifact:<id>.
	noteItem, _, err := e.data.Notes.Add("跨境牌照核查要点\n1. A类基础电信\n2. 试点外资股比", nil)
	if err != nil {
		t.Fatalf("Notes.Add: %v", err)
	}
	noteFrag, err := s.TearOutSurface("note:" + noteItem.ID)
	if err != nil {
		t.Fatalf("TearOutSurface(note:%s): %v", noteItem.ID, err)
	}
	nt := ui.NewTester(noteFrag.view, 360, 380)
	settle(nt)
	if !strings.Contains(strings.Join(nt.Texts(), " | "), "保存") {
		t.Fatalf("note:<id> card missing Save button: %s", strings.Join(nt.Texts(), " | "))
	}

	// Artifact card remains readable even after switching to another session on the Board!
	artSvc := s.artifactSvc
	if artSvc == nil {
		artSvc, err = artifact.Open(filepath.Join(t.TempDir(), "art-store"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = artSvc.Close() })
		s.SetArtifactService(artSvc)
	}
	mainSID := s.activeSessID()
	createdArt, err := artSvc.Create(artifact.CreateInput{
		SessionID: mainSID,
		Kind:      "markdown",
		Title:     "架构评审纪要.md",
		MIME:      "text/markdown",
		Content:   []byte("# 架构评审\n独立卡片跨会话保持可读"),
	})
	if err != nil {
		t.Fatalf("artSvc.Create: %v", err)
	}
	artFrag, err := s.TearOutSurface("artifact:" + createdArt.ID)
	if err != nil {
		t.Fatalf("TearOutSurface(artifact): %v", err)
	}
	_ = s.StartWorkbenchSession("WB Compact Test")
	settle(ct)
	artTester := ui.NewTester(artFrag.view, 680, 620)
	settle(artTester)
	artTexts := strings.Join(artTester.Texts(), " | ")
	if strings.Contains(artTexts, "请切回原会话") || !strings.Contains(artTexts, "架构评审") {
		t.Fatalf("expected torn-out artifact card to survive session switch; got: %s", artTexts)
	}

	// session:<id> tears out mainSID while Board stays on wbRec.ID.
	sessFrag, err := s.TearOutSurface("session:" + mainSID)
	if err != nil {
		t.Fatalf("TearOutSurface(session:%s): %v", mainSID, err)
	}
	st := ui.NewTester(sessFrag.view, 400, 540)
	settle(st)
	if len(st.Texts()) == 0 {
		t.Fatal("session:<id> card rendered empty")
	}

	// 3. Workbench 400x640 4-Tab Phone Shell ("对话 | 改动 | 终端 | 预览") when active session is Workbench.
	chatFrag, err := s.TearOutSurface("chat")
	if err != nil {
		t.Fatalf("TearOutSurface(chat) for Workbench: %v", err)
	}
	wbt := ui.NewTester(chatFrag.view, 400, 640)
	settle(wbt)
	wbTexts := strings.Join(wbt.Texts(), " | ")
	for _, wantTab := range []string{"对话", "改动", "终端", "预览"} {
		if !strings.Contains(wbTexts, wantTab) {
			t.Fatalf("expected 400x640 Workbench phone shell to show tab %q; got: %s", wantTab, wbTexts)
		}
	}

	// 4. Calendar 400x640 Phone Shell ("日程 | 里程碑 | 待办 | 纪要" + grouped milestones).
	now := e.data.Now()
	_, _ = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "牌照材料终审里程碑",
		Category: "milestone",
		StartAt:  now.Add(24 * time.Hour),
		EndAt:    now.Add(25 * time.Hour),
	})
	calFrag, err := s.TearOutSurface("calendar")
	if err != nil {
		t.Fatalf("TearOutSurface(calendar): %v", err)
	}
	calT := ui.NewTester(calFrag.view, 400, 640)
	settle(calT)
	if err := calT.Click("里程碑"); err != nil {
		t.Fatalf("click 里程碑 tab in 400x640 Calendar phone shell: %v (texts=%s)", err, strings.Join(calT.Texts(), " | "))
	}
	settle(calT)
	if !strings.Contains(strings.Join(calT.Texts(), " | "), "牌照材料终审里程碑") {
		t.Fatalf("expected milestone in 400x640 Calendar phone shell; got: %s", strings.Join(calT.Texts(), " | "))
	}

	// 5. Intelligent UI (Readex) 400x640 compact 3-tab phone shell + <Lab> & Q&A sub-block peel-outs.
	rxSvc := s.ReadexService()
	ws, err := rxSvc.CreateWorkspace(readex.Workspace{
		Title:       "电容充放电精读",
		DocTitle:    "RC 时间常数推导",
		DocMarkdown: "时间常数满足 $\\tau = R C$。",
		LayoutMode:  readex.LayoutSplit,
	})
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	labTab, err := rxSvc.UpsertLabTab(readex.LabTab{
		WorkspaceID: ws.ID,
		Title:       "RC曲线实验台",
		Source:      `<Lab title="RC曲线实验台"><Slider name="R" label="电阻 R" min={1} max={10} step={1} default={5} /><Formula label="τ" expr="R * 2" /></Lab>`,
	})
	if err != nil {
		t.Fatalf("UpsertLabTab: %v", err)
	}
	qaCard, err := rxSvc.CreateCard(readex.FollowUpCard{
		WorkspaceID: ws.ID,
		SessionID:   "rx-qa-sess-1",
		Title:       "为什么τ与电压无关",
		SourceKind:  readex.SourceFormula,
		QuoteText:   "\\tau = R C",
		State:       readex.CardOpen,
	})
	if err != nil {
		t.Fatalf("CreateCard: %v", err)
	}
	s.readexState().activeWorkspaceID = ws.ID
	s.readexState().boardDetailOpen = true

	rxFrag, err := s.TearOutSurface("module:" + readexModuleID + "/" + readexPageID)
	if err != nil {
		t.Fatalf("TearOutSurface(readex): %v", err)
	}
	rxCompact := ui.NewTester(rxFrag.view, 400, 640)
	settle(rxCompact)
	rxCompactTxt := strings.Join(rxCompact.Texts(), " | ")
	for _, want := range []string{"正文", "实验台", "追问(1)"} {
		if !strings.Contains(rxCompactTxt, want) {
			t.Fatalf("expected 400x640 Readex phone shell to render %q; got: %s", want, rxCompactTxt)
		}
	}

	labFrag, err := s.TearOutSurface("readex-lab:" + ws.ID + "#" + labTab.ID)
	if err != nil {
		t.Fatalf("TearOutSurface(readex-lab): %v", err)
	}
	labTester := ui.NewTester(labFrag.view, 480, 560)
	settle(labTester)
	if !strings.Contains(strings.Join(labTester.Texts(), " | "), "电阻 R") {
		t.Fatalf("expected torn-out readex-lab simulator controls, got: %s", strings.Join(labTester.Texts(), " | "))
	}

	qaFrag, err := s.TearOutSurface("readex-qa:" + ws.ID + "#" + qaCard.ID)
	if err != nil {
		t.Fatalf("TearOutSurface(readex-qa): %v", err)
	}
	qaTester := ui.NewTester(qaFrag.view, 400, 520)
	settle(qaTester)
	if !strings.Contains(strings.Join(qaTester.Texts(), " | "), "为什么τ与电压无关") {
		t.Fatalf("expected torn-out readex-qa card title, got: %s", strings.Join(qaTester.Texts(), " | "))
	}

	// 6. Artifacts Builder microapp:<id> & Artifacts Studio studio:<id> + studio-artboard:<id>#<board>.
	bSrv := s.ArtifactBuilderServer()
	bOpen, _, err := bSrv.CreateOrUpdate(t.Context(), appbuilder.CreateOrUpdateInput{
		SessionID: mainSID,
		Bundle: appbuilder.SourceBundle{
			Title: "汇率测算微应用",
			Entry: "App.tsx",
			Files: map[string]string{"App.tsx": `export default function App() { return <div>FX Tool</div>; }`},
		},
	})
	if err != nil {
		t.Fatalf("Builder CreateOrUpdate: %v", err)
	}
	maFrag, err := s.TearOutSurface("microapp:" + bOpen.ArtifactID)
	if err != nil {
		t.Fatalf("TearOutSurface(microapp): %v", err)
	}
	maTester := ui.NewTester(maFrag.view, 480, 640)
	settle(maTester)
	if !strings.Contains(strings.Join(maTester.Texts(), " | "), "汇率测算微应用") {
		t.Fatalf("expected torn-out microapp card to render app, got: %s", strings.Join(maTester.Texts(), " | "))
	}

	designDir := filepath.Join(t.TempDir(), "DualUIDesign")
	stSrv := s.ArtifactStudioServer()
	stOpen, err := stSrv.Open(oabridge.OpenRequest{
		Root:      designDir,
		Type:      oabridge.TypeDesign,
		Title:     "双端体验画板",
		SessionID: mainSID,
		Create:    true,
	})
	if err != nil {
		t.Fatalf("Studio Open(Create): %v", err)
	}
	oneHtml := "<!doctype html><h1>Mobile Board</h1>"
	if _, err := stSrv.WriteProjectFiles(designDir, map[string]*string{"Mobile.html": &oneHtml}); err != nil {
		t.Fatalf("WriteProjectFiles: %v", err)
	}
	stFrag, err := s.TearOutSurface("studio:" + stOpen.ID)
	if err != nil {
		t.Fatalf("TearOutSurface(studio:%s): %v", stOpen.ID, err)
	}
	stCompact := ui.NewTester(stFrag.view, 400, 640)
	settle(stCompact)
	if !strings.Contains(strings.Join(stCompact.Texts(), " | "), "al_compact=1") {
		t.Fatalf("expected 400x640 Studio card headless fallback URL to carry al_compact=1, got: %s", strings.Join(stCompact.Texts(), " | "))
	}
	// Widening the same Studio card past 768px drops al_compact=1 dynamically!
	stWide := ui.NewTester(stFrag.view, 900, 640)
	settle(stWide)
	if strings.Contains(strings.Join(stWide.Texts(), " | "), "al_compact=1") {
		t.Fatalf("expected widened 900x640 Studio card to switch out of al_compact=1, got: %s", strings.Join(stWide.Texts(), " | "))
	}

	// Single-artboard peel-out studio-artboard:<id>#Mobile.html passes al_artboard=Mobile.html.
	abFrag, err := s.TearOutSurface("studio-artboard:" + stOpen.ID + "#Mobile.html")
	if err != nil {
		t.Fatalf("TearOutSurface(studio-artboard): %v", err)
	}
	abTester := ui.NewTester(abFrag.view, 420, 680)
	settle(abTester)
	if !strings.Contains(strings.Join(abTester.Texts(), " | "), "al_artboard=Mobile.html") {
		t.Fatalf("expected studio-artboard headless fallback URL to carry al_artboard=Mobile.html, got: %s", strings.Join(abTester.Texts(), " | "))
	}

	// 7. All 5 Studio spatial web editors splice their dedicated <768px compact second UI shell cleanly.
	for name, htmlDoc := range map[string]string{
		"slides":     slidescore.EditorHTML(),
		"sheets":     sheetscore.EditorHTML(),
		"design":     designcore.EditorHTML(),
		"canvas":     canvascore.EditorHTML(),
		"whiteboard": wbcore.EditorHTML(),
	} {
		if !strings.Contains(htmlDoc, "__al_compact_css__") || !strings.Contains(htmlDoc, "__AGENTLITE_SET_COMPACT") || !strings.Contains(htmlDoc, "dataset.compact") {
			t.Fatalf("studio %s EditorHTML() missing spliced compact second UI shell hooks", name)
		}
	}
}
