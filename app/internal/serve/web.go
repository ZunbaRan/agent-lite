package serve

import (
	"embed"
	"net/http"

	"agentlite/internal/control"
)

// The web console is three static files with no external reference: it works
// on a network with no route to the internet.
//
//go:embed web/index.html web/app.css web/app.js
var webFS embed.FS

var webFiles = map[string]struct{ file, contentType string }{
	"/":               {"web/index.html", "text/html; charset=utf-8"},
	"/index.html":     {"web/index.html", "text/html; charset=utf-8"},
	"/assets/app.css": {"web/app.css", "text/css; charset=utf-8"},
	"/assets/app.js":  {"web/app.js", "text/javascript; charset=utf-8"},
}

// serveWeb serves the embedded console. Scripts and styles come only from
// this origin (no inline code), and the page cannot be framed.
func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	entry, ok := webFiles[r.URL.Path]
	if !ok {
		writeError(w, control.ErrNotFound("unknown endpoint: "+r.Method+" "+r.URL.Path))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeError(w, methodNotAllowed(r.Method))
		return
	}
	body, err := webFS.ReadFile(entry.file)
	if err != nil {
		writeError(w, control.ErrInternal(err.Error()))
		return
	}
	h := w.Header()
	h.Set("Content-Type", entry.contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	_, _ = w.Write(body)
}
