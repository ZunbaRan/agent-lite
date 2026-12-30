package mcpserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/artifact"
	"agentlite/internal/modules/strictoffice"
)

// StrictOfficeDisabledFallbackMessage is returned when `strict_office` is invoked
// while the optional `strict-office` module is not installed or is disabled.
const StrictOfficeDisabledFallbackMessage = "strict-office 扩展模块当前未安装或未启用；请前往「模块 Modules」安装/启用 strict-office，或直接使用内置 artifact_studio / artifact_manage 处理文档。"

// StrictOfficeEnableChecker is optionally implemented by ModuleController (Shell)
// to report whether the optional `strict-office` module is currently installed and enabled.
type StrictOfficeEnableChecker interface {
	IsStrictOfficeEnabled() bool
}

var mcpServerStrictOfficeEnabled sync.Map // map[*Server]func() bool

// SetStrictOfficeEnabled wires an explicit enable/disable predicate for `strict_office` on this MCP server.
func (s *Server) SetStrictOfficeEnabled(fn func() bool) {
	if s == nil {
		return
	}
	if fn == nil {
		mcpServerStrictOfficeEnabled.Delete(s)
		return
	}
	mcpServerStrictOfficeEnabled.Store(s, fn)
}

func (s *Server) isStrictOfficeEnabled() bool {
	if s == nil {
		return false
	}
	if v, ok := mcpServerStrictOfficeEnabled.Load(s); ok {
		if fn, ok := v.(func() bool); ok && fn != nil {
			return fn()
		}
	}
	if chk, ok := s.moduleCtrl.(StrictOfficeEnableChecker); ok {
		return chk.IsStrictOfficeEnabled()
	}
	s.strictOfficeMu.Lock()
	hasProvider := s.strictOfficeProvider != nil || s.strictOfficeBridge != nil
	s.strictOfficeMu.Unlock()
	return hasProvider
}

// SetStrictOfficeProvider wires a lazy host-managed `*strictoffice.Server` provider
// (so zero ports or memory are allocated until `strict-office` is installed and used)
// along with a callback invoked when a strict-office file is opened in a session.
func (s *Server) SetStrictOfficeProvider(provider func() *strictoffice.Server, onOpened func(sessionID string, res strictoffice.OpenFileResult)) {
	s.strictOfficeMu.Lock()
	if s.ownsStrictOfficeSrv && s.strictOfficeBridge != nil {
		_ = s.strictOfficeBridge.Close()
		s.strictOfficeBridge = nil
		s.ownsStrictOfficeSrv = false
	}
	s.strictOfficeProvider = provider
	s.onStrictOfficeOpened = onOpened
	s.strictOfficeMu.Unlock()
}

func (s *Server) resolveStrictOfficeServer(defaultWorkDir string) (*strictoffice.Server, error) {
	s.strictOfficeMu.Lock()
	provider := s.strictOfficeProvider
	bridge := s.strictOfficeBridge
	s.strictOfficeMu.Unlock()

	if provider != nil {
		if srv := provider(); srv != nil {
			return srv, nil
		}
	}
	if bridge != nil {
		return bridge, nil
	}
	s.strictOfficeMu.Lock()
	defer s.strictOfficeMu.Unlock()
	if s.strictOfficeBridge != nil {
		return s.strictOfficeBridge, nil
	}
	ws := strings.TrimSpace(defaultWorkDir)
	if ws == "" {
		ws = filepath.Join(".", "workspace")
	}
	srv, err := strictoffice.NewServer(ws, "", nil)
	if err != nil {
		return nil, err
	}
	s.strictOfficeBridge = srv
	s.ownsStrictOfficeSrv = true
	return srv, nil
}

func (s *Server) addStrictOfficeTools() {
	type strictOfficeIn struct {
		Action string `json:"action" jsonschema:"Action: open | create | list | delta_check | delta | inspect | annotate_docx | comments_read | comments_reply | share_lan"`
		FileID string `json:"file_id,omitempty" jsonschema:"Target file ID or mounted path."`
		Path   string `json:"path,omitempty" jsonschema:"Absolute path to an existing or new .docx / .xlsx / .pptx / .pdf file."`
		Kind   string `json:"kind,omitempty" jsonschema:"Document kind for action=create: docs (.docx) | sheets (.xlsx) | slides (.pptx) | pdf (.pdf)."`
		Title  string `json:"title,omitempty" jsonschema:"Document title for action=create."`

		// Progressive 3-layer delta sync & targeted OOXML inspection
		SinceVer     int    `json:"since_ver,omitempty" jsonschema:"File version watermark for delta_check/delta (-1 uses reader_id watermark)."`
		CommentSince int    `json:"comment_since,omitempty" jsonschema:"Comment sequence watermark for delta_check/delta (-1 uses reader_id watermark)."`
		ReaderID     string `json:"reader_id,omitempty" jsonschema:"Stable reader ID for watermark tracking (defaults to current session ID)."`
		Scope        string `json:"scope,omitempty" jsonschema:"Slice scope for delta: all | comments | docx_comments | body."`
		MarkRead     bool   `json:"mark_read,omitempty" jsonschema:"Advance reader watermark after reading delta."`
		Query        string `json:"query,omitempty" jsonschema:"Case-insensitive keyword filter for action=inspect."`
		ParaRange    string `json:"para_range,omitempty" jsonschema:"1-based paragraph range for action=inspect (e.g. '1-15' or '8')."`
		DocxComments bool   `json:"docx_comments,omitempty" jsonschema:"Include native Word word/comments.xml annotations in action=inspect."`
		Comments     bool   `json:"comments,omitempty" jsonschema:"Include LAN comment threads in action=inspect."`

		// Lossless native Word contextual balloon annotations (word/comments.xml)
		Annotations []strictoffice.DocxAnnotationInput `json:"annotations,omitempty" jsonschema:"Native Word margin balloon comments to insert via action=annotate_docx ({anchor_quote, para_index, author, text})."`

		// LAN comment thread closed-loop reply & resolution
		CommentID string `json:"comment_id,omitempty" jsonschema:"Target LAN comment thread ID for action=comments_reply."`
		ReplyToID string `json:"reply_to_id,omitempty" jsonschema:"Optional nested reply ID being answered in action=comments_reply."`
		Body      string `json:"body,omitempty" jsonschema:"Markdown reply text for action=comments_reply."`
		Resolve   bool   `json:"resolve,omitempty" jsonschema:"Mark the comment thread resolved after replying."`

		// LAN sharing
		Enabled *bool `json:"enabled,omitempty" jsonschema:"Enable (true, default) or disable (false) LAN collaboration sharing for action=share_lan."`
	}

	addStudio(s, "strict_office",
		"Strict OOXML/PDF Office Collaboration Suite (GenOffice engine, optional `strict-office` module): open or create real .docx/.xlsx/.pptx/.pdf files in-place with byte-level fidelity, 1.2s auto-save, progressive 3-layer delta sync (`delta_check` -> `delta` -> `inspect`), lossless Word margin balloon annotations (`annotate_docx` -> `word/comments.xml`), nested `@Agent` LAN comments (`comments_read` / `comments_reply`), and LAN review links (`share_lan`).",
		func(ctx context.Context, in strictOfficeIn) (*mcp.CallToolResult, any, error) {
			if !s.isStrictOfficeEnabled() {
				return fail(StrictOfficeDisabledFallbackMessage)
			}
			inv := s.invocation(ctx)
			allowedRoots := s.allowedRootsFor(inv)
			defaultWD := ""
			if len(allowedRoots) > 0 {
				defaultWD = allowedRoots[0]
			}
			srv, err := s.resolveStrictOfficeServer(defaultWD)
			if err != nil {
				return fail("strict_office runtime unavailable: %v", err)
			}

			ref := strings.TrimSpace(in.FileID)
			if ref == "" {
				ref = strings.TrimSpace(in.Path)
			}
			action := strings.ToLower(strings.TrimSpace(in.Action))

			switch action {
			case "list", "ls":
				items := srv.ListFiles()
				out := map[string]any{
					"files":        items,
					"count":        len(items),
					"availability": srv.Availability(),
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			case "open", "create":
				targetPath := strings.TrimSpace(in.Path)
				if targetPath != "" {
					if absP, aErr := filepath.Abs(targetPath); aErr == nil {
						targetPath = absP
					}
					if len(allowedRoots) > 0 && !isPathWithinAllowedRoots(targetPath, allowedRoots) {
						return fail("path %q is outside session allowed workspace roots", targetPath)
					}
				}
				res, oErr := srv.OpenFile(strictoffice.OpenFileRequest{
					Path:      targetPath,
					FileID:    strings.TrimSpace(in.FileID),
					Kind:      strictoffice.Kind(strings.ToLower(strings.TrimSpace(in.Kind))),
					Title:     strings.TrimSpace(in.Title),
					WorkDir:   defaultWD,
					SessionID: inv.SessionID,
					Author:    "Agent Lite",
					Create:    action == "create",
				})
				if oErr != nil {
					return fail("%v", oErr)
				}
				var delivID string
				if !isBGWorker(ctx) {
					if inv.SessionID != "" && strings.TrimSpace(res.Path) != "" {
						var fSize int64
						if fi, serr := os.Stat(res.Path); serr == nil && !fi.IsDir() {
							fSize = fi.Size()
						}
						name := strings.TrimSpace(res.Name)
						if name == "" {
							name = filepath.Base(res.Path)
						}
						rec := artifact.DeliveryRecord{
							SessionID:  inv.SessionID,
							Role:       "assistant",
							EntryID:    inv.TurnID,
							ToolCallID: inv.ToolCallID,
							Kind:       artifact.DeliveryArtifact,
							ArtifactID: "office:" + strings.ToLower(string(res.Kind)) + ":" + filepath.Clean(res.Path),
							Name:       name,
							MIME:       artifact.DetectMIME(res.Path, nil),
							Size:       fSize,
						}
						if s.artifactSvc != nil {
							if saved, rerr := s.artifactSvc.RecordDelivery(rec); rerr == nil {
								rec = saved
							}
						}
						delivID = rec.ID
						if s.deliveryHandler != nil {
							s.deliveryHandler(rec)
						}
					}
					s.strictOfficeMu.Lock()
					cb := s.onStrictOfficeOpened
					s.strictOfficeMu.Unlock()
					if cb != nil {
						cb(inv.SessionID, res)
					}
				}
				return textResult(marshalWithDeliveryID(res, delivID), res)

			case "delta_check", "check":
				if ref == "" {
					return fail("file_id or path is required for action=delta_check")
				}
				rec, ok := srv.Store().ResolveFileRef(ref)
				if !ok {
					return fail("file %q not found", ref)
				}
				readerID := strings.TrimSpace(in.ReaderID)
				if readerID == "" {
					readerID = inv.SessionID
				}
				sinceV := in.SinceVer
				if sinceV == 0 && readerID != "" {
					sinceV = -1
				}
				sinceC := in.CommentSince
				if sinceC == 0 && readerID != "" {
					sinceC = -1
				}
				res, cErr := strictoffice.CheckFileChanges(srv.Store(), rec.ID, sinceV, sinceC, readerID)
				if cErr != nil {
					return fail("%v", cErr)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "delta":
				if ref == "" {
					return fail("file_id or path is required for action=delta")
				}
				rec, ok := srv.Store().ResolveFileRef(ref)
				if !ok {
					return fail("file %q not found", ref)
				}
				readerID := strings.TrimSpace(in.ReaderID)
				if readerID == "" {
					readerID = inv.SessionID
				}
				sinceV := in.SinceVer
				if sinceV == 0 && readerID != "" {
					sinceV = -1
				}
				sinceC := in.CommentSince
				if sinceC == 0 && readerID != "" {
					sinceC = -1
				}
				res, dErr := strictoffice.BuildFileDelta(srv.Store(), rec.ID, sinceV, sinceC, readerID, in.Scope, in.MarkRead)
				if dErr != nil {
					return fail("%v", dErr)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "inspect":
				if ref == "" {
					return fail("file_id or path is required for action=inspect")
				}
				rec, ok := srv.Store().ResolveFileRef(ref)
				if !ok {
					return fail("file %q not found", ref)
				}
				pStart, pEnd := 0, 0
				if pr := strings.TrimSpace(in.ParaRange); pr != "" {
					if strings.Contains(pr, "-") {
						ps := strings.SplitN(pr, "-", 2)
						pStart = parsePositiveInt(ps[0])
						pEnd = parsePositiveInt(ps[1])
						if pStart > 0 && pEnd < pStart {
							pEnd = pStart
						}
					} else {
						pStart = parsePositiveInt(pr)
						pEnd = pStart
					}
				}
				res, iErr := strictoffice.InspectFile(srv.Store(), rec.ID, in.Query, pStart, pEnd, in.DocxComments, in.Comments)
				if iErr != nil {
					return fail("%v", iErr)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "annotate_docx":
				if isBGWorker(ctx) {
					return fail("background workers cannot mutate strict_office documents")
				}
				if ref == "" {
					return fail("file_id or path is required for action=annotate_docx")
				}
				if len(in.Annotations) == 0 {
					return fail("annotations array is required for action=annotate_docx")
				}
				updatedRec, addedIDs, aErr := srv.AgentAnnotateDocx(ref, in.Annotations)
				if aErr != nil {
					return fail("%v", aErr)
				}
				var delivID string
				if inv.SessionID != "" && strings.TrimSpace(updatedRec.Path) != "" {
					var fSize int64
					if fi, serr := os.Stat(updatedRec.Path); serr == nil && !fi.IsDir() {
						fSize = fi.Size()
					}
					name := strings.TrimSpace(updatedRec.Name)
					if name == "" {
						name = filepath.Base(updatedRec.Path)
					}
					rec := artifact.DeliveryRecord{
						SessionID:  inv.SessionID,
						Role:       "assistant",
						EntryID:    inv.TurnID,
						ToolCallID: inv.ToolCallID,
						Kind:       artifact.DeliveryArtifact,
						ArtifactID: "office:" + strings.ToLower(string(updatedRec.Kind)) + ":" + filepath.Clean(updatedRec.Path),
						Name:       name,
						MIME:       artifact.DetectMIME(updatedRec.Path, nil),
						Size:       fSize,
					}
					if s.artifactSvc != nil {
						if saved, rerr := s.artifactSvc.RecordDelivery(rec); rerr == nil {
							rec = saved
						}
					}
					delivID = rec.ID
					if s.deliveryHandler != nil {
						s.deliveryHandler(rec)
					}
				}
				out := map[string]any{
					"ok":                true,
					"file_id":           updatedRec.ID,
					"path":              updatedRec.Path,
					"version":           updatedRec.Version,
					"added_comment_ids": addedIDs,
				}
				return textResult(marshalWithDeliveryID(out, delivID), out)

			case "comments_read":
				if ref == "" {
					return fail("file_id or path is required for action=comments_read")
				}
				rec, ok := srv.Store().ResolveFileRef(ref)
				if !ok {
					return fail("file %q not found", ref)
				}
				comments := srv.Store().ListComments(rec.ID)
				out := map[string]any{
					"file_id":     rec.ID,
					"comment_seq": srv.Store().CommentSeq(rec.ID),
					"comments":    comments,
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			case "comments_reply":
				if isBGWorker(ctx) {
					return fail("background workers cannot mutate strict_office comments")
				}
				if ref == "" || strings.TrimSpace(in.CommentID) == "" || strings.TrimSpace(in.Body) == "" {
					return fail("file_id (or path), comment_id, and body are required for action=comments_reply")
				}
				thread, rErr := srv.AgentReplyComment(ref, strings.TrimSpace(in.CommentID), in.Body, in.ReplyToID, in.Resolve)
				if rErr != nil {
					return fail("%v", rErr)
				}
				b, _ := json.Marshal(thread)
				return textResult(string(b), thread)

			case "share_lan":
				if isBGWorker(ctx) {
					return fail("background workers cannot toggle LAN sharing")
				}
				if ref == "" {
					return fail("file_id or path is required for action=share_lan")
				}
				enable := true
				if in.Enabled != nil {
					enable = *in.Enabled
				}
				info, sErr := srv.SetLANShare(ref, enable)
				if sErr != nil {
					return fail("%v", sErr)
				}
				b, _ := json.Marshal(info)
				return textResult(string(b), info)

			default:
				return fail("unknown strict_office action %q (use open|create|list|delta_check|delta|inspect|annotate_docx|comments_read|comments_reply|share_lan)", in.Action)
			}
		})
}

func parsePositiveInt(s string) int {
	s = strings.TrimSpace(s)
	n := 0
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

func isPathWithinAllowedRoots(targetPath string, roots []string) bool {
	cleanTarget := filepath.Clean(targetPath)
	if eval, err := filepath.EvalSymlinks(filepath.Dir(cleanTarget)); err == nil {
		cleanTarget = filepath.Join(eval, filepath.Base(cleanTarget))
	}
	for _, r := range roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		cleanRoot := filepath.Clean(r)
		if evalR, err := filepath.EvalSymlinks(cleanRoot); err == nil {
			cleanRoot = evalR
		}
		rel, err := filepath.Rel(cleanRoot, cleanTarget)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
