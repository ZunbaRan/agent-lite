package readex

import (
	"cmp"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/google/uuid"
)

// Service manages Readex workspaces, interactive lab tabs, immutable parameter
// snapshots, and floating follow-up cards. Safe for concurrent callers.
type Service struct {
	store *Store
}

// Open opens or creates a Readex SQLite database at dbPath (or dbPath/readex.db
// if dbPath is an existing directory).
func Open(dbPath string) (*Service, error) {
	st, err := OpenStore(dbPath)
	if err != nil {
		return nil, err
	}
	return NewService(st), nil
}

// NewService wraps an opened Store.
func NewService(store *Store) *Service {
	return &Service{store: store}
}

// DBPath returns the underlying SQLite file path.
func (s *Service) DBPath() string {
	if s == nil || s.store == nil {
		return ""
	}
	return s.store.Path()
}

// Close closes the underlying SQLite database.
func (s *Service) Close() error {
	if s == nil || s.store == nil {
		return nil
	}
	return s.store.Close()
}

const (
	workspaceCols = "id,title,project_id,doc_title,doc_markdown,doc_artifact_id,doc_revision_id,base_session_id,base_entry_id,layout_mode,active_lab_id,version,version_note,created,updated"
	labTabCols    = "id,workspace_id,title,source,artifact_id,revision_id,origin_entry_id,live_values_json,ord,updated"
	snapshotCols  = "id,workspace_id,lab_id,lab_title,values_json,summary,section_heading,created"
	cardCols      = "id,workspace_id,session_id,title,source_kind,quote_text,section_heading,snapshot_id,state,pinned,ord,placement,anchor_y,float_x,float_y,float_w,float_h,written_in,created,updated"
	revisionCols  = "id,workspace_id,version,title,doc_title,doc_markdown,labs_json,note,own_note,created"
)

func scanWorkspace(row scanner) (Workspace, error) {
	var w Workspace
	var created, updated int64
	err := row.Scan(
		&w.ID, &w.Title, &w.ProjectID, &w.DocTitle, &w.DocMarkdown,
		&w.DocArtifactID, &w.DocRevisionID, &w.BaseSessionID, &w.BaseEntryID,
		&w.LayoutMode, &w.ActiveLabID, &w.Version, &w.VersionNote, &created, &updated,
	)
	if err != nil {
		return Workspace{}, found(err)
	}
	w.CreatedAt = instant(created)
	w.UpdatedAt = instant(updated)
	return w, nil
}

func scanLabTab(row scanner) (LabTab, error) {
	var l LabTab
	var updated int64
	err := row.Scan(
		&l.ID, &l.WorkspaceID, &l.Title, &l.Source,
		&l.ArtifactID, &l.RevisionID, &l.OriginEntryID,
		&l.LiveValuesJSON, &l.Order, &updated,
	)
	if err != nil {
		return LabTab{}, found(err)
	}
	l.UpdatedAt = instant(updated)
	return l, nil
}

func scanSnapshot(row scanner) (Snapshot, error) {
	var snap Snapshot
	var created int64
	err := row.Scan(
		&snap.ID, &snap.WorkspaceID, &snap.LabID, &snap.LabTitle,
		&snap.ValuesJSON, &snap.Summary, &snap.SectionHeading, &created,
	)
	if err != nil {
		return Snapshot{}, found(err)
	}
	snap.CreatedAt = instant(created)
	return snap, nil
}

func scanCard(row scanner) (FollowUpCard, error) {
	var c FollowUpCard
	var pinnedInt, writtenInt int
	var created, updated int64
	err := row.Scan(
		&c.ID, &c.WorkspaceID, &c.SessionID, &c.Title,
		&c.SourceKind, &c.QuoteText, &c.SectionHeading, &c.SnapshotID,
		&c.State, &pinnedInt, &c.Order,
		&c.Placement, &c.AnchorY, &c.FloatX, &c.FloatY, &c.FloatW, &c.FloatH, &writtenInt,
		&created, &updated,
	)
	if err != nil {
		return FollowUpCard{}, found(err)
	}
	c.Pinned = pinnedInt != 0
	c.WrittenIn = writtenInt != 0
	c.CreatedAt = instant(created)
	c.UpdatedAt = instant(updated)
	return c, nil
}

func scanRevision(row scanner) (WorkspaceRevision, error) {
	var r WorkspaceRevision
	var created int64
	err := row.Scan(
		&r.ID, &r.WorkspaceID, &r.Version, &r.Title, &r.DocTitle,
		&r.DocMarkdown, &r.LabsJSON, &r.Note, &r.OwnNote, &created,
	)
	if err != nil {
		return WorkspaceRevision{}, found(err)
	}
	r.CreatedAt = instant(created)
	return r, nil
}

func getWorkspace(q querier, id string) (Workspace, error) {
	return scanWorkspace(q.QueryRow("SELECT "+workspaceCols+" FROM workspaces WHERE id=?", id))
}

func getLabTab(q querier, id string) (LabTab, error) {
	return scanLabTab(q.QueryRow("SELECT "+labTabCols+" FROM lab_tabs WHERE id=?", id))
}

func getSnapshot(q querier, id string) (Snapshot, error) {
	return scanSnapshot(q.QueryRow("SELECT "+snapshotCols+" FROM snapshots WHERE id=?", id))
}

func getCard(q querier, id string) (FollowUpCard, error) {
	return scanCard(q.QueryRow("SELECT "+cardCols+" FROM follow_up_cards WHERE id=?", id))
}

// --- Workspaces ---

// CreateWorkspace creates and persists a new Readex Workspace.
func (s *Service) CreateWorkspace(w Workspace) (Workspace, error) {
	if w.ID == "" {
		w.ID = uuid.NewString()
	}
	if w.LayoutMode == "" {
		w.LayoutMode = LayoutSplit
	}
	if !ValidLayoutMode(w.LayoutMode) {
		return Workspace{}, ErrInvalid
	}
	w.Title = strings.TrimSpace(w.Title)
	if w.Title == "" {
		w.Title = strings.TrimSpace(w.DocTitle)
	}
	if w.Title == "" {
		w.Title = "Untitled Readex"
	}

	if w.Version < 1 {
		w.Version = 1
	}

	t := now()
	w.CreatedAt = t
	w.UpdatedAt = t

	err := s.store.write(func(tx *sql.Tx) error {
		_, e := tx.Exec(
			"INSERT INTO workspaces("+workspaceCols+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
			w.ID, w.Title, w.ProjectID, w.DocTitle, w.DocMarkdown,
			w.DocArtifactID, w.DocRevisionID, w.BaseSessionID, w.BaseEntryID,
			w.LayoutMode, w.ActiveLabID, w.Version, w.VersionNote, w.CreatedAt.UnixNano(), w.UpdatedAt.UnixNano(),
		)
		return e
	})
	if err != nil {
		return Workspace{}, err
	}
	return w, nil
}

// GetWorkspace fetches a Workspace by ID.
func (s *Service) GetWorkspace(id string) (Workspace, error) {
	if id == "" {
		return Workspace{}, ErrInvalid
	}
	return getWorkspace(s.store.db, id)
}

// ListWorkspaces lists Workspaces ordered by most recently updated first.
// An optional projectID filters results to a single project when non-empty.
func (s *Service) ListWorkspaces(projectID ...string) ([]Workspace, error) {
	if len(projectID) > 0 && projectID[0] != "" {
		return collect(
			s.store.db,
			scanWorkspace,
			"SELECT "+workspaceCols+" FROM workspaces WHERE project_id=? ORDER BY updated DESC, id ASC",
			projectID[0],
		)
	}
	return collect(
		s.store.db,
		scanWorkspace,
		"SELECT "+workspaceCols+" FROM workspaces ORDER BY updated DESC, id ASC",
	)
}

// UpdateWorkspaceTitle updates a Workspace's primary display title.
func (s *Service) UpdateWorkspaceTitle(id, title string) (Workspace, error) {
	title = strings.TrimSpace(title)
	if id == "" || title == "" {
		return Workspace{}, ErrInvalid
	}
	var out Workspace
	err := s.store.write(func(tx *sql.Tx) error {
		t := now()
		res, e := tx.Exec("UPDATE workspaces SET title=?, updated=? WHERE id=?", title, t.UnixNano(), id)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getWorkspace(tx, id)
		return e
	})
	return out, err
}

// UpdateWorkspaceDoc updates a Workspace's inline Markdown or linked Artifact document.
func (s *Service) UpdateWorkspaceDoc(id, docTitle, docMarkdown, docArtifactID, docRevisionID string) (Workspace, error) {
	if id == "" {
		return Workspace{}, ErrInvalid
	}
	var out Workspace
	err := s.store.write(func(tx *sql.Tx) error {
		w, e := getWorkspace(tx, id)
		if e != nil {
			return e
		}
		t := now()
		res, e := tx.Exec(
			"UPDATE workspaces SET doc_title=?, doc_markdown=?, doc_artifact_id=?, doc_revision_id=?, updated=? WHERE id=?",
			docTitle, docMarkdown, docArtifactID, docRevisionID, t.UnixNano(), w.ID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getWorkspace(tx, w.ID)
		return e
	})
	return out, err
}

// SetWorkspaceLayout updates layoutMode ("split"|"reading"|"lab") and activeLabID.
// If layoutMode is empty, the current LayoutMode is preserved.
func (s *Service) SetWorkspaceLayout(id, layoutMode, activeLabID string) (Workspace, error) {
	if id == "" {
		return Workspace{}, ErrInvalid
	}
	if layoutMode != "" && !ValidLayoutMode(layoutMode) {
		return Workspace{}, ErrInvalid
	}
	var out Workspace
	err := s.store.write(func(tx *sql.Tx) error {
		w, e := getWorkspace(tx, id)
		if e != nil {
			return e
		}
		mode := layoutMode
		if mode == "" {
			mode = w.LayoutMode
		}
		t := now()
		res, e := tx.Exec(
			"UPDATE workspaces SET layout_mode=?, active_lab_id=?, updated=? WHERE id=?",
			mode, activeLabID, t.UnixNano(), w.ID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getWorkspace(tx, w.ID)
		return e
	})
	return out, err
}

// SetWorkspaceBaseSession binds or updates the base conversation session and entry for forked follow-up cards.
func (s *Service) SetWorkspaceBaseSession(id, baseSessionID, baseEntryID string) (Workspace, error) {
	if id == "" {
		return Workspace{}, ErrInvalid
	}
	var out Workspace
	err := s.store.write(func(tx *sql.Tx) error {
		t := now()
		res, e := tx.Exec(
			"UPDATE workspaces SET base_session_id=?, base_entry_id=?, updated=? WHERE id=?",
			baseSessionID, baseEntryID, t.UnixNano(), id,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getWorkspace(tx, id)
		return e
	})
	return out, err
}

// DeleteWorkspace deletes a Workspace and cascades deletion to its labs, snapshots, and follow-up cards.
func (s *Service) DeleteWorkspace(id string) error {
	if id == "" {
		return ErrInvalid
	}
	return s.store.write(func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM workspaces WHERE id=?", id)
		return affected(res, err)
	})
}

// --- LabTabs ---

// UpsertLabTab creates or updates a LabTab inside its Workspace.
func (s *Service) UpsertLabTab(tab LabTab) (LabTab, error) {
	if tab.WorkspaceID == "" {
		return LabTab{}, ErrInvalid
	}
	if tab.ID == "" {
		tab.ID = uuid.NewString()
	}
	tab.Title = strings.TrimSpace(tab.Title)
	if tab.Title == "" {
		tab.Title = "Interactive Lab"
	}
	normValues, err := normalizeJSONMap(tab.LiveValuesJSON)
	if err != nil {
		return LabTab{}, err
	}
	tab.LiveValuesJSON = normValues

	var out LabTab
	err = s.store.write(func(tx *sql.Tx) error {
		ws, e := getWorkspace(tx, tab.WorkspaceID)
		if e != nil {
			return e
		}
		t := now()
		existing, getErr := getLabTab(tx, tab.ID)
		if getErr == nil {
			if existing.WorkspaceID != tab.WorkspaceID {
				return ErrInvalid
			}
			ord := tab.Order
			if ord <= 0 {
				ord = existing.Order
			}
			_, e = tx.Exec(
				`UPDATE lab_tabs
				 SET title=?, source=?, artifact_id=?, revision_id=?, origin_entry_id=?, live_values_json=?, ord=?, updated=?
				 WHERE id=?`,
				tab.Title, tab.Source, tab.ArtifactID, tab.RevisionID, tab.OriginEntryID,
				tab.LiveValuesJSON, ord, t.UnixNano(), tab.ID,
			)
			if e != nil {
				return e
			}
		} else if getErr == ErrNotFound {
			ord := tab.Order
			if ord <= 0 {
				var maxOrd int
				_ = tx.QueryRow("SELECT COALESCE(MAX(ord), 0) FROM lab_tabs WHERE workspace_id=?", tab.WorkspaceID).Scan(&maxOrd)
				ord = maxOrd + 1
			}
			_, e = tx.Exec(
				"INSERT INTO lab_tabs("+labTabCols+") VALUES(?,?,?,?,?,?,?,?,?,?)",
				tab.ID, tab.WorkspaceID, tab.Title, tab.Source,
				tab.ArtifactID, tab.RevisionID, tab.OriginEntryID,
				tab.LiveValuesJSON, ord, t.UnixNano(),
			)
			if e != nil {
				return e
			}
		} else {
			return getErr
		}

		// Automatically activate first lab if workspace has no active lab yet.
		if ws.ActiveLabID == "" {
			_, e = tx.Exec("UPDATE workspaces SET active_lab_id=?, updated=? WHERE id=?", tab.ID, t.UnixNano(), ws.ID)
		} else {
			_, e = tx.Exec("UPDATE workspaces SET updated=? WHERE id=?", t.UnixNano(), ws.ID)
		}
		if e != nil {
			return e
		}
		out, e = getLabTab(tx, tab.ID)
		return e
	})
	return out, err
}

// GetLabTab fetches a single LabTab by ID.
func (s *Service) GetLabTab(labID string) (LabTab, error) {
	if labID == "" {
		return LabTab{}, ErrInvalid
	}
	return getLabTab(s.store.db, labID)
}

// ListLabTabs returns all LabTabs for workspaceID ordered by tab Order.
func (s *Service) ListLabTabs(workspaceID string) ([]LabTab, error) {
	if workspaceID == "" {
		return nil, ErrInvalid
	}
	return collect(
		s.store.db,
		scanLabTab,
		listLabTabsSQL,
		workspaceID,
	)
}

// UpdateLabValues updates the live JSON parameter map for labID.
func (s *Service) UpdateLabValues(labID, liveValuesJSON string) (LabTab, error) {
	if labID == "" {
		return LabTab{}, ErrInvalid
	}
	normValues, err := normalizeJSONMap(liveValuesJSON)
	if err != nil {
		return LabTab{}, err
	}
	var out LabTab
	err = s.store.write(func(tx *sql.Tx) error {
		t := now()
		res, e := tx.Exec(
			"UPDATE lab_tabs SET live_values_json=?, updated=? WHERE id=?",
			normValues, t.UnixNano(), labID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getLabTab(tx, labID)
		return e
	})
	return out, err
}

// DeleteLabTab removes a LabTab. Historical snapshots referencing its ID remain intact.
func (s *Service) DeleteLabTab(labID string) error {
	if labID == "" {
		return ErrInvalid
	}
	return s.store.write(func(tx *sql.Tx) error {
		tab, err := getLabTab(tx, labID)
		if err != nil {
			return err
		}
		res, err := tx.Exec("DELETE FROM lab_tabs WHERE id=?", labID)
		if err = affected(res, err); err != nil {
			return err
		}
		ws, err := getWorkspace(tx, tab.WorkspaceID)
		if err != nil {
			return nil
		}
		if ws.ActiveLabID == labID {
			var replacement string
			_ = tx.QueryRow(
				"SELECT id FROM lab_tabs WHERE workspace_id=? ORDER BY ord ASC, updated ASC, id ASC LIMIT 1",
				ws.ID,
			).Scan(&replacement)
			_, err = tx.Exec(
				"UPDATE workspaces SET active_lab_id=?, updated=? WHERE id=?",
				replacement, now().UnixNano(), ws.ID,
			)
			return err
		}
		return nil
	})
}

// --- Workspace revisions ---

const (
	listLabTabsSQL = "SELECT " + labTabCols + " FROM lab_tabs WHERE workspace_id=? ORDER BY ord ASC, updated ASC, id ASC"
	revisionsSQL   = "SELECT " + revisionCols + " FROM workspace_revisions WHERE workspace_id=? ORDER BY version DESC, created DESC, rowid DESC"
)

// resolveWorkspaceVersionNotes maps each version number of ws and revs to the
// note describing how that version was produced. Pre-0.11.4 databases stored
// the note for version V+1 in revision V's `note` column with empty `own_note`
// and `version_note`; this helper recovers those notes seamlessly.
func resolveWorkspaceVersionNotes(ws Workspace, revs []WorkspaceRevision) map[int]string {
	notes := make(map[int]string, len(revs)+1)
	curVer := max(ws.Version, 1)
	if ws.VersionNote != "" {
		notes[curVer] = ws.VersionNote
	}
	hasOwnNotes := ws.VersionNote != ""
	legacyLinear := ws.VersionNote == ""
	for _, r := range revs {
		if r.OwnNote != "" {
			notes[r.Version] = r.OwnNote
			hasOwnNotes = true
		}
		if r.Version >= curVer {
			legacyLinear = false
		}
	}
	if !hasOwnNotes && legacyLinear {
		for _, r := range revs {
			if r.Note != "" && notes[r.Version+1] == "" {
				notes[r.Version+1] = r.Note
			}
		}
	}
	return notes
}

// SaveRevisionSnapshot stores the current document and labs of workspaceID as a
// revision, then advances the workspace to the next version number (max+1 across
// active and saved versions). Existing versions are preserved so the user can
// freely switch among all versions.
func (s *Service) SaveRevisionSnapshot(workspaceID, note string) (WorkspaceRevision, error) {
	if workspaceID == "" {
		return WorkspaceRevision{}, ErrInvalid
	}
	var out WorkspaceRevision
	err := s.store.write(func(tx *sql.Tx) error {
		ws, e := getWorkspace(tx, workspaceID)
		if e != nil {
			return e
		}
		revs, e := collect(tx, scanRevision, revisionsSQL, workspaceID)
		if e != nil {
			return e
		}
		notes := resolveWorkspaceVersionNotes(ws, revs)
		curVer := max(ws.Version, 1)
		maxVer := curVer
		for _, r := range revs {
			if r.Version > maxVer {
				maxVer = r.Version
			}
			if r.Version != curVer && r.OwnNote == "" && notes[r.Version] != "" {
				if _, e = tx.Exec("UPDATE workspace_revisions SET own_note=? WHERE id=?", notes[r.Version], r.ID); e != nil {
					return e
				}
			}
		}

		tabs, e := collect(tx, scanLabTab, listLabTabsSQL, workspaceID)
		if e != nil {
			return e
		}
		if tabs == nil {
			tabs = []LabTab{}
		}
		labsJSON, e := json.Marshal(tabs)
		if e != nil {
			return e
		}
		t := now()
		rev := WorkspaceRevision{
			ID:          uuid.NewString(),
			WorkspaceID: workspaceID,
			Version:     curVer,
			Title:       ws.Title,
			DocTitle:    ws.DocTitle,
			DocMarkdown: ws.DocMarkdown,
			LabsJSON:    string(labsJSON),
			Note:        note,
			OwnNote:     notes[curVer],
			CreatedAt:   t,
		}
		if _, e = tx.Exec("DELETE FROM workspace_revisions WHERE workspace_id=? AND version=?", workspaceID, curVer); e != nil {
			return e
		}
		_, e = tx.Exec(
			"INSERT INTO workspace_revisions("+revisionCols+") VALUES(?,?,?,?,?,?,?,?,?,?)",
			rev.ID, rev.WorkspaceID, rev.Version, rev.Title, rev.DocTitle,
			rev.DocMarkdown, rev.LabsJSON, rev.Note, rev.OwnNote, t.UnixNano(),
		)
		if e != nil {
			return e
		}
		nextVer := maxVer + 1
		_, e = tx.Exec(
			"UPDATE workspaces SET version=?, version_note=?, updated=? WHERE id=?",
			nextVer, note, t.UnixNano(), workspaceID,
		)
		if e != nil {
			return e
		}
		out = rev
		return nil
	})
	return out, err
}

// ListRevisions returns the saved revisions of workspaceID, newest first.
func (s *Service) ListRevisions(workspaceID string) ([]WorkspaceRevision, error) {
	if workspaceID == "" {
		return nil, ErrInvalid
	}
	return collect(s.store.db, scanRevision, revisionsSQL, workspaceID)
}

// ListWorkspaceVersions returns all selectable versions of workspaceID (merging
// the currently active version and all saved revisions), ordered newest first.
func (s *Service) ListWorkspaceVersions(workspaceID string) ([]WorkspaceVersionInfo, error) {
	if workspaceID == "" {
		return nil, ErrInvalid
	}
	ws, err := getWorkspace(s.store.db, workspaceID)
	if err != nil {
		return nil, err
	}
	revs, err := collect(s.store.db, scanRevision, revisionsSQL, workspaceID)
	if err != nil {
		return nil, err
	}
	notes := resolveWorkspaceVersionNotes(ws, revs)
	curVer := max(ws.Version, 1)

	seen := make(map[int]bool, len(revs)+1)
	seen[curVer] = true
	versions := make([]WorkspaceVersionInfo, 0, len(revs)+1)
	versions = append(versions, WorkspaceVersionInfo{
		Version:   curVer,
		Title:     ws.Title,
		Note:      notes[curVer],
		UpdatedAt: ws.UpdatedAt,
		Current:   true,
	})
	maxVer := curVer
	for _, r := range revs {
		ver := max(r.Version, 1)
		if seen[ver] {
			continue
		}
		seen[ver] = true
		if ver > maxVer {
			maxVer = ver
		}
		versions = append(versions, WorkspaceVersionInfo{
			Version:   ver,
			Title:     r.Title,
			Note:      notes[ver],
			UpdatedAt: r.CreatedAt,
			Current:   false,
		})
	}
	slices.SortFunc(versions, func(a, b WorkspaceVersionInfo) int {
		return cmp.Compare(b.Version, a.Version)
	})
	for i := range versions {
		if versions[i].Version == maxVer {
			versions[i].Latest = true
		}
	}
	return versions, nil
}

// SwitchWorkspaceVersion switches workspaceID to targetVersion non-destructively.
// The outgoing version (document, title, and all LabTabs with their live values)
// is saved into workspace_revisions so the user can freely switch back and forth
// across v1, v2, v3, etc. without losing any version.
func (s *Service) SwitchWorkspaceVersion(workspaceID string, targetVersion int) (Workspace, []LabTab, error) {
	if workspaceID == "" || targetVersion < 1 {
		return Workspace{}, nil, ErrInvalid
	}
	var outWS Workspace
	var outTabs []LabTab
	err := s.store.write(func(tx *sql.Tx) error {
		ws, e := getWorkspace(tx, workspaceID)
		if e != nil {
			return e
		}
		curVer := max(ws.Version, 1)
		if targetVersion == curVer {
			outWS = ws
			outTabs, e = collect(tx, scanLabTab, listLabTabsSQL, workspaceID)
			return e
		}
		revs, e := collect(tx, scanRevision, revisionsSQL, workspaceID)
		if e != nil {
			return e
		}
		var targetRev *WorkspaceRevision
		for i := range revs {
			if max(revs[i].Version, 1) == targetVersion {
				targetRev = &revs[i]
				break
			}
		}
		if targetRev == nil {
			return ErrNotFound
		}

		notes := resolveWorkspaceVersionNotes(ws, revs)

		curTabs, e := collect(tx, scanLabTab, listLabTabsSQL, workspaceID)
		if e != nil {
			return e
		}
		if curTabs == nil {
			curTabs = []LabTab{}
		}
		curLabsJSON, e := json.Marshal(curTabs)
		if e != nil {
			return e
		}
		curOwnNote := notes[curVer]
		savedAt := ws.UpdatedAt
		if savedAt.IsZero() {
			savedAt = now()
		}
		if _, e = tx.Exec("DELETE FROM workspace_revisions WHERE workspace_id=? AND version=?", workspaceID, curVer); e != nil {
			return e
		}
		_, e = tx.Exec(
			"INSERT INTO workspace_revisions("+revisionCols+") VALUES(?,?,?,?,?,?,?,?,?,?)",
			uuid.NewString(), workspaceID, curVer, ws.Title, ws.DocTitle,
			ws.DocMarkdown, string(curLabsJSON), curOwnNote, curOwnNote, savedAt.UnixNano(),
		)
		if e != nil {
			return e
		}

		for _, r := range revs {
			rVer := max(r.Version, 1)
			if rVer == targetVersion || rVer == curVer {
				continue
			}
			if r.OwnNote == "" && notes[rVer] != "" {
				if _, e = tx.Exec("UPDATE workspace_revisions SET own_note=? WHERE id=?", notes[rVer], r.ID); e != nil {
					return e
				}
			}
		}

		var nextTabs []LabTab
		if strings.TrimSpace(targetRev.LabsJSON) != "" {
			if e = json.Unmarshal([]byte(targetRev.LabsJSON), &nextTabs); e != nil {
				return e
			}
		}
		if _, e = tx.Exec("DELETE FROM lab_tabs WHERE workspace_id=?", workspaceID); e != nil {
			return e
		}
		activeLabID := ""
		for i, tab := range nextTabs {
			_, e = tx.Exec(
				"INSERT INTO lab_tabs("+labTabCols+") VALUES(?,?,?,?,?,?,?,?,?,?)",
				tab.ID, workspaceID, tab.Title, tab.Source,
				tab.ArtifactID, tab.RevisionID, tab.OriginEntryID,
				tab.LiveValuesJSON, tab.Order, tab.UpdatedAt.UnixNano(),
			)
			if e != nil {
				return e
			}
			if i == 0 || tab.ID == ws.ActiveLabID {
				activeLabID = tab.ID
			}
		}

		targetOwnNote := notes[targetVersion]
		_, e = tx.Exec(
			"UPDATE workspaces SET title=?, doc_title=?, doc_markdown=?, version=?, version_note=?, active_lab_id=?, updated=? WHERE id=?",
			targetRev.Title, targetRev.DocTitle, targetRev.DocMarkdown,
			targetVersion, targetOwnNote, activeLabID, now().UnixNano(), workspaceID,
		)
		if e != nil {
			return e
		}
		if _, e = tx.Exec("DELETE FROM workspace_revisions WHERE workspace_id=? AND version=?", workspaceID, targetVersion); e != nil {
			return e
		}
		if outWS, e = getWorkspace(tx, workspaceID); e != nil {
			return e
		}
		outTabs, e = collect(tx, scanLabTab, listLabTabsSQL, workspaceID)
		return e
	})
	if err != nil {
		return Workspace{}, nil, err
	}
	return outWS, outTabs, nil
}

// UndoWorkspaceRevision restores the newest revision of workspaceID (title,
// document, version, and the full set of LabTabs under their original IDs) and
// removes that revision. It returns ErrNotFound when there is nothing to undo.
func (s *Service) UndoWorkspaceRevision(workspaceID string) (Workspace, []LabTab, error) {
	if workspaceID == "" {
		return Workspace{}, nil, ErrInvalid
	}
	var outWS Workspace
	var outTabs []LabTab
	err := s.store.write(func(tx *sql.Tx) error {
		ws, e := getWorkspace(tx, workspaceID)
		if e != nil {
			return e
		}
		rev, e := scanRevision(tx.QueryRow(revisionsSQL+" LIMIT 1", workspaceID))
		if e != nil {
			return e
		}
		var tabs []LabTab
		if strings.TrimSpace(rev.LabsJSON) != "" {
			if e = json.Unmarshal([]byte(rev.LabsJSON), &tabs); e != nil {
				return e
			}
		}

		if _, e = tx.Exec("DELETE FROM lab_tabs WHERE workspace_id=?", workspaceID); e != nil {
			return e
		}
		activeLabID := ""
		for i, tab := range tabs {
			_, e = tx.Exec(
				"INSERT INTO lab_tabs("+labTabCols+") VALUES(?,?,?,?,?,?,?,?,?,?)",
				tab.ID, workspaceID, tab.Title, tab.Source,
				tab.ArtifactID, tab.RevisionID, tab.OriginEntryID,
				tab.LiveValuesJSON, tab.Order, tab.UpdatedAt.UnixNano(),
			)
			if e != nil {
				return e
			}
			// Keep the open tab when it still exists; otherwise open the first.
			if i == 0 || tab.ID == ws.ActiveLabID {
				activeLabID = tab.ID
			}
		}

		_, e = tx.Exec(
			"UPDATE workspaces SET title=?, doc_title=?, doc_markdown=?, version=?, version_note=?, active_lab_id=?, updated=? WHERE id=?",
			rev.Title, rev.DocTitle, rev.DocMarkdown, max(rev.Version, 1), rev.OwnNote, activeLabID, now().UnixNano(), workspaceID,
		)
		if e != nil {
			return e
		}
		if _, e = tx.Exec("DELETE FROM workspace_revisions WHERE id=?", rev.ID); e != nil {
			return e
		}
		if outWS, e = getWorkspace(tx, workspaceID); e != nil {
			return e
		}
		outTabs, e = collect(tx, scanLabTab, listLabTabsSQL, workspaceID)
		return e
	})
	if err != nil {
		return Workspace{}, nil, err
	}
	return outWS, outTabs, nil
}

// --- Snapshots (Immutable) ---

// CreateSnapshot persists an immutable parameter Snapshot. Once created, a Snapshot
// cannot be modified even if the originating LabTab changes or is deleted.
func (s *Service) CreateSnapshot(snap Snapshot) (Snapshot, error) {
	if snap.WorkspaceID == "" {
		return Snapshot{}, ErrInvalid
	}
	if snap.ID == "" {
		snap.ID = uuid.NewString()
	}
	normValues, err := normalizeJSONMap(snap.ValuesJSON)
	if err != nil {
		return Snapshot{}, err
	}
	snap.ValuesJSON = normValues
	snap.CreatedAt = now()

	err = s.store.write(func(tx *sql.Tx) error {
		if _, e := getWorkspace(tx, snap.WorkspaceID); e != nil {
			return e
		}
		_, e := tx.Exec(
			"INSERT INTO snapshots("+snapshotCols+") VALUES(?,?,?,?,?,?,?,?)",
			snap.ID, snap.WorkspaceID, snap.LabID, snap.LabTitle,
			snap.ValuesJSON, snap.Summary, snap.SectionHeading,
			snap.CreatedAt.UnixNano(),
		)
		return e
	})
	if err != nil {
		return Snapshot{}, err
	}
	return snap, nil
}

// GetSnapshot fetches an immutable Snapshot by ID.
func (s *Service) GetSnapshot(id string) (Snapshot, error) {
	if id == "" {
		return Snapshot{}, ErrInvalid
	}
	return getSnapshot(s.store.db, id)
}

// ListSnapshots returns all Snapshots in workspaceID ordered newest first.
func (s *Service) ListSnapshots(workspaceID string) ([]Snapshot, error) {
	if workspaceID == "" {
		return nil, ErrInvalid
	}
	return collect(
		s.store.db,
		scanSnapshot,
		"SELECT "+snapshotCols+" FROM snapshots WHERE workspace_id=? ORDER BY created DESC, id ASC",
		workspaceID,
	)
}

// --- FollowUpCards ---

// CreateCard creates and persists a floating FollowUpCard in a Workspace.
func (s *Service) CreateCard(card FollowUpCard) (FollowUpCard, error) {
	if card.WorkspaceID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	if card.ID == "" {
		card.ID = uuid.NewString()
	}
	card.Title = strings.TrimSpace(card.Title)
	if card.Title == "" {
		card.Title = "Follow-up"
	}
	if card.SourceKind == "" {
		card.SourceKind = SourceGeneral
	}
	if !ValidSourceKind(card.SourceKind) {
		return FollowUpCard{}, ErrInvalid
	}
	if card.State == "" {
		card.State = CardOpen
	}
	if !ValidCardState(card.State) {
		return FollowUpCard{}, ErrInvalid
	}
	if strings.TrimSpace(card.Placement) == "" {
		if card.SourceKind == SourceSelection || card.SourceKind == SourceFormula {
			card.Placement = PlacementAnchored
		} else {
			card.Placement = PlacementDocked
		}
	}
	if !ValidPlacement(card.Placement) || !finiteCoords(card.AnchorY, card.FloatX, card.FloatY, card.FloatW, card.FloatH) || card.FloatW < 0 || card.FloatH < 0 {
		return FollowUpCard{}, ErrInvalid
	}

	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		if _, e := getWorkspace(tx, card.WorkspaceID); e != nil {
			return e
		}
		if card.SnapshotID != "" {
			snap, e := getSnapshot(tx, card.SnapshotID)
			if e != nil {
				return e
			}
			if snap.WorkspaceID != card.WorkspaceID {
				return ErrInvalid
			}
		}
		ord := card.Order
		if ord <= 0 {
			var maxOrd int
			_ = tx.QueryRow("SELECT COALESCE(MAX(ord), 0) FROM follow_up_cards WHERE workspace_id=?", card.WorkspaceID).Scan(&maxOrd)
			ord = maxOrd + 1
		}
		t := now()
		_, e := tx.Exec(
			"INSERT INTO follow_up_cards("+cardCols+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
			card.ID, card.WorkspaceID, card.SessionID, card.Title,
			card.SourceKind, card.QuoteText, card.SectionHeading, card.SnapshotID,
			card.State, boolInt(card.Pinned), ord,
			card.Placement, card.AnchorY, card.FloatX, card.FloatY, card.FloatW, card.FloatH, boolInt(card.WrittenIn),
			t.UnixNano(), t.UnixNano(),
		)
		if e != nil {
			return e
		}
		_, e = tx.Exec("UPDATE workspaces SET updated=? WHERE id=?", t.UnixNano(), card.WorkspaceID)
		if e != nil {
			return e
		}
		out, e = getCard(tx, card.ID)
		return e
	})
	return out, err
}

// GetCard fetches a single FollowUpCard by ID.
func (s *Service) GetCard(cardID string) (FollowUpCard, error) {
	if cardID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	return getCard(s.store.db, cardID)
}

// ListCards returns FollowUpCards for workspaceID ordered with pinned cards first,
// then by Order and creation timestamp. Archived cards are excluded unless includeArchived is true.
func (s *Service) ListCards(workspaceID string, includeArchived ...bool) ([]FollowUpCard, error) {
	if workspaceID == "" {
		return nil, ErrInvalid
	}
	withArchived := len(includeArchived) > 0 && includeArchived[0]
	if withArchived {
		return collect(
			s.store.db,
			scanCard,
			"SELECT "+cardCols+" FROM follow_up_cards WHERE workspace_id=? ORDER BY pinned DESC, ord ASC, created ASC, id ASC",
			workspaceID,
		)
	}
	return collect(
		s.store.db,
		scanCard,
		"SELECT "+cardCols+" FROM follow_up_cards WHERE workspace_id=? AND state!='archived' ORDER BY pinned DESC, ord ASC, created ASC, id ASC",
		workspaceID,
	)
}

// SetCardState transitions a card's state ("open" | "collapsed" | "archived").
func (s *Service) SetCardState(cardID, state string) (FollowUpCard, error) {
	if cardID == "" || !ValidCardState(state) {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		t := now()
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET state=?, updated=? WHERE id=?",
			state, t.UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// SetCardPinned pins or unpins a FollowUpCard so it stays open during FocusCard transitions.
func (s *Service) SetCardPinned(cardID string, pinned bool) (FollowUpCard, error) {
	if cardID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET pinned=?, updated=? WHERE id=?",
			boolInt(pinned), now().UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// SetCardPlacement moves a card between the anchored, docked, and floating
// layers and stores its position there.
func (s *Service) SetCardPlacement(cardID, placement string, floatX, floatY, anchorY float64) (FollowUpCard, error) {
	if cardID == "" || !ValidPlacement(placement) || !finiteCoords(floatX, floatY, anchorY) {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET placement=?, float_x=?, float_y=?, anchor_y=?, updated=? WHERE id=?",
			placement, floatX, floatY, anchorY, now().UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// SetCardBounds updates a floating card's position and custom dimensions (0 = default/auto).
func (s *Service) SetCardBounds(cardID string, floatX, floatY, floatW, floatH float64) (FollowUpCard, error) {
	if cardID == "" || !finiteCoords(floatX, floatY, floatW, floatH) || floatW < 0 || floatH < 0 {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET placement=?, float_x=?, float_y=?, float_w=?, float_h=?, updated=? WHERE id=?",
			PlacementFloating, floatX, floatY, floatW, floatH, now().UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// SetCardSize updates a card's custom dimensions (0 = default/auto) without changing its placement.
func (s *Service) SetCardSize(cardID string, floatW, floatH float64) (FollowUpCard, error) {
	if cardID == "" || !finiteCoords(floatW, floatH) || floatW < 0 || floatH < 0 {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET float_w=?, float_h=?, updated=? WHERE id=?",
			floatW, floatH, now().UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// SetCardWrittenIn records whether the card's answer was written into the document.
func (s *Service) SetCardWrittenIn(cardID string, writtenIn bool) (FollowUpCard, error) {
	if cardID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET written_in=?, updated=? WHERE id=?",
			boolInt(writtenIn), now().UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// UpdateCardSession binds or updates the forked child SessionID on a FollowUpCard.
func (s *Service) UpdateCardSession(cardID, sessionID string) (FollowUpCard, error) {
	if cardID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		res, e := tx.Exec(
			"UPDATE follow_up_cards SET session_id=?, updated=? WHERE id=?",
			sessionID, now().UnixNano(), cardID,
		)
		if e = affected(res, e); e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// FocusCard opens cardID inside workspaceID and optionally collapses other open
// cards (default: collapseOthers = true). Pinned and floating cards are never
// collapsed by another card's focus. If collapseOthers is explicitly
// set to false and cardID is already open, it toggles cardID to collapsed.
func (s *Service) FocusCard(workspaceID, cardID string, collapseOthers ...bool) (FollowUpCard, error) {
	if workspaceID == "" || cardID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	collapse := true
	if len(collapseOthers) > 0 {
		collapse = collapseOthers[0]
	}

	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		target, e := getCard(tx, cardID)
		if e != nil {
			return e
		}
		if target.WorkspaceID != workspaceID {
			return ErrInvalid
		}
		t := now()
		nextState := CardOpen
		if !collapse && target.State == CardOpen {
			nextState = CardCollapsed
		}
		if collapse {
			_, e = tx.Exec(
				"UPDATE follow_up_cards SET state='collapsed', updated=? WHERE workspace_id=? AND id!=? AND state='open' AND pinned=0 AND placement!=?",
				t.UnixNano(), workspaceID, cardID, PlacementFloating,
			)
			if e != nil {
				return e
			}
		}
		_, e = tx.Exec(
			"UPDATE follow_up_cards SET state=?, updated=? WHERE id=?",
			nextState, t.UnixNano(), cardID,
		)
		if e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// ToggleCard toggles a single card between "open" and "collapsed".
func (s *Service) ToggleCard(cardID string) (FollowUpCard, error) {
	if cardID == "" {
		return FollowUpCard{}, ErrInvalid
	}
	var out FollowUpCard
	err := s.store.write(func(tx *sql.Tx) error {
		c, e := getCard(tx, cardID)
		if e != nil {
			return e
		}
		next := CardOpen
		if c.State == CardOpen {
			next = CardCollapsed
		}
		_, e = tx.Exec("UPDATE follow_up_cards SET state=?, updated=? WHERE id=?", next, now().UnixNano(), cardID)
		if e != nil {
			return e
		}
		out, e = getCard(tx, cardID)
		return e
	})
	return out, err
}

// DeleteCard permanently removes a FollowUpCard.
func (s *Service) DeleteCard(cardID string) error {
	if cardID == "" {
		return ErrInvalid
	}
	return s.store.write(func(tx *sql.Tx) error {
		res, err := tx.Exec("DELETE FROM follow_up_cards WHERE id=?", cardID)
		return affected(res, err)
	})
}
