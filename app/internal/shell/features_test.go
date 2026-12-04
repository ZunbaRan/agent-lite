package shell

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/theme"
)

type statsBackend struct {
	*agent.Fake
	usage agent.SessionUsage
}

func (b *statsBackend) SessionStats() agent.SessionUsage { return b.usage }

func TestLanguageSwitchStickyPerSession(t *testing.T) {
	e := newEnv(t)
	if got := e.s.Settings().Language; got != LangZH {
		t.Fatalf("default Language = %q, want %q", got, LangZH)
	}

	// Turn 1 locks the active session to Chinese (default).
	e.s.send("hello", "typed")
	e.pump(t)
	if len(e.fake.Prompts) != 1 || !strings.Contains(e.fake.Prompts[0], "[session_lang: zh]") {
		t.Fatalf("Turn 1 prompt missing [session_lang: zh]: %q", e.fake.Prompts)
	}
	if e.s.chat.sessionLang != LangZH {
		t.Fatalf("sessionLang = %q, want zh", e.s.chat.sessionLang)
	}

	// Switching Language to English mid-session updates Settings for future chats
	// but MUST NOT mutate the active session's locked language.
	e.s.setLanguage(LangEN)
	if e.s.Settings().Language != LangEN {
		t.Fatalf("Settings.Language = %q, want en", e.s.Settings().Language)
	}
	if e.s.chat.sessionLang != LangZH {
		t.Fatalf("active sessionLang mutated to %q; must stay zh", e.s.chat.sessionLang)
	}
	e.s.send("follow up", "typed")
	e.pump(t)
	if len(e.fake.Prompts) != 2 || strings.Contains(e.fake.Prompts[1], "[session_lang:") {
		t.Fatalf("Turn 2 in same session must not re-inject session_lang: %q", e.fake.Prompts[1])
	}

	// Starting a New Chat resets sessionLang and picks up English for the new session.
	e.s.newChat()
	if e.s.chat.sessionLang != "" {
		t.Fatalf("newChat should clear sessionLang, got %q", e.s.chat.sessionLang)
	}
	e.s.send("new session hello", "typed")
	e.pump(t)
	if len(e.fake.Prompts) != 3 || !strings.Contains(e.fake.Prompts[2], "[session_lang: en]") {
		t.Fatalf("New session Turn 1 missing [session_lang: en]: %q", e.fake.Prompts[2])
	}
	if e.s.chat.sessionLang != LangEN {
		t.Fatalf("new sessionLang = %q, want en", e.s.chat.sessionLang)
	}
}

func TestPromptCacheHitDisplay(t *testing.T) {
	e := newEnv(t)
	sb := &statsBackend{
		Fake:  e.fake,
		usage: agent.SessionUsage{Input: 2000, CacheRead: 8000, Output: 500, Total: 10500},
	}
	e.s.backend = sb
	if pct, ok := sb.usage.CacheHitRate(); !ok || pct != 80 {
		t.Fatalf("CacheHitRate = (%d, %v), want (80, true)", pct, ok)
	}

	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	if !pt.HasText("Cache 80%") {
		t.Fatalf("Panel header missing Cache 80%% badge; texts=%q", pt.Texts())
	}

	e.s.send("check cache", "typed")
	e.pump(t)
	tf := e.s.openFragment("builtin:trace", nil, "test")
	tt := ui.NewTester(tf.view, 380, 480)
	settle(tt)
	if !tt.HasText("Cache 80%") || !tt.HasText("8.0k cached") {
		t.Fatalf("Trace card missing cache hit strip; texts=%q", tt.Texts())
	}
}

func TestInPlaceUpdaterFlow(t *testing.T) {
	e := newEnv(t)
	relaunched := false
	e.s.upd.enabledFn = func() bool { return true }
	e.s.upd.checkFn = func(context.Context) (*mygo.Update, error) {
		return &mygo.Update{Version: "0.2.0", Notes: "Faster cards"}, nil
	}
	e.s.upd.installFn = func(_ context.Context, _ *mygo.Update, prog func(int64, int64)) error {
		prog(50, 100)
		prog(100, 100)
		return nil
	}
	e.s.upd.relaunchFn = func() { relaunched = true }

	e.s.checkUpdates(true)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updAvailable {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.upd.status != updAvailable || e.s.upd.version != "0.2.0" {
		t.Fatalf("after checkUpdates: status=%q ver=%q", e.s.upd.status, e.s.upd.version)
	}

	e.s.installUpdate()
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		e.s.runQueued()
		if e.s.upd.status == updReady {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e.s.upd.status != updReady {
		t.Fatalf("after installUpdate: status=%q", e.s.upd.status)
	}

	// Panel header exposes Restart button once update is installed in-place.
	pt := ui.NewTester(e.s.PanelView, panelW, 640)
	settle(pt)
	if err := pt.Click("Restart to Update"); err != nil {
		t.Fatalf("click Restart to Update: %v; texts=%q", err, pt.Texts())
	}
	pt.Frame()
	if !relaunched {
		t.Fatalf("expected relaunchForUpdate to be invoked")
	}
}

func TestAgentSimulatedUIDesktopControlAndFocusedHandle(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	todo := e.s.openFragment("todo:list", nil, "test")
	note := e.s.openFragment("note:list", nil, "test")

	// Focused card handle follows whichever card was focused last.
	e.s.cardFocused(todo)
	if todo.placed != nil && e.s.frags.tops[deckHandleKey] != (mygo.Point{X: todo.placed.X, Y: todo.placed.Y}) {
		t.Errorf("deck handle did not follow focused todo card: tops=%v todo=%+v", e.s.frags.tops[deckHandleKey], todo.placed)
	}

	// DesktopSnapshot reports open cards & settings.
	snap := e.s.DesktopSnapshot()
	if len(snap.Windows) != 2 {
		t.Fatalf("DesktopSnapshot windows = %d, want 2", len(snap.Windows))
	}

	// MoveCard visibly moves card via header pointer and updates focused handle.
	tx, ty := 140, 180
	moved, err := e.s.MoveCard(ctx, "note:list", &tx, &ty, 0, 0, "")
	if err != nil {
		t.Fatalf("MoveCard: %v", err)
	}
	if moved.X != 140 || moved.Y != 180 {
		t.Errorf("moved = (%d,%d), want (140,180)", moved.X, moved.Y)
	}
	if w := e.s.working(note); w == nil || w.verb != "dragging" || w.target != "header" {
		t.Errorf("expected visible dragging header pointer on note card, got %+v", w)
	}
	if e.s.frags.tops[deckHandleKey] != (mygo.Point{X: 140, Y: 180}) {
		t.Errorf("deck handle did not follow moved card: %+v", e.s.frags.tops[deckHandleKey])
	}

	// ResizeCard visibly resizes card via corner pointer and persists userSize.
	resized, err := e.s.ResizeCard(ctx, note.inst, 460, 520)
	if err != nil {
		t.Fatalf("ResizeCard: %v", err)
	}
	if resized.Width != 460 || resized.Height != 520 {
		t.Errorf("resized = %dx%d, want 460x520", resized.Width, resized.Height)
	}
	if w := e.s.working(note); w == nil || w.verb != "resizing" || w.target != "resize" {
		t.Errorf("expected visible resizing corner pointer on note card, got %+v", w)
	}

	// ArrangeDesktop & ControlApp drive real UI shell methods.
	if _, err := e.s.ArrangeDesktop(ctx, "assemble_board", "", "", "system-console"); err != nil {
		t.Fatalf("assemble_board: %v", err)
	}
	if e.s.BoardActive() != "system-console" {
		t.Fatalf("BoardActive = %q, want system-console", e.s.BoardActive())
	}
	if _, err := e.s.ArrangeDesktop(ctx, "split_board", "", "", ""); err != nil {
		t.Fatalf("split_board: %v", err)
	}
	if _, err := e.s.ControlApp(ctx, "theme", theme.SkinDark); err != nil {
		t.Fatalf("ControlApp theme: %v", err)
	}
	if e.s.Settings().Theme != theme.SkinDark {
		t.Fatalf("theme = %q, want dark", e.s.Settings().Theme)
	}
}
