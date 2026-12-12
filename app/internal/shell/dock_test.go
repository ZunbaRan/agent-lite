package shell

import (
	"path/filepath"
	"testing"

	"github.com/egoist/mygo"
)

func TestDockIconSettingDefaultsAndPersistence(t *testing.T) {
	if got := (Settings{}).EffectiveDockIcon(); !got {
		t.Fatalf("EffectiveDockIcon() on zero Settings = false, want true")
	}
	if got := DockActivationPolicy(true); got != mygo.ActivationPolicyRegular {
		t.Fatalf("DockActivationPolicy(true) = %q, want %q", got, mygo.ActivationPolicyRegular)
	}
	if got := DockActivationPolicy(false); got != mygo.ActivationPolicyAccessory {
		t.Fatalf("DockActivationPolicy(false) = %q, want %q", got, mygo.ActivationPolicyAccessory)
	}

	path := filepath.Join(t.TempDir(), "setting.json")
	st, err := loadSettings(nil, path)
	if err != nil {
		t.Fatalf("loadSettings: %v", err)
	}
	if !st.get().EffectiveDockIcon() {
		t.Fatalf("initial settings EffectiveDockIcon = false, want true")
	}

	// Persist dock_icon=false and ModeConsole, then reload from disk.
	off := false
	st.update(func(s *Settings) {
		s.DockIcon = &off
		s.Mode = ModeConsole
	})

	// Verify deep copy in get() does not alias internal pointer.
	snap := st.get()
	if snap.DockIcon == nil || *snap.DockIcon {
		t.Fatalf("snap.DockIcon = %v, want false", snap.DockIcon)
	}
	*snap.DockIcon = true
	if st.get().EffectiveDockIcon() {
		t.Fatalf("mutating snapshot mutated internal settingsStore.DockIcon")
	}

	reloaded := LoadSettingsFile(path, nil)
	if reloaded.EffectiveDockIcon() {
		t.Fatalf("reloaded EffectiveDockIcon = true, want false")
	}
	if reloaded.Mode != ModeConsole {
		t.Fatalf("reloaded Mode = %q, want %q", reloaded.Mode, ModeConsole)
	}
}

func TestTrayAndDockMenus(t *testing.T) {
	e := newEnv(t)

	findDockCheckbox := func(m *mygo.Menu) *mygo.MenuItem {
		for _, it := range m.Items() {
			if it.Type == mygo.MenuItemCheckbox && (it.Label == "显示程序坞图标" || it.Label == "Show Dock Icon") {
				return it
			}
		}
		return nil
	}

	it := findDockCheckbox(e.s.trayMenu())
	if it == nil {
		t.Fatalf("trayMenu missing Dock Icon checkbox")
	}
	if !it.Checked {
		t.Fatalf("Dock Icon checkbox Checked = false, want true by default")
	}

	// Simulate unchecking in the tray menu.
	it.Checked = false
	it.Click(it, nil)
	if e.s.settings.get().EffectiveDockIcon() {
		t.Fatalf("expected EffectiveDockIcon false after unchecking tray item")
	}

	it2 := findDockCheckbox(e.s.trayMenu())
	if it2 == nil || it2.Checked {
		t.Fatalf("expected refreshed trayMenu Dock Icon checkbox to be unchecked")
	}

	// Re-enable via SetDockIcon.
	e.s.SetDockIcon(true)
	if !e.s.settings.get().EffectiveDockIcon() {
		t.Fatalf("expected EffectiveDockIcon true after SetDockIcon(true)")
	}

	// Dock right-click menu exposes quick window actions.
	dm := e.s.dockMenu()
	if dm == nil || len(dm.Items()) < 4 {
		t.Fatalf("dockMenu items = %d, want at least 4", len(dm.Items()))
	}
}

func TestHandleDockActivate(t *testing.T) {
	t.Run("opens console when all main windows hidden even if floating ball visible", func(t *testing.T) {
		e := newEnv(t)
		e.s.handleDockActivate(true)
		if !e.s.IsConsoleVisible() {
			t.Fatalf("expected Console visible after Dock click with hasVisibleWindows=true")
		}
		e.s.HideConsole()
		e.s.handleDockActivate(false)
		if !e.s.IsConsoleVisible() {
			t.Fatalf("expected Console visible after Dock click with hasVisibleWindows=false")
		}
	})

	t.Run("respects panel mode when no window is visible", func(t *testing.T) {
		e := newEnv(t)
		e.s.settings.update(func(x *Settings) { x.Mode = ModePanel })
		e.s.handleDockActivate(false)
		if !e.s.panelShowing() {
			t.Fatalf("expected Panel showing in ModePanel on Dock click")
		}
		if e.s.IsConsoleVisible() {
			t.Fatalf("did not expect Console visible in ModePanel")
		}
	})

	t.Run("keeps panel focused if panel is already open", func(t *testing.T) {
		e := newEnv(t)
		e.s.showPanel("test")
		e.s.handleDockActivate(true)
		if !e.s.panelShowing() {
			t.Fatalf("expected Panel to remain showing")
		}
		if e.s.IsConsoleVisible() {
			t.Fatalf("expected Console not to override already-open Panel")
		}
	})

	t.Run("opens setup panel when setup is needed", func(t *testing.T) {
		e := newEnv(t)
		e.s.hasKey = false
		e.s.handleDockActivate(false)
		if !e.s.panelShowing() {
			t.Fatalf("expected setup Panel showing when API key missing")
		}
	})

	t.Run("no-op while quitting", func(t *testing.T) {
		e := newEnv(t)
		e.s.quitting = true
		e.s.handleDockActivate(false)
		if e.s.IsConsoleVisible() || e.s.panelShowing() {
			t.Fatalf("expected no window opened during quit")
		}
	})
}
