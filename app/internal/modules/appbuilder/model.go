// Package appbuilder implements Agent Lite's pure-Go (CGO_ENABLED=0, zero-Node,
// UI-framework-agnostic) Artifacts Builder runtime: in-process TSX/JSX esbuild
// compilation, 100% offline React 18 / Three.js r170 / Recharts / D3 / Mermaid /
// Twind / Lucide importmap serving, data-space-isolated reactive SQLite
// (optimistic runTransaction, writeBatch, FieldValue operators, SSE onSnapshot),
// controlled sub-Artifact embed.render(), Developer Viewer Shell (Preview,
// Source & Revision Diff, Graphical DB Browser, Data Lineage Trace, LAN Comments),
// and 1-click promotion to .almod v3 Dynamic Modules.
package appbuilder

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/modules"
	"agentlite/internal/pbhost"
	"agentlite/pkg/appkit"
)

const (
	BundleSchemaVersion = 1
	BundleMIME          = "application/vnd.agentlite.app+json"
	ArtifactKindApp     = "app"
	DefaultEntryFile    = "App.tsx"
	MaxBundleBytes      = 4 << 20 // 4 MiB source bundle limit
	MaxTraceEvents      = 250
)

var nonIdentRe = regexp.MustCompile(`[^a-z0-9_-]+`)

// ProvenanceSource documents an upstream file, table range, or artifact revision
// that feeds calculations or records in a Builder micro-application.
type ProvenanceSource struct {
	Label      string `json:"label"`
	Path       string `json:"path,omitempty"`
	ArtifactID string `json:"artifact_id,omitempty"`
	RevisionID string `json:"revision_id,omitempty"`
	Range      string `json:"range,omitempty"`
	Note       string `json:"note,omitempty"`
}

// RestrictedPermissions defines the capability ceiling of a Builder micro-app
// inside the restricted-app sandbox tier (between static preview and full .almod).
type RestrictedPermissions struct {
	AllowLLM       bool `json:"allow_llm,omitempty"`
	AllowBlobs     bool `json:"allow_blobs,omitempty"`
	AllowSchedules bool `json:"allow_schedules,omitempty"`
	MaxDBMB        int  `json:"max_db_mb,omitempty"`
}

// SourceBundle is the immutable source payload stored per Artifact Revision.
// Business records live separately under DataSpaceID in pbhost SQLite so UI
// updates and source version rollbacks never clobber user-entered data.
type SourceBundle struct {
	SchemaVersion int                    `json:"schema_version"`
	AppID         string                 `json:"app_id"`
	DataSpaceID   string                 `json:"data_space_id"`
	Title         string                 `json:"title"`
	Description   string                 `json:"description,omitempty"`
	Entry         string                 `json:"entry"`
	Files         map[string]string      `json:"files"`
	Collections   []pbhost.CollectionSpec `json:"collections,omitempty"`
	Provenance    []ProvenanceSource     `json:"provenance,omitempty"`
	Permissions   RestrictedPermissions  `json:"permissions,omitempty"`
	Controls      []modules.ControlSpec  `json:"controls,omitempty"`
}

// NormalizeSlug produces a safe lowercase hyphenated identifier.
func NormalizeSlug(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonIdentRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if s == "" {
		return fallback
	}
	if len(s) > 40 {
		s = strings.Trim(s[:40], "-_")
	}
	if s == "" {
		return fallback
	}
	return s
}

// DefaultDataSpaceID derives a stable data_space_id decoupled from source revisions.
func DefaultDataSpaceID(scopePrefix, appOrArtifactID string) string {
	scope := appkit.SanitizeNamespaceIdent(scopePrefix)
	if scope == "" || scope == "app" {
		scope = "local"
	}
	sum := sha256.Sum256([]byte(scope + ":" + strings.TrimSpace(appOrArtifactID)))
	short := hex.EncodeToString(sum[:6])
	base := appkit.SanitizeNamespaceIdent(appOrArtifactID)
	if len(base) > 20 {
		base = base[:20]
	}
	return fmt.Sprintf("ds_%s_%s_%s", scope, base, short)
}

// CleanRelFile normalizes a bundle-relative file path and rejects traversal escapes.
func CleanRelFile(rel string) (string, error) {
	s := strings.TrimSpace(strings.ReplaceAll(rel, "\\", "/"))
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	if s == "" {
		return "", errors.New("appbuilder: empty file path")
	}
	clean := path.Clean(s)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.Contains(clean, "\x00") {
		return "", fmt.Errorf("appbuilder: invalid relative path %q", rel)
	}
	return clean, nil
}

// ParseSourceBundle decodes either a JSON SourceBundle or raw single-file TSX/JSX source.
func ParseSourceBundle(raw []byte, fallbackTitle, fallbackAppID, fallbackDataSpaceID string) (SourceBundle, error) {
	if len(raw) == 0 {
		return SourceBundle{}, errors.New("appbuilder: empty source bundle")
	}
	if len(raw) > MaxBundleBytes {
		return SourceBundle{}, fmt.Errorf("appbuilder: source bundle exceeds %d MiB", MaxBundleBytes>>20)
	}
	trimmed := strings.TrimSpace(string(raw))
	var b SourceBundle
	if strings.HasPrefix(trimmed, "{") {
		var probe map[string]any
		if json.Unmarshal([]byte(trimmed), &probe) == nil {
			if _, hasFiles := probe["files"]; hasFiles {
				if err := json.Unmarshal([]byte(trimmed), &b); err != nil {
					return SourceBundle{}, fmt.Errorf("appbuilder: decode bundle json: %w", err)
				}
				return b.Normalized(fallbackTitle, fallbackAppID, fallbackDataSpaceID)
			}
		}
	}
	// Treat raw payload as single-file App.tsx source.
	b = SourceBundle{
		SchemaVersion: BundleSchemaVersion,
		AppID:         fallbackAppID,
		DataSpaceID:   fallbackDataSpaceID,
		Title:         fallbackTitle,
		Entry:         DefaultEntryFile,
		Files: map[string]string{
			DefaultEntryFile: string(raw),
		},
	}
	return b.Normalized(fallbackTitle, fallbackAppID, fallbackDataSpaceID)
}

// Normalized validates and canonicalizes a SourceBundle.
func (b SourceBundle) Normalized(fallbackTitle, fallbackAppID, fallbackDataSpaceID string) (SourceBundle, error) {
	out := b
	out.SchemaVersion = BundleSchemaVersion
	out.Title = strings.TrimSpace(out.Title)
	if out.Title == "" {
		out.Title = strings.TrimSpace(fallbackTitle)
	}
	if out.Title == "" {
		out.Title = "Untitled Micro-App"
	}
	out.AppID = NormalizeSlug(out.AppID, NormalizeSlug(fallbackAppID, NormalizeSlug(out.Title, "micro-app")))
	if strings.TrimSpace(out.DataSpaceID) == "" {
		if strings.TrimSpace(fallbackDataSpaceID) != "" {
			out.DataSpaceID = strings.TrimSpace(fallbackDataSpaceID)
		} else {
			out.DataSpaceID = DefaultDataSpaceID("local", out.AppID)
		}
	}
	if len(out.Files) == 0 {
		return SourceBundle{}, errors.New("appbuilder: files map must not be empty")
	}
	cleanFiles := make(map[string]string, len(out.Files))
	for k, v := range out.Files {
		ck, err := CleanRelFile(k)
		if err != nil {
			return SourceBundle{}, err
		}
		cleanFiles[ck] = v
	}
	out.Files = cleanFiles

	entry := strings.TrimSpace(out.Entry)
	if entry == "" {
		for _, cand := range []string{"App.tsx", "src/App.tsx", "index.tsx", "App.jsx", "index.jsx"} {
			if _, ok := out.Files[cand]; ok {
				entry = cand
				break
			}
		}
		if entry == "" {
			keys := make([]string, 0, len(out.Files))
			for k := range out.Files {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			entry = keys[0]
		}
	} else {
		ce, err := CleanRelFile(entry)
		if err != nil {
			return SourceBundle{}, err
		}
		entry = ce
	}
	if _, ok := out.Files[entry]; !ok {
		return SourceBundle{}, fmt.Errorf("appbuilder: entry file %q not found in bundle files", entry)
	}
	out.Entry = entry
	if out.Permissions.MaxDBMB <= 0 {
		out.Permissions.MaxDBMB = 20
	}
	return out, nil
}

// MarshalCanonical serializes the bundle deterministically for content-addressed storage and diffing.
func (b SourceBundle) MarshalCanonical() ([]byte, error) {
	return json.MarshalIndent(b, "", "  ")
}

// RenderDiffText formats a human- and diff-friendly multi-file text view of a SourceBundle
// so existing line-based unified diff engines show exact file-by-file TSX/CSS changes.
func (b SourceBundle) RenderDiffText() string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "// App: %s (%s) | DataSpace: %s | Entry: %s\n", b.Title, b.AppID, b.DataSpaceID, b.Entry)
	keys := make([]string, 0, len(b.Files))
	for k := range b.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&sb, "\n// ====== FILE: %s ======\n", k)
		sb.WriteString(b.Files[k])
		if !strings.HasSuffix(b.Files[k], "\n") {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// TraceEvent records one observable runtime operation or data-lineage touchpoint.
type TraceEvent struct {
	Seq        uint64             `json:"seq"`
	Timestamp  string             `json:"timestamp"`
	Kind       string             `json:"kind"` // compile | db_query | db_write | db_tx | blob | llm | runtime_error | embed | schedule
	Target     string             `json:"target,omitempty"`
	Summary    string             `json:"summary"`
	DurationMs float64            `json:"duration_ms,omitempty"`
	Rows       int                `json:"rows,omitempty"`
	RevisionID string             `json:"revision_id,omitempty"`
	Provenance []ProvenanceSource `json:"provenance,omitempty"`
	Error      string             `json:"error,omitempty"`
}

// TraceLog is a bounded, concurrency-safe per-app operation & data-lineage ring buffer.
type TraceLog struct {
	mu     sync.Mutex
	seq    uint64
	events []TraceEvent
	subs   map[uint64]func(TraceEvent)
	subSeq uint64
}

func NewTraceLog() *TraceLog {
	return &TraceLog{
		events: make([]TraceEvent, 0, 32),
		subs:   map[uint64]func(TraceEvent){},
	}
}

func (l *TraceLog) Append(ev TraceEvent) TraceEvent {
	l.mu.Lock()
	l.seq++
	ev.Seq = l.seq
	if ev.Timestamp == "" {
		ev.Timestamp = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if len(l.events) >= MaxTraceEvents {
		copy(l.events, l.events[1:])
		l.events[len(l.events)-1] = ev
	} else {
		l.events = append(l.events, ev)
	}
	cbs := make([]func(TraceEvent), 0, len(l.subs))
	for _, fn := range l.subs {
		cbs = append(cbs, fn)
	}
	l.mu.Unlock()

	for _, fn := range cbs {
		fn(ev)
	}
	return ev
}

func (l *TraceLog) Snapshot(sinceSeq uint64) []TraceEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]TraceEvent, 0, len(l.events))
	for _, ev := range l.events {
		if ev.Seq > sinceSeq {
			out = append(out, ev)
		}
	}
	return out
}

func (l *TraceLog) Subscribe(fn func(TraceEvent)) func() {
	if fn == nil {
		return func() {}
	}
	l.mu.Lock()
	l.subSeq++
	id := l.subSeq
	l.subs[id] = fn
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		delete(l.subs, id)
		l.mu.Unlock()
	}
}
