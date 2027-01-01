package shell

import (
	"bytes"
	"container/list"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
	"agentlite/internal/modules/oabridge"
	"agentlite/internal/modules/strictoffice"
	"agentlite/internal/theme"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

func (s *Shell) SetArtifactService(svc *artifact.Service) {
	s.CloseArtifactJobs()
	s.artifactSvc = svc
	s.thumbs = nil
	if svc != nil {
		s.thumbs = newArtifactThumbCache(svc, 48<<20)
	}
}

func (s *Shell) CloseArtifactJobs() {
	if c := s.artifactUI; c != nil {
		for _, d := range c.docs {
			if d.host != nil {
				d.host.closeWeb()
			}
		}
		s.artifactUI = nil
	}
	if s.thumbs != nil {
		s.thumbs.close()
	}
}

type thumbKey struct {
	hash string
	size int
}
type thumbItem struct {
	key    thumbKey
	bitmap *ui.Bitmap
	cost   int
}
type artifactThumbCache struct {
	// Main-thread only. Reuse queued work across pane and gallery rebuilds.
	requests    map[thumbRequestKey]*thumbRequest
	failed      map[thumbRequestKey]bool // bounded negative cache; never retain draft data
	svc         *artifact.Service
	mu          sync.Mutex
	items       map[thumbKey]*list.Element
	lru         list.List
	used, limit int
	jobs        chan func()
	writes      chan func()
	wg          sync.WaitGroup
	closed      bool
}

func newArtifactThumbCache(svc *artifact.Service, limit int) *artifactThumbCache {
	c := &artifactThumbCache{svc: svc, limit: limit, items: make(map[thumbKey]*list.Element), jobs: make(chan func(), 256), writes: make(chan func(), 32)}
	// History thumbnails cannot starve or reorder durable user submissions.
	c.wg.Go(func() {
		for f := range c.writes {
			f()
		}
	})
	for range 2 {
		c.wg.Go(func() {
			for f := range c.jobs {
				f()
			}
		})
	}
	return c
}
func (c *artifactThumbCache) close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		close(c.jobs)
		close(c.writes)
	}
	c.mu.Unlock()
	c.wg.Wait()
}
func (c *artifactThumbCache) submit(fn func()) bool  { return c.enqueue(c.jobs, fn) }
func (c *artifactThumbCache) persist(fn func()) bool { return c.enqueue(c.writes, fn) }
func (c *artifactThumbCache) enqueue(q chan func(), fn func()) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	select {
	case q <- fn:
		return true
	default:
		return false
	}
}
func (c *artifactThumbCache) lookup(key thumbKey) *ui.Bitmap {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.items[key]; el != nil {
		c.lru.MoveToFront(el)
		return el.Value.(thumbItem).bitmap
	}
	return nil
}
func (c *artifactThumbCache) load(key thumbKey) (*ui.Bitmap, error) {
	if b := c.lookup(key); b != nil {
		return b, nil
	}
	raw, err := c.svc.EnsureThumbnail(key.hash, key.size)
	if err != nil {
		return nil, err
	}
	b, err := ui.DecodeBitmap(raw)
	if err != nil {
		return nil, err
	}
	return c.store(key, b), nil
}
func (c *artifactThumbCache) store(key thumbKey, b *ui.Bitmap) *ui.Bitmap {
	w, h := b.Size()
	cost := w * h * 4
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.items[key]; el != nil {
		return el.Value.(thumbItem).bitmap
	}
	c.items[key] = c.lru.PushFront(thumbItem{key, b, cost})
	c.used += cost
	for c.used > c.limit {
		el := c.lru.Back()
		item := c.lru.Remove(el).(thumbItem)
		delete(c.items, item.key)
		c.used -= item.cost
	}
	return b
}

type thumbRequestKey struct {
	sid, asset, artifactID, revision, pending string
	root, source, dest                        string
	size                                      int
}

type thumbResult struct {
	bitmap        *ui.Bitmap
	width, height int
	bytes         int64
	part          agent.MessagePart
	failed        bool
}

type thumbRequest struct {
	*ui.Signal[thumbResult]
	retry   func()
	users   int
	loading bool
}

func (s *Shell) requestThumbnail(key thumbRequestKey, initial thumbResult, load func() thumbResult) *thumbRequest {
	c := s.thumbs
	if c == nil {
		initial.failed = true
		return &thumbRequest{Signal: ui.NewSignal(initial)}
	}
	if c.requests == nil {
		c.requests = make(map[thumbRequestKey]*thumbRequest)
		c.failed = make(map[thumbRequestKey]bool)
	}
	req := c.requests[key]
	if req == nil {
		req = &thumbRequest{}
		c.requests[key] = req
		recordFail := func() {
			req.loading = false
			if key.pending == "" {
				if len(c.failed) >= 256 {
					clear(c.failed)
				}
				c.failed[key] = true
			}
		}
		fail := func() {
			recordFail()
			failed := initial
			failed.failed = true
			req.Set(failed)
		}
		startWorker := func() bool {
			req.loading = true
			delete(c.failed, key)
			return c.submit(func() {
				out := load()
				s.onMainNoInv(func() {
					req.loading = false
					if req.users == 0 {
						delete(c.requests, key)
						return
					}
					if out.bitmap == nil {
						fail()
						return
					}
					req.Set(out)
				})
			})
		}
		req.retry = func() {
			if req.loading {
				return
			}
			if req.Peek().failed {
				req.Set(initial)
			}
			if !startWorker() {
				fail()
			}
		}
		initState := initial
		if initial.bitmap == nil {
			if c.failed[key] {
				initState.failed = true
			} else if !startWorker() {
				recordFail()
				initState.failed = true
			}
		}
		req.Signal = ui.NewSignal(initState)
	}
	req.users++
	ui.OnCleanup(func() {
		req.users--
		if req.users == 0 && !req.loading {
			delete(c.requests, key)
		}
	})
	return req
}

func compactPendingThumbKey(partID, pending string) string {
	if pending == "" {
		return ""
	}
	if partID != "" {
		return partID
	}
	n := len(pending)
	head := pending[:min(32, n)]
	tail := pending[max(0, n-32):]
	return fmt.Sprintf("p:%d:%s:%s", n, head, tail)
}

func (s *Shell) thumbnail(p agent.MessagePart, size int, pending string) *thumbRequest {
	c := s.thumbs
	key := thumbRequestKey{sid: s.activeSessID(), asset: p.AssetID, artifactID: p.ArtifactID, revision: p.RevisionID, size: size, pending: compactPendingThumbKey(p.ID, pending)}
	initial := thumbResult{width: p.Width, height: p.Height, bytes: p.Size}
	if c != nil && p.AssetID != "" {
		initial.bitmap = c.lookup(thumbKey{p.AssetID, size})
	}
	return s.requestThumbnail(key, initial, func() thumbResult {
		out := initial
		k := thumbKey{p.AssetID, size}
		if pending != "" {
			raw, err := base64.StdEncoding.DecodeString(pending)
			if err != nil {
				return out
			}
			out.bytes = int64(len(raw))
			cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
			if err != nil || max(cfg.Width, cfg.Height) > 32768 || int64(cfg.Width)*int64(cfg.Height) > 32<<20 {
				return out
			}
			out.width, out.height = cfg.Width, cfg.Height
			k.hash = artifact.Hash(raw)
			// Pending drafts stay memory-only until the user sends.
			out.bitmap = c.lookup(k)
			if out.bitmap == nil {
				if bm, err := ui.DecodeBitmapScaled(raw, size); err == nil {
					out.bitmap = c.store(k, bm)
				}
			}
			return out
		}
		if k.hash == "" {
			if p.ArtifactID == "" {
				return out
			}
			ref, err := artifactPart(c.svc, key.sid, p.ArtifactID, p.RevisionID)
			if err != nil {
				return out
			}
			k.hash = ref.AssetID
		}
		out.bitmap, _ = c.load(k)
		return out
	})
}

func (s *Shell) thumbView(req *thumbRequest, w, h float32) {
	box := ui.Box().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Height(h), style.Radius(10),
		style.Background(theme.SurfaceHigh), style.Overflow(style.Clip), style.Justify(style.Center), style.Align(style.Center))
	if h == 0 {
		box.Style(style.Height(style.Fill))
	}
	if w == 0 {
		box.Style(style.Width(style.Fill))
	} else {
		box.Style(style.Width(w))
	}
	box.Children(func() {
		ui.DynamicOn(req.Get, func(out thumbResult) {
			switch {
			case out.bitmap != nil:
				ui.Image(out.bitmap).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(style.Fill))
			case out.failed:
				if h == 0 || h >= 72 {
					ui.Text(s.tr("图片加载失败", "Image failed")).Style(style.FontSize(11), style.TextColor(theme.Ink2))
				}
				if req.retry != nil {
					label := s.tr("重试", "Retry")
					ui.Box().Role(ui.RoleButton).Label(label).Style(style.Padding(4), style.Radius(6), style.Cursor(style.CursorPointer),
						style.Hover(style.Background(theme.SurfaceLow))).Children(func() {
						ui.Text(label).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Blue))
					}).OnClick(req.retry)
				} else {
					ui.Text("!").Style(style.TextColor(theme.TomatoD))
				}
			default:
				ui.Text("…").Style(style.TextColor(theme.Ink3))
			}
		})
	})
}

func (s *Shell) composerThumb(img agent.ImageAttachment) {
	sig := s.thumbnail(agent.MessagePart{}, artifact.ThumbComposer, img.Data)
	sid := s.activeSessID()
	ui.Box().Role(ui.RoleButton).Label(s.tr("预览图片 ", "Preview image ")+img.Label).Style(style.NoShrink(true), style.Cursor(style.CursorPointer)).Children(func() {
		s.thumbView(sig, 36, 36)
	}).OnClick(func() {
		if sid == s.activeSessID() && img.Data != "" {
			s.presentLightbox([]agent.MessagePart{{Name: img.Label, Kind: artifact.DeliveryImage, MIME: img.MimeType}}, 0, img.Data)
		}
	})
	ui.Text(func() string {
		m := sig.Get()
		if m.width == 0 {
			return ""
		}
		return fmt.Sprintf("%d×%d · %s", m.width, m.height, humanFileSizeCompact(m.bytes))
	}).Style(style.Font(mono), style.FontSize(10), style.TextColor(theme.Ink3))
}

// Resolve only pinned revisions visible to this session. A bare content
// digest is not authority to read arbitrary blobs (including unsent drafts).
func artifactPart(svc *artifact.Service, sid, id, rev string) (agent.MessagePart, error) {
	a, err := svc.Get(id)
	if err != nil || a.SessionID != "" && a.SessionID != sid {
		return agent.MessagePart{}, artifact.ErrNotFound
	}
	if rev == "" {
		rev = a.HeadRevisionID
	}
	versions, err := svc.Versions(id)
	if err != nil {
		return agent.MessagePart{}, err
	}
	for _, v := range versions {
		if v.ID == rev {
			w, h, _ := svc.Blobs.ImageSize(v.BlobHash)
			return agent.MessagePart{Kind: artifact.DeliveryArtifact, ArtifactID: id, RevisionID: rev, Name: a.Title, MIME: a.MIME, AssetID: v.BlobHash, Size: v.Size, Width: w, Height: h}, nil
		}
	}
	return agent.MessagePart{}, artifact.ErrNotFound
}

type markdownMedia struct {
	cache             *artifactThumbCache
	root, sid, source string
}

func (m markdownMedia) resolve(dest string) (agent.MessagePart, error) {
	svc := m.cache.svc
	if strings.HasPrefix(dest, "artifact://") {
		id, rev, _ := strings.Cut(strings.TrimPrefix(dest, "artifact://"), "/")
		p, err := artifactPart(svc, m.sid, id, rev)
		if err != nil && rev == "" && id != "" {
			list, _ := svc.ListDeliveries(m.sid)
			for _, d := range list {
				if d.AssetID == id || d.ID == id {
					return deliveryPart(d), nil
				}
			}
		}
		return p, err
	}
	path, err := url.PathUnescape(dest)
	if err != nil {
		return agent.MessagePart{}, err
	}
	var raw []byte
	// Keep the original path components for ReadWorkspaceFile's traversal
	// and symlink checks. filepath.Join would clean a forbidden ".." first.
	if m.source != "" && filepath.IsLocal(m.source) && filepath.IsLocal(path) {
		raw, err = svc.ReadWorkspaceFile(m.root, filepath.Dir(m.source)+string(filepath.Separator)+path)
	}
	if raw == nil && (err == nil || os.IsNotExist(err)) {
		raw, err = svc.ReadWorkspaceFile(m.root, path)
	}
	if err != nil {
		return agent.MessagePart{}, err
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return agent.MessagePart{}, err
	}
	hash, err := svc.Blobs.Put(raw)
	return agent.MessagePart{AssetID: hash, Kind: artifact.DeliveryImage, Name: filepath.Base(path), Width: cfg.Width, Height: cfg.Height, MIME: http.DetectContentType(raw), Size: int64(len(raw))}, err
}

// MyGo calls LoadImage on a goroutine and posts its own per-image signal.
func (m markdownMedia) load(dest string) (ui.ImageSource, error) {
	var bm *ui.Bitmap
	var err error
	done := make(chan struct{})
	if !m.cache.submit(func() {
		defer close(done)
		var p agent.MessagePart
		p, err = m.resolve(dest)
		if err == nil {
			bm, err = m.cache.load(thumbKey{p.AssetID, artifact.ThumbMessage})
		}
	}) {
		return nil, artifact.ErrTooLarge
	}
	<-done
	if err != nil {
		return nil, err
	}
	return bm, nil
}

func (s *Shell) markdownScope() markdownMedia {
	m := markdownMedia{cache: s.thumbs, sid: s.activeSessID()}
	if m.cache != nil {
		if d := s.console.markdownPreview; d != nil && d.session == m.sid && d.root != "" && d.relative != "" {
			m.root, m.source = d.root, d.relative
			return m
		}
		m.root = s.ActiveWorkDirForSession(m.sid)
		if m.root == "" && s.mem != nil {
			m.root = s.mem.Root()
		}
	}
	return m
}

func (s *Shell) markdownCacheKey() string {
	m := s.markdownScope()
	return fmt.Sprintf("%s:%t:%t:%q:%q:%q:%p", theme.Skin(), s.panel != nil, s.reduceMotion(), m.sid, m.root, m.source, m.cache)
}

func (s *Shell) configureMarkdownMedia(opts *markdown.Options) {
	m := s.markdownScope()
	if m.cache == nil {
		return
	}
	opts.LoadImage = m.load
	// MyGo otherwise renders images mixed with prose as alt text only, and
	// standalone images have no click action. Keep this block independent
	// of the surrounding stream, including while it is still being written.
	opts.Block = func(d *parser.Document, i int) bool {
		block := d.Block(i)
		if block.Kind != parser.Paragraph {
			return false
		}
		src := d.Source()
		if !strings.Contains(src[block.Start:block.End], "![") {
			return false
		}
		in := d.Inlines(i)
		type inlineImage struct {
			start, end  int
			dest, label string
		}
		var images []inlineImage
		pos := block.Start
		for k := 0; k < len(in); k = in[k].Next {
			node := in[k]
			if node.Kind != parser.Image || node.Pending || node.Dest == "" || node.Start < pos || node.End > block.End {
				continue
			}
			label := parser.PlainText(in[k+1 : node.Next])
			if label == "" {
				label = s.tr("图片", "Image")
			}
			images = append(images, inlineImage{node.Start, node.End, node.Dest, label})
			pos = node.End
		}
		if len(images) == 0 {
			return false
		}
		prose := func(body string) {
			if body = strings.TrimSpace(body); body != "" {
				markdown.View(body, &markdown.Options{
					Theme: opts.Theme, Extensions: opts.Extensions, OnLink: opts.OnLink,
					LinkMenu: opts.LinkMenu, ShareSelection: opts.ShareSelection,
				})
			}
		}
		pos = block.Start
		requests := make([]*thumbRequest, len(images))
		for i, img := range images {
			prose(src[pos:img.start])
			pos = img.end
			key := thumbRequestKey{sid: m.sid, root: m.root, source: m.source, dest: img.dest, size: artifact.ThumbMessage}
			req := s.requestThumbnail(key, thumbResult{}, func() thumbResult {
				p, err := m.resolve(img.dest)
				if err != nil {
					return thumbResult{}
				}
				bm, _ := m.cache.load(thumbKey{p.AssetID, artifact.ThumbMessage})
				return thumbResult{part: p, bitmap: bm, width: p.Width, height: p.Height, bytes: p.Size}
			})
			requests[i] = req
			ui.Box().Key(img.start).Role(ui.RoleButton).Label(img.label).Style(style.Cursor(style.CursorPointer), style.Width(300), style.MaxWidth(style.Percent(100))).Children(func() {
				s.thumbView(req, 300, 210)
			}).OnClick(func() {
				if s.activeSessID() != m.sid || req.Peek().bitmap == nil {
					return
				}
				var loaded []agent.MessagePart
				index := 0
				for k, other := range requests {
					if part := other.Peek().part; part.AssetID != "" {
						if k == i {
							index = len(loaded)
						}
						loaded = append(loaded, part)
					}
				}
				s.openLightbox(loaded, index)
			})
		}
		prose(src[pos:block.End])
		return true
	}
}

func deliveryPart(d artifact.DeliveryRecord) agent.MessagePart {
	p := agent.MessagePart{ID: d.ID, DeliveryID: d.ID, Kind: d.Kind, AssetID: d.AssetID, ArtifactID: d.ArtifactID, RevisionID: d.RevisionID, Name: d.Name, MIME: d.MIME, Width: d.Width, Height: d.Height, Size: d.Size, Caption: d.Caption}
	if d.Widget != nil {
		p.WidgetAlias = d.Widget.Alias
		p.WidgetDisplay = d.Widget.Display
	}
	return p
}
func (m *message) partsSignal() *ui.Signal[int] {
	if m.msgPartsSig == nil {
		m.msgPartsSig = ui.NewSignal(0)
	}
	return m.msgPartsSig
}
func (m *message) partsChanged() {
	if sig := m.msgPartsSig; sig != nil {
		sig.Set(sig.Peek() + 1)
	}
}
func (s *Shell) mediaTailSignal() *ui.Signal[int] {
	if s.mediaTail == nil {
		s.mediaTail = ui.NewSignal(0)
	}
	return s.mediaTail
}

// Only new, media-only rows delivered after mount need a new subtree.
func (s *Shell) renderMediaTail() { s.renderMediaTailSized(false) }

func (s *Shell) renderMediaTailSized(compact bool) {
	n := len(s.chat.msgs)
	sig := s.mediaTailSignal()
	ui.Dynamic(func() {
		_ = sig.Get()
		if n >= len(s.chat.msgs) {
			return
		}
		for _, m := range s.chat.msgs[n:] {
			if m.role == roleAgent && len(m.parts) > 0 {
				s.renderMessagePartsSized(m, compact)
			}
		}
	})
}

func (s *Shell) HandleDelivery(d artifact.DeliveryRecord) {
	if d.SessionID == "" || d.Hidden {
		return
	}
	s.onMainNoInv(func() {
		active := d.SessionID == s.activeSessID()
		target := &s.chat.msgs
		if !active {
			if s.sess.cache == nil {
				s.sess.cache = map[string]*cachedChatState{}
			}
			st := s.sess.cache[d.SessionID]
			if st == nil {
				st = &cachedChatState{}
				s.sess.cache[d.SessionID] = st
			}
			target = &st.msgs
		}
		if s.mergeDelivery(target, d, false) && active {
			if d.Widget != nil && strings.EqualFold(d.Widget.Display, "inline") {
				s.prewarmInlineWidgetWindowIfNeeded()
			}
			// The tail signal only covers appends. Insertion before an
			// already-mounted prompt needs the new row at its real position.
			if last := (*target)[len(*target)-1]; last.role != roleAgent || len(last.parts) == 0 || last.parts[0].DeliveryID != d.ID {
				s.invalidate()
				return
			}
			sig := s.mediaTailSignal()
			sig.Set(sig.Peek() + 1)
		}
	})
}

func (s *Shell) mergeDelivery(msgs *[]*message, d artifact.DeliveryRecord, history bool) bool {
	role := roleAgent
	if d.Role == "user" {
		role = roleUser
	}
	var target *message
	insert := -1
	// IDs always win, including when a tool-only turn has just a step row.
	for i, m := range *msgs {
		if m == nil {
			continue
		}
		for j, p := range m.parts {
			if d.ID != "" && (p.DeliveryID == d.ID || p.ID == d.ID) {
				nextPart := deliveryPart(d)
				if p.AssetID != nextPart.AssetID || p.Name != nextPart.Name || p.MIME != nextPart.MIME || p.RevisionID != nextPart.RevisionID || p.Size != nextPart.Size || p.WidgetAlias != nextPart.WidgetAlias || p.WidgetDisplay != nextPart.WidgetDisplay {
					m.parts[j] = nextPart
					m.partsChanged()
				}
				return false
			}
		}
		if d.EntryID != "" && d.EntryID == m.entryID {
			if m.role == role {
				target = m
			}
			if role == roleAgent && m.role == roleStep {
				insert = i + 1
			}
		}
	}
	if target == nil && history && d.EntryID != "" && insert < 0 && len(*msgs) > 0 {
		// An entry outside the loaded history must not land on a later turn.
		return false
	}
	if target == nil && !history && role == roleAgent && insert < 0 && msgs == &s.chat.msgs {
		target = s.lastAgentMsg()
	}
	if target == nil && insert < 0 && (!history || d.EntryID == "") {
		// A tool can precede the reply. Only user timestamps delimit turns.
		// The last assistant before the next user is the final answer.
		for i, m := range *msgs {
			if !history && role == roleAgent && m != nil && m.queuedFollowUp {
				insert = i
				break
			}
			if m == nil {
				continue
			}
			if m.role == roleUser {
				if history && !m.createdAt.IsZero() && m.createdAt.After(d.CreatedAt) {
					insert = i
					break
				}
				target = nil
			}
			if m.role == role {
				target = m
			}
		}
	}
	p := deliveryPart(d)
	if target == nil {
		if insert < 0 {
			insert = len(*msgs)
		}
		m := &message{id: s.nextMsgID(), role: role, parts: []agent.MessagePart{p}, done: true, createdAt: d.CreatedAt, entryID: d.EntryID}
		m.needsReceipt = !history && role == roleAgent && (d.EntryID == "" || d.ToolCallID == "")
		*msgs = slices.Insert(*msgs, insert, m)
		return true
	}
	if !history && role == roleAgent && (d.EntryID == "" || d.ToolCallID == "") {
		target.needsReceipt = true
	}
	isInlineWidget := p.WidgetDisplay == "inline"
	for i, old := range target.parts {
		if isInlineWidget || old.WidgetDisplay == "inline" {
			if p.DeliveryID != "" && old.DeliveryID == p.DeliveryID {
				target.parts[i] = p
				target.partsChanged()
				return false
			}
			continue
		}
		if p.ArtifactID != "" && old.ArtifactID == p.ArtifactID {
			target.parts[i] = p
			target.partsChanged()
			return false
		}
		if old.DeliveryID == "" && old.Kind == p.Kind && (old.AssetID != "" && old.AssetID == p.AssetID || old.AssetID == "" && (old.Name == "" || old.Name == p.Name) && (old.Width == 0 || old.Width == p.Width && old.Height == p.Height)) {
			target.parts[i] = p
			target.partsChanged()
			return false
		}
	}
	target.parts = append(target.parts, p)
	target.partsChanged()
	return false
}

// Pi's MCP transport does not forward a tool-call ID. Correlate the
// server-issued receipt with the persisted step and the final assistant leaf.
type receiptBinding struct{ entry, tool string }

func isDeliveryReceiptTool(name string) bool {
	switch name {
	case "send_media", "send_file", "send_widget", "artifact_studio", "artifact_builder", "module_action", "strict_office":
		return true
	default:
		return false
	}
}

func deliveryReceipts(entries []agent.SessionMessage) map[string]receiptBinding {
	out := map[string]receiptBinding{}
	for _, e := range entries {
		if e.Role != "assistant" || e.EntryID == "" {
			continue
		}
		for _, step := range e.Steps {
			name := normalizedToolName(step.Tool)
			if step.IsError || !isDeliveryReceiptTool(name) {
				continue
			}
			var receipt struct {
				ID string `json:"delivery_id"`
			}
			if json.Unmarshal([]byte(step.Result), &receipt) == nil && receipt.ID != "" {
				out[receipt.ID] = receiptBinding{e.EntryID, step.ToolID}
			}
		}
	}
	return out
}

func (s *Shell) bindAssistantReceipts(sid string, entries []agent.SessionMessage, msgs []*message) {
	if s.thumbs == nil {
		return
	}
	refs := deliveryReceipts(entries)
	for _, m := range msgs {
		if m == nil || !m.needsReceipt {
			continue
		}
		m.needsReceipt = false
		for _, p := range m.parts {
			if ref, ok := refs[p.DeliveryID]; ok {
				m.entryID = ref.entry
				svc := s.artifactSvc
				id := p.DeliveryID
				if !s.persistMedia(m, func() { _ = svc.BindAssistantDelivery(sid, id, ref.entry, ref.tool) }) {
					m.needsReceipt = true
				}
			}
		}
	}
}

func (s *Shell) persistReceipt(sid, id string, ref receiptBinding) {
	c := s.thumbs
	if c != nil {
		c.persist(func() { _ = c.svc.BindAssistantDelivery(sid, id, ref.entry, ref.tool) })
	}
}

func (s *Shell) restoreDeliveries(sid string, msgs *[]*message) {
	s.restoreDeliveryHistory(sid, msgs, nil)
}
func (s *Shell) restoreDeliveryHistory(sid string, msgs *[]*message, entries []agent.SessionMessage) {
	if s.artifactSvc == nil {
		return
	}
	refs := deliveryReceipts(entries)
	list, _ := s.artifactSvc.ListDeliveries(sid)
	standalone := len(*msgs) == 0
	for _, rec := range list {
		if standalone && rec.EntryID != "" && !slices.ContainsFunc(*msgs, func(m *message) bool { return m.entryID == rec.EntryID }) {
			role := roleAgent
			if rec.Role == "user" {
				role = roleUser
			}
			*msgs = append(*msgs, &message{id: s.nextMsgID(), role: role, done: true, createdAt: rec.CreatedAt, entryID: rec.EntryID})
		}
		if ref, ok := refs[rec.ID]; ok && rec.Role != "user" && (rec.EntryID == "" || rec.EntryID == ref.entry) {
			if rec.EntryID == "" || rec.ToolCallID == "" || rec.Role == "" {
				s.persistReceipt(sid, rec.ID, ref)
			}
			rec.EntryID = ref.entry
		}
		s.mergeDelivery(msgs, rec, true)
	}
	for _, m := range *msgs {
		if m != nil && m.role == roleUser {
			m.text = cleanAttachmentSuffix(m.text, m.parts)
		}
	}
}

func isImagePart(p agent.MessagePart) bool {
	return p.Kind == artifact.DeliveryImage || p.Kind == artifact.DeliveryArtifact && (p.Width > 0 && p.Height > 0 || strings.HasPrefix(p.MIME, "image/"))
}
func (s *Shell) renderMessageParts(m *message) { s.renderMessagePartsSized(m, false) }

func galleryImage(p agent.MessagePart) bool {
	return isImagePart(p) && p.MIME != "image/svg+xml" && !strings.EqualFold(filepath.Ext(p.Name), ".svg")
}

func (s *Shell) messageGallery(sid string, m *message, images []agent.MessagePart, compact bool) {
	maxW, maxH := float32(390), float32(300)
	if compact {
		maxW, maxH = 264, 192
	}
	grid := ui.Column().Style(style.Width(maxW), style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Gap(6))
	size := grid.Size()
	grid.Children(func() {
		row := func(start, count int) {
			ui.Row().Key(start).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6), style.Align(style.Start)).Children(func() {
				for i := start; i < start+count; i++ {
					p := images[i]
					pending := ""
					if p.AssetID == "" && p.ArtifactID == "" {
						pending = m.pendingImage(p)
					}
					tile := ui.Column().Key(i).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(4),
						style.Cursor(style.CursorPointer)).Role(ui.RoleButton).Label(p.Name).Tooltip(p.Name)
					tile.Children(func() {
						frame := ui.Box().Style(style.Width(style.Fill), style.Position(style.Relative),
							style.Height(func() float32 {
								w := size.Get().Width
								if w <= 0 {
									w = maxW
								}
								if len(images) == 1 {
									h := w * 0.75
									if p.Width > 0 && p.Height > 0 {
										h = w * float32(p.Height) / float32(p.Width)
									}
									return max(72, min(maxH, h))
								}
								if count == 1 {
									return w * 0.52
								}
								return max(80, (w-6)*0.39)
							}))
						frame.Children(func() {
							s.thumbView(s.thumbnail(p, artifact.ThumbMessage, pending), 0, 0)
							if i == 3 && len(images) > 4 {
								ui.Box().Style(style.Position(style.Absolute), style.Bottom(8), style.Right(8),
									style.Background(theme.Ink.Alpha(0.86)), style.Radius(999), style.Padding(4, 9)).PassThrough(true).Children(func() {
									ui.Text(fmt.Sprintf("+%d", len(images)-4)).Style(style.TextColor(theme.SurfaceLowest), style.FontWeight(600), style.FontSize(13))
								})
							}
						})
						if p.Caption != "" {
							ui.Text(p.Caption).Style(style.SingleLine(true), style.MinWidth(0), style.FontSize(11.5), style.TextColor(theme.Ink2)).Tooltip(p.Caption)
						}
					}).OnClick(func() {
						if s.activeSessID() != sid {
							return
						}
						if p.AssetID == "" && p.ArtifactID == "" && pending != "" {
							s.presentLightbox([]agent.MessagePart{p}, 0, pending)
							return
						}
						s.openLightbox(images, i)
					})
				}
			})
		}
		switch len(images) {
		case 1:
			row(0, 1)
		case 2:
			row(0, 2)
		case 3:
			row(0, 1)
			row(1, 2)
		default:
			row(0, 2)
			row(2, 2)
		}
	})
}

type partVisualMeta struct {
	icon      *ui.SVG
	fg        style.Color
	bg        style.Color
	border    style.Color
	typeLabel string
	hideBytes bool
	canReveal bool
}

func makePartPalette(lightHex, darkHex uint32, icon *ui.SVG, label string, hideBytes, canReveal bool) partVisualMeta {
	rgb := func(hex uint32) style.Color {
		return style.RGB(uint8(hex>>16), uint8((hex>>8)&0xFF), uint8(hex&0xFF))
	}
	fg := rgb(lightHex)
	bgAlpha := float32(0.12)
	borderAlpha := float32(0.22)
	if theme.IsDark() {
		fg = rgb(darkHex)
		bgAlpha = 0.18
		borderAlpha = 0.28
	}
	return partVisualMeta{
		icon:      icon,
		fg:        fg,
		bg:        fg.Alpha(bgAlpha),
		border:    fg.Alpha(borderAlpha),
		typeLabel: label,
		hideBytes: hideBytes,
		canReveal: canReveal,
	}
}

func (s *Shell) classifyMessagePartVisual(p agent.MessagePart) partVisualMeta {
	aid := strings.TrimSpace(p.ArtifactID)
	mime := strings.ToLower(strings.TrimSpace(p.MIME))
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(strings.TrimSpace(p.Name)), "."))

	// 1. Intelligent UI (Readex workspace)
	if strings.HasPrefix(aid, "readex:") || mime == "application/x-agentlite-readex" {
		return makePartPalette(0x2563EB, 0x60A5FA, lucide.BookOpen(), s.tr("精读空间 · Intelligent UI", "Intelligent UI"), true, false)
	}

	// 2. Artifacts Builder micro-app
	if mime == "application/x-agentlite-app" || mime == "application/vnd.agentlite.app+json" || mime == "application/vnd.agentlite.app-bundle+json" {
		return makePartPalette(0x7C3AED, 0xA78BFA, lucide.Blocks(), s.tr("微应用 · Artifacts Builder", "Micro-App · Artifacts Builder"), true, false)
	}

	// 3. Artifacts Studio projects (8 distinct studio editors)
	studioType := ""
	if strings.HasPrefix(aid, "studio:") {
		rest := strings.TrimPrefix(aid, "studio:")
		if typ, _, ok := strings.Cut(rest, ":"); ok {
			studioType = strings.ToLower(strings.TrimSpace(typ))
		}
	} else if strings.HasPrefix(mime, "application/x-agentlite-studio+") {
		studioType = strings.TrimPrefix(mime, "application/x-agentlite-studio+")
	}
	if studioType != "" {
		switch studioType {
		case "design":
			return makePartPalette(0xDB2777, 0xF472B6, lucide.Palette(), s.tr("设计画布 · Artifacts Studio", "Design · Artifacts Studio"), true, true)
		case "docs":
			return makePartPalette(0x1D4ED8, 0x60A5FA, lucide.FileText(), s.tr("协作文档 · Artifacts Studio", "Docs · Artifacts Studio"), true, true)
		case "sheets":
			return makePartPalette(0x15803D, 0x4ADE80, lucide.Table2(), s.tr("公式工作簿 · Artifacts Studio", "Sheets · Artifacts Studio"), true, true)
		case "slides":
			return makePartPalette(0xEA580C, 0xFB923C, lucide.Presentation(), s.tr("演示文稿 · Artifacts Studio", "Slides · Artifacts Studio"), true, true)
		case "canvas":
			return makePartPalette(0x0D9488, 0x2DD4BF, lucide.Workflow(), s.tr("自由画布 · Artifacts Studio", "Canvas · Artifacts Studio"), true, true)
		case "whiteboard":
			return makePartPalette(0xD97706, 0xFBBF24, lucide.PenTool(), s.tr("无限白板 · Artifacts Studio", "Whiteboard · Artifacts Studio"), true, true)
		case "design-system":
			return makePartPalette(0x9333EA, 0xC084FC, lucide.Layers(), s.tr("设计系统 · Artifacts Studio", "Design System · Artifacts Studio"), true, true)
		case "verify":
			return makePartPalette(0x0284C7, 0x38BDF8, lucide.Columns2(), s.tr("双栏验收 · Artifacts Studio", "Verify · Artifacts Studio"), true, true)
		default:
			return makePartPalette(0x4F46E5, 0x818CF8, lucide.Sparkles(), "Artifacts Studio", true, true)
		}
	}

	// 4. Strict Office live documents & standard Office / PDF / Web / Code / Docs deliverables
	officeKind := ""
	if strings.HasPrefix(aid, "office:") {
		rest := strings.TrimPrefix(aid, "office:")
		if k, _, ok := strings.Cut(rest, ":"); ok {
			officeKind = strings.ToLower(strings.TrimSpace(k))
		}
	}
	hasRevealTarget := strings.HasPrefix(aid, "office:") || p.AssetID != "" || (aid != "" && !artifact.IsExternalArtifactRef(aid))

	switch {
	case officeKind == "docs" || ext == "docx" || ext == "doc" || strings.Contains(mime, "wordprocessingml") || mime == "application/msword":
		return makePartPalette(0x2563EB, 0x60A5FA, lucide.FileText(), s.tr("Word 文档", "Word Document"), false, hasRevealTarget)
	case officeKind == "sheets" || ext == "xlsx" || ext == "xls" || ext == "csv" || ext == "tsv" || strings.Contains(mime, "spreadsheetml") || mime == "text/csv":
		return makePartPalette(0x16A34A, 0x4ADE80, lucide.Sheet(), s.tr("电子表格", "Spreadsheet"), false, hasRevealTarget)
	case officeKind == "slides" || ext == "pptx" || ext == "ppt" || strings.Contains(mime, "presentationml"):
		return makePartPalette(0xEA580C, 0xFB923C, lucide.Presentation(), s.tr("PPT 演示文稿", "Presentation"), false, hasRevealTarget)
	case officeKind == "pdf" || ext == "pdf" || mime == "application/pdf":
		return makePartPalette(0xDC2626, 0xF87171, lucide.FileBadge(), s.tr("PDF 文档", "PDF Document"), false, hasRevealTarget)
	case ext == "html" || ext == "htm" || strings.HasPrefix(mime, "text/html"):
		return makePartPalette(0x0D9488, 0x2DD4BF, lucide.LayoutTemplate(), s.tr("HTML 交互组件", "HTML Component"), false, hasRevealTarget)
	case ext == "svg" || ext == "mmd" || ext == "mermaid" || mime == "image/svg+xml" || strings.Contains(mime, "mermaid"):
		return makePartPalette(0x0284C7, 0x38BDF8, lucide.GitBranch(), s.tr("矢量图表", "Diagram"), false, hasRevealTarget)
	case ext == "md" || ext == "mdx" || strings.Contains(mime, "markdown"):
		return makePartPalette(0x4F46E5, 0x818CF8, lucide.FileText(), s.tr("Markdown 文档", "Markdown"), false, hasRevealTarget)
	case slices.Contains([]string{"go", "ts", "tsx", "js", "jsx", "py", "rs", "java", "c", "cpp", "h", "cs", "swift", "kt", "rb", "php", "sh", "zsh", "sql", "json", "yaml", "yml", "toml", "xml", "css", "scss"}, ext) ||
		strings.Contains(mime, "json") || strings.Contains(mime, "javascript") || strings.HasPrefix(mime, "text/x-"):
		lbl := s.tr("代码文件", "Code File")
		if ext != "" {
			lbl += " · " + strings.ToUpper(ext)
		}
		return makePartPalette(0x6366F1, 0xA5B4FC, lucide.FileCode(), lbl, false, hasRevealTarget)
	case slices.Contains([]string{"zip", "tar", "gz", "tgz", "bz2", "xz", "7z", "rar", "dmg"}, ext):
		return makePartPalette(0xB45309, 0xFBBF24, lucide.FileArchive(), s.tr("归档压缩包", "Archive"), false, hasRevealTarget)
	default:
		lbl := s.tr("文件", "File")
		if ext != "" && len(ext) <= 8 {
			lbl = strings.ToUpper(ext) + " " + lbl
		}
		return makePartPalette(0x475569, 0x94A3B8, lucide.File(), lbl, false, hasRevealTarget)
	}
}

func parseColonPrefixedArtifactRef(raw, prefix string) (kind, target string, ok bool) {
	if !strings.HasPrefix(raw, prefix) {
		return "", "", false
	}
	rest := strings.TrimPrefix(raw, prefix)
	k, t, found := strings.Cut(rest, ":")
	if !found || strings.TrimSpace(t) == "" {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(t), true
}

func (s *Shell) openMessagePartFromChat(sid string, p agent.MessagePart) {
	aid := strings.TrimSpace(p.ArtifactID)
	if strings.HasPrefix(aid, "readex:") {
		wsID := strings.TrimSpace(strings.TrimPrefix(aid, "readex:"))
		if wsID == "" {
			return
		}
		s.ShowConsole("artifact")
		if s.console.view != cViewModulePage || s.console.activeModuleID != readexModuleID {
			s.pushConsoleNavFrame(s.currentConsoleNavFrame())
		}
		st := s.readexState()
		st.activeWorkspaceID = wsID
		st.boardDetailOpen = true
		st.boardGalleryForced = false
		st.bumpWorkspaceRev()
		iaExt(s).navRestoring = true
		s.openModuleBoardPage(readexModuleID, readexPageID)
		iaExt(s).navRestoring = false
		return
	}
	if studioType, studioRoot, ok := parseColonPrefixedArtifactRef(aid, "studio:"); ok {
		srv := s.ArtifactStudioServer()
		if srv == nil {
			return
		}
		res, err := srv.Open(oabridge.OpenRequest{
			Root:      studioRoot,
			Type:      studioType,
			Title:     p.Name,
			SessionID: sid,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.OnStudioArtifactOpened(sid, res)
		s.ShowConsole("artifact")
		s.consoleSwitchView(cViewChat)
		s.console.wbRightOpen = true
		s.console.wbRightTab = "preview"
		s.console.sideTaskPaneOpen = false
		s.console.rightDrawerOpen = false
		s.invalidateRight()
		s.invalidate()
		return
	}
	if officeKind, officePath, ok := parseColonPrefixedArtifactRef(aid, "office:"); ok {
		srv := s.StrictOfficeServer()
		if srv == nil {
			return
		}
		res, err := srv.OpenFile(strictoffice.OpenFileRequest{
			Path:      officePath,
			Kind:      strictoffice.Kind(officeKind),
			Title:     p.Name,
			SessionID: sid,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.OnStrictOfficeOpened(sid, res)
		s.ShowConsole("artifact")
		s.consoleSwitchView(cViewChat)
		s.console.wbRightOpen = true
		s.console.wbRightTab = "preview"
		s.console.sideTaskPaneOpen = false
		s.console.rightDrawerOpen = false
		s.invalidateRight()
		s.invalidate()
		return
	}

	in := OpenArtifactIntent{SessionID: sid, Origin: "chat"}
	if p.ArtifactID != "" {
		in.ArtifactID, in.RevisionID = p.ArtifactID, p.RevisionID
	} else {
		in.DeliveryID, in.AssetID = p.DeliveryID, p.AssetID
	}
	_ = s.artifacts().Open(in)
}

func (s *Shell) renderMessagePartsSized(m *message, compact bool) {
	surf := s.defaultWidgetSurfaceForActiveChat()
	if compact {
		surf = widgetSurfaceSummary
	}
	s.renderMessagePartsForSessionSized(s.activeSessID(), m, compact, surf)
}

func (s *Shell) renderMessagePartsForSessionSized(sid string, m *message, compact bool, surface widgetSurfaceMode) {
	fileWidth := float32(360)
	if compact {
		fileWidth = 268
	}
	sig := m.partsSignal()
	ui.Dynamic(func() {
		_ = sig.Get()
		var plan turnWidgetPlan
		if m != nil && m.role == roleAgent {
			plan = resolveTurnInlineWidgets(s.messagesForSession(sid), m)
		}
		for i := 0; i < len(m.parts); {
			p := m.parts[i]
			if m != nil && m.role == roleAgent && isInlineWidgetPart(p) {
				// Inline widget deliveries render either at their claimed al-widget
				// fence or once at the turn tail after TurnDone (never as a duplicate
				// attachment capsule alongside the chart).
				i++
				continue
			}
			if galleryImage(p) {
				start := i
				for i < len(m.parts) && galleryImage(m.parts[i]) {
					i++
				}
				s.messageGallery(sid, m, m.parts[start:i], compact)
				continue
			}
			i++
			vis := s.classifyMessagePartVisual(p)
			ready := p.ArtifactID != "" || p.DeliveryID != "" || p.AssetID != ""
			var metaParts []string
			if vis.typeLabel != "" {
				metaParts = append(metaParts, vis.typeLabel)
			}
			if !vis.hideBytes && p.Size > 0 {
				metaParts = append(metaParts, humanFileSizeCompact(p.Size))
			}
			if capTxt := strings.TrimSpace(p.Caption); capTxt != "" {
				metaParts = append(metaParts, capTxt)
			}
			detail := strings.Join(metaParts, " · ")
			if !ready {
				detail = strings.TrimSpace(p.Caption)
				if detail == "" {
					detail = s.tr("正在归档…", "Archiving…")
				}
			}

			ui.Row().Style(
				style.Gap(4), style.MaxWidth(fileWidth), style.Align(style.Center),
				style.Background(theme.SurfaceLow), style.Radius(14),
				style.BorderWidth(1), style.BorderColor(vis.border),
			).Children(func() {
				ui.Row().Role(ui.RoleButton).Label(p.Name).Disabled(!ready).Style(
					style.Gap(11), style.MinWidth(0), style.Grow(1), style.Align(style.Center),
					style.Padding(9, 12), style.Radius(13), style.Cursor(style.CursorPointer),
					style.Hover(style.Background(theme.SurfaceHigh)),
				).Children(func() {
					ui.Box().Style(
						style.Width(36), style.Height(36), style.Radius(10),
						style.Background(vis.bg), style.Align(style.Center), style.Justify(style.Center),
						style.NoShrink(true),
					).Children(func() {
						ui.Icon(vis.icon).Style(style.FontSize(17), style.TextColor(vis.fg))
					})
					ui.Column().Style(style.Gap(2), style.MinWidth(0), style.Grow(1)).Children(func() {
						ui.Text(p.Name).Style(style.FontSize(13), style.FontWeight(600), style.SingleLine(true), style.TextColor(theme.Ink))
						if detail != "" {
							ui.Text(detail).Style(style.FontSize(11.5), style.SingleLine(true), style.TextColor(theme.Ink3))
						}
					})
					if ready && !vis.canReveal {
						ui.Icon(lucide.ArrowUpRight()).Style(style.FontSize(14), style.TextColor(theme.Ink3), style.NoShrink(true))
					}
				}).OnClick(func() {
					s.openMessagePartFromChat(sid, p)
				})
				if ready && vis.canReveal {
					iconBtn("reveal-"+p.ID, s.tr("在 "+s.fileManagerName()+" 中显示", "Show in "+s.fileManagerName()), lucide.FolderOpen(), iconStyle{size: 28, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 14}).Style(style.NoShrink(true), style.Margin(0, 5, 0, 0)).OnClick(func() {
						if sid == s.activeSessID() {
							s.revealPart(p)
						}
					})
				}
			})
		}
		// Render unreferenced inline widgets once at the settled turn tail (§3.2.4).
		if m != nil && m.role == roleAgent && plan.TurnDone && m.id == plan.TailAnchorMsgID && len(plan.TailFallbackParts) > 0 {
			for _, wp := range plan.TailFallbackParts {
				s.renderInlineWidgetPlacement(sid, wp, surface, false)
			}
		}
	})
}

func (s *Shell) OpenArtifact(sid, id, rev, mode string) {
	s.onMainNoInv(func() {
		if sid == s.activeSessID() && s.artifactSvc != nil {
			_ = s.artifacts().Open(OpenArtifactIntent{SessionID: sid, ArtifactID: id, RevisionID: rev, Mode: mode, Origin: "chat"})
		}
	})
}

func (s *Shell) showArtifactImage(d *artifactDocState, mode string) {
	r := d.current().rev
	p := agent.MessagePart{Kind: artifact.DeliveryArtifact, ArtifactID: d.meta.ID, RevisionID: r.ID, AssetID: r.BlobHash, Name: d.meta.Title, MIME: d.meta.MIME, Size: r.Size}
	p.Width, p.Height, _ = s.artifactSvc.Blobs.ImageSize(r.BlobHash)
	s.openLightbox([]agent.MessagePart{p}, 0)
	if mode == "edit" || mode == "annotate" {
		s.lightbox.Peek().editing.Set(true)
	}
}

// Reveal a private named copy. Never hand the original content-addressed
// file to an editor, or execute an untrusted attachment.
func (s *Shell) revealPart(p agent.MessagePart) {
	if _, studioRoot, ok := parseColonPrefixedArtifactRef(p.ArtifactID, "studio:"); ok {
		if s.panel != nil {
			if _, err := os.Stat(studioRoot); err == nil {
				mygo.Shell.ShowItemInFolder(studioRoot)
				return
			}
			s.consoleToast(s.tr("无法定位文件", "Cannot reveal file"))
		}
		return
	}
	if _, officePath, ok := parseColonPrefixedArtifactRef(p.ArtifactID, "office:"); ok {
		if s.panel != nil {
			if _, err := os.Stat(officePath); err == nil {
				mygo.Shell.ShowItemInFolder(officePath)
				return
			}
			s.consoleToast(s.tr("无法定位文件", "Cannot reveal file"))
		}
		return
	}
	c, sid := s.thumbs, s.activeSessID()
	if c == nil || s.panel == nil {
		return
	}
	c.submit(func() {
		var err error
		if p.ArtifactID != "" {
			p, err = artifactPart(c.svc, sid, p.ArtifactID, p.RevisionID)
		} else {
			var d artifact.DeliveryRecord
			d, err = c.svc.VisibleDelivery(sid, p.DeliveryID, p.AssetID)
			p = deliveryPart(d)
		}
		var data []byte
		if err == nil {
			data, err = c.svc.Blobs.Read(p.AssetID)
		}
		var path string
		if err == nil {
			var dir string
			dir, err = os.MkdirTemp("", "agent-lite-export-*")
			if err == nil {
				name := filepath.Base(p.Name)
				if !filepath.IsLocal(name) || name == "." || strings.ContainsAny(name, ":\\") {
					name = "attachment"
				}
				path = filepath.Join(dir, name)
				err = os.WriteFile(path, data, 0600)
			}
		}
		s.onMainNoInv(func() {
			if s.activeSessID() != sid {
				return
			}
			if err != nil {
				s.consoleToast(s.tr("无法定位文件", "Cannot reveal file"))
				return
			}
			mygo.Shell.ShowItemInFolder(path)
		})
	})
}
