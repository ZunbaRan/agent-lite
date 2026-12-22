package strictoffice

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"
)

// DocxRevision represents a tracked insertion (<w:ins>) or deletion (<w:del>) snippet inside a paragraph.
type DocxRevision struct {
	Author string `json:"author,omitempty"`
	Date   string `json:"date,omitempty"`
	Text   string `json:"text"`
}

// DocxParagraph represents one ordered paragraph extracted from word/document.xml.
type DocxParagraph struct {
	Index      int            `json:"index"` // 1-based non-empty paragraph index
	Style      string         `json:"style,omitempty"`
	Text       string         `json:"text"`
	InTable    bool           `json:"in_table,omitempty"`
	Ins        []DocxRevision `json:"ins,omitempty"`
	Del        []DocxRevision `json:"del,omitempty"`
	CommentIDs []string       `json:"comment_ids,omitempty"`
}

// DocxComment represents a native Word file annotation from word/comments.xml (+ commentsExtended.xml).
type DocxComment struct {
	ID           string `json:"id"`
	Author       string `json:"author,omitempty"`
	Date         string `json:"date,omitempty"`
	Text         string `json:"text"`
	AnchorQuote  string `json:"anchor_quote,omitempty"`
	ParaIndex    int    `json:"para_index,omitempty"`
	ParaID       string `json:"para_id,omitempty"`
	ParentParaID string `json:"parent_para_id,omitempty"`
	Resolved     bool   `json:"resolved,omitempty"`
}

// DocxSnapshot holds the parsed structure of a .docx file at a point in time.
type DocxSnapshot struct {
	Paragraphs []DocxParagraph `json:"paragraphs"`
	Comments   []DocxComment   `json:"comments"`
}

// DocxCommentChange describes a modification or resolution change on a native Word comment.
type DocxCommentChange struct {
	Before DocxComment `json:"before"`
	After  DocxComment `json:"after"`
}

// DocxParaDiff describes a single added, deleted, or modified paragraph with ±1 context.
type DocxParaDiff struct {
	Kind          string         `json:"kind"` // "modified" | "added" | "deleted"
	ParaIndex     int            `json:"para_index"`
	OldText       string         `json:"old_text,omitempty"`
	NewText       string         `json:"new_text,omitempty"`
	ContextBefore string         `json:"context_before,omitempty"`
	ContextAfter  string         `json:"context_after,omitempty"`
	Ins           []DocxRevision `json:"ins,omitempty"`
	Del           []DocxRevision `json:"del,omitempty"`
}

// DocxDiff summarizes native Word comment & paragraph differences between two snapshots.
type DocxDiff struct {
	CommentsAdded           []DocxComment       `json:"comments_added,omitempty"`
	CommentsModified        []DocxCommentChange `json:"comments_modified,omitempty"`
	CommentsResolvedChanged []DocxCommentChange `json:"comments_resolved_changed,omitempty"`
	CommentsDeleted         []DocxComment       `json:"comments_deleted,omitempty"`
	BodyChanges             []DocxParaDiff      `json:"body_changes,omitempty"`
	ChangedParaIndices      []int               `json:"changed_para_indices,omitempty"`
	Truncated               bool                `json:"truncated,omitempty"`
}

// CheckResult is the ultra-compact Layer 1 change beacon returned by `strict_office check`.
type CheckResult struct {
	FileID             string `json:"file_id"`
	Name               string `json:"name"`
	Kind               Kind   `json:"kind"`
	Path               string `json:"path"`
	ReaderID           string `json:"reader_id,omitempty"`
	Status             string `json:"status"` // "CLEAN" | "DIRTY"
	SinceVersion       int    `json:"since_version"`
	CurrentVersion     int    `json:"current_version"`
	BaselineVersion    int    `json:"baseline_version,omitempty"`
	SinceCommentSeq    int    `json:"since_comment_seq"`
	CurrentCommentSeq  int    `json:"current_comment_seq"`
	UpdatedBy          string `json:"updated_by,omitempty"`
	UpdatedAtMs        int64  `json:"updated_at_ms"`
	InternalComments   int    `json:"internal_comments_changed"`
	OpenCommentsTotal  int    `json:"open_comments_total"`
	DocxCommentsAdded  int    `json:"docx_comments_added"`
	DocxCommentsEdited int    `json:"docx_comments_edited"`
	DocxCommentsDone   int    `json:"docx_comments_resolved_changed"`
	DocxCommentsDel    int    `json:"docx_comments_deleted"`
	DocxOpenTotal      int    `json:"docx_open_comments_total"`
	BodyParasChanged   int    `json:"body_paragraphs_changed"`
	ChangedParaIndices []int  `json:"changed_para_indices,omitempty"`
	SummaryLine        string `json:"summary_line"`
}

// DeltaResult is the selective Layer 2 incremental slice returned by `strict_office delta`.
type DeltaResult struct {
	FileID             string            `json:"file_id"`
	Name               string            `json:"name"`
	Kind               Kind              `json:"kind"`
	Path               string            `json:"path"`
	ReaderID           string            `json:"reader_id,omitempty"`
	Scope              string            `json:"scope"`
	Status             string            `json:"status"` // "CLEAN" | "DIRTY"
	SinceVersion       int               `json:"since_version"`
	BaselineVersion    int               `json:"baseline_version,omitempty"`
	CurrentVersion     int               `json:"current_version"`
	SinceCommentSeq    int               `json:"since_comment_seq"`
	CurrentCommentSeq  int               `json:"current_comment_seq"`
	MarkedRead         bool              `json:"marked_read"`
	InternalComments   []Comment         `json:"internal_comments,omitempty"`
	DocxCommentsAdded  []DocxComment     `json:"docx_comments_added,omitempty"`
	DocxCommentsEdited []DocxCommentChange `json:"docx_comments_edited,omitempty"`
	DocxCommentsDone   []DocxCommentChange `json:"docx_comments_resolved_changed,omitempty"`
	DocxCommentsDel    []DocxComment     `json:"docx_comments_deleted,omitempty"`
	BodyChanges        []DocxParaDiff    `json:"body_changes,omitempty"`
	Truncated          bool              `json:"truncated,omitempty"`
}

// InspectResult is the Layer 3 targeted lookup slice returned by `strict_office inspect`.
type InspectResult struct {
	FileID           string          `json:"file_id"`
	Name             string          `json:"name"`
	Kind             Kind            `json:"kind"`
	Path             string          `json:"path"`
	Version          int             `json:"version"`
	TotalParagraphs  int             `json:"total_paragraphs,omitempty"`
	Query            string          `json:"query,omitempty"`
	Paragraphs       []DocxParagraph `json:"paragraphs,omitempty"`
	DocxComments     []DocxComment   `json:"docx_comments,omitempty"`
	InternalComments []Comment       `json:"internal_comments,omitempty"`
}

func readZipPart(zr *zip.Reader, name string) ([]byte, bool) {
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, name) {
			rc, err := f.Open()
			if err != nil {
				return nil, false
			}
			defer rc.Close()
			b, err := io.ReadAll(rc)
			if err != nil {
				return nil, false
			}
			return b, true
		}
	}
	return nil, false
}

func xmlAttr(attrs []xml.Attr, localName string) string {
	for _, a := range attrs {
		if a.Name.Local == localName {
			return a.Value
		}
	}
	return ""
}

// ParseDocxSnapshot parses word/document.xml, word/comments.xml, and word/commentsExtended.xml
// purely in Go without any external dependencies.
func ParseDocxSnapshot(raw []byte) (*DocxSnapshot, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, fmt.Errorf("invalid docx zip: %w", err)
	}
	docXML, ok := readZipPart(zr, "word/document.xml")
	if !ok {
		return nil, fmt.Errorf("missing word/document.xml")
	}

	paragraphs, anchorQuotes, anchorParaIdx := parseDocumentXML(docXML)

	extDone := map[string]bool{}
	extParent := map[string]string{}
	if extXML, ok := readZipPart(zr, "word/commentsExtended.xml"); ok {
		parseCommentsExtendedXML(extXML, extDone, extParent)
	}

	var comments []DocxComment
	if cmtXML, ok := readZipPart(zr, "word/comments.xml"); ok {
		comments = parseCommentsXML(cmtXML, extDone, extParent, anchorQuotes, anchorParaIdx)
	}

	return &DocxSnapshot{
		Paragraphs: paragraphs,
		Comments:   comments,
	}, nil
}

func parseDocumentXML(docXML []byte) ([]DocxParagraph, map[string]string, map[string]int) {
	dec := xml.NewDecoder(bytes.NewReader(docXML))
	var paragraphs []DocxParagraph
	anchorQuotes := map[string]string{}
	anchorParaIdx := map[string]int{}

	activeRanges := map[string]*strings.Builder{}
	inTableDepth := 0

	var (
		inPara       bool
		paraStyle    string
		paraText     strings.Builder
		paraIns      []DocxRevision
		paraDel      []DocxRevision
		paraComments []string
		paraCmtSeen  map[string]bool

		inInsDepth int
		insAuthor  string
		insDate    string
		insBuf     strings.Builder

		inDelDepth int
		delAuthor  string
		delDate    string
		delBuf     strings.Builder

		inT       bool
		inDelText bool
	)

	nextIndex := 1
	flushPara := func() {
		txt := strings.TrimSpace(paraText.String())
		if txt != "" || len(paraDel) > 0 || len(paraIns) > 0 || len(paraComments) > 0 {
			pIdx := nextIndex
			nextIndex++
			for _, cid := range paraComments {
				if anchorParaIdx[cid] == 0 {
					anchorParaIdx[cid] = pIdx
				}
			}
			paragraphs = append(paragraphs, DocxParagraph{
				Index:      pIdx,
				Style:      paraStyle,
				Text:       txt,
				InTable:    inTableDepth > 0,
				Ins:        paraIns,
				Del:        paraDel,
				CommentIDs: paraComments,
			})
		}
		inPara = false
		paraStyle = ""
		paraText.Reset()
		paraIns = nil
		paraDel = nil
		paraComments = nil
		paraCmtSeen = nil
	}

	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "tbl":
				inTableDepth++
			case "p":
				// Handle nested paragraphs safely (e.g., inside textboxes)
				if !inPara {
					inPara = true
					paraStyle = ""
					paraText.Reset()
					paraIns = nil
					paraDel = nil
					paraComments = nil
					paraCmtSeen = map[string]bool{}
					for cid := range activeRanges {
						paraComments = append(paraComments, cid)
						paraCmtSeen[cid] = true
					}
				}
			case "pStyle":
				if inPara && paraStyle == "" {
					paraStyle = xmlAttr(t.Attr, "val")
				}
			case "ins":
				inInsDepth++
				if inInsDepth == 1 {
					insAuthor = xmlAttr(t.Attr, "author")
					insDate = xmlAttr(t.Attr, "date")
					insBuf.Reset()
				}
			case "del":
				inDelDepth++
				if inDelDepth == 1 {
					delAuthor = xmlAttr(t.Attr, "author")
					delDate = xmlAttr(t.Attr, "date")
					delBuf.Reset()
				}
			case "t":
				inT = true
			case "delText":
				inDelText = true
			case "tab":
				if inPara && inDelDepth == 0 {
					paraText.WriteString("\t")
				}
			case "br", "cr":
				if inPara && inDelDepth == 0 {
					paraText.WriteString("\n")
				}
			case "commentRangeStart":
				cid := xmlAttr(t.Attr, "id")
				if cid != "" {
					if _, exists := activeRanges[cid]; !exists {
						activeRanges[cid] = &strings.Builder{}
					}
					if inPara && !paraCmtSeen[cid] {
						paraComments = append(paraComments, cid)
						paraCmtSeen[cid] = true
					}
				}
			case "commentRangeEnd":
				cid := xmlAttr(t.Attr, "id")
				if cid != "" {
					if sb, ok := activeRanges[cid]; ok {
						q := strings.TrimSpace(sb.String())
						if q != "" {
							anchorQuotes[cid] = truncateRunes(q, 240)
						}
						delete(activeRanges, cid)
					}
				}
			case "commentReference":
				cid := xmlAttr(t.Attr, "id")
				if cid != "" && inPara && !paraCmtSeen[cid] {
					paraComments = append(paraComments, cid)
					paraCmtSeen[cid] = true
				}
			}
		case xml.CharData:
			if !inPara {
				continue
			}
			s := string(t)
			if inT && inDelDepth == 0 {
				paraText.WriteString(s)
				if inInsDepth > 0 {
					insBuf.WriteString(s)
				}
				for _, sb := range activeRanges {
					if sb.Len() < 600 {
						sb.WriteString(s)
					}
				}
			} else if inDelText || (inT && inDelDepth > 0) {
				delBuf.WriteString(s)
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "tbl":
				if inTableDepth > 0 {
					inTableDepth--
				}
			case "t":
				inT = false
			case "delText":
				inDelText = false
			case "ins":
				if inInsDepth > 0 {
					inInsDepth--
					if inInsDepth == 0 {
						if txt := strings.TrimSpace(insBuf.String()); txt != "" {
							paraIns = append(paraIns, DocxRevision{Author: insAuthor, Date: insDate, Text: txt})
						}
						insBuf.Reset()
					}
				}
			case "del":
				if inDelDepth > 0 {
					inDelDepth--
					if inDelDepth == 0 {
						if txt := strings.TrimSpace(delBuf.String()); txt != "" {
							paraDel = append(paraDel, DocxRevision{Author: delAuthor, Date: delDate, Text: txt})
						}
						delBuf.Reset()
					}
				}
			case "p":
				if inPara {
					flushPara()
				}
			}
		}
	}
	// Finalize any unclosed comment ranges
	for cid, sb := range activeRanges {
		if q := strings.TrimSpace(sb.String()); q != "" {
			anchorQuotes[cid] = truncateRunes(q, 240)
		}
	}
	return paragraphs, anchorQuotes, anchorParaIdx
}

func parseCommentsExtendedXML(data []byte, doneMap map[string]bool, parentMap map[string]string) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == "commentEx" {
			pid := xmlAttr(se.Attr, "paraId")
			if pid == "" {
				continue
			}
			if d := xmlAttr(se.Attr, "done"); d == "1" || strings.EqualFold(d, "true") {
				doneMap[pid] = true
			}
			if parent := xmlAttr(se.Attr, "paraIdParent"); parent != "" {
				parentMap[pid] = parent
			}
		}
	}
}

func parseCommentsXML(data []byte, doneMap map[string]bool, parentMap map[string]string, anchorQuotes map[string]string, anchorParaIdx map[string]int) []DocxComment {
	dec := xml.NewDecoder(bytes.NewReader(data))
	var out []DocxComment
	var (
		inComment bool
		cur       DocxComment
		textBuf   strings.Builder
		paraCount int
		inT       bool
	)
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "comment":
				inComment = true
				cur = DocxComment{
					ID:     xmlAttr(t.Attr, "id"),
					Author: xmlAttr(t.Attr, "author"),
					Date:   xmlAttr(t.Attr, "date"),
				}
				textBuf.Reset()
				paraCount = 0
			case "p":
				if inComment {
					if paraCount > 0 {
						textBuf.WriteString("\n")
					}
					paraCount++
					if pid := xmlAttr(t.Attr, "paraId"); pid != "" {
						cur.ParaID = pid
					}
				}
			case "t":
				if inComment {
					inT = true
				}
			case "br", "cr":
				if inComment {
					textBuf.WriteString("\n")
				}
			}
		case xml.CharData:
			if inComment && inT {
				textBuf.WriteString(string(t))
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inT = false
			case "comment":
				if inComment {
					cur.Text = strings.TrimSpace(textBuf.String())
					cur.AnchorQuote = anchorQuotes[cur.ID]
					cur.ParaIndex = anchorParaIdx[cur.ID]
					if cur.ParaID != "" {
						cur.Resolved = doneMap[cur.ParaID]
						cur.ParentParaID = parentMap[cur.ParaID]
					}
					out = append(out, cur)
					inComment = false
				}
			}
		}
	}
	return out
}

func paraFingerprint(p DocxParagraph) string {
	var sb strings.Builder
	sb.WriteString(p.Text)
	if len(p.Ins) > 0 {
		sb.WriteString("|I:")
		for _, r := range p.Ins {
			sb.WriteString(r.Author)
			sb.WriteString("=")
			sb.WriteString(r.Text)
			sb.WriteString(";")
		}
	}
	if len(p.Del) > 0 {
		sb.WriteString("|D:")
		for _, r := range p.Del {
			sb.WriteString(r.Author)
			sb.WriteString("=")
			sb.WriteString(r.Text)
			sb.WriteString(";")
		}
	}
	return sb.String()
}

// DiffDocxSnapshots computes exact native Word comment deltas and paragraph-level body diffs
// with ±1 neighboring paragraph context.
func DiffDocxSnapshots(oldSnap, newSnap *DocxSnapshot) DocxDiff {
	var diff DocxDiff
	if oldSnap == nil || newSnap == nil {
		return diff
	}

	// 1. Diff native Word comments (word/comments.xml)
	oldCmtMap := make(map[string]DocxComment, len(oldSnap.Comments))
	for _, c := range oldSnap.Comments {
		oldCmtMap[c.ID] = c
	}
	newCmtMap := make(map[string]DocxComment, len(newSnap.Comments))
	for _, c := range newSnap.Comments {
		newCmtMap[c.ID] = c
		prev, existed := oldCmtMap[c.ID]
		if !existed {
			diff.CommentsAdded = append(diff.CommentsAdded, c)
		} else {
			if prev.Text != c.Text {
				diff.CommentsModified = append(diff.CommentsModified, DocxCommentChange{Before: prev, After: c})
			} else if prev.Resolved != c.Resolved {
				diff.CommentsResolvedChanged = append(diff.CommentsResolvedChanged, DocxCommentChange{Before: prev, After: c})
			}
		}
	}
	for _, c := range oldSnap.Comments {
		if _, exists := newCmtMap[c.ID]; !exists {
			diff.CommentsDeleted = append(diff.CommentsDeleted, c)
		}
	}

	// 2. Diff ordered body paragraphs (fast common prefix/suffix trim + LCS on middle window)
	oldP := oldSnap.Paragraphs
	newP := newSnap.Paragraphs
	oldFP := make([]string, len(oldP))
	for i, p := range oldP {
		oldFP[i] = paraFingerprint(p)
	}
	newFP := make([]string, len(newP))
	for i, p := range newP {
		newFP[i] = paraFingerprint(p)
	}

	prefix := 0
	for prefix < len(oldFP) && prefix < len(newFP) && oldFP[prefix] == newFP[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldFP)-prefix && suffix < len(newFP)-prefix &&
		oldFP[len(oldFP)-1-suffix] == newFP[len(newFP)-1-suffix] {
		suffix++
	}

	oldMidStart, oldMidEnd := prefix, len(oldFP)-suffix
	newMidStart, newMidEnd := prefix, len(newFP)-suffix

	ctxText := func(arr []DocxParagraph, idx int) string {
		if idx < 0 || idx >= len(arr) {
			return ""
		}
		return truncateRunes(arr[idx].Text, 160)
	}

	const maxChanges = 40
	appendChange := func(ch DocxParaDiff) {
		if len(diff.BodyChanges) >= maxChanges {
			diff.Truncated = true
			return
		}
		diff.BodyChanges = append(diff.BodyChanges, ch)
		if ch.ParaIndex > 0 {
			diff.ChangedParaIndices = append(diff.ChangedParaIndices, ch.ParaIndex)
		}
	}

	m := oldMidEnd - oldMidStart
	n := newMidEnd - newMidStart
	if m == 0 && n == 0 {
		return diff
	}

	if m*n <= 250000 {
		// Exact DP LCS on the changed middle window
		dp := make([][]int, m+1)
		for i := range dp {
			dp[i] = make([]int, n+1)
		}
		for i := m - 1; i >= 0; i-- {
			for j := n - 1; j >= 0; j-- {
				if oldFP[oldMidStart+i] == newFP[newMidStart+j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}

		i, j := 0, 0
		for i < m || j < n {
			if i < m && j < n && oldFP[oldMidStart+i] == newFP[newMidStart+j] {
				i++
				j++
				continue
			}
			// Collect contiguous changed block (dels + adds) until next LCS anchor
			oi0, nj0 := i, j
			for i < m || j < n {
				if i < m && j < n && oldFP[oldMidStart+i] == newFP[newMidStart+j] {
					break
				}
				if i < m && (j == n || dp[i+1][j] >= dp[i][j+1]) {
					i++
				} else if j < n {
					j++
				}
			}
			delCnt := i - oi0
			addCnt := j - nj0
			pairCnt := delCnt
			if addCnt < pairCnt {
				pairCnt = addCnt
			}
			for k := 0; k < pairCnt; k++ {
				op := oldP[oldMidStart+oi0+k]
				np := newP[newMidStart+nj0+k]
				appendChange(DocxParaDiff{
					Kind:          "modified",
					ParaIndex:     np.Index,
					OldText:       op.Text,
					NewText:       np.Text,
					ContextBefore: ctxText(newP, newMidStart+nj0+k-1),
					ContextAfter:  ctxText(newP, newMidStart+nj0+k+1),
					Ins:           np.Ins,
					Del:           np.Del,
				})
			}
			for k := pairCnt; k < addCnt; k++ {
				np := newP[newMidStart+nj0+k]
				appendChange(DocxParaDiff{
					Kind:          "added",
					ParaIndex:     np.Index,
					NewText:       np.Text,
					ContextBefore: ctxText(newP, newMidStart+nj0+k-1),
					ContextAfter:  ctxText(newP, newMidStart+nj0+k+1),
					Ins:           np.Ins,
					Del:           np.Del,
				})
			}
			for k := pairCnt; k < delCnt; k++ {
				op := oldP[oldMidStart+oi0+k]
				appendChange(DocxParaDiff{
					Kind:          "deleted",
					ParaIndex:     op.Index,
					OldText:       op.Text,
					ContextBefore: ctxText(oldP, oldMidStart+oi0+k-1),
					ContextAfter:  ctxText(oldP, oldMidStart+oi0+k+1),
				})
			}
		}
	} else {
		// Fallback for giant >500-paragraph wholesale rewrites
		limit := m
		if n > limit {
			limit = n
		}
		for k := 0; k < limit; k++ {
			if k < m && k < n {
				op := oldP[oldMidStart+k]
				np := newP[newMidStart+k]
				if oldFP[oldMidStart+k] != newFP[newMidStart+k] {
					appendChange(DocxParaDiff{
						Kind:          "modified",
						ParaIndex:     np.Index,
						OldText:       op.Text,
						NewText:       np.Text,
						ContextBefore: ctxText(newP, newMidStart+k-1),
						ContextAfter:  ctxText(newP, newMidStart+k+1),
						Ins:           np.Ins,
						Del:           np.Del,
					})
				}
			} else if k < n {
				np := newP[newMidStart+k]
				appendChange(DocxParaDiff{
					Kind:      "added",
					ParaIndex: np.Index,
					NewText:   np.Text,
				})
			} else {
				op := oldP[oldMidStart+k]
				appendChange(DocxParaDiff{
					Kind:      "deleted",
					ParaIndex: op.Index,
					OldText:   op.Text,
				})
			}
		}
	}

	return diff
}

func filterCommentsSince(comments []Comment, sinceSeq int) []Comment {
	if sinceSeq <= 0 {
		return comments
	}
	var out []Comment
	for _, c := range comments {
		changed := c.ChangeSeq > sinceSeq
		if !changed {
			for _, r := range c.Replies {
				if r.ChangeSeq > sinceSeq {
					changed = true
					break
				}
			}
		}
		if changed {
			out = append(out, c)
		}
	}
	return out
}

// resolveWatermarks determines effective (sinceVer, sinceCommentSeq) from explicit flags or persisted reader watermark.
func resolveWatermarks(store *Store, rec FileRecord, sinceVer int, sinceCommentSeq int, readerID string) (int, int) {
	if readerID != "" {
		if wm, ok := store.GetWatermark(rec.ID, readerID); ok {
			if sinceVer < 0 {
				sinceVer = wm.FileVersion
			}
			if sinceCommentSeq < 0 {
				sinceCommentSeq = wm.CommentSeq
			}
		}
	}
	if sinceVer < 0 {
		sinceVer = 1
	}
	if sinceCommentSeq < 0 {
		sinceCommentSeq = 0
	}
	return sinceVer, sinceCommentSeq
}

// CheckFileChanges builds the Layer 1 ultra-lightweight change beacon (< 80 tokens) without mutating watermarks.
func CheckFileChanges(store *Store, id string, sinceVer int, sinceCommentSeq int, readerID string) (*CheckResult, error) {
	// Immediately sync any out-of-band disk edits before reporting status
	store.CheckDiskChange(id, "")
	rec, ok := store.Get(id)
	if !ok {
		return nil, fmt.Errorf("file not found: %s", id)
	}
	effVer, effCSeq := resolveWatermarks(store, rec, sinceVer, sinceCommentSeq, readerID)

	allComments := store.ListComments(rec.ID)
	changedComments := filterCommentsSince(allComments, effCSeq)

	res := &CheckResult{
		FileID:            rec.ID,
		Name:              rec.Name,
		Kind:              rec.Kind,
		Path:              rec.Path,
		ReaderID:          readerID,
		Status:            "CLEAN",
		SinceVersion:      effVer,
		CurrentVersion:    rec.Version,
		SinceCommentSeq:   effCSeq,
		CurrentCommentSeq: rec.CommentSeq,
		UpdatedBy:         rec.UpdatedBy,
		UpdatedAtMs:       rec.UpdatedAtMs,
		InternalComments:  len(changedComments),
		OpenCommentsTotal: rec.OpenCommentCount,
	}

	if rec.Kind == KindDocs {
		curBytes, _, err := store.ReadBytes(rec.ID)
		if err == nil {
			if curSnap, err := ParseDocxSnapshot(curBytes); err == nil {
				for _, c := range curSnap.Comments {
					if !c.Resolved {
						res.DocxOpenTotal++
					}
				}
				if rec.Version > effVer {
					oldBytes, baseVer, err := store.ReadVersionSnapshot(rec.ID, effVer)
					res.BaselineVersion = baseVer
					if err == nil {
						if oldSnap, err := ParseDocxSnapshot(oldBytes); err == nil {
							d := DiffDocxSnapshots(oldSnap, curSnap)
							res.DocxCommentsAdded = len(d.CommentsAdded)
							res.DocxCommentsEdited = len(d.CommentsModified)
							res.DocxCommentsDone = len(d.CommentsResolvedChanged)
							res.DocxCommentsDel = len(d.CommentsDeleted)
							res.BodyParasChanged = len(d.BodyChanges)
							res.ChangedParaIndices = d.ChangedParaIndices
						}
					}
				}
			}
		}
	}

	if rec.Version > effVer || rec.CommentSeq > effCSeq {
		res.Status = "DIRTY"
		var parts []string
		if res.InternalComments > 0 {
			parts = append(parts, fmt.Sprintf("comments=%d", res.InternalComments))
		}
		if res.DocxCommentsAdded > 0 {
			parts = append(parts, fmt.Sprintf("docx_comments_added=%d", res.DocxCommentsAdded))
		}
		if res.DocxCommentsEdited > 0 {
			parts = append(parts, fmt.Sprintf("docx_comments_edited=%d", res.DocxCommentsEdited))
		}
		if res.DocxCommentsDone > 0 {
			parts = append(parts, fmt.Sprintf("docx_comments_resolved=%d", res.DocxCommentsDone))
		}
		if res.BodyParasChanged > 0 {
			parts = append(parts, fmt.Sprintf("body_paras=%d %v", res.BodyParasChanged, res.ChangedParaIndices))
		}
		if len(parts) == 0 {
			parts = append(parts, fmt.Sprintf("file_version=v%d->v%d", effVer, rec.Version))
		}
		res.SummaryLine = fmt.Sprintf("DIRTY file=%s version=v%d->v%d comment_seq=%d->%d (%s)",
			rec.Name, effVer, rec.Version, effCSeq, rec.CommentSeq, strings.Join(parts, ", "))
	} else {
		res.SummaryLine = fmt.Sprintf("CLEAN file=%s version=v%d comment_seq=%d (0 changes)",
			rec.Name, rec.Version, rec.CommentSeq)
	}
	return res, nil
}

// BuildFileDelta returns the Layer 2 selective delta slices (comments | docx-comments | body | all).
func BuildFileDelta(store *Store, id string, sinceVer int, sinceCommentSeq int, readerID string, scope string, markRead bool) (*DeltaResult, error) {
	store.CheckDiskChange(id, "")
	rec, ok := store.Get(id)
	if !ok {
		return nil, fmt.Errorf("file not found: %s", id)
	}
	effVer, effCSeq := resolveWatermarks(store, rec, sinceVer, sinceCommentSeq, readerID)

	scope = strings.ToLower(strings.TrimSpace(scope))
	if scope == "" {
		scope = "all"
	}
	wantComments := scope == "all" || strings.Contains(scope, "comments") && !strings.EqualFold(scope, "docx-comments")
	wantDocxComments := scope == "all" || strings.Contains(scope, "docx-comments") || strings.Contains(scope, "docx_comments")
	wantBody := scope == "all" || strings.Contains(scope, "body")

	res := &DeltaResult{
		FileID:            rec.ID,
		Name:              rec.Name,
		Kind:              rec.Kind,
		Path:              rec.Path,
		ReaderID:          readerID,
		Scope:             scope,
		Status:            "CLEAN",
		SinceVersion:      effVer,
		CurrentVersion:    rec.Version,
		SinceCommentSeq:   effCSeq,
		CurrentCommentSeq: rec.CommentSeq,
	}

	if rec.Version > effVer || rec.CommentSeq > effCSeq {
		res.Status = "DIRTY"
	}

	if wantComments {
		res.InternalComments = filterCommentsSince(store.ListComments(rec.ID), effCSeq)
	}

	if rec.Kind == KindDocs && rec.Version > effVer && (wantDocxComments || wantBody) {
		curBytes, _, err := store.ReadBytes(rec.ID)
		oldBytes, baseVer, errOld := store.ReadVersionSnapshot(rec.ID, effVer)
		res.BaselineVersion = baseVer
		if err == nil && errOld == nil {
			curSnap, err1 := ParseDocxSnapshot(curBytes)
			oldSnap, err2 := ParseDocxSnapshot(oldBytes)
			if err1 == nil && err2 == nil {
				d := DiffDocxSnapshots(oldSnap, curSnap)
				if wantDocxComments {
					res.DocxCommentsAdded = d.CommentsAdded
					res.DocxCommentsEdited = d.CommentsModified
					res.DocxCommentsDone = d.CommentsResolvedChanged
					res.DocxCommentsDel = d.CommentsDeleted
				}
				if wantBody {
					res.BodyChanges = d.BodyChanges
					res.Truncated = d.Truncated
				}
			}
		}
	}

	if markRead && strings.TrimSpace(readerID) != "" {
		store.SetWatermark(rec.ID, readerID, rec.Version, rec.CommentSeq)
		res.MarkedRead = true
	}
	return res, nil
}

// InspectFile performs Layer 3 targeted clause / paragraph / comment lookup without dumping full text.
func InspectFile(store *Store, id string, query string, paraStart, paraEnd int, includeDocxComments, includeInternalComments bool) (*InspectResult, error) {
	store.CheckDiskChange(id, "")
	rec, ok := store.Get(id)
	if !ok {
		return nil, fmt.Errorf("file not found: %s", id)
	}
	query = strings.TrimSpace(query)
	qLower := strings.ToLower(query)

	res := &InspectResult{
		FileID:  rec.ID,
		Name:    rec.Name,
		Kind:    rec.Kind,
		Path:    rec.Path,
		Version: rec.Version,
		Query:   query,
	}

	if includeInternalComments || (query != "" && !includeDocxComments && paraStart == 0) {
		allC := store.ListComments(rec.ID)
		for _, c := range allC {
			if qLower == "" {
				res.InternalComments = append(res.InternalComments, c)
				continue
			}
			hay := strings.ToLower(c.Body + " " + c.Anchor + " " + c.Locator.Quote)
			matched := strings.Contains(hay, qLower)
			if !matched {
				for _, r := range c.Replies {
					if strings.Contains(strings.ToLower(r.Body), qLower) {
						matched = true
						break
					}
				}
			}
			if matched {
				res.InternalComments = append(res.InternalComments, c)
			}
		}
	}

	if rec.Kind == KindDocs {
		curBytes, _, err := store.ReadBytes(rec.ID)
		if err != nil {
			return nil, err
		}
		snap, err := ParseDocxSnapshot(curBytes)
		if err != nil {
			return nil, err
		}
		res.TotalParagraphs = len(snap.Paragraphs)

		if paraStart > 0 {
			if paraEnd < paraStart {
				paraEnd = paraStart
			}
			for _, p := range snap.Paragraphs {
				if p.Index >= paraStart && p.Index <= paraEnd {
					res.Paragraphs = append(res.Paragraphs, p)
				}
			}
		} else if qLower != "" {
			matchedIdx := map[int]bool{}
			for i, p := range snap.Paragraphs {
				if strings.Contains(strings.ToLower(p.Text), qLower) {
					matchedIdx[i] = true
					if i > 0 {
						matchedIdx[i-1] = true
					}
					if i+1 < len(snap.Paragraphs) {
						matchedIdx[i+1] = true
					}
				}
			}
			indices := make([]int, 0, len(matchedIdx))
			for idx := range matchedIdx {
				indices = append(indices, idx)
			}
			sort.Ints(indices)
			for _, idx := range indices {
				res.Paragraphs = append(res.Paragraphs, snap.Paragraphs[idx])
				if len(res.Paragraphs) >= 30 {
					break
				}
			}
		}

		if includeDocxComments || qLower != "" {
			for _, c := range snap.Comments {
				if qLower == "" {
					res.DocxComments = append(res.DocxComments, c)
				} else if strings.Contains(strings.ToLower(c.Text+" "+c.AnchorQuote+" "+c.Author), qLower) {
					res.DocxComments = append(res.DocxComments, c)
				}
			}
		}
	}

	return res, nil
}
