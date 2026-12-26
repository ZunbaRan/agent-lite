package shell

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/worktree"
)

// sideDeleteArmWindow is how long a "click again to delete" arm stays valid
// after the risk check found uncommitted or unmerged work in a side chat's
// worktree.
const sideDeleteArmWindow = 8 * time.Second

// gitIn runs git in dir and returns trimmed stdout. On failure the error
// carries git's stderr.
func gitIn(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(ee.Stderr) > 0 {
			return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(string(ee.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

// gitCommitsAhead counts commits reachable from ref but not from repoDir's
// HEAD (`git rev-list --count HEAD..ref`).
func gitCommitsAhead(repoDir, ref string) (int, error) {
	out, err := gitIn(repoDir, "rev-list", "--count", "HEAD.."+ref)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(out)
	if err != nil {
		return 0, fmt.Errorf("git rev-list --count: unexpected output %q: %w", out, err)
	}
	return n, nil
}

func dirExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.IsDir()
}

// sessionWorktreeBaseDir is where the shell keeps managed worktrees.
func (s *Shell) sessionWorktreeBaseDir() string {
	if strings.TrimSpace(s.agentDir) != "" {
		return filepath.Join(s.agentDir, "worktrees")
	}
	return ""
}

// sessionWorktreeRepoDir resolves the main repository that owns rec's
// worktree. It prefers the worktree's own common git dir (exact even when
// rec.WorkDir points elsewhere) and falls back to the session's bound
// directories. It returns rec.WorktreePath when nothing better is found.
// Safe to call off the main thread with a copy of the record.
func (s *Shell) sessionWorktreeRepoDir(rec SessionRecord) string {
	wtPath := strings.TrimSpace(rec.WorktreePath)
	if wtPath != "" && dirExists(wtPath) {
		if common, err := gitIn(wtPath, "rev-parse", "--path-format=absolute", "--git-common-dir"); err == nil && filepath.Base(common) == ".git" {
			if main := filepath.Dir(common); dirExists(main) {
				return main
			}
		}
	}
	var candidates []string
	if wd := strings.TrimSpace(rec.WorkDir); wd != "" {
		candidates = append(candidates, wd)
	}
	if s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		for _, pid := range normalizedMounts(&rec) {
			candidates = append(candidates, filepath.Join(s.mem.Root(), "projects", pid))
		}
		candidates = append(candidates, s.mem.Root())
	}
	candidates = append(candidates, wtPath)
	for _, cand := range candidates {
		if cand == "" {
			continue
		}
		if top, err := gitIn(cand, "rev-parse", "--show-toplevel"); err == nil && top != "" {
			return top
		}
	}
	return wtPath
}

// sessionWorktreeRisk inspects rec's isolated worktree off the main thread:
// dirty reports uncommitted tracked, staged or untracked changes; ahead counts
// commits on the worktree branch that the main repository's HEAD does not
// have. A non-nil err means the state could not be verified and callers must
// treat the session as risky.
func (s *Shell) sessionWorktreeRisk(rec SessionRecord) (dirty bool, ahead int, err error) {
	wtPath := strings.TrimSpace(rec.WorktreePath)
	if wtPath == "" {
		return false, 0, nil
	}
	wtExists := false
	if fi, statErr := os.Stat(wtPath); statErr == nil {
		if !fi.IsDir() {
			return false, 0, fmt.Errorf("worktree path %s is not a directory", wtPath)
		}
		wtExists = true
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return false, 0, statErr
	}

	target := strings.TrimSpace(rec.WorktreeBranch)
	if wtExists {
		status, err := gitIn(wtPath, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return false, 0, err
		}
		dirty = status != ""
		if target == "" {
			head, err := gitIn(wtPath, "rev-parse", "--verify", "HEAD^{commit}")
			if err != nil {
				return dirty, 0, err
			}
			target = head
		}
	}
	if target == "" {
		return dirty, 0, nil
	}

	repoDir := s.sessionWorktreeRepoDir(rec)
	if repoDir == "" || repoDir == wtPath {
		if !wtExists {
			// Neither the worktree nor its repository can be found: there is
			// nothing left on disk that deleting the session could destroy.
			return dirty, 0, nil
		}
		return dirty, 0, fmt.Errorf("main repository for worktree %s not found", wtPath)
	}
	if !wtExists {
		if _, err := gitIn(repoDir, "rev-parse", "--verify", "--quiet", target+"^{commit}"); err != nil {
			// The worktree and its branch are both gone already.
			return dirty, 0, nil
		}
	}
	ahead, err = gitCommitsAhead(repoDir, target)
	if err != nil {
		return dirty, 0, err
	}
	return dirty, ahead, nil
}

// sessionWorktreeCleanup reports what cleanupSessionWorktree did, so the
// user can be told where their work went.
type sessionWorktreeCleanup struct {
	backupRef    string // refs/agentlite/backup/... holding uncommitted work, or ""
	patchPath    string // binary patch of the same work, or ""
	keptBranch   string // worktree branch preserved instead of deleted, or ""
	keptWorktree string // unmanaged worktree left on disk untouched, or ""
	ahead        int    // unmerged commits on keptBranch (0 when unknown)
	aheadErr     error  // why the unmerged check could not run, if it failed
}

// describe renders the user-facing summary of a cleanup ("" when there is
// nothing worth telling).
func (c sessionWorktreeCleanup) describe(s *Shell) string {
	var parts []string
	if c.backupRef != "" {
		parts = append(parts, fmt.Sprintf(s.tr("未提交改动已备份到 %s", "uncommitted changes backed up to %s"), c.backupRef))
	}
	if c.keptWorktree != "" {
		parts = append(parts, fmt.Sprintf(s.tr("非托管 worktree %s 已原样保留", "unmanaged worktree %s left in place"), c.keptWorktree))
	}
	if c.keptBranch != "" {
		switch {
		case c.ahead > 0:
			parts = append(parts, fmt.Sprintf(s.tr("分支 %s 有 %d 个未合并提交，已保留", "branch %s kept (%d unmerged commits)"), c.keptBranch, c.ahead))
		default:
			parts = append(parts, fmt.Sprintf(s.tr("分支 %s 已保留（无法确认是否已合并）", "branch %s kept (could not verify it is merged)"), c.keptBranch))
		}
	}
	return strings.Join(parts, s.tr("；", "; "))
}

// cleanupSessionWorktree removes rec's worktree only after its uncommitted
// work is snapshotted into a backup ref (worktree.RemoveWithBackupResult
// refuses to remove anything it could not back up), then deletes the
// agentlite/* branch only when the main repository's HEAD already contains
// every commit on it. Unmerged or unverifiable branches are kept.
func (s *Shell) cleanupSessionWorktree(rec SessionRecord) (sessionWorktreeCleanup, error) {
	var res sessionWorktreeCleanup
	wtPath := strings.TrimSpace(rec.WorktreePath)
	if wtPath == "" {
		return res, nil
	}
	repoDir := s.sessionWorktreeRepoDir(rec)
	mgr := worktree.NewManager(s.sessionWorktreeBaseDir(), worktree.DefaultMaxWorktrees)
	if !dirExists(wtPath) {
		if _, statErr := os.Lstat(wtPath); statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
			return res, fmt.Errorf("stat worktree %s: %w", wtPath, statErr)
		}
		// Nothing on disk to back up or remove; only prune stale metadata
		// when the owning repository is still reachable.
		if repoDir != wtPath && dirExists(repoDir) {
			if _, err := gitIn(repoDir, "worktree", "prune"); err != nil {
				log.Printf("sessions: git worktree prune in %s: %v", repoDir, err)
			}
		} else {
			return res, nil
		}
	} else {
		backup, err := mgr.RemoveWithBackupResult(repoDir, wtPath)
		if errors.Is(err, worktree.ErrOutsideBaseDir) {
			// Not a worktree this app manages: leave it (and its branch,
			// which is still checked out there) untouched on disk.
			log.Printf("sessions: leaving unmanaged worktree %s in place", wtPath)
			res.keptWorktree = wtPath
			return res, nil
		}
		if err != nil {
			return res, err
		}
		res.backupRef, res.patchPath = backup.Ref, backup.PatchPath
		if backup.Ref != "" {
			log.Printf("sessions: worktree %s backed up to %s (patch %s)", wtPath, backup.Ref, backup.PatchPath)
		}
	}

	br := strings.TrimSpace(rec.WorktreeBranch)
	if !strings.HasPrefix(br, "agentlite/") {
		return res, nil
	}
	ahead, err := gitCommitsAhead(repoDir, br)
	if err != nil {
		// Fail safe: never delete a branch whose merge state is unknown.
		log.Printf("sessions: keeping branch %s: unmerged check failed: %v", br, err)
		res.keptBranch, res.aheadErr = br, err
		return res, nil
	}
	if ahead > 0 {
		log.Printf("sessions: keeping branch %s: %d commits not in HEAD of %s", br, ahead, repoDir)
		res.keptBranch, res.ahead = br, ahead
		return res, nil
	}
	// -d (not -D): git re-checks that the branch is merged, a second guard.
	if out, err := exec.Command("git", "-C", repoDir, "branch", "-d", br).CombinedOutput(); err != nil {
		log.Printf("sessions: keeping branch %s: git branch -d: %v (%s)", br, err, strings.TrimSpace(string(out)))
		res.keptBranch, res.aheadErr = br, err
	}
	return res, nil
}

// sessionSafetyNotice tells the user about a data-safety event in the surface
// they are using (Console toast or the workspace card / tray toast) and logs it.
func (s *Shell) sessionSafetyNotice(msg string, toConsole bool) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	log.Printf("sessions: %s", msg)
	if toConsole || s.IsConsoleVisible() {
		s.consoleToast(msg)
		return
	}
	s.notifyWorkspaceCard(msg)
}

// isSideDeleteArmed reports whether id's delete button is waiting for the
// confirming second click. Main thread only.
func (s *Shell) isSideDeleteArmed(id string) bool {
	at, ok := s.sess.deleteArmed[id]
	return ok && time.Since(at) < sideDeleteArmWindow
}

// requestDeleteSideChat is the UI entry point for deleting a side chat (the
// Console sidebar trash icon and the workspace card). Sessions without a
// worktree are deleted on the first click as before. For a session with a
// worktree, the git checks run off the main thread; when the worktree has
// uncommitted changes or unmerged commits (or cannot be checked) the button
// arms and a notice asks for a second click within sideDeleteArmWindow, which
// then deletes. Main thread only.
func (s *Shell) requestDeleteSideChat(id string, toConsole bool) {
	s.requestRiskCheckedDelete(id, toConsole, func() { s.finishDeleteSideChat(id, toConsole) })
}

// requestDeleteWorkbenchSession is requestDeleteSideChat for a workbench
// session's trash icons: the same worktree risk check and second-click
// confirmation, finishing with deleteWorkbenchSession. Main thread only.
func (s *Shell) requestDeleteWorkbenchSession(id string) {
	s.requestRiskCheckedDelete(id, true, func() { s.deleteWorkbenchSession(id) })
}

// requestRiskCheckedDelete runs finish at once for a session without a
// worktree (or whose delete is already armed); otherwise it checks the
// worktree off the main thread and runs finish only when the worktree is
// clean and has no unmerged commits, arming a second click when it is not.
// Main thread only; finish runs on the main thread.
func (s *Shell) requestRiskCheckedDelete(id string, toConsole bool, finish func()) {
	if id == "" || id == mainSessionID {
		return
	}
	rec := s.sessionByID(id)
	if rec == nil {
		return
	}
	if strings.TrimSpace(rec.WorktreePath) == "" || s.isSideDeleteArmed(id) {
		delete(s.sess.deleteArmed, id)
		finish()
		return
	}
	if s.sess.deleteChecking == nil {
		s.sess.deleteChecking = map[string]bool{}
	}
	if s.sess.deleteChecking[id] {
		return
	}
	s.sess.deleteChecking[id] = true
	snapshot := *rec
	go func() {
		dirty, ahead, err := s.sessionWorktreeRisk(snapshot)
		s.onMain(func() {
			delete(s.sess.deleteChecking, id)
			if s.sessionByID(id) == nil {
				return
			}
			if !dirty && ahead == 0 && err == nil {
				finish()
				return
			}
			if s.sess.deleteArmed == nil {
				s.sess.deleteArmed = map[string]time.Time{}
			}
			armedAt := time.Now()
			s.sess.deleteArmed[id] = armedAt
			s.sessionSafetyNotice(sideDeleteRiskMessage(s, snapshot.Title, dirty, ahead, err), toConsole)
			if s.panel != nil {
				time.AfterFunc(sideDeleteArmWindow, func() {
					s.onMain(func() {
						if at, ok := s.sess.deleteArmed[id]; ok && at.Equal(armedAt) {
							delete(s.sess.deleteArmed, id)
						}
					})
				})
			}
		})
	}()
}

// finishDeleteSideChat deletes id and echoes the result in the Console when
// the request came from there. Main thread only.
func (s *Shell) finishDeleteSideChat(id string, toConsole bool) {
	msg, ok := s.deleteSideChatResult(id)
	if toConsole && ok {
		s.consoleToast(msg)
	}
}

func sideDeleteRiskMessage(s *Shell, title string, dirty bool, ahead int, err error) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = s.tr("旁聊", "side chat")
	}
	var what []string
	if dirty {
		what = append(what, s.tr("未提交改动（删除时会备份到 refs/agentlite/backup/）", "uncommitted changes (they will be backed up to refs/agentlite/backup/)"))
	}
	if ahead > 0 {
		what = append(what, fmt.Sprintf(s.tr("%d 个未合并提交（分支会保留）", "%d unmerged commits (the branch will be kept)"), ahead))
	}
	if err != nil {
		what = append(what, s.tr("无法确认的 Git 状态：", "a Git state that could not be checked: ")+err.Error())
	}
	return fmt.Sprintf(s.tr("「%s」的 worktree 有%s。再次点击删除以确认。", "The worktree of %q has %s. Click delete again to confirm."), title, strings.Join(what, s.tr("、", ", ")))
}

// noteMissingWorktree warns once per session and path that an isolated
// session's worktree is gone, so its tools are confined to the session's own
// directory instead of silently running in the main checkout. Safe from any
// goroutine.
func (s *Shell) noteMissingWorktree(sessID, wtPath string) {
	key := sessID + "\x00" + wtPath
	s.sess.missingWTMu.Lock()
	if s.sess.missingWTNoticed == nil {
		s.sess.missingWTNoticed = map[string]bool{}
	}
	seen := s.sess.missingWTNoticed[key]
	s.sess.missingWTNoticed[key] = true
	s.sess.missingWTMu.Unlock()
	if seen {
		return
	}
	log.Printf("sessions: worktree %s of session %s is missing; confining the session to its own directory", wtPath, sessID)
	s.onMain(func() {
		s.sessionSafetyNotice(fmt.Sprintf(s.tr("隔离 worktree 已丢失：%s。该会话不会回退到主仓库目录运行。", "Isolated worktree is missing: %s. The session will not fall back to the main repository."), wtPath), false)
	})
}

// backupCorruptSessionsFile copies an unreadable sessions.json aside as
// sessions.json.corrupt-<timestamp> before anything can overwrite it.
func backupCorruptSessionsFile(dir string, now time.Time) (string, error) {
	src := filepath.Join(dir, "sessions.json")
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer in.Close()
	dst := filepath.Join(dir, "sessions.json.corrupt-"+now.UTC().Format("20060102-150405.000000000"))
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	_, cerr := io.Copy(out, in)
	serr := out.Sync()
	clerr := out.Close()
	if err := errors.Join(cerr, serr, clerr); err != nil {
		// Drop the partial copy; the original is untouched and saving stays
		// blocked, so nothing is lost.
		if rmErr := os.Remove(dst); rmErr != nil {
			return "", errors.Join(err, rmErr)
		}
		return "", err
	}
	return dst, nil
}
