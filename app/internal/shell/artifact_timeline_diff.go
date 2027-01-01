package shell

import (
	"fmt"
	"sort"
	"strings"
	"sync"

	"agentlite/internal/artifact"
	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// TimelineDiffLine represents one line in a dual-handle timeline diff.
type TimelineDiffLine struct {
	Kind    string // "same" | "del" | "add"
	OldLine int    // 1-based line in old revision (0 for "add")
	NewLine int    // 1-based line in new revision (0 for "del")
	Text    string
}

// ComputeTimelineLineDiff computes a clean line-level diff ("same" | "del" | "add")
// between oldText and newText using LCS dynamic programming.
func ComputeTimelineLineDiff(oldText, newText string) []TimelineDiffLine {
	oldNorm := strings.ReplaceAll(strings.ReplaceAll(oldText, "\r\n", "\n"), "\r", "\n")
	newNorm := strings.ReplaceAll(strings.ReplaceAll(newText, "\r\n", "\n"), "\r", "\n")
	var oldLines, newLines []string
	if oldNorm != "" {
		oldLines = strings.Split(strings.TrimSuffix(oldNorm, "\n"), "\n")
	}
	if newNorm != "" {
		newLines = strings.Split(strings.TrimSuffix(newNorm, "\n"), "\n")
	}
	m, n := len(oldLines), len(newLines)
	if m == 0 && n == 0 {
		return nil
	}

	// Guard DP memory on huge files by trimming common prefix/suffix first.
	pre := 0
	for pre < m && pre < n && oldLines[pre] == newLines[pre] {
		pre++
	}
	suf := 0
	for suf < m-pre && suf < n-pre && oldLines[m-1-suf] == newLines[n-1-suf] {
		suf++
	}

	var out []TimelineDiffLine
	for i := 0; i < pre; i++ {
		out = append(out, TimelineDiffLine{Kind: "same", OldLine: i + 1, NewLine: i + 1, Text: oldLines[i]})
	}

	a := oldLines[pre : m-suf]
	b := newLines[pre : n-suf]
	la, lb := len(a), len(b)

	if la*lb > 4_000_000 {
		for i, line := range a {
			out = append(out, TimelineDiffLine{Kind: "del", OldLine: pre + i + 1, Text: line})
		}
		for j, line := range b {
			out = append(out, TimelineDiffLine{Kind: "add", NewLine: pre + j + 1, Text: line})
		}
	} else {
		dp := make([][]int, la+1)
		for i := range dp {
			dp[i] = make([]int, lb+1)
		}
		for i := la - 1; i >= 0; i-- {
			for j := lb - 1; j >= 0; j-- {
				if a[i] == b[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < la && j < lb {
			if a[i] == b[j] {
				out = append(out, TimelineDiffLine{Kind: "same", OldLine: pre + i + 1, NewLine: pre + j + 1, Text: a[i]})
				i++
				j++
			} else if dp[i+1][j] >= dp[i][j+1] {
				out = append(out, TimelineDiffLine{Kind: "del", OldLine: pre + i + 1, Text: a[i]})
				i++
			} else {
				out = append(out, TimelineDiffLine{Kind: "add", NewLine: pre + j + 1, Text: b[j]})
				j++
			}
		}
		for i < la {
			out = append(out, TimelineDiffLine{Kind: "del", OldLine: pre + i + 1, Text: a[i]})
			i++
		}
		for j < lb {
			out = append(out, TimelineDiffLine{Kind: "add", NewLine: pre + j + 1, Text: b[j]})
			j++
		}
	}

	for k := 0; k < suf; k++ {
		oi := m - suf + k
		ni := n - suf + k
		out = append(out, TimelineDiffLine{Kind: "same", OldLine: oi + 1, NewLine: ni + 1, Text: oldLines[oi]})
	}
	return out
}

// ==================== PER-SHELL TIMELINE DIFF STATE ====================

type artifactTimelineState struct {
	compareMode bool
	leftIdx     int
	rightIdx    int
	activeSlot  int // 0 = editing handle A, 1 = editing handle B
	initialized bool
}

type timelineDiffStore struct {
	docs map[string]*artifactTimelineState
}

var (
	timelineDiffMu  sync.Mutex
	timelineDiffMap = map[*Shell]*timelineDiffStore{}
)

func timelineDiffExt(s *Shell) *timelineDiffStore {
	timelineDiffMu.Lock()
	defer timelineDiffMu.Unlock()
	st, ok := timelineDiffMap[s]
	if !ok {
		st = &timelineDiffStore{docs: map[string]*artifactTimelineState{}}
		timelineDiffMap[s] = st
	}
	return st
}

func (st *timelineDiffStore) forDoc(artID string) *artifactTimelineState {
	cur, ok := st.docs[artID]
	if !ok {
		cur = &artifactTimelineState{}
		st.docs[artID] = cur
	}
	return cur
}

func chronologicalRevisions(revs []artifact.Revision) []artifact.Revision {
	out := make([]artifact.Revision, len(revs))
	copy(out, revs)
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out
}

func (st *artifactTimelineState) syncBounds(revs []artifact.Revision, curRevID string) {
	n := len(revs)
	if n == 0 {
		st.compareMode, st.leftIdx, st.rightIdx = false, 0, 0
		return
	}
	curIdx := n - 1
	for i, r := range revs {
		if r.ID == curRevID {
			curIdx = i
			break
		}
	}
	if !st.initialized {
		st.leftIdx, st.rightIdx = curIdx, curIdx
		st.initialized = true
	}
	if st.leftIdx < 0 || st.leftIdx >= n {
		st.leftIdx = max(0, n-1)
	}
	if st.rightIdx < 0 || st.rightIdx >= n {
		st.rightIdx = max(0, n-1)
	}
	if !st.compareMode {
		st.leftIdx, st.rightIdx = curIdx, curIdx
	} else if st.leftIdx == st.rightIdx {
		st.compareMode = false
	}
}

// activateDualHandle turns on dual-handle comparison mode between adjacent revisions (or [0,1]).
func (st *artifactTimelineState) activateDualHandle(n int) {
	if n < 2 {
		st.compareMode = false
		return
	}
	st.compareMode = true
	if st.leftIdx == st.rightIdx {
		if st.rightIdx > 0 {
			st.leftIdx = st.rightIdx - 1
		} else {
			st.leftIdx = 0
			st.rightIdx = 1
		}
	}
	if st.leftIdx > st.rightIdx {
		st.leftIdx, st.rightIdx = st.rightIdx, st.leftIdx
	}
	st.activeSlot = 1
}

// collapseToSingle collapses dual-handle comparison back to single-version inspection.
func (st *artifactTimelineState) collapseToSingle(idx int) {
	st.compareMode = false
	st.leftIdx = idx
	st.rightIdx = idx
	st.activeSlot = 0
}

// selectNode handles clicking node idx in either single-handle or dual-handle mode.
// Returns (enteredOrStayedCompare bool, singleTargetIdx int).
func (st *artifactTimelineState) selectNode(idx int, shiftClick bool) (bool, int) {
	if !st.compareMode {
		if shiftClick && idx != st.leftIdx {
			st.compareMode = true
			if idx < st.leftIdx {
				st.rightIdx = st.leftIdx
				st.leftIdx = idx
			} else {
				st.rightIdx = idx
			}
			st.activeSlot = 1
			return true, idx
		}
		st.leftIdx, st.rightIdx = idx, idx
		return false, idx
	}

	if st.activeSlot == 0 {
		st.leftIdx = idx
	} else {
		st.rightIdx = idx
	}
	if st.leftIdx == st.rightIdx {
		st.collapseToSingle(idx)
		return false, idx
	}
	if st.leftIdx > st.rightIdx {
		st.leftIdx, st.rightIdx = st.rightIdx, st.leftIdx
	}
	return true, st.rightIdx
}

func (s *Shell) openTimelineRevision(h *artifactHost, rev artifact.Revision) {
	if s == nil || h == nil || h.doc == nil || s.artifactSvc == nil {
		return
	}
	d := h.doc
	if rev.ID == d.live.rev.ID {
		d.history = nil
		h.versions = false
		s.invalidateArtifactHost(h)
		return
	}
	raw, err := s.artifactSvc.Blobs.Read(rev.BlobHash)
	if err != nil {
		d.message = err.Error()
		s.invalidateArtifactHost(h)
		return
	}
	d.history = snapshotOf(d.meta, rev, raw)
	h.versions = false
	s.invalidateArtifactHost(h)
}

// renderArtifactVersionTimeline renders the compact single-axis horizontal revision timeline
// with single-node preview and dual-handle (●A / ●B) comparison mode.
func (s *Shell) renderArtifactVersionTimeline(h *artifactHost) {
	if h == nil || h.doc == nil || h.doc.meta.ID == "" || len(h.doc.versions) < 2 {
		return
	}
	d := h.doc
	revs := chronologicalRevisions(d.versions)
	st := timelineDiffExt(s).forDoc(d.meta.ID)
	st.syncBounds(revs, d.current().rev.ID)

	ui.Row().Key("av-timeline-"+d.meta.ID).Style(
		style.Width(style.Fill), style.MinHeight(30), style.Padding(4, 8), style.Gap(6),
		style.Align(style.Center), style.Wrap(true), style.NoShrink(true),
		style.Background(theme.SurfaceLow), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	).Children(func() {
		fine(s.tr("版本轴", "Timeline"))

		for i, rev := range revs {
			idx := i
			rev := rev
			isA := idx == st.leftIdx
			isB := st.compareMode && idx == st.rightIdx
			inRange := st.compareMode && idx > st.leftIdx && idx < st.rightIdx

			if i > 0 {
				lineCol := theme.Line
				if st.compareMode && i > st.leftIdx && i <= st.rightIdx {
					lineCol = theme.Ink2
				}
				ui.Box().Key(fmt.Sprintf("av-tl-seg-%d", i)).Style(
					style.Width(14), style.Height(2), style.Radius(1), style.Background(lineCol), style.NoShrink(true),
				)
			}

			nodeText := fmt.Sprintf("v%d", rev.Number)
			bg, fg := theme.SurfaceLowest, theme.Ink2
			if st.compareMode {
				if isA {
					nodeText = fmt.Sprintf("●A v%d", rev.Number)
					bg, fg = theme.ErrBg, theme.ErrFg
				} else if isB {
					nodeText = fmt.Sprintf("●B v%d", rev.Number)
					bg, fg = theme.OkBg, theme.OkFg
				} else if inRange {
					bg, fg = theme.SurfaceHigh, theme.Ink
				}
			} else if isA {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}

			ui.Row().Key(fmt.Sprintf("av-tl-node-%d", rev.Number)).
				Role(ui.RoleButton).
				Label(fmt.Sprintf("时间轴 v%d", rev.Number)).
				Tooltip(fmt.Sprintf("v%d · %s", rev.Number, rev.CreatedAt.Local().Format("01-02 15:04"))).
				Focusable().
				Style(
					style.Align(style.Center), style.Height(22), style.Padding(0, 7), style.Radius(999),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(theme.Line),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer), style.NoShrink(true),
				).Children(func() {
				ui.Text(nodeText).Style(style.Font(mono), style.FontSize(11), style.FontWeight(600), style.TextColor(fg), style.SingleLine(true))
			}).OnClick(func() {
				inCompare, target := st.selectNode(idx, false)
				if inCompare {
					bestTakeExt(s).open[d.meta.ID] = false
					h.versions = false
					s.invalidateArtifactHost(h)
				} else if target >= 0 && target < len(revs) {
					s.openTimelineRevision(h, revs[target])
				}
			})
		}

		ui.Spacer()

		if !st.compareMode {
			mini("av-tl-compare", s.tr("双点对比", "Compare A↔B")).OnClick(func() {
				st.activateDualHandle(len(revs))
				bestTakeExt(s).open[d.meta.ID] = false
				h.versions = false
				s.invalidateArtifactHost(h)
			})
		} else {
			// Handle selector pills ●A / ●B + collapse button
			aLbl := fmt.Sprintf("●A v%d", revs[st.leftIdx].Number)
			bLbl := fmt.Sprintf("●B v%d", revs[st.rightIdx].Number)
			mini("av-tl-pick-a", aLbl).Style(style.When(st.activeSlot == 0, style.Background(theme.ErrBg))).OnClick(func() {
				st.activeSlot = 0
				s.invalidateArtifactHost(h)
			})
			mini("av-tl-pick-b", bLbl).Style(style.When(st.activeSlot == 1, style.Background(theme.OkBg))).OnClick(func() {
				st.activeSlot = 1
				s.invalidateArtifactHost(h)
			})
			mini("av-tl-collapse", s.tr("叠回单点", "Single View")).OnClick(func() {
				target := st.rightIdx
				st.collapseToSingle(target)
				if target >= 0 && target < len(revs) {
					s.openTimelineRevision(h, revs[target])
				} else {
					s.invalidateArtifactHost(h)
				}
			})
		}
	})
}

func (s *Shell) renderTimelineDiffBodyIfActive(h *artifactHost) bool {
	if h == nil || h.doc == nil || h.doc.meta.ID == "" || s.artifactSvc == nil {
		return false
	}
	d := h.doc
	st := timelineDiffExt(s).forDoc(d.meta.ID)
	if !st.compareMode || len(d.versions) < 2 {
		return false
	}
	revs := chronologicalRevisions(d.versions)
	st.syncBounds(revs, d.current().rev.ID)
	if !st.compareMode || st.leftIdx == st.rightIdx {
		return false
	}

	leftRev := revs[st.leftIdx]
	rightRev := revs[st.rightIdx]
	leftRaw, lerr := s.artifactSvc.Blobs.Read(leftRev.BlobHash)
	rightRaw, rerr := s.artifactSvc.Blobs.Read(rightRev.BlobHash)
	if lerr != nil || rerr != nil {
		ui.Column().Key("av-tl-diff-err").Style(artifactFill(), style.Padding(14)).Children(func() {
			fine(s.tr("读取对比版本内容失败", "Failed to read revisions for timeline diff"))
		})
		return true
	}

	diffLines := ComputeTimelineLineDiff(string(leftRaw), string(rightRaw))
	added, deleted := 0, 0
	for _, ln := range diffLines {
		if ln.Kind == "add" {
			added++
		} else if ln.Kind == "del" {
			deleted++
		}
	}

	ui.Column().Key(fmt.Sprintf("av-tl-diff-%s-%d-%d", d.meta.ID, leftRev.Number, rightRev.Number)).
		Style(artifactFill(), style.Padding(10), style.Gap(8), style.Overflow(style.Clip)).Children(func() {
		ui.Row().Key("av-tl-diff-hdr").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.NoShrink(true)).Children(func() {
			ui.Text(fmt.Sprintf("●A v%d  →  ●B v%d", leftRev.Number, rightRev.Number)).Style(
				style.Font(mono), style.FontSize(12), style.FontWeight(650), style.TextColor(theme.Ink),
			)
			statusPill(fmt.Sprintf("+%d", added), theme.OkBg, theme.OkFg)
			statusPill(fmt.Sprintf("-%d", deleted), theme.ErrBg, theme.ErrFg)
			ui.Spacer()
			fine(s.tr("双点并行差异视图", "Side-by-Side Dual-Handle Diff"))
		})

		ui.ScrollView().Key("av-tl-diff-scroll").Style(artifactFill()).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
				for i, ln := range diffLines {
					leftBg, leftFg, leftNum, leftTxt := style.Transparent, theme.Ink2, "", ""
					rightBg, rightFg, rightNum, rightTxt := style.Transparent, theme.Ink2, "", ""
					switch ln.Kind {
					case "same":
						leftNum, leftTxt = fmt.Sprintf("%d", ln.OldLine), ln.Text
						rightNum, rightTxt = fmt.Sprintf("%d", ln.NewLine), ln.Text
					case "del":
						leftBg, leftFg = theme.ErrBg, theme.ErrFg
						leftNum, leftTxt = fmt.Sprintf("-%d", ln.OldLine), ln.Text
					case "add":
						rightBg, rightFg = theme.OkBg, theme.OkFg
						rightNum, rightTxt = fmt.Sprintf("+%d", ln.NewLine), ln.Text
					}
					ui.Row().Key(fmt.Sprintf("tl-ln-%d", i)).Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
						ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Padding(2, 6), style.Radius(5), style.Background(leftBg), style.Gap(6)).Children(func() {
							ui.Text(leftNum).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.Width(28), style.NoShrink(true))
							ui.Text(leftTxt).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(leftFg), style.Grow(1), style.MinWidth(0))
						})
						ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Padding(2, 6), style.Radius(5), style.Background(rightBg), style.Gap(6)).Children(func() {
							ui.Text(rightNum).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.Width(28), style.NoShrink(true))
							ui.Text(rightTxt).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(rightFg), style.Grow(1), style.MinWidth(0))
						})
					})
				}
			})
		})
	})
	return true
}
