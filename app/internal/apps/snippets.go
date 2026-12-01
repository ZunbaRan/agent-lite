package apps

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// Snippet is a saved text the user pastes often. Placeholders in braces,
// as {name}, are asked for before copying.
type Snippet struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Text    string    `json:"text"`
	Uses    int       `json:"uses"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used"`
}

var rePlaceholder = regexp.MustCompile(`\{([^{}\n]{1,40})\}`)

// Fields lists the snippet's placeholders, in order, once each.
func (s Snippet) Fields() []string {
	var out []string
	for _, m := range rePlaceholder.FindAllStringSubmatch(s.Text, -1) {
		name := strings.TrimSpace(m[1])
		if name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// Fill replaces placeholders with values; missing ones stay as they are.
func (s Snippet) Fill(values map[string]string) string {
	return rePlaceholder.ReplaceAllStringFunc(s.Text, func(m string) string {
		name := strings.TrimSpace(m[1 : len(m)-1])
		if v, ok := values[name]; ok {
			return v
		}
		return m
	})
}

// Snippets is the snippet list.
type Snippets struct {
	d     *Data
	dir   *store.Dir
	mu    sync.Mutex
	items []Snippet
}

func openSnippets(d *Data, dir *store.Dir) (*Snippets, error) {
	s := &Snippets{d: d, dir: dir}
	return s, dir.Load("snippets.json", &s.items)
}

func (s *Snippets) saveLocked() error { return s.dir.Save("snippets.json", s.items) }

// Add saves a snippet. An empty title is taken from the text.
func (s *Snippets) Add(title, text string) (Snippet, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Snippet{}, fmt.Errorf("text must not be empty")
	}
	title = strings.TrimSpace(title)
	if title == "" {
		line, _, _ := strings.Cut(text, "\n")
		title = Shorten(line, 32)
	}
	sn := Snippet{ID: NewID("s"), Title: title, Text: text, Created: s.d.Now()}
	s.mu.Lock()
	s.items = append(s.items, sn)
	err := s.saveLocked()
	s.mu.Unlock()
	if err != nil {
		return Snippet{}, err
	}
	s.d.changed("snippet")
	return sn, nil
}

// Edit changes a snippet's title and text.
func (s *Snippets) Edit(id, title, text string) (Snippet, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Snippet{}, fmt.Errorf("text must not be empty")
	}
	s.mu.Lock()
	var out Snippet
	ok := false
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].Title, s.items[i].Text = strings.TrimSpace(title), text
			out, ok = s.items[i], true
		}
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	if !ok {
		return Snippet{}, fmt.Errorf("no snippet %q", id)
	}
	s.d.changed("snippet")
	return out, nil
}

// List returns snippets matching query, most used first.
func (s *Snippets) List(query string) []Snippet {
	s.mu.Lock()
	all := slices.Clone(s.items)
	s.mu.Unlock()
	var out []Snippet
	for _, x := range all {
		if Matches(x.Title+" "+x.Text, query) {
			out = append(out, x)
		}
	}
	slices.SortStableFunc(out, func(a, b Snippet) int {
		if a.Uses != b.Uses {
			return b.Uses - a.Uses
		}
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	return out
}

// Get returns one snippet.
func (s *Snippets) Get(id string) (Snippet, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.items {
		if x.ID == id {
			return x, true
		}
	}
	return Snippet{}, false
}

// Used counts a use.
func (s *Snippets) Used(id string) {
	now := s.d.Now()
	s.mu.Lock()
	for i := range s.items {
		if s.items[i].ID == id {
			s.items[i].Uses++
			s.items[i].Used = now
		}
	}
	_ = s.saveLocked()
	s.mu.Unlock()
	s.d.changed("snippet")
}

// Delete removes snippets and returns them with an undo.
func (s *Snippets) Delete(ids []string) ([]Snippet, func()) {
	s.mu.Lock()
	var kept, removed []Snippet
	for _, x := range s.items {
		if contains(ids, x.ID) {
			removed = append(removed, x)
		} else {
			kept = append(kept, x)
		}
	}
	s.items = kept
	_ = s.saveLocked()
	s.mu.Unlock()
	if len(removed) > 0 {
		s.d.changed("snippet")
	}
	return removed, func() {
		s.mu.Lock()
		s.items = append(s.items, removed...)
		_ = s.saveLocked()
		s.mu.Unlock()
		s.d.changed("snippet")
	}
}

// Summary is short state text for the agent.
func (s *Snippets) Summary() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fmt.Sprintf("%d snippets", len(s.items))
}
