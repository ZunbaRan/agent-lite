package formats

import (
	"bytes"
	"encoding/base64"
	"image"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"net/url"
	"path"
	"strings"
	"time"

	_ "golang.org/x/image/webp"
)

const (
	maxImageBytes  = 4 << 20
	maxImagePixels = 12_000_000
	maxMediaBytes  = 16 << 20
)

// The URI is private. Only pixels decoded here can become an HTML image.
type Raster struct {
	Thumbnail     *image.RGBA
	Width, Height int
	Alt           string
	uri           string
	size          int
}

func (r Raster) DataURI() string { return r.uri }

type relations struct {
	parts, images, links map[string]string
}

func (a *archive) rels(part string) (map[string]string, error) {
	r, err := a.relationships(part)
	return r.parts, err
}
func (a *archive) relationships(part string) (relations, error) {
	name := path.Join(path.Dir(part), "_rels", path.Base(part)+".rels")
	out := relations{map[string]string{}, map[string]string{}, map[string]string{}}
	if a.files[name] == nil {
		return out, nil
	}
	root, err := a.part(name)
	if err != nil {
		return out, err
	}
	seen := map[string]bool{}
	for _, r := range root.children {
		if r.name != "Relationship" {
			continue
		}
		id, target, kind := r.attr("Id"), r.attr("Target"), path.Base(r.attr("Type"))
		if id == "" || seen[id] {
			return out, ErrFormat
		}
		seen[id] = true
		if strings.EqualFold(r.attr("TargetMode"), "External") || strings.Contains(target, ":") {
			if (kind == "hyperlink" || kind == ".") && len(target) <= 2048 {
				if u, e := url.Parse(target); e == nil && u.User == nil && ((u.Scheme == "https" || u.Scheme == "http") && u.Host != "" || u.Scheme == "mailto") {
					out.links[id] = target
				}
			}
			continue
		}
		if target == "" || strings.ContainsAny(target, "\\%?#") || strings.HasPrefix(target, "//") {
			continue
		}
		// Allow only the parent hops actually needed to reach sibling parts
		// (slides/../media). Never normalize traversal back into the media tree.
		dir := path.Dir(part)
		if strings.HasPrefix(target, "/") {
			dir = "."
			target = target[1:]
		}
		for strings.HasPrefix(target, "../") && path.Dir(dir) != "." {
			target = target[3:]
			dir = path.Dir(dir)
		}
		target = strings.TrimPrefix(target, "./")
		if !fs.ValidPath(target) || target == "." {
			continue
		}
		file := path.Join(dir, target)
		out.parts[id] = file
		prefix := strings.SplitN(part, "/", 2)[0] + "/media/"
		if (kind == "image" || kind == ".") && strings.HasPrefix(file, prefix) {
			out.images[id] = file
		}
	}
	return out, nil
}

type cappedImage struct{ bytes.Buffer }

func (b *cappedImage) Write(p []byte) (int, error) {
	if len(p) > maxImageBytes-b.Len() {
		return 0, ErrLimit
	}
	return b.Buffer.Write(p)
}

func (a *archive) raster(name string) *Raster {
	if a.media == nil {
		a.media = map[string]*Raster{}
	}
	if r, ok := a.media[name]; ok {
		return r
	}
	a.media[name] = nil
	f := a.files[name]
	if f == nil || f.UncompressedSize64 > maxImageBytes || time.Now().After(a.deadline) {
		return nil
	}
	size := int(f.UncompressedSize64)
	if size > maxMediaBytes-a.mediaIn || size > a.remaining {
		return nil
	}
	a.mediaIn += size
	a.remaining -= size
	rc, err := f.Open()
	if err != nil {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(rc, int64(size)+1))
	rc.Close()
	if err != nil || len(raw) != size {
		return nil
	}
	cfg, kind, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > maxImagePixels/cfg.Height {
		return nil
	}
	switch kind {
	case "png", "jpeg", "gif", "webp":
	default:
		return nil
	}
	a.pixels += cfg.Width * cfg.Height
	if a.pixels > 4*maxImagePixels {
		return nil
	}
	img, decoded, err := image.Decode(bytes.NewReader(raw))
	if err != nil || decoded != kind || img.Bounds().Dx() != cfg.Width || img.Bounds().Dy() != cfg.Height {
		return nil
	}
	var enc cappedImage
	if kind == "jpeg" {
		err = jpeg.Encode(&enc, img, &jpeg.Options{Quality: 90})
	} else {
		kind = "png"
		err = png.Encode(&enc, img)
	}
	if err != nil || enc.Len() > maxMediaBytes-a.mediaOut || time.Now().After(a.deadline) {
		return nil
	}
	r := &Raster{Width: cfg.Width, Height: cfg.Height, size: enc.Len(), uri: "data:image/" + kind + ";base64," + base64.StdEncoding.EncodeToString(enc.Bytes())}
	if strings.HasPrefix(name, "ppt/") {
		ratio := min(1., 96/float64(cfg.Width), 64/float64(cfg.Height))
		w, h := max(1, int(float64(cfg.Width)*ratio)), max(1, int(float64(cfg.Height)*ratio))
		r.Thumbnail = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				r.Thumbnail.Set(x, y, img.At(img.Bounds().Min.X+x*cfg.Width/w, img.Bounds().Min.Y+y*cfg.Height/h))
			}
		}
	}
	a.media[name] = r
	return r
}

type officePart struct {
	*archive
	relations
	name   string
	issues []PreviewIssue
}

func (p *officePart) issue(feature, where string) {
	n := len(p.issues)
	if n > 0 && p.issues[n-1].Feature == feature && p.issues[n-1].Location == where {
		p.issues[n-1].Count++
		return
	}
	p.issues = append(p.issues, PreviewIssue{p.name, feature, where, 1})
}
func (p *officePart) drawing(n *node, where string) Run {
	feature := "drawing"
	switch {
	case n.first("chart") != nil:
		feature = "chart"
	case n.first("relIds") != nil:
		feature = "SmartArt"
	case n.first("blip") != nil || n.first("imagedata") != nil:
		feature = "image"
		id := n.first("blip").attr("embed")
		if id == "" {
			id = n.first("imagedata").attr("id")
		}
		file := p.images[id]
		if ext := strings.ToLower(path.Ext(file)); ext == ".wmf" || ext == ".emf" {
			feature = strings.ToUpper(ext[1:]) + " image"
		} else if r := p.raster(file); r != nil && r.size <= maxMediaBytes-p.mediaOut {
			copy := *r
			p.mediaOut += r.size
			props := n.first("docPr")
			if props == nil {
				props = n.first("cNvPr")
			}
			copy.Alt = props.attr("descr")
			if copy.Alt == "" {
				copy.Alt = props.attr("title")
			}
			if copy.Alt == "" {
				copy.Alt = props.attr("name")
			}
			return Run{Image: &copy}
		}
	}
	p.issue(feature, where)
	return Run{Text: "[" + feature + " omitted]"}
}
