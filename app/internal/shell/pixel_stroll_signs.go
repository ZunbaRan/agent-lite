package shell

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type psMarker struct {
	label string
	x, y  float32
	near  bool
}

func (e *psEngine) strollMarkers() []psMarker {
	var markers []psMarker
	for _, spot := range psStops {
		if spot.scene != e.scene {
			continue
		}
		px, py := e.screenAt(spot.x, spot.y)
		if px < 0 || px > psViewW || py < 0 || py > psViewH {
			continue
		}
		label := spot.label
		near := psDist(e.playerX-spot.x, e.playerY-spot.y) < 61
		if near {
			label = "E · " + label
		}
		markers = append(markers, psMarker{label, px, py - 26, near})
	}
	for _, resident := range e.npcs {
		if resident.scene != e.scene || resident.bubbleTTL > 0 {
			continue
		}
		if psDist(e.playerX-resident.wx, e.playerY-resident.wy) < 150 {
			px, py := e.screenAt(resident.wx, resident.wy)
			markers = append(markers, psMarker{"聊聊 · " + resident.name, px, py - 50, true})
		}
	}
	return markers
}

func paintStrollMarkers(painter *ui.Painter, bounds ui.Rect, markers []psMarker) {
	font := style.Of(style.FontSize(10), style.FontWeight(600))
	for _, marker := range markers {
		label := painter.ShapeText(marker.label, font, 110)
		if label == nil {
			continue
		}
		width, height := label.Width+14, label.Height+6
		left := bounds.X + bounds.W*marker.x/psViewW - width/2
		top := bounds.Y + bounds.H*marker.y/psViewH - height/2
		if left < bounds.X || left+width > bounds.X+bounds.W || top < bounds.Y || top+height > bounds.Y+bounds.H {
			continue
		}
		bg, fg := style.RGBA(35, 30, 47, 0.83), style.Hex("#FFF5D7")
		if marker.near {
			bg, fg = style.Hex("#FFE39C"), style.Hex("#462C25")
		}
		painter.Fill(ui.Rect{X: left, Y: top, W: width, H: height}, bg, 10)
		painter.Text(label, left+7, top+3, fg)
	}
}

func (s *Shell) renderStrollActions(st *pixelStrollState, scene string) {
	ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(6)).Children(func() {
		for _, spot := range psStops {
			if spot.scene != scene {
				continue
			}
			s.consoleQuietBtn("ps-use-"+spot.id, spot.label, func() {
				st.mu.Lock()
				engine := st.eng
				if engine.scene == scene {
					if spot.id == "exit" || psDist(engine.playerX-spot.x, engine.playerY-spot.y) < 72 {
						engine.useStop(spot.id)
					} else {
						engine.approach(spot.id, spot.x, spot.y+17)
					}
				}
				st.mu.Unlock()
				s.pixelStrollInvalidate()
			})
		}
		s.consolePrimaryBtn("ps-talk", "找人聊聊", func() {
			st.mu.Lock()
			if resident := st.eng.nearestNPC(); resident != nil {
				st.eng.selectResident(resident)
			} else {
				for _, resident := range st.eng.npcs {
					if resident.scene == scene {
						st.eng.approach(resident.id, resident.wx, resident.wy+17)
						break
					}
				}
			}
			st.mu.Unlock()
			s.pixelStrollInvalidate()
		})
	})
}
