package serve

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/project"
)

const (
	schedulerInterval = 15 * time.Second

	refreshTimeout  = 30 * time.Second
	maxRefreshBytes = 16 << 20

	maxAutomationHistory = 20
)

// RunDueAutomations runs every project automation that is due, one after the
// other. The server calls it on a timer.
func (s *Server) RunDueAutomations() {
	if s.opts.LANOnly {
		return // a LAN host runs nothing on a timer
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-s.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	ids, err := s.shared.ActiveIDs()
	if err != nil {
		s.logf("automations: %v", err)
		return
	}
	for _, pid := range ids {
		due, err := s.takeDue(pid)
		if err != nil {
			s.logf("automations of %s: %v", pid, err)
			continue
		}
		for _, t := range due {
			if ctx.Err() != nil {
				return
			}
			status, err := s.runAutomation(ctx, pid, t)
			s.recordAutomation(pid, t.ID, status, err)
		}
	}
}

// takeDue returns a project's due automations and moves each to its next run,
// so that a run which takes long, or a crash, never repeats it.
func (s *Server) takeDue(pid string) ([]apps.ScheduledTask, error) {
	dir, _, err := s.shared.ProjectDir(project.AutomationActor(), pid)
	if err != nil {
		return nil, err
	}
	now := s.now()
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	disk, err := s.loadAutomations(dir)
	if err != nil {
		return nil, err
	}
	var due []apps.ScheduledTask
	for i := range disk.Automations {
		t := &disk.Automations[i]
		if !t.Enabled || t.Paused || t.Completed || t.NextRunAt == nil || t.NextRunAt.After(now) {
			continue
		}
		at := now
		t.LastRunAt = &at
		t.RunCount++
		if t.Kind == apps.ScheduleOnce {
			t.Completed, t.NextRunAt = true, nil
		} else {
			t.NextRunAt = nextAutomationRun(*t, now)
		}
		due = append(due, *t)
	}
	if len(due) == 0 {
		return nil, nil
	}
	return due, s.saveAutomations(dir, disk)
}

func (s *Server) recordAutomation(pid, id, status string, runErr error) {
	err := s.changeAutomations(project.AutomationActor(), pid, func(disk *automationsDisk) error {
		i := slices.IndexFunc(disk.Automations, func(t apps.ScheduledTask) bool { return t.ID == id })
		if i < 0 {
			return nil // deleted while it ran
		}
		t := &disk.Automations[i]
		t.LastStatus, t.LastSummary, t.LastError = "ok", status, ""
		rec := apps.ScheduleRunRecord{At: s.now(), Status: "ok", Summary: status}
		if runErr != nil {
			t.LastStatus, t.LastSummary, t.LastError = "error", "", runErr.Error()
			t.ConsecutiveErrors++
			rec.Status, rec.Summary = "error", runErr.Error()
		} else {
			t.ConsecutiveErrors = 0
		}
		t.History = append(t.History, rec)
		if n := len(t.History); n > maxAutomationHistory {
			t.History = t.History[n-maxAutomationHistory:]
		}
		return nil
	})
	if err != nil {
		s.logf("automation %s of %s: %v", id, pid, err)
	}
}

func (s *Server) runAutomation(ctx context.Context, pid string, t apps.ScheduledTask) (summary string, err error) {
	switch t.Action {
	case apps.ActionProjectRefresh:
		return s.refreshSource(ctx, pid, t.Refresh)
	case apps.ActionNotify:
		if _, err := s.shared.AppendNote(project.AutomationActor(), pid, project.NoteRequest{Text: t.Prompt, Source: "automation"}); err != nil {
			return "", err
		}
		return "noted", nil
	}
	return "", fmt.Errorf("unsupported action %q", t.Action)
}

// refreshSource brings one file under sources/ up to date with its origin. It
// writes, and leaves a note, only when the bytes differ.
func (s *Server) refreshSource(ctx context.Context, pid string, ref *apps.ProjectRefresh) (string, error) {
	if err := checkRefresh(ref); err != nil {
		return "", err
	}
	a := project.AutomationActor()
	var data []byte
	var err error
	switch {
	case ref.Content != "":
		data = []byte(ref.Content)
	case strings.Contains(ref.URLOrPath, "://"):
		data, err = s.fetch(ctx, ref.URLOrPath)
	default:
		data, _, err = s.shared.ReadFile(a, pid, ref.URLOrPath)
	}
	if err != nil {
		return "", err
	}
	cur, hash, err := s.shared.ReadFile(a, pid, ref.Target)
	switch {
	case errors.Is(err, project.ErrNotFound):
		hash = ""
	case err != nil:
		return "", err
	case bytes.Equal(cur, data):
		return "unchanged", nil
	}
	// The expected hash keeps an edit a member makes meanwhile.
	if _, err := s.shared.PutFile(a, pid, ref.Target, data, hash); err != nil {
		return "", err
	}
	summary := "refreshed " + ref.Target
	if _, err := s.shared.AppendNote(a, pid, project.NoteRequest{Text: summary, Source: "automation"}); err != nil {
		return "", err
	}
	return summary, nil
}

// fetch downloads a document. The address is checked when the connection is
// made, which covers redirects and names that resolve to a local address.
func (s *Server) fetch(ctx context.Context, rawURL string) ([]byte, error) {
	dialer := &net.Dialer{Timeout: 10 * time.Second}
	if !s.opts.AutomationLoopback {
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip := net.ParseIP(host)
			if ip == nil || ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
				return fmt.Errorf("%s is an address of the server itself", host)
			}
			return nil
		}
	}
	transport := &http.Transport{DialContext: dialer.DialContext, DisableKeepAlives: true}
	client := &http.Client{Transport: transport, Timeout: refreshTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the source answered %s", resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxRefreshBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxRefreshBytes {
		return nil, errors.New("the source is too large")
	}
	return data, nil
}
