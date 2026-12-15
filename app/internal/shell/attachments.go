package shell

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/egoist/mygo"

	"agentlite/internal/agent"
)

const (
	maxDirectImageBytes  = 4 * 1024 * 1024  // 4 MB target cap for inline base64 vision payloads
	maxRawImageFileBytes = 25 * 1024 * 1024 // 25 MB safety cap before falling back to file path
	maxImageEdgePx       = 2048             // proportional downscale ceiling for oversized images
)

// Package-level hooks for system clipboard reads (swapped in unit tests).
var (
	clipboardReadFiles = func() ([]string, error) { return mygo.Clipboard.ReadFiles() }
	clipboardReadImage = func() []byte { return mygo.Clipboard.ReadImage() }
	clipboardReadText  = func() string { return mygo.Clipboard.ReadText() }
)

// hasPendingAttachments reports whether any images or local file paths are
// queued on the active composer.
func (s *Shell) hasPendingAttachments() bool {
	return len(s.chat.pendingImages) > 0 || len(s.chat.pendingFiles) > 0
}

// imageMimeForPath returns the direct multimodal MIME type for common raster
// images, or ("", true) if the extension is an image that needs macOS sips
// conversion to PNG, or ("", false) for non-image files.
func imageMimeForPath(path string) (mime string, needsConvert bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", false
	case ".jpg", ".jpeg":
		return "image/jpeg", false
	case ".gif":
		return "image/gif", false
	case ".webp":
		return "image/webp", false
	case ".heic", ".heif", ".tif", ".tiff", ".bmp":
		return "", true
	default:
		return "", false
	}
}

func convertImageToPNGMacOS(srcPath string) ([]byte, error) {
	if runtime.GOOS != "darwin" {
		return nil, fmt.Errorf("image conversion unsupported on %s", runtime.GOOS)
	}
	tmp, err := os.CreateTemp("", "agentlite-img-*.png")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tmpPath)

	cmd := exec.Command("/usr/bin/sips", "-s", "format", "png", srcPath, "--out", tmpPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("sips failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return os.ReadFile(tmpPath)
}

// downscaleImageBytes shrinks oversized images proportionally so max(w,h) <= maxEdge
// and encodes as JPEG so vision models reliably accept large Retina screenshots/photos.
func downscaleImageBytes(raw []byte, mime string) ([]byte, string, error) {
	if len(raw) <= maxDirectImageBytes {
		return raw, mime, nil
	}
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil, "", fmt.Errorf("empty image bounds")
	}
	tw, th := w, h
	if w > maxImageEdgePx || h > maxImageEdgePx {
		if w >= h {
			tw = maxImageEdgePx
			th = max(1, h*maxImageEdgePx/w)
		} else {
			th = maxImageEdgePx
			tw = max(1, w*maxImageEdgePx/h)
		}
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	if tw == w && th == h {
		draw.Draw(dst, dst.Bounds(), img, b.Min, draw.Src)
	} else {
		for y := 0; y < th; y++ {
			sy := b.Min.Y + y*h/th
			for x := 0; x < tw; x++ {
				sx := b.Min.X + x*w/tw
				dst.Set(x, y, img.At(sx, sy))
			}
		}
	}
	for _, q := range []int{85, 72, 58} {
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, dst, &jpeg.Options{Quality: q}); err != nil {
			return nil, "", err
		}
		if buf.Len() <= maxDirectImageBytes || q == 58 {
			return buf.Bytes(), "image/jpeg", nil
		}
	}
	return raw, mime, nil
}

func loadImageAttachmentFromFile(absPath string) (agent.ImageAttachment, bool) {
	info, err := os.Stat(absPath)
	if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxRawImageFileBytes {
		return agent.ImageAttachment{}, false
	}
	mime, needsConvert := imageMimeForPath(absPath)
	if mime == "" && !needsConvert {
		return agent.ImageAttachment{}, false
	}
	var raw []byte
	if needsConvert {
		raw, err = convertImageToPNGMacOS(absPath)
		if err != nil || len(raw) == 0 {
			return agent.ImageAttachment{}, false
		}
		mime = "image/png"
	} else {
		raw, err = os.ReadFile(absPath)
		if err != nil || len(raw) == 0 {
			return agent.ImageAttachment{}, false
		}
	}
	if len(raw) > maxDirectImageBytes {
		scaled, scaledMime, err := downscaleImageBytes(raw, mime)
		if err != nil || len(scaled) > maxDirectImageBytes {
			return agent.ImageAttachment{}, false
		}
		raw, mime = scaled, scaledMime
	}
	return agent.ImageAttachment{
		Data:     base64.StdEncoding.EncodeToString(raw),
		MimeType: mime,
		Label:    filepath.Base(absPath),
		FilePath: absPath,
	}, true
}

func (s *Shell) appendPendingFileUnique(absPath string) bool {
	if absPath == "" {
		return false
	}
	if slices.Contains(s.chat.pendingFiles, absPath) {
		return false
	}
	s.chat.pendingFiles = append(s.chat.pendingFiles, absPath)
	return true
}

func (s *Shell) appendPendingImageUnique(att agent.ImageAttachment) bool {
	if att.FilePath != "" {
		for _, existing := range s.chat.pendingImages {
			if existing.FilePath == att.FilePath {
				return false
			}
		}
	}
	s.chat.pendingImages = append(s.chat.pendingImages, att)
	return true
}

// AttachPaths attaches dropped or pasted local paths to the active composer:
//   - Images are loaded into s.chat.pendingImages (sent directly to multimodal models)
//   - All other files and directories are added to s.chat.pendingFiles (sent as local paths)
func (s *Shell) AttachPaths(paths []string) (imgCount, fileCount int) {
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			abs = filepath.Clean(p)
		}
		info, err := os.Stat(abs)
		if err != nil {
			continue
		}
		if !info.IsDir() {
			mime, needsConvert := imageMimeForPath(abs)
			if mime != "" || needsConvert {
				if att, ok := loadImageAttachmentFromFile(abs); ok {
					if s.appendPendingImageUnique(att) {
						imgCount++
					}
					continue
				}
			}
		}
		if s.appendPendingFileUnique(abs) {
			fileCount++
		}
	}
	if imgCount == 0 && fileCount == 0 {
		return 0, 0
	}
	s.syncPendingAttachmentsToDraft()
	s.notifyAttachmentToast(imgCount, fileCount)
	s.invalidate()
	return imgCount, fileCount
}

// AttachClipboardImage attaches raw PNG image bytes from the system clipboard
// directly to s.chat.pendingImages for multimodal model inspection.
func (s *Shell) AttachClipboardImage(pngBytes []byte) bool {
	if len(pngBytes) == 0 {
		return false
	}
	raw, mime := pngBytes, "image/png"
	if len(raw) > maxDirectImageBytes {
		scaled, scaledMime, err := downscaleImageBytes(raw, mime)
		if err != nil {
			return false
		}
		raw, mime = scaled, scaledMime
	}
	n := len(s.chat.pendingImages) + 1
	lbl := s.tr("粘贴图片", "Pasted Image")
	if n > 1 {
		lbl = fmt.Sprintf("%s #%d", lbl, n)
	}
	s.chat.pendingImages = append(s.chat.pendingImages, agent.ImageAttachment{
		Data:     base64.StdEncoding.EncodeToString(raw),
		MimeType: mime,
		Label:    lbl,
	})
	s.syncPendingAttachmentsToDraft()
	s.notifyAttachmentToast(1, 0)
	s.invalidate()
	return true
}

// TryPasteComposerAttachment handles paste (⌘V / Edit->Paste / context menu Paste)
// inside any chat composer (Lite, Panel, Console IM Chat, Console Workbench).
func (s *Shell) TryPasteComposerAttachment() bool {
	return s.TryPasteComposerAttachmentWithText("")
}

// TryPasteComposerAttachmentWithText implements ui.TextInput/TextArea OnPaste:
//  1. If the clipboard contains local Finder file URLs, attaches images directly
//     and other files/folders by path (returning true to consume paste).
//  2. If the paste carries non-empty plain text (from text/code/spreadsheet),
//     returns false so native text paste inserts it normally.
//  3. If the clipboard holds an image (screenshot / Copy Image), attaches it as
//     an ImageAttachment and returns true.
func (s *Shell) TryPasteComposerAttachmentWithText(pastedText string) bool {
	if paths, err := clipboardReadFiles(); err == nil && len(paths) > 0 {
		var existing []string
		for _, p := range paths {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if _, err := os.Stat(p); err == nil {
				existing = append(existing, p)
			}
		}
		if len(existing) > 0 {
			s.AttachPaths(existing)
			return true
		}
	}
	if strings.TrimSpace(pastedText) != "" {
		return false
	}
	if strings.TrimSpace(clipboardReadText()) != "" {
		return false
	}
	if img := clipboardReadImage(); len(img) > 0 {
		if s.AttachClipboardImage(img) {
			return true
		}
	}
	return false
}

// handleWindowFileDrop handles OS drag-and-drop onto any Agent Lite chat surface.
func (s *Shell) handleWindowFileDrop(paths []string, source string) {
	if len(paths) == 0 {
		return
	}
	imgCount, fileCount := s.AttachPaths(paths)
	if imgCount == 0 && fileCount == 0 {
		return
	}
	if source == "console" && s.console.view != cViewChat {
		s.consoleToast(s.tr("已添加到当前对话附件，切回对话即可发送", "Attached to active chat — switch to Chat to send"))
	}
}

func (s *Shell) syncPendingAttachmentsToDraft() {
	id := s.DraftSessionID()
	d := s.ensureDraftEntry(id)
	d.PendingImages = slices.Clone(s.chat.pendingImages)
	d.PendingImageCount = len(d.PendingImages)
	d.PendingFiles = slices.Clone(s.chat.pendingFiles)
	d.PendingFileCount = len(d.PendingFiles)
}

func (s *Shell) notifyAttachmentToast(imgCount, fileCount int) {
	var msg string
	switch {
	case imgCount > 0 && fileCount > 0:
		msg = fmt.Sprintf(
			s.tr("已添加 %d 张图片（直发模型）与 %d 个文件（传递位置）", "Attached %d image(s) for model and %d file path(s)"),
			imgCount, fileCount,
		)
	case imgCount > 0:
		effModel, _ := s.EffectiveSessionModelThinking(s.sess.activeID)
		if !modelSupportsImages(effModel) {
			msg = fmt.Sprintf(
				s.tr("已添加 %d 张图片（当前模型 %s 为纯文本模式，已保留文件路径上下文）", "Attached %d image(s) (%s is text-only; path context preserved)"),
				imgCount, effModel,
			)
		} else {
			msg = fmt.Sprintf(
				s.tr("已添加 %d 张图片（将直接发给模型）", "Attached %d image(s) for multimodal input"),
				imgCount,
			)
		}
	case fileCount > 0:
		msg = fmt.Sprintf(
			s.tr("已添加 %d 个文件（发送时传递本地位置）", "Attached %d local file path(s)"),
			fileCount,
		)
	}
	if msg != "" {
		s.notifyAppShotToast(msg)
	}
}

func humanFileSizeCompact(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%dB", n)
	case n < 1024*1024:
		return fmt.Sprintf("%dKB", max(1, (n+1023)/1024))
	default:
		return fmt.Sprintf("%.1fMB", float64(n)/(1024*1024))
	}
}

// formatAttachedFilesDisplay formats compact user-visible lines appended to the
// chat bubble so conversation history clearly records which local paths were sent.
func formatAttachedFilesDisplay(files []string) string {
	if len(files) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, p := range files {
		if i > 0 {
			sb.WriteByte('\n')
		}
		prefix := "📎 "
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			prefix = "📁 "
		}
		sb.WriteString(prefix)
		sb.WriteString(p)
	}
	return sb.String()
}

// formatAttachedFilesWirePrefix emits a structured [attached_files]...[/attached_files]
// prefix for the model with exact absolute paths and file/directory metadata.
func formatAttachedFilesWirePrefix(files []string) string {
	if len(files) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("[attached_files]\n")
	for _, p := range files {
		meta := "file"
		if info, err := os.Stat(p); err == nil {
			if info.IsDir() {
				meta = "directory"
			} else {
				meta = "file, " + humanFileSizeCompact(info.Size())
			}
		}
		fmt.Fprintf(&sb, "- %s (%s)\n", p, meta)
	}
	sb.WriteString("[/attached_files]\n")
	return sb.String()
}
