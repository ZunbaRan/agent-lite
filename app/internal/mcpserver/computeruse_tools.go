package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"agentlite/internal/imbridge"
	"agentlite/internal/macos"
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
	SnapshotID  string             `json:"snapshot_id,omitempty"`
	Elements    []DesktopAXElement `json:"elements"`
	// Diff is set when the caller asked for one. Elements is empty when
	// Diff.Full is false.
	Diff *DesktopAXDiff `json:"diff,omitempty"`
}

// DesktopAXDiff is what changed since the session's previous inspection of the
// same app at the same depth. A ref in neither Changed nor RemovedRefs is still
// valid and unchanged.
type DesktopAXDiff struct {
	BaseSnapshotID string             `json:"base_snapshot_id,omitempty"`
	Changed        []DesktopAXElement `json:"changed,omitempty"` // new or modified
	RemovedRefs    []string           `json:"removed_refs,omitempty"`
	UnchangedCount int                `json:"unchanged_count"`
	Full           bool               `json:"full"` // no usable base: Elements holds the whole tree
}

// DesktopActRequest specifies a single zero-focus-steal action against a target macOS app.
type DesktopActRequest struct {
	App         string   `json:"app"`
	Action      string   `json:"action"` // "ax_press"|"ax_set_value"|"ax_confirm"|"click"|"double_click"|"right_click"|"type_text"|"key_combo"|"scroll"|"desktop_guide"
	Ref         string   `json:"ref,omitempty"`
	X           float64  `json:"x,omitempty"`
	Y           float64  `json:"y,omitempty"`
	W           float64  `json:"w,omitempty"`
	H           float64  `json:"h,omitempty"`
	CoordSpace  string   `json:"coord_space,omitempty"` // "screenshot1280" | "window"
	ScreenshotW int      `json:"screenshot_w,omitempty"`
	ScreenshotH int      `json:"screenshot_h,omitempty"`
	Text        string   `json:"text,omitempty"`
	Label       string   `json:"label,omitempty"`
	Hint        string   `json:"hint,omitempty"`
	DurationSec int      `json:"duration_sec,omitempty"`
	Key         string   `json:"key,omitempty"`
	Modifiers   []string `json:"modifiers,omitempty"`
	DeltaX      int      `json:"delta_x,omitempty"`
	DeltaY      int      `json:"delta_y,omitempty"`
}

// DesktopGuideRequest carries a visual click-through teaching overlay target.
type DesktopGuideRequest struct {
	App         string
	Ref         string
	X, Y, W, H  int
	Label       string
	Hint        string
	DurationSec int
}

// DesktopActResult reports the outcome of a zero-focus-steal background desktop action.
type DesktopActResult struct {
	FocusPreserved bool `json:"focus_preserved"`
	// Delivery is "verified", "unverified", "suppressed" or "failed" (see
	// macos.DeliveryVerified and friends).
	Delivery       string `json:"delivery"`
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
	s.cuDriver = nil
	if d != nil {
		s.cuDriver = &snapshotDriver{ComputerUseDriver: d, last: map[string]desktopSnapshot{}}
	}
	if s.cuApproved == nil {
		s.cuApproved = make(map[string]bool)
	}
	s.cuMu.Unlock()
}

// SetDesktopGuideHandler wires a visual click-through teaching ring handler for
// desktop_act(action:"desktop_guide"), allowing the agent to highlight a target
// control to teach the user without clicking or stealing focus.
func (s *Server) SetDesktopGuideHandler(fn func(ctx context.Context, req DesktopGuideRequest) error) {
	s.cuMu.Lock()
	s.desktopGuideFn = fn
	s.cuMu.Unlock()
}

// snapshotDriver remembers what each session last saw of an app, which is the
// base its next diff is computed from. A base shared between sessions would
// describe changes against a tree one of them never received.
type snapshotDriver struct {
	ComputerUseDriver

	mu   sync.Mutex
	seq  int
	last map[string]desktopSnapshot
}

type desktopSnapshot struct {
	id    string
	pid   int
	seq   int
	elems []DesktopAXElement
}

const maxDesktopSnapshots = 32

// inspect runs a full inspection, records it for the session, and turns it into
// a diff when asked.
func (d *snapshotDriver) inspect(ctx context.Context, sessionID, app string, depth int, diff, forceFull bool) (DesktopInspectResult, error) {
	res, err := d.Inspect(ctx, app, depth)
	if err != nil {
		return res, err
	}
	key := fmt.Sprintf("%s\x00%s\x00%d", sessionID, normalizeDesktopApp(app), depth)

	d.mu.Lock()
	defer d.mu.Unlock()
	d.seq++
	if res.SnapshotID == "" {
		res.SnapshotID = fmt.Sprintf("s%d", d.seq)
	}
	base, hasBase := d.last[key]
	if !hasBase && len(d.last) >= maxDesktopSnapshots {
		oldest := ""
		for k, v := range d.last {
			if oldest == "" || v.seq < d.last[oldest].seq {
				oldest = k
			}
		}
		delete(d.last, oldest)
	}
	d.last[key] = desktopSnapshot{id: res.SnapshotID, pid: res.PID, seq: d.seq, elems: res.Elements}

	res.Diff = nil
	if !diff {
		return res, nil
	}
	res.Diff = &DesktopAXDiff{Full: true}
	if forceFull || !hasBase || base.pid != res.PID {
		return res, nil
	}
	res.Diff.BaseSnapshotID = base.id
	changed, removed, unchanged, full := macos.DiffByRef(base.elems, res.Elements,
		func(e DesktopAXElement) string { return e.Ref },
		func(a, b DesktopAXElement) bool { return reflect.DeepEqual(a, b) })
	if !full {
		res.Diff.Full = false
		res.Diff.Changed, res.Diff.RemovedRefs, res.Diff.UnchangedCount = changed, removed, unchanged
		res.Elements = []DesktopAXElement{}
	}
	return res, nil
}

func (d *snapshotDriver) lookupRefBounds(sessionID, app, ref string) ([4]int, string, bool) {
	if d == nil || ref == "" {
		return [4]int{}, "", false
	}
	prefix := fmt.Sprintf("%s\x00%s\x00", sessionID, normalizeDesktopApp(app))
	d.mu.Lock()
	defer d.mu.Unlock()
	bestSeq := -1
	var bestElem DesktopAXElement
	var found bool
	for k, snap := range d.last {
		if !strings.HasPrefix(k, prefix) || snap.seq < bestSeq {
			continue
		}
		for _, el := range snap.elems {
			if el.Ref == ref {
				bestSeq = snap.seq
				bestElem = el
				found = true
				break
			}
		}
	}
	if !found {
		return [4]int{}, "", false
	}
	return bestElem.Bounds, bestElem.Title, true
}

// refuseForbiddenDesktopApp is the first of two checks for password managers,
// credential stores and system security panes; internal/macos repeats it on the
// resolved process, which also catches PIDs and partial names. No setting or
// confirmation overrides either.
func refuseForbiddenDesktopApp(identifiers ...string) string {
	if macos.IsForbiddenTarget(identifiers...) {
		return "this app is a password manager, credential store or system security pane; desktop tools never operate it. Ask the user to do this step themselves"
	}
	return ""
}

// settleDelivery fills in Delivery for a driver that reports it only as the
// first word of the note, and never claims more than "unverified" on its own.
func settleDelivery(res *DesktopActResult) {
	if res.Delivery != "" {
		return
	}
	res.Delivery = macos.DeliveryUnverified
	word, _, ok := strings.Cut(res.Note, ":")
	if !ok {
		return
	}
	switch word {
	case macos.DeliveryVerified, macos.DeliverySuppressed, macos.DeliveryFailed:
		res.Delivery = word
	}
}

type desktopInspectInput struct {
	App      string `json:"app" jsonschema:"target macOS app name or bundle ID (e.g. Notes or com.apple.Notes)"`
	MaxDepth int    `json:"max_depth,omitempty" jsonschema:"optional AX tree depth (default 4, max 12)"`
	Diff     bool   `json:"diff,omitempty" jsonschema:"return only what changed since your last inspect of this app at this depth; refs stay stable"`
	Full     bool   `json:"full,omitempty" jsonschema:"with diff: force a full tree, e.g. when you no longer have the earlier one"`
}

type desktopScreenshotInput struct {
	App string `json:"app" jsonschema:"target macOS app name or bundle ID to screenshot without stealing focus"`
}

func (s *Server) addComputerUseTools() {
	addStudioUI(s, "desktop_inspect", "Inspect a macOS app window's Accessibility (AX) element tree in the background without stealing focus.", s.desktopInspect)
	addStudioUI(s, "desktop_act", "Perform a zero-focus-steal background action on a macOS app (ax_press, ax_set_value, ax_confirm, click, double_click, right_click, type_text, key_combo, scroll) or highlight a target control with desktop_guide (click-through teaching ring without clicking); mutating actions ask the user to confirm on first use per app per session. The result's delivery is verified (read back), unverified (sent; check the screenshot), suppressed (not sent; don't retry as is) or failed.", s.desktopAct)
	addStudioUI(s, "desktop_screenshot", "Capture a background window screenshot of a macOS app without stealing focus and return its PNG file path and dimensions.", s.desktopScreenshot)
}

// localCaller returns the calling session, or why the caller may not use tools
// that act on this Mac: background workers and remote IM / A2A channels can't.
// what names the tools in the refusal.
func (s *Server) localCaller(ctx context.Context, what string) (Invocation, string) {
	if isBGWorker(ctx) {
		return Invocation{}, "background workers cannot use " + what
	}
	if ch, ok := imbridge.RemoteOrigin(ctx); ok {
		return Invocation{}, fmt.Sprintf("remote IM channel (%s) cannot use %s", ch, what)
	}
	rawInv, hasRaw := InvocationFromContext(ctx)
	resolved := s.invocation(ctx)
	for _, inv := range []Invocation{rawInv, resolved} {
		if origin := strings.TrimSpace(inv.RemoteOrigin); origin != "" {
			return Invocation{}, fmt.Sprintf("remote channel (%s) cannot use %s", origin, what)
		}
		if isRemoteIMPrincipal(inv.Principal) {
			return Invocation{}, fmt.Sprintf("remote principal (%s) cannot use %s", inv.Principal, what)
		}
	}
	if hasRaw && strings.TrimSpace(resolved.SessionID) == "" {
		resolved = rawInv
	}
	return resolved, ""
}

func (s *Server) guardComputerUse(ctx context.Context) (*snapshotDriver, Invocation, string) {
	inv, refusal := s.localCaller(ctx, "desktop computer-use tools")
	if refusal != "" {
		return nil, Invocation{}, refusal
	}
	s.cuMu.Lock()
	drv, _ := s.cuDriver.(*snapshotDriver) // always wrapped by SetComputerUseDriver
	s.cuMu.Unlock()
	if drv == nil {
		return nil, Invocation{}, "desktop computer-use driver is unavailable on this platform"
	}
	return drv, inv, ""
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
	drv, inv, errMsg := s.guardComputerUse(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	app := strings.TrimSpace(in.App)
	if app == "" {
		return fail("app is required")
	}
	if msg := refuseForbiddenDesktopApp(app); msg != "" {
		return fail("%s", msg)
	}
	depth := in.MaxDepth
	if depth <= 0 {
		depth = 4
	} else if depth > 12 {
		depth = 12
	}
	res, err := drv.inspect(ctx, strings.TrimSpace(inv.SessionID), app, depth, in.Diff || in.Full, in.Full)
	if err != nil {
		return fail("desktop_inspect failed: %v", err)
	}
	if msg := refuseForbiddenDesktopApp(res.BundleID, res.AppName); msg != "" {
		return fail("%s", msg)
	}
	b, err := json.Marshal(res)
	if err != nil {
		return fail("%v", err)
	}
	return textResult(string(b), res)
}

var validDesktopActions = map[string]bool{
	"ax_press":      true,
	"ax_set_value":  true,
	"ax_confirm":    true,
	"click":         true,
	"double_click":  true,
	"right_click":   true,
	"type_text":     true,
	"key_combo":     true,
	"scroll":        true,
	"desktop_guide": true,
}

func validateDesktopActRequest(req *DesktopActRequest) string {
	req.App = strings.TrimSpace(req.App)
	if req.App == "" {
		return "app is required"
	}
	req.Action = strings.ToLower(strings.TrimSpace(req.Action))
	if !validDesktopActions[req.Action] {
		return fmt.Sprintf("unsupported desktop_act action %q (valid: ax_press, ax_set_value, ax_confirm, click, double_click, right_click, type_text, key_combo, scroll, desktop_guide)", req.Action)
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
	case "desktop_guide":
		if req.Ref == "" && req.W <= 0 && req.H <= 0 && req.X <= 0 && req.Y <= 0 {
			return "desktop_guide requires ref or screen coordinates (x, y, w, h)"
		}
	}
	return ""
}

func (s *Server) desktopAct(ctx context.Context, req DesktopActRequest) (*Result, any, error) {
	if strings.EqualFold(strings.TrimSpace(req.Action), "desktop_guide") {
		inv, refusal := s.localCaller(ctx, "desktop computer-use tools")
		if refusal != "" {
			return fail("%s", refusal)
		}
		if vErr := validateDesktopActRequest(&req); vErr != "" {
			return fail("%s", vErr)
		}
		if msg := refuseForbiddenDesktopApp(req.App); msg != "" {
			return fail("%s", msg)
		}
		s.cuMu.Lock()
		drv, _ := s.cuDriver.(*snapshotDriver)
		guideFn := s.desktopGuideFn
		s.cuMu.Unlock()

		x, y, w, h := int(req.X), int(req.Y), int(req.W), int(req.H)
		label := strings.TrimSpace(req.Label)
		if label == "" {
			label = strings.TrimSpace(req.Text)
		}
		hasExplicitBounds := req.W > 0 && req.H > 0
		if req.Ref != "" && !hasExplicitBounds {
			if drv == nil {
				return fail("desktop_guide ref %q cannot be resolved because desktop_inspect snapshot is unavailable; re-run desktop_inspect for %q first", req.Ref, req.App)
			}
			bounds, title, ok := drv.lookupRefBounds(strings.TrimSpace(inv.SessionID), req.App, req.Ref)
			if !ok {
				return fail("desktop_guide ref %q was not found or expired for %q; re-run desktop_inspect to obtain a fresh ref", req.Ref, req.App)
			}
			if bounds[2] <= 0 || bounds[3] <= 0 {
				return fail("desktop_guide ref %q for %q has empty bounds; re-run desktop_inspect or supply explicit screen coordinates (x, y, w, h)", req.Ref, req.App)
			}
			x, y, w, h = bounds[0], bounds[1], bounds[2], bounds[3]
			if label == "" {
				label = strings.TrimSpace(title)
			}
		}
		if w <= 0 {
			w = 88
		}
		if h <= 0 {
			h = 36
		}
		if guideFn != nil {
			if err := guideFn(ctx, DesktopGuideRequest{
				App:         req.App,
				Ref:         req.Ref,
				X:           x,
				Y:           y,
				W:           w,
				H:           h,
				Label:       label,
				Hint:        strings.TrimSpace(req.Hint),
				DurationSec: req.DurationSec,
			}); err != nil {
				return fail("desktop_guide failed: %v", err)
			}
			res := DesktopActResult{
				FocusPreserved: true,
				Delivery:       macos.DeliveryVerified,
				Note:           fmt.Sprintf("desktop_guide ring shown at (%d,%d %dx%d) on %s without clicking or stealing focus", x, y, w, h, req.App),
			}
			b, err := json.Marshal(res)
			if err != nil {
				return fail("%v", err)
			}
			return textResult(string(b), res)
		}
		if drv == nil {
			return fail("desktop_guide handler is unavailable on this platform")
		}
		req.X, req.Y, req.W, req.H = float64(x), float64(y), float64(w), float64(h)
		if req.Label == "" {
			req.Label = label
		}
		res, err := drv.Act(ctx, req)
		if err != nil {
			return fail("desktop_guide failed: %v", err)
		}
		settleDelivery(&res)
		b, err := json.Marshal(res)
		if err != nil {
			return fail("%v", err)
		}
		return textResult(string(b), res)
	}

	drv, inv, errMsg := s.guardComputerUse(ctx)
	if errMsg != "" {
		return fail("%s", errMsg)
	}
	if vErr := validateDesktopActRequest(&req); vErr != "" {
		return fail("%s", vErr)
	}
	if msg := refuseForbiddenDesktopApp(req.App); msg != "" {
		return fail("%s", msg)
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
	settleDelivery(&res)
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
	if msg := refuseForbiddenDesktopApp(app); msg != "" {
		return fail("%s", msg)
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
