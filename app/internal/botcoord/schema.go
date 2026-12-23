// Package botcoord implements Agent Lite's 5-table pure-Go SQLite Multi-Bot
// coordination state machine (modernc.org/sqlite WAL mode, zero CGO), including
// directed wait-graph BFS cycle detection, parallel fan-out single-settlement
// wake barriers, goal/claim deduplication with revise coalescing, spill-to-disk
// handoff results, and 4D SHA-256 hard-signal stagnation circuit breaking.
package botcoord

const coordSchemaDDL = `
CREATE TABLE IF NOT EXISTS works (
	work_id TEXT PRIMARY KEY,
	work_ref TEXT NOT NULL,
	bot_id TEXT NOT NULL,
	kind TEXT NOT NULL CHECK(kind IN ('foreground','task','room_work')),
	logical_address TEXT NOT NULL,
	status TEXT NOT NULL CHECK(status IN ('idle','queued','running','waiting','paused','needs_verification','stopping','done','failed','stopped')),
	pause_reason TEXT NOT NULL DEFAULT '',
	priority INTEGER NOT NULL DEFAULT 1,
	revision INTEGER NOT NULL DEFAULT 1,
	root_work_id TEXT NOT NULL,
	parent_work_id TEXT NOT NULL DEFAULT '',
	caller_bot_id TEXT NOT NULL DEFAULT '',
	room_id TEXT NOT NULL DEFAULT '',
	title TEXT NOT NULL DEFAULT '',
	goal_text TEXT NOT NULL DEFAULT '',
	goal_key TEXT NOT NULL DEFAULT '',
	claim_keys_json TEXT NOT NULL DEFAULT '[]',
	progress_signature TEXT NOT NULL DEFAULT '',
	stagnation_key TEXT NOT NULL DEFAULT '',
	stagnation_count INTEGER NOT NULL DEFAULT 0,
	result_summary TEXT NOT NULL DEFAULT '',
	result_ref TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_works_single_foreground
	ON works(bot_id)
	WHERE kind = 'foreground' AND status NOT IN ('done','failed','stopped');

CREATE INDEX IF NOT EXISTS idx_works_bot_status ON works(bot_id, status);
CREATE INDEX IF NOT EXISTS idx_works_root ON works(root_work_id);

CREATE TABLE IF NOT EXISTS calls (
	call_id TEXT PRIMARY KEY,
	parent_work_id TEXT NOT NULL,
	child_work_id TEXT NOT NULL,
	caller_bot_id TEXT NOT NULL,
	callee_bot_id TEXT NOT NULL,
	return_address TEXT NOT NULL,
	status TEXT NOT NULL CHECK(status IN ('open','done','failed','stopped')),
	delivery_status TEXT NOT NULL DEFAULT 'pending' CHECK(delivery_status IN ('pending','delivered','dropped_stale','failed')),
	result_summary TEXT NOT NULL DEFAULT '',
	result_ref TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	settled_at INTEGER NOT NULL DEFAULT 0,
	origin_session TEXT NOT NULL DEFAULT 'main'
);

CREATE INDEX IF NOT EXISTS idx_calls_parent ON calls(parent_work_id, status);
CREATE INDEX IF NOT EXISTS idx_calls_child ON calls(child_work_id, status);

CREATE TRIGGER IF NOT EXISTS trg_calls_immutable_routing
BEFORE UPDATE ON calls
WHEN OLD.parent_work_id != NEW.parent_work_id
  OR OLD.callee_bot_id != NEW.callee_bot_id
  OR OLD.return_address != NEW.return_address
BEGIN
	SELECT RAISE(ABORT, 'immutable call routing fields cannot be modified');
END;

CREATE TRIGGER IF NOT EXISTS trg_calls_single_settlement
BEFORE UPDATE ON calls
WHEN OLD.status IN ('done','failed','stopped')
BEGIN
	SELECT RAISE(ABORT, 'call already settled in terminal state');
END;

CREATE TABLE IF NOT EXISTS inbox (
	work_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	dedup_key TEXT NOT NULL,
	kind TEXT NOT NULL CHECK(kind IN ('request','revise','ask','answer','result','note')),
	from_bot_id TEXT NOT NULL DEFAULT '',
	call_id TEXT NOT NULL DEFAULT '',
	wake INTEGER NOT NULL DEFAULT 1,
	payload_json TEXT NOT NULL,
	read_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	PRIMARY KEY(work_id, seq),
	UNIQUE(dedup_key)
);

CREATE INDEX IF NOT EXISTS idx_inbox_unread ON inbox(work_id, read_at, seq);

CREATE TABLE IF NOT EXISTS waits (
	wait_id TEXT PRIMARY KEY,
	work_id TEXT NOT NULL,
	kind TEXT NOT NULL CHECK(kind IN ('call','ask','approval','user_question')),
	target_id TEXT NOT NULL,
	target_work_id TEXT NOT NULL DEFAULT '',
	required INTEGER NOT NULL DEFAULT 1,
	status TEXT NOT NULL CHECK(status IN ('open','resolved','cancelled')),
	created_at INTEGER NOT NULL,
	resolved_at INTEGER NOT NULL DEFAULT 0
);

CREATE INDEX IF NOT EXISTS idx_waits_work_open ON waits(work_id, status, required);
CREATE INDEX IF NOT EXISTS idx_waits_target_work ON waits(target_work_id, status);

CREATE TABLE IF NOT EXISTS ready (
	ready_id INTEGER PRIMARY KEY AUTOINCREMENT,
	work_id TEXT NOT NULL UNIQUE,
	bot_id TEXT NOT NULL,
	logical_address TEXT NOT NULL,
	priority_rank INTEGER NOT NULL,
	reason TEXT NOT NULL DEFAULT '',
	enqueued_at INTEGER NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_ready_order ON ready(priority_rank ASC, enqueued_at ASC, ready_id ASC);
`
