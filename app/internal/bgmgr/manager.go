// Package bgmgr supervises background worker tasks with origin-session routing,
// mounted-project tracking, pure-code watchdog stall/error detection, durable
// disk checkpoints (suspended_waiting_human across process restarts), and
// standardized 4-field handoff packet formatting (Lawrence 2.0 MON-01..MON-05).
package bgmgr

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// CheckpointStatus extends standard background task states with durable human
// wait suspension so tasks survive hours of waiting or app restarts.
type CheckpointStatus string

const (
	StatusQueued                CheckpointStatus = "queued"
	StatusRunning               CheckpointStatus = "running"
	StatusSuspendedWaitingHuman CheckpointStatus = "suspended_waiting_human"
	StatusCompleted             CheckpointStatus = "completed"
	StatusFailed                CheckpointStatus = "failed"
	StatusCancelled             CheckpointStatus = "cancelled"
)

// HandoffPacket is the standardized 4-field summary returned to the origin
// session upon completion (CTX-06 / MON-04).
type HandoffPacket struct {
	Conclusion       string   `json:"conclusion"`
	EvidenceSources  []string `json:"evidence_sources,omitempty"`
	ArtifactPath     string   `json:"artifact_path,omitempty"`
	ProposedUpdates  []string `json:"proposed_updates,omitempty"`
	OriginSessionID  string   `json:"origin_session_id"`
	TaskID           string   `json:"task_id"`
	TaskTitle        string   `json:"task_title"`
	WakeupTier       string   `json:"wakeup_tier"` // "NO_REPLY" | "AMBIENT" | "PUSH"
}

// Checkpoint is the durable on-disk record of a background task's origin,
// mounted directories, progress telemetry, and optional suspension question.
type Checkpoint struct {
	TaskID              string           `json:"task_id"`
	Title               string           `json:"title"`
	Mode                string           `json:"mode"` // "fresh" (default) | "fork"
	OriginSessionID     string           `json:"origin_session_id"`
	OriginSessionDir    string           `json:"origin_session_dir,omitempty"`
	MountedProjects     []string         `json:"mounted_projects,omitempty"`
	Prompt              string           `json:"prompt"`
	ArtifactPath        string           `json:"artifact_path,omitempty"`
	Status              CheckpointStatus `json:"status"`
	PendingQuestion     string           `json:"pending_question,omitempty"`
	SuspendReason       string           `json:"suspend_reason,omitempty"` // "approval" | "missing_material" | "stall" | "tool_errors"
	HumanResponse       string           `json:"human_response,omitempty"`
	LastTool            string           `json:"last_tool,omitempty"`
	LastStepSig         string           `json:"last_step_sig,omitempty"`
	RepeatedSteps       int              `json:"repeated_steps,omitempty"`
	ToolCalls           int              `json:"tool_calls"`
	ConsecutiveErrors   int              `json:"consecutive_errors"`
	LastProgressAt      time.Time        `json:"last_progress_at"`
	CreatedAt           time.Time        `json:"created_at"`
	UpdatedAt           time.Time        `json:"updated_at"`
	Handoff             *HandoffPacket   `json:"handoff,omitempty"`
}

// WatchdogConfig tunes pure-code anomaly interruption (0 extra LLM calls).
type WatchdogConfig struct {
	StallTimeout       time.Duration // default 2m
	MaxConsecutiveErrs int           // default 3
	MaxRepeatedSteps   int           // default 4 (same tool+args spin-loop)
}

// WatchdogAlert is emitted when the pure-code watchdog trips on a running task.
type WatchdogAlert struct {
	TaskID          string
	OriginSessionID string
	Title           string
	Reason          string // "stall" | "tool_errors" | "spin_loop"
	Detail          string
}

type diskState struct {
	Checkpoints []Checkpoint `json:"checkpoints"`
}

// Store persists background task checkpoints to <dir>/checkpoints.json and runs
// pure-code watchdog checks.
type Store struct {
	path     string
	watchdog WatchdogConfig
	now      func() time.Time

	mu    sync.RWMutex
	items map[string]*Checkpoint
}

// Open loads or initializes the durable background checkpoint store under dir.
func Open(dir string, cfg WatchdogConfig) (*Store, error) {
	if cfg.StallTimeout <= 0 {
		cfg.StallTimeout = 2 * time.Minute
	}
	if cfg.MaxConsecutiveErrs <= 0 {
		cfg.MaxConsecutiveErrs = 3
	}
	if cfg.MaxRepeatedSteps <= 0 {
		cfg.MaxRepeatedSteps = 4
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Store{
		path:     filepath.Join(dir, "checkpoints.json"),
		watchdog: cfg,
		now:      time.Now,
		items:    map[string]*Checkpoint{},
	}
	if b, err := os.ReadFile(s.path); err == nil {
		var disk diskState
		if json.Unmarshal(b, &disk) == nil {
			migrated := false
			for i := range disk.Checkpoints {
				cp := disk.Checkpoints[i]
				// If the process restarted while a task was "running" without
				// finishing, convert it to a resumable suspended checkpoint!
				if cp.Status == StatusRunning || cp.Status == StatusQueued {
					cp.Status = StatusSuspendedWaitingHuman
					cp.SuspendReason = "process_restart"
					if cp.PendingQuestion == "" {
						cp.PendingQuestion = "App restarted while this background task was in progress. Resume from saved draft?"
					}
					cp.UpdatedAt = s.now()
					migrated = true
				}
				s.items[cp.TaskID] = &cp
			}
			if migrated {
				_ = s.saveLocked()
			}
		}
	}
	return s, nil
}

// SetClock overrides the clock (used in tests).
func (s *Store) SetClock(fn func() time.Time) {
	if fn != nil {
		s.mu.Lock()
		s.now = fn
		s.mu.Unlock()
	}
}

func (s *Store) saveLocked() error {
	list := make([]Checkpoint, 0, len(s.items))
	for _, cp := range s.items {
		list = append(list, *cp)
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].CreatedAt.After(list[j].CreatedAt)
	})
	b, err := json.MarshalIndent(diskState{Checkpoints: list}, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.tmp.%d", s.path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Register creates or updates a checkpoint when a background worker is dispatched.
func (s *Store) Register(cp Checkpoint) error {
	now := s.now()
	if cp.Mode == "" {
		cp.Mode = "fresh"
	}
	if cp.OriginSessionID == "" {
		cp.OriginSessionID = "main"
	}
	if cp.Status == "" {
		cp.Status = StatusRunning
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = now
	}
	cp.UpdatedAt = now
	cp.LastProgressAt = now

	s.mu.Lock()
	copyCP := cp
	copyCP.MountedProjects = slices.Clone(cp.MountedProjects)
	s.items[cp.TaskID] = &copyCP
	err := s.saveLocked()
	s.mu.Unlock()
	return err
}

// RecordProgress updates pure-code passive telemetry (0 LLM calls).
func (s *Store) RecordProgress(taskID, activeTool string, toolCalls int, isError bool) {
	s.RecordProgressWithSig(taskID, activeTool, "", toolCalls, isError)
}

// RecordProgressWithSig extends RecordProgress with an optional step signature
// (e.g. tool+args hash) so the unified loop detects same-parameter spin loops.
func (s *Store) RecordProgressWithSig(taskID, activeTool, stepSig string, toolCalls int, isError bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.items[taskID]
	if !ok {
		return
	}
	now := s.now()
	newCall := toolCalls > cp.ToolCalls
	if newCall || (activeTool != "" && activeTool != cp.LastTool) {
		cp.LastProgressAt = now
	}
	if newCall {
		if stepSig != "" {
			if stepSig == cp.LastStepSig {
				cp.RepeatedSteps++
			} else {
				cp.LastStepSig = stepSig
				cp.RepeatedSteps = 1
			}
		} else if activeTool != "" && activeTool == cp.LastTool {
			// Without explicit args sig, don't false-positive on normal multi-read calls; reset.
			cp.RepeatedSteps = 0
		} else {
			cp.RepeatedSteps = 0
		}
		cp.ToolCalls = toolCalls
	}
	cp.LastTool = activeTool
	if isError {
		cp.ConsecutiveErrors++
	} else {
		cp.ConsecutiveErrors = 0
	}
	cp.UpdatedAt = now
}

// Suspend pauses a task into durable disk state (suspended_waiting_human) so
// the model connection can be released while waiting for user approval or input.
func (s *Store) Suspend(taskID, reason, question, partialArtifact string) (Checkpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.items[taskID]
	if !ok {
		return Checkpoint{}, fmt.Errorf("checkpoint %q not found", taskID)
	}
	cp.Status = StatusSuspendedWaitingHuman
	cp.SuspendReason = reason
	cp.PendingQuestion = strings.TrimSpace(question)
	if partialArtifact != "" {
		cp.ArtifactPath = partialArtifact
	}
	cp.UpdatedAt = s.now()
	if err := s.saveLocked(); err != nil {
		return Checkpoint{}, err
	}
	return *cp, nil
}

// Resume marks a suspended checkpoint ready to resume with the user's decision
// and returns a fresh resume prompt incorporating the partial artifact path.
func (s *Store) Resume(taskID, humanDecision string) (Checkpoint, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.items[taskID]
	if !ok {
		return Checkpoint{}, "", fmt.Errorf("checkpoint %q not found", taskID)
	}
	if cp.Status != StatusSuspendedWaitingHuman {
		return Checkpoint{}, "", fmt.Errorf("checkpoint %q is not suspended (status=%s)", taskID, cp.Status)
	}
	cp.Status = StatusRunning
	cp.HumanResponse = strings.TrimSpace(humanDecision)
	cp.ConsecutiveErrors = 0
	cp.RepeatedSteps = 0
	cp.LastStepSig = ""
	cp.LastProgressAt = s.now()
	cp.UpdatedAt = s.now()
	if err := s.saveLocked(); err != nil {
		return Checkpoint{}, "", err
	}
	resumePrompt := BuildResumePrompt(*cp)
	return *cp, resumePrompt, nil
}

// Complete finalizes a checkpoint with its 4-field HandoffPacket.
func (s *Store) Complete(taskID string, status CheckpointStatus, handoff *HandoffPacket) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp, ok := s.items[taskID]
	if !ok {
		return nil
	}
	cp.Status = status
	cp.Handoff = handoff
	cp.UpdatedAt = s.now()
	return s.saveLocked()
}

// CheckWatchdog scans running checkpoints and suspends any task that hit stall
// timeout or consecutive tool error threshold, returning alerts for the UI.
func (s *Store) CheckWatchdog() []WatchdogAlert {
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	var alerts []WatchdogAlert
	changed := false
	for _, cp := range s.items {
		if cp.Status != StatusRunning {
			continue
		}
		if cp.ConsecutiveErrors >= s.watchdog.MaxConsecutiveErrs {
			detail := fmt.Sprintf("hit %d consecutive tool errors (last tool: %s)", cp.ConsecutiveErrors, cp.LastTool)
			cp.Status = StatusSuspendedWaitingHuman
			cp.SuspendReason = "tool_errors"
			cp.PendingQuestion = "Background worker hit repeated tool errors: " + detail + ". Steer or resume?"
			cp.UpdatedAt = now
			alerts = append(alerts, WatchdogAlert{
				TaskID:          cp.TaskID,
				OriginSessionID: cp.OriginSessionID,
				Title:           cp.Title,
				Reason:          "tool_errors",
				Detail:          detail,
			})
			changed = true
			continue
		}
		if s.watchdog.MaxRepeatedSteps > 0 && cp.RepeatedSteps >= s.watchdog.MaxRepeatedSteps {
			detail := fmt.Sprintf("repeated identical step %d times (tool: %s)", cp.RepeatedSteps, cp.LastTool)
			cp.Status = StatusSuspendedWaitingHuman
			cp.SuspendReason = "spin_loop"
			cp.PendingQuestion = "Background worker appears stuck in a loop: " + detail + ". Steer with new instructions or cancel?"
			cp.UpdatedAt = now
			alerts = append(alerts, WatchdogAlert{
				TaskID:          cp.TaskID,
				OriginSessionID: cp.OriginSessionID,
				Title:           cp.Title,
				Reason:          "spin_loop",
				Detail:          detail,
			})
			changed = true
			continue
		}
		if !cp.LastProgressAt.IsZero() && now.Sub(cp.LastProgressAt) >= s.watchdog.StallTimeout {
			detail := fmt.Sprintf("no progress for %s (last tool: %s)", now.Sub(cp.LastProgressAt).Round(time.Second), cp.LastTool)
			cp.Status = StatusSuspendedWaitingHuman
			cp.SuspendReason = "stall"
			cp.PendingQuestion = "Background worker stalled: " + detail + ". Resume or cancel?"
			cp.UpdatedAt = now
			alerts = append(alerts, WatchdogAlert{
				TaskID:          cp.TaskID,
				OriginSessionID: cp.OriginSessionID,
				Title:           cp.Title,
				Reason:          "stall",
				Detail:          detail,
			})
			changed = true
		}
	}
	if changed {
		_ = s.saveLocked()
	}
	return alerts
}

// Suspended returns all checkpoints currently awaiting human confirmation/resume.
func (s *Store) Suspended() []Checkpoint {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Checkpoint
	for _, cp := range s.items {
		if cp.Status == StatusSuspendedWaitingHuman {
			out = append(out, *cp)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// List returns all checkpoints ordered newest first.
func (s *Store) List() []Checkpoint {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Checkpoint, 0, len(s.items))
	for _, cp := range s.items {
		out = append(out, *cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out
}

// Get returns a single checkpoint by ID.
func (s *Store) Get(taskID string) (Checkpoint, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp, ok := s.items[taskID]
	if !ok {
		return Checkpoint{}, false
	}
	return *cp, true
}

// BuildResumePrompt constructs a fresh-mode continuation prompt carrying the
// saved partial artifact and human decision (so resumption survives restarts).
func BuildResumePrompt(cp Checkpoint) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[Resuming suspended background task %s: %s]\n", cp.TaskID, cp.Title)
	fmt.Fprintf(&sb, "Original objective:\n%s\n", cp.Prompt)
	if len(cp.MountedProjects) > 0 {
		fmt.Fprintf(&sb, "Mounted projects in scope: %s\n", strings.Join(cp.MountedProjects, ", "))
	}
	if cp.ArtifactPath != "" {
		fmt.Fprintf(&sb, "Partial draft saved on disk (read first to avoid repeating work): %s\n", cp.ArtifactPath)
	}
	if cp.PendingQuestion != "" {
		fmt.Fprintf(&sb, "Reason paused: %s (%s)\n", cp.PendingQuestion, cp.SuspendReason)
	}
	if cp.HumanResponse != "" {
		fmt.Fprintf(&sb, "User decision / guidance: %s\n", cp.HumanResponse)
	}
	sb.WriteString("Continue cleanly and return the 4-field handoff summary: (1) Conclusion, (2) Evidence citations, (3) Artifact path, (4) Proposed updates.")
	return sb.String()
}

// FormatHandoff formats a standardized 4-field HandoffPacket for waking up the
// origin session cleanly without dumping intermediate tool chatter.
func FormatHandoff(h HandoffPacket) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[Background Handoff %s | origin:%s | tier:%s] %s\n", h.TaskID, h.OriginSessionID, h.WakeupTier, h.TaskTitle)
	fmt.Fprintf(&sb, "1. Conclusion: %s\n", strings.TrimSpace(h.Conclusion))
	if len(h.EvidenceSources) > 0 {
		fmt.Fprintf(&sb, "2. Evidence: %s\n", strings.Join(h.EvidenceSources, "; "))
	}
	if h.ArtifactPath != "" {
		fmt.Fprintf(&sb, "3. Artifact: %s\n", h.ArtifactPath)
	}
	if len(h.ProposedUpdates) > 0 {
		fmt.Fprintf(&sb, "4. Proposed updates: %s\n", strings.Join(h.ProposedUpdates, "; "))
	}
	return strings.TrimSpace(sb.String())
}

// FormatAnomalyWakeup formats an anomaly alert from the unified progress+watchdog
// loop to wake up the originating session's main agent thread (PRD MON-03).
func FormatAnomalyWakeup(a WatchdogAlert, cp Checkpoint) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[Background Task %s ANOMALY | origin:%s | reason:%s] %s\n", a.TaskID, a.OriginSessionID, a.Reason, a.Title)
	fmt.Fprintf(&sb, "Detail: %s\n", a.Detail)
	if cp.ArtifactPath != "" {
		fmt.Fprintf(&sb, "Partial draft on disk: %s\n", cp.ArtifactPath)
	}
	sb.WriteString("Action: This background worker has been checkpoint-suspended. Decide whether to (a) call bg_task_steer to redirect it if you can self-recover, or (b) present a crisp decision card to the user (resume / redirect / cancel) following NO_REPLY / [AMBIENT] / push discipline.")
	return sb.String()
}
