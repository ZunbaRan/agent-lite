package project

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Three-way text merge. Two members who edit the same Markdown page from the
// same version usually change different parts of it; Merge3Text puts both
// changes together and reports a conflict only where they really collide.

// Labels of the conflict markers in the preview text.
const (
	mergeMarkOurs   = "<<<<<<< current"
	mergeMarkBase   = "||||||| base"
	mergeMarkSplit  = "======="
	mergeMarkTheirs = ">>>>>>> proposed"
)

// mergeMaxEdits bounds the line diff. Two texts further apart than this are
// treated as one large replacement, which can only make a merge report a
// conflict, never lose a line.
const mergeMaxEdits = 1000

// Merge3Text merges the changes base→ours and base→theirs line by line.
// Changes to different places, and identical changes made by both sides, are
// combined and clean is true. Where both sides changed the same place
// differently clean is false, and merged shows both versions between conflict
// markers: a preview, not something to save.
//
// As in diff3, changes to directly adjacent lines count as the same place.
func Merge3Text(base, ours, theirs string) (merged string, clean bool) {
	switch {
	case ours == theirs, theirs == base:
		return ours, true
	case ours == base:
		return theirs, true
	}
	b, bNL := splitMergeLines(base)
	o, oNL := splitMergeLines(ours)
	t, tNL := splitMergeLines(theirs)
	matchO, matchT := matchLines(b, o), matchLines(b, t)

	clean = true
	out := make([]string, 0, max(len(o), len(t)))
	i, io, it := 0, 0, 0
	for i < len(b) || io < len(o) || it < len(t) {
		if i < len(b) && matchO[i] == io && matchT[i] == it {
			out = append(out, b[i])
			i, io, it = i+1, io+1, it+1
			continue
		}
		// The changed region runs to the next line all three have in common.
		j := i
		for j < len(b) && (matchO[j] < 0 || matchT[j] < 0) {
			j++
		}
		jo, jt := len(o), len(t)
		if j < len(b) {
			jo, jt = matchO[j], matchT[j]
		}
		cb, co, ct := b[i:j], o[io:jo], t[it:jt]
		switch {
		case sameLines(co, ct), sameLines(ct, cb):
			out = append(out, co...)
		case sameLines(co, cb):
			out = append(out, ct...)
		default:
			clean = false
			out = append(out, mergeMarkOurs)
			out = append(out, co...)
			out = append(out, mergeMarkBase)
			out = append(out, cb...)
			out = append(out, mergeMarkSplit)
			out = append(out, ct...)
			out = append(out, mergeMarkTheirs)
		}
		i, io, it = j, jo, jt
	}
	merged = strings.Join(out, "\n")
	// The final newline is merged like a line of its own.
	nl := oNL
	if oNL == bNL {
		nl = tNL
	}
	if nl && len(out) > 0 {
		merged += "\n"
	}
	return merged, clean
}

// splitMergeLines splits s into lines without their "\n" and reports whether
// the last line was terminated. An empty text has no lines.
func splitMergeLines(s string) (lines []string, finalNewline bool) {
	if s == "" {
		return nil, true
	}
	finalNewline = strings.HasSuffix(s, "\n")
	return strings.Split(strings.TrimSuffix(s, "\n"), "\n"), finalNewline
}

func sameLines(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// matchLines returns, for every line of a, the index of the line of b it is
// paired with in a longest common subsequence, or -1. The indexes increase.
func matchLines(a, b []string) []int {
	match := make([]int, len(a))
	for i := range match {
		match[i] = -1
	}
	lo := 0
	for lo < len(a) && lo < len(b) && a[lo] == b[lo] {
		match[lo] = lo
		lo++
	}
	ea, eb := len(a), len(b)
	for ea > lo && eb > lo && a[ea-1] == b[eb-1] {
		ea, eb = ea-1, eb-1
		match[ea] = eb
	}
	for _, p := range myersPairs(a[lo:ea], b[lo:eb]) {
		match[lo+p[0]] = lo + p[1]
	}
	return match
}

// myersPairs runs Myers' greedy O(ND) diff and returns the pairs of equal
// lines on the shortest edit path, or nil when the texts differ by more than
// mergeMaxEdits lines.
func myersPairs(a, b []string) [][2]int {
	n, m := len(a), len(b)
	if n == 0 || m == 0 {
		return nil
	}
	limit := min(n+m, mergeMaxEdits)
	off := limit + 1
	v := make([]int, 2*limit+3)
	// trace[d] holds v[-d-1 .. d+1] as it was before round d.
	var trace [][]int
	found := -1
	for d := 0; d <= limit && found < 0; d++ {
		trace = append(trace, append([]int(nil), v[off-d-1:off+d+2]...))
		for k := -d; k <= d; k += 2 {
			var x int
			if k == -d || (k != d && v[off+k-1] < v[off+k+1]) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[off+k] = x
			if x >= n && y >= m {
				found = d
				break
			}
		}
	}
	if found < 0 {
		return nil
	}
	var pairs [][2]int
	x, y := n, m
	for d := found; d >= 0; d-- {
		at := func(k int) int { return trace[d][k+d+1] }
		k := x - y
		prevK := k - 1
		if k == -d || (k != d && at(k-1) < at(k+1)) {
			prevK = k + 1
		}
		prevX := at(prevK)
		prevY := prevX - prevK
		if d == 0 {
			prevX, prevY = 0, 0
		}
		for x > prevX && y > prevY {
			x, y = x-1, y-1
			pairs = append(pairs, [2]int{x, y})
		}
		x, y = prevX, prevY
	}
	return pairs
}

// ---------- The server's side ----------

// mergeMaxBytes bounds the texts the server keeps versions of and merges.
const mergeMaxBytes = 1 << 20

func isMarkdown(rel string) bool { return strings.HasSuffix(strings.ToLower(rel), ".md") }

func mergeableText(b []byte) bool {
	return len(b) <= mergeMaxBytes && utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// pageBytes gives a page the line discipline the store writes it with, so
// that a merge sees no difference where there is none.
func pageBytes(content string) []byte {
	return []byte(strings.TrimRight(content, "\n") + "\n")
}

// Versions of merged files are kept by content in <root>/_blobs/<sha256>,
// outside every project's shared tree. Keeping one is best effort: without
// the base version a stale write is a plain conflict, as it always was.

func (s *Shared) blobPath(sum string) string { return filepath.Join(s.root, "_blobs", sum) }

func (s *Shared) keepBlob(data []byte) {
	if !mergeableText(data) {
		return
	}
	p := s.blobPath(hashBytes(data))
	if _, err := os.Stat(p); err != nil {
		_ = writeFileAtomic(p, data)
	}
}

func (s *Shared) keepBlobOf(abs string) {
	if fi, err := os.Stat(abs); err != nil || !fi.Mode().IsRegular() || fi.Size() > mergeMaxBytes || !isMarkdown(abs) {
		return
	}
	if b, err := os.ReadFile(abs); err == nil {
		s.keepBlob(b)
	}
}

// mergeBase returns the version of a project's file with the given hash. The
// hash comes from the caller, so it must be one this very file has had.
func (s *Shared) mergeBase(pid, rel, sum string) ([]byte, bool) {
	sum = strings.ToLower(sum)
	if raw, err := hex.DecodeString(sum); err != nil || len(raw) != 32 {
		return nil, false
	}
	var one int
	if err := s.db.QueryRow(`SELECT 1 FROM project_changes WHERE project_id = ? AND path = ? AND sha256 = ? LIMIT 1`, pid, rel, sum).Scan(&one); err != nil {
		return nil, false
	}
	b, err := os.ReadFile(s.blobPath(sum))
	return b, err == nil && hashBytes(b) == sum
}

// dropBlobs deletes the versions only the given project has had.
func (s *Shared) dropBlobs(pid string) {
	rows, err := s.db.Query(`SELECT DISTINCT sha256 FROM project_changes WHERE project_id = ? AND sha256 <> ''
		AND sha256 NOT IN (SELECT sha256 FROM project_changes WHERE project_id <> ?)`, pid, pid)
	if err != nil {
		return
	}
	sums, err := scanIDs(rows)
	if err != nil {
		return
	}
	for _, sum := range sums {
		if raw, err := hex.DecodeString(sum); err == nil && len(raw) == 32 {
			_ = os.Remove(s.blobPath(sum))
		}
	}
}

// mergeWrite writes data to a file through put when the file is still the
// version expected names. A Markdown file that changed since is merged with
// the version the caller started from: changes to different places are saved
// together and the result says so. When both changed the same lines nothing
// is written; the caller's text is kept as a pending proposal that every
// member sees, and the ConflictError names it.
//
// The rules file is never merged: its owner decides on it as a whole.
func (s *Shared) mergeWrite(r projectRow, a Actor, role Role, rel, abs string, data []byte, expected string, put func([]byte) error) (WriteResult, error) {
	expected = strings.TrimSpace(expected)
	versioned := isMarkdown(rel) && rel != "AGENTS.md"
	write := func(content []byte) (WriteResult, error) {
		if versioned {
			s.keepBlobOf(abs)
		}
		if err := put(content); err != nil {
			return WriteResult{}, err
		}
		if versioned {
			s.keepBlobOf(abs)
		}
		return s.finish(r, a, rel)
	}

	stale := checkExpected(abs, rel, expected)
	if stale == nil {
		return write(data)
	}
	stale = s.conflict(r.id, stale)
	var ce *ConflictError
	if !errors.As(stale, &ce) || ce.CurrentHash == "" || !versioned || !mergeableText(data) {
		return WriteResult{}, stale
	}
	base, ok := s.mergeBase(r.id, rel, expected)
	if !ok {
		return WriteResult{}, stale
	}
	cur, err := os.ReadFile(abs)
	if err != nil || !mergeableText(cur) {
		return WriteResult{}, stale
	}
	merged, clean := Merge3Text(string(base), string(cur), string(data))
	if clean {
		res, err := write([]byte(merged))
		if err != nil {
			return WriteResult{}, err
		}
		res.Merged = true
		if saved, err := os.ReadFile(abs); err == nil {
			res.MergedContent = string(saved)
		}
		return res, nil
	}
	ce.ProposalID = s.proposeConflict(r, a, role, rel, string(data), strings.ToLower(expected), ce)
	return WriteResult{}, ce
}

// proposeConflict keeps content that could not be merged as a proposal and
// returns its ID, or "" when it cannot be kept. The same content sent again
// is the same proposal.
func (s *Shared) proposeConflict(r projectRow, a Actor, role Role, rel, content, baseHash string, ce *ConflictError) string {
	if rows, err := s.db.Query(`SELECT id FROM proposals WHERE project_id = ? AND author_uid = ? AND target = ? AND status = 'pending'`, r.id, a.UID, rel); err == nil {
		ids, _ := scanIDs(rows)
		for _, id := range ids {
			if p, err := s.loadProposal(r, id); err == nil && p.BaseHash == baseHash && p.Content == content {
				return p.ID
			}
		}
	}
	op := ProposalOpForPath(rel)
	if op == "" {
		op = OpWriteFile
	}
	who := ce.CurrentBy
	if who == "" {
		who = "another member"
	}
	p, err := s.addProposal(r, a, role, Proposal{
		Op: op, Path: rel, Content: content, BaseHash: baseHash,
		Note: "需要合并 · needs_merge: " + rel + " was changed by " + who + " at the same lines (current version " + ce.CurrentHash[:12] + ")",
	})
	if err != nil {
		return ""
	}
	return p.ID
}
