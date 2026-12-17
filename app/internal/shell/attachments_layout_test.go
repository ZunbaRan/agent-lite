package shell

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: 40, G: 120, B: 220, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestBentoMaxTileWidthAndEqualTrailingCards(t *testing.T) {
	// 2 project cards in a 3-col Ultra grid with NoStretchTrailing + MaxTileWidth=380:
	// neither card should stretch to 2 cols, and neither should exceed 380px even on a 2000px surface.
	spec := BentoSpec{
		Gap:               14,
		MaxCols:           3,
		NoStretchTrailing: true,
		MaxTileWidth:      380,
		Tiles: []BentoTile{
			{ID: "p1", PrefCols: 1, MinCols: 1},
			{ID: "p2", PrefCols: 1, MinCols: 1},
		},
	}
	for _, w := range []float32{1140, 1600, 2000} {
		res := SolveBentoLayout(spec, w)
		if res.Cols != 3 {
			t.Fatalf("w=%.0f: cols=%d, want 3", w, res.Cols)
		}
		if len(res.Placements) != 2 {
			t.Fatalf("w=%.0f: got %d placements, want 2", w, len(res.Placements))
		}
		p1, p2 := res.Placements[0], res.Placements[1]
		if p1.ColSpan != 1 || p2.ColSpan != 1 {
			t.Fatalf("w=%.0f: expected equal 1-col spans, got p1=%d p2=%d", w, p1.ColSpan, p2.ColSpan)
		}
		if p1.W != p2.W {
			t.Fatalf("w=%.0f: expected equal card widths, got p1.W=%.1f p2.W=%.1f", w, p1.W, p2.W)
		}
		if p1.W > 380.1 {
			t.Fatalf("w=%.0f: card width %.1f exceeded MaxTileWidth 380", w, p1.W)
		}
	}

	// Wide (920px) with 2 cols: each card caps cleanly at 380px instead of 453px.
	spec2 := BentoSpec{
		Gap:               14,
		MaxCols:           2,
		NoStretchTrailing: true,
		MaxTileWidth:      380,
		Tiles: []BentoTile{
			{ID: "p1", PrefCols: 1, MinCols: 1},
			{ID: "p2", PrefCols: 1, MinCols: 1},
		},
	}
	resWide := SolveBentoLayout(spec2, 920)
	if resWide.Placements[0].W != 380 || resWide.Placements[1].W != 380 {
		t.Fatalf("wide 920px: want both cards capped at 380, got %.1f and %.1f", resWide.Placements[0].W, resWide.Placements[1].W)
	}

	// Verify actual MyGo UI layout for BOTH 1-card and 2-card grids at 1400px wide:
	// cards never stretch unevenly or past MaxTileWidth.
	e := newEnv(t)
	for _, count := range []int{1, 2} {
		tiles := make([]BentoTile, 0, count)
		for i := 0; i < count; i++ {
			id := "card-a"
			if i == 1 {
				id = "card-b"
			}
			tiles = append(tiles, BentoTile{
				ID: id, PrefCols: 1, MinCols: 1,
				Render: func(BentoPlacement) {
					ui.Box().Key("inner-" + id).Label(id).Style(style.Width(style.Fill), style.Height(80))
				},
			})
		}
		tt := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
			e.s.withSurfaceWidth(1400, func() {
				e.s.renderBentoGrid("proj-test", BentoSpec{
					Gap:               14,
					MaxCols:           3,
					NoStretchTrailing: true,
					MaxTileWidth:      380,
					Tiles:             tiles,
				})
			})
		}), 1400, 400)
		settle(tt)
		bA, okA := tt.Find("card-a")
		if !okA {
			t.Fatalf("count=%d: card-a not found", count)
		}
		if bA.W <= 0 || bA.W > 381 {
			t.Fatalf("count=%d: card-a rendered width %.1f, want (0, 380]", count, bA.W)
		}
		if count == 2 {
			bB, okB := tt.Find("card-b")
			if !okB {
				t.Fatalf("count=2: card-b not found")
			}
			if diff := bA.W - bB.W; diff < -1 || diff > 1 {
				t.Fatalf("count=2: unequal card widths card-a=%.1f card-b=%.1f", bA.W, bB.W)
			}
		}
	}
}

func TestAttachPathsImagesVsFilesAndDeduplication(t *testing.T) {
	e := newEnv(t)
	tmp := t.TempDir()
	imgPath := filepath.Join(tmp, "mockup.png")
	pdfPath := filepath.Join(tmp, "contract.pdf")
	dirPath := filepath.Join(tmp, "evidence-dir")
	if err := os.WriteFile(imgPath, makeTestPNG(t, 24, 16), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.4 dummy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}

	ic, fc := e.s.AttachPaths([]string{imgPath, pdfPath, dirPath, filepath.Join(tmp, "missing.txt")})
	if ic != 1 || fc != 2 {
		t.Fatalf("AttachPaths returned (%d, %d), want (1, 2)", ic, fc)
	}
	if len(e.s.chat.pendingImages) != 1 {
		t.Fatalf("pendingImages=%d, want 1", len(e.s.chat.pendingImages))
	}
	img := e.s.chat.pendingImages[0]
	if img.MimeType != "image/png" || img.Label != "mockup.png" || img.FilePath != imgPath || img.Data == "" {
		t.Fatalf("unexpected ImageAttachment: %+v", img)
	}
	if len(e.s.chat.pendingFiles) != 2 || e.s.chat.pendingFiles[0] != pdfPath || e.s.chat.pendingFiles[1] != dirPath {
		t.Fatalf("unexpected pendingFiles: %+v", e.s.chat.pendingFiles)
	}

	// Dropping the exact same paths again should deduplicate cleanly.
	ic2, fc2 := e.s.AttachPaths([]string{imgPath, pdfPath, dirPath})
	if ic2 != 0 || fc2 != 0 {
		t.Fatalf("expected deduplication (0, 0), got (%d, %d)", ic2, fc2)
	}
}

func TestTryPasteComposerAttachmentFilesImageAndPlainText(t *testing.T) {
	e := newEnv(t)
	tmp := t.TempDir()
	docPath := filepath.Join(tmp, "notes.docx")
	if err := os.WriteFile(docPath, []byte("docx-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	pngBytes := makeTestPNG(t, 12, 12)

	origFiles, origImg, origTxt := clipboardReadFiles, clipboardReadImage, clipboardReadText
	t.Cleanup(func() {
		clipboardReadFiles, clipboardReadImage, clipboardReadText = origFiles, origImg, origTxt
	})

	// 1. Finder-copied file takes precedence even when macOS also puts filename as plain text.
	clipboardReadFiles = func() ([]string, error) { return []string{docPath}, nil }
	clipboardReadImage = func() []byte { return nil }
	clipboardReadText = func() string { return "notes.docx" }
	if !e.s.TryPasteComposerAttachmentWithText("notes.docx") {
		t.Fatalf("expected file paste to be consumed")
	}
	if len(e.s.chat.pendingFiles) != 1 || e.s.chat.pendingFiles[0] != docPath {
		t.Fatalf("expected docPath attached, got %+v", e.s.chat.pendingFiles)
	}

	// 2. Normal plain text paste (even if app also exports a preview image) falls through to native text paste.
	clipboardReadFiles = func() ([]string, error) { return nil, nil }
	clipboardReadImage = func() []byte { return pngBytes }
	clipboardReadText = func() string { return "hello world" }
	if e.s.TryPasteComposerAttachmentWithText("hello world") {
		t.Fatalf("expected plain text paste to fall through (return false)")
	}
	if len(e.s.chat.pendingImages) != 0 {
		t.Fatalf("plain text paste must not attach image, got %d", len(e.s.chat.pendingImages))
	}

	// 3. Screenshot / image-only clipboard (no text) attaches PNG to pendingImages.
	clipboardReadFiles = func() ([]string, error) { return nil, nil }
	clipboardReadImage = func() []byte { return pngBytes }
	clipboardReadText = func() string { return "" }
	if !e.s.TryPasteComposerAttachmentWithText("") {
		t.Fatalf("expected clipboard image paste to be consumed")
	}
	if len(e.s.chat.pendingImages) != 1 || e.s.chat.pendingImages[0].MimeType != "image/png" {
		t.Fatalf("expected 1 pasted PNG image, got %+v", e.s.chat.pendingImages)
	}
}

func TestDispatchAttachedFilesAndImagesAcrossModesAndSessionSwitch(t *testing.T) {
	e, mainB, _, _ := setupRichShell(t)
	tmp := t.TempDir()
	imgPath := filepath.Join(tmp, "ui.png")
	pdfPath := filepath.Join(tmp, "spec.pdf")
	if err := os.WriteFile(imgPath, makeTestPNG(t, 16, 16), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pdfPath, []byte("pdf"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Attach files on Main session, switch to Side session and back -> pendingFiles preserved.
	e.s.AttachPaths([]string{pdfPath})
	e.s.startSideChat("Side", "")
	if len(e.s.chat.pendingFiles) != 0 {
		t.Fatalf("new side session should start with empty pendingFiles, got %+v", e.s.chat.pendingFiles)
	}
	e.s.switchSession(mainSessionID)
	if len(e.s.chat.pendingFiles) != 1 || e.s.chat.pendingFiles[0] != pdfPath {
		t.Fatalf("switching back to main session lost pendingFiles: %+v", e.s.chat.pendingFiles)
	}

	// Send with ONLY a file path (empty text) via Console IM Chat -> succeeds and delivers path in wire payload.
	e.s.consoleSendIM("")
	if len(e.s.chat.pendingFiles) != 0 {
		t.Fatalf("pendingFiles should clear after send")
	}
	waitUntil(t, 2*time.Second, func() bool {
		mainB.mu.Lock()
		defer mainB.mu.Unlock()
		return len(mainB.prompts) == 1
	}, "file-only prompt delivered")
	mainB.mu.Lock()
	gotWire := mainB.prompts[0]
	mainB.mu.Unlock()
	if !strings.Contains(gotWire, "[attached_files]") || !strings.Contains(gotWire, pdfPath) {
		t.Fatalf("expected [attached_files] with %q in wire prompt, got %q", pdfPath, gotWire)
	}
	m := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	if strings.Contains(m.text, pdfPath) || strings.Contains(m.text, "📎") || len(m.parts) != 1 || m.parts[0].Kind != "file" || m.parts[0].Name != "spec.pdf" || strings.Count(gotWire, pdfPath) != 1 {
		t.Fatalf("expected one file card and a wire-only path, got %q %+v wire=%q", m.text, m.parts, gotWire)
	}
	e.s.chat.running = false

	// Attach both an image and a file, then send via Lite mode (`liteSubmit`) with empty text.
	e.s.AttachPaths([]string{imgPath, pdfPath})
	e.s.chat.input = ""
	e.s.liteSubmit(true)
	if e.s.hasPendingAttachments() {
		t.Fatalf("expected all pending attachments cleared after liteSubmit")
	}
	waitUntil(t, 2*time.Second, func() bool {
		mainB.mu.Lock()
		defer mainB.mu.Unlock()
		return len(mainB.promptImgs) == 1 && len(mainB.prompts) == 2
	}, "image+file prompt delivered via PromptWithImages")
	mainB.mu.Lock()
	wire2 := mainB.prompts[1]
	imgs2 := mainB.promptImgs[0]
	mainB.mu.Unlock()
	if len(imgs2) != 1 || imgs2[0].FilePath != imgPath || imgs2[0].MimeType != "image/png" {
		t.Fatalf("expected image forwarded directly to model, got %+v", imgs2)
	}
	if !strings.Contains(wire2, "[attached_files]") || !strings.Contains(wire2, pdfPath) || !strings.Contains(wire2, imgPath) {
		t.Fatalf("expected both file location and image path context in wire2, got %q", wire2)
	}
}
