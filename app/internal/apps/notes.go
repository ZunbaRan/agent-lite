package apps

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// Note is a short text.
type Note struct {
	ID      string    `json:"id"`
	Text    string    `json:"text"`
	Tags    []string  `json:"tags,omitempty"`
	Created time.Time `json:"created"`
}

// Title is the note's first line, shortened.
func (n Note) Title() string {
	line, _, _ := strings.Cut(strings.TrimSpace(n.Text), "\n")
	return Shorten(line, 60)
}

// Notes is the note list.
type Notes struct {
	d     *Data
	dir   *store.Dir
	mu    sync.Mutex
	items []Note
}

func openNotes(d *Data, dir *store.Dir) (*Notes, error) {
	n := &Notes{d: d, dir: dir}
	return n, dir.Load("notes.json", &n.items)
}

// Add saves a note and returns it with an undo.
func (n *Notes) Add(text string, tags []string) (Note, func(), error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Note{}, nil, fmt.Errorf("text must not be empty")
	}
	note := Note{ID: NewID("n"), Text: text, Tags: tags, Created: n.d.Now()}
	n.mu.Lock()
	n.items = append(n.items, note)
	err := n.dir.Save("notes.json", n.items)
	n.mu.Unlock()
	if err != nil {
		return Note{}, nil, err
	}
	n.d.changed("note")
	return note, func() { n.Delete([]string{note.ID}) }, nil
}

// Recent returns notes newest first, matching query (all words, any case)
// when it is not empty.
func (n *Notes) Recent(query string, limit int) []Note {
	n.mu.Lock()
	all := slices.Clone(n.items)
	n.mu.Unlock()
	slices.SortFunc(all, func(a, b Note) int { return b.Created.Compare(a.Created) })
	var out []Note
	for _, x := range all {
		if Matches(x.Text+" "+strings.Join(x.Tags, " "), query) {
			out = append(out, x)
			if limit > 0 && len(out) == limit {
				break
			}
		}
	}
	return out
}

// Get returns one note.
func (n *Notes) Get(id string) (Note, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, x := range n.items {
		if x.ID == id {
			return x, true
		}
	}
	return Note{}, false
}

// Update replaces a note's text in place and persists it.
func (n *Notes) Update(id, text string) (Note, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Note{}, fmt.Errorf("text must not be empty")
	}
	n.mu.Lock()
	idx := -1
	for i, x := range n.items {
		if x.ID == id {
			idx = i
			break
		}
	}
	if idx < 0 {
		n.mu.Unlock()
		return Note{}, fmt.Errorf("note %q not found", id)
	}
	n.items[idx].Text = text
	updated := n.items[idx]
	err := n.dir.Save("notes.json", n.items)
	n.mu.Unlock()
	if err != nil {
		return Note{}, err
	}
	n.d.changed("note")
	return updated, nil
}

// Delete removes notes and returns them with an undo.
func (n *Notes) Delete(ids []string) ([]Note, func(), error) {
	n.mu.Lock()
	var kept, removed []Note
	for _, x := range n.items {
		if contains(ids, x.ID) {
			removed = append(removed, x)
		} else {
			kept = append(kept, x)
		}
	}
	n.items = kept
	err := n.dir.Save("notes.json", n.items)
	n.mu.Unlock()
	if len(removed) > 0 {
		n.d.changed("note")
	}
	return removed, func() {
		n.mu.Lock()
		n.items = append(n.items, removed...)
		_ = n.dir.Save("notes.json", n.items)
		n.mu.Unlock()
		n.d.changed("note")
	}, err
}

// Summary is short state text for the agent.
func (n *Notes) Summary() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return fmt.Sprintf("%d notes", len(n.items))
}

// Matches reports whether every word of query is in text, ignoring case.
func Matches(text, query string) bool {
	text = strings.ToLower(text)
	for _, w := range strings.Fields(strings.ToLower(query)) {
		if !strings.Contains(text, w) {
			return false
		}
	}
	return true
}

// Shorten cuts s to n runes with an ellipsis.
func Shorten(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
