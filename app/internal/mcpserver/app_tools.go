package mcpserver

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/pkg/appkit"
)

// SetAppContainer mounts the unified appkit.Container onto StudioMCP (`app_control`)
// and progressive skill disclosure (`skill_read("app:<id>")`), adding 0 bytes to CoreMCP.
func (s *Server) SetAppContainer(c *appkit.Container) {
	s.appContainer = c
}

// AppContainer returns the mounted *appkit.Container, if configured.
func (s *Server) AppContainer() *appkit.Container {
	return s.appContainer
}

func (s *Server) addAppKitTools() {
	type appControlIn struct {
		Operation  string         `json:"operation" jsonschema:"Operation: list_apps | list_controls | inspect_control | invoke | undo | pin | unpin."`
		AppID      string         `json:"app_id,omitempty" jsonschema:"Optional app ID filter or target app (e.g. timers, todos, invoice-pilot)."`
		ControlURI string         `json:"control_uri,omitempty" jsonschema:"Target control URI (e.g. surface:control:timers:focus-25)."`
		ActionURI  string         `json:"action_uri,omitempty" jsonschema:"Target action URI or action name (e.g. action://timers/start_focus)."`
		Args       map[string]any `json:"args,omitempty" jsonschema:"JSON arguments object for operation=invoke."`
		LedgerID   string         `json:"ledger_id,omitempty" jsonschema:"Optional ledger operation ID for operation=undo (empty undoes latest)."`
	}

	addStudio(s, "app_control",
		"Unified Agent-First AppKit gateway for inspecting registered apps and addressable native controls, invoking declared actions through ActionBus (with session isolation, BGWorker read-only enforcement, HITL confirm, 2s yield, and Undo ledger), and pinning/unpinning micro-controls to the desktop Pin Dock.",
		func(ctx context.Context, in appControlIn) (*mcp.CallToolResult, any, error) {
			if s.appContainer == nil {
				return fail("app_control runtime container is not configured")
			}
			inv := s.invocation(ctx)
			bg := isBGWorker(ctx)
			op := strings.ToLower(strings.TrimSpace(in.Operation))

			switch op {
			case "list_apps", "apps":
				apps := s.appContainer.Apps()
				summaries := make([]map[string]any, 0, len(apps))
				for _, a := range apps {
					summaries = append(summaries, a.SummaryMap())
				}
				out := map[string]any{
					"apps":  summaries,
					"count": len(summaries),
				}
				if cat := strings.TrimSpace(s.appContainer.SkillCatalogSection()); cat != "" {
					out["skill_catalog"] = cat
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			case "list_controls", "controls", "list":
				snaps, err := s.appContainer.ListControls(ctx, in.AppID)
				if err != nil {
					return fail("%v", err)
				}
				out := map[string]any{
					"controls": snaps,
					"count":    len(snaps),
					"pinned":   s.appContainer.PinnedControls(),
				}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			case "inspect_control", "inspect":
				target := strings.TrimSpace(in.ControlURI)
				if target == "" {
					return fail("control_uri is required for operation=inspect_control")
				}
				snap, err := s.appContainer.InspectControl(ctx, target)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(snap)
				return textResult(string(b), snap)

			case "invoke", "call", "dispatch":
				actx := appkit.WithInvocation(ctx, appkit.InvocationMeta{
					SessionID:  inv.SessionID,
					Principal:  "agent",
					IsBGWorker: bg,
					ControlURI: strings.TrimSpace(in.ControlURI),
				})
				rawAction := strings.TrimSpace(in.ActionURI)
				rawCtrl := strings.TrimSpace(in.ControlURI)
				var (
					res appkit.ActionResult
					err error
				)
				switch {
				case rawAction != "":
					if _, _, canon, ok := appkit.ResolveActionURI(in.AppID, rawAction); ok {
						rawAction = canon
					}
					res, err = s.appContainer.Bus().Dispatch(actx, rawAction, in.Args)
				case rawCtrl != "":
					res, err = s.appContainer.Bus().InvokeControl(actx, rawCtrl, in.Args)
				default:
					return fail("provide action_uri or control_uri for operation=invoke")
				}
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(res)
				return textResult(string(b), res)

			case "undo":
				if bg {
					return fail("background workers cannot undo foreground operations")
				}
				entry, err := s.appContainer.Bus().Undo(ctx, in.LedgerID, in.AppID)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(entry)
				return textResult(string(b), entry)

			case "pin":
				if bg {
					return fail("background workers cannot pin controls to the desktop Pin Dock")
				}
				target := strings.TrimSpace(in.ControlURI)
				if target == "" {
					return fail("control_uri is required for operation=pin")
				}
				snap, err := s.appContainer.PinControl(ctx, target)
				if err != nil {
					return fail("%v", err)
				}
				b, _ := json.Marshal(snap)
				return textResult(string(b), snap)

			case "unpin":
				if bg {
					return fail("background workers cannot unpin desktop controls")
				}
				target := strings.TrimSpace(in.ControlURI)
				if target == "" {
					return fail("control_uri is required for operation=unpin")
				}
				if err := s.appContainer.UnpinControl(ctx, target); err != nil {
					return fail("%v", err)
				}
				out := map[string]any{"ok": true, "unpinned": target, "pinned": s.appContainer.PinnedControls()}
				b, _ := json.Marshal(out)
				return textResult(string(b), out)

			default:
				return fail("unknown operation %q (use list_apps|list_controls|inspect_control|invoke|undo|pin|unpin)", in.Operation)
			}
		})
}
