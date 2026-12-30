package shell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/capability"
	"agentlite/internal/card"
	"agentlite/internal/mcpserver"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func mediaEnv(t *testing.T) (*Shell, *compactMockBackend, []byte) {
	t.Helper()
	s := newEnv(t).s
	svc, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetArtifactService(svc)
	t.Cleanup(func() { s.CloseArtifactJobs(); svc.Close() })
	b := newCompactMockBackend()
	s.backend = b
	img := image.NewRGBA(image.Rect(0, 0, 240, 160))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.RGBA{40, 86, 146, 255}), image.Point{}, draw.Src)
	var buf bytes.Buffer
	if err = png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return s, b, buf.Bytes()
}

func mediaWait(t *testing.T, s *Shell, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ready() {
		s.runQueued()
		runtime.Gosched()
		if time.Now().After(deadline) {
			t.Fatal("media operation timed out")
		}
	}
}

func TestDeliveryConcurrentSessions(t *testing.T) {
	s, _, _ := mediaEnv(t)
	s.sess.activeID = "front"
	m := s.addMsg(&message{role: roleAgent, text: "streaming"})
	text := streamExt(s).ensureMsgSigs(m)
	rev := s.revSig().Peek()
	sig := m.partsSignal()
	var wg sync.WaitGroup
	for _, id := range []string{"front", "back", "third"} {
		for i := range 16 {
			wg.Go(func() {
				d := artifact.DeliveryRecord{SessionID: id, Kind: "file", ID: fmt.Sprintf("%s-%d", id, i), Name: id}
				s.HandleDelivery(d)
				s.HandleDelivery(d)
			})
		}
	}
	wg.Wait()
	s.runQueued()
	if s.activeSessID() != "front" || s.revSig().Peek() != rev || sig.Peek() != 16 || streamExt(s).ensureMsgSigs(m) != text {
		t.Fatal("delivery stole focus, invalidated stream or failed to update parts")
	}
	for id, msgs := range map[string][]*message{"front": s.chat.msgs, "back": s.sess.cache["back"].msgs, "third": s.sess.cache["third"].msgs} {
		if len(msgs) != 1 || len(msgs[0].parts) != 16 {
			t.Fatalf("wrong count in %s: %+v", id, msgs)
		}
		for _, p := range msgs[0].parts {
			if p.Name != id {
				t.Fatal("cross-session attachment")
			}
		}
	}
}

func TestArtifactMediaUserAndHistory(t *testing.T) {
	s, b, raw := mediaEnv(t)
	file := filepath.Join(t.TempDir(), "result.csv")
	if err := os.WriteFile(file, []byte("a,b"), 0600); err != nil {
		t.Fatal(err)
	}
	s.chat.pendingFiles = []string{file}
	s.dispatchUserMessageWithImages("inspect", "test", false, []agent.ImageAttachment{{Data: base64.StdEncoding.EncodeToString(raw), Label: "sample.png", MimeType: "image/png"}})
	m := s.chat.msgs[0]
	if len(m.parts) != 2 {
		t.Fatal("optimistic bubble has no attachments")
	}
	mediaWait(t, s, func() bool { return !m.awaitingPrompt })
	b.mu.Lock()
	b.msgs = []agent.SessionMessage{{Role: "user", EntryID: "u", Text: m.text}}
	b.mu.Unlock()
	s.applyEvent(agent.Event{Kind: agent.TurnDone})
	mediaWait(t, s, func() bool { return len(m.parts) == 2 && m.parts[1].DeliveryID != "" && m.entryID == "u" })
	if m.parts[0].Width != 240 || m.parts[0].Height != 160 || m.parts[0].AssetID != artifact.Hash(raw) || m.parts[1].Size != 3 {
		t.Fatalf("bad metadata %+v", m.parts)
	}
	mediaWait(t, s, func() bool {
		list, _ := s.artifactSvc.ListDeliveries(s.activeSessID())
		return len(list) == 2 && list[0].EntryID == "u" && list[1].EntryID == "u"
	})
	s.chat.msgs = nil
	s.hydrateRestoredMessages([]agent.SessionMessage{{Role: "user", EntryID: "u", Text: "inspect", Parts: []agent.MessagePart{{Kind: "image", Width: 240, Height: 160}}}, {Role: "assistant", EntryID: "a", Parts: []agent.MessagePart{{Kind: "file", Name: "test.txt", DeliveryID: "unique"}}}, {Role: "user", EntryID: "u2", Text: "next"}})
	if len(s.chat.msgs) != 3 || len(s.chat.msgs[0].parts) != 2 || s.chat.msgs[0].parts[0].AssetID != artifact.Hash(raw) || s.chat.msgs[1].parts[0].DeliveryID != "unique" || len(s.chat.msgs[2].parts) != 0 {
		t.Fatal("restored wrong turn or duplicated placeholder")
	}
}

func TestArtifactMediaMarkdownBoundaries(t *testing.T) {
	s, _, raw := mediaEnv(t)
	root := s.ActiveWorkDirForSession(s.activeSessID())
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "photo.png")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	a, err := s.artifactSvc.Create(artifact.CreateInput{SessionID: s.activeSessID(), Content: raw})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := s.artifactSvc.Create(artifact.CreateInput{SessionID: "other", Content: raw})
	if err != nil {
		t.Fatal(err)
	}
	load := s.imStreamMarkdownOpts().LoadImage
	for _, src := range []string{path, "photo.png", "artifact://" + a.ID, "artifact://" + a.ID + "/" + a.HeadRevisionID} {
		img, err := load(src)
		if err != nil || img == nil {
			t.Fatalf("valid image %s: %v", src, err)
		}
	}
	outside := filepath.Join(t.TempDir(), "secret.png")
	if err := os.WriteFile(outside, raw, 0600); err != nil {
		t.Fatal(err)
	}
	bad := []string{"nested/../photo.png", "%2e%2e/photo.png", "file://" + path, "https://example.com/photo.png", outside, "artifact://" + foreign.ID, "artifact://" + artifact.Hash(raw)}
	if os.Symlink(outside, filepath.Join(root, "escape.png")) == nil {
		bad = append(bad, "escape.png")
	}
	for _, src := range bad {
		if img, err := load(src); err == nil || img != nil {
			t.Fatalf("allowed %s", src)
		}
	}
	s.sess.activeID = "other"
	if _, err := s.imStreamMarkdownOpts().LoadImage("artifact://" + a.ID); err == nil {
		t.Fatal("cached Markdown crossed sessions")
	}
}

func TestLightboxNativeControlsAndSend(t *testing.T) {
	s, b, raw := mediaEnv(t)
	hash, err := s.artifactSvc.Blobs.Put(raw)
	if err != nil {
		t.Fatal(err)
	}
	p := agent.MessagePart{Kind: "image", Name: "source.png", MIME: "image/png", AssetID: hash, Width: 240, Height: 160}
	s.chat.pendingFiles = []string{"unrelated.txt"}
	s.chat.pendingImages = []agent.ImageAttachment{{Label: "draft"}}
	s.setChatInput("keep this")
	s.addMsg(&message{role: roleAgent, done: true, parts: []agent.MessagePart{p, p}})
	s.ShowConsole("test")
	tt := ui.NewTester(s.ConsoleView, 1180, 780)
	settle(tt)
	if err := tt.Click("source.png"); err != nil {
		t.Fatalf("image grid: %v (%q)", err, tt.Texts())
	}
	if s.lightbox.Peek() == nil {
		t.Fatal("image click did not open Lightbox")
	}
	l := s.lightbox.Peek()
	mediaWait(t, s, func() bool { return l.bitmap.Peek() != nil })
	settle(tt)
	if err = tt.Click("100%"); err != nil {
		t.Fatalf("controls %v, %q", err, tt.Texts())
	}
	if l.scale != 1 {
		t.Fatal("actual size")
	}
	if err = tt.Click("+"); err != nil || l.scale <= 1 {
		t.Fatal("zoom", err)
	}
	tt.Key(0, ui.KeyRight)
	if l.index != 1 || l.scale != 0 {
		t.Fatal("next image did not reset to fit")
	}
	mediaWait(t, s, func() bool { return l.bitmap.Peek() != nil })
	settle(tt)
	r := l.canvas.Bounds()
	if r.W < 100 || r.H < 100 {
		t.Fatalf("no canvas %+v", r)
	}
	from := ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}
	to := ui.Point{X: from.X + 32, Y: from.Y + 25}
	tt.Drag(from, to)
	if l.dx == 0 || l.dy == 0 {
		t.Error("pan failed")
	}
	tt.Key(0, ui.KeyEscape)
	if l.bitmap.Peek() != nil || s.lightbox.Peek() != nil {
		t.Fatal("close retained original")
	}
	s.openLightbox([]agent.MessagePart{p}, 0)
	l = s.lightbox.Peek()
	mediaWait(t, s, func() bool { return l.bitmap.Peek() != nil })
	settle(tt)
	if err = tt.Click(s.tr("标注与编辑", "Annotate & Edit")); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	r = l.canvas.Bounds()
	from = ui.Point{X: r.X + r.W*.4, Y: r.Y + r.H*.4}
	to = ui.Point{X: r.X + r.W*.6, Y: r.Y + r.H*.6}
	tt.Drag(from, to)
	settle(tt)
	if path := os.Getenv("AL_SNAP"); path != "" {
		f, err := os.Create(filepath.Join(path, "media-annotate.png"))
		if err != nil {
			t.Fatal(err)
		}
		if err = png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
		f.Close()
	}
	if len(l.draft().marks) != 1 {
		t.Fatalf("drawing failed %+v", l.draft())
	}
	if err := tt.Click(s.tr("此处如何修改？", "Describe the change")); err != nil {
		t.Fatal(err)
	}
	tt.Type("lighten")
	if err := tt.Click(s.tr("总体说明", "Overall instructions")); err != nil {
		t.Fatal(err)
	}
	tt.Type("revise")
	if len(b.getPrompts()) != 0 {
		t.Fatal("annotation entered context before send")
	}
	if err = tt.Click(s.tr("发送给 AI 修改", "Send edits to AI")); err != nil {
		t.Fatal(err)
	}
	mediaWait(t, s, func() bool { return len(b.getPrompts()) > 0 })
	if s.chat.input != "keep this" || len(s.chat.pendingFiles) != 1 || len(s.chat.pendingImages) != 1 || strings.Contains(b.getPrompts()[0], "unrelated.txt") {
		t.Fatal("unrelated draft was consumed")
	}
	if !strings.Contains(b.getPrompts()[0], "[image-annotation]") || len(b.getImages()[0]) != 1 || b.getImages()[0][0].MimeType != "image/png" {
		t.Fatal("missing annotated payload")
	}
	ref, err := annotationSource(s.artifactSvc, s.activeSessID(), p, false)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := s.artifactSvc.LoadAnnotations(ref.ArtifactID, ref.RevisionID)
	if err != nil || len(saved) != 1 || saved[0].Comment != "lighten" {
		t.Fatal(saved, err)
	}
}

func TestAnnotateGeometryAndPixels(t *testing.T) {
	_, _, raw := mediaEnv(t)
	r := ui.Rect{X: 20, Y: 30, W: 100, H: 100}
	if pt := normalizedPoint(r, 5, 155); pt.X != 0 || pt.Y != 1 {
		t.Fatal(pt)
	}
	src, err := decodeOriginal(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"rect", "ellipse", "arrow", "brush"} {
		marks := []artifact.ImageAnnotation{{Kind: kind, Number: 1, Comment: "改亮", Points: []artifact.NormalizedPoint{{X: .25, Y: .25}, {X: .75, Y: .75}}}}
		flat, err := flattenAnnotations(src, marks)
		if err != nil {
			t.Fatal(err)
		}
		got, err := png.Decode(bytes.NewReader(flat))
		if err != nil {
			t.Fatal(err)
		}
		var red, white, far int
		for y := range 160 {
			for x := range 240 {
				rr, g, b, _ := got.At(x, y).RGBA()
				if x >= 50 && x <= 70 && y >= 30 && y <= 50 {
					if rr > 48000 && g < 20000 {
						red++
					}
					if rr > 60000 && g > 60000 && b > 60000 {
						white++
					}
				} else if x > 100 && rr > 48000 && g < 20000 {
					far++
				}
			}
		}
		if red < 100 || white < 4 || far < 10 || got.At(0, 0) != src.At(0, 0) {
			t.Fatalf("%s red=%d white=%d path=%d", kind, red, white, far)
		}
		prompt := annotationPrompt(agent.MessagePart{ArtifactID: "source"}, marks, "overall")
		if !json.Valid([]byte(strings.Split(prompt, "\n")[1])) || !strings.Contains(prompt, "改亮") || !strings.Contains(prompt, "overall") {
			t.Fatal(prompt)
		}
	}
}

func TestArtifactMediaHeadlessTimeline(t *testing.T) {
	s, _, raw := mediaEnv(t)
	hash, _ := s.artifactSvc.Blobs.Put(raw)
	m := s.addMsg(&message{role: roleAgent, text: "streaming"})
	s.addMsg(&message{role: roleCard, card: &card.Card{Title: "Review results", Blocks: []card.Block{{Type: "markdown", Text: "Ready"}}}})
	tt := ui.NewTester(func() { ui.Current().SetTheme(theme.Pieces()); s.consoleWbTimeline() }, 900, 600)
	settle(tt)
	rev := s.revSig().Peek()
	s.HandleDelivery(artifact.DeliveryRecord{ID: "f", Kind: "file", Name: "sheet.csv", SessionID: s.activeSessID()})
	s.HandleDelivery(artifact.DeliveryRecord{ID: "i", AssetID: hash, Kind: "image", Name: "source", SessionID: s.activeSessID(), Width: 240, Height: 160})
	mediaWait(t, s, func() bool {
		tt.Frame()
		return len(m.parts) == 2 && s.thumbs.lookup(thumbKey{hash, artifact.ThumbMessage}) != nil
	})
	settle(tt)
	if !tt.HasText("sheet.csv") || !tt.HasText("Review results") || s.revSig().Peek() != rev {
		t.Fatalf("missing card or full rebuild %v", tt.Texts())
	}
}

func TestArtifactMediaMixedMarkdownAndDraftPrivacy(t *testing.T) {
	s, _, raw := mediaEnv(t)
	root := s.ActiveWorkDirForSession(s.activeSessID())
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "example.png"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	m := s.addMsg(&message{role: roleAgent, text: "Before ![sample](example.png) after", done: true})
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		s.mountLightbox()
		s.consoleRenderAgentBubbleBody(m)
	}, 640, 480)
	mediaWait(t, s, func() bool {
		tt.Frame()
		if s.thumbs.lookup(thumbKey{artifact.Hash(raw), artifact.ThumbMessage}) == nil {
			return false
		}
		box, ok := tt.Find("sample")
		if !ok {
			return false
		}
		_, _, b, _ := tt.Image().At(int(box.X+box.W*.5), int(box.Y+box.H*.5)).RGBA()
		return b > 33000 && b < 42000
	})
	settle(tt)
	if !tt.HasText("Before") || !tt.HasText("after") {
		t.Fatalf("lost prose: %v", tt.Texts())
	}
	if err := tt.Click("sample"); err != nil {
		t.Fatal(err)
	}
	if s.lightbox.Peek() == nil {
		t.Fatal("markdown cannot open lightbox")
	}
	s.closeLightbox()
	if len(tt.Untracked())+len(tt.StaticEffects()) > 0 {
		t.Fatal(tt.Untracked(), tt.StaticEffects())
	}

	d, _, data := mediaEnv(t)
	tt = ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		d.composerThumb(agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(data)})
	}, 300, 100)
	mediaWait(t, d, func() bool { tt.Frame(); return tt.HasText("240×160") })
	if d.artifactSvc.Blobs.Verify(artifact.Hash(data)) == nil {
		t.Fatal("unsent image persisted")
	}
}

func TestArtifactMediaLRU(t *testing.T) {
	c := newArtifactThumbCache(nil, 2*4*10*10)
	defer c.close()
	a, b, d := thumbKey{"a", 10}, thumbKey{"b", 10}, thumbKey{"d", 10}
	for _, key := range []thumbKey{a, b} {
		c.store(key, ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 10, 10))))
	}
	c.lookup(a)
	c.store(d, ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 10, 10))))
	if c.lookup(b) != nil || c.lookup(a) == nil || c.lookup(d) == nil || c.used > c.limit {
		t.Fatal("wrong eviction order or decoded-byte accounting")
	}
}

func TestDeliveryCacheSwitchAndCardOpener(t *testing.T) {
	s, _, raw := mediaEnv(t)
	a, err := s.artifactSvc.Create(artifact.CreateInput{Kind: "image", SessionID: "side", Content: raw, Title: "sample"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{SessionID: "side", Kind: "artifact", ArtifactID: a.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.sess.records = append(s.sess.records, SessionRecord{ID: "side", Kind: "side", Title: "Side"})
	s.HandleDelivery(d)
	s.OpenArtifact("side", a.ID, "", "")
	s.runQueued()
	if s.lightboxSignal().Peek() != nil || len(s.chat.msgs) != 0 {
		t.Fatal("background opened foreground UI")
	}
	s.switchSession("side")
	if len(s.chat.msgs) != 1 || len(s.chat.msgs[0].parts) != 1 || s.chat.msgs[0].parts[0].Width != 240 {
		t.Fatal("missing or duplicate on switch")
	}
	s.consoleCardAction(&card.Card{}, card.Action{Type: "open_artifact", ArtifactRef: &card.ArtifactRef{ID: a.ID, OpenMode: "edit"}})
	mediaWait(t, s, func() bool { return s.lightbox.Peek() != nil && s.lightbox.Peek().bitmap.Peek() != nil })
	if !s.lightbox.Peek().editing.Peek() {
		t.Fatal("open mode not applied")
	}
	s.switchSession(mainSessionID)
	if s.lightbox.Peek() != nil || len(s.chat.msgs) != 0 {
		t.Fatal("side media visible after switch")
	}
}

func TestPerTypeArtifactCardVisualsAndStudioReadexChatDeliveries(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	s := e.s
	t.Cleanup(func() { s.CloseModules() })

	artSvc, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = artSvc.Close() })
	s.SetArtifactService(artSvc)

	// 1. Every artifact category must have its own distinct icon & color, never "成果", and never "0B".
	sampleParts := []agent.MessagePart{
		{ID: "p-builder", Kind: artifact.DeliveryArtifact, ArtifactID: "art-1", Name: "跨境电信牌照 · 股比自查台", MIME: "application/x-agentlite-app", Size: 0},
		{ID: "p-readex", Kind: artifact.DeliveryArtifact, ArtifactID: "readex:ws-1", Name: "跨境电信牌照精读", MIME: "application/x-agentlite-readex", Size: 0},
		{ID: "p-design", Kind: artifact.DeliveryArtifact, ArtifactID: "studio:design:/tmp/d1", Name: "跨境电信牌照·全景画板", MIME: "application/x-agentlite-studio+design", Size: 0},
		{ID: "p-sheets", Kind: artifact.DeliveryArtifact, ArtifactID: "studio:sheets:/tmp/s1", Name: "财务测算表", MIME: "application/x-agentlite-studio+sheets", Size: 0},
		{ID: "p-slides", Kind: artifact.DeliveryArtifact, ArtifactID: "studio:slides:/tmp/p1", Name: "路演汇报.pptx", MIME: "application/x-agentlite-studio+slides", Size: 0},
		{ID: "p-pdf", Kind: artifact.DeliveryFile, DeliveryID: "del-pdf", Name: "电信条例摘录.pdf", MIME: "application/pdf", Size: 0},
		{ID: "p-docx", Kind: artifact.DeliveryFile, DeliveryID: "del-docx", Name: "合规备忘录.docx", MIME: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", Size: 18432},
	}

	seenColors := map[any]bool{}
	for _, sp := range sampleParts {
		vis := s.classifyMessagePartVisual(sp)
		if vis.icon == nil {
			t.Fatalf("missing icon for %s (%s)", sp.Name, sp.MIME)
		}
		if strings.Contains(vis.typeLabel, "成果") {
			t.Fatalf("generic '成果' label must not appear on %s: %q", sp.Name, vis.typeLabel)
		}
		seenColors[vis.fg] = true
	}
	if len(seenColors) < 5 {
		t.Fatalf("expected distinct category colors across artifact types, only got %d unique colors", len(seenColors))
	}

	m := &message{id: 1, role: roleAgent, parts: sampleParts, done: true}
	tt := ui.NewTester(func() {
		ui.Current().SetTheme(theme.Pieces())
		s.renderMessageParts(m)
	}, 420, 640)
	settle(tt)
	rendered := strings.Join(tt.Texts(), " | ")
	for _, forbidden := range []string{"成果", "0B", "0 B"} {
		if strings.Contains(rendered, forbidden) {
			t.Fatalf("artifact card rendered forbidden text %q in:\n%s", forbidden, rendered)
		}
	}
	for _, want := range []string{
		"微应用 · Artifacts Builder",
		"精读空间 · Intelligent UI",
		"设计画布 · Artifacts Studio",
		"公式工作簿 · Artifacts Studio",
		"PDF 文档",
		"Word 文档 · 18KB",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("artifact card missing expected typed label %q; got:\n%s", want, rendered)
		}
	}

	// 2. Artifacts Studio & Intelligent UI MCP calls emit deduplicated, persisted chat cards that open on click!
	wsDir := filepath.Join(t.TempDir(), "studio-ws")
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sid := s.activeSessID()
	mcpSrv := mcpserver.New(e.data, capability.New(), s.UI())
	t.Cleanup(func() { _ = mcpSrv.Close() })
	mcpSrv.SetArtifactService(artSvc)
	mcpSrv.SetDeliveryHandler(s.HandleDelivery)
	mcpSrv.SetArtifactOpener(s.OpenArtifact)
	mcpSrv.SetModuleController(s)
	mcpSrv.SetAllowedRootsResolver(func(string) []string { return []string{wsDir} })
	mcpSrv.SetArtifactStudio(s.ArtifactStudioServer(), s.OnStudioArtifactOpened)
	mcpSrv.SetArtifactBuilderProvider(s.ArtifactBuilderServer, s.OnBuilderAppOpened)

	_, studioSrv, _ := mcpSrv.SessionServersForKind(sid, "main", wsDir)
	ctx := context.Background()
	ct1, st1 := mcp.NewInMemoryTransports()
	if _, err := studioSrv.Connect(ctx, st1, nil); err != nil {
		t.Fatal(err)
	}
	cli := mcp.NewClient(&mcp.Implementation{Name: "studio-delivery-test", Version: "1.0"}, nil)
	cs, err := cli.Connect(ctx, ct1, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	// Create a Design Studio project AND call write_files in the same turn -> must coalesce into ONE card!
	designRoot := filepath.Join(wsDir, "telecom-design")
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_studio",
		Arguments: map[string]any{
			"action": "create",
			"type":   "design",
			"title":  "跨境电信牌照·全景画板",
			"root":   designRoot,
		},
	}); err != nil || res.IsError {
		t.Fatalf("artifact_studio create failed: err=%v res=%+v", err, res)
	}
	if res, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_studio",
		Arguments: map[string]any{
			"action": "write_files",
			"root":   designRoot,
			"files":  map[string]string{"Overview.html": "<!doctype html><h1>一条跨境专线，要过四道门</h1>"},
		},
	}); err != nil || res.IsError {
		t.Fatalf("artifact_studio write_files failed: err=%v res=%+v", err, res)
	}
	s.runQueued()

	var studioParts []agent.MessagePart
	for _, msg := range s.chat.msgs {
		for _, pt := range msg.parts {
			if strings.HasPrefix(pt.ArtifactID, "studio:") {
				studioParts = append(studioParts, pt)
			}
		}
	}
	if len(studioParts) != 1 || studioParts[0].Name != "跨境电信牌照·全景画板" {
		t.Fatalf("expected 1 deduplicated Artifacts Studio chat card, got %+v", studioParts)
	}
	savedDeliveries, err := artSvc.ListDeliveries(sid)
	if err != nil || len(savedDeliveries) != 1 {
		t.Fatalf("expected 1 persisted delivery in SQLite for Studio project, got %+v (err=%v)", savedDeliveries, err)
	}

	// Clicking the Studio card in Main Chat (Mode 2) opens the live preview split right beside Chat!
	_ = s.SwitchMode(ModeBoard, "test")
	s.consoleSwitchView(cViewChat)
	ct := ui.NewTester(s.ConsoleView, 1240, 780)
	settle(ct)
	if err := ct.Click("跨境电信牌照·全景画板"); err != nil {
		t.Fatalf("click Artifacts Studio card in Main Chat: %v", err)
	}
	settle(ct)
	if !s.consoleRightVisible(false) {
		t.Fatal("clicking Artifacts Studio card in Main Chat must open right preview split")
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "全屏打开 ↗") {
		t.Fatalf("expected '全屏打开 ↗' button on split preview header; got: %s", strings.Join(ct.Texts(), " | "))
	}

	// 3. Simulate Turn 1 receipt binding, then Turn 2 calling artifact_studio(action="open") ("现在呢，更新了一个版本")
	// and Turn 3 calling send_file on a Studio project folder -> both must emit new capsules on their turns!
	turn1ReceiptJSON := fmt.Sprintf(`{"delivery_id":%q}`, savedDeliveries[0].ID)
	s.bindAssistantReceipts(sid, []agent.SessionMessage{
		{
			Role:    "assistant",
			EntryID: "entry-turn-1",
			Steps:   []agent.SessionStep{{Kind: "tool", Tool: "mcp__studio__artifact_studio", ToolID: "call-t1", Result: turn1ReceiptJSON}},
		},
	}, s.chat.msgs)
	mediaWait(t, s, func() bool {
		list, _ := artSvc.ListDeliveries(sid)
		return len(list) == 1 && list[0].EntryID == "entry-turn-1"
	})

	s.addMsg(&message{role: roleUser, text: "现在呢，更新了一个版本", done: true})
	openCallRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "artifact_studio",
		Arguments: map[string]any{
			"action": "open",
			"root":   designRoot,
		},
	})
	if err != nil || openCallRes.IsError {
		t.Fatalf("artifact_studio open failed: err=%v res=%+v", err, openCallRes)
	}
	s.runQueued()

	savedAfterOpen, err := artSvc.ListDeliveries(sid)
	if err != nil || len(savedAfterOpen) != 2 {
		t.Fatalf("expected 2 persisted Studio deliveries across Turn 1 and Turn 2 (action=open), got %d: %+v (err=%v)", len(savedAfterOpen), savedAfterOpen, err)
	}
	var openToolTxt string
	if len(openCallRes.Content) > 0 {
		if tc, ok := openCallRes.Content[0].(*mcp.TextContent); ok {
			openToolTxt = tc.Text
		}
	}
	if !strings.Contains(openToolTxt, `"delivery_id"`) {
		t.Fatalf("expected artifact_studio(open) JSON response to include delivery_id receipt, got: %s", openToolTxt)
	}
	s.bindAssistantReceipts(sid, []agent.SessionMessage{
		{
			Role:    "assistant",
			EntryID: "entry-turn-2",
			Steps:   []agent.SessionStep{{Kind: "tool", Tool: "mcp__studio__artifact_studio", ToolID: "call-t2", Result: openToolTxt}},
		},
	}, s.chat.msgs)
	mediaWait(t, s, func() bool {
		list, _ := artSvc.ListDeliveries(sid)
		return len(list) == 2 && list[1].EntryID == "entry-turn-2"
	})

	// Turn 3: calling send_file on a Studio project folder path also emits a Studio capsule cleanly.
	s.addMsg(&message{role: roleUser, text: "把画板发到聊天里", done: true})
	sendRes, err := cs.CallTool(ctx, &mcp.CallToolParams{
		Name: "send_file",
		Arguments: map[string]any{
			"path": "telecom-design",
		},
	})
	if err != nil || sendRes.IsError {
		var errTxt string
		if sendRes != nil && len(sendRes.Content) > 0 {
			if tc, ok := sendRes.Content[0].(*mcp.TextContent); ok {
				errTxt = tc.Text
			}
		}
		t.Fatalf("send_file on Studio folder failed: err=%v errTxt=%q res=%+v", err, errTxt, sendRes)
	}
	s.runQueued()
	savedAfterSend, err := artSvc.ListDeliveries(sid)
	if err != nil || len(savedAfterSend) != 3 {
		t.Fatalf("expected 3 persisted Studio deliveries after send_file(folder), got %d: %+v (err=%v)", len(savedAfterSend), savedAfterSend, err)
	}
}
