package shell

import (
	"bytes"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"agentlite/internal/agent"
	"agentlite/internal/applog"
	"agentlite/internal/theme"
)

// Debug logging and switching developer mode must never opt in to per-frame STW.
func TestFrameStatsOptIn(t *testing.T) {
	defer log.SetOutput(log.Writer())
	defer log.SetFlags(log.Flags())
	defer applog.SetDebug(applog.IsDebug())
	for _, tc := range []struct{ app, native, env, logged string }{
		{"", "", "", "0"},
		{"12.5", "", "12.5", "12.5"},
		{"1", "", "1", "8"},
		{"16", "off", "off", "0"},
		{"16", "all", "all", "all"},
	} {
		t.Run(tc.app+"-"+tc.native, func(t *testing.T) {
			t.Setenv("AGENT_LITE_FRAME_STATS", tc.app)
			t.Setenv("MYGO_FRAME_STATS", tc.native)
			if tc.native == "" {
				if err := os.Unsetenv("MYGO_FRAME_STATS"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := applog.Init(applog.Options{Dir: t.TempDir()}); err != nil {
				t.Fatal(err)
			}
			defer applog.Close()
			applog.SetDebug(true)
			applog.SetDebug(false)
			got, present := os.LookupEnv("MYGO_FRAME_STATS")
			if got != tc.env || present != (tc.env != "") || applog.FrameStatsMs() != tc.logged {
				t.Fatalf("frame stats = %q (present %v), boot threshold %q", got, present, applog.FrameStatsMs())
			}
		})
	}
}

// Exercise the embedded programs with real uniforms at two fixed phases.
// Only this tiny test scene uses the Kage interpreter on a software painter.
func TestComposerShadersRenderDifferentPhases(t *testing.T) {
	defer theme.SetSkin(theme.Skin())
	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		theme.SetSkin(skin)
		accent := theme.Seed(theme.SeedSlate)
		for _, program := range []*shader.Shader{composerRing, statusShimmer} {
			render := func(phase float32) []byte {
				tt := ui.NewTester(func() {
					ui.Current().SetTheme(theme.Pieces())
					ui.Box().Style(style.Width(96), style.Height(46)).Draw(func(p *ui.Painter, r ui.Rect) {
						if program == composerRing {
							program.Draw(p, r, shader.Options{Values: ringValues(12, accent).Float(ringPhase, phase).Float(ringStrength, 1)})
							return
						}
						v := program.NewValues().Color(shimmerBase, theme.Ink3).Color(shimmerShine, accent.Primary)
						program.Text(p, 4, 8, "Thinking…", 14, shader.Options{Values: v.Float(shimmerPhase, phase)})
					})
				}, 96, 46)
				return tt.Image().Pix
			}
			if bytes.Equal(render(0), render(0.5)) {
				t.Errorf("%s: shader output did not move (ring=%v)", skin, program == composerRing)
			}
		}
	}
}

// Neither a headless view nor a software window may keep asking for frames.
func TestComposerShaderFallbackSettles(t *testing.T) {
	for _, software := range []bool{false, true} {
		s := newEnv(t).s
		if software {
			s.panel = new(mygo.Window) // Tester still uses a CPU painter
		}
		st := streamExt(s)
		tt := ui.NewTester(func() {
			ui.Current().SetTheme(theme.Pieces())
			ui.Column().Style(style.Padding(12)).Children(func() {
				s.renderBotIMTypingIndicator(false, "test")
				ui.Box().Style(style.Width(220), style.Height(48)).Children(func() {
					s.consoleComposerSheen(24)
				})
			})
		}, 260, 160)
		for _, running := range []bool{false, true, false} {
			s.chat.running = running
			st.runningSig.Set(running)
			st.busySig.Set(st.busySig.Peek() + 1)
			settle(tt)
			if tt.FrameRequested() || tt.HasText(s.botIMTypingLabel()) != running {
				t.Fatalf("software=%v running=%v pending=%v texts=%v", software, running, tt.FrameRequested(), tt.Texts())
			}
			if len(tt.Untracked()) != 0 || len(tt.StaticEffects()) != 0 {
				t.Fatalf("untracked=%v static=%v", tt.Untracked(), tt.StaticEffects())
			}
		}
	}
}

// A one-second elapsed tick must not replace the Chat Stop icon.
func TestChatStopIconSurvivesElapsedTicks(t *testing.T) {
	s := seedConsoleChatEnv(t).s
	s.ShowConsole("test")
	tt := ui.NewTester(s.ConsoleView, consoleDefaultW, consoleDefaultH)
	s.consoleSendIM("hello")
	settle(tt)
	before := tt.Stats().Made
	busy := s.streamBusySig()
	for range 3 {
		busy.Set(busy.Peek() + 1)
		tt.Frame()
	}
	if made := tt.Stats().Made - before; made != 0 {
		t.Errorf("elapsed ticks remounted %d elements", made)
	}
	if err := tt.Click(s.tr("停止", "Stop")); err != nil || s.chat.running {
		t.Fatalf("stop action after ticks: %v, running=%v", err, s.chat.running)
	}
}

// Published snapshots survive growth, paragraph breaks, and a trace phase change.
func TestStreamDeltaBuffer(t *testing.T) {
	const chunk = "世界🌍 hello "
	const count = 8192
	want := strings.Repeat(chunk, count)
	s := newEnv(t).s
	s.chat.running = true
	turn := s.traceBegin("test", "")
	s.traceAgent(agent.Event{Kind: agent.ThinkDelta, Text: "plan"})
	s.traceAgent(agent.Event{Kind: agent.ThinkDelta, Text: " more"})
	think := turn.last(evThink)
	m := s.addMsg(&message{role: roleAgent, text: "prefix", needBreak: true})
	sigs := streamExt(s).ensureMsgSigs(m)
	var snapshot string
	for i := range count {
		s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: chunk})
		if i == 10 {
			snapshot = sigs.text.Peek()
		}
	}
	if m.text != "prefix\n\n"+want || snapshot != "prefix\n\n"+strings.Repeat(chunk, 11) ||
		sigs.text.Peek() != m.text || think.text != "plan more" || turn.last(evText).text != want {
		t.Fatal("streamed text, earlier snapshot or trace differs")
	}
	// Repeated concatenation used to allocate one whole string per token.
	allocs := testing.AllocsPerRun(3, func() {
		var msg message
		var trace traceEvent
		for range count {
			msg.appendTextDelta(chunk)
			trace.deltas.append(&trace.text, chunk)
		}
		if msg.text != want || trace.text != want {
			t.Fatal("lost delta")
		}
	})
	if allocs > 128 {
		t.Fatalf("%.0f allocations for %d chunks", allocs, count)
	}
}

// A copied step can resume independently, with the same compact preview
// produced from the complete Unicode reasoning block.
func TestThinkingDeltasKeepPreviewAndSnapshots(t *testing.T) {
	var step stepItem
	step.appendThinking("  起点\n")
	other := step
	step.appendThinking("甲\t" + strings.Repeat("中", 1024))
	other.appendThinking("乙")
	if step.label != "起点 甲 "+strings.Repeat("中", 91)+"…" || step.doneL != step.label {
		t.Fatalf("preview %q", step.label)
	}
	if other.text != "  起点\n乙" || other.label != "起点 乙" || !strings.HasSuffix(step.text, strings.Repeat("中", 1024)) {
		t.Fatal("branching a copied step changed the published reasoning")
	}
}

func BenchmarkStreamDeltaBuffer(b *testing.B) {
	for _, count := range []int{1024, 8192, 65536} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			const chunk = "世界🌍 hello "
			b.SetBytes(int64(count * len(chunk)))
			b.ReportAllocs()
			for b.Loop() {
				var m message
				for range count {
					m.appendTextDelta(chunk)
				}
			}
		})
	}
}
