package preview

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestGrantInlineWidgetZeroNetworkCSPAndScriptBreakoutSafety(t *testing.T) {
	s := server(t)

	hostileModel := []byte(`{"evil":"</script><script>window.pwned=1</script>\u2028"}`)
	u, err := s.GrantInlineWidget(InlineWidgetGrantOptions{
		Source:           "<!DOCTYPE html><html><head><style>.x{color:red}</style></head><body><div class='x'>Chart</div></body></html>",
		Title:            "Refund",
		Dark:             true,
		InitialModelJSON: hostileModel,
		Epoch:            5,
		TTL:              time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}

	body, hdr := s.request(t, http.MethodGet, u, "", http.StatusOK)
	csp := hdr.Get("Content-Security-Policy")
	if !strings.Contains(csp, "connect-src 'none'") || !strings.Contains(csp, "sandbox allow-scripts") {
		t.Fatalf("expected strict zero-network connect-src 'none' + sandbox allow-scripts CSP, got: %s", csp)
	}
	if strings.Contains(body, "</script><script>window.pwned=1") {
		t.Fatalf("initial widgetState JSON escaped out of <script> tag:\n%s", body)
	}
	for _, want := range []string{
		`data-al-theme="dark"`,
		`id="__al_widget_root"`,
		`height:auto!important;min-height:0!important`,
		`"__alAwaitHostEvents"`,
		`window.setWidgetState`,
		`window.sendPrompt`,
		`ratchet_lock`,
		`var __epoch=5;`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("expected inline widget document to contain %q", want)
		}
	}
	// Outer nested <html>/<body> from model input must be stripped inside #__al_widget_root.
	rootIdx := strings.Index(body, `<div id="__al_widget_root">`)
	if rootIdx < 0 {
		t.Fatal("missing #__al_widget_root wrapper")
	}
	inner := body[rootIdx:]
	if strings.Contains(strings.ToLower(inner), "<html") || strings.Contains(strings.ToLower(inner), "<body") {
		t.Fatalf("expected nested <html>/<body> stripped inside #__al_widget_root, got: %s", inner)
	}
}
