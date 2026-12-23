package serve

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"agentlite/internal/control"
)

// Content-addressed blobs: <data>/shared/blobs/sha256/ab/cd/<hex>. A device
// asks HEAD before it uploads, so a file the server already has is never sent
// twice. Any signed-in member may store and fetch a blob; knowing the hash is
// what grants the read, as with every content-addressed store.

const maxBlobBytes = 256 << 20

var blobHashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Server) blobPath(sum string) string {
	return filepath.Join(s.dataDir, "shared", "blobs", "sha256", sum[:2], sum[2:4], sum)
}

// handleBlobs serves HEAD, GET and PUT /v2/blobs/{sha256}.
func (s *Server) handleBlobs(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		writeError(w, err)
		return
	}
	sum := strings.ToLower(strings.Trim(strings.TrimPrefix(r.URL.Path, "/v2/blobs"), "/"))
	if !blobHashRE.MatchString(sum) {
		writeError(w, control.ErrInvalidArg("a blob is addressed by its 64-character SHA-256"))
		return
	}
	p := s.blobPath(sum)
	switch r.Method {
	case http.MethodHead, http.MethodGet:
		f, err := os.Open(p)
		if err != nil {
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			writeError(w, control.ErrNotFound("no such blob"))
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		w.Header().Set("ETag", `"`+sum+`"`)
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, f)
		}

	case http.MethodPut:
		if fi, err := os.Stat(p); err == nil {
			writeOK(w, map[string]any{"sha256": sum, "size": fi.Size(), "existed": true})
			return
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		tmp, err := os.CreateTemp(filepath.Dir(p), ".blob-*.tmp")
		if err != nil {
			writeError(w, control.ErrInternal(err.Error()))
			return
		}
		name := tmp.Name()
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r.Body, maxBlobBytes+1))
		cerr := tmp.Close()
		switch {
		case err != nil || cerr != nil:
			_ = os.Remove(name)
			writeError(w, control.ErrInvalidArg("read blob: upload interrupted"))
		case n > maxBlobBytes:
			_ = os.Remove(name)
			writeError(w, &control.APIError{Status: http.StatusRequestEntityTooLarge, Code: control.CodeInvalidArg, Message: "the blob is too large"})
		case hex.EncodeToString(h.Sum(nil)) != sum:
			_ = os.Remove(name)
			writeError(w, control.ErrInvalidArg("the uploaded bytes do not have this SHA-256"))
		default:
			if err := os.Rename(name, p); err != nil {
				_ = os.Remove(name)
				writeError(w, control.ErrInternal(err.Error()))
				return
			}
			writeOK(w, map[string]any{"sha256": sum, "size": n, "existed": false})
		}

	default:
		writeError(w, methodNotAllowed(r.Method))
	}
}
