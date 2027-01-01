package mcpserver

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"agentlite/internal/artifact"
	"agentlite/internal/artifact/formats"
)

const (
	maxWidgetHTMLBytes = 512 << 10 // 512 KiB
	maxVisionFileBytes = 32 << 20  // 32 MiB
)

// VisualQAReport summarizes structural and out-of-band rendered visual QA
// checks on an artifact or workspace deliverable before user delivery.
type VisualQAReport struct {
	Passed      bool     `json:"passed"`
	Issues      []string `json:"issues"`
	Suggestions []string `json:"suggestions"`
	OCRPreview  string   `json:"ocr_preview,omitempty"`
	CheckedAt   string   `json:"checked_at,omitempty"`
}

// SetVisionOCR wires the host on-demand OCR engine (e.g. macOS Vision).
func (s *Server) SetVisionOCR(fn func(ctx context.Context, pngOrFilePath string, rawBytes []byte, langs []string) (string, error)) {
	s.visionMu.Lock()
	s.visionOCR = fn
	s.visionMu.Unlock()
}

// SetArtifactVisualQA wires the out-of-band rendered visual self-QA inspector.
func (s *Server) SetArtifactVisualQA(fn func(ctx context.Context, artID string, filePath string, kind string, checklist string) (VisualQAReport, error)) {
	s.visionMu.Lock()
	s.visualQA = fn
	s.visionMu.Unlock()
}

// SetInlineWidgetCapable wires the host capability check for inline HTML widgets.
func (s *Server) SetInlineWidgetCapable(fn func(sessionID string) bool) {
	s.visionMu.Lock()
	s.inlineWidgetCapable = fn
	s.visionMu.Unlock()
}

// ResetInlineTurnAliases clears per-turn alias deduplication state when a turn ends or starts.
func (s *Server) ResetInlineTurnAliases(sessionID string) {
	s.inlineTurnMu.Lock()
	defer s.inlineTurnMu.Unlock()
	if s.inlineTurnAliases == nil {
		return
	}
	prefix := strings.TrimSpace(sessionID) + "::"
	for k := range s.inlineTurnAliases {
		if strings.HasPrefix(k, prefix) {
			delete(s.inlineTurnAliases, k)
		}
	}
	for k := range s.inlineTurnSeq {
		if strings.HasPrefix(k, prefix) {
			delete(s.inlineTurnSeq, k)
		}
	}
}

var reWidgetAlias = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)
var reViewportHeightUnit = regexp.MustCompile(`(?i)\b\d+(?:\.\d+)?(?:d|s|l)?vh\b`)

type sendWidgetInput struct {
	Title   string `json:"title" jsonschema:"widget title shown on summary cards, accessibility labels, and preview header"`
	HTML    string `json:"html" jsonschema:"self-contained offline HTML/SVG/CSS/JS fragment or document (<= 512 KiB; no external CDN or vh height units)"`
	Caption string `json:"caption,omitempty" jsonschema:"optional short caption"`
	ID      string `json:"id,omitempty" jsonschema:"optional position alias ([a-z0-9-]{1,32}) referenced via a top-level al-widget Markdown fence"`
	Display string `json:"display,omitempty" jsonschema:"optional display mode: preview (default) or inline"`
}

type imageOCRInput struct {
	Path       string   `json:"path,omitempty" jsonschema:"workspace-confined image or PDF path"`
	ArtifactID string   `json:"artifact_id,omitempty" jsonschema:"versioned artifact_id to extract OCR text from"`
	Languages  []string `json:"languages,omitempty" jsonschema:"optional language codes, e.g. [\"zh-Hans\", \"en-US\"]"`
}

type artifactVisualQAInput struct {
	Path       string `json:"path,omitempty" jsonschema:"workspace file path to inspect (HTML/SVG/Mermaid/DOCX/PPTX/XLSX)"`
	ArtifactID string `json:"artifact_id,omitempty" jsonschema:"versioned artifact_id to inspect"`
	Checklist  string `json:"checklist,omitempty" jsonschema:"optional visual QA checklist criteria"`
}

func (s *Server) addWidgetAndVisionTools() {
	addStudioUI(s, "send_widget", "Deliver a versioned interactive HTML widget (<= 512 KiB, offline CSS/SVG/Canvas, widgetState & sendPrompt ready). Pass display:\"inline\" + id:\"<alias>\" and place ```al-widget\\n<alias>\\n``` in prose to embed inline.", s.sendWidget)
	addStudio(s, "image_ocr", "Run on-demand OCR on a workspace image/PDF or artifact_id and return extracted text with line count.", s.imageOCR)
	addStudio(s, "artifact_visual_qa", "Run fast structural layout checks and out-of-band visual QA on HTML/SVG/Mermaid/DOCX/PPTX/XLSX deliverables before sending to the user.", s.artifactVisualQA)
}

func (s *Server) allocateWidgetAlias(sessionID, turnID, rawID string) (string, func(), error) {
	sess := strings.TrimSpace(sessionID)
	turn := strings.TrimSpace(turnID)
	alias := strings.ToLower(strings.TrimSpace(rawID))
	if alias != "" && !reWidgetAlias.MatchString(alias) {
		return "", nil, fmt.Errorf("invalid widget id %q: must match [a-z0-9][a-z0-9-]{0,31}", rawID)
	}

	s.inlineTurnMu.Lock()
	defer s.inlineTurnMu.Unlock()

	if turn != "" {
		turnKey := sess + "::" + turn
		if s.inlineTurnAliases == nil {
			s.inlineTurnAliases = map[string]map[string]bool{}
			s.inlineTurnSeq = map[string]int{}
		}
		used := s.inlineTurnAliases[turnKey]
		if used == nil {
			used = map[string]bool{}
			s.inlineTurnAliases[turnKey] = used
		}
		if alias != "" {
			if used[alias] {
				return "", nil, fmt.Errorf("duplicate widget id %q in the same turn; choose a distinct id per widget", alias)
			}
			used[alias] = true
			return alias, func() {
				s.inlineTurnMu.Lock()
				delete(s.inlineTurnAliases[turnKey], alias)
				s.inlineTurnMu.Unlock()
			}, nil
		}
		for {
			s.inlineTurnSeq[turnKey]++
			cand := fmt.Sprintf("widget-%d", s.inlineTurnSeq[turnKey])
			if !used[cand] {
				used[cand] = true
				return cand, func() {
					s.inlineTurnMu.Lock()
					delete(s.inlineTurnAliases[turnKey], cand)
					s.inlineTurnMu.Unlock()
				}, nil
			}
		}
	}

	// No explicit TurnID (e.g. Workbench SessionServersForKind before
	// BindAssistantDelivery sets EntryID at TurnDone): deduplicate against both
	// in-flight calls and unfinalized assistant deliveries (EntryID == "") for
	// this session, while allowing completed turns to reuse semantic aliases.
	if s.inlineTurnPending == nil {
		s.inlineTurnPending = map[string]map[string]bool{}
	}
	pending := s.inlineTurnPending[sess]
	if pending == nil {
		pending = map[string]bool{}
		s.inlineTurnPending[sess] = pending
	}
	unfinalized := map[string]bool{}
	if s.artifactSvc != nil && sess != "" {
		if list, err := s.artifactSvc.ListDeliveries(sess); err == nil {
			for _, rec := range list {
				if rec.Role == "assistant" && !rec.Hidden && strings.TrimSpace(rec.EntryID) == "" && rec.Widget != nil {
					if a := strings.ToLower(strings.TrimSpace(rec.Widget.Alias)); a != "" {
						unfinalized[a] = true
					}
				}
			}
		}
	}
	if alias != "" {
		if pending[alias] || unfinalized[alias] {
			return "", nil, fmt.Errorf("duplicate widget id %q in the same turn; choose a distinct id per widget", alias)
		}
		pending[alias] = true
		return alias, func() {
			s.inlineTurnMu.Lock()
			if m := s.inlineTurnPending[sess]; m != nil {
				delete(m, alias)
			}
			s.inlineTurnMu.Unlock()
		}, nil
	}
	for n := 1; ; n++ {
		cand := fmt.Sprintf("widget-%d", n)
		if !pending[cand] && !unfinalized[cand] {
			pending[cand] = true
			return cand, func() {
				s.inlineTurnMu.Lock()
				if m := s.inlineTurnPending[sess]; m != nil {
					delete(m, cand)
				}
				s.inlineTurnMu.Unlock()
			}, nil
		}
	}
}

func (s *Server) sendWidget(ctx context.Context, in sendWidgetInput) (*Result, any, error) {
	if isBGWorker(ctx) {
		return fail("background workers cannot call send_widget")
	}
	if s.artifactSvc == nil {
		return fail("artifact service is not configured")
	}
	inv, _ := InvocationFromContext(ctx)
	if inv.SessionID == "" {
		inv = s.invocation(ctx)
	}
	if inv.SessionID == "" {
		return fail("trusted session is required")
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return fail("title is required")
	}
	if strings.TrimSpace(in.HTML) == "" {
		return fail("html must not be empty")
	}
	if len(in.HTML) > maxWidgetHTMLBytes {
		return fail("widget html exceeds 512 KiB limit (%d bytes)", len(in.HTML))
	}
	if !utf8.ValidString(in.HTML) || strings.IndexByte(in.HTML, 0) >= 0 {
		return fail("widget html must be valid UTF-8 text")
	}
	reqDisplay := strings.ToLower(strings.TrimSpace(in.Display))
	switch reqDisplay {
	case "", "preview":
		reqDisplay = "preview"
	case "inline":
	default:
		return fail("unsupported display %q: expected \"inline\" or \"preview\"", in.Display)
	}

	var alias string
	var releaseAlias func()
	if reqDisplay == "inline" || strings.TrimSpace(in.ID) != "" {
		var aerr error
		alias, releaseAlias, aerr = s.allocateWidgetAlias(inv.SessionID, inv.TurnID, in.ID)
		if aerr != nil {
			return fail("%v", aerr)
		}
	}
	committed := false
	defer func() {
		if releaseAlias != nil && (strings.TrimSpace(inv.TurnID) == "" || !committed) {
			releaseAlias()
		}
	}()

	a, err := s.artifactSvc.Create(artifact.CreateInput{
		Kind:          "html",
		Title:         title,
		MIME:          "text/html",
		Language:      "html",
		SessionID:     inv.SessionID,
		SourceEntryID: inv.TurnID,
		Author:        inv.Principal,
		Note:          "Interactive HTML widget (window.sendPrompt ready)",
		Content:       []byte(in.HTML),
	})
	if err != nil {
		return fail("%v", err)
	}

	storedDisplay := reqDisplay
	wMeta := &artifact.WidgetMeta{
		Version: 1,
		Alias:   alias,
		Display: storedDisplay,
	}

	rec, err := s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{
		SessionID:  inv.SessionID,
		Role:       "assistant",
		EntryID:    inv.TurnID,
		ToolCallID: inv.ToolCallID,
		Kind:       artifact.DeliveryArtifact,
		ArtifactID: a.ID,
		RevisionID: a.HeadRevisionID,
		Name:       title,
		MIME:       "text/html",
		Caption:    in.Caption,
		Widget:     wMeta,
	})
	if err != nil {
		return fail("%v", err)
	}
	committed = true
	if s.deliveryHandler != nil {
		s.deliveryHandler(rec)
	}

	effectiveDisplay := reqDisplay
	if reqDisplay == "inline" {
		s.visionMu.RLock()
		capFn := s.inlineWidgetCapable
		s.visionMu.RUnlock()
		if capFn != nil && !capFn(inv.SessionID) {
			effectiveDisplay = "summary"
		}
	} else if s.artifactOpener != nil {
		s.artifactOpener(inv.SessionID, a.ID, a.HeadRevisionID, "preview")
	}

	name := truncateRunes(rec.Name, 80)
	if encodedName.MatchString(name) {
		name = "html"
	}
	out := map[string]any{
		"delivery_id": rec.ID,
		"artifact_id": a.ID,
		"revision_id": a.HeadRevisionID,
		"kind":        "html",
		"widget":      true,
		"name":        name,
		"display":     effectiveDisplay,
	}
	if alias != "" {
		out["id"] = alias
	}
	if effectiveDisplay == "inline" {
		out["fence"] = "```al-widget\n" + alias + "\n```"
		var warnings []string
		if reViewportHeightUnit.MatchString(in.HTML) {
			warnings = append(warnings, "Avoid viewport height units (vh/dvh/svh) in inline widgets; size containers to content height so the host frame never ratchets.")
		}
		if issues, _ := qaCheckHTML(in.HTML, "", ""); len(issues) > 0 {
			warnings = append(warnings, issues...)
		}
		if len(warnings) > 0 {
			out["warnings"] = warnings
		}
	}
	return artifactResult(out)
}

func (s *Server) allowedRootsFor(inv Invocation) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(inv.WorkDir)
	if s.allowedRootsResolver != nil && strings.TrimSpace(inv.SessionID) != "" {
		for _, r := range s.allowedRootsResolver(inv.SessionID) {
			add(r)
		}
	}
	if s.memStore != nil {
		add(s.memStore.Root())
	}
	return out
}

func (s *Server) resolveTargetBytes(ctx context.Context, rawPath, rawArtifactID string) (safePath string, wsRoot string, data []byte, art *artifact.Artifact, err error) {
	inv, _ := InvocationFromContext(ctx)
	if inv.SessionID == "" {
		inv = s.invocation(ctx)
	}
	pathArg := strings.TrimSpace(rawPath)
	artID := strings.TrimSpace(rawArtifactID)
	if (pathArg == "") == (artID == "") {
		return "", "", nil, nil, errors.New("provide either path or artifact_id")
	}
	roots := s.allowedRootsFor(inv)

	if pathArg != "" {
		if len(roots) == 0 {
			return "", "", nil, nil, errors.New("workspace root is not configured")
		}
		for _, part := range strings.FieldsFunc(pathArg, func(r rune) bool { return r == '/' || r == '\\' }) {
			if part == ".." {
				return "", "", nil, nil, errors.New("path traversal outside workspace is not allowed")
			}
		}
		var firstErr error
		matchedAnyRoot := false
		for _, rootAbs := range roots {
			rel := pathArg
			if filepath.IsAbs(rel) {
				var relErr error
				rel, relErr = filepath.Rel(rootAbs, rel)
				if relErr != nil {
					continue
				}
			}
			if !filepath.IsLocal(rel) || strings.Contains(rel, ":") {
				continue
			}
			matchedAnyRoot = true
			root, openErr := os.OpenRoot(rootAbs)
			if openErr != nil {
				if firstErr == nil {
					firstErr = openErr
				}
				continue
			}
			st, statErr := root.Stat(rel)
			if statErr != nil {
				_ = root.Close()
				if firstErr == nil {
					firstErr = fmt.Errorf("cannot read workspace file: %w", statErr)
				}
				continue
			}
			if !st.Mode().IsRegular() {
				_ = root.Close()
				return "", "", nil, nil, errors.New("path must reference a regular file")
			}
			if st.Size() > maxVisionFileBytes {
				_ = root.Close()
				return "", "", nil, nil, errors.New("file exceeds 32 MiB limit")
			}
			f, fErr := root.Open(rel)
			if fErr != nil {
				_ = root.Close()
				if firstErr == nil {
					firstErr = fmt.Errorf("cannot open workspace file: %w", fErr)
				}
				continue
			}
			buf, rErr := io.ReadAll(io.LimitReader(f, maxVisionFileBytes+1))
			_ = f.Close()
			_ = root.Close()
			if rErr != nil {
				return "", "", nil, nil, rErr
			}
			if len(buf) > maxVisionFileBytes {
				return "", "", nil, nil, errors.New("file exceeds 32 MiB limit")
			}
			candidate := filepath.Join(rootAbs, rel)
			if evalRoot, e1 := filepath.EvalSymlinks(rootAbs); e1 == nil {
				if evalTarget, e2 := filepath.EvalSymlinks(candidate); e2 == nil {
					relEval, e3 := filepath.Rel(evalRoot, evalTarget)
					if e3 != nil || !filepath.IsLocal(relEval) {
						return "", "", nil, nil, errors.New("symlink escapes workspace")
					}
					candidate = evalTarget
					rootAbs = evalRoot
				}
			}
			return candidate, rootAbs, buf, nil, nil
		}
		if !matchedAnyRoot {
			return "", "", nil, nil, errors.New("path is outside workspace")
		}
		if firstErr != nil {
			return "", "", nil, nil, firstErr
		}
		return "", "", nil, nil, errors.New("path is outside workspace")
	}

	if s.artifactSvc == nil {
		return "", "", nil, nil, errors.New("artifact service is not configured")
	}
	a, err := s.scopedArtifact(inv, artID)
	if err != nil {
		return "", "", nil, nil, err
	}
	buf, err := s.artifactSvc.ReadContent(a.ID, a.HeadRevisionID)
	if err != nil {
		return "", "", nil, nil, err
	}
	return a.WorkingPath, wsRoot, buf, &a, nil
}

func (s *Server) imageOCR(ctx context.Context, in imageOCRInput) (*Result, any, error) {
	filePath, _, data, art, err := s.resolveTargetBytes(ctx, in.Path, in.ArtifactID)
	if err != nil {
		return fail("%v", err)
	}
	s.visionMu.RLock()
	fn := s.visionOCR
	s.visionMu.RUnlock()
	if fn == nil {
		return fail("vision OCR engine is unavailable (not configured on this host); inspect text/Office documents directly or ask the user to paste the text")
	}
	var langs []string
	for _, l := range in.Languages {
		if trimmed := strings.TrimSpace(l); trimmed != "" {
			langs = append(langs, trimmed)
		}
	}
	raw, err := fn(ctx, filePath, data, langs)
	if err != nil {
		return fail("image_ocr failed: %v", err)
	}
	clean := strings.TrimRight(strings.ReplaceAll(raw, "\r\n", "\n"), " \t\n")
	lineCount := 0
	if strings.TrimSpace(clean) != "" {
		lineCount = strings.Count(clean, "\n") + 1
	}
	out := map[string]any{
		"text":       clean,
		"line_count": lineCount,
	}
	if art != nil {
		out["artifact_id"] = art.ID
	}
	if lineCount == 0 {
		return textResult("OCR (0 lines): (no text detected)", out)
	}
	return textResult(fmt.Sprintf("OCR (%d lines):\n%s", lineCount, clean), out)
}

func (s *Server) artifactVisualQA(ctx context.Context, in artifactVisualQAInput) (*Result, any, error) {
	filePath, wsRoot, data, art, err := s.resolveTargetBytes(ctx, in.Path, in.ArtifactID)
	if err != nil {
		return fail("%v", err)
	}
	artID := ""
	if art != nil {
		artID = art.ID
	}
	kind := detectDeliverableKind(filePath, art, data)
	issues, suggestions := runStructuralVisualQA(kind, data, filePath, wsRoot)

	report := VisualQAReport{
		Passed:      len(issues) == 0,
		Issues:      nonNilStrings(issues),
		Suggestions: nonNilStrings(suggestions),
		CheckedAt:   time.Now().UTC().Format(time.RFC3339),
	}

	s.visionMu.RLock()
	qaFn := s.visualQA
	s.visionMu.RUnlock()

	if qaFn != nil {
		vRep, vErr := qaFn(ctx, artID, filePath, kind, strings.TrimSpace(in.Checklist))
		if vErr != nil {
			if kind == "image" || kind == "pdf" {
				return fail("visual QA failed: %v", vErr)
			}
			report.Suggestions = appendUniqueStrings(report.Suggestions, "Out-of-band rendered vision QA unavailable ("+vErr.Error()+"); verified structural layout checks.")
		} else {
			report.Issues = appendUniqueStrings(report.Issues, vRep.Issues...)
			report.Suggestions = appendUniqueStrings(report.Suggestions, vRep.Suggestions...)
			report.Passed = report.Passed && vRep.Passed && len(report.Issues) == 0
			if strings.TrimSpace(vRep.OCRPreview) != "" {
				report.OCRPreview = vRep.OCRPreview
			}
			if strings.TrimSpace(vRep.CheckedAt) != "" {
				report.CheckedAt = vRep.CheckedAt
			}
		}
	}
	if len(report.Issues) > 0 {
		report.Passed = false
	}

	out := map[string]any{
		"passed":      report.Passed,
		"kind":        kind,
		"issues":      report.Issues,
		"suggestions": report.Suggestions,
		"checked_at":  report.CheckedAt,
	}
	if report.OCRPreview != "" {
		out["ocr_preview"] = report.OCRPreview
	}
	if artID != "" {
		out["artifact_id"] = artID
	}
	var jb bytes.Buffer
	enc := json.NewEncoder(&jb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(out)
	return textResult(strings.TrimSpace(jb.String()), out)
}

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func appendUniqueStrings(dst []string, more ...string) []string {
	if dst == nil {
		dst = []string{}
	}
	seen := make(map[string]bool, len(dst))
	for _, s := range dst {
		seen[s] = true
	}
	for _, m := range more {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		dst = append(dst, m)
	}
	return dst
}

func detectDeliverableKind(filePath string, art *artifact.Artifact, data []byte) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == "" && art != nil {
		ext = strings.ToLower(filepath.Ext(art.Title))
	}
	switch ext {
	case ".html", ".htm":
		return "html"
	case ".svg":
		return "svg"
	case ".mmd", ".mermaid":
		return "mermaid"
	case ".docx":
		return "docx"
	case ".pptx":
		return "pptx"
	case ".xlsx":
		return "xlsx"
	case ".csv":
		return "csv"
	case ".md", ".markdown":
		return "markdown"
	case ".pdf":
		return "pdf"
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
		return "image"
	}
	if art != nil {
		switch k := strings.ToLower(strings.TrimSpace(art.Kind)); k {
		case "html", "svg", "mermaid", "markdown", "docx", "pptx", "xlsx", "csv", "pdf", "image":
			return k
		}
		mime := strings.ToLower(strings.TrimSpace(art.MIME))
		switch {
		case strings.HasPrefix(mime, "text/html"):
			return "html"
		case strings.HasPrefix(mime, "image/svg"):
			return "svg"
		case strings.Contains(mime, "mermaid"):
			return "mermaid"
		case strings.HasPrefix(mime, "image/"):
			return "image"
		}
	}
	if bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		if zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err == nil {
			for _, f := range zr.File {
				switch f.Name {
				case "word/document.xml":
					return "docx"
				case "ppt/presentation.xml":
					return "pptx"
				case "xl/workbook.xml":
					return "xlsx"
				}
			}
		}
	}
	sample := strings.ToLower(strings.TrimSpace(string(data[:min(len(data), 2048)])))
	switch {
	case strings.HasPrefix(sample, "<!doctype html") || strings.HasPrefix(sample, "<html") || strings.Contains(sample, "<body") || strings.Contains(sample, "<table") || strings.Contains(sample, "<script"):
		return "html"
	case strings.HasPrefix(sample, "<svg") || (strings.HasPrefix(sample, "<?xml") && strings.Contains(sample, "<svg")):
		return "svg"
	case hasMermaidHeader(sample):
		return "mermaid"
	}
	return "text"
}

func runStructuralVisualQA(kind string, data []byte, filePath, wsRoot string) (issues, suggestions []string) {
	if len(bytes.TrimSpace(data)) == 0 {
		return []string{fmt.Sprintf("empty %s deliverable (0 visible bytes)", kind)},
			[]string{"Populate the deliverable with complete content before delivering to the user."}
	}
	switch kind {
	case "html":
		return qaCheckHTML(string(data), filePath, wsRoot)
	case "svg":
		return qaCheckSVG(string(data), filePath, wsRoot)
	case "mermaid":
		return qaCheckMermaid(string(data))
	case "docx":
		return qaCheckDOCX(data)
	case "pptx":
		return qaCheckPPTX(data)
	case "xlsx":
		return qaCheckXLSX(data)
	case "csv":
		return qaCheckCSV(data)
	default:
		return nil, nil
	}
}

var (
	reHTMLComment   = regexp.MustCompile(`(?s)<!--.*?-->`)
	reScriptToken   = regexp.MustCompile(`(?i)</?script\b[^>]*>`)
	reStyleToken    = regexp.MustCompile(`(?i)</?style\b[^>]*>`)
	reHeadBlock     = regexp.MustCompile(`(?is)<head\b[^>]*>.*?</head\s*>`)
	reScriptBlock     = regexp.MustCompile(`(?is)<script\b[^>]*>.*?</script\s*>`)
	reScriptBodyStrip = regexp.MustCompile(`(?is)(<script\b[^>]*>).*?(</script\s*>)`)
	reStyleBlock    = regexp.MustCompile(`(?is)<style\b[^>]*>.*?</style\s*>`)
	reTitleBlock    = regexp.MustCompile(`(?is)<title\b[^>]*>.*?</title\s*>`)
	reNoscriptBlock = regexp.MustCompile(`(?is)<noscript\b[^>]*>.*?</noscript\s*>`)
	reStripUnclosed = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*$`)
	reBodyExtract   = regexp.MustCompile(`(?is)<body\b[^>]*>(.*?)(?:</body\s*>|$)`)
	reVisualElement = regexp.MustCompile(`(?i)<(img|svg|canvas|iframe|input|button|select|textarea|video|audio|table|meter|progress)\b`)
	reAnyTag        = regexp.MustCompile(`(?s)<[^>]+>`)
	reResourceTag   = regexp.MustCompile(`(?is)<(img|script|link|iframe|source|video|audio|embed|a)\b([^>]*)>`)
	reAttrPair      = regexp.MustCompile(`(?i)\b(src|href|xlink:href)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s>"']+))`)
	reTableBlock    = regexp.MustCompile(`(?is)<table\b[^>]*>(.*?)</table\s*>`)
	reTableRow      = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr\s*>`)
	reTableCell     = regexp.MustCompile(`(?is)<t[hd]\b([^>]*)>`)
	reColspanAttr   = regexp.MustCompile(`(?i)\bcolspan\s*=\s*["']?(\d+)["']?`)
)

func stripNonVisibleHTMLBlocks(s string) string {
	for _, re := range []*regexp.Regexp{reScriptBlock, reStyleBlock, reTitleBlock, reNoscriptBlock} {
		s = re.ReplaceAllString(s, "")
	}
	return reStripUnclosed.ReplaceAllString(s, "")
}

func checkBalancedRawTag(cleaned string, tokRe *regexp.Regexp, tagName string) bool {
	open := false
	for _, tok := range tokRe.FindAllString(cleaned, -1) {
		isClose := strings.HasPrefix(strings.ToLower(tok), "</")
		if isClose {
			if !open {
				return false
			}
			open = false
		} else {
			if open {
				return false
			}
			open = true
		}
	}
	_ = tagName
	return !open
}

func qaCheckHTML(src, filePath, wsRoot string) (issues, suggestions []string) {
	cleaned := reHTMLComment.ReplaceAllString(src, "")

	if !checkBalancedRawTag(cleaned, reScriptToken, "script") {
		issues = appendUniqueStrings(issues, "unclosed <script> tag detected")
		suggestions = appendUniqueStrings(suggestions, "Ensure every <script> block has a matching </script> closing tag.")
	}
	withoutScripts := reScriptBlock.ReplaceAllString(cleaned, "")
	if !checkBalancedRawTag(withoutScripts, reStyleToken, "style") {
		issues = appendUniqueStrings(issues, "unclosed <style> tag detected")
		suggestions = appendUniqueStrings(suggestions, "Ensure every <style> block has a matching </style> closing tag.")
	}

	// Empty body check.
	bodyCandidate := cleaned
	if m := reBodyExtract.FindStringSubmatch(cleaned); len(m) == 2 {
		bodyCandidate = m[1]
	} else {
		bodyCandidate = reHeadBlock.ReplaceAllString(bodyCandidate, "")
	}
	bodyCandidate = stripNonVisibleHTMLBlocks(bodyCandidate)
	hasVisual := reVisualElement.MatchString(bodyCandidate)
	visibleText := strings.TrimSpace(html.UnescapeString(reAnyTag.ReplaceAllString(bodyCandidate, " ")))
	if !hasVisual && visibleText == "" {
		issues = appendUniqueStrings(issues, "empty HTML body: no visible text or interactive elements")
		suggestions = appendUniqueStrings(suggestions, "Populate <body> with visible UI controls, charts, or text content.")
	}

	// Strip inline <script> bodies while keeping <script src="..."> opening tags so JS template literals don't trigger false positives.
	markupOnly := reScriptBodyStrip.ReplaceAllString(cleaned, "$1$2")

	// Unresolved local src / href check.
	for _, tm := range reResourceTag.FindAllStringSubmatch(markupOnly, -1) {
		tagName := strings.ToLower(tm[1])
		attrs := tm[2]
		for _, am := range reAttrPair.FindAllStringSubmatch(attrs, -1) {
			attrName := strings.ToLower(am[1])
			val := strings.TrimSpace(am[2] + am[3] + am[4])
			issue, sug := checkLocalResourceRef(tagName, attrName, val, filePath, wsRoot)
			if issue != "" {
				issues = appendUniqueStrings(issues, issue)
			}
			if sug != "" {
				suggestions = appendUniqueStrings(suggestions, sug)
			}
		}
	}

	// Wide multi-column tables lacking overflow-x.
	lowerHTML := strings.ToLower(markupOnly)
	hasOverflowX := strings.Contains(lowerHTML, "overflow-x")
	for _, tbl := range reTableBlock.FindAllStringSubmatch(markupOnly, -1) {
		maxCols := 0
		for _, tr := range reTableRow.FindAllStringSubmatch(tbl[1], -1) {
			cols := 0
			for _, cell := range reTableCell.FindAllStringSubmatch(tr[1], -1) {
				span := 1
				if cm := reColspanAttr.FindStringSubmatch(cell[1]); len(cm) == 2 {
					if n, err := strconv.Atoi(cm[1]); err == nil && n > 1 {
						span = min(n, 100)
					}
				}
				cols += span
			}
			if cols > maxCols {
				maxCols = cols
			}
		}
		if maxCols >= 5 && !hasOverflowX {
			issues = appendUniqueStrings(issues, fmt.Sprintf("wide multi-column table (%d columns) lacks overflow-x scroll wrapper, risking horizontal clipping", maxCols))
			suggestions = appendUniqueStrings(suggestions, "Wrap wide tables in a container with overflow-x: auto and max-width: 100%.")
		}
	}
	return issues, suggestions
}

var reStudioBlobID = regexp.MustCompile(`^[0-9a-zA-Z_-]{8,128}$`)

func findStudioRootWithinWorkspace(filePath, wsRoot string) string {
	if filePath == "" || wsRoot == "" {
		return ""
	}
	dir := filepath.Clean(filepath.Dir(filePath))
	wsClean := filepath.Clean(wsRoot)
	for {
		rel, err := filepath.Rel(wsClean, dir)
		if err != nil || (!filepath.IsLocal(rel) && rel != ".") {
			return ""
		}
		for _, marker := range []string{
			".artifact.json",
			filepath.Join("project", "canvas.json"),
			filepath.Join("project", "deck.json"),
			filepath.Join("project", "doc.json"),
			filepath.Join("project", "design-system.json"),
			filepath.Join("project", "verify.json"),
			filepath.Join("db", "board", "meta.json"),
		} {
			if st, serr := os.Stat(filepath.Join(dir, marker)); serr == nil && st.Mode().IsRegular() {
				return dir
			}
		}
		if st, serr := os.Stat(filepath.Join(dir, "_blobs")); serr == nil && st.IsDir() {
			return dir
		}
		if dir == wsClean {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return ""
}

func studioBlobExistsOnDisk(studioRoot, wsRoot, blobID string) bool {
	if studioRoot == "" || wsRoot == "" || !reStudioBlobID.MatchString(blobID) {
		return false
	}
	for _, sub := range []string{
		"_blobs",
		filepath.Join("project", "_blobs"),
		filepath.Join("project", "assets"),
	} {
		dir := filepath.Join(studioRoot, sub)
		rel, err := filepath.Rel(wsRoot, dir)
		if err != nil || (!filepath.IsLocal(rel) && rel != ".") {
			continue
		}
		entries, rerr := os.ReadDir(dir)
		if rerr != nil {
			continue
		}
		for _, ent := range entries {
			if ent.IsDir() {
				continue
			}
			name := ent.Name()
			if name == blobID || strings.HasPrefix(name, blobID+".") {
				return true
			}
		}
	}
	return false
}

func checkLocalResourceRef(tagName, attrName, val, filePath, wsRoot string) (issue, suggestion string) {
	if val == "" {
		return fmt.Sprintf("empty %s attribute on <%s>", attrName, tagName),
			"Provide a valid inline data: URI, #anchor, or remove the empty attribute."
	}
	low := strings.ToLower(val)
	for _, safePrefix := range []string{"#", "data:", "about:", "mailto:", "tel:", "javascript:", "blob:", "/__agentlite/"} {
		if strings.HasPrefix(low, safePrefix) {
			return "", ""
		}
	}
	if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "//") {
		if tagName != "a" {
			return "", "External subresources (" + attrName + ") are blocked in sandboxed offline previews; prefer inline <style>/<script> or data: URIs."
		}
		return "", ""
	}
	if strings.HasPrefix(low, "file:") {
		return fmt.Sprintf("unresolved local %s=%q on <%s> (file:// URLs are blocked in preview)", attrName, val, tagName),
			"Embed local assets as data: URIs or inline <style>/<script>/<svg>."
	}

	target := val
	if idx := strings.IndexAny(target, "?#"); idx >= 0 {
		target = target[:idx]
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", ""
	}
	if filePath != "" && wsRoot != "" {
		if evalWS, err := filepath.EvalSymlinks(wsRoot); err == nil {
			wsRoot = evalWS
		}
		if evalFP, err := filepath.EvalSymlinks(filePath); err == nil {
			filePath = evalFP
		}
		studioRoot := findStudioRootWithinWorkspace(filePath, wsRoot)
		if studioRoot != "" && (strings.HasPrefix(target, "/_blob/") || strings.HasPrefix(target, "_blob/")) {
			blobID := strings.TrimPrefix(strings.TrimPrefix(target, "/_blob/"), "_blob/")
			if idx := strings.IndexByte(blobID, '.'); idx > 0 && !studioBlobExistsOnDisk(studioRoot, wsRoot, blobID) {
				blobID = blobID[:idx]
			}
			if studioBlobExistsOnDisk(studioRoot, wsRoot, blobID) {
				return "", ""
			}
		}
		baseDir := filepath.Dir(filePath)
		var candidates []string
		if strings.HasPrefix(target, "/") {
			trimmed := filepath.FromSlash(strings.TrimPrefix(target, "/"))
			if studioRoot != "" {
				candidates = append(candidates,
					filepath.Join(studioRoot, trimmed),
					filepath.Join(studioRoot, "project", trimmed),
				)
			}
			candidates = append(candidates, filepath.Join(wsRoot, trimmed))
		} else {
			candidates = append(candidates, filepath.Join(baseDir, filepath.FromSlash(target)))
		}
		for _, candidate := range candidates {
			if rel, err := filepath.Rel(wsRoot, candidate); err == nil && filepath.IsLocal(rel) {
				if st, statErr := os.Stat(candidate); statErr == nil && st.Mode().IsRegular() {
					if studioRoot != "" {
						return "", ""
					}
					if tagName != "a" {
						return "", fmt.Sprintf("Local asset %s=%q exists in workspace; inline it if delivering as a standalone sandboxed HTML widget.", attrName, val)
					}
					return "", ""
				}
			}
		}
	}
	return fmt.Sprintf("unresolved local %s=%q on <%s>", attrName, val, tagName),
		"Inline CSS/JS directly (<style>/<script>) and embed local images as inline SVG or data: URIs."
}

var reSVGDrawable = regexp.MustCompile(`(?i)<(path|rect|circle|ellipse|line|polyline|polygon|text|image|use|foreignobject)\b`)
var reSVGRefTag = regexp.MustCompile(`(?is)<(image|use|a|script|feimage)\b([^>]*)>`)

func qaCheckSVG(src, filePath, wsRoot string) (issues, suggestions []string) {
	cleaned := reHTMLComment.ReplaceAllString(src, "")
	low := strings.ToLower(cleaned)
	if !strings.Contains(low, "<svg") || !strings.Contains(low, "</svg>") {
		issues = appendUniqueStrings(issues, "invalid or unclosed <svg> root element")
		suggestions = appendUniqueStrings(suggestions, "Ensure the SVG document starts with <svg ... viewBox=\"...\"> and closes with </svg>.")
	}
	if !checkBalancedRawTag(cleaned, reStyleToken, "style") {
		issues = appendUniqueStrings(issues, "unclosed <style> tag inside SVG")
	}
	if !checkBalancedRawTag(cleaned, reScriptToken, "script") {
		issues = appendUniqueStrings(issues, "unclosed <script> tag inside SVG")
	}
	if !reSVGDrawable.MatchString(cleaned) {
		issues = appendUniqueStrings(issues, "empty SVG body: no drawable shapes or text elements")
		suggestions = appendUniqueStrings(suggestions, "Add visible vector primitives (<path>, <rect>, <circle>, <text>, etc.) inside <svg>.")
	}
	if strings.Contains(low, "<svg") && !strings.Contains(low, "viewbox=") {
		suggestions = appendUniqueStrings(suggestions, "Add a viewBox attribute on <svg> so vector diagrams scale crisply across preview widths.")
	}
	for _, tm := range reSVGRefTag.FindAllStringSubmatch(cleaned, -1) {
		tagName := strings.ToLower(tm[1])
		for _, am := range reAttrPair.FindAllStringSubmatch(tm[2], -1) {
			attrName := strings.ToLower(am[1])
			val := strings.TrimSpace(am[2] + am[3] + am[4])
			issue, sug := checkLocalResourceRef(tagName, attrName, val, filePath, wsRoot)
			if issue != "" {
				issues = appendUniqueStrings(issues, issue)
			}
			if sug != "" {
				suggestions = appendUniqueStrings(suggestions, sug)
			}
		}
	}
	return issues, suggestions
}

var mermaidKeywords = []string{
	"flowchart", "graph", "sequencediagram", "classdiagram", "statediagram-v2", "statediagram",
	"erdiagram", "gantt", "pie", "mindmap", "timeline", "journey", "gitgraph", "quadrantchart",
	"requirementdiagram", "c4context", "c4container", "c4component", "c4dynamic", "c4deployment",
	"sankey-beta", "xychart-beta", "block-beta", "architecture-beta", "kanban", "packet-beta", "zenuml",
}

func hasMermaidHeader(s string) bool {
	lines := nonCommentMermaidLines(s)
	if len(lines) == 0 {
		return false
	}
	first := strings.ToLower(lines[0])
	for _, kw := range mermaidKeywords {
		if first == kw || strings.HasPrefix(first, kw+" ") || strings.HasPrefix(first, kw+"\t") || strings.HasPrefix(first, kw+":") {
			return true
		}
	}
	return false
}

func nonCommentMermaidLines(src string) []string {
	rawLines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	idx := 0
	for idx < len(rawLines) && strings.TrimSpace(rawLines[idx]) == "" {
		idx++
	}
	if idx < len(rawLines) && strings.TrimSpace(rawLines[idx]) == "---" {
		idx++
		for idx < len(rawLines) && strings.TrimSpace(rawLines[idx]) != "---" {
			idx++
		}
		if idx < len(rawLines) {
			idx++
		}
	}
	var out []string
	for ; idx < len(rawLines); idx++ {
		line := strings.TrimSpace(rawLines[idx])
		if line == "" || strings.HasPrefix(line, "%%") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func qaCheckMermaid(src string) (issues, suggestions []string) {
	lines := nonCommentMermaidLines(src)
	if len(lines) == 0 {
		return []string{"empty Mermaid diagram body"},
			[]string{"Add a diagram declaration (e.g. flowchart TD) followed by nodes and edges."}
	}
	if !hasMermaidHeader(src) {
		issues = appendUniqueStrings(issues, fmt.Sprintf("Mermaid diagram lacks a valid diagram header (got %q)", truncateRunes(lines[0], 48)))
		suggestions = appendUniqueStrings(suggestions, "Start Mermaid diagrams with flowchart TD, sequenceDiagram, stateDiagram-v2, erDiagram, or classDiagram.")
	} else if len(lines) < 2 {
		issues = appendUniqueStrings(issues, "empty Mermaid diagram body: header has no nodes or edges")
		suggestions = appendUniqueStrings(suggestions, "Add diagram nodes and transitions below the Mermaid header.")
	}
	return issues, suggestions
}

func countBlockContent(blocks []formats.Block) (textBlocks int, totalRunes int, hasImage bool, maxTableCols int) {
	for _, b := range blocks {
		if p := b.Paragraph; p != nil {
			for _, r := range p.Runs {
				if r.Image != nil {
					hasImage = true
				}
			}
			txt := strings.TrimSpace(p.Text)
			if txt != "" {
				textBlocks++
				totalRunes += utf8.RuneCountInString(txt)
			}
		}
		if t := b.Table; t != nil {
			for _, row := range t.Rows {
				cols := 0
				for _, cell := range row.Cells {
					span := cell.ColSpan
					if span < 1 {
						span = 1
					}
					cols += span
					tb, tr, img, subCols := countBlockContent(cell.Blocks)
					textBlocks += tb
					totalRunes += tr
					hasImage = hasImage || img
					if subCols > maxTableCols {
						maxTableCols = subCols
					}
				}
				if cols > maxTableCols {
					maxTableCols = cols
				}
			}
		}
	}
	return textBlocks, totalRunes, hasImage, maxTableCols
}

func qaCheckDOCX(data []byte) (issues, suggestions []string) {
	doc, err := formats.ParseDOCX(data)
	if err != nil {
		return []string{fmt.Sprintf("invalid DOCX structure: %v", err)},
			[]string{"Rebuild the .docx package with valid OOXML word/document.xml structure."}
	}
	tb, tr, hasImg, maxCols := countBlockContent(doc.Blocks)
	if tb == 0 && tr == 0 && !hasImg && strings.TrimSpace(doc.Text) == "" {
		issues = appendUniqueStrings(issues, "empty DOCX body: document contains no paragraphs, tables, or images")
		suggestions = appendUniqueStrings(suggestions, "Populate the Word document with headings and body sections before delivery.")
	}
	for _, iss := range doc.Issues {
		if iss.Feature == "link destination" || iss.Feature == "image" {
			issues = appendUniqueStrings(issues, fmt.Sprintf("unresolved DOCX %s in %s", iss.Feature, iss.Location))
			suggestions = appendUniqueStrings(suggestions, "Ensure all hyperlinks and embedded drawings have valid OOXML relationship targets.")
		}
	}
	if maxCols >= 8 {
		suggestions = appendUniqueStrings(suggestions, fmt.Sprintf("DOCX table has %d columns; consider landscape page orientation or moving wide data to XLSX.", maxCols))
	}
	return issues, suggestions
}

func qaCheckPPTX(data []byte) (issues, suggestions []string) {
	deck, err := formats.ParsePPTX(data)
	if err != nil {
		return []string{fmt.Sprintf("invalid PPTX structure: %v", err)},
			[]string{"Rebuild the .pptx package with valid ppt/presentation.xml and slide parts."}
	}
	if len(deck.Slides) == 0 {
		return []string{"empty PPTX presentation: 0 slides"},
			[]string{"Add at least one content slide to the presentation."}
	}
	for i, slide := range deck.Slides {
		slideNum := i + 1
		textBlocks := 0
		totalRunes := 0
		hasImage := false
		for _, sh := range slide.Shapes {
			if sh.Image != nil {
				hasImage = true
			}
			tb, tr, img, _ := countBlockContent(sh.Blocks)
			textBlocks += tb
			totalRunes += tr
			hasImage = hasImage || img
		}
		if textBlocks == 0 && !hasImage {
			issues = appendUniqueStrings(issues, fmt.Sprintf("slide %d is empty (no text blocks or images)", slideNum))
			suggestions = appendUniqueStrings(suggestions, fmt.Sprintf("Populate or remove empty slide %d.", slideNum))
			continue
		}
		if textBlocks > 12 {
			issues = appendUniqueStrings(issues, fmt.Sprintf("slide %d is overloaded with %d text blocks (> 12), risking overlap", slideNum, textBlocks))
			suggestions = appendUniqueStrings(suggestions, "Split overloaded slides so each slide stays within <= 12 text blocks.")
		}
		if totalRunes > 450 {
			issues = appendUniqueStrings(issues, fmt.Sprintf("slide %d contains %d characters (> 450), risking text overflow or overlap", slideNum, totalRunes))
			suggestions = appendUniqueStrings(suggestions, "Trim slide copy below 450 characters per slide and move detailed prose to speaker notes.")
		}
	}
	return issues, suggestions
}

func qaCheckXLSX(data []byte) (issues, suggestions []string) {
	wb, err := formats.ParseXLSX(data)
	if err != nil {
		return []string{fmt.Sprintf("invalid XLSX workbook: %v", err)},
			[]string{"Rebuild the .xlsx package with valid xl/workbook.xml and worksheet parts."}
	}
	if len(wb.Sheets) == 0 {
		return []string{"empty XLSX workbook: no worksheets"},
			[]string{"Include at least one populated worksheet."}
	}
	for _, sh := range wb.Sheets {
		nonEmpty := 0
		formulaErrors := 0
		for _, row := range sh.Cells {
			for _, cell := range row {
				if cell.Kind == formats.KindError {
					formulaErrors++
				}
				if cell.Kind != formats.KindEmpty && (strings.TrimSpace(cell.Display) != "" || strings.TrimSpace(cell.Raw) != "") {
					nonEmpty++
				}
			}
		}
		if nonEmpty == 0 {
			for _, row := range sh.Rows {
				for _, val := range row {
					if strings.TrimSpace(val) != "" {
						nonEmpty++
					}
				}
			}
		}
		name := sh.Name
		if name == "" {
			name = "Sheet"
		}
		if nonEmpty == 0 {
			issues = appendUniqueStrings(issues, fmt.Sprintf("empty sheet %q: worksheet contains 0 populated cells", name))
			suggestions = appendUniqueStrings(suggestions, "Populate or delete blank worksheets before delivering the XLSX workbook.")
		}
		if formulaErrors > 0 {
			issues = appendUniqueStrings(issues, fmt.Sprintf("sheet %q contains %d formula error cell(s)", name, formulaErrors))
			suggestions = appendUniqueStrings(suggestions, "Fix broken spreadsheet formulas (#REF!, #DIV/0!, #VALUE!, #NAME?) before delivery.")
		}
	}
	return issues, suggestions
}

func qaCheckCSV(data []byte) (issues, suggestions []string) {
	tbl, err := formats.ParseCSV(data)
	if err != nil {
		return []string{fmt.Sprintf("invalid CSV table: %v", err)},
			[]string{"Ensure consistent delimiter quoting in CSV rows."}
	}
	nonEmpty := 0
	for _, row := range tbl.Rows {
		for _, cell := range row {
			if strings.TrimSpace(cell) != "" {
				nonEmpty++
			}
		}
	}
	if nonEmpty == 0 {
		return []string{"empty sheet: CSV contains no populated cells"},
			[]string{"Populate the CSV table with header and data rows."}
	}
	return nil, nil
}
