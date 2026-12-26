package pigo

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pi-go/pkg/ai"
	"pi-go/pkg/extensions"
	"pi-go/pkg/session"

	"agentlite/internal/agent"
)

const (
	offloadedImagesFilename = "offloaded_images.json"
	offloadedImageNotice    = "[Image offloaded from model context by user — original image remains visible in chat]"

	minImageEstTokens = 256
	maxImageEstTokens = 1600
	bytesPerImageTok  = 750
	maxThumbDim       = 64
	maxThumbCacheSize = 256

	// compactionOpenItemMaxRunes bounds one open work item in anchors/footers.
	compactionOpenItemMaxRunes = 140

	// compactionFooterHeader opens the gap-backstop footer appended to
	// compaction summaries; compactionArchiveLinePrefix is its archive line.
	compactionFooterHeader      = "[Key Context Preserved]"
	compactionArchiveLinePrefix = "- Lossless archive: "
)

// compactionFooterLinePrefixes are the item lines buildCompactionGapFooter
// writes under compactionFooterHeader. Only these are stripped on re-patch so
// genuine summary bullets after a stale footer survive.
var compactionFooterLinePrefixes = []string{
	"- Files: ",
	"- Projects: ",
	"- URLs: ",
	"- Context markers: ",
	"- Open work items: ",
	compactionArchiveLinePrefix,
}

// truncateRunes returns s cut to at most maxRunes runes, with "…" appended
// when it was cut. It never splits a multi-byte UTF-8 sequence.
func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for i := range s {
		if n == maxRunes {
			return s[:i] + "…"
		}
		n++
	}
	return s
}

var (
	compactionURLRe  = regexp.MustCompile(`https?://[^\s)\]>,"'` + "`" + `]+`)
	compactionPathRe = regexp.MustCompile(`(?:^|[\s"'` + "`" + `(\[{=])((?:/|\./|\.\./|[A-Za-z]:\\)?(?:[A-Za-z0-9._-]+[/\\])+[A-Za-z0-9._-]+\.[A-Za-z0-9]{1,8}|[A-Za-z0-9._-]+\.(?:go|ts|tsx|js|jsx|py|rs|md|json|yaml|yml|toml|sql|html|css|sh))\b`)
	compactionSlugRe = regexp.MustCompile(`(?i)(?:\[project:([a-z0-9._/-]+)\]|\b(?:project|repo|slug|workspace)\s*[:=]\s*["']?([a-z0-9][a-z0-9._/-]{1,63})["']?)`)
	compactionL1Re   = regexp.MustCompile(`(?:AGENTS\.md|CLAUDE\.md|SKILL\.md|\[L1[^\]]*\]|\bL1/[A-Za-z0-9._/-]+|\bL1:[A-Za-z0-9._/-]+)`)
	compactionTodoRe = regexp.MustCompile(`(?m)^\s*(?:[-*]\s+\[\s\]\s+.+|(?:TODO|FIXME|OPEN|NEXT)\s*:\s*.+)$`)
)

type persistedOffloadedImages struct {
	OffloadedIDs []string `json:"offloaded_ids"`
	UpdatedAt    int64    `json:"updated_at"`
}

type compactionAnchors struct {
	FilePaths []string
	Projects  []string
	URLs      []string
	Markers   []string
	OpenItems []string
}

type tokenEconState struct {
	savedTokens    atomic.Int64
	compressedCmds atomic.Int64

	mu              sync.RWMutex
	offloadedPath   string
	offloaded       map[string]bool
	thumbCache      map[string][]byte
	thumbOrder      []string
	lastArchivePath string
	lastGapVerified bool
	pendingAnchors  compactionAnchors

	// lastPatchedEntryID is the compaction entry whose summary was last
	// patched; a repeated OnSessionCompact for it must not re-strip the footer
	// after pendingAnchors were consumed.
	lastPatchedEntryID string
}

func newTokenEconState(cfg Config) *tokenEconState {
	st := &tokenEconState{
		offloaded:  make(map[string]bool),
		thumbCache: make(map[string][]byte),
	}
	if cfg.SessionDir != "" && !cfg.NoSession {
		st.offloadedPath = filepath.Join(cfg.SessionDir, offloadedImagesFilename)
		st.loadPersistedLocked()
	}
	return st
}

func (st *tokenEconState) loadPersistedLocked() {
	if st.offloadedPath == "" {
		return
	}
	raw, err := os.ReadFile(st.offloadedPath)
	if err != nil || len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var doc persistedOffloadedImages
	if err := json.Unmarshal(raw, &doc); err == nil && doc.OffloadedIDs != nil {
		for _, id := range doc.OffloadedIDs {
			id = strings.TrimSpace(id)
			if id != "" {
				st.offloaded[id] = true
			}
		}
		return
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		for _, id := range list {
			id = strings.TrimSpace(id)
			if id != "" {
				st.offloaded[id] = true
			}
		}
	}
}

func (st *tokenEconState) persistLocked() error {
	if st.offloadedPath == "" {
		return nil
	}
	ids := make([]string, 0, len(st.offloaded))
	for id, v := range st.offloaded {
		if v && id != "" {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	doc := persistedOffloadedImages{
		OffloadedIDs: ids,
		UpdatedAt:    time.Now().UnixMilli(),
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(st.offloadedPath, append(raw, '\n'), 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return os.WriteFile(path, data, perm)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return os.WriteFile(path, data, perm)
	}
	return nil
}

func estimateImageDecodedBytes(b64Data string) int {
	trimmed := strings.TrimSpace(b64Data)
	if trimmed == "" {
		return 0
	}
	noPad := strings.TrimRight(trimmed, "=")
	n := base64.RawStdEncoding.DecodedLen(len(noPad))
	if n <= 0 {
		return len(trimmed)
	}
	return n
}

func estimateImageTokens(byteSize int) int {
	if byteSize <= 0 {
		return minImageEstTokens
	}
	est := byteSize / bytesPerImageTok
	if est < minImageEstTokens {
		return minImageEstTokens
	}
	if est > maxImageEstTokens {
		return maxImageEstTokens
	}
	return est
}

func generateThumbPNG(b64Data string, maxDim int) []byte {
	trimmed := strings.TrimSpace(b64Data)
	if trimmed == "" || maxDim <= 0 {
		return nil
	}
	dec := base64.NewDecoder(base64.StdEncoding, strings.NewReader(trimmed))
	src, _, err := image.Decode(dec)
	if err != nil {
		// Retry RawStdEncoding when padding is omitted.
		rawDec := base64.NewDecoder(base64.RawStdEncoding, strings.NewReader(strings.TrimRight(trimmed, "=")))
		src, _, err = image.Decode(rawDec)
		if err != nil {
			return nil
		}
	}
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	if sw <= 0 || sh <= 0 {
		return nil
	}
	dw, dh := sw, sh
	if dw > maxDim || dh > maxDim {
		if dw >= dh {
			dh = max(1, (dh*maxDim+dw/2)/dw)
			dw = maxDim
		} else {
			dw = max(1, (dw*maxDim+dh/2)/dh)
			dh = maxDim
		}
	}
	dst := image.NewNRGBA(image.Rect(0, 0, dw, dh))
	for y := 0; y < dh; y++ {
		sy := b.Min.Y + (y*sh)/dh
		for x := 0; x < dw; x++ {
			sx := b.Min.X + (x*sw)/dw
			r, g, bl, a := src.At(sx, sy).RGBA()
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(r >> 8),
				G: uint8(g >> 8),
				B: uint8(bl >> 8),
				A: uint8(a >> 8),
			})
		}
	}
	var buf bytes.Buffer
	enc := png.Encoder{CompressionLevel: png.BestSpeed}
	if err := enc.Encode(&buf, dst); err != nil {
		return nil
	}
	return buf.Bytes()
}

func (st *tokenEconState) getOrBuildThumb(id, b64Data string) []byte {
	st.mu.RLock()
	if cached, ok := st.thumbCache[id]; ok {
		out := slices.Clone(cached)
		st.mu.RUnlock()
		return out
	}
	st.mu.RUnlock()

	built := generateThumbPNG(b64Data, maxThumbDim)

	st.mu.Lock()
	if _, exists := st.thumbCache[id]; !exists {
		if len(st.thumbOrder) >= maxThumbCacheSize {
			oldest := st.thumbOrder[0]
			st.thumbOrder = st.thumbOrder[1:]
			delete(st.thumbCache, oldest)
		}
		st.thumbCache[id] = built
		st.thumbOrder = append(st.thumbOrder, id)
	} else {
		built = st.thumbCache[id]
	}
	out := slices.Clone(built)
	st.mu.Unlock()
	return out
}

func imageDataFingerprint(mime, data string) string {
	h := sha256.New()
	_, _ = h.Write([]byte(mime))
	_, _ = h.Write([]byte{0})
	// Fast O(1) fingerprint for huge base64 images: length + head 256B + tail 256B.
	n := len(data)
	var lenBuf [16]byte
	_, _ = h.Write(fmt.Appendf(lenBuf[:0], "%d:", n))
	if n <= 512 {
		_, _ = h.Write([]byte(data))
	} else {
		_, _ = h.Write([]byte(data[:256]))
		_, _ = h.Write([]byte(data[n-256:]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (b *Backend) scanContextImages(withThumbs bool) []agent.ContextImageItem {
	if b == nil || b.tokenEcon == nil {
		return nil
	}
	rt := b.inner.Runtime()
	if rt == nil || rt.SessionManager() == nil {
		return nil
	}
	proj := rt.SessionManager().BuildProjection()

	b.tokenEcon.mu.RLock()
	offSnap := make(map[string]bool, len(b.tokenEcon.offloaded))
	for k, v := range b.tokenEcon.offloaded {
		if v {
			offSnap[k] = true
		}
	}
	b.tokenEcon.mu.RUnlock()

	var items []agent.ContextImageItem
	turn := 0
	for _, pe := range proj.Entries {
		entryID := pe.SourceEntry.ID
		imgIdx := 0
		for _, m := range pe.Messages {
			if m.Role == ai.RoleUser {
				turn++
			}
			if !m.ContentIsBlocks {
				continue
			}
			for _, blk := range m.Content {
				if blk.Type != ai.ContentImage {
					continue
				}
				id := fmt.Sprintf("%s:%d", entryID, imgIdx)
				curIdx := imgIdx
				imgIdx++

				mime := strings.TrimSpace(blk.MimeType)
				if mime == "" {
					mime = "image/png"
				}
				byteSize := estimateImageDecodedBytes(blk.Data)
				estTok := estimateImageTokens(byteSize)
				var thumb []byte
				if withThumbs {
					thumb = b.tokenEcon.getOrBuildThumb(id, blk.Data)
				}
				items = append(items, agent.ContextImageItem{
					ID:         id,
					EntryID:    entryID,
					ImageIndex: curIdx,
					Turn:       max(1, turn),
					Role:       string(m.Role),
					MimeType:   mime,
					ByteSize:   byteSize,
					EstTokens:  estTok,
					Offloaded:  offSnap[id],
					ThumbPNG:   thumb,
				})
			}
		}
	}
	return items
}

// ContextImages implements agent.TokenEconProvider, returning all images in the
// active session branch with estimated token weights, thumbnails, and offload state.
func (b *Backend) ContextImages() []agent.ContextImageItem {
	return b.scanContextImages(true)
}

// TokenEconStats implements agent.TokenEconProvider.
func (b *Backend) TokenEconStats() agent.TokenEconSnapshot {
	if b == nil || b.tokenEcon == nil {
		return agent.TokenEconSnapshot{}
	}
	items := b.scanContextImages(false)
	active, offloaded, offTok := 0, 0, 0
	for _, it := range items {
		if it.Offloaded {
			offloaded++
			offTok += it.EstTokens
		} else {
			active++
		}
	}
	b.tokenEcon.mu.RLock()
	archPath := b.tokenEcon.lastArchivePath
	gapOK := b.tokenEcon.lastGapVerified
	b.tokenEcon.mu.RUnlock()

	return agent.TokenEconSnapshot{
		SavedTokens:        b.tokenEcon.savedTokens.Load(),
		CompressedCommands: b.tokenEcon.compressedCmds.Load(),
		TotalImages:        len(items),
		ActiveImages:       active,
		OffloadedImages:    offloaded,
		OffloadedTokens:    offTok,
		LastArchivePath:    archPath,
		LastGapVerified:    gapOK,
	}
}

// SetContextImageOffloaded implements agent.TokenEconProvider.
func (b *Backend) SetContextImageOffloaded(id string, offloaded bool) error {
	if b == nil || b.tokenEcon == nil {
		return fmt.Errorf("backend not initialized")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("image id is required")
	}

	b.tokenEcon.mu.Lock()
	was := b.tokenEcon.offloaded[id]
	if offloaded {
		b.tokenEcon.offloaded[id] = true
	} else {
		delete(b.tokenEcon.offloaded, id)
	}
	var err error
	if was != offloaded {
		err = b.tokenEcon.persistLocked()
	}
	b.tokenEcon.mu.Unlock()

	if was != offloaded {
		b.invalidateStats()
	}
	return err
}

// KeepLatestContextImages implements agent.TokenEconProvider.
// Passing keepN < 0 restores all offloaded images back into active model context.
func (b *Backend) KeepLatestContextImages(keepN int) (int, error) {
	if b == nil || b.tokenEcon == nil {
		return 0, fmt.Errorf("backend not initialized")
	}
	items := b.scanContextImages(false)

	b.tokenEcon.mu.Lock()
	changed := 0
	dirty := false
	if keepN < 0 {
		for _, it := range items {
			if b.tokenEcon.offloaded[it.ID] {
				delete(b.tokenEcon.offloaded, it.ID)
				changed++
				dirty = true
			}
		}
		if len(b.tokenEcon.offloaded) > 0 {
			clear(b.tokenEcon.offloaded)
			dirty = true
		}
	} else {
		cutoff := max(0, len(items)-keepN)
		for i, it := range items {
			wantOffload := i < cutoff
			curOffload := b.tokenEcon.offloaded[it.ID]
			if wantOffload != curOffload {
				if wantOffload {
					b.tokenEcon.offloaded[it.ID] = true
				} else {
					delete(b.tokenEcon.offloaded, it.ID)
				}
				changed++
				dirty = true
			}
		}
	}
	var err error
	if dirty {
		err = b.tokenEcon.persistLocked()
	}
	b.tokenEcon.mu.Unlock()

	if dirty {
		b.invalidateStats()
	}
	return changed, err
}

func (b *Backend) applyImageOffloadToContext(ctx extensions.Context, ev extensions.ContextEvent) ([]ai.Message, error) {
	if b == nil || b.tokenEcon == nil {
		return nil, nil
	}
	// CRITICAL KV-Cache fast path: if no images are offloaded, return (nil, nil)
	// immediately with zero slice copy and zero prefix/message mutation!
	b.tokenEcon.mu.RLock()
	if len(b.tokenEcon.offloaded) == 0 {
		b.tokenEcon.mu.RUnlock()
		return nil, nil
	}
	offSnap := make(map[string]bool, len(b.tokenEcon.offloaded))
	for k, v := range b.tokenEcon.offloaded {
		if v {
			offSnap[k] = true
		}
	}
	b.tokenEcon.mu.RUnlock()
	if len(offSnap) == 0 {
		return nil, nil
	}

	var sm *session.Manager
	if ctx != nil {
		sm = ctx.SessionManager()
	}
	if sm == nil {
		if rt := b.inner.Runtime(); rt != nil {
			sm = rt.SessionManager()
		}
	}
	if sm == nil {
		return nil, nil
	}

	type projImg struct {
		id string
		fp string
	}
	proj := sm.BuildProjection()
	var projImgs []projImg
	for _, pe := range proj.Entries {
		entryID := pe.SourceEntry.ID
		imgIdx := 0
		for _, m := range pe.Messages {
			if !m.ContentIsBlocks {
				continue
			}
			for _, blk := range m.Content {
				if blk.Type != ai.ContentImage {
					continue
				}
				id := fmt.Sprintf("%s:%d", entryID, imgIdx)
				imgIdx++
				projImgs = append(projImgs, projImg{
					id: id,
					fp: imageDataFingerprint(blk.MimeType, blk.Data),
				})
			}
		}
	}
	if len(projImgs) == 0 {
		return nil, nil
	}

	// Match ev.Messages image blocks in chronological order against projImgs.
	var out []ai.Message
	projCursor := 0
	for msgIdx, m := range ev.Messages {
		if !m.ContentIsBlocks {
			continue
		}
		var clonedMsg *ai.Message
		for blkIdx, blk := range m.Content {
			if blk.Type != ai.ContentImage {
				continue
			}
			fp := imageDataFingerprint(blk.MimeType, blk.Data)
			matchedID := ""
			for k := projCursor; k < len(projImgs); k++ {
				if projImgs[k].fp == fp {
					matchedID = projImgs[k].id
					projCursor = k + 1
					break
				}
			}
			if matchedID == "" || !offSnap[matchedID] {
				continue
			}
			if out == nil {
				out = slices.Clone(ev.Messages)
			}
			if clonedMsg == nil {
				cp := out[msgIdx].Clone()
				out[msgIdx] = cp
				clonedMsg = &out[msgIdx]
			}
			clonedMsg.Content[blkIdx] = ai.TextBlock(offloadedImageNotice)
		}
	}
	if out == nil {
		return nil, nil
	}
	return out, nil
}

// --- Compaction Lossless Archive & Gap-Backstop ---

func (b *Backend) resolveCompactionArchiveDir(sm *session.Manager) string {
	if b.cfg.SessionDir != "" && !b.cfg.NoSession {
		return filepath.Join(b.cfg.SessionDir, "compaction_archive")
	}
	if !b.cfg.NoSession && sm != nil && sm.SessionDir() != "" {
		return filepath.Join(sm.SessionDir(), "compaction_archive")
	}
	if b.cfg.SessionDir != "" {
		return filepath.Join(b.cfg.SessionDir, "compaction_archive")
	}
	return ""
}

func extractCompactionAnchors(branch []session.Entry) compactionAnchors {
	pathCounts := make(map[string]int)
	pathOrder := make(map[string]int)
	projCounts := make(map[string]int)
	urlCounts := make(map[string]int)
	markerCounts := make(map[string]int)
	var openItems []string
	seenOpen := make(map[string]bool)

	seq := 0
	scanText := func(txt string) {
		if strings.TrimSpace(txt) == "" {
			return
		}
		for _, m := range compactionURLRe.FindAllString(txt, -1) {
			u := strings.TrimRight(m, ".,;:!?)")
			if u != "" {
				urlCounts[u]++
			}
		}
		for _, sub := range compactionPathRe.FindAllStringSubmatch(txt, -1) {
			if len(sub) < 2 {
				continue
			}
			p := strings.TrimSpace(sub[1])
			if p == "" || strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") ||
				strings.HasPrefix(p, "/dev/") || p == "/bin/sh" || p == "/bin/bash" {
				continue
			}
			if _, exists := pathOrder[p]; !exists {
				seq++
				pathOrder[p] = seq
			}
			pathCounts[p]++
		}
		for _, sub := range compactionSlugRe.FindAllStringSubmatch(txt, -1) {
			slug := ""
			if len(sub) > 1 && sub[1] != "" {
				slug = sub[1]
			} else if len(sub) > 2 && sub[2] != "" {
				slug = sub[2]
			}
			slug = strings.Trim(slug, ".,;:\"'")
			if slug != "" && !strings.Contains(slug, "..") {
				projCounts[slug]++
			}
		}
		for _, mk := range compactionL1Re.FindAllString(txt, -1) {
			mk = strings.TrimSpace(mk)
			if mk != "" {
				markerCounts[mk]++
			}
		}
		for _, td := range compactionTodoRe.FindAllString(txt, -1) {
			item := truncateRunes(strings.TrimSpace(td), compactionOpenItemMaxRunes)
			if item != "" && !seenOpen[item] {
				seenOpen[item] = true
				openItems = append(openItems, item)
			}
		}
	}

	for _, e := range branch {
		switch e.Type {
		case session.EntryTypeMessage:
			if e.Message == nil {
				continue
			}
			m := *e.Message
			if !m.ContentIsBlocks {
				scanText(m.RawText)
				continue
			}
			for _, blk := range m.Content {
				switch blk.Type {
				case ai.ContentText:
					scanText(blk.Text)
				case ai.ContentToolCall:
					for _, key := range []string{"path", "file_path", "filePath", "command", "project", "slug", "url"} {
						if v, ok := blk.Arguments[key].(string); ok {
							scanText(v)
						}
					}
				}
			}
		case session.EntryTypeCompaction, session.EntryTypeBranchSummary:
			scanText(e.Summary)
		case session.EntryTypeCustomMessage:
			scanText(string(e.CustomContent))
		}
	}

	topRanked := func(counts map[string]int, limit int) []string {
		type kv struct {
			k string
			n int
			o int
		}
		list := make([]kv, 0, len(counts))
		for k, n := range counts {
			list = append(list, kv{k: k, n: n, o: pathOrder[k]})
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].n != list[j].n {
				return list[i].n > list[j].n
			}
			if list[i].o != list[j].o {
				return list[i].o > list[j].o
			}
			return list[i].k < list[j].k
		})
		if len(list) > limit {
			list = list[:limit]
		}
		out := make([]string, len(list))
		for i, item := range list {
			out[i] = item.k
		}
		return out
	}

	if len(openItems) > 6 {
		openItems = openItems[len(openItems)-6:]
	}

	return compactionAnchors{
		FilePaths: topRanked(pathCounts, 10),
		Projects:  topRanked(projCounts, 6),
		URLs:      topRanked(urlCounts, 6),
		Markers:   topRanked(markerCounts, 6),
		OpenItems: openItems,
	}
}

func formatLosslessCompactionArchive(sm *session.Manager, branch []session.Entry, anchors compactionAnchors, now time.Time) string {
	var sb strings.Builder
	hdr := sm.Header()
	sb.WriteString("# Lossless Compaction Transcript Archive\n\n")
	sb.WriteString(fmt.Sprintf("- **Session ID**: `%s`\n", hdr.ID))
	if name := strings.TrimSpace(sm.SessionName()); name != "" {
		sb.WriteString(fmt.Sprintf("- **Session Name**: %s\n", name))
	}
	if hdr.Cwd != "" {
		sb.WriteString(fmt.Sprintf("- **Workspace**: `%s`\n", hdr.Cwd))
	}
	sb.WriteString(fmt.Sprintf("- **Archived At**: `%s`\n", now.UTC().Format(time.RFC3339)))
	sb.WriteString(fmt.Sprintf("- **Branch Entries**: %d\n\n", len(branch)))

	writeAnchorList := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		sb.WriteString("### " + title + "\n")
		for _, it := range items {
			sb.WriteString("- `" + strings.ReplaceAll(it, "`", "'") + "`\n")
		}
		sb.WriteString("\n")
	}

	if len(anchors.FilePaths)+len(anchors.Projects)+len(anchors.URLs)+len(anchors.Markers)+len(anchors.OpenItems) > 0 {
		sb.WriteString("## Extracted Hard Identifiers\n\n")
		writeAnchorList("File Paths", anchors.FilePaths)
		writeAnchorList("Project Slugs", anchors.Projects)
		writeAnchorList("URLs", anchors.URLs)
		writeAnchorList("L1 / AGENTS.md Markers", anchors.Markers)
		writeAnchorList("Open Work Items", anchors.OpenItems)
	}

	sb.WriteString("## Full Transcript\n\n")
	for idx, e := range branch {
		sb.WriteString(fmt.Sprintf("### [%d] Entry `%s` (`%s`, `%s`)\n\n", idx+1, e.ID, e.Type, e.Timestamp))
		switch e.Type {
		case session.EntryTypeMessage:
			if e.Message == nil {
				continue
			}
			m := *e.Message
			sb.WriteString(fmt.Sprintf("**Role**: `%s`", m.Role))
			if m.Model != "" {
				sb.WriteString(fmt.Sprintf(" (`%s`)", m.Model))
			}
			if m.ToolName != "" {
				sb.WriteString(fmt.Sprintf(" — tool `%s` (`%s`, error=%v)", m.ToolName, m.ToolCallID, m.IsError))
			}
			sb.WriteString("\n\n")
			if !m.ContentIsBlocks {
				sb.WriteString(m.RawText + "\n\n")
				continue
			}
			for _, blk := range m.Content {
				switch blk.Type {
				case ai.ContentThinking:
					if blk.Thinking != "" {
						sb.WriteString("<details><summary>Thinking</summary>\n\n" + blk.Thinking + "\n\n</details>\n\n")
					}
				case ai.ContentText:
					sb.WriteString(blk.Text + "\n\n")
				case ai.ContentToolCall:
					rawArgs, _ := json.Marshal(blk.Arguments)
					sb.WriteString(fmt.Sprintf("- **ToolCall** `%s` (`%s`): `%s`\n\n", blk.Name, blk.ID, string(rawArgs)))
				case ai.ContentImage:
					sb.WriteString(fmt.Sprintf("- **Image** (`%s`, ~%d bytes)\n\n", blk.MimeType, estimateImageDecodedBytes(blk.Data)))
				}
			}
		case session.EntryTypeCompaction, session.EntryTypeBranchSummary:
			sb.WriteString(e.Summary + "\n\n")
		case session.EntryTypeCustomMessage:
			sb.WriteString(fmt.Sprintf("**CustomMessage** (`%s`):\n\n%s\n\n", e.CustomType, string(e.CustomContent)))
		default:
			if raw, err := json.Marshal(e); err == nil {
				sb.WriteString("```json\n" + string(raw) + "\n```\n\n")
			}
		}
	}
	return sb.String()
}

func buildCompactionGapFooter(summary string, anchors compactionAnchors, archivePath string) string {
	missingOf := func(items []string, capN int) []string {
		var out []string
		for _, it := range items {
			if len(out) >= capN {
				break
			}
			if it != "" && !strings.Contains(summary, it) {
				out = append(out, it)
			}
		}
		return out
	}

	missFiles := missingOf(anchors.FilePaths, 8)
	missProjs := missingOf(anchors.Projects, 5)
	missURLs := missingOf(anchors.URLs, 4)
	missMarkers := missingOf(anchors.Markers, 4)
	missOpen := missingOf(anchors.OpenItems, 4)

	if len(missFiles) == 0 && len(missProjs) == 0 && len(missURLs) == 0 && len(missMarkers) == 0 && len(missOpen) == 0 && archivePath == "" {
		return ""
	}

	var lines []string
	lines = append(lines, compactionFooterHeader)
	if len(missFiles) > 0 {
		lines = append(lines, "- Files: "+strings.Join(missFiles, ", "))
	}
	if len(missProjs) > 0 {
		lines = append(lines, "- Projects: "+strings.Join(missProjs, ", "))
	}
	if len(missURLs) > 0 {
		lines = append(lines, "- URLs: "+strings.Join(missURLs, ", "))
	}
	if len(missMarkers) > 0 {
		lines = append(lines, "- Context markers: "+strings.Join(missMarkers, ", "))
	}
	if len(missOpen) > 0 {
		lines = append(lines, "- Open work items: "+strings.Join(missOpen, " | "))
	}
	// The archive pointer is written even when the summarizer kept every
	// anchor: it is the only way back to the verbatim pre-compaction turns.
	if archivePath != "" {
		lines = append(lines, compactionArchiveLinePrefix+archivePath)
	}
	return strings.Join(lines, "\n")
}

func isCompactionFooterLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	for _, prefix := range compactionFooterLinePrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return true
		}
	}
	return false
}

// stripCompactionGapFooter removes every footer block a previous compaction
// appended (the header line plus its item lines). A 2nd+ compaction's summary
// often carries the earlier footer forward; leaving it would hide anchors that
// are only in that stale footer and keep an outdated archive path.
func stripCompactionGapFooter(summary string) string {
	if !strings.Contains(summary, compactionFooterHeader) {
		return summary
	}
	lines := strings.Split(summary, "\n")
	out := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if !strings.HasPrefix(strings.TrimSpace(lines[i]), compactionFooterHeader) {
			out = append(out, lines[i])
			continue
		}
		for i+1 < len(lines) && isCompactionFooterLine(lines[i+1]) {
			i++
		}
	}
	return strings.TrimRight(strings.Join(out, "\n"), " \t\r\n")
}

// patchCompactionSummary replaces any stale footer in summary with a fresh one
// for anchors and archivePath. It returns the summary unchanged and an empty
// footer when there is nothing to add.
func patchCompactionSummary(summary string, anchors compactionAnchors, archivePath string) (patched, footer string) {
	base := stripCompactionGapFooter(summary)
	footer = buildCompactionGapFooter(base, anchors, archivePath)
	if footer == "" {
		return summary, ""
	}
	base = strings.TrimRight(base, "\n")
	if strings.TrimSpace(base) == "" {
		return footer, footer
	}
	return base + "\n\n" + footer, footer
}

func (b *Backend) writeCompactionArchive(sm *session.Manager) string {
	if b == nil || b.tokenEcon == nil || sm == nil {
		return ""
	}
	branch := sm.GetBranch("")
	anchors := extractCompactionAnchors(branch)

	archiveDir := b.resolveCompactionArchiveDir(sm)
	var writtenPath string
	if archiveDir != "" && len(branch) > 0 {
		if err := os.MkdirAll(archiveDir, 0o700); err != nil {
			b.cfg.Logf("pigo: create compaction archive dir failed: %v", err)
		} else {
			now := time.Now()
			ms := now.UnixMilli()
			candidate := filepath.Join(archiveDir, fmt.Sprintf("compact-%d.md", ms))
			for suffix := 1; ; suffix++ {
				if _, err := os.Stat(candidate); os.IsNotExist(err) {
					break
				}
				candidate = filepath.Join(archiveDir, fmt.Sprintf("compact-%d-%d.md", ms, suffix))
			}
			md := formatLosslessCompactionArchive(sm, branch, anchors, now)
			if err := writeFileAtomic(candidate, []byte(md), 0o600); err == nil {
				writtenPath = candidate
			} else {
				b.cfg.Logf("pigo: write compaction archive failed: %v", err)
			}
		}
	}

	b.tokenEcon.mu.Lock()
	b.tokenEcon.pendingAnchors = anchors
	if writtenPath != "" {
		b.tokenEcon.lastArchivePath = writtenPath
	}
	b.tokenEcon.mu.Unlock()
	return writtenPath
}

func (b *Backend) verifyAndPatchCompactionSummary(sm *session.Manager, compEntry session.Entry) string {
	if b == nil || b.tokenEcon == nil {
		return compEntry.Summary
	}
	b.tokenEcon.mu.Lock()
	if compEntry.ID != "" && compEntry.ID == b.tokenEcon.lastPatchedEntryID {
		b.tokenEcon.mu.Unlock()
		return compEntry.Summary
	}
	anchors := b.tokenEcon.pendingAnchors
	archPath := b.tokenEcon.lastArchivePath
	b.tokenEcon.lastGapVerified = true
	b.tokenEcon.pendingAnchors = compactionAnchors{}
	b.tokenEcon.lastPatchedEntryID = compEntry.ID
	b.tokenEcon.mu.Unlock()

	updatedSummary, footer := patchCompactionSummary(compEntry.Summary, anchors, archPath)
	if footer == "" || updatedSummary == compEntry.Summary {
		return compEntry.Summary
	}

	if sm != nil {
		if sessFile := sm.SessionFile(); sessFile != "" {
			entries := sm.Entries()
			patched := false
			for i := range entries {
				if entries[i].ID == compEntry.ID && entries[i].Type == session.EntryTypeCompaction {
					entries[i].Summary = updatedSummary
					patched = true
					break
				}
			}
			if patched {
				if err := writeSessionJSONLFile(sessFile, sm.Header(), entries, ""); err != nil {
					b.cfg.Logf("pigo: persist patched compaction summary failed: %v", err)
				} else if err := sm.SetSessionFile(sessFile); err != nil {
					b.cfg.Logf("pigo: reload patched session file failed: %v", err)
				}
			}
		} else if _, err := sm.AppendCustomMessageEntry("compaction_gap_backstop", footer, false, nil); err != nil {
			b.cfg.Logf("pigo: append compaction gap backstop failed: %v", err)
		}
	}
	return updatedSummary
}
