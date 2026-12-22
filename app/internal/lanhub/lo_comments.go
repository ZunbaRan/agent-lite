package lanhub

import (
	_ "embed"
	"net/http"
)

// The unified Agent Lite comment rail (thread list, nested replies, folding,
// @mention popup, Markdown, identity popover) shared across Studio editors and
// optional Strict Office renderers. Served next to the collab overlay at `/_lan/lo-comments.*`.

//go:embed assets/lo-comments.js
var loCommentsJS string

//go:embed assets/lo-comments.css
var loCommentsCSS string

// LoCommentsJS returns the shared comment rail script.
func LoCommentsJS() string { return loCommentsJS }

// LoCommentsCSS returns the shared comment rail stylesheet.
func LoCommentsCSS() string { return loCommentsCSS }

// ServeSharedAsset writes one of the `/_lan/*` shared front-end assets
// (`collab-overlay.js`, `lo-comments.js`, `lo-comments.css`). `name` is the
// path without the leading slash. It reports whether the path was handled.
func ServeSharedAsset(w http.ResponseWriter, r *http.Request, name string) bool {
	var body, contentType string
	switch name {
	case "_lan/collab-overlay.js":
		body, contentType = CollabOverlayJS(), "application/javascript; charset=utf-8"
	case "_lan/lo-comments.js":
		body, contentType = loCommentsJS, "application/javascript; charset=utf-8"
	case "_lan/lo-comments.css":
		body, contentType = loCommentsCSS, "text/css; charset=utf-8"
	default:
		return false
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write([]byte(body))
	}
	return true
}
