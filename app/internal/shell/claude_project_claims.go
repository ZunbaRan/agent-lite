package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// The claim board (任务认领板): who works on what, so that two threads, or two
// members' threads, do not do the same work. A Team Project's board lives on
// the server; any other project keeps its own in _meta/work_items.json.

// ---------- The board of a local project ----------

func (s *Shell) projectWorkBoardPath(projID string) string {
	p := s.claudeProjectConfigPath(projID)
	if p == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(p), "work_items.json")
}

func (s *Shell) readWorkBoardLocked(projID string) (*project.WorkBoard, error) {
	board := &project.WorkBoard{Version: 1}
	p := s.projectWorkBoardPath(projID)
	if p == "" {
		return board, errors.New("project workspace unavailable")
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return board, nil
	}
	if err != nil {
		return board, err
	}
	if err := json.Unmarshal(raw, board); err != nil {
		return &project.WorkBoard{Version: 1}, fmt.Errorf("%s is damaged: %w", p, err)
	}
	return board, nil
}

// changeWorkBoard runs fn on a local project's board and saves the board when
// fn returns no error.
func (s *Shell) changeWorkBoard(projID string, fn func(b *project.WorkBoard) error) error {
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	board, err := s.readWorkBoardLocked(projID)
	if err != nil {
		return err
	}
	if err := fn(board); err != nil {
		return err
	}
	p := s.projectWorkBoardPath(projID)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(board, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func (s *Shell) localWorkItems(projID string) ([]project.WorkItem, error) {
	st := cpStore(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	board, err := s.readWorkBoardLocked(projID)
	return board.List(), err
}

func localWorkHolder() string { return "@" + localMember().Handle }

// ---------- mcpserver.ProjectThreadController: work_list, work_claim, work_release ----------

// teamWorkLog returns the server side of a Team Project's board.
func (s *Shell) teamWorkLog() (project.WorkLog, error) {
	t := s.teamProjects()
	if t == nil || !t.AnyConnected() {
		return nil, project.ErrOffline
	}
	return t, nil
}

// ListProjectWork returns the claim board of a project.
func (s *Shell) ListProjectWork(ctx context.Context, callerSessionID, projectID string) (mcpserver.ProjectWorkList, error) {
	projID, err := s.resolveCallerProjectID(callerSessionID, projectID)
	if err != nil {
		return mcpserver.ProjectWorkList{}, err
	}
	out := mcpserver.ProjectWorkList{ProjectID: projID}
	if project.TeamProjectID(projID) {
		wl, err := s.teamWorkLog()
		if err != nil {
			return out, err
		}
		if out.Items, err = wl.WorkItems(ctx, projID); err != nil {
			return out, err
		}
		s.noteWorkItems(projID, out.Items)
		return out, nil
	}
	out.Items, err = s.localWorkItems(projID)
	return out, err
}

// ClaimProjectWork claims an item for the calling thread, creating it when the
// board does not have it yet. ClaimResult.Conflict names whoever holds it.
func (s *Shell) ClaimProjectWork(ctx context.Context, req mcpserver.ProjectWorkRequest) (project.ClaimResult, error) {
	projID, err := s.resolveCallerProjectID(req.CallerSessionID, req.ProjectID)
	if err != nil {
		return project.ClaimResult{}, err
	}
	in := project.WorkItemInput{ID: req.ItemID, Title: req.Title, Touches: req.Touches}
	lease := time.Duration(max(req.LeaseMinutes, 0)) * time.Minute
	var res project.ClaimResult
	if project.TeamProjectID(projID) {
		wl, err := s.teamWorkLog()
		if err != nil {
			return res, err
		}
		res, err = wl.ClaimWorkItem(ctx, projID, project.WorkClaimRequest{
			WorkItemInput: in, ThreadID: req.ThreadID, LeaseSeconds: int64(lease / time.Second),
		})
		if err != nil {
			return res, err
		}
		s.workStale(projID)
	} else if err := s.changeWorkBoard(projID, func(b *project.WorkBoard) (err error) {
		res, err = b.Claim(projID, in, localWorkHolder(), req.ThreadID, lease, time.Now())
		return err
	}); err != nil {
		return res, err
	}
	s.onMain(func() {})
	return res, nil
}

// ReleaseProjectWork ends a claim and leaves the item open, in_review or done.
func (s *Shell) ReleaseProjectWork(ctx context.Context, req mcpserver.ProjectWorkRequest) (project.WorkItem, error) {
	projID, err := s.resolveCallerProjectID(req.CallerSessionID, req.ProjectID)
	if err != nil {
		return project.WorkItem{}, err
	}
	var item project.WorkItem
	if project.TeamProjectID(projID) {
		wl, err := s.teamWorkLog()
		if err != nil {
			return item, err
		}
		item, err = wl.ReleaseWorkItem(ctx, projID, req.ItemID, project.WorkReleaseRequest{ThreadID: req.ThreadID, NextStatus: req.NextStatus})
		if err != nil {
			return item, err
		}
		s.workStale(projID)
	} else if err := s.changeWorkBoard(projID, func(b *project.WorkBoard) (err error) {
		item, err = b.Release(req.ItemID, localWorkHolder(), req.ThreadID, req.NextStatus, time.Now())
		return err
	}); err != nil {
		return item, err
	}
	s.onMain(func() {})
	return item, nil
}

// ---------- What the UI and the prompt know of a board ----------

type workBoardCache struct {
	items []project.WorkItem
	err   error
	at    time.Time
	busy  bool
	gen   int // counts what made the items stale
}

const workMaxAge = 15 * time.Second

func (s *Shell) workCacheLocked(st *claudeProjStoreExt, projID string) *workBoardCache {
	c := st.work[projID]
	if c == nil {
		c = &workBoardCache{}
		st.work[projID] = c
	}
	return c
}

func (s *Shell) noteWorkItems(projID string, items []project.WorkItem) {
	st := cpStore(s)
	st.workMu.Lock()
	defer st.workMu.Unlock()
	c := s.workCacheLocked(st, projID)
	c.items, c.err, c.at = items, nil, time.Now()
}

// workStale makes the next look at a Team Project's board read it again.
func (s *Shell) workStale(projID string) {
	st := cpStore(s)
	st.workMu.Lock()
	defer st.workMu.Unlock()
	if c := st.work[projID]; c != nil {
		c.gen++
		c.at = time.Time{}
	}
}

// knownWorkItems returns the board without asking the server.
func (s *Shell) knownWorkItems(projID string) []project.WorkItem {
	if !project.TeamProjectID(projID) {
		items, _ := s.localWorkItems(projID)
		return items
	}
	st := cpStore(s)
	st.workMu.Lock()
	defer st.workMu.Unlock()
	if c := st.work[projID]; c != nil {
		return c.items
	}
	return nil
}

// workItemsFor returns the board for a view. A Team Project's is what was last
// read, refreshed in the background: rendering never waits for the network.
func (s *Shell) workItemsFor(projID string) ([]project.WorkItem, error) {
	if !project.TeamProjectID(projID) {
		return s.localWorkItems(projID)
	}
	wl, err := s.teamWorkLog()
	if err != nil {
		return s.knownWorkItems(projID), err
	}
	st := cpStore(s)
	st.workMu.Lock()
	c := s.workCacheLocked(st, projID)
	items, lastErr, gen := c.items, c.err, c.gen
	load := !c.busy && time.Since(c.at) > workMaxAge
	if load {
		c.busy = true
	}
	st.workMu.Unlock()
	if !load {
		return items, lastErr
	}
	run := func() {
		ctx, cancel := teamCtx(20 * time.Second)
		defer cancel()
		got, err := wl.WorkItems(ctx, projID)
		st.workMu.Lock()
		defer st.workMu.Unlock()
		c.busy, c.err, c.at = false, err, time.Now()
		if c.gen != gen {
			c.at = time.Time{} // it changed again while loading
		}
		if err == nil {
			c.items = got
		}
	}
	if s.team.inline {
		run()
		st.workMu.Lock()
		defer st.workMu.Unlock()
		return c.items, c.err
	}
	go func() {
		run()
		s.onMain(func() {})
	}()
	return items, lastErr
}

// workClaimsContext lists the claims in force for a turn's context block.
func workClaimsContext(items []project.WorkItem, now time.Time) string {
	var sb strings.Builder
	n := 0
	for _, w := range items {
		if !w.Held(now) {
			continue
		}
		if n++; n > 8 {
			sb.WriteString("- … (work_list shows the rest)\n")
			break
		}
		fmt.Fprintf(&sb, "- %s %q held by %s", w.ID, oneLine(w.Title, 80), w.ClaimedBy)
		if w.ThreadID != "" {
			sb.WriteString(" in " + w.ThreadID)
		}
		if len(w.Touches) > 0 {
			sb.WriteString(" | touches: " + oneLine(strings.Join(w.Touches, ", "), 120))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// ---------- The card ----------

func (s *Shell) workHolderSelf(projID string) string {
	if project.TeamProjectID(projID) {
		if t := s.teamProjects(); t != nil {
			return "@" + strings.TrimPrefix(t.Me().Handle, "@")
		}
	}
	return localWorkHolder()
}

// renderWorkClaimsCard draws the claim board in the Threads tab. A project
// without items shows it only when it is a Team Project.
func (s *Shell) renderWorkClaimsCard(p memory.ProjectMeta) {
	const shown = 6
	team := project.TeamProjectID(p.ID)
	items, err := s.workItemsFor(p.ID)
	if len(items) == 0 && !team && err == nil {
		return
	}
	me, now := s.workHolderSelf(p.ID), time.Now()
	ui.Column().Key("cp-claims-card").Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Text(s.tr("任务认领板 · Work Claims", "Work Claims")).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
			ui.Spacer()
			if len(items) > 0 {
				ui.Text(fmt.Sprint(len(items))).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3))
			}
		})
		if err != nil {
			ui.Text(s.teamErrText(err)).Style(style.FontSize(11.5), style.TextColor(theme.WaitFg))
		}
		if len(items) == 0 && err == nil {
			ui.Text(s.tr("还没有认领的任务。成员的主控与子线程开工前会在这里认领，避免重复劳动。", "Nothing is claimed yet. Threads claim work here before they start, so nobody does it twice.")).
				Style(style.FontSize(11.5), style.LineHeight(1.45), style.TextColor(theme.Ink3))
		}
		for i, w := range items {
			if i == shown {
				ui.Text(fmt.Sprintf(s.tr("还有 %d 项", "%d more"), len(items)-shown)).Style(style.FontSize(11), style.TextColor(theme.Ink3))
				break
			}
			s.renderWorkClaimRow(p.ID, w, me, now)
		}
	})
}

func (s *Shell) renderWorkClaimRow(projID string, w project.WorkItem, me string, now time.Time) {
	held := w.Held(now)
	label, bg, fg := s.tr("待认领", "Open"), theme.SurfaceContainer, theme.Ink2
	switch {
	case held:
		label, bg, fg = s.tr("进行中", "Claimed"), theme.RunBg, theme.RunFg
	case w.Status == project.WorkClaimed:
		label, bg, fg = s.tr("认领已过期", "Lease expired"), theme.WaitBg, theme.WaitFg
	case w.Status == project.WorkInReview:
		label, bg, fg = s.tr("待评审", "In review"), theme.WaitBg, theme.WaitFg
	case w.Status == project.WorkDone:
		label = s.tr("已完成", "Done")
	}
	var parts []string
	if w.ClaimedBy != "" {
		parts = append(parts, w.ClaimedBy)
	}
	if held {
		parts = append(parts, s.tr("租约至 ", "until ")+w.LeaseUntil.Local().Format("01-02 15:04"))
	}
	if len(w.Touches) > 0 {
		parts = append(parts, strings.Join(w.Touches, ", "))
	}
	ui.Row().Key("cp-claim-"+w.ID).Style(
		style.Width(style.Fill), style.Padding(7, 10), style.Radius(10), style.Gap(8), style.Align(style.Center), style.Background(theme.SurfaceLow),
	).Children(func() {
		s.consolePill(label, bg, fg)
		ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
			ui.Text(w.Title).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
			if len(parts) > 0 {
				ui.Text(strings.Join(parts, " · ")).Style(style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
			}
		})
		if held && w.ClaimedBy == me {
			s.consoleQuietBtn("cp-claim-rel-"+w.ID, s.tr("释放", "Release"), func() { s.releaseWorkFromCard(projID, w.ID, project.WorkOpen) })
			s.consoleQuietBtn("cp-claim-done-"+w.ID, s.tr("完成", "Done"), func() { s.releaseWorkFromCard(projID, w.ID, project.WorkDone) })
		}
	})
}

func (s *Shell) releaseWorkFromCard(projID, itemID, next string) {
	req := mcpserver.ProjectWorkRequest{ProjectID: projID, ItemID: itemID, NextStatus: next}
	done := func(err error) {
		if err != nil {
			s.viewsSetNotice(s.tr("更新认领失败：", "Could not update the claim: ") + s.teamErrText(err))
			return
		}
		s.invalidate()
	}
	if !project.TeamProjectID(projID) {
		_, err := s.ReleaseProjectWork(context.Background(), req)
		done(err)
		return
	}
	s.collabRun("work-release", func(ctx context.Context) error {
		_, err := s.ReleaseProjectWork(ctx, req)
		return err
	}, done)
}
