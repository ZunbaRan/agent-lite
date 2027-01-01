package artifact

import (
	"strings"
	"unicode/utf8"
)

// MaxDiffBytes allows remote clients to skip oversized downloads.
const MaxDiffBytes = maxDiffBytes

// DiffText compares two in-memory revisions from a remote project, using
// the same limits and patch format as DiffRevisions without a local store.
func DiffText(from, to, before, after string) (string, error) {
	if from == "" || to == "" {
		return "", ErrInvalid
	}
	for _, text := range []string{before, after} {
		if !diffable(text) {
			return "", ErrTooLarge
		}
		if !utf8.ValidString(text) || strings.IndexByte(text, 0) >= 0 {
			return "", ErrInvalid
		}
	}
	if before == after {
		return "", nil
	}
	return unified(from, to, lineEdits(lines(before), lines(after))), nil
}
