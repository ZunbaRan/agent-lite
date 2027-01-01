// Package loop implements Agent Lite's pan-business continuous inspection and
// governance engine ("Loops"). It runs locally on the user's computer across
// all accessible projects (local, LAN shared replicas, and joined cloud
// replicas), combining deterministic metrics, schema-bound fact extraction,
// hash-verified evidence citations, and purely internal staged deliverables.
package loop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"time"

	"agentlite/internal/modules"
)

var (
	ErrInvalid  = errors.New("loop: invalid input")
	ErrNotFound = errors.New("loop: not found")
	ErrConflict = errors.New("loop: base file changed since draft was created")
)

// Loop statuses and health states.
const (
	StatusActive = "active"
	StatusPaused = "paused"

	HealthHealthy   = "healthy"
	HealthAttention = "attention"
	HealthAtRisk    = "at_risk"
)

// Insight statuses, categories, and priorities.
const (
	InsightActive    = "active"
	InsightResolved  = "resolved"
	InsightDismissed = "dismissed"
	InsightSnoozed   = "snoozed"
	InsightQueued    = "queued"

	CategoryBigIdea  = "big_idea"
	CategoryPapercut = "papercut"

	PriorityCritical = "critical"
	PriorityHigh     = "high"
	PriorityMedium   = "medium"
	PriorityLow      = "low"
)

// Fact presence states (3-state absence proof).
const (
	FactPresent = "present"
	FactAbsent  = "absent"
	FactUnknown = "unknown"

	VerifyAuto      = "auto"
	VerifyConfirmed = "confirmed"
	VerifyRejected  = "rejected"
	VerifyCorrected = "corrected"
)

// Internal deliverable kinds (100% inside Agent Lite, zero external SaaS writes).
const (
	DeliverProposalDiff  = "proposal_diff"
	DeliverStudioPatch   = "studio_patch"
	DeliverOfficePatch   = "office_patch"
	DeliverCopyPack      = "copy_pack"
	DeliverThreadHandoff = "thread_handoff"

	ChangeSetDrafting         = "drafting"
	ChangeSetInReview         = "in_review"
	ChangeSetApplied          = "applied"
	ChangeSetPartiallyApplied = "partially_applied"
	ChangeSetProposed         = "proposed"
	ChangeSetRejected         = "proposal_rejected"
	ChangeSetWithdrawn        = "proposal_withdrawn"
	ChangeSetHandedOff        = "handed_off"
	ChangeSetStale            = "stale"

	SemanticModeOff = "off"
	SemanticModeOn  = "on"

	CandidateSurfaceArtifact     = "artifact"
	CandidateSurfaceStudioDocs   = "studio_docs"
	CandidateSurfaceStudioSheets = "studio_sheets"

	CandidateStatePending   = "pending"
	CandidateStatePromoting = "promoting"
	CandidateStatePromoted  = "promoted"
	CandidateStateRejected  = "rejected"
	CandidateStateStale     = "stale"
)

// Taste signal classification reasons.
const (
	SignalNotImportant = "not_important"
	SignalWrongStyle   = "wrong_style"
	SignalFactWrong    = "fact_wrong"
	SignalAlreadyKnown = "already_known"
	SignalNotNow       = "not_now"
)

// Run caps establishing onboarding X-ray richness vs daily anti-nag discipline.
const (
	MaxBaselineInsights    = 8
	MaxIncrementalInsights = 3
	UpfrontSolutionRanks   = 2
	TasteDistillThreshold  = 3
)

// ProjectRef summarizes one accessible project visible on this computer.
type ProjectRef struct {
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Kind          string   `json:"kind,omitempty"`
	Scope         string   `json:"scope,omitempty"` // "personal" | "shared" | "isolated" | "lan" | "cloud"
	Dir           string   `json:"dir"`
	ExternalDirs  []string `json:"external_dirs,omitempty"`
	Isolated      bool     `json:"isolated,omitempty"` // Vault project: excluded from "all projects" unless explicitly selected
	ReadOnly      bool     `json:"read_only,omitempty"`
	ProposeOnSave bool     `json:"propose_on_save,omitempty"`
}

// Loop represents one standing business inspection objective running on this Mac/PC.
type Loop struct {
	ID              string     `json:"id"`
	PackID          string     `json:"pack_id,omitempty"`
	TemplateID      string     `json:"template_id,omitempty"`
	PackVersion     string     `json:"pack_version,omitempty"`
	Title           string     `json:"title"`
	Icon            string     `json:"icon,omitempty"`
	Domain          string     `json:"domain,omitempty"` // "kb" | "sales" | "legal" | "ops" | "code" | "custom"
	Objective       string     `json:"objective"`
	ProjectIDs      []string   `json:"project_ids,omitempty"` // empty => all non-vault accessible projects
	SchedulePreset  string     `json:"schedule_preset"`       // "workday_morning" | "daily_morning" | "every_4h" | "manual"
	IntervalSec     int        `json:"interval_sec,omitempty"`
	Health          string     `json:"health"`
	HealthReason    string     `json:"health_reason"`
	RubricMD        string     `json:"rubric_md,omitempty"`
	MustReport      []string   `json:"must_report,omitempty"`
	SemanticMode    string     `json:"semantic_mode,omitempty"` // "off" | "on"
	Status          string     `json:"status"`
	Starred         bool       `json:"starred,omitempty"`
	FilteredCount   int        `json:"filtered_count,omitempty"`
	QueuedCount     int        `json:"queued_count,omitempty"`
	RunCount        int        `json:"run_count"`
	LastRunAt       *time.Time `json:"last_run_at,omitempty"`
	LastEvaluatedAt *time.Time `json:"last_evaluated_at,omitempty"`
	NextRunAt       *time.Time `json:"next_run_at,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// CoversProject reports whether Loop monitors pid (empty ProjectIDs means all non-vault accessible projects).
func (l Loop) CoversProject(pid string) bool {
	if len(l.ProjectIDs) == 0 {
		return true
	}
	for _, id := range l.ProjectIDs {
		if id == pid {
			return true
		}
	}
	return false
}

// CoversProjectRef enforces Vault (isolated) privacy: an isolated project is NEVER
// scanned by wildcard ("all projects") Loops and requires explicit selection in ProjectIDs.
func (l Loop) CoversProjectRef(p ProjectRef) bool {
	if len(l.ProjectIDs) == 0 {
		return !p.Isolated
	}
	for _, id := range l.ProjectIDs {
		if id == p.ID {
			return true
		}
	}
	return false
}

// MetricSpec is a frozen, versioned, deterministic metric definition attached to a Loop.
type MetricSpec struct {
	ID        string                    `json:"id"`
	LoopID    string                    `json:"loop_id"`
	Version   int                       `json:"version"`
	Def       modules.LoopMetricDefSpec `json:"def"`
	FrozenAt  time.Time                 `json:"frozen_at"`
	LatestRes *MetricResult             `json:"latest,omitempty"`
}

// MetricResult records one deterministic evaluation of a MetricSpec.
type MetricResult struct {
	ID             string    `json:"id"`
	SpecID         string    `json:"spec_id"`
	LoopID         string    `json:"loop_id"`
	RunID          string    `json:"run_id"`
	SpecVersion    int       `json:"spec_version"`
	Value          float64   `json:"value"`
	FormattedValue string    `json:"formatted_value"`
	Delta          float64   `json:"delta"`
	HasDelta       bool      `json:"has_delta"`
	FormattedDelta string    `json:"formatted_delta,omitempty"`
	State          string    `json:"state"` // "ok" | "insufficient_data" | "source_stale"
	AutoCount      int       `json:"auto_count,omitempty"`
	ConfirmedCount int       `json:"confirmed_count,omitempty"`
	UnknownCount   int       `json:"unknown_count,omitempty"`
	ReadableTotal  int       `json:"readable_total,omitempty"`
	SampleHits     []string  `json:"sample_hits,omitempty"`
	SnapshotHash   string    `json:"snapshot_hash"`
	AsOf           time.Time `json:"as_of"`
}

// ProvenanceLabel formats transparent Fact Register provenance when applicable.
func (r MetricResult) ProvenanceLabel() string {
	if r.AutoCount == 0 && r.ConfirmedCount == 0 && r.UnknownCount == 0 {
		return ""
	}
	out := ""
	if r.AutoCount > 0 || r.ConfirmedCount > 0 {
		out = itoa(r.AutoCount) + " 自动识别 · " + itoa(r.ConfirmedCount) + " 人工确认"
	}
	if r.ReadableTotal > 0 {
		if out != "" {
			out += " · "
		}
		readable := r.ReadableTotal - r.UnknownCount
		if readable < 0 {
			readable = 0
		}
		out += itoa(readable) + "/" + itoa(r.ReadableTotal) + " 份可读"
	}
	return out
}

// Evidence is an immutable, hash-verified excerpt anchored to a specific project source.
type Evidence struct {
	ID           string    `json:"id"`
	LoopID       string    `json:"loop_id"`
	ProjectID    string    `json:"project_id"`
	ProjectTitle string    `json:"project_title,omitempty"`
	Path         string    `json:"path"`
	LocatorKind  string    `json:"locator_kind"`  // "lines" | "table_row" | "section" | "studio_artifact"
	LocatorLabel string    `json:"locator_label"` // e.g. "pricing.md:L14-L18" or "sales.csv#row-4"
	LineStart    int       `json:"line_start,omitempty"`
	LineEnd      int       `json:"line_end,omitempty"`
	RowKey       string    `json:"row_key,omitempty"`
	ContentHash  string    `json:"content_hash"` // SHA-256 of full source file at observation time
	SpanHash     string    `json:"span_hash"`    // SHA-256 of Excerpt
	Excerpt      string    `json:"excerpt"`
	State        string    `json:"state"` // "current" | "changed" | "deleted"
	ObservedAt   time.Time `json:"observed_at"`
}

// Fact is an objective structured observation extracted from an unstructured document.
type Fact struct {
	ID               string            `json:"id"`
	ProjectID        string            `json:"project_id"`
	DocPath          string            `json:"doc_path"`
	ContentHash      string            `json:"content_hash"`
	ExtractorID      string            `json:"extractor_id"`
	ExtractorVersion int               `json:"extractor_version"`
	FactType         string            `json:"fact_type"`
	Presence         string            `json:"presence"` // "present" | "absent" | "unknown"
	Fields           map[string]string `json:"fields,omitempty"`
	EvidenceExcerpt  string            `json:"evidence_excerpt,omitempty"`
	SpanHash         string            `json:"span_hash,omitempty"`
	Verification     string            `json:"verification"` // "auto" | "confirmed" | "rejected" | "corrected"
	UpdatedAt        time.Time         `json:"updated_at"`
}

// CitationRef links a numbered inline citation badge ("Citation 1") in an Insight to Evidence.
type CitationRef struct {
	Index      int    `json:"index"`
	EvidenceID string `json:"evidence_id"`
	Claim      string `json:"claim"`
}

// Insight is a strictly verified business or engineering problem statement.
type Insight struct {
	ID         string        `json:"id"`
	LoopID     string        `json:"loop_id"`
	DedupeKey  string        `json:"dedupe_key"`
	RuleID     string        `json:"rule_id,omitempty"`
	Category   string        `json:"category"` // "big_idea" | "papercut"
	Priority   string        `json:"priority"` // "critical" | "high" | "medium" | "low"
	Title      string        `json:"title"`
	Body       string        `json:"body"`
	TimelineMD string        `json:"timeline_md"`
	ProjectIDs []string      `json:"project_ids,omitempty"`
	Citations  []CitationRef `json:"citations,omitempty"`
	Evidence   []Evidence    `json:"evidence,omitempty"`
	Solutions  []Solution    `json:"solutions,omitempty"`
	Status     string        `json:"status"` // "active" | "resolved" | "dismissed" | "snoozed"
	Liked      bool          `json:"liked,omitempty"`
	Rank       int           `json:"rank"`
	Rev        int           `json:"rev"`
	CreatedAt  time.Time     `json:"created_at"`
	UpdatedAt  time.Time     `json:"updated_at"`
}

// Solution is one actionable Option (A or B) addressing an Insight.
type Solution struct {
	ID              string       `json:"id"`
	InsightID       string       `json:"insight_id"`
	Label           string       `json:"label"` // "A" | "B"
	Title           string       `json:"title"`
	Recommended     bool         `json:"recommended"`
	Summary         string       `json:"summary"`
	SpecMD          string       `json:"spec_md"`
	ValueHypothesis string       `json:"value_hypothesis,omitempty"`
	Scope           string       `json:"scope"`            // "Small" | "Medium" | "Large" (computed by Go)
	Risk            string       `json:"risk"`             // "Low" | "Medium" (computed by Go)
	DeliverableKind string       `json:"deliverable_kind"` // "proposal_diff" | "studio_patch" | "copy_pack" | "thread_handoff"
	TargetProjectID string       `json:"target_project_id,omitempty"`
	TargetPath      string       `json:"target_path,omitempty"`
	BaseHash        string       `json:"base_hash,omitempty"`
	BaseContent     string       `json:"base_content,omitempty"`
	DraftContent    string       `json:"draft_content,omitempty"`
	EditOpsJSON     string       `json:"edit_ops_json,omitempty"`
	CopyPackMD      string       `json:"copy_pack_md,omitempty"`
	Rev             int          `json:"rev"`
	Origin          string       `json:"origin,omitempty"` // "agent" | "human"
	LatestChangeSet *ChangeSet   `json:"latest_changeset,omitempty"`
	CreatedAt       time.Time    `json:"created_at"`
	UpdatedAt       time.Time    `json:"updated_at"`
}

// ChangeSet ("Business PR") represents staged internal deliverables drafted when
// the user clicks Start on a chosen Solution Option.
type ChangeSet struct {
	ID         string       `json:"id"`
	LoopID     string       `json:"loop_id"`
	InsightID  string       `json:"insight_id"`
	SolutionID string       `json:"solution_id"`
	Rev        int          `json:"rev"`
	Status     string       `json:"status"` // "drafting" | "in_review" | "applied" | "proposed" | "handed_off" | "stale"
	WorkItemID string       `json:"work_item_id,omitempty"`
	ThreadID   string       `json:"thread_id,omitempty"`
	Items      []ChangeItem `json:"items,omitempty"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
}

// ChangeItem is one concrete staged deliverable inside a ChangeSet.
type ChangeItem struct {
	ID                  string     `json:"id"`
	ChangeSetID         string     `json:"changeset_id"`
	Rev                 int        `json:"rev"`
	Kind                string     `json:"kind"` // "proposal_diff" | "studio_patch" | "office_patch" | "copy_pack" | "thread_handoff"
	Title               string     `json:"title"`
	ProjectID           string     `json:"project_id,omitempty"`
	ProjectTitle        string     `json:"project_title,omitempty"`
	TargetPath          string     `json:"target_path,omitempty"`
	BaseHash            string     `json:"base_hash,omitempty"`
	BaseContent         string     `json:"base_content,omitempty"`
	ProposedContent     string     `json:"proposed_content,omitempty"`
	EditOpsJSON         string     `json:"edit_ops_json,omitempty"`
	DiffPreview         string     `json:"diff_preview,omitempty"`
	CandidateArtifactID string     `json:"candidate_artifact_id,omitempty"`
	CandidateRevID      string     `json:"candidate_rev_id,omitempty"`
	CopyPackMD          string     `json:"copy_pack_md,omitempty"`
	ProposalID          string     `json:"proposal_id,omitempty"`
	State               string     `json:"state"` // "staged" | "applied" | "proposed" | "rejected" | "withdrawn" | "saved_private" | "copied" | "conflict"
	DecidedBy           string     `json:"decided_by,omitempty"`
	DecidedAt           *time.Time `json:"decided_at,omitempty"`
}

// StructuredEdit describes a typed replacement or append inside an Office (.docx/.xlsx)
// or Artifacts Studio (Docs tab / Sheets cell) document without corrupting binary containers.
type StructuredEdit struct {
	Op             string `json:"op"`                        // "replace" | "append_paragraph" | "write_cell"
	Locator        string `json:"locator,omitempty"`         // e.g. "Sheet1!C4", "docx_para:5", "tab:main"
	Sheet          string `json:"sheet,omitempty"`           // for .xlsx / Studio Sheets
	Cell           string `json:"cell,omitempty"`            // A1 notation for .xlsx / Studio Sheets
	TabID          string `json:"tab_id,omitempty"`          // for Studio Docs
	ExpectOriginal string `json:"expect_original,omitempty"` // verbatim expected text/value before applying
	Replacement    string `json:"replacement"`               // replacement text or cell value
	Rationale      string `json:"rationale,omitempty"`
}

// LoopCandidate links a staged ChangeItem to a live ArtifactViewer (.docx/.xlsx/.md)
// or Artifacts Studio (Docs/Sheets) surface so users can preview and promote in-editor.
type LoopCandidate struct {
	ID           string     `json:"id"`
	LoopID       string     `json:"loop_id"`
	LoopTitle    string     `json:"loop_title,omitempty"`
	InsightID    string     `json:"insight_id"`
	InsightTitle string     `json:"insight_title,omitempty"`
	ChangeSetID  string     `json:"changeset_id"`
	ItemID       string     `json:"item_id"`
	Surface      string     `json:"surface"`    // "artifact" | "studio_docs" | "studio_sheets"
	TargetKey    string     `json:"target_key"` // canonical file path or Studio root dir
	ProjectID    string     `json:"project_id,omitempty"`
	TargetPath   string     `json:"target_path,omitempty"`
	ArtifactID   string     `json:"artifact_id,omitempty"`
	RevisionID   string     `json:"revision_id,omitempty"`
	SuggestionID string     `json:"suggestion_id,omitempty"`
	BaseHash     string     `json:"base_hash"`
	BaseRevision int        `json:"base_revision,omitempty"`
	ResultHash   string     `json:"result_hash,omitempty"`
	Summary      string     `json:"summary,omitempty"`
	DiffPreview  string     `json:"diff_preview,omitempty"`
	EditsJSON    string     `json:"edits_json,omitempty"`
	State        string     `json:"state"` // "pending" | "promoting" | "promoted" | "rejected" | "stale"
	DecidedBy    string     `json:"decided_by,omitempty"`
	DecidedAt    *time.Time `json:"decided_at,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
}

// ProposalDecision carries a Team/LAN project proposal approval, rejection, or withdrawal outcome.
type ProposalDecision struct {
	ProposalID string
	Status     string // "applied" | "rejected" | "withdrawn" | "pending"
	DecidedBy  string
	DecidedAt  time.Time
}

// DeriveChangeSetStatus deterministically computes a ChangeSet's aggregate status from its items.
func DeriveChangeSetStatus(items []ChangeItem) string {
	var fileItems []ChangeItem
	for _, it := range items {
		if it.Kind == DeliverCopyPack || it.Kind == DeliverThreadHandoff {
			continue
		}
		if it.TargetPath == "" && it.EditOpsJSON == "" && it.ProposedContent == "" {
			continue
		}
		fileItems = append(fileItems, it)
	}
	if len(fileItems) == 0 {
		for _, it := range items {
			if it.State == "applied" {
				return ChangeSetApplied
			}
		}
		return ChangeSetInReview
	}
	hasProposed, hasConflict, hasStaged := false, false, false
	appliedCnt, rejectedCnt, withdrawnCnt := 0, 0, 0
	for _, it := range fileItems {
		switch it.State {
		case "proposed", "submitting":
			hasProposed = true
		case "conflict":
			hasConflict = true
		case "applied":
			appliedCnt++
		case "rejected":
			rejectedCnt++
		case "withdrawn":
			withdrawnCnt++
		default:
			hasStaged = true
		}
	}
	switch {
	case hasProposed:
		return ChangeSetProposed
	case hasConflict:
		return ChangeSetStale
	case hasStaged:
		return ChangeSetInReview
	case appliedCnt == len(fileItems):
		return ChangeSetApplied
	case appliedCnt > 0 && (rejectedCnt > 0 || withdrawnCnt > 0):
		return ChangeSetPartiallyApplied
	case rejectedCnt > 0:
		return ChangeSetRejected
	case withdrawnCnt == len(fileItems):
		return ChangeSetWithdrawn
	default:
		return ChangeSetInReview
	}
}

// RunRecord tracks one scheduled or manual Loop inspection run.
type RunRecord struct {
	ID           string    `json:"id"`
	LoopID       string    `json:"loop_id"`
	Kind         string    `json:"kind"`   // "baseline" | "incremental" | "manual"
	Status       string    `json:"status"` // "gate_closed" | "completed" | "error"
	GateReason   string    `json:"gate_reason,omitempty"`
	TokensUsed   int       `json:"tokens_used"`
	NewInsights  int       `json:"new_insights"`
	Summary      string    `json:"summary,omitempty"`
	StartedAt    time.Time `json:"started_at"`
	FinishedAt   time.Time `json:"finished_at"`
}

// TasteSignal records a user's archive/dismiss/edit feedback for rubric evolution.
type TasteSignal struct {
	ID        string    `json:"id"`
	LoopID    string    `json:"loop_id"`
	TargetID  string    `json:"target_id"`
	Reason    string    `json:"reason"`
	Pattern   string    `json:"pattern"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// RubricSuggestion proposes a transparent Markdown rule addition to a Loop's RUBRIC.md
// after TasteDistillThreshold consistent user preference signals accumulate.
type RubricSuggestion struct {
	ID           string    `json:"id"`
	LoopID       string    `json:"loop_id"`
	Pattern      string    `json:"pattern"`
	ProposedRule string    `json:"proposed_rule"`
	SignalCount  int       `json:"signal_count"`
	Status       string    `json:"status"` // "pending" | "accepted" | "dismissed"
	CreatedAt    time.Time `json:"created_at"`
}

// LoopOverview bundles a Loop with its latest metrics and counts for dashboard rendering.
type LoopOverview struct {
	Loop              Loop              `json:"loop"`
	Metrics           []MetricSpec      `json:"metrics"`
	SuggestionsCount  int               `json:"suggestions_count"`
	InReviewCount     int               `json:"in_review_count"`
	ResolvedCount     int               `json:"resolved_count"`
	DismissedCount    int               `json:"dismissed_count,omitempty"`
	SnoozedCount      int               `json:"snoozed_count,omitempty"`
	QueuedCount       int               `json:"queued_count,omitempty"`
	TopInsights       []Insight         `json:"top_insights,omitempty"`
	PendingRubricCard *RubricSuggestion `json:"pending_rubric_card,omitempty"`
}

// LLMFunc allows the host to wire tiered Flash / Default LLM completion without
// coupling internal/loop to shell or modelbroker internals.
type LLMFunc func(ctx context.Context, tier, system, prompt string, maxTokens int) (text string, tokens int, err error)

// HashBytes returns the lowercase hex SHA-256 of b.
func HashBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// HashString returns the lowercase hex SHA-256 of s.
func HashString(s string) string {
	return HashBytes([]byte(s))
}

func shortHash(s string, n int) string {
	if n <= 0 || len(s) == 0 {
		return "none"
	}
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// RuleDisplayName maps internal rule IDs to business-friendly Chinese labels.
func RuleDisplayName(ruleID string) string {
	switch ruleID {
	case "cross-doc-number-conflict":
		return "跨文档数值口径冲突"
	case "sales-stalled-deal":
		return "重点商机超期停滞"
	case "sales-commitment-overdue":
		return "纪要客户承诺未闭环"
	case "legal-missing-liability-cap":
		return "合同违约赔偿责任上限缺失"
	case "contract-renewal-cutoff":
		return "合同自动续期/截止窗口预警"
	case "ops-overdue-receivable":
		return "应收账款超期未结清"
	case "code-debt-marker":
		return "工程风险标记遗留"
	case "ai-semantic-finding":
		return "AI 语义审查发现"
	default:
		return ruleID
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
