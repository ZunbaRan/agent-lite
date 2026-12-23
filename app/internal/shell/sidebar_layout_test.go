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
