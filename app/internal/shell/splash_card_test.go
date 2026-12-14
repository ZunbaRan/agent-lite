package shell

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/plugindsl"
)

func TestAll20BuiltinSplashCardsAndCardChain(t *testing.T) {
	e := newEnv(t)
	allBuiltins := []struct {
		appID      string
		targetView string
	}{
		{"mac-pulse", "disk:analyzer"},
		{"today", "today:brief"},
		{"calendar", "calendar:view"},
		{"todo", "todo:list"},
		{"note", "note:list"},
		{"reminder", "reminder:list"},
		{"timer", "timer:list"},
		{"clip", "clip:history"},
		{"snippet", "snippet:list"},
		{"artifacts", "builtin:artifacts"},
		{"ideas", "builtin:ideas"},
		{"connectors", "builtin:connectors"},
		{"mcp-manager", "builtin:mcp"},
		{"skills-manager", "builtin:skills"},
		{"apps", "builtin:apps"},
		{"rules", "builtin:rules"},
		{"bg-tasks", "builtin:tasks"},
		{"trace", "builtin:trace"},
		{"settings", "builtin:settings"},
		{"permissions", "builtin:permissions"},
	}

	for _, tc := range allBuiltins {
		sid := "splash:" + tc.appID
		// Landing pages are disabled by default: splashIDFor returns "" and
		// openAppManual routes directly to each app's functional primary_view.
		if appLandingPagesEnabled {
			t.Fatalf("expected appLandingPagesEnabled=false by default")
		}
		if got := e.s.splashIDFor(tc.appID); got != "" {
			t.Fatalf("splashIDFor(%q) = %q, want empty while landing pages are disabled", tc.appID, got)
		}
		if got := e.s.splashIDFor(tc.targetView); got != "" {
			t.Fatalf("splashIDFor(%q) = %q, want empty while landing pages are disabled", tc.targetView, got)
		}
		direct := e.s.openAppManual(tc.appID, "user")
		if direct.id != tc.targetView {
			t.Fatalf("openAppManual(%q) opened %q want direct functional view %q", tc.appID, direct.id, tc.targetView)
		}
		if e.s.frags.byID(sid) != nil {
			t.Fatalf("openAppManual(%q) must not open %s while landing pages are disabled", tc.appID, sid)
		}
		e.s.closeFragment(direct, "test")

		// Preserved splash specs & renderer remain fully intact when invoked directly.
		spec, ok := e.s.splashSpecFor(sid)
		if !ok {
			t.Fatalf("missing splashSpec for %s", sid)
		}
		if spec.TargetView != tc.targetView {
			t.Fatalf("%s targetView=%q want %q", sid, spec.TargetView, tc.targetView)
		}
		f := e.s.openFragment(sid, nil, "test-preserved-splash")
		if f.id != sid {
			t.Fatalf("openFragment(%q) opened %q want %q", sid, f.id, sid)
		}
		tt := ui.NewTester(f.view, 376, 536)
		settle(tt)
		joined := strings.Join(tt.Texts(), " | ")
		if !strings.Contains(joined, spec.CTALabel) {
			t.Fatalf("%s missing CTA %q; texts=%q", sid, spec.CTALabel, joined)
		}
		if strings.Contains(joined, "开屏首页") {
			t.Fatalf("%s must not render a back-to-splash button; texts=%q", sid, joined)
		}
		// Clicking CTA opens Card 2 AND immediately dismisses the transient Card 1 Splash.
		if err := tt.Click(spec.CTALabel); err != nil {
			t.Fatalf("click CTA on %s: %v", sid, err)
		}
		tt.Frame()
		card2 := e.s.frags.byID(tc.targetView)
		if card2 == nil {
			t.Fatalf("%s CTA failed to open Card 2 (%s)", sid, tc.targetView)
		}
		if e.s.frags.byID(sid) != nil {
			t.Fatalf("%s Card 1 splash must auto-dismiss once user enters Card 2", sid)
		}
		// Verify Card 2 also has ZERO "<- 开屏首页" back button.
		t2 := ui.NewTester(card2.view, 396, 540)
		settle(t2)
		if strings.Contains(strings.Join(t2.Texts(), " | "), "开屏首页") {
			t.Fatalf("Card 2 (%s) must NEVER show a '<- 开屏首页' back button", tc.targetView)
		}
		e.s.closeFragment(card2, "test")
	}
}

func TestCustomL2SplashToListToDetailThreeCardChain(t *testing.T) {
	e := newEnv(t)
	bundle := plugindsl.LedgerTemplate()
	if _, err := plugindsl.InstallBundle(e.s.plugins.Dir(), bundle); err != nil {
		t.Fatalf("InstallBundle: %v", err)
	}
	e.s.plugins.Reload()

	// Landing pages disabled: manual click bypasses ledger:home and lands straight on ledger:main.
	if got := e.s.splashIDFor("ledger"); got != "" {
		t.Fatalf("expected splashIDFor(ledger) empty when disabled, got %q", got)
	}
	manual := e.s.openAppManual("ledger", "user")
	if manual.id != "ledger:main" || e.s.frags.byID("ledger:home") != nil {
		t.Fatalf("openAppManual(ledger) must bypass splash and open ledger:main; got %q", manual.id)
	}
	e.s.closeFragment(manual, "test")

	// Preserved custom splash view still renders and transitions cleanly when opened directly.
	card1 := e.s.openFragment("ledger:home", nil, "test-preserved-splash")
	if card1.id != "ledger:home" {
		t.Fatalf("expected custom SplashView ledger:home, got %q", card1.id)
	}
	t1 := ui.NewTester(card1.view, 376, 536)
	settle(t1)
	if err := t1.Click("打开记账本"); err != nil {
		t.Fatalf("click custom splash CTA: %v (texts=%q)", err, t1.Texts())
	}
	t1.Frame()

	// Card 2 (ledger:main) opens and transient Card 1 Splash (ledger:home) auto-dismisses!
	card2 := e.s.frags.byID("ledger:main")
	if card2 == nil {
		t.Fatalf("expected Card 2 ledger:main to open from ledger:home")
	}
	if e.s.frags.byID("ledger:home") != nil {
		t.Fatalf("expected Card 1 splash ledger:home to auto-dismiss when opening Card 2")
	}

	// Direct functional launch skips splash entirely
	e.s.closeFragment(card2, "test")
	direct := e.s.openFragment("ledger:main", nil, "agent")
	if direct.id != "ledger:main" || e.s.frags.byID("ledger:home") != nil {
		t.Fatalf("direct functional launch must skip splash; got id=%q splashOpen=%v", direct.id, e.s.frags.byID("ledger:home") != nil)
	}
}

func TestCalendarEventOpensIndependentDetailSidecar(t *testing.T) {
	e := newEnv(t)
	now := e.data.Now()
	ev, err := e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "Card 3 Detail Check",
		StartAt:  time.Date(now.Year(), now.Month(), now.Day(), 14, 0, 0, 0, now.Location()),
		EndAt:    time.Date(now.Year(), now.Month(), now.Day(), 15, 0, 0, 0, now.Location()),
		Category: "meeting",
	})
	if err != nil {
		t.Fatal(err)
	}
	cal := e.s.openFragment("calendar:view", nil, "test")
	tt := ui.NewTester(cal.view, 396, 570)
	settle(tt)
	if err := tt.Click("Card 3 Detail Check"); err != nil {
		t.Fatalf("click calendar event: %v (texts=%q)", err, tt.Texts())
	}
	tt.Frame()
	kind, itemID, _ := e.s.SidecarOpen()
	if kind != "calendar_event" || itemID != ev.ID {
		t.Fatalf("expected calendar_event sidecar for %q, got kind=%q itemID=%q", ev.ID, kind, itemID)
	}
}
