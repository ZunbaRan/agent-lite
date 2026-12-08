package memory

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ContextReceipt is the CTX-05 per-turn audit receipt recording exactly which
// rules, projects, passive hits, and recall sources were assembled into context
// (and which inaccessible/archived projects were excluded).
type ContextReceipt struct {
	Timestamp           time.Time `json:"timestamp"`
	SessionID           string    `json:"session_id"`
	SessionKind         string    `json:"session_kind"`
	PromptPreview       string    `json:"prompt_preview,omitempty"`
	ActiveRules         []string  `json:"active_rules,omitempty"`
	MountedProjects     []string  `json:"mounted_projects,omitempty"`
	PassiveProjectHit   string    `json:"passive_project_hit,omitempty"`
	AmbiguityCandidates []string  `json:"ambiguity_candidates,omitempty"`
	AutoRecallSources   []string  `json:"auto_recall_sources,omitempty"`
	ExcludedProjects    []string  `json:"excluded_projects,omitempty"`
}

func (s *Store) receiptsLogPath() string {
	return filepath.Join(s.root, "context_receipts.jsonl")
}

// RecordContextReceipt appends one immutable CTX-05 assembly receipt to
// <workspace>/context_receipts.jsonl (append-only audit log).
func (s *Store) RecordContextReceipt(r ContextReceipt) error {
	if r.Timestamp.IsZero() {
		r.Timestamp = s.currentTime()
	}
	if rs := []rune(strings.TrimSpace(r.PromptPreview)); len(rs) > 72 {
		r.PromptPreview = string(rs[:72]) + "…"
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.root, 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.receiptsLogPath(), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(append(b, '\n'))
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

// RecentContextReceipts returns up to limit most recent CTX-05 assembly receipts
// (newest first) so users can inspect "what evidence backed this turn".
func (s *Store) RecentContextReceipts(limit int) []ContextReceipt {
	if limit <= 0 {
		limit = 20
	}
	s.mu.RLock()
	b, err := os.ReadFile(s.receiptsLogPath())
	s.mu.RUnlock()
	if err != nil || len(b) == 0 {
		return nil
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	var out []ContextReceipt
	for i := len(lines) - 1; i >= 0 && len(out) < limit; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		var r ContextReceipt
		if json.Unmarshal([]byte(line), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}
