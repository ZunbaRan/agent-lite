// Package artifact stores immutable revisions and their collaboration metadata.
// A Service can be shared by concurrent callers. No UI or agent is required.
package artifact

import (
	"errors"
	"time"
)

var (
	ErrRevisionConflict = errors.New("artifact: revision or working file changed")
	ErrCandidateStale   = errors.New("artifact: candidate base revision is stale")
	ErrTooLarge         = errors.New("artifact: size limit exceeded")
	ErrInvalid          = errors.New("artifact: invalid input")
	ErrNotFound         = errors.New("artifact: not found")
	ErrCorrupt          = errors.New("artifact: blob digest mismatch")
)

const (
	CandidatePending  = "pending"
	CandidatePromoted = "promoted"
	CandidateRejected = "rejected"
	CandidateStale    = "stale"
)

type CandidateRecord struct {
	RevisionID     string
	ArtifactID     string
	BaseRevisionID string
	Status         string
	Revision       Revision
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

const (
	Working          = "working"
	Settled          = "settled"
	Attached         = "attached"
	Outdated         = "outdated"
	Orphaned         = "orphaned"
	ThreadOpen       = "open"
	ThreadResolved   = "resolved"
	ReviewDraft      = "draft"
	ReviewSubmitted  = "submitted"
	ReviewDelivered  = "delivered"
	ReviewFailed     = "failed"
	DeliveryImage    = "image"
	DeliveryFile     = "file"
	DeliveryArtifact = "artifact"
)

type Artifact struct {
	ID, Kind, Title, MIME, Language     string
	SessionID, ProjectID, SourceEntryID string
	HeadRevisionID, WorkingPath, State  string
	CreatedAt, UpdatedAt                time.Time
}

type Revision struct {
	ID, ArtifactID, ParentID string
	Number                   int
	BlobHash                 string
	Size                     int64
	Author, Note, State      string
	CreatedAt                time.Time
}

type ArtifactRef struct {
	ArtifactID string `json:"artifact_id"`
	RevisionID string `json:"revision_id,omitempty"`
}

func (a Artifact) Ref() ArtifactRef { return ArtifactRef{a.ID, a.HeadRevisionID} }

const (
	MaxWidgetStateBytes = 16 << 10 // 16 KiB combined JSON state cap
)

type WidgetMeta struct {
	Version int    `json:"version,omitempty"`
	Alias   string `json:"alias,omitempty"`
	Display string `json:"display,omitempty"` // "inline" | "preview"
}

type DeliveryRecord struct {
	Role                                        string // empty means assistant, "user" is set only by the host
	ID, SessionID, EntryID, ToolCallID, Kind    string
	AssetID, ArtifactID, RevisionID, Name, MIME string
	Width, Height                               int
	Size                                        int64
	Caption                                     string
	Widget                                      *WidgetMeta `json:"widget,omitempty"`
	Hidden                                      bool
	CreatedAt                                   time.Time
}

type FileWriteRecord struct {
	SessionID, TurnID, ToolCallID, Path, BeforeHash, AfterHash, Op string
	CreatedAt                                                      time.Time
}

// Text anchors use zero-based, half-open UTF-8 byte offsets "start"/"end"
// or one-based inclusive "startLine"/"endLine". Data also allows other kinds
// of JSON coordinates, e.g. cells, shapes and page rectangles.
type Anchor struct {
	Type                         string
	Data                         map[string]any
	Quote, Prefix, Suffix, State string
}

type Place struct {
	Page  int
	Sheet string
	Slide int
	Hash  string
}

type Thread struct {
	ID, ArtifactID, RevisionID, Path string
	Anchor                           Anchor
	Place                            Place
	Status, ResolvedBy               string
	ResolvedAt, CreatedAt            time.Time
}

type Comment struct {
	ID, ThreadID, ArtifactID, RevisionID, Author, Body string
	Seq                                                int64
	ReviewID, ReplyTo                                  string
	Images                                             []string
	CreatedAt, EditedAt                                time.Time
	// The thread's current anchor is joined at read time. RevisionID above
	// always identifies the original comment snapshot.
	Thread Thread
}

type Review struct {
	ID, SessionID, ArtifactID, RevisionID, IdempotencyKey, Summary string
	CommentIDs                                                     []string
	Status                                                         string
	CreatedAt                                                      time.Time
}

type UnseenCursor struct {
	SessionID, ConsumerID, ArtifactID string
	LastAcknowledgedSeq               int64
}

type NormalizedPoint struct{ X, Y float64 }
type ImageAnnotation struct {
	ID             string
	Number         int
	Kind           string
	Points         []NormalizedPoint
	Comment, Color string
}
