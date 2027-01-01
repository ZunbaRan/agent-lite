package shell

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"agentlite/internal/artifact"
	"agentlite/internal/modules/oabridge/docscore"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"
)

// ApplyRewriteRespectingLocks preserves every paragraph/section marked with `<!-- al:lock -->`
// byte-identically across an AI rewrite/polish pass and returns the count & titles of skipped blocks.
func ApplyRewriteRespectingLocks(original, rewritten string) (merged string, skippedCount int, skippedTitles []string) {
	return docscore.ApplyRewriteRespectingLocks(original, rewritten)
}

// BestTakeVersion holds one revision's parsed Markdown blocks for multi-version assembly.
type BestTakeVersion struct {
	RevisionID string
	Number     int
	Markdown   string
	Blocks     []docscore.MarkdownBlock
}

// BestTakeSlot represents one aligned section/paragraph across multiple artifact versions.
type BestTakeSlot struct {
	Key               string
	Title             string
	Index             int
	AvailableVersions []int
	Candidates        map[int]docscore.MarkdownBlock // version number -> block
	SelectedVersion   int
	Locked            bool
	ExcludedByDefault bool // true when section exists only in older revisions (deleted from latest)
	Included          bool // whether this slot is included in AssembleMarkdown()
}

// BestTakeAssembler aligns N versions of a Markdown artifact by heading/ordinal and lets
// the user pick the best version per block, lock finalized blocks, and synthesize a new revision.
type BestTakeAssembler struct {
	ArtifactID string
	Versions   []BestTakeVersion
	Slots      []BestTakeSlot
	Notice     string
}

func bestTakeBlockKey(blk docscore.MarkdownBlock, ord int) string {
	if blk.Heading == "" {
		return fmt.Sprintf("ord:%d", ord)
	}
	if strings.TrimSpace(blk.Key) != "" {
		return blk.Key
	}
	return fmt.Sprintf("ord:%d", ord)
}

// NewBestTakeAssembler builds an aligned multi-version block assembler from chronological versions.
// Sections present in the latest revision are included by default in latest order; sections that
// exist only in older revisions (deleted from latest) are marked ExcludedByDefault=true and
// Included=false so deleted sections are never silently resurrected unless the user opts in.
func NewBestTakeAssembler(artifactID string, versions []BestTakeVersion) *BestTakeAssembler {
	sorted := make([]BestTakeVersion, len(versions))
	copy(sorted, versions)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Number < sorted[j].Number })
	for i := range sorted {
		if len(sorted[i].Blocks) == 0 && strings.TrimSpace(sorted[i].Markdown) != "" {
			sorted[i].Blocks = docscore.ParseMarkdownSections(sorted[i].Markdown)
		}
	}

	asm := &BestTakeAssembler{
		ArtifactID: artifactID,
		Versions:   sorted,
	}
	if len(sorted) == 0 {
		return asm
	}

	latestVer := sorted[len(sorted)-1]
	latestKeys := make(map[string]bool, len(latestVer.Blocks))
	latestOrder := make([]string, 0, len(latestVer.Blocks))
	for ord, blk := range latestVer.Blocks {
		k := bestTakeBlockKey(blk, ord)
		if !latestKeys[k] {
			latestKeys[k] = true
			latestOrder = append(latestOrder, k)
		}
	}

	slotByKey := map[string]*BestTakeSlot{}
	var olderOrder []string
	for _, ver := range sorted {
		isLatest := ver.Number == latestVer.Number
		for ord, blk := range ver.Blocks {
			matchKey := bestTakeBlockKey(blk, ord)
			slot, exists := slotByKey[matchKey]
			if !exists {
				slot = &BestTakeSlot{
					Key:               matchKey,
					Title:             blk.Title,
					Candidates:        map[int]docscore.MarkdownBlock{},
					ExcludedByDefault: !latestKeys[matchKey],
					Included:          latestKeys[matchKey],
				}
				slotByKey[matchKey] = slot
				if !latestKeys[matchKey] {
					olderOrder = append(olderOrder, matchKey)
				}
			}
			if _, seen := slot.Candidates[ver.Number]; !seen {
				slot.AvailableVersions = append(slot.AvailableVersions, ver.Number)
			}
			slot.Candidates[ver.Number] = blk
			slot.SelectedVersion = ver.Number
			if blk.Title != "" {
				slot.Title = blk.Title
			}
			if isLatest {
				slot.Locked = blk.Locked
			}
		}
	}

	orderedKeys := make([]string, 0, len(latestOrder)+len(olderOrder))
	orderedKeys = append(orderedKeys, latestOrder...)
	orderedKeys = append(orderedKeys, olderOrder...)

	asm.Slots = make([]BestTakeSlot, 0, len(orderedKeys))
	for idx, k := range orderedKeys {
		slot := slotByKey[k]
		if slot == nil {
			continue
		}
		sort.Ints(slot.AvailableVersions)
		slot.Index = idx
		asm.Slots = append(asm.Slots, *slot)
	}
	return asm
}

// LoadBestTakeAssembler loads all revisions of artID from artifactSvc and constructs a BestTakeAssembler.
func LoadBestTakeAssembler(svc *artifact.Service, artID string) (*BestTakeAssembler, error) {
	if svc == nil || strings.TrimSpace(artID) == "" {
		return nil, errors.New("artifact service or id unavailable")
	}
	revs, err := svc.Versions(artID)
	if err != nil {
		return nil, err
	}
	if len(revs) == 0 {
		return nil, errors.New("no revisions available")
	}
	vers := make([]BestTakeVersion, 0, len(revs))
	for _, r := range revs {
		raw, rerr := svc.Blobs.Read(r.BlobHash)
		if rerr != nil {
			return nil, rerr
		}
		md := string(raw)
		vers = append(vers, BestTakeVersion{
			RevisionID: r.ID,
			Number:     r.Number,
			Markdown:   md,
			Blocks:     docscore.ParseMarkdownSections(md),
		})
	}
	return NewBestTakeAssembler(artID, vers), nil
}

// PickVersion selects versionNum for slotIdx (blocked if the slot is currently finalized-locked).
func (a *BestTakeAssembler) PickVersion(slotIdx, versionNum int) bool {
	if a == nil || slotIdx < 0 || slotIdx >= len(a.Slots) {
		return false
	}
	slot := &a.Slots[slotIdx]
	if slot.Locked {
		a.Notice = fmt.Sprintf("🔒 段落「%s」已开启定稿锁，请先解锁再切换版本", slot.Title)
		return false
	}
	if _, ok := slot.Candidates[versionNum]; !ok {
		return false
	}
	slot.SelectedVersion = versionNum
	a.Notice = ""
	return true
}

// ToggleLock flips the finalized lock (`🔒 定稿锁`) on slotIdx.
func (a *BestTakeAssembler) ToggleLock(slotIdx int) bool {
	if a == nil || slotIdx < 0 || slotIdx >= len(a.Slots) {
		return false
	}
	slot := &a.Slots[slotIdx]
	slot.Locked = !slot.Locked
	if slot.Locked {
		a.Notice = fmt.Sprintf("🔒 已锁定「%s」(v%d)", slot.Title, slot.SelectedVersion)
	} else {
		a.Notice = fmt.Sprintf("已解除「%s」定稿锁", slot.Title)
	}
	return slot.Locked
}

// ToggleInclude toggles whether slotIdx is included in the assembled output
// (used to explicitly opt in deleted sections from older revisions).
func (a *BestTakeAssembler) ToggleInclude(slotIdx int) bool {
	if a == nil || slotIdx < 0 || slotIdx >= len(a.Slots) {
		return false
	}
	slot := &a.Slots[slotIdx]
	if slot.Locked && slot.Included {
		a.Notice = fmt.Sprintf("🔒 段落「%s」已开启定稿锁，请先解锁再移除", slot.Title)
		return slot.Included
	}
	slot.Included = !slot.Included
	if slot.Included {
		a.Notice = fmt.Sprintf("已选入历史段落「%s」(v%d)", slot.Title, slot.SelectedVersion)
	} else {
		a.Notice = fmt.Sprintf("已排除段落「%s」", slot.Title)
	}
	return slot.Included
}

// AssembleMarkdown joins the selected candidate block for each included slot, embedding
// `<!-- al:lock -->` on locked blocks and stripping stale markers on unlocked blocks.
// Slots with Included == false (e.g., deleted sections marked ExcludedByDefault) are omitted.
func (a *BestTakeAssembler) AssembleMarkdown() string {
	if a == nil || len(a.Slots) == 0 {
		return ""
	}
	parts := make([]string, 0, len(a.Slots))
	for _, slot := range a.Slots {
		if !slot.Included {
			continue
		}
		blk, ok := slot.Candidates[slot.SelectedVersion]
		if !ok && len(slot.AvailableVersions) > 0 {
			blk = slot.Candidates[slot.AvailableVersions[len(slot.AvailableVersions)-1]]
		}
		body := strings.TrimSpace(blk.Body)
		if body == "" {
			body = strings.TrimSpace(blk.Raw)
		}
		if body == "" {
			continue
		}
		if slot.Locked {
			parts = append(parts, docscore.BlockLockMarker+"\n"+body)
		} else {
			parts = append(parts, body)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "\n\n") + "\n"
}

func bestTakeDocGuardError(s *Shell, d *artifactDocState) error {
	if d == nil {
		return nil
	}
	tr := func(zh, en string) string {
		if s != nil {
			return s.tr(zh, en)
		}
		return zh
	}
	if d.busy {
		return errors.New(tr("文档正在保存或同步中，请稍后再合成为新版本", "Document is busy saving or syncing; please wait"))
	}
	if d.dirty() {
		return errors.New(tr("编辑器存在未保存的修改，请先保存或放弃本地草稿后再合成为新版本", "Unsaved editor edits present; save or discard edits before assembling"))
	}
	if d.conflict != nil {
		return errors.New(tr("文档存在版本冲突，请先处理冲突后再合成为新版本", "Document has an unresolved version conflict; resolve it before assembling"))
	}
	return nil
}

// AssembleBestTakeRevision commits the assembled Markdown as a brand-new Artifact revision
// and updates the live document state when d is provided. It enforces the same dirty / busy /
// conflict guard as normal version restore so unsaved editor edits are never silently discarded.
func AssembleBestTakeRevision(s *Shell, d *artifactDocState, asm *BestTakeAssembler) (artifact.Artifact, error) {
	if s == nil || s.artifactSvc == nil || asm == nil {
		return artifact.Artifact{}, errors.New("artifact service unavailable")
	}
	if err := bestTakeDocGuardError(s, d); err != nil {
		return artifact.Artifact{}, err
	}
	artID := asm.ArtifactID
	expectedRev := ""
	if d != nil {
		if artID == "" {
			artID = d.meta.ID
		}
		if d.live != nil {
			expectedRev = d.live.rev.ID
		}
		d.busy = true
		defer func() { d.busy = false }()
	}
	if expectedRev == "" {
		cur, err := s.artifactSvc.Get(artID)
		if err != nil {
			return artifact.Artifact{}, err
		}
		expectedRev = cur.HeadRevisionID
	}
	assembled := asm.AssembleMarkdown()
	if strings.TrimSpace(assembled) == "" {
		return artifact.Artifact{}, errors.New("assembled content is empty")
	}
	updated, err := s.artifactSvc.Update(artifact.UpdateInput{
		ArtifactID:         artID,
		ExpectedRevisionID: expectedRev,
		Content:            []byte(assembled),
		Author:             "user",
		Note:               "Best Take 多版本拼装定稿",
	})
	if err != nil {
		return artifact.Artifact{}, err
	}

	if d != nil && d.meta.ID == artID {
		if revs, verr := s.artifactSvc.Versions(artID); verr == nil {
			d.versions = revs
			for _, r := range revs {
				if r.ID == updated.HeadRevisionID {
					if raw, rerr := s.artifactSvc.Blobs.Read(r.BlobHash); rerr == nil {
						d.live = snapshotOf(updated, r, raw)
					}
					break
				}
			}
		}
		d.meta = updated
		d.history = nil
		d.conflict = nil
		d.message = ""
		if d.host != nil {
			s.invalidateArtifactHost(d.host)
		}
	}
	return updated, nil
}

// ==================== PER-SHELL BEST TAKE UI STATE ====================

type bestTakeUIState struct {
	open       map[string]bool
	assemblers map[string]*BestTakeAssembler
	revSig     map[string]string // artifactID -> headRevisionID + version count cache key
}

var (
	bestTakeMu  sync.Mutex
	bestTakeMap = map[*Shell]*bestTakeUIState{}
)

func bestTakeExt(s *Shell) *bestTakeUIState {
	bestTakeMu.Lock()
	defer bestTakeMu.Unlock()
	st, ok := bestTakeMap[s]
	if !ok {
		st = &bestTakeUIState{
			open:       map[string]bool{},
			assemblers: map[string]*BestTakeAssembler{},
			revSig:     map[string]string{},
		}
		bestTakeMap[s] = st
	}
	return st
}

func (s *Shell) ensureBestTakeAssembler(d *artifactDocState) *BestTakeAssembler {
	if s == nil || d == nil || d.meta.ID == "" || s.artifactSvc == nil {
		return nil
	}
	bt := bestTakeExt(s)
	sig := fmt.Sprintf("%s:%d", d.meta.HeadRevisionID, len(d.versions))
	if asm := bt.assemblers[d.meta.ID]; asm != nil && bt.revSig[d.meta.ID] == sig {
		return asm
	}
	asm, err := LoadBestTakeAssembler(s.artifactSvc, d.meta.ID)
	if err != nil {
		return nil
	}
	bt.assemblers[d.meta.ID] = asm
	bt.revSig[d.meta.ID] = sig
	return asm
}

func (s *Shell) renderArtifactBestTakeToggle(h *artifactHost, tier *ui.Memo[int]) {
	if h == nil || h.doc == nil || h.doc.meta.ID == "" || h.doc.kind != "markdown" || h.versions {
		return
	}
	artID := h.doc.meta.ID
	bt := bestTakeExt(s)
	active := bt.open[artID]
	lbl := s.tr("拼装 / 定稿锁", "Best Take / Lock")
	tip := s.tr("多版本分块拼装与段落定稿锁", "Assemble best blocks across versions & lock finalized paragraphs")
	ui.DynamicOn(tier.Get, func(t int) {
		showText := t == 0
		txt := ""
		if showText {
			txt = lbl
		}
		artifactIconTool("av-besttake-toggle", lbl, txt, tip, lucide.Lock(), showText, active).OnClick(func() {
			bt.open[artID] = !bt.open[artID]
			if bt.open[artID] {
				// Collapse dual-handle timeline diff when entering Best Take assembly.
				tl := timelineDiffExt(s).forDoc(artID)
				tl.compareMode = false
				_ = s.ensureBestTakeAssembler(h.doc)
			}
			s.invalidateArtifactHost(h)
		})
	})
}

func (s *Shell) renderArtifactWave4Body(h *artifactHost) bool {
	if h == nil || h.doc == nil || h.doc.meta.ID == "" {
		return false
	}
	if s.renderTimelineDiffBodyIfActive(h) {
		return true
	}
	bt := bestTakeExt(s)
	if !bt.open[h.doc.meta.ID] {
		return false
	}
	s.renderArtifactBestTakePanel(h)
	return true
}

func (s *Shell) renderArtifactBestTakePanel(h *artifactHost) {
	d := h.doc
	artID := d.meta.ID
	bt := bestTakeExt(s)
	asm := s.ensureBestTakeAssembler(d)
	if asm == nil || len(asm.Slots) == 0 {
		ui.Column().Key("bt-empty").Style(artifactFill(), style.Padding(16), style.Gap(8)).Children(func() {
			fine(s.tr("暂无可拼装的 Markdown 章节或段落。", "No Markdown blocks available for Best Take assembly."))
		})
		return
	}

	commitDisabled := func() bool {
		if h.editor != nil && d.live != nil && h.editor.Buffer == d.live.buffer {
			_ = h.editor.Version()
		}
		return d.busy || d.dirty() || d.conflict != nil
	}

	ui.Column().Key("bt-panel-"+artID).Style(artifactFill(), style.Padding(12), style.Gap(10), style.Overflow(style.Clip)).Children(func() {
		ui.Row().Key("bt-head").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Wrap(true), style.NoShrink(true)).Children(func() {
			ui.Text(s.tr("Best Take 分块拼装 · 定稿锁", "Best Take Assembly · Paragraph Lock")).Style(
				style.FontSize(13), style.FontWeight(650), style.TextColor(theme.Ink),
			)
			fine(fmt.Sprintf(s.tr("共 %d 个版本 · %d 个段落", "%d versions · %d blocks"), len(asm.Versions), len(asm.Slots)))
			ui.Spacer()
			mini("bt-close", s.tr("返回阅读", "Back")).OnClick(func() {
				bt.open[artID] = false
				s.invalidateArtifactHost(h)
			})
			ui.Row().Key("bt-commit").Role(ui.RoleButton).Label(s.tr("合成为新版本", "Assemble New Version")).Focusable().
				Disabled(commitDisabled).Style(
				style.Align(style.Center), style.Gap(4), style.Height(26), style.Padding(0, 10),
				style.Radius(999), style.Background(theme.SecContainer), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Children(func() {
				ui.Icon(lucide.Sparkles()).Style(style.FontSize(12), style.TextColor(theme.OnSecContainer))
				ui.Text(s.tr("合成为新版本", "Assemble New Version")).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.OnSecContainer))
			}).OnClick(func() {
				if err := bestTakeDocGuardError(s, d); err != nil {
					asm.Notice = err.Error()
					s.invalidateArtifactHost(h)
					return
				}
				updated, err := AssembleBestTakeRevision(s, d, asm)
				if err != nil {
					asm.Notice = err.Error()
					s.invalidateArtifactHost(h)
					return
				}
				bt.open[artID] = false
				delete(bt.assemblers, artID)
				s.consoleToast(fmt.Sprintf(s.tr("已合成为新版本 (%s)", "Assembled new revision (%s)"), updated.HeadRevisionID))
				s.invalidateArtifactHost(h)
			})
		})

		if guardErr := bestTakeDocGuardError(s, d); guardErr != nil {
			ui.Text(guardErr.Error()).Key("bt-guard-notice").Style(
				style.FontSize(11.5), style.TextColor(theme.ErrFg), style.Background(theme.SurfaceLow),
				style.Padding(5, 10), style.Radius(8), style.Width(style.Fill),
			)
		}

		if asm.Notice != "" {
			ui.Text(asm.Notice).Key("bt-notice").Style(
				style.FontSize(11.5), style.TextColor(theme.OnSecContainer), style.Background(theme.SecContainer),
				style.Padding(5, 10), style.Radius(8), style.Width(style.Fill),
			)
		}

		ui.ScrollView().Key("bt-slots-scroll").Style(artifactFill()).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				for i := range asm.Slots {
					slotIdx := i
					slot := asm.Slots[i]
					curBlk := slot.Candidates[slot.SelectedVersion]
					cardBg := theme.SurfaceLow
					borderCol := theme.Line
					if slot.Locked {
						cardBg = theme.SecContainer.Alpha(0.32)
						borderCol = theme.Ink2.Alpha(0.35)
					} else if !slot.Included {
						cardBg = theme.SurfaceLowest
						borderCol = theme.Line.Alpha(0.6)
					}
					ui.Column().Key(fmt.Sprintf("bt-slot-%d", slotIdx)).Style(
						style.Width(style.Fill), style.Padding(10), style.Gap(6), style.Radius(12),
						style.Background(cardBg), style.BorderWidth(1), style.BorderColor(borderCol),
					).Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
							ui.Text(fmt.Sprintf("%d. %s", slotIdx+1, slot.Title)).Style(
								style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.MinWidth(0), style.SingleLine(true),
							)
							if slot.ExcludedByDefault {
								incLbl := s.tr("+ 恢复旧版段", "+ Include deleted")
								if slot.Included {
									incLbl = s.tr("✓ 已选入恢复", "✓ Included")
								}
								mini(fmt.Sprintf("bt-include-%d", slotIdx), incLbl).
									Label(fmt.Sprintf("段落 %d 恢复历史段", slotIdx+1)).
									OnClick(func() {
										asm.ToggleInclude(slotIdx)
										s.invalidateArtifactHost(h)
									})
							}
							for _, vNum := range slot.AvailableVersions {
								vNum := vNum
								picked := vNum == slot.SelectedVersion
								vbg, vfg := theme.SurfaceLowest, theme.Ink2
								if picked {
									vbg, vfg = theme.SecContainer, theme.OnSecContainer
								}
								vLbl := fmt.Sprintf("v%d", vNum)
								ui.Row().Key(fmt.Sprintf("bt-pick-%d-v%d", slotIdx, vNum)).Role(ui.RoleButton).
									Label(fmt.Sprintf("段落 %d 选择 v%d", slotIdx+1, vNum)).Focusable().
									Style(
										style.Align(style.Center), style.Height(22), style.Padding(0, 8), style.Radius(999),
										style.Background(vbg), style.BorderWidth(1), style.BorderColor(theme.Line),
										style.Cursor(style.CursorPointer),
									).Children(func() {
									ui.Text(vLbl).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(vfg))
								}).OnClick(func() {
									asm.PickVersion(slotIdx, vNum)
									s.invalidateArtifactHost(h)
								})
							}
							lockLbl := s.tr("定稿锁", "Lock")
							if slot.Locked {
								lockLbl = s.tr("🔒 已锁定", "🔒 Locked")
							}
							mini(fmt.Sprintf("bt-lock-%d", slotIdx), lockLbl).
								Label(fmt.Sprintf("段落 %d 定稿锁", slotIdx+1)).
								OnClick(func() {
									asm.ToggleLock(slotIdx)
									s.invalidateArtifactHost(h)
								})
						})
						if slot.ExcludedByDefault && !slot.Included {
							fine(s.tr("此段落仅存在于旧版本（最新版已删除），默认不会自动复活；点击「+ 恢复旧版段」可选入拼装。", "Exists only in older versions (deleted in latest). Skipped by default; click '+ Include deleted' to opt in."))
						}
						snippet := strings.TrimSpace(curBlk.Body)
						if snippet == "" {
							snippet = strings.TrimSpace(curBlk.Raw)
						}
						ui.Text(snippet).Style(
							style.FontSize(12), style.LineHeight(1.45), style.TextColor(theme.Ink2), style.Width(style.Fill),
						)
					})
				}
			})
		})
	})
}
