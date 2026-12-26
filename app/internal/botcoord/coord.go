package botcoord

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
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

	_ "modernc.org/sqlite"
)

// Priority ranks in the ready scheduling queue (lower rank = higher priority).
const (
	PriorityUserInteraction  = 0
	PriorityCoordReceipt     = 1
	PriorityBackgroundNotice = 2
)

var (
	ErrWaitCycleDetected = errors.New("directed wait cycle detected")
	ErrWorkNotFound      = errors.New("coordination work not found")
	ErrCallNotFound      = errors.New("coordination call not found")
	ErrFanOutTooWide     = errors.New("fan-out has too many targets")
	ErrInvalidFanOut     = errors.New("invalid fan-out request")
)

// MaxFanOutTargets caps how many children one DispatchFanOut may start.
const MaxFanOutTargets = 16

// CycleError reports a 100%-intercepted directed wait cycle before any deadlock can form.
type CycleError struct {
	Cycle []string `json:"cycle"`
}

func (e *CycleError) Error() string {
	return fmt.Sprintf("%s: %s (use non-blocking note_bot or return partial conclusion first)",
		ErrWaitCycleDetected.Error(), strings.Join(e.Cycle, " -> "))
}

func (e *CycleError) Unwrap() error { return ErrWaitCycleDetected }

// AddressResolver validates whether a logical return_address still points to a
// live context ("", false if a task terminated or a bot left/dissolved a room).
type AddressResolver func(logicalAddr string) (sessionID string, ok bool)

// Config configures the SQLite coordination state machine.
type Config struct {
	DBPath               string // e.g. ~/.agent_lite/state/bots_coord.sqlite
	HandoffDir           string // defaults to <dirname(DBPath)>/handoff-results
	MaxInlineResultBytes int    // defaults to 2048
	StagnationThreshold  int    // defaults to 3
	AddressResolver      AddressResolver
}

// WorkRecord mirrors one row in the works table.
type WorkRecord struct {
	WorkID            string   `json:"work_id"`
	WorkRef           string   `json:"work_ref"`
	BotID             string   `json:"bot_id"`
	Kind              string   `json:"kind"`
	LogicalAddress    string   `json:"logical_address"`
	Status            string   `json:"status"`
	PauseReason       string   `json:"pause_reason,omitempty"`
	Priority          int      `json:"priority"`
	Revision          int      `json:"revision"`
	RootWorkID        string   `json:"root_work_id"`
	ParentWorkID      string   `json:"parent_work_id,omitempty"`
	CallerBotID       string   `json:"caller_bot_id,omitempty"`
	RoomID            string   `json:"room_id,omitempty"`
	Title             string   `json:"title,omitempty"`
	GoalText          string   `json:"goal_text,omitempty"`
	GoalKey           string   `json:"goal_key,omitempty"`
	ClaimKeys         []string `json:"claim_keys,omitempty"`
	ProgressSignature string   `json:"progress_signature,omitempty"`
	StagnationCount   int      `json:"stagnation_count,omitempty"`
	ResultSummary     string   `json:"result_summary,omitempty"`
	ResultRef         string   `json:"result_ref,omitempty"`
	CreatedAt         int64    `json:"created_at"`
	UpdatedAt         int64    `json:"updated_at"`
}

// CallRecord mirrors one row in the calls table.
type CallRecord struct {
	CallID         string `json:"call_id"`
	ParentWorkID   string `json:"parent_work_id"`
	ChildWorkID    string `json:"child_work_id"`
	CallerBotID    string `json:"caller_bot_id"`
	CalleeBotID    string `json:"callee_bot_id"`
	ReturnAddress  string `json:"return_address"`
	Status         string `json:"status"`
	DeliveryStatus string `json:"delivery_status"`
	ResultSummary  string `json:"result_summary,omitempty"`
	ResultRef      string `json:"result_ref,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	SettledAt      int64  `json:"settled_at,omitempty"`
	OriginSession  string `json:"origin_session,omitempty"` // conversation the caller spoke in
}

// WaitRecord mirrors one row in the waits table.
type WaitRecord struct {
	WaitID       string `json:"wait_id"`
	WorkID       string `json:"work_id"`
	Kind         string `json:"kind"`
	TargetID     string `json:"target_id"`
	TargetWorkID string `json:"target_work_id,omitempty"`
	Required     bool   `json:"required"`
	Status       string `json:"status"`
	CreatedAt    int64  `json:"created_at"`
	ResolvedAt   int64  `json:"resolved_at,omitempty"`
}

// InboxItem mirrors one strictly-ordered inbox message on a work unit.
type InboxItem struct {
	WorkID      string `json:"work_id"`
	Seq         int64  `json:"seq"`
	DedupKey    string `json:"dedup_key"`
	Kind        string `json:"kind"`
	FromBotID   string `json:"from_bot_id,omitempty"`
	CallID      string `json:"call_id,omitempty"`
	Wake        bool   `json:"wake"`
	PayloadJSON string `json:"payload_json"`
	ReadAt      int64  `json:"read_at,omitempty"`
	CreatedAt   int64  `json:"created_at"`

	// Taken from the call the item belongs to; empty for notes and revisions.
	ReturnAddress string `json:"return_address,omitempty"`
	OriginSession string `json:"origin_session,omitempty"`
}

// ReadyItem represents one runnable work item popped or listed from ready.
type ReadyItem struct {
	ReadyID        int64  `json:"ready_id"`
	WorkID         string `json:"work_id"`
	BotID          string `json:"bot_id"`
	LogicalAddress string `json:"logical_address"`
	PriorityRank   int    `json:"priority_rank"`
	Reason         string `json:"reason,omitempty"`
	EnqueuedAt     int64  `json:"enqueued_at"`
}

// DispatchRequest describes a cross-Bot call (message_bot or delegate_work).
type DispatchRequest struct {
	ParentWorkID      string // optional; auto-ensures caller foreground work when empty
	CallerBotID       string
	CallerReturnAddr  string // logical return_address (e.g. "main", "foreground:bot-a", "room:grp:bot-a")
	CalleeBotID       string
	CalleeLogicalAddr string // optional; defaults to "task:<childWorkId>" if SpawnTask else "foreground:<calleeBotId>"
	RoomID            string // optional room context
	Title             string
	Goal              string
	Context           string
	SpawnTask         bool // true => isolated task:<workId>; false => foreground:<calleeBotId> (or room_work)
	BlockingWait      bool // true => creates required=1 wait edge and checks DetectWaitCycle
	Required          *bool
	DedupKey          string
	OriginSession     string // conversation the caller spoke in; defaults to "main"
}

// DispatchResult reports the outcome of DispatchCall.
type DispatchResult struct {
	CallID       string `json:"call_id,omitempty"`
	WaitID       string `json:"wait_id,omitempty"`
	ParentWorkID string `json:"parent_work_id"`
	ChildWorkID  string `json:"child_work_id"`
	ChildAddress string `json:"child_address"`
	Coalesced    bool   `json:"coalesced"`
	Revision     int    `json:"revision"`
}

// SettleRequest settles an open CallRecord and evaluates the parent's fan-out barrier
// and 4D SHA-256 stagnation circuit breaker.
type SettleRequest struct {
	CallID              string
	Status              string // "done" | "failed" | "stopped"
	ResultText          string
	WorkspaceDiffDigest string
	ErrorSignature      string
}

// SettleResult reports barrier & stagnation outcomes after settling a call.
type SettleResult struct {
	CallID            string `json:"call_id"`
	ParentWorkID      string `json:"parent_work_id"`
	DeliveryStatus    string `json:"delivery_status"` // "delivered" | "dropped_stale"
	ResultSummary     string `json:"result_summary"`
	ResultRef         string `json:"result_ref,omitempty"`
	OpenRequiredWaits int    `json:"open_required_waits"`
	WokeParent        bool   `json:"woke_parent"`
	PausedNoProgress  bool   `json:"paused_no_progress"`
	StagnationCount   int    `json:"stagnation_count"`
	ProgressSignature string `json:"progress_signature,omitempty"`
}

// StatusSnapshot summarizes global coordination state for UI badges and `coord status`.
type StatusSnapshot struct {
	ActiveWorks   int          `json:"active_works"`
	InFlightTasks int          `json:"in_flight_tasks"`
	OpenCalls     int          `json:"open_calls"`
	OpenWaits     int          `json:"open_waits"`
	PausedWorks   int          `json:"paused_works"`
	ReadyCount    int          `json:"ready_count"`
	Works         []WorkRecord `json:"works,omitempty"`
	Ready         []ReadyItem  `json:"ready,omitempty"`
}

// Coordinator manages the 5-table SQLite coordination state machine.
type Coordinator struct {
	mu                  sync.Mutex
	dbPath              string
	handoffDir          string
	maxInlineBytes      int
	stagnationThreshold int
	addrResolver        AddressResolver
	db                  *sql.DB

	revision atomic.Uint64
	onChange atomic.Pointer[func()]
}

// Open opens or initializes the SQLite WAL coordination database.
func Open(cfg Config) (*Coordinator, error) {
	dbPath := strings.TrimSpace(cfg.DBPath)
	if dbPath == "" {
		return nil, errors.New("botcoord: DBPath is required")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return nil, fmt.Errorf("botcoord: create db dir: %w", err)
	}
	handoffDir := strings.TrimSpace(cfg.HandoffDir)
	if handoffDir == "" {
		handoffDir = filepath.Join(filepath.Dir(dbPath), "handoff-results")
	}
	maxInline := cfg.MaxInlineResultBytes
	if maxInline <= 0 {
		maxInline = DefaultMaxInlineResultBytes
	}
	thresh := cfg.StagnationThreshold
	if thresh <= 0 {
		thresh = DefaultStagnationThreshold
	}

	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(ON)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("botcoord: open sqlite: %w", err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(coordSchemaDDL); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("botcoord: init schema: %w", err)
	}
	if err := migrateOriginSession(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("botcoord: migrate calls: %w", err)
	}

	return &Coordinator{
		dbPath:              dbPath,
		handoffDir:          handoffDir,
		maxInlineBytes:      maxInline,
		stagnationThreshold: thresh,
		addrResolver:        cfg.AddressResolver,
		db:                  db,
	}, nil
}

// Close closes the underlying SQLite connection.
func (c *Coordinator) Close() error {
	if c == nil || c.db == nil {
		return nil
	}
	return c.db.Close()
}

// SetAddressResolver updates the logical return_address liveness checker.
func (c *Coordinator) SetAddressResolver(fn AddressResolver) {
	c.mu.Lock()
	c.addrResolver = fn
	c.mu.Unlock()
}

// DB exposes the raw *sql.DB for white-box trigger invariant tests.
func (c *Coordinator) DB() *sql.DB { return c.db }

// HandoffDir returns the spill-to-disk directory for oversized call results.
func (c *Coordinator) HandoffDir() string { return c.handoffDir }

func newCoordID(prefix string) string {
	var b [5]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

func defaultForegroundAddr(botID string) string {
	id := strings.TrimSpace(botID)
	if id == "" || id == "main" {
		return "main"
	}
	return "foreground:" + id
}

// EnsureForegroundWork returns (or creates) the unique active foreground work
// for botID without forcing a wakeup unless enqueuePriority >= 0.
func (c *Coordinator) EnsureForegroundWork(botID, logicalAddr string, enqueuePriority int) (WorkRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return WorkRecord{}, err
	}
	defer tx.Rollback()

	rec, err := c.ensureForegroundWorkTx(tx, botID, logicalAddr, enqueuePriority)
	if err != nil {
		return WorkRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorkRecord{}, err
	}
	return rec, nil
}

func (c *Coordinator) ensureForegroundWorkTx(tx *sql.Tx, botID, logicalAddr string, enqueuePriority int) (WorkRecord, error) {
	bid := strings.TrimSpace(botID)
	if bid == "" {
		bid = "main"
	}
	addr := strings.TrimSpace(logicalAddr)
	if addr == "" {
		addr = defaultForegroundAddr(bid)
	}
	var existingID string
	err := tx.QueryRow(`
		SELECT work_id FROM works
		WHERE bot_id = ? AND kind = 'foreground' AND status NOT IN ('done','failed','stopped')
		LIMIT 1`, bid).Scan(&existingID)
	now := time.Now().UnixMilli()
	if err == nil && existingID != "" {
		if enqueuePriority >= 0 {
			if _, err := tx.Exec(`UPDATE works SET status = CASE WHEN status = 'idle' THEN 'queued' ELSE status END, updated_at = ? WHERE work_id = ?`, now, existingID); err != nil {
				return WorkRecord{}, err
			}
			if err := enqueueReadyTx(tx, existingID, bid, addr, enqueuePriority, "foreground_wake", now); err != nil {
				return WorkRecord{}, err
			}
		}
		return getWorkTx(tx, existingID)
	}

	wid := newCoordID("wk")
	wref := "#W" + strings.ToUpper(strings.TrimPrefix(wid, "wk-"))[:6]
	initStatus := "idle"
	if enqueuePriority >= 0 {
		initStatus = "queued"
	}
	_, err = tx.Exec(`
		INSERT INTO works (
			work_id, work_ref, bot_id, kind, logical_address, status, priority, revision,
			root_work_id, created_at, updated_at
		) VALUES (?, ?, ?, 'foreground', ?, ?, ?, 1, ?, ?, ?)`,
		wid, wref, bid, addr, initStatus, max(0, enqueuePriority), wid, now, now)
	if err != nil {
		return WorkRecord{}, err
	}
	if enqueuePriority >= 0 {
		if err := enqueueReadyTx(tx, wid, bid, addr, enqueuePriority, "foreground_init", now); err != nil {
			return WorkRecord{}, err
		}
	}
	return getWorkTx(tx, wid)
}

// DetectWaitCycle performs a BFS traversal over open edges in `waits` starting
// from targetWorkID to test whether parentWorkID is reachable. If reachable,
// adding parentWorkID -> targetWorkID would form a cycle, and the full cycle
// trajectory [parentWorkID, ..., targetWorkID, parentWorkID] is returned.
func (c *Coordinator) DetectWaitCycle(parentWorkID, targetWorkID string) (cycle []string, hasCycle bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	cycle, hasCycle, err = detectWaitCycleTx(tx, parentWorkID, []string{targetWorkID})
	return cycle, hasCycle, err
}

func detectWaitCycleTx(tx *sql.Tx, parentWorkID string, seedTargetWorks []string) ([]string, bool, error) {
	pID := strings.TrimSpace(parentWorkID)
	if pID == "" {
		return nil, false, nil
	}
	type node struct {
		id   string
		path []string
	}
	visited := map[string]bool{}
	var queue []node
	for _, seed := range seedTargetWorks {
		seed = strings.TrimSpace(seed)
		if seed == "" || visited[seed] {
			continue
		}
		if seed == pID {
			return []string{pID, pID}, true, nil
		}
		visited[seed] = true
		queue = append(queue, node{id: seed, path: []string{pID, seed}})
	}

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		rows, err := tx.Query(`
			SELECT DISTINCT target_work_id FROM waits
			WHERE work_id = ? AND status = 'open' AND target_work_id != ''`, cur.id)
		if err != nil {
			return nil, false, err
		}
		var nexts []string
		for rows.Next() {
			var nxt string
			if err := rows.Scan(&nxt); err == nil && nxt != "" {
				nexts = append(nexts, nxt)
			}
		}
		rows.Close()

		for _, nxt := range nexts {
			if nxt == pID {
				return append(slices.Clone(cur.path), pID), true, nil
			}
			if !visited[nxt] {
				visited[nxt] = true
				queue = append(queue, node{
					id:   nxt,
					path: append(slices.Clone(cur.path), nxt),
				})
			}
		}
	}
	return nil, false, nil
}

// collectBotActiveWaitingWorksTx finds all currently waiting works owned by botID
// so bot-level mutual calls (Bot A's W_A waits on Bot B's task W_B, and W_B tries
// to call Bot A) are also 100% caught by DetectWaitCycle.
func collectBotActiveWaitingWorksTx(tx *sql.Tx, botID string) ([]string, error) {
	rows, err := tx.Query(`
		SELECT work_id FROM works
		WHERE bot_id = ? AND status = 'waiting'`, strings.TrimSpace(botID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

// AddExplicitWait inserts an explicit blocking wait edge after passing BFS cycle detection.
func (c *Coordinator) AddExplicitWait(workID, kind, targetID, targetWorkID string, required bool) (WaitRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return WaitRecord{}, err
	}
	defer tx.Rollback()

	if targetWorkID != "" {
		if cycle, hasCycle, err := detectWaitCycleTx(tx, workID, []string{targetWorkID}); err != nil {
			return WaitRecord{}, err
		} else if hasCycle {
			return WaitRecord{}, &CycleError{Cycle: cycle}
		}
	}

	now := time.Now().UnixMilli()
	waitID := newCoordID("wt")
	reqInt := 0
	if required {
		reqInt = 1
	}
	if _, err := tx.Exec(`
		INSERT INTO waits (wait_id, work_id, kind, target_id, target_work_id, required, status, created_at)
		VALUES (?, ?, ?, ?, ?, ?, 'open', ?)`,
		waitID, workID, kind, targetID, targetWorkID, reqInt, now); err != nil {
		return WaitRecord{}, err
	}
	if required {
		if _, err := tx.Exec(`UPDATE works SET status = 'waiting', updated_at = ? WHERE work_id = ?`, now, workID); err != nil {
			return WaitRecord{}, err
		}
		_, _ = tx.Exec(`DELETE FROM ready WHERE work_id = ?`, workID)
	}
	if err := tx.Commit(); err != nil {
		return WaitRecord{}, err
	}
	return WaitRecord{
		WaitID:       waitID,
		WorkID:       workID,
		Kind:         kind,
		TargetID:     targetID,
		TargetWorkID: targetWorkID,
		Required:     required,
		Status:       "open",
		CreatedAt:    now,
	}, nil
}

// DispatchCall dispatches a cross-Bot request (supporting BFS wait-cycle prevention,
// goal_key / claim_keys admission deduplication into kind='revise', and fan-out waits).
func (c *Coordinator) DispatchCall(req DispatchRequest) (DispatchResult, error) {
	p, err := prepareDispatch(req)
	if err != nil {
		return DispatchResult{}, err
	}

	changed := false
	defer func() { c.changed(changed) }() // after the lock is released
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return DispatchResult{}, err
	}
	defer tx.Rollback()

	res, err := c.dispatchCallTx(tx, p, time.Now().UnixMilli())
	if err != nil {
		return DispatchResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return DispatchResult{}, err
	}
	changed = true
	return res, nil
}

// preparedDispatch is a DispatchRequest whose required fields were checked
// and normalized before any lock or transaction is taken.
type preparedDispatch struct {
	req       DispatchRequest
	callerBot string
	calleeBot string
	goal      string
	origin    string
}

// prepareDispatch runs the per-request checks DispatchCall needs before it
// touches the database.
func prepareDispatch(req DispatchRequest) (preparedDispatch, error) {
	callerBot := strings.TrimSpace(req.CallerBotID)
	if callerBot == "" {
		callerBot = "main"
	}
	calleeBot := strings.TrimSpace(req.CalleeBotID)
	if calleeBot == "" {
		return preparedDispatch{}, errors.New("callee_bot_id is required")
	}
	goal := strings.TrimSpace(req.Goal)
	if goal == "" {
		return preparedDispatch{}, errors.New("goal is required")
	}
	origin := strings.TrimSpace(req.OriginSession)
	if origin == "" {
		origin = defaultOriginSession
	}
	return preparedDispatch{req: req, callerBot: callerBot, calleeBot: calleeBot, goal: goal, origin: origin}, nil
}

// dispatchCallTx performs one dispatch inside tx without committing, so
// DispatchFanOut can roll back every child when any one of them fails.
// The caller holds c.mu.
func (c *Coordinator) dispatchCallTx(tx *sql.Tx, p preparedDispatch, now int64) (DispatchResult, error) {
	req := p.req
	callerBot := p.callerBot
	calleeBot := p.calleeBot
	goal := p.goal
	origin := p.origin
	var err error

	returnAddr := strings.TrimSpace(req.CallerReturnAddr)
	if returnAddr == "" {
		if req.RoomID != "" {
			returnAddr = "room:" + strings.TrimSpace(req.RoomID) + ":" + callerBot
		} else {
			returnAddr = defaultForegroundAddr(callerBot)
		}
	}

	// 1. Resolve or create parent work unit.
	var parentWork WorkRecord
	if strings.TrimSpace(req.ParentWorkID) != "" {
		parentWork, err = getWorkTx(tx, strings.TrimSpace(req.ParentWorkID))
		if err != nil {
			return DispatchResult{}, err
		}
	} else {
		parentWork, err = c.ensureForegroundWorkTx(tx, callerBot, returnAddr, -1)
		if err != nil {
			return DispatchResult{}, err
		}
	}

	goalKey := NormalizeGoalKey(goal)
	claimKeys := ExtractClaimKeys(goal)
	claimJSON, _ := json.Marshal(claimKeys)

	// 2. If BlockingWait is requested, check bot-level waiting works on calleeBot FIRST
	// before creating or coalescing so A -> B -> A and A -> B -> C -> A are 100% intercepted.
	if req.BlockingWait {
		calleeWaiting, err := collectBotActiveWaitingWorksTx(tx, calleeBot)
		if err != nil {
			return DispatchResult{}, err
		}
		if len(calleeWaiting) > 0 {
			if cycle, hasCycle, err := detectWaitCycleTx(tx, parentWork.WorkID, calleeWaiting); err != nil {
				return DispatchResult{}, err
			} else if hasCycle {
				return DispatchResult{}, &CycleError{Cycle: cycle}
			}
		}
	}

	// 3. Admission Deduplication & kind='revise' Coalescing:
	// Check if calleeBot already has an active in-flight work from the same callerBot
	// matching goal_key or overlapping claim_keys.
	if existing, found, err := findCoalesceTargetTx(tx, callerBot, calleeBot, req.RoomID, goalKey, claimKeys); err != nil {
		return DispatchResult{}, err
	} else if found {
		if req.BlockingWait {
			if cycle, hasCycle, err := detectWaitCycleTx(tx, parentWork.WorkID, []string{existing.WorkID}); err != nil {
				return DispatchResult{}, err
			} else if hasCycle {
				return DispatchResult{}, &CycleError{Cycle: cycle}
			}
		}
		newRev := existing.Revision + 1
		mergedClaims := mergeStringSlices(existing.ClaimKeys, claimKeys)
		mergedClaimsJSON, _ := json.Marshal(mergedClaims)
		if _, err := tx.Exec(`
			UPDATE works
			SET revision = ?, claim_keys_json = ?, goal_text = ?, updated_at = ?
			WHERE work_id = ?`,
			newRev, string(mergedClaimsJSON), existing.GoalText+"\n[Revise] "+goal, now, existing.WorkID); err != nil {
			return DispatchResult{}, err
		}
		payload, _ := json.Marshal(map[string]any{
			"goal":           goal,
			"context":        req.Context,
			"origin_session": origin,
			"revision":       newRev,
			"advisory": fmt.Sprintf("这是对当前在途任务的补充说明（revision %d），请勿推倒重来，在现有进展基础上增量合并。", newRev),
		})
		dedup := strings.TrimSpace(req.DedupKey)
		if dedup == "" {
			dedup = newCoordID("rev")
		}
		if _, err := insertInboxTx(tx, existing.WorkID, dedup, "revise", callerBot, "", true, string(payload), now); err != nil {
			return DispatchResult{}, err
		}
		if existing.Status == "idle" {
			_, _ = tx.Exec(`UPDATE works SET status = 'queued', updated_at = ? WHERE work_id = ?`, now, existing.WorkID)
		}
		if existing.Status != "waiting" && existing.Status != "paused" {
			if err := enqueueReadyTx(tx, existing.WorkID, calleeBot, existing.LogicalAddress, PriorityCoordReceipt, "revise", now); err != nil {
				return DispatchResult{}, err
			}
		}
		return DispatchResult{
			ParentWorkID: parentWork.WorkID,
			ChildWorkID:  existing.WorkID,
			ChildAddress: existing.LogicalAddress,
			Coalesced:    true,
			Revision:     newRev,
		}, nil
	}

	// 4. Create or select child work unit on calleeBot.
	var childWorkID, childAddr, childKind string
	if req.RoomID != "" {
		childKind = "room_work"
		childWorkID = newCoordID("wk")
		childAddr = strings.TrimSpace(req.CalleeLogicalAddr)
		if childAddr == "" {
			childAddr = "room:" + strings.TrimSpace(req.RoomID) + ":" + calleeBot
		}
	} else if req.SpawnTask {
		childKind = "task"
		childWorkID = newCoordID("wk")
		childAddr = strings.TrimSpace(req.CalleeLogicalAddr)
		if childAddr == "" {
			childAddr = "task:" + childWorkID
		}
	} else {
		// Use or create callee's foreground work; if it already exists, check BFS cycle against it!
		fg, err := c.ensureForegroundWorkTx(tx, calleeBot, req.CalleeLogicalAddr, -1)
		if err != nil {
			return DispatchResult{}, err
		}
		if req.BlockingWait {
			if cycle, hasCycle, err := detectWaitCycleTx(tx, parentWork.WorkID, []string{fg.WorkID}); err != nil {
				return DispatchResult{}, err
			} else if hasCycle {
				return DispatchResult{}, &CycleError{Cycle: cycle}
			}
		}
		childWorkID = fg.WorkID
		childAddr = fg.LogicalAddress
		childKind = "foreground"
		_, err = tx.Exec(`
			UPDATE works
			SET status = CASE WHEN status IN ('idle','queued') THEN 'queued' ELSE status END,
			    root_work_id = ?, parent_work_id = ?, caller_bot_id = ?,
			    title = CASE WHEN ? != '' THEN ? ELSE title END,
			    goal_text = ?, goal_key = ?, claim_keys_json = ?, updated_at = ?
			WHERE work_id = ?`,
			parentWork.RootWorkID, parentWork.WorkID, callerBot,
			strings.TrimSpace(req.Title), strings.TrimSpace(req.Title),
			goal, goalKey, string(claimJSON), now, childWorkID)
		if err != nil {
			return DispatchResult{}, err
		}
	}

	if childKind != "foreground" {
		wref := "#W" + strings.ToUpper(strings.TrimPrefix(childWorkID, "wk-"))[:6]
		rootID := parentWork.RootWorkID
		if rootID == "" {
			rootID = parentWork.WorkID
		}
		_, err = tx.Exec(`
			INSERT INTO works (
				work_id, work_ref, bot_id, kind, logical_address, status, priority, revision,
				root_work_id, parent_work_id, caller_bot_id, room_id, title, goal_text,
				goal_key, claim_keys_json, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, 'queued', 1, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			childWorkID, wref, calleeBot, childKind, childAddr,
			rootID, parentWork.WorkID, callerBot, strings.TrimSpace(req.RoomID),
			strings.TrimSpace(req.Title), goal, goalKey, string(claimJSON), now, now)
		if err != nil {
			return DispatchResult{}, err
		}
	}

	// 5. Final work-to-work BFS check before inserting call & wait edge.
	if req.BlockingWait {
		if cycle, hasCycle, err := detectWaitCycleTx(tx, parentWork.WorkID, []string{childWorkID}); err != nil {
			return DispatchResult{}, err
		} else if hasCycle {
			return DispatchResult{}, &CycleError{Cycle: cycle}
		}
	}

	callID := newCoordID("call")
	_, err = tx.Exec(`
		INSERT INTO calls (
			call_id, parent_work_id, child_work_id, caller_bot_id, callee_bot_id,
			return_address, status, delivery_status, created_at, origin_session
		) VALUES (?, ?, ?, ?, ?, ?, 'open', 'pending', ?, ?)`,
		callID, parentWork.WorkID, childWorkID, callerBot, calleeBot, returnAddr, now, origin)
	if err != nil {
		return DispatchResult{}, err
	}

	reqPayload, _ := json.Marshal(map[string]any{
		"call_id":        callID,
		"from_bot_id":    callerBot,
		"return_address": returnAddr,
		"room_id":        req.RoomID,
		"title":          req.Title,
		"goal":           goal,
		"context":        req.Context,
	})
	dedup := strings.TrimSpace(req.DedupKey)
	if dedup == "" {
		dedup = "req:" + callID
	}
	if _, err := insertInboxTx(tx, childWorkID, dedup, "request", callerBot, callID, true, string(reqPayload), now); err != nil {
		return DispatchResult{}, err
	}
	if err := enqueueReadyTx(tx, childWorkID, calleeBot, childAddr, PriorityCoordReceipt, "call:"+callID, now); err != nil {
		return DispatchResult{}, err
	}

	var waitID string
	if req.BlockingWait {
		waitID = newCoordID("wt")
		reqInt := 1
		if req.Required != nil && !*req.Required {
			reqInt = 0
		}
		if _, err := tx.Exec(`
			INSERT INTO waits (wait_id, work_id, kind, target_id, target_work_id, required, status, created_at)
			VALUES (?, ?, 'call', ?, ?, ?, 'open', ?)`,
			waitID, parentWork.WorkID, callID, childWorkID, reqInt, now); err != nil {
			return DispatchResult{}, err
		}
		if reqInt == 1 {
			if _, err := tx.Exec(`UPDATE works SET status = 'waiting', updated_at = ? WHERE work_id = ?`, now, parentWork.WorkID); err != nil {
				return DispatchResult{}, err
			}
			_, _ = tx.Exec(`DELETE FROM ready WHERE work_id = ?`, parentWork.WorkID)
		}
	}

	return DispatchResult{
		CallID:       callID,
		WaitID:       waitID,
		ParentWorkID: parentWork.WorkID,
		ChildWorkID:  childWorkID,
		ChildAddress: childAddr,
		Revision:     1,
	}, nil
}

// DispatchFanOut atomically dispatches multiple parallel blocking child calls from
// one parent work, arming a single-settlement fan-out barrier across all children.
// Every target is validated before any child is dispatched, and all children
// are written in one transaction: on any error nothing is dispatched.
func (c *Coordinator) DispatchFanOut(requests []DispatchRequest) ([]DispatchResult, error) {
	if len(requests) == 0 {
		return nil, nil
	}
	prepared, err := prepareFanOut(requests)
	if err != nil {
		return nil, err
	}

	changed := false
	defer func() { c.changed(changed) }() // after the lock is released
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	out := make([]DispatchResult, 0, len(prepared))
	var sharedParent string
	for i := range prepared {
		p := prepared[i]
		if sharedParent != "" && strings.TrimSpace(p.req.ParentWorkID) == "" {
			p.req.ParentWorkID = sharedParent
		}
		res, err := c.dispatchCallTx(tx, p, time.Now().UnixMilli())
		if err != nil {
			return nil, fmt.Errorf("fan-out target %d (%s): %w", i+1, p.calleeBot, err)
		}
		sharedParent = res.ParentWorkID
		out = append(out, res)
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	changed = true
	return out, nil
}

// prepareFanOut validates a whole fan-out before anything is dispatched: the
// target count cap, each target's required fields, one caller and one parent
// work for the shared barrier, and no callee named twice with different
// goals (identical duplicates collapse into one target).
func prepareFanOut(requests []DispatchRequest) ([]preparedDispatch, error) {
	// Inputs far past the cap are refused before any per-target work; the
	// exact cap applies to distinct targets after duplicates collapse.
	if len(requests) > 4*MaxFanOutTargets {
		return nil, fmt.Errorf("%w: %d targets exceeds the limit of %d", ErrFanOutTooWide, len(requests), MaxFanOutTargets)
	}
	prepared := make([]preparedDispatch, 0, len(requests))
	seenCallee := make(map[string]string, len(requests))
	var caller, parent string
	for i, r := range requests {
		r.BlockingWait = true
		p, err := prepareDispatch(r)
		if err != nil {
			return nil, fmt.Errorf("%w: target %d: %v", ErrInvalidFanOut, i+1, err)
		}
		if i == 0 {
			caller = p.callerBot
		} else if p.callerBot != caller {
			return nil, fmt.Errorf("%w: target %d has caller %q, want %q", ErrInvalidFanOut, i+1, p.callerBot, caller)
		}
		if pw := strings.TrimSpace(r.ParentWorkID); pw != "" {
			if parent != "" && pw != parent {
				return nil, fmt.Errorf("%w: target %d has parent work %q, want %q", ErrInvalidFanOut, i+1, pw, parent)
			}
			parent = pw
		}
		if goal, dup := seenCallee[p.calleeBot]; dup {
			// The same bot resolved twice for one request (e.g. by handle and
			// by ID) is one target; two different goals for one bot would
			// split the barrier, so that is refused.
			if goal == p.goal {
				continue
			}
			return nil, fmt.Errorf("%w: callee %q listed more than once with different goals", ErrInvalidFanOut, p.calleeBot)
		}
		seenCallee[p.calleeBot] = p.goal
		prepared = append(prepared, p)
	}
	if len(prepared) > MaxFanOutTargets {
		return nil, fmt.Errorf("%w: %d targets exceeds the limit of %d", ErrFanOutTooWide, len(prepared), MaxFanOutTargets)
	}
	return prepared, nil
}

// SettleCall settles an open call atomically (enforcing trg_calls_single_settlement),
// spills oversized results to handoff-results/<callId>.txt, validates return_address
// liveness (zero fallback pollution on dead task:/room: contexts), evaluates the
// fan-out required-waits barrier (waking parent ONLY on 1 -> 0 transition), and
// runs the 4D SHA-256 hard-signal stagnation circuit breaker.
func (c *Coordinator) SettleCall(req SettleRequest) (SettleResult, error) {
	callID := strings.TrimSpace(req.CallID)
	if callID == "" {
		return SettleResult{}, errors.New("call_id is required")
	}
	termStatus := strings.ToLower(strings.TrimSpace(req.Status))
	switch termStatus {
	case "", "done":
		termStatus = "done"
	case "failed", "stopped":
	default:
		return SettleResult{}, fmt.Errorf("invalid terminal call status %q", req.Status)
	}

	c.mu.Lock()
	maxInline := c.maxInlineBytes
	handoffDir := c.handoffDir
	resolver := c.addrResolver
	stagThresh := c.stagnationThreshold
	c.mu.Unlock()

	summary, refPath, err := spillResultIfNeeded(handoffDir, callID, req.ResultText, maxInline)
	if err != nil {
		return SettleResult{}, err
	}

	changed := false
	defer func() { c.changed(changed) }() // after the lock is released
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return SettleResult{}, err
	}
	defer tx.Rollback()

	var call CallRecord
	err = tx.QueryRow(`
		SELECT call_id, parent_work_id, child_work_id, caller_bot_id, callee_bot_id,
		       return_address, status, delivery_status, created_at
		FROM calls WHERE call_id = ?`, callID).Scan(
		&call.CallID, &call.ParentWorkID, &call.ChildWorkID, &call.CallerBotID,
		&call.CalleeBotID, &call.ReturnAddress, &call.Status, &call.DeliveryStatus, &call.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SettleResult{}, ErrCallNotFound
	}
	if err != nil {
		return SettleResult{}, err
	}

	now := time.Now().UnixMilli()

	// Check logical return_address liveness BEFORE touching inbox:
	// If task:<workId> was destroyed or room:<roomId>:<botId> left/dissolved,
	// drop receipt cleanly (0 private-chat fallback pollution!).
	returnAlive := true
	if resolver != nil {
		if _, ok := resolver(call.ReturnAddress); !ok {
			returnAlive = false
		}
	}
	deliveryStatus := "delivered"
	if !returnAlive {
		deliveryStatus = "dropped_stale"
	}

	// Single atomic settlement UPDATE (guarded by trg_calls_single_settlement).
	if _, err := tx.Exec(`
		UPDATE calls
		SET status = ?, delivery_status = ?, result_summary = ?, result_ref = ?, settled_at = ?
		WHERE call_id = ?`,
		termStatus, deliveryStatus, summary, refPath, now, callID); err != nil {
		return SettleResult{}, err
	}

	// Mark child task/room_work terminal (keep foreground work reusable/idle).
	var childKind string
	_ = tx.QueryRow(`SELECT kind FROM works WHERE work_id = ?`, call.ChildWorkID).Scan(&childKind)
	if childKind == "task" || childKind == "room_work" {
		_, _ = tx.Exec(`
			UPDATE works SET status = ?, result_summary = ?, result_ref = ?, updated_at = ?
			WHERE work_id = ?`, termStatus, summary, refPath, now, call.ChildWorkID)
	} else {
		_, _ = tx.Exec(`
			UPDATE works SET status = CASE WHEN status = 'running' OR status = 'queued' THEN 'idle' ELSE status END,
			                 result_summary = ?, result_ref = ?, updated_at = ?
			WHERE work_id = ?`, summary, refPath, now, call.ChildWorkID)
	}
	_, _ = tx.Exec(`DELETE FROM ready WHERE work_id = ?`, call.ChildWorkID)

	// Count open required waits BEFORE resolving this call's wait so we detect exact >0 -> 0 transition.
	var beforeOpenReq int
	if err := tx.QueryRow(`
		SELECT COUNT(*) FROM waits
		WHERE work_id = ? AND required = 1 AND status = 'open'`, call.ParentWorkID).Scan(&beforeOpenReq); err != nil {
		return SettleResult{}, err
	}

	// Resolve corresponding wait row(s).
	if _, err := tx.Exec(`
		UPDATE waits
		SET status = 'resolved', resolved_at = ?
		WHERE work_id = ? AND status = 'open' AND (target_id = ? OR target_work_id = ?)`,
		now, call.ParentWorkID, callID, call.ChildWorkID); err != nil {
		return SettleResult{}, err
	}

	var afterOpenReq int
	if err := tx.QueryRow(`
		SELECT COUNT(*) FROM waits
		WHERE work_id = ? AND required = 1 AND status = 'open'`, call.ParentWorkID).Scan(&afterOpenReq); err != nil {
		return SettleResult{}, err
	}

	parentWork, err := getWorkTx(tx, call.ParentWorkID)
	if err != nil {
		return SettleResult{}, err
	}

	// Evaluate 4D SHA-256 Hard-Signal Stagnation Breaker across root chain.
	// Use total revise increments SUM(revision - 1) so merely spawning another
	// identical round-trip child work without any goal revision, workspace diff,
	// output change, or error change does not mask stagnation!
	rootID := parentWork.RootWorkID
	if rootID == "" {
		rootID = parentWork.WorkID
	}
	var revMutations int
	_ = tx.QueryRow(`SELECT COALESCE(SUM(revision - 1), 0) FROM works WHERE root_work_id = ?`, rootID).Scan(&revMutations)
	progSig := ComputeProgressSignature(revMutations, req.WorkspaceDiffDigest, req.ResultText, req.ErrorSignature)

	var prevSig string
	var prevStag int
	_ = tx.QueryRow(`SELECT progress_signature, stagnation_count FROM works WHERE work_id = ?`, rootID).Scan(&prevSig, &prevStag)
	stagCount := 1
	if prevSig != "" && prevSig == progSig {
		stagCount = prevStag + 1
	}
	pausedNoProgress := stagCount >= stagThresh

	if _, err := tx.Exec(`
		UPDATE works
		SET progress_signature = ?, stagnation_count = ?, updated_at = ?
		WHERE work_id = ?`, progSig, stagCount, now, rootID); err != nil {
		return SettleResult{}, err
	}

	wokeParent := false
	if returnAlive {
		resPayload, _ := json.Marshal(map[string]any{
			"call_id":        callID,
			"from_bot_id":    call.CalleeBotID,
			"status":         termStatus,
			"result_summary": summary,
			"result_ref":     refPath,
		})
		if _, err := insertInboxTx(tx, call.ParentWorkID, resultKey(callID), "result", call.CalleeBotID, callID, true, string(resPayload), now); err != nil {
			return SettleResult{}, err
		}
	}

	if pausedNoProgress {
		// Trip circuit breaker: pause root & parent works with reason="no_progress" and clear ready.
		if _, err := tx.Exec(`
			UPDATE works
			SET status = 'paused', pause_reason = 'no_progress', updated_at = ?
			WHERE work_id IN (?, ?) AND status NOT IN ('done','failed','stopped')`,
			now, rootID, call.ParentWorkID); err != nil {
			return SettleResult{}, err
		}
		_, _ = tx.Exec(`DELETE FROM ready WHERE work_id IN (?, ?)`, rootID, call.ParentWorkID)
	} else if returnAlive && beforeOpenReq > 0 && afterOpenReq == 0 && parentWork.Status != "paused" && parentWork.Status != "stopped" {
		// Fan-out single-settlement barrier satisfied (1 -> 0)! Wake parent EXACTLY ONCE.
		if _, err := tx.Exec(`UPDATE works SET status = 'queued', updated_at = ? WHERE work_id = ?`, now, call.ParentWorkID); err != nil {
			return SettleResult{}, err
		}
		if err := enqueueReadyTx(tx, call.ParentWorkID, parentWork.BotID, call.ReturnAddress, PriorityCoordReceipt, "barrier_resolved", now); err != nil {
			return SettleResult{}, err
		}
		wokeParent = true
	}

	if err := tx.Commit(); err != nil {
		return SettleResult{}, err
	}
	changed = true
	return SettleResult{
		CallID:            callID,
		ParentWorkID:      call.ParentWorkID,
		DeliveryStatus:    deliveryStatus,
		ResultSummary:     summary,
		ResultRef:         refPath,
		OpenRequiredWaits: afterOpenReq,
		WokeParent:        wokeParent,
		PausedNoProgress:  pausedNoProgress,
		StagnationCount:   stagCount,
		ProgressSignature: progSig,
	}, nil
}

// ResolveWait resolves an explicit non-call wait (such as ask/approval/user_question)
// and wakes the owning work if open_required_waits transitions 1 -> 0.
func (c *Coordinator) ResolveWait(waitID string, priorityRank int) (woke bool, openRemaining int, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()

	var workID string
	var status string
	err = tx.QueryRow(`SELECT work_id, status FROM waits WHERE wait_id = ?`, strings.TrimSpace(waitID)).Scan(&workID, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return false, 0, errors.New("wait not found")
	}
	if err != nil {
		return false, 0, err
	}
	var before int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM waits WHERE work_id = ? AND required = 1 AND status = 'open'`, workID).Scan(&before)
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`UPDATE waits SET status = 'resolved', resolved_at = ? WHERE wait_id = ? AND status = 'open'`, now, waitID); err != nil {
		return false, 0, err
	}
	var after int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM waits WHERE work_id = ? AND required = 1 AND status = 'open'`, workID).Scan(&after)

	if before > 0 && after == 0 {
		wk, err := getWorkTx(tx, workID)
		if err != nil {
			return false, 0, err
		}
		if wk.Status == "waiting" {
			_, _ = tx.Exec(`UPDATE works SET status = 'queued', updated_at = ? WHERE work_id = ?`, now, workID)
			if err := enqueueReadyTx(tx, workID, wk.BotID, wk.LogicalAddress, priorityRank, "wait_resolved", now); err != nil {
				return false, 0, err
			}
			woke = true
		}
	}
	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	return woke, after, nil
}

// SendNote performs a Zero-Wake asynchronous note insertion (kind='note', wake=0):
// 0 immediate LLM tokens, never pushes target Bot into ready; drained on next natural preStep.
func (c *Coordinator) SendNote(fromBotID, toBotID, toLogicalAddr, noteText, dedupKey string) (InboxItem, error) {
	note := strings.TrimSpace(noteText)
	if note == "" {
		return InboxItem{}, errors.New("note text is required")
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return InboxItem{}, err
	}
	defer tx.Rollback()

	fg, err := c.ensureForegroundWorkTx(tx, toBotID, toLogicalAddr, -1)
	if err != nil {
		return InboxItem{}, err
	}
	now := time.Now().UnixMilli()
	dedup := strings.TrimSpace(dedupKey)
	if dedup == "" {
		dedup = newCoordID("note")
	}
	payload, _ := json.Marshal(map[string]any{
		"from_bot_id": strings.TrimSpace(fromBotID),
		"note":        note,
	})
	item, err := insertInboxTx(tx, fg.WorkID, dedup, "note", strings.TrimSpace(fromBotID), "", false, string(payload), now)
	if err != nil {
		return InboxItem{}, err
	}
	if err := tx.Commit(); err != nil {
		return InboxItem{}, err
	}
	return item, nil
}

// DrainPreStepInbox drains all unread inbox items (notes, results, revises, requests)
// for workID in strict seq order and marks them read.
func (c *Coordinator) DrainPreStepInbox(workID string) ([]InboxItem, error) {
	return c.TakeInbox(workID, nil)
}

// TakeInbox reads workID's unread items in seq order and marks read only those
// that want accepts; the others stay unread for whoever they are meant for. A
// nil want takes everything. want must not call back into the Coordinator.
func (c *Coordinator) TakeInbox(workID string, want func(InboxItem) bool) ([]InboxItem, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	rows, err := tx.Query(`
		SELECT i.work_id, i.seq, i.dedup_key, i.kind, i.from_bot_id, i.call_id, i.wake, i.payload_json,
		       i.read_at, i.created_at, COALESCE(c.return_address, ''), COALESCE(c.origin_session, '')
		FROM inbox i LEFT JOIN calls c ON c.call_id = i.call_id
		WHERE i.work_id = ? AND i.read_at = 0
		ORDER BY i.seq ASC`, strings.TrimSpace(workID))
	if err != nil {
		return nil, err
	}
	var items []InboxItem
	for rows.Next() {
		var it InboxItem
		var wakeInt int
		if err := rows.Scan(&it.WorkID, &it.Seq, &it.DedupKey, &it.Kind, &it.FromBotID, &it.CallID, &wakeInt, &it.PayloadJSON, &it.ReadAt, &it.CreatedAt, &it.ReturnAddress, &it.OriginSession); err != nil {
			rows.Close()
			return nil, err
		}
		it.Wake = wakeInt != 0
		if want == nil || want(it) {
			items = append(items, it)
		}
	}
	rows.Close()

	now := time.Now().UnixMilli()
	for _, it := range items {
		if _, err := tx.Exec(`UPDATE inbox SET read_at = ? WHERE work_id = ? AND seq = ?`, now, it.WorkID, it.Seq); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return items, nil
}

// EnqueueReady explicitly schedules workID with the given priority rank
// (0: user interaction > 1: coord receipt > 2: background notice).
func (c *Coordinator) EnqueueReady(workID string, priorityRank int, reason string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	wk, err := getWorkTx(tx, strings.TrimSpace(workID))
	if err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	if err := enqueueReadyTx(tx, wk.WorkID, wk.BotID, wk.LogicalAddress, priorityRank, reason, now); err != nil {
		return err
	}
	return tx.Commit()
}

// PopNextReady atomically pops the highest-priority ready work item and transitions
// its work status to 'running'. Returns (ReadyItem{}, false, nil) when empty.
func (c *Coordinator) PopNextReady() (ReadyItem, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return ReadyItem{}, false, err
	}
	defer tx.Rollback()

	var item ReadyItem
	err = tx.QueryRow(`
		SELECT ready_id, work_id, bot_id, logical_address, priority_rank, reason, enqueued_at
		FROM ready
		ORDER BY priority_rank ASC, enqueued_at ASC, ready_id ASC
		LIMIT 1`).Scan(&item.ReadyID, &item.WorkID, &item.BotID, &item.LogicalAddress, &item.PriorityRank, &item.Reason, &item.EnqueuedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ReadyItem{}, false, nil
	}
	if err != nil {
		return ReadyItem{}, false, err
	}
	if _, err := tx.Exec(`DELETE FROM ready WHERE ready_id = ?`, item.ReadyID); err != nil {
		return ReadyItem{}, false, err
	}
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`
		UPDATE works SET status = 'running', updated_at = ?
		WHERE work_id = ? AND status NOT IN ('paused','done','failed','stopped')`,
		now, item.WorkID); err != nil {
		return ReadyItem{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return ReadyItem{}, false, err
	}
	return item, true, nil
}

// ResumeWork clears a paused work unit (e.g. after no_progress breaker) and pushes
// it back into ready with user-interaction priority (0).
func (c *Coordinator) ResumeWork(workID string) (WorkRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return WorkRecord{}, err
	}
	defer tx.Rollback()

	wk, err := getWorkTx(tx, strings.TrimSpace(workID))
	if err != nil {
		return WorkRecord{}, err
	}
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`
		UPDATE works
		SET status = 'queued', pause_reason = '', stagnation_count = 0, progress_signature = '', updated_at = ?
		WHERE work_id = ?`, now, wk.WorkID); err != nil {
		return WorkRecord{}, err
	}
	if wk.RootWorkID != "" && wk.RootWorkID != wk.WorkID {
		_, _ = tx.Exec(`UPDATE works SET stagnation_count = 0, progress_signature = '', pause_reason = '', updated_at = ? WHERE work_id = ?`, now, wk.RootWorkID)
	}
	if err := enqueueReadyTx(tx, wk.WorkID, wk.BotID, wk.LogicalAddress, PriorityUserInteraction, "user_resume", now); err != nil {
		return WorkRecord{}, err
	}
	updated, err := getWorkTx(tx, wk.WorkID)
	if err != nil {
		return WorkRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorkRecord{}, err
	}
	return updated, nil
}

// StopWork stops a single work unit and cancels its open outgoing waits.
func (c *Coordinator) StopWork(workID string) (WorkRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return WorkRecord{}, err
	}
	defer tx.Rollback()

	wk, err := getWorkTx(tx, strings.TrimSpace(workID))
	if err != nil {
		return WorkRecord{}, err
	}
	now := time.Now().UnixMilli()
	if _, err := tx.Exec(`UPDATE works SET status = 'stopped', updated_at = ? WHERE work_id = ?`, now, wk.WorkID); err != nil {
		return WorkRecord{}, err
	}
	_, _ = tx.Exec(`UPDATE waits SET status = 'cancelled', resolved_at = ? WHERE work_id = ? AND status = 'open'`, now, wk.WorkID)
	_, _ = tx.Exec(`DELETE FROM ready WHERE work_id = ?`, wk.WorkID)
	updated, err := getWorkTx(tx, wk.WorkID)
	if err != nil {
		return WorkRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return WorkRecord{}, err
	}
	return updated, nil
}

// StopBotWorks cascades stop cleanup when a Bot is stopped or deleted in Roster:
// settles its open incoming calls as 'stopped' so waiting parent callers never deadlock.
func (c *Coordinator) StopBotWorks(botID string) error {
	bid := strings.TrimSpace(botID)
	if bid == "" {
		return nil
	}
	c.mu.Lock()
	rows, err := c.db.Query(`SELECT call_id FROM calls WHERE callee_bot_id = ? AND status = 'open'`, bid)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	var openCallIDs []string
	for rows.Next() {
		var cid string
		if rows.Scan(&cid) == nil && cid != "" {
			openCallIDs = append(openCallIDs, cid)
		}
	}
	rows.Close()
	c.mu.Unlock()

	for _, cid := range openCallIDs {
		_, _ = c.SettleCall(SettleRequest{
			CallID:     cid,
			Status:     "stopped",
			ResultText: fmt.Sprintf("Bot %s was stopped before completing call %s.", bid, cid),
		})
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now().UnixMilli()
	_, _ = c.db.Exec(`UPDATE waits SET status = 'cancelled', resolved_at = ? WHERE work_id IN (SELECT work_id FROM works WHERE bot_id = ?) AND status = 'open'`, now, bid)
	_, _ = c.db.Exec(`DELETE FROM ready WHERE bot_id = ?`, bid)
	_, err = c.db.Exec(`UPDATE works SET status = 'stopped', updated_at = ? WHERE bot_id = ? AND status NOT IN ('done','failed','stopped')`, now, bid)
	return err
}

// GetWork fetches one work record by ID.
func (c *Coordinator) GetWork(workID string) (WorkRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.Begin()
	if err != nil {
		return WorkRecord{}, err
	}
	defer tx.Rollback()
	return getWorkTx(tx, strings.TrimSpace(workID))
}

// ListOpenWaits lists all currently open blocking waits across the network.
func (c *Coordinator) ListOpenWaits(botID string) ([]WaitRecord, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	query := `
		SELECT w.wait_id, w.work_id, w.kind, w.target_id, w.target_work_id, w.required, w.status, w.created_at, w.resolved_at
		FROM waits w
		JOIN works wk ON wk.work_id = w.work_id
		WHERE w.status = 'open'`
	var args []any
	if strings.TrimSpace(botID) != "" {
		query += ` AND wk.bot_id = ?`
		args = append(args, strings.TrimSpace(botID))
	}
	query += ` ORDER BY w.created_at ASC`

	rows, err := c.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WaitRecord
	for rows.Next() {
		var r WaitRecord
		var reqInt int
		if err := rows.Scan(&r.WaitID, &r.WorkID, &r.Kind, &r.TargetID, &r.TargetWorkID, &reqInt, &r.Status, &r.CreatedAt, &r.ResolvedAt); err != nil {
			return nil, err
		}
		r.Required = reqInt != 0
		out = append(out, r)
	}
	return out, nil
}

// CompleteReadyTurn reconciles a work unit after a PopNextReady() worker turn
// returns. Without this, a foreground parent work woken by barrier_resolved
// (which has no child call of its own to settle) would remain stuck in
// status='running' indefinitely even after all calls, waits, and ready items
// have drained.
func (c *Coordinator) CompleteReadyTurn(workID string) error {
	wid := strings.TrimSpace(workID)
	if c == nil || c.db == nil || wid == "" {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	wk, err := getWorkTx(tx, wid)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	switch wk.Status {
	case "idle", "paused", "done", "failed", "stopped":
		return nil
	}
	var inReady int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM ready WHERE work_id = ?`, wid).Scan(&inReady)
	if inReady > 0 {
		return nil
	}
	var openReqWaits, openChildCalls int
	_ = tx.QueryRow(`SELECT COUNT(*) FROM waits WHERE work_id = ? AND required = 1 AND status = 'open'`, wid).Scan(&openReqWaits)
	_ = tx.QueryRow(`SELECT COUNT(*) FROM calls WHERE child_work_id = ? AND status = 'open'`, wid).Scan(&openChildCalls)

	now := time.Now().UnixMilli()
	switch {
	case openReqWaits > 0:
		if wk.Status != "waiting" {
			if _, err := tx.Exec(`UPDATE works SET status = 'waiting', updated_at = ? WHERE work_id = ?`, now, wid); err != nil {
				return err
			}
		}
	case openChildCalls > 0:
		return nil
	case wk.Kind == "foreground":
		if _, err := tx.Exec(`UPDATE works SET status = 'idle', updated_at = ? WHERE work_id = ?`, now, wid); err != nil {
			return err
		}
	default:
		if _, err := tx.Exec(`UPDATE works SET status = 'done', updated_at = ? WHERE work_id = ?`, now, wid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReconcileOrphans repairs stale coordination records left behind by a previous
// OS process (crash, force-quit, or unclosed foreground barrier wakeup). Call
// it once at process startup before worker goroutines start draining ready.
func (c *Coordinator) ReconcileOrphans() (int, error) {
	if c == nil || c.db == nil {
		return 0, nil
	}
	changed := false
	defer func() { c.changed(changed) }() // after the lock is released
	c.mu.Lock()
	defer c.mu.Unlock()

	tx, err := c.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	now := time.Now().UnixMilli()
	total := 0
	execCount := func(query string, args ...any) error {
		res, qerr := tx.Exec(query, args...)
		if qerr != nil {
			return qerr
		}
		if n, _ := res.RowsAffected(); n > 0 {
			total += int(n)
		}
		return nil
	}

	// 1. Open calls whose child work is not queued in ready lost their in-memory
	// worker when the previous process exited: mark them stopped cleanly.
	if err := execCount(`
		UPDATE calls
		SET status = 'stopped', delivery_status = 'dropped_stale',
		    result_summary = CASE WHEN result_summary = '' THEN 'interrupted by app restart' ELSE result_summary END,
		    settled_at = ?
		WHERE status = 'open'
		  AND child_work_id NOT IN (SELECT work_id FROM ready)`, now); err != nil {
		return 0, err
	}

	// 2. Cancel open waits whose target call is no longer open (or non-call waits
	// orphaned across a process restart with no ready worker).
	if err := execCount(`
		UPDATE waits
		SET status = 'cancelled', resolved_at = ?
		WHERE status = 'open'
		  AND (kind != 'call' OR target_id NOT IN (SELECT call_id FROM calls WHERE status = 'open'))`, now); err != nil {
		return 0, err
	}

	// 3. Works still present in ready were queued before exit: normalize any
	// 'running' state back to 'queued' so PopNextReady() runs them cleanly.
	if err := execCount(`
		UPDATE works
		SET status = 'queued', updated_at = ?
		WHERE status = 'running' AND work_id IN (SELECT work_id FROM ready)`, now); err != nil {
		return 0, err
	}

	// 4. Foreground works not in ready and with no open required waits return to 'idle'.
	if err := execCount(`
		UPDATE works
		SET status = 'idle', updated_at = ?
		WHERE kind = 'foreground'
		  AND status IN ('running','queued','waiting')
		  AND work_id NOT IN (SELECT work_id FROM ready)
		  AND work_id NOT IN (SELECT work_id FROM waits WHERE required = 1 AND status = 'open')`, now); err != nil {
		return 0, err
	}

	// 5. Delegated task/room works not in ready and with no open calls or waits
	// cannot still be executing at process boot: mark them stopped.
	if err := execCount(`
		UPDATE works
		SET status = 'stopped',
		    result_summary = CASE WHEN result_summary = '' THEN 'interrupted by app restart' ELSE result_summary END,
		    updated_at = ?
		WHERE kind IN ('task','room_work')
		  AND status IN ('running','queued','waiting')
		  AND work_id NOT IN (SELECT work_id FROM ready)
		  AND work_id NOT IN (SELECT work_id FROM waits WHERE required = 1 AND status = 'open')
		  AND work_id NOT IN (SELECT child_work_id FROM calls WHERE status = 'open')`, now); err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, err
	}
	changed = total > 0
	return total, nil
}

// Status returns a live summary of active/paused works, open calls/waits, and ready queue.
func (c *Coordinator) Status() (StatusSnapshot, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var snap StatusSnapshot
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM works WHERE status IN ('queued','running','waiting')`).Scan(&snap.ActiveWorks)
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM works WHERE kind IN ('task','room_work') AND status IN ('queued','running','waiting')`).Scan(&snap.InFlightTasks)
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM works WHERE status = 'paused'`).Scan(&snap.PausedWorks)
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM calls WHERE status = 'open'`).Scan(&snap.OpenCalls)
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM waits WHERE status = 'open'`).Scan(&snap.OpenWaits)
	_ = c.db.QueryRow(`SELECT COUNT(*) FROM ready`).Scan(&snap.ReadyCount)

	wRows, err := c.db.Query(`
		SELECT work_id, work_ref, bot_id, kind, logical_address, status, pause_reason,
		       priority, revision, root_work_id, parent_work_id, caller_bot_id, room_id,
		       title, goal_text, goal_key, claim_keys_json, progress_signature,
		       stagnation_count, result_summary, result_ref, created_at, updated_at
		FROM works
		WHERE status NOT IN ('idle','done','failed','stopped')
		ORDER BY updated_at DESC LIMIT 50`)
	if err == nil {
		for wRows.Next() {
			wk, err := scanWorkRow(wRows)
			if err == nil {
				snap.Works = append(snap.Works, wk)
			}
		}
		wRows.Close()
	}

	rRows, err := c.db.Query(`
		SELECT ready_id, work_id, bot_id, logical_address, priority_rank, reason, enqueued_at
		FROM ready ORDER BY priority_rank ASC, enqueued_at ASC, ready_id ASC LIMIT 50`)
	if err == nil {
		for rRows.Next() {
			var it ReadyItem
			if rRows.Scan(&it.ReadyID, &it.WorkID, &it.BotID, &it.LogicalAddress, &it.PriorityRank, &it.Reason, &it.EnqueuedAt) == nil {
				snap.Ready = append(snap.Ready, it)
			}
		}
		rRows.Close()
	}
	return snap, nil
}

// ---------- Internal SQL Transaction Helpers ----------

type rowScanner interface {
	Scan(dest ...any) error
}

func scanWorkRow(s rowScanner) (WorkRecord, error) {
	var r WorkRecord
	var claimsJSON string
	err := s.Scan(
		&r.WorkID, &r.WorkRef, &r.BotID, &r.Kind, &r.LogicalAddress, &r.Status, &r.PauseReason,
		&r.Priority, &r.Revision, &r.RootWorkID, &r.ParentWorkID, &r.CallerBotID, &r.RoomID,
		&r.Title, &r.GoalText, &r.GoalKey, &claimsJSON, &r.ProgressSignature,
		&r.StagnationCount, &r.ResultSummary, &r.ResultRef, &r.CreatedAt, &r.UpdatedAt,
	)
	if err != nil {
		return WorkRecord{}, err
	}
	if claimsJSON != "" {
		_ = json.Unmarshal([]byte(claimsJSON), &r.ClaimKeys)
	}
	return r, nil
}

func getWorkTx(tx *sql.Tx, workID string) (WorkRecord, error) {
	row := tx.QueryRow(`
		SELECT work_id, work_ref, bot_id, kind, logical_address, status, pause_reason,
		       priority, revision, root_work_id, parent_work_id, caller_bot_id, room_id,
		       title, goal_text, goal_key, claim_keys_json, progress_signature,
		       stagnation_count, result_summary, result_ref, created_at, updated_at
		FROM works WHERE work_id = ?`, workID)
	rec, err := scanWorkRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkRecord{}, ErrWorkNotFound
	}
	return rec, err
}

func findCoalesceTargetTx(tx *sql.Tx, callerBot, calleeBot, roomID, goalKey string, claimKeys []string) (WorkRecord, bool, error) {
	if goalKey == "" && len(claimKeys) == 0 {
		return WorkRecord{}, false, nil
	}
	rows, err := tx.Query(`
		SELECT work_id, work_ref, bot_id, kind, logical_address, status, pause_reason,
		       priority, revision, root_work_id, parent_work_id, caller_bot_id, room_id,
		       title, goal_text, goal_key, claim_keys_json, progress_signature,
		       stagnation_count, result_summary, result_ref, created_at, updated_at
		FROM works
		WHERE bot_id = ? AND caller_bot_id = ? AND room_id = ?
		  AND status IN ('queued','running','waiting')
		ORDER BY updated_at DESC`, calleeBot, callerBot, strings.TrimSpace(roomID))
	if err != nil {
		return WorkRecord{}, false, err
	}
	defer rows.Close()

	for rows.Next() {
		wk, err := scanWorkRow(rows)
		if err != nil {
			continue
		}
		if (goalKey != "" && wk.GoalKey == goalKey) || claimKeysOverlap(wk.ClaimKeys, claimKeys) {
			return wk, true, nil
		}
	}
	return WorkRecord{}, false, nil
}

func insertInboxTx(tx *sql.Tx, workID, dedupKey, kind, fromBotID, callID string, wake bool, payloadJSON string, now int64) (InboxItem, error) {
	var nextSeq int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(seq), 0) + 1 FROM inbox WHERE work_id = ?`, workID).Scan(&nextSeq); err != nil {
		return InboxItem{}, err
	}
	wakeInt := 0
	if wake {
		wakeInt = 1
	}
	_, err := tx.Exec(`
		INSERT INTO inbox (work_id, seq, dedup_key, kind, from_bot_id, call_id, wake, payload_json, read_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		workID, nextSeq, dedupKey, kind, fromBotID, callID, wakeInt, payloadJSON, now)
	if err != nil {
		return InboxItem{}, err
	}
	return InboxItem{
		WorkID:      workID,
		Seq:         nextSeq,
		DedupKey:    dedupKey,
		Kind:        kind,
		FromBotID:   fromBotID,
		CallID:      callID,
		Wake:        wake,
		PayloadJSON: payloadJSON,
		CreatedAt:   now,
	}, nil
}

func enqueueReadyTx(tx *sql.Tx, workID, botID, logicalAddr string, priorityRank int, reason string, now int64) error {
	_, err := tx.Exec(`
		INSERT INTO ready (work_id, bot_id, logical_address, priority_rank, reason, enqueued_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(work_id) DO UPDATE SET
			priority_rank = MIN(ready.priority_rank, excluded.priority_rank),
			logical_address = excluded.logical_address,
			reason = excluded.reason`,
		workID, botID, logicalAddr, priorityRank, reason, now)
	return err
}

func mergeStringSlices(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range a {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	for _, x := range b {
		if x != "" && !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
