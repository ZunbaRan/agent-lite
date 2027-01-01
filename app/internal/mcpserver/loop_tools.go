package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ==================== AGENT LITE LOOPS CO-PILOT TOOL ====================
//
// `loop_manage` is registered on StudioMCP (deferred via `tool_search("loop_manage")`,
// adding zero bytes to CoreMCP). It enforces strict Go-level permission boundaries:
//   - Background subagents (`isBGWorker(ctx)`) may ONLY execute read-only queries.
//   - Interactive Co-Pilot sessions may create/run Loops and revise Solution drafts
//     or Rubric rules, while applying ChangeSets to project files stays strictly
//     human-triggered in the UI.

// LoopController bridges `loop_manage` to the host's local Loops engine.
type LoopController interface {
	ManageLoopTool(ctx context.Context, op string, args map[string]any, readOnlyGuard bool) (any, error)
}

func (s *Server) SetLoopController(ctrl LoopController) {
	s.loopCtrl = ctrl
}

func (s *Server) addLoopTools() {
	type loopManageIn struct {
		Operation    string   `json:"operation" jsonschema:"Operation: list_packs | list_loops | get_loop | get_insight | create_loop | run_loop | revise_solution | update_rubric | set_semantic_mode | start_solution | repropose."`
		LoopID       string   `json:"loop_id,omitempty" jsonschema:"Target Loop ID."`
		InsightID    string   `json:"insight_id,omitempty" jsonschema:"Target Insight ID."`
		SolutionID   string   `json:"solution_id,omitempty" jsonschema:"Target Solution ID (Option A or B)."`
		ChangeSetID  string   `json:"changeset_id,omitempty" jsonschema:"Target ChangeSet ID for repropose."`
		Prompt       string   `json:"prompt,omitempty" jsonschema:"One-sentence natural language objective for create_loop, or revision summary."`
		Title        string   `json:"title,omitempty" jsonschema:"Optional Loop or Solution title."`
		Summary      string   `json:"summary,omitempty" jsonschema:"Updated Solution summary for revise_solution."`
		SpecMD       string   `json:"spec_md,omitempty" jsonschema:"Updated Markdown specification for revise_solution."`
		DraftContent string   `json:"draft_content,omitempty" jsonschema:"Updated target file draft content for revise_solution."`
		RubricMD     string   `json:"rubric_md,omitempty" jsonschema:"Updated RUBRIC.md content or rule line to append for update_rubric."`
		RubricMode   string   `json:"rubric_mode,omitempty" jsonschema:"Rubric update mode: 'append' (default) appends a rule line; 'replace' replaces full RUBRIC.md."`
		SemanticMode string   `json:"semantic_mode,omitempty" jsonschema:"On-demand Flash semantic extraction mode: 'on' or 'off'."`
		ProjectIDs   []string `json:"project_ids,omitempty" jsonschema:"Project IDs monitored by create_loop (omit or empty for all non-vault accessible projects)."`
	}

	addStudio(s, "loop_manage",
		"Inspect and co-pilot Agent Lite pan-business Loops (cross-project continuous health checks, deterministic metrics, evidence-backed insights, A/B solution drafts, and RUBRIC.md taste rules). Applying changesets to project files is never exposed here and requires human confirmation in the Loops UI.",
		func(ctx context.Context, in loopManageIn) (*mcp.CallToolResult, any, error) {
			if s.loopCtrl == nil {
				return fail("loop_manage is not available in this runtime")
			}
			op := strings.ToLower(strings.TrimSpace(in.Operation))
			if op == "" {
				return fail("operation is required")
			}
			bg := isBGWorker(ctx)
			if bg {
				switch op {
				case "list_packs", "list_loops", "get_loop", "get_insight":
				default:
					return fail("background workers may only invoke read-only loop_manage operations")
				}
			}
			switch op {
			case "approve", "release", "apply_changeset":
				return fail("applying or releasing a ChangeSet requires explicit human confirmation in the Loops UI")
			}

			args := map[string]any{
				"loop_id":       strings.TrimSpace(in.LoopID),
				"insight_id":    strings.TrimSpace(in.InsightID),
				"solution_id":   strings.TrimSpace(in.SolutionID),
				"changeset_id":  strings.TrimSpace(in.ChangeSetID),
				"prompt":        strings.TrimSpace(in.Prompt),
				"title":         strings.TrimSpace(in.Title),
				"summary":       strings.TrimSpace(in.Summary),
				"spec_md":       in.SpecMD,
				"draft_content": in.DraftContent,
				"rubric_md":     in.RubricMD,
				"rubric_mode":   strings.ToLower(strings.TrimSpace(in.RubricMode)),
				"semantic_mode": strings.ToLower(strings.TrimSpace(in.SemanticMode)),
				"project_ids":   in.ProjectIDs,
			}
			out, err := s.loopCtrl.ManageLoopTool(ctx, op, args, bg)
			if err != nil {
				return fail("%v", err)
			}
			b, _ := json.Marshal(out)
			return textResult(string(b), out)
		})
}
