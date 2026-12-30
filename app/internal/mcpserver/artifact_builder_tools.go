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
	"agentlite/internal/modules"
	"agentlite/internal/modules/appbuilder"
	"agentlite/internal/pbhost"
)

// ArtifactBuilderDisabledFallbackMessage is returned when `artifact_builder` is called
// while the `artifacts-builder` built-in module is explicitly disabled by the user.
const ArtifactBuilderDisabledFallbackMessage = "artifacts-builder (Artifacts Builder) 模块当前已停用；请在「设置 → 开发者」中启用「Artifacts Builder」，或改用内置 artifact_manage / artifact_studio。"

// ArtifactBuilderEnableChecker is optionally implemented by ModuleController (Shell)
// to report whether the `artifacts-builder` module is currently enabled.
type ArtifactBuilderEnableChecker interface {
	IsArtifactBuilderEnabled() bool
}

var mcpServerBuilderEnabled sync.Map // map[*Server]func() bool

// SetArtifactBuilderEnabled wires an explicit enable/disable predicate for `artifact_builder`.
func (s *Server) SetArtifactBuilderEnabled(fn func() bool) {
	if s == nil {
		return
	}
	if fn == nil {
		mcpServerBuilderEnabled.Delete(s)
		return
	}
	mcpServerBuilderEnabled.Store(s, fn)
}

func (s *Server) isArtifactBuilderEnabled() bool {
	if s == nil {
		return false
	}
	if v, ok := mcpServerBuilderEnabled.Load(s); ok {
		if fn, ok := v.(func() bool); ok && fn != nil {
			return fn()
		}
	}
	if chk, ok := s.moduleCtrl.(ArtifactBuilderEnableChecker); ok {
		return chk.IsArtifactBuilderEnabled()
	}
	return true
}

// SetArtifactBuilderProvider wires a lazy host-managed `*appbuilder.Server` provider
// along with a callback invoked whenever a Builder micro-app is created or opened in a session.
func (s *Server) SetArtifactBuilderProvider(provider func() *appbuilder.Server, onOpened func(sessionID string, res appbuilder.OpenAppResult)) {
	s.builderMu.Lock()
	if s.ownsBuilderSrv && s.builderBridge != nil {
		_ = s.builderBridge.Close()
		s.builderBridge = nil
		s.ownsBuilderSrv = false
	}
	if s.ownsBuilderArt != nil {
		_ = s.ownsBuilderArt.Close()
		s.ownsBuilderArt = nil
	}
	s.builderProvider = provider
	s.onBuilderOpened = onOpened
	s.builderMu.Unlock()
}

func (s *Server) resolveArtifactBuilderServer() (*appbuilder.Server, error) {
	s.builderMu.Lock()
	provider := s.builderProvider
	bridge := s.builderBridge
	s.builderMu.Unlock()

	if provider != nil {
		if srv := provider(); srv != nil {
			return srv, nil
		}
	}
	if bridge != nil {
		return bridge, nil
	}

	s.builderMu.Lock()
	defer s.builderMu.Unlock()
	if s.builderBridge != nil {
		return s.builderBridge, nil
	}

	baseDir := ""
	if s.memStore != nil {
		baseDir = filepath.Join(s.memStore.Root(), "appbuilder")
	} else {
		tmp, err := os.MkdirTemp("", "agentlite-appbuilder-mcp-*")
		if err != nil {
			return nil, err
		}
		baseDir = tmp
	}

	artSvc := s.artifactSvc
	if artSvc == nil {
		opened, err := artifact.Open(filepath.Join(baseDir, "artifacts"))
		if err != nil {
			return nil, err
		}
		s.ownsBuilderArt = opened
		artSvc = opened
	}

	var pb *pbhost.Host
	if s.pb != nil {
		pb = s.pb
	}
	srv, err := appbuilder.NewServer(appbuilder.ServerConfig{
		ArtifactService: artSvc,
		PBHost:          pb,
		DataDir:         baseDir,
	})
	if err != nil {
		return nil, err
	}
	s.builderBridge = srv
	s.ownsBuilderSrv = true
	return srv, nil
}

type artifactBuilderInput struct {
	Action             string                      `json:"action" jsonschema:"Operation: create | update | open | read | list | versions | diff | restore | db_read | db_write | db_inspect | trace | comments_read | comments_reply | comments_resolve | share_lan | promote_module."`
	ArtifactID         string                      `json:"artifact_id,omitempty" jsonschema:"Target Builder micro-app artifact_id (required for update; optional for open/read/db_* where latest session app is auto-selected if omitted)."`
	RevisionID         string                      `json:"revision_id,omitempty" jsonschema:"Target revision_id for open, read, or restore."`
	ExpectedRevisionID string                      `json:"expected_revision_id,omitempty" jsonschema:"Optional optimistic head revision guard for update."`
	FromRevisionID     string                      `json:"from_revision_id,omitempty" jsonschema:"Base revision_id for action=diff (defaults to parent revision)."`
	ToRevisionID       string                      `json:"to_revision_id,omitempty" jsonschema:"Target revision_id for action=diff (defaults to head revision)."`
	Title              string                      `json:"title,omitempty" jsonschema:"Human-readable micro-app title for create/update."`
	AppID              string                      `json:"app_id,omitempty" jsonschema:"Stable slug identifier (e.g. 'case-budget-tracker')."`
	DataSpaceID        string                      `json:"data_space_id,omitempty" jsonschema:"Explicit SQLite data_space_id (preserved automatically across updates & rollbacks so code changes never wipe user data)."`
	Entry              string                      `json:"entry,omitempty" jsonschema:"Entry TSX/JSX module path inside files (defaults to 'App.tsx')."`
	Code               string                      `json:"code,omitempty" jsonschema:"Single-file shorthand for App.tsx source code when files is omitted."`
	Files              map[string]string           `json:"files,omitempty" jsonschema:"Multi-file virtual bundle map of relative file paths (e.g. 'App.tsx', 'components/Chart.tsx', 'styles.css') to UTF-8 source text."`
	Collections        []pbhost.CollectionSpec     `json:"collections,omitempty" jsonschema:"Optional declarative SQLite collection schemas."`
	Controls           []modules.ControlSpec       `json:"controls,omitempty" jsonschema:"Optional detachable native .almod v3 desktop KPI/button controls exported on promote_module."`
	Provenance         []appbuilder.ProvenanceSource `json:"provenance,omitempty" jsonschema:"Optional data-lineage provenance sources (e.g. imported .xlsx/.docx range) displayed in the Trace tab."`
	AllowLLM           bool                        `json:"allow_llm,omitempty" jsonschema:"Allow the micro-app to invoke host llm.complete() (TierFast, tool-free, rate-limited)."`
	Note               string                      `json:"note,omitempty" jsonschema:"Short revision commit summary for create/update."`

	// Reactive SQLite db_read / db_write parameters
	Collection string                   `json:"collection,omitempty" jsonschema:"SQLite collection name for db_read."`
	ID         string                   `json:"id,omitempty" jsonschema:"Optional single record ID for db_read."`
	Where      []appbuilder.WhereClause `json:"where,omitempty" jsonschema:"Structured filter predicates [{field, op, value}] for db_read (op: == | != | > | >= | < | <= | in | contains)."`
	Filter     map[string]any           `json:"filter,omitempty" jsonschema:"Equality filter map shorthand for db_read."`
	OrderBy    string                   `json:"order_by,omitempty" jsonschema:"Sort field for db_read (e.g. 'amount' or '-createdAt')."`
	Direction  string                   `json:"direction,omitempty" jsonschema:"Sort direction for db_read: asc | desc."`
	Limit      int                      `json:"limit,omitempty" jsonschema:"Maximum rows to return for db_read."`
	Offset     int                      `json:"offset,omitempty" jsonschema:"Pagination offset for db_read."`
	KVKey      string                   `json:"kv_key,omitempty" jsonschema:"Read a single KV key in the app's DataSpace on db_read."`
	Writes     []appbuilder.WriteOp     `json:"writes,omitempty" jsonschema:"Atomic batch of SQLite mutations for db_write: [{op: create|set|update|delete|kv_set|kv_delete, collection, id, data, key, value}]."`

	// Comments & LAN sharing
	Query      string `json:"query,omitempty" jsonschema:"Search filter for action=list."`
	ThreadID   string `json:"thread_id,omitempty" jsonschema:"Target anchored comment thread ID for action=comments_reply or comments_resolve (optional on comments_reply; defaults to latest open thread)."`
	Text       string `json:"text,omitempty" jsonschema:"Reply text for action=comments_reply."`
	Resolve    *bool  `json:"resolve,omitempty" jsonschema:"Mark thread resolved (true) or reopened (false) on comments_reply / comments_resolve."`
	All        *bool  `json:"all,omitempty" jsonschema:"Include resolved threads in action=comments_read (defaults to true)."`
	Enabled    *bool  `json:"enabled,omitempty" jsonschema:"Enable (true, default) or disable (false) intranet LAN sharing for action=share_lan."`
	Role       string `json:"role,omitempty" jsonschema:"LAN guest role for share_lan: editor (default: interactive data read/write + anchored @Agent comments) | commenter (read-only data + anchored @Agent comments) | viewer (strict read-only)."`
	ResetToken bool   `json:"reset_token,omitempty" jsonschema:"Rotate LAN share token on share_lan."`
}

func (s *Server) resolveTargetBuilderArtifactID(srv *appbuilder.Server, sessionID, explicitID string) (string, error) {
	id := strings.TrimSpace(explicitID)
	if id != "" {
		return id, nil
	}
	if sessionID != "" {
		if list, err := srv.ListArtifacts(sessionID, "", ""); err == nil && len(list) > 0 {
			return list[0].ID, nil
		}
	}
	if openList := srv.ListOpen(); len(openList) > 0 {
		return openList[0].ArtifactID, nil
	}
	if list, err := srv.ListArtifacts("", "", ""); err == nil && len(list) > 0 {
		return list[0].ID, nil
	}
	return "", artifact.ErrNotFound
}

func (s *Server) addArtifactBuilderTools() {
	addStudio(s, "artifact_builder",
		"100% Offline Pure-Go Full-Stack Micro-Application Builder (`artifacts-builder` module). Compiles single- or multi-file React 18 TSX/JSX/CSS apps in-memory via Go esbuild (zero CDN, zero Node.js) with offline ESM packages (`react`, `react-dom/client`, `twind`, `lucide-react`, `recharts`, `three`, `d3`, `mermaid`, `@builder/sdk`), isolated reactive SQLite `data_space_id` (`db.collection`, `writeBatch`, optimistic `runTransaction`, `FieldValue`, SSE `onSnapshot`, `storage`, binary `blobs`, controlled sub-Artifact `embed.render()`), Developer Viewer Shell (`Preview`, `Source & Diff`, `Graphical DB Browser`, `Trace & Provenance`, `LAN /s/<token> Review`), and 1-click `.almod v3` desktop module promotion (`promote_module`). Read skill `artifacts-builder` via `skill_read` when building complex full-stack apps.",
		func(ctx context.Context, in artifactBuilderInput) (*mcp.CallToolResult, any, error) {
			if !s.isArtifactBuilderEnabled() {
				return fail("%s", ArtifactBuilderDisabledFallbackMessage)
			}
			srv, err := s.resolveArtifactBuilderServer()
			if err != nil {
				return fail("artifact_builder runtime unavailable: %v", err)
			}
			inv := s.invocation(ctx)
			act := strings.ToLower(strings.TrimSpace(in.Action))
			if act == "" {
				act = "list"
			}
			bgWorker := isBGWorker(ctx)
			if bgWorker {
				switch act {
				case "list", "read", "versions", "diff", "db_read", "db_inspect", "trace", "comments_read":
				default:
					return fail("background workers only have read/inspect access to artifact_builder")
				}
			}

			respond := func(v any) (*mcp.CallToolResult, any, error) {
				b, _ := json.Marshal(v)
				return textResult(string(b), v)
			}

			var projID string
			if s.memoryTarget != nil && inv.SessionID != "" {
				if _, pInfo := s.memoryTarget(inv.SessionID); pInfo.ID != "" {
					projID = pInfo.ID
				}
			}

			switch act {
			case "create", "update":
				artID := strings.TrimSpace(in.ArtifactID)
				if act == "update" && artID == "" {
					resolved, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, "")
					if rerr != nil {
						return fail("artifact_id is required for action=update")
					}
					artID = resolved
				}
				if act == "create" {
					artID = ""
				}
				files := make(map[string]string, len(in.Files)+1)
				for k, v := range in.Files {
					files[k] = v
				}
				if len(files) == 0 && strings.TrimSpace(in.Code) != "" {
					entry := strings.TrimSpace(in.Entry)
					if entry == "" {
						entry = "App.tsx"
					}
					files[entry] = in.Code
				}
				// On update, if caller passed partial files or only metadata, merge onto existing bundle files!
				if act == "update" && artID != "" {
					if prevBundle, _, berr := srv.BundleForArtifact(artID, ""); berr == nil {
						merged := make(map[string]string, len(prevBundle.Files)+len(files))
						for k, v := range prevBundle.Files {
							merged[k] = v
						}
						for k, v := range files {
							if v == "" {
								delete(merged, k)
							} else {
								merged[k] = v
							}
						}
						files = merged
						if in.Title == "" {
							in.Title = prevBundle.Title
						}
						if in.AppID == "" {
							in.AppID = prevBundle.AppID
						}
						if in.Entry == "" {
							in.Entry = prevBundle.Entry
						}
						if len(in.Collections) == 0 {
							in.Collections = prevBundle.Collections
						}
						if len(in.Controls) == 0 {
							in.Controls = prevBundle.Controls
						}
						if len(in.Provenance) == 0 {
							in.Provenance = prevBundle.Provenance
						}
						if !in.AllowLLM && prevBundle.Permissions.AllowLLM {
							in.AllowLLM = true
						}
					}
				}

				res, comp, cerr := srv.CreateOrUpdate(ctx, appbuilder.CreateOrUpdateInput{
					ArtifactID:         artID,
					ExpectedRevisionID: strings.TrimSpace(in.ExpectedRevisionID),
					SessionID:          inv.SessionID,
					ProjectID:          projID,
					SourceEntryID:      inv.TurnID,
					Author:             "assistant",
					Note:               strings.TrimSpace(in.Note),
					Bundle: appbuilder.SourceBundle{
						AppID:       strings.TrimSpace(in.AppID),
						Title:       strings.TrimSpace(in.Title),
						DataSpaceID: strings.TrimSpace(in.DataSpaceID),
						Entry:       strings.TrimSpace(in.Entry),
						Files:       files,
						Collections: in.Collections,
						Controls:    in.Controls,
						Provenance:  in.Provenance,
						Permissions: appbuilder.RestrictedPermissions{
							AllowLLM: in.AllowLLM,
						},
					},
				})
				if cerr != nil {
					if comp != nil && len(comp.Errors) > 0 {
						diagPayload, _ := json.Marshal(map[string]any{
							"ok":      false,
							"error":   "TSX compilation failed; fix the reported line(s) and retry",
							"summary": comp.FormatErrors(),
							"errors":  comp.Errors,
						})
						return &mcp.CallToolResult{
							IsError: true,
							Content: []mcp.Content{&mcp.TextContent{Text: string(diagPayload)}},
						}, nil, nil
					}
					return fail("%v", cerr)
				}

				var delivID string
				if !bgWorker {
					if inv.SessionID != "" {
						rec := artifact.DeliveryRecord{
							SessionID:  inv.SessionID,
							Role:       "assistant",
							EntryID:    inv.TurnID,
							ToolCallID: inv.ToolCallID,
							Kind:       artifact.DeliveryArtifact,
							ArtifactID: res.ArtifactID,
							RevisionID: res.RevisionID,
							Name:       res.Title,
							MIME:       appbuilder.BundleMIME,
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
					s.builderMu.Lock()
					cb := s.onBuilderOpened
					s.builderMu.Unlock()
					if cb != nil {
						cb(inv.SessionID, res)
					} else if s.artifactOpener != nil && inv.SessionID != "" {
						s.artifactOpener(inv.SessionID, res.ArtifactID, res.RevisionID, "preview")
					}
				}
				return textResult(marshalWithDeliveryID(res, delivID), res)

			case "open":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				res, oerr := srv.Open(ctx, artID, strings.TrimSpace(in.RevisionID))
				if oerr != nil {
					return fail("%v", oerr)
				}
				var delivID string
				if !bgWorker {
					if inv.SessionID != "" {
						rec := artifact.DeliveryRecord{
							SessionID:  inv.SessionID,
							Role:       "assistant",
							EntryID:    inv.TurnID,
							ToolCallID: inv.ToolCallID,
							Kind:       artifact.DeliveryArtifact,
							ArtifactID: res.ArtifactID,
							RevisionID: res.RevisionID,
							Name:       res.Title,
							MIME:       appbuilder.BundleMIME,
						}
						if s.artifactSvc != nil {
							if saved, dErr := s.artifactSvc.RecordDelivery(rec); dErr == nil {
								rec = saved
							}
						}
						delivID = rec.ID
						if s.deliveryHandler != nil {
							s.deliveryHandler(rec)
						}
					}
					s.builderMu.Lock()
					cb := s.onBuilderOpened
					s.builderMu.Unlock()
					if cb != nil {
						cb(inv.SessionID, res)
					}
				}
				return textResult(marshalWithDeliveryID(res, delivID), res)

			case "read":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				bundle, art, berr := srv.BundleForArtifact(artID, strings.TrimSpace(in.RevisionID))
				if berr != nil {
					return fail("%v", berr)
				}
				return respond(map[string]any{
					"artifact_id":      art.ID,
					"head_revision_id": art.HeadRevisionID,
					"title":            art.Title,
					"bundle":           bundle,
				})

			case "list", "ls":
				arts, _ := srv.ListArtifacts(inv.SessionID, projID, in.Query)
				if len(arts) == 0 && inv.SessionID != "" {
					arts, _ = srv.ListArtifacts("", projID, in.Query)
				}
				items := make([]map[string]any, 0, len(arts))
				for _, a := range arts {
					items = append(items, map[string]any{
						"artifact_id":      a.ID,
						"title":            a.Title,
						"head_revision_id": a.HeadRevisionID,
						"session_id":       a.SessionID,
						"updated_at":       a.UpdatedAt,
					})
				}
				return respond(map[string]any{
					"open":      srv.ListOpen(),
					"artifacts": items,
				})

			case "versions":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				revs, verr := srv.Versions(artID)
				if verr != nil {
					return fail("%v", verr)
				}
				return respond(map[string]any{"artifact_id": artID, "revisions": revs})

			case "diff":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				fromRev := strings.TrimSpace(in.FromRevisionID)
				toRev := strings.TrimSpace(in.ToRevisionID)
				if fromRev == "" || toRev == "" {
					revs, verr := srv.Versions(artID)
					if verr != nil || len(revs) == 0 {
						return fail("no revisions available for diff")
					}
					if toRev == "" {
						toRev = revs[0].ID
					}
					if fromRev == "" {
						if len(revs) >= 2 {
							fromRev = revs[1].ID
						} else {
							fromRev = revs[0].ID
						}
					}
				}
				diffTxt, derr := srv.DiffHumanReadable(artID, fromRev, toRev)
				if derr != nil {
					return fail("%v", derr)
				}
				return respond(map[string]any{
					"artifact_id":      artID,
					"from_revision_id": fromRev,
					"to_revision_id":   toRev,
					"diff":             diffTxt,
				})

			case "restore":
				if strings.TrimSpace(in.RevisionID) == "" {
					return fail("revision_id is required for action=restore")
				}
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				res, err := srv.RestoreRevision(ctx, artID, in.RevisionID)
				if err != nil {
					return fail("%v", err)
				}
				s.builderMu.Lock()
				cb := s.onBuilderOpened
				s.builderMu.Unlock()
				if cb != nil {
					cb(inv.SessionID, res)
				}
				return respond(res)

			case "db_inspect":
				dsID := strings.TrimSpace(in.DataSpaceID)
				if dsID == "" {
					artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
					if rerr != nil {
						return fail("micro-app or data_space_id required: %v", rerr)
					}
					bundle, _, berr := srv.BundleForArtifact(artID, "")
					if berr != nil {
						return fail("%v", berr)
					}
					dsID = bundle.DataSpaceID
				}
				ds := srv.DataSpace(dsID)
				cols, kv, ierr := ds.InspectCollections(ctx)
				if ierr != nil {
					return fail("%v", ierr)
				}
				return respond(map[string]any{
					"data_space_id": dsID,
					"collections":   cols,
					"kv":            kv,
				})

			case "db_read":
				dsID := strings.TrimSpace(in.DataSpaceID)
				if dsID == "" {
					artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
					if rerr != nil {
						return fail("micro-app or data_space_id required: %v", rerr)
					}
					bundle, _, berr := srv.BundleForArtifact(artID, "")
					if berr != nil {
						return fail("%v", berr)
					}
					dsID = bundle.DataSpaceID
				}
				ds := srv.DataSpace(dsID)
				if strings.TrimSpace(in.KVKey) != "" {
					raw, etag, found, kerr := ds.KVGet(ctx, strings.TrimSpace(in.KVKey))
					if kerr != nil {
						return fail("%v", kerr)
					}
					var val any
					if found {
						_ = json.Unmarshal(raw, &val)
					}
					return respond(map[string]any{"data_space_id": dsID, "key": in.KVKey, "found": found, "value": val, "etag": etag})
				}
				if strings.TrimSpace(in.Collection) == "" {
					cols, kv, ierr := ds.InspectCollections(ctx)
					if ierr != nil {
						return fail("%v", ierr)
					}
					return respond(map[string]any{"data_space_id": dsID, "collections": cols, "kv": kv})
				}
				if strings.TrimSpace(in.ID) != "" {
					rec, etag, found, gerr := ds.Get(ctx, in.Collection, in.ID)
					if gerr != nil {
						return fail("%v", gerr)
					}
					return respond(map[string]any{"data_space_id": dsID, "found": found, "record": rec, "etag": etag})
				}
				rows, qerr := ds.Query(ctx, appbuilder.QueryRequest{
					Collection: in.Collection,
					Where:      in.Where,
					Filter:     in.Filter,
					OrderBy:    in.OrderBy,
					Direction:  in.Direction,
					Limit:      in.Limit,
					Offset:     in.Offset,
				})
				if qerr != nil {
					return fail("%v", qerr)
				}
				return respond(map[string]any{"data_space_id": dsID, "collection": in.Collection, "count": len(rows), "records": rows})

			case "db_write":
				if len(in.Writes) == 0 {
					return fail("writes array is required for action=db_write")
				}
				dsID := strings.TrimSpace(in.DataSpaceID)
				if dsID == "" {
					artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
					if rerr != nil {
						return fail("micro-app or data_space_id required: %v", rerr)
					}
					bundle, _, berr := srv.BundleForArtifact(artID, "")
					if berr != nil {
						return fail("%v", berr)
					}
					dsID = bundle.DataSpaceID
				}
				ds := srv.DataSpace(dsID)
				results, werr := ds.ExecuteBatch(ctx, in.Writes)
				if werr != nil {
					return fail("%v", werr)
				}
				return respond(map[string]any{"data_space_id": dsID, "results": results})

			case "trace":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				events, prov, terr := srv.TraceEvents(artID)
				if terr != nil {
					return fail("%v", terr)
				}
				return respond(map[string]any{
					"artifact_id": artID,
					"provenance":  prov,
					"events":      events,
				})

			case "comments_read":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				incAll := true
				if in.All != nil {
					incAll = *in.All
				}
				threads, terr := srv.CommentThreads(artID, incAll)
				if terr != nil {
					return fail("%v", terr)
				}
				cmts, _ := srv.Comments(artID)
				return respond(map[string]any{
					"artifact_id": artID,
					"threads":     threads,
					"comments":    cmts,
				})

			case "comments_reply":
				if strings.TrimSpace(in.Text) == "" {
					return fail("text is required for action=comments_reply")
				}
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				th, cerr := srv.ReplyCommentThread(artID, in.ThreadID, "Agent", in.Text, in.Resolve)
				if cerr != nil {
					return fail("%v", cerr)
				}
				var lastMsg appbuilder.CommentMessage
				if len(th.Messages) > 0 {
					lastMsg = th.Messages[len(th.Messages)-1]
				}
				return respond(map[string]any{
					"artifact_id": artID,
					"thread":      th,
					"comment": map[string]any{
						"id":        lastMsg.ID,
						"thread_id": th.ID,
						"author":    lastMsg.Author.Name,
						"text":      lastMsg.Text,
					},
				})

			case "comments_resolve":
				if strings.TrimSpace(in.ThreadID) == "" {
					return fail("thread_id is required for action=comments_resolve")
				}
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				resolved := true
				if in.Resolve != nil {
					resolved = *in.Resolve
				}
				th, cerr := srv.SetCommentThreadResolved(artID, in.ThreadID, resolved, "Agent")
				if cerr != nil {
					return fail("%v", cerr)
				}
				return respond(map[string]any{
					"artifact_id": artID,
					"thread":      th,
				})

			case "share_lan":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				enabled := true
				if in.Enabled != nil {
					enabled = *in.Enabled
				}
				lanURL, serr := srv.EnableLANShare(artID, enabled, in.Role, in.ResetToken)
				if serr != nil {
					return fail("%v", serr)
				}
				st, _ := srv.GetLANShare(artID)
				return respond(map[string]any{
					"artifact_id": artID,
					"enabled":     enabled,
					"lan_url":     lanURL,
					"share":       st,
				})

			case "promote_module":
				artID, rerr := s.resolveTargetBuilderArtifactID(srv, inv.SessionID, in.ArtifactID)
				if rerr != nil {
					return fail("micro-app not found: %v", rerr)
				}
				res, perr := srv.PromoteToModule(ctx, artID)
				if perr != nil {
					return fail("%v", perr)
				}
				return respond(res)

			default:
				return fail("unsupported artifact_builder action %q", act)
			}
		},
	)
}
