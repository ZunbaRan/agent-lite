package shell

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/card"
	"agentlite/internal/theme"
)

func splitGrips(t *testing.T, tt *ui.Tester, count int) []ui.AccessInfo {
	t.Helper()
	var grips []ui.AccessInfo
	for _, node := range tt.AccessAll() {
		if node.Role == ui.RoleSplitter {
			grips = append(grips, node)
		}
	}
	if len(grips) != count {
		t.Fatalf("expected %d native splitters, got %+v", count, grips)
	}
	return grips
}

func TestLayoutSplit(t *testing.T) {
	for _, wb := range []bool{false, true} {
		name := "Chat"
		if wb {
			name = "Workbench"
		}
		t.Run(name, func(t *testing.T) {
			s := newEnv(t).s
			s.ShowConsole("test")
			if wb {
				s.StartWorkbenchSession("Split")
			}
			s.console.subrailOpen = true
			s.console.wbRightOpen, s.console.rightDrawerOpen = wb, !wb
			s.console.wbRightTab = "skills"
			tt := ui.NewTester(s.ConsoleView, 1440, 780)
			settle(tt)
			handles := func(idx int) ui.Point {
				b := splitGrips(t, tt, 2)[idx].Bounds
				return ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2}
			}
			if _, ok := tt.AccessNamed("调整左侧栏宽度"); !ok {
				t.Fatal("missing left split label")
			}
			if _, ok := tt.AccessNamed("调整右侧面板宽度"); !ok {
				t.Fatal("missing right split label")
			}
			s.chat.running = true
			for i, width := range []*ui.Signal[float32]{s.console.leftWidth, s.console.rightWidth} {
				p := handles(i)
				start := width.Peek()
				sign := float32(1)
				if i == 1 {
					sign = -1
				}
				tt.Press(p, 0)
				rev := s.revSig().Peek()
				p.X += sign * 20
				tt.MoveTo(p)
				if width.Peek() != start+20 || s.revSig().Peek() != rev {
					t.Fatalf("drag %d at %+v: width %v rev %d -> %d", i, p, width.Peek(), rev, s.revSig().Peek())
				}
				s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "response"})
				s.invalidate()
				tt.Frame()
				rev = s.revSig().Peek()
				p.X += sign * 20
				tt.MoveTo(p)
				tt.Release(p)
				if width.Peek() != start+40 || s.revSig().Peek() != rev {
					t.Fatalf("lost capture %d: %v", i, width.Peek())
				}
				p = handles(i)
				tt.PressButton(p, 0, 2)
				tt.Release(p)
				if width.Peek() != start {
					t.Fatalf("reset %d: %v", i, width.Peek())
				}
				p = handles(i)
				tt.Press(p, 0)
				p.X += sign * 500
				tt.MoveTo(p)
				tt.Release(p)
			}
			tt.Advance(time.Second)
			prefs := s.settings.get()
			if prefs.ConsoleLeftWidth != 360 || prefs.ConsoleRightWidth < 600 || prefs.ConsoleRightWidth > consoleRightMax {
				t.Fatalf("saved widths %v/%v", prefs.ConsoleLeftWidth, prefs.ConsoleRightWidth)
			}
			tt.Resize(940, 620)
			settle(tt)
			g := splitGrips(t, tt, 2)
			if g[1].Now < 360 || g[0].Now+g[1].Now+consoleRightMin+2*consoleSplitGap+consoleInset > 940 {
				t.Fatalf("bad narrow geometry: %+v", g)
			}
			tt.Resize(800, 620)
			settle(tt)
			splitGrips(t, tt, 1)
			tt.Resize(1440, 780)
			settle(tt)
			g = splitGrips(t, tt, 2)
			if g[0].Now != 360 || g[1].Now != 1440-360-float64(prefs.ConsoleRightWidth)-2*consoleSplitGap-consoleInset {
				t.Fatalf("restore: %+v", g)
			}
			s.console.sideTaskPaneOpen = true
			s.invalidate()
			settle(tt)
			splitGrips(t, tt, 2)
			s.console.subrailOpen = false
			s.invalidate()
			settle(tt)
			splitGrips(t, tt, 1)
			s.console.rightDrawerOpen, s.console.wbRightOpen, s.console.sideTaskPaneOpen = false, false, false
			s.invalidate()
			settle(tt)
			splitGrips(t, tt, 0)
			if len(tt.Untracked())+len(tt.StaticEffects()) != 0 {
				t.Fatal(tt.Untracked(), tt.StaticEffects())
			}
		})
	}
}

func partBounds(t *testing.T, tt *ui.Tester, name string) ui.Rect {
	t.Helper()
	b, ok := tt.Find(name)
	if !ok {
		t.Fatalf("missing %q", name)
	}
	return b
}

func TestComplexStream(t *testing.T) {
	for _, wb := range []bool{false, true} {
		for _, width := range []float32{940, 1440} {
			t.Run(fmt.Sprintf("Workbench=%v/%.0f", wb, width), func(t *testing.T) {
				s, _, pngData := mediaEnv(t)
				s.ShowConsole("test")
				if wb {
					s.StartWorkbenchSession("Mixed media")
				}
				s.console.wbRightOpen, s.console.rightDrawerOpen, s.console.subrailOpen = wb, !wb, true
				s.console.wbRightTab = "skills"
				s.dispatchUserMessage("inspect original", "test", false)
				first := s.chat.msgs[len(s.chat.msgs)-1]
				mediaWait(t, s, func() bool { return !first.awaitingPrompt })
				s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: "## Analysis\n\n"})
				reply := s.lastAgentMsg()
				if reply == nil {
					t.Fatal("no active reply")
				}
				tt := ui.NewTester(s.ConsoleView, width, 620)
				settle(tt)
				s.dispatchUserMessage("queued follow-up", "test", false)
				queued := s.chat.msgs[len(s.chat.msgs)-1]
				mediaWait(t, s, func() bool { return !queued.awaitingPrompt })
				settle(tt)
				rev := s.revSig().Peek()
				md := "| A | B | C | D | E | F | G | H |\n|---|---|---|---|---|---|---|---|\n| 1 | 2 | 3 | 4 | 5 | 6 | 7 | 8 |\n\n" + strings.Repeat("`", 3) + "go\n" + strings.Repeat("// "+strings.Repeat("x", 160)+"\n", 100) + strings.Repeat("`", 3)
				s.applyEvent(agent.Event{Kind: agent.TextDelta, Text: md})
				for i, dim := range [][2]int{{40, 160}, {160, 90}, {300, 30}, {80, 80}, {50, 75}} {
					var buf bytes.Buffer
					if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, dim[0], dim[1]))); err != nil {
						t.Fatal(err)
					}
					hash, err := s.artifactSvc.Blobs.Put(buf.Bytes())
					if err != nil {
						t.Fatal(err)
					}
					name := fmt.Sprintf("photo-%d.png", i)
					s.HandleDelivery(artifact.DeliveryRecord{ID: name, Kind: "image", Name: name, AssetID: hash, Width: dim[0], Height: dim[1], SessionID: s.activeSessID()})
				}
				for _, ext := range []string{"docx", "xlsx", "pptx", "pdf", "csv"} {
					name := "long-report-of-operations-and-progress." + ext
					s.HandleDelivery(artifact.DeliveryRecord{ID: name, Kind: "file", Name: name, SessionID: s.activeSessID()})
				}
				s.runQueued()
				if s.lastAgentMsg() != reply || !strings.HasSuffix(reply.text, md) || len(reply.parts) != 10 || len(queued.parts) != 0 || s.revSig().Peek() != rev {
					t.Fatalf("queued prompt stole reply or caused rebuild: parts %d/%d, rev %d -> %d", len(reply.parts), len(queued.parts), rev, s.revSig().Peek())
				}
				s.applyEvent(agent.Event{Kind: agent.ToolStart, Tool: "show_card", ToolID: "step-a"})
				s.applyEvent(agent.Event{Kind: agent.ToolEnd, Tool: "show_card", ToolID: "step-a"})
				s.addMsg(&message{role: roleCard, done: true, card: &card.Card{Title: "Stream KPIs", Blocks: []card.Block{
					{Type: "kpi_grid", KPIs: []card.KPI{{Label: "Alpha", Value: "190.5"}, {Label: "Beta", Value: "100%"}, {Label: "Gamma", Value: "99.7%"}, {Label: "Delta", Value: "120ms"}}},
					{Type: "compare", Compare: &card.CompareSpec{Headers: []string{"Metric", "Before", "After", "Change"}, Rows: [][]string{{"Latency", "0.4", "0.3", "-25%"}}}},
				}}})
				s.applyEvent(agent.Event{Kind: agent.Error, Text: "Transient request failure"})
				s.applyEvent(agent.Event{Kind: agent.TurnDone})
				for i := range 5 {
					s.chat.pendingImages = append(s.chat.pendingImages, agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(pngData), Label: fmt.Sprintf("draft-%d.png", i), MimeType: "image/png"})
					s.chat.pendingFiles = append(s.chat.pendingFiles, fmt.Sprintf("pending-reference-document-%d.pdf", i))
				}
				s.syncPendingAttachmentsToDraft()
				s.invalidate()
				settle(tt)
				g := splitGrips(t, tt, 2)
				a, b, c, d := partBounds(t, tt, "photo-0.png"), partBounds(t, tt, "photo-1.png"), partBounds(t, tt, "photo-2.png"), partBounds(t, tt, "photo-3.png")
				if a.W <= 0 || a.H <= 0 || b.X <= a.X || a.Y != b.Y || c.Y <= a.Y || c.X != a.X || d.X != b.X || d.Y != c.Y || b.X+b.W > g[1].Bounds.X+1 || !tt.HasText("+1") {
					t.Fatalf("gallery %+v %+v %+v %+v, right grip %+v", a, b, c, d, g[1].Bounds)
				}
				if _, ok := tt.Find("photo-4.png"); ok {
					t.Fatal("fifth tile escaped gallery")
				}
				file := partBounds(t, tt, "long-report-of-operations-and-progress.csv")
				if file.Y <= d.Y || file.X+file.W > g[1].Bounds.X+1 {
					t.Fatalf("file out of bounds: %+v", file)
				}
				k1, k3 := partBounds(t, tt, "Alpha"), partBounds(t, tt, "Gamma")
				if (k1.Y == k3.Y) != (width > 1000) || k1.W < 60 {
					t.Fatalf("unresponsive KPI grid: %+v %+v", k1, k3)
				}
				if q := partBounds(t, tt, "queued follow-up"); q.Y <= k3.Y {
					t.Fatalf("card under wrong user: %+v", q)
				}
				if wb {
					for _, v := range tt.Texts() {
						if strings.HasPrefix(v, "执行用时") && partBounds(t, tt, v).Y >= k1.Y {
							t.Fatal("worklog appeared after card")
						}
					}
				}
				tray := partBounds(t, tt, "待发送附件")
				if tray.H > 96 || tray.H <= 0 || tray.X+tray.W > g[1].Bounds.X+1 {
					t.Fatalf("unbounded attachment tray %+v", tray)
				}
				partBounds(t, tt, "移除图片 draft-0.png")
				tt.Wheel(tray.Center(), 0, 800, true, 0)
				settle(tt)
				lastFile := partBounds(t, tt, "移除文件 pending-reference-document-4.pdf")
				if !tray.Contains(lastFile.Center()) {
					t.Fatalf("could not scroll to last removal button %+v in %+v", lastFile, tray)
				}
				if width == 940 {
					before := partBounds(t, tt, "Latency")
					if before.Y < g[1].Bounds.Y || before.Y > tray.Y {
						t.Fatalf("comparison table not visible: %+v", before)
					}
					tt.Wheel(before.Center(), 500, 0, true, 0)
					settle(tt)
					if after := partBounds(t, tt, "Change"); after.X+after.W > g[1].Bounds.X+1 {
						t.Fatalf("could not scroll comparison table: %+v", after)
					}
				}
				if !tt.HasText("Transient request failure") {
					t.Fatal("notice dropped")
				}
				if len(tt.Untracked())+len(tt.StaticEffects()) != 0 {
					t.Fatal(tt.Untracked(), tt.StaticEffects())
				}
				if err := tt.Click("重试"); err != nil {
					t.Fatalf("retry: %v at %+v", err, partBounds(t, tt, "重试"))
				}
				retried := s.chat.msgs[len(s.chat.msgs)-1]
				if retried.role != roleUser || retried.text != "inspect original" {
					t.Fatalf("retry targeted %q", retried.text)
				}
				mediaWait(t, s, func() bool { return !retried.awaitingPrompt })
			})
		}
	}
}

func TestComplexStreamGallery(t *testing.T) {
	s, _, raw := mediaEnv(t)
	hash, err := s.artifactSvc.Blobs.Put(raw)
	if err != nil {
		t.Fatal(err)
	}
	s.ShowConsole("test")
	m := &message{id: 1}
	for i := range 12 {
		m.parts = append(m.parts, agent.MessagePart{Kind: "image", Name: fmt.Sprintf("tile-%d", i), AssetID: hash, Width: 240, Height: 160})
	}
	m.parts = append(m.parts, agent.MessagePart{Kind: "file", Name: "middle.pdf", DeliveryID: "middle"}, agent.MessagePart{Kind: "image", Name: "last", AssetID: hash, Width: 240, Height: 160})
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		s.mountLightbox()
		ui.Column().Style(style.Width(320), style.Gap(8)).Children(func() { s.renderMessageParts(m) })
	}, 720, 700)
	mediaWait(t, s, func() bool { tt.Frame(); return s.thumbs.lookup(thumbKey{hash, artifact.ThumbMessage}) != nil })
	settle(tt)
	if len(s.thumbs.requests) != 1 {
		t.Fatal("duplicate thumbnail work")
	}
	if !(partBounds(t, tt, "tile-3").Y < partBounds(t, tt, "middle.pdf").Y && partBounds(t, tt, "middle.pdf").Y < partBounds(t, tt, "last").Y) {
		t.Fatal("gallery reordered file")
	}
	if err := tt.Click("+8"); err != nil {
		t.Fatal(err)
	}
	l := s.lightbox.Peek()
	if l == nil || l.index != 3 || len(l.group) != 12 {
		t.Fatal("gallery truncated or mixed across a file")
	}
	for range 8 {
		tt.Key(0, ui.KeyRight)
	}
	if l.index != 11 {
		t.Fatal("hidden tiles inaccessible")
	}
	mediaWait(t, s, func() bool { return l.bitmap.Peek() != nil })
	settle(tt)
	b := l.canvas.Bounds()
	tt.Drag(ui.Point{X: b.X + b.W/2, Y: b.Y + b.H/2}, ui.Point{X: 5000, Y: -5000})
	if r := l.imageRect(b); r.X >= b.X+b.W || r.Y+r.H <= b.Y {
		t.Fatalf("panned off canvas: %+v / %+v", r, b)
	}
	tt.Key(0, ui.KeyEscape)
}

func TestComplexStreamThumbnailRetry(t *testing.T) {
	s, _, raw := mediaEnv(t)
	key := artifact.Hash(raw)
	m := &message{parts: []agent.MessagePart{{Kind: "image", Name: "retry.png", AssetID: key}}}
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		s.renderMessageParts(m)
	}, 400, 400)
	mediaWait(t, s, func() bool { tt.Frame(); return tt.HasText("图片加载失败") })
	if _, err := s.artifactSvc.Blobs.Put(raw); err != nil {
		t.Fatal(err)
	}
	m.partsChanged()
	settle(tt)
	if !tt.HasText("图片加载失败") {
		t.Fatal("rebuilding the message lost its failure state before retry")
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	mediaWait(t, s, func() bool {
		tt.Frame()
		return s.thumbs.lookup(thumbKey{key, artifact.ThumbMessage}) != nil && !tt.HasText("图片加载失败")
	})
	s.thumbs.close()
	m.parts[0].AssetID = "rejected"
	m.partsChanged()
	settle(tt)
	if !tt.HasText("图片加载失败") {
		t.Fatal("rejected thumbnail left in loading state")
	}
	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
}

func TestLayoutSplitDocumentPreview(t *testing.T) {
	s, _, raw := mediaEnv(t)
	s.ShowConsole("test")
	root := s.ActiveWorkDirForSession(s.activeSessID())
	if err := os.MkdirAll(filepath.Join(root, "docs"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []struct {
		path string
		data []byte
	}{
		{"img.png", []byte("not an image")},
		{"docs/img.png", raw},
		{"docs/report.md", []byte("Before ![relative](./img.png) After")},
	} {
		if err := os.WriteFile(filepath.Join(root, file.path), file.data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.artifacts().Open(OpenArtifactIntent{SessionID: s.activeSessID(), Path: filepath.Join(root, "docs/report.md"), Mode: "preview"}); err != nil {
		t.Fatal(err)
	}
	tt := ui.NewTester(s.ConsoleView, 940, 620)
	mediaWait(t, s, func() bool {
		tt.Frame()
		return s.thumbs.lookup(thumbKey{artifact.Hash(raw), artifact.ThumbMessage}) != nil
	})
	settle(tt)
	g := splitGrips(t, tt, 2)
	if partBounds(t, tt, "relative").X < g[1].Bounds.X || partBounds(t, tt, "Before").Y >= partBounds(t, tt, "relative").Y || partBounds(t, tt, "After").Y <= partBounds(t, tt, "relative").Y {
		t.Fatal("document image misplaced")
	}
	if _, err := s.wbMarkdownOpts().LoadImage("./img.png"); err == nil {
		t.Fatal("preview path leaked into chat")
	}
	scope := s.markdownScope()
	scope.source = "docs/report.md"
	if _, err := scope.resolve("%2e%2e/docs/img.png"); err == nil {
		t.Fatal("allowed traversal")
	}
}

func TestLayoutSplitFollowComposer(t *testing.T) {
	for _, wb := range []bool{false, true} {
		s := newEnv(t).s
		s.ShowConsole("test")
		if wb {
			s.StartWorkbenchSession("Follow composer")
		}
		s.console.wbRightOpen, s.console.rightDrawerOpen = wb, !wb
		for i := range 18 {
			s.addMsg(&message{role: roleUser, done: true, text: fmt.Sprintf("Follow the latest response %d", i)})
		}
		tt := ui.NewTester(s.ConsoleView, 940, 620)
		settle(tt)
		scroll := streamExt(s).imScrollState
		if wb {
			scroll = wbExt(s).scrollState
		}
		old := scroll.MaxY()
		input := s.strSig("console:input", &s.console.inputDraft)
		input.Set("one\ntwo\nthree\nfour")
		settle(tt)
		if scroll.MaxY() <= old+10 || scroll.MaxY()-scroll.Y() > 1 {
			t.Fatalf("wb=%v after expansion: old=%.1f y=%.1f max=%.1f", wb, old, scroll.Y(), scroll.MaxY())
		}
		scroll.ScrollTo(0, 40)
		settle(tt)
		input.Set("short")
		settle(tt)
		input.Set("one\ntwo\nthree")
		settle(tt)
		if scroll.Y() > 50 {
			t.Fatalf("resizing composer stole reading position wb=%v y=%.1f", wb, scroll.Y())
		}
	}
}

func TestLayoutSplitPopovers(t *testing.T) {
	s := newEnv(t).s
	s.ShowConsole("test")
	s.console.subrailOpen, s.console.rightDrawerOpen = true, true
	tt := ui.NewTester(s.ConsoleView, 940, 620)
	settle(tt)
	check := func(name string) {
		t.Helper()
		s.invalidate()
		settle(tt)
		g := splitGrips(t, tt, 2)
		box := partBounds(t, tt, name)
		if box.W < 250 || box.H < 60 || box.X < float32(g[0].Now) || box.X+box.W > g[1].Bounds.X+1 || box.Y < g[1].Bounds.Y-1 || box.Y+box.H > 620 {
			t.Fatalf("%q overflow: %+v between %v and %v", name, box, g[0].Bounds, g[1].Bounds)
		}
	}
	iaExt(s).modelPopOpen, iaExt(s).modelPopAnchor = true, "chat"
	check("模型选择")
	iaExt(s).modelPopOpen = false
	s.StartWorkbenchSession("Popovers")
	s.console.wbRightOpen, s.console.subrailOpen = true, true
	s.console.wbRightTab = "files"
	ext := wbExt(s)
	for _, item := range []struct {
		flag  *bool
		label string
	}{
		{&ext.modelPopOpen, "模型与思考深度"},
		{&ext.ctxPickerOpen, "选择上下文"},
		{&ext.slashPopOpen, "选择斜杠命令"},
		{&ext.rewindModalOpen, "回退确认"},
		{&ext.scriptModalOpen, "脚本设置"},
	} {
		*item.flag = true
		check(item.label)
		*item.flag = false
	}
}
