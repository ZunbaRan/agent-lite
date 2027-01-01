package shell

import (
	"bytes"
	"errors"
	"fmt"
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
	bounds      ui.Element
	server      *preview.PreviewServer
	win         *mygo.Window
	view        *mygo.WebView
	baseURL     string
	pdfPage     int
	source      *artifactSnapshot
	version     uint64
	dark        bool
	slide       int
	failed      *ui.Signal[bool]
	mountGen    uint64
	loadGen     uint64
	watchActive bool
	lastSelText string
	lastSelAt   time.Time
	off         func()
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
		mini("av-reveal", s.tr("在访达中显示", "Reveal file")).OnClick(func() { s.revealArtifactFile(d) })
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
		p.SetPromptHandler(func(prompt string) error {
			s.onMain(func() {
				s.handleInteractiveWidgetPrompt(targetSessID, prompt)
			})
			return nil
		})
		url, err := artifactGrantPage(p, d.kind, d.meta.Title, x, dark, h.slide)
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
		w := &artifactWebView{webAnnotations: marks, server: p, win: h.win, view: v, baseURL: url, pdfPage: initPage, source: x, version: version, dark: dark, slide: h.slide, failed: ui.NewSignal(false)}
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
				s.watchWebSelection(h, w)
			})
			// Only arm immediately if the real document already finished loading
			// before OnDidFinishLoad was registered; never arm against about:blank.
			if cur := v.Page().URL(); !v.Page().IsLoading() && (cur == url || strings.HasPrefix(cur, url+"#")) {
				w.loadGen++
				s.watchWebSelection(h, w)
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
		if w := h.web; w != nil && w.view != nil && !w.view.IsDestroyed() {
			w.view.Page().SetZoomFactor(h.zoom)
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
	isOfficeOrPDF := d.kind == "pdf" || d.kind == "docx" || d.kind == "pptx"
	isLiveWeb := (d.kind == "html" || d.kind == "svg" || d.kind == "mermaid") && s.panel != nil && h.win != nil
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
		for _, tool := range []string{"rect", "pen"} {
			tool := tool
			label, ico := s.tr("框选", "Box"), lucide.Square()
			if tool == "pen" {
				label, ico = s.tr("划线", "Pen"), lucide.PenTool()
			}
			ui.Dynamic(func() {
				artifactIconTool("web-"+tool, label, label, label, ico, showText, m.markTool.Get() == tool).OnClick(func() { m.markTool.Set(tool) })
			})
		}
		clearLbl := s.tr("清空", "Clear")
		artifactIconTool("web-clear", clearLbl, clearLbl, clearLbl, lucide.Trash(), showText, false).OnClick(func() {
			s.dismissSelectionComment(true)
			page := h.annotationPage()
			m.pageMarks = slices.DeleteFunc(m.pageMarks, func(a *webPageMark) bool { return a.page == page })
			m.overlay.Repaint()
		})
	})
	button := artifactIconTool("web-selection", selLabel, selLabel, selLabel+" · ⌘⌥M / Ctrl+Alt+M", lucide.Quote(), showText, false)
	request := func() { commentSel(button.Bounds()) }
	button.OnClick(request)
	ui.Shortcut(ui.Cmd|ui.Alt, ui.KeyM, request)
}

// Owned by h.web, independent of the native view that is replaced for
// each slide. Coordinates are fractions of the document viewport.
type webAnnotations struct {
	sourceSnapshot *artifactSnapshot
	markMode       *ui.Signal[bool]
	markTool       *ui.Signal[string]
	pageMarks      []*webPageMark
	overlay        ui.Element
}

type webPageMark struct {
	artifact.ImageAnnotation
	page int
}

func (h *artifactHost) annotationState() *webAnnotations {
	if h.web == nil {
		h.web = &artifactWebView{}
	}
	if m := h.web.webAnnotations; m == nil || m.sourceSnapshot != h.doc.current() {
		h.web.webAnnotations = &webAnnotations{sourceSnapshot: h.doc.current(), markMode: ui.NewSignal(false), markTool: ui.NewSignal("rect")}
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
	ui.Column().Style(artifactFill(), style.Overflow(style.Clip)).Children(func() {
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
}

func (s *Shell) webDrawingOverlay(h *artifactHost, m *webAnnotations, page int) {
	var live *webPageMark
	el := ui.Box().Key("web-ink").Label("Annotation canvas").Style(style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0), style.ZIndex(20), style.Cursor(style.CursorCrosshair))
	m.overlay = el
	el.DrawOver(func(p *ui.Painter, r ui.Rect) {
		for _, a := range m.pageMarks {
			if a.page == page {
				paintAnnotation(p, r, a.ImageAnnotation)
			}
		}
		if live != nil {
			paintAnnotation(p, r, live.ImageAnnotation)
		}
	}).OnPointer(func(e ui.PointerEvent) {
		b := el.Bounds()
		pt := normalizedPoint(ui.Rect{W: b.W, H: b.H}, e.X, e.Y)
		switch e.Kind {
		case ui.PointerPress:
			if e.Button != 0 {
				return
			}
			s.dismissSelectionComment(true)
			kind := "rect"
			if m.markTool.Peek() == "pen" {
				kind = "brush"
			}
			live = &webPageMark{page: page, ImageAnnotation: artifact.ImageAnnotation{Kind: kind, Points: []artifact.NormalizedPoint{pt, pt}}}
		case ui.PointerCancel:
			live = nil
		case ui.PointerMove, ui.PointerRelease:
			if live == nil {
				return
			}
			extendMark(&live.ImageAnnotation, pt)
			if e.Kind == ui.PointerRelease {
				if markSpan(live.Points, b) > 8 {
					s.pinWebMark(h, m, live, ui.Rect{X: b.X + e.X, Y: b.Y + e.Y, W: 1, H: 1})
				}
				live = nil
			}
		}
		el.Repaint()
	})
}

func (s *Shell) pinWebMark(h *artifactHost, m *webAnnotations, a *webPageMark, drop ui.Rect) {
	n := 1
	for _, other := range m.pageMarks {
		n = max(n, other.Number+1)
	}
	a.Number = n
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
	sel.OnCommitted = func(c ComposerComment) { a.Comment = c.Comment; m.overlay.Repaint() }
	sel.OnCancelled = func() {
		if i := slices.Index(m.pageMarks, a); i >= 0 {
			m.pageMarks = slices.Delete(m.pageMarks, i, i+1)
			m.overlay.Repaint()
		}
	}
	s.openInlineCommentInput(sel)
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
