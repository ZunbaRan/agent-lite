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
//
// A server limited to some projects (a LAN host that shares what its owner
// chose) is stricter: there a hash is not enough. A member reads a blob only
// when they uploaded it themselves, or when it is the content of a file of a
// served project they belong to; for anything else the server answers as if
// it had no such blob, so a guest cannot probe for the files of the host's
// other projects either. The host's admin reads everything.

const maxBlobBytes = 256 << 20

var blobHashRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

func (s *Server) blobPath(sum string) string {
	return filepath.Join(s.dataDir, "shared", "blobs", "sha256", sum[:2], sum[2:4], sum)
}

// handleBlobs serves HEAD, GET and PUT /v2/blobs/{sha256}.
func (s *Server) handleBlobs(w http.ResponseWriter, r *http.Request) {
	id, err := s.authenticate(r)
	if err != nil {
		writeError(w, err)
		return
	}
	sum := strings.ToLower(strings.Trim(strings.TrimPrefix(r.URL.Path, "/v2/blobs"), "/"))
	if !blobHashRE.MatchString(sum) {
		writeError(w, control.ErrInvalidArg("a blob is addressed by its 64-character SHA-256"))
		return
	}
	p := s.blobPath(sum)
	limited := s.projectsLimited() && !id.admin()
	switch r.Method {
	case http.MethodHead, http.MethodGet:
		f, err := os.Open(p)
		if err == nil && limited && !s.blobReadable(id.UID, sum) {
			_ = f.Close()
			err = os.ErrNotExist
		}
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
		// On a limited server "existed" would tell a member that somebody
		// else's blob is here; they upload theirs and learn nothing.
		if fi, err := os.Stat(p); err == nil && (!limited || s.blobReadable(id.UID, sum)) {
			s.ownBlob(id.UID, sum)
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
			s.ownBlob(id.UID, sum)
			writeOK(w, map[string]any{"sha256": sum, "size": n, "existed": false})
		}

	default:
		writeError(w, methodNotAllowed(r.Method))
	}
}

// ownBlob records that uid uploaded the blob.
func (s *Server) ownBlob(uid, sum string) {
	_, _ = s.db.Exec(`INSERT OR IGNORE INTO blob_owners (sha256, uid, at) VALUES (?, ?, ?)`, sum, uid, s.now().Unix())
}

// blobReadable reports whether uid may read the blob on a server limited to
// some projects: their own upload, or the content of a file in a served
// project they are a member of.
func (s *Server) blobReadable(uid, sum string) bool {
	var one int
	if s.db.QueryRow(`SELECT 1 FROM blob_owners WHERE sha256 = ? AND uid = ?`, sum, uid).Scan(&one) == nil {
		return true
	}
	rows, err := s.db.Query(`SELECT DISTINCT f.project_id FROM project_files f
		JOIN project_members m ON m.project_id = f.project_id AND m.uid = ?
		WHERE f.sha256 = ? AND f.deleted = 0`, uid, sum)
	if err != nil {
		return false
	}
	var pids []string
	for rows.Next() {
		var pid string
		if rows.Scan(&pid) == nil {
			pids = append(pids, pid)
		}
	}
	rows.Close()
	for _, pid := range pids {
		if s.projectAllowed(pid) {
			return true
		}
	}
	return false
}
