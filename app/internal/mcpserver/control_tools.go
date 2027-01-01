package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EarlySampleItem describes one early sample discovered during a batch task.
type EarlySampleItem struct {
	Title   string `json:"title"`
	Summary string `json:"summary,omitempty"`
	Status  string `json:"status,omitempty"` // "included" | "borderline" | "excluded"
	Reason  string `json:"reason,omitempty"`
}

// AssumptionAlternative describes a one-click steering option for an early review card.
type AssumptionAlternative struct {
	ID               string   `json:"id,omitempty"`
	Label            string   `json:"label"`
	SteerInstruction string   `json:"steer_instruction"`
	AffectedTitles   []string `json:"affected_titles,omitempty"`
}

// EarlySamplesRequest is passed by report_early_samples to publish a non-blocking
// early assumption review sidecar card.
type EarlySamplesRequest struct {
	Criteria     string                  `json:"criteria"`
	Question     string                  `json:"question,omitempty"`
	Samples      []EarlySampleItem       `json:"samples"`
	Alternatives []AssumptionAlternative `json:"alternatives,omitempty"`
}

// EarlySamplesController handles report_early_samples on the host Shell.
type EarlySamplesController interface {
	ReportEarlySamples(ctx context.Context, sessionID string, req EarlySamplesRequest) (string, error)
}

// TakeoverRequest asks the user to take over an interactive step manually.
type TakeoverRequest struct {
	Reason       string `json:"reason"`
	TargetURL    string `json:"target_url,omitempty"`
	AppName      string `json:"app_name,omitempty"`
	Instructions string `json:"instructions,omitempty"`
}

// TakeoverResult is returned once the user hands control back or skips the step.
type TakeoverResult struct {
	Completed    bool      `json:"completed"`
	Skipped      bool      `json:"skipped,omitempty"`
	HandbackNote string    `json:"handback_note,omitempty"`
	ResumedAt    time.Time `json:"resumed_at"`
}

// TakeoverController handles request_takeover on the host Shell.
type TakeoverController interface {
	RequestTakeoverTool(ctx context.Context, sessionID string, req TakeoverRequest) (TakeoverResult, error)
}

// SetEarlySamplesController connects report_early_samples to the host Shell.
func (s *Server) SetEarlySamplesController(ctrl EarlySamplesController) {
	s.earlySamplesCtrl = ctrl
}

// SetTakeoverController connects request_takeover to the host Shell.
func (s *Server) SetTakeoverController(ctrl TakeoverController) {
	s.takeoverCtrl = ctrl
}

var reportEarlySamplesSchema = json.RawMessage(`{"type":"object","required":["criteria","samples"],"properties":{"criteria":{"type":"string"},"question":{"type":"string"},"samples":{"type":"array","items":{"type":"object","properties":{"title":{"type":"string"},"summary":{"type":"string"},"status":{"type":"string"},"reason":{"type":"string"}}}},"alternatives":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"label":{"type":"string"},"steer_instruction":{"type":"string"},"affected_titles":{"type":"array","items":{"type":"string"}}}}}}}`)

var requestTakeoverSchema = json.RawMessage(`{"type":"object","required":["reason"],"properties":{"reason":{"type":"string"},"target_url":{"type":"string"},"app_name":{"type":"string"},"instructions":{"type":"string"}}}`)

func (s *Server) addControlTools() {
	// Registered on StudioMCP + MCP + WorkerMCP (adds 0 bytes to CoreMCP schema budget).
	addRawOn(s, "report_early_samples",
		"Publish active criteria and first 2-3 samples for non-blocking early user correction.",
		reportEarlySamplesSchema,
		func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error) {
			if s.earlySamplesCtrl == nil {
				res, _, _ := fail("report_early_samples is not available in this runtime")
				return res, nil
			}
			var in EarlySamplesRequest
			if err := json.Unmarshal(raw, &in); err != nil {
				res, _, _ := fail("invalid report_early_samples args: %v", err)
				return res, nil
			}
			in.Criteria = strings.TrimSpace(in.Criteria)
			if in.Criteria == "" {
				res, _, _ := fail("criteria is required")
				return res, nil
			}
			if len(in.Samples) == 0 {
				res, _, _ := fail("at least 1 sample is required")
				return res, nil
			}
			inv := s.invocation(ctx)
			msg, err := s.earlySamplesCtrl.ReportEarlySamples(ctx, inv.SessionID, in)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			if strings.TrimSpace(msg) == "" {
				msg = "published early sample review (non-blocking); continue running unless user steers"
			}
			res, _, _ := textResult(msg, map[string]any{"status": "published", "samples": len(in.Samples)})
			return res, nil
		}, s.srv, s.studioSrv, s.workerSrv)

	// Registered on StudioMCP + MCP (adds 0 bytes to CoreMCP schema budget).
	addRawOn(s, "request_takeover",
		"Pause and ask the user to take over a step (login, CAPTCHA, filter, manual UI), then resume.",
		requestTakeoverSchema,
		func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error) {
			if s.takeoverCtrl == nil {
				res, _, _ := fail("request_takeover is not available in this runtime")
				return res, nil
			}
			var in TakeoverRequest
			if err := json.Unmarshal(raw, &in); err != nil {
				res, _, _ := fail("invalid request_takeover args: %v", err)
				return res, nil
			}
			in.Reason = strings.TrimSpace(in.Reason)
			if in.Reason == "" {
				res, _, _ := fail("reason is required")
				return res, nil
			}
			inv := s.invocation(ctx)
			out, err := s.takeoverCtrl.RequestTakeoverTool(ctx, inv.SessionID, in)
			if err != nil {
				res, _, _ := fail("%v", err)
				return res, nil
			}
			b, _ := json.Marshal(out)
			res, _, _ := textResult(string(b), out)
			return res, nil
		}, s.srv, s.studioSrv)
}
