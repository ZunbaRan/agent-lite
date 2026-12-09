package shell

import (
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/egoist/mygo"

	"agentlite/internal/macos"
)

// Cards on the bottom layer (PROTOTYPE_V4 §3): the cards sit just above
// the desktop icons, under every app window. The ball, the capsule, the
// panel, the dock and the shelf stay on top. In Tidy, cards move out of
// the way of app windows; an app over all of them sends them to the shelf
// as "no room", and they come back when it moves away.

func (s *Shell) bottomLayer() bool { return s.settings.get().CardsLayer == "bottom" }

// alwaysFloat reports whether a card should stay above normal apps even
// when desktop-layer cards are enabled (e.g. Settings, Trace, Catalog).
func alwaysFloat(id string) bool {
	switch id {
	case "builtin:settings", "builtin:setting", "builtin:permissions", "builtin:update", "builtin:workspace", "builtin:trace", "builtin:tools", "builtin:detail", "builtin:diff", "builtin:catalog", "builtin:mcp", "builtin:skills", "builtin:apps", "builtin:tasks", "builtin:ideas", "builtin:rules", "builtin:connectors", "builtin:artifacts":
		return true
	}
	return false
}

// toLayer puts a card's window where it belongs: floating by default (or
// on the bottom layer if the user explicitly chose bottom mode), while
// pills on the shelf and system utility cards always float on top.
func (s *Shell) toLayer(w *mygo.Window) {
	if w == nil {
		return
	}
	bottom := s.bottomLayer()
	for _, f := range s.frags.open {
		if f.win == w && (f.stowed || f.autoStow || alwaysFloat(f.id)) {
			bottom = false
		}
	}
	mygo.RunOnMain(func() {
		h := w.NativeHandle()
		switch {
		case h == 0:
		case bottom:
			macos.SetBottomLayer(h)
		default:
			macos.SetFloatLayer(h)
		}
	})
}

// relayer puts every card where the setting says (it changed).
func (s *Shell) relayer() {
	for _, f := range s.frags.open {
		if f.win != nil && f.win.IsVisible() {
			s.toLayer(f.win)
		}
	}
}

// appWindows lists other apps' ordinary windows, front to back: bounds and
// the app's name only (spike S9: no titles, no contents).
func appWindows() ([]rect, []string) {
	self := os.Getpid()
	var out []rect
	var names []string
	for _, w := range macos.WindowBounds() {
		if w.PID == self || w.Layer != 0 || w.W < 80 || w.H < 60 {
			continue
		}
		out = append(out, rect{X: int(w.X), Y: int(w.Y), Width: int(w.W), Height: int(w.H)})
		names = append(names, w.Owner)
	}
	return out, names
}

// watchApps checks other apps' windows a few times a second while cards
// are tidied on the bottom layer, and lays the cards out again when they
// moved (PROTOTYPE_V4: every 220 ms while you drag). When the app stops
// moving, a hint says what happened: "2 cards made room for Safari".
func (s *Shell) watchApps() {
	go func() {
		timer := time.NewTimer(time.Second)
		defer timer.Stop()
		var last string
		moved, by := 0, ""
		for range timer.C {
			if s.quitting {
				return
			}
			// Fast off-main-thread check: when not in bottom-layer Tidy+MakeRoom,
			// avoid waking the main UI thread at all (0% idle CPU).
			st := s.settings.get()
			if st.Arrange != "tidy" || !st.MakeRoom || st.CardsLayer != "bottom" {
				if last != "" {
					last, moved = "", 0
					s.panel.Update(func() { s.frags.apps = nil; s.arrange() })
				}
				timer.Reset(time.Second)
				continue
			}
			var active bool
			s.panel.Update(func() {
				active = len(s.frags.open) > 0 && s.bottomLayer()
			})
			if !active {
				if last != "" {
					last, moved = "", 0
					s.panel.Update(func() { s.frags.apps = nil; s.arrange() })
				}
				timer.Reset(750 * time.Millisecond)
				continue
			}
			timer.Reset(250 * time.Millisecond)
			apps, names := appWindows()
			sig := fmt.Sprint(apps)
			if sig == last {
				if moved > 0 {
					n, who := moved, by
					moved, by = 0, ""
					s.panel.Update(func() {
						msg := countWord(n, "card", "cards") + " made room"
						if who != "" {
							msg += " for " + who
						}
						s.showHint(msg)
					})
				}
				continue
			}
			first := last == ""
			last = sig
			s.panel.Update(func() {
				before := s.autoStowedCount()
				old := map[string]rect{}
				for _, f := range s.frags.open {
					if f.placed != nil && s.showing(f) {
						old[f.inst] = *f.placed
					}
				}
				s.frags.apps, s.frags.appNames = apps, names
				s.arrange()
				if after := s.autoStowedCount(); after != before {
					s.usage.log("cards_make_room", map[string]any{"no_room": after})
				}
				if first {
					return
				}
				for _, f := range s.frags.open {
					o, ok := old[f.inst]
					if !ok || f.placed == nil || *f.placed == o {
						continue
					}
					moved++
					for i, a := range apps {
						if by == "" && rectsOverlap(o, a) {
							by = names[i]
						}
					}
				}
			})
		}
	}()
}

func rectsOverlap(a, b rect) bool {
	return a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height
}

// liveApps returns the app windows to avoid now.
func (s *Shell) liveApps() []rect {
	st := s.settings.get()
	if !st.MakeRoom || !s.bottomLayer() || st.Arrange != "tidy" {
		return nil
	}
	return slices.Clone(s.frags.apps)
}
