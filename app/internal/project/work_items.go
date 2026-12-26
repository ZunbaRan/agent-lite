package project

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The work-item board. A member's lead claims a piece of work before a thread
// starts on it, so two members never do the same work without knowing. The
// server decides who holds an item, in one transaction; a claim is a lease
// that expires on its own when the thread that took it is gone.

// Work item statuses.
const (
	WorkOpen     = "open"
	WorkClaimed  = "claimed"
	WorkInReview = "in_review"
	WorkDone     = "done"
)

// Lease bounds of a claim.
const (
	WorkLeaseDefault = 2 * time.Hour
	WorkLeaseMax     = 7 * 24 * time.Hour
)

const (
	workTitleMax   = 200
	workTouchesMax = 64
	workTouchMax   = 300
)

// workItemsSchema is applied by OpenShared.
const workItemsSchema = `
CREATE TABLE IF NOT EXISTS project_work_items (
	project_id   TEXT NOT NULL,
	id           TEXT NOT NULL,
	title        TEXT NOT NULL,
	status       TEXT NOT NULL,
	claimed_by   TEXT NOT NULL DEFAULT '',
	thread_id    TEXT NOT NULL DEFAULT '',
	touches_json TEXT NOT NULL DEFAULT '[]',
	claim_epoch  INTEGER NOT NULL DEFAULT 0,
	lease_until  INTEGER NOT NULL DEFAULT 0,
	rev          INTEGER NOT NULL DEFAULT 1,
	updated_at   INTEGER NOT NULL,
	PRIMARY KEY (project_id, id)
);`

// WorkItem is one piece of work on a project's board.
type WorkItem struct {
	ID         string    `json:"id"`
	ProjectID  string    `json:"project_id"`
	Title      string    `json:"title"`
	Status     string    `json:"status"`               // "open" | "claimed" | "in_review" | "done"
	ClaimedBy  string    `json:"claimed_by,omitempty"` // @handle
	ThreadID   string    `json:"thread_id,omitempty"`
	Touches    []string  `json:"touches,omitempty"` // paths or globs the work changes
	ClaimEpoch int64     `json:"claim_epoch"`       // grows with every new holder
	LeaseUntil time.Time `json:"lease_until"`
	Rev        int64     `json:"rev"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Held reports whether somebody holds the item at now: it is claimed and the
// lease has not run out.
func (w WorkItem) Held(now time.Time) bool {
	return w.Status == WorkClaimed && w.LeaseUntil.Unix() > now.Unix()
}

// WorkItemInput creates or changes an item. An empty ID creates one with a
// new ID; empty fields of an existing item are kept.
type WorkItemInput struct {
	ID      string   `json:"id,omitempty"`
	Title   string   `json:"title,omitempty"`
	Status  string   `json:"status,omitempty"` // "open" | "in_review" | "done"
	Touches []string `json:"touches,omitempty"`
}

// ClaimResult is the answer to a claim. With Conflict set nothing changed and
// Item is what the holder has.
type ClaimResult struct {
	Item            WorkItem `json:"item"`
	Conflict        bool     `json:"conflict"`
	Holder          string   `json:"holder,omitempty"` // @handle
	HolderThreadID  string   `json:"holder_thread_id,omitempty"`
	OverlapWarnings []string `json:"overlap_warnings,omitempty"`
}

// ---------- The rules, shared by the server's table and a local board ----------

var workIDRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func cleanWorkID(id string) (string, error) {
	id = strings.TrimSpace(id)
	if !workIDRE.MatchString(id) {
		return "", fmt.Errorf("%w: invalid work item id %q", ErrInvalid, id)
	}
	return id, nil
}

func cleanWorkTitle(title string) (string, error) {
	title = clipText(oneLine(title), workTitleMax)
	if secretRE.MatchString(title) {
		return "", fmt.Errorf("%w: a work item title cannot contain a secret", ErrInvalid)
	}
	return title, nil
}

// cleanTouches normalizes paths and globs: slashes, no leading "./" or "/",
// no duplicates. Order is kept.
func cleanTouches(in []string) ([]string, error) {
	out := []string{}
	for _, t := range in {
		t = strings.ReplaceAll(strings.TrimSpace(t), "\\", "/")
		if t == "" {
			continue
		}
		if len(t) > workTouchMax {
			return nil, fmt.Errorf("%w: a touched path is too long", ErrInvalid)
		}
		if t = strings.TrimPrefix(path.Clean("/"+t), "/"); t == "" {
			t = "**" // the root: everything
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > workTouchesMax {
		return nil, fmt.Errorf("%w: a work item lists at most %d touched paths", ErrInvalid, workTouchesMax)
	}
	return out, nil
}

// TouchesOverlap reports whether two paths or globs can name the same file.
// A path also covers everything below it. "*" and "?" match inside one path
// segment, "**" matches any number of them. Two globs that cannot be told
// apart count as overlapping: this only ever produces a warning.
func TouchesOverlap(a, b string) bool {
	as, bs := strings.Split(a, "/"), strings.Split(b, "/")
	for i := 0; i < len(as) && i < len(bs); i++ {
		x, y := as[i], bs[i]
		if x == "**" || y == "**" {
			return true
		}
		gx, gy := strings.ContainsAny(x, "*?["), strings.ContainsAny(y, "*?[")
		same := x == y || (gx && gy)
		if !same && gx {
			same, _ = path.Match(x, y)
		}
		if !same && gy {
			same, _ = path.Match(y, x)
		}
		if !same {
			return false
		}
	}
	return true
}

// workOverlaps describes the other held items whose touches meet those of it.
func workOverlaps(it WorkItem, all []WorkItem, now time.Time) []string {
	var out []string
	for _, other := range all {
		if other.ID == it.ID || !other.Held(now) {
			continue
		}
		var hits []string
		for _, a := range it.Touches {
			for _, b := range other.Touches {
				if !TouchesOverlap(a, b) {
					continue
				}
				hit := a
				if a != b {
					hit = a + " ~ " + b
				}
				if !slices.Contains(hits, hit) {
					hits = append(hits, hit)
				}
			}
		}
		if len(hits) == 0 {
			continue
		}
		if len(hits) > 5 {
			hits = append(hits[:5], "…")
		}
		who := other.ClaimedBy
		if other.ThreadID != "" {
			who += " (thread " + other.ThreadID + ")"
		}
		out = append(out, fmt.Sprintf("%s %q held by %s touches the same paths: %s", other.ID, other.Title, who, strings.Join(hits, ", ")))
	}
	return out
}

// upsertWork creates cur (exists false) or changes it.
func upsertWork(cur WorkItem, exists bool, in WorkItemInput, by string, now time.Time) (WorkItem, error) {
	title, err := cleanWorkTitle(in.Title)
	if err != nil {
		return cur, err
	}
	if title != "" {
		cur.Title = title
	}
	if cur.Title == "" {
		return cur, fmt.Errorf("%w: a work item needs a title", ErrInvalid)
	}
	if in.Touches != nil {
		if cur.Touches, err = cleanTouches(in.Touches); err != nil {
			return cur, err
		}
	}
	status := strings.ToLower(strings.TrimSpace(in.Status))
	if status == "" && !exists {
		status = WorkOpen
	}
	switch status {
	case "":
	case WorkOpen, WorkInReview, WorkDone:
		if cur.Held(now) && cur.ClaimedBy != by {
			return cur, fmt.Errorf("%w: %s is held by %s", ErrForbidden, cur.ID, cur.ClaimedBy)
		}
		setWorkStatus(&cur, status)
	default:
		return cur, fmt.Errorf("%w: a work item's status is open, in_review or done; claim it to work on it", ErrInvalid)
	}
	stampWork(&cur, exists, now)
	return cur, nil
}

// claimWork gives cur to by/threadID unless somebody else holds it. all is
// the whole board, for the overlap warnings.
func claimWork(cur WorkItem, exists bool, by, threadID string, touches []string, ttl time.Duration, all []WorkItem, now time.Time) (ClaimResult, error) {
	threadID = strings.TrimSpace(threadID)
	held := cur.Held(now)
	if held && (cur.ClaimedBy != by || (cur.ThreadID != "" && cur.ThreadID != threadID)) {
		return ClaimResult{Item: cur, Conflict: true, Holder: cur.ClaimedBy, HolderThreadID: cur.ThreadID}, nil
	}
	if touches != nil {
		clean, err := cleanTouches(touches)
		if err != nil {
			return ClaimResult{}, err
		}
		cur.Touches = clean
	}
	var warnings []string
	if cur.Status == WorkDone || cur.Status == WorkInReview {
		warnings = append(warnings, strings.TrimSpace(fmt.Sprintf("%s was already marked %s %s", cur.ID, cur.Status, cur.ClaimedBy)))
	}
	if ttl <= 0 {
		ttl = WorkLeaseDefault
	}
	if !held { // the holder renewing the lease keeps the epoch
		cur.ClaimEpoch++
	}
	cur.Status, cur.ClaimedBy, cur.ThreadID = WorkClaimed, by, threadID
	cur.LeaseUntil = now.Add(min(ttl, WorkLeaseMax)).UTC().Truncate(time.Second)
	stampWork(&cur, exists, now)
	return ClaimResult{Item: cur, OverlapWarnings: append(warnings, workOverlaps(cur, all, now)...)}, nil
}

// releaseWork ends a claim. Only the holder can while the lease runs, unless
// force is set; a person releasing from the UI names no thread.
func releaseWork(cur WorkItem, by, threadID, next string, force bool, now time.Time) (WorkItem, error) {
	if next = strings.ToLower(strings.TrimSpace(next)); next == "" {
		next = WorkOpen
	}
	if next != WorkOpen && next != WorkInReview && next != WorkDone {
		return cur, fmt.Errorf("%w: a released item becomes open, in_review or done, not %q", ErrInvalid, next)
	}
	threadID = strings.TrimSpace(threadID)
	if cur.Held(now) && !force {
		if cur.ClaimedBy != by {
			return cur, fmt.Errorf("%w: %s is held by %s", ErrForbidden, cur.ID, cur.ClaimedBy)
		}
		if threadID != "" && cur.ThreadID != "" && threadID != cur.ThreadID {
			return cur, fmt.Errorf("%w: %s is held by your thread %s", ErrForbidden, cur.ID, cur.ThreadID)
		}
	}
	setWorkStatus(&cur, next)
	stampWork(&cur, true, now)
	return cur, nil
}

// setWorkStatus leaves the claimed state. Who worked on an item stays on it
// until it is open again.
func setWorkStatus(w *WorkItem, status string) {
	w.Status, w.LeaseUntil = status, time.Time{}
	if status == WorkOpen {
		w.ClaimedBy, w.ThreadID = "", ""
	}
}

func stampWork(w *WorkItem, exists bool, now time.Time) {
	if exists {
		w.Rev++
	} else {
		w.Rev = 1
	}
	w.UpdatedAt = now.UTC().Truncate(time.Second)
}

func sortWork(items []WorkItem) {
	rank := map[string]int{WorkClaimed: 0, WorkInReview: 1, WorkOpen: 2, WorkDone: 3}
	slices.SortStableFunc(items, func(a, b WorkItem) int {
		if d := rank[a.Status] - rank[b.Status]; d != 0 {
			return d
		}
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
}

// ---------- The server's side ----------

const workColumns = `id, project_id, title, status, claimed_by, thread_id, touches_json, claim_epoch, lease_until, rev, updated_at`

func scanWork(scan func(dest ...any) error) (WorkItem, error) {
	var w WorkItem
	var touches string
	var lease, updated int64
	if err := scan(&w.ID, &w.ProjectID, &w.Title, &w.Status, &w.ClaimedBy, &w.ThreadID, &touches, &w.ClaimEpoch, &lease, &w.Rev, &updated); err != nil {
		return WorkItem{}, err
	}
	_ = json.Unmarshal([]byte(touches), &w.Touches)
	if lease > 0 {
		w.LeaseUntil = time.Unix(lease, 0).UTC()
	}
	w.UpdatedAt = time.Unix(updated, 0).UTC()
	return w, nil
}

func workTx(tx *sql.Tx, pid, id string) (WorkItem, bool, error) {
	w, err := scanWork(tx.QueryRow(`SELECT `+workColumns+` FROM project_work_items WHERE project_id = ? AND id = ?`, pid, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return WorkItem{ID: id, ProjectID: pid}, false, nil
	}
	return w, err == nil, err
}

func scanWorkRows(rows *sql.Rows) ([]WorkItem, error) {
	defer rows.Close()
	out := []WorkItem{}
	for rows.Next() {
		w, err := scanWork(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func saveWorkTx(tx *sql.Tx, w WorkItem) error {
	touches, err := json.Marshal(append([]string{}, w.Touches...))
	if err != nil {
		return err
	}
	var lease int64
	if !w.LeaseUntil.IsZero() {
		lease = w.LeaseUntil.Unix()
	}
	_, err = tx.Exec(`INSERT INTO project_work_items (`+workColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id, id) DO UPDATE SET title = excluded.title, status = excluded.status, claimed_by = excluded.claimed_by,
			thread_id = excluded.thread_id, touches_json = excluded.touches_json, claim_epoch = excluded.claim_epoch,
			lease_until = excluded.lease_until, rev = excluded.rev, updated_at = excluded.updated_at`,
		w.ID, w.ProjectID, w.Title, w.Status, w.ClaimedBy, w.ThreadID, string(touches), w.ClaimEpoch, lease, w.Rev, w.UpdatedAt.Unix())
	return err
}

// ListWorkItems returns the project's board: held items first, then by last
// change.
func (s *Shared) ListWorkItems(a Actor, pid string) ([]WorkItem, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needView)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT `+workColumns+` FROM project_work_items WHERE project_id = ?`, r.id)
	if err != nil {
		return nil, err
	}
	items, err := scanWorkRows(rows)
	if err != nil {
		return nil, err
	}
	sortWork(items)
	return items, nil
}

// UpsertWorkItem creates an item or changes its title, touches or status.
func (s *Shared) UpsertWorkItem(a Actor, pid string, in WorkItemInput) (WorkItem, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return WorkItem{}, err
	}
	now := s.now()
	id := newItemID("wi", now)
	if strings.TrimSpace(in.ID) != "" {
		if id, err = cleanWorkID(in.ID); err != nil {
			return WorkItem{}, err
		}
	}
	var out WorkItem
	err = s.inTx(func(tx *sql.Tx) error {
		cur, exists, err := workTx(tx, r.id, id)
		if err != nil {
			return err
		}
		if out, err = upsertWork(cur, exists, in, a.At(), now); err != nil {
			return err
		}
		return saveWorkTx(tx, out)
	})
	if err != nil {
		return WorkItem{}, err
	}
	s.notify(r, "claims", r.seq)
	return out, nil
}

// ClaimWorkItem takes an item for the caller's thread. When somebody else
// holds it, nothing changes and the result names them. An item that is not on
// the board yet is added under its ID.
func (s *Shared) ClaimWorkItem(a Actor, pid, itemID, threadID string, touches []string, leaseTTL time.Duration) (ClaimResult, error) {
	return s.ClaimOrCreateWorkItem(a, pid, WorkItemInput{ID: itemID, Touches: touches}, threadID, leaseTTL)
}

// ClaimOrCreateWorkItem is ClaimWorkItem for a caller that may have only a
// title: without an ID the item is created and claimed in one step.
func (s *Shared) ClaimOrCreateWorkItem(a Actor, pid string, in WorkItemInput, threadID string, leaseTTL time.Duration) (ClaimResult, error) {
	s.lock()
	defer s.unlock()
	r, _, err := s.access(a, pid, needEdit)
	if err != nil {
		return ClaimResult{}, err
	}
	now := s.now()
	id, title, err := claimTarget(in, now)
	if err != nil {
		return ClaimResult{}, err
	}
	var res ClaimResult
	err = s.inTx(func(tx *sql.Tx) error {
		cur, exists, err := workTx(tx, r.id, id)
		if err != nil {
			return err
		}
		if !exists {
			cur.Title = title
		}
		rows, err := tx.Query(`SELECT `+workColumns+` FROM project_work_items WHERE project_id = ? AND status = 'claimed'`, r.id)
		if err != nil {
			return err
		}
		board, err := scanWorkRows(rows)
		if err != nil {
			return err
		}
		if res, err = claimWork(cur, exists, a.At(), threadID, in.Touches, leaseTTL, board, now); err != nil || res.Conflict {
			return err
		}
		return saveWorkTx(tx, res.Item)
	})
	if err != nil {
		return ClaimResult{}, err
	}
	if !res.Conflict {
		s.notify(r, "claims", r.seq)
	}
	return res, nil
}

// claimTarget resolves the ID a claim is about and the title a new item gets.
func claimTarget(in WorkItemInput, now time.Time) (id, title string, err error) {
	if title, err = cleanWorkTitle(in.Title); err != nil {
		return "", "", err
	}
	if strings.TrimSpace(in.ID) == "" {
		if title == "" {
			return "", "", fmt.Errorf("%w: a claim needs a work item id or a title", ErrInvalid)
		}
		return newItemID("wi", now), title, nil
	}
	if id, err = cleanWorkID(in.ID); err != nil {
		return "", "", err
	}
	if title == "" {
		title = id
	}
	return id, title, nil
}

// ReleaseWorkItem ends a claim and leaves the item open, in_review or done.
// An owner can release an item somebody else holds.
func (s *Shared) ReleaseWorkItem(a Actor, pid, itemID, threadID, nextStatus string) (WorkItem, error) {
	s.lock()
	defer s.unlock()
	r, role, err := s.access(a, pid, needEdit)
	if err != nil {
		return WorkItem{}, err
	}
	id, err := cleanWorkID(itemID)
	if err != nil {
		return WorkItem{}, err
	}
	now := s.now()
	var out WorkItem
	err = s.inTx(func(tx *sql.Tx) error {
		cur, exists, err := workTx(tx, r.id, id)
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("%w: work item %s", ErrNotFound, id)
		}
		// An agent names its thread: it never takes over someone else's work
		// on the strength of its member being an owner.
		force := role.CanManage() && strings.TrimSpace(threadID) == ""
		if out, err = releaseWork(cur, a.At(), threadID, nextStatus, force, now); err != nil {
			return err
		}
		return saveWorkTx(tx, out)
	})
	if err != nil {
		return WorkItem{}, err
	}
	s.notify(r, "claims", r.seq)
	return out, nil
}

// ---------- The board of a local project ----------

// WorkBoard is the work-item board of a project without a server: the same
// rules over a list the caller keeps in a file and guards with its own lock.
type WorkBoard struct {
	Version int        `json:"version"`
	Items   []WorkItem `json:"items"`
}

func (b *WorkBoard) find(id string) (WorkItem, bool) {
	for _, w := range b.Items {
		if w.ID == id {
			return w, true
		}
	}
	return WorkItem{ID: id}, false
}

func (b *WorkBoard) put(w WorkItem) {
	b.Version = 1
	for i := range b.Items {
		if b.Items[i].ID == w.ID {
			b.Items[i] = w
			return
		}
	}
	b.Items = append(b.Items, w)
}

// List returns the items in board order.
func (b *WorkBoard) List() []WorkItem {
	out := append([]WorkItem{}, b.Items...)
	sortWork(out)
	return out
}

// Claim is Shared.ClaimOrCreateWorkItem on this board.
func (b *WorkBoard) Claim(pid string, in WorkItemInput, by, threadID string, ttl time.Duration, now time.Time) (ClaimResult, error) {
	id, title, err := claimTarget(in, now)
	if err != nil {
		return ClaimResult{}, err
	}
	cur, exists := b.find(id)
	if !exists {
		cur.ProjectID, cur.Title = pid, title
	}
	res, err := claimWork(cur, exists, by, threadID, in.Touches, ttl, b.Items, now)
	if err == nil && !res.Conflict {
		b.put(res.Item)
	}
	return res, err
}

// Release is Shared.ReleaseWorkItem on this board.
func (b *WorkBoard) Release(id, by, threadID, next string, now time.Time) (WorkItem, error) {
	id, err := cleanWorkID(id)
	if err != nil {
		return WorkItem{}, err
	}
	cur, exists := b.find(id)
	if !exists {
		return WorkItem{}, fmt.Errorf("%w: work item %s", ErrNotFound, id)
	}
	out, err := releaseWork(cur, by, threadID, next, strings.TrimSpace(threadID) == "", now)
	if err == nil {
		b.put(out)
	}
	return out, err
}
