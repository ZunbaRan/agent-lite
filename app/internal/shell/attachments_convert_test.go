package shell

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
)

// A 1×1 lossless WebP: there is no encoder to make one with.
const tinyWebP = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="

func TestAttachmentsConvertToPNG(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 3, 2))
	red := color.RGBA{200, 10, 20, 255}
	src.SetRGBA(2, 1, red)
	var bmpData, tiffData bytes.Buffer
	if err := bmp.Encode(&bmpData, src); err != nil {
		t.Fatal(err)
	}
	if err := tiff.Encode(&tiffData, src, nil); err != nil {
		t.Fatal(err)
	}
	webpData, err := base64.StdEncoding.DecodeString(tinyWebP)
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	for _, c := range []struct {
		name string
		data []byte
		w, h int
	}{
		{"a.bmp", bmpData.Bytes(), 3, 2},
		{"a.tif", tiffData.Bytes(), 3, 2},
		{"a.TIFF", tiffData.Bytes(), 3, 2},
		{"a.webp", webpData, 1, 1},
	} {
		path := filepath.Join(dir, c.name)
		if err := os.WriteFile(path, c.data, 0o600); err != nil {
			t.Fatal(err)
		}
		att, ok := loadImageAttachmentFromFile(path)
		if !ok || att.MimeType != "image/png" {
			t.Errorf("%s: ok=%v type=%q", c.name, ok, att.MimeType)
			continue
		}
		raw, _ := base64.StdEncoding.DecodeString(att.Data)
		img, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if b := img.Bounds(); b.Dx() != c.w || b.Dy() != c.h {
			t.Errorf("%s: %v, want %dx%d", c.name, b, c.w, c.h)
		} else if c.w == 3 && color.RGBAModel.Convert(img.At(2, 1)) != red {
			t.Errorf("%s: pixel = %v, want %v", c.name, img.At(2, 1), red)
		}
	}

	broken := filepath.Join(dir, "broken.webp")
	if err := os.WriteFile(broken, []byte("RIFF"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadImageAttachmentFromFile(broken); ok {
		t.Error("a broken image must be attached as a file")
	}
	if runtime.GOOS != "darwin" {
		if _, err := convertImageToPNG(filepath.Join(dir, "a.heic")); err == nil {
			t.Error("HEIC needs macOS")
		}
	}
}
