package thread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/store"
)

const (
	// IdleUnload is how long an idle thread keeps its backend.
	IdleUnload = 10 * time.Minute

	// Files of a thread's directory, <user>/sessions/<thread>/.
	EventsFile        = "events.ndjson"
	MemberProfileFile = "member_profile.txt"
	SeedFile          = "seed.txt" // goes out in front of the first message, once
	metaFile          = "thread.json"

	keyPrefix    = "input:"
	keyRetention = 7 * 24 * time.Hour

	// MaxAutoRestarts bounds consecutive post-crash auto-resumes of a
	// server-mode thread before circuit-breaking with RunFailure="restart_limit".
	MaxAutoRestarts = 3
)

// ErrNotFound is returned for a thread that does not exist or belongs to
// somebody else; the two cannot be told apart from outside.
var ErrNotFound = errors.New("thread: not found")

var idRE = regexp.MustCompile(`^T-[0-9A-HJKMNP-TV-Z]{26}$`)

// ValidID reports whether id has the form of a thread ID.
func ValidID(id string) bool { return idRE.MatchString(id) }

// Thread describes one synced thread.
type Thread struct {
	ID            string
	UID           string
	Kind          string // "main" | "side" | "workbench"
	Title         string
	AnchorProject string
	SyncMode      string // "server" | "device"
	BoundDevice   string
	PromptLayout  string
	PrefixRev     string
	LastSeq       uint64
	CreatedAt     time.Time
	UpdatedAt     time.Time
	Running       bool

	Extra
}

// Extra is the part of a Thread kept in thread.json, next to its log.
type Extra struct {
	WorkDir         string   `json:"work_dir,omitempty"` // on the bound device
	Roots           []string `json:"roots,omitempty"`
	ForkedFrom      string   `json:"forked_from,omitempty"`
	ForkedFromTitle string   `json:"forked_from_title,omitempty"`
	Model           string   `json:"model,omitempty"`
	Thinking        string   `json:"thinking,omitempty"`
	SessionFile     string   `json:"session_file,omitempty"` // relative to the thread's directory
	Restarts        int      `json:"restarts,omitempty"`     // consecutive crash-recovery attempts; reset on clean TurnDone
	RunFailure      string   `json:"run_failure,omitempty"`  // e.g. "restart_limit" when Restarts >= MaxAutoRestarts
}

// Options configures a Registry.
type Options struct {
	DB *sql.DB // server.db
	// UserDir returns a user's data directory.
	UserDir func(uid string) string
	// Open starts the agent backend of a thread. release runs after the
	// backend was closed.
	Open func(ctx context.Context, t Thread) (b agent.Backend, release func(), err error)
	// OnTurnEnd runs when a turn settled, before its last event is visible.
	OnTurnEnd func(t Thread)
	Now       func() time.Time
	Logf      func(format string, args ...any)
	Idle      time.Duration
	Coalesce  time.Duration
}

// Registry is the index of all synced threads of a server and owns their
// actors.
type Registry struct {
	opts Options

	mu     sync.Mutex
	actors map[string]*Actor
	closed bool
}

// NewRegistry returns a registry. It opens nothing.
func NewRegistry(opts Options) *Registry {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Idle <= 0 {
		opts.Idle = IdleUnload
	}
	return &Registry{opts: opts, actors: map[string]*Actor{}}
}

func (r *Registry) now() time.Time { return r.opts.Now() }

func (r *Registry) logf(format string, args ...any) { r.opts.Logf(format, args...) }

// Dir returns the directory of a thread.
func (r *Registry) Dir(t Thread) string {
	return filepath.Join(r.opts.UserDir(t.UID), "sessions", t.ID)
}

// Content is what a new thread starts with.
type Content struct {
	MemberProfile string        // L3 built by the device, verbatim
	Seed          string        // goes out in front of the first message
	Session       []byte        // a pi session file, JSONL
	Events        []agent.Event // the visible history that goes with Session or Seed
}

const threadColumns = `id, uid, kind, title, anchor_project, sync_mode, bound_device, prompt_layout, prefix_rev, last_seq, created_at, updated_at`

// Create stores a new thread. t.ID must be new.
func (r *Registry) Create(t Thread, c Content) (Thread, error) {
	if !ValidID(t.ID) || t.UID == "" {
		return Thread{}, fmt.Errorf("thread: invalid id %q", t.ID)
	}
	t.CreatedAt = r.now()
	t.UpdatedAt = t.CreatedAt
	dir := r.Dir(t)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return Thread{}, err
	}
	fail := func(err error) (Thread, error) {
		_ = os.RemoveAll(dir)
		return Thread{}, err
	}
	for name, body := range map[string]string{MemberProfileFile: c.MemberProfile, SeedFile: c.Seed} {
		if strings.TrimSpace(body) == "" {
			continue
		}
		if err := store.WriteAtomic(filepath.Join(dir, name), []byte(body)); err != nil {
			return fail(err)
		}
	}
	if len(c.Session) > 0 {
		t.SessionFile = "imported.jsonl"
		if err := store.WriteAtomic(filepath.Join(dir, t.SessionFile), c.Session); err != nil {
			return fail(err)
		}
	}
	if len(c.Events) > 0 {
		log, err := OpenLog(filepath.Join(dir, EventsFile), r.opts.Coalesce, r.now)
		if err != nil {
			return fail(err)
		}
		for _, ev := range c.Events {
			if err := log.Append(ev); err != nil {
				log.Close()
				return fail(err)
			}
		}
		log.Release()
		t.LastSeq = log.LastSeq()
		log.Close()
	}
	if err := r.saveExtra(t); err != nil {
		return fail(err)
	}
	_, err := r.opts.DB.Exec(`INSERT INTO threads (`+threadColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		t.ID, t.UID, t.Kind, t.Title, t.AnchorProject, t.SyncMode, t.BoundDevice, t.PromptLayout, t.PrefixRev,
		int64(t.LastSeq), t.CreatedAt.Unix(), t.UpdatedAt.Unix())
	if err != nil {
		return fail(err)
	}
	return t, nil
}

func (r *Registry) saveExtra(t Thread) error {
	raw, err := json.MarshalIndent(t.Extra, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(filepath.Join(r.Dir(t), metaFile), append(raw, '\n'))
}

// store updates the row and the extras of an existing thread.
func (r *Registry) store(t Thread) error {
	if err := r.saveExtra(t); err != nil {
		return err
	}
	_, err := r.opts.DB.Exec(`UPDATE threads SET title = ?, bound_device = ?, last_seq = ?, updated_at = ? WHERE id = ?`,
		t.Title, t.BoundDevice, int64(t.LastSeq), t.UpdatedAt.Unix(), t.ID)
	return err
}

func scanThread(scan func(dst ...any) error) (Thread, error) {
	var t Thread
	var last, created, updated int64
	err := scan(&t.ID, &t.UID, &t.Kind, &t.Title, &t.AnchorProject, &t.SyncMode, &t.BoundDevice, &t.PromptLayout, &t.PrefixRev, &last, &created, &updated)
	t.LastSeq = uint64(last)
	t.CreatedAt, t.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	return t, err
}

// load reads a thread of uid from the index.
func (r *Registry) load(uid, id string) (Thread, error) {
	if uid == "" || !ValidID(id) {
		return Thread{}, ErrNotFound
	}
	row := r.opts.DB.QueryRow(`SELECT `+threadColumns+` FROM threads WHERE id = ? AND uid = ?`, id, uid)
	t, err := scanThread(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return Thread{}, ErrNotFound
	}
	if err != nil {
		return Thread{}, err
	}
	if raw, rerr := os.ReadFile(filepath.Join(r.Dir(t), metaFile)); rerr == nil {
		if err := json.Unmarshal(raw, &t.Extra); err != nil {
			return Thread{}, fmt.Errorf("thread: read %s of %s: %w", metaFile, id, err)
		}
	}
	return t, nil
}

// Actor returns the actor of a thread. Only its owner gets one.
func (r *Registry) Actor(uid, id string) (*Actor, error) {
	r.mu.Lock()
	a, closed := r.actors[id], r.closed
	r.mu.Unlock()
	if closed {
		return nil, errLogClosed
	}
	if a != nil {
		if a.Info().UID != uid {
			return nil, ErrNotFound
		}
		return a, nil
	}
	t, err := r.load(uid, id)
	if err != nil {
		return nil, err
	}
	log, err := OpenLog(filepath.Join(r.Dir(t), EventsFile), r.opts.Coalesce, r.now)
	if err != nil {
		return nil, err
	}
	a = &Actor{reg: r, log: log, t: t, lastUsed: r.now()}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errLogClosed
	}
	if first := r.actors[id]; first != nil {
		return first, nil // opened by another request meanwhile; ours wrote nothing
	}
	// A log that ends inside a turn is one the server was stopped in: say
	// so, or readers would wait for the rest of it.
	if ev, ok := log.last(); ok && ev.Kind != agent.TurnDone {
		a.cutMidTurn = true
		if err := log.Append(agent.Event{Kind: agent.TurnDone, Aborted: true}); err != nil {
			return nil, err
		}
		log.Release()
	}
	r.actors[id] = a
	return a, nil
}

// RecoverInterrupted scans server-mode threads serially after a server restart
// and auto-resumes any thread that was cut off mid-turn, subject to the
// MaxAutoRestarts (3-strike) circuit breaker persisted in thread.json.
func (r *Registry) RecoverInterrupted(ctx context.Context) int {
	if r == nil || r.opts.DB == nil {
		return 0
	}
	rows, err := r.opts.DB.Query(`SELECT uid, id FROM threads WHERE sync_mode = 'server' ORDER BY updated_at DESC, id DESC`)
	if err != nil {
		return 0
	}
	type pair struct{ uid, id string }
	var candidates []pair
	for rows.Next() {
		var p pair
		if rows.Scan(&p.uid, &p.id) == nil {
			candidates = append(candidates, p)
		}
	}
	_ = rows.Close()

	recovered := 0
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		r.mu.Lock()
		closed := r.closed
		existing := r.actors[c.id]
		r.mu.Unlock()
		if closed {
			break
		}
		if existing == nil {
			t, lerr := r.load(c.uid, c.id)
			if lerr != nil || t.RunFailure == "restart_limit" {
				continue
			}
			// Fast pre-filter before allocating an Actor: check whether either
			// events.ndjson ended mid-turn or a persisted session JSONL exists.
			hasLog := false
			if _, serr := os.Stat(filepath.Join(r.Dir(t), EventsFile)); serr == nil {
				hasLog = true
			}
			if !hasLog && t.SessionFile == "" {
				continue
			}
		}
		a, aerr := r.Actor(c.uid, c.id)
		if aerr != nil {
			continue
		}
		if ok, _ := a.RecoverIfInterrupted(ctx); ok {
			recovered++
		}
	}
	return recovered
}

// Get returns one thread of uid.
func (r *Registry) Get(uid, id string) (Thread, error) {
	a, err := r.Actor(uid, id)
	if err != nil {
		return Thread{}, err
	}
	return a.Info(), nil
}

// List returns the threads of uid, most recently used first.
func (r *Registry) List(uid string) ([]Thread, error) {
	rows, err := r.opts.DB.Query(`SELECT `+threadColumns+` FROM threads WHERE uid = ? ORDER BY updated_at DESC, id DESC`, uid)
	if err != nil {
		return nil, err
	}
	out := []Thread{}
	for rows.Next() {
		t, serr := scanThread(rows.Scan)
		if serr != nil {
			_ = rows.Close()
			return nil, serr
		}
		out = append(out, t)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, err
	}
	for i := range out {
		r.mu.Lock()
		a := r.actors[out[i].ID]
		r.mu.Unlock()
		if a != nil {
			out[i] = a.Info()
		} else if raw, rerr := os.ReadFile(filepath.Join(r.Dir(out[i]), metaFile)); rerr == nil {
			_ = json.Unmarshal(raw, &out[i].Extra)
		}
	}
	return out, nil
}

// Update changes a thread's title and binding; fn edits a copy.
func (r *Registry) Update(uid, id string, fn func(t *Thread)) (Thread, error) {
	a, err := r.Actor(uid, id)
	if err != nil {
		return Thread{}, err
	}
	a.mu.Lock()
	t := a.t
	fn(&t)
	a.t.Title, a.t.BoundDevice, a.t.WorkDir, a.t.Roots = t.Title, t.BoundDevice, t.WorkDir, t.Roots
	a.mu.Unlock()
	a.save()
	return a.Info(), nil
}

// Delete stops a thread and removes everything it stored.
func (r *Registry) Delete(uid, id string) error {
	a, err := r.Actor(uid, id)
	if err != nil {
		return err
	}
	if _, err := r.opts.DB.Exec(`DELETE FROM threads WHERE id = ? AND uid = ?`, id, uid); err != nil {
		return err
	}
	a.shutdown(true)
	r.mu.Lock()
	delete(r.actors, id)
	r.mu.Unlock()
	return os.RemoveAll(r.Dir(a.Info()))
}

// ActiveFor reports whether a thread of uid has a backend open.
func (r *Registry) ActiveFor(uid string) bool {
	for _, a := range r.all() {
		a.mu.Lock()
		active := a.t.UID == uid && a.live != nil
		a.mu.Unlock()
		if active {
			return true
		}
	}
	return false
}

// RunningIDs returns the set of thread IDs currently executing a turn.
func (r *Registry) RunningIDs() map[string]bool {
	out := map[string]bool{}
	for _, a := range r.all() {
		info := a.Info()
		if info.Running {
			out[info.ID] = true
		}
	}
	return out
}

func (r *Registry) all() []*Actor {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*Actor, 0, len(r.actors))
	for _, a := range r.actors {
		out = append(out, a)
	}
	return out
}

// UnloadIdle closes the backends of threads idle for longer than
// Options.Idle and returns how many it closed.
func (r *Registry) UnloadIdle() int {
	n := 0
	for _, a := range r.all() {
		if a.unloadIdle(r.opts.Idle) {
			n++
		}
	}
	_, _ = r.opts.DB.Exec(`DELETE FROM idempotency WHERE key LIKE ? AND at < ?`, keyPrefix+"%", r.now().Add(-keyRetention).Unix())
	return n
}

// StopUser closes the threads of one user, aborting what runs. They can be
// opened again later.
func (r *Registry) StopUser(uid string) {
	for _, a := range r.all() {
		if a.Info().UID != uid {
			continue
		}
		_ = a.Abort()
		a.inputMu.Lock()
		a.closeLocked()
		a.inputMu.Unlock()
	}
}

// Close stops every thread. The registry cannot be used afterwards.
func (r *Registry) Close() {
	r.mu.Lock()
	r.closed = true
	r.mu.Unlock()
	var wg sync.WaitGroup
	for _, a := range r.all() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a.shutdown(false)
		}()
	}
	wg.Wait()
}

// ---------- Idempotency keys ----------

func keyOf(t Thread, key string) string { return keyPrefix + t.ID + ":" + key }

// claimKey takes a key for a message about to run. dup reports that it was
// taken before; prev is then the answer that message got.
func (r *Registry) claimKey(t Thread, key string) (prev wire.InputAck, dup bool, err error) {
	res, err := r.opts.DB.Exec(`INSERT OR IGNORE INTO idempotency (uid, key, status, body, at) VALUES (?, ?, 202, NULL, ?)`,
		t.UID, keyOf(t, key), r.now().Unix())
	if err != nil {
		return prev, false, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return prev, false, nil
	}
	var body []byte
	if err := r.opts.DB.QueryRow(`SELECT body FROM idempotency WHERE uid = ? AND key = ?`, t.UID, keyOf(t, key)).Scan(&body); err != nil {
		return prev, false, err
	}
	if len(body) == 0 || json.Unmarshal(body, &prev) != nil {
		// The server stopped before it could note the answer. Running the
		// message again could do its work twice.
		prev = wire.InputAck{Seq: t.LastSeq}
	}
	return prev, true, nil
}

// settleKey keeps the answer of a message, or frees the key of one that failed.
func (r *Registry) settleKey(t Thread, key string, ack wire.InputAck, err error) {
	if err != nil {
		_, _ = r.opts.DB.Exec(`DELETE FROM idempotency WHERE uid = ? AND key = ?`, t.UID, keyOf(t, key))
		return
	}
	body, _ := json.Marshal(ack)
	_, _ = r.opts.DB.Exec(`UPDATE idempotency SET status = 200, body = ? WHERE uid = ? AND key = ?`, body, t.UID, keyOf(t, key))
}
