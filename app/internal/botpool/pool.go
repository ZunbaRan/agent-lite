// Package botpool implements Agent Lite's cold/hot BotSessionPool with a
// 5-minute 4-condition eviction guard (ActiveTurn == false && OpenWaits == 0 &&
// ActiveStreams == 0 && DirtyFlushPending == false), reference-counted external
// MCP reaping, zero-instantiation cold JSONL history reads (keeping 20 Bots +
// 10 Groups idle RAM delta < 5 MB), and Private Bot one-way outbound gating.
package botpool

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/botcoord"
	"agentlite/internal/botroster"
)

const (
	// DefaultIdleTimeout evicts idle Bot runtimes after 5 minutes of inactivity.
	DefaultIdleTimeout = 5 * time.Minute
)

var (
	ErrPrivateBotInvisible       = errors.New("target bot not found")
	ErrPrivateOutboundDenied     = errors.New("outbound message from Private Bot requires user confirmation and was denied")
	ErrLogicalSessionUnavailable = errors.New("logical session is terminated or unavailable")
)

// ColdMessage is one persisted transcript turn readable directly from disk
// without instantiating a live agent.Backend.
type ColdMessage struct {
	Seq        int64     `json:"seq"`
	Role       string    `json:"role"` // "user" | "assistant" | "system"
	SenderID   string    `json:"sender_id,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	Text       string    `json:"text"`
	CallID     string    `json:"call_id,omitempty"`
	ResultRef  string    `json:"result_ref,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// SlotSnapshot reports live state of one logical session slot in the pool.
type SlotSnapshot struct {
	LogicalAddress    string    `json:"logical_address"`
	SessionID         string    `json:"session_id"`
	BotID             string    `json:"bot_id"`
	Hot               bool      `json:"hot"`
	ActiveTurn        bool      `json:"active_turn"`
	OpenWaits         int       `json:"open_waits"`
	ActiveStreams     int       `json:"active_streams"`
	DirtyFlushPending bool      `json:"dirty_flush_pending"`
	LastActiveAt      time.Time `json:"last_active_at"`
}

type poolSlot struct {
	logicalAddr       string
	sessionID         string
	botID             string
	backend           agent.Backend
	mcpNames          []string
	activeTurn        bool
	openWaits         int
	activeStreams     int
	dirtyFlushPending bool
	lastActiveAt      time.Time
}

// BackendFactory spawns a hot agent.Backend and reports external MCP server names
// retained by this Bot so the pool can reference-count and reap idle MCP processes.
type BackendFactory func(logicalAddr, sessionID string, bot botroster.BotProfile) (backend agent.Backend, retainedMCPs []string, err error)

// PrivateOutboundConfirmer blocks on a UI confirmation card whenever a Private Bot
// wishes to send a summary out to an ordinary Bot.
type PrivateOutboundConfirmer func(ctx context.Context, fromBot, toBot botroster.BotProfile, summary string) bool

// Options configures a Pool.
type Options struct {
	Roster                 *botroster.Roster
	Coord                  *botcoord.Coordinator
	TranscriptDir          string
	IdleTimeout            time.Duration
	KeepMainResident       bool
	Factory                BackendFactory
	FlushHook              func(logicalAddr, sessionID string) error
	OnMCPZeroRef           func(mcpName string)
	ConfirmPrivateOutbound PrivateOutboundConfirmer
}

// Pool manages cold/hot lifecycle of logical Multi-Bot sessions.
type Pool struct {
	mu                     sync.Mutex
	roster                 *botroster.Roster
	coord                  *botcoord.Coordinator
	transcriptDir          string
	idleTimeout            time.Duration
	keepMainResident       bool
	factory                BackendFactory
	flushHook              func(logicalAddr, sessionID string) error
	onMCPZeroRef           func(mcpName string)
	confirmPrivateOutbound PrivateOutboundConfirmer

	slots        map[string]*poolSlot // logicalAddr -> slot
	mcpRefs      map[string]int       // mcpName -> live hot session refcount
	factoryCalls atomic.Int64

	stopOnce sync.Once
	stopCh   chan struct{}
}

// New creates a new BotSessionPool.
func New(opts Options) (*Pool, error) {
	if opts.Roster == nil {
		return nil, errors.New("botpool: Roster is required")
	}
	tDir := strings.TrimSpace(opts.TranscriptDir)
	if tDir != "" {
		if err := os.MkdirAll(tDir, 0o700); err != nil {
			return nil, err
		}
	}
	idle := opts.IdleTimeout
	if idle <= 0 {
		idle = DefaultIdleTimeout
	}
	return &Pool{
		roster:                 opts.Roster,
		coord:                  opts.Coord,
		transcriptDir:          tDir,
		idleTimeout:            idle,
		keepMainResident:       opts.KeepMainResident,
		factory:                opts.Factory,
		flushHook:              opts.FlushHook,
		onMCPZeroRef:           opts.OnMCPZeroRef,
		confirmPrivateOutbound: opts.ConfirmPrivateOutbound,
		slots:                  map[string]*poolSlot{},
		mcpRefs:                map[string]int{},
		stopCh:                 make(chan struct{}),
	}, nil
}

// StartAutoEvict runs a periodic background sweep evicting idle hot runtimes.
func (p *Pool) StartAutoEvict(interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		tk := time.NewTicker(interval)
		defer tk.Stop()
		for {
			select {
			case <-p.stopCh:
				return
			case now := <-tk.C:
				p.EvictIdle(now)
			}
		}
	}()
}

// Close stops background sweeps and closes all currently hot Backends.
func (p *Pool) Close() error {
	p.stopOnce.Do(func() {
		close(p.stopCh)
	})
	p.mu.Lock()
	var toClose []agent.Backend
	for _, sl := range p.slots {
		if sl.backend != nil {
			toClose = append(toClose, sl.backend)
			sl.backend = nil
		}
	}
	p.slots = map[string]*poolSlot{}
	p.mcpRefs = map[string]int{}
	p.mu.Unlock()

	for _, b := range toClose {
		_ = b.Close()
	}
	return nil
}

// FactoryCallCount returns the total number of hot backend instantiations
// (used by tests to verify cold-read & FTS operations cause 0 instantiations).
func (p *Pool) FactoryCallCount() int64 {
	return p.factoryCalls.Load()
}

// HotCount returns the number of currently resident agent.Backend instances in RAM.
func (p *Pool) HotCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, sl := range p.slots {
		if sl.backend != nil {
			n++
		}
	}
	return n
}

// MCPRefCount returns the active reference count for an external MCP server.
func (p *Pool) MCPRefCount(mcpName string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mcpRefs[mcpName]
}

// Acquire resolves logicalAddr to its active physical sessionId and returns a hot
// agent.Backend, lazily instantiating via Factory if currently cold/evicted.
func (p *Pool) Acquire(logicalAddr string) (agent.Backend, string, error) {
	sessID, ok := p.roster.ResolveLogicalSession(logicalAddr)
	if !ok || sessID == "" {
		return nil, "", fmt.Errorf("%w: %s", ErrLogicalSessionUnavailable, logicalAddr)
	}
	parsed, err := botroster.ParseLogicalAddress(logicalAddr)
	if err != nil {
		return nil, "", err
	}
	botID := parsed.BotID
	if botID == "" {
		botID = botroster.MainBotID
	}
	bot, exists := p.roster.Get(botID, true)
	if !exists {
		return nil, "", botroster.ErrBotNotFound
	}

	p.mu.Lock()
	sl, has := p.slots[parsed.Raw]
	if has && sl.backend != nil && sl.sessionID == sessID {
		sl.lastActiveAt = time.Now()
		b := sl.backend
		p.mu.Unlock()
		return b, sessID, nil
	}
	var staleBackend agent.Backend
	var staleMCPs []string
	if has && sl.backend != nil && sl.sessionID != sessID {
		// Session rolled over via PushThreadPart -> swap cleanly to new session.
		staleBackend = sl.backend
		staleMCPs = slices.Clone(sl.mcpNames)
		sl.backend = nil
		sl.mcpNames = nil
	}
	factory := p.factory
	p.mu.Unlock()

	if staleBackend != nil {
		_ = staleBackend.Close()
		p.releaseMCPRefs(staleMCPs)
	}
	if factory == nil {
		return nil, sessID, errors.New("botpool: BackendFactory is not configured")
	}

	p.factoryCalls.Add(1)
	b, mcps, err := factory(parsed.Raw, sessID, bot)
	if err != nil {
		return nil, "", err
	}

	p.mu.Lock()
	if sl == nil {
		sl = &poolSlot{logicalAddr: parsed.Raw}
		p.slots[parsed.Raw] = sl
	}
	if sl.backend != nil {
		// Another goroutine raced and populated first.
		existing := sl.backend
		p.mu.Unlock()
		_ = b.Close()
		return existing, sessID, nil
	}
	sl.sessionID = sessID
	sl.botID = bot.ID
	sl.backend = b
	sl.mcpNames = uniqueNonEmpty(mcps)
	sl.lastActiveAt = time.Now()
	for _, mName := range sl.mcpNames {
		p.mcpRefs[mName]++
	}
	p.mu.Unlock()
	return b, sessID, nil
}

// UpdateSlotGuards updates the 4 eviction guard flags on logicalAddr.
func (p *Pool) UpdateSlotGuards(logicalAddr string, fn func(activeTurn *bool, openWaits *int, activeStreams *int, dirtyFlush *bool)) {
	parsed, err := botroster.ParseLogicalAddress(logicalAddr)
	if err != nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	sl, ok := p.slots[parsed.Raw]
	if !ok {
		sl = &poolSlot{logicalAddr: parsed.Raw, lastActiveAt: time.Now()}
		p.slots[parsed.Raw] = sl
	}
	fn(&sl.activeTurn, &sl.openWaits, &sl.activeStreams, &sl.dirtyFlushPending)
	sl.lastActiveAt = time.Now()
}

// Touch updates LastActiveAt for logicalAddr (or sets an explicit timestamp in tests).
func (p *Pool) Touch(logicalAddr string, at time.Time) {
	parsed, err := botroster.ParseLogicalAddress(logicalAddr)
	if err != nil {
		return
	}
	p.mu.Lock()
	if sl, ok := p.slots[parsed.Raw]; ok {
		sl.lastActiveAt = at
	}
	p.mu.Unlock()
}

// EvictIdle scans all hot slots and evicts every runtime idle >= IdleTimeout
// that satisfies ALL FOUR eviction guards:
//
//	ActiveTurn == false && OpenWaits == 0 && ActiveStreams == 0 && DirtyFlushPending == false
func (p *Pool) EvictIdle(now time.Time) []string {
	type victim struct {
		addr    string
		sessID  string
		backend agent.Backend
		mcps    []string
	}
	var victims []victim

	// Cross-check open waits from SQLite Coordinator if attached.
	coordOpenByBot := map[string]int{}
	if p.coord != nil {
		if waits, err := p.coord.ListOpenWaits(""); err == nil {
			for _, w := range waits {
				if wk, err := p.coord.GetWork(w.WorkID); err == nil {
					coordOpenByBot[wk.LogicalAddress]++
				}
			}
		}
	}

	p.mu.Lock()
	for addr, sl := range p.slots {
		if sl.backend == nil {
			continue
		}
		if p.keepMainResident && addr == botroster.MainBotID {
			continue
		}
		if now.Sub(sl.lastActiveAt) < p.idleTimeout {
			continue
		}
		if sl.activeTurn || sl.openWaits > 0 || coordOpenByBot[addr] > 0 || sl.activeStreams > 0 || sl.dirtyFlushPending {
			continue
		}
		victims = append(victims, victim{
			addr:    addr,
			sessID:  sl.sessionID,
			backend: sl.backend,
			mcps:    slices.Clone(sl.mcpNames),
		})
		sl.backend = nil
		sl.mcpNames = nil
		// Remove completely idle metadata slot so 100s of historical task/room threads retain 0 map bloat.
		delete(p.slots, addr)
	}
	flush := p.flushHook
	p.mu.Unlock()

	var evicted []string
	for _, v := range victims {
		if flush != nil {
			_ = flush(v.addr, v.sessID)
		}
		_ = v.backend.Close()
		p.releaseMCPRefs(v.mcps)
		evicted = append(evicted, v.addr)
	}
	return evicted
}

func (p *Pool) releaseMCPRefs(mcps []string) {
	if len(mcps) == 0 {
		return
	}
	var zeroed []string
	p.mu.Lock()
	for _, name := range mcps {
		if p.mcpRefs[name] > 0 {
			p.mcpRefs[name]--
			if p.mcpRefs[name] == 0 {
				delete(p.mcpRefs, name)
				zeroed = append(zeroed, name)
			}
		}
	}
	cb := p.onMCPZeroRef
	p.mu.Unlock()

	if cb != nil {
		for _, name := range zeroed {
			cb(name)
		}
	}
}

// Snapshots returns point-in-time status of all tracked slots without waking cold bots.
func (p *Pool) Snapshots() []SlotSnapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]SlotSnapshot, 0, len(p.slots))
	for _, sl := range p.slots {
		out = append(out, SlotSnapshot{
			LogicalAddress:    sl.logicalAddr,
			SessionID:         sl.sessionID,
			BotID:             sl.botID,
			Hot:               sl.backend != nil,
			ActiveTurn:        sl.activeTurn,
			OpenWaits:         sl.openWaits,
			ActiveStreams:     sl.activeStreams,
			DirtyFlushPending: sl.dirtyFlushPending,
			LastActiveAt:      sl.lastActiveAt,
		})
	}
	return out
}

// ---------- Cold Read Zero-Wake Transcript Helpers ----------

func (p *Pool) transcriptPath(sessionID string) string {
	safe := strings.NewReplacer("/", "_", "\\", "_", ":", "_", "..", "_").Replace(strings.TrimSpace(sessionID))
	if safe == "" {
		safe = "main"
	}
	return filepath.Join(p.transcriptDir, safe+".jsonl")
}

// AppendColdMessage persists one message directly to the session's disk JSONL
// without instantiating a hot Backend.
func (p *Pool) AppendColdMessage(sessionID string, msg ColdMessage) error {
	if p.transcriptDir == "" {
		return nil
	}
	if msg.CreatedAt.IsZero() {
		msg.CreatedAt = time.Now().UTC()
	}
	path := p.transcriptPath(sessionID)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	_, err = f.Write(append(raw, '\n'))
	return err
}

// ColdReadHistory reads persisted JSONL history for logicalAddr directly from disk
// with ZERO hot Backend instantiation (FactoryCallCount stays unchanged).
func (p *Pool) ColdReadHistory(logicalAddr string, limit int) ([]ColdMessage, error) {
	if p.transcriptDir == "" {
		return nil, nil
	}
	sessID, ok := p.roster.ResolveLogicalSession(logicalAddr)
	if !ok || sessID == "" {
		return nil, nil
	}
	f, err := os.Open(p.transcriptPath(sessID))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var all []ColdMessage
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 2*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var m ColdMessage
		if json.Unmarshal([]byte(line), &m) == nil {
			all = append(all, m)
		}
	}
	if limit > 0 && len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, sc.Err()
}

// ---------- Private Bot One-Way Privacy Gate ----------

// CheckBotCallPermission enforces Private Bot invisibility and one-way outbound confirmation:
//  1. No peer Bot may ever discover or message a Private Bot (returns ErrPrivateBotInvisible).
//  2. If callerBot IS a Private Bot attempting to send a summary out to an ordinary Bot,
//     it MUST pass a live UI confirmation card every time (ConfirmPrivateOutbound).
func (p *Pool) CheckBotCallPermission(ctx context.Context, callerBotID, targetBotIDOrHandle, summaryPreview string) (caller, target botroster.BotProfile, err error) {
	caller, ok := p.roster.Get(callerBotID, true)
	if !ok {
		return botroster.BotProfile{}, botroster.BotProfile{}, botroster.ErrBotNotFound
	}
	// Peer bots NEVER resolve Private targets (allowPrivate = false).
	target, ok = p.roster.Get(targetBotIDOrHandle, false)
	if !ok || target.Private {
		return botroster.BotProfile{}, botroster.BotProfile{}, fmt.Errorf("%w: %s", ErrPrivateBotInvisible, targetBotIDOrHandle)
	}
	if caller.Private && target.ID != caller.ID {
		p.mu.Lock()
		confirmer := p.confirmPrivateOutbound
		p.mu.Unlock()
		if confirmer == nil || !confirmer(ctx, caller, target, summaryPreview) {
			return caller, target, ErrPrivateOutboundDenied
		}
	}
	return caller, target, nil
}

func uniqueNonEmpty(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
