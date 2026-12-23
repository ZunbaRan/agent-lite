package exec

import (
	"encoding/json"
	"os"
	"sync"

	"agentlite/internal/hybrid/wire"
	"agentlite/internal/store"
)

const (
	journalMaxEntries = 64
	journalMaxContent = 64 << 10
)

// deviceJournal keeps the outcomes of a device's most recent calls on disk, so
// that a result whose frame was lost, or that finished while the link was
// down, still reaches the server after the next welcome.
type deviceJournal struct {
	path string

	mu      sync.Mutex
	entries []wire.JournalEntry
}

func openJournal(path string) *deviceJournal {
	j := &deviceJournal{path: path}
	if raw, err := os.ReadFile(path); err == nil {
		var disk wire.Journal
		if json.Unmarshal(raw, &disk) == nil {
			j.entries = disk.Entries
		}
	}
	return j
}

func (j *deviceJournal) add(e wire.JournalEntry) error {
	e.Content = clipBytes(e.Content, journalMaxContent)
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = append(j.entries, e)
	if n := len(j.entries); n > journalMaxEntries {
		j.entries = append([]wire.JournalEntry(nil), j.entries[n-journalMaxEntries:]...)
	}
	raw, err := json.Marshal(wire.Journal{Entries: j.entries})
	if err != nil {
		return err
	}
	return store.WriteAtomic(j.path, raw)
}

func (j *deviceJournal) find(callID string) (wire.JournalEntry, bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	for i := len(j.entries) - 1; i >= 0; i-- {
		if j.entries[i].CallID == callID {
			return j.entries[i], true
		}
	}
	return wire.JournalEntry{}, false
}

func (j *deviceJournal) all() []wire.JournalEntry {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]wire.JournalEntry(nil), j.entries...)
}

// clipBytes shortens s to at most limit bytes without cutting a rune in half.
func clipBytes(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && s[limit]&0xC0 == 0x80 {
		limit--
	}
	return s[:limit] + "\n[output truncated]"
}
