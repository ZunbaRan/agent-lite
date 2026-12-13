package apps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/store"
)

// IdeaStatus tracks the quiet lifecycle of one AI-generated proactive suggestion.
type IdeaStatus string

const (
	IdeaActive    IdeaStatus = "active"
	IdeaActed     IdeaStatus = "acted"
	IdeaConverted IdeaStatus = "converted"
	IdeaDismissed IdeaStatus = "dismissed"
)

// IdeaSuppressionWindow keeps dismissed idea topics suppressed for 7 days so
// the hourly Ideas analyzer never nags the user about ignored suggestions.
const IdeaSuppressionWindow = 7 * 24 * time.Hour

// Idea is one quiet, concrete, actionable proposal produced by the built-in
// hourly Ideas background analyzer (read-all, write-ideas-only sandbox).
type Idea struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Rationale       string     `json:"rationale"`
	Source          string     `json:"source,omitempty"`
	SuggestedPrompt string     `json:"suggested_prompt"`
	SuggestedKind   string     `json:"suggested_kind,omitempty"` // "execute" | "watch" | "monitor"
	ProjectID       string     `json:"project_id,omitempty"`
	TopicKey        string     `json:"topic_key"`
	Status          IdeaStatus `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// IdeaCandidate is the structured item emitted by the Ideas analyzer LLM.
type IdeaCandidate struct {
	Title           string `json:"title"`
	Rationale       string `json:"rationale"`
	Source          string `json:"source,omitempty"`
	SuggestedPrompt string `json:"suggested_prompt"`
	SuggestedKind   string `json:"suggested_kind,omitempty"`
	ProjectID       string `json:"project_id,omitempty"`
	TopicKey        string `json:"topic_key,omitempty"`
}

type ideasDisk struct {
	Items      []Idea               `json:"items"`
	Dismissed  map[string]time.Time `json:"dismissed,omitempty"`
	LastScanAt *time.Time           `json:"last_scan_at,omitempty"`
	LastResult string               `json:"last_result,omitempty"`
}

// IdeasLLMFunc matches memory.LLMFunc so the hourly analyzer runs cleanly
// without a circular import between apps and memory.
type IdeasLLMFunc func(ctx context.Context, system, user string, maxTokens int) (string, error)

// IdeasAnalyzerSystemPrompt enforces the strict zero-noise, read-all / write-ideas-only
// contract (PRD PRO-03): NEVER fabricate filler ideas when nothing genuine exists.
const IdeasAnalyzerSystemPrompt = `You are Agent Lite's quiet background Ideas Analyzer (similar to nightly Memory Dreaming, running hourly).
You have READ-ONLY access to the user's workspace snapshot (projects, personal wiki, upcoming calendar events, todos, reminders, automations, and recent chat transcripts) and can ONLY append to the quiet Ideas inbox.

IRON RULES (ANTI-NOISE):
1. Returning {"ideas": []} is COMPLETELY NORMAL and PREFERRED whenever nothing genuinely high-signal stands out. NEVER invent generic productivity tips, filler suggestions, or restatements of already-tracked items.
2. Only emit an idea (at most 2 per scan) if it meets ALL of these criteria:
   - Concrete & grounded in a specific source in the snapshot (cite exact project, event, date, or transcript fact in "source").
   - High leverage & overlooked (e.g., an upcoming calendar meeting/deadline lacking preparation, a stalled project next step, a cross-project conflict/risk, or a follow-up the user mentioned but never tracked).
   - Not already present in existing active ideas or recently dismissed topics.
3. Match the user's language (default Simplified Chinese if snapshot is predominantly Chinese).
4. Respond ONLY with strict JSON matching:
{"ideas":[{"title":"<=28 chars concise action title","rationale":"1-2 sentences explaining why this matters now","source":"exact project/event/wiki/chat citation","suggested_prompt":"exact prompt to execute or turn into an automation if user clicks","suggested_kind":"execute|watch|monitor","project_id":"optional project slug","topic_key":"short-stable-dedup-key"}]}
If nothing qualifies, respond strictly with: {"ideas":[]}`

// Ideas manages the quiet proactive suggestions inbox (ideas.json).
type Ideas struct {
	d    *Data
	dir  *store.Dir
	mu   sync.RWMutex
	disk ideasDisk
}

func openIdeas(d *Data, dir *store.Dir) (*Ideas, error) {
	id := &Ideas{
		d:    d,
		dir:  dir,
		disk: ideasDisk{Dismissed: map[string]time.Time{}},
	}
	if dir != nil {
		if err := loadJSONWithBackup(dir, "ideas.json", &id.disk); err == nil {
			if id.disk.Dismissed == nil {
				id.disk.Dismissed = map[string]time.Time{}
			}
		} else {
			id.disk = ideasDisk{Dismissed: map[string]time.Time{}}
		}
	}
	return id, nil
}

func (id *Ideas) saveLocked() error {
	if id.dir == nil {
		return nil
	}
	return id.dir.Save("ideas.json", id.disk)
}

func normalizeIdeaTopic(topic, title string) string {
	raw := strings.TrimSpace(strings.ToLower(topic))
	if raw == "" {
		raw = strings.TrimSpace(strings.ToLower(title))
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r >= 0x4e00 {
			b.WriteRune(r)
		} else if r == '-' || r == '_' || r == ' ' {
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), "-")
	if len(out) > 64 {
		out = strings.TrimRight(truncateUTF8Bytes(out, 64), "-")
	}
	return out
}

// List returns ideas filtered by status ("" = all, "active" = active only).
func (id *Ideas) List(status IdeaStatus) []Idea {
	id.mu.RLock()
	defer id.mu.RUnlock()
	var out []Idea
	for _, it := range id.disk.Items {
		if status != "" && it.Status != status {
			continue
		}
		out = append(out, it)
	}
	slices.SortFunc(out, func(a, b Idea) int {
		if a.Status != b.Status {
			if a.Status == IdeaActive {
				return -1
			}
			if b.Status == IdeaActive {
				return 1
			}
		}
		return b.CreatedAt.Compare(a.CreatedAt)
	})
	return out
}

// ActiveCount returns how many unread/active quiet ideas exist.
func (id *Ideas) ActiveCount() int {
	id.mu.RLock()
	defer id.mu.RUnlock()
	n := 0
	for _, it := range id.disk.Items {
		if it.Status == IdeaActive {
			n++
		}
	}
	return n
}

// LastScanInfo returns when the hourly Ideas analyzer last ran and its summary.
func (id *Ideas) LastScanInfo() (*time.Time, string) {
	id.mu.RLock()
	defer id.mu.RUnlock()
	if id.disk.LastScanAt == nil {
		return nil, id.disk.LastResult
	}
	cp := *id.disk.LastScanAt
	return &cp, id.disk.LastResult
}

// AddCandidate inserts a candidate idea ONLY if it is non-empty, not a duplicate
// of an active idea, and not suppressed by a recent dismissal. Returns (idea, added).
func (id *Ideas) AddCandidate(c IdeaCandidate) (Idea, bool) {
	title := strings.TrimSpace(c.Title)
	prompt := strings.TrimSpace(c.SuggestedPrompt)
	if title == "" || prompt == "" {
		return Idea{}, false
	}
	topic := normalizeIdeaTopic(c.TopicKey, title)
	kind := strings.TrimSpace(strings.ToLower(c.SuggestedKind))
	if kind != "execute" && kind != "watch" && kind != "monitor" {
		kind = "execute"
	}
	now := id.d.Now()

	id.mu.Lock()
	// 1. Respect 7-day dismissal suppression window.
	if ts, ok := id.disk.Dismissed[topic]; ok && now.Sub(ts) < IdeaSuppressionWindow {
		id.mu.Unlock()
		return Idea{}, false
	}
	// 2. Deduplicate against active ideas (same topic key or exact title).
	for _, existing := range id.disk.Items {
		if existing.Status == IdeaActive && (existing.TopicKey == topic || strings.EqualFold(existing.Title, title)) {
			id.mu.Unlock()
			return Idea{}, false
		}
	}
	it := Idea{
		ID:              NewID("idea"),
		Title:           title,
		Rationale:       strings.TrimSpace(c.Rationale),
		Source:          strings.TrimSpace(c.Source),
		SuggestedPrompt: prompt,
		SuggestedKind:   kind,
		ProjectID:       strings.TrimSpace(c.ProjectID),
		TopicKey:        topic,
		Status:          IdeaActive,
		CreatedAt:       now,
		UpdatedAt:       now,
	}
	id.disk.Items = append([]Idea{it}, id.disk.Items...)
	// Keep archive compact (latest 60 items).
	if len(id.disk.Items) > 60 {
		id.disk.Items = id.disk.Items[:60]
	}
	_ = id.saveLocked()
	id.mu.Unlock()
	id.d.changed("ideas")
	return it, true
}

// SetStatus transitions an idea (acted / converted / dismissed). Dismissing
// records a 7-day suppression entry on its TopicKey.
func (id *Ideas) SetStatus(ideaID string, status IdeaStatus) (Idea, error) {
	now := id.d.Now()
	id.mu.Lock()
	var found *Idea
	for i := range id.disk.Items {
		if id.disk.Items[i].ID == ideaID {
			id.disk.Items[i].Status = status
			id.disk.Items[i].UpdatedAt = now
			if status == IdeaDismissed && id.disk.Items[i].TopicKey != "" {
				if id.disk.Dismissed == nil {
					id.disk.Dismissed = map[string]time.Time{}
				}
				id.disk.Dismissed[id.disk.Items[i].TopicKey] = now
			} else if status == IdeaActive && id.disk.Items[i].TopicKey != "" {
				delete(id.disk.Dismissed, id.disk.Items[i].TopicKey)
			}
			cp := id.disk.Items[i]
			found = &cp
			break
		}
	}
	if found == nil {
		id.mu.Unlock()
		return Idea{}, fmt.Errorf("idea %q not found", ideaID)
	}
	err := id.saveLocked()
	id.mu.Unlock()
	if err != nil {
		return Idea{}, err
	}
	id.d.changed("ideas")
	return *found, nil
}

// Delete permanently removes an idea from ideas.json.
func (id *Ideas) Delete(ideaID string) error {
	id.mu.Lock()
	idx := slices.IndexFunc(id.disk.Items, func(it Idea) bool { return it.ID == ideaID })
	if idx < 0 {
		id.mu.Unlock()
		return errors.New("idea not found")
	}
	id.disk.Items = slices.Delete(id.disk.Items, idx, idx+1)
	err := id.saveLocked()
	id.mu.Unlock()
	if err != nil {
		return err
	}
	id.d.changed("ideas")
	return nil
}

// RunAnalysis executes one read-all / write-ideas-only analysis pass over the
// provided workspace snapshot. Never forces an idea if none qualify.
func (id *Ideas) RunAnalysis(ctx context.Context, llm IdeasLLMFunc, workspaceSnapshot string) ([]Idea, error) {
	if llm == nil {
		return nil, errors.New("ideas analyzer LLM is not configured")
	}
	snap := strings.TrimSpace(workspaceSnapshot)
	if snap == "" {
		id.recordScan("skipped: empty workspace snapshot")
		return nil, nil
	}

	// Include existing active & recently dismissed topics so the LLM avoids repeats.
	var userBuf strings.Builder
	userBuf.WriteString("Current time: ")
	userBuf.WriteString(id.d.Now().Format("2006-01-02 15:04 Mon"))
	userBuf.WriteString("\n\n")
	active := id.List(IdeaActive)
	if len(active) > 0 {
		userBuf.WriteString("[existing_active_ideas — DO NOT duplicate]\n")
		for _, a := range active {
			fmt.Fprintf(&userBuf, "- %s (topic:%s)\n", a.Title, a.TopicKey)
		}
		userBuf.WriteString("\n")
	}
	id.mu.RLock()
	var suppressed []string
	now := id.d.Now()
	for k, ts := range id.disk.Dismissed {
		if now.Sub(ts) < IdeaSuppressionWindow {
			suppressed = append(suppressed, k)
		}
	}
	id.mu.RUnlock()
	if len(suppressed) > 0 {
		slices.Sort(suppressed)
		userBuf.WriteString("[recently_dismissed_topics — DO NOT re-suggest]\n")
		userBuf.WriteString(strings.Join(suppressed, ", "))
		userBuf.WriteString("\n\n")
	}
	userBuf.WriteString("[read_only_workspace_snapshot]\n")
	userBuf.WriteString(snap)

	raw, err := llm(ctx, IdeasAnalyzerSystemPrompt, userBuf.String(), 900)
	if err != nil {
		id.recordScan("error: " + err.Error())
		return nil, err
	}
	cands, err := parseIdeasJSON(raw)
	if err != nil {
		id.recordScan("parse error: " + err.Error())
		return nil, err
	}

	var added []Idea
	for _, c := range cands {
		if len(added) >= 2 {
			break // hard cap: at most 2 high-signal ideas per hourly pass
		}
		if created, ok := id.AddCandidate(c); ok {
			added = append(added, created)
		}
	}
	if len(added) == 0 {
		id.recordScan("ok: 0 new ideas (quiet)")
	} else {
		id.recordScan(fmt.Sprintf("ok: +%d new idea(s)", len(added)))
	}
	return added, nil
}

func (id *Ideas) recordScan(summary string) {
	now := id.d.Now()
	id.mu.Lock()
	id.disk.LastScanAt = &now
	id.disk.LastResult = summary
	_ = id.saveLocked()
	id.mu.Unlock()
	id.d.changed("ideas")
}

func parseIdeasJSON(raw string) ([]IdeaCandidate, error) {
	s := strings.TrimSpace(raw)
	// Strip markdown ```json fences if present.
	if i := strings.Index(s, "{"); i >= 0 {
		if j := strings.LastIndex(s, "}"); j > i {
			s = s[i : j+1]
		}
	}
	var env struct {
		Ideas []IdeaCandidate `json:"ideas"`
	}
	if err := json.Unmarshal([]byte(s), &env); err != nil {
		return nil, err
	}
	return env.Ideas, nil
}
