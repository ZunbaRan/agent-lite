// Package refs is the bidirectional reference graph between Agent Lite's
// objects: sessions, messages, projects, files, wiki pages, todos, notes and
// bots. Objects are named by lite://<kind>/<id> URIs. In message text a
// reference reads @[Label](lite://kind/id).
package refs

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is what a reference points at.
type Kind string

// The core kinds.
const (
	KindSession Kind = "session"
	KindMessage Kind = "message"
	KindProject Kind = "project"
	KindFile    Kind = "file"
	KindWiki    Kind = "wiki"
	KindTodo    Kind = "todo"
	KindNote    Kind = "note"
	KindBot     Kind = "bot"
)

var kinds = []Kind{KindSession, KindMessage, KindProject, KindFile, KindWiki, KindTodo, KindNote, KindBot}

// Kinds lists the core kinds.
func Kinds() []Kind { return slices.Clone(kinds) }

const (
	scheme     = "lite://"
	maxIDBytes = 1024
	maxLabel   = 200 // runes
)

// ErrInvalidRef is wrapped by every parse and validation error.
var ErrInvalidRef = errors.New("refs: invalid reference")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRef, fmt.Sprintf(format, args...))
}

// Ref names one object. ID is unescaped and may contain slashes (a file path, a
// wiki page). Make one with New or Parse; the zero Ref is not valid.
type Ref struct {
	Kind Kind
	ID   string
}

// New makes a validated Ref.
func New(kind Kind, id string) (Ref, error) {
	r := Ref{Kind: kind, ID: id}
	if err := r.Validate(); err != nil {
		return Ref{}, err
	}
	return r, nil
}

// MessageRef names a message. Message IDs are only unique within a session, so
// the ID is "<session>/<message>".
func MessageRef(sessionID, messageID string) (Ref, error) {
	if sessionID == "" || strings.Contains(sessionID, "/") || messageID == "" {
		return Ref{}, invalid("a message needs a session ID without slashes and a message ID")
	}
	return New(KindMessage, sessionID+"/"+messageID)
}

// Validate checks the kind and the ID.
func (r Ref) Validate() error {
	if !slices.Contains(kinds, r.Kind) {
		return invalid("unknown kind %q", r.Kind)
	}
	switch {
	case strings.TrimSpace(r.ID) == "":
		return invalid("%s reference without an ID", r.Kind)
	case r.ID != strings.TrimSpace(r.ID):
		return invalid("ID has surrounding spaces")
	case len(r.ID) > maxIDBytes:
		return invalid("ID is longer than %d bytes", maxIDBytes)
	case !utf8.ValidString(r.ID):
		return invalid("ID is not valid UTF-8")
	case strings.ContainsFunc(r.ID, unicode.IsControl):
		return invalid("ID contains control characters")
	}
	for i, seg := range strings.Split(r.ID, "/") {
		if seg == "." || seg == ".." {
			return invalid("ID contains a %q segment", seg)
		}
		if seg == "" && !(i == 0 && r.Kind == KindFile) { // an absolute file path
			return invalid("ID contains an empty segment")
		}
	}
	return nil
}

// String is the canonical URI: equal refs have equal strings.
func (r Ref) String() string {
	segs := strings.Split(r.ID, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	return scheme + string(r.Kind) + "/" + strings.Join(segs, "/")
}

// Parse reads a lite:// URI. Scheme and kind ignore case; the ID does not.
func Parse(uri string) (Ref, error) {
	uri = strings.TrimSpace(uri)
	if len(uri) < len(scheme) || !strings.EqualFold(uri[:len(scheme)], scheme) {
		return Ref{}, invalid("%q does not start with %s", clip(uri, 80), scheme)
	}
	kind, id, ok := strings.Cut(uri[len(scheme):], "/")
	if !ok {
		return Ref{}, invalid("%q has no ID", clip(uri, 80))
	}
	if strings.ContainsAny(id, "?#") {
		return Ref{}, invalid("queries and fragments are not allowed; escape ? and # in IDs")
	}
	id, err := url.PathUnescape(id)
	if err != nil {
		return Ref{}, invalid("bad escape in %q", clip(uri, 80))
	}
	return New(Kind(strings.ToLower(kind)), id)
}

// Mention is one @[Label](lite://kind/id) in a text. Start and End are byte
// offsets.
type Mention struct {
	Label      string
	Ref        Ref
	Start, End int
}

// The label may escape brackets and backslashes with a backslash.
var mentionRE = regexp.MustCompile(`@\[((?:\\.|[^\[\]\\\n])*)\]\(((?i:lite)://[^\s()<>]+)\)`)

var (
	labelEscaper   = strings.NewReplacer(`\`, `\\`, `[`, `\[`, `]`, `\]`)
	labelUnescaper = regexp.MustCompile(`\\(.)`)
)

// ExtractMentions finds the valid mentions in text, in order. Malformed ones
// are plain text.
func ExtractMentions(text string) []Mention {
	var out []Mention
	for _, m := range mentionRE.FindAllStringSubmatchIndex(text, -1) {
		ref, err := Parse(text[m[4]:m[5]])
		if err != nil {
			continue
		}
		label := labelUnescaper.ReplaceAllString(text[m[2]:m[3]], "$1")
		out = append(out, Mention{Label: cleanLabel(label), Ref: ref, Start: m[0], End: m[1]})
	}
	return out
}

// FormatMention writes the mention that ExtractMentions reads back.
func FormatMention(label string, r Ref) string {
	label = cleanLabel(label)
	if label == "" {
		label = clip(r.ID, 60)
	}
	return "@[" + labelEscaper.Replace(label) + "](" + r.String() + ")"
}

func cleanLabel(s string) string {
	return clip(strings.Join(strings.Fields(s), " "), maxLabel)
}

func clip(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return string([]rune(s)[:maxRunes]) + "…"
}
