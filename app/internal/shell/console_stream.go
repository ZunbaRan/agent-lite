package shell

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentlite/internal/theme"
)

// ==================== ALMA-INSPIRED SMOOTH STREAMING & MOTION ENGINE ====================
//
// Solves choppy 85ms block-dump streaming and stiff static status indicators:
//   1. Adaptive ~45fps rune pacer (22ms tick): smooths bursty SSE token clumps
//      into continuous typewriter flow while auto-accelerating on backlog so
//      long outputs never lag behind. Runs ONLY while live streaming (0 idle frames).
//   2. Soft feathered leading edge: trailing streamed characters gently fade
//      from solid -> translucent with a calm breathing Slate dot, matching Alma's
//      fluid reveal aesthetic.
//   3. Subtle composer top-edge luminous sheen while running + elapsed timer
//      ("思考中 2s" / "正在查看本地文件 4s") with friendly non-technical copy.
//   4. Instant non-blocking stopActiveTurn() that unblocks pending confirm gates
//      in 0ms and runs backend.Abort() off the main thread (eliminating UI freezes).

const (
	streamPacerInterval = 22 * time.Millisecond // ~45fps smooth adaptive reveal
)

type streamAnimState struct {
	shownRunes     map[int]int // message ID -> currently revealed rune count
	pacerOn        bool
	turnStart      time.Time
	sig            *ui.Signal[int] // fine-grained signal for streaming bubble, busy strip & sheen (avoids full-window rebuilds!)
	imScrollState  *ui.ScrollState // persisted ScrollState so ScrollView NEVER snaps back to y=0 on rebuild
	imScrollSessID string
	lastInnerH     float32
	lastMsgCount   int
}

var (
	streamAnimMu sync.Mutex
	streamAnims  = map[*Shell]*streamAnimState{}
)

func streamExt(s *Shell) *streamAnimState {
	streamAnimMu.Lock()
	st, ok := streamAnims[s]
	streamAnimMu.Unlock()
	if ok {
		return st
	}
	streamAnimMu.Lock()
	defer streamAnimMu.Unlock()
	if st, ok = streamAnims[s]; ok {
		return st
	}
	st = &streamAnimState{
		shownRunes:    map[int]int{},
		sig:           ui.NewSignal(0),
		imScrollState: ui.NewScrollState(),
	}
	streamAnims[s] = st
	return st
}

// notifyStreamTextDelta is called on the main thread when new streaming text
// arrives on msg. On live desktop windows it starts the smooth 22ms adaptive
// reveal pacer; in headless tests (s.panel == nil) text shows immediately.
func (s *Shell) notifyStreamTextDelta(m *message) {
	if m == nil {
		return
	}
	st := streamExt(s)
	if s.panel == nil {
		st.shownRunes[m.id] = len([]rune(m.text))
		return
	}
	if _, exists := st.shownRunes[m.id]; !exists {
		st.shownRunes[m.id] = 0
	}
	s.ensureStreamPacer()
}

func (s *Shell) ensureStreamPacer() {
	if s.panel == nil {
		return
	}
	st := streamExt(s)
	if st.pacerOn {
		return
	}
	st.pacerOn = true
	go func() {
		ticker := time.NewTicker(streamPacerInterval)
		defer ticker.Stop()
		for range ticker.C {
			if s.quitting {
				return
			}
			keepGoing := make(chan bool, 1)
			s.onMain(func() {
				keepGoing <- s.stepStreamPacer()
			})
			if !<-keepGoing {
				return
			}
		}
	}()
}

// stepStreamPacer advances revealed runes on active streaming messages and
// keeps the live elapsed timer & composer sheen animating cleanly while busy.
// Returns false as soon as the UI is completely idle (zero background frames).
func (s *Shell) stepStreamPacer() bool {
	st := streamExt(s)
	advanced := false
	stillCatchingUp := false

	for _, m := range s.chat.msgs {
		if m.role != roleAgent || m.text == "" {
			continue
		}
		total := len([]rune(m.text))
		shown, tracked := st.shownRunes[m.id]
		if !tracked {
			if m.done {
				continue
			}
			shown = 0
		}
		if shown < total {
			backlog := total - shown
			step := 1
			switch {
			case m.done && backlog > 20:
				step = max(4, backlog/4)
			case backlog > 80:
				step = max(8, backlog/5)
			case backlog > 32:
				step = max(4, backlog/7)
			case backlog > 12:
				step = 2
			default:
				step = 1
			}
			shown = min(total, shown+step)
			st.shownRunes[m.id] = shown
			advanced = true
			if shown < total {
				stillCatchingUp = true
			}
		}
		if m.done && shown >= total {
			delete(st.shownRunes, m.id)
		}
	}

	if advanced || s.chat.running {
		// Bump ONLY the fine-grained streaming signal — NEVER full-window s.invalidate()!
		// This keeps ScrollView, sidebar, topbar, composer, and prior bubbles 100% rock-steady.
		st.sig.Set(st.sig.Peek() + 1)
	}
	if stillCatchingUp || s.chat.running {
		return true
	}
	st.pacerOn = false
	// One final clean handoff so settled message switches from streaming view to final markdown.
	st.sig.Set(st.sig.Peek() + 1)
	return false
}

// flushStreamPacer finishes any remaining buffered text immediately (e.g. on Stop).
func (s *Shell) flushStreamPacer() {
	st := streamExt(s)
	for _, m := range s.chat.msgs {
		if m.role == roleAgent {
			delete(st.shownRunes, m.id)
		}
	}
}

func (s *Shell) visibleStreamText(m *message) (text string, streaming bool) {
	if m == nil {
		return "", false
	}
	if s.panel == nil {
		return m.text, !m.done
	}
	st := streamExt(s)
	rs := []rune(m.text)
	total := len(rs)
	shown, tracked := st.shownRunes[m.id]
	if !tracked {
		if !m.done {
			st.shownRunes[m.id] = total
			return m.text, true
		}
		return m.text, false
	}
	if shown >= total {
		return m.text, !m.done
	}
	return string(rs[:shown]), true
}

// consoleRenderAgentBubbleBody renders markdown cleanly for completed messages
// and applies Alma's soft feathered trailing-edge reveal + breathing cursor
// while the response is actively streaming. Only actively streaming bubbles
// subscribe to the fine-grained stream signal (zero full-window rebuilds).
func (s *Shell) consoleRenderAgentBubbleBody(m *message) {
	st := streamExt(s)
	_, streamingNow := s.visibleStreamText(m)
	if !streamingNow {
		markdown.View(m.text, s.imMarkdownOpts())
		return
	}
	ui.Dynamic(func() {
		_ = st.sig.Get()
		s.consoleRenderAgentBubbleBodyInner(m)
	})
}

func (s *Shell) consoleRenderAgentBubbleBodyInner(m *message) {
	accent := s.consoleAccent()
	vis, streaming := s.visibleStreamText(m)
	if !streaming {
		markdown.View(vis, s.imMarkdownOpts())
		return
	}

	// If inside an unclosed code fence or table/list line, render clean markdown + breathing dot
	// so code blocks and tables never jitter during streaming.
	inCodeFence := strings.Count(vis, "```")%2 == 1
	lastNL := strings.LastIndex(vis, "\n")
	settled := ""
	activeLine := vis
	if lastNL >= 0 {
		settled = vis[:lastNL]
		activeLine = vis[lastNL+1:]
	}
	plainActive := !inCodeFence &&
		!strings.HasPrefix(strings.TrimSpace(activeLine), "#") &&
		!strings.HasPrefix(strings.TrimSpace(activeLine), "|") &&
		!strings.Contains(activeLine, "**") &&
		!strings.Contains(activeLine, "`") &&
		!strings.Contains(activeLine, "](")

	if !plainActive || strings.TrimSpace(activeLine) == "" {
		markdown.View(vis, s.imMarkdownOpts())
		s.consoleStreamingDot(accent.Primary)
		return
	}

	if strings.TrimSpace(settled) != "" {
		markdown.View(settled, s.imMarkdownOpts())
	}

	// Alma-style soft feathered leading edge on the active streaming line:
	// solid prefix + last up to 6 runes gently fading 0.78 -> 0.48 -> 0.24 + breathing dot.
	rs := []rune(activeLine)
	n := len(rs)
	tailN := min(6, n)
	solidStr := string(rs[:n-tailN])
	tail := rs[n-tailN:]

	seg1End := max(0, len(tail)-4)
	seg2End := max(seg1End, len(tail)-2)
	s1 := string(tail[:seg1End])
	s2 := string(tail[seg1End:seg2End])
	s3 := string(tail[seg2End:])

	ui.Row().Key(fmt.Sprintf("c-stream-line-%d", m.id)).Style(style.Wrap(true), style.Align(style.Center), style.Gap(0)).Children(func() {
		if solidStr != "" {
			ui.Text(solidStr).Style(style.FontSize(13.5), style.LineHeight(1.65), style.TextColor(theme.Ink))
		}
		if s1 != "" {
			ui.Text(s1).Style(style.FontSize(13.5), style.LineHeight(1.65), style.TextColor(theme.Ink.Alpha(0.78)))
		}
		if s2 != "" {
			ui.Text(s2).Style(style.FontSize(13.5), style.LineHeight(1.65), style.TextColor(theme.Ink.Alpha(0.48)))
		}
		if s3 != "" {
			ui.Text(s3).Style(style.FontSize(13.5), style.LineHeight(1.65), style.TextColor(theme.Ink.Alpha(0.26)))
		}
		s.consoleStreamingDot(accent.Primary)
	})
}

func (s *Shell) consoleStreamingDot(col style.Color) {
	phase := 0.85
	if s.panel != nil {
		t := float64(time.Now().UnixMilli()%1200) / 1200.0
		phase = 0.35 + 0.65*(0.5+0.5*math.Sin(t*2*math.Pi))
	}
	ui.Box().Style(
		style.Width(6), style.Height(6), style.Radius(3), style.Margin(0, 0, 0, 5),
		style.Background(col.Alpha(float32(phase))), style.NoShrink(true),
	)
}

// friendlyBusyLabel turns technical tool phrases into calm, human-friendly status text.
func (s *Shell) friendlyBusyLabel(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return s.tr("正在思考…", "Thinking…")
	}
	low := strings.ToLower(t)
	switch {
	case strings.Contains(low, "本机命令") || strings.Contains(low, "bash") || strings.Contains(low, "shell"):
		return s.tr("正在查看本地工作区…", "Inspecting local workspace…")
	case strings.Contains(low, "read") || strings.Contains(low, "读取"):
		return s.tr("正在查阅资料…", "Reading context…")
	case strings.Contains(low, "search") || strings.Contains(low, "检索"):
		return s.tr("正在检索相关信息…", "Searching context…")
	default:
		return t
	}
}

// consoleChatBusyRow renders Alma's calm live activity strip with elapsed seconds,
// subscribing ONLY to the fine-grained stream signal (zero full-window rebuilds).
func (s *Shell) consoleChatBusyRow() {
	st := streamExt(s)
	if st.turnStart.IsZero() {
		st.turnStart = time.Now()
	}
	ui.Dynamic(func() {
		_ = st.sig.Get()
		if !s.chat.running {
			return
		}
		elapsed := int(time.Since(st.turnStart).Seconds())
		lbl := s.friendlyBusyLabel(s.chat.tool)
		if elapsed >= 1 {
			lbl = fmt.Sprintf("%s  %ds", lbl, elapsed)
		}
		ui.Row().Key("c-chat-busy").Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 2)).Children(func() {
			theme.Mark(4.5, true, ui.Current().Now())
			ui.Text(lbl).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink3))
		})
	})
}

// consoleComposerSheen renders a subtle luminous gliding sheen along the top
// edge of the composer box while a turn is active (inspired by Alma), driven
// purely by the fine-grained stream signal so the rest of the window never redraws.
func (s *Shell) consoleComposerSheen() {
	if !s.chat.running {
		return
	}
	st := streamExt(s)
	accent := s.consoleAccent()
	ui.Box().Key("c-comp-sheen-track").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(24), style.Right(24), style.Height(2),
		style.Overflow(style.Clip),
	).PassThrough(true).Children(func() {
		ui.Dynamic(func() {
			_ = st.sig.Get()
			if !s.chat.running {
				return
			}
			leftPx := float32(140)
			if s.panel != nil {
				t := float64(time.Now().UnixMilli()%1800) / 1800.0
				eased := 0.5 - 0.5*math.Cos(t*2*math.Pi)
				leftPx = float32(28 + eased*440)
			}
			ui.Box().Key("c-comp-sheen-bar").Style(
				style.Position(style.Absolute), style.Top(0), style.Left(leftPx),
				style.Width(140), style.Height(2), style.Radius(999),
				style.Background(accent.Primary.Alpha(0.55)),
			)
		})
	})
}

// stopActiveTurn unblocks any pending confirmation gates immediately (0ms),
// stops active streaming cleanly, clears running state, and aborts the backend
// asynchronously so clicking the red Stop button NEVER freezes the macOS UI.
func (s *Shell) stopActiveTurn() {
	for _, m := range s.chat.msgs {
		if m.confirm != nil && m.confirm.state == confirmPending {
			s.answerConfirm(m.confirm, false)
		}
		if m.role == roleAgent && !m.done {
			m.done = true
		}
	}
	s.console.reviewConfirmID = 0
	s.chat.running = false
	s.chat.tool = ""
	streamExt(s).turnStart = time.Time{}
	s.flushStreamPacer()
	if b := s.backendForSession(s.sess.activeID); b != nil {
		go func(be interface{ Abort() error }) {
			_ = be.Abort()
		}(b)
	}
	s.consoleToast(s.tr("已停止当前执行", "Stopped current turn"))
	s.invalidate()
}
