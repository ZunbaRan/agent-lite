package artifact

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	MaxBlobSize   = 128 << 20
	ThumbComposer = 128
	ThumbMessage  = 512
	ThumbLightbox = 1600
)

type BlobStore struct {
	root  string
	limit int64
	// Bound simultaneous full-image decodes and serialize cache fills.
	mu sync.Mutex
}

// NewBlobStore accepts an optional, smaller per-blob limit in bytes.
func NewBlobStore(root string, limit ...int64) *BlobStore {
	b := &BlobStore{root: root, limit: MaxBlobSize}
	if len(limit) > 0 && limit[0] > 0 {
		b.limit = min(limit[0], b.limit)
	}
	return b
}

func Hash(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }
func (b *BlobStore) path(h string) (string, error) {
	if len(h) != 64 || strings.ToLower(h) != h {
		return "", ErrInvalid
	}
	if _, err := hex.DecodeString(h); err != nil {
		return "", ErrInvalid
	}
	return filepath.Join(b.root, "blobs", "sha256", h[:2], h[2:]), nil
}

// stage leaves a closed, synced temporary file on the destination volume.
func stage(path string, data []byte, mode os.FileMode) (string, error) {
	f, err := os.CreateTemp(filepath.Dir(path), ".artifact-*")
	if err != nil {
		return "", err
	}
	if err = f.Chmod(mode.Perm()); err == nil {
		if _, err = f.Write(data); err == nil {
			err = f.Sync()
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

func atomicWrite(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	tmp, err := stage(path, data, 0600)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}

func readLimited(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(data)) > limit {
		return nil, ErrTooLarge
	}
	return data, err
}

func (b *BlobStore) Put(data []byte) (string, error) {
	if int64(len(data)) > b.limit {
		return "", ErrTooLarge
	}
	h := Hash(data)
	path, _ := b.path(h)
	if b.Verify(h) == nil {
		return h, nil
	}
	if err := atomicWrite(path, data); err != nil {
		return "", err
	}
	return h, nil
}

func (b *BlobStore) open(h string) (*os.File, error) {
	path, err := b.path(h)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err == nil && st.Size() > b.limit {
		err = ErrTooLarge
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (b *BlobStore) Read(h string) ([]byte, error) {
	f, err := b.open(h)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := readLimited(f, b.limit)
	if err == nil && Hash(data) != h {
		return nil, ErrCorrupt
	}
	return data, err
}

func (b *BlobStore) Verify(h string) error {
	f, err := b.open(h)
	if err != nil {
		return err
	}
	defer f.Close()
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(f, b.limit+1))
	if err != nil {
		return err
	}
	if n > b.limit {
		return ErrTooLarge
	}
	if hex.EncodeToString(digest.Sum(nil)) != h {
		return ErrCorrupt
	}
	return nil
}

// Delete is for unreferenced content only. Artifact deletion never invokes it.
func (b *BlobStore) Delete(h string) error {
	path, err := b.path(h)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range []string{path, b.thumbPath(h, ThumbComposer), b.thumbPath(h, ThumbMessage), b.thumbPath(h, ThumbLightbox)} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func (b *BlobStore) ImageSize(h string) (int, int, error) {
	f, err := b.open(h)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	cfg, _, err := image.DecodeConfig(io.LimitReader(f, b.limit))
	return cfg.Width, cfg.Height, err
}

func (b *BlobStore) thumbPath(h string, size int) string {
	return filepath.Join(b.root, "thumbnails", fmt.Sprintf("%s_%d_v1.jpg", h, size))
}

// Thumbnail returns JPEG bytes, preserving aspect ratio without upscaling.
func (b *BlobStore) Thumbnail(h string, size int) ([]byte, error) {
	if size != ThumbComposer && size != ThumbMessage && size != ThumbLightbox {
		return nil, ErrInvalid
	}
	if _, err := b.path(h); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	path := b.thumbPath(h, size)
	if f, err := os.Open(path); err == nil {
		data, e := readLimited(f, 8<<20)
		f.Close()
		if e == nil {
			if cfg, e := jpeg.DecodeConfig(bytes.NewReader(data)); e == nil && max(cfg.Width, cfg.Height) <= size && bytes.HasSuffix(data, []byte{0xff, 0xd9}) {
				return data, nil
			}
		}
	}
	w, ht, err := b.ImageSize(h)
	if err != nil {
		return nil, err
	}
	if w <= 0 || ht <= 0 || max(w, ht) > 32768 || int64(w)*int64(ht) > 32<<20 {
		return nil, ErrTooLarge
	}
	data, err := b.Read(h)
	if err != nil {
		return nil, err
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	d := max(w, ht, size)
	dst := image.NewRGBA(image.Rect(0, 0, max(1, (w*size+d/2)/d), max(1, (ht*size+d/2)/d)))
	draw.Draw(dst, dst.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	// Limit the filter support for large source images.
	var scaler xdraw.Scaler = xdraw.CatmullRom
	if dst.Bounds().Dx()*ht > 4<<20 {
		scaler = xdraw.BiLinear
	}
	scaler.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	if err := atomicWrite(path, out.Bytes()); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// EnsureThumbnail reuses the bounded disk cache shared by all surfaces.
func (s *Service) EnsureThumbnail(hash string, size int) ([]byte, error) {
	return s.Blobs.Thumbnail(hash, size)
}
