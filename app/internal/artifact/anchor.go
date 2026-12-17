package artifact

import (
	"database/sql"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"agentlite/internal/artifact/formats"
)

// Conversions return -1 for an invalid offset, including a split encoded rune.
func ByteToRuneOffset(s string, offset int) int {
	if offset < 0 || offset > len(s) || offset < len(s) && !utf8.RuneStart(s[offset]) {
		return -1
	}
	return utf8.RuneCountInString(s[:offset])
}
func RuneToByteOffset(s string, offset int) int {
	if offset < 0 {
		return -1
	}
	for i := range s {
		if offset == 0 {
			return i
		}
		offset--
	}
	if offset == 0 {
		return len(s)
	}
	return -1
}

func ByteToUTF16Offset(s string, offset int) int {
	if ByteToRuneOffset(s, offset) < 0 {
		return -1
	}
	n := 0
	for _, r := range s[:offset] {
		n++
		if r > 0xffff {
			n++
		}
	}
	return n
}
func UTF16ToByteOffset(s string, offset int) int {
	for i, r := range s {
		if offset == 0 {
			return i
		}
		if offset < 0 {
			return -1
		}
		offset--
		if r > 0xffff {
			offset--
		}
	}
	if offset == 0 {
		return len(s)
	}
	return -1
}

type DiffLineRange struct{ Start, End int }

func DiffRangeToLines(r DiffLineRange) (int, int) {
	if r.Start < 0 || r.End < r.Start || r.End == math.MaxInt {
		return 0, 0
	}
	return r.Start + 1, r.End + 1
}
func LinesToDiffRange(start, end int) DiffLineRange {
	if start < 1 || end < start {
		return DiffLineRange{-1, -1}
	}
	return DiffLineRange{start - 1, end - 1}
}

func (s *Service) MigrateAnchors(artifactID, oldRevisionID, newRevisionID string) error {
	return s.store.write(func(tx *sql.Tx) error {
		old, err := revision(tx, artifactID, oldRevisionID)
		if err != nil {
			return err
		}
		next, err := revision(tx, artifactID, newRevisionID)
		if err != nil {
			return err
		}
		return s.migrate(tx, old, next)
	})
}

func (s *Service) migrate(tx *sql.Tx, old, next Revision) error {
	threads, err := collect(tx, scanJSON[Thread], "SELECT body FROM threads WHERE artifact=? AND revision=?", old.ArtifactID, old.ID)
	if err != nil || len(threads) == 0 || old.ID == next.ID {
		return err
	}
	var mapping *lineMap
	var cells func(Anchor) bool
	var needsText, needsSheet bool
	for _, t := range threads {
		switch t.Anchor.Type {
		case "text", "lines", "diff":
			needsText = true
		case "spreadsheet":
			needsSheet = true
		}
	}
	if (needsText || needsSheet) && old.BlobHash != next.BlobHash && max(old.Size, next.Size) <= maxDiffBytes {
		a, err := s.Blobs.Read(old.BlobHash)
		if err != nil {
			return err
		}
		b, err := s.Blobs.Read(next.BlobHash)
		if err != nil {
			return err
		}
		if utf8.Valid(a) && utf8.Valid(b) && diffable(string(a)) && diffable(string(b)) {
			if needsText {
				mapping = newLineMap(string(a), string(b))
			}
			if needsSheet {
				cells = stableCSVCells(a, b)
			}
		}
	}
	for _, t := range threads {
		if t.Anchor.State != Attached {
			continue
		}
		attached := old.BlobHash == next.BlobHash
		if !attached {
			switch t.Anchor.Type {
			case "text", "lines", "diff":
				attached = mapping != nil && mapping.move(&t.Anchor)
			case "spreadsheet":
				attached = cells != nil && cells(t.Anchor)
			}
		}
		if attached {
			t.RevisionID = next.ID
		} else {
			t.Anchor.State = Outdated
		} // Retain old revision and coordinates.
		if err = saveThread(tx, t); err != nil {
			return err
		}
	}
	return nil
}

// Never relocate a structural anchor by searching for its quote. Only
// carry a CSV coordinate forward if the header and the entire unique
// logical record still occupy their original positions.
func stableCSVCells(before, after []byte) func(Anchor) bool {
	a, err := formats.ParseCSV(before)
	if err != nil {
		return nil
	}
	b, err := formats.ParseCSV(after)
	if err != nil || len(a.Rows) == 0 || len(b.Rows) == 0 || !slices.Equal(a.Rows[0], b.Rows[0]) {
		return nil
	}
	unique := func(rows [][]string) []bool {
		found := map[string]int{}
		ok := make([]bool, len(rows))
		for i, row := range rows {
			var key strings.Builder
			for _, s := range row {
				key.WriteString(strconv.Itoa(len(s)))
				key.WriteByte(':')
				key.WriteString(s)
			}
			if j, exists := found[key.String()]; exists {
				ok[j] = false
			} else {
				found[key.String()] = i
				ok[i] = true
			}
		}
		return ok
	}
	ua, ub := unique(a.Rows), unique(b.Rows)
	header := a.Rows[0]
	names := map[string]int{}
	for _, name := range header {
		names[name]++
	}
	oldRows, newRows := a.Rows, b.Rows
	return func(anchor Anchor) bool {
		ref, _ := anchor.Data["cellRange"].(string)
		if anchor.Data["sheet"] != "Sheet1" || len(ref) > 10 || anchor.Quote == "" {
			return false
		}
		col := 0
		for len(ref) > 0 && ref[0] >= 'A' && ref[0] <= 'Z' {
			col = col*26 + int(ref[0]-'A') + 1
			ref = ref[1:]
		}
		row, err := strconv.Atoi(ref)
		if err != nil || row < 1 || row > min(len(ua), len(ub)) || !ua[row-1] || !ub[row-1] {
			return false
		}
		record := oldRows[row-1]
		return col > 0 && col <= min(len(header), len(record)) && header[col-1] != "" && names[header[col-1]] == 1 && record[col-1] == anchor.Quote && slices.Equal(record, newRows[row-1])
	}
}

type lineMap struct {
	old, next string
	from, to  []int // byte positions including an end sentinel
	mapped    map[int]int
}

func newLineMap(old, next string) *lineMap {
	offsets := func(lines []string) []int {
		out := make([]int, len(lines)+1)
		for i, l := range lines {
			out[i+1] = out[i] + len(l)
		}
		return out
	}
	a, b := lines(old), lines(next)
	m := &lineMap{old, next, offsets(a), offsets(b), map[int]int{}}
	i, j := 0, 0
	for _, e := range lineEdits(a, b) {
		if e.op == ' ' {
			m.mapped[i] = j
		}
		if e.op != '+' {
			i++
		}
		if e.op != '-' {
			j++
		}
	}
	return m
}

func coord(v any) int {
	switch n := v.(type) {
	case float64:
		if n >= 0 && n <= maxDiffBytes && n == math.Trunc(n) {
			return int(n)
		}
	case int:
		return n
	}
	return -1
}

func lineAt(offsets []int, pos int) int {
	return sort.Search(len(offsets), func(i int) bool { return offsets[i] > pos }) - 1
}

// uniqueMatch counts overlapping occurrences, including context. A repeated
// quote at the old offset alone is not evidence of identity.
func uniqueMatch(text, quote, prefix, suffix string) int {
	if quote == "" {
		return -1
	}
	needle := prefix + quote + suffix
	i := strings.Index(text, needle)
	if i < 0 || strings.Contains(text[i+1:], needle) {
		return -1
	}
	return i + len(prefix)
}

func (m *lineMap) move(a *Anchor) bool {
	start, end := coord(a.Data["start"]), coord(a.Data["end"])
	first, last := coord(a.Data["startLine"]), coord(a.Data["endLine"])
	lineRange := first > 0
	// When both are present the bytes delimit a selection inside the
	// displayed line range. Only derive offsets for whole-line anchors.
	if lineRange && start < 0 {
		if last < 0 {
			last = first
		}
		if last < first || last >= len(m.from) {
			return false
		}
		start, end = m.from[first-1], m.from[last]
		if end > start && m.old[end-1] == '\n' {
			end--
		}
	}
	quote := a.Quote
	if start < 0 {
		start = uniqueMatch(m.old, quote, a.Prefix, a.Suffix)
		if start < 0 {
			return false
		}
		end = start + len(quote)
	}
	if end < 0 {
		end = start + len(quote)
	}
	if start >= end || end > len(m.old) || ByteToRuneOffset(m.old, start) < 0 || ByteToRuneOffset(m.old, end) < 0 {
		return false
	}
	if quote == "" {
		quote = m.old[start:end]
	}
	if m.old[start:end] != quote {
		return false
	}
	i, j := lineAt(m.from, start), lineAt(m.from, end-1)
	target := -1
	// Exact offset wins only if the selected text is unambiguous.
	if start+len(quote) <= len(m.next) && m.next[start:start+len(quote)] == quote &&
		uniqueMatch(m.next, quote, "", "") == start && uniqueMatch(m.old, quote, "", "") == start {
		target = start
	}
	// Unchanged whole lines can disambiguate repeated short selections.
	if mapped, ok := m.mapped[i]; target < 0 && ok {
		continuous := true
		for k := i + 1; k <= j; k++ {
			if v, ok := m.mapped[k]; !ok || v != mapped+k-i {
				continuous = false
				break
			}
		}
		// The last line may lack a newline. Don't mistake that for a
		// distinguishing feature of an otherwise repeated line.
		span := strings.TrimRight(m.old[m.from[i]:m.from[j+1]], "\r\n")
		if continuous && uniqueMatch(m.next, span, "", "") == m.to[mapped] && uniqueMatch(m.old, span, "", "") == m.from[i] {
			target = m.to[mapped] + start - m.from[i]
		}
	}
	if target < 0 {
		if uniqueMatch(m.old, quote, a.Prefix, a.Suffix) != start {
			return false
		}
		target = uniqueMatch(m.next, quote, a.Prefix, a.Suffix)
	}
	if target < 0 {
		return false
	}
	if a.Data == nil {
		a.Data = map[string]any{}
	}
	a.Data["start"], a.Data["end"] = target, target+len(quote)
	if lineRange {
		a.Data["startLine"] = lineAt(m.to, target) + 1
		a.Data["endLine"] = lineAt(m.to, target+len(quote)-1) + 1
	}
	a.Quote = quote
	return true
}
