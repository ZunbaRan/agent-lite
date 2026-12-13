package apps

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"agentlite/internal/store"
)

// ClipKind is what a clipboard item holds.
type ClipKind string

const (
	ClipText  ClipKind = "text"
	ClipLink  ClipKind = "link"
	ClipImage ClipKind = "image"
	ClipFile  ClipKind = "file"
)

// Clip is one item of the clipboard history.
type Clip struct {
	ID      string    `json:"id"`
	Kind    ClipKind  `json:"kind"`
	Text    string    `json:"text,omitempty"`  // text and links
	Files   []string  `json:"files,omitempty"` // file paths (not the files)
	Image   string    `json:"image,omitempty"` // PNG file name in clips/
	W       int       `json:"w,omitempty"`
	H       int       `json:"h,omitempty"`
	Source  string    `json:"source,omitempty"` // bundle ID of the app it came from
	Pinned  bool      `json:"pinned,omitempty"`
	Created time.Time `json:"created"`
	Used    time.Time `json:"used"` // last copied, here or in another app
	Hash    string    `json:"hash"`
}

// Preview is a one-line description of the clip.
func (c Clip) Preview() string {
	switch c.Kind {
	case ClipImage:
		return fmt.Sprintf("Image %d×%d", c.W, c.H)
	case ClipFile:
		if len(c.Files) == 1 {
			return filepath.Base(c.Files[0])
		}
		return fmt.Sprintf("%d files", len(c.Files))
	}
	s := strings.Join(strings.Fields(c.Text), " ")
	return Shorten(s, 80)
}

// Lines counts non-empty lines of a text clip.
func (c Clip) Lines() int {
	n := 0
	for _, l := range strings.Split(c.Text, "\n") {
		if strings.TrimSpace(l) != "" {
			n++
		}
	}
	return n
}

// History limits.
const (
	ClipMaxItems = 500
	ClipMaxAge   = 30 * 24 * time.Hour
	ClipMaxText  = 200_000 // bytes kept of one text item
)

// Clips is the clipboard history.
type Clips struct {
	d      *Data
	dir    *store.Dir
	imgDir string
	mu     sync.Mutex
	items  []Clip // newest first
}

func openClips(d *Data, dir *store.Dir) (*Clips, error) {
	img, err := dir.Sub("clips")
	if err != nil {
		return nil, err
	}
	c := &Clips{d: d, dir: dir, imgDir: img}
	return c, dir.Load("clipboard.json", &c.items)
}

func (c *Clips) saveLocked() error { return c.dir.Save("clipboard.json", c.items) }

// ImagePath is where a clip's image is stored.
func (c *Clips) ImagePath(clip Clip) string {
	if clip.Image == "" {
		return ""
	}
	return filepath.Join(c.imgDir, clip.Image)
}

// Captured is what the watcher read from the clipboard.
type Captured struct {
	Text   string
	Files  []string
	PNG    []byte
	W, H   int
	Source string
}

// KindOf classifies text: a single URL is a link.
func KindOf(text string) ClipKind {
	t := strings.TrimSpace(text)
	if !strings.ContainsAny(t, " \n\t") {
		if u, err := url.Parse(t); err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			return ClipLink
		}
	}
	return ClipText
}

// Add records a capture. Copying something already in the history moves it
// to the top. It returns the clip and whether it is new.
func (c *Clips) Add(in Captured) (Clip, bool, error) {
	now := c.d.Now()
	clip := Clip{Source: in.Source, Created: now, Used: now}
	h := sha256.New()
	switch {
	case len(in.Files) > 0:
		clip.Kind, clip.Files = ClipFile, in.Files
		h.Write([]byte("files\x00" + strings.Join(in.Files, "\x00")))
	case len(in.PNG) > 0:
		clip.Kind, clip.W, clip.H = ClipImage, in.W, in.H
		h.Write([]byte("image\x00"))
		h.Write(in.PNG)
	case strings.TrimSpace(in.Text) != "":
		text := truncateUTF8Bytes(in.Text, ClipMaxText)
		clip.Kind, clip.Text = KindOf(text), text
		h.Write([]byte("text\x00" + text))
	default:
		return Clip{}, false, fmt.Errorf("nothing to keep")
	}
	clip.Hash = hex.EncodeToString(h.Sum(nil))[:24]

	c.mu.Lock()
	defer c.mu.Unlock()
	for i, x := range c.items {
		if x.Hash == clip.Hash {
			x.Used = now
			if in.Source != "" {
				x.Source = in.Source
			}
			c.items = append([]Clip{x}, slices.Delete(slices.Clone(c.items), i, i+1)...)
			err := c.saveLocked()
			go c.d.changed("clip")
			return x, false, err
		}
	}
	clip.ID = NewID("c")
	if clip.Kind == ClipImage {
		clip.Image = clip.ID + ".png"
		if err := store.WriteAtomic(filepath.Join(c.imgDir, clip.Image), in.PNG); err != nil {
			return Clip{}, false, err
		}
	}
	c.items = append([]Clip{clip}, c.items...)
	c.pruneLocked(now)
	err := c.saveLocked()
	go c.d.changed("clip")
	return clip, true, err
}

func (c *Clips) pruneLocked(now time.Time) {
	var kept []Clip
	n := 0
	for _, x := range c.items {
		keep := x.Pinned || (n < ClipMaxItems && now.Sub(x.Used) <= ClipMaxAge)
		if keep {
			kept = append(kept, x)
			if !x.Pinned {
				n++
			}
		} else if x.Image != "" {
			os.Remove(filepath.Join(c.imgDir, x.Image))
		}
	}
	c.items = kept
}

// ClipFilter narrows the history.
type ClipFilter string

const (
	ClipAll    ClipFilter = "all"
	ClipPinned ClipFilter = "pinned"
)

// Search returns clips newest first that match query (every word) and
// filter: "all", "pinned", or a kind.
func (c *Clips) Search(query string, filter ClipFilter, limit int) []Clip {
	c.mu.Lock()
	all := slices.Clone(c.items)
	c.mu.Unlock()
	var out []Clip
	for _, x := range all {
		switch filter {
		case "", ClipAll:
		case ClipPinned:
			if !x.Pinned {
				continue
			}
		default:
			if string(x.Kind) != string(filter) {
				continue
			}
		}
		hay := x.Text + " " + strings.Join(x.Files, " ")
		if x.Kind == ClipImage {
			hay += " image picture screenshot 图片"
		}
		if !Matches(hay, query) {
			continue
		}
		out = append(out, x)
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}

// Latest returns the newest clip.
func (c *Clips) Latest() (Clip, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) == 0 {
		return Clip{}, false
	}
	return c.items[0], true
}

// Get returns one clip.
func (c *Clips) Get(id string) (Clip, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.items {
		if x.ID == id {
			return x, true
		}
	}
	return Clip{}, false
}

// SetPinned pins or unpins a clip.
func (c *Clips) SetPinned(id string, pinned bool) bool {
	c.mu.Lock()
	ok := false
	for i := range c.items {
		if c.items[i].ID == id {
			c.items[i].Pinned, ok = pinned, true
		}
	}
	if ok {
		_ = c.saveLocked()
	}
	c.mu.Unlock()
	if ok {
		c.d.changed("clip")
	}
	return ok
}

// Delete removes clips (and any associated PNG files on disk) and returns an undo.
func (c *Clips) Delete(ids []string) ([]Clip, func()) {
	c.mu.Lock()
	var kept, removed []Clip
	savedPNGs := map[string][]byte{}
	for _, x := range c.items {
		if contains(ids, x.ID) {
			removed = append(removed, x)
			if x.Image != "" && c.imgDir != "" {
				imgPath := filepath.Join(c.imgDir, x.Image)
				if b, err := os.ReadFile(imgPath); err == nil {
					savedPNGs[x.Image] = b
				}
				_ = os.Remove(imgPath)
			}
		} else {
			kept = append(kept, x)
		}
	}
	c.items = kept
	_ = c.saveLocked()
	c.mu.Unlock()
	if len(removed) > 0 {
		c.d.changed("clip")
	}
	return removed, func() {
		c.mu.Lock()
		for name, b := range savedPNGs {
			if c.imgDir != "" && len(b) > 0 {
				_ = store.WriteAtomic(filepath.Join(c.imgDir, name), b)
			}
		}
		c.items = append(c.items, removed...)
		slices.SortFunc(c.items, func(a, b Clip) int { return b.Used.Compare(a.Used) })
		_ = c.saveLocked()
		c.mu.Unlock()
		c.d.changed("clip")
	}
}

// Clear removes every clip that is not pinned, with its image.
func (c *Clips) Clear() int {
	c.mu.Lock()
	var kept []Clip
	n := 0
	for _, x := range c.items {
		if x.Pinned {
			kept = append(kept, x)
			continue
		}
		n++
		if x.Image != "" {
			os.Remove(filepath.Join(c.imgDir, x.Image))
		}
	}
	c.items = kept
	_ = c.saveLocked()
	c.mu.Unlock()
	c.d.changed("clip")
	return n
}

// Count returns how many clips there are.
func (c *Clips) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

// Summary is short state text for the agent. It never includes contents.
func (c *Clips) Summary() string {
	return fmt.Sprintf("%d items in clipboard history", c.Count())
}

// Foreign reports whether text is mostly in another script than the
// interface language: Han text for an English UI, Latin text for a Chinese
// one. It decides the "Translate copied text" chip.
func Foreign(text string, uiChinese bool) bool {
	han, latin := 0, 0
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			han++
		case unicode.IsLetter(r) && r < 0x250:
			latin++
		}
	}
	if han+latin < 4 {
		return false
	}
	if uiChinese {
		return latin > 3*han
	}
	return han > latin/3
}
