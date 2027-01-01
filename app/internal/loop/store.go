package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	_ "modernc.org/sqlite"
)

// Store manages the local single-writer SQLite database (<DataDir>/loops/loops.db).
type Store struct {
	db              *sql.DB
	path            string
	propCountMu     sync.RWMutex
	propCountByProj map[string]int
}

// OpenStore opens or creates loops.db in WAL mode with IMMEDIATE write locking.
func OpenStore(dbPath string) (*Store, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, ErrInvalid
	}
	abs, err := filepath.Abs(dbPath)
	if err != nil {
		return nil, err
	}
	if info, statErr := os.Stat(abs); statErr == nil && info.IsDir() {
		abs = filepath.Join(abs, "loops.db")
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, err
	}
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	u := url.URL{
		Scheme:   "file",
		Path:     p,
		RawQuery: "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_txlock=immediate",
	}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)

	s := &Store{db: db, path: abs}
	if _, err = db.Exec("PRAGMA journal_mode=WAL"); err == nil {
		err = s.write(func(tx *sql.Tx) error {
			if _, e := tx.Exec(loopsSchema); e != nil {
				return e
			}
			return applyLoopsMigrations(tx)
		})
	}
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	_ = os.Chmod(abs, 0o600)
	s.refreshPendingProposalCounts()
	return s, nil
}

func applyLoopsMigrations(tx *sql.Tx) error {
	alterStmts := []string{
		`ALTER TABLE loops ADD COLUMN queued_count INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE loops ADD COLUMN last_evaluated_at INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE loops ADD COLUMN semantic_mode TEXT NOT NULL DEFAULT 'off'`,
		`ALTER TABLE cursors ADD COLUMN file_size INTEGER NOT NULL DEFAULT -1`,
		`ALTER TABLE solutions ADD COLUMN base_hash TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE solutions ADD COLUMN base_content TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE solutions ADD COLUMN edit_ops_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE change_items ADD COLUMN edit_ops_json TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE change_items ADD COLUMN decided_by TEXT NOT NULL DEFAULT ''`,
		`ALTER TABLE change_items ADD COLUMN decided_at INTEGER NOT NULL DEFAULT 0`,
	}
	for _, stmt := range alterStmts {
		if _, err := tx.Exec(stmt); err != nil && !strings.Contains(strings.ToLower(err.Error()), "duplicate column") {
			return err
		}
	}
	if _, err := tx.Exec(loopsPhase2Tables); err != nil {
		return err
	}
	return nil
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

func (s *Store) Path() string { return s.path }

func (s *Store) write(fn func(*sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

const loopsSchema = `
CREATE TABLE IF NOT EXISTS loops (
	id                TEXT PRIMARY KEY,
	pack_id           TEXT NOT NULL DEFAULT '',
	template_id       TEXT NOT NULL DEFAULT '',
	pack_version      TEXT NOT NULL DEFAULT '',
	title             TEXT NOT NULL,
	icon              TEXT NOT NULL DEFAULT '🔄',
	domain            TEXT NOT NULL DEFAULT 'custom',
	objective         TEXT NOT NULL,
	project_ids_json  TEXT NOT NULL DEFAULT '[]',
	schedule_preset   TEXT NOT NULL DEFAULT 'workday_morning',
	interval_sec      INTEGER NOT NULL DEFAULT 14400,
	health            TEXT NOT NULL DEFAULT 'healthy',
	health_reason     TEXT NOT NULL DEFAULT '',
	rubric_md         TEXT NOT NULL DEFAULT '',
	must_report_json  TEXT NOT NULL DEFAULT '[]',
	semantic_mode     TEXT NOT NULL DEFAULT 'off',
	status            TEXT NOT NULL DEFAULT 'active',
	starred           INTEGER NOT NULL DEFAULT 0,
	filtered_count    INTEGER NOT NULL DEFAULT 0,
	queued_count      INTEGER NOT NULL DEFAULT 0,
	run_count         INTEGER NOT NULL DEFAULT 0,
	last_run_at       INTEGER NOT NULL DEFAULT 0,
	last_evaluated_at INTEGER NOT NULL DEFAULT 0,
	next_run_at       INTEGER NOT NULL DEFAULT 0,
	created_at        INTEGER NOT NULL,
	updated_at        INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS cursors (
	loop_id      TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	source_key   TEXT NOT NULL,
	content_hash TEXT NOT NULL,
	mod_unix     INTEGER NOT NULL DEFAULT 0,
	file_size    INTEGER NOT NULL DEFAULT -1,
	updated_at   INTEGER NOT NULL,
	PRIMARY KEY (loop_id, source_key)
);

CREATE TABLE IF NOT EXISTS runs (
	id           TEXT PRIMARY KEY,
	loop_id      TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	kind         TEXT NOT NULL,
	status       TEXT NOT NULL,
	gate_reason  TEXT NOT NULL DEFAULT '',
	tokens_used  INTEGER NOT NULL DEFAULT 0,
	new_insights INTEGER NOT NULL DEFAULT 0,
	summary      TEXT NOT NULL DEFAULT '',
	started_at   INTEGER NOT NULL,
	finished_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_runs_loop ON runs(loop_id, started_at DESC);

CREATE TABLE IF NOT EXISTS metric_specs (
	id        TEXT PRIMARY KEY,
	loop_id   TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	version   INTEGER NOT NULL DEFAULT 1,
	def_json  TEXT NOT NULL,
	frozen_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_metric_specs_loop ON metric_specs(loop_id);

CREATE TABLE IF NOT EXISTS metric_results (
	id              TEXT PRIMARY KEY,
	spec_id         TEXT NOT NULL REFERENCES metric_specs(id) ON DELETE CASCADE,
	loop_id         TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	run_id          TEXT NOT NULL,
	spec_version    INTEGER NOT NULL,
	val             REAL NOT NULL DEFAULT 0,
	formatted_val   TEXT NOT NULL DEFAULT '0',
	delta           REAL NOT NULL DEFAULT 0,
	has_delta       INTEGER NOT NULL DEFAULT 0,
	formatted_delta TEXT NOT NULL DEFAULT '',
	state           TEXT NOT NULL DEFAULT 'ok',
	auto_count      INTEGER NOT NULL DEFAULT 0,
	confirmed_count INTEGER NOT NULL DEFAULT 0,
	unknown_count   INTEGER NOT NULL DEFAULT 0,
	readable_total  INTEGER NOT NULL DEFAULT 0,
	samples_json    TEXT NOT NULL DEFAULT '[]',
	snapshot_hash   TEXT NOT NULL DEFAULT '',
	as_of           INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_metric_results_spec ON metric_results(spec_id, as_of DESC);
CREATE INDEX IF NOT EXISTS idx_metric_results_loop ON metric_results(loop_id);

CREATE TABLE IF NOT EXISTS facts (
	id                TEXT PRIMARY KEY,
	project_id        TEXT NOT NULL,
	doc_path          TEXT NOT NULL,
	content_hash      TEXT NOT NULL,
	extractor_id      TEXT NOT NULL,
	extractor_version INTEGER NOT NULL DEFAULT 1,
	fact_type         TEXT NOT NULL,
	presence          TEXT NOT NULL,
	fields_json       TEXT NOT NULL DEFAULT '{}',
	evidence_excerpt  TEXT NOT NULL DEFAULT '',
	span_hash         TEXT NOT NULL DEFAULT '',
	verification      TEXT NOT NULL DEFAULT 'auto',
	updated_at        INTEGER NOT NULL,
	UNIQUE(project_id, doc_path, extractor_id, fact_type, span_hash)
);
CREATE INDEX IF NOT EXISTS idx_facts_lookup ON facts(project_id, fact_type);
CREATE INDEX IF NOT EXISTS idx_facts_doc ON facts(project_id, doc_path);

CREATE TABLE IF NOT EXISTS fact_decisions (
	id             TEXT PRIMARY KEY,
	fact_id        TEXT NOT NULL REFERENCES facts(id) ON DELETE CASCADE,
	decision       TEXT NOT NULL,
	corrected_json TEXT NOT NULL DEFAULT '{}',
	created_at     INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_fact_decisions_fact ON fact_decisions(fact_id);

CREATE TABLE IF NOT EXISTS evidence (
	id            TEXT PRIMARY KEY,
	loop_id       TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	project_id    TEXT NOT NULL,
	project_title TEXT NOT NULL DEFAULT '',
	path          TEXT NOT NULL,
	locator_kind  TEXT NOT NULL,
	locator_label TEXT NOT NULL,
	line_start    INTEGER NOT NULL DEFAULT 0,
	line_end      INTEGER NOT NULL DEFAULT 0,
	row_key       TEXT NOT NULL DEFAULT '',
	content_hash  TEXT NOT NULL,
	span_hash     TEXT NOT NULL,
	excerpt       TEXT NOT NULL,
	state         TEXT NOT NULL DEFAULT 'current',
	observed_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_evidence_loop ON evidence(loop_id);

CREATE TABLE IF NOT EXISTS insights (
	id               TEXT PRIMARY KEY,
	loop_id          TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	dedupe_key       TEXT NOT NULL,
	rule_id          TEXT NOT NULL DEFAULT '',
	category         TEXT NOT NULL DEFAULT 'papercut',
	priority         TEXT NOT NULL DEFAULT 'medium',
	title            TEXT NOT NULL,
	body             TEXT NOT NULL,
	timeline_md      TEXT NOT NULL DEFAULT '',
	project_ids_json TEXT NOT NULL DEFAULT '[]',
	citations_json   TEXT NOT NULL DEFAULT '[]',
	status           TEXT NOT NULL DEFAULT 'active',
	liked            INTEGER NOT NULL DEFAULT 0,
	rank             INTEGER NOT NULL DEFAULT 1,
	rev              INTEGER NOT NULL DEFAULT 1,
	created_at       INTEGER NOT NULL,
	updated_at       INTEGER NOT NULL,
	UNIQUE(loop_id, dedupe_key)
);
CREATE INDEX IF NOT EXISTS idx_insights_loop ON insights(loop_id, status, rank);

CREATE TABLE IF NOT EXISTS insight_evidence (
	insight_id  TEXT NOT NULL REFERENCES insights(id) ON DELETE CASCADE,
	evidence_id TEXT NOT NULL REFERENCES evidence(id) ON DELETE CASCADE,
	ord         INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (insight_id, evidence_id)
);
CREATE INDEX IF NOT EXISTS idx_insight_ev_ev ON insight_evidence(evidence_id);

CREATE TABLE IF NOT EXISTS solutions (
	id                TEXT PRIMARY KEY,
	insight_id        TEXT NOT NULL REFERENCES insights(id) ON DELETE CASCADE,
	label             TEXT NOT NULL,
	title             TEXT NOT NULL,
	recommended       INTEGER NOT NULL DEFAULT 0,
	summary           TEXT NOT NULL,
	spec_md           TEXT NOT NULL,
	value_hypothesis  TEXT NOT NULL DEFAULT '',
	scope             TEXT NOT NULL DEFAULT 'Small',
	risk              TEXT NOT NULL DEFAULT 'Low',
	deliverable_kind  TEXT NOT NULL DEFAULT 'copy_pack',
	target_project_id TEXT NOT NULL DEFAULT '',
	target_path       TEXT NOT NULL DEFAULT '',
	base_hash         TEXT NOT NULL DEFAULT '',
	base_content      TEXT NOT NULL DEFAULT '',
	draft_content     TEXT NOT NULL DEFAULT '',
	edit_ops_json     TEXT NOT NULL DEFAULT '',
	copy_pack_md      TEXT NOT NULL DEFAULT '',
	rev               INTEGER NOT NULL DEFAULT 1,
	origin            TEXT NOT NULL DEFAULT 'agent',
	created_at        INTEGER NOT NULL,
	updated_at        INTEGER NOT NULL,
	UNIQUE(insight_id, label)
);

CREATE TABLE IF NOT EXISTS changesets (
	id           TEXT PRIMARY KEY,
	loop_id      TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	insight_id   TEXT NOT NULL REFERENCES insights(id) ON DELETE CASCADE,
	solution_id  TEXT NOT NULL REFERENCES solutions(id) ON DELETE CASCADE,
	rev          INTEGER NOT NULL DEFAULT 1,
	status       TEXT NOT NULL DEFAULT 'in_review',
	work_item_id TEXT NOT NULL DEFAULT '',
	thread_id    TEXT NOT NULL DEFAULT '',
	created_at   INTEGER NOT NULL,
	updated_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_changesets_sol ON changesets(solution_id, updated_at DESC, rev DESC);
CREATE INDEX IF NOT EXISTS idx_changesets_loop ON changesets(loop_id);
CREATE INDEX IF NOT EXISTS idx_changesets_insight ON changesets(insight_id);

CREATE TABLE IF NOT EXISTS change_items (
	id                    TEXT PRIMARY KEY,
	changeset_id          TEXT NOT NULL REFERENCES changesets(id) ON DELETE CASCADE,
	rev                   INTEGER NOT NULL DEFAULT 1,
	kind                  TEXT NOT NULL,
	title                 TEXT NOT NULL,
	project_id            TEXT NOT NULL DEFAULT '',
	project_title         TEXT NOT NULL DEFAULT '',
	target_path           TEXT NOT NULL DEFAULT '',
	base_hash             TEXT NOT NULL DEFAULT '',
	base_content          TEXT NOT NULL DEFAULT '',
	proposed_content      TEXT NOT NULL DEFAULT '',
	edit_ops_json         TEXT NOT NULL DEFAULT '',
	diff_preview          TEXT NOT NULL DEFAULT '',
	candidate_artifact_id TEXT NOT NULL DEFAULT '',
	candidate_rev_id      TEXT NOT NULL DEFAULT '',
	copy_pack_md          TEXT NOT NULL DEFAULT '',
	proposal_id           TEXT NOT NULL DEFAULT '',
	state                 TEXT NOT NULL DEFAULT 'staged',
	decided_by            TEXT NOT NULL DEFAULT '',
	decided_at            INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_change_items_cs ON change_items(changeset_id);

CREATE TABLE IF NOT EXISTS signals (
	id         TEXT PRIMARY KEY,
	loop_id    TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	target_id  TEXT NOT NULL,
	reason     TEXT NOT NULL,
	pattern    TEXT NOT NULL,
	detail     TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_signals_loop_pat ON signals(loop_id, pattern, reason);

CREATE TABLE IF NOT EXISTS rubric_suggestions (
	id            TEXT PRIMARY KEY,
	loop_id       TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	pattern       TEXT NOT NULL,
	proposed_rule TEXT NOT NULL,
	signal_count  INTEGER NOT NULL DEFAULT 1,
	status        TEXT NOT NULL DEFAULT 'pending',
	created_at    INTEGER NOT NULL,
	UNIQUE(loop_id, pattern)
);
`

func toUnix(t *time.Time) int64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return t.UTC().Unix()
}

func fromUnix(sec int64) *time.Time {
	if sec <= 0 {
		return nil
	}
	t := time.Unix(sec, 0).UTC()
	return &t
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// ComputeNextRunAt computes the next scheduled timestamp in local time according to preset.
func ComputeNextRunAt(preset string, intervalSec int, from time.Time) *time.Time {
	if preset == "manual" {
		return nil
	}
	local := from.In(time.Local)
	switch preset {
	case "workday_morning":
		next := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, time.Local)
		if !next.After(local) {
			next = next.AddDate(0, 0, 1)
		}
		for next.Weekday() == time.Saturday || next.Weekday() == time.Sunday {
			next = next.AddDate(0, 0, 1)
		}
		u := next.UTC()
		return &u
	case "daily_morning":
		next := time.Date(local.Year(), local.Month(), local.Day(), 9, 0, 0, 0, time.Local)
		if !next.After(local) {
			next = next.AddDate(0, 0, 1)
		}
		u := next.UTC()
		return &u
	default:
		sec := intervalSec
		if sec <= 0 {
			sec = 4 * 3600
		}
		u := from.UTC().Add(time.Duration(sec) * time.Second)
		return &u
	}
}

// CreateLoop persists a new Loop along with its initial frozen MetricSpecs.
func (s *Store) CreateLoop(in Loop, metrics []MetricSpec) (Loop, error) {
	if strings.TrimSpace(in.Title) == "" || strings.TrimSpace(in.Objective) == "" {
		return Loop{}, ErrInvalid
	}
	now := time.Now().UTC()
	if in.ID == "" {
		in.ID = "loop_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
	}
	if in.Icon == "" {
		in.Icon = "🔄"
	}
	if in.Domain == "" {
		in.Domain = "custom"
	}
	if in.SchedulePreset == "" {
		in.SchedulePreset = "workday_morning"
	}
	if in.IntervalSec <= 0 {
		in.IntervalSec = 4 * 3600
	}
	if in.Health == "" {
		in.Health = HealthHealthy
	}
	if in.Status == "" {
		in.Status = StatusActive
	}
	if in.SemanticMode == "" {
		in.SemanticMode = SemanticModeOff
	}
	in.CreatedAt, in.UpdatedAt = now, now
	in.NextRunAt = ComputeNextRunAt(in.SchedulePreset, in.IntervalSec, now)

	pidsJSON, _ := json.Marshal(in.ProjectIDs)
	mustJSON, _ := json.Marshal(in.MustReport)

	err := s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO loops(
			id,pack_id,template_id,pack_version,title,icon,domain,objective,
			project_ids_json,schedule_preset,interval_sec,health,health_reason,
			rubric_md,must_report_json,semantic_mode,status,starred,filtered_count,queued_count,run_count,
			last_run_at,last_evaluated_at,next_run_at,created_at,updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			in.ID, in.PackID, in.TemplateID, in.PackVersion, strings.TrimSpace(in.Title),
			in.Icon, in.Domain, strings.TrimSpace(in.Objective),
			string(pidsJSON), in.SchedulePreset, in.IntervalSec, in.Health, in.HealthReason,
			in.RubricMD, string(mustJSON), in.SemanticMode, in.Status, boolInt(in.Starred), 0, 0, 0,
			0, 0, toUnix(in.NextRunAt), now.Unix(), now.Unix(),
		)
		if err != nil {
			return err
		}
		for _, ms := range metrics {
			if ms.ID == "" {
				ms.ID = in.ID + "_m_" + ms.Def.ID
			}
			if ms.Version <= 0 {
				ms.Version = 1
			}
			defRaw, _ := json.Marshal(ms.Def)
			if _, err := tx.Exec(`INSERT INTO metric_specs(id,loop_id,version,def_json,frozen_at) VALUES (?,?,?,?,?)`,
				ms.ID, in.ID, ms.Version, string(defRaw), now.Unix()); err != nil {
				return err
			}
		}
		return nil
	})
	return in, err
}

func scanLoopRow(scan func(dest ...any) error) (Loop, error) {
	var l Loop
	var pidsRaw, mustRaw string
	var starred int
	var lastRun, lastEval, nextRun, created, updated int64
	err := scan(
		&l.ID, &l.PackID, &l.TemplateID, &l.PackVersion, &l.Title, &l.Icon, &l.Domain, &l.Objective,
		&pidsRaw, &l.SchedulePreset, &l.IntervalSec, &l.Health, &l.HealthReason,
		&l.RubricMD, &mustRaw, &l.SemanticMode, &l.Status, &starred, &l.FilteredCount, &l.QueuedCount, &l.RunCount,
		&lastRun, &lastEval, &nextRun, &created, &updated,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Loop{}, ErrNotFound
		}
		return Loop{}, err
	}
	_ = json.Unmarshal([]byte(pidsRaw), &l.ProjectIDs)
	_ = json.Unmarshal([]byte(mustRaw), &l.MustReport)
	l.Starred = starred != 0
	l.LastRunAt = fromUnix(lastRun)
	l.LastEvaluatedAt = fromUnix(lastEval)
	l.NextRunAt = fromUnix(nextRun)
	l.CreatedAt = time.Unix(created, 0).UTC()
	l.UpdatedAt = time.Unix(updated, 0).UTC()
	if l.SemanticMode == "" {
		l.SemanticMode = SemanticModeOff
	}
	return l, nil
}

const loopSelectCols = `id,pack_id,template_id,pack_version,title,icon,domain,objective,
	project_ids_json,schedule_preset,interval_sec,health,health_reason,
	rubric_md,must_report_json,semantic_mode,status,starred,filtered_count,queued_count,run_count,
	last_run_at,last_evaluated_at,next_run_at,created_at,updated_at`

func (s *Store) GetLoop(id string) (Loop, error) {
	row := s.db.QueryRow("SELECT "+loopSelectCols+" FROM loops WHERE id=?", id)
	return scanLoopRow(row.Scan)
}

func (s *Store) ListLoops() ([]Loop, error) {
	rows, err := s.db.Query("SELECT " + loopSelectCols + " FROM loops ORDER BY starred DESC, updated_at DESC, created_at ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Loop
	for rows.Next() {
		l, err := scanLoopRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Store) UpdateLoopMeta(id string, fn func(*Loop) error) (Loop, error) {
	var updated Loop
	err := s.write(func(tx *sql.Tx) error {
		row := tx.QueryRow("SELECT "+loopSelectCols+" FROM loops WHERE id=?", id)
		cur, err := scanLoopRow(row.Scan)
		if err != nil {
			return err
		}
		prevPreset := cur.SchedulePreset
		prevInterval := cur.IntervalSec
		if err := fn(&cur); err != nil {
			return err
		}
		now := time.Now().UTC()
		cur.UpdatedAt = now
		if cur.SchedulePreset != prevPreset || cur.IntervalSec != prevInterval {
			cur.NextRunAt = ComputeNextRunAt(cur.SchedulePreset, cur.IntervalSec, now)
		}
		if cur.SemanticMode == "" {
			cur.SemanticMode = SemanticModeOff
		}
		pidsJSON, _ := json.Marshal(cur.ProjectIDs)
		mustJSON, _ := json.Marshal(cur.MustReport)
		_, err = tx.Exec(`UPDATE loops SET
			title=?, icon=?, objective=?, project_ids_json=?, schedule_preset=?,
			interval_sec=?, health=?, health_reason=?, rubric_md=?, must_report_json=?, semantic_mode=?,
			status=?, starred=?, filtered_count=?, queued_count=?, next_run_at=?, updated_at=?
			WHERE id=?`,
			cur.Title, cur.Icon, cur.Objective, string(pidsJSON), cur.SchedulePreset,
			cur.IntervalSec, cur.Health, cur.HealthReason, cur.RubricMD, string(mustJSON), cur.SemanticMode,
			cur.Status, boolInt(cur.Starred), cur.FilteredCount, cur.QueuedCount, toUnix(cur.NextRunAt), cur.UpdatedAt.Unix(), cur.ID,
		)
		updated = cur
		return err
	})
	return updated, err
}

func (s *Store) DeleteLoop(id string) error {
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM loops WHERE id=?", id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// ListMetricSpecs returns all MetricSpecs for loopID enriched with their latest result.
func (s *Store) ListMetricSpecs(loopID string) ([]MetricSpec, error) {
	rows, err := s.db.Query(`SELECT id,loop_id,version,def_json,frozen_at FROM metric_specs WHERE loop_id=? ORDER BY frozen_at ASC, id ASC`, loopID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var specs []MetricSpec
	for rows.Next() {
		var ms MetricSpec
		var defRaw string
		var frozen int64
		if err := rows.Scan(&ms.ID, &ms.LoopID, &ms.Version, &defRaw, &frozen); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(defRaw), &ms.Def)
		ms.FrozenAt = time.Unix(frozen, 0).UTC()
		specs = append(specs, ms)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range specs {
		if res, err := s.latestMetricResult(specs[i].ID, specs[i].Version); err == nil {
			specs[i].LatestRes = &res
		}
	}
	return specs, nil
}

func (s *Store) latestMetricResult(specID string, version int) (MetricResult, error) {
	var r MetricResult
	var hasDelta int
	var samplesRaw string
	var asOf int64
	err := s.db.QueryRow(`SELECT id,spec_id,loop_id,run_id,spec_version,val,formatted_val,delta,has_delta,formatted_delta,
		state,auto_count,confirmed_count,unknown_count,readable_total,samples_json,snapshot_hash,as_of
		FROM metric_results WHERE spec_id=? AND spec_version=? ORDER BY as_of DESC, rowid DESC LIMIT 1`,
		specID, version).Scan(
		&r.ID, &r.SpecID, &r.LoopID, &r.RunID, &r.SpecVersion, &r.Value, &r.FormattedValue,
		&r.Delta, &hasDelta, &r.FormattedDelta, &r.State, &r.AutoCount, &r.ConfirmedCount,
		&r.UnknownCount, &r.ReadableTotal, &samplesRaw, &r.SnapshotHash, &asOf,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MetricResult{}, ErrNotFound
		}
		return MetricResult{}, err
	}
	r.HasDelta = hasDelta != 0
	_ = json.Unmarshal([]byte(samplesRaw), &r.SampleHits)
	r.AsOf = time.Unix(asOf, 0).UTC()
	return r, nil
}

// UpsertMetricSpec adds or version-bumps a metric definition (starting a clean baseline on edit).
func (s *Store) UpsertMetricSpec(loopID string, def MetricSpec) (MetricSpec, error) {
	now := time.Now().UTC()
	if def.ID == "" {
		def.ID = loopID + "_m_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	}
	if def.Def.ID == "" {
		def.Def.ID = def.ID
	}
	def.LoopID = loopID
	def.FrozenAt = now
	err := s.write(func(tx *sql.Tx) error {
		var curVer int
		err := tx.QueryRow("SELECT version FROM metric_specs WHERE id=?", def.ID).Scan(&curVer)
		if errors.Is(err, sql.ErrNoRows) {
			def.Version = 1
			raw, _ := json.Marshal(def.Def)
			_, err = tx.Exec("INSERT INTO metric_specs(id,loop_id,version,def_json,frozen_at) VALUES (?,?,?,?,?)",
				def.ID, loopID, def.Version, string(raw), now.Unix())
			return err
		}
		if err != nil {
			return err
		}
		def.Version = curVer + 1
		raw, _ := json.Marshal(def.Def)
		_, err = tx.Exec("UPDATE metric_specs SET version=?, def_json=?, frozen_at=? WHERE id=?",
			def.Version, string(raw), now.Unix(), def.ID)
		return err
	})
	return def, err
}

// CountInsightsByStatus returns O(1) indexed status counters without hydrating Evidence/Solutions.
func (s *Store) CountInsightsByStatus(loopID string) (map[string]int, error) {
	rows, err := s.db.Query(`SELECT status, COUNT(*) FROM insights WHERE loop_id=? GROUP BY status`, loopID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := map[string]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err == nil {
			counts[st] = n
		}
	}
	return counts, rows.Err()
}

// ListInsights returns insights for loopID (optional status filter), including evidence and solutions.
func (s *Store) ListInsights(loopID, status string) ([]Insight, error) {
	q := `SELECT id,loop_id,dedupe_key,rule_id,category,priority,title,body,timeline_md,
		project_ids_json,citations_json,status,liked,rank,rev,created_at,updated_at
		FROM insights WHERE loop_id=?`
	args := []any{loopID}
	if status != "" {
		q += " AND status=?"
		args = append(args, status)
	}
	q += " ORDER BY rank ASC, updated_at DESC"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Insight
	for rows.Next() {
		ins, err := scanInsightRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, ins)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Evidence, _ = s.listInsightEvidence(list[i].ID)
		list[i].Solutions, _ = s.ListSolutions(list[i].ID)
	}
	return list, nil
}

func (s *Store) GetInsight(insightID string) (Insight, error) {
	row := s.db.QueryRow(`SELECT id,loop_id,dedupe_key,rule_id,category,priority,title,body,timeline_md,
		project_ids_json,citations_json,status,liked,rank,rev,created_at,updated_at
		FROM insights WHERE id=?`, insightID)
	ins, err := scanInsightRow(row.Scan)
	if err != nil {
		return Insight{}, err
	}
	ins.Evidence, _ = s.listInsightEvidence(ins.ID)
	ins.Solutions, _ = s.ListSolutions(ins.ID)
	return ins, nil
}

func scanInsightRow(scan func(dest ...any) error) (Insight, error) {
	var ins Insight
	var pidsRaw, citesRaw string
	var liked int
	var created, updated int64
	err := scan(
		&ins.ID, &ins.LoopID, &ins.DedupeKey, &ins.RuleID, &ins.Category, &ins.Priority,
		&ins.Title, &ins.Body, &ins.TimelineMD, &pidsRaw, &citesRaw,
		&ins.Status, &liked, &ins.Rank, &ins.Rev, &created, &updated,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Insight{}, ErrNotFound
		}
		return Insight{}, err
	}
	_ = json.Unmarshal([]byte(pidsRaw), &ins.ProjectIDs)
	_ = json.Unmarshal([]byte(citesRaw), &ins.Citations)
	ins.Liked = liked != 0
	ins.CreatedAt = time.Unix(created, 0).UTC()
	ins.UpdatedAt = time.Unix(updated, 0).UTC()
	return ins, nil
}

func (s *Store) listInsightEvidence(insightID string) ([]Evidence, error) {
	rows, err := s.db.Query(`SELECT e.id,e.loop_id,e.project_id,e.project_title,e.path,e.locator_kind,e.locator_label,
		e.line_start,e.line_end,e.row_key,e.content_hash,e.span_hash,e.excerpt,e.state,e.observed_at
		FROM evidence e JOIN insight_evidence ie ON ie.evidence_id = e.id
		WHERE ie.insight_id=? ORDER BY ie.ord ASC`, insightID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Evidence
	for rows.Next() {
		var ev Evidence
		var obs int64
		if err := rows.Scan(
			&ev.ID, &ev.LoopID, &ev.ProjectID, &ev.ProjectTitle, &ev.Path, &ev.LocatorKind, &ev.LocatorLabel,
			&ev.LineStart, &ev.LineEnd, &ev.RowKey, &ev.ContentHash, &ev.SpanHash, &ev.Excerpt, &ev.State, &obs,
		); err != nil {
			return nil, err
		}
		ev.ObservedAt = time.Unix(obs, 0).UTC()
		list = append(list, ev)
	}
	return list, rows.Err()
}

const solutionSelectCols = `id,insight_id,label,title,recommended,summary,spec_md,value_hypothesis,
	scope,risk,deliverable_kind,target_project_id,target_path,base_hash,base_content,draft_content,edit_ops_json,copy_pack_md,rev,origin,created_at,updated_at`

const solutionListCols = `id,insight_id,label,title,recommended,summary,spec_md,value_hypothesis,
	scope,risk,deliverable_kind,target_project_id,target_path,base_hash,'' AS base_content,draft_content,edit_ops_json,copy_pack_md,rev,origin,created_at,updated_at`

func scanSolutionRow(scan func(dest ...any) error) (Solution, error) {
	var sol Solution
	var rec int
	var created, updated int64
	err := scan(
		&sol.ID, &sol.InsightID, &sol.Label, &sol.Title, &rec, &sol.Summary, &sol.SpecMD,
		&sol.ValueHypothesis, &sol.Scope, &sol.Risk, &sol.DeliverableKind,
		&sol.TargetProjectID, &sol.TargetPath, &sol.BaseHash, &sol.BaseContent,
		&sol.DraftContent, &sol.EditOpsJSON, &sol.CopyPackMD, &sol.Rev, &sol.Origin, &created, &updated,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Solution{}, ErrNotFound
		}
		return Solution{}, err
	}
	sol.Recommended = rec != 0
	sol.CreatedAt = time.Unix(created, 0).UTC()
	sol.UpdatedAt = time.Unix(updated, 0).UTC()
	return sol, nil
}

func (s *Store) ListSolutions(insightID string) ([]Solution, error) {
	rows, err := s.db.Query(`SELECT `+solutionListCols+` FROM solutions WHERE insight_id=? ORDER BY label ASC`, insightID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Solution
	for rows.Next() {
		sol, err := scanSolutionRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		list = append(list, sol)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range list {
		if cs, err := s.LatestChangeSet(list[i].ID); err == nil {
			list[i].LatestChangeSet = &cs
		}
	}
	return list, nil
}

func (s *Store) SaveSolutions(insightID string, sols []Solution) error {
	return s.saveSolutionsInternal(insightID, sols, true)
}

// InsertSolutionsIfAbsent persists lazy A/B solutions without ever overwriting
// existing solutions or concurrent human revisions.
func (s *Store) InsertSolutionsIfAbsent(insightID string, sols []Solution) error {
	return s.saveSolutionsInternal(insightID, sols, false)
}

func (s *Store) saveSolutionsInternal(insightID string, sols []Solution, overwrite bool) error {
	now := time.Now().UTC().Unix()
	return s.write(func(tx *sql.Tx) error {
		for _, sol := range sols {
			if sol.ID == "" {
				sol.ID = "sol_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
			}
			if sol.Rev <= 0 {
				sol.Rev = 1
			}
			if sol.Origin == "" {
				sol.Origin = "agent"
			}
			q := `INSERT INTO solutions(
				id,insight_id,label,title,recommended,summary,spec_md,value_hypothesis,
				scope,risk,deliverable_kind,target_project_id,target_path,base_hash,base_content,draft_content,edit_ops_json,copy_pack_md,rev,origin,created_at,updated_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`
			if overwrite {
				q += ` ON CONFLICT(insight_id,label) DO UPDATE SET
					title=excluded.title, recommended=excluded.recommended, summary=excluded.summary,
					spec_md=excluded.spec_md, value_hypothesis=excluded.value_hypothesis,
					scope=excluded.scope, risk=excluded.risk, deliverable_kind=excluded.deliverable_kind,
					target_project_id=excluded.target_project_id, target_path=excluded.target_path,
					base_hash=CASE WHEN excluded.base_hash != '' THEN excluded.base_hash ELSE solutions.base_hash END,
					base_content=CASE WHEN excluded.base_content != '' THEN excluded.base_content ELSE solutions.base_content END,
					draft_content=excluded.draft_content, edit_ops_json=excluded.edit_ops_json, copy_pack_md=excluded.copy_pack_md,
					rev=solutions.rev+1, origin=excluded.origin, updated_at=excluded.updated_at`
			} else {
				q += ` ON CONFLICT(insight_id,label) DO NOTHING`
			}
			_, err := tx.Exec(q,
				sol.ID, insightID, sol.Label, sol.Title, boolInt(sol.Recommended), sol.Summary, sol.SpecMD,
				sol.ValueHypothesis, sol.Scope, sol.Risk, sol.DeliverableKind,
				sol.TargetProjectID, sol.TargetPath, sol.BaseHash, sol.BaseContent,
				sol.DraftContent, sol.EditOpsJSON, sol.CopyPackMD, sol.Rev, sol.Origin, now, now,
			)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) ReviseSolution(solutionID, newTitle, newSummary, newSpecMD, newDraftContent, newCopyPackMD, origin string) (Solution, error) {
	now := time.Now().UTC().Unix()
	err := s.write(func(tx *sql.Tx) error {
		// Note: when newCopyPackMD == "", we intentionally reset copy_pack_md to ''
		// so Copy Action Pack and Thread Handoff always synthesize fresh text from
		// the updated Title / Summary / SpecMD / DraftContent.
		res, err := tx.Exec(`UPDATE solutions SET
			title = CASE WHEN ? != '' THEN ? ELSE title END,
			summary = CASE WHEN ? != '' THEN ? ELSE summary END,
			spec_md = CASE WHEN ? != '' THEN ? ELSE spec_md END,
			draft_content = CASE WHEN ? != '' THEN ? ELSE draft_content END,
			copy_pack_md = ?,
			origin = ?, rev = rev + 1, updated_at = ?
			WHERE id = ?`,
			newTitle, newTitle, newSummary, newSummary, newSpecMD, newSpecMD,
			newDraftContent, newDraftContent, newCopyPackMD,
			origin, now, solutionID,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		return nil
	})
	if err != nil {
		return Solution{}, err
	}
	return s.GetSolution(solutionID)
}

func (s *Store) GetSolution(solutionID string) (Solution, error) {
	row := s.db.QueryRow(`SELECT `+solutionSelectCols+` FROM solutions WHERE id=?`, solutionID)
	sol, err := scanSolutionRow(row.Scan)
	if err != nil {
		return Solution{}, err
	}
	if cs, err := s.LatestChangeSet(sol.ID); err == nil {
		sol.LatestChangeSet = &cs
	}
	return sol, nil
}

// ToggleInsightLike records positive taste feedback on an Insight.
func (s *Store) ToggleInsightLike(insightID string) (bool, error) {
	var next bool
	err := s.write(func(tx *sql.Tx) error {
		var cur int
		if err := tx.QueryRow("SELECT liked FROM insights WHERE id=?", insightID).Scan(&cur); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if cur == 0 {
			next = true
		}
		_, err := tx.Exec("UPDATE insights SET liked=?, updated_at=? WHERE id=?", boolInt(next), time.Now().UTC().Unix(), insightID)
		return err
	})
	return next, err
}

// ResolveInsight marks an active/queued insight as resolved after a verified ChangeSet apply
// without overwriting dismissed/snoozed user choices (P0-8) and without poisoning taste_signals.
func (s *Store) ResolveInsight(insightID string) error {
	now := time.Now().UTC().Unix()
	return s.write(func(tx *sql.Tx) error {
		var curStatus string
		if err := tx.QueryRow("SELECT status FROM insights WHERE id=?", insightID).Scan(&curStatus); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if curStatus != InsightActive && curStatus != InsightQueued {
			return nil
		}
		_, err := tx.Exec("UPDATE insights SET status=?, updated_at=? WHERE id=? AND status IN ('active','queued')", InsightResolved, now, insightID)
		return err
	})
}

// ReopenInsight restores a snoozed, dismissed, or resolved insight back to active.
func (s *Store) ReopenInsight(insightID string) error {
	now := time.Now().UTC().Unix()
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE insights SET status=?, updated_at=? WHERE id=?", InsightActive, now, insightID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		return nil
	})
}

// DismissInsight archives/snoozes an Insight and records the 4-bucket TasteSignal,
// surfacing a 1-click RUBRIC.md distillation card once TasteDistillThreshold distinct targets align.
func (s *Store) DismissInsight(insightID, reason, pattern, detail string) (*RubricSuggestion, error) {
	now := time.Now().UTC().Unix()
	if reason == "" {
		reason = SignalNotImportant
	}
	newStatus := InsightDismissed
	if reason == SignalNotNow {
		newStatus = InsightSnoozed
	}

	var loopID, ruleID, title string
	var mustRaw string
	var createdCard *RubricSuggestion

	err := s.write(func(tx *sql.Tx) error {
		if err := tx.QueryRow("SELECT loop_id, rule_id, title FROM insights WHERE id=?", insightID).Scan(&loopID, &ruleID, &title); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		_ = tx.QueryRow("SELECT must_report_json FROM loops WHERE id=?", loopID).Scan(&mustRaw)
		if _, err := tx.Exec("UPDATE insights SET status=?, updated_at=? WHERE id=?", newStatus, now, insightID); err != nil {
			return err
		}
		if pattern == "" {
			if ruleID != "" {
				pattern = ruleID
			} else {
				pattern = title
			}
		}
		sigID := "sig_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
		if _, err := tx.Exec(`INSERT INTO signals(id,loop_id,target_id,reason,pattern,detail,created_at) VALUES (?,?,?,?,?,?,?)`,
			sigID, loopID, insightID, reason, pattern, detail, now); err != nil {
			return err
		}

		// Only style / importance dismissals propose rubric filters, and never for must_report rules!
		if reason != SignalNotImportant && reason != SignalWrongStyle {
			return nil
		}
		var mustList []string
		_ = json.Unmarshal([]byte(mustRaw), &mustList)
		for _, mr := range mustList {
			if mr != "" && strings.EqualFold(mr, ruleID) {
				return nil
			}
		}
		var cnt int
		_ = tx.QueryRow(`SELECT COUNT(DISTINCT target_id) FROM signals WHERE loop_id=? AND pattern=? AND reason IN ('not_important','wrong_style')`,
			loopID, pattern).Scan(&cnt)
		if cnt >= TasteDistillThreshold {
			displayLabel := RuleDisplayName(pattern)
			ruleLine := fmt.Sprintf("- 忽略「%s」类低优提醒（已根据连续 %d 条归档偏好沉淀）", displayLabel, cnt)
			if strings.TrimSpace(detail) != "" {
				ruleLine = fmt.Sprintf("- 针对「%s」：%s", displayLabel, strings.TrimSpace(detail))
			}
			sugID := "rub_" + strings.ReplaceAll(uuid.NewString()[:10], "-", "")
			_, err := tx.Exec(`INSERT INTO rubric_suggestions(id,loop_id,pattern,proposed_rule,signal_count,status,created_at)
				VALUES (?,?,?,?,?,'pending',?)
				ON CONFLICT(loop_id,pattern) DO UPDATE SET
					proposed_rule=excluded.proposed_rule,
					signal_count=excluded.signal_count,
					status=CASE
						WHEN rubric_suggestions.status='accepted' THEN 'accepted'
						WHEN rubric_suggestions.status='dismissed' AND excluded.signal_count < rubric_suggestions.signal_count + 3 THEN 'dismissed'
						ELSE 'pending'
					END`,
				sugID, loopID, pattern, ruleLine, cnt, now,
			)
			if err != nil {
				return err
			}
			var curStatus, curID string
			_ = tx.QueryRow(`SELECT id, status FROM rubric_suggestions WHERE loop_id=? AND pattern=?`, loopID, pattern).Scan(&curID, &curStatus)
			if curStatus == "pending" {
				createdCard = &RubricSuggestion{
					ID:           curID,
					LoopID:       loopID,
					Pattern:      pattern,
					ProposedRule: ruleLine,
					SignalCount:  cnt,
					Status:       "pending",
					CreatedAt:    time.Unix(now, 0).UTC(),
				}
			}
		}
		return nil
	})
	return createdCard, err
}

func (s *Store) PendingRubricSuggestion(loopID string) (*RubricSuggestion, error) {
	var r RubricSuggestion
	var created int64
	err := s.db.QueryRow(`SELECT id,loop_id,pattern,proposed_rule,signal_count,status,created_at
		FROM rubric_suggestions WHERE loop_id=? AND status='pending' ORDER BY created_at DESC LIMIT 1`, loopID).Scan(
		&r.ID, &r.LoopID, &r.Pattern, &r.ProposedRule, &r.SignalCount, &r.Status, &created,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	r.CreatedAt = time.Unix(created, 0).UTC()
	return &r, nil
}

// DecideRubricSuggestion accepts (appending ProposedRule into Loop.RubricMD) or dismisses a suggestion card.
func (s *Store) DecideRubricSuggestion(suggestionID string, accept bool) (Loop, error) {
	var loopID, rule string
	err := s.write(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT loop_id, proposed_rule FROM rubric_suggestions WHERE id=?`, suggestionID).Scan(&loopID, &rule); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		nextStatus := "dismissed"
		if accept {
			nextStatus = "accepted"
			var curRubric string
			if err := tx.QueryRow("SELECT rubric_md FROM loops WHERE id=?", loopID).Scan(&curRubric); err != nil {
				return err
			}
			merged := strings.TrimSpace(curRubric)
			if !strings.Contains(merged, rule) {
				if merged == "" {
					merged = "# 团队巡检偏好规则\n" + rule
				} else {
					merged += "\n" + rule
				}
			}
			if _, err := tx.Exec("UPDATE loops SET rubric_md=?, updated_at=? WHERE id=?", merged, time.Now().UTC().Unix(), loopID); err != nil {
				return err
			}
		}
		_, err := tx.Exec("UPDATE rubric_suggestions SET status=? WHERE id=?", nextStatus, suggestionID)
		return err
	})
	if err != nil {
		return Loop{}, err
	}
	return s.GetLoop(loopID)
}

// SaveChangeSet persists a newly drafted or updated ChangeSet and its items.
func (s *Store) SaveChangeSet(cs ChangeSet) (ChangeSet, error) {
	now := time.Now().UTC()
	if cs.ID == "" {
		cs.ID = "cs_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
	}
	if cs.Rev <= 0 {
		cs.Rev = 1
	}
	if cs.Status == "" {
		cs.Status = ChangeSetInReview
	}
	cs.CreatedAt, cs.UpdatedAt = now, now
	err := s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO changesets(id,loop_id,insight_id,solution_id,rev,status,work_item_id,thread_id,created_at,updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(id) DO UPDATE SET
				rev=excluded.rev, status=excluded.status, work_item_id=excluded.work_item_id,
				thread_id=excluded.thread_id, updated_at=excluded.updated_at`,
			cs.ID, cs.LoopID, cs.InsightID, cs.SolutionID, cs.Rev, cs.Status, cs.WorkItemID, cs.ThreadID, now.Unix(), now.Unix(),
		)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM change_items WHERE changeset_id=?", cs.ID); err != nil {
			return err
		}
		for i := range cs.Items {
			it := &cs.Items[i]
			if it.ID == "" {
				it.ID = fmt.Sprintf("%s_it_%d", cs.ID, i+1)
			}
			it.ChangeSetID = cs.ID
			it.Rev = cs.Rev
			if it.State == "" {
				it.State = "staged"
			}
			var decUnix int64
			if it.DecidedAt != nil && !it.DecidedAt.IsZero() {
				decUnix = it.DecidedAt.UTC().Unix()
			}
			_, err := tx.Exec(`INSERT INTO change_items(
				id,changeset_id,rev,kind,title,project_id,project_title,target_path,
				base_hash,base_content,proposed_content,edit_ops_json,diff_preview,
				candidate_artifact_id,candidate_rev_id,copy_pack_md,proposal_id,state,decided_by,decided_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				it.ID, cs.ID, it.Rev, it.Kind, it.Title, it.ProjectID, it.ProjectTitle, it.TargetPath,
				it.BaseHash, it.BaseContent, it.ProposedContent, it.EditOpsJSON, it.DiffPreview,
				it.CandidateArtifactID, it.CandidateRevID, it.CopyPackMD, it.ProposalID, it.State, it.DecidedBy, decUnix,
			)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		s.refreshPendingProposalCounts()
	}
	return cs, err
}

func (s *Store) GetChangeSet(csID string) (ChangeSet, error) {
	var cs ChangeSet
	var created, updated int64
	err := s.db.QueryRow(`SELECT id,loop_id,insight_id,solution_id,rev,status,work_item_id,thread_id,created_at,updated_at
		FROM changesets WHERE id=?`, csID).Scan(
		&cs.ID, &cs.LoopID, &cs.InsightID, &cs.SolutionID, &cs.Rev, &cs.Status, &cs.WorkItemID, &cs.ThreadID, &created, &updated,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ChangeSet{}, ErrNotFound
		}
		return ChangeSet{}, err
	}
	cs.CreatedAt = time.Unix(created, 0).UTC()
	cs.UpdatedAt = time.Unix(updated, 0).UTC()
	cs.Items, _ = s.listChangeItems(cs.ID)
	return cs, nil
}

func (s *Store) LatestChangeSet(solutionID string) (ChangeSet, error) {
	var id string
	err := s.db.QueryRow("SELECT id FROM changesets WHERE solution_id=? ORDER BY rev DESC, created_at DESC LIMIT 1", solutionID).Scan(&id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ChangeSet{}, ErrNotFound
		}
		return ChangeSet{}, err
	}
	return s.GetChangeSet(id)
}

func (s *Store) listChangeItems(csID string) ([]ChangeItem, error) {
	rows, err := s.db.Query(`SELECT id,changeset_id,rev,kind,title,project_id,project_title,target_path,
		base_hash,base_content,proposed_content,edit_ops_json,diff_preview,
		candidate_artifact_id,candidate_rev_id,copy_pack_md,proposal_id,state,decided_by,decided_at
		FROM change_items WHERE changeset_id=? ORDER BY id ASC`, csID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var items []ChangeItem
	for rows.Next() {
		var it ChangeItem
		var decUnix int64
		if err := rows.Scan(
			&it.ID, &it.ChangeSetID, &it.Rev, &it.Kind, &it.Title, &it.ProjectID, &it.ProjectTitle, &it.TargetPath,
			&it.BaseHash, &it.BaseContent, &it.ProposedContent, &it.EditOpsJSON, &it.DiffPreview,
			&it.CandidateArtifactID, &it.CandidateRevID, &it.CopyPackMD, &it.ProposalID, &it.State, &it.DecidedBy, &decUnix,
		); err != nil {
			return nil, err
		}
		it.DecidedAt = fromUnix(decUnix)
		items = append(items, it)
	}
	return items, rows.Err()
}

// ListRuns returns recent execution history for loopID.
func (s *Store) ListRuns(loopID string, limit int) ([]RunRecord, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.Query(`SELECT id,loop_id,kind,status,gate_reason,tokens_used,new_insights,summary,started_at,finished_at
		FROM runs WHERE loop_id=? ORDER BY started_at DESC LIMIT ?`, loopID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []RunRecord
	for rows.Next() {
		var r RunRecord
		var st, fin int64
		if err := rows.Scan(&r.ID, &r.LoopID, &r.Kind, &r.Status, &r.GateReason, &r.TokensUsed, &r.NewInsights, &r.Summary, &st, &fin); err != nil {
			return nil, err
		}
		r.StartedAt = time.Unix(st, 0).UTC()
		r.FinishedAt = time.Unix(fin, 0).UTC()
		list = append(list, r)
	}
	return list, rows.Err()
}

// RecordFactDecision appends an audit-safe human confirmation/rejection/correction on a Fact.
func (s *Store) RecordFactDecision(factID, decision string, corrected map[string]string) error {
	switch decision {
	case VerifyConfirmed, VerifyRejected, VerifyCorrected:
	default:
		return ErrInvalid
	}
	now := time.Now().UTC().Unix()
	corrRaw, _ := json.Marshal(corrected)
	return s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec("UPDATE facts SET verification=?, updated_at=? WHERE id=?", decision, now, factID)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return ErrNotFound
		}
		if len(corrected) > 0 {
			_, _ = tx.Exec("UPDATE facts SET fields_json=? WHERE id=?", string(corrRaw), factID)
		}
		decID := "fd_" + strings.ReplaceAll(uuid.NewString()[:10], "-", "")
		_, err = tx.Exec("INSERT INTO fact_decisions(id,fact_id,decision,corrected_json,created_at) VALUES (?,?,?,?,?)",
			decID, factID, decision, string(corrRaw), now)
		return err
	})
}

func (s *Store) ListFacts(projectID, factType string) ([]Fact, error) {
	q := `SELECT id,project_id,doc_path,content_hash,extractor_id,extractor_version,fact_type,presence,fields_json,evidence_excerpt,span_hash,verification,updated_at FROM facts WHERE 1=1`
	var args []any
	if projectID != "" {
		q += " AND project_id=?"
		args = append(args, projectID)
	}
	if factType != "" {
		q += " AND fact_type=?"
		args = append(args, factType)
	}
	q += " ORDER BY updated_at DESC"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Fact
	for rows.Next() {
		var f Fact
		var fieldsRaw string
		var upd int64
		if err := rows.Scan(&f.ID, &f.ProjectID, &f.DocPath, &f.ContentHash, &f.ExtractorID, &f.ExtractorVersion,
			&f.FactType, &f.Presence, &fieldsRaw, &f.EvidenceExcerpt, &f.SpanHash, &f.Verification, &upd); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(fieldsRaw), &f.Fields)
		f.UpdatedAt = time.Unix(upd, 0).UTC()
		out = append(out, f)
	}
	return out, rows.Err()
}
