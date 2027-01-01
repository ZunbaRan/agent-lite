package shell

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/theme"
)

// ==================== ATTACHMENTS OF A PROJECT MESSAGE ====================

// promptMedia is what goes along with a prompt: images for the model itself,
// files by their path.
type promptMedia struct {
	imgs  []agent.ImageAttachment
	files []string
}

func (pm promptMedia) empty() bool { return len(pm.imgs)+len(pm.files) == 0 }

func (pm promptMedia) wirePrefix() string {
	return formatAppShotContextPrefix(pm.imgs) + formatAttachedFilesWirePrefix(pm.files)
}

// defaultText is the message of attachments sent without one.
func (pm promptMedia) defaultText(s *Shell) string {
	switch {
	case len(pm.imgs) > 0 && len(pm.files) > 0:
		return s.tr("请结合我附带的图片和本地文件帮我分析处理。", "Please analyze the attached images and local files.")
	case len(pm.imgs) > 0:
		return s.tr("请结合这张图片帮我分析处理。", "Please analyze the attached image.")
	}
	return s.tr("请查看我附带的本地文件。", "Please inspect the attached local file(s).")
}

// mediaAsFiles writes the images of media to sessID's own folder, for a prompt
// that has to wait as text.
func (s *Shell) mediaAsFiles(sessID string, media promptMedia) (promptMedia, error) {
	if len(media.imgs) == 0 {
		return media, nil
	}
	if s.mem == nil {
		return media, fmt.Errorf("no folder to keep the images in")
	}
	dir, err := s.mem.SessionDir(sessID)
	if err != nil {
		return media, err
	}
	dir = filepath.Join(dir, "attachments")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return media, err
	}
	out := promptMedia{files: slices.Clone(media.files)}
	for i, img := range media.imgs {
		raw, err := base64.StdEncoding.DecodeString(img.Data)
		if err != nil {
			return media, err
		}
		ext := ".png"
		switch img.MimeType {
		case "image/jpeg":
			ext = ".jpg"
		case "image/gif":
			ext = ".gif"
		case "image/webp":
			ext = ".webp"
		}
		path := filepath.Join(dir, fmt.Sprintf("image-%d%s", i+1, ext))
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			return media, err
		}
		out.files = append(out.files, path)
	}
	return out, nil
}

// cockpitComposerSession is the session whose composer a file dropped on the
// Project cockpit goes to, or "" when the cockpit is not in view.
func (s *Shell) cockpitComposerSession() string {
	pid := s.console.activeProjectID
	if s.console.view != cViewProjectDetail || pid == "" {
		return ""
	}
	st := cpUI(s)
	if (st.rightTab == "tasks" || st.rightTab == "threads") && st.openThreadID != "" && st.subFocusSig.Peek() {
		return st.openThreadID
	}
	if rec := s.EnsureProjectCoordinatorSession(pid); rec != nil {
		return rec.ID
	}
	return ""
}

func (s *Shell) sessionUploadButton(key string, size float32, sessID string) {
	iconBtn(key, s.tr("上传文件/图片", "Upload files or images"), lucide.Paperclip(), iconStyle{
		size: size, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 13,
	}).KeepFocus().OnClick(func() { s.pickComposerAttachmentsForSession(sessID) })
}

// sessionPendingStrip shows what waits in sessID's composer, each removable.
func (s *Shell) sessionPendingStrip(key, sessID string) {
	imgs, files := s.pendingAttachments(sessID)
	if len(imgs)+len(files) == 0 {
		return
	}
	item := func(id, name, tip, removeLabel string, thumb func(), remove func()) {
		ui.Row().Key(id).Style(
			style.Padding(3, 8), style.Radius(10), style.Gap(5), style.Align(style.Center), style.MaxWidth(280),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
		).Tooltip(tip).Children(func() {
			thumb()
			ui.Text(name).Style(style.FontSize(11), style.FontWeight(500), style.MinWidth(0), style.TextColor(theme.Ink), style.SingleLine(true))
			ui.Box().Key(id+"-rm").Style(
				style.Width(16), style.Height(16), style.Radius(8),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(removeLabel + name).Children(func() {
				ui.Icon(iconClose).Style(style.FontSize(10), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			}).OnClick(func() {
				remove()
				s.invalidate()
			})
		})
	}
	ui.Row().Key(key+"-pending").KeepFocus().Role(ui.RoleScroll).Label(s.tr("待发送附件", "Pending attachments")).Style(
		style.MaxHeight(96), style.Overflow(style.Scroll), style.NoShrink(true), style.Width(style.Fill),
		style.Gap(6), style.Wrap(true), style.Align(style.Center),
	).Children(func() {
		for i, img := range imgs {
			name := strings.TrimSpace(img.Label)
			if name == "" {
				name = fmt.Sprintf("Image #%d", i+1)
			}
			tip := name
			if img.FilePath != "" {
				tip = img.FilePath
			}
			item(fmt.Sprintf("%s-img-%d", key, i), name, tip, s.tr("移除图片 ", "Remove image "), func() { s.composerThumb(img) }, func() {
				imgs, files := s.pendingAttachments(sessID)
				if i < len(imgs) {
					s.setPendingAttachments(sessID, slices.Delete(slices.Clone(imgs), i, i+1), files)
				}
			})
		}
		for i, path := range files {
			icon := lucide.FileText()
			if info, err := os.Stat(path); err == nil && info.IsDir() {
				icon = lucide.Folder()
			}
			item(fmt.Sprintf("%s-file-%d", key, i), filepath.Base(path), path, s.tr("移除文件 ", "Remove file "), func() {
				ui.Icon(icon).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.NoShrink(true))
			}, func() {
				imgs, files := s.pendingAttachments(sessID)
				if i < len(files) {
					s.setPendingAttachments(sessID, imgs, slices.Delete(slices.Clone(files), i, i+1))
				}
			})
		}
	})
}

// projectMessageParts shows the attachments of a message in the cockpit,
// whose sessions are mostly not the open one that renderMessageParts is for.
func (s *Shell) projectMessageParts(m *message) {
	sig := m.partsSignal()
	ui.Dynamic(func() {
		_ = sig.Get()
		if len(m.parts) == 0 {
			return
		}
		ui.Row().Key(fmt.Sprintf("cp-parts-%d", m.id)).Style(style.Gap(6), style.Wrap(true), style.Align(style.Center)).Children(func() {
			for i, p := range m.parts {
				if !galleryImage(p) {
					p := p
					vis := s.classifyMessagePartVisual(p)
					ready := p.ArtifactID != "" || p.DeliveryID != "" || p.AssetID != ""
					pill := ui.Row().Key(i).Role(ui.RoleButton).Label(p.Name).Disabled(!ready).Style(
						style.Padding(5, 9), style.Radius(10), style.Gap(6), style.Align(style.Center), style.MaxWidth(280),
						style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(vis.border),
						style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Tooltip(strings.TrimSpace(p.Name + "\n" + p.Caption)).Children(func() {
						ui.Icon(vis.icon).Style(style.FontSize(13), style.TextColor(vis.fg), style.NoShrink(true))
						ui.Text(p.Name).Style(style.FontSize(11.5), style.FontWeight(500), style.MinWidth(0), style.TextColor(theme.Ink), style.SingleLine(true))
					})
					if ready {
						pill.OnClick(func() {
							s.openMessagePartFromChat(s.activeSessID(), p)
						})
					}
					continue
				}
				pending := ""
				if p.AssetID == "" && p.ArtifactID == "" {
					pending = m.pendingImage(p)
				}
				w, h := float32(168), float32(126)
				if p.Width > 0 && p.Height > 0 {
					h = max(48, min(168, w*float32(p.Height)/float32(p.Width)))
				}
				ui.Box().Key(i).Role(ui.RoleButton).Label(p.Name).Tooltip(p.Name).
					Style(style.Cursor(style.CursorPointer), style.NoShrink(true)).Children(func() {
					s.thumbView(s.thumbnail(p, artifact.ThumbMessage, pending), w, h)
				}).OnClick(func() {
					data := pending
					if data == "" && p.AssetID != "" && s.thumbs != nil {
						if raw, err := s.thumbs.svc.Blobs.Read(p.AssetID); err == nil {
							data = base64.StdEncoding.EncodeToString(raw)
						}
					}
					if data != "" {
						s.presentLightbox([]agent.MessagePart{{Name: p.Name, Kind: artifact.DeliveryImage, MIME: p.MIME}}, 0, data)
					}
				})
			}
		})
	})
}

// ==================== POPOVERS OF THE COCKPIT ====================

// cockpitPopScrim closes the popovers of a pane on a click beside them.
func (s *Shell) cockpitPopScrim(key string) {
	ui.Box().Key(key).Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.Transparent), style.ZIndex(39),
	).OnClick(func() {
		s.closeConsolePopovers()
		s.invalidate()
	})
}

// cockpitPopAbove places a popover right above a pane's composer.
func cockpitPopAbove(composer ui.Reader[ui.Size]) style.Attr {
	return style.Of(
		style.Position(style.Absolute), style.Left(18), style.Width(300), style.ZIndex(40),
		style.Bottom(func() float32 {
			if h := composer.Get().Height; h > 0 {
				return h + 2
			}
			return 100
		}),
	)
}

func (s *Shell) coordinatorModelChip(model, think string) {
	st := cpUI(s)
	bg, fg := theme.SurfaceLow, theme.Ink2
	if st.coordModelOpen {
		bg, fg = theme.SecContainer, theme.OnSecContainer
	}
	lbl := model + " · " + think
	ui.Row().Key("cp-model-chip").Style(
		style.Height(22), style.Padding(0, 9), style.Radius(999), style.Gap(4), style.Align(style.Center), style.MinWidth(0),
		style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
	).Role(ui.RoleButton).Label(lbl).Tooltip(s.tr("切换项目助手的模型与思考深度", "Switch model & thinking")).Children(func() {
		ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.MinWidth(0), style.SingleLine(true))
		ui.Icon(lucide.ChevronDown()).Style(style.FontSize(11), style.TextColor(fg), style.NoShrink(true))
	}).OnClick(func() {
		open := st.coordModelOpen
		s.closeConsolePopovers()
		st.coordModelOpen = !open
		s.invalidate()
	})
}

func (s *Shell) coordinatorModelPopover(projectID, model, think string) {
	option := func(key, label, text string, on bool, pick func()) {
		bg, fg := theme.SurfaceLow, theme.Ink2
		if on {
			bg, fg = theme.SecContainer, theme.OnSecContainer
		}
		ui.Row().Key(key).Style(
			style.Padding(5, 10), style.Radius(999), style.Gap(4), style.Align(style.Center),
			style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(label).Tooltip(label).Children(func() {
			ui.Text(text).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg), style.SingleLine(true))
		}).OnClick(pick)
	}
	head := func(text string) {
		ui.Text(text).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink3))
	}
	ui.Column().Key("cp-model-pop").Role(ui.RoleGroup).Label(s.tr("项目助手模型与思考深度", "Assistant model & thinking")).Style(
		style.Position(style.Absolute), style.Top(40), style.Left(18), style.Width(320), style.MaxHeight(380), style.ZIndex(40),
		style.Padding(12), style.Gap(8), style.Radius(16), style.Overflow(style.Scroll),
		style.Background(theme.SurfaceContainer), style.Shadow(theme.PopShadow),
	).OnClick(func() {}).Children(func() {
		for _, grp := range s.groupedCatalogModels(Models) {
			head(grp.title)
			ui.Row().Key("cp-mg-"+grp.title).Style(style.Gap(5), style.Wrap(true)).Children(func() {
				for _, m := range grp.models {
					_, text := catalogModelDisplayMeta(m)
					option("cp-m-"+m, m, text, m == model, func() {
						s.setCoordinatorModelThinking(projectID, m, think)
						cpUI(s).coordModelOpen = false
						s.invalidate()
					})
				}
			})
		}
		head(s.tr("思考深度", "Thinking"))
		ui.Row().Style(style.Gap(5), style.Wrap(true)).Children(func() {
			for _, lv := range wbSupportedThinkingLevels(model) {
				text := s.thinkingDepthLabel(lv)
				option("cp-t-"+lv, s.tr("思考：", "Think: ")+text, text, lv == think, func() {
					s.setCoordinatorModelThinking(projectID, model, lv)
					cpUI(s).coordModelOpen = false
					s.invalidate()
				})
			}
		})
	})
}

// setCoordinatorModelThinking switches the Coordinator of projectID, now and
// for the project's settings, which would otherwise switch it back.
func (s *Shell) setCoordinatorModelThinking(projectID, model, think string) {
	think = wbClampThinkingForModel(model, think)
	if _, err := s.UpdateClaudeProjectConfig(projectID, func(c *ClaudeProjectConfig) {
		c.CoordinatorModel, c.CoordinatorThinking = model, think
	}); err != nil {
		s.viewsSetNotice(err.Error())
		return
	}
	rec := s.EnsureProjectCoordinatorSession(projectID)
	if rec == nil {
		return
	}
	s.sessRT.mu.Lock()
	b := s.sessRT.backends[rec.ID]
	s.sessRT.mu.Unlock()
	if b == nil && isSyncedRec(rec) {
		b = s.backendForSession(rec.ID)
	}
	if b == nil {
		return // it starts with the model of its record
	}
	if s.panel == nil {
		_ = s.applyBackendModelIfChanged(b, model, think)
		return
	}
	go func() { _ = s.applyBackendModelIfChanged(b, model, think) }()
}

// cockpitInput is the text area a cockpit composer showed last.
type cockpitInput struct {
	ta   *ui.TextAreaElement
	sess string
	gen  int
}

// keepCockpitInput carries the focus and the selection of a cockpit composer
// over a rebuild, as Chat's composer does for its own. Call it before the new
// text area is made, and what it returns with the new one.
func (s *Shell) keepCockpitInput(in *cockpitInput, focus *ui.Signal[bool], sessID string) func(*ui.TextAreaElement) {
	start, end := -1, -1
	if in.ta != nil && in.sess == sessID {
		start, end = in.ta.TextSelection()
	}
	in.gen++
	gen := in.gen
	return func(ta *ui.TextAreaElement) {
		in.ta, in.sess = ta, sessID
		ta.OnFocus(func(on bool) {
			if on || in.gen == gen { // not the old one, on its way out
				focus.Set(on)
			}
		})
		if start >= 0 {
			ta.SetTextSelection(start, end)
		}
		if focus.Peek() && !s.anyCreationModalOpen() && s.console.reviewConfirmID == 0 && !s.explore.open &&
			s.console.renamingSessID == "" && s.console.deleteConfirmKey == "" {
			ta.AutoFocus(ui.FocusOptions{PreventScroll: true})
		}
	}
}
