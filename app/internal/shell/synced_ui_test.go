package shell

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/theme"
)

func TestComposerScopePill(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)
	useTestTeamServer(t, e.s)
	t.Cleanup(e.s.closeAllSessionRuntimes)
	shows := func(text string) bool {
		settle(ct)
		return slices.ContainsFunc(ct.Texts(), func(s string) bool { return strings.Contains(s, text) })
	}
	newChat := func(title, project string) *SessionRecord {
		t.Helper()
		*e.now = e.now.Add(time.Second + time.Millisecond) // session IDs come from the clock
		e.s.startSideChat(title, project)
		rec := e.s.activeSession()
		if rec == nil || rec.Title != title {
			t.Fatalf("active session: %+v", rec)
		}
		return rec
	}
	for _, p := range []struct{ id, scope string }{{"open-lab", "personal"}, {"secret-deal", "isolated"}} {
		if _, err := e.s.mem.CreateProjectSpace(p.id, p.id, "general", ""); err != nil {
			t.Fatal(err)
		}
		if err := e.s.mem.SetProjectScope(p.id, p.scope); err != nil {
			t.Fatal(err)
		}
	}

	// ---- Disconnected: nothing of this exists ----
	rec := newChat("Before", "")
	if sc := e.s.sessionScopeOf(rec); sc.Visible || e.s.sessionBadge(rec) != "" {
		t.Fatalf("scope without a team server: %+v", sc)
	}
	if shows(e.s.syncScopeLabel("")) {
		t.Fatalf("the scope pill shows without a team server: %q", ct.Texts())
	}
	if err := e.s.setSessionScope(rec.ID, control.SyncModeServer); err == nil || rec.Home != "" {
		t.Fatalf("a session was synced without a team server: %+v, %v", rec, err)
	}

	// ---- Connected: Local Only stays the default ----
	if _, err := e.s.HostTeamServerAsAdmin(context.Background(), control.HostServerStartRequest{
		Listen: "127.0.0.1:0", DataDir: filepath.Join(t.TempDir(), "server"), Name: "Studio", DisplayName: "Leo", Handle: "leo",
	}); err != nil {
		t.Fatalf("HostTeamServerAsAdmin: %v", err)
	}
	e.s.teamProjects()
	if rec = e.s.activeSession(); rec.Home != "" || rec.SyncMode != "" {
		t.Fatalf("connecting changed an existing session: %+v", rec)
	}
	rec = newChat("After", "")
	id := rec.ID
	sc := e.s.sessionScopeOf(rec)
	if rec.Home != "" || !sc.Visible || !sc.Choose || sc.Mode != "" || sc.Label != e.s.syncScopeLabel("") {
		t.Fatalf("a new session must be Local Only: %+v, %+v", rec, sc)
	}
	if !shows(e.s.syncScopeLabel("")) {
		t.Fatalf("no scope pill: %q", ct.Texts())
	}

	// ---- The user picks a mode before the first message ----
	pick := func(label string) {
		t.Helper()
		pill := e.s.tr("会话位置：", "Where this session lives: ") + e.s.sessionScopeOf(e.s.sessionByID(id)).Label
		for _, l := range []string{pill, label} {
			if err := ct.Click(l); err != nil {
				t.Fatalf("click %q: %v; texts %q", l, err, ct.Texts())
			}
			settle(ct)
		}
	}
	for _, mode := range []string{control.SyncModeServer, control.SyncModeDevice, ""} {
		if mode != "" {
			pick(e.s.syncScopeLabel(mode))
		} else if err := e.s.setSessionScope(id, ""); err != nil { // the badges in the session list have this text too
			t.Fatal(err)
		}
		home := ""
		if mode != "" {
			home = control.HomeServer
		}
		got := e.s.sessionByID(id)
		if got.Home != home || got.SyncMode != mode || got.ServerID != "" {
			t.Fatalf("picked %q, record %+v", mode, got)
		}
		if !shows(e.s.syncScopeLabel(mode)) {
			t.Fatalf("the pill does not show %q: %q", e.s.syncScopeLabel(mode), ct.Texts())
		}
	}

	// ---- After the first message the place is fixed; Promote is offered ----
	e.s.sessionByID(id).MsgCount = 2
	if sc := e.s.sessionScopeOf(e.s.sessionByID(id)); sc.Choose || !sc.Promote {
		t.Fatalf("scope after a turn: %+v", sc)
	}
	if err := e.s.setSessionScope(id, control.SyncModeServer); err == nil {
		t.Fatal("the scope changed after the first turn")
	}

	// ---- A vault project locks the session to this Mac ----
	if sc := e.s.sessionScopeOf(newChat("Lab", "open-lab")); !sc.Choose {
		t.Fatalf("a session of an ordinary project: %+v", sc)
	}
	vault := newChat("Deal", "secret-deal")
	sc = e.s.sessionScopeOf(vault)
	if !sc.Visible || sc.Choose || sc.Promote || sc.Mode != "" || sc.Hint == "" {
		t.Fatalf("scope of a vault session: %+v", sc)
	}
	if !shows(sc.Hint) {
		t.Fatalf("the pill does not say why it is locked: %q", ct.Texts())
	}
	if err := e.s.setSessionScope(vault.ID, control.SyncModeServer); err == nil || e.s.sessionByID(vault.ID).Home != "" {
		t.Fatal("a vault session was synced")
	}

	// ---- Main is always local ----
	main := e.s.sessionByID(mainSessionID)
	if sc := e.s.sessionScopeOf(main); sc.Choose || sc.Promote || sc.Mode != "" {
		t.Fatalf("scope of Main: %+v", sc)
	}
	if err := e.s.setSessionScope(mainSessionID, control.SyncModeServer); err == nil || main.Home != "" {
		t.Fatal("Main was synced")
	}
}
