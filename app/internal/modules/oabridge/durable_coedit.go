package oabridge

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	dbOpLogRelPath     = "db/.oplog.jsonl"
	maxDbOpLogEntries  = 1024
	trimDbOpLogEntries = 640
	defaultFocusTTL    = 25 * time.Second
)

// DbOpLogEntry is one durable, ordered Canvas / Whiteboard mutation batch
// persisted to db/.oplog.jsonl for Pi Durable-style reconnect catch-up.
type DbOpLogEntry struct {
	Seq         int64                     `json:"seq"`
	Epoch       string                    `json:"epoch"`
	OpID        string                    `json:"op_id,omitempty"`
	Actor       string                    `json:"actor,omitempty"`
	ActorKind   string                    `json:"actor_kind,omitempty"` // "human" | "agent"
	Changes     map[string]map[string]any `json:"changes"`
	TimestampMs int64                     `json:"ts"`
}

// ElementFocusLock is a soft text-editing lock ("小林正在编辑") on a single Canvas
// or Whiteboard shape/sticky-note so concurrent peers & agents never clobber
// an active keystroke buffer while keeping the rest of the canvas 100% unlocked.
type ElementFocusLock struct {
	ElementID   string `json:"element_id"`
	HolderID    string `json:"holder_id"`
	HolderName  string `json:"holder_name"`
	Color       string `json:"color,omitempty"`
	ExpiresAtMs int64  `json:"expires_at_ms"`
}

func (d *DbStore) initDurableLocked() {
	if d.durableLoaded {
		return
	}
	d.durableLoaded = true
	if d.focusLocks == nil {
		d.focusLocks = map[string]ElementFocusLock{}
	}
	if d.seenOps == nil {
		d.seenOps = map[string]int64{}
	}
	abs, err := d.proj.ResolveJailed(dbOpLogRelPath)
	if err != nil {
		return
	}
	f, err := os.Open(abs)
	if err != nil {
		return
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var e DbOpLogEntry
		if json.Unmarshal([]byte(line), &e) != nil || e.Seq <= 0 {
			continue
		}
		if e.Epoch != "" {
			d.epoch = e.Epoch
		}
		if e.Seq > d.seq {
			d.seq = e.Seq
		}
		if e.OpID != "" {
			d.seenOps[e.OpID] = e.Seq
		}
		d.opLog = append(d.opLog, e)
	}
}

func (d *DbStore) appendOpLogLocked(entry DbOpLogEntry) {
	d.opLog = append(d.opLog, entry)
	if entry.OpID != "" {
		d.seenOps[entry.OpID] = entry.Seq
	}
	abs, err := d.proj.ResolveJailed(dbOpLogRelPath)
	if err != nil {
		return
	}
	_ = os.MkdirAll(filepath.Dir(abs), 0o755)
	if len(d.opLog) > maxDbOpLogEntries {
		d.opLog = append([]DbOpLogEntry(nil), d.opLog[len(d.opLog)-trimDbOpLogEntries:]...)
		var buf strings.Builder
		for _, e := range d.opLog {
			if raw, merr := json.Marshal(e); merr == nil {
				buf.Write(raw)
				buf.WriteByte('\n')
			}
		}
		_ = writeFileAtomic(abs, []byte(buf.String()), 0o644)
		return
	}
	raw, err := json.Marshal(entry)
	if err != nil {
		return
	}
	f, err := os.OpenFile(abs, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(raw, '\n'))
	_ = f.Close()
}

// ChangesSince returns ordered Canvas/Whiteboard mutations strictly after sinceSeq.
// If sinceSeq predates the compacted log tail (or epoch changed), needFullSync is true.
func (d *DbStore) ChangesSince(sinceEpoch string, sinceSeq int64) (epoch string, headSeq int64, entries []DbOpLogEntry, needFullSync bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()

	if sinceEpoch != "" && sinceEpoch != d.epoch {
		return d.epoch, d.seq, nil, true
	}
	if sinceSeq >= d.seq {
		return d.epoch, d.seq, []DbOpLogEntry{}, false
	}
	if len(d.opLog) == 0 {
		return d.epoch, d.seq, nil, sinceSeq < d.seq
	}
	earliest := d.opLog[0].Seq
	if sinceSeq+1 < earliest {
		return d.epoch, d.seq, nil, true
	}
	out := make([]DbOpLogEntry, 0, len(d.opLog))
	for _, e := range d.opLog {
		if e.Seq > sinceSeq {
			out = append(out, e)
		}
	}
	return d.epoch, d.seq, out, false
}

func (d *DbStore) pruneExpiredFocusLocked(nowMs int64) {
	for id, lk := range d.focusLocks {
		if lk.ExpiresAtMs <= nowMs {
			delete(d.focusLocks, id)
		}
	}
}

// AcquireFocus sets or renews a soft text-editing focus lock on elementID.
func (d *DbStore) AcquireFocus(elementID, holderID, holderName, color string, ttl time.Duration) (ElementFocusLock, *ElementFocusLock, bool) {
	elementID = strings.TrimPrefix(strings.TrimSpace(elementID), "elements/")
	holderID = strings.TrimSpace(holderID)
	if ttl <= 0 {
		ttl = defaultFocusTTL
	}
	nowMs := time.Now().UnixMilli()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()
	d.pruneExpiredFocusLocked(nowMs)

	if cur, busy := d.focusLocks[elementID]; busy && cur.HolderID != holderID {
		curCopy := cur
		return ElementFocusLock{}, &curCopy, false
	}
	if strings.TrimSpace(holderName) == "" {
		holderName = holderID
	}
	lk := ElementFocusLock{
		ElementID:   elementID,
		HolderID:    holderID,
		HolderName:  holderName,
		Color:       color,
		ExpiresAtMs: nowMs + ttl.Milliseconds(),
	}
	d.focusLocks[elementID] = lk
	return lk, nil, true
}

// ReleaseFocus releases holderID's soft focus lock on elementID (or all locks held by holderID if elementID == "").
func (d *DbStore) ReleaseFocus(elementID, holderID string) []ElementFocusLock {
	elementID = strings.TrimPrefix(strings.TrimSpace(elementID), "elements/")
	holderID = strings.TrimSpace(holderID)
	nowMs := time.Now().UnixMilli()

	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()
	d.pruneExpiredFocusLocked(nowMs)

	if elementID != "" {
		if cur, ok := d.focusLocks[elementID]; ok && (holderID == "" || cur.HolderID == holderID) {
			delete(d.focusLocks, elementID)
		}
	} else if holderID != "" {
		for k, cur := range d.focusLocks {
			if cur.HolderID == holderID {
				delete(d.focusLocks, k)
			}
		}
	}
	return d.listFocusLocked()
}

// ListFocus returns all currently active soft text-editing focus locks sorted by element_id.
func (d *DbStore) ListFocus() []ElementFocusLock {
	nowMs := time.Now().UnixMilli()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.initDurableLocked()
	d.pruneExpiredFocusLocked(nowMs)
	return d.listFocusLocked()
}

func (d *DbStore) listFocusLocked() []ElementFocusLock {
	out := make([]ElementFocusLock, 0, len(d.focusLocks))
	for _, lk := range d.focusLocks {
		out = append(out, lk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ElementID < out[j].ElementID })
	return out
}

func touchesTextProps(w DbWriteOp) bool {
	if w.Op == "delete" {
		return true
	}
	checkMap := w.Patch
	if w.Op == "set" {
		checkMap = w.Data
	}
	for _, k := range []string{"text", "label", "title", "content"} {
		if _, has := checkMap[k]; has {
			return true
		}
	}
	return false
}

func (d *DbStore) checkFocusConflictLocked(actorID string, force bool, writes []DbWriteOp) error {
	if force || len(d.focusLocks) == 0 {
		return nil
	}
	d.pruneExpiredFocusLocked(time.Now().UnixMilli())
	for _, w := range writes {
		if !strings.HasPrefix(w.Path, "elements/") || !touchesTextProps(w) {
			continue
		}
		elID := strings.TrimPrefix(w.Path, "elements/")
		if lk, busy := d.focusLocks[elID]; busy && lk.HolderID != "" && lk.HolderID != actorID {
			return newHTTPError(409, "focus_locked",
				fmt.Sprintf("%s 正在编辑节点 %s 的文本，请稍后再试。", lk.HolderName, elID),
				map[string]any{"element_id": elID, "holder_id": lk.HolderID, "holder_name": lk.HolderName})
		}
	}
	return nil
}
