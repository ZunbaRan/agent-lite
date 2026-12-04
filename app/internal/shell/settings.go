package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
	"agentlite/internal/theme"
)

// Settings are the user's choices, kept in settings.json.
type Settings struct {
	Model        string            `json:"model"`
	Thinking     string            `json:"thinking"`
	Language     string            `json:"language,omitempty"` // "zh" (default) or "en"
	Theme        string            `json:"theme,omitempty"`    // "paper", "dark", or "glass"
	Shortcut     string            `json:"shortcut"`
	Ball         bool              `json:"ball"`
	BallPos      *Point            `json:"ball_pos,omitempty"`    // top-left; nil = the bottom-right corner
	DockPos      *Point            `json:"dock_pos,omitempty"`    // dock dot top-left; nil = bottom-right beside ball
	Mode         string            `json:"mode"`                  // what the ball and tray open: "panel" or "lite"
	Arrange      string            `json:"arrange"`               // cards: "tidy", "stack", "group" or "free"
	CardGroups   map[string]string `json:"card_groups,omitempty"` // card ID → group the user moved it to
	CardSizes    map[string][2]int `json:"card_sizes,omitempty"`  // card ID → user-dragged [width, height]
	HiddenGroups []string          `json:"hidden_groups,omitempty"`
	Groups       []GroupDef        `json:"groups,omitempty"` // the groups, renamed or added in Manage
	AutoPiled    bool              `json:"auto_piled"`       // switched to By group once, at 8 cards
	LiteHinted   bool              `json:"lite_hinted"`      // the Lite hint showed once
	CardsLayer   string            `json:"cards_layer"`      // "bottom" (under your apps) or "floating"
	MakeRoom     bool              `json:"make_room"`        // cards move out of your apps' way
	ClipPaused   bool              `json:"clip_paused"`
	ClipResume   time.Time         `json:"clip_resume,omitzero"` // paused until then; zero = until resumed
	ClipExclude  []string          `json:"clip_exclude"`
	TodayBrief     bool              `json:"today_brief"`
	TodayReview    bool              `json:"today_review"`
	BriefShown     string            `json:"brief_shown,omitempty"` // the day the brief last showed, 2006-01-02
	DisabledSkills []string          `json:"disabled_skills,omitempty"`
	DisabledApps   []string          `json:"disabled_apps,omitempty"`
	SmartSuggest   *bool             `json:"smart_suggest,omitempty"` // nil = enabled (Layer 1 & Layer 2 LLM suggestions)
	RecentPrompts  []string          `json:"recent_prompts,omitempty"`
	TourSeen       bool              `json:"tour_seen,omitempty"` // proactive first-run guided demo dismissed/completed
	Onboarded      bool              `json:"onboarded"`
	// Usage counts, for the ranker's recent and discovery slots.
	Used   map[string]int `json:"used"`
	Recent []string       `json:"recent"`
}

// Point is a screen position.
type Point struct{ X, Y int }

// GroupDef is a group of cards: a name and a tone.
type GroupDef struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Tone string `json:"tone"` // "tomato", "mint", …
}

// defaultGroups are the groups before the user changes them.
var defaultGroups = []GroupDef{
	{"personal", "Personal", "tomato"},
	{"tools", "Tools", "mint"},
	{"agent", "Agent internals", "graph"},
}

// Modes, languages, and arrangements.
const (
	ModePanel = "panel"
	ModeLite  = "lite"
	LangZH    = "zh"
	LangEN    = "en"
)

var (
	Arranges  = []string{"tidy", "stack", "group", "free"}
	Languages = []string{LangZH, LangEN}
)

// Model choices.
var (
	Models    = []string{"deepseek-v4-flash", "deepseek-v4-pro"}
	Thinkings = []string{"off", "low", "medium", "high"}
)

// DefaultShortcut is Option-Shift-Space (plan §1.2); it opens the panel.
// LiteShortcut, Option-Space, opens Lite mode (PROTOTYPE_V3_DESIGN §3).
const (
	DefaultShortcut = "Alt+Shift+Space"
	LiteShortcut    = "Alt+Space"
)

// defaultExclude lists apps whose copies are never kept: password managers
// and Keychain Access. They also mark items concealed, which is checked
// first; this list covers those that do not.
var defaultExclude = []string{
	"com.apple.keychainaccess",
	"com.apple.Passwords",
	"com.1password.1password",
	"com.agilebits.onepassword7",
	"com.bitwarden.desktop",
	"com.lastpass.LastPass",
	"com.dashlane.dashlanephonefinal",
	"in.sinew.Enpass-Desktop",
	"org.keepassxc.keepassxc",
}

func defaultSettings() Settings {
	return Settings{
		Model: Models[0], Thinking: "low", Language: LangZH, Theme: theme.SkinPaper, Shortcut: DefaultShortcut, Ball: true, Mode: ModeLite, Arrange: "tidy", CardsLayer: "floating", MakeRoom: true,
		ClipExclude: slices.Clone(defaultExclude), TodayBrief: true, TodayReview: true,
		Used: map[string]int{},
	}
}

type settingsStore struct {
	dir *store.Dir
	mu  sync.Mutex
	s   Settings
}

func loadSettings(dir *store.Dir) (*settingsStore, error) {
	st := &settingsStore{dir: dir, s: defaultSettings()}
	if err := dir.Load("settings.json", &st.s); err != nil {
		return nil, err
	}
	if st.s.Used == nil {
		st.s.Used = map[string]int{}
	}
	if !slices.Contains(Models, st.s.Model) {
		st.s.Model = Models[0]
	}
	if !slices.Contains(Thinkings, st.s.Thinking) {
		st.s.Thinking = "low"
	}
	if !slices.Contains(Languages, st.s.Language) {
		st.s.Language = LangZH
	}
	if !slices.Contains(theme.Skins, st.s.Theme) {
		st.s.Theme = theme.SkinPaper
	}
	if st.s.Mode != ModeLite && st.s.Mode != ModePanel {
		st.s.Mode = ModeLite
	}
	if st.s.CardsLayer != "floating" && st.s.CardsLayer != "bottom" {
		st.s.CardsLayer = "floating"
	}
	if !slices.Contains(Arranges, st.s.Arrange) {
		st.s.Arrange = "tidy"
	}
	return st, nil
}

func (st *settingsStore) get() Settings {
	st.mu.Lock()
	defer st.mu.Unlock()
	s := st.s
	s.Used = map[string]int{}
	for k, v := range st.s.Used {
		s.Used[k] = v
	}
	s.Recent = slices.Clone(st.s.Recent)
	s.ClipExclude = slices.Clone(st.s.ClipExclude)
	s.HiddenGroups = slices.Clone(st.s.HiddenGroups)
	s.DisabledSkills = slices.Clone(st.s.DisabledSkills)
	s.DisabledApps = slices.Clone(st.s.DisabledApps)
	s.RecentPrompts = slices.Clone(st.s.RecentPrompts)
	if st.s.SmartSuggest != nil {
		v := *st.s.SmartSuggest
		s.SmartSuggest = &v
	}
	s.CardGroups = map[string]string{}
	for k, v := range st.s.CardGroups {
		s.CardGroups[k] = v
	}
	s.CardSizes = map[string][2]int{}
	for k, v := range st.s.CardSizes {
		s.CardSizes[k] = v
	}
	if st.s.BallPos != nil {
		p := *st.s.BallPos
		s.BallPos = &p
	}
	s.Groups = slices.Clone(st.s.Groups)
	if len(s.Groups) == 0 {
		s.Groups = slices.Clone(defaultGroups)
	}
	return s
}

func (s Settings) smartSuggestEnabled() bool {
	if s.SmartSuggest == nil {
		return true
	}
	return *s.SmartSuggest
}

func (st *settingsStore) recordPrompt(text string) {
	p := strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if p == "" || len([]rune(p)) > 120 {
		return
	}
	st.update(func(s *Settings) {
		s.RecentPrompts = slices.DeleteFunc(s.RecentPrompts, func(v string) bool {
			return strings.EqualFold(v, p)
		})
		s.RecentPrompts = append([]string{p}, s.RecentPrompts...)
		if len(s.RecentPrompts) > 30 {
			s.RecentPrompts = s.RecentPrompts[:30]
		}
	})
}

func (st *settingsStore) update(fn func(s *Settings)) {
	st.mu.Lock()
	fn(&st.s)
	s := st.s
	st.mu.Unlock()
	_ = st.dir.Save("settings.json", s)
}

// used records a capability use.
func (st *settingsStore) used(id string) {
	st.update(func(s *Settings) {
		s.Used[id]++
		s.Recent = append([]string{id}, slices.DeleteFunc(s.Recent, func(x string) bool { return x == id })...)
		if len(s.Recent) > 8 {
			s.Recent = s.Recent[:8]
		}
	})
}

// clipPaused reports whether the history is paused now.
func (s Settings) clipPaused(now time.Time) bool {
	if !s.ClipPaused {
		return false
	}
	return s.ClipResume.IsZero() || now.Before(s.ClipResume)
}

// usageLog writes content-free usage events (plan §11.1) as JSON lines.
type usageLog struct {
	mu   sync.Mutex
	path string
}

func newUsageLog(dir *store.Dir) *usageLog {
	return &usageLog{path: filepath.Join(dir.Path(), "usage.jsonl")}
}

// log appends an event. Fields must never hold user content.
func (u *usageLog) log(event string, fields map[string]any) {
	if u == nil {
		return
	}
	m := map[string]any{"t": time.Now().UTC().Format(time.RFC3339), "event": event}
	for k, v := range fields {
		m[k] = v
	}
	b, err := json.Marshal(m)
	if err != nil {
		return
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	f, err := os.OpenFile(u.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	f.Write(append(b, '\n'))
	f.Close()
}
