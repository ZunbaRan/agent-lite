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
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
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

func TestWave1_ClickThroughShortcutDynamicRegistrationLifecycle(t *testing.T) {
	e := newEnv(t)
	s := e.s

	var regCalls []string
	var unregCalls []string
	s.setStickerShortcutHooks(
		func(acc string, _ func()) error {
			regCalls = append(regCalls, acc)
			return nil
		},
		func(acc string) {
			unregCalls = append(unregCalls, acc)
		},
	)

	// 1. Startup / 0 click-through stickers: 0 registrations, global Cmd/Ctrl+Shift+P untouched.
	if s.isStickerRestoreShortcutRegistered() {
		t.Fatal("click-through restore shortcut must NOT be registered at startup with 0 click-through stickers")
	}
	if mygo.GlobalShortcut.IsRegistered(stickerRestoreGlobalShortcut) {
		t.Fatalf("global shortcut %q must NOT be registered while 0 click-through stickers exist", stickerRestoreGlobalShortcut)
	}
	if len(regCalls) != 0 || len(unregCalls) != 0 {
		t.Fatalf("expected 0 shortcut calls initially, got reg=%v unreg=%v", regCalls, unregCalls)
	}

	// Pinning interactive stickers (click-through off) must NOT register the global shortcut.
	stk1 := s.PinReferenceSticker("笔记 1", "内容 1")
	stk2 := s.PinReferenceSticker("笔记 2", "内容 2")
	if len(regCalls) != 0 || s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("interactive stickers must not register global shortcut; reg=%v", regCalls)
	}

	// 2. 0 -> 1 click-through transition registers CmdOrCtrl+Shift+P exactly once.
	s.SetStickerClickThrough(stk1.ID, true)
	if len(regCalls) != 1 || regCalls[0] != stickerRestoreGlobalShortcut || !s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("expected 1 registration on 0->1 transition, got reg=%v registered=%v", regCalls, s.isStickerRestoreShortcutRegistered())
	}

	// 3. 1 -> 2 transition must NOT double-register.
	s.SetStickerClickThrough(stk2.ID, true)
	if len(regCalls) != 1 || len(unregCalls) != 0 {
		t.Fatalf("1->2 transition must not re-register; reg=%v unreg=%v", regCalls, unregCalls)
	}

	// 4. Closing 1 sticker (2 -> 1) keeps shortcut registered.
	s.CloseReferenceSticker(stk1.ID)
	if len(unregCalls) != 0 || !s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("2->1 transition must keep shortcut registered; unreg=%v", unregCalls)
	}

	// 5. Closing last click-through sticker (1 -> 0) immediately unregisters!
	s.CloseReferenceSticker(stk2.ID)
	if len(unregCalls) != 1 || unregCalls[0] != stickerRestoreGlobalShortcut || s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("1->0 close transition must unregister immediately; unreg=%v registered=%v", unregCalls, s.isStickerRestoreShortcutRegistered())
	}

	// 6. Re-enable on a fresh sticker, then restore all -> unregisters cleanly.
	stk3 := s.PinReferenceSticker("笔记 3", "内容 3")
	s.SetStickerClickThrough(stk3.ID, true)
	if len(regCalls) != 2 || !s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("expected 2nd registration on 0->1, got reg=%v", regCalls)
	}
	s.RestoreAllClickThroughStickers()
	if len(unregCalls) != 2 || s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("RestoreAllClickThroughStickers must unregister shortcut; unreg=%v", unregCalls)
	}

	// 7. Quit cleanup also unregisters an active click-through shortcut.
	s.SetStickerClickThrough(stk3.ID, true)
	if !s.isStickerRestoreShortcutRegistered() {
		t.Fatal("expected registered before cleanup")
	}
	s.cleanupDesktopOverlays()
	if len(unregCalls) != 3 || s.isStickerRestoreShortcutRegistered() {
		t.Fatalf("cleanupDesktopOverlays must unregister shortcut; unreg=%v", unregCalls)
	}
}

func TestWave1_MultiPinAndDropPortalPreserveUnrelatedComposerDraft(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangZH)

	tmp := t.TempDir()
	trayDoc := filepath.Join(tmp, "tray-notes.md")
	if err := os.WriteFile(trayDoc, []byte("# Tray notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	trayPNG := filepath.Join(tmp, "tray-shot.png")
	writeTinyTestPNG(t, trayPNG)

	// Populate unrelated composer draft text, pending files, pending images, and composer comments.
	unrelatedDraft := "我正在写的未发送草稿，绝对不能被吞掉"
	unrelatedFiles := []string{"/tmp/unrelated-composer-file.pdf"}
	unrelatedImgs := []agent.ImageAttachment{{Label: "unrelated-composer-img", MimeType: "image/png", Data: "AAAA"}}
	unrelatedComments := []ComposerComment{{ID: "c-keep-1", SourceKind: "markdown", SourceTitle: "spec.md", Comment: "保留这条批注"}}

	s.setChatInput(unrelatedDraft)
	s.chat.pendingFiles = append([]string(nil), unrelatedFiles...)
	s.chat.pendingImages = append([]agent.ImageAttachment(nil), unrelatedImgs...)
	s.setComposerComments(unrelatedComments)

	assertDraftIntact := func(stage string) {
		t.Helper()
		if s.chat.input != unrelatedDraft {
			t.Fatalf("%s: composer draft clobbered: got %q, want %q", stage, s.chat.input, unrelatedDraft)
		}
		if len(s.chat.pendingFiles) != 1 || s.chat.pendingFiles[0] != unrelatedFiles[0] {
			t.Fatalf("%s: composer pendingFiles clobbered: got %v, want %v", stage, s.chat.pendingFiles, unrelatedFiles)
		}
		if len(s.chat.pendingImages) != 1 || s.chat.pendingImages[0].Label != unrelatedImgs[0].Label {
			t.Fatalf("%s: composer pendingImages clobbered: got %+v", stage, s.chat.pendingImages)
		}
		gotComments := s.composerComments()
		if len(gotComments) != 1 || gotComments[0].ID != unrelatedComments[0].ID {
			t.Fatalf("%s: composer comments clobbered: got %+v", stage, gotComments)
		}
	}

	// 1. Lightbox "image-multi-pin" dispatch must NOT consume composer draft/attachments/comments.
	s.dispatchUserMessageWithImages("多点标注反馈", "image-multi-pin", false, []agent.ImageAttachment{
		{Label: "multi-pin-sheet", MimeType: "image/png", Data: "BBBB"},
	})
	e.pump(t)
	if len(e.fake.Prompts) != 1 {
		t.Fatalf("expected 1 prompt from image-multi-pin, got %d", len(e.fake.Prompts))
	}
	if strings.Contains(e.fake.Prompts[0], "unrelated-composer-file.pdf") || strings.Contains(e.fake.Prompts[0], "保留这条批注") {
		t.Fatalf("image-multi-pin erroneously bundled unrelated composer attachments/comments:\n%s", e.fake.Prompts[0])
	}
	assertDraftIntact("after image-multi-pin")

	// 2. Drop Portal dispatch when setup is incomplete MUST return false, keep tray items intact,
	//    keep Drop Portal open, and preserve composer draft!
	s.OpenDropPortal()
	s.AddTrayFiles([]string{trayDoc, trayPNG})
	s.SetTrayNote("请核对两份材料")
	s.hasKey = false
	if ok := s.DispatchTrayToActiveSession(); ok {
		t.Fatal("expected Drop Portal dispatch rejected while setup is incomplete")
	}
	if s.TrayCount() != 2 || s.TrayNote() != "请核对两份材料" || !s.IsDropPortalOpen() {
		t.Fatalf("rejected Drop Portal dispatch must NOT clear tray or close portal; count=%d note=%q open=%v",
			s.TrayCount(), s.TrayNote(), s.IsDropPortalOpen())
	}
	assertDraftIntact("after rejected drop-portal")

	// 3. Once setup is complete, Drop Portal dispatches cleanly, attaches tray files/images,
	//    clears tray, closes portal, and STILL leaves unrelated composer draft 100% intact!
	s.hasKey = true
	if ok := s.DispatchTrayToActiveSession(); !ok {
		t.Fatal("expected Drop Portal dispatch to succeed once setup is complete")
	}
	e.pump(t)
	if len(e.fake.Prompts) != 2 {
		t.Fatalf("expected 2 total prompts after Drop Portal dispatch, got %d", len(e.fake.Prompts))
	}
	if !strings.Contains(e.fake.Prompts[1], trayDoc) {
		t.Fatalf("Drop Portal prompt missing attached tray file %q:\n%s", trayDoc, e.fake.Prompts[1])
	}
	if strings.Contains(e.fake.Prompts[1], "unrelated-composer-file.pdf") || strings.Contains(e.fake.Prompts[1], "保留这条批注") {
		t.Fatalf("Drop Portal prompt erroneously consumed unrelated composer draft/attachments:\n%s", e.fake.Prompts[1])
	}
	if s.TrayCount() != 0 || s.TrayNote() != "" || s.IsDropPortalOpen() {
		t.Fatalf("successful Drop Portal dispatch should clear tray and close portal; count=%d note=%q open=%v",
			s.TrayCount(), s.TrayNote(), s.IsDropPortalOpen())
	}
	assertDraftIntact("after successful drop-portal")
}

func TestWave1_DropPortalUnknownExtensionsAndFoldersStayAttached(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangZH)

	tmp := t.TempDir()
	zipPath := filepath.Join(tmp, "release-bundle.zip")
	logPath := filepath.Join(tmp, "crash.log")
	htmlPath := filepath.Join(tmp, "preview.html")
	makefilePath := filepath.Join(tmp, "Makefile")
	unknownPath := filepath.Join(tmp, "weights.binpack")
	dirPath := filepath.Join(tmp, "configs")

	for _, f := range []string{zipPath, logPath, htmlPath, makefilePath, unknownPath} {
		if err := os.WriteFile(f, []byte("sample"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}

	paths := []string{zipPath, logPath, htmlPath, makefilePath, unknownPath, dirPath}
	added := s.AddTrayFiles(paths)
	if len(added) != len(paths) {
		t.Fatalf("AddTrayFiles added %d items, want %d", len(added), len(paths))
	}
	for i, it := range added {
		if it.Path != filepath.Clean(paths[i]) {
			t.Errorf("item[%d] Path = %q, want %q", i, it.Path, filepath.Clean(paths[i]))
		}
		if it.Kind == DropKindText {
			t.Errorf("item[%d] (%s) must NOT be classified as plain text", i, it.Name)
		}
		if it.Kind != DropKindFile {
			t.Errorf("item[%d] (%s) Kind = %q, want %q", i, it.Name, it.Kind, DropKindFile)
		}
	}

	// Verify DropKindFile provides 3 adaptive file actions in both ZH and EN.
	for _, zh := range []bool{true, false} {
		if acts := PortalActionsForKind(DropKindFile, zh); len(acts) != 3 {
			t.Fatalf("PortalActionsForKind(DropKindFile, zh=%v) len = %d, want 3", zh, len(acts))
		}
	}

	if ok := s.DispatchTrayToActiveSession(); !ok {
		t.Fatal("expected DispatchTrayToActiveSession to succeed")
	}
	e.pump(t)
	if len(e.fake.Prompts) != 1 {
		t.Fatalf("expected 1 dispatched prompt, got %d", len(e.fake.Prompts))
	}
	sent := e.fake.Prompts[0]
	for _, p := range paths {
		if !strings.Contains(sent, p) {
			t.Errorf("dispatched prompt missing attached path %q:\n%s", p, sent)
		}
	}
}

func TestWave1_PasteBackForbiddenAppsAndTargetVerification(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangZH)

	// 1. CapturePrevFrontApp refuses password managers and clears any stale target.
	s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Slack", BundleID: "com.tinyspeck.slackmacgap", PID: 4242}
	})
	if !s.CapturePrevFrontApp() {
		t.Fatal("expected Slack to be captured")
	}
	for _, forbidden := range []macos.FrontAppRecord{
		{Name: "1Password", BundleID: "com.1password.1password", PID: 7001},
		{Name: "Keychain Access", BundleID: "com.apple.keychainaccess", PID: 7002},
		{Name: "Bitwarden", BundleID: "com.bitwarden.desktop", PID: 7003},
		{Name: "KeePassXC", BundleID: "org.keepassxc.keepassxc", PID: 7004},
		{Name: "Dashlane", BundleID: "com.dashlane.Dashlane", PID: 7005},
		{Name: "LastPass", BundleID: "com.lastpass.LastPass", PID: 7006},
		{Name: "Enpass", BundleID: "in.sinew.enpass-desktop", PID: 7007},
	} {
		rec := forbidden
		s.setFrontAppHook(func() macos.FrontAppRecord { return rec })
		if s.CapturePrevFrontApp() {
			t.Fatalf("CapturePrevFrontApp must refuse forbidden app %+v", rec)
		}
		if app, ok := s.PrevFrontApp(); ok {
			t.Fatalf("CapturePrevFrontApp must not retain target after seeing %+v, got %+v", rec, app)
		}
	}

	// 2. Direct forbidden-target guard in PasteBackToPrevApp: downgrades to copy-only, 0 pastes!
	pasteCalls := 0
	s.setActivateAppHook(func(string, int) bool { return true })
	s.setPasteOnlyHook(func() error {
		pasteCalls++
		return nil
	})
	st := quickPasteExt(s)
	st.mu.Lock()
	st.prevApp = PrevAppInfo{Name: "1Password", BundleID: "com.1password.1password", PID: 7001}
	st.mu.Unlock()

	reply := "这是需要贴回的回复正文"
	err := s.PasteBackToPrevApp(reply)
	if !errors.Is(err, macos.ErrForbiddenTarget) {
		t.Fatalf("expected ErrForbiddenTarget for 1Password, got %v", err)
	}
	if pasteCalls != 0 {
		t.Fatalf("must NOT synthesize paste into password manager; pasteCalls=%d", pasteCalls)
	}
	if s.testClipboard != reply {
		t.Fatalf("clipboard should still preserve reply text on security downgrade, got %q", s.testClipboard)
	}

	// 3. Focus-switch mismatch before paste: user switched from Slack (PID 4242) to Chrome (PID 9999)
	//    -> MUST abort paste and downgrade to copy-only!
	s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Slack", BundleID: "com.tinyspeck.slackmacgap", PID: 4242}
	})
	if !s.CapturePrevFrontApp() {
		t.Fatal("expected Slack captured")
	}
	s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Google Chrome", BundleID: "com.google.Chrome", PID: 9999}
	})
	s.console.toastMsg = ""
	err = s.PasteBackToPrevApp(reply)
	if err == nil {
		t.Fatal("expected focus-switch mismatch error")
	}
	if pasteCalls != 0 {
		t.Fatalf("must NOT synthesize paste after focus switch; pasteCalls=%d", pasteCalls)
	}
	if s.testClipboard != reply {
		t.Fatalf("clipboard must preserve reply on focus mismatch, got %q", s.testClipboard)
	}
	if !strings.Contains(s.console.toastMsg, "焦点已切换") {
		t.Fatalf("expected informative focus-switch toast, got %q", s.console.toastMsg)
	}

	// 4. Focus switched to password manager after activation -> MUST abort paste with ErrForbiddenTarget!
	s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Bitwarden", BundleID: "com.bitwarden.desktop", PID: 7003}
	})
	err = s.PasteBackToPrevApp(reply)
	if !errors.Is(err, macos.ErrForbiddenTarget) || pasteCalls != 0 {
		t.Fatalf("expected ErrForbiddenTarget with 0 pastes when focus switched to Bitwarden; err=%v calls=%d", err, pasteCalls)
	}

	// 5. Clipboard overwritten before paste -> MUST abort paste without firing Cmd+V/Ctrl+V!
	s.setFrontAppHook(func() macos.FrontAppRecord {
		return macos.FrontAppRecord{Name: "Slack", BundleID: "com.tinyspeck.slackmacgap", PID: 4242}
	})
	s.setReadClipboardHook(func() (string, bool) {
		return "unrelated-clipboard-secret", true
	})
	s.console.toastMsg = ""
	err = s.PasteBackToPrevApp(reply)
	if err == nil || pasteCalls != 0 {
		t.Fatalf("expected clipboard-mismatch abort with 0 pastes; err=%v calls=%d", err, pasteCalls)
	}
	if !strings.Contains(s.console.toastMsg, "剪贴板") {
		t.Fatalf("expected informative clipboard-changed toast, got %q", s.console.toastMsg)
	}

	// 6. Target PID and clipboard both match -> paste executes cleanly!
	s.setReadClipboardHook(nil)
	s.console.toastMsg = ""
	err = s.PasteBackToPrevApp(reply)
	if err != nil || pasteCalls != 1 {
		t.Fatalf("expected verified paste to succeed once; err=%v calls=%d", err, pasteCalls)
	}
	if !strings.Contains(s.console.toastMsg, "已贴回 Slack") {
		t.Fatalf("expected success toast '已贴回 Slack', got %q", s.console.toastMsg)
	}
}

func TestWave1_DesktopGuideStaleEscGenerationAndQuitRace(t *testing.T) {
	e := newEnv(t)
	s := e.s

	var escMu sync.Mutex
	var escCallbacks []func()
	s.setWatchGlobalEscHook(func(fn func()) func() {
		escMu.Lock()
		escCallbacks = append(escCallbacks, fn)
		escMu.Unlock()
		return func() {}
	})

	// 1. Show Guide #1, then immediately replace it with Guide #2.
	s.ShowDesktopGuide(DesktopGuideTarget{X: 100, Y: 100, W: 80, H: 32, Label: "旧引导", Duration: 5 * time.Second})
	s.ShowDesktopGuide(DesktopGuideTarget{X: 220, Y: 180, W: 90, H: 36, Label: "新引导", Duration: 5 * time.Second})

	escMu.Lock()
	if len(escCallbacks) != 2 {
		escMu.Unlock()
		t.Fatalf("expected 2 registered Esc callbacks, got %d", len(escCallbacks))
	}
	staleEsc := escCallbacks[0]
	currentEsc := escCallbacks[1]
	escMu.Unlock()

	// 2. Firing the stale Escape callback from Guide #1 twice rapidly must NEVER
	//    arm or dismiss replacement Guide #2!
	staleEsc()
	staleEsc()
	s.runQueued()
	g := s.ActiveDesktopGuide()
	if g == nil || g.Label != "新引导" {
		t.Fatalf("stale Escape callback dismissed or altered newer guide: %+v", g)
	}

	// 3. Firing current Guide #2's Escape callback twice rapidly dismisses it cleanly.
	currentEsc()
	currentEsc()
	s.runQueued()
	if s.ActiveDesktopGuide() != nil {
		t.Fatal("expected current guide dismissed after double Esc")
	}

	// 4. Race-safety check: concurrent guide auto-expire timer + background Esc watcher + main-thread markQuitting() under -race.
	var wg sync.WaitGroup
	s.ShowDesktopGuide(DesktopGuideTarget{X: 10, Y: 10, W: 50, H: 24, Label: "竞态检测", Duration: 5 * time.Millisecond})
	escMu.Lock()
	raceEsc := escCallbacks[len(escCallbacks)-1]
	escMu.Unlock()
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 8 {
			raceEsc()
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(3 * time.Millisecond)
	s.markQuitting()
	time.Sleep(20 * time.Millisecond)
	wg.Wait()
	s.runQueued()
	s.DismissDesktopGuide()
}
