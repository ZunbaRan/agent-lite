package serve

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/project"
	"agentlite/internal/store"
)

// Automations of a Team Project (spec 7.7): schedules that belong to the
// project, not to a member. They live in the project's automations.json on
// the server and run there as the project's own principal.

const (
	maxAutomations        = 50
	minAutomationInterval = 60 // seconds
	maxRefreshContent     = 512 << 10
)

type automationsDisk struct {
	Automations []apps.ScheduledTask `json:"automations"`
}

// loadAutomations reads a project's automations. The caller holds s.autoMu.
func (s *Server) loadAutomations(dir string) (automationsDisk, error) {
	var disk automationsDisk
	raw, err := os.ReadFile(filepath.Join(dir, project.AutomationsFile))
	if errors.Is(err, os.ErrNotExist) {
		return disk, nil
	}
	if err != nil {
		return disk, err
	}
	if err := json.Unmarshal(raw, &disk); err != nil {
		return disk, fmt.Errorf("read %s: %w", project.AutomationsFile, err)
	}
	return disk, nil
}

func (s *Server) saveAutomations(dir string, disk automationsDisk) error {
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	return store.WriteAtomic(filepath.Join(dir, project.AutomationsFile), append(raw, '\n'))
}

// changeAutomations applies fn to a project's automations and stores them.
func (s *Server) changeAutomations(a project.Actor, pid string, fn func(disk *automationsDisk) error) error {
	dir, _, err := s.shared.ProjectDir(a, pid)
	if err != nil {
		return err
	}
	s.autoMu.Lock()
	defer s.autoMu.Unlock()
	disk, err := s.loadAutomations(dir)
	if err != nil {
		return err
	}
	if err := fn(&disk); err != nil {
		return err
	}
	return s.saveAutomations(dir, disk)
}

// handleAutomations serves /v2/projects/{id}/automations: every member reads,
// owners and editors write.
func (s *Server) handleAutomations(w http.ResponseWriter, r *http.Request, a project.Actor, pid string, tail []string) {
	data, err := s.dispatchAutomations(r, a, pid, tail)
	if err != nil {
		writeProjectError(w, err)
		return
	}
	writeOK(w, data)
}

func (s *Server) dispatchAutomations(r *http.Request, a project.Actor, pid string, tail []string) (any, error) {
	if len(tail) > 1 {
		return nil, control.ErrNotFound("no such route: " + r.URL.Path)
	}
	if len(tail) == 0 && r.Method == http.MethodGet {
		dir, _, err := s.shared.ProjectDir(a, pid)
		if err != nil {
			return nil, err
		}
		s.autoMu.Lock()
		disk, err := s.loadAutomations(dir)
		s.autoMu.Unlock()
		if err != nil {
			return nil, err
		}
		if disk.Automations == nil {
			disk.Automations = []apps.ScheduledTask{}
		}
		return control.ProjectAutomationsResponse{Automations: disk.Automations}, nil
	}
	switch {
	case len(tail) == 0 && r.Method == http.MethodPost,
		len(tail) == 1 && (r.Method == http.MethodPatch || r.Method == http.MethodDelete):
	default:
		return nil, methodNotAllowed(r.Method)
	}
	if err := s.shared.CanEdit(a, pid); err != nil {
		return nil, err
	}

	if r.Method == http.MethodDelete {
		err := s.changeAutomations(a, pid, func(disk *automationsDisk) error {
			i := slices.IndexFunc(disk.Automations, func(t apps.ScheduledTask) bool { return t.ID == tail[0] })
			if i < 0 {
				return control.ErrNotFound("no such automation: " + tail[0])
			}
			disk.Automations = slices.Delete(disk.Automations, i, i+1)
			return nil
		})
		return control.DeleteResponse{Deleted: true, ID: tail[0]}, err
	}

	var req control.ProjectAutomationRequest
	if err := decodeBody(r, &req, false); err != nil {
		return nil, err
	}
	info, err := s.shared.Info(a, pid)
	if err != nil {
		return nil, err
	}
	var out apps.ScheduledTask
	err = s.changeAutomations(a, pid, func(disk *automationsDisk) error {
		if len(tail) == 0 {
			if len(disk.Automations) >= maxAutomations {
				return control.ErrInvalidArg(fmt.Sprintf("a project can have at most %d automations", maxAutomations))
			}
			t := apps.ScheduledTask{
				ID: apps.NewID("sc"), Kind: apps.ScheduleInterval, Action: apps.ActionProjectRefresh,
				Enabled: true, RunsOn: apps.RunsOnServer, ProjectID: info.ID, CreatedAt: s.now(),
			}
			if err := applyAutomation(&t, req, s.now()); err != nil {
				return err
			}
			disk.Automations = append(disk.Automations, t)
			out = t
			return nil
		}
		i := slices.IndexFunc(disk.Automations, func(t apps.ScheduledTask) bool { return t.ID == tail[0] })
		if i < 0 {
			return control.ErrNotFound("no such automation: " + tail[0])
		}
		t := disk.Automations[i]
		if err := applyAutomation(&t, req, s.now()); err != nil {
			return err
		}
		disk.Automations[i] = t
		out = t
		return nil
	})
	return out, err
}

// applyAutomation merges a request into an automation, validates the result
// and computes its next run.
func applyAutomation(t *apps.ScheduledTask, req control.ProjectAutomationRequest, now time.Time) error {
	if req.Title != nil {
		t.Title = clip(strings.Join(strings.Fields(*req.Title), " "), 120)
	}
	timing := t.NextRunAt == nil
	if req.Kind != nil {
		t.Kind, timing = *req.Kind, true
	}
	if req.Action != nil {
		t.Action = *req.Action
	}
	if req.RunAt != nil {
		at := *req.RunAt
		t.RunAt, timing = &at, true
	}
	if req.IntervalSeconds != nil {
		t.IntervalSeconds, timing = *req.IntervalSeconds, true
	}
	if req.CronExpr != nil {
		t.CronExpr, timing = strings.TrimSpace(*req.CronExpr), true
	}
	if req.Prompt != nil {
		t.Prompt = clip(*req.Prompt, 2000)
	}
	if req.Refresh != nil {
		ref := *req.Refresh
		t.Refresh = &ref
	}
	if req.Enabled != nil {
		t.Enabled = *req.Enabled
	}
	if req.Paused != nil {
		if t.Paused && !*req.Paused {
			timing = true // do not make up for the runs of the pause
		}
		t.Paused = *req.Paused
	}

	switch t.Action {
	case apps.ActionProjectRefresh:
		if err := checkRefresh(t.Refresh); err != nil {
			return err
		}
		if t.Title == "" {
			t.Title = "Refresh " + t.Refresh.Target
		}
	case apps.ActionNotify:
		if strings.TrimSpace(t.Prompt) == "" {
			return control.ErrInvalidArg("a notify automation needs a prompt: the text of its note")
		}
		t.Refresh = nil
		if t.Title == "" {
			t.Title = "Reminder"
		}
	default:
		return control.ErrInvalidArg("the action of a project automation must be project_refresh or notify")
	}
	switch t.Kind {
	case apps.ScheduleOnce:
		if t.RunAt == nil {
			return control.ErrInvalidArg("run_at is required for a one-time automation")
		}
	case apps.ScheduleInterval:
		if t.IntervalSeconds < minAutomationInterval {
			return control.ErrInvalidArg(fmt.Sprintf("interval_seconds must be at least %d", minAutomationInterval))
		}
	case apps.ScheduleCron:
		if _, err := apps.NextCronTime(t.CronExpr, now); err != nil {
			return control.ErrInvalidArg("cron_expr: " + err.Error())
		}
	default:
		return control.ErrInvalidArg("kind must be once, interval or cron")
	}
	if timing {
		t.Completed = false
		t.NextRunAt = nextAutomationRun(*t, now)
	}
	return nil
}

func nextAutomationRun(t apps.ScheduledTask, after time.Time) *time.Time {
	var next time.Time
	switch t.Kind {
	case apps.ScheduleOnce:
		if t.RunAt == nil {
			return nil
		}
		next = *t.RunAt
	case apps.ScheduleInterval:
		next = after.Add(time.Duration(max(t.IntervalSeconds, minAutomationInterval)) * time.Second)
	case apps.ScheduleCron:
		var err error
		if next, err = apps.NextCronTime(t.CronExpr, after); err != nil {
			return nil
		}
	}
	return &next
}

// checkRefresh validates and normalizes what a project_refresh does.
func checkRefresh(ref *apps.ProjectRefresh) error {
	if ref == nil {
		return control.ErrInvalidArg("refresh is required: {url_or_path or content, target}")
	}
	target := path.Clean(strings.TrimSpace(ref.Target))
	name, ok := strings.CutPrefix(target, "sources/")
	if !ok || name == "" || strings.Contains(target, "\\") || target == "sources/_links.json" ||
		!project.SharedPath(target) || project.TypedOnlyPath(target) {
		return control.ErrInvalidArg("target must be sources/<name>")
	}
	ref.Target = target
	ref.URLOrPath = strings.TrimSpace(ref.URLOrPath)
	switch {
	case (ref.URLOrPath == "") == (ref.Content == ""):
		return control.ErrInvalidArg("give either url_or_path or content")
	case ref.Content != "":
		if len(ref.Content) > maxRefreshContent {
			return control.ErrInvalidArg("content is too large")
		}
		return nil
	case strings.Contains(ref.URLOrPath, "://"):
		u, err := url.Parse(ref.URLOrPath)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return control.ErrInvalidArg("url_or_path must be an http or https URL, or a file of this project")
		}
		return nil
	}
	// A path is a file of the same project. Any other file of the server is
	// none of a project's business.
	p := path.Clean(ref.URLOrPath)
	if path.IsAbs(p) || strings.HasPrefix(p, "..") || strings.Contains(p, "\\") || !project.SharedPath(p) || p == target {
		return control.ErrInvalidArg("url_or_path must be an http or https URL, or another file of this project")
	}
	ref.URLOrPath = p
	return nil
}
