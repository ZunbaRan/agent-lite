package shell

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"strconv"
	"strings"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	xdraw "golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func normalizedPoint(r ui.Rect, x, y float32) artifact.NormalizedPoint {
	if r.W <= 0 || r.H <= 0 {
		return artifact.NormalizedPoint{}
	}
	return artifact.NormalizedPoint{X: float64(min(1, max(0, (x-r.X)/r.W))), Y: float64(min(1, max(0, (y-r.Y)/r.H)))}
}

// hitTestPin returns the index of the topmost spatial pin within hit radius of
// (x, y) inside image rectangle r, or -1 if no pin was hit.
func hitTestPin(marks []artifact.ImageAnnotation, r ui.Rect, x, y float32) int {
	const hitRadius = 18.0
	for i := len(marks) - 1; i >= 0; i-- {
		a := marks[i]
		if a.Kind != "pin" || len(a.Points) == 0 {
			continue
		}
		_, at := annotationPath(a, r, 1)
		if math.Hypot(float64(x-at[0]), float64(y-at[1])) <= hitRadius {
			return i
		}
	}
	return -1
}

// The painter and PNG exporter share the exact path and badge anchor.
func annotationPath(a artifact.ImageAnnotation, r ui.Rect, unit float32) ([][2]float32, [2]float32) {
	xy := func(p artifact.NormalizedPoint) [2]float32 {
		return [2]float32{r.X + r.W*float32(p.X), r.Y + r.H*float32(p.Y)}
	}
	if a.Kind == "pin" {
		if len(a.Points) == 0 {
			return nil, [2]float32{}
		}
		pt := xy(a.Points[0])
		pad := 14 * unit
		return nil, [2]float32{max(r.X+pad, min(r.X+r.W-pad, pt[0])), max(r.Y+pad, min(r.Y+r.H-pad, pt[1]))}
	}
	if len(a.Points) < 2 {
		return nil, [2]float32{}
	}
	start, end := xy(a.Points[0]), xy(a.Points[len(a.Points)-1])
	x, y, u, v := start[0], start[1], end[0], end[1]
	var path [][2]float32
	switch a.Kind {
	case "rect":
		path = [][2]float32{start, {u, y}, end, {x, v}, start}
	case "ellipse":
		for i := 0; i <= 80; i++ {
			sn, cs := math.Sincos(float64(i) * math.Pi / 40)
			path = append(path, [2]float32{(x + u + (u-x)*float32(cs)) / 2, (y + v + (v-y)*float32(sn)) / 2})
		}
	case "arrow":
		angle := math.Atan2(float64(v-y), float64(u-x))
		tip := func(t float64) [2]float32 {
			return [2]float32{u - 14*unit*float32(math.Cos(t)), v - 14*unit*float32(math.Sin(t))}
		}
		path = [][2]float32{start, end, tip(angle - .52), end, tip(angle + .52)}
	case "brush":
		for _, pt := range a.Points {
			path = append(path, xy(pt))
		}
	}
	pad := 12 * unit
	return path, [2]float32{max(r.X+pad, min(r.X+r.W-pad, x)), max(r.Y+pad, min(r.Y+r.H-pad, y))}
}

func paintAnnotation(p *ui.Painter, r ui.Rect, a artifact.ImageAnnotation) {
	if a.Kind == "pin" {
		if len(a.Points) == 0 {
			return
		}
		_, at := annotationPath(a, r, 1)
		x, y := at[0], at[1]
		p.Fill(ui.Rect{X: x - 16, Y: y - 16, W: 32, H: 32}, annotationBlue.Alpha(.20), 16)
		p.Fill(ui.Rect{X: x - 13, Y: y - 13, W: 26, H: 26}, theme.PureWhite, 13)
		p.Fill(ui.Rect{X: x - 11, Y: y - 11, W: 22, H: 22}, annotationBlue, 11)
		if a.Number > 0 {
			if l := p.ShapeText(strconv.Itoa(a.Number), style.Of(style.FontSize(12), style.FontWeight(700)), 24); l != nil {
				p.Text(l, x-l.Width/2, y-l.Height/2, theme.PureWhite)
			}
		}
		return
	}
	path, at := annotationPath(a, r, 1)
	if len(path) < 2 {
		return
	}
	if a.Kind == "rect" {
		x, y, u, v := path[0][0], path[0][1], path[2][0], path[2][1]
		p.Fill(ui.Rect{X: min(x, u), Y: min(y, v), W: max(x, u) - min(x, u), H: max(y, v) - min(y, v)}, annotationBlue.Alpha(.12), 1)
	}
	p.StrokePolyline(path, 4, theme.PureWhite.Alpha(.8))
	p.StrokePolyline(path, 2, annotationBlue)
	if a.Number == 0 {
		return
	}
	x, y := at[0], at[1]
	p.Fill(ui.Rect{X: x - 12, Y: y - 12, W: 24, H: 24}, theme.PureWhite, 12)
	p.Fill(ui.Rect{X: x - 11, Y: y - 11, W: 22, H: 22}, annotationBlue, 11)
	if l := p.ShapeText(strconv.Itoa(a.Number), style.Of(style.FontSize(12), style.FontWeight(700)), 24); l != nil {
		p.Text(l, x-l.Width/2, y-l.Height/2, theme.PureWhite)
	}
}

func decodeOriginal(raw []byte) (image.Image, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if min(cfg.Width, cfg.Height) <= 0 || max(cfg.Width, cfg.Height) > 32768 || int64(cfg.Width)*int64(cfg.Height) > 32<<20 {
		return nil, artifact.ErrTooLarge
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	return img, err
}

// Exports use the same fixed blue regardless of theme changes while a
// batch render runs on the background queue.
var annotationBlue = theme.Blue

func flattenAnnotations(src image.Image, marks []artifact.ImageAnnotation) ([]byte, error) {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(dst, dst.Bounds(), src, b.Min, draw.Src)
	r := ui.Rect{W: float32(b.Dx()), H: float32(b.Dy())}
	unit := max(float32(1), max(r.W, r.H)/900)
	legacyInk := image.NewUniform(color.RGBA{210, 44, 40, 255})
	disk := func(x, y, rad int, ink image.Image) {
		for dy := -rad; dy <= rad; dy++ {
			dx := int(math.Sqrt(float64(rad*rad - dy*dy)))
			draw.Draw(dst, image.Rect(x-dx, y+dy, x+dx+1, y+dy+1), ink, image.Point{}, draw.Src)
		}
	}
	for _, a := range marks {
		ink := legacyInk
		if a.Color == "blue" || a.Kind == "pin" {
			blue := annotationBlue
			ink = image.NewUniform(color.RGBA{blue.R, blue.G, blue.B, 255})
		}
		if a.Kind == "pin" {
			if len(a.Points) == 0 {
				continue
			}
			_, at := annotationPath(a, r, unit)
			x, y := int(at[0]+.5), int(at[1]+.5)
			disk(x, y, int(14*unit), image.White)
			disk(x, y, int(12*unit), ink)
			if a.Number > 0 {
				label := strconv.Itoa(a.Number)
				glyph := image.NewRGBA(image.Rect(0, 0, len(label)*7, 13))
				d := font.Drawer{Dst: glyph, Src: image.White, Face: basicfont.Face7x13, Dot: fixed.P(0, 11)}
				d.DrawString(label)
				w, h := int(min(float32(16), float32(glyph.Bounds().Dx()))*unit), int(13*unit)
				xdraw.BiLinear.Scale(dst, image.Rect(x-w/2, y-h/2, x-w/2+w, y-h/2+h), glyph, glyph.Bounds(), draw.Over, nil)
			}
			continue
		}
		path, at := annotationPath(a, r, unit)
		if len(path) < 2 {
			continue
		}
		for _, layer := range []struct {
			radius int
			ink    image.Image
		}{{int(2 * unit), image.White}, {int(1.25 * unit), ink}} {
			for i := 1; i < len(path); i++ {
				x, y := path[i-1][0], path[i-1][1]
				dx, dy := path[i][0]-x, path[i][1]-y
				n := max(1, int(math.Ceil(math.Hypot(float64(dx), float64(dy))/float64(unit))))
				for j := 0; j <= n; j++ {
					t := float32(j) / float32(n)
					disk(int(x+t*dx+.5), int(y+t*dy+.5), layer.radius, layer.ink)
				}
			}
		}
		x, y := int(at[0]), int(at[1])
		disk(x, y, int(12*unit), image.White)
		disk(x, y, int(11*unit), ink)
		label := strconv.Itoa(a.Number)
		glyph := image.NewRGBA(image.Rect(0, 0, len(label)*7, 13))
		d := font.Drawer{Dst: glyph, Src: image.White, Face: basicfont.Face7x13, Dot: fixed.P(0, 11)}
		d.DrawString(label)
		w, h := int(min(float32(16), float32(glyph.Bounds().Dx()))*unit), int(13*unit)
		xdraw.BiLinear.Scale(dst, image.Rect(x-w/2, y-h/2, x-w/2+w, y-h/2+h), glyph, glyph.Bounds(), draw.Over, nil)
	}
	var out bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}
	err := encoder.Encode(&out, dst)
	return out.Bytes(), err
}

func annotationPrompt(p agent.MessagePart, marks []artifact.ImageAnnotation, summary string) string {
	type change struct {
		Number  int    `json:"number"`
		Kind    string `json:"kind"`
		Comment string `json:"comment"`
	}
	edits := make([]change, 0, len(marks))
	for _, a := range marks {
		edits = append(edits, change{a.Number, a.Kind, a.Comment})
	}
	data, _ := json.Marshal(map[string]any{"artifact_id": p.ArtifactID, "revision_id": p.RevisionID, "summary": summary, "edits": edits})
	return "[image-annotation]\n" + string(data) + "\n[/image-annotation]\nPlease edit the original according to the numbered instructions. Do not include the markup in the result."
}

// A raw chat image has no revision. Promote its immutable source on explicit
// submission only. Reopening the delivery finds that same annotation layer.
func annotationSource(svc *artifact.Service, sid string, p agent.MessagePart, create bool) (agent.MessagePart, error) {
	if p.ArtifactID != "" {
		ref, err := artifactPart(svc, sid, p.ArtifactID, p.RevisionID)
		if err == nil && (p.AssetID == "" || p.AssetID == ref.AssetID) {
			return ref, nil
		}
		if p.AssetID == "" {
			return p, artifact.ErrNotFound
		}
		p.ArtifactID, p.RevisionID = "", ""
	}
	key := "image:" + p.DeliveryID
	if p.DeliveryID == "" {
		key = "blob:" + p.AssetID
	}
	list, err := svc.List(artifact.ListFilter{SessionID: sid, Kind: "image"})
	if err != nil {
		return p, err
	}
	for _, a := range list {
		if a.SourceEntryID == key {
			vs, err := svc.Versions(a.ID)
			if err != nil {
				return p, err
			}
			for _, v := range vs {
				if v.BlobHash == p.AssetID {
					p.ArtifactID, p.RevisionID = a.ID, v.ID
					return p, nil
				}
			}
		}
	}
	if !create {
		return p, nil
	}
	raw, err := svc.Blobs.Read(p.AssetID)
	if err != nil {
		return p, err
	}
	a, err := svc.Create(artifact.CreateInput{Kind: "image", SessionID: sid, SourceEntryID: key, Title: p.Name, MIME: p.MIME, Author: "user", Content: raw})
	p.ArtifactID, p.RevisionID = a.ID, a.HeadRevisionID
	return p, err
}

func prepareAnnotation(svc *artifact.Service, sid string, p agent.MessagePart, marks []artifact.ImageAnnotation, summary string) (string, agent.ImageAttachment, error) {
	var att agent.ImageAttachment
	p, err := annotationSource(svc, sid, p, true)
	if err != nil {
		return "", att, err
	}
	if err = svc.SaveAnnotations(p.ArtifactID, p.RevisionID, marks); err != nil {
		return "", att, err
	}
	raw, err := svc.Blobs.Read(p.AssetID)
	if err != nil {
		return "", att, err
	}
	src, err := decodeOriginal(raw)
	if err != nil {
		return "", att, err
	}
	data, err := flattenAnnotations(src, marks)
	if err != nil {
		return "", att, err
	}
	att = agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(data), MimeType: "image/png", Label: fmt.Sprintf("annotations-%d.png", len(marks))}
	return annotationPrompt(p, marks, summary), att, nil
}

// multiPinPrompt formats a structured batch prompt mapping every numbered
// spatial pin (#1, #2, #3...) and its normalized (x%, y%) coordinate to its
// editing instruction for single-turn multi-anchor image/WebView edits.
func multiPinPrompt(p agent.MessagePart, marks []artifact.ImageAnnotation, summary string) string {
	type pinSpec struct {
		Number  int     `json:"number"`
		Kind    string  `json:"kind"`
		XPct    float64 `json:"x_pct"`
		YPct    float64 `json:"y_pct"`
		Comment string  `json:"comment"`
	}
	pins := make([]pinSpec, 0, len(marks))
	var lines []string
	for _, a := range marks {
		var xPct, yPct float64
		if len(a.Points) > 0 {
			xPct = math.Round(a.Points[0].X*1000) / 10
			yPct = math.Round(a.Points[0].Y*1000) / 10
		}
		pins = append(pins, pinSpec{
			Number:  a.Number,
			Kind:    a.Kind,
			XPct:    xPct,
			YPct:    yPct,
			Comment: strings.TrimSpace(a.Comment),
		})
		inst := strings.TrimSpace(a.Comment)
		if inst == "" {
			inst = "(请优化此锚点位置)"
		}
		lines = append(lines, fmt.Sprintf("#%d (%.0f%%, %.0f%%) -> %s", a.Number, xPct, yPct, inst))
	}
	data, _ := json.Marshal(map[string]any{
		"artifact_id": p.ArtifactID,
		"revision_id": p.RevisionID,
		"summary":     strings.TrimSpace(summary),
		"pins":        pins,
	})
	var sb strings.Builder
	sb.WriteString("[multi-pin-edit]\n")
	sb.Write(data)
	sb.WriteString("\n[/multi-pin-edit]\n")
	fmt.Fprintf(&sb, "请按图中编号空间锚点一次完成全部 %d 处改动（输出最终成图时请勿保留编号标注）：\n", len(marks))
	sb.WriteString(strings.Join(lines, "\n"))
	if s := strings.TrimSpace(summary); s != "" {
		sb.WriteString("\n总体要求：")
		sb.WriteString(s)
	}
	return sb.String()
}

// prepareMultiPinBatch saves all spatial pins/annotations onto the artifact
// revision, flattens ALL numbered pins onto ONE annotated PNG, and builds the
// structured multi-anchor prompt.
func prepareMultiPinBatch(svc *artifact.Service, sid string, p agent.MessagePart, marks []artifact.ImageAnnotation, summary string) (string, agent.ImageAttachment, error) {
	var att agent.ImageAttachment
	p, err := annotationSource(svc, sid, p, true)
	if err != nil {
		return "", att, err
	}
	if err = svc.SaveAnnotations(p.ArtifactID, p.RevisionID, marks); err != nil {
		return "", att, err
	}
	raw, err := svc.Blobs.Read(p.AssetID)
	if err != nil {
		return "", att, err
	}
	src, err := decodeOriginal(raw)
	if err != nil {
		return "", att, err
	}
	data, err := flattenAnnotations(src, marks)
	if err != nil {
		return "", att, err
	}
	att = agent.ImageAttachment{
		Data:     base64.StdEncoding.EncodeToString(data),
		MimeType: "image/png",
		Label:    fmt.Sprintf("multi-pin-%d.png", len(marks)),
	}
	return multiPinPrompt(p, marks, summary), att, nil
}

func extendMark(a *artifact.ImageAnnotation, pt artifact.NormalizedPoint) {
	if a.Kind != "brush" {
		a.Points[1] = pt
	} else if pt != a.Points[len(a.Points)-1] {
		a.Points = append(a.Points, pt)
	}
}

func markSpan(points []artifact.NormalizedPoint, r ui.Rect) float64 {
	lo, hi := points[0], points[0]
	for _, p := range points[1:] {
		lo.X, lo.Y = min(lo.X, p.X), min(lo.Y, p.Y)
		hi.X, hi.Y = max(hi.X, p.X), max(hi.Y, p.Y)
	}
	return max((hi.X-lo.X)*float64(r.W), (hi.Y-lo.Y)*float64(r.H))
}

func (s *Shell) markLocation(prefix string, a artifact.ImageAnnotation) string {
	if prefix != "" {
		prefix += " · "
	}
	pt := a.Points[0]
	return fmt.Sprintf(s.tr("%s区域 #%d (%.0f%%, %.0f%%)", "%sArea #%d (%.0f%%, %.0f%%)"), prefix, a.Number, pt.X*100, pt.Y*100)
}

// Prepare the composer's bounded preview on the image loading queue.
// The batch export still uses the original at full resolution.
func annotationPreview(src image.Image) image.Image {
	b := src.Bounds()
	size := max(b.Dx(), b.Dy())
	const limit = 896
	if size <= limit {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, max(1, b.Dx()*limit/size), max(1, b.Dy()*limit/size)))
	xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	return dst
}
