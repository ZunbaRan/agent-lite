// Package preview serves short-lived memory grants on a dedicated loopback
// origin. The embedding WebView must also deny external navigation and native
// bridges, including WebRTC permissions, for untrusted documents.
package preview

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"agentlite/internal/artifact/formats"
)

var ErrResourceTooLarge = errors.New("preview: resource exceeds 32 MiB")

const (
	MaxResourceBytes  = 32 << 20
	maxGranted        = 96 << 20
	maxTTL            = 10 * time.Minute
	tokenLength       = 32
	maxWidgetPrompt   = 4000
	widgetPromptLimit = 1200 * time.Millisecond
	widgetPromptPath  = "/__agentlite/widget-prompt"
	widgetGrantHeader = "X-AgentLite-Grant"
	baseCSP           = "default-src 'none'; base-uri 'none'; object-src 'none'; connect-src 'none'; form-action 'none'; worker-src 'none'; font-src 'none'; media-src 'none'; img-src data:; style-src 'unsafe-inline'; "
	widgetBaseCSP     = "default-src 'none'; base-uri 'none'; object-src 'none'; connect-src 'self'; form-action 'none'; worker-src 'none'; font-src 'none'; media-src 'none'; img-src data:; style-src 'unsafe-inline'; "
	staticCSP         = baseCSP + "script-src 'none'; frame-src 'none'; frame-ancestors 'none'; sandbox"
	// staticDocCSP keeps document scripts 100% blocked via script-src 'none'
	// and keeps an opaque sandbox origin, while allowing host-side WKWebView
	// callAsyncJavaScript (which macOS WebKit blocks under bare `sandbox`).
	staticDocCSP  = baseCSP + "script-src 'none'; frame-src 'none'; frame-ancestors 'none'; sandbox allow-scripts"
	playgroundCSP = baseCSP + "script-src 'unsafe-inline'; frame-src about:; frame-ancestors 'none'; sandbox allow-scripts"
	widgetCSP     = widgetBaseCSP + "script-src 'unsafe-inline'; frame-src about:; frame-ancestors 'none'; sandbox allow-scripts"
)

type grant struct {
	mime, csp   string
	data        []byte
	until       time.Time
	promptToken string
	onPrompt    func(string) error
}
type PreviewServer struct {
	server       *http.Server
	host         string
	mu           sync.Mutex
	grants       map[string]grant
	promptGrants map[string]string
	onPrompt     func(string) error
	lastPromptAt time.Time
	nowFn        func() time.Time
	used         int
	closed       bool
	timer        *time.Timer
}

func Start() (*PreviewServer, error) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	return serve(ln), nil
}

func serve(ln net.Listener) *PreviewServer {
	s := &PreviewServer{host: ln.Addr().String(), grants: map[string]grant{}, promptGrants: map[string]string{}}
	s.server = &http.Server{Handler: s, ReadHeaderTimeout: 3 * time.Second, ReadTimeout: 5 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 15 * time.Second, MaxHeaderBytes: 16 << 10}
	go s.server.Serve(ln)
	return s
}

func (s *PreviewServer) now() time.Time {
	if s.nowFn != nil {
		return s.nowFn()
	}
	return time.Now()
}

// SetPromptHandler enables the bidirectional window.sendPrompt bridge on all
// subsequent interactive HTML grants served by this PreviewServer.
func (s *PreviewServer) SetPromptHandler(fn func(prompt string) error) {
	s.mu.Lock()
	s.onPrompt = fn
	s.mu.Unlock()
}

func (s *PreviewServer) Close() error {
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
	}
	clear(s.grants)
	clear(s.promptGrants)
	s.used = 0
	s.mu.Unlock()
	if s.server == nil {
		return nil
	}
	return s.server.Close()
}

func (s *PreviewServer) Origin() string { return "http://" + s.host }

// pruneLocked runs on expiry even when no later requests arrive.
func (s *PreviewServer) pruneLocked() {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	now := s.now()
	var next time.Time
	for id, g := range s.grants {
		if !g.until.After(now) {
			if g.promptToken != "" {
				delete(s.promptGrants, g.promptToken)
			}
			delete(s.grants, id)
			s.used -= len(g.data)
			continue
		}
		if next.IsZero() || next.After(g.until) {
			next = g.until
		}
	}
	if !next.IsZero() {
		delay := next.Sub(now)
		if delay < time.Millisecond {
			delay = time.Millisecond
		}
		s.timer = time.AfterFunc(delay, func() { s.mu.Lock(); defer s.mu.Unlock(); s.pruneLocked() })
	}
}

// Grant returns an absolute resource URL. Data is snapshotted at grant time.
func (s *PreviewServer) Grant(contentType string, data []byte, ttl time.Duration) (string, error) {
	return s.grant(contentType, data, ttl, staticCSP)
}

func (s *PreviewServer) grant(contentType string, data []byte, ttl time.Duration, csp string) (string, error) {
	return s.grantWithPrompt(contentType, data, ttl, csp, "", nil)
}

func (s *PreviewServer) grantWithPrompt(contentType string, data []byte, ttl time.Duration, csp, promptToken string, onPrompt func(string) error) (string, error) {
	if len(data) > MaxResourceBytes {
		return "", ErrResourceTooLarge
	}
	typ, params, err := mime.ParseMediaType(contentType)
	if err != nil || !strings.Contains(typ, "/") || ttl <= 0 || ttl > maxTTL {
		return "", errors.New("preview: invalid grant")
	}
	// HTML must never be reinterpreted in an attacker-selected encoding.
	if typ == "text/html" {
		params = map[string]string{"charset": "utf-8"}
	}
	var buf [24]byte
	if _, err = rand.Read(buf[:]); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return "", http.ErrServerClosed
	}
	if s.grants == nil {
		s.grants = map[string]grant{}
	}
	if s.promptGrants == nil {
		s.promptGrants = map[string]string{}
	}
	if s.used+len(data) > maxGranted || len(s.grants) >= 512 {
		return "", errors.New("preview: grant limit exceeded")
	}
	until := s.now().Add(ttl)
	s.grants[token] = grant{
		mime:        mime.FormatMediaType(typ, params),
		csp:         csp,
		data:        append([]byte(nil), data...),
		until:       until,
		promptToken: promptToken,
		onPrompt:    onPrompt,
	}
	if promptToken != "" {
		s.promptGrants[promptToken] = token
	}
	s.used += len(data)
	s.pruneLocked()
	return s.Origin() + "/r/" + token, nil
}

func (s *PreviewServer) GrantStaticDocument(doc string, ttl time.Duration) (string, error) {
	if len(doc) > MaxResourceBytes {
		return "", ErrResourceTooLarge
	}
	return s.grant("text/html", []byte(doc), ttl, staticDocCSP)
}

// GrantInteractiveHTML accepts only the source, never a caller-supplied wrapper.
// When SetPromptHandler has been configured, it automatically provisions a
// per-grant secret token, widgetCSP (connect-src 'self'), and window.sendPrompt.
func (s *PreviewServer) GrantInteractiveHTML(source string, ttl time.Duration) (string, error) {
	if len(source) > MaxResourceBytes {
		return "", ErrResourceTooLarge
	}
	s.mu.Lock()
	hasPrompt := s.onPrompt != nil
	s.mu.Unlock()
	if hasPrompt {
		return s.GrantInteractiveWidget(source, ttl, nil)
	}
	return s.grant("text/html", []byte(UntrustedSandboxHTML(source)), ttl, playgroundCSP)
}

// GrantInteractiveWidget grants an interactive HTML document wired with a
// per-grant cryptographic prompt token, widgetCSP (connect-src 'self'),
// window.sendPrompt(text), and ResizeObserver height reporting.
func (s *PreviewServer) GrantInteractiveWidget(source string, ttl time.Duration, onPrompt func(prompt string) error) (string, error) {
	if len(source) > MaxResourceBytes {
		return "", ErrResourceTooLarge
	}
	var secret [24]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	promptToken := base64.RawURLEncoding.EncodeToString(secret[:])
	doc := injectWidgetBootstrapHTML(source, promptToken)
	return s.grantWithPrompt("text/html", []byte(doc), ttl, widgetCSP, promptToken, onPrompt)
}

// GrantHTMLDocument permits scripts only for canonical escaped srcdoc shells.
// All other HTML, including documents passed directly, is scriptless.
func (s *PreviewServer) GrantHTMLDocument(doc string, ttl time.Duration) (string, error) {
	csp := staticCSP
	if len(doc) <= MaxResourceBytes && strings.HasPrefix(doc, framePrefix) && strings.HasSuffix(doc, frameSuffix) {
		payload := strings.TrimSuffix(strings.TrimPrefix(doc, framePrefix), frameSuffix)
		if html.EscapeString(html.UnescapeString(payload)) == payload {
			csp = playgroundCSP
		}
	}
	return s.grant("text/html", []byte(doc), ttl, csp)
}

func (s *PreviewServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-store")
	h.Set("Content-Security-Policy", staticCSP)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), usb=(), display-capture=(), payment=()")
	h.Set("X-DNS-Prefetch-Control", "off")
	if r.Host != s.host || r.URL.IsAbs() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if r.URL.Path == widgetPromptPath && r.RequestURI == r.URL.Path && r.URL.RawPath == "" {
		s.handleWidgetPrompt(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if len(r.URL.Path) != 3+tokenLength || !strings.HasPrefix(r.URL.Path, "/r/") || r.RequestURI != r.URL.Path || r.URL.RawPath != "" {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	g, ok := s.grants[r.URL.Path[3:]]
	now := s.now()
	s.mu.Unlock()
	if !ok || !now.Before(g.until) {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", g.mime)
	h.Set("Content-Security-Policy", g.csp)
	// Only PDFs need partial responses. Always deliver the complete
	// sandbox wrapper for interactive documents.
	if g.mime == "application/pdf" {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(g.data))
		return
	}
	h.Set("Content-Length", strconv.Itoa(len(g.data)))
	if r.Method != http.MethodHead {
		w.Write(g.data)
	}
}

const shellHead = `<!doctype html><html><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><style>
:root{color-scheme:light dark;--paper:Canvas;--ink:CanvasText;--rule:GrayText}
body{margin:0;color:var(--ink);background:var(--paper);font:16px/1.6 system-ui;overflow-wrap:anywhere}
main{max-width:52rem;padding:2rem;margin:auto}pre{white-space:pre-wrap}
img{max-width:100%}table{border-collapse:collapse}td{border:1px solid var(--rule);padding:.3rem .6rem}
iframe{display:block;border:0;width:100%;height:100vh}</style>`

func trustedShellHead(dark bool) string {
	vars := `:root{color-scheme:light;--paper:#FFFFFF;--ink:#1A1C21;--ink2:#44474F;--surface:#F5F6F8;--rule:#E3E5EA}`
	if dark {
		vars = `:root{color-scheme:dark;--paper:#15161B;--ink:#F2F3F7;--ink2:#A6ACBC;--surface:#252730;--rule:#3F4350}`
	}
	return `<!doctype html><html><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><style>` + vars + `
*,*::before,*::after{box-sizing:border-box}
body{margin:0;color:var(--ink);background:var(--paper);font:14px/1.65 -apple-system,BlinkMacSystemFont,"SF Pro Text","PingFang SC",system-ui,sans-serif;overflow-wrap:anywhere;-webkit-font-smoothing:antialiased}
main{max-width:46rem;padding:clamp(14px,4vw,32px);margin:auto;overflow-x:hidden}
h1{font-size:1.35rem;line-height:1.35;margin:0 0 .75rem;font-weight:650;letter-spacing:-.01em}
h2{font-size:1.12rem;line-height:1.4;margin:1.25rem 0 .5rem;font-weight:600}
h3,h4,h5,h6{font-size:1rem;line-height:1.4;margin:1rem 0 .4rem;font-weight:600}
p{margin:0 0 .65rem;min-height:1em}
p,h1,h2,h3,h4,h5,h6{white-space:pre-wrap;tab-size:4}
code{font: .93em ui-monospace,Menlo,monospace;background:var(--surface);color:var(--ink);padding:.08em .25em;border-radius:4px}
blockquote{border-left:3px solid var(--ink2);background:var(--surface);margin:.8em 0;padding:.75em 1em;border-radius:0 6px 6px 0}
blockquote p:last-child,td p:last-child,th p:last-child,li p{margin-bottom:0}
.link{border-bottom:1px dotted currentColor}.destination,.caption{font-size:.82em;background:var(--surface);color:var(--ink2);border-radius:6px;padding:2px 5px;margin-left:.4em}
.picture{display:block;text-align:center;margin:.8em auto}.picture img{display:block;margin:0 auto;border-radius:5px;object-fit:contain}
ul,ol{margin:0 0 .75rem;padding-left:1.35rem}li{margin:.2rem 0}
pre{white-space:pre-wrap;background:var(--surface);border:1px solid var(--rule);border-radius:8px;padding:10px 12px;font:12.5px/1.5 ui-monospace,SFMono-Regular,Menlo,monospace}
img{max-width:100%;height:auto}
main.svg-main{max-width:none;padding:20px 24px;display:flex;justify-content:center;align-items:flex-start}
.svg-stage{display:flex;justify-content:center;width:100%;overflow:auto}
.svg-stage svg{display:block;margin:0 auto;max-width:none;height:auto;user-select:text;-webkit-user-select:text}
.svg-stage svg text{cursor:text;user-select:text;-webkit-user-select:text}
.table-wrap{display:block;width:100%;max-width:100%;overflow-x:auto;overflow-y:hidden;-webkit-overflow-scrolling:touch;margin:.8rem 0;border:1px solid var(--rule);border-radius:8px;scrollbar-width:thin}
.table-wrap::-webkit-scrollbar{height:7px}
.table-wrap::-webkit-scrollbar-track{background:transparent}
.table-wrap::-webkit-scrollbar-thumb{background:var(--rule);border-radius:4px}
table{border-collapse:collapse;width:100%;font-size:12.5px;overflow-wrap:break-word;table-layout:auto}
.table-wrap table{border-style:hidden}
th,td{min-width:4.5em;max-width:24em;overflow-wrap:break-word;word-break:break-word;border:1px solid var(--rule);padding:6px 8px;vertical-align:top;text-align:left}
th{background:var(--surface);font-weight:600}</style>`
}

// TrustedShellHTML accepts the semantic subset produced by ParseDOCX, SVG
// as a non-interactive image, or Markdown with headings and list items.
func TrustedShellHTML(kind, title, content string) string {
	return TrustedShellHTMLThemed(kind, title, content, false)
}

// TrustedShellHTMLThemed renders TrustedShellHTML pinned to Agent Lite's
// active Paper (dark=false) or Dark (dark=true) palette rather than letting
// the host OS dark-mode setting override the app skin inside WKWebView.
func TrustedShellHTMLThemed(kind, title, content string, dark bool) string {
	var body strings.Builder
	mainClass := ""
	switch strings.ToLower(kind) {
	case "docx":
		// Rebuild only fixed tags without attributes. Decode entities exactly once.
		for len(content) > 0 {
			before, after, ok := strings.Cut(content, "<")
			body.WriteString(html.EscapeString(html.UnescapeString(before)))
			if !ok {
				break
			}
			tag, rest, closed := strings.Cut(after, ">")
			if !closed {
				body.WriteString("&lt;" + html.EscapeString(after))
				break
			}
			switch strings.TrimPrefix(tag, "/") {
			case "p", "h1", "h2", "h3", "h4", "h5", "h6", "table", "tr", "td", "ul", "ol", "li", "br":
				body.WriteString("<" + tag + ">")
			default:
				body.WriteString(html.EscapeString("<" + tag + ">"))
			}
			content = rest
		}
	case "svg", "image/svg+xml":
		mainClass = ` class="svg-main"`
		if safeSVG, ok := sanitizeInlineSVG(content); ok {
			body.WriteString(`<div class="svg-stage">` + safeSVG + `</div>`)
		} else {
			body.WriteString(`<div class="svg-stage"><img alt="" src="data:image/svg+xml;base64,` + base64.StdEncoding.EncodeToString([]byte(content)) + `"></div>`)
		}
	case "md", "markdown", "text/markdown":
		for line := range strings.SplitSeq(content, "\n") {
			tag := "p"
			if n := len(line) - len(strings.TrimLeft(line, "#")); n >= 1 && n <= 6 && strings.HasPrefix(line[n:], " ") {
				tag = "h" + string(rune('0'+n))
				line = line[n+1:]
			} else if strings.HasPrefix(line, "- ") {
				line = "• " + line[2:]
			}
			body.WriteString("<" + tag + ">" + html.EscapeString(line) + "</" + tag + ">")
		}
	default:
		body.WriteString("<pre>" + html.EscapeString(content) + "</pre>")
	}
	return trustedShellHead(dark) + "<title>" + html.EscapeString(title) + "</title></head><body><main" + mainClass + ">" + body.String() + "</main></body></html>"
}

// sanitizeInlineSVG parses raw XML and re-serializes only pure vector/text SVG
// elements and safe presentation attributes, stripping scripts, event handlers,
// foreignObject, external URLs, and styles so inline SVG diagrams support crisp
// vector scaling and native DOM text selection ("批注选区") under staticDocCSP.
func sanitizeInlineSVG(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > MaxResourceBytes {
		return "", false
	}
	dec := xml.NewDecoder(strings.NewReader(trimmed))
	var out strings.Builder
	var stack []string
	skipDepth := 0
	seenRoot := false

	allowedTag := func(name string) (string, bool) {
		switch strings.ToLower(name) {
		case "svg":
			return "svg", true
		case "defs":
			return "defs", true
		case "marker":
			return "marker", true
		case "g":
			return "g", true
		case "path":
			return "path", true
		case "rect":
			return "rect", true
		case "circle":
			return "circle", true
		case "ellipse":
			return "ellipse", true
		case "line":
			return "line", true
		case "polyline":
			return "polyline", true
		case "polygon":
			return "polygon", true
		case "text":
			return "text", true
		case "tspan":
			return "tspan", true
		case "lineargradient":
			return "linearGradient", true
		case "radialgradient":
			return "radialGradient", true
		case "stop":
			return "stop", true
		case "clippath":
			return "clipPath", true
		case "title":
			return "title", true
		case "desc":
			return "desc", true
		default:
			return "", false
		}
	}
	allowedAttr := func(name string) (string, bool) {
		switch strings.ToLower(name) {
		case "viewbox":
			return "viewBox", true
		case "refx":
			return "refX", true
		case "refy":
			return "refY", true
		case "markerwidth":
			return "markerWidth", true
		case "markerheight":
			return "markerHeight", true
		case "markerunits":
			return "markerUnits", true
		case "gradientunits":
			return "gradientUnits", true
		case "gradienttransform":
			return "gradientTransform", true
		case "clippathunits":
			return "clipPathUnits", true
		case "preserveaspectratio":
			return "preserveAspectRatio", true
		case "width", "height", "x", "y", "x1", "y1", "x2", "y2",
			"cx", "cy", "r", "rx", "ry", "d", "points", "id", "orient",
			"fill", "fill-opacity", "fill-rule",
			"stroke", "stroke-width", "stroke-opacity", "stroke-dasharray", "stroke-dashoffset", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit",
			"marker-start", "marker-mid", "marker-end", "clip-path",
			"font-family", "font-size", "font-weight", "font-style", "text-anchor", "dominant-baseline", "letter-spacing",
			"opacity", "transform", "offset", "stop-color", "stop-opacity":
			return strings.ToLower(name), true
		default:
			return "", false
		}
	}
	safeAttrVal := func(val string) bool {
		if strings.ContainsAny(val, "<>") {
			return false
		}
		low := strings.ToLower(val)
		if strings.Contains(low, "javascript:") || strings.Contains(low, "data:") || strings.Contains(low, "http:") || strings.Contains(low, "https:") || strings.Contains(low, "//") || strings.Contains(low, "expression(") {
			return false
		}
		if idx := strings.Index(low, "url("); idx >= 0 {
			rest := strings.TrimSpace(low[idx+4:])
			rest = strings.TrimLeft(rest, `"' `)
			if !strings.HasPrefix(rest, "#") {
				return false
			}
		}
		return true
	}

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", false
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if skipDepth > 0 {
				skipDepth++
				continue
			}
			canon, ok := allowedTag(t.Name.Local)
			if !seenRoot {
				if canon != "svg" {
					return "", false
				}
				seenRoot = true
			}
			if !ok {
				skipDepth = 1
				continue
			}
			stack = append(stack, canon)
			out.WriteByte('<')
			out.WriteString(canon)
			if len(stack) == 1 && canon == "svg" {
				out.WriteString(` xmlns="http://www.w3.org/2000/svg"`)
			}
			for _, a := range t.Attr {
				if a.Name.Space != "" && !strings.EqualFold(a.Name.Space, "http://www.w3.org/2000/svg") {
					continue
				}
				aname, ok := allowedAttr(a.Name.Local)
				if !ok || !safeAttrVal(a.Value) {
					continue
				}
				out.WriteByte(' ')
				out.WriteString(aname)
				out.WriteString(`="`)
				out.WriteString(html.EscapeString(a.Value))
				out.WriteByte('"')
			}
			out.WriteByte('>')
		case xml.EndElement:
			if skipDepth > 0 {
				skipDepth--
				continue
			}
			if len(stack) == 0 {
				return "", false
			}
			canon := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			out.WriteString("</")
			out.WriteString(canon)
			out.WriteByte('>')
		case xml.CharData:
			if skipDepth > 0 || len(stack) == 0 {
				continue
			}
			top := stack[len(stack)-1]
			if top == "text" || top == "tspan" || top == "title" || top == "desc" {
				out.WriteString(html.EscapeString(string(t)))
			}
		}
	}
	if !seenRoot || len(stack) != 0 {
		return "", false
	}
	return out.String(), true
}

const framePrefix = shellHead + `</head><body><iframe sandbox="allow-scripts" referrerpolicy="no-referrer" srcdoc="`
const frameSuffix = `"></iframe></body></html>`

func UntrustedSandboxHTML(source string) string {
	inner := `<meta http-equiv="Content-Security-Policy" content="` + baseCSP + `script-src 'unsafe-inline'; frame-src 'none'"><meta name="referrer" content="no-referrer">` + source
	return framePrefix + html.EscapeString(inner) + frameSuffix
}

func injectWidgetBootstrapHTML(source, promptToken string) string {
	script := `<meta charset="utf-8"><meta name="referrer" content="no-referrer"><script>(function(){` +
		`var __lastPromptAt=0;` +
		`var __grantToken="` + promptToken + `";` +
		`var __hostQueue=[];` +
		`var __hostWaiter=null;` +
		`function __pushHostEvent(ev){` +
		`if(__hostWaiter){var fn=__hostWaiter;__hostWaiter=null;fn([ev]);return;}` +
		`if(__hostQueue.length<32){__hostQueue.push(ev);}` +
		`}` +
		`Object.defineProperty(window,"__alAwaitHostEvents",{configurable:false,writable:false,value:function(){` +
		`window.__alHostPullActive=true;` +
		`if(__hostQueue.length>0){var batch=__hostQueue.splice(0,__hostQueue.length);return Promise.resolve(batch);}` +
		`return new Promise(function(resolve){__hostWaiter=resolve;});` +
		`}});` +
		`window.sendPrompt = async function(text){` +
		`if(typeof text !== 'string'){throw new TypeError('sendPrompt expects a string');}` +
		`var trimmed=text.trim();` +
		`if(trimmed.length<1||trimmed.length>` + strconv.Itoa(maxWidgetPrompt) + `){throw new RangeError('sendPrompt length must be 1..4000');}` +
		`if(!(navigator.userActivation && navigator.userActivation.isActive)){throw new Error('sendPrompt requires user activation');}` +
		`var now=Date.now();` +
		`if(now-__lastPromptAt<1200){throw new Error('sendPrompt debounced (1200ms)');}` +
		`__lastPromptAt=now;` +
		`if(window.__alHostPullActive){__pushHostEvent({kind:"prompt",prompt:trimmed});return true;}` +
		`var res=await fetch("/__agentlite/widget-prompt",{method:"POST",headers:{"Content-Type":"application/json","X-AgentLite-Grant":__grantToken},body:JSON.stringify({prompt:trimmed})});` +
		`if(!res.ok){throw new Error("sendPrompt HTTP "+res.status);}` +
		`return true;` +
		`};` +
		`try{Object.defineProperty(window,"sendPrompt",{configurable:false,writable:false});}catch(_){}` +
		`var __syncHeight=function(){if(document&&document.documentElement){window.__agentLiteContentHeight=document.documentElement.scrollHeight;}};` +
		`__syncHeight();` +
		`if(typeof ResizeObserver==="function"){` +
		`var __ro=new ResizeObserver(__syncHeight);` +
		`if(document&&document.documentElement){__ro.observe(document.documentElement);}` +
		`else{window.addEventListener("DOMContentLoaded",function(){if(document&&document.documentElement){__ro.observe(document.documentElement);}__syncHeight();});}` +
		`}` +
		`})();</script>`
	trimmed := strings.TrimLeft(source, " \t\r\n")
	insertAt := 0
	scan := trimmed
	for strings.HasPrefix(scan, "<!--") {
		endC := strings.Index(scan[4:], "-->")
		if endC < 0 {
			break
		}
		adv := 4 + endC + 3
		insertAt += adv
		scan = scan[adv:]
		ws := len(scan) - len(strings.TrimLeft(scan, " \t\r\n"))
		insertAt += ws
		scan = scan[ws:]
	}
	if len(scan) >= 9 && strings.EqualFold(scan[:9], "<!doctype") {
		if end := strings.IndexByte(scan, '>'); end >= 0 {
			cut := insertAt + end + 1
			return trimmed[:cut] + script + trimmed[cut:]
		}
	}
	return "<!doctype html>" + script + source
}

func (s *PreviewServer) handleWidgetPrompt(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" && origin != "null" && origin != s.Origin() {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if origin == "null" || origin == s.Origin() {
		h.Set("Access-Control-Allow-Origin", origin)
		h.Set("Vary", "Origin")
	}
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Content-Type, "+widgetGrantHeader)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		h.Set("Allow", "POST, OPTIONS")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	token := strings.TrimSpace(r.Header.Get(widgetGrantHeader))
	if len(token) != tokenLength {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	s.mu.Lock()
	checkNow := s.now()
	grantID, exists := s.promptGrants[token]
	g, ok := s.grants[grantID]
	validGrant := !s.closed && exists && ok && g.promptToken != "" &&
		subtle.ConstantTimeCompare([]byte(token), []byte(g.promptToken)) == 1 &&
		checkNow.Before(g.until) && (g.onPrompt != nil || s.onPrompt != nil)
	s.mu.Unlock()
	if !validGrant {
		w.WriteHeader(http.StatusForbidden)
		return
	}

	var payload struct {
		Prompt *string `json:"prompt"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 32<<10))
	if err := dec.Decode(&payload); err != nil || payload.Prompt == nil {
		http.Error(w, "invalid widget prompt JSON", http.StatusBadRequest)
		return
	}
	prompt := strings.TrimSpace(*payload.Prompt)
	if !utf8.ValidString(prompt) || strings.IndexByte(prompt, 0) >= 0 {
		http.Error(w, "invalid UTF-8 prompt", http.StatusBadRequest)
		return
	}
	nRunes := utf8.RuneCountInString(prompt)
	if nRunes < 1 || nRunes > maxWidgetPrompt {
		http.Error(w, "prompt must be 1..4000 runes", http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	now := s.now()
	grantID, exists = s.promptGrants[token]
	g, ok = s.grants[grantID]
	if s.closed || !exists || !ok || g.promptToken == "" ||
		subtle.ConstantTimeCompare([]byte(token), []byte(g.promptToken)) != 1 ||
		!now.Before(g.until) {
		s.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	fn := g.onPrompt
	if fn == nil {
		fn = s.onPrompt
	}
	if fn == nil {
		s.mu.Unlock()
		w.WriteHeader(http.StatusForbidden)
		return
	}
	if !s.lastPromptAt.IsZero() && now.Sub(s.lastPromptAt) < widgetPromptLimit {
		s.mu.Unlock()
		http.Error(w, "widget prompt rate limited", http.StatusTooManyRequests)
		return
	}
	s.lastPromptAt = now
	s.mu.Unlock()

	if err := fn(prompt); err != nil {
		http.Error(w, "prompt rejected", http.StatusInternalServerError)
		return
	}
	h.Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// officeHTML emits only fixed elements, escaped text and validated CSS values.
// Limit generated output separately from the package and decoded image limits.
type officeHTML struct {
	b          strings.Builder
	err        error
	slideWidth int
	adaptDark  bool
}

func (w *officeHTML) put(s string) {
	if len(s) > MaxResourceBytes-w.b.Len() {
		w.err = ErrResourceTooLarge
	}
	if w.err == nil {
		w.b.WriteString(s)
	}
}
func (w *officeHTML) text(s string) {
	if w.err != nil {
		return
	}
	if len(s) > MaxResourceBytes-w.b.Len() {
		w.err = ErrResourceTooLarge
		return
	}
	w.put(html.EscapeString(s))
}
func hexColor(v string) bool {
	if len(v) != 6 {
		return false
	}
	for _, r := range v {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}
func parseHexRGB(v string) (int, int, int) {
	value, _ := strconv.ParseUint(v, 16, 24)
	return int((value >> 16) & 255), int((value >> 8) & 255), int(value & 255)
}

func clampByte(v int) int {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

func formatHexRGB(r, g, b int) string {
	return fmt.Sprintf("%02X%02X%02X", clampByte(r), clampByte(g), clampByte(b))
}

func presentationCSS(align, fill, color string) string {
	return presentationCSSThemed(align, fill, color, false)
}

func presentationCSSThemed(align, fill, color string, adaptDark bool) string {
	css := ""
	switch align {
	case "center", "left", "right", "justify":
		css = "text-align:" + align + ";"
	}
	bgDark := adaptDark
	if hexColor(fill) {
		r, g, b := parseHexRGB(fill)
		lum := (r*299 + g*587 + b*114) / 1000
		if adaptDark && lum >= 180 {
			// Remap light Word callout/table shading onto a cohesive dark surface
			// while preserving subtle hue tint.
			minC := min(r, min(g, b))
			r = clampByte(36 - (255-r)/3 + (r-minC)/5)
			g = clampByte(38 - (255-g)/3 + (g-minC)/5)
			b = clampByte(46 - (255-b)/3 + (b-minC)/5)
			fill = formatHexRGB(r, g, b)
			lum = (r*299 + g*587 + b*114) / 1000
		}
		css += "background-color:#" + fill + ";"
		if lum < 128 {
			css += "color:#F2F3F7;"
			bgDark = true
		} else {
			css += "color:#1A1C21;"
			bgDark = false
		}
	}
	if hexColor(color) {
		r, g, b := parseHexRGB(color)
		lum := (r*299 + g*587 + b*114) / 1000
		if bgDark && lum < 145 {
			maxC, minC := max(r, max(g, b)), min(r, min(g, b))
			if maxC-minC < 28 {
				// Neutral dark gray / black text (e.g. #555555 subtitles) -> crisp dark-mode ink.
				// Map lum 0..144 -> light ink 242..168 so contrast stays >= 6.5:1 on #15161B.
				t := 242 - (lum * 74 / 145)
				color = formatHexRGB(t, clampByte(t+2), clampByte(t+8))
			} else {
				// Chromatic dark ink (e.g. dark red warning, dark blue link) -> lift toward
				// white while preserving hue for >= 5.5:1 contrast on #15161B.
				target := 158
				num := target - lum
				den := max(1, 255-lum)
				r = r + (255-r)*num/den
				g = g + (255-g)*num/den
				b = b + (255-b)*num/den
				color = formatHexRGB(r, g, b)
			}
		}
		css += "color:#" + color + ";"
	}
	return css
}
func (w *officeHTML) open(tag, css string) {
	w.put("<" + tag)
	if css != "" {
		w.put(` style="` + css + `"`)
	}
	w.put(">")
}
func (w *officeHTML) image(r *formats.Raster) {
	if r.DataURI() == "" {
		return
	}
	w.put(`<img alt="`)
	w.text(r.Alt)
	w.put(`" src="`)
	w.put(r.DataURI())
	w.put(`">`)
}
func (w *officeHTML) run(r formats.Run) {
	if r.Image != nil {
		w.put(`<span class="picture">`)
		w.image(r.Image)
		if r.Image.Alt != "" {
			w.put(`<span class="caption">`)
			w.text(r.Image.Alt)
			w.put("</span>")
		}
		w.put("</span>")
		return
	}
	css := presentationCSSThemed("", r.FillHex, r.Color, w.adaptDark)
	if w.slideWidth > 0 && r.Size > 0 && r.Size <= 400 {
		css += fmt.Sprintf("font-size:%.4fcqw;", r.Size*1270000/float64(w.slideWidth))
	}
	if r.Link != "" {
		w.put(`<span class="link" title="`)
		w.text(r.Link)
		w.put(`">`)
	}
	if css != "" {
		w.open("span", css)
	}
	var tags []string
	for i, on := range []bool{r.Bold, r.Italic, r.Underline, r.Strike, r.Vertical == "superscript", r.Vertical == "subscript", r.Code} {
		if on {
			tag := [...]string{"strong", "em", "u", "s", "sup", "sub", "code"}[i]
			tags = append(tags, tag)
			w.put("<" + tag + ">")
		}
	}
	w.text(r.Text)
	for i := len(tags) - 1; i >= 0; i-- {
		w.put("</" + tags[i] + ">")
	}
	if css != "" {
		w.put("</span>")
	}
	if r.Link != "" {
		w.put(`</span><span class="destination">`)
		w.text(r.Link)
		w.put("</span>")
	}
}
func (w *officeHTML) paragraph(p *formats.Paragraph) {
	tag := "p"
	if p.Level > 0 {
		tag = "h" + strconv.Itoa(min(6, p.Level))
	} else if p.Code {
		tag = "pre"
	}
	if p.Quote || p.FillHex != "" {
		w.open("blockquote", presentationCSSThemed("", p.FillHex, "", w.adaptDark))
	}
	w.open(tag, presentationCSSThemed(p.Align, "", "", w.adaptDark))
	if len(p.Runs) == 0 {
		w.text(p.Text)
	}
	for _, r := range p.Runs {
		if w.err != nil {
			return
		}
		w.run(r)
	}
	w.put("</" + tag + ">")
	if p.Quote || p.FillHex != "" {
		w.put("</blockquote>")
	}
}
func (w *officeHTML) blocks(blocks []formats.Block) {
	type list struct{ tag, id string }
	var stack []list
	closeTo := func(n int) {
		for len(stack) > n {
			i := len(stack) - 1
			w.put("</li></" + stack[i].tag + ">")
			stack = stack[:i]
		}
	}
	for _, block := range blocks {
		if w.err != nil {
			return
		}
		p := block.Paragraph
		if p == nil || !p.List {
			closeTo(0)
		} else {
			depth := 1 + min(8, max(0, p.ListLevel))
			current := list{"ul", p.ListID}
			if p.Ordered {
				current.tag = "ol"
			}
			closeTo(depth)
			if len(stack) == depth {
				if stack[depth-1] == current {
					w.put("</li><li>")
				} else {
					closeTo(depth - 1)
				}
			}
			for len(stack) < depth {
				w.put("<" + current.tag)
				if p.Ordered {
					if p.Start > 1 && p.Start <= 1000000 {
						w.put(fmt.Sprintf(` start="%d"`, p.Start))
					}
					if typ := map[string]string{"lowerLetter": "a", "upperLetter": "A", "lowerRoman": "i", "upperRoman": "I"}[p.ListFormat]; typ != "" {
						w.put(` type="` + typ + `"`)
					}
				}
				w.put("><li>")
				stack = append(stack, current)
			}
		}
		if p != nil {
			w.paragraph(p)
		}
		if block.Table != nil {
			w.table(block.Table)
		}
	}
	closeTo(0)
}
func (w *officeHTML) table(t *formats.Table) {
	w.put(`<div class="table-wrap"><table>`)
	section := ""
	for i, row := range t.Rows {
		if w.err != nil {
			return
		}
		next, tag := "tbody", "td"
		if row.Header && section != "tbody" {
			next, tag = "thead", "th"
		}
		if section != next {
			if section != "" {
				w.put("</" + section + ">")
			}
			section = next
			w.put("<" + section + ">")
		}
		w.put("<tr>")
		for _, cell := range row.Cells {
			w.put("<" + tag)
			if cell.ColSpan > 1 {
				w.put(fmt.Sprintf(` colspan="%d"`, min(1000, cell.ColSpan)))
			}
			if n := min(cell.RowSpan, len(t.Rows)-i, 65534); n > 1 {
				w.put(fmt.Sprintf(` rowspan="%d"`, n))
			}
			css := presentationCSSThemed(cell.Align, cell.FillHex, "", w.adaptDark)
			switch cell.Vertical {
			case "center", "ctr":
				css += "vertical-align:middle;"
			case "bottom", "b":
				css += "vertical-align:bottom;"
			}
			if css != "" {
				w.put(` style="` + css + `"`)
			}
			w.put(">")
			w.blocks(cell.Blocks)
			w.put("</" + tag + ">")
		}
		w.put("</tr>")
	}
	if section != "" {
		w.put("</" + section + ">")
	}
	w.put("</table></div>")
}

func RenderDOCXHTML(doc formats.DocumentData, title string, dark bool) (string, error) {
	w := officeHTML{adaptDark: dark}
	w.put(trustedShellHead(dark) + "<title>")
	w.text(title)
	w.put("</title></head><body><main>")
	w.blocks(doc.Blocks)
	w.put("</main></body></html>")
	if w.err != nil {
		return "", w.err
	}
	return w.b.String(), nil
}

func RenderSlideHTML(slide formats.Slide, dark bool) (string, error) {
	width, height := slide.Width, slide.Height
	if width <= 0 || height <= 0 {
		width, height = 12192000, 6858000
	}
	w := officeHTML{slideWidth: width}
	w.put(trustedShellHead(dark) + "<title>")
	w.text(slide.Title)
	w.put(`</title><style>
 body{display:grid;place-items:center;height:100vh;background:var(--surface)}
 .slide{position:relative;container-type:inline-size;overflow:hidden;background:#FFFFFF;color:#1A1C21;box-shadow:0 2px 14px #0004}
 .shape{position:absolute;overflow:hidden;box-sizing:border-box;line-height:1.23;font-size:1.9cqw}
 .flow{position:relative;margin:1.5% 5%}
 .title{font-size:3.5cqw;font-weight:650}
 .shape p,.shape li,.shape ul,.shape ol{margin:0}
 .shape ul,.shape ol{padding-left:1.3em}
 .shape img{width:100%;height:100%;object-fit:contain}
 .shape .table-wrap{margin:0;height:100%}
 .shape table{font-size:1.45cqw;height:100%}
 .shape th,.shape td{min-width:0;padding:.28em;overflow-wrap:anywhere}
 </style></head><body>`)
	ratio := float64(width) / float64(height)
	w.put(fmt.Sprintf(`<section class="slide" style="aspect-ratio:%d/%d;width:min(100vw,%.6fvh);%s">`, width, height, ratio*100, presentationCSS("", slide.Background, "")))
	for _, s := range slide.Shapes {
		if w.err != nil {
			break
		}
		class, css := "shape", presentationCSS("", s.FillHex, "")
		if s.Title {
			class += " title"
		}
		if s.W > 0 && s.H > 0 && s.W < 100 && s.H < 100 && s.X > -100 && s.X < 100 && s.Y > -100 && s.Y < 100 {
			css += fmt.Sprintf("left:%.5f%%;top:%.5f%%;width:%.5f%%;height:%.5f%%;", 100*s.X, 100*s.Y, 100*s.W, 100*s.H)
		} else {
			class += " flow"
		}
		w.put(`<div class="` + class + `" style="` + css + `">`)
		if s.Image != nil {
			w.image(s.Image)
		}
		w.blocks(s.Blocks)
		w.put("</div>")
	}
	w.put("</section></body></html>")
	if w.err != nil {
		return "", w.err
	}
	return w.b.String(), nil
}
