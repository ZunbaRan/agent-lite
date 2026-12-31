package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"agentlite/internal/apps"
	"agentlite/internal/artifact"
	"agentlite/internal/card"
	"agentlite/internal/project"
)

// SetArtifactCardOpener registers the Shell callback that re-pops a persisted
// standalone Interactive UI card onto the desktop.
func (s *Server) SetArtifactCardOpener(fn func(c card.Card)) {
	s.artifactCardOpener = fn
}

type artifactInput struct {
	Action             string  `json:"action" jsonschema:"list|save_file|reopen_card|assign_project|delete|create|open|read|update|versions|restore|settle|unsettle|diff"`
	Kind               string  `json:"kind,omitempty" jsonschema:"all|app|card|file|artifact or text|code|html|markdown|svg|mermaid"`
	ID                 string  `json:"id,omitempty" jsonschema:"legacy card/app ID or file path"`
	ProjectID          string  `json:"project_id,omitempty"`
	Filename           string  `json:"filename,omitempty"`
	Content            *string `json:"content,omitempty"`
	Query              string  `json:"query,omitempty"`
	ArtifactID         string  `json:"artifact_id,omitempty"`
	RevisionID         string  `json:"revision_id,omitempty" jsonschema:"read/open version or restore source"`
	ExpectedRevisionID string  `json:"expected_revision_id,omitempty" jsonschema:"current head required for update"`
	FromRevisionID     string  `json:"from_revision_id,omitempty" jsonschema:"diff source"`
	ToRevisionID       string  `json:"to_revision_id,omitempty" jsonschema:"diff target (default head)"`
	Title              string  `json:"title,omitempty"`
	Language           string  `json:"language,omitempty"`
	Note               string  `json:"note,omitempty"`
	Mode               string  `json:"mode,omitempty" jsonschema:"open mode"`
	MaxBytes           int     `json:"max_bytes,omitempty" jsonschema:"read/diff limit (max 65536)"`
}

func (s *Server) addArtifactTools() {
	handler := func(ctx context.Context, in artifactInput) (*Result, any, error) {
		act := strings.ToLower(strings.TrimSpace(in.Action))
		if act == "" {
			act = "list"
		}
		if isBGWorker(ctx) && act != "list" && act != "read" && act != "versions" && act != "diff" {
			return fail("background workers have read-only access to artifact_manage (bg_artifacts/result.md stays separate; main agent promotes finished deliverables)")
		}
		legacy := s.Data != nil && s.Data.Artifacts != nil
		switch act {
		case "list", "save_file", "reopen_card", "assign_project", "delete":
			if !legacy && (act != "list" || s.artifactSvc == nil) {
				return fail("artifacts store is not configured")
			}
		default:
			return s.manageVersion(ctx, act, in)
		}
		wsRoot := ""
		if s.memStore != nil {
			wsRoot = s.memStore.Root()
		}

		switch act {
		case "list":
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "" {
				kind = "all"
			}
			var cards []any
			var files []any
			var sb strings.Builder
			fmt.Fprintf(&sb, "Artifacts Library (kind=%s, project=%q; note: bg_artifacts/ scratch drafts excluded):\n", kind, in.ProjectID)
			if legacy && (kind == "all" || kind == "card") {
				cs := s.Data.Artifacts.ListCards(in.ProjectID, in.Query)
				fmt.Fprintf(&sb, "\nStandalone Interactive UI Cards (%d):\n", len(cs))
				for _, c := range cs {
					cards = append(cards, c)
					proj := ""
					if c.ProjectID != "" {
						proj = " #" + c.ProjectID
					}
					fmt.Fprintf(&sb, "- [%s] %s (%s%s, %s)\n", c.ID, c.Title, strings.Join(c.BlockTypes, ","), proj, c.UpdatedAt.Format("01-02 15:04"))
				}
			}
			if legacy && (kind == "all" || kind == "file") {
				fs := s.Data.Artifacts.ListFiles(wsRoot, in.ProjectID, in.Query)
				fmt.Fprintf(&sb, "\nFormal Deliverables & Files (%d):\n", len(fs))
				for _, f := range fs {
					files = append(files, f)
					proj := "standalone"
					if f.ProjectID != "" {
						proj = "#" + f.ProjectID
					}
					fmt.Fprintf(&sb, "- [%s] %s (%s, %d bytes, %s)\n", f.ID, f.Name, proj, f.Size, f.Path)
				}
			}
			out := map[string]any{"cards": cards, "files": files}
			if s.artifactSvc != nil && kind != "card" && kind != "file" && kind != "app" {
				filter := artifact.ListFilter{ProjectID: in.ProjectID, Query: in.Query}
				if kind != "all" && kind != "artifact" {
					filter.Kind = kind
				}
				list, err := s.artifactSvc.List(filter)
				if err != nil {
					return fail("%v", err)
				}
				inv, _ := InvocationFromContext(ctx)
				items := make([]any, 0, len(list))
				for _, a := range list {
					if !visibleArtifact(a, inv) {
						continue
					}
					items = append(items, artifactInfo(a))
					fmt.Fprintf(&sb, "\n- [%s] %s (%s, %s, revision_id=%s)", a.ID, a.Title, a.Kind, a.State, a.HeadRevisionID)
				}
				if pid := s.sharedProject(ctx, in.ProjectID); pid != "" {
					shared, err := s.team().Artifacts(ctx, pid)
					if err != nil {
						fmt.Fprintf(&sb, "\n(shared deliverables of #%s could not be listed: %v)", s.projectTitle(pid), err)
					}
					for _, a := range shared {
						if filter.Kind != "" && a.Kind != filter.Kind ||
							in.Query != "" && !strings.Contains(strings.ToLower(a.Title), strings.ToLower(in.Query)) {
							continue
						}
						items = append(items, sharedArtifactInfo(a))
						fmt.Fprintf(&sb, "\n- [%s] %s (%s, shared with #%s, revision_id=%s)", a.ID, a.Title, a.Kind, s.projectTitle(pid), a.HeadRevisionID)
					}
				}
				out["artifacts"] = items
			}
			return textResult(strings.TrimSpace(sb.String()), out)

		case "save_file":
			if wsRoot == "" {
				return fail("workspace root is not configured")
			}
			var content []byte
			if in.Content != nil {
				content = []byte(*in.Content)
			}
			// On a Team Server tenant (or joined Team Project replica), route
			// project-bound save_file writes through WriteProjectDeliverable so the
			// file is stored in the shared Team Project (respecting CAS and viewer
			// proposals) rather than an orphan local workspace shadow directory.
			if pid := strings.TrimSpace(in.ProjectID); pid != "" && s.memStore != nil && project.TeamProjectID(s.memStore.ResolveProjectAlias(pid)) {
				slug := s.memStore.ResolveProjectAlias(pid)
				rel, _, err := s.memStore.WriteProjectDeliverable(slug, in.Filename, content, "")
				if err != nil {
					return s.projectWriteFailed(slug, err)
				}
				meta, _ := s.memStore.GetProject(slug)
				absPath := filepath.Join(meta.Dir, filepath.FromSlash(rel))
				fa := apps.FileArtifact{
					ID:        "file-" + slug + "-" + filepath.Base(rel),
					Name:      filepath.Base(rel),
					Path:      absPath,
					Ext:       strings.ToLower(filepath.Ext(rel)),
					ProjectID: slug,
					Size:      int64(len(content)),
					Source:    "project_deliverable",
				}
				msg := fmt.Sprintf("已正式归档团队项目交付物：%s -> #%s/%s", fa.Name, s.projectTitle(slug), rel)
				return textResult(msg, fa)
			}
			fa, err := s.Data.Artifacts.SaveFile(wsRoot, in.ProjectID, in.Filename, content)
			if err != nil {
				return fail("%v", err)
			}
			msg := fmt.Sprintf("已正式归档产物文件：%s -> %s", fa.Name, fa.Path)
			if s.artifactSvc != nil {
				if inv, _ := InvocationFromContext(ctx); inv.SessionID != "" {
					// Register a snapshot. Never turn a tool-supplied path into
					// a trusted working path for subsequent revision writes.
					kind := fileKind(fa.Ext)
					a, err := s.artifactSvc.Create(artifact.CreateInput{
						Title: fa.Name, Kind: kind, MIME: artifactMIME[kind], ProjectID: fa.ProjectID,
						SessionID: inv.SessionID, SourceEntryID: inv.TurnID, Author: inv.Principal, Content: content,
					})
					if err != nil {
						return textResult(msg+" (version registration failed: "+err.Error()+")", fa)
					}
					return textResult(msg+fmt.Sprintf(" artifact_id=%s revision_id=%s", a.ID, a.HeadRevisionID),
						struct {
							apps.FileArtifact
							artifact.ArtifactRef
						}{fa, a.Ref()})
				}
			}
			return textResult(msg, fa)

		case "reopen_card":
			ca, ok := s.Data.Artifacts.GetCard(in.ID)
			if !ok {
				return fail("card artifact %q not found", in.ID)
			}
			if s.artifactCardOpener != nil {
				s.artifactCardOpener(ca.Card)
			}
			return textResult(fmt.Sprintf("已在桌面重新弹出独立卡片：%s", ca.Title), ca)

		case "assign_project":
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "app" {
				if err := s.Data.Artifacts.AssignAppProject(in.ID, in.ProjectID); err != nil {
					return fail("%v", err)
				}
				return textResult(fmt.Sprintf("已将应用 %q 关联到项目 #%s", in.ID, in.ProjectID), map[string]any{"app_id": in.ID, "project_id": in.ProjectID})
			}
			ca, err := s.Data.Artifacts.AssignCardProject(in.ID, in.ProjectID)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已将独立卡片「%s」归入项目 #%s", ca.Title, in.ProjectID), ca)

		case "delete":
			kind := strings.ToLower(strings.TrimSpace(in.Kind))
			if kind == "file" {
				if !s.confirm(ctx, ConfirmRequest{
					Title: "删除正式交付产物文件？",
					Items: []string{in.ID},
					Verb:  "删除产物",
				}) {
					return textResult("rejected by user", map[string]any{"rejected": true})
				}
				if err := s.Data.Artifacts.DeleteFile(wsRoot, in.ID); err != nil {
					return fail("%v", err)
				}
				return textResult("已删除产物文件："+in.ID, map[string]any{"deleted": in.ID})
			}
			ca, ok := s.Data.Artifacts.GetCard(in.ID)
			if !ok {
				return fail("card artifact %q not found", in.ID)
			}
			if !s.confirm(ctx, ConfirmRequest{
				Title: fmt.Sprintf("删除独立卡片产物「%s」？", ca.Title),
				Items: []string{fmt.Sprintf("[%s] %s", ca.ID, ca.Title)},
				Verb:  "删除卡片",
			}) {
				return textResult("rejected by user", map[string]any{"rejected": true})
			}
			if err := s.Data.Artifacts.DeleteCard(in.ID); err != nil {
				return fail("%v", err)
			}
			return textResult(fmt.Sprintf("已删除独立卡片产物「%s」", ca.Title), map[string]any{"deleted": ca.ID})

		default:
			return fail("unknown artifact action %q", act)
		}
	}
	addOn(s, "artifact_manage", "Manage versioned text artifacts by artifact_id, standalone cards, apps and formal deliverable files (excludes bg_artifacts/).", handler, s.srv, s.studioSrv, s.workerSrv)
}

var artifactMIME = map[string]string{
	"text": "text/plain", "code": "text/plain", "markdown": "text/markdown",
	"html": "text/html", "svg": "image/svg+xml", "mermaid": "text/vnd.mermaid",
}

func fileKind(ext string) string {
	switch ext {
	case ".md", ".markdown":
		return "markdown"
	case ".html", ".htm":
		return "html"
	case ".svg":
		return "svg"
	case ".mmd", ".mermaid":
		return "mermaid"
	default:
		return "text"
	}
}

// Unscoped, host-created library items are shared. Session-bound artifacts
// require the same trusted session even when addressed directly by ID.
func visibleArtifact(a artifact.Artifact, inv Invocation) bool {
	return a.SessionID == "" || a.SessionID == inv.SessionID
}

func (s *Server) scopedArtifact(inv Invocation, id string) (artifact.Artifact, error) {
	a, err := s.artifactSvc.Get(id)
	if err != nil {
		return artifact.Artifact{}, err
	}
	if !visibleArtifact(a, inv) {
		return artifact.Artifact{}, artifact.ErrNotFound
	}
	return a, nil
}

func artifactInfo(a artifact.Artifact) map[string]any {
	return map[string]any{"artifact_id": a.ID, "revision_id": a.HeadRevisionID, "title": a.Title, "kind": a.Kind, "state": a.State, "project_id": a.ProjectID}
}

func artifactResult(out map[string]any) (*Result, any, error) {
	b, err := json.Marshal(out)
	if err != nil {
		return fail("%v", err)
	}
	return textResult(string(b), out)
}

func (s *Server) manageVersion(ctx context.Context, action string, in artifactInput) (*Result, any, error) {
	if s.artifactSvc == nil {
		return fail("artifact service is not configured")
	}
	inv, _ := InvocationFromContext(ctx)
	if inv.SessionID == "" {
		return fail("trusted session is required")
	}
	svc := s.artifactSvc
	if action == "create" {
		kind := strings.ToLower(strings.TrimSpace(in.Kind))
		if kind == "" {
			kind = "text"
		}
		if artifactMIME[kind] == "" || strings.TrimSpace(in.Title) == "" || in.Content == nil {
			return fail("create requires title, content and a supported text kind")
		}
		a, err := svc.Create(artifact.CreateInput{Kind: kind, Title: in.Title, MIME: artifactMIME[kind],
			Language: in.Language, ProjectID: in.ProjectID, SessionID: inv.SessionID, SourceEntryID: inv.TurnID,
			Author: inv.Principal, Note: in.Note, Content: []byte(*in.Content)})
		if err != nil {
			return fail("%v", err)
		}
		return artifactResult(artifactInfo(a))
	}
	if in.ArtifactID == "" {
		return fail("artifact_id is required")
	}
	a, err := s.scopedArtifact(inv, in.ArtifactID)
	if errors.Is(err, artifact.ErrNotFound) {
		if shared, ok := s.findShared(ctx, in.ProjectID, in.ArtifactID); ok {
			return s.manageShared(ctx, action, in, shared)
		}
	}
	if err != nil {
		return fail("%v", err)
	}
	rev := in.RevisionID
	if rev == "" {
		rev = a.HeadRevisionID
	}
	switch action {
	case "open":
		if s.artifactOpener == nil {
			return fail("artifact opener is not configured")
		}
		if rev != a.HeadRevisionID {
			vs, err := svc.Versions(a.ID)
			if err != nil {
				return fail("%v", err)
			}
			found := false
			for _, v := range vs {
				if v.ID == rev {
					found = true
					break
				}
			}
			if !found {
				return fail("revision not found")
			}
		}
		s.artifactOpener(inv.SessionID, a.ID, rev, in.Mode)
		return artifactResult(map[string]any{"artifact_id": a.ID, "revision_id": rev, "mode": in.Mode})
	case "read":
		data, err := svc.ReadContent(a.ID, rev)
		if err != nil {
			return fail("%v", err)
		}
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return fail("artifact is not UTF-8 text")
		}
		return limitedText(data, in.MaxBytes, "content", map[string]any{"artifact_id": a.ID, "revision_id": rev})
	case "diff":
		to := in.ToRevisionID
		if to == "" {
			to = a.HeadRevisionID
		}
		diff, err := svc.DiffRevisions(a.ID, in.FromRevisionID, to)
		if err != nil {
			return fail("%v", err)
		}
		return limitedText([]byte(diff), in.MaxBytes, "diff", map[string]any{"artifact_id": a.ID, "from_revision_id": in.FromRevisionID, "to_revision_id": to})
	case "versions":
		vs, err := svc.Versions(a.ID)
		if err != nil {
			return fail("%v", err)
		}
		items := make([]any, 0, len(vs))
		for _, v := range vs {
			items = append(items, map[string]any{"revision_id": v.ID, "parent_id": v.ParentID, "number": v.Number, "size": v.Size, "author": v.Author, "note": v.Note, "created_at": v.CreatedAt})
		}
		return artifactResult(map[string]any{"artifact_id": a.ID, "revision_id": a.HeadRevisionID, "versions": items})
	case "update":
		if in.Content == nil || in.ExpectedRevisionID == "" {
			return fail("update requires content and expected_revision_id")
		}
		a, err = svc.Update(artifact.UpdateInput{ArtifactID: a.ID, ExpectedRevisionID: in.ExpectedRevisionID, Author: inv.Principal, Note: in.Note, Content: []byte(*in.Content)})
	case "restore":
		expected := in.ExpectedRevisionID
		if expected == "" {
			expected = a.HeadRevisionID
		}
		a, err = svc.Restore(a.ID, in.RevisionID, expected)
	case "settle", "unsettle":
		if action == "settle" {
			err = svc.Settle(a.ID)
		} else {
			err = svc.Unsettle(a.ID)
		}
		if err == nil {
			a, err = svc.Get(a.ID)
		}
	default:
		return fail("unknown artifact action %q", action)
	}
	if errors.Is(err, artifact.ErrRevisionConflict) {
		return fail("revision conflict: %v; read the current head before retrying", err)
	}
	if err != nil {
		return fail("%v", err)
	}
	return artifactResult(artifactInfo(a))
}

func limitedText(data []byte, limit int, key string, out map[string]any) (*Result, any, error) {
	const maxBytes = 64 << 10
	if limit <= 0 || limit > maxBytes {
		limit = maxBytes
	}
	out["size"] = len(data)
	out["truncated"] = len(data) > limit
	if len(data) > limit {
		for limit > 0 && !utf8.RuneStart(data[limit]) {
			limit--
		}
		data = data[:limit]
	}
	text := string(data)
	out[key] = text
	return textResult(text, out)
}
