// Package readex provides pure-Go SQLite persistence for Readex dual-pane
// workspaces, multi-tab interactive labs, immutable parameter snapshots, and
// floating follow-up conversation cards.
package readex

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

var (
	ErrInvalid   = errors.New("readex: invalid input")
	ErrNotFound  = errors.New("readex: not found")
	ErrImmutable = errors.New("readex: snapshot is immutable")
)

const (
	LayoutSplit   = "split"
	LayoutReading = "reading"
	LayoutLab     = "lab"

	SourceParams    = "params"
	SourceSelection = "selection"
	SourceFormula   = "formula"
	SourceGeneral   = "general"

	CardOpen      = "open"
	CardCollapsed = "collapsed"
	CardArchived  = "archived"
)

// Workspace represents a Readex dual-pane reading + interactive lab workspace.
type Workspace struct {
	ID            string    `json:"id"`
	Title         string    `json:"title"`
	ProjectID     string    `json:"project_id,omitempty"`
	DocTitle      string    `json:"doc_title,omitempty"`
	DocMarkdown   string    `json:"doc_markdown,omitempty"`
	DocArtifactID string    `json:"doc_artifact_id,omitempty"`
	DocRevisionID string    `json:"doc_revision_id,omitempty"`
	BaseSessionID string    `json:"base_session_id,omitempty"`
	BaseEntryID   string    `json:"base_entry_id,omitempty"`
	LayoutMode    string    `json:"layout_mode"`
	ActiveLabID   string    `json:"active_lab_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// LabTab represents an interactive <Lab>...</Lab> tab attached to a Workspace.
type LabTab struct {
	ID             string    `json:"id"`
	WorkspaceID    string    `json:"workspace_id"`
	Title          string    `json:"title"`
	Source         string    `json:"source"`
	ArtifactID     string    `json:"artifact_id,omitempty"`
	RevisionID     string    `json:"revision_id,omitempty"`
	OriginEntryID  string    `json:"origin_entry_id,omitempty"`
	LiveValuesJSON string    `json:"live_values_json"`
	Order          int       `json:"order"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// LiveValues decodes LiveValuesJSON into a parameter map.
func (t LabTab) LiveValues() (map[string]any, error) {
	return decodeJSONMap(t.LiveValuesJSON)
}

// Snapshot captures an immutable record of lab parameter values and computed
// readouts at the moment a user asks a contextual follow-up question.
type Snapshot struct {
	ID             string    `json:"id"`
	WorkspaceID    string    `json:"workspace_id"`
	LabID          string    `json:"lab_id,omitempty"`
	LabTitle       string    `json:"lab_title,omitempty"`
	ValuesJSON     string    `json:"values_json"`
	Summary        string    `json:"summary"`
	SectionHeading string    `json:"section_heading,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
}

// Values decodes ValuesJSON into a fresh parameter/readout map.
func (s Snapshot) Values() (map[string]any, error) {
	return decodeJSONMap(s.ValuesJSON)
}

// FollowUpCard represents a floating follow-up Q&A card backed by a forked child session.
type FollowUpCard struct {
	ID             string    `json:"id"`
	WorkspaceID    string    `json:"workspace_id"`
	SessionID      string    `json:"session_id,omitempty"`
	Title          string    `json:"title"`
	SourceKind     string    `json:"source_kind"`
	QuoteText      string    `json:"quote_text,omitempty"`
	SectionHeading string    `json:"section_heading,omitempty"`
	SnapshotID     string    `json:"snapshot_id,omitempty"`
	State          string    `json:"state"`
	Pinned         bool      `json:"pinned"`
	Order          int       `json:"order"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ValidLayoutMode reports whether m is one of "split", "reading", or "lab".
func ValidLayoutMode(m string) bool {
	switch m {
	case LayoutSplit, LayoutReading, LayoutLab:
		return true
	default:
		return false
	}
}

// ValidSourceKind reports whether k is a supported follow-up card trigger kind.
func ValidSourceKind(k string) bool {
	switch k {
	case SourceParams, SourceSelection, SourceFormula, SourceGeneral:
		return true
	default:
		return false
	}
}

// ValidCardState reports whether s is one of "open", "collapsed", or "archived".
func ValidCardState(s string) bool {
	switch s {
	case CardOpen, CardCollapsed, CardArchived:
		return true
	default:
		return false
	}
}

func normalizeJSONMap(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", ErrInvalid
	}
	canonical, err := json.Marshal(obj)
	if err != nil {
		return "", ErrInvalid
	}
	return string(canonical), nil
}

func decodeJSONMap(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}, nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil {
		return nil, err
	}
	if obj == nil {
		obj = map[string]any{}
	}
	return obj, nil
}
