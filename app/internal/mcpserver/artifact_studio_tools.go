package mcpserver

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/artifact"
	"agentlite/internal/modules/oabridge"
)

// StudioDisabledFallbackMessage is returned whenever `artifact_studio` is invoked
// while the `artifact-studio` extension module is disabled in the host registry.
const StudioDisabledFallbackMessage = "artifact-studio 扩展模块当前未启用；请直接使用标准单文件写入与内置 artifact_manage / artifact_comment 基础预览批注能力。"

// ArtifactStudioEnableChecker is an optional interface implemented by
// ModuleController (such as Desktop Shell) to report whether the
// `artifact-studio` extension module is currently enabled.
type ArtifactStudioEnableChecker interface {
	IsArtifactStudioEnabled() bool
}

var (
	studioServerEnabledFuncs sync.Map // map[*oabridge.Server]func() bool
	mcpServerStudioEnabled   sync.Map // map[*Server]func() bool
)

// RegisterStudioServerEnabledFunc associates an enablement predicate with a
// host-managed *oabridge.Server so any MCP Server wired via SetArtifactStudio
// automatically enforces the extension module's enable/disable gate.
func RegisterStudioServerEnabledFunc(srv *oabridge.Server, fn func() bool) {
	if srv == nil {
		return
	}
	if fn == nil {
		studioServerEnabledFuncs.Delete(srv)
		return
	}
	studioServerEnabledFuncs.Store(srv, fn)
}

// SetArtifactStudioEnabled wires an explicit enable/disable predicate for `artifact_studio` on this MCP server.
func (s *Server) SetArtifactStudioEnabled(fn func() bool) {
	if s == nil {
		return
	}
	if fn == nil {
		mcpServerStudioEnabled.Delete(s)
		return
	}
	mcpServerStudioEnabled.Store(s, fn)
}

func (s *Server) isArtifactStudioEnabled() bool {
	if s == nil {
		return false
	}
	if v, ok := mcpServerStudioEnabled.Load(s); ok {
		if fn, ok := v.(func() bool); ok && fn != nil {
			return fn()
		}
	}
	s.studioMu.Lock()
	bridge := s.studioBridge
	s.studioMu.Unlock()
	if bridge != nil {
		if v, ok := studioServerEnabledFuncs.Load(bridge); ok {
			if fn, ok := v.(func() bool); ok && fn != nil {
				return fn()
			}
		}
	}
	if chk, ok := s.moduleCtrl.(ArtifactStudioEnableChecker); ok {
		return chk.IsArtifactStudioEnabled()
	}
	return true
}

// SetArtifactStudio connects a host-managed `*oabridge.Server` (from Desktop Shell)
// and an optional callback invoked whenever an artifact is created or opened in a session.
func (s *Server) SetArtifactStudio(srv *oabridge.Server, onOpened func(sessionID string, res oabridge.OpenResult)) {
	s.studioMu.Lock()
	if s.ownsStudioSrv && s.studioBridge != nil && s.studioBridge != srv {
		_ = s.studioBridge.Close()
	}
	s.studioBridge = srv
	s.ownsStudioSrv = false
	s.onStudioOpened = onOpened
	s.studioMu.Unlock()
}

func studioDeliveryArtifactID(studioType, root string) string {
	t := strings.ToLower(strings.TrimSpace(studioType))
	if t == "" {
		t = "project"
	}
	return "studio:" + t + ":" + filepath.Clean(strings.TrimSpace(root))
}

func marshalWithDeliveryID(v any, deliveryID string) string {
	b, _ := json.Marshal(v)
	if deliveryID == "" || len(b) < 2 || b[0] != '{' {
		return string(b)
	}
	var obj map[string]any
	if json.Unmarshal(b, &obj) != nil || obj == nil {
		return string(b)
	}
	if _, exists := obj["delivery_id"]; !exists {
		obj["delivery_id"] = deliveryID
		if nb, err := json.Marshal(obj); err == nil {
			return string(nb)
		}
	}
	return string(b)
}

func (s *Server) emitStudioOpenedAndDelivery(inv Invocation, bgWorker bool, res oabridge.OpenResult, deliver bool) string {
	if bgWorker || strings.TrimSpace(res.Root) == "" {
		return ""
	}
	var deliveryID string
	if deliver && inv.SessionID != "" {
		typ := strings.ToLower(strings.TrimSpace(res.Type))
		if typ == "" {
			typ = strings.ToLower(strings.TrimSpace(oabridge.DetectType(res.Root)))
		}
		if typ == "" {
			typ = "project"
		}
		title := strings.TrimSpace(res.Title)
		if title == "" {
			title = filepath.Base(res.Root)
		}
		rec := artifact.DeliveryRecord{
			SessionID:  inv.SessionID,
			Role:       "assistant",
			EntryID:    inv.TurnID,
			ToolCallID: inv.ToolCallID,
			Kind:       artifact.DeliveryArtifact,
			ArtifactID: studioDeliveryArtifactID(typ, res.Root),
			Name:       title,
			MIME:       "application/x-agentlite-studio+" + typ,
		}
		if s.artifactSvc != nil {
			if saved, err := s.artifactSvc.RecordDelivery(rec); err == nil {
				rec = saved
			}
		}
		deliveryID = rec.ID
		if s.deliveryHandler != nil {
			s.deliveryHandler(rec)
		}
	}
	s.studioMu.Lock()
	cb := s.onStudioOpened
	s.studioMu.Unlock()
	if cb != nil {
		cb(inv.SessionID, res)
	}
	return deliveryID
}

func (s *Server) ensureStudioBridge() *oabridge.Server {
	s.studioMu.Lock()
	defer s.studioMu.Unlock()
	if s.studioBridge == nil {
		s.studioBridge = oabridge.NewServer(nil, "", nil)
		s.ownsStudioSrv = true
	}
	return s.studioBridge
}

var nonSlugCharsRe = regexp.MustCompile(`[^a-z0-9\p{Han}_-]+`)

func slugifyArtifactFolder(title, artType string) string {
	raw := strings.ToLower(strings.TrimSpace(title))
	raw = nonSlugCharsRe.ReplaceAllString(raw, "-")
	raw = strings.Trim(raw, "-")
	if raw == "" {
		raw = artType + "-studio"
	}
	runes := []rune(raw)
	if len(runes) > 36 {
		raw = string(runes[:36])
	}
	return raw
}

func (s *Server) resolveStudioRoot(ctx context.Context, rawRoot, rawFolder, title, artType string, creating bool) string {
	inv, _ := InvocationFromContext(ctx)
	baseDir := strings.TrimSpace(inv.WorkDir)
	if baseDir == "" && s.memStore != nil {
		baseDir = filepath.Join(s.memStore.Root(), "workspace")
	}
	if baseDir == "" {
		baseDir = "."
	}
	target := strings.TrimSpace(rawRoot)
	if target == "" {
		target = strings.TrimSpace(rawFolder)
	}
	if target == "" {
		if !creating {
			// Auto-pick most recent artifact in workspace if omitted
			if found := oabridge.ScanWorkspaceArtifacts(baseDir); len(found) > 0 {
				return found[0].Root
			}
		}
		target = filepath.Join(baseDir, slugifyArtifactFolder(title, artType))
	} else if !filepath.IsAbs(target) {
		target = filepath.Join(baseDir, target)
	}
	abs, err := filepath.Abs(target)
	if err != nil {
		return filepath.Clean(target)
	}
	return abs
}

type artifactStudioInput struct {
	Action      string               `json:"action" jsonschema:"Operation: create | open | list | write_files | check | delta_check | delta | inspect | generate | install_design_system | upload | db_read | db_write | canvas_summary | canvas_lint | canvas_layout | canvas_briefing | canvas_timeline | sheet_read | sheet_update | sheet_export | slides_export | doc_read | doc_write | doc_suggest | doc_export | comments_read | comments_reply | comments_resolve | share_lan."`
	Type        string               `json:"type,omitempty" jsonschema:"Artifact type for action=create: design | design-system | slides | sheets | canvas | whiteboard | verify | docs."`
	Title       string               `json:"title,omitempty" jsonschema:"Human-readable title for action=create."`
	Root        string               `json:"root,omitempty" jsonschema:"Artifact folder path (absolute or relative to session workspace)."`
	Folder      string               `json:"folder,omitempty" jsonschema:"Alias for root when creating a new subfolder inside workspace."`
	SourceRoot  string               `json:"source_root,omitempty" jsonschema:"Source design-system artifact folder for action=install_design_system."`
	Namespace   string               `json:"namespace,omitempty" jsonschema:"Design system namespace folder under project/ds/<namespace>."`
	Files       map[string]*string   `json:"files,omitempty" jsonschema:"Map of project-relative paths to UTF-8 text (or null to delete) for action=write_files."`
	File        string               `json:"file,omitempty" jsonschema:"Local file path for action=upload, or output path for action=sheet_export / slides_export / doc_export."`
	Group       string               `json:"group,omitempty" jsonschema:"Asset group name when uploading into a design-system (e.g. Logos, Icons)."`
	Path        string               `json:"path,omitempty" jsonschema:"Document path (elements/n1) or collection (elements) for action=db_read."`
	Writes      []oabridge.DbWriteOp `json:"writes,omitempty" jsonschema:"Batch of {op: set|update|delete, path, data?, patch?, ifMatch?} for action=db_write."`
	Payload     map[string]any       `json:"payload,omitempty" jsonschema:"Workbook read/update payload for sheet_read or sheet_update ({kind:'applyEdits', base, edits:[...]})."`
	AtRevision  *int                 `json:"at_revision,omitempty" jsonschema:"Optional workbook revision for sheet_read."`
	Format      string               `json:"format,omitempty" jsonschema:"Export format for sheet_export (xlsx | csv) or doc_export (docx | md | html)."`
	Sheet       string               `json:"sheet,omitempty" jsonschema:"Target sheet name for CSV sheet_export."`
	TabID       string               `json:"tab_id,omitempty" jsonschema:"Target document tab ID for doc_write, doc_suggest, or doc_export (defaults to main on write, or all tabs on export)."`
	TabTitle    string               `json:"tab_title,omitempty" jsonschema:"Human-readable tab title for doc_write (e.g. 正文, 附录)."`
	Content     string               `json:"content,omitempty" jsonschema:"Markdown content to write into the target tab for action=doc_write."`
	Anchor      string               `json:"anchor,omitempty" jsonschema:"Context anchor quote around target text for action=doc_suggest."`
	Original    string               `json:"original,omitempty" jsonschema:"Exact original text span to replace in the tab for action=doc_suggest (or empty to append)."`
	Replacement string               `json:"replacement,omitempty" jsonschema:"Proposed replacement Markdown text for action=doc_suggest."`
	Rationale   string               `json:"rationale,omitempty" jsonschema:"Rationale shown on the Track-Changes suggestion card for action=doc_suggest."`
	ThreadID    string               `json:"thread_id,omitempty" jsonschema:"Comment thread ID for comments_reply or comments_resolve."`
	Text        string               `json:"text,omitempty" jsonschema:"Reply text for comments_reply."`
	Resolve     *bool                `json:"resolve,omitempty" jsonschema:"Whether to resolve (true) or reopen (false) the thread."`
	All         bool                 `json:"all,omitempty" jsonschema:"Include resolved threads in comments_read."`
	Enabled     *bool                `json:"enabled,omitempty" jsonschema:"Enable or disable intranet LAN review for action=share_lan."`
	Role        string               `json:"role,omitempty" jsonschema:"LAN guest permission role for share_lan: commenter (default: view + play prototype + pin/draw comments) | editor (allow co-editing) | viewer (read-only)."`
	ResetToken  bool                 `json:"reset_token,omitempty" jsonschema:"Rotate LAN invite link token and disconnect previous guests."`
	ReaderID    string               `json:"reader_id,omitempty" jsonschema:"Optional reader watermark ID for delta_check / delta (defaults to current session ID)."`
	Scope       string               `json:"scope,omitempty" jsonschema:"Delta slice filter for action=delta: all (default) | comments | files."`
	MarkRead    *bool                `json:"mark_read,omitempty" jsonschema:"Advance watermark on action=delta (default true)."`
	Query       string               `json:"query,omitempty" jsonschema:"Keyword search query for action=inspect."`
	Replace     *bool                `json:"replace,omitempty" jsonschema:"Replace existing canvas elements (default false) for canvas_layout / canvas_briefing / canvas_timeline."`
	AutoFix     *bool                `json:"auto_fix,omitempty" jsonschema:"Automatically group overlapping cards and bind arrow ports on canvas_lint (default true)."`
}

func (s *Server) addArtifactStudioTools() {
	addStudio(s, "artifact_studio",
		"Extension Design & Office Collaborative Studio (`artifact-studio` module, 100% pure-Go zero Node.js). Boundary rule: standard single-file deliverables, code/text diffs, and quick `.md`/`.docx`/`.xlsx`/`.pptx`/`.pdf` reading & PR-style batch review MUST use standard file tools + built-in `artifact_manage` / `artifact_comment` (base native layer, always available). Use `artifact_studio` ONLY for explicit interactive Studio project folders rendered in Workboard's right split pane (and automatically attached as a clickable Studio artifact capsule in the chat message on create/open/write/update) or shared via intranet LAN `/s/<token>` multiplayer co-authoring: `design` (infinite canvas of standard HTML5 `.html` artboards & prototypes), `design-system` (`tokens.json` -> `tokens.css` brand & component kit), `slides` (1920x1080 decks with `.pptx` `slides_export`), `sheets` (Excel-compatible multi-sheet formula workbook backed by `workbook.xlsx`), `canvas` (Velvet freeform infinite canvas with 4-edge/diamond magnetic ports, `canvas_layout`/`canvas_briefing`/`canvas_timeline` & `canvas_lint`), `whiteboard` (`db/elements` infinite SVG board), `verify` (side-by-side design-vs-build acceptance viewer), and `docs` (multi-tab collaborative cloud docs with Track-Changes suggestions & `.docx` export).",
		func(ctx context.Context, in artifactStudioInput) (*mcp.CallToolResult, any, error) {
			if !s.isArtifactStudioEnabled() {
				return fail("%s", StudioDisabledFallbackMessage)
			}
			bridge := s.ensureStudioBridge()
			inv, _ := InvocationFromContext(ctx)
			act := strings.ToLower(strings.TrimSpace(in.Action))
			if act == "" {
				act = "list"
			}
			bgWorker := isBGWorker(ctx)
			if bgWorker {
				switch act {
				case "list", "scan", "check", "delta_check", "inspect", "db_read", "canvas_summary", "sheet_read", "doc_read", "comments_read":
				default:
					return fail("background workers only have read/check access to artifact_studio")
				}
			}

			respond := func(v any) (*mcp.CallToolResult, any, error) {
				b, _ := json.Marshal(v)
				return textResult(string(b), v)
			}
			respondDelivered := func(v any, deliveryID string) (*mcp.CallToolResult, any, error) {
				return textResult(marshalWithDeliveryID(v, deliveryID), v)
			}

			switch act {
			case "create", "open":
				creating := act == "create"
				artType := strings.ToLower(strings.TrimSpace(in.Type))
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, artType, creating)
				res, err := bridge.Open(oabridge.OpenRequest{
					Root:      root,
					Type:      artType,
					Title:     in.Title,
					SessionID: inv.SessionID,
					Create:    creating,
				})
				if err != nil {
					return fail("%v", err)
				}
				delivID := s.emitStudioOpenedAndDelivery(inv, bgWorker, res, true)
				return respondDelivered(res, delivID)

			case "list", "scan":
				openList := bridge.ListOpen()
				wsDir := strings.TrimSpace(inv.WorkDir)
				var detected []oabridge.DetectedArtifact
				if wsDir != "" {
					detected = oabridge.ScanWorkspaceArtifacts(wsDir)
				}
				return respond(map[string]any{
					"open":      openList,
					"workspace": detected,
				})

			case "write_files", "write":
				if len(in.Files) == 0 {
					return fail("files map is required for action=write_files")
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				hashes, err := bridge.WriteProjectFiles(root, in.Files)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if res, oerr := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, res, true)
				}
				return respondDelivered(map[string]any{"ok": true, "root": root, "hashes": hashes}, delivID)

			case "check":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				chk, err := bridge.Check(root)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"root": root, "check": chk})

			case "generate", "generate_tokens":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeDesignSystem, false)
				written, err := bridge.GenerateDesignSystem(root)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, Type: oabridge.TypeDesignSystem, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(map[string]any{"ok": true, "root": root, "generated": written}, delivID)

			case "install_design_system":
				if strings.TrimSpace(in.SourceRoot) == "" {
					return fail("source_root is required for action=install_design_system")
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				srcRoot := s.resolveStudioRoot(ctx, in.SourceRoot, "", "", oabridge.TypeDesignSystem, false)
				if err := oabridge.InstallDesignSystemInto(root, srcRoot, in.Namespace); err != nil {
					return fail("%v", err)
				}
				bridge.NotifyExternalChange(root)
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(map[string]any{"ok": true, "root": root, "source_root": srcRoot, "namespace": in.Namespace}, delivID)

			case "upload":
				if strings.TrimSpace(in.File) == "" {
					return fail("file path is required for action=upload")
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				filePath := strings.TrimSpace(in.File)
				if !filepath.IsAbs(filePath) && strings.TrimSpace(inv.WorkDir) != "" {
					filePath = filepath.Join(inv.WorkDir, filePath)
				}
				up, err := bridge.UploadFile(root, filePath, in.Group)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"upload": up})

			case "db_read":
				dbType := strings.ToLower(strings.TrimSpace(in.Type))
				if dbType == "" {
					dbType = oabridge.TypeWhiteboard
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, dbType, false)
				res, err := bridge.AgentDBRead(root, in.Path)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"root": root, "result": res})

			case "db_write":
				if len(in.Writes) == 0 {
					return fail("writes array is required for action=db_write")
				}
				dbType := strings.ToLower(strings.TrimSpace(in.Type))
				if dbType == "" {
					dbType = oabridge.TypeWhiteboard
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, dbType, false)
				res, err := bridge.AgentDBWrite(root, in.Writes)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, Type: dbType, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(res, delivID)

			case "canvas_summary":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeCanvas, false)
				res, err := bridge.AgentCanvasSummary(root)
				if err != nil {
					return fail("%v", err)
				}
				return respond(res)

			case "canvas_lint":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeCanvas, false)
				autoFix := in.AutoFix == nil || *in.AutoFix
				res, err := bridge.AgentCanvasLint(root, autoFix)
				if err != nil {
					return fail("%v", err)
				}
				return respond(res)

			case "canvas_layout", "canvas_briefing", "canvas_timeline":
				if len(in.Payload) == 0 {
					return fail("payload spec is required for action=%s", act)
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeCanvas, false)
				if oabridge.DetectType(root) == "" {
					if _, oerr := bridge.Open(oabridge.OpenRequest{
						Root:      root,
						Type:      oabridge.TypeCanvas,
						Title:     in.Title,
						SessionID: inv.SessionID,
						Create:    true,
					}); oerr != nil {
						return fail("%v", oerr)
					}
				}
				replace := in.Replace != nil && *in.Replace
				var (
					res map[string]any
					err error
				)
				switch act {
				case "canvas_layout":
					res, err = bridge.AgentCanvasLayout(root, in.Payload, replace)
				case "canvas_briefing":
					res, err = bridge.AgentCanvasBriefing(root, in.Payload, replace)
				case "canvas_timeline":
					res, err = bridge.AgentCanvasTimeline(root, in.Payload, replace)
				}
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(res, delivID)

			case "sheet_read":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeSheets, false)
				var payload any = map[string]any{"kind": "readSheets"}
				if len(in.Payload) > 0 {
					payload = in.Payload
				}
				res, err := bridge.AgentSheetRead(root, payload, in.AtRevision)
				if err != nil {
					return fail("%v", err)
				}
				return respond(res)

			case "sheet_update", "sheet_edit":
				if len(in.Payload) == 0 {
					return fail("payload ({kind:'applyEdits', base, edits:[...]}) is required for action=sheet_update")
				}
				if _, hasKind := in.Payload["kind"]; !hasKind {
					in.Payload["kind"] = "applyEdits"
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeSheets, false)
				res, err := bridge.AgentSheetUpdate(root, in.Payload)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, Type: oabridge.TypeSheets, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(res, delivID)

			case "sheet_export":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeSheets, false)
				outFile := strings.TrimSpace(in.File)
				if outFile != "" && !filepath.IsAbs(outFile) {
					baseDir := strings.TrimSpace(inv.WorkDir)
					if baseDir == "" {
						baseDir = filepath.Dir(root)
					}
					outFile = filepath.Join(baseDir, outFile)
				}
				outPath, err := bridge.AgentSheetExport(root, in.Format, in.Sheet, outFile)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"ok": true, "file": outPath})

			case "slides_export":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeSlides, false)
				outFile := strings.TrimSpace(in.File)
				if outFile != "" && !filepath.IsAbs(outFile) {
					baseDir := strings.TrimSpace(inv.WorkDir)
					if baseDir == "" {
						baseDir = filepath.Dir(root)
					}
					outFile = filepath.Join(baseDir, outFile)
				}
				outPath, err := bridge.AgentSlidesExport(root, outFile)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"ok": true, "root": root, "file": outPath})

			case "doc_read":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeDocs, false)
				res, err := bridge.AgentDocRead(root)
				if err != nil {
					return fail("%v", err)
				}
				return respond(res)

			case "doc_write":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeDocs, false)
				tabID := strings.TrimSpace(in.TabID)
				if tabID == "" && strings.TrimSpace(in.TabTitle) == "" {
					tabID = "main"
				}
				res, err := bridge.AgentDocWrite(root, tabID, in.TabTitle, in.Content)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(res, delivID)

			case "doc_suggest":
				if strings.TrimSpace(in.Original) == "" && strings.TrimSpace(in.Replacement) == "" {
					return fail("original or replacement is required for action=doc_suggest")
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeDocs, false)
				sug, err := bridge.AgentDocSuggest(root, strings.TrimSpace(in.TabID), in.Anchor, in.Original, in.Replacement, in.Rationale)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if openRes, oerr := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); oerr == nil {
					delivID = s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, true)
				}
				return respondDelivered(map[string]any{"ok": true, "root": root, "suggestion": sug}, delivID)

			case "doc_export":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, oabridge.TypeDocs, false)
				outFile := strings.TrimSpace(in.File)
				if outFile != "" && !filepath.IsAbs(outFile) {
					baseDir := strings.TrimSpace(inv.WorkDir)
					if baseDir == "" {
						baseDir = filepath.Dir(root)
					}
					outFile = filepath.Join(baseDir, outFile)
				}
				outPath, err := bridge.AgentDocExport(root, in.Format, strings.TrimSpace(in.TabID), outFile)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"ok": true, "root": root, "file": outPath})

			case "comments_read":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				threads, err := bridge.AgentCommentsRead(root, in.All)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"threads": threads})

			case "comments_reply":
				if strings.TrimSpace(in.ThreadID) == "" || strings.TrimSpace(in.Text) == "" {
					return fail("thread_id and text are required for action=comments_reply")
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				resolve := in.Resolve != nil && *in.Resolve
				t, err := bridge.AgentCommentsReply(root, strings.TrimSpace(in.ThreadID), in.Text, resolve)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"thread": t})

			case "comments_resolve":
				if strings.TrimSpace(in.ThreadID) == "" {
					return fail("thread_id is required for action=comments_resolve")
				}
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				resolved := in.Resolve == nil || *in.Resolve
				t, err := bridge.AgentCommentsResolve(root, strings.TrimSpace(in.ThreadID), resolved)
				if err != nil {
					return fail("%v", err)
				}
				return respond(map[string]any{"thread": t})

			case "share_lan":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				openRes, err := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID})
				if err != nil {
					return fail("%v", err)
				}
				if in.Enabled == nil && in.Role == "" && !in.ResetToken {
					info, err := bridge.GetLANShare(root)
					if err != nil {
						return fail("%v", err)
					}
					return respond(info)
				}
				enabled := true
				if in.Enabled != nil {
					enabled = *in.Enabled
				}
				info, err := bridge.SetLANShare(root, enabled, strings.ToLower(strings.TrimSpace(in.Role)), in.ResetToken)
				if err != nil {
					return fail("%v", err)
				}
				delivID := s.emitStudioOpenedAndDelivery(inv, bgWorker, openRes, enabled)
				return respondDelivered(info, delivID)

			case "delta_check", "beacon":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				if _, err := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); err != nil {
					return fail("%v", err)
				}
				art, ok := bridge.GetByRoot(root)
				if !ok || art == nil {
					return fail("artifact not open at %s", root)
				}
				readerID := strings.TrimSpace(in.ReaderID)
				if readerID == "" {
					readerID = strings.TrimSpace(inv.SessionID)
				}
				if readerID == "" {
					readerID = "default"
				}
				return respond(bridge.CheckStudioChanges(art, readerID))

			case "delta":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				if _, err := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); err != nil {
					return fail("%v", err)
				}
				art, ok := bridge.GetByRoot(root)
				if !ok || art == nil {
					return fail("artifact not open at %s", root)
				}
				readerID := strings.TrimSpace(in.ReaderID)
				if readerID == "" {
					readerID = strings.TrimSpace(inv.SessionID)
				}
				if readerID == "" {
					readerID = "default"
				}
				markRead := in.MarkRead == nil || *in.MarkRead
				return respond(bridge.BuildStudioDelta(art, readerID, in.Scope, markRead))

			case "inspect":
				root := s.resolveStudioRoot(ctx, in.Root, in.Folder, in.Title, in.Type, false)
				if _, err := bridge.Open(oabridge.OpenRequest{Root: root, SessionID: inv.SessionID}); err != nil {
					return fail("%v", err)
				}
				art, ok := bridge.GetByRoot(root)
				if !ok || art == nil {
					return fail("artifact not open at %s", root)
				}
				return respond(bridge.InspectStudio(art, in.Query, true))

			default:
				return fail("unknown artifact_studio action %q", in.Action)
			}
		})
}
