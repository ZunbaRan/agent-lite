package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/artifact"
)

// ==================== AGENT LITE MODULE HARNESS CONTROL ====================
//
// Unified deferred MCP tool (`module_control` on StudioMCP, loaded via
// `tool_search("module_control")`) letting Agent Lite inspect installed
// developer Modules, call ONLY their declared native actions, and open
// module-owned Board pages or module-classified projects — while module code
// and data storage remain strictly tamper-proof.

// ModuleActionInfo describes one declared native action exposed by a Module.
type ModuleActionInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	ParamsHint  string `json:"params_hint,omitempty"`
	ReadOnly    bool   `json:"read_only,omitempty"`
}

// ModuleCategoryInfo describes one project card category contributed by a Module.
type ModuleCategoryInfo struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// ModulePageInfo describes one dedicated Board page owned by a Module.
type ModulePageInfo struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
}

// ModuleSummary is the read-only discovery descriptor returned by list.
type ModuleSummary struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Version     string               `json:"version,omitempty"`
	Description string               `json:"description,omitempty"`
	SkillName   string               `json:"skill_name,omitempty"`
	SkillBrief  string               `json:"skill_brief,omitempty"`
	Categories  []ModuleCategoryInfo `json:"categories,omitempty"`
	Pages       []ModulePageInfo     `json:"pages,omitempty"`
	Actions     []ModuleActionInfo   `json:"actions,omitempty"`
}

// ModuleActionOutput is the structured result returned by a native Module action.
type ModuleActionOutput struct {
	OK      bool           `json:"ok"`
	Message string         `json:"message,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
}

// ModuleController is implemented by Shell to bridge module_control to the live
// Agent Lite Module Harness registry and desktop Console UI.
type ModuleController interface {
	ListModules() []ModuleSummary
	CallModuleAction(ctx context.Context, modID, operation string, payload map[string]any) (ModuleActionOutput, error)
	OpenModulePage(modID, pageID string) error
	OpenModuleProject(projectID string) error
	ModuleSkillPromptSnippet() string
}

// ModuleSkillProvider is an optional interface implemented by ModuleController
// to expose installed module SKILL.md documents directly via `skill_read`
// under the reserved `module:<id>` namespace without overwriting user skills.
type ModuleSkillProvider interface {
	ReadModuleSkill(id string) (skillID string, content string, ok bool)
	ModuleSkillCatalogSection() string
}

// SetModuleController wires the live Shell module harness controller.
func (s *Server) SetModuleController(ctrl ModuleController) {
	s.moduleCtrl = ctrl
}

func (s *Server) addModuleTools() {
	// Registered on StudioMCP (deferred via tool_search("module_control")) so
	// CoreMCP stays strictly under its 11.5KB schema budget.
	type moduleControlIn struct {
		Action    string         `json:"action" jsonschema:"Operation: list | call | open_page | open_project."`
		ModuleID  string         `json:"module_id,omitempty" jsonschema:"Target module ID for call or open_page."`
		Operation string         `json:"operation,omitempty" jsonschema:"Declared native action name for action=call."`
		Payload   map[string]any `json:"payload,omitempty" jsonschema:"JSON arguments object for action=call."`
		PageID    string         `json:"page_id,omitempty" jsonschema:"Target module page ID for action=open_page (defaults to module's first page)."`
		ProjectID string         `json:"project_id,omitempty" jsonschema:"Target project ID for action=open_project."`
	}

	addStudio(s, "module_control",
		"Control installed Agent Lite Modules via their declared native API without touching module code or modules_data/ files. Actions: list (enabled modules, declared actions, pages, bundled skills), call (invoke a declared native module action with payload), open_page (open a module's dedicated Board page), open_project (open a module project workspace).",
		func(ctx context.Context, in moduleControlIn) (*mcp.CallToolResult, any, error) {
			if s.moduleCtrl == nil {
				return fail("module_control is not available in this runtime")
			}
			bgWorker := isBGWorker(ctx)
			switch strings.ToLower(strings.TrimSpace(in.Action)) {
			case "list", "ls":
				mods := s.moduleCtrl.ListModules()
				out := map[string]any{
					"modules": mods,
					"count":   len(mods),
				}
				if snippet := strings.TrimSpace(s.moduleCtrl.ModuleSkillPromptSnippet()); snippet != "" {
					out["skill_prompt"] = snippet
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			case "call", "invoke", "run":
				modID := strings.TrimSpace(in.ModuleID)
				op := strings.TrimSpace(in.Operation)
				if modID == "" || op == "" {
					return fail("module_id and operation are required for action=call")
				}
				if bgWorker {
					allowed := false
					for _, m := range s.moduleCtrl.ListModules() {
						if m.ID != modID {
							continue
						}
						for _, a := range m.Actions {
							if a.Name == op && a.ReadOnly {
								allowed = true
								break
							}
						}
						break
					}
					if !allowed {
						return fail("background workers may only invoke declared read-only module actions")
					}
				}
				inv := s.invocation(ctx)
				payload := in.Payload
				if modID == "readex" && (op == "create" || op == "update") && inv.SessionID != "" {
					nextPayload := make(map[string]any, len(payload)+1)
					for k, v := range payload {
						nextPayload[k] = v
					}
					if _, has := nextPayload["base_session_id"]; !has {
						nextPayload["base_session_id"] = inv.SessionID
					}
					payload = nextPayload
				}
				res, err := s.moduleCtrl.CallModuleAction(ctx, modID, op, payload)
				if err != nil {
					return fail("%v", err)
				}
				var delivID string
				if !bgWorker && modID == "readex" && (op == "create" || op == "update" || op == "open") && inv.SessionID != "" {
					if wsID, wsTitle := extractReadexWorkspaceMeta(res.Data); wsID != "" {
						rec := artifact.DeliveryRecord{
							SessionID:  inv.SessionID,
							Role:       "assistant",
							EntryID:    inv.TurnID,
							ToolCallID: inv.ToolCallID,
							Kind:       artifact.DeliveryArtifact,
							ArtifactID: "readex:" + wsID,
							Name:       wsTitle,
							MIME:       "application/x-agentlite-readex",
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
				}
				return textResult(marshalWithDeliveryID(res, delivID), res)

			case "open_page", "page":
				if bgWorker {
					return fail("background workers cannot open desktop module pages")
				}
				modID := strings.TrimSpace(in.ModuleID)
				pageID := strings.TrimSpace(in.PageID)
				if modID == "" {
					return fail("module_id is required for action=open_page")
				}
				if err := s.moduleCtrl.OpenModulePage(modID, pageID); err != nil {
					return fail("%v", err)
				}
				out := map[string]any{
					"ok":        true,
					"module_id": modID,
					"page_id":   pageID,
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			case "open_project", "project":
				if bgWorker {
					return fail("background workers cannot open desktop module projects")
				}
				projID := strings.TrimSpace(in.ProjectID)
				if projID == "" {
					return fail("project_id is required for action=open_project")
				}
				if err := s.moduleCtrl.OpenModuleProject(projID); err != nil {
					return fail("%v", err)
				}
				out := map[string]any{
					"ok":         true,
					"project_id": projID,
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			default:
				return fail("unknown action %q (use list|call|open_page|open_project)", in.Action)
			}
		})
}

func extractReadexWorkspaceMeta(data map[string]any) (id, title string) {
	if len(data) == 0 {
		return "", ""
	}
	rawWS, ok := data["workspace"]
	if !ok || rawWS == nil {
		return "", ""
	}
	b, err := json.Marshal(rawWS)
	if err != nil {
		return "", ""
	}
	var meta struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	}
	if json.Unmarshal(b, &meta) != nil {
		return "", ""
	}
	return strings.TrimSpace(meta.ID), strings.TrimSpace(meta.Title)
}
