package loop

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

const loopsPhase2Tables = `
CREATE TABLE IF NOT EXISTS semantic_cache (
	loop_id       TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	project_id    TEXT NOT NULL,
	doc_path      TEXT NOT NULL,
	content_hash  TEXT NOT NULL,
	prompt_hash   TEXT NOT NULL,
	status        TEXT NOT NULL,
	findings_json TEXT NOT NULL DEFAULT '[]',
	tokens        INTEGER NOT NULL DEFAULT 0,
	attempts      INTEGER NOT NULL DEFAULT 0,
	error_code    TEXT NOT NULL DEFAULT '',
	next_retry_at INTEGER NOT NULL DEFAULT 0,
	last_used_at  INTEGER NOT NULL,
	PRIMARY KEY (loop_id, project_id, doc_path, content_hash, prompt_hash)
);
CREATE INDEX IF NOT EXISTS idx_semantic_cache_due ON semantic_cache(loop_id, status, next_retry_at);

CREATE TABLE IF NOT EXISTS loop_candidates (
	id            TEXT PRIMARY KEY,
	loop_id       TEXT NOT NULL REFERENCES loops(id) ON DELETE CASCADE,
	loop_title    TEXT NOT NULL DEFAULT '',
	insight_id    TEXT NOT NULL REFERENCES insights(id) ON DELETE CASCADE,
	insight_title TEXT NOT NULL DEFAULT '',
	changeset_id  TEXT NOT NULL REFERENCES changesets(id) ON DELETE CASCADE,
	item_id       TEXT NOT NULL UNIQUE,
	surface       TEXT NOT NULL,
	target_key    TEXT NOT NULL,
	project_id    TEXT NOT NULL DEFAULT '',
	target_path   TEXT NOT NULL DEFAULT '',
	artifact_id   TEXT NOT NULL DEFAULT '',
	revision_id   TEXT NOT NULL DEFAULT '',
	suggestion_id TEXT NOT NULL DEFAULT '',
	base_hash     TEXT NOT NULL DEFAULT '',
	base_revision INTEGER NOT NULL DEFAULT 0,
	result_hash   TEXT NOT NULL DEFAULT '',
	summary       TEXT NOT NULL DEFAULT '',
	diff_preview  TEXT NOT NULL DEFAULT '',
	edits_json    TEXT NOT NULL DEFAULT '[]',
	state         TEXT NOT NULL DEFAULT 'pending',
	decided_by    TEXT NOT NULL DEFAULT '',
	decided_at    INTEGER NOT NULL DEFAULT 0,
	created_at    INTEGER NOT NULL,
	updated_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_loop_cand_target ON loop_candidates(target_key, state);
CREATE INDEX IF NOT EXISTS idx_loop_cand_cs ON loop_candidates(changeset_id);

CREATE INDEX IF NOT EXISTS idx_change_items_proposed ON change_items(project_id, proposal_id, state);
`

// ==================== SEMANTIC CACHE ====================

func (s *Store) getSemanticCache(loopID, projectID, docPath, contentHash, promptHash string) (semanticCacheEntry, bool) {
	var st, findingsRaw string
	var toks, attempts int
	var nextRetry int64
	err := s.db.QueryRow(`SELECT status, findings_json, tokens, attempts, next_retry_at
		FROM semantic_cache
		WHERE loop_id=? AND project_id=? AND doc_path=? AND content_hash=? AND prompt_hash=?`,
		loopID, projectID, docPath, contentHash, promptHash,
	).Scan(&st, &findingsRaw, &toks, &attempts, &nextRetry)
	if err == nil {
		var list []rawSemanticFinding
		_ = json.Unmarshal([]byte(findingsRaw), &list)
		return semanticCacheEntry{
			Status:      st,
			Findings:    list,
			Tokens:      toks,
			Attempts:    attempts,
			NextRetryAt: nextRetry,
		}, true
	}
	// Rename optimization: reuse ok/empty cache row for identical (content_hash, prompt_hash) in same loop & project!
	err2 := s.db.QueryRow(`SELECT status, findings_json, tokens, attempts, next_retry_at
		FROM semantic_cache
		WHERE loop_id=? AND project_id=? AND content_hash=? AND prompt_hash=? AND status IN ('ok','empty')
		LIMIT 1`,
		loopID, projectID, contentHash, promptHash,
	).Scan(&st, &findingsRaw, &toks, &attempts, &nextRetry)
	if err2 == nil {
		var list []rawSemanticFinding
		_ = json.Unmarshal([]byte(findingsRaw), &list)
		return semanticCacheEntry{
			Status:      st,
			Findings:    list,
			Tokens:      toks,
			Attempts:    attempts,
			NextRetryAt: nextRetry,
		}, true
	}
	return semanticCacheEntry{}, false
}

func (s *Store) putSemanticCache(
	loopID, projectID, docPath, contentHash, promptHash, status string,
	findings []rawSemanticFinding,
	tokens, attempts int,
	nextRetryAt int64,
	errCode string,
	nowUnix int64,
) error {
	fRaw, _ := json.Marshal(findings)
	if len(findings) == 0 {
		fRaw = []byte("[]")
	}
	return s.write(func(tx *sql.Tx) error {
		// Delete stale pending rows for older content hashes of the same file.
		_, _ = tx.Exec(`DELETE FROM semantic_cache WHERE loop_id=? AND project_id=? AND doc_path=? AND status='pending' AND (content_hash!=? OR prompt_hash!=?)`,
			loopID, projectID, docPath, contentHash, promptHash)
		_, err := tx.Exec(`INSERT INTO semantic_cache(
			loop_id,project_id,doc_path,content_hash,prompt_hash,status,findings_json,
			tokens,attempts,error_code,next_retry_at,last_used_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(loop_id,project_id,doc_path,content_hash,prompt_hash) DO UPDATE SET
			status=excluded.status,
			findings_json=excluded.findings_json,
			tokens=semantic_cache.tokens + excluded.tokens,
			attempts=excluded.attempts,
			error_code=excluded.error_code,
			next_retry_at=excluded.next_retry_at,
			last_used_at=excluded.last_used_at`,
			loopID, projectID, docPath, contentHash, promptHash, status, string(fRaw),
			tokens, attempts, errCode, nextRetryAt, nowUnix,
		)
		return err
	})
}

// HasDueSemantic reports whether loopID has pending semantic cache entries whose retry window has arrived.
func (s *Store) HasDueSemantic(loopID string, now time.Time) bool {
	var cnt int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM semantic_cache WHERE loop_id=? AND status='pending' AND next_retry_at<=?`,
		loopID, now.UTC().Unix()).Scan(&cnt)
	return err == nil && cnt > 0
}

// ClearSemanticCache wipes cached semantic results for loopID so a forced semantic re-run re-evaluates all files.
func (s *Store) ClearSemanticCache(loopID string) error {
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec("DELETE FROM semantic_cache WHERE loop_id=?", loopID)
		return err
	})
}

// ==================== PROPOSAL STATUS WRITE-BACK ====================

func (s *Store) refreshPendingProposalCounts() {
	if s == nil || s.db == nil {
		return
	}
	rows, err := s.db.Query(`SELECT project_id, COUNT(*) FROM change_items WHERE state='proposed' AND proposal_id!='' GROUP BY project_id`)
	if err != nil {
		return
	}
	counts := map[string]int{}
	for rows.Next() {
		var pid string
		var n int
		if rows.Scan(&pid, &n) == nil && pid != "" && n > 0 {
			counts[pid] = n
		}
	}
	_ = rows.Close()
	s.propCountMu.Lock()
	s.propCountByProj = counts
	s.propCountMu.Unlock()
}

// PendingProposalCount returns the O(1) in-memory count of pending Loop proposals for projectID.
func (s *Store) PendingProposalCount(projectID string) int {
	if s == nil || projectID == "" {
		return 0
	}
	s.propCountMu.RLock()
	defer s.propCountMu.RUnlock()
	return s.propCountByProj[projectID]
}

// ProjectsWithPendingProposals returns all project IDs that currently have open proposed ChangeItems.
func (s *Store) ProjectsWithPendingProposals() []string {
	if s == nil {
		return nil
	}
	s.propCountMu.RLock()
	defer s.propCountMu.RUnlock()
	out := make([]string, 0, len(s.propCountByProj))
	for pid, n := range s.propCountByProj {
		if n > 0 {
			out = append(out, pid)
		}
	}
	return out
}

// UpdateChangeItemOutcome updates a single ChangeItem conditionally (without delete+reinsert races)
// and recomputes its parent ChangeSet aggregate status.
func (s *Store) UpdateChangeItemOutcome(itemID, nextState, proposalID, candArtID, candRevID string) (ChangeSet, error) {
	var csID string
	nowUnix := time.Now().UTC().Unix()
	err := s.write(func(tx *sql.Tx) error {
		if err := tx.QueryRow("SELECT changeset_id FROM change_items WHERE id=?", itemID).Scan(&csID); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if _, err := tx.Exec(`UPDATE change_items SET
			state=?,
			proposal_id=CASE WHEN ?!='' THEN ? ELSE proposal_id END,
			candidate_artifact_id=CASE WHEN ?!='' THEN ? ELSE candidate_artifact_id END,
			candidate_rev_id=CASE WHEN ?!='' THEN ? ELSE candidate_rev_id END
			WHERE id=?`,
			nextState, proposalID, proposalID, candArtID, candArtID, candRevID, candRevID, itemID,
		); err != nil {
			return err
		}
		return recomputeChangeSetAndInsightTx(tx, csID, nowUnix)
	})
	if err != nil {
		return ChangeSet{}, err
	}
	s.refreshPendingProposalCounts()
	return s.GetChangeSet(csID)
}

// ApplyProposalDecisions atomically reconciles remote/local Team Proposal approval,
// rejection, or withdrawal decisions back onto ChangeItems, ChangeSets, and Insights.
func (s *Store) ApplyProposalDecisions(projectID string, decisions []ProposalDecision) ([]string, error) {
	if strings.TrimSpace(projectID) == "" || len(decisions) == 0 {
		return nil, nil
	}
	nowUnix := time.Now().UTC().Unix()
	var touchedCS []string

	err := s.write(func(tx *sql.Tx) error {
		csSet := map[string]bool{}
		for _, d := range decisions {
			propID := strings.TrimSpace(d.ProposalID)
			if propID == "" {
				continue
			}
			var nextItemState string
			switch strings.ToLower(strings.TrimSpace(d.Status)) {
			case "applied":
				nextItemState = "applied"
			case "rejected":
				nextItemState = "rejected"
			case "withdrawn":
				nextItemState = "withdrawn"
			default:
				continue // pending or unknown -> leave proposed
			}

			// Collect matching proposed items FIRST and close rows before executing updates
			// (db has MaxOpenConns=1 so open rows inside tx would deadlock nested queries!).
			rows, qerr := tx.Query(`SELECT id, changeset_id FROM change_items WHERE project_id=? AND proposal_id=? AND state='proposed'`,
				projectID, propID)
			if qerr != nil {
				return qerr
			}
			type itemRef struct{ id, csID string }
			var matches []itemRef
			for rows.Next() {
				var r itemRef
				if rows.Scan(&r.id, &r.csID) == nil {
					matches = append(matches, r)
				}
			}
			_ = rows.Close()

			decUnix := nowUnix
			if !d.DecidedAt.IsZero() {
				decUnix = d.DecidedAt.UTC().Unix()
			}
			for _, m := range matches {
				res, uerr := tx.Exec(`UPDATE change_items SET state=?, decided_by=?, decided_at=? WHERE id=? AND state='proposed'`,
					nextItemState, strings.TrimSpace(d.DecidedBy), decUnix, m.id)
				if uerr != nil {
					return uerr
				}
				if n, _ := res.RowsAffected(); n > 0 {
					csSet[m.csID] = true
				}
			}
		}

		for csID := range csSet {
			if err := recomputeChangeSetAndInsightTx(tx, csID, nowUnix); err != nil {
				return err
			}
			touchedCS = append(touchedCS, csID)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(touchedCS) > 0 {
		s.refreshPendingProposalCounts()
	}
	return touchedCS, nil
}

func recomputeChangeSetAndInsightTx(tx *sql.Tx, csID string, nowUnix int64) error {
	rows, err := tx.Query(`SELECT id,changeset_id,rev,kind,title,project_id,project_title,target_path,
		base_hash,base_content,proposed_content,edit_ops_json,diff_preview,
		candidate_artifact_id,candidate_rev_id,copy_pack_md,proposal_id,state,decided_by,decided_at
		FROM change_items WHERE changeset_id=? ORDER BY id ASC`, csID)
	if err != nil {
		return err
	}
	var items []ChangeItem
	for rows.Next() {
		var it ChangeItem
		var decUnix int64
		if err := rows.Scan(
			&it.ID, &it.ChangeSetID, &it.Rev, &it.Kind, &it.Title, &it.ProjectID, &it.ProjectTitle, &it.TargetPath,
			&it.BaseHash, &it.BaseContent, &it.ProposedContent, &it.EditOpsJSON, &it.DiffPreview,
			&it.CandidateArtifactID, &it.CandidateRevID, &it.CopyPackMD, &it.ProposalID, &it.State, &it.DecidedBy, &decUnix,
		); err != nil {
			_ = rows.Close()
			return err
		}
		it.DecidedAt = fromUnix(decUnix)
		items = append(items, it)
	}
	_ = rows.Close()

	derived := DeriveChangeSetStatus(items)
	if _, err := tx.Exec(`UPDATE changesets SET status=?, updated_at=? WHERE id=?`, derived, nowUnix, csID); err != nil {
		return err
	}
	if derived == ChangeSetApplied {
		var insID string
		if err := tx.QueryRow(`SELECT insight_id FROM changesets WHERE id=?`, csID).Scan(&insID); err == nil && insID != "" {
			_, _ = tx.Exec(`UPDATE insights SET status=?, updated_at=? WHERE id=? AND status IN ('active','queued')`,
				InsightResolved, nowUnix, insID)
		}
	}
	return nil
}

// ==================== STUDIO & OFFICE LOOP CANDIDATES ====================

const loopCandidateCols = `id,loop_id,loop_title,insight_id,insight_title,changeset_id,item_id,
	surface,target_key,project_id,target_path,artifact_id,revision_id,suggestion_id,
	base_hash,base_revision,result_hash,summary,diff_preview,edits_json,
	state,decided_by,decided_at,created_at,updated_at`

func scanLoopCandidateRow(scan func(dest ...any) error) (LoopCandidate, error) {
	var c LoopCandidate
	var decUnix, created, updated int64
	err := scan(
		&c.ID, &c.LoopID, &c.LoopTitle, &c.InsightID, &c.InsightTitle, &c.ChangeSetID, &c.ItemID,
		&c.Surface, &c.TargetKey, &c.ProjectID, &c.TargetPath, &c.ArtifactID, &c.RevisionID, &c.SuggestionID,
		&c.BaseHash, &c.BaseRevision, &c.ResultHash, &c.Summary, &c.DiffPreview, &c.EditsJSON,
		&c.State, &c.DecidedBy, &decUnix, &created, &updated,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LoopCandidate{}, ErrNotFound
		}
		return LoopCandidate{}, err
	}
	c.DecidedAt = fromUnix(decUnix)
	c.CreatedAt = time.Unix(created, 0).UTC()
	c.UpdatedAt = time.Unix(updated, 0).UTC()
	return c, nil
}

// UpsertLoopCandidate registers or refreshes a non-destructive candidate revision linked to a ChangeItem.
func (s *Store) UpsertLoopCandidate(in LoopCandidate) (LoopCandidate, error) {
	now := time.Now().UTC()
	if in.ID == "" {
		in.ID = "lcand_" + strings.ReplaceAll(uuid.NewString()[:12], "-", "")
	}
	if in.State == "" {
		in.State = CandidateStatePending
	}
	if in.EditsJSON == "" {
		in.EditsJSON = "[]"
	}
	in.CreatedAt, in.UpdatedAt = now, now
	err := s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO loop_candidates(
			id,loop_id,loop_title,insight_id,insight_title,changeset_id,item_id,
			surface,target_key,project_id,target_path,artifact_id,revision_id,suggestion_id,
			base_hash,base_revision,result_hash,summary,diff_preview,edits_json,
			state,decided_by,decided_at,created_at,updated_at
		) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,0,?,?)
		ON CONFLICT(item_id) DO UPDATE SET
			surface=excluded.surface,
			target_key=excluded.target_key,
			artifact_id=excluded.artifact_id,
			revision_id=excluded.revision_id,
			suggestion_id=excluded.suggestion_id,
			base_hash=excluded.base_hash,
			base_revision=excluded.base_revision,
			result_hash=excluded.result_hash,
			summary=excluded.summary,
			diff_preview=excluded.diff_preview,
			edits_json=excluded.edits_json,
			state=excluded.state,
			decided_by='',
			decided_at=0,
			updated_at=excluded.updated_at`,
			in.ID, in.LoopID, in.LoopTitle, in.InsightID, in.InsightTitle, in.ChangeSetID, in.ItemID,
			in.Surface, in.TargetKey, in.ProjectID, in.TargetPath, in.ArtifactID, in.RevisionID, in.SuggestionID,
			in.BaseHash, in.BaseRevision, in.ResultHash, in.Summary, in.DiffPreview, in.EditsJSON,
			in.State, in.DecidedBy, now.Unix(), now.Unix(),
		)
		if err != nil {
			return err
		}
		_, _ = tx.Exec(`UPDATE change_items SET candidate_artifact_id=CASE WHEN ?!='' THEN ? ELSE candidate_artifact_id END,
			candidate_rev_id=CASE WHEN ?!='' THEN ? ELSE candidate_rev_id END WHERE id=?`,
			in.ArtifactID, in.ArtifactID, in.RevisionID, in.RevisionID, in.ItemID)
		return nil
	})
	if err != nil {
		return LoopCandidate{}, err
	}
	return s.GetLoopCandidateByItem(in.ItemID)
}

func (s *Store) GetLoopCandidate(id string) (LoopCandidate, error) {
	row := s.db.QueryRow("SELECT "+loopCandidateCols+" FROM loop_candidates WHERE id=?", id)
	return scanLoopCandidateRow(row.Scan)
}

func (s *Store) GetLoopCandidateByItem(itemID string) (LoopCandidate, error) {
	row := s.db.QueryRow("SELECT "+loopCandidateCols+" FROM loop_candidates WHERE item_id=?", itemID)
	return scanLoopCandidateRow(row.Scan)
}

func (s *Store) ListActiveLoopCandidates() ([]LoopCandidate, error) {
	rows, err := s.db.Query("SELECT " + loopCandidateCols + " FROM loop_candidates WHERE state IN ('pending','promoting','stale') ORDER BY updated_at DESC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LoopCandidate
	for rows.Next() {
		c, err := scanLoopCandidateRow(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// ClaimLoopCandidate atomically transitions a candidate from -> to so concurrent clicks have exactly one winner.
func (s *Store) ClaimLoopCandidate(id, fromState, toState string) (bool, error) {
	var won bool
	err := s.write(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE loop_candidates SET state=?, updated_at=? WHERE id=? AND state=?`,
			toState, time.Now().UTC().Unix(), id, fromState)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		won = n == 1
		return nil
	})
	return won, err
}

// CompleteLoopCandidatePromotion atomically marks candID promoted, marks sibling pending candidates on
// the same targetKey stale, marks its ChangeItem applied, and recomputes ChangeSet + InsightResolved.
func (s *Store) CompleteLoopCandidatePromotion(candID, decidedBy string, at time.Time) error {
	return s.CompleteLoopCandidatePromotionWithHash(candID, decidedBy, "", at)
}

// CompleteLoopCandidatePromotionWithHash atomically completes candidate promotion while optionally
// updating result_hash (e.g. when Studio Sheets re-serializes workbook.xlsx on promotion).
func (s *Store) CompleteLoopCandidatePromotionWithHash(candID, decidedBy, finalResultHash string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	atUnix := at.UTC().Unix()
	err := s.write(func(tx *sql.Tx) error {
		var itemID, csID, targetKey, resultHash string
		if err := tx.QueryRow(`SELECT item_id, changeset_id, target_key, result_hash FROM loop_candidates WHERE id=?`, candID).
			Scan(&itemID, &csID, &targetKey, &resultHash); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if strings.TrimSpace(finalResultHash) != "" {
			resultHash = strings.TrimSpace(finalResultHash)
		}
		if _, err := tx.Exec(`UPDATE loop_candidates SET state=?, result_hash=?, decided_by=?, decided_at=?, updated_at=? WHERE id=?`,
			CandidateStatePromoted, resultHash, decidedBy, atUnix, atUnix, candID); err != nil {
			return err
		}
		if targetKey != "" && resultHash != "" {
			_, _ = tx.Exec(`UPDATE loop_candidates SET state=?, updated_at=? WHERE target_key=? AND id!=? AND state=? AND base_hash!=?`,
				CandidateStateStale, atUnix, targetKey, candID, CandidateStatePending, resultHash)
		}
		if _, err := tx.Exec(`UPDATE change_items SET state='applied', decided_by=?, decided_at=? WHERE id=?`,
			decidedBy, atUnix, itemID); err != nil {
			return err
		}
		return recomputeChangeSetAndInsightTx(tx, csID, atUnix)
	})
	if err == nil {
		s.refreshPendingProposalCounts()
	}
	return err
}

func (s *Store) MarkLoopCandidateState(candID, nextState, decidedBy string) error {
	nowUnix := time.Now().UTC().Unix()
	return s.write(func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE loop_candidates SET state=?, decided_by=CASE WHEN ?!='' THEN ? ELSE decided_by END,
			decided_at=CASE WHEN ?!='' THEN ? ELSE decided_at END, updated_at=? WHERE id=?`,
			nextState, decidedBy, decidedBy, decidedBy, nowUnix, nowUnix, candID)
		return err
	})
}

// RekeyProject migrates all project ID references in loops.db when a local project
// is published to a Team Server and assigned a canonical remote ID (P0-10).
func (s *Store) RekeyProject(oldID, newID string) error {
	oldID, newID = strings.TrimSpace(oldID), strings.TrimSpace(newID)
	if oldID == "" || newID == "" || oldID == newID {
		return nil
	}
	err := s.write(func(tx *sql.Tx) error {
		for _, stmt := range []string{
			`UPDATE facts SET project_id=? WHERE project_id=?`,
			`UPDATE evidence SET project_id=? WHERE project_id=?`,
			`UPDATE solutions SET target_project_id=? WHERE target_project_id=?`,
			`UPDATE change_items SET project_id=? WHERE project_id=?`,
			`UPDATE semantic_cache SET project_id=? WHERE project_id=?`,
			`UPDATE loop_candidates SET project_id=? WHERE project_id=?`,
		} {
			if _, err := tx.Exec(stmt, newID, oldID); err != nil {
				return err
			}
		}
		// Migrate cursors source_key prefix "<oldID>::<rel>" -> "<newID>::<rel>"
		_, _ = tx.Exec(`DELETE FROM cursors WHERE source_key LIKE ?`, oldID+"::%")

		// Migrate JSON project_ids_json in loops and insights
		for _, tbl := range []string{"loops", "insights"} {
			rows, qerr := tx.Query("SELECT id, project_ids_json FROM " + tbl)
			if qerr != nil {
				return qerr
			}
			type jsonUpdate struct{ id, raw string }
			var updates []jsonUpdate
			for rows.Next() {
				var id, raw string
				if rows.Scan(&id, &raw) != nil {
					continue
				}
				var list []string
				if json.Unmarshal([]byte(raw), &list) != nil {
					continue
				}
				changed := false
				for i := range list {
					if list[i] == oldID {
						list[i] = newID
						changed = true
					}
				}
				if changed {
					b, _ := json.Marshal(list)
					updates = append(updates, jsonUpdate{id: id, raw: string(b)})
				}
			}
			_ = rows.Close()
			for _, u := range updates {
				if _, err := tx.Exec("UPDATE "+tbl+" SET project_ids_json=? WHERE id=?", u.raw, u.id); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		s.refreshPendingProposalCounts()
	}
	return err
}
