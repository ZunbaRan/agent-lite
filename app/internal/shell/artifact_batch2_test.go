package shell

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/artifact/preview"
	"agentlite/internal/card"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/ui"
)

func TestArtifactDeliveryCardOpensPinnedReview(t *testing.T) {
	for _, role := range []string{"user", "assistant"} {
		t.Run(role, func(t *testing.T) {
			s := viewerEnv(t).s
			sid := s.activeSessID()
			svc := s.artifactSvc
			path := filepath.Join(t.TempDir(), "budget.csv")
			if err := os.WriteFile(path, []byte("name,value\nold,10"), 0600); err != nil {
				t.Fatal(err)
			}
			rec, err := svc.ImportWorkspaceFile(filepath.Dir(path), path, artifact.DeliveryRecord{SessionID: sid, Role: role, EntryID: "turn"})
			if err != nil {
				t.Fatal(err)
			}
			if err = os.WriteFile(path, []byte("changed"), 0600); err != nil {
				t.Fatal(err)
			}
			s.hydrateRestoredMessages([]agent.SessionMessage{{Role: role, EntryID: "turn", Text: "inspect"}})
			v := ui.NewTester(s.PanelView, panelW, panelH)
			settle(v)
			if _, ok := v.Find(s.tr("在 Finder 中显示", "Show in Finder")); !ok {
				t.Fatalf("missing reveal: %v", v.Texts())
			}
			viewerClick(t, v, rec.Name)
			h := s.artifacts().board
			if h == nil || !s.console.open || !s.console.wbRightOpen || s.console.wbRightTab != "preview" {
				t.Fatalf("cold open failed: %s %s", s.console.wbRightTab, s.console.toastMsg)
			}
			d := h.doc
			if d.kind != "csv" || d.current().office.err != nil || string(d.current().raw) != "name,value\nold,10" || d.meta.WorkingPath != "" || !slices.Contains(d.modes(), "comments") {
				t.Fatalf("not a reviewable snapshot: %+v", d.meta)
			}
			d.live.buffer.Set("unsaved local draft")
			if err = s.artifacts().Open(OpenArtifactIntent{DeliveryID: rec.ID}); err != nil {
				t.Fatal(err)
			}
			if d.current().buffer.String() != "name,value\nold,10" || d.live.buffer.String() != "unsaved local draft" || !d.dirty() {
				t.Fatal("delivery and unsaved working buffer were not isolated")
			}
			h = d.host
			s.beginArtifactComment(h, d.current(), artifact.Anchor{Type: "file"})
			d.draft.Set("verify total")
			s.saveArtifactComment(d, false)
			if err = s.artifacts().Open(OpenArtifactIntent{ArtifactID: d.meta.ID, Origin: "reload"}); err != nil {
				t.Fatal(err)
			}
			if _, err = svc.Update(artifact.UpdateInput{ArtifactID: d.meta.ID, ExpectedRevisionID: d.live.rev.ID, Content: []byte("new,20")}); err != nil {
				t.Fatal(err)
			}
			for _, in := range []OpenArtifactIntent{{DeliveryID: rec.ID}, {AssetID: rec.AssetID}} {
				if err = s.artifacts().Open(in); err != nil {
					t.Fatal(err)
				}
				got := s.artifacts().board.doc
				if got.meta.ID != d.meta.ID || got.current().rev.BlobHash != rec.AssetID || len(got.comments) != 1 || got.comments[0].Body != "verify total" {
					t.Fatal("lost pinned revision or comment")
				}
			}
			for _, in := range []OpenArtifactIntent{{SessionID: "other", DeliveryID: rec.ID}, {SessionID: "other", AssetID: rec.AssetID}, {SessionID: sid, DeliveryID: rec.ID, AssetID: "wrong"}} {
				if _, err = loadArtifact(svc, in, nil); !errors.Is(err, artifact.ErrNotFound) {
					t.Fatalf("unexpected access: %v", err)
				}
			}
			if err = svc.HideDeliveriesAfter(sid, nil); err != nil {
				t.Fatal(err)
			}
			if err = s.artifacts().Open(OpenArtifactIntent{DeliveryID: rec.ID}); !errors.Is(err, artifact.ErrNotFound) {
				t.Fatal("hidden delivery opened", err)
			}
		})
	}
}

func TestAttachmentsUploadAndWire(t *testing.T) {
	s, b, _ := mediaEnv(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "index.html")
	if err := os.WriteFile(path, []byte("<p>hello</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	s.AttachPaths([]string{path, dir})
	s.dispatchUserMessage("inspect", "panel", false)
	m := s.chat.msgs[len(s.chat.msgs)-1]
	mediaWait(t, s, func() bool { return m.mediaWrites == 0 })
	if m.text != "inspect" || len(m.parts) != 2 || m.parts[0].DeliveryID == "" || m.parts[1].Caption == "" {
		t.Fatalf("unexpected user message %q %+v", m.text, m.parts)
	}
	b.mu.Lock()
	wire := b.prompts[0]
	b.mu.Unlock()
	if !strings.Contains(wire, "[attached_files]\n- "+path) || !strings.HasSuffix(wire, "[/attached_files]\ninspect") || strings.Count(wire, path) != 1 {
		t.Fatal(wire)
	}
	v := ui.NewTester(s.LiteView, liteW+2*litePad, 720)
	settle(v)
	viewerClick(t, v, "index.html")
	if h := s.artifacts().board; h == nil || h.doc.kind != "html" || string(h.doc.live.raw) != "<p>hello</p>" {
		t.Fatal("Lite did not open the uploaded HTML")
	}
}

func TestAttachmentsLegacySuffix(t *testing.T) {
	s, _, _ := mediaEnv(t)
	path := filepath.Join(t.TempDir(), "report.md")
	hash, err := s.artifactSvc.Blobs.Put([]byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{SessionID: s.activeSessID(), Role: "user", EntryID: "u", Name: "report.md", AssetID: hash, Kind: artifact.DeliveryFile})
	if err != nil {
		t.Fatal(err)
	}
	body := "I typed 📎 " + path + " here"
	s.hydrateRestoredMessages([]agent.SessionMessage{{Role: "user", EntryID: "u", Text: body + "\n\n📎 " + path}})
	m := s.chat.msgs[0]
	if m.text != body || len(m.parts) != 1 || m.parts[0].DeliveryID != rec.ID {
		t.Fatalf("bad restoration: %q %+v", m.text, m.parts)
	}
	other := "keep\n\n📎 " + path + ".other"
	if cleanAttachmentSuffix(other, m.parts) != other {
		t.Fatal("unmatched path removed")
	}
}

func TestMediaFloatingChatAndLite(t *testing.T) {
	for _, mode := range []string{"panel", "lite", "detached"} {
		t.Run(mode, func(t *testing.T) {
			s, _, raw := mediaEnv(t)
			s.chat.pendingImages = []agent.ImageAttachment{{Label: "pending", Data: base64.StdEncoding.EncodeToString(raw), MimeType: "image/png"}}
			s.addMsg(&message{role: roleUser, done: true, text: "question", parts: []agent.MessagePart{{Kind: "file", Name: "input.md"}}})
			s.chat.running = true
			var v *ui.Tester
			switch mode {
			case "panel":
				v = ui.NewTester(s.PanelView, panelW, panelH)
			case "lite":
				v = ui.NewTester(s.LiteView, liteW+2*litePad, 740)
			case "detached":
				f, err := s.TearOutSurface("chat")
				if err != nil {
					t.Fatal(err)
				}
				v = ui.NewTester(f.view, 560, 650)
			}
			settle(v)
			viewerClick(t, v, s.tr("上传文件/图片", "Upload files or images"))
			if !v.HasText("input.md") {
				t.Fatal("missing user card", v.Texts())
			}
			mediaWait(t, s, func() bool { v.Frame(); return v.HasText("240×160") })
			hash, err := s.artifactSvc.Blobs.Put(raw)
			if err != nil {
				t.Fatal(err)
			}
			rec, err := s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{SessionID: s.activeSessID(), Role: "assistant", Name: "output.png", Kind: artifact.DeliveryImage, AssetID: hash})
			if err != nil {
				t.Fatal(err)
			}
			rev := s.revSig().Peek()
			s.HandleDelivery(rec)
			s.runQueued()
			settle(v)
			if rev != s.revSig().Peek() {
				t.Fatal("media tail invalidated entire window")
			}
			if _, ok := v.Find("output.png"); !ok {
				t.Fatal("missing live reply", v.Texts())
			}
			mediaWait(t, s, func() bool { return s.thumbs.lookup(thumbKey{hash, artifact.ThumbMessage}) != nil })
			s.chat.running = false
			s.invalidate()
			settle(v)
			if mode != "detached" {
				viewerSnapshot(t, v, "media-"+mode)
			}
			viewerClick(t, v, "output.png")
			if !s.IsConsoleVisible() || s.lightboxSignal().Peek() == nil {
				t.Fatal("no lightbox host")
			}
			mediaWait(t, s, func() bool { return s.lightbox.Peek().bitmap.Peek() != nil })
			s.closeLightbox()
			settle(v)
			viewerClick(t, v, s.tr("预览图片 ", "Preview image ")+"pending")
			mediaWait(t, s, func() bool { return s.lightbox.Peek() != nil && s.lightbox.Peek().bitmap.Peek() != nil })
			if list, err := s.artifactSvc.ListDeliveries(s.activeSessID()); err != nil || len(list) != 1 {
				t.Fatalf("preview published a draft: %+v %v", list, err)
			}
			s.closeLightbox()
		})
	}
}

func TestAttachmentsConsoleAndWorkbenchPicker(t *testing.T) {
	e := newEnv(t)
	e.s.ShowConsole("test")
	v := ui.NewTester(e.s.ConsoleView, consoleDefaultW, consoleDefaultH)
	settle(v)
	viewerClick(t, v, e.s.tr("上传文件/图片", "Upload files or images"))
	w, wv := setupWorkbenchTestEnv(t)
	viewerClick(t, wv, w.s.tr("上传文件/图片", "Upload files or images"))
}

func TestArtifactWebMountGeneration(t *testing.T) {
	h := &artifactHost{web: &artifactWebView{}}
	old := h.mountWeb()
	latest := h.mountWeb()
	old()
	if h.web == nil {
		t.Fatal("old cleanup destroyed remount")
	}
	next := &artifactWebView{}
	h.web = next
	release := h.mountWeb()
	latest()
	if h.web != next {
		t.Fatal("destroyed a different webview")
	}
	release()
	if h.web != nil {
		t.Fatal("final cleanup leaked webview")
	}
}

func TestArtifactWebLimitFallback(t *testing.T) {
	s := viewerEnv(t).s
	x := &artifactSnapshot{raw: make([]byte, preview.MaxResourceBytes+1)}
	h := &artifactHost{doc: &artifactDocState{kind: "pdf", live: x}}
	v := ui.NewTester(func() { ui.Current().SetTheme(theme.Pieces()); s.artifactPreview(h) }, 360, 240)
	settle(v)
	if !v.HasText("32 MiB") {
		t.Fatal(v.Texts())
	}
	viewerClick(t, v, s.tr("用系统默认应用打开", "Open with default app"))
	if _, err := artifactGrant(&preview.PreviewServer{}, "pdf", "", x); !errors.Is(err, preview.ErrResourceTooLarge) {
		t.Fatal(err)
	}
}

func TestAttachmentsPasteImageLabels(t *testing.T) {
	s := newEnv(t).s
	files, img, txt := clipboardReadFiles, clipboardReadImage, clipboardReadText
	t.Cleanup(func() { clipboardReadFiles, clipboardReadImage, clipboardReadText = files, img, txt })
	raw := makeTestPNG(t, 8, 8)
	clipboardReadFiles = func() ([]string, error) { return nil, nil }
	clipboardReadImage = func() []byte { return raw }
	clipboardReadText = func() string { return "photo.webp" }
	for _, label := range []string{"https://cdn.example/a.png?v=1", "http://cdn.example/resource?id=1", "image.PNG", ""} {
		if !s.TryPasteComposerAttachmentWithText(label) {
			t.Fatal(label)
		}
	}
	for _, label := range []string{"caption image.png", "let value = 1", "image.png\t2", "https://example.org/a.png\nmore", "example.md"} {
		if s.TryPasteComposerAttachmentWithText(label) {
			t.Fatal(label)
		}
	}
	clipboardReadImage = func() []byte { return nil }
	if s.TryPasteComposerAttachmentWithText("image.png") || len(s.chat.pendingImages) != 4 {
		t.Fatal("image selection")
	}
}

func TestAttachmentsSmallHighResolutionPNG(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8000, 5000))); err != nil {
		t.Fatal(err)
	}
	if buf.Len() > maxDirectImageBytes {
		t.Fatal("invalid fixture")
	}
	s := newEnv(t).s
	if !s.AttachClipboardImage(buf.Bytes()) {
		t.Fatal("paste failed")
	}
	img := s.chat.pendingImages[0]
	raw, err := base64.StdEncoding.DecodeString(img.Data)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != maxImageEdgePx || cfg.Height != 1280 || len(raw) > maxDirectImageBytes {
		t.Fatal(cfg, err)
	}
	path := filepath.Join(t.TempDir(), "wide.png")
	if err = os.WriteFile(path, makeTestPNG(t, 4096, 64), 0600); err != nil {
		t.Fatal(err)
	}
	att, ok := loadImageAttachmentFromFile(path)
	if !ok || att.MimeType != "image/jpeg" {
		t.Fatal("edge limit skipped")
	}
}

func TestArtifactTargetOnlyAction(t *testing.T) {
	s := viewerEnv(t).s
	a, err := s.artifactSvc.Create(artifact.CreateInput{Title: "readme.md", Content: []byte("# Readme"), SessionID: s.activeSessID()})
	if err != nil {
		t.Fatal(err)
	}
	s.consoleCardAction(&card.Card{}, card.Action{Type: "open_artifact", Target: a.ID})
	s.runQueued()
	if h := s.artifacts().board; h == nil || h.doc.meta.ID != a.ID {
		t.Fatal("target was ignored")
	}
}

func TestArtifactReviewPartialFailure(t *testing.T) {
	e := viewerEnv(t)
	s := e.s
	c := s.artifacts()
	a := viewerOpen(t, s, "a.go", []byte("a"))
	b := viewerOpen(t, s, "b.go", []byte("b"))
	basket := c.basket()
	for _, d := range []*artifactDocState{a, b, b} {
		basket.items = append(basket.items, artifact.CommentInput{ArtifactID: d.meta.ID, RevisionID: d.live.rev.ID, Path: d.meta.Title, Body: "first", Anchor: artifact.Anchor{Type: "file"}})
	}
	basket.items[1].Body = ""
	basket.items[2].Body = "remove me"
	basket.summary.Set("initial")
	if err := c.submitReview(basket); !errors.Is(err, artifact.ErrInvalid) {
		t.Fatal(err)
	}
	if !basket.locked(basket.items[0]) || basket.locked(basket.items[1]) || len(e.fake.PromptsCopy()) != 0 {
		t.Fatal("wrong lock scope or premature dispatch")
	}
	b.host.mode = "comments"
	v := viewerTester(s)
	settle(v)
	viewerClick(t, v, s.tr("编辑", "Edit"))
	viewerClick(t, v, "Review comment")
	v.Type("fixed")
	settle(v)
	viewerClick(t, v, s.tr("完成", "Done"))
	viewerClick(t, v, s.tr("移除批注 ", "Remove comment ")+"remove me")
	if len(basket.items) != 2 || basket.items[1].Body != "fixed" {
		t.Fatalf("edits lost %+v", basket.items)
	}
	basket.summary.Set("updated")
	viewerClick(t, v, "Submit Review")
	e.pump(t)
	got := e.fake.PromptsCopy()
	if len(got) != 1 || strings.Count(got[0], "<artifact_review ") != 2 || !strings.Contains(got[0], "fixed") || !strings.Contains(got[0], "initial") || !strings.Contains(got[0], "updated") || strings.Contains(got[0], "remove me") {
		t.Fatal(got)
	}
	for _, d := range []*artifactDocState{a, b} {
		list, err := s.artifactSvc.ListComments(d.meta.ID, "", "", true)
		if err != nil || len(list) != 1 {
			t.Fatal(list, err)
		}
	}
}
