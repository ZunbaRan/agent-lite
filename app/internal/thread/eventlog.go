// Package thread runs the synced threads of a team server. Each thread has an
// Actor that owns one agent backend, a persisted event log and the thread's
// input queue. Threads share nothing but the index table: a slow or stuck
// thread never holds up another.
package thread

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/wire"
)

const (
	// DefaultCoalesce is how long text is gathered into one event.
	DefaultCoalesce = 40 * time.Millisecond

	coalesceMaxBytes = 4 << 10
	defaultReplay    = 500
	maxReplay        = 2000
	maxReplayBytes   = 4 << 20
)

var errLogClosed = errors.New("thread: the event log is closed")

// Log is the append-only event log of one thread: one JSON envelope a line,
// numbered from 1 without a gap. Runs of text are coalesced before they are
// written, so what is stored, replayed and sent live is the same.
type Log struct {
	path   string
	window time.Duration
	now    func() time.Time

	mu      sync.Mutex
	f       *os.File
	offsets []int64 // where each event starts; event n is offsets[n-1]
	size    int64
	pending *agent.Event
	timer   *time.Timer
	subs    map[int]func(wire.EventEnvelope)
	nextSub int
	closed  bool
}

// OpenLog reads the log at path, which need not exist. A last line torn by a
// crash is dropped.
func OpenLog(path string, window time.Duration, now func() time.Time) (*Log, error) {
	if window <= 0 {
		window = DefaultCoalesce
	}
	if now == nil {
		now = time.Now
	}
	l := &Log{path: path, window: window, now: now, subs: map[int]func(wire.EventEnvelope){}}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	r := bufio.NewReaderSize(f, 64<<10)
	torn := false
	for {
		line, rerr := r.ReadBytes('\n')
		if rerr != nil {
			torn = len(line) > 0
			if !errors.Is(rerr, io.EOF) {
				_ = f.Close()
				return nil, rerr
			}
			break
		}
		var head struct {
			Seq uint64 `json:"seq"`
		}
		if json.Unmarshal(line, &head) != nil || head.Seq != uint64(len(l.offsets))+1 {
			torn = true
			break
		}
		l.offsets = append(l.offsets, l.size)
		l.size += int64(len(line))
	}
	_ = f.Close()
	if torn {
		if err := os.Truncate(path, l.size); err != nil {
			return nil, err
		}
	}
	return l, nil
}

// LastSeq returns the number of the last event, 0 for an empty log.
func (l *Log) LastSeq() uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return uint64(len(l.offsets))
}

func (l *Log) last() (agent.Event, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.offsets) == 0 {
		return agent.Event{}, false
	}
	events, err := l.readLocked(uint64(len(l.offsets))-1, 1)
	if err != nil || len(events) == 0 {
		return agent.Event{}, false
	}
	return events[0].Event, true
}

// Append adds an event. Text is held back for the coalescing window; any
// other event writes what is held back first.
func (l *Log) Append(ev agent.Event) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return errLogClosed
	}
	if ev.Kind == agent.TextDelta || ev.Kind == agent.ThinkDelta {
		if l.pending != nil && l.pending.Kind == ev.Kind {
			l.pending.Text += ev.Text
			if len(l.pending.Text) >= coalesceMaxBytes {
				return l.flushLocked()
			}
			return nil
		}
		if err := l.flushLocked(); err != nil {
			return err
		}
		l.pending = &ev
		l.timer = time.AfterFunc(l.window, func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if !l.closed {
				_ = l.flushLocked()
			}
		})
		return nil
	}
	if err := l.flushLocked(); err != nil {
		return err
	}
	return l.writeLocked(ev)
}

func (l *Log) flushLocked() error {
	if l.pending == nil {
		return nil
	}
	ev := *l.pending
	l.pending = nil
	l.timer.Stop()
	return l.writeLocked(ev)
}

func (l *Log) writeLocked(ev agent.Event) error {
	env := wire.EventEnvelope{Seq: uint64(len(l.offsets)) + 1, At: l.now().UnixMilli(), Event: ev}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if l.f == nil {
		if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
			return err
		}
		if l.f, err = os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err != nil {
			l.f = nil
			return err
		}
	}
	if _, err := l.f.Write(raw); err != nil {
		// Take a half-written line back, or it would hide what follows it.
		_ = l.f.Close()
		l.f = nil
		_ = os.Truncate(l.path, l.size)
		return fmt.Errorf("thread: write event log: %w", err)
	}
	l.offsets = append(l.offsets, l.size)
	l.size += int64(len(raw))
	for _, fn := range l.subs {
		fn(env)
	}
	return nil
}

// Replay returns up to limit events after since, and the number of the last
// event in the log. Ask again from the last event returned to get the rest.
func (l *Log) Replay(since uint64, limit int) ([]wire.EventEnvelope, uint64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	events, err := l.readLocked(since, limit)
	return events, uint64(len(l.offsets)), err
}

func (l *Log) readLocked(since uint64, limit int) ([]wire.EventEnvelope, error) {
	last := uint64(len(l.offsets))
	if since >= last {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultReplay
	}
	limit = min(limit, maxReplay)
	end := min(last, since+uint64(limit))
	start := l.offsets[since]
	stop := l.size
	if end < last {
		stop = l.offsets[end]
	}
	// At least one event, however large, so that a reader always advances.
	for stop-start > maxReplayBytes && end > since+1 {
		end--
		stop = l.offsets[end]
	}
	f, err := os.Open(l.path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	buf := make([]byte, stop-start)
	if _, err := io.ReadFull(io.NewSectionReader(f, start, stop-start), buf); err != nil {
		return nil, err
	}
	out := make([]wire.EventEnvelope, 0, end-since)
	for _, line := range bytes.Split(bytes.TrimSuffix(buf, []byte{'\n'}), []byte{'\n'}) {
		var env wire.EventEnvelope
		if err := json.Unmarshal(line, &env); err != nil {
			return nil, fmt.Errorf("thread: read event log: %w", err)
		}
		out = append(out, env)
	}
	return out, nil
}

// Subscribe calls fn for every event after since, in order and without a gap,
// until cancel is called. fn runs under the log's lock and must not block or
// call the log. When more than burst events are missing only the last one is
// sent: the reader sees the gap in the numbers and uses Replay.
func (l *Log) Subscribe(since uint64, burst int, fn func(wire.EventEnvelope)) (cancel func(), err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errLogClosed
	}
	if last := uint64(len(l.offsets)); since < last {
		if last-since > uint64(burst) {
			since = last - 1
		}
		missed, err := l.readLocked(since, burst)
		if err != nil {
			return nil, err
		}
		for _, env := range missed {
			fn(env)
		}
	}
	id := l.nextSub
	l.nextSub++
	l.subs[id] = fn
	return func() {
		l.mu.Lock()
		delete(l.subs, id)
		l.mu.Unlock()
	}, nil
}

// Release writes what is held back and closes the file until the next event.
func (l *Log) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.flushLocked()
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
}

// Close ends the log. Later events are refused.
func (l *Log) Close() {
	l.Release()
	l.mu.Lock()
	l.closed = true
	l.subs = map[int]func(wire.EventEnvelope){}
	l.mu.Unlock()
}
