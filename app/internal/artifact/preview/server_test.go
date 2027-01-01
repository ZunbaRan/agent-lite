package preview

import (
	"context"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/artifact/formats"
)

type pipeListener struct {
	connections chan net.Conn
	done        chan struct{}
	once        sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.connections:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 12345} }
func (l *pipeListener) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	client, server := net.Pipe()
	select {
	case l.connections <- server:
		return client, nil
	case <-ctx.Done():
		client.Close()
		server.Close()
		return nil, ctx.Err()
	}
}

type testServer struct {
	*PreviewServer
	client *http.Client
}

func server(t *testing.T) *testServer {
	t.Helper()
	s, err := Start()
	transport := &http.Transport{}
	if errors.Is(err, os.ErrPermission) {
		t.Log("TCP bind denied by sandbox; exercising HTTP over net.Pipe")
		l := &pipeListener{connections: make(chan net.Conn), done: make(chan struct{})}
		s = serve(l)
		transport.DialContext = l.dial
	} else if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return &testServer{s, &http.Client{Transport: transport, Timeout: 5 * time.Second}}
}

func (s *testServer) request(t *testing.T, method, url, host string, status int) (string, http.Header) {
	t.Helper()
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	res, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status {
		t.Fatalf("%s %s: %d %v", method, url, res.StatusCode, err)
	}
	return string(body), res.Header
}

// Only the exact granted URL on the correct origin serves the original snapshot.
func TestLoopbackGrant(t *testing.T) {
	s, other := server(t), server(t)
	data := []byte("snapshot")
	url, err := s.Grant("text/plain", data, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	data[0] = '!'
	body, h := s.request(t, "GET", url, "", 200)
	if body != "snapshot" || !strings.HasPrefix(url, "http://127.0.0.1:") || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'none'") {
		t.Fatal(body, h)
	}
	s.request(t, "GET", url, "attacker.invalid", 403)
	s.request(t, "POST", url, "", 405)
	other.request(t, "GET", other.Origin()+strings.TrimPrefix(url, s.Origin()), "", 404)
	for _, path := range []string{"/", "/r/../foo", "/r/%2e%2e/secret", "/etc/passwd", strings.TrimPrefix(url, s.Origin()) + "?file=foo"} {
		s.request(t, "GET", s.Origin()+path, "", 404)
	}
	expired, err := s.Grant("text/plain", data, time.Nanosecond)
	if err != nil {
		t.Fatal(err)
	}
	s.request(t, "GET", expired, "", 404)
	if _, err = s.Grant("text/plain\r\nX-Bad: 1", data, time.Minute); err == nil {
		t.Fatal("header injection")
	}
}

// Untrusted input stays inside the opaque sandbox. A malformed wrapper cannot enable top-level scripts.
func TestSandbox(t *testing.T) {
	s := server(t)
	attack := `"></iframe><script>parent.document.body.remove()</script><img src="https://example.invalid">`
	doc := UntrustedSandboxHTML(attack)
	if strings.Contains(doc, "<script>") || strings.Contains(doc, "allow-same-origin") || strings.Count(doc, "</iframe>") != 1 || !strings.Contains(doc, `sandbox="allow-scripts"`) || !strings.Contains(html.UnescapeString(doc), attack) {
		t.Fatal(doc)
	}
	for _, v := range []string{doc, attack, framePrefix + attack + frameSuffix} {
		url, err := s.GrantHTMLDocument(v, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		_, h := s.request(t, "GET", url, "", 200)
		policy := h.Get("Content-Security-Policy")
		if !strings.Contains(policy, "connect-src 'none'") || !strings.Contains(policy, "default-src 'none'") || strings.Contains(policy, "sandbox allow-scripts") != (v == doc) {
			t.Fatal(policy)
		}
	}
	for _, kind := range []string{"svg", "docx", "markdown"} {
		page := TrustedShellHTML(kind, attack, "<h1>hello</h1>"+attack)
		if strings.Contains(page, "<script>") || strings.Contains(page, `src="https://`) {
			t.Fatal(page)
		}
		if kind == "docx" && !strings.Contains(page, "<h1>hello</h1>") {
			t.Fatal(page)
		}
	}
}

// Concurrent grants and expiration timers never publish the same capability twice.
func TestConcurrentGrants(t *testing.T) {
	s := server(t)
	var wg sync.WaitGroup
	var seen sync.Map
	for range 64 {
		wg.Go(func() {
			u, err := s.Grant("text/plain", []byte("x"), time.Minute)
			if err != nil {
				t.Error(err)
				return
			}
			if _, loaded := seen.LoadOrStore(u, true); loaded {
				t.Error("duplicate URL")
			}
		})
	}
	wg.Wait()
}

func TestTrustedShellHTMLThemed(t *testing.T) {
	light := TrustedShellHTMLThemed("docx", "Brief", "<h1>Title</h1><p>Body</p>", false)
	if !strings.Contains(light, "color-scheme:light") || strings.Contains(light, "color-scheme:light dark") || !strings.Contains(light, "--paper:#FFFFFF") {
		t.Fatalf("expected explicit Paper palette in light shell HTML, got: %s", light)
	}
	dark := TrustedShellHTMLThemed("docx", "Brief", "<h1>Title</h1><p>Body</p>", true)
	if !strings.Contains(dark, "color-scheme:dark") || strings.Contains(dark, "color-scheme:light dark") || !strings.Contains(dark, "--paper:#15161B") {
		t.Fatalf("expected explicit Dark palette in dark shell HTML, got: %s", dark)
	}
}

func TestExplicitPoliciesAndPDFRanges(t *testing.T) {
	s := server(t)
	source := "<script>parent.alert(42)</script>"
	static, err := s.GrantStaticDocument(UntrustedSandboxHTML(source), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, h := s.request(t, "GET", static, "", 200)
	for _, rule := range []string{"script-src 'none'", "connect-src 'none'", "frame-src 'none'", "sandbox"} {
		if !strings.Contains(h.Get("Content-Security-Policy"), rule) {
			t.Fatal(h)
		}
	}
	interactive, err := s.GrantInteractiveHTML(source, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	body, h := s.request(t, "GET", interactive, "", 200)
	if strings.Contains(body, source) || !strings.Contains(h.Get("Content-Security-Policy"), "sandbox allow-scripts") {
		t.Fatal(body, h)
	}
	pdf, err := s.Grant("application/pdf", []byte("%PDF-1.7\n12345"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", pdf, nil)
	req.Header.Set("Range", "bytes=9-12")
	resp, err := s.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 206 || resp.Header.Get("Content-Range") != "bytes 9-12/14" || string(data) != "1234" {
		t.Fatal(resp.Status, resp.Header, string(data), err)
	}
}

func TestRenderDOCXHTMLDarkContrast(t *testing.T) {
	doc := formats.DocumentData{
		Blocks: []formats.Block{
			{Paragraph: &formats.Paragraph{
				Runs: []formats.Run{{Text: "Subtitle", Color: "555555"}},
			}},
			{Paragraph: &formats.Paragraph{
				FillHex: "F3F4F9",
				Runs:    []formats.Run{{Text: "Callout body", Color: "1A1C21"}},
			}},
		},
	}
	light, err := RenderDOCXHTML(doc, "Brief", false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(light, "color:#555555;") || !strings.Contains(light, "background-color:#F3F4F9;") {
		t.Fatalf("light mode should preserve authored DOCX colors, got: %s", light)
	}
	dark, err := RenderDOCXHTML(doc, "Brief", true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dark, "color:#555555;") {
		t.Fatalf("dark mode must lift low-contrast subtitle gray #555555, got: %s", dark)
	}
	if strings.Contains(dark, "background-color:#F3F4F9;") {
		t.Fatalf("dark mode must remap bright callout fill #F3F4F9 to dark surface, got: %s", dark)
	}
	if !strings.Contains(dark, "color:#F2F3F7;") {
		t.Fatalf("dark mode remapped callout should pair with light ink #F2F3F7, got: %s", dark)
	}
}

func TestTrustedShellHTMLInlineSelectableSVGAndXSSStrip(t *testing.T) {
	cleanSVG := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 320 180" width="320" height="180">` +
		`<defs><marker id="arr" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 1 L 10 5 L 0 9 z" fill="#8FB2F7"/></marker></defs>` +
		`<rect x="0" y="0" width="320" height="180" fill="#15161B"/>` +
		`<path d="M 160 40 C 160 80, 160 80, 160 120" fill="none" stroke="#8FB2F7" stroke-width="1.6" marker-end="url(#arr)"/>` +
		`<text fill="#ECEEF4" font-size="12" text-anchor="middle"><tspan x="160" y="30">Selectable Mermaid Node</tspan></text></svg>`
	htmlDoc := TrustedShellHTMLThemed("svg", "Diagram", cleanSVG, true)
	if strings.Contains(htmlDoc, "data:image/svg+xml;base64,") {
		t.Fatalf("clean vector SVG should render inline for crisp scaling & text selection, got base64 img: %s", htmlDoc)
	}
	if !strings.Contains(htmlDoc, `<div class="svg-stage"><svg `) || !strings.Contains(htmlDoc, "Selectable Mermaid Node") || !strings.Contains(htmlDoc, `marker-end="url(#arr)"`) {
		t.Fatalf("inline SVG missing expected vector/text elements: %s", htmlDoc)
	}

	hostileSVG := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100" onload="alert(1)">` +
		`<script>parent.alert(1)</script>` +
		`<foreignObject><iframe></iframe><script>evil()</script></foreignObject>` +
		`<image href="https://evil.invalid/beacon.png" xlink:href="https://evil.invalid/2.png"/>` +
		`<rect width="100" height="100" fill="url(https://evil.invalid/p)" onclick="evil()"/>` +
		`<text x="50" y="50" onmouseover="evil()">Safe Label</text></svg>`
	sanitizedDoc := TrustedShellHTMLThemed("svg", "Hostile", hostileSVG, true)
	for _, forbidden := range []string{"<script", "onload", "onclick", "onmouseover", "foreignObject", "<iframe", "<image", "evil.invalid", "javascript:"} {
		if strings.Contains(strings.ToLower(sanitizedDoc), strings.ToLower(forbidden)) {
			t.Fatalf("hostile SVG leaked %q into output HTML: %s", forbidden, sanitizedDoc)
		}
	}
	if !strings.Contains(sanitizedDoc, "Safe Label") {
		t.Fatalf("expected safe text inside hostile SVG to be preserved: %s", sanitizedDoc)
	}
}
