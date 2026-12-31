package shell

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/mcpserver"
	"agentlite/internal/sandbox"
)

func TestEffectiveSessionPermission(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.sess.records = append(s.sess.records,
		SessionRecord{ID: "plain", Kind: "chat"},
		SessionRecord{ID: "asks", Kind: "chat", PermissionMode: "ask"},
		SessionRecord{ID: "coord", Kind: "workbench", RelationKind: RelProjectCoordinator},
		SessionRecord{ID: "thread", Kind: "workbench", RelationKind: RelProjectThread},
		SessionRecord{ID: "thread-full", Kind: "workbench", RelationKind: RelProjectThread, PermissionMode: "full"},
	)
	for _, auto := range []bool{true, false} {
		s.settings.update(func(x *Settings) { x.AutoApproveLocal = &auto })
		def := sandbox.ModeAutoSafe
		if auto {
			def = sandbox.ModeFull
		}
		for _, c := range []struct {
			id        string
			mode      sandbox.Mode
			inherited bool
		}{
			{"plain", def, true},
			{mainSessionID, def, true},
			{"asks", sandbox.ModeAsk, false},
			{"coord", sandbox.ModeAutoSafe, true},
			{"thread", sandbox.ModeAutoSafe, true},
			{"thread-full", sandbox.ModeFull, false},
		} {
			mode, inherited := s.EffectiveSessionPermission(c.id)
			if mode != c.mode || inherited != c.inherited {
				t.Errorf("auto=%v %s: got %s inherited=%v, want %s %v", auto, c.id, mode, inherited, c.mode, c.inherited)
			}
			// What is enforced and what the prompt says must be what is shown.
			if got, _ := s.SessionSandboxPolicy(c.id); got != mode {
				t.Errorf("%s: the sandbox enforces %s, shown %s", c.id, got, mode)
			}
			if got := s.wbPermissionMode(s.sessionByID(c.id)); got != string(mode) {
				t.Errorf("%s: the prompt says %s, shown %s", c.id, got, mode)
			}
		}
	}
}

func TestSetSessionPermissionMode(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.SetSessionPermissionMode(mainSessionID, sandbox.ModeAsk)
	if mode, inherited := s.EffectiveSessionPermission(mainSessionID); mode != sandbox.ModeAsk || inherited {
		t.Fatalf("main: got %s inherited=%v", mode, inherited)
	}
	if rec := s.sessionByID(mainSessionID); rec == nil || rec.PermissionMode != "ask" {
		t.Fatalf("main has no record of its tier: %+v", rec)
	}

	s.sess.records = append(s.sess.records, SessionRecord{ID: "srv", Kind: "workbench", Home: control.HomeServer})
	if !s.isCloudSession(s.sessionByID("srv")) {
		t.Fatal("test setup: not a cloud session")
	}
	s.SetSessionPermissionMode("srv", sandbox.ModeFull)
	if got := s.sessionByID("srv").PermissionMode; got != "" {
		t.Fatalf("a cloud session took a tier of this Mac: %q", got)
	}
}

func TestProjectThreadsInheritCoordinatorPermission(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	s := e.s
	p, err := s.mem.CreateProjectSpace("perm", "Perm", "general", "goal")
	if err != nil {
		t.Fatal(err)
	}
	coordID := s.EnsureProjectCoordinatorSession(p.ID).ID
	spawn := func(caller string) (string, sandbox.Mode) {
		t.Helper()
		th, err := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
			CallerSessionID: caller, ProjectID: p.ID, Title: "T", Prompt: "do it", Target: ProjTargetLocal,
		})
		if err != nil {
			t.Fatal(err)
		}
		mode, _ := s.EffectiveSessionPermission(th.SessionID)
		return th.SessionID, mode
	}
	first, mode := spawn("")
	if mode != sandbox.ModeAutoSafe {
		t.Fatalf("a thread starts with %s", mode)
	}
	s.SetSessionPermissionMode(coordID, sandbox.ModeFull)
	if _, mode = spawn(coordID); mode != sandbox.ModeFull {
		t.Fatalf("a thread of a full Coordinator got %s", mode)
	}
	if mode, _ = s.EffectiveSessionPermission(first); mode != sandbox.ModeAutoSafe {
		t.Fatalf("an existing thread changed to %s", mode)
	}
	if _, mode = spawn(first); mode != sandbox.ModeAutoSafe {
		t.Fatalf("an auto-safe thread spawned one with %s", mode)
	}
}

func TestPermissionChipOnEverySurface(t *testing.T) {
	const openFull, ask = "执行权限：Full Access", "逐步确认 · 写文件、跑命令前都先问你"
	for _, c := range []struct {
		name string
		view func(s *Shell) *ui.Tester
	}{
		{"board", func(s *Shell) *ui.Tester {
			s.ShowConsole("test")
			s.consoleSwitchView(cViewChat)
			return ui.NewTester(s.ConsoleView, consoleDefaultW, consoleDefaultH)
		}},
		{"panel", func(s *Shell) *ui.Tester { return ui.NewTester(s.PanelView, panelW, panelH) }},
		{"lite", func(s *Shell) *ui.Tester { return ui.NewTester(s.LiteView, liteW+2*litePad, 640) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			ct := c.view(e.s)
			settle(ct)
			if err := ct.Click(openFull); err != nil {
				t.Fatalf("no chip with the tier in force: %v", err)
			}
			settle(ct)
			if mode, _ := e.s.EffectiveSessionPermission(mainSessionID); mode != sandbox.ModeFull {
				t.Fatalf("opening the options changed the tier to %s", mode)
			}
			if err := ct.Click(ask); err != nil {
				t.Fatalf("options: %v", err)
			}
			settle(ct)
			if mode, _ := e.s.EffectiveSessionPermission(mainSessionID); mode != sandbox.ModeAsk {
				t.Fatalf("picked ask, got %s", mode)
			}
			if err := ct.Click(ask); err == nil {
				t.Fatal("the options stayed open")
			}
			if err := ct.Click("执行权限：逐步确认"); err != nil {
				t.Fatalf("the chip doesn't show the new tier: %v", err)
			}
		})
	}
}
