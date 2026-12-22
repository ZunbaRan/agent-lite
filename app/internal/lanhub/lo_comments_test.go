package lanhub

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServeSharedAssetServesCommentRail(t *testing.T) {
	cases := []struct {
		name, contentType, marker string
	}{
		{"_lan/collab-overlay.js", "application/javascript; charset=utf-8", "mountCollabOverlay"},
		{"_lan/lo-comments.js", "application/javascript; charset=utf-8", "window.LoComments"},
		{"_lan/lo-comments.css", "text/css; charset=utf-8", ".lo-cmt-thread"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/"+c.name, nil)
		if !ServeSharedAsset(rec, req, c.name) {
			t.Fatalf("ServeSharedAsset(%q) was not handled", c.name)
		}
		if got := rec.Header().Get("Content-Type"); got != c.contentType {
			t.Fatalf("%s Content-Type = %q, want %q", c.name, got, c.contentType)
		}
		if !strings.Contains(rec.Body.String(), c.marker) {
			t.Fatalf("%s body is missing %q", c.name, c.marker)
		}
	}

	head := httptest.NewRecorder()
	if !ServeSharedAsset(head, httptest.NewRequest(http.MethodHead, "/_lan/lo-comments.js", nil), "_lan/lo-comments.js") {
		t.Fatalf("HEAD _lan/lo-comments.js was not handled")
	}
	if head.Body.Len() != 0 {
		t.Fatalf("HEAD must not write a body, got %d bytes", head.Body.Len())
	}

	miss := httptest.NewRecorder()
	if ServeSharedAsset(miss, httptest.NewRequest(http.MethodGet, "/_lan/nope.js", nil), "_lan/nope.js") {
		t.Fatalf("unknown asset must not be handled")
	}
}

func TestCommentRailTerminologyAndAgentLiteAdaptation(t *testing.T) {
	js := LoCommentsJS()
	if strings.Contains(js, "批注") {
		t.Fatalf("lo-comments.js must not call comments 批注")
	}
	if strings.Contains(strings.ToLower(js), "lawrence") {
		t.Fatalf("lo-comments.js must be adapted for Agent Lite without Lawrence branding")
	}
}
