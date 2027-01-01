package shell

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/artifact/preview"
	"agentlite/internal/theme"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

// One grant and origin per live preview. Nothing from the module runtime
// (including its sessions, bootstrap scripts or bridge) is in this path.
type artifactWebView struct {
	*webAnnotations
	bounds            ui.Element
	server            *preview.PreviewServer
	win               *mygo.Window
	view              *mygo.WebView
	baseURL           string
	pdfPage           int
	source            *artifactSnapshot
	version           uint64
	dark              bool
	slide             int
	failed            *ui.Signal[bool]
	mountGen          uint64
	loadGen           uint64
	watchActive       bool
	scrollWatchActive bool
	promptWatchActive bool
	inlineDeliveryID  string
	inlineRevisionID  string
	inlineSessionID   string
	inlineEpoch       uint64
	inlineLastSeq     uint64
	inlineShell       *Shell
	testCapture       func() ([]byte, error)
	lastSelText       string
	lastSelAt         time.Time
	off               func()
}

type artifactGranter interface {
	Grant(string, []byte, time.Duration) (string, error)
	GrantHTMLDocument(string, time.Duration) (string, error)
}

func artifactGrant(p artifactGranter, kind, title string, x *artifactSnapshot) (string, error) {
	return artifactGrantThemed(p, kind, title, x, theme.IsDark())
}

func artifactGrantThemed(p artifactGranter, kind, title string, x *artifactSnapshot, dark bool) (string, error) {
	return artifactGrantPage(p, kind, title, x, dark, 0)
}

func artifactGrantPage(p artifactGranter, kind, title string, x *artifactSnapshot, dark bool, slide int) (string, error) {
	const ttl = 10 * time.Minute
	// Older embedders accept only the canonical wrapped HTML grant.
	explicit, ok := p.(interface {
		GrantStaticDocument(string, time.Duration) (string, error)
		GrantInteractiveHTML(string, time.Duration) (string, error)
	})
	static := func(doc string, err error) (string, error) {
		if err != nil {
			return "", err
		}
		if ok {
			return explicit.GrantStaticDocument(doc, ttl)
		}
		return p.GrantHTMLDocument(doc, ttl)
	}
	switch kind {
	case "pdf":
		return p.Grant("application/pdf", x.raw, ttl)
	case "docx":
		return static(preview.RenderDOCXHTML(x.office.document, title, dark))
	case "pptx":
		if slide < 0 || slide >= len(x.office.slides) {
			return "", artifact.ErrInvalid
		}
		return static(preview.RenderSlideHTML(x.office.slides[slide], dark))
	case "svg":
		return static(preview.TrustedShellHTMLThemed(kind, title, x.buffer.String(), dark), nil)
	case "mermaid":
		g, ok := safeParseMermaidGraph(x.buffer.String())
		if !ok {
			return static(preview.TrustedShellHTMLThemed("text", title, x.buffer.String(), dark), nil)
		}
		return static(preview.TrustedShellHTMLThemed("svg", title, buildMermaidSVG(g, dark), dark), nil)
	default:
		if ok {
			return explicit.GrantInteractiveHTML(x.buffer.String(), ttl)
		}
		return p.GrantHTMLDocument(preview.UntrustedSandboxHTML(x.buffer.String()), ttl)
	}
}

func artifactWebOptions(url string) mygo.WebViewOptions {
	return mygo.WebViewOptions{URL: url, Page: mygo.PageOptions{Untrusted: true, Session: mygo.NewEphemeralSession()}}
}

func (h *artifactHost) closeWeb() {
	w := h.web
	if w == nil {
		return
	}
	h.web = nil
	if w.off != nil {
		w.off()
	}
	if w.view != nil && !w.view.IsDestroyed() {
		w.view.Destroy()
	}
	if w.server != nil {
		_ = w.server.Close()
	}
	if w.inlineShell != nil && w.inlineDeliveryID != "" {
		artID := ""
		if h.doc != nil {
			artID = h.doc.meta.ID
		}
		w.inlineShell.notifyExpandedWidgetPreviewClosed(w.inlineSessionID, artID, w.inlineRevisionID)
	}
}

// A Dynamic rebuild may mount the same WebView before or after cleanup
// of the previous component. Only the newest mount can release ownership.
func (h *artifactHost) mountWeb() func() {
	w := h.web
	w.mountGen++
	myGen := w.mountGen
	return func() {
		if h.web == w && w.mountGen == myGen {
			h.closeWeb()
			if w.webAnnotations != nil && h.doc.host == h {
				h.web = &artifactWebView{webAnnotations: w.webAnnotations}
			}
		}
	}
}

func (s *Shell) artifactWebTooLarge(h *artifactHost) {
	h.closeWeb()
	fine(s.tr("文件或生成的预览超过 32 MiB，无法在此预览。", "The file or generated preview exceeds the 32 MiB preview limit."))
	if d := h.doc; d.kind == "html" || d.kind == "svg" {
		mini("av-source", s.tr("查看源码", "View source")).Disabled(d.current().buffer == nil).OnClick(func() { h.mode = "code"; s.invalidateArtifactHost(h) })
		mini("av-reveal", s.tr("在 "+s.fileManagerName()+" 中显示", "Reveal file")).OnClick(func() { s.revealArtifactFile(d) })
		return
	}
	mini("av-external", s.tr("用系统默认应用打开", "Open with default app")).OnClick(func() { s.openArtifactExternal(h.doc) })
}

func (s *Shell) renderArtifactWeb(h *artifactHost) bool {
	if s.panel == nil || h.win == nil || !mygo.WebViewAvailable() {
		return false
	}
	d, x := h.doc, h.doc.current()
	if (d.kind == "svg" || d.kind == "mermaid" || d.kind == "html") && x.buffer == nil {
		return false
	}
	var version uint64
	if x.buffer != nil {
		version = x.buffer.Version()
	}
	dark := theme.IsDark()
	var marks *webAnnotations
	if h.web != nil {
		marks = h.web.webAnnotations
	}
	if w := h.web; w != nil && w.view != nil && (w.win != h.win || w.source != x || w.slide != h.slide || w.version != version || w.dark != dark || w.view.IsDestroyed()) {
		h.closeWeb()
	}
	if h.web == nil || h.web.view == nil {
		p, err := preview.Start()
		if err != nil {
			return false
		}
		targetSessID := d.session
		trustedWidget := s.isTrustedInteractiveWidgetDoc(d)
		inlineDelID, inlineEpoch, initModel, initPriv := s.resolveExpandedInlineWidgetGrant(d, x)
		var url string
		if inlineDelID != "" && x.buffer != nil {
			url, err = p.GrantInlineWidget(preview.InlineWidgetGrantOptions{
				Source:           x.buffer.String(),
				Title:            d.meta.Title,
				Dark:             dark,
				Expanded:         true,
				InitialModelJSON: initModel,
				InitialPrivJSON:  initPriv,
				Epoch:            inlineEpoch,
			})
		} else {
			if trustedWidget {
				p.SetPromptHandler(func(prompt string) error {
					s.onMain(func() {
						s.handleInteractiveWidgetPrompt(targetSessID, d.meta.Title, prompt, "")
					})
					return nil
				})
			}
			url, err = artifactGrantPage(p, d.kind, d.meta.Title, x, dark, h.slide)
		}
		if err != nil {
			_ = p.Close()
			if errors.Is(err, preview.ErrResourceTooLarge) {
				s.artifactWebTooLarge(h)
				return true
			}
			return false
		}
		launchURL := url
		initPage := 1
		if d.kind == "pdf" {
			if pn := h.annotationPage(); pn > 1 {
				initPage = pn
				launchURL = fmt.Sprintf("%s#page=%d", url, pn)
			}
		}
		v, err := h.win.NewWebView(artifactWebOptions(launchURL))
		if err != nil {
			_ = p.Close()
			return false
		}
		// Untrusted denies permissions, downloads, new windows and all bindings.
		// Also prevent replacing the document, allowing only same-document
		// fragment navigation (e.g. PDF #page=N) on this exact loopback grant.
		v.Page().OnWillNavigate(func(e *mygo.NavigateEvent) {
			if e.URL != url && !strings.HasPrefix(e.URL, url+"#") {
				e.PreventDefault()
			}
		})
		w := &artifactWebView{
			webAnnotations:   marks,
			server:           p,
			win:              h.win,
			view:             v,
			baseURL:          url,
			pdfPage:          initPage,
			source:           x,
			version:          version,
			dark:             dark,
			slide:            h.slide,
			failed:           ui.NewSignal(false),
			inlineDeliveryID: inlineDelID,
			inlineRevisionID: x.rev.ID,
			inlineSessionID:  targetSessID,
			inlineEpoch:      inlineEpoch,
			inlineShell:      s,
		}
		h.web = w
		failed := func() {
			if h.web == w {
				w.failed.Set(true)
			}
		}
		v.Page().OnDidFailLoad(func(err *mygo.LoadError) {
			if err.URL == url || err.URL == launchURL || err.URL == "" {
				failed()
			}
		})
		v.Page().OnRenderProcessGone(func(string) { failed() })
		if marks != nil {
			v.Page().OnDidFinishLoad(func() {
				if h.web != w {
					return
				}
				w.loadGen++
				w.watchActive = false
				w.scrollWatchActive = false
				w.promptWatchActive = false
				marks.scrollX, marks.scrollY = 0, 0
				marks.repaint()
				s.watchWebSelection(h, w)
				s.watchWebViewport(h, w)
				if inlineDelID != "" {
					s.watchExpandedInlineWidgetEvents(h, w, targetSessID, d.meta.Title)
				} else if trustedWidget {
					s.watchPreviewWidgetPrompts(h, w, targetSessID, d.meta.Title)
				}
			})
			// Only arm immediately if the real document already finished loading
			// before OnDidFinishLoad was registered; never arm against about:blank.
			if cur := v.Page().URL(); !v.Page().IsLoading() && (cur == url || strings.HasPrefix(cur, url+"#")) {
				w.loadGen++
				s.watchWebSelection(h, w)
				s.watchWebViewport(h, w)
				if inlineDelID != "" {
					s.watchExpandedInlineWidgetEvents(h, w, targetSessID, d.meta.Title)
				} else if trustedWidget {
					s.watchPreviewWidgetPrompts(h, w, targetSessID, d.meta.Title)
				}
			}
		}
		w.off = h.win.OnClosed(func() {
			if h.web == w {
				h.closeWeb()
			}
		})
		if h.zoom != 1 {
			v.Page().SetZoomFactor(h.zoom)
		}
	}
	w := h.web
	release := h.mountWeb()
	ctx := ui.Current()
	ui.OnCleanup(func() { ctx.Post(release) })
	ui.Dynamic(func() {
		if w.failed.Get() {
			fine(s.tr("预览加载失败", "Preview failed to load"))
			mini("av-retry-web", s.tr("重试", "Retry")).OnClick(func() { h.closeWeb(); s.invalidateArtifactHost(h) })
			return
		}
		w.bounds = ui.WebView(w.view).Key(fmt.Sprintf("artifact-browser-%s-%d", d.meta.ID, h.slide)).Style(artifactFill())
	})
	return true
}

func (s *Shell) revealArtifactFile(d *artifactDocState) {
	if s.panel == nil || d.session != s.activeSessID() {
		return
	}
	x := d.current()
	s.revealPart(agent.MessagePart{ArtifactID: d.meta.ID, RevisionID: x.rev.ID, AssetID: x.rev.BlobHash, Name: d.meta.Title})
}

// Use fixed document extensions only. Never execute an arbitrary delivered
// filename or hand the content-addressed file itself to an external app.
func (s *Shell) openArtifactExternal(d *artifactDocState) {
	if s.panel == nil || d.session != s.activeSessID() {
		return
	}
	x := d.current()
	switch d.kind {
	case "pdf", "docx":
	default:
		s.revealArtifactFile(d)
		return
	}
	name := "preview." + d.kind
	raw := x.raw
	if x.buffer != nil && x.buffer.Modified() {
		raw = []byte(x.buffer.String())
	}
	go func() {
		dir, err := os.MkdirTemp("", "agent-lite-preview-*")
		path := filepath.Join(dir, name)
		if err == nil {
			err = os.WriteFile(path, raw, 0600)
		}
		s.onMainNoInv(func() {
			if err == nil && d.session == s.activeSessID() {
				err = mygo.Shell.OpenPath(path)
			}
			if err != nil {
				s.consoleToast(err.Error())
			}
		})
	}()
}

// PDF validation is deliberately shallow. Page numbers are supplied by
// reviewers, never inferred by counting tokens in arbitrary PDF streams.
func checkArtifactPDF(raw []byte) error {
	malformed := errors.New("Malformed or incomplete PDF")
	if len(raw) < 9 || !bytes.HasPrefix(raw, []byte("%PDF-")) || raw[6] != '.' || raw[5] < '1' || raw[5] > '2' || raw[7] < '0' || raw[7] > '9' {
		return malformed
	}
	tail := raw[max(0, len(raw)-65536):]
	if i := bytes.LastIndex(tail, []byte("/Encrypt")); i >= 0 {
		v := tail[i+8:]
		if len(v) == 0 || bytes.ContainsAny(v[:1], " \t\n\r/<") {
			return errors.New("Encrypted PDF · Unlock the document before previewing")
		}
	}
	end := bytes.LastIndex(tail, []byte("%%EOF"))
	if end < 0 {
		return malformed
	}
	start := bytes.LastIndex(tail[:end], []byte("startxref"))
	if start < 0 {
		return malformed
	}
	offset, err := strconv.Atoi(string(bytes.TrimSpace(tail[start+9 : end])))
	if err != nil || offset <= 0 || offset >= len(raw) || !bytes.Contains(raw, []byte(" obj")) {
		return malformed
	}
	return nil
}

func (s *Shell) artifactWebToolbar(h *artifactHost, tier int) {
	if h.zoom <= 0 {
		h.zoom = 1
	}
	zoom := ui.NewSignal(int(h.zoom*100 + .5))
	change := func(n int) {
		if n == 0 {
			zoom.Set(100)
		} else {
			zoom.Set(max(50, min(300, zoom.Peek()+n)))
		}
		h.zoom = float64(zoom.Peek()) / 100
		if w := h.web; w != nil {
			if w.view != nil && !w.view.IsDestroyed() {
				w.view.Page().SetZoomFactor(h.zoom)
				s.syncWebViewportOnce(h, w)
			}
			if w.webAnnotations != nil {
				w.webAnnotations.repaint()
			}
		}
	}
	d := h.doc
	showText := tier == 0
	if tier < 2 && (d.kind != "pptx" || showText) {
		artifactIconTool("web-zoom-minus", "−", "", s.tr("缩小", "Zoom out"), lucide.Minus(), false, false).OnClick(func() { change(-10) })
		ui.Dynamic(func() {
			artifactTool("web-reset", fmt.Sprintf("%d%%", zoom.Get())).Tooltip(s.tr("重置缩放", "Reset zoom")).OnClick(func() { change(0) })
		})
		artifactIconTool("web-zoom-plus", "+", "", s.tr("放大", "Zoom in"), lucide.Plus(), false, false).OnClick(func() { change(10) })
	}
	isOfficeOrPDF := d.kind == "pdf" || d.kind == "docx" || d.kind == "pptx" || d.kind == "mermaid"
	isLiveWeb := (d.kind == "html" || d.kind == "svg") && s.panel != nil && h.win != nil
	if !isOfficeOrPDF && !isLiveWeb {
		if tier == 2 {
			s.artifactActionOverflow("av-web-more", []artifactAction{
				{key: "zoom-in", label: "+", text: s.tr("放大", "Zoom in"), icon: lucide.Plus(), onClick: func(ui.Rect) { change(10) }},
				{key: "zoom-out", label: "−", text: s.tr("缩小", "Zoom out"), icon: lucide.Minus(), onClick: func(ui.Rect) { change(-10) }},
				{key: "zoom-reset", label: "100%", text: s.tr("重置缩放", "Reset zoom"), icon: lucide.RefreshCw(), onClick: func(ui.Rect) { change(0) }},
			})
		}
		return
	}
	m := h.annotationState()
	markLabel := s.tr("划区批注", "Mark area")
	selLabel := s.tr("批注选区", "Comment selection")
	toggleMark := func() {
		s.dismissSelectionComment(true)
		m.markMode.Set(!m.markMode.Peek())
	}
	commentSel := func(r ui.Rect) {
		s.commentWebSelection(h, r)
	}

	if tier == 2 {
		// Narrow (<300px): keep primary mark-area icon visible + collapse remaining actions into vertical "..." menu
		ui.Dynamic(func() {
			artifactIconTool("web-mark", markLabel, markLabel, markLabel, lucide.Highlighter(), false, m.markMode.Get()).OnClick(toggleMark)
		})
		overflow := []artifactAction{
			{key: "web-selection", label: selLabel, text: selLabel, icon: lucide.Quote(), onClick: commentSel},
			{key: "web-zoom-plus", label: "+", text: s.tr("放大", "Zoom in"), icon: lucide.Plus(), onClick: func(ui.Rect) { change(10) }},
			{key: "web-zoom-minus", label: "−", text: s.tr("缩小", "Zoom out"), icon: lucide.Minus(), onClick: func(ui.Rect) { change(-10) }},
			{key: "web-reset", label: "100%", text: s.tr("重置缩放", "Reset zoom"), icon: lucide.RefreshCw(), onClick: func(ui.Rect) { change(0) }},
		}
		if d.kind == "pdf" {
			n := h.annotationPage()
			pageLbl := fmt.Sprintf(s.tr("第 %d 页批注", "Comment Page %d"), n)
			overflow = append([]artifactAction{{
				key: "av-page-comment", label: pageLbl, text: pageLbl, icon: lucide.MessageSquarePlus(),
				disabled: func() bool { return h.annotationPage() == 0 },
				onClick: func(r ui.Rect) {
					pn := h.annotationPage()
					if pn == 0 {
						return
					}
					s.jumpPDFPage(h, pn)
					a := artifact.Anchor{Type: "pdf", Data: map[string]any{"page": pn}}
					s.inlineArtifactComment(h, artifactSelection(d, d.current(), a, "pdf", artifactAnchorLabel(a), "", r))
				},
			}}, overflow...)
		}
		s.artifactActionOverflow("av-web-more", overflow)
		ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyM, func() { commentSel(ui.Rect{}) })
		return
	}

	if d.kind == "pdf" {
		commitPage := func(force bool) {
			n := h.annotationPage()
			if n == 0 {
				fallback := 1
				if h.web != nil && h.web.pdfPage > 0 {
					fallback = h.web.pdfPage
				}
				h.page.Set(strconv.Itoa(fallback))
				n = fallback
			}
			if !force && h.web != nil && h.web.pdfPage == n {
				return
			}
			s.jumpPDFPage(h, n)
		}
		ui.Dynamic(func() {
			_ = h.page.Get()
			cur := h.annotationPage()
			artifactIconTool("av-page-prev", s.tr("上一页", "Previous page"), "", s.tr("上一页", "Previous page"), lucide.ChevronLeft(), false, false).
				Disabled(cur <= 1).OnClick(func() { s.jumpPDFPage(h, max(1, h.annotationPage()-1)) })
		})
		pageIn := ui.TextInput(h.page).OnSubmit(func() { commitPage(true) }).Key("av-page").Label("Page number").
			Style(fieldStyle(), style.Width(32), style.MinWidth(30), style.MinHeight(23), style.Height(23), style.Padding(1, 3), style.FontFeatures("tnum"))
		pageIn.OnFocusLeave(func() { commitPage(false) })
		ui.Dynamic(func() {
			_ = h.page.Get()
			artifactIconTool("av-page-next", s.tr("下一页", "Next page"), "", s.tr("下一页", "Next page"), lucide.ChevronRight(), false, false).
				OnClick(func() { s.jumpPDFPage(h, max(1, h.annotationPage())+1) })
		})
		ui.Dynamic(func() {
			_ = h.page.Get()
			n := h.annotationPage()
			label := fmt.Sprintf(s.tr("第 %d 页批注", "Comment Page %d"), n)
			button := artifactIconTool("av-page-comment", label, "", label, lucide.MessageSquarePlus(), false, false).Disabled(n == 0)
			button.OnClick(func() {
				s.jumpPDFPage(h, n)
				a := artifact.Anchor{Type: "pdf", Data: map[string]any{"page": n}}
				s.inlineArtifactComment(h, artifactSelection(d, d.current(), a, "pdf", artifactAnchorLabel(a), "", button.Bounds()))
			})
		})
		artifactIconTool("av-pdf-ocr", "OCR", "OCR", s.tr("Apple Vision 提取本页扫描文字", "Extract scanned text via Apple Vision"), lucide.ScanText(), showText, false).OnClick(func() {
			s.ocrCurrentArtifactWebViewPage(h)
		})
	}
	ui.Dynamic(func() {
		artifactIconTool("web-mark", markLabel, markLabel, markLabel, lucide.Highlighter(), showText, m.markMode.Get()).OnClick(toggleMark)
	})
	ui.Show(m.markMode, func() {
		for _, tool := range []string{"rect", "pen", "pin"} {
			tool := tool
			label, ico := s.tr("框选", "Box"), lucide.Square()
			switch tool {
			case "pen":
				label, ico = s.tr("划线", "Pen"), lucide.PenTool()
			case "pin":
				label, ico = s.tr("多点锚定", "Pin"), lucide.MapPin()
			}
			ui.Dynamic(func() {
				artifactIconTool("web-"+tool, label, label, label, ico, showText, m.markTool.Get() == tool).OnClick(func() { m.markTool.Set(tool) })
			})
		}
		clearLbl := s.tr("清空", "Clear")
		artifactIconTool("web-clear", clearLbl, clearLbl, clearLbl, lucide.Trash(), showText, false).OnClick(func() {
			s.dismissSelectionComment(true)
			page := h.annotationPage()
			m.clearPageMarks(page)
		})
	})
	button := artifactIconTool("web-selection", selLabel, selLabel, selLabel+" · ⌘⌥M / Ctrl+Alt+M", lucide.Quote(), showText, false)
	request := func() { commentSel(button.Bounds()) }
	button.OnClick(request)
	ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyM, request)
}

// webViewportState captures the live CSS scroll offset and zoom factor of a
// preview document so area annotations remain anchored to document content
// across zoom changes (75% / 100% / 150%) and scrolling.
type webViewportState struct {
	ScrollX float64
	ScrollY float64
	Zoom    float64
}

func (v webViewportState) effectiveZoom() float64 {
	if v.Zoom <= 0 {
		return 1
	}
	return v.Zoom
}

func dipToDocPoint(localX, localY float32, vp webViewportState) [2]float64 {
	z := vp.effectiveZoom()
	return [2]float64{
		vp.ScrollX + float64(localX)/z,
		vp.ScrollY + float64(localY)/z,
	}
}

func docToDIPPoint(pt [2]float64, vp webViewportState) [2]float32 {
	z := vp.effectiveZoom()
	return [2]float32{
		float32((pt[0] - vp.ScrollX) * z),
		float32((pt[1] - vp.ScrollY) * z),
	}
}

// Owned by h.web, independent of the native view that is replaced for
// each slide. Marks store zoom- and scroll-invariant document CSS coordinates.
type webAnnotations struct {
	sourceSnapshot *artifactSnapshot
	markMode       *ui.Signal[bool]
	markTool       *ui.Signal[string]
	marksRev       *ui.Signal[uint64]
	pinDrafts      map[string]*ui.Signal[string]
	pinSummary     *ui.Signal[string]
	keepLayer      *ui.Signal[bool]
	busy           *ui.Signal[bool]
	status         *ui.Signal[string]
	pageMarks      []*webPageMark
	scrollX        float64
	scrollY        float64
	overlay        ui.Element
	passiveHost    ui.Element
}

func (m *webAnnotations) changed() {
	if m == nil {
		return
	}
	if m.marksRev != nil {
		m.marksRev.Set(m.marksRev.Peek() + 1)
	}
	m.repaint()
}

func (m *webAnnotations) pinDraft(a *webPageMark) *ui.Signal[string] {
	if m.pinDrafts == nil {
		m.pinDrafts = make(map[string]*ui.Signal[string])
	}
	if sig, ok := m.pinDrafts[a.ID]; ok {
		return sig
	}
	sig := ui.NewSignal(a.Comment)
	m.pinDrafts[a.ID] = sig
	return sig
}

func (m *webAnnotations) syncPinDrafts() {
	if m == nil || m.pinDrafts == nil {
		return
	}
	for _, a := range m.pageMarks {
		if sig, ok := m.pinDrafts[a.ID]; ok {
			a.Comment = sig.Peek()
		}
	}
}

func (m *webAnnotations) pagePins(page int) []*webPageMark {
	if m == nil {
		return nil
	}
	var out []*webPageMark
	for _, a := range m.pageMarks {
		if a.page == page && a.Kind == "pin" {
			out = append(out, a)
		}
	}
	return out
}

func (m *webAnnotations) clearPageMarks(page int) {
	if m == nil {
		return
	}
	for _, a := range m.pageMarks {
		if a.page == page && m.pinDrafts != nil {
			delete(m.pinDrafts, a.ID)
		}
	}
	m.pageMarks = slices.DeleteFunc(m.pageMarks, func(a *webPageMark) bool { return a.page == page })
	if m.status != nil {
		m.status.Set("")
	}
	m.changed()
}

func (m *webAnnotations) repaint() {
	if m == nil {
		return
	}
	if m.overlay.Valid() {
		m.overlay.Repaint()
	}
	if m.passiveHost.Valid() {
		m.passiveHost.Repaint()
	}
}

type webPageMark struct {
	artifact.ImageAnnotation
	page      int
	docPoints [][2]float64
}

func newWebPageMark(page int, kind string, localX, localY float32, b ui.Rect, vp webViewportState) *webPageMark {
	normPt := normalizedPoint(ui.Rect{W: b.W, H: b.H}, localX, localY)
	docPt := dipToDocPoint(localX, localY, vp)
	return &webPageMark{
		page:      page,
		docPoints: [][2]float64{docPt, docPt},
		ImageAnnotation: artifact.ImageAnnotation{
			Kind:   kind,
			Color:  "blue",
			Points: []artifact.NormalizedPoint{normPt, normPt},
		},
	}
}

func (a *webPageMark) extend(localX, localY float32, b ui.Rect, vp webViewportState) {
	normPt := normalizedPoint(ui.Rect{W: b.W, H: b.H}, localX, localY)
	extendMark(&a.ImageAnnotation, normPt)
	docPt := dipToDocPoint(localX, localY, vp)
	if a.Kind != "brush" {
		if len(a.docPoints) < 2 {
			a.docPoints = [][2]float64{docPt, docPt}
		} else {
			a.docPoints[1] = docPt
		}
	} else if len(a.docPoints) == 0 || docPt != a.docPoints[len(a.docPoints)-1] {
		a.docPoints = append(a.docPoints, docPt)
	}
}

func (a *webPageMark) spanDIP(vp webViewportState) float64 {
	if len(a.docPoints) < 2 {
		return 0
	}
	p0 := docToDIPPoint(a.docPoints[0], vp)
	loX, hiX := float64(p0[0]), float64(p0[0])
	loY, hiY := float64(p0[1]), float64(p0[1])
	for _, dp := range a.docPoints[1:] {
		p := docToDIPPoint(dp, vp)
		loX, hiX = min(loX, float64(p[0])), max(hiX, float64(p[0]))
		loY, hiY = min(loY, float64(p[1])), max(hiY, float64(p[1]))
	}
	return max(hiX-loX, hiY-loY)
}

// projectToViewport projects a document-anchored mark onto the current viewport
// dimensions (w, h in DIPs) at curVP. Marks scrolled completely outside the
// visible viewport return ok=false.
func (a *webPageMark) projectToViewport(w, h float32, curVP webViewportState) (artifact.ImageAnnotation, bool) {
	if w <= 0 || h <= 0 {
		return a.ImageAnnotation, false
	}
	minPts := 2
	if a.Kind == "pin" {
		minPts = 1
	}
	if len(a.docPoints) < minPts {
		return a.ImageAnnotation, len(a.Points) >= minPts
	}
	pts := make([]artifact.NormalizedPoint, len(a.docPoints))
	minX, minY := float32(math.MaxFloat32), float32(math.MaxFloat32)
	maxX, maxY := float32(-math.MaxFloat32), float32(-math.MaxFloat32)
	for i, dp := range a.docPoints {
		dip := docToDIPPoint(dp, curVP)
		minX, maxX = min(minX, dip[0]), max(maxX, dip[0])
		minY, maxY = min(minY, dip[1]), max(maxY, dip[1])
		pts[i] = artifact.NormalizedPoint{
			X: float64(dip[0]) / float64(w),
			Y: float64(dip[1]) / float64(h),
		}
	}
	const margin = 24
	if maxX < -margin || minX > w+margin || maxY < -margin || minY > h+margin {
		return artifact.ImageAnnotation{}, false
	}
	out := a.ImageAnnotation
	out.Points = pts
	return out, true
}

func (h *artifactHost) currentWebViewport() webViewportState {
	z := h.zoom
	if z <= 0 {
		z = 1
	}
	var sx, sy float64
	if h.web != nil && h.web.webAnnotations != nil {
		sx = h.web.webAnnotations.scrollX
		sy = h.web.webAnnotations.scrollY
	}
	return webViewportState{ScrollX: sx, ScrollY: sy, Zoom: z}
}

func (h *artifactHost) annotationState() *webAnnotations {
	if h.web == nil {
		h.web = &artifactWebView{}
	}
	if m := h.web.webAnnotations; m == nil || m.sourceSnapshot != h.doc.current() {
		h.web.webAnnotations = &webAnnotations{
			sourceSnapshot: h.doc.current(),
			markMode:       ui.NewSignal(false),
			markTool:       ui.NewSignal("rect"),
			marksRev:       ui.NewSignal[uint64](0),
			pinDrafts:      make(map[string]*ui.Signal[string]),
			pinSummary:     ui.NewSignal(""),
			keepLayer:      ui.NewSignal(false),
			busy:           ui.NewSignal(false),
			status:         ui.NewSignal(""),
		}
	}
	if h.doc.kind == "pdf" && h.page == nil {
		h.page = ui.NewSignal("1")
	}
	return h.web.webAnnotations
}

func (s *Shell) jumpPDFPage(h *artifactHost, n int) {
	if h == nil || h.doc == nil || h.doc.kind != "pdf" || n < 1 {
		return
	}
	if h.page != nil {
		txt := strconv.Itoa(n)
		if strings.TrimSpace(h.page.Peek()) != txt {
			h.page.Set(txt)
		}
	}
	w := h.web
	if w == nil || w.view == nil || w.view.IsDestroyed() || w.baseURL == "" {
		return
	}
	target := fmt.Sprintf("%s#page=%d", w.baseURL, n)
	w.pdfPage = n
	_ = w.view.Page().LoadURL(target)
	if h.zoom != 1 {
		w.view.Page().SetZoomFactor(h.zoom)
	}
}

func (h *artifactHost) annotationPage() int {
	if h.doc.kind == "pptx" {
		return h.slide + 1
	}
	if h.doc.kind == "pdf" && h.page != nil {
		n, err := strconv.Atoi(strings.TrimSpace(h.page.Peek()))
		if err != nil || n < 1 || n > 999999 {
			return 0
		}
		return n
	}
	return 1
}

func (h *artifactHost) pageSelection(page int, quote string, r ui.Rect) SelectionAnchor {
	d := h.doc
	a := artifact.Anchor{Type: d.kind, Quote: quote, Data: map[string]any{}}
	var location string
	switch d.kind {
	case "pptx":
		a.Data["slide"] = page
		location = fmt.Sprintf("Slide %d", page)
	case "pdf":
		if page > 0 {
			a.Data["page"] = page
			location = fmt.Sprintf("Page %d", page)
		}
	}
	return artifactSelection(d, d.current(), a, d.kind, location, quote, r)
}

// webSelectionAnchor places the selection popover cleanly above the WKWebView
// so the native macOS WebView NSView never occludes the MyGo GPU popover.
func (w *artifactWebView) selectionPopoverRect(fallback ui.Rect, relX float32, zoom float64) ui.Rect {
	if w != nil && w.bounds.Valid() {
		b := w.bounds.Bounds()
		if !b.Empty() {
			x := b.X + b.W/2
			if relX > 0 {
				x = min(max(b.X+24, b.X+relX*float32(zoom)), b.X+b.W-24)
			} else if !fallback.Empty() {
				x = min(max(b.X+24, fallback.X+fallback.W/2), b.X+b.W-24)
			}
			return ui.Rect{X: x, Y: max(12, b.Y-4), W: 1, H: 1}
		}
	}
	return fallback
}

func (s *Shell) commentWebSelection(h *artifactHost, rect ui.Rect) {
	w, x, page := h.web, h.doc.current(), h.annotationPage()
	empty := func() {
		s.consoleToast(s.tr("请先在文档中划选文字，或开启「划区批注」直接框选划线", "Select text first, or use Mark area to draw a box or line."))
	}
	if w == nil || w.view == nil || w.view.IsDestroyed() {
		empty()
		return
	}
	cachedText := ""
	if strings.TrimSpace(w.lastSelText) != "" && time.Since(w.lastSelAt) < 2*time.Minute {
		cachedText = strings.TrimSpace(w.lastSelText)
	}
	go func() {
		// Read live selection first; if clicking the native toolbar button stole
		// focus from WKWebView and cleared window.getSelection(), fall back to
		// the JS-cached selection captured on selectionchange/mouseup.
		text, err := mygo.EvalAs[string](w.view.Page(), `(() => {
			const live = window.getSelection ? String(window.getSelection()).trim() : '';
			if (live) return live;
			const last = window.__alLastSel;
			if (last && last.Text && (Date.now() - (last.At || 0)) < 120000) return String(last.Text).trim();
			return '';
		})()`)
		s.onMainNoInv(func() {
			if h.web != w || h.doc.host != h || h.doc.current() != x || h.doc.session != s.activeSessID() || !w.bounds.Valid() || page != h.annotationPage() {
				return
			}
			chosen := strings.TrimSpace(text)
			if err != nil || chosen == "" {
				chosen = cachedText
			}
			if chosen == "" {
				empty()
				return
			}
			w.lastSelText = chosen
			w.lastSelAt = time.Now()
			s.dismissSelectionComment(true)
			s.openInlineCommentInput(h.pageSelection(page, chosen, w.selectionPopoverRect(rect, 0, h.zoom)))
		})
	}()
}

func (s *Shell) artifactPage(h *artifactHost, fallback func()) {
	m := h.annotationState()
	ui.Row().Style(artifactFill(), style.Align(style.Stretch), style.Overflow(style.Clip)).Children(func() {
		col := ui.Column().Style(style.Grow(1), style.MinWidth(0), style.MinHeight(0), style.Height(style.Fill), style.Overflow(style.Clip))
		m.passiveHost = col
		col.DrawOver(func(p *ui.Painter, r ui.Rect) {
			if m.markMode.Peek() {
				return
			}
			page := h.annotationPage()
			vp := h.currentWebViewport()
			for _, a := range m.pageMarks {
				if a.page == page {
					if proj, ok := a.projectToViewport(r.W, r.H, vp); ok {
						paintAnnotation(p, r, proj)
					}
				}
			}
		}).Children(func() {
			if !s.renderArtifactWeb(h) {
				fallback()
			}
			ui.Dynamic(func() {
				if h.page != nil {
					_ = h.page.Get()
				}
				page := h.annotationPage()
				if !m.markMode.Get() {
					return
				}
				s.webDrawingOverlay(h, m, page)
			})
		})
		s.renderWebPinPanel(h, m)
	})
}

func clamp01(v float64) float64 {
	if math.IsNaN(v) || v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

func (s *Shell) renderWebPinPanel(h *artifactHost, m *webAnnotations) {
	ui.Dynamic(func() {
		if h.page != nil {
			_ = h.page.Get()
		}
		_ = m.marksRev.Get()
		page := h.annotationPage()
		pins := m.pagePins(page)
		if len(pins) == 0 {
			return
		}
		lk := curLook()
		ui.Column().Key("web-pin-panel").Style(
			style.Width(252), style.NoShrink(true), style.Height(style.Fill),
			style.Padding(10), style.Gap(8),
			style.Background(theme.SurfaceLow), style.BorderWidth(0, 0, 0, 1), style.BorderColor(lk.Divider),
		).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(s.tr("多点空间锚点", "Spatial Pins")).Style(
					style.FontSize(12.5), style.FontWeight(650), style.TextColor(theme.Ink), style.Grow(1),
				)
				statusPill(fmt.Sprintf("%d", len(pins)), theme.SurfaceHigh, theme.Ink2)
				mini("web-pin-clear-all", s.tr("清空", "Clear")).OnClick(func() {
					for _, p := range pins {
						delete(m.pinDrafts, p.ID)
					}
					m.pageMarks = slices.DeleteFunc(m.pageMarks, func(a *webPageMark) bool {
						return a.page == page && a.Kind == "pin"
					})
					m.status.Set("")
					m.changed()
				})
			})
			fine(s.tr("点击文档继续打点，拖动锚点可调整位置。", "Click to drop more pins; drag any pin to reposition."))

			ui.ScrollView().Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Gap(8), style.Width(style.Fill)).Children(func() {
					for _, pin := range pins {
						pin := pin
						coord := ""
						if len(pin.docPoints) > 0 {
							coord = fmt.Sprintf("(%.0f, %.0f)", pin.docPoints[0][0], pin.docPoints[0][1])
						} else if len(pin.Points) > 0 {
							coord = fmt.Sprintf("(%.0f%%, %.0f%%)", pin.Points[0].X*100, pin.Points[0].Y*100)
						}
						header := fmt.Sprintf("#%d · %s %s", pin.Number, s.tr("锚点", "Pin"), coord)
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
							ui.Text(header).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
							mini("del-web-pin-"+pin.ID, "×").OnClick(func() {
								delete(m.pinDrafts, pin.ID)
								if idx := slices.Index(m.pageMarks, pin); idx >= 0 {
									m.pageMarks = slices.Delete(m.pageMarks, idx, idx+1)
								}
								m.changed()
							})
						})
						v := m.pinDraft(pin)
						ui.TextArea(v).Lines(2, 4).
							Placeholder(s.tr("此处如何修改？", "Describe the change")).
							Label(fmt.Sprintf("Pin #%d instruction", pin.Number)).
							OnChange(func() { pin.Comment = v.Peek() }).
							Key("web-pin-note-" + pin.ID).
							Style(fieldStyle(), style.Width(style.Fill))
					}
				})
			})

			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8)).Children(func() {
				ui.Dynamic(func() {
					sw("web-pin-keep-layer", s.tr("下轮保留标注层", "Keep layer next round"), m.keepLayer.Get(), func(on bool) {
						m.keepLayer.Set(on)
					})
				})
				ui.Text(s.tr("下轮保留标注层", "Keep layer next round")).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
			})
			ui.TextArea(m.pinSummary).Lines(2, 3).Placeholder(s.tr("总体说明", "Overall instructions")).Key("web-pin-summary").Style(fieldStyle(), style.Width(style.Fill))
			ui.Dynamic(func() {
				if msg := strings.TrimSpace(m.status.Get()); msg != "" {
					fine(msg)
				}
			})
			lbl := fmt.Sprintf(s.tr("一次提交全部 %d 处锚点改动", "Submit all %d pin edits"), len(pins))
			primaryButton(lbl).Key("web-pin-submit-batch").Disabled(func() bool { return m.busy.Get() }).OnClick(func() {
				s.submitWebMultiPinBatch(h, m)
			})
		})
	})
}

type webPinPromptSpec struct {
	Number  int     `json:"number"`
	Kind    string  `json:"kind"`
	Page    int     `json:"page,omitempty"`
	DocX    float64 `json:"doc_x"`
	DocY    float64 `json:"doc_y"`
	XPct    float64 `json:"x_pct"`
	YPct    float64 `json:"y_pct"`
	Comment string  `json:"comment"`
}

func webMultiPinPrompt(d *artifactDocState, x *artifactSnapshot, page int, zoom float64, specs []webPinPromptSpec, summary string) string {
	var lines []string
	for _, sp := range specs {
		inst := strings.TrimSpace(sp.Comment)
		if inst == "" {
			inst = "(请优化此锚点位置)"
		}
		lines = append(lines, fmt.Sprintf("#%d (doc %.0f, %.0f · %.0f%%, %.0f%%) -> %s", sp.Number, sp.DocX, sp.DocY, sp.XPct, sp.YPct, inst))
	}
	payload := map[string]any{
		"artifact_id": d.meta.ID,
		"revision_id": x.rev.ID,
		"kind":        d.kind,
		"title":       d.meta.Title,
		"page":        page,
		"zoom":        zoom,
		"summary":     strings.TrimSpace(summary),
		"pins":        specs,
	}
	data, _ := json.Marshal(payload)
	var sb strings.Builder
	sb.WriteString("[multi-pin-edit]\n")
	sb.Write(data)
	sb.WriteString("\n[/multi-pin-edit]\n")
	fmt.Fprintf(&sb, "请按文档「%s」中编号空间锚点一次完成全部 %d 处改动：\n", d.meta.Title, len(specs))
	sb.WriteString(strings.Join(lines, "\n"))
	if sum := strings.TrimSpace(summary); sum != "" {
		sb.WriteString("\n总体要求：")
		sb.WriteString(sum)
	}
	return sb.String()
}

func (s *Shell) submitWebMultiPinBatch(h *artifactHost, m *webAnnotations) {
	if h == nil || h.doc == nil || m == nil || m.busy.Peek() {
		return
	}
	d := h.doc
	if d.session != "" && d.session != s.activeSessID() {
		return
	}
	if s.needsSetup() {
		m.status.Set(s.tr("请先完成设置", "Finish setup first"))
		return
	}
	m.syncPinDrafts()
	page := h.annotationPage()
	pins := m.pagePins(page)
	if len(pins) == 0 {
		return
	}
	x := d.current()
	vp := h.currentWebViewport()
	var ovBounds ui.Rect
	if m.overlay.Valid() {
		ovBounds = m.overlay.Bounds()
	}
	if ovBounds.W <= 0 || ovBounds.H <= 0 {
		if m.passiveHost.Valid() {
			ovBounds = m.passiveHost.Bounds()
		}
	}
	if ovBounds.W <= 0 || ovBounds.H <= 0 {
		ovBounds = ui.Rect{W: 800, H: 600}
	}

	specs := make([]webPinPromptSpec, 0, len(pins))
	persisted := make([]artifact.ImageAnnotation, 0, len(pins))
	visibleForCapture := make([]artifact.ImageAnnotation, 0, len(pins))
	for _, pin := range pins {
		var docX, docY float64
		if len(pin.docPoints) > 0 {
			docX, docY = pin.docPoints[0][0], pin.docPoints[0][1]
		}
		var normPt artifact.NormalizedPoint
		visible := false
		if proj, ok := pin.projectToViewport(ovBounds.W, ovBounds.H, vp); ok && len(proj.Points) > 0 {
			normPt = proj.Points[0]
			if normPt.X >= 0 && normPt.X <= 1 && normPt.Y >= 0 && normPt.Y <= 1 {
				visible = true
			}
		} else if len(pin.Points) > 0 {
			normPt = pin.Points[0]
		}
		clampedPt := artifact.NormalizedPoint{X: clamp01(normPt.X), Y: clamp01(normPt.Y)}
		pin.Points = []artifact.NormalizedPoint{clampedPt}

		ann := pin.ImageAnnotation
		ann.Comment = strings.TrimSpace(pin.Comment)
		ann.Points = []artifact.NormalizedPoint{clampedPt}
		persisted = append(persisted, ann)
		if visible {
			visibleForCapture = append(visibleForCapture, ann)
		}
		specs = append(specs, webPinPromptSpec{
			Number:  pin.Number,
			Kind:    "pin",
			Page:    page,
			DocX:    math.Round(docX*10) / 10,
			DocY:    math.Round(docY*10) / 10,
			XPct:    math.Round(clampedPt.X*1000) / 10,
			YPct:    math.Round(clampedPt.Y*1000) / 10,
			Comment: ann.Comment,
		})
	}

	summary := m.pinSummary.Peek()
	keep := m.keepLayer.Peek()
	prompt := webMultiPinPrompt(d, x, page, vp.effectiveZoom(), specs, summary)

	var captureFn func() ([]byte, error)
	if w := h.web; w != nil {
		if w.testCapture != nil {
			captureFn = w.testCapture
		} else if w.view != nil && !w.view.IsDestroyed() {
			view := w.view
			captureFn = view.CapturePage
		}
	}

	finalize := func(imgs []agent.ImageAttachment, saveErr error) {
		m.busy.Set(false)
		if saveErr != nil {
			m.status.Set(s.tr("保存多点锚定标注失败", "Cannot save multi-pin annotations"))
			return
		}
		if keep {
			m.status.Set(fmt.Sprintf(s.tr("已提交 %d 处锚点，标注层已保留", "Submitted %d pins (layer kept)"), len(specs)))
			m.changed()
		} else {
			for _, pin := range pins {
				delete(m.pinDrafts, pin.ID)
			}
			m.pageMarks = slices.DeleteFunc(m.pageMarks, func(a *webPageMark) bool {
				return a.page == page && a.Kind == "pin"
			})
			m.pinSummary.Set("")
			m.status.Set("")
			m.changed()
		}
		// Dispatch with origin="image-multi-pin", steer=false, consumeDraft=false
		// so the composer's pending draft & attachments stay intact.
		s.dispatchAttachments(prompt, "image-multi-pin", false, imgs, nil, false)
	}

	persist := func() error {
		if s.artifactSvc != nil && d.meta.ID != "" && x.rev.ID != "" {
			return s.artifactSvc.SaveAnnotations(d.meta.ID, x.rev.ID, persisted)
		}
		return nil
	}

	if captureFn == nil {
		finalize(nil, persist())
		return
	}

	m.busy.Set(true)
	sessID := d.session
	snap := x
	marksForImg := slices.Clone(visibleForCapture)
	if len(marksForImg) == 0 {
		marksForImg = slices.Clone(persisted)
	}
	go func() {
		saveErr := persist()
		var imgs []agent.ImageAttachment
		if saveErr == nil {
			if rawPNG, err := captureFn(); err == nil && len(rawPNG) > 0 {
				if srcImg, err := decodeOriginal(rawPNG); err == nil {
					if flat, err := flattenAnnotations(srcImg, marksForImg); err == nil && len(flat) > 0 {
						imgs = []agent.ImageAttachment{{
							Data:     base64.StdEncoding.EncodeToString(flat),
							MimeType: "image/png",
							Label:    fmt.Sprintf("web-multi-pin-%d.png", len(specs)),
						}}
					}
				}
			}
		}
		s.onMainNoInv(func() {
			if h.doc != d || d.current() != snap || (sessID != "" && s.activeSessID() != sessID) {
				m.busy.Set(false)
				return
			}
			finalize(imgs, saveErr)
		})
	}()
}

func (s *Shell) webDrawingOverlay(h *artifactHost, m *webAnnotations, page int) {
	var live *webPageMark
	var draggingPin *webPageMark
	el := ui.Box().Key("web-ink").Label("Annotation canvas").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0), style.ZIndex(20), style.Cursor(style.CursorCrosshair))
	m.overlay = el
	el.DrawOver(func(p *ui.Painter, r ui.Rect) {
		vp := h.currentWebViewport()
		for _, a := range m.pageMarks {
			if a.page == page {
				if proj, ok := a.projectToViewport(r.W, r.H, vp); ok {
					paintAnnotation(p, r, proj)
				}
			}
		}
		if live != nil {
			if proj, ok := live.projectToViewport(r.W, r.H, vp); ok {
				paintAnnotation(p, r, proj)
			}
		}
	}).OnPointer(func(e ui.PointerEvent) {
		b := el.Bounds()
		vp := h.currentWebViewport()
		switch e.Kind {
		case ui.PointerPress:
			if e.Button != 0 {
				return
			}
			s.dismissSelectionComment(true)
			if m.markTool.Peek() == "pin" {
				// Hit-test existing pins on this page to drag-reposition without duplicating.
				for i := len(m.pageMarks) - 1; i >= 0; i-- {
					cand := m.pageMarks[i]
					if cand.page != page || cand.Kind != "pin" {
						continue
					}
					if proj, ok := cand.projectToViewport(b.W, b.H, vp); ok && len(proj.Points) > 0 {
						px := float32(proj.Points[0].X) * b.W
						py := float32(proj.Points[0].Y) * b.H
						if math.Hypot(float64(e.X-px), float64(e.Y-py)) <= 18 {
							draggingPin = cand
							return
						}
					}
				}
				pin := newWebPageMark(page, "pin", e.X, e.Y, b, vp)
				pin.docPoints = pin.docPoints[:1]
				pin.Points = pin.Points[:1]
				n := 1
				for _, other := range m.pageMarks {
					n = max(n, other.Number+1)
				}
				pin.Number = n
				pin.ID = fmt.Sprintf("web-pin-%d", n)
				m.pageMarks = append(m.pageMarks, pin)
				draggingPin = pin
				m.repaint()
				return
			}
			kind := "rect"
			if m.markTool.Peek() == "pen" {
				kind = "brush"
			}
			live = newWebPageMark(page, kind, e.X, e.Y, b, vp)
		case ui.PointerCancel:
			live = nil
			draggingPin = nil
		case ui.PointerMove, ui.PointerRelease:
			if draggingPin != nil {
				normPt := normalizedPoint(ui.Rect{W: b.W, H: b.H}, e.X, e.Y)
				docPt := dipToDocPoint(e.X, e.Y, vp)
				draggingPin.Points = []artifact.NormalizedPoint{normPt}
				draggingPin.docPoints = [][2]float64{docPt}
				if e.Kind == ui.PointerRelease {
					draggingPin = nil
					m.changed()
				} else {
					m.repaint()
				}
				return
			}
			if live == nil {
				return
			}
			live.extend(e.X, e.Y, b, vp)
			if e.Kind == ui.PointerRelease {
				if live.spanDIP(vp) > 8 {
					s.pinWebMark(h, m, live, b, vp, ui.Rect{X: b.X + e.X, Y: b.Y + e.Y, W: 1, H: 1})
				}
				live = nil
			}
		}
		el.Repaint()
	})
}

// cropAnnotatedViewportImage flattens projMark onto src and crops around the
// annotated region with generous visual context padding so the Agent sees both
// the highlighted target and its surrounding layout.
func cropAnnotatedViewportImage(src image.Image, projMark artifact.ImageAnnotation) ([]byte, error) {
	annotatedBytes, err := flattenAnnotations(src, []artifact.ImageAnnotation{projMark})
	if err != nil {
		return nil, err
	}
	if len(projMark.Points) < 2 {
		return annotatedBytes, nil
	}
	annotatedImg, err := png.Decode(bytes.NewReader(annotatedBytes))
	if err != nil {
		return annotatedBytes, nil
	}
	b := annotatedImg.Bounds()
	imgW, imgH := b.Dx(), b.Dy()
	if imgW <= 0 || imgH <= 0 {
		return annotatedBytes, nil
	}
	minNX, maxNX := projMark.Points[0].X, projMark.Points[0].X
	minNY, maxNY := projMark.Points[0].Y, projMark.Points[0].Y
	for _, pt := range projMark.Points[1:] {
		minNX, maxNX = min(minNX, pt.X), max(maxNX, pt.X)
		minNY, maxNY = min(minNY, pt.Y), max(maxNY, pt.Y)
	}
	// If the mark already covers >65% of either axis, keep the full viewport frame.
	if (maxNX-minNX) > 0.65 || (maxNY-minNY) > 0.65 {
		return annotatedBytes, nil
	}
	padX := max(120, imgW/5)
	padY := max(120, imgH/5)
	x0 := max(0, int(math.Floor(minNX*float64(imgW)))-padX)
	y0 := max(0, int(math.Floor(minNY*float64(imgH)))-padY)
	x1 := min(imgW, int(math.Ceil(maxNX*float64(imgW)))+padX)
	y1 := min(imgH, int(math.Ceil(maxNY*float64(imgH)))+padY)
	// Ensure a minimum readable crop size (320x220 px when available).
	if minW := min(imgW, 320); x1-x0 < minW {
		cx := (x0 + x1) / 2
		x0 = max(0, min(imgW-minW, cx-minW/2))
		x1 = x0 + minW
	}
	if minH := min(imgH, 220); y1-y0 < minH {
		cy := (y0 + y1) / 2
		y0 = max(0, min(imgH-minH, cy-minH/2))
		y1 = y0 + minH
	}
	cropRect := image.Rect(0, 0, x1-x0, y1-y0)
	if cropRect.Dx() <= 0 || cropRect.Dy() <= 0 || (cropRect.Dx() == imgW && cropRect.Dy() == imgH) {
		return annotatedBytes, nil
	}
	dst := image.NewRGBA(cropRect)
	draw.Draw(dst, cropRect, annotatedImg, image.Point{X: b.Min.X + x0, Y: b.Min.Y + y0}, draw.Src)
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, dst); err != nil {
		return annotatedBytes, nil
	}
	return out.Bytes(), nil
}

func (s *Shell) pinWebMark(h *artifactHost, m *webAnnotations, a *webPageMark, overlayBounds ui.Rect, vp webViewportState, drop ui.Rect) {
	n := 1
	for _, other := range m.pageMarks {
		n = max(n, other.Number+1)
	}
	a.Number = n
	if proj, ok := a.projectToViewport(overlayBounds.W, overlayBounds.H, vp); ok {
		a.Points = proj.Points
	}
	m.pageMarks = append(m.pageMarks, a)
	quote := fmt.Sprintf(s.tr("已划定区域 #%d", "Marked area #%d"), n)
	if slides := h.doc.current().office.slides; a.page > 0 && a.page <= len(slides) && slides[a.page-1].Title != "" {
		quote = slides[a.page-1].Title
	}
	anchorRect := drop
	if h.web != nil && h.web.view != nil {
		anchorRect = h.web.selectionPopoverRect(drop, 0, h.zoom)
	}
	sel := h.pageSelection(a.page, quote, anchorRect)
	sel.Location = s.markLocation(sel.Location, a.ImageAnnotation)
	sel.Anchor.Data["location"] = sel.Location
	sel.Anchor.Data["number"], sel.Anchor.Data["kind"], sel.Anchor.Data["points"] = n, a.Kind, a.Points
	sel.Anchor.Data["doc_points"] = a.docPoints
	sel.Anchor.Data["zoom"] = vp.effectiveZoom()

	var committedID string
	sel.OnCommitted = func(c ComposerComment) {
		committedID = c.ID
		a.Comment = c.Comment
		m.repaint()
	}
	sel.OnCancelled = func() {
		if i := slices.Index(m.pageMarks, a); i >= 0 {
			m.pageMarks = slices.Delete(m.pageMarks, i, i+1)
			m.repaint()
		}
	}
	s.openInlineCommentInput(sel)
	activeAnchor := s.commentStore().active.Peek()

	// Asynchronously snapshot the live WebView viewport (non-blocking) and attach
	// an annotated visual PNG crop so the Agent sees the exact highlighted region.
	var captureFn func() ([]byte, error)
	if w := h.web; w != nil {
		if w.testCapture != nil {
			captureFn = w.testCapture
		} else if w.view != nil && !w.view.IsDestroyed() {
			view := w.view
			captureFn = view.CapturePage
		}
	}
	if captureFn != nil {
		projSnap := a.ImageAnnotation
		if proj, ok := a.projectToViewport(overlayBounds.W, overlayBounds.H, vp); ok {
			projSnap = proj
		}
		markNum := n
		go func() {
			rawPNG, err := captureFn()
			if err != nil || len(rawPNG) == 0 {
				return
			}
			srcImg, err := decodeOriginal(rawPNG)
			if err != nil {
				return
			}
			croppedPNG, err := cropAnnotatedViewportImage(srcImg, projSnap)
			if err != nil || len(croppedPNG) == 0 {
				return
			}
			att := &agent.ImageAttachment{
				Data:     base64.StdEncoding.EncodeToString(croppedPNG),
				MimeType: "image/png",
				Label:    fmt.Sprintf("web-annotation-%d.png", markNum),
			}
			s.onMainNoInv(func() {
				st := s.commentStore()
				if activeAnchor != nil && st.active.Peek() == activeAnchor {
					activeAnchor.CropImage = att
				}
				if committedID != "" {
					items := slices.Clone(st.items.Peek())
					for i := range items {
						if items[i].ID == committedID {
							items[i].CropImage = att
							st.items.Set(items)
							break
						}
					}
				}
			})
		}()
	}
}

func (s *Shell) syncWebViewportOnce(h *artifactHost, w *artifactWebView) {
	if w == nil || w.view == nil || w.view.IsDestroyed() || w.webAnnotations == nil {
		return
	}
	gen := w.loadGen
	go func() {
		pos, err := mygo.EvalAs[struct {
			ScrollX float64
			ScrollY float64
		}](w.view.Page(), `({
			ScrollX: window.scrollX || window.pageXOffset || (document.documentElement && document.documentElement.scrollLeft) || 0,
			ScrollY: window.scrollY || window.pageYOffset || (document.documentElement && document.documentElement.scrollTop) || 0
		})`)
		if err != nil {
			return
		}
		s.onMainNoInv(func() {
			if h.web != w || w.loadGen != gen || w.webAnnotations == nil {
				return
			}
			if w.webAnnotations.scrollX != pos.ScrollX || w.webAnnotations.scrollY != pos.ScrollY {
				w.webAnnotations.scrollX = pos.ScrollX
				w.webAnnotations.scrollY = pos.ScrollY
				w.webAnnotations.repaint()
			}
		})
	}()
}

// watchWebViewport listens for scroll/resize inside WKWebView using a single
// rAF-coalesced Promise (zero polling, zero untrusted Go bindings) so document
// marks track live page scrolling smoothly.
func (s *Shell) watchWebViewport(h *artifactHost, w *artifactWebView) {
	if h.web != w || w.view == nil || w.view.IsDestroyed() || w.scrollWatchActive || w.webAnnotations == nil {
		return
	}
	w.scrollWatchActive = true
	gen := w.loadGen
	go func() {
		pos, err := mygo.EvalAs[struct {
			ScrollX float64
			ScrollY float64
		}](w.view.Page(), `new Promise(resolve => {
			let raf = 0;
			function readPos() {
				return {
					ScrollX: window.scrollX || window.pageXOffset || (document.documentElement && document.documentElement.scrollLeft) || 0,
					ScrollY: window.scrollY || window.pageYOffset || (document.documentElement && document.documentElement.scrollTop) || 0
				};
			}
			function onScroll() {
				if (raf) return;
				raf = requestAnimationFrame(() => {
					raf = 0;
					window.removeEventListener('scroll', onScroll, true);
					window.removeEventListener('resize', onScroll, true);
					resolve(readPos());
				});
			}
			window.addEventListener('scroll', onScroll, {capture: true, passive: true});
			window.addEventListener('resize', onScroll, {capture: true, passive: true});
		})`)
		s.onMainNoInv(func() {
			if w.loadGen != gen {
				return
			}
			w.scrollWatchActive = false
			if err != nil || h.web != w || h.doc.host != h || w.webAnnotations == nil || !w.bounds.Valid() {
				return
			}
			w.webAnnotations.scrollX = pos.ScrollX
			w.webAnnotations.scrollY = pos.ScrollY
			w.webAnnotations.repaint()
			s.watchWebViewport(h, w)
		})
	}()
}

// Eval awaits the next completed DOM selection without polling or exposing
// a Go binding to the untrusted page. Destruction cancels the pending Eval.
// Also caches the latest non-empty selection in window.__alLastSel so clicking
// the native toolbar "Comment selection" button never loses the selection when
// WKWebView resigns focus.
func (s *Shell) watchWebSelection(h *artifactHost, w *artifactWebView) {
	if h.web != w || w.view == nil || w.view.IsDestroyed() || w.watchActive {
		return
	}
	w.watchActive = true
	gen := w.loadGen
	go func() {
		part, err := mygo.EvalAs[struct {
			Text                string
			X, Y, Width, Height float32
			Immediate           bool
		}](w.view.Page(), `new Promise(resolve => {
			if (!window.__alSelHooked) {
				window.__alSelHooked = true;
				document.addEventListener('selectionchange', () => {
					const s = window.getSelection && window.getSelection();
					if (!s || s.isCollapsed || !s.rangeCount) return;
					const txt = String(s).trim();
					if (!txt) return;
					const r = s.getRangeAt(0).getBoundingClientRect();
					window.__alLastSel = {Text: txt, X: r.x, Y: r.y, Width: r.width, Height: r.height, At: Date.now()};
				}, true);
				document.addEventListener('mousedown', () => {
					window.__alMouseDown = true;
				}, true);
			}
			function cleanup() {
				document.removeEventListener('mouseup', finish, true);
				document.removeEventListener('keydown', onKey, true);
			}
			function finish() {
				window.__alMouseDown = false;
				setTimeout(() => {
					const s = window.getSelection && window.getSelection();
					if (!s || s.isCollapsed || !s.rangeCount) {
						window.__alLastSel = null;
						return;
					}
					const txt = String(s).trim();
					if (!txt) {
						window.__alLastSel = null;
						return;
					}
					const r = s.getRangeAt(0).getBoundingClientRect();
					const res = {Text: txt, X: r.x, Y: r.y, Width: r.width, Height: r.height, Immediate: false, At: Date.now()};
					window.__alLastSel = res;
					cleanup();
					resolve(res);
				}, 0);
			}
			function onKey(e) {
				if (!(e.metaKey || e.ctrlKey) || !e.altKey) return;
				if (e.code !== 'KeyM' && e.key !== 'm' && e.key !== 'M') return;
				const s = window.getSelection && window.getSelection();
				let txt = (s && !s.isCollapsed && s.rangeCount) ? String(s).trim() : '';
				let r = (txt && s.rangeCount) ? s.getRangeAt(0).getBoundingClientRect() : null;
				if (!txt && window.__alLastSel && window.__alLastSel.Text && (Date.now() - (window.__alLastSel.At || 0)) < 120000) {
					txt = String(window.__alLastSel.Text).trim();
					r = window.__alLastSel;
				}
				if (!txt) return;
				e.preventDefault();
				e.stopPropagation();
				const res = {
					Text: txt,
					X: r ? (r.x ?? r.X ?? 0) : 0,
					Y: r ? (r.y ?? r.Y ?? 0) : 0,
					Width: r ? (r.width ?? r.Width ?? 0) : 0,
					Height: r ? (r.height ?? r.Height ?? 0) : 0,
					Immediate: true,
					At: Date.now()
				};
				window.__alLastSel = res;
				cleanup();
				resolve(res);
			}
			document.addEventListener('mouseup', finish, true);
			document.addEventListener('keydown', onKey, true);
		})`)
		s.onMainNoInv(func() {
			if w.loadGen != gen {
				return
			}
			w.watchActive = false
			if err != nil {
				return
			}
			if h.web != w || h.doc.host != h || w.source != h.doc.current() || !w.bounds.Valid() {
				return
			}
			s.watchWebSelection(h, w)
			txt := strings.TrimSpace(part.Text)
			if txt != "" {
				w.lastSelText = txt
				w.lastSelAt = time.Now()
			}
			if h.doc.session != s.activeSessID() || w.markMode.Peek() || s.commentStore().input.Peek() || txt == "" {
				return
			}
			r := w.selectionPopoverRect(ui.Rect{}, part.X+part.Width/2, h.zoom)
			s.dismissSelectionComment(true)
			sel := h.pageSelection(h.annotationPage(), txt, r)
			if part.Immediate {
				s.openInlineCommentInput(sel)
				return
			}
			s.openSelectionComment(sel)
		})
	}()
}
