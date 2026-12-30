package shell

import (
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

	// ---- Connected: Local Only stays the default, with ZERO noisy "仅本机" or Runner strip above composer ----
	joinTestServerAsAdmin(t, e.s, "Studio", "Leo", "leo")
	e.s.teamProjects()
	if rec = e.s.activeSession(); rec.Home != "" || rec.SyncMode != "" {
		t.Fatalf("connecting changed an existing session: %+v", rec)
	}
	rec = newChat("After", "")
	id := rec.ID
	sc := e.s.sessionScopeOf(rec)
	if rec.Home != "" || !sc.Visible || !sc.Choose || sc.Mode != "" || e.s.sessionBadge(rec) != "" {
		t.Fatalf("a new local session must be quiet Local Only (empty badge): %+v, %+v, badge=%q", rec, sc, e.s.sessionBadge(rec))
	}
	for _, forbidden := range []string{"仅本机", "本地 Runner", "云端 Runner"} {
		if shows(forbidden) {
			t.Fatalf("noisy runner/local text %q must NOT appear in sidebar or above composer: %q", forbidden, ct.Texts())
		}
	}

	// ---- Programmatic scope selection before the first message still works, while composer stays quiet ----
	for _, mode := range []string{control.SyncModeServer, control.SyncModeDevice, ""} {
		if err := e.s.setSessionScope(id, mode); err != nil {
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
		for _, forbidden := range []string{"仅本机", "本地 Runner", "云端 Runner"} {
			if shows(forbidden) {
				t.Fatalf("mode=%q: noisy label %q must NOT appear above composer or in tabs: %q", mode, forbidden, ct.Texts())
			}
		}
	}

	// ---- After the first message the place is fixed; Local NEVER promotes to Cloud ----
	e.s.sessionByID(id).MsgCount = 2
	if sc := e.s.sessionScopeOf(e.s.sessionByID(id)); sc.Choose || sc.Promote {
		t.Fatalf("scope after a turn must be locked without Promote: %+v", sc)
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
