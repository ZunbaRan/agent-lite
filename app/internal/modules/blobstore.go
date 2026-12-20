package modules

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

var blobHexIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// BlobMeta describes a content-addressed binary asset stored by a module via the Blobs SPI.
type BlobMeta struct {
	ID          string `json:"id"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	FilePath    string `json:"-"`
}

// BlobStore provides content-addressed, quota-enforced binary asset storage per module
// under `<dataRoot>/<moduleID>/blobs/`.
type BlobStore struct {
	mu       sync.Mutex
	dir      string
	maxBytes int64
}

func NewBlobStore(dataRoot, moduleID string, maxMB int) *BlobStore {
	if maxMB <= 0 {
		maxMB = 32
	}
	return &BlobStore{
		dir:      filepath.Join(dataRoot, moduleID, "blobs"),
		maxBytes: int64(maxMB) << 20,
	}
}

func (bs *BlobStore) Put(data []byte, contentType string) (BlobMeta, error) {
	if len(data) == 0 {
		return BlobMeta{}, errors.New("empty blob payload")
	}
	if int64(len(data)) > bs.maxBytes {
		return BlobMeta{}, fmt.Errorf("blob exceeds module storage quota (%d MB)", bs.maxBytes>>20)
	}
	sum := sha256.Sum256(data)
	id := hex.EncodeToString(sum[:16])

	bs.mu.Lock()
	defer bs.mu.Unlock()

	if existing, ok := bs.getUnlocked(id); ok {
		return existing, nil
	}
	if err := os.MkdirAll(bs.dir, 0o755); err != nil {
		return BlobMeta{}, err
	}
	used := bs.totalBytesUnlocked()
	if used+int64(len(data)) > bs.maxBytes {
		return BlobMeta{}, fmt.Errorf("module blob storage quota exceeded (%d MB)", bs.maxBytes>>20)
	}

	ct := strings.TrimSpace(strings.Split(contentType, ";")[0])
	if ct == "" {
		ct = "application/octet-stream"
	}
	ext := extForBlobMime(ct)
	dst := filepath.Join(bs.dir, id+"."+ext)
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return BlobMeta{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return BlobMeta{}, err
	}
	return BlobMeta{
		ID:          id,
		ContentType: ct,
		SizeBytes:   int64(len(data)),
		FilePath:    dst,
	}, nil
}

func (bs *BlobStore) Get(id string) (BlobMeta, []byte, bool, error) {
	if !blobHexIDRe.MatchString(id) {
		return BlobMeta{}, nil, false, nil
	}
	bs.mu.Lock()
	meta, ok := bs.getUnlocked(id)
	bs.mu.Unlock()
	if !ok {
		return BlobMeta{}, nil, false, nil
	}
	raw, err := os.ReadFile(meta.FilePath)
	if err != nil {
		return BlobMeta{}, nil, false, err
	}
	return meta, raw, true, nil
}

func (bs *BlobStore) ResolvePath(id string) (BlobMeta, bool) {
	if !blobHexIDRe.MatchString(id) {
		return BlobMeta{}, false
	}
	bs.mu.Lock()
	defer bs.mu.Unlock()
	return bs.getUnlocked(id)
}

func (bs *BlobStore) List() ([]BlobMeta, error) {
	bs.mu.Lock()
	defer bs.mu.Unlock()
	entries, err := os.ReadDir(bs.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return []BlobMeta{}, nil
		}
		return nil, err
	}
	var out []BlobMeta
	for _, ent := range entries {
		if ent.IsDir() || strings.HasSuffix(ent.Name(), ".tmp") {
			continue
		}
		stem := ent.Name()
		ext := ""
		if dot := strings.IndexByte(stem, '.'); dot > 0 {
			ext = stem[dot:]
			stem = stem[:dot]
		}
		if !blobHexIDRe.MatchString(stem) {
			continue
		}
		full := filepath.Join(bs.dir, ent.Name())
		if info, serr := os.Stat(full); serr == nil && info.Mode().IsRegular() {
			out = append(out, BlobMeta{
				ID:          stem,
				ContentType: mimeForBlobExt(ext),
				SizeBytes:   info.Size(),
				FilePath:    full,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (bs *BlobStore) Delete(id string) error {
	if !blobHexIDRe.MatchString(id) {
		return errors.New("invalid blob id")
	}
	bs.mu.Lock()
	defer bs.mu.Unlock()
	meta, ok := bs.getUnlocked(id)
	if !ok {
		return nil
	}
	return os.Remove(meta.FilePath)
}

func (bs *BlobStore) getUnlocked(id string) (BlobMeta, bool) {
	entries, err := os.ReadDir(bs.dir)
	if err != nil {
		return BlobMeta{}, false
	}
	for _, ent := range entries {
		if ent.IsDir() || strings.HasSuffix(ent.Name(), ".tmp") {
			continue
		}
		if ent.Name() == id || strings.HasPrefix(ent.Name(), id+".") {
			full := filepath.Join(bs.dir, ent.Name())
			if info, serr := os.Stat(full); serr == nil && info.Mode().IsRegular() {
				return BlobMeta{
					ID:          id,
					ContentType: mimeForBlobExt(filepath.Ext(ent.Name())),
					SizeBytes:   info.Size(),
					FilePath:    full,
				}, true
			}
		}
	}
	return BlobMeta{}, false
}

func (bs *BlobStore) totalBytesUnlocked() int64 {
	entries, err := os.ReadDir(bs.dir)
	if err != nil {
		return 0
	}
	var total int64
	for _, ent := range entries {
		if !ent.IsDir() {
			if info, serr := ent.Info(); serr == nil {
				total += info.Size()
			}
		}
	}
	return total
}

func extForBlobMime(ct string) string {
	switch strings.ToLower(strings.TrimSpace(ct)) {
	case "image/png":
		return "png"
	case "image/jpeg":
		return "jpg"
	case "image/webp":
		return "webp"
	case "image/gif":
		return "gif"
	case "image/svg+xml":
		return "svg"
	case "audio/mpeg":
		return "mp3"
	case "audio/wav":
		return "wav"
	case "video/mp4":
		return "mp4"
	case "video/webm":
		return "webm"
	case "application/pdf":
		return "pdf"
	case "application/json":
		return "json"
	case "text/plain":
		return "txt"
	default:
		return "bin"
	}
}

func mimeForBlobExt(ext string) string {
	switch strings.ToLower(ext) {
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".svg":
		return "image/svg+xml"
	case ".mp3":
		return "audio/mpeg"
	case ".wav":
		return "audio/wav"
	case ".mp4":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".pdf":
		return "application/pdf"
	case ".json":
		return "application/json"
	case ".txt":
		return "text/plain; charset=utf-8"
	default:
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
		return "application/octet-stream"
	}
}
