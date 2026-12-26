package memory

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// AutoWikiConfig controls OpenViking-inspired automatic wiki compilation &
// per-turn recall without requiring any external memory daemon.
type AutoWikiConfig struct {
	// Watermark for personal wiki Dreaming from settled main-session messages.
	MinUncompiledMsgs  int           // default 6 messages
	MinUncompiledChars int           // default 6000 bytes/chars
	TailProtectMsgs    int           // default 3 latest messages kept hot (never sliced mid-topic)
	DreamCooldown      time.Duration // default 5 minutes between automatic dream runs
	// Auto-recall caps (injected right before current user turn -> 98% KV-Cache safe).
	MaxRecallChars int // default 1800
}

type autoWikiDiskState struct {
	LastDreamMsgID      int64             `json:"last_dream_msg_id"`
	LastDreamAt         time.Time         `json:"last_dream_at,omitempty"`
	ProjectFingerprints map[string]string `json:"project_fingerprints,omitempty"`
}

// AutoWikiEngine coordinates automatic per-turn Knowledge-Wiki + FTS5 recall
// (prependContext) and automatic background wiki building (watermark dreaming
// + project sources/ change detection).
type AutoWikiEngine struct {
	store *Store
	sdb   *SessionDB
	cfg   AutoWikiConfig
	now   func() time.Time

	statePath string
	mu        sync.Mutex
	state     autoWikiDiskState
	dreaming  bool
	compiling map[string]bool
}

// NewAutoWikiEngine initializes the automatic wiki engine for store + sdb.
func NewAutoWikiEngine(store *Store, sdb *SessionDB, cfg AutoWikiConfig) *AutoWikiEngine {
	if cfg.MinUncompiledMsgs <= 0 {
		cfg.MinUncompiledMsgs = 6
	}
	if cfg.MinUncompiledChars <= 0 {
		cfg.MinUncompiledChars = 6000
	}
	if cfg.TailProtectMsgs <= 0 {
		cfg.TailProtectMsgs = 3
	}
	if cfg.DreamCooldown <= 0 {
		cfg.DreamCooldown = 5 * time.Minute
	}
	if cfg.MaxRecallChars <= 0 {
		cfg.MaxRecallChars = 1800
	}
	e := &AutoWikiEngine{
		store:     store,
		sdb:       sdb,
		cfg:       cfg,
		now:       time.Now,
		statePath: filepath.Join(store.Root(), "wiki", "_auto_state.json"),
		compiling: map[string]bool{},
		state:     autoWikiDiskState{ProjectFingerprints: map[string]string{}},
	}
	if b, err := os.ReadFile(e.statePath); err == nil {
		var disk autoWikiDiskState
		if json.Unmarshal(b, &disk) == nil {
			if disk.ProjectFingerprints == nil {
				disk.ProjectFingerprints = map[string]string{}
			}
			e.state = disk
		}
	}
	return e
}

// SetClock overrides the clock (used in tests).
func (e *AutoWikiEngine) SetClock(fn func() time.Time) {
	if fn != nil {
		e.mu.Lock()
		e.now = fn
		e.mu.Unlock()
	}
}

func (e *AutoWikiEngine) saveStateLocked() error {
	b, err := json.MarshalIndent(e.state, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(e.statePath, b)
}

// BuildAutoRecall runs fast (~2-5ms, 0 LLM cost) automatic recall before a user
// turn across PersonalWiki, mounted ProjectWikis, and SQLite FTS5 session_search.
// Returns a compact [auto_recall]...[/auto_recall] block meant to be prepended
// right before the user message (preserving static System Prompt KV-Cache).
func (e *AutoWikiEngine) BuildAutoRecall(userText string, mountedProjects []string) string {
	if e == nil || e.store == nil {
		return ""
	}
	q := strings.TrimSpace(userText)
	if isTrivialChitchat(q) {
		return ""
	}

	var sections []string

	// 1. Personal Knowledge-Wiki hits.
	if pw := e.store.PersonalWiki(); pw != nil {
		if hits := pw.Search(q, 3); len(hits) > 0 {
			var lines []string
			for _, h := range hits {
				if h.Score < 4 {
					continue
				}
				cf := ""
				if h.HasConflict {
					cf = " [CONFLICT]"
				}
				lines = append(lines, fmt.Sprintf("- personal:[[%s]]%s — %s", h.Slug, cf, h.Snippet))
			}
			if len(lines) > 0 {
				sections = append(sections, "personal_wiki:\n"+strings.Join(lines, "\n"))
			}
		}
	}

	mountedSet := map[string]bool{}
	for _, pid := range mountedProjects {
		if sl := SanitizeSlug(pid); sl != "" {
			mountedSet[sl] = true
		}
	}
	isolatedSet := e.store.IsolatedProjectIDs()
	var excludeProjects []string
	for pid := range isolatedSet {
		if !mountedSet[pid] {
			excludeProjects = append(excludeProjects, pid)
		}
	}
	sort.Strings(excludeProjects)

	// 2. Mounted Project Knowledge-Wiki hits.
	var projLines []string
	for _, pid := range mountedProjects {
		pw, err := e.store.ProjectWiki(pid)
		if err != nil {
			continue
		}
		for _, h := range pw.Search(q, 3) {
			if h.Score < 4 {
				continue
			}
			cf := ""
			if h.HasConflict {
				cf = " [CONFLICT]"
			}
			projLines = append(projLines, fmt.Sprintf("- project:%s [[%s]]%s — %s", pid, h.Slug, cf, h.Snippet))
		}
	}
	if len(projLines) > 0 {
		sections = append(sections, "project_wiki:\n"+strings.Join(projLines, "\n"))
	}

	// 3. Local SQLite FTS5 verbatim recall (excluding brand-new messages < 2m old
	// so we never echo what the user is already looking at right now, and strictly
	// excluding any isolated project sessions not mounted to the active session).
	if e.sdb != nil {
		cutoff := e.now().Add(-2 * time.Minute)
		if hits, err := e.sdb.SearchSessions(q, SessionSearchOpts{
			ExcludeProjects: excludeProjects,
			Limit:           3,
			Window:          0,
		}); err == nil {
			var ftsLines []string
			for _, h := range hits {
				if h.CreatedAt.After(cutoff) {
					continue
				}
				snippet := strings.ReplaceAll(strings.TrimSpace(h.Content), "\n", " ")
				if rs := []rune(snippet); len(rs) > 140 {
					snippet = string(rs[:140]) + "…"
				}
				tag := fmt.Sprintf("%s/%s %s", h.SessionKind, h.Role, h.CreatedAt.Format("01-02 15:04"))
				if h.Advisory != "" {
					tag += " [UNPROMOTED SIDE DRAFT]"
				}
				ftsLines = append(ftsLines, fmt.Sprintf("- (%s) %s", tag, snippet))
				if len(ftsLines) >= 2 {
					break
				}
			}
			if len(ftsLines) > 0 {
				sections = append(sections, "past_transcript_hits:\n"+strings.Join(ftsLines, "\n"))
			}
		}
	}

	if len(sections) == 0 {
		return ""
	}
	body := strings.Join(sections, "\n")
	if rs := []rune(body); len(rs) > e.cfg.MaxRecallChars {
		body = string(rs[:e.cfg.MaxRecallChars]) + "\n..."
	}
	return "[auto_recall]\n" + body + "\n[/auto_recall]\n"
}

// MaybeAutoDream checks the OpenViking-inspired watermark on settled main-session
// messages (with tail protection) and runs Analyzer->Organizer into PersonalWiki
// when uncompiled volume crosses the threshold. Returns (ran, report, err).
func (e *AutoWikiEngine) MaybeAutoDream(ctx context.Context, llm LLMFunc) (bool, CompileReport, error) {
	if e == nil || e.store == nil || e.sdb == nil || llm == nil {
		return false, CompileReport{}, nil
	}
	e.mu.Lock()
	if e.dreaming {
		e.mu.Unlock()
		return false, CompileReport{}, nil
	}
	now := e.now()
	if !e.state.LastDreamAt.IsZero() && now.Sub(e.state.LastDreamAt) < e.cfg.DreamCooldown {
		e.mu.Unlock()
		return false, CompileReport{}, nil
	}
	afterID := e.state.LastDreamMsgID
	e.dreaming = true
	e.mu.Unlock()

	defer func() {
		e.mu.Lock()
		e.dreaming = false
		e.mu.Unlock()
	}()

	batches, msgCount, charCount, err := e.sdb.UncompiledMainBatches(afterID, e.cfg.TailProtectMsgs, maxCompileBatchBytes)
	if err != nil || len(batches) == 0 {
		return false, CompileReport{}, err
	}
	if msgCount < e.cfg.MinUncompiledMsgs && charCount < e.cfg.MinUncompiledChars {
		return false, CompileReport{}, nil
	}

	// One compile per batch of whole messages. The watermark moves past each
	// batch as soon as it is saved, so a failure resumes from the first batch
	// that was not.
	var total CompileReport
	touched := map[string]bool{}
	var summaries []string
	for i, b := range batches {
		label := fmt.Sprintf("auto-dream:%s", now.Format("2006-01-02"))
		if len(batches) > 1 {
			label = fmt.Sprintf("%s (part %d/%d)", label, i+1, len(batches))
		}
		rep, err := CompileWiki(ctx, e.store.PersonalWiki(), llm, CompileInput{
			Kind:          CompileKindTranscript,
			SourceLabel:   label,
			Sources:       map[string]string{"main_session_delta.txt": b.Text},
			SkipOrganizer: i < len(batches)-1,
		})
		if err != nil {
			return true, mergeCompileReports(total, touched, summaries), fmt.Errorf("auto-dream batch %d/%d (messages %d-%d): %w", i+1, len(batches), b.FirstID, b.MaxID, err)
		}
		e.mu.Lock()
		prevID, prevAt := e.state.LastDreamMsgID, e.state.LastDreamAt
		if b.MaxID > e.state.LastDreamMsgID {
			e.state.LastDreamMsgID = b.MaxID
		}
		if i == len(batches)-1 {
			e.state.LastDreamAt = e.now()
		}
		serr := e.saveStateLocked()
		if serr != nil {
			// Not on disk: keep memory in step with the file, so the batch is
			// compiled again rather than skipped after a restart.
			e.state.LastDreamMsgID, e.state.LastDreamAt = prevID, prevAt
		}
		e.mu.Unlock()
		if serr != nil {
			return true, mergeCompileReports(total, touched, summaries), fmt.Errorf("auto-dream batch %d/%d: save progress: %w", i+1, len(batches), serr)
		}
		total.Kind = rep.Kind
		total.WikiRoot = rep.WikiRoot
		total.BatchesRun += rep.BatchesRun
		total.MergesApplied += rep.MergesApplied
		total.ConflictsAdded += rep.ConflictsAdded
		total.StubsPruned += rep.StubsPruned
		total.IndexEntries = rep.IndexEntries
		total.DurationMs += rep.DurationMs
		for _, sl := range rep.PagesTouched {
			touched[sl] = true
		}
		if sum := strings.TrimSpace(rep.Summary); sum != "" {
			summaries = append(summaries, sum)
		}
	}
	return true, mergeCompileReports(total, touched, summaries), nil
}

// mergeCompileReports finishes the report of a multi-batch Auto-Dream run.
func mergeCompileReports(total CompileReport, touched map[string]bool, summaries []string) CompileReport {
	total.PagesTouched = nil
	for sl := range touched {
		total.PagesTouched = append(total.PagesTouched, sl)
	}
	sort.Strings(total.PagesTouched)
	total.Summary = strings.Join(summaries, "; ")
	return total
}

// MaybeAutoCompileProjects scans active projects' sources/ directories and
// automatically runs Analyzer->Organizer compilation for any project whose
// source fingerprint changed since its last build (e.g. new files dropped in).
func (e *AutoWikiEngine) MaybeAutoCompileProjects(ctx context.Context, llm LLMFunc) ([]CompileReport, error) {
	if e == nil || e.store == nil || llm == nil {
		return nil, nil
	}
	projects := e.store.ListProjects(false)
	var reports []CompileReport
	for _, p := range projects {
		if p.Origin != nil {
			// Replica of a Team Project: the server compiles once; pages arrive by pull.
			continue
		}
		if p.SourceCount == 0 {
			continue
		}
		fp := projectSourcesFingerprint(filepath.Join(p.Dir, "sources"))
		if fp == "" {
			continue
		}
		e.mu.Lock()
		prev := e.state.ProjectFingerprints[p.ID]
		busy := e.compiling[p.ID]
		if prev == fp || busy {
			e.mu.Unlock()
			continue
		}
		e.compiling[p.ID] = true
		e.mu.Unlock()

		pw, err := e.store.ProjectWiki(p.ID)
		var rep CompileReport
		if err == nil {
			if srcs, serr := e.store.LoadProjectSources(p.ID); serr == nil && len(srcs) > 0 {
				rep, err = CompileWiki(ctx, pw, llm, CompileInput{
					Kind:        CompileKindCorpus,
					SourceLabel: "auto-project:" + p.ID,
					Sources:     srcs,
				})
			} else {
				err = serr
			}
		}

		e.mu.Lock()
		delete(e.compiling, p.ID)
		if err == nil {
			e.state.ProjectFingerprints[p.ID] = fp
			if serr := e.saveStateLocked(); serr != nil {
				// Not recorded on disk: compile again next time.
				if prev == "" {
					delete(e.state.ProjectFingerprints, p.ID)
				} else {
					e.state.ProjectFingerprints[p.ID] = prev
				}
				e.mu.Unlock()
				return reports, fmt.Errorf("auto-compile %s: save state: %w", p.ID, serr)
			}
			reports = append(reports, rep)
		}
		e.mu.Unlock()
	}
	return reports, nil
}

func projectSourcesFingerprint(srcDir string) string {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return ""
	}
	var lines []string
	for _, e := range entries {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s|%d|%d", e.Name(), info.Size(), info.ModTime().UnixNano()))
	}
	if len(lines) == 0 {
		return ""
	}
	sort.Strings(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

func isTrivialChitchat(q string) bool {
	if len([]rune(q)) < 3 {
		return true
	}
	low := strings.ToLower(strings.Trim(q, " .,!?。，！？~"))
	switch low {
	case "hi", "hello", "hey", "ok", "okay", "yes", "no", "thanks", "thank you", "bye",
		"你好", "您好", "好的", "好", "谢谢", "嗯", "行", "收到", "明白", "可以", "继续", "再见":
		return true
	}
	return false
}
