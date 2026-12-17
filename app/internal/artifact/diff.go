package artifact

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

const maxDiffBytes = 8 << 20
const maxDiffLines = 200000

type lineEdit struct {
	op   byte
	text string
}

func lines(text string) []string {
	parts := strings.SplitAfter(text, "\n")
	if parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}

// lineEdits trims equal ends, then reconstructs the longest common
// subsequence. For very large changes the middle is one replacement,
// avoiding quadratic memory or time while still producing a valid patch.
func lineEdits(a, b []string) []lineEdit {
	out := make([]lineEdit, 0, len(a)+len(b))
	for len(a) > 0 && len(b) > 0 && a[0] == b[0] {
		out = append(out, lineEdit{' ', a[0]})
		a, b = a[1:], b[1:]
	}
	end := 0
	for end < min(len(a), len(b)) && a[len(a)-1-end] == b[len(b)-1-end] {
		end++
	}
	tail := a[len(a)-end:]
	a, b = a[:len(a)-end], b[:len(b)-end]
	width := len(b) + 1
	var dp []uint32
	if int64(len(a)+1)*int64(width) <= 4<<20 {
		dp = make([]uint32, (len(a)+1)*width)
		for i := len(a) - 1; i >= 0; i-- {
			for j := len(b) - 1; j >= 0; j-- {
				k := i*width + j
				if a[i] == b[j] {
					dp[k] = 1 + dp[k+width+1]
				} else {
					dp[k] = max(dp[k+1], dp[k+width])
				}
			}
		}
	}
	for i, j := 0, 0; i < len(a) || j < len(b); {
		k := i*width + j
		switch {
		case i < len(a) && j < len(b) && a[i] == b[j]:
			out = append(out, lineEdit{' ', a[i]})
			i++
			j++
		case i < len(a) && (j == len(b) || dp == nil || dp[k+width] >= dp[k+1]):
			out = append(out, lineEdit{'-', a[i]})
			i++
		default:
			out = append(out, lineEdit{'+', b[j]})
			j++
		}
	}
	for _, l := range tail {
		out = append(out, lineEdit{' ', l})
	}
	return out
}

func diffable(s string) bool { return len(s) <= maxDiffBytes && strings.Count(s, "\n") < maxDiffLines }

func (s *Service) DiffRevisions(id, from, to string) (string, error) {
	if from == "" || to == "" {
		return "", ErrInvalid
	}
	read := func(rev string) (string, error) {
		r, err := revision(s.store.db, id, rev)
		if err != nil {
			return "", err
		}
		if r.Size > maxDiffBytes {
			return "", ErrTooLarge
		}
		data, err := s.Blobs.Read(r.BlobHash)
		if err != nil {
			return "", err
		}
		text := string(data)
		if !diffable(text) {
			return "", ErrTooLarge
		}
		if !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
			return "", ErrInvalid
		}
		return text, nil
	}
	a, err := read(from)
	if err != nil {
		return "", err
	}
	b, err := read(to)
	if err != nil {
		return "", err
	}
	if a == b {
		return "", nil
	}
	return unified(from, to, lineEdits(lines(a), lines(b))), nil
}

func unified(from, to string, edits []lineEdit) string {
	var out strings.Builder
	fmt.Fprintf(&out, "--- a/%s\n+++ b/%s\n", from, to)
	old, newLine, prev := 1, 1, 0
	for i := 0; i < len(edits); {
		if edits[i].op == ' ' {
			i++
			continue
		}
		start, last := max(i-3, 0), i
		for i < len(edits) && i-last <= 7 {
			if edits[i].op != ' ' {
				last = i
			}
			i++
		}
		end := min(len(edits), last+4)
		old += start - prev
		newLine += start - prev
		left, right := 0, 0
		for _, e := range edits[start:end] {
			if e.op != '+' {
				left++
			}
			if e.op != '-' {
				right++
			}
		}
		pos := func(n, count int) int {
			if count == 0 {
				return n - 1
			}
			return n
		}
		fmt.Fprintf(&out, "@@ -%d,%d +%d,%d @@\n", pos(old, left), left, pos(newLine, right), right)
		for _, e := range edits[start:end] {
			out.WriteByte(e.op)
			out.WriteString(e.text)
			if !strings.HasSuffix(e.text, "\n") {
				out.WriteString("\n\\ No newline at end of file\n")
			}
		}
		old += left
		newLine += right
		prev = end
	}
	return out.String()
}
