package shell

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/agent"
	"agentlite/internal/capability"
	"agentlite/internal/macos"
	"agentlite/internal/mcpserver"
)

func TestWave1_DesktopGuideShowDoubleEscAutoExpireAndMCP(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangZH)

	// 1. ShowDesktopGuide fills sensible defaults (15s duration & Chinese hint).
	e.s.ShowDesktopGuide(DesktopGuideTarget{
		X:       320,
		Y:       180,
		W:       110,
		H:       38,
		Label:   "导出 PDF",
		AppName: "Keynote",
	})
	g := e.s.ActiveDesktopGuide()
	if g == nil {
		t.Fatal("expected active desktop guide after ShowDesktopGuide")
	}
	if g.Duration != defaultDesktopGuideDuration {
		t.Fatalf("default duration = %v, want %v", g.Duration, defaultDesktopGuideDuration)
	}
	if !strings.Contains(g.Hint, "双按 Esc") {
		t.Fatalf("unexpected default hint: %q", g.Hint)
	}

	// Headless desktopGuideView renders target label + hint with 0 idle frames.
	bounds, _, _, _, _ := computeDesktopGuideLayout(*g)
	gt := ui.NewTester(e.s.desktopGuideView, float32(bounds.Width), float32(bounds.Height))
	settle(gt)
	joined := strings.Join(gt.Texts(), " | ")
	if !strings.Contains(joined, "导出 PDF") || !strings.Contains(joined, "双按 Esc") {
		t.Fatalf("desktopGuideView missing guide texts: %q", joined)
	}
	if gt.FrameRequested() {
		t.Fatal("headless desktopGuideView must not request infinite idle frames when s.panel == nil")
	}

	// 2. Double-Esc state machine: single Esc does not dismiss; slow second Esc
	//    re-arms; rapid double Esc within 550ms dismisses cleanly.
	t0 := time.Date(2027, 1, 1, 10, 0, 0, 0, time.UTC)
	if e.s.handleDesktopGuideEsc(t0) {
		t.Fatal("first Esc must not dismiss guide immediately")
	}
	if e.s.ActiveDesktopGuide() == nil {
		t.Fatal("guide should remain active after single Esc")
	}
	if e.s.handleDesktopGuideEsc(t0.Add(900 * time.Millisecond)) {
		t.Fatal("slow second Esc outside 550ms window must re-arm, not dismiss")
	}
	if !e.s.handleDesktopGuideEsc(t0.Add(1150 * time.Millisecond)) {
		t.Fatal("rapid double Esc within 550ms must dismiss guide")
	}
	if e.s.ActiveDesktopGuide() != nil {
		t.Fatal("guide must be nil after double-Esc dismissal")
	}
	gt.Frame()
	if len(gt.Texts()) != 0 {
		t.Fatalf("expected empty desktopGuideView after dismissal, got: %v", gt.Texts())
	}

	// 3. Auto-expire timer cleans up the guide automatically.
	e.s.ShowDesktopGuide(DesktopGuideTarget{
		X:        100,
		Y:        100,
		W:        60,
		H:        30,
		Label:    "短时提示",
		Duration: 35 * time.Millisecond,
	})
	if e.s.ActiveDesktopGuide() == nil {
		t.Fatal("expected guide active before auto-expire")
	}
	deadline := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.ActiveDesktopGuide() == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if e.s.ActiveDesktopGuide() != nil {
		t.Fatal("expected guide auto-expired after Duration")
	}

	// 4. End-to-end MCP desktop_act(action:"desktop_guide") triggers Shell overlay!
	srv := mcpserver.New(e.data, capability.New(), e.s.UI())
	srv.SetComputerUseDriver(e.s.ComputerUseDriver())
	srv.SetDesktopGuideHandler(e.s.ShowDesktopGuideFromMCP)

	ctx := context.Background()
	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.StudioMCP().Connect(ctx, st, nil); err != nil {
		t.Fatalf("connect StudioMCP: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "wave1-guide-test", Version: "0.1"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect StudioMCP: %v", err)
	}
	defer cs.Close()

	// Drain s.onMain queue while CallTool runs in a goroutine (headless shell pattern).
	callDone := make(chan *mcp.CallToolResult, 1)
	callErr := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{
			Name: "desktop_act",
			Arguments: map[string]any{
				"app":          "Finder",
				"action":       "desktop_guide",
				"x":            420,
				"y":            260,
				"w":            140,
				"h":            44,
				"label":        "点这里新建文件夹",
				"duration_sec": 12,
			},
		})
		if err != nil {
			callErr <- err
			return
		}
		callDone <- res
	}()
	var mcpRes *mcp.CallToolResult
	waitUntil := time.After(2 * time.Second)
loop:
	for {
		e.s.runQueued()
		select {
		case err := <-callErr:
			t.Fatalf("CallTool(desktop_guide) error: %v", err)
		case mcpRes = <-callDone:
			break loop
		case <-waitUntil:
			t.Fatal("timed out waiting for MCP desktop_guide call")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}
	if mcpRes == nil || mcpRes.IsError {
		t.Fatalf("unexpected MCP desktop_guide failure: %+v", mcpRes)
	}
	mg := e.s.ActiveDesktopGuide()
	if mg == nil || mg.AppName != "Finder" || mg.X != 420 || mg.Y != 260 || mg.W != 140 || mg.H != 44 || mg.Label != "点这里新建文件夹" {
		t.Fatalf("unexpected MCP-triggered guide state: %+v", mg)
	}
	e.s.DismissDesktopGuide()
}

func TestWave1_ReferenceStickerClickThroughOpacityAndRestore(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangZH)

	stk := e.s.PinReferenceSticker("会议纪要要点", "1. Q3 目标对齐\n2. 预算控制在 3.6 万以内")
	if stk == nil || stk.ID == "" {
		t.Fatal("PinReferenceSticker returned nil")
	}
	if stk.Opacity != stickerDefaultOpacity || stk.ClickThrough {
		t.Fatalf("unexpected initial sticker state: opacity=%v clickThrough=%v", stk.Opacity, stk.ClickThrough)
	}

	// Opacity clamping [0.35 .. 0.95].
	if !e.s.SetStickerOpacity(stk.ID, 0.10) || e.s.ReferenceStickers()[0].Opacity != 0.35 {
		t.Fatalf("expected opacity clamped to 0.35, got %v", e.s.ReferenceStickers()[0].Opacity)
	}
	if !e.s.SetStickerOpacity(stk.ID, 1.40) || e.s.ReferenceStickers()[0].Opacity != 0.95 {
		t.Fatalf("expected opacity clamped to 0.95, got %v", e.s.ReferenceStickers()[0].Opacity)
	}
	if !e.s.SetStickerOpacity(stk.ID, 0.62) || e.s.ReferenceStickers()[0].Opacity != 0.62 {
		t.Fatalf("expected opacity 0.62, got %v", e.s.ReferenceStickers()[0].Opacity)
	}

	// Render stickerView and toggle "开启鼠标穿透" via click.
	stView := ui.NewTester(func() { e.s.stickerView(stk.ID) }, stickerDefaultW, stickerDefaultH)
	settle(stView)
	if !stView.HasText("62%") || !stView.HasText("开启鼠标穿透") {
		t.Fatalf("stickerView missing opacity or click-through toggle; texts=%q", stView.Texts())
	}
	if err := stView.Click("开启鼠标穿透"); err != nil {
		t.Fatalf("click 开启鼠标穿透 failed: %v", err)
	}
	settle(stView)
	if !e.s.HasClickThroughStickers() || !e.s.ReferenceStickers()[0].ClickThrough {
		t.Fatal("expected sticker to enter click-through mode")
	}
	if !strings.Contains(strings.Join(stView.Texts(), " | "), "鼠标穿透中") {
		t.Fatalf("expected click-through status banner in stickerView, got: %v", stView.Texts())
	}

	// LiteView displays the interactive restore pill while a click-through sticker exists.
	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(lt)
	if !lt.HasText("恢复交互") {
		t.Fatalf("expected interactive restore pill in LiteView; texts=%q", lt.Texts())
	}
	if err := lt.Click("恢复贴纸交互"); err != nil {
		t.Fatalf("click restore pill in LiteView failed: %v", err)
	}
	settle(lt)
	if e.s.HasClickThroughStickers() {
		t.Fatal("expected RestoreAllClickThroughStickers to disable click-through")
	}
	if lt.HasText("恢复交互") {
		t.Fatalf("restore pill should disappear once stickers are interactive again; texts=%q", lt.Texts())
	}

	// Cmd+Shift+P shortcut restores click-through stickers cleanly too.
	e.s.SetStickerClickThrough(stk.ID, true)
	if !e.s.HasClickThroughStickers() {
		t.Fatal("expected click-through re-enabled")
	}
	lt.Key(ui.Cmd|ui.Shift, ui.KeyP)
	if e.s.HasClickThroughStickers() {
		t.Fatal("expected Cmd+Shift+P shortcut to restore click-through stickers")
	}

	// Closing removes sticker completely.
	if !e.s.CloseReferenceSticker(stk.ID) || len(e.s.ReferenceStickers()) != 0 {
		t.Fatal("expected CloseReferenceSticker to remove sticker")
	}
}

func TestWave1_DropClassificationAndAdaptivePortalActions(t *testing.T) {
	cases := []struct {
		in       string
		wantKind string
		wantName string
	}{
		{"/Users/lu/Downloads/q4-revenue.xlsx", DropKindSheet, "q4-revenue.xlsx"},
		{`C:\Users\lu\Desktop\orders.CSV`, DropKindSheet, "orders.CSV"},
		{"/tmp/hero-mockup.png", DropKindImage, "hero-mockup.png"},
		{"photo.JPG", DropKindImage, "photo.JPG"},
		{"diagram.webp", DropKindImage, "diagram.webp"},
		{"/tmp/customer-call.m4a", DropKindAudio, "customer-call.m4a"},
		{"voice-memo.mp3", DropKindAudio, "voice-memo.mp3"},
		{"interview.WAV", DropKindAudio, "interview.WAV"},
		{"https://docs.example.com/pricing/v2", DropKindLink, "docs.example.com/pricing/v2"},
		{"http://localhost:8080/health", DropKindLink, "localhost:8080/health"},
		{"app/internal/shell/lite.go", DropKindCode, "lite.go"},
		{"frontend/App.ts", DropKindCode, "App.ts"},
		{"scripts/etl.py", DropKindCode, "etl.py"},
		{"widget.js", DropKindCode, "widget.js"},
		{"/Users/lu/Docs/contract.pdf", DropKindDoc, "contract.pdf"},
		{"spec.docx", DropKindDoc, "spec.docx"},
		{"README.md", DropKindDoc, "README.md"},
		{"供应商吴姐刚刚发来新报价，总数改为 120 份", DropKindText, "供应商吴姐刚刚发来新报价，总数改为 120 份"},
	}

	for _, tc := range cases {
		it := ClassifyDropItem(tc.in)
		if it.Kind != tc.wantKind {
			t.Errorf("ClassifyDropItem(%q).Kind = %q, want %q", tc.in, it.Kind, tc.wantKind)
		}
		if it.Name == "" || (tc.wantName != "" && !strings.Contains(it.Name, tc.wantName)) {
			t.Errorf("ClassifyDropItem(%q).Name = %q, want containing %q", tc.in, it.Name, tc.wantName)
		}
	}

	allKinds := []string{DropKindSheet, DropKindImage, DropKindAudio, DropKindLink, DropKindCode, DropKindDoc, DropKindText}
	for _, kind := range allKinds {
		for _, zh := range []bool{true, false} {
			acts := PortalActionsForKind(kind, zh)
			if len(acts) != 3 {
				t.Fatalf("PortalActionsForKind(%q, zh=%v) returned %d actions, want 3", kind, zh, len(acts))
			}
			seen := map[string]bool{}
			for _, a := range acts {
				if a.ID == "" || a.Label == "" || a.Prompt == "" {
					t.Fatalf("incomplete PortalAction for %q (zh=%v): %+v", kind, zh, a)
				}
				if seen[a.ID] {
					t.Fatalf("duplicate action ID %q for %q", a.ID, kind)
				}
				seen[a.ID] = true
			}
		}
	}

	// Spot-check signature Chinese adaptive labels for sheet, image, audio, and link.
	checkLabels := func(kind string, want ...string) {
		acts := PortalActionsForKind(kind, true)
		var got []string
		for _, a := range acts {
			got = append(got, a.Label)
		}
		joined := strings.Join(got, " | ")
		for _, w := range want {
			if !strings.Contains(joined, w) {
				t.Errorf("PortalActionsForKind(%q, zh=true) = %q, want %q", kind, joined, w)
			}
		}
	}
	checkLabels(DropKindSheet, "查重与异常", "生成交互看板", "拆成对比表")
	checkLabels(DropKindImage, "OCR 提表格", "找界面问题", "多锚点标注")
	checkLabels(DropKindAudio, "转写提待办", "摘录原话顾虑", "语音速览")
	checkLabels(DropKindLink, "归档并核验", "盯梢变化", "和现有方案对比")
}

func writeTinyTestPNG(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 4, 4))
	img.Set(0, 0, color.RGBA{R: 40, G: 120, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWave1_DropTrayMultiItemStagingAndMergedDispatch(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangZH)

	tmp := t.TempDir()
	csvPath := filepath.Join(tmp, "budget.csv")
	if err := os.WriteFile(csvPath, []byte("item,cost\nbag,3600\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	pngPath := filepath.Join(tmp, "mockup.png")
	writeTinyTestPNG(t, pngPath)

	// Open portal and drop multiple items -> MUST stage without immediately firing any prompt!
	e.s.OpenDropPortal()
	e.s.handleWindowFileDrop([]string{csvPath, pngPath}, "lite")
	linkItem := e.s.AddTrayItem("https://example.com/vendor-quote")
	tempItem := e.s.AddTrayItem("待删除的草稿片段")

	if len(e.fake.Prompts) != 0 {
		t.Fatalf("staging items in Drop Tray must NOT fire a prompt immediately; got %d prompts", len(e.fake.Prompts))
	}
	if e.s.TrayCount() != 4 {
		t.Fatalf("TrayCount = %d, want 4", e.s.TrayCount())
	}
	if !e.s.RemoveTrayItem(tempItem.ID) || e.s.TrayCount() != 3 {
		t.Fatalf("RemoveTrayItem failed; remaining count=%d", e.s.TrayCount())
	}
	if linkItem.Kind != DropKindLink {
		t.Fatalf("expected link kind, got %q", linkItem.Kind)
	}

	e.s.SetTrayNote("报价口径按 120 份帆布袋、总价 3600 元为准")

	// Render dropPortalView headless and click "合并发送".
	pt := ui.NewTester(e.s.dropPortalView, 380, 440)
	settle(pt)
	joined := strings.Join(pt.Texts(), " | ")
	for _, want := range []string{"budget.csv", "mockup.png", "归档并核验", "合并发送"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("dropPortalView missing %q; texts=%q", want, joined)
		}
	}
	if pt.FrameRequested() {
		t.Fatal("headless dropPortalView must not request idle frames")
	}

	if err := pt.Click("合并发送"); err != nil {
		t.Fatalf("click 合并发送 failed: %v", err)
	}
	e.pump(t)

	if len(e.fake.Prompts) != 1 {
		t.Fatalf("expected exactly 1 merged prompt dispatched, got %d", len(e.fake.Prompts))
	}
	sent := e.fake.Prompts[0]
	for _, want := range []string{
		"请将以下素材按同一对象合并处理",
		"补充更正：报价口径按 120 份帆布袋、总价 3600 元为准",
		"budget.csv",
		"mockup.png",
		"https://example.com/vendor-quote",
	} {
		if !strings.Contains(sent, want) {
			t.Errorf("merged prompt missing %q:\n%s", want, sent)
		}
	}
	if e.s.TrayCount() != 0 || e.s.TrayNote() != "" {
		t.Fatalf("expected tray cleared after dispatch, count=%d note=%q", e.s.TrayCount(), e.s.TrayNote())
	}
	if e.s.IsDropPortalOpen() {
		t.Fatal("expected drop portal closed after dispatch")
	}
}

func TestWave1_QuickPasteBackCaptureIgnoreSelfAndTrigger(t *testing.T) {
	e := newEnv(t)
	e.s.setLanguage(LangZH)

	// 1. Self-app records (by name, bundle ID, or PID) MUST be ignored.
	selfCases := []macos.FrontAppRecord{
		{Name: "Agent Lite", BundleID: "dev.agentlite.app", PID: 99999},
		{Name: "agent-lite", BundleID: "", PID: 0},
		{Name: "CustomName", BundleID: "com.other.test", PID: os.Getpid()},
	}
	for _, rec := range selfCases {
		rec := rec
		e.s.setFrontAppHook(func() macos.FrontAppRecord { return rec })
		e.s.showLite("shortcut")
		if app, ok := e.s.PrevFrontApp(); ok {
			t.Fatalf("expected self front app %+v to be ignored, but captured %+v", rec, app)
		}
	}

	// 2. External app is captured cleanly when Lite opens, and subsequent self
	//    observations never clobber the valid external target.
	e.s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Slack", BundleID: "com.tinyspeck.slackmacgap", PID: 4242}
	})
	e.s.showLite("shortcut")
	app, ok := e.s.PrevFrontApp()
	if !ok || app.Name != "Slack" || app.BundleID != "com.tinyspeck.slackmacgap" || app.PID != 4242 {
		t.Fatalf("expected Slack captured, got ok=%v app=%+v", ok, app)
	}
	e.s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Agent Lite", BundleID: "dev.agentlite.app", PID: os.Getpid()}
	})
	e.s.showLite("ball")
	if still, ok := e.s.PrevFrontApp(); !ok || still.Name != "Slack" {
		t.Fatalf("self observation clobbered previous external app: ok=%v app=%+v", ok, still)
	}

	// 3. Complete an assistant reply in Lite and verify "↵ 贴回 Slack" button renders and works.
	replyText := "好的，周四下午 3 点我准时参加方案评审。"
	e.fake.Reply = func(string) []agent.Event {
		return []agent.Event{{Kind: agent.TextDelta, Text: replyText}}
	}
	e.s.send("帮我写一句礼貌确认参会的回复", "lite")
	e.pump(t)

	var pastedApp PrevAppInfo
	var pastedText string
	e.s.setPasteBackHook(func(target PrevAppInfo, text string) error {
		pastedApp = target
		pastedText = text
		return nil
	})

	lt := ui.NewTester(e.s.LiteView, liteW+2*litePad, 640)
	settle(lt)
	joined := strings.Join(lt.Texts(), " | ")
	if !strings.Contains(joined, "↵ 贴回 Slack") {
		t.Fatalf("expected primary paste-back pill '↵ 贴回 Slack' on completed Lite reply; texts=%q", joined)
	}
	if !strings.Contains(joined, "贴纸穿透") {
		t.Fatalf("expected '贴纸穿透' action on completed Lite reply; texts=%q", joined)
	}

	if err := lt.Click("↵ 贴回 Slack"); err != nil {
		t.Fatalf("click '↵ 贴回 Slack' failed: %v", err)
	}
	if pastedApp.Name != "Slack" || pastedApp.PID != 4242 {
		t.Fatalf("unexpected paste-back target: %+v", pastedApp)
	}
	if pastedText != replyText {
		t.Fatalf("pastedText = %q, want %q", pastedText, replyText)
	}
	if e.s.testClipboard != replyText {
		t.Fatalf("clipboard = %q, want %q", e.s.testClipboard, replyText)
	}
	if e.s.liteShowing() {
		t.Fatal("expected Lite hidden after PasteBackToPrevApp")
	}
	if !strings.Contains(e.s.console.toastMsg, "已贴回 Slack") {
		t.Fatalf("expected calm paste-back toast '已贴回 Slack', got toastMsg=%q hint=%q", e.s.console.toastMsg, e.s.hint.text)
	}

	// 3b. Cmd+Enter shortcut in LiteView also triggers PasteBackToPrevApp when input is empty.
	pastedApp = PrevAppInfo{}
	pastedText = ""
	e.s.showLite("shortcut")
	lt.Key(ui.Cmd, ui.KeyEnter)
	if pastedApp.Name != "Slack" || pastedText != replyText {
		t.Fatalf("expected Cmd+Enter shortcut to paste back to Slack, got app=%+v text=%q", pastedApp, pastedText)
	}

	// 4. Clean fallback when OS paste fails (e.g., Accessibility not granted):
	//    clipboard STILL has the clean reply and a calm fallback toast guides manual paste.
	e.s.console.toastMsg = ""
	e.s.testClipboard = ""
	e.s.setPasteBackHook(func(PrevAppInfo, string) error {
		return errors.New("accessibility denied")
	})
	if err := e.s.PasteBackToPrevApp(replyText); err == nil {
		t.Fatal("expected PasteBackToPrevApp to return underlying paste error on fallback")
	}
	if e.s.testClipboard != replyText {
		t.Fatalf("clipboard must still contain reply on fallback, got %q", e.s.testClipboard)
	}
	if !strings.Contains(e.s.console.toastMsg, "已复制") || !strings.Contains(e.s.console.toastMsg, "Slack") {
		t.Fatalf("expected fallback toast guiding paste into Slack, got %q", e.s.console.toastMsg)
	}

	// 5. Pinning a reference sticker straight from the Lite reply card works cleanly.
	settle(lt)
	if err := lt.Click("贴纸穿透"); err != nil {
		t.Fatalf("click '贴纸穿透' on Lite reply failed: %v", err)
	}
	if len(e.s.ReferenceStickers()) != 1 || e.s.ReferenceStickers()[0].Body != replyText {
		t.Fatalf("expected sticker pinned from Lite reply, got %+v", e.s.ReferenceStickers())
	}
}
