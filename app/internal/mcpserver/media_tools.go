package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"agentlite/internal/artifact"
	"agentlite/internal/modules/oabridge"
)

type deliveryInput struct {
	Path       string `json:"path,omitempty" jsonschema:"file within the workspace"`
	ArtifactID string `json:"artifact_id,omitempty"`
	RevisionID string `json:"revision_id,omitempty"`
	Caption    string `json:"caption,omitempty"`
}

type commentInput struct {
	Action     string `json:"action" jsonschema:"list|unseen|read|reply|resolve|reopen|acknowledge"`
	ArtifactID string `json:"artifact_id"`
	CommentID  string `json:"comment_id,omitempty" jsonschema:"read or reply target"`
	ThreadID   string `json:"thread_id,omitempty" jsonschema:"resolve or reopen target"`
	Body       string `json:"body,omitempty" jsonschema:"reply text"`
	Seq        int64  `json:"seq,omitempty" jsonschema:"acknowledge through this comment sequence"`
}

func (s *Server) addMediaTools() {
	addOn(s, "artifact_comment", "Read comments and manage threads. Only acknowledge advances your unseen cursor.", s.artifactComment, s.srv, s.studioSrv, s.workerSrv)
	addStudioUI(s, "send_media", "Deliver media to this chat by workspace path or artifact_id. Never pass image data.", s.deliverNamed("send_media"))
	addStudioUI(s, "send_file", "Deliver a file to this chat by workspace path or artifact_id.", s.deliverNamed("send_file"))
}

// Names are untrusted too. Do not echo inline data URLs or encoded payloads
// disguised as titles. The original display name remains in the UI record.
var encodedName = regexp.MustCompile(`(?i)data:|base64,|[a-z0-9+/]{40}`)

func (s *Server) deliverNamed(toolName string) func(context.Context, deliveryInput) (*Result, any, error) {
	return func(ctx context.Context, in deliveryInput) (*Result, any, error) {
		return s.deliverWithTool(ctx, toolName, in)
	}
}

func (s *Server) deliver(ctx context.Context, in deliveryInput) (*Result, any, error) {
	return s.deliverWithTool(ctx, "send_file", in)
}

func (s *Server) deliverWithTool(ctx context.Context, toolName string, in deliveryInput) (*Result, any, error) {
	if s.artifactSvc == nil {
		return fail("artifact service is not configured")
	}
	inv, _ := InvocationFromContext(ctx)
	if inv.SessionID == "" {
		return fail("trusted session is required")
	}
	if (in.Path == "") == (in.ArtifactID == "") || in.Path != "" && in.RevisionID != "" {
		return fail("provide either path or artifact_id with optional revision_id")
	}
	rec := artifact.DeliveryRecord{SessionID: inv.SessionID, Role: "assistant", EntryID: inv.TurnID, ToolCallID: inv.ToolCallID, Caption: in.Caption}
	var err error
	if in.Path != "" {
		roots := s.deliverRootsFor(inv)
		if len(roots) == 0 {
			return fail("workspace root is not configured")
		}
		if s.outboundSendVerifier != nil {
			resolvedPath := resolveDeliverFilePath(roots, in.Path)
			if vErr := s.outboundSendVerifier(ctx, OutboundSendVerifyRequest{
				SessionID: inv.SessionID,
				ToolName:  toolName,
				FilePath:  resolvedPath,
				RawPath:   in.Path,
				Caption:   in.Caption,
			}); vErr != nil {
				return fail("%v", vErr)
			}
		}
		// Keep the original path: ImportWorkspaceFile checks traversal before
		// cleaning, opens via os.Root and already calls RecordDelivery once.
		imported := false
		for _, root := range roots {
			importedRec, impErr := s.artifactSvc.ImportWorkspaceFile(root, in.Path, rec)
			if impErr == nil {
				rec = importedRec
				imported = true
				err = nil
				break
			}
			err = impErr
		}
		if !imported {
			if studioRec, ok := s.tryDeliverStudioFolder(inv, roots, in.Path, rec); ok {
				rec = studioRec
				err = nil
			} else {
				return fail("cannot import workspace file")
			}
		}
	} else {
		if s.outboundSendVerifier != nil {
			if vErr := s.outboundSendVerifier(ctx, OutboundSendVerifyRequest{
				SessionID:  inv.SessionID,
				ToolName:   toolName,
				ArtifactID: in.ArtifactID,
				RevisionID: in.RevisionID,
				Caption:    in.Caption,
			}); vErr != nil {
				return fail("%v", vErr)
			}
		}
		if studioRec, ok := s.tryDeliverExternalOrStudioID(inv, in.ArtifactID, rec); ok {
			rec = studioRec
		} else {
			if _, err = s.scopedArtifact(inv, in.ArtifactID); err != nil {
				return fail("%v", err)
			}
			rec.Kind, rec.ArtifactID, rec.RevisionID = artifact.DeliveryArtifact, in.ArtifactID, in.RevisionID
			rec, err = s.artifactSvc.RecordDelivery(rec)
			if err != nil {
				return fail("%v", err)
			}
		}
	}
	if s.deliveryHandler != nil {
		s.deliveryHandler(rec)
	}

	// This is the entire model-facing response. Do not serialize rec, even as
	// StructuredContent: it includes caption and UI-only routing metadata.
	name := truncateRunes(rec.Name, 80)
	if encodedName.MatchString(name) {
		name = rec.Kind
	}
	receipt, _ := json.Marshal(map[string]string{"delivery_id": rec.ID, "kind": rec.Kind, "name": name, "artifact_id": rec.ArtifactID})
	return textResult(string(receipt), nil)
}

func (s *Server) deliverRootsFor(inv Invocation) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	add(inv.WorkDir)
	if s.allowedRootsResolver != nil && strings.TrimSpace(inv.SessionID) != "" {
		for _, r := range s.allowedRootsResolver(inv.SessionID) {
			add(r)
		}
	}
	if len(out) == 0 && s.memStore != nil {
		add(s.memStore.Root())
	}
	return out
}

// resolveDeliverFilePath safely resolves rawPath within allowed roots using
// traversal rejection and os.OpenRoot so the outbound pre-send verifier hashes
// the exact file ImportWorkspaceFile is about to read.
func resolveDeliverFilePath(roots []string, rawPath string) string {
	rawPath = strings.TrimSpace(rawPath)
	if rawPath == "" {
		return ""
	}
	for _, seg := range strings.FieldsFunc(rawPath, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return ""
		}
	}
	for _, root := range roots {
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		relName := rawPath
		if filepath.IsAbs(relName) {
			relName, err = filepath.Rel(rootAbs, relName)
			if err != nil {
				continue
			}
		}
		if !filepath.IsLocal(relName) || strings.Contains(relName, ":") {
			continue
		}
		osRoot, err := os.OpenRoot(rootAbs)
		if err != nil {
			continue
		}
		fi, statErr := osRoot.Stat(relName)
		_ = osRoot.Close()
		if statErr != nil || fi.IsDir() {
			continue
		}
		return filepath.Clean(filepath.Join(rootAbs, relName))
	}
	return ""
}

func (s *Server) tryDeliverStudioFolder(inv Invocation, roots []string, rawPath string, meta artifact.DeliveryRecord) (artifact.DeliveryRecord, bool) {
	for _, seg := range strings.FieldsFunc(rawPath, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return artifact.DeliveryRecord{}, false
		}
	}
	for _, root := range roots {
		rootAbs, err := filepath.Abs(root)
		if err != nil {
			continue
		}
		relName := rawPath
		if filepath.IsAbs(relName) {
			relName, err = filepath.Rel(rootAbs, relName)
			if err != nil {
				continue
			}
		}
		if !filepath.IsLocal(relName) || strings.Contains(relName, ":") {
			continue
		}
		osRoot, err := os.OpenRoot(rootAbs)
		if err != nil {
			continue
		}
		fi, statErr := osRoot.Stat(relName)
		_ = osRoot.Close()
		if statErr != nil || !fi.IsDir() {
			continue
		}
		absDir := filepath.Join(rootAbs, relName)
		typ := strings.ToLower(strings.TrimSpace(oabridge.DetectType(absDir)))
		if typ == "" {
			continue
		}
		bridge := s.ensureStudioBridge()
		openRes, err := bridge.Open(oabridge.OpenRequest{Root: absDir, Type: typ, SessionID: inv.SessionID})
		if err != nil {
			continue
		}
		title := strings.TrimSpace(openRes.Title)
		if title == "" {
			title = filepath.Base(absDir)
		}
		meta.Kind = artifact.DeliveryArtifact
		meta.ArtifactID = studioDeliveryArtifactID(typ, openRes.Root)
		meta.Name = title
		meta.MIME = "application/x-agentlite-studio+" + typ
		saved, err := s.artifactSvc.RecordDelivery(meta)
		if err != nil {
			return artifact.DeliveryRecord{}, false
		}
		s.studioMu.Lock()
		cb := s.onStudioOpened
		s.studioMu.Unlock()
		if cb != nil {
			cb(inv.SessionID, openRes)
		}
		return saved, true
	}
	return artifact.DeliveryRecord{}, false
}

func (s *Server) tryDeliverExternalOrStudioID(inv Invocation, rawID string, meta artifact.DeliveryRecord) (artifact.DeliveryRecord, bool) {
	id := strings.TrimSpace(rawID)
	roots := s.deliverRootsFor(inv)
	if strings.HasPrefix(id, "art_") {
		bridge := s.ensureStudioBridge()
		for _, item := range bridge.ListOpen() {
			if item.ID == id && (len(roots) == 0 || isPathWithinAllowedRoots(item.Root, roots)) {
				typ := strings.ToLower(strings.TrimSpace(item.Type))
				if typ == "" {
					typ = "project"
				}
				title := strings.TrimSpace(item.Title)
				if title == "" {
					title = filepath.Base(item.Root)
				}
				meta.Kind = artifact.DeliveryArtifact
				meta.ArtifactID = studioDeliveryArtifactID(typ, item.Root)
				meta.Name = title
				meta.MIME = "application/x-agentlite-studio+" + typ
				saved, err := s.artifactSvc.RecordDelivery(meta)
				if err != nil {
					return artifact.DeliveryRecord{}, false
				}
				s.studioMu.Lock()
				cb := s.onStudioOpened
				s.studioMu.Unlock()
				if cb != nil {
					cb(inv.SessionID, item)
				}
				return saved, true
			}
		}
		return artifact.DeliveryRecord{}, false
	}
	if strings.HasPrefix(id, "studio:") {
		rest := strings.TrimPrefix(id, "studio:")
		_, rootPath, ok := strings.Cut(rest, ":")
		if !ok || strings.TrimSpace(rootPath) == "" {
			return artifact.DeliveryRecord{}, false
		}
		return s.tryDeliverStudioFolder(inv, roots, rootPath, meta)
	}
	return artifact.DeliveryRecord{}, false
}

func (s *Server) artifactComment(ctx context.Context, in commentInput) (*Result, any, error) {
	action := strings.ToLower(strings.TrimSpace(in.Action))
	if isBGWorker(ctx) && action != "list" && action != "read" && action != "unseen" {
		return fail("background workers have read-only access to artifact_comment")
	}
	if s.artifactSvc == nil {
		return fail("artifact service is not configured")
	}
	inv, _ := InvocationFromContext(ctx)
	if inv.SessionID == "" {
		return fail("trusted session is required")
	}
	a, err := s.scopedArtifact(inv, in.ArtifactID)
	if err != nil {
		return fail("%v", err)
	}
	svc := s.artifactSvc
	switch action {
	case "acknowledge":
		if in.Seq <= 0 {
			return fail("acknowledge requires a positive seq")
		}
		if err := svc.Acknowledge(a.ID, inv.SessionID, inv.Principal, in.Seq); err != nil {
			return fail("%v", err)
		}
		return artifactResult(map[string]any{"artifact_id": a.ID, "acknowledged": true})
	case "reply":
		// ReplyComment checks the parent belongs to a.ID inside its transaction.
		c, err := svc.ReplyComment(in.CommentID, artifact.CommentInput{ArtifactID: a.ID, Author: inv.Principal, Body: in.Body})
		if err != nil {
			return fail("%v", err)
		}
		return artifactResult(commentInfo(c))
	case "list", "unseen", "read", "resolve", "reopen":
	default:
		return fail("unknown comment action")
	}

	comments, err := svc.ListComments(a.ID, inv.SessionID, inv.Principal, action != "unseen")
	if err != nil {
		return fail("%v", err)
	}
	items := make([]any, 0, len(comments))
	for _, c := range comments {
		switch action {
		case "list", "unseen":
			items = append(items, commentInfo(c))
		case "read":
			if c.ID == in.CommentID {
				return artifactResult(commentInfo(c))
			}
		case "resolve", "reopen":
			// The service mutates by thread ID alone. Verify its membership
			// against this scoped artifact before granting the operation.
			if c.ThreadID != in.ThreadID {
				continue
			}
			status := artifact.ThreadOpen
			if action == "resolve" {
				err = svc.ResolveThread(c.ThreadID, inv.Principal)
				status = artifact.ThreadResolved
			} else {
				err = svc.ReopenThread(c.ThreadID)
			}
			if err != nil {
				return fail("%v", err)
			}
			return artifactResult(map[string]any{"thread_id": c.ThreadID, "status": status})
		}
	}
	if action != "list" && action != "unseen" {
		return fail("comment or thread not found in artifact")
	}
	return artifactResult(map[string]any{"artifact_id": a.ID, "comments": items})
}

func commentInfo(c artifact.Comment) map[string]any {
	return map[string]any{
		"comment_id": c.ID, "seq": c.Seq, "thread_id": c.ThreadID, "artifact_id": c.ArtifactID,
		"revision_id": c.RevisionID, "author": c.Author, "body": c.Body, "reply_to": c.ReplyTo,
		"status": c.Thread.Status, "path": c.Thread.Path, "anchor_state": c.Thread.Anchor.State,
		"quote": c.Thread.Anchor.Quote, "created_at": c.CreatedAt,
	}
}
