package shell

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

func sidebarTester(t *testing.T, e *env) *ui.Tester {
	t.Helper()
	if svc := e.s.BotService(); svc != nil {
		t.Cleanup(func() { _ = svc.Close() })
	}
	e.s.ShowConsole("test")
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(ct)
	return ct
}

func clickSidebar(t *testing.T, ct *ui.Tester, label string) {
	t.Helper()
	if err := ct.Click(label); err != nil {
		t.Fatalf("click %q: %v (texts %q)", label, err, ct.Texts())
	}
	settle(ct)
}

func TestSidebarAddMenuFloatsOverTheList(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	ct := sidebarTester(t, e)

	main, ok := ct.Find("主聊天")
	if !ok {
		t.Fatal("no 主聊天 row")
	}
	plus, ok := ct.Find("新建聊天或 Bot")
	if !ok {
		t.Fatal("no + on the divider")
	}
	if plus.Y < main.Y+main.H {
		t.Fatalf("the + covers 主聊天: main %+v, plus %+v", main, plus)
	}
	wbBefore, _ := ct.Find("新建工作台会话")

	clickSidebar(t, ct, "新建聊天或 Bot")
	if wbAfter, _ := ct.Find("新建工作台会话"); wbAfter.Y != wbBefore.Y {
		t.Fatalf("the menu pushed the list from %.1f to %.1f", wbBefore.Y, wbAfter.Y)
	}
	if !ct.HasText("新聊天") || !ct.HasText("Bot & 群聊") || ct.HasText("新工作台") {
		t.Fatalf("menu entries: %q", ct.Texts())
	}

	clickSidebar(t, ct, "Bot & 群聊")
	if e.s.console.addMenuOpen || !ct.HasText("新建专职 Bot") || !ct.HasText("组建 Bot 群聊") {
		t.Fatalf("the dialog with both tabs did not open: %q", ct.Texts())
	}
	if wbAfter, _ := ct.Find("新建工作台会话"); wbAfter.Y != wbBefore.Y {
		t.Fatal("the dialog moved the list")
	}
	e.s.setStr("bot:new:name", &botUIExt(e.s).newBotName, "前端专家")
	clickSidebar(t, ct, "组建 Bot 群聊")
	if bu := botUIExt(e.s); !bu.createGroupOpen || bu.createBotOpen {
		t.Fatal("the second tab is not shown")
	}
	clickSidebar(t, ct, "新建专职 Bot")
	if got := e.s.strSig("bot:new:name", &botUIExt(e.s).newBotName).Peek(); got != "前端专家" {
		t.Fatalf("changing tabs lost the name: %q", got)
	}
	clickSidebar(t, ct, "创建 Bot")
	if rec := e.s.activeSession(); e.s.botCreateOpen() || rec == nil || rec.Kind != "bot" {
		t.Fatalf("creating a Bot: open=%v, active %+v", e.s.botCreateOpen(), rec)
	}

	clickSidebar(t, ct, "新增 Bot 或群聊")
	if !e.s.botCreateOpen() {
		t.Fatal("the + of the Bots header does not open the dialog")
	}
	e.s.closeConsoleOverlays()
	if e.s.botCreateOpen() {
		t.Fatal("Escape does not close the dialog")
	}
}

func TestGroupWorkbenches(t *testing.T) {
	now := time.Now()
	rec := func(id, dir, device string, age time.Duration, unread bool) SessionRecord {
		return SessionRecord{ID: id, WorkDir: dir, BoundDevice: device, UpdatedAt: now.Add(-age), Unread: unread}
	}
	recs := []SessionRecord{ // newest first
		rec("a", "/home/me/web", "", 1, false),
		rec("b", "", "", 2, false),
		rec("c", "/srv/work/api", "", 3, true),
		rec("d", "/home/me/web", "", 4, true),
		rec("e", "/home/me/api", "", 5, false),
		rec("f", "/home/me/web", "d-2", 6, false),
		rec("g", `C:\code\site`, "d-3", 7, false),
	}
	loose, groups := groupWorkbenches(recs, func(r *SessionRecord) (string, string, string) {
		if r.BoundDevice == "" {
			return r.WorkDir, "", ""
		}
		return r.WorkDir, r.BoundDevice, "Mac " + r.BoundDevice
	})
	if len(loose) != 1 || loose[0].ID != "b" {
		t.Fatalf("sessions without a folder: %+v", loose)
	}
	var got []string
	for _, g := range groups {
		var ids string
		for _, r := range g.items {
			ids += r.ID
		}
		got = append(got, g.label+"="+ids)
	}
	want := []string{"web — me=ad", "api — work=c", "api — me=e", "web — me · Mac d-2=f", "site · Mac d-3=g"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("groups:\n got %q\nwant %q", got, want)
	}
	if groups[0].unread != 1 || groups[1].unread != 1 || groups[2].unread != 0 {
		t.Fatalf("unread counts: %+v", groups)
	}
}

func TestWorkbenchFoldersFoldAndUnfold(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	a := e.s.StartWorkbenchSession("修复登录", "/projects/web")
	b := e.s.StartWorkbenchSession("写文档", "/projects/web")
	e.s.StartWorkbenchSession("随手记")
	e.s.switchSession(mainSessionID)
	ct := sidebarTester(t, e)

	if !ct.HasText("web") || !ct.HasText("修复登录") || !ct.HasText("随手记") {
		t.Fatalf("sidebar: %q", ct.Texts())
	}
	clickSidebar(t, ct, "文件夹 web")
	if ct.HasText("修复登录") || ct.HasText("写文档") || !ct.HasText("随手记") {
		t.Fatalf("folded group: %q", ct.Texts())
	}

	// A search looks into folded groups, by title and by folder.
	for _, q := range []string{"登录", "projects/web"} {
		e.s.setStr("console:search", &e.s.console.searchInput, q)
		e.s.invalidate()
		settle(ct)
		if !ct.HasText("修复登录") || ct.HasText("随手记") {
			t.Fatalf("search %q: %q", q, ct.Texts())
		}
	}
	e.s.setStr("console:search", &e.s.console.searchInput, "")
	e.s.invalidate()
	settle(ct)
	if ct.HasText("修复登录") {
		t.Fatal("the search unfolded the group for good")
	}

	// Opening a session shows it; the user can still fold its group.
	e.s.switchSession(a.ID)
	settle(ct)
	if len(e.s.console.wbFolded) != 0 {
		t.Fatal("the active session's group stayed folded")
	}
	clickSidebar(t, ct, "文件夹 web")
	if len(e.s.console.wbFolded) != 1 {
		t.Fatal("the group of the active session cannot be folded")
	}
	e.s.switchSession(b.ID)
	settle(ct)
	if len(e.s.console.wbFolded) != 0 {
		t.Fatal("another session of the group did not unfold it")
	}

	clickSidebar(t, ct, "在 web 中新建工作台")
	if !e.s.console.newWBOpen || e.s.console.newWBWorkDir != "/projects/web" {
		t.Fatalf("new workbench dialog: open=%v dir=%q", e.s.console.newWBOpen, e.s.console.newWBWorkDir)
	}
}

func TestErrorNoticePutsRetryBeforeTheText(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	ct := sidebarTester(t, e)
	e.s.addMsg(&message{role: roleNotice, text: "network timeout", isErr: true, done: true, actionL: "重试", action: func() {}})
	e.s.invalidate()
	settle(ct)
	btn, okB := ct.Find("重试")
	txt, okT := ct.Find("network timeout")
	if !okB || !okT {
		t.Fatalf("notice not shown: %q", ct.Texts())
	}
	if btn.X+btn.W > txt.X {
		t.Fatalf("the button is not left of the text: %+v %+v", btn, txt)
	}
	if d := (btn.Y + btn.H/2) - (txt.Y + txt.H/2); d < -2 || d > 2 {
		t.Fatalf("not on one line: %+v %+v", btn, txt)
	}
}

func TestSidebarFullPillClickHitTargets(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	wbLoose := e.s.StartWorkbenchSession("Cloud Project 协同")
	wbGrouped := e.s.StartWorkbenchSession("Complex QA", "/projects/complex")
	now := e.data.Now()
	childID := "wb-child-smoke"
	e.s.sess.records = append(e.s.sess.records, SessionRecord{
		ID:           childID,
		Kind:         "workbench",
		Title:        "父子线程冒烟测试",
		ParentID:     wbGrouped.ID,
		RelationKind: "delegated",
		WorkDir:      "/projects/complex",
		CreatedAt:    now,
		UpdatedAt:    now,
	})
	*e.now = e.now.Add(time.Second)
	e.s.startSideChat("QA1216 演示准备", "")
	sideID := e.s.activeSessID()

	e.s.switchSession(mainSessionID)
	ct := sidebarTester(t, e)

	// 1. Clicking near the bottom edge (red-arrow zone), top edge, and left padding
	// of a workbench pill must activate that workbench session.
	wbRect, ok := ct.Find("Cloud Project 协同")
	if !ok || wbRect.H < 24 {
		t.Fatalf("workbench pill rect too thin or missing: %+v (ok=%v)", wbRect, ok)
	}
	ct.ClickAt(ui.Point{X: wbRect.X + 4, Y: wbRect.Y + wbRect.H - 2})
	settle(ct)
	if e.s.activeSessID() != wbLoose.ID {
		t.Fatalf("bottom-left pill edge click failed: active=%q want=%q (rect=%+v)", e.s.activeSessID(), wbLoose.ID, wbRect)
	}

	e.s.switchSession(mainSessionID)
	settle(ct)
	wbRect, _ = ct.Find("Cloud Project 协同")
	ct.ClickAt(ui.Point{X: wbRect.X + wbRect.W/2, Y: wbRect.Y + 2})
	settle(ct)
	if e.s.activeSessID() != wbLoose.ID {
		t.Fatalf("top pill edge click failed: active=%q want=%q", e.s.activeSessID(), wbLoose.ID)
	}

	// 2. Clicking near the bottom edge of a side chat pill must switch to that chat.
	sideRect, ok := ct.Find("QA1216 演示准备")
	if !ok || sideRect.H < 24 {
		t.Fatalf("side chat pill rect too thin or missing: %+v (ok=%v)", sideRect, ok)
	}
	ct.ClickAt(ui.Point{X: sideRect.X + 4, Y: sideRect.Y + sideRect.H - 2})
	settle(ct)
	if e.s.activeSessID() != sideID {
		t.Fatalf("side chat bottom-edge click failed: active=%q want=%q", e.s.activeSessID(), sideID)
	}

	// 3. Clicking near the bottom edge of a child session pill must switch to that child session.
	childRect, ok := ct.Find("父子线程冒烟测试")
	if !ok || childRect.H < 20 {
		t.Fatalf("child session pill rect too thin or missing: %+v (ok=%v)", childRect, ok)
	}
	ct.ClickAt(ui.Point{X: childRect.X + 3, Y: childRect.Y + childRect.H - 2})
	settle(ct)
	if e.s.activeSessID() != childID {
		t.Fatalf("child session bottom-edge click failed: active=%q want=%q", e.s.activeSessID(), childID)
	}

	// 4. Clicking near the bottom edge of a folder header folds/unfolds it, while
	// clicking its trailing "+" button opens the modal without folding.
	e.s.switchSession(mainSessionID)
	settle(ct)
	folderRect, ok := ct.Find("文件夹 complex")
	if !ok || folderRect.H < 20 {
		t.Fatalf("folder header rect too thin or missing: %+v (ok=%v)", folderRect, ok)
	}
	ct.ClickAt(ui.Point{X: folderRect.X + 4, Y: folderRect.Y + folderRect.H - 2})
	settle(ct)
	if ct.HasText("Complex QA") {
		t.Fatal("bottom-edge click on folder header did not fold group")
	}
	folderRect, _ = ct.Find("文件夹 complex")
	ct.ClickAt(ui.Point{X: folderRect.X + 4, Y: folderRect.Y + 2})
	settle(ct)
	if !ct.HasText("Complex QA") {
		t.Fatal("top-edge click on folder header did not unfold group")
	}

	// Trailing rename button on workbench row must enter rename mode without switching session.
	renRect, ok := ct.Find("重命名工作台 Cloud Project 协同")
	if !ok {
		t.Fatal("missing rename button on workbench row")
	}
	ct.ClickAt(ui.Point{X: renRect.X + renRect.W/2, Y: renRect.Y + renRect.H/2})
	settle(ct)
	if e.s.console.renamingSessID != wbLoose.ID || e.s.activeSessID() != mainSessionID {
		t.Fatalf("trailing rename click misfired: renaming=%q active=%q", e.s.console.renamingSessID, e.s.activeSessID())
	}
}

func TestComposerPasteImagePreservesFocusAndCaret(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	origFiles, origImg, origTxt := clipboardReadFiles, clipboardReadImage, clipboardReadText
	t.Cleanup(func() {
		clipboardReadFiles, clipboardReadImage, clipboardReadText = origFiles, origImg, origTxt
	})
	rawPNG := makeTestPNG(t, 16, 16)
	clipboardReadFiles = func() ([]string, error) { return nil, nil }
	clipboardReadImage = func() []byte { return rawPNG }
	clipboardReadText = func() string { return "" }

	ct := sidebarTester(t, e)

	// 1. Console IM Chat composer: focus, type prefix, paste image via Cmd+V, then type suffix without re-clicking.
	imPlaceholder := e.s.tr("直接说想推进的事，Enter 发送，Shift+Enter 换行…", "Ask anything… Enter to send, Shift+Enter for newline")
	if err := ct.Focus(imPlaceholder); err != nil {
		t.Fatalf("focus IM composer: %v", err)
	}
	ct.Type("看看截图 ")
	settle(ct)
	ct.Key(ui.Cmd, ui.KeyV)
	settle(ct)

	if len(e.s.chat.pendingImages) != 1 {
		t.Fatalf("expected 1 pasted image in IM chat, got %d", len(e.s.chat.pendingImages))
	}
	if !e.s.console.imCompFocused || !ct.Focused(imPlaceholder) {
		t.Fatalf("IM composer lost focus after pasting image: imCompFocused=%v ct.Focused=%v", e.s.console.imCompFocused, ct.Focused(imPlaceholder))
	}
	ct.Type("红框位置")
	settle(ct)
	if got := e.s.console.inputDraft; got != "看看截图 红框位置" {
		t.Fatalf("typing immediately after image paste failed or lost caret position: got %q, want %q", got, "看看截图 红框位置")
	}

	// 2. Console Workbench composer: switch to a workbench session while idle and verify the exact same flow.
	wb := e.s.StartWorkbenchSession("Paste Focus WB")
	e.s.switchSession(wb.ID)
	settle(ct)

	wbPlaceholder := e.s.tr("输入工作台指令，支持 @ 上下文引用、/ 斜杠命令与代码分析…", "Ask anything in workbench… @ context · / commands · Enter to send")
	if err := ct.Focus(wbPlaceholder); err != nil {
		t.Fatalf("focus Workbench composer: %v", err)
	}
	ct.Type("修复这里 ")
	settle(ct)
	ct.Key(ui.Cmd, ui.KeyV)
	settle(ct)

	if len(e.s.chat.pendingImages) != 1 {
		t.Fatalf("expected 1 pasted image in Workbench, got %d", len(e.s.chat.pendingImages))
	}
	if !e.s.console.wbCompFocused || !ct.Focused(wbPlaceholder) {
		t.Fatalf("Workbench composer lost focus after pasting image: wbCompFocused=%v ct.Focused=%v", e.s.console.wbCompFocused, ct.Focused(wbPlaceholder))
	}
	ct.Type("按钮热区")
	settle(ct)
	if got := e.s.console.inputDraft; got != "修复这里 按钮热区" {
		t.Fatalf("Workbench typing immediately after image paste failed: got %q, want %q", got, "修复这里 按钮热区")
	}
}
