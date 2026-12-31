package serve

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/control"
	"agentlite/internal/project"
)

const (
	// SuperAdminHandle is the built-in Super Admin account handle (@admin)
	// provisioned automatically by `agent-lite serve` for Web Console login.
	SuperAdminHandle = "admin"

	// InitialAdminPasswordFile stores the auto-generated initial @admin password
	// (0600) until the Super Admin changes their password or an explicit
	// password is set.
	InitialAdminPasswordFile = "initial-admin-password"
)

// SuperAdminBootstrap describes the @admin account state after EnsureSuperAdmin.
type SuperAdminBootstrap struct {
	UID            string `json:"uid"`
	Handle         string `json:"handle"`
	Created        bool   `json:"created"`
	Updated        bool   `json:"updated"`
	Password       string `json:"password,omitempty"` // populated when newly generated or read from initial-admin-password
	PasswordFile   string `json:"password_file,omitempty"`
	HasInitialFile bool   `json:"has_initial_file"`
}

const adminPassAlphabet = "abcdefghjklmnpqrstuvwxyz23456789"

// generateAdminPassword returns "al-xxxx-xxxx-xxxx" (17 chars, ~60 bits entropy).
func generateAdminPassword() (string, error) {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 17)
	out = append(out, 'a', 'l')
	for i, c := range b {
		if i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, adminPassAlphabet[int(c)&31])
	}
	return string(out), nil
}

func (s *Server) initialAdminPasswordPath() string {
	return filepath.Join(s.dataDir, InitialAdminPasswordFile)
}

func (s *Server) hasInitialAdminPasswordFile() bool {
	if s == nil || s.dataDir == "" {
		return false
	}
	_, err := os.Stat(s.initialAdminPasswordPath())
	return err == nil
}

func (s *Server) removeInitialAdminPasswordFile() {
	if s == nil || s.dataDir == "" {
		return
	}
	_ = os.Remove(s.initialAdminPasswordPath())
}

func (s *Server) writeInitialAdminPasswordFile(pw string) (string, error) {
	p := s.initialAdminPasswordPath()
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(pw+"\n"), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return p, nil
}

// EnsureSuperAdmin ensures the built-in @admin account exists with role=admin,
// status=active, and a working password so operators can always sign into the
// Team Server Web Console directly without needing a desktop client invite first.
//
// If explicitPassword is provided, @admin's password is set (or reset) to it
// and any initial-admin-password file is removed. Otherwise, if @admin does
// not exist or has no password yet, a random password is generated and written
// (0600) to <DataDir>/initial-admin-password.
func (s *Server) EnsureSuperAdmin(explicitPassword string) (SuperAdminBootstrap, error) {
	if s.opts.LANOnly {
		return SuperAdminBootstrap{}, nil
	}
	explicitPassword = strings.TrimSpace(explicitPassword)
	if explicitPassword != "" {
		if err := checkPassword(explicitPassword); err != nil {
			return SuperAdminBootstrap{}, err
		}
	}

	var uid, role, status, pwHash string
	err := s.db.QueryRow(`SELECT uid, role, status, password_hash FROM users WHERE handle = ?`, SuperAdminHandle).
		Scan(&uid, &role, &status, &pwHash)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SuperAdminBootstrap{}, err
	}

	out := SuperAdminBootstrap{
		UID:    uid,
		Handle: SuperAdminHandle,
	}
	pwFile := s.initialAdminPasswordPath()

	if !exists {
		pw := explicitPassword
		autoGen := pw == ""
		if autoGen {
			var gerr error
			if pw, gerr = generateAdminPassword(); gerr != nil {
				return out, gerr
			}
		}
		hash, herr := hashPassword(pw)
		if herr != nil {
			return out, herr
		}
		err = s.inTx(func(tx *sql.Tx) error {
			now := s.now()
			who, cerr := createUserTx(tx, "Super Admin", SuperAdminHandle, roleAdmin, now)
			if cerr != nil {
				return cerr
			}
			if _, uerr := tx.Exec(`UPDATE users SET password_hash = ? WHERE uid = ?`, hash, who.UID); uerr != nil {
				return uerr
			}
			out.UID = who.UID
			return auditTx(tx, now, "server", "admin.bootstrap", who.UID, "super-admin")
		})
		if err != nil {
			return out, err
		}
		out.Created = true
		out.Password = pw
		if autoGen {
			if written, werr := s.writeInitialAdminPasswordFile(pw); werr == nil {
				out.PasswordFile = written
				out.HasInitialFile = true
			}
		} else {
			s.removeInitialAdminPasswordFile()
		}
		return out, nil
	}

	// @admin already exists.
	needPw := explicitPassword != "" || pwHash == ""
	needActivate := role != roleAdmin || status != statusActive
	if !needPw && !needActivate {
		if raw, rerr := os.ReadFile(pwFile); rerr == nil {
			if saved := strings.TrimSpace(string(raw)); saved != "" {
				out.Password = saved
				out.PasswordFile = pwFile
				out.HasInitialFile = true
			}
		}
		return out, nil
	}

	pw := explicitPassword
	autoGen := false
	var newHash string
	if needPw {
		if pw == "" {
			autoGen = true
			var gerr error
			if pw, gerr = generateAdminPassword(); gerr != nil {
				return out, gerr
			}
		}
		var herr error
		if newHash, herr = hashPassword(pw); herr != nil {
			return out, herr
		}
	}

	err = s.inTx(func(tx *sql.Tx) error {
		now := s.now()
		if needPw {
			if _, uerr := tx.Exec(`UPDATE users SET role = 'admin', status = 'active', password_hash = ? WHERE uid = ?`, newHash, uid); uerr != nil {
				return uerr
			}
			if _, rerr := tx.Exec(`UPDATE auth_tokens SET revoked_at = ? WHERE uid = ? AND revoked_at IS NULL`, now.Unix(), uid); rerr != nil {
				return rerr
			}
		} else if needActivate {
			if _, uerr := tx.Exec(`UPDATE users SET role = 'admin', status = 'active' WHERE uid = ?`, uid); uerr != nil {
				return uerr
			}
		}
		return auditTx(tx, now, "server", "admin.reset", uid, "super-admin")
	})
	if err != nil {
		return out, err
	}
	s.hub.drop(uid, "")
	out.Updated = true
	if needPw {
		out.Password = pw
		if autoGen {
			if written, werr := s.writeInitialAdminPasswordFile(pw); werr == nil {
				out.PasswordFile = written
				out.HasInitialFile = true
			}
		} else {
			s.removeInitialAdminPasswordFile()
		}
	}
	return out, nil
}

// RegenerateSuperAdminPassword mints a brand-new random password for @admin,
// writes it to <DataDir>/initial-admin-password (0600), revokes existing
// @admin tokens, and returns the new bootstrap credentials.
func (s *Server) RegenerateSuperAdminPassword() (SuperAdminBootstrap, error) {
	pw, err := generateAdminPassword()
	if err != nil {
		return SuperAdminBootstrap{}, err
	}
	boot, err := s.EnsureSuperAdmin(pw)
	if err != nil {
		return boot, err
	}
	if written, werr := s.writeInitialAdminPasswordFile(pw); werr == nil {
		boot.PasswordFile = written
		boot.HasInitialFile = true
	}
	boot.Password = pw
	return boot, nil
}

// ---------- Disk usage cache (30s TTL) ----------

type diskUsageEntry struct {
	bytes int64
	at    time.Time
}

var (
	diskCacheMu sync.Mutex
	diskCache   = map[string]diskUsageEntry{}
)

func cachedDirBytes(root string, now time.Time) (int64, time.Time) {
	if root == "" {
		return 0, now
	}
	diskCacheMu.Lock()
	if e, ok := diskCache[root]; ok && now.Sub(e.at) < 30*time.Second {
		diskCacheMu.Unlock()
		return e.bytes, e.at
	}
	diskCacheMu.Unlock()

	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, ierr := d.Info(); ierr == nil {
			total += fi.Size()
		}
		return nil
	})
	diskCacheMu.Lock()
	diskCache[root] = diskUsageEntry{bytes: total, at: now}
	diskCacheMu.Unlock()
	return total, now
}

// ---------- Global Super Admin Overview (/v2/admin/overview) ----------

type AdminOverviewSummary struct {
	ServerID              string    `json:"server_id"`
	ServerName            string    `json:"server_name"`
	Version               string    `json:"version"`
	StartedAt             string    `json:"started_at,omitempty"`
	UptimeSeconds         int64     `json:"uptime_seconds"`
	SandboxDriver         string    `json:"sandbox_driver,omitempty"`
	SandboxActive         bool      `json:"sandbox_active"`
	ServerShell           bool      `json:"server_shell"`
	IdleUnload            string    `json:"idle_unload"`
	UsersTotal            int       `json:"users_total"`
	UsersActive           int       `json:"users_active"`
	UsersOnline           int       `json:"users_online"`
	AdminsTotal           int       `json:"admins_total"`
	DevicesTotal          int       `json:"devices_total"`
	DevicesActive         int       `json:"devices_active"`
	ProjectsTotal         int       `json:"projects_total"`
	ProjectsArchived      int       `json:"projects_archived"`
	ProjectFilesTotal     int       `json:"project_files_total"`
	ProjectBytesTotal     int64     `json:"project_bytes_total"`
	ThreadsTotal          int       `json:"threads_total"`
	ThreadsRunning        int       `json:"threads_running"`
	LoadedTenants         int       `json:"loaded_tenants"`
	InvitesOpen           int       `json:"invites_open"`
	AuditEventsTotal      int       `json:"audit_events_total"`
	DataDirBytes          int64     `json:"data_dir_bytes"`
	DiskMeasuredAt        time.Time `json:"disk_measured_at"`
	InitialPasswordActive bool      `json:"initial_password_active"`
}

type AdminProjectMember struct {
	UID         string `json:"uid"`
	Handle      string `json:"handle"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
}

type AdminProjectItem struct {
	ID               string               `json:"id"`
	Title            string               `json:"title"`
	Kind             string               `json:"kind"`
	CreatedByUID     string               `json:"created_by_uid"`
	CreatedByHandle  string               `json:"created_by_handle"`
	CreatedByName    string               `json:"created_by_name"`
	CreatedAt        time.Time            `json:"created_at"`
	UpdatedAt        time.Time            `json:"updated_at"`
	Archived         bool                 `json:"archived"`
	ChangeSeq        int64                `json:"change_seq"`
	MemberCount      int                  `json:"member_count"`
	Members          []AdminProjectMember `json:"members"`
	CallerRole       string               `json:"caller_role,omitempty"`
	FileCount        int                  `json:"file_count"`
	TotalBytes       int64                `json:"total_bytes"`
	PendingProposals int                  `json:"pending_proposals"`
	SnapshotCount    int                  `json:"snapshot_count"`
	ThreadCount      int                  `json:"thread_count"`
	HasWebShare      bool                 `json:"has_web_share"`
}

type AdminThreadItem struct {
	ID            string    `json:"id"`
	UID           string    `json:"uid"`
	OwnerHandle   string    `json:"owner_handle"`
	OwnerName     string    `json:"owner_name"`
	Kind          string    `json:"kind"`
	Title         string    `json:"title"`
	AnchorProject string    `json:"anchor_project,omitempty"`
	ProjectTitle  string    `json:"project_title,omitempty"`
	SyncMode      string    `json:"sync_mode"`
	Running       bool      `json:"running"`
	LastSeq       int64     `json:"last_seq"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type AdminAuditItem struct {
	ID          int64     `json:"id"`
	At          time.Time `json:"at"`
	UID         string    `json:"uid"`
	ActorHandle string    `json:"actor_handle,omitempty"`
	Action      string    `json:"action"`
	Target      string    `json:"target"`
	Detail      string    `json:"detail,omitempty"`
}

type AdminOverviewResponse struct {
	Summary  AdminOverviewSummary `json:"summary"`
	Projects []AdminProjectItem   `json:"projects"`
	Threads  []AdminThreadItem    `json:"threads"`
	Audit    []AdminAuditItem     `json:"audit"`
}

func (s *Server) adminOverview(caller identity) (AdminOverviewResponse, error) {
	now := s.now()
	st := s.StatusSnapshot()
	diskBytes, diskAt := cachedDirBytes(s.dataDir, now)

	sum := AdminOverviewSummary{
		ServerID:              s.meta.ServerID,
		ServerName:            s.meta.Name,
		Version:               control.AppVersion,
		StartedAt:             st.StartedAt,
		SandboxDriver:         st.SandboxDriver,
		SandboxActive:         st.SandboxActive,
		ServerShell:           st.ServerShell,
		IdleUnload:            st.IdleUnload,
		UsersOnline:           st.OnlineUsers,
		DevicesActive:         st.Devices,
		LoadedTenants:         st.LoadedTenants,
		DataDirBytes:          diskBytes,
		DiskMeasuredAt:        diskAt,
		InitialPasswordActive: s.hasInitialAdminPasswordFile(),
	}
	s.lifeMu.Lock()
	if !s.startedAt.IsZero() {
		if up := int64(now.Sub(s.startedAt).Seconds()); up > 0 {
			sum.UptimeSeconds = up
		}
	}
	s.lifeMu.Unlock()

	_ = s.db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END), 0), COALESCE(SUM(CASE WHEN role = 'admin' AND status = 'active' THEN 1 ELSE 0 END), 0) FROM users`).
		Scan(&sum.UsersTotal, &sum.UsersActive, &sum.AdminsTotal)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&sum.DevicesTotal)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM invites WHERE uses < max_uses AND expires_at > ?`, now.Unix()).Scan(&sum.InvitesOpen)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM audit`).Scan(&sum.AuditEventsTotal)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM threads`).Scan(&sum.ThreadsTotal)

	runningIDs := s.threads.RunningIDs()
	sum.ThreadsRunning = len(runningIDs)

	// 1. All projects across the server (tenant-independent Super Admin view).
	projects := []AdminProjectItem{}
	pRows, err := s.db.Query(`
		SELECT p.id, p.title, p.kind, p.created_by, COALESCE(u.handle, ''), COALESCE(u.display_name, ''),
		       p.created_at, p.updated_at, p.archived_at, p.change_seq,
		       (SELECT COUNT(*) FROM project_files f WHERE f.project_id = p.id AND f.deleted = 0),
		       (SELECT COALESCE(SUM(f.size), 0) FROM project_files f WHERE f.project_id = p.id AND f.deleted = 0),
		       (SELECT COUNT(*) FROM proposals pr WHERE pr.project_id = p.id AND pr.status = 'pending'),
		       (SELECT COUNT(*) FROM snapshots sn WHERE sn.project_id = p.id AND sn.deleted_at IS NULL),
		       (SELECT COUNT(*) FROM threads th WHERE th.anchor_project = p.id),
		       EXISTS (SELECT 1 FROM project_web_shares ws WHERE ws.project_id = p.id AND ws.expires_at > ?)
		FROM projects p
		LEFT JOIN users u ON u.uid = p.created_by
		ORDER BY p.updated_at DESC, p.created_at DESC`, now.Unix())
	if err != nil {
		return AdminOverviewResponse{}, err
	}
	projIdx := map[string]int{}
	for pRows.Next() {
		var it AdminProjectItem
		var createdAt, updatedAt int64
		var archivedAt sql.NullInt64
		var webShare int
		if serr := pRows.Scan(
			&it.ID, &it.Title, &it.Kind, &it.CreatedByUID, &it.CreatedByHandle, &it.CreatedByName,
			&createdAt, &updatedAt, &archivedAt, &it.ChangeSeq,
			&it.FileCount, &it.TotalBytes, &it.PendingProposals, &it.SnapshotCount, &it.ThreadCount, &webShare,
		); serr != nil {
			pRows.Close()
			return AdminOverviewResponse{}, serr
		}
		if !s.projectAllowed(it.ID) {
			continue
		}
		it.CreatedAt = unixTime(createdAt)
		it.UpdatedAt = unixTime(updatedAt)
		it.Archived = archivedAt.Valid
		it.HasWebShare = webShare != 0
		it.Members = []AdminProjectMember{}
		sum.ProjectsTotal++
		if it.Archived {
			sum.ProjectsArchived++
		} else {
			sum.ProjectFilesTotal += it.FileCount
			sum.ProjectBytesTotal += it.TotalBytes
		}
		projIdx[it.ID] = len(projects)
		projects = append(projects, it)
	}
	pRows.Close()

	// Populate project members in one query.
	if len(projects) > 0 {
		mRows, merr := s.db.Query(`
			SELECT pm.project_id, pm.uid, COALESCE(u.handle, ''), COALESCE(u.display_name, ''), pm.role
			FROM project_members pm
			LEFT JOIN users u ON u.uid = pm.uid
			ORDER BY CASE pm.role WHEN 'owner' THEN 0 WHEN 'editor' THEN 1 ELSE 2 END, u.handle ASC`)
		if merr == nil {
			for mRows.Next() {
				var pid string
				var mem AdminProjectMember
				if mRows.Scan(&pid, &mem.UID, &mem.Handle, &mem.DisplayName, &mem.Role) == nil {
					if idx, ok := projIdx[pid]; ok {
						projects[idx].Members = append(projects[idx].Members, mem)
						projects[idx].MemberCount = len(projects[idx].Members)
						if mem.UID == caller.UID {
							projects[idx].CallerRole = mem.Role
						}
					}
				}
			}
			mRows.Close()
		}
	}

	// 2. Recent cloud & synced threads across the server (metadata only, never chat content).
	threads := []AdminThreadItem{}
	tRows, terr := s.db.Query(`
		SELECT t.id, t.uid, COALESCE(u.handle, ''), COALESCE(u.display_name, ''),
		       t.kind, t.title, t.anchor_project, COALESCE(p.title, ''), t.sync_mode, t.last_seq, t.updated_at
		FROM threads t
		LEFT JOIN users u ON u.uid = t.uid
		LEFT JOIN projects p ON p.id = t.anchor_project
		ORDER BY t.updated_at DESC
		LIMIT 100`)
	if terr == nil {
		for tRows.Next() {
			var th AdminThreadItem
			var upd int64
			if tRows.Scan(&th.ID, &th.UID, &th.OwnerHandle, &th.OwnerName, &th.Kind, &th.Title, &th.AnchorProject, &th.ProjectTitle, &th.SyncMode, &th.LastSeq, &upd) == nil {
				th.UpdatedAt = unixTime(upd)
				th.Running = runningIDs[th.ID]
				threads = append(threads, th)
			}
		}
		tRows.Close()
		// Float actively running threads to the top.
		sort.SliceStable(threads, func(i, j int) bool {
			if threads[i].Running != threads[j].Running {
				return threads[i].Running
			}
			return threads[i].UpdatedAt.After(threads[j].UpdatedAt)
		})
	}

	// 3. Recent audit trail.
	auditList := []AdminAuditItem{}
	aRows, aerr := s.db.Query(`
		SELECT a.id, a.at, a.uid, COALESCE(u.handle, ''), a.action, a.target, a.detail
		FROM audit a
		LEFT JOIN users u ON u.uid = a.uid
		ORDER BY a.id DESC
		LIMIT 40`)
	if aerr == nil {
		for aRows.Next() {
			var ai AdminAuditItem
			var at int64
			if aRows.Scan(&ai.ID, &at, &ai.UID, &ai.ActorHandle, &ai.Action, &ai.Target, &ai.Detail) == nil {
				ai.At = unixTime(at)
				auditList = append(auditList, ai)
			}
		}
		aRows.Close()
	}

	return AdminOverviewResponse{
		Summary:  sum,
		Projects: projects,
		Threads:  threads,
		Audit:    auditList,
	}, nil
}

func (s *Server) adminJoinProject(caller identity, projectID string) (map[string]any, error) {
	if !s.projectAllowed(projectID) {
		return nil, control.ErrNotFound("project not found: " + projectID)
	}
	members, err := s.shared.AdminJoin(actorOf(caller), projectID, project.RoleOwner)
	if err != nil {
		return nil, projectAPIError(err)
	}
	_ = s.inTx(func(tx *sql.Tx) error {
		return auditTx(tx, s.now(), caller.UID, "admin.project_join", projectID, "owner")
	})
	s.logf("admin @%s joined project %s as owner", caller.Handle, projectID)
	return map[string]any{"project_id": projectID, "role": "owner", "members": members}, nil
}
