package uikit

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/pbhost"
	"agentlite/internal/plugindsl"
	"agentlite/internal/theme"
	"agentlite/pkg/appkit"
)

func TestOneContainerRuleAcrossAllThreeHostsAndLiveSkins(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark, theme.SkinGlass} {
		theme.SetSkin(skin)

		// 1. HostBoard: depth 0 has outer Tile frame (1px border); depth >= 1 flattens to 0 border.
		boardCtx := NewContext(ContextConfig{AppID: "timers", Host: HostBoard, Width: 960, Seed: theme.SeedTeal})
		c0 := boardCtx.ResolveContainerChrome()
		if !c0.HasOuterFrame || c0.BorderWidth <= 0 || !c0.ShowPinAffordance {
			t.Fatalf("skin=%s HostBoard depth=0 expected outer frame + border + pin affordance, got %+v", skin, c0)
		}
		c1 := boardCtx.Child().ResolveContainerChrome()
		if c1.HasOuterFrame || c1.BorderWidth != 0 || c1.Background != style.Transparent {
			t.Fatalf("skin=%s HostBoard depth=1 must flatten per One-Container Rule, got %+v", skin, c1)
		}

		// 2. HostFloatingCard: outer frame is provided by cardframe, so even depth 0 strips duplicate border!
		floatCtx := boardCtx.WithHost(HostFloatingCard, 360)
		fc0 := floatCtx.ResolveContainerChrome()
		if fc0.HasOuterFrame || fc0.BorderWidth != 0 || fc0.ShowPinAffordance {
			t.Fatalf("skin=%s HostFloatingCard depth=0 must strip outer border (zero double border), got %+v", skin, fc0)
		}
		fc1 := floatCtx.Child().ResolveContainerChrome()
		if fc1.HasOuterFrame || fc1.BorderWidth != 0 {
			t.Fatalf("skin=%s HostFloatingCard depth=1 must stay borderless, got %+v", skin, fc1)
		}

		// 3. HostPinDock: single-window Pin Dock provides dock bar chrome; inner PinScope has 0 border!
		dockCtx := boardCtx.WithHost(HostPinDock, 220)
		dc0 := dockCtx.ResolveContainerChrome()
		if dc0.HasOuterFrame || dc0.BorderWidth != 0 || dc0.ShowPinAffordance {
			t.Fatalf("skin=%s HostPinDock depth=0 must strip outer border, got %+v", skin, dc0)
		}
	}

	// Verify live skin toggle re-computes colors immediately on the same Context without stale cache.
	theme.SetSkin(theme.SkinPaper)
	ctx := NewContext(ContextConfig{AppID: "timers", Host: HostBoard, Width: 960, Seed: theme.SeedTeal})
	paperTile := ctx.LiveLook().Tile

	theme.SetSkin(theme.SkinDark)
	darkTile := ctx.LiveLook().Tile
	if paperTile == darkTile {
		t.Fatalf("expected LiveLook().Tile to update immediately on Paper -> Dark skin switch, got identical %+v", paperTile)
	}
}

func TestAtomicControlsTargetTrackerYieldAndAgentFX(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	pb := pbhost.NewHost(t.TempDir())
	pb.DisableSubprocess()
	t.Cleanup(func() { _ = pb.Close() })

	container := appkit.NewContainer(pb)
	defer container.Close()
	container.SetActiveSessionFunc(func() string { return "sess-fg" })

	tracker := NewTargetTracker()
	unsubTracker := tracker.BindContainer(container)
	defer unsubTracker()

	focusCount := 0
	toggledOn := false
	err := container.RegisterApp(appkit.AppDescriptor{
		ID:   "timers",
		Name: "Focus Timer",
		Seed: theme.SeedTeal,
		Actions: []appkit.ActionSpec{
			{
				Name:        "start_focus",
				Description: "Start 25m focus session",
				Risk:        appkit.RiskWrite,
				ExposeAgent: true,
				Handler: func(_ appkit.ActionContext, _ map[string]any) (appkit.ActionResult, error) {
					focusCount++
					return appkit.ActionResult{
						OK:      true,
						Summary: "started focus",
						Undo: func(context.Context) error {
							focusCount--
							return nil
						},
					}, nil
				},
			},
		},
		Controls: []appkit.ControlSpec{{
			ID:         "focus-btn",
			Kind:       "button",
			Label:      "Focus 25",
			Action:     "start_focus",
			Detachable: true,
		}},
	})
	if err != nil {
		t.Fatalf("RegisterApp: %v", err)
	}

	var pinnedURI string
	renderWidget := func(host HostKind) *Context {
		uictx := NewContext(ContextConfig{
			AppID:      "timers",
			Host:       host,
			InstanceID: "inst-" + string(host),
			Seed:       theme.SeedTeal,
			Width:      420,
			Container:  container,
			Tracker:    tracker,
			OnPin: func(uri string, _ PinSpec) {
				pinnedURI = uri
				_, _ = container.PinControl(context.Background(), uri)
			},
		})
		PinScope(uictx, "focus-scope", PinSpec{Label: "Quick Focus", Detachable: true, ShowPinButton: true}, func(child *Context) {
			if child.ContainerDepth != 1 {
				t.Errorf("PinScope child depth = %d, want 1", child.ContainerDepth)
			}
			KPITile(child, "kpi-sessions", KPISpec{Label: "Sessions", Value: "3"})
			TextField(child, "note-input", FieldBind{Placeholder: "Focus topic"})
			Toggle(child, "sound-toggle", StateBind[bool]{
				Label: "Bell",
				Get:   func() bool { return toggledOn },
				Set:   func(v bool) { toggledOn = v },
			}, ActionBind{})
			ActionButton(child, "focus-btn", ActionBind{
				Label:  "Focus 25",
				Action: "start_focus",
			})
		})
		return uictx
	}

	// Render across all 3 hosts in ui.NewTester: verify target rects registered & clicks work.
	for _, host := range []HostKind{HostBoard, HostFloatingCard, HostPinDock} {
		tt := ui.NewTester(func() {
			c := ui.Current()
			c.SetTheme(theme.Pieces())
			ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				renderWidget(host)
			})
		}, 440, 320)
		tt.Frame()

		snap, ok := tracker.Snapshot("surface:control:timers:focus-btn")
		if !ok {
			t.Fatalf("host=%s focus-btn not registered in TargetTracker", host)
		}
		rect, hasRect := snap.Bounds[host]
		if !hasRect || rect.W <= 0 || rect.H <= 0 {
			t.Fatalf("host=%s expected positive layout bounds for focus-btn, got %+v", host, rect)
		}

		if host == HostBoard {
			if err := tt.Click("Pin to desktop"); err != nil {
				t.Fatalf("click Pin to desktop on HostBoard: %v", err)
			}
			if pinnedURI != "surface:control:timers:focus-scope" && !container.IsPinned("surface:control:timers:focus-btn") {
				// focus-scope was pinned via OnPin callback; verify pinnedURI captured cleanly
				if pinnedURI == "" {
					t.Fatalf("expected OnPin to capture control URI")
				}
			}
		}
		if err := tt.Click("Focus 25"); err != nil {
			t.Fatalf("host=%s click Focus 25: %v", host, err)
		}
	}
	if focusCount != 3 {
		t.Fatalf("expected 3 clicks across 3 hosts, got %d", focusCount)
	}

	// Verify pointer hover left by tt.Click("Focus 25") triggers ShouldYield=true,
	// and once pointer leaves, 2s typing yield window governs yield cleanly.
	now := time.Now()
	if !tracker.ShouldYield("timers", "surface:control:timers:focus-btn", "action://timers/start_focus", now) {
		t.Fatalf("expected ShouldYield=true while pointer is hovering over focus-btn")
	}
	for _, host := range []HostKind{HostBoard, HostFloatingCard, HostPinDock} {
		tracker.SetHovered("surface:control:timers:focus-btn", host, false)
		tracker.SetHovered("surface:control:timers:focus-scope", host, false)
	}
	if tracker.ShouldYield("timers", "surface:control:timers:focus-btn", "action://timers/start_focus", now) {
		t.Fatalf("expected ShouldYield=false once pointer leaves and before typing")
	}

	// Verify 2s typing yield window on TextField target.
	tracker.NotifyUserTypingAt("surface:control:timers:note-input", now)
	if !tracker.ShouldYield("timers", "surface:control:timers:focus-btn", "action://timers/start_focus", now.Add(1500*time.Millisecond)) {
		t.Fatalf("expected ShouldYield=true at 1.5s after typing (< 2s window)")
	}
	if tracker.ShouldYield("timers", "surface:control:timers:focus-btn", "action://timers/start_focus", now.Add(2100*time.Millisecond)) {
		t.Fatalf("expected ShouldYield=false at 2.1s after typing (>= 2s window)")
	}

	// Verify foreground Agent dispatch triggers ActiveFX ripple on focus-btn, whereas background session does not.
	bgCtx := appkit.WithInvocation(context.Background(), appkit.InvocationMeta{SessionID: "sess-other", Principal: "agent"})
	if _, err := container.Bus().Dispatch(bgCtx, "action://timers/start_focus", nil); err != nil {
		t.Fatalf("bg dispatch: %v", err)
	}
	if _, _, _, active := tracker.ActiveFX("surface:control:timers:focus-btn", time.Now()); active {
		t.Fatalf("non-active session dispatch must NOT trigger ActiveFX ripple")
	}

	fgCtx := appkit.WithInvocation(context.Background(), appkit.InvocationMeta{SessionID: "sess-fg", Principal: "agent"})
	if _, err := container.Bus().Dispatch(fgCtx, "action://timers/start_focus", nil); err != nil {
		t.Fatalf("fg dispatch: %v", err)
	}
	if _, hl, seq, active := tracker.ActiveFX("surface:control:timers:focus-btn", time.Now()); !active || seq == 0 || hl <= 0 {
		t.Fatalf("active foreground session dispatch MUST trigger ActiveFX ripple; got active=%v seq=%d hl=%v", active, seq, hl)
	}
}

func TestDeclarativeL2ViewCompilerBackwardCompatibility(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)

	pb := pbhost.NewHost(t.TempDir())
	pb.DisableSubprocess()
	t.Cleanup(func() { _ = pb.Close() })

	container := appkit.NewContainer(pb)
	defer container.Close()

	tpls := plugindsl.GoldenTemplates()
	if len(tpls) == 0 {
		t.Fatalf("expected golden L2 templates")
	}
	ledger := tpls[0]
	_ = pb.EnsureSchema(context.Background(), ledger.Schema)
	for col, rows := range ledger.SeedRecords {
		for _, r := range rows {
			_, _ = pb.Create(context.Background(), col, r)
		}
	}

	for _, vw := range ledger.Views.Views {
		tree, err := CompileViewSpec(
			ledger.Manifest.ID,
			ledger.Manifest.Name,
			ledger.Manifest.Description,
			ledger.Manifest.PrimaryView,
			ledger.Schema,
			vw,
		)
		if err != nil {
			t.Fatalf("CompileViewSpec(%s, tpl=%s): %v", vw.ID, vw.Template, err)
		}
		tt := ui.NewTester(func() {
			c := ui.Current()
			c.SetTheme(theme.Pieces())
			uictx := NewContext(ContextConfig{
				AppID:      ledger.Manifest.ID,
				Host:       HostFloatingCard,
				InstanceID: "test-" + vw.ID,
				Seed:       ledger.Manifest.Tone,
				Container:  container,
			})
			RenderDeclarative(uictx, tree)
		}, 400, 480)
		tt.Frame()
		if se := tt.StaticEffects(); len(se) > 0 {
			t.Fatalf("view %s produced static effects: %v", vw.ID, se)
		}
	}
}
