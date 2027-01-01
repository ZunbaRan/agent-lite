package shell

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
	"golang.org/x/image/bmp"
	"golang.org/x/image/tiff"
	"golang.org/x/image/webp"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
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

// hasPendingAttachments reports whether any images, comments or local file paths are
// queued on the active composer.
func (s *Shell) hasPendingAttachments() bool {
	return len(s.chat.pendingImages) > 0 || len(s.chat.pendingFiles) > 0 || s.hasComposerComments()
}

// imageMimeForPath returns the direct multimodal MIME type for common raster
// images, or ("", true) if the extension is an image that needs conversion to
// PNG (convertImageToPNG), or ("", false) for non-image files.
func imageMimeForPath(path string) (mime string, needsConvert bool) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".png":
		return "image/png", false
	case ".jpg", ".jpeg":
		return "image/jpeg", false
	case ".gif":
		return "image/gif", false
	case ".webp", ".heic", ".heif", ".tif", ".tiff", ".bmp":
		return "", true
	default:
		return "", false
	}
}

// convertImageToPNG re-encodes an image file models do not take as PNG. HEIC
// has no Go decoder and needs macOS.
func convertImageToPNG(srcPath string) ([]byte, error) {
	var (
		decode       func(io.Reader) (image.Image, error)
		decodeConfig func(io.Reader) (image.Config, error)
	)
	switch ext := strings.ToLower(filepath.Ext(srcPath)); ext {
	case ".bmp":
		decode, decodeConfig = bmp.Decode, bmp.DecodeConfig
	case ".tif", ".tiff":
		decode, decodeConfig = tiff.Decode, tiff.DecodeConfig
	case ".webp":
		decode, decodeConfig = webp.Decode, webp.DecodeConfig
	case ".heic", ".heif":
		if runtime.GOOS == "darwin" {
			return convertImageWithSips(srcPath)
		}
		return nil, fmt.Errorf("HEIC images are unsupported on %s", runtime.GOOS)
	default:
		return nil, fmt.Errorf("no image converter for %q", ext)
	}
	raw, err := os.ReadFile(srcPath)
	if err != nil {
		return nil, err
	}
	cfg, err := decodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if err := checkImageDimensions(cfg); err != nil {
		return nil, err
	}
	img, err := decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&out, img); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// checkImageDimensions bounds a full decode, even of a tiny compressed input.
func checkImageDimensions(cfg image.Config) error {
	if int64(cfg.Width)*int64(cfg.Height) > 100<<20 || max(cfg.Width, cfg.Height) > 65535 {
		return fmt.Errorf("image too large to decode: %d×%d", cfg.Width, cfg.Height)
	}
	return nil
}

func convertImageWithSips(srcPath string) ([]byte, error) {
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
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, "", err
	}
	pixels := int64(cfg.Width) * int64(cfg.Height)
	if len(raw) <= maxDirectImageBytes && pixels <= 24<<20 && max(cfg.Width, cfg.Height) <= maxImageEdgePx {
		return raw, mime, nil
	}
	if err := checkImageDimensions(cfg); err != nil {
		return nil, "", err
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
		if buf.Len() <= maxDirectImageBytes {
			return buf.Bytes(), "image/jpeg", nil
		}
	}
	return nil, "", fmt.Errorf("image exceeds inline limit")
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
		raw, err = convertImageToPNG(absPath)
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
	raw, mime, err = downscaleImageBytes(raw, mime)
	if err != nil {
		return agent.ImageAttachment{}, false
	}
	return agent.ImageAttachment{
		Data:     base64.StdEncoding.EncodeToString(raw),
		MimeType: mime,
		Label:    filepath.Base(absPath),
		FilePath: absPath,
	}, true
}

// pendingAttachments returns what waits in sessID's composer. The open
// session's live in s.chat, every other's in its draft.
func (s *Shell) pendingAttachments(sessID string) (imgs []agent.ImageAttachment, files []string) {
	id := normalizeDraftSessionID(sessID)
	if id == s.DraftSessionID() {
		return s.chat.pendingImages, s.chat.pendingFiles
	}
	d := s.ensureDraftEntry(id)
	return d.PendingImages, d.PendingFiles
}

func (s *Shell) setPendingAttachments(sessID string, imgs []agent.ImageAttachment, files []string) {
	id := normalizeDraftSessionID(sessID)
	if id == s.DraftSessionID() {
		s.chat.pendingImages, s.chat.pendingFiles = imgs, files
		s.syncPendingAttachmentsToDraft()
		return
	}
	d := s.ensureDraftEntry(id)
	d.PendingImages, d.PendingImageCount = imgs, len(imgs)
	d.PendingFiles, d.PendingFileCount = files, len(files)
	d.UpdatedAt = time.Now()
}

// rejectCloudAttachment reports, telling the user, that sessID runs on a
// server, which can neither take images nor read paths of this Mac.
func (s *Shell) rejectCloudAttachment(sessID string) bool {
	if !s.isCloudSession(s.sessionByID(normalizeDraftSessionID(sessID))) {
		return false
	}
	s.consoleToast(s.cloudAttachmentText())
	return true
}

func (s *Shell) cloudAttachmentText() string {
	return s.tr("云端运行会话暂不支持直接粘贴本地图片，请先上传至项目文件", "Cloud sessions do not support direct clipboard images yet; upload to project files instead")
}

func (s *Shell) uploadButton(key string, size float32) ui.Element {
	return iconBtn(key, s.tr("上传文件/图片", "Upload files or images"), lucide.FileUp(), iconStyle{
		size: size, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 15,
	}).OnClick(s.pickComposerAttachments)
}

func (s *Shell) uploadPlusButton(key string, size float32) ui.Element {
	return iconBtn(key, s.tr("上传文件/图片", "Upload files or images"), iconPlus, iconStyle{
		size: size, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 15,
	}).OnClick(s.pickComposerAttachments)
}

func (s *Shell) pickComposerAttachments() {
	sid := s.DraftSessionID()
	s.pickAttachments(func(paths []string) {
		if sid != s.DraftSessionID() {
			s.notifyAppShotToast(s.tr("会话已切换，请重新选择附件", "Chat changed. Please select attachments again."))
			return
		}
		s.AttachPaths(paths)
	})
}

// pickComposerAttachmentsForSession picks files for sessionID's composer,
// whichever session is open by the time they are picked.
func (s *Shell) pickComposerAttachmentsForSession(sessionID string) {
	if s.rejectCloudAttachment(sessionID) {
		return
	}
	s.pickAttachments(func(paths []string) { s.AttachPathsForSession(sessionID, paths) })
}

func (s *Shell) pickAttachments(picked func(paths []string)) {
	if s.panel == nil || s.pickingAttachments {
		return
	}
	s.pickingAttachments = true
	opts := mygo.OpenDialogOptions{Parent: mygo.FocusedWindow(), Title: s.tr("上传文件/图片", "Upload files or images"), Multiple: true}
	go func() {
		paths, err := mygo.Dialog.Open(opts)
		s.onMainNoInv(func() {
			s.pickingAttachments = false
			if err == nil && len(paths) == 0 {
				return
			}
			if err != nil {
				s.notifyAppShotToast(err.Error())
			} else {
				picked(paths)
			}
		})
	}()
}

// AttachPaths attaches dropped or pasted local paths to the active composer:
//   - Images are loaded into s.chat.pendingImages (sent directly to multimodal models)
//   - All other files and directories are added to s.chat.pendingFiles (sent as local paths)
func (s *Shell) AttachPaths(paths []string) (imgCount, fileCount int) {
	return s.attachPathsTo(s.DraftSessionID(), paths)
}

// AttachPathsForSession is AttachPaths for the composer of any session, which
// need not be the open one.
func (s *Shell) AttachPathsForSession(sessionID string, paths []string) (imgCount, fileCount int) {
	if len(paths) == 0 || s.rejectCloudAttachment(sessionID) {
		return 0, 0
	}
	return s.attachPathsTo(sessionID, paths)
}

func (s *Shell) attachPathsTo(sessID string, paths []string) (imgCount, fileCount int) {
	imgs, files := s.pendingAttachments(sessID)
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
					if !slices.ContainsFunc(imgs, func(x agent.ImageAttachment) bool { return x.FilePath == att.FilePath }) {
						imgs = append(slices.Clone(imgs), att)
						imgCount++
					}
					continue
				}
			}
		}
		if !slices.Contains(files, abs) {
			files = append(slices.Clone(files), abs)
			fileCount++
		}
	}
	if imgCount == 0 && fileCount == 0 {
		return 0, 0
	}
	s.setPendingAttachments(sessID, imgs, files)
	s.notifyAttachmentToast(sessID, imgCount, fileCount)
	s.invalidate()
	return imgCount, fileCount
}

// AttachClipboardImage attaches raw PNG image bytes from the system clipboard
// directly to s.chat.pendingImages for multimodal model inspection.
func (s *Shell) AttachClipboardImage(pngBytes []byte) bool {
	return s.attachClipboardImageTo(s.DraftSessionID(), pngBytes)
}

// AttachClipboardImageForSession is AttachClipboardImage for the composer of
// any session.
func (s *Shell) AttachClipboardImageForSession(sessionID string, pngBytes []byte) bool {
	if len(pngBytes) == 0 || s.rejectCloudAttachment(sessionID) {
		return false
	}
	return s.attachClipboardImageTo(sessionID, pngBytes)
}

func (s *Shell) attachClipboardImageTo(sessID string, pngBytes []byte) bool {
	if len(pngBytes) == 0 {
		return false
	}
	raw, mime, err := downscaleImageBytes(pngBytes, "image/png")
	if err != nil {
		return false
	}
	imgs, files := s.pendingAttachments(sessID)
	lbl := s.tr("粘贴图片", "Pasted Image")
	if n := len(imgs) + 1; n > 1 {
		lbl = fmt.Sprintf("%s #%d", lbl, n)
	}
	s.setPendingAttachments(sessID, append(slices.Clone(imgs), agent.ImageAttachment{
		Data:     base64.StdEncoding.EncodeToString(raw),
		MimeType: mime,
		Label:    lbl,
	}), files)
	s.notifyAttachmentToast(sessID, 1, 0)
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
//  2. Preserve plain text except for an image's companion URL or filename.
//  3. Consume only when an image was actually attached.
func (s *Shell) TryPasteComposerAttachmentWithText(pastedText string) bool {
	return s.tryPaste(s.consoleDraftSessionID(), pastedText, s.AttachPaths, s.AttachClipboardImage)
}

// TryPasteComposerAttachmentForSession is TryPasteComposerAttachmentWithText
// for the composer of any session. A cloud session takes neither files nor
// images: the paste is used up by saying so, and text pastes as usual.
func (s *Shell) TryPasteComposerAttachmentForSession(sessionID, pastedText string) bool {
	id := normalizeDraftSessionID(sessionID)
	cloud := s.isCloudSession(s.sessionByID(id))
	return s.tryPaste(id, pastedText,
		func(paths []string) (int, int) { return s.AttachPathsForSession(id, paths) },
		func(img []byte) bool { return s.AttachClipboardImageForSession(id, img) || cloud && len(img) > 0 })
}

func (s *Shell) tryPaste(key, pastedText string, attachPaths func([]string) (int, int), attachImage func([]byte) bool) bool {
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
			// One ⌘V can reach a composer twice (the Edit menu's Paste and the
			// paste-anywhere redirect): the second one is taken and dropped.
			if s.gemPasteAgain(key, []byte(strings.Join(existing, "\x00"))) {
				return true
			}
			attachPaths(existing)
			return true
		}
	}
	text := strings.TrimSpace(pastedText)
	if text == "" {
		text = strings.TrimSpace(clipboardReadText())
	}
	if text != "" && !imageClipboardLabel(text) {
		return false
	}
	img := clipboardReadImage()
	if len(img) > 0 && s.gemPasteAgain(key, img) {
		return true
	}
	return attachImage(img)
}

func imageClipboardLabel(text string) bool {
	if strings.IndexFunc(text, unicode.IsSpace) >= 0 {
		return false
	}
	if u, err := url.Parse(text); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" {
		// Browser image URLs may have no extension or use a CDN query.
		return true
	}
	mime, convert := imageMimeForPath(text)
	return (mime != "" || convert) && len(text) > len(filepath.Ext(text)) && !strings.ContainsAny(text, "/\\:=<>")
}

// handleWindowFileDrop handles OS drag-and-drop onto any Agent Lite chat surface.
func (s *Shell) handleWindowFileDrop(paths []string, source string) {
	if len(paths) == 0 {
		return
	}
	// When the Screen-Edge Drop Portal / Material Tray is open, stage dropped
	// files cleanly into the tray without immediately sending or firing a turn.
	if s.IsDropPortalOpen() {
		s.AddTrayFiles(paths)
		return
	}
	if sid := s.cockpitComposerSession(); source == "console" && sid != "" {
		s.AttachPathsForSession(sid, paths) // its composer is the one in view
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

func (s *Shell) notifyAttachmentToast(sessID string, imgCount, fileCount int) {
	var msg string
	switch {
	case imgCount > 0 && fileCount > 0:
		msg = fmt.Sprintf(
			s.tr("已添加 %d 张图片（直发模型）与 %d 个文件（传递位置）", "Attached %d image(s) for model and %d file path(s)"),
			imgCount, fileCount,
		)
	case imgCount > 0:
		effModel, _ := s.EffectiveSessionModelThinking(sessID)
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

// Older prompts ended with a generated paragraph of absolute paths. Remove
// only matching lines in that suffix, leaving prose and unmatched paths alone.
func cleanAttachmentSuffix(text string, parts []agent.MessagePart) string {
	if len(parts) == 0 || !strings.Contains(text, "📎 ") {
		return text
	}
	start := 0
	if i := strings.LastIndex(text, "\n\n"); i >= 0 {
		start = i + 2
	}
	names := map[string]int{}
	for _, p := range parts {
		if p.Kind == artifact.DeliveryFile {
			names[p.Name]++
		}
	}
	var keep []string
	for _, line := range strings.Split(text[start:], "\n") {
		path, file := strings.CutPrefix(line, "📎 ")
		if !file && !strings.HasPrefix(line, "📁 ") {
			return text
		}
		name := filepath.Base(path)
		if file && filepath.IsAbs(path) && names[name] > 0 {
			names[name]--
		} else {
			keep = append(keep, line)
		}
	}
	if len(keep) == 0 {
		return strings.TrimSuffix(text[:start], "\n\n")
	}
	return text[:start] + strings.Join(keep, "\n")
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

func (s *Shell) reserveUserMedia(m *message, imgs []agent.ImageAttachment, files []string) {
	if len(imgs)+len(files) == 0 {
		return
	}
	for i, img := range imgs {
		partID := fmt.Sprintf("uimg-%d-%d", m.id, i)
		part := agent.MessagePart{ID: partID, Kind: artifact.DeliveryImage, Name: img.Label, MIME: img.MimeType, Size: int64(base64.StdEncoding.DecodedLen(len(img.Data)))}
		// Reserve the aspect ratio at dispatch, never parse pixels in a view.
		header := base64.NewDecoder(base64.StdEncoding, strings.NewReader(img.Data))
		if cfg, _, err := image.DecodeConfig(io.LimitReader(header, 64<<10)); err == nil {
			part.Width, part.Height = cfg.Width, cfg.Height
		}
		if img.Data != "" {
			if m.pendingImgs == nil {
				m.pendingImgs = make(map[string]string, len(imgs))
			}
			m.pendingImgs[partID] = img.Data
		}
		m.parts = append(m.parts, part)
	}
	for _, f := range files {
		m.parts = append(m.parts, agent.MessagePart{Kind: artifact.DeliveryFile, Name: filepath.Base(f)})
	}
}

func (s *Shell) archiveUserMedia(sid string, m *message, imgs []agent.ImageAttachment, files []string) {
	c := s.thumbs
	if c == nil || len(imgs)+len(files) == 0 {
		return
	}
	entry := m.entryID
	unavailable := s.tr("仅发送路径，无法归档", "Path sent, preview unavailable")
	tooLarge := s.tr("仅发送路径，文件超过归档上限", "Path sent, file exceeds archive limit")
	if !s.persistMedia(m, func() {
		var parts []agent.MessagePart
		var archivedIDs []string
		for i, img := range imgs {
			partID := fmt.Sprintf("uimg-%d-%d", m.id, i)
			data, err := base64.StdEncoding.DecodeString(img.Data)
			if err != nil {
				continue
			}
			hash, err := c.svc.Blobs.Put(data)
			if err != nil {
				continue
			}
			d, err := c.svc.RecordDelivery(artifact.DeliveryRecord{SessionID: sid, Role: "user", EntryID: entry, Kind: artifact.DeliveryImage, Name: img.Label, MIME: img.MimeType, AssetID: hash})
			if err == nil {
				parts = append(parts, deliveryPart(d))
				archivedIDs = append(archivedIDs, partID)
			}
		}
		for _, path := range files {
			part := agent.MessagePart{Kind: artifact.DeliveryFile, Name: filepath.Base(path), Caption: unavailable}
			raw, err := c.svc.ReadWorkspaceFile(filepath.Dir(path), part.Name)
			if err == artifact.ErrTooLarge {
				part.Caption = tooLarge
			}
			if err == nil {
				if hash, e := c.svc.Blobs.Put(raw); e == nil {
					d, e := c.svc.RecordDelivery(artifact.DeliveryRecord{SessionID: sid, Role: "user", EntryID: entry, Kind: artifact.DeliveryFile, AssetID: hash, Name: part.Name, MIME: artifact.DetectMIME(path, raw)})
					if e == nil {
						part = deliveryPart(d)
					}
				}
			}
			parts = append(parts, part)
		}
		s.onMainNoInv(func() {
			for _, id := range archivedIDs {
				delete(m.pendingImgs, id)
			}
			if len(m.pendingImgs) == 0 {
				m.pendingImgs = nil
			}
			m.parts = parts
			m.partsChanged()
			if entry == "" {
				s.bindUserMedia(sid, m)
			}
		})
	}) {
		s.consoleToast(s.tr("附件队列已满", "Attachment queue full"))
	}
}

func (s *Shell) bindUserMedia(sid string, m *message) {
	c, entry := s.thumbs, m.entryID
	if entry == "" || c == nil {
		return
	}
	var ids []string
	for _, part := range m.parts {
		if part.DeliveryID != "" {
			ids = append(ids, part.DeliveryID)
		}
	}
	if len(ids) > 0 {
		s.persistMedia(m, func() {
			for _, id := range ids {
				_ = c.svc.BindUserDelivery(sid, id, entry)
			}
		})
	}
}

// Fork and rewind need the committed rows as well as the updated UI parts.
// Keep the UI responsive while the serial writer finishes a large upload.
func (s *Shell) persistMedia(m *message, write func()) bool {
	if s.thumbs == nil {
		return false
	}
	m.mediaWrites++
	if !s.thumbs.persist(func() {
		write()
		s.onMainNoInv(m.finishMediaWrite)
	}) {
		m.mediaWrites--
		return false
	}
	return true
}

func (m *message) finishMediaWrite() {
	m.mediaWrites--
	if m.mediaWrites == 0 && m.afterMedia != nil {
		resume := m.afterMedia
		m.afterMedia = nil
		resume()
	}
}

func (s *Shell) deferMediaBranch(resume func()) bool {
	for _, m := range s.chat.msgs {
		if m != nil && m.mediaWrites > 0 {
			sid := s.activeSessID()
			m.afterMedia = func() {
				if s.activeSessID() == sid && slices.Contains(s.chat.msgs, m) {
					resume()
				}
			}
			return true
		}
	}
	return false
}
