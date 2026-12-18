package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"agentlite/internal/imbridge"
)

// DesktopAXElement describes an Accessibility (AXUIElement) node inside a
// background macOS window without activating or focusing the target app.
type DesktopAXElement struct {
	Ref         string   `json:"ref"`
	Role        string   `json:"role"`
	Title       string   `json:"title,omitempty"`
	Value       string   `json:"value,omitempty"`
	Description string   `json:"description,omitempty"`
	Enabled     bool     `json:"enabled"`
	Focused     bool     `json:"focused,omitempty"`
	Bounds      [4]int   `json:"bounds"` // [x, y, w, h]
	Actions     []string `json:"actions,omitempty"`
}

// DesktopInspectResult holds the semantic AX hierarchy of a target macOS app window.
type DesktopInspectResult struct {
	PID         int                `json:"pid"`
	BundleID    string             `json:"bundle_id"`
	AppName     string             `json:"app_name"`
	WindowTitle string             `json:"window_title,omitempty"`
	WindowRect  [4]int             `json:"window_rect"`
	Elements    []DesktopAXElement `json:"elements"`
}

// DesktopActRequest specifies a single zero-focus-steal action against a target macOS app.
type DesktopActRequest struct {
	App         string   `json:"app"`
	Action      string   `json:"action"` // "ax_press"|"ax_set_value"|"ax_confirm"|"click"|"double_click"|"right_click"|"type_text"|"key_combo"|"scroll"
	Ref         string   `json:"ref,omitempty"`
	X           float64  `json:"x,omitempty"`
	Y           float64  `json:"y,omitempty"`
	CoordSpace  string   `json:"coord_space,omitempty"` // "screenshot1280" | "window"
	ScreenshotW int      `json:"screenshot_w,omitempty"`
	ScreenshotH int      `json:"screenshot_h,omitempty"`
	Text        string   `json:"text,omitempty"`
	Key         string   `json:"key,omitempty"`
	Modifiers   []string `json:"modifiers,omitempty"`
	DeltaX      int      `json:"delta_x,omitempty"`
	DeltaY      int      `json:"delta_y,omitempty"`
}

// DesktopActResult reports the outcome of a zero-focus-steal background desktop action.
type DesktopActResult struct {
	FocusPreserved bool   `json:"focus_preserved"`
	Note           string `json:"note,omitempty"`
	ScreenshotPath string `json:"screenshot_path,omitempty"`
	ScreenshotW    int    `json:"screenshot_w,omitempty"`
	ScreenshotH    int    `json:"screenshot_h,omitempty"`
}

// ComputerUseDriver abstracts zero-focus-steal macOS Accessibility & CGWindow
// operations so mcpserver compiles cleanly with CGO_ENABLED=0 and cross-OS builds.
type ComputerUseDriver interface {
	Inspect(ctx context.Context, app string, maxDepth int) (DesktopInspectResult, error)
	Act(ctx context.Context, req DesktopActRequest) (DesktopActResult, error)
	Screenshot(ctx context.Context, app string) (pngPath string, w int, h int, err error)
}

// SetComputerUseDriver wires the platform zero-focus-steal ComputerUseDriver.
func (s *Server) SetComputerUseDriver(d ComputerUseDriver) {
	s.cuMu.Lock()
	s.cuDriver = d
	if s.cuApproved == nil {
		s.cuApproved = make(map[string]bool)
	}
	s.cuMu.Unlock()
}

type desktopInspectInput struct {
	App      string `json:"app" jsonschema:"target macOS app name or bundle ID (e.g. Notes or com.apple.Notes)"`
	MaxDepth int    `json:"max_depth,omitempty" jsonschema:"optional AX tree depth (default 4, max 12)"`
}

type desktopScreenshotInput struct {
	App string `json:"app" jsonschema:"target macOS app name or bundle ID to screenshot without stealing focus"`
}

func (s *Server) addComputerUseTools() {
	addStudioUI(s, "desktop_inspect", "Inspect a macOS app window's Accessibility (AX) element tree in the background without stealing focus.", s.desktopInspect)
	addStudioUI(s, "desktop_act", "Perform a zero-focus-steal background action on a macOS app (ax_press, ax_set_value, ax_confirm, click, double_click, right_click, type_text, key_combo, scroll); asks the user to confirm on first use per app per session.", s.desktopAct)
	addStudioUI(s, "desktop_screenshot", "Capture a background window screenshot of a macOS app without stealing focus and return its PNG file path and dimensions.", s.desktopScreenshot)
}

func (s *Server) guardComputerUse(ctx context.Context) (ComputerUseDriver, Invocation, string) {
	if isBGWorker(ctx) {
		return nil, Invocation{}, "background workers cannot use desktop computer-use tools"
	}
	if ch, ok := imbridge.RemoteOrigin(ctx); ok {
		return nil, Invocation{}, fmt.Sprintf("remote IM channel (%s) cannot use desktop computer-use tools", ch)
	}
	if rawInv, ok := InvocationFromContext(ctx); ok {
		if strings.TrimSpace(rawInv.RemoteOrigin) != "" {
			return nil, Invocation{}, fmt.Sprintf("remote channel (%s) cannot use desktop computer-use tools", rawInv.RemoteOrigin)
		}
		if isRemoteIMPrincipal(rawInv.Principal) {
			return nil, Invocation{}, fmt.Sprintf("remote principal (%s) cannot use desktop computer-use tools", rawInv.Principal)
		}
	}
	resolved := s.invocation(ctx)
	if strings.TrimSpace(resolved.RemoteOrigin) != "" {
		return nil, Invocation{}, fmt.Sprintf("remote channel (%s) cannot use desktop computer-use tools", resolved.RemoteOrigin)
	}
	if isRemoteIMPrincipal(resolved.Principal) {
		return nil, Invocation{}, fmt.Sprintf("remote principal (%s) cannot use desktop computer-use tools", resolved.Principal)
	}
	if rawInv, ok := InvocationFromContext(ctx); ok && strings.TrimSpace(resolved.SessionID) == "" {
		resolved = rawInv
	}

	s.cuMu.Lock()
	drv := s.cuDriver
	s.cuMu.Unlock()
	if drv == nil {
		return nil, Invocation{}, "desktop computer-use driver is unavailable on this platform"
	}
	return drv, resolved, ""
}

func normalizeDesktopApp(app string) string {
	k := strings.ToLower(strings.TrimSpace(app))
	k = strings.TrimSuffix(k, ".app")
	return strings.TrimSpace(k)
}

func (s *Server) isDesktopAppApproved(sessionID, normApp string) bool {
	s.cuMu.Lock()
	defer s.cuMu.Unlock()
	if s.cuApproved == nil {
		return false
	}
	return s.cuApproved[sessionID+"\x00"+normApp]
}

func (s *Server) markDesktopAppApproved(sessionID, normApp string) {
	s.cuMu.Lock()
	if s.cuApproved == nil {
		s.cuApproved = make(map[string]bool)
	}
	s.cuApproved[sessionID+"\x00"+normApp] = true
	s.cuMu.Unlock()
}

func (s *Server) desktopInspect(ctx context.Context, in desktopInspectInput) (*Result, any, error) {
	drv, _, errMsg := s.guardComputerUse(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	app := strings.TrimSpace(in.App)
	if app == "" {
		return fail("app is required")
	}
	depth := in.MaxDepth
	if depth <= 0 {
		depth = 4
	} else if depth > 12 {
		depth = 12
	}
	res, err := drv.Inspect(ctx, app, depth)
	if err != nil {
		return fail("desktop_inspect failed: %v", err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		return fail("%v", err)
	}
	return textResult(string(b), res)
}

var validDesktopActions = map[string]bool{
	"ax_press":     true,
	"ax_set_value": true,
	"ax_confirm":   true,
	"click":        true,
	"double_click": true,
	"right_click":  true,
	"type_text":    true,
	"key_combo":    true,
	"scroll":       true,
}

func validateDesktopActRequest(req *DesktopActRequest) string {
	req.App = strings.TrimSpace(req.App)
	if req.App == "" {
		return "app is required"
	}
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	if !validDesktopActions[req.Action] {
		return fmt.Sprintf("unsupported desktop_act action %q (valid: ax_press, ax_set_value, ax_confirm, click, double_click, right_click, type_text, key_combo, scroll)", req.Action)
	}
	req.Ref = strings.TrimSpace(req.Ref)
	req.CoordSpace = strings.ToLower(strings.TrimSpace(req.CoordSpace))
	if req.CoordSpace != "" && req.CoordSpace != "screenshot1280" && req.CoordSpace != "window" {
		return fmt.Sprintf("invalid coord_space %q (expected screenshot1280 or window)", req.CoordSpace)
	}
	switch req.Action {
	case "ax_press", "ax_set_value", "ax_confirm":
		if req.Ref == "" {
			return fmt.Sprintf("%s requires ref from desktop_inspect", req.Action)
		}
	case "type_text":
		if req.Text == "" {
			return "type_text requires non-empty text"
		}
	case "key_combo":
		req.Key = strings.TrimSpace(req.Key)
		if req.Key == "" {
			return "key_combo requires key"
		}
	case "scroll":
		if req.DeltaX == 0 && req.DeltaY == 0 {
			return "scroll requires non-zero delta_x or delta_y"
		}
	}
	return ""
}

func (s *Server) desktopAct(ctx context.Context, req DesktopActRequest) (*Result, any, error) {
	drv, inv, errMsg := s.guardComputerUse(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	if vErr := validateDesktopActRequest(&req); vErr != "" {
		return fail("%s", vErr)
	}

	normApp := normalizeDesktopApp(req.App)
	sessKey := strings.TrimSpace(inv.SessionID)
	if !s.isDesktopAppApproved(sessKey, normApp) {
		if s.UI == nil {
			return fail("desktop confirmation UI is unavailable; desktop_act cannot bypass user confirmation")
		}
		summary := req.Action
		if req.Ref != "" {
			summary += " (" + req.Ref + ")"
		}
		approved := s.confirm(ctx, ConfirmRequest{
			Title: fmt.Sprintf("允许 Agent 在后台操作应用「%s」（零抢焦点模式）？", req.App),
			Items: []string{
				fmt.Sprintf("目标应用：%s", req.App),
				fmt.Sprintf("请求动作：%s", summary),
			},
			Verb:   "允许后台操作",
			Detail: "确认后仅在当前会话内授权后台无抢焦点操作该应用。",
		})
		if !approved {
			return textResult("rejected by user", map[string]any{"rejected": true, "app": req.App})
		}
		s.markDesktopAppApproved(sessKey, normApp)
	}

	res, err := drv.Act(ctx, req)
	if err != nil {
		return fail("desktop_act failed: %v", err)
	}
	b, err := json.Marshal(res)
	if err != nil {
		return fail("%v", err)
	}
	return textResult(string(b), res)
}

func (s *Server) desktopScreenshot(ctx context.Context, in desktopScreenshotInput) (*Result, any, error) {
	drv, _, errMsg := s.guardComputerUse(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	app := strings.TrimSpace(in.App)
	if app == "" {
		return fail("app is required")
	}
	pngPath, w, h, err := drv.Screenshot(ctx, app)
	if err != nil {
		return fail("desktop_screenshot failed: %v", err)
	}
	out := map[string]any{
		"app":             app,
		"screenshot_path": pngPath,
		"width":           w,
		"height":          h,
	}
	b, _ := json.Marshal(out)
	return textResult(string(b), out)
}
