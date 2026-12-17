package appkit

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"agentlite/internal/pbhost"
)

const (
	systemAppID      = "appkit_system"
	pinnedKVKey      = "pinned_controls"
)

// Container is Agent Lite's unified application container managing AppDescriptors,
// namespaced pbhost storage, per-instance StateBags, addressable ControlSnapshots,
// desktop Pin state, and the 5-stage ActionBus.
type Container struct {
	mu    sync.RWMutex
	pb    *pbhost.Host
	apps  map[string]*AppDescriptor
	order []string

	pinned       []string
	pinnedLoaded bool

	bags *StateBagRegistry
	bus  *ActionBus

	invocationResolver func(context.Context) (InvocationMeta, bool)
	activeSessionFn    func() string
	confirmFn          ConfirmFunc
	activityChecker    UserActivityChecker

	subsMu        sync.RWMutex
	nextSubID     uint64
	stateSubs     map[uint64]func(appID string)
	fxSubs        map[uint64]func(ev AgentFXEvent)
	cardRefSubs   map[uint64]func(ev InlineCardRefEvent)
	pinSubs       map[uint64]func(pinned []string)
	pbUnsub       func()
}

// NewContainer creates a unified application Container backed by pb (pb may be nil in pure in-memory tests).
func NewContainer(pb *pbhost.Host) *Container {
	c := &Container{
		pb:          pb,
		apps:        map[string]*AppDescriptor{},
		bags:        NewStateBagRegistry(),
		stateSubs:   map[uint64]func(string){},
		fxSubs:      map[uint64]func(AgentFXEvent){},
		cardRefSubs: map[uint64]func(InlineCardRefEvent){},
		pinSubs:     map[uint64]func([]string){},
	}
	c.bus = newActionBus(c)
	if pb != nil {
		c.pbUnsub = pb.OnStateChanged(func(target string) {
			appID := c.appIDForStorageTarget(target)
			if appID != "" && appID != systemAppID {
				c.notifyStateChanged(appID)
			}
		})
	}
	return c
}

// Close detaches any pbhost state subscription owned by Container.
func (c *Container) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	unsub := c.pbUnsub
	c.pbUnsub = nil
	c.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (c *Container) Host() *pbhost.Host           { return c.pb }
func (c *Container) Bus() *ActionBus              { return c.bus }
func (c *Container) StateBags() *StateBagRegistry { return c.bags }

func (c *Container) SetInvocationResolver(fn func(context.Context) (InvocationMeta, bool)) {
	c.mu.Lock()
	c.invocationResolver = fn
	c.mu.Unlock()
}

func (c *Container) SetActiveSessionFunc(fn func() string) {
	c.mu.Lock()
	c.activeSessionFn = fn
	c.mu.Unlock()
}

func (c *Container) SetConfirmFunc(fn ConfirmFunc) {
	c.mu.Lock()
	c.confirmFn = fn
	c.mu.Unlock()
}

func (c *Container) SetActivityChecker(chk UserActivityChecker) {
	c.mu.Lock()
	c.activityChecker = chk
	c.mu.Unlock()
}

// Storage returns the namespaced *AppStorage for appID.
func (c *Container) Storage(appID string) *AppStorage {
	return NewAppStorage(c.pb, appID)
}

func (c *Container) appIDForStorageTarget(target string) string {
	ns, _, ok := strings.Cut(target, "__")
	if !ok || ns == "" {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, id := range c.order {
		if SanitizeNamespaceIdent(id) == ns {
			return id
		}
	}
	return ns
}

// RegisterApp validates and mounts an AppDescriptor into the container,
// ensuring its namespaced pbhost collections are created when pb != nil.
func (c *Container) RegisterApp(desc AppDescriptor) error {
	id := strings.TrimSpace(desc.ID)
	if id == "" {
		return fmt.Errorf("appkit: app descriptor ID is required")
	}
	cp := cloneDescriptor(desc)
	cp.ID = id
	if strings.TrimSpace(cp.Name) == "" {
		cp.Name = id
	}
	for i := range cp.Actions {
		cp.Actions[i].Name = strings.TrimSpace(cp.Actions[i].Name)
		cp.Actions[i].Risk = NormalizeRisk(cp.Actions[i].Risk, false)
	}
	for i := range cp.Controls {
		ctrl := &cp.Controls[i]
		ctrl.ID = strings.TrimSpace(ctrl.ID)
		if ctrl.Kind == "" {
			ctrl.Kind = "button"
		}
		if ctrl.Action != "" {
			if _, _, canon, ok := ResolveActionURI(id, ctrl.Action); ok {
				ctrl.Action = canon
			}
		}
		if ctrl.Detachable && ctrl.CompactSize == ([2]int{}) {
			ctrl.CompactSize = [2]int{220, 72}
		}
	}

	if c.pb != nil && len(cp.Collections) > 0 {
		if err := c.Storage(id).EnsureCollections(context.Background(), cp.Collections); err != nil {
			return fmt.Errorf("appkit: ensure collections for %q: %w", id, err)
		}
	}

	c.mu.Lock()
	if _, exists := c.apps[id]; !exists {
		c.order = append(c.order, id)
	}
	c.apps[id] = &cp
	c.mu.Unlock()
	return nil
}

// UnregisterApp removes an app from the container.
func (c *Container) UnregisterApp(appID string) {
	id := strings.TrimSpace(appID)
	c.mu.Lock()
	delete(c.apps, id)
	c.order = slices.DeleteFunc(c.order, func(s string) bool { return s == id })
	c.mu.Unlock()
}

// Apps returns all registered AppDescriptors in registration order.
func (c *Container) Apps() []AppDescriptor {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]AppDescriptor, 0, len(c.order))
	for _, id := range c.order {
		if a := c.apps[id]; a != nil {
			out = append(out, cloneDescriptor(*a))
		}
	}
	return out
}

// App looks up a registered AppDescriptor by ID (or "app://<id>").
func (c *Container) App(rawID string) (AppDescriptor, bool) {
	id := strings.TrimSpace(rawID)
	if parsed, ok := ParseAppURI(id); ok {
		id = parsed
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	a, ok := c.apps[id]
	if !ok || a == nil {
		return AppDescriptor{}, false
	}
	return cloneDescriptor(*a), true
}

func (c *Container) lookupAction(appID, actionName string) (AppDescriptor, ActionSpec, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	a, ok := c.apps[appID]
	if !ok || a == nil {
		return AppDescriptor{}, ActionSpec{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	for _, act := range a.Actions {
		if act.Name == actionName {
			return cloneDescriptor(*a), act, nil
		}
	}
	return AppDescriptor{}, ActionSpec{}, fmt.Errorf("%w: %s/%s", ErrActionNotFound, appID, actionName)
}

func (c *Container) lookupControl(appID, controlID string) (AppDescriptor, ControlSpec, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	a, ok := c.apps[appID]
	if !ok || a == nil {
		return AppDescriptor{}, ControlSpec{}, fmt.Errorf("%w: %q", ErrAppNotFound, appID)
	}
	for _, ctrl := range a.Controls {
		if ctrl.ID == controlID {
			return cloneDescriptor(*a), ctrl, nil
		}
	}
	return AppDescriptor{}, ControlSpec{}, fmt.Errorf("%w: %s:%s", ErrControlNotFound, appID, controlID)
}

// ---------- Control Snapshots & Desktop Pinning ----------

func (c *Container) ensurePinnedLoadedLocked(ctx context.Context) {
	if c.pinnedLoaded {
		return
	}
	c.pinnedLoaded = true
	if c.pb == nil {
		return
	}
	sysStore := NewAppStorage(c.pb, systemAppID)
	var saved []string
	if ok, err := sysStore.KVGetValue(ctx, pinnedKVKey, &saved); err == nil && ok {
		seen := map[string]bool{}
		for _, raw := range saved {
			if uri, _, _, _, valid := NormalizeControlURI(raw); valid && !seen[uri] {
				seen[uri] = true
				c.pinned = append(c.pinned, uri)
			}
		}
	}
}

func (c *Container) persistPinned(ctx context.Context, list []string) {
	if c.pb == nil {
		return
	}
	sysStore := NewAppStorage(c.pb, systemAppID)
	_ = sysStore.KVSetValue(ctx, pinnedKVKey, list)
}

// IsPinned reports whether rawControlURI is currently pinned to the desktop Pin Dock.
func (c *Container) IsPinned(rawControlURI string) bool {
	uri, _, _, _, ok := NormalizeControlURI(rawControlURI)
	if !ok {
		return false
	}
	c.mu.Lock()
	c.ensurePinnedLoadedLocked(context.Background())
	pinned := slices.Contains(c.pinned, uri)
	c.mu.Unlock()
	return pinned
}

// PinnedControls returns all pinned canonical control URIs in pin order.
func (c *Container) PinnedControls() []string {
	c.mu.Lock()
	c.ensurePinnedLoadedLocked(context.Background())
	out := slices.Clone(c.pinned)
	c.mu.Unlock()
	return out
}

// PinControl pins an addressable, detachable control URI into the desktop Pin Dock.
func (c *Container) PinControl(ctx context.Context, rawControlURI string) (ControlSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	snap, err := c.InspectControl(ctx, rawControlURI)
	if err != nil {
		return ControlSnapshot{}, err
	}
	if !snap.Detachable {
		return ControlSnapshot{}, fmt.Errorf("%w: %s", ErrControlNotPinable, snap.URI)
	}
	c.mu.Lock()
	c.ensurePinnedLoadedLocked(ctx)
	changed := false
	if !slices.Contains(c.pinned, snap.URI) {
		c.pinned = append(c.pinned, snap.URI)
		changed = true
	}
	list := slices.Clone(c.pinned)
	c.mu.Unlock()

	if changed {
		c.persistPinned(ctx, list)
		c.notifyPinChanged(list)
	}
	snap.Pinned = true
	return snap, nil
}

// UnpinControl removes a control URI from the desktop Pin Dock.
func (c *Container) UnpinControl(ctx context.Context, rawControlURI string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	uri, _, _, _, ok := NormalizeControlURI(rawControlURI)
	if !ok {
		return fmt.Errorf("%w: invalid control URI %q", ErrControlNotFound, rawControlURI)
	}
	c.mu.Lock()
	c.ensurePinnedLoadedLocked(ctx)
	before := len(c.pinned)
	c.pinned = slices.DeleteFunc(c.pinned, func(s string) bool { return s == uri })
	changed := len(c.pinned) != before
	list := slices.Clone(c.pinned)
	c.mu.Unlock()

	if changed {
		c.persistPinned(ctx, list)
		c.notifyPinChanged(list)
	}
	return nil
}

// PinnedControlSnapshots resolves live ControlSnapshots for all currently pinned controls.
func (c *Container) PinnedControlSnapshots(ctx context.Context) []ControlSnapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	uris := c.PinnedControls()
	out := make([]ControlSnapshot, 0, len(uris))
	for _, u := range uris {
		if snap, err := c.InspectControl(ctx, u); err == nil {
			out = append(out, snap)
		}
	}
	return out
}

// ListControls returns live ControlSnapshots for all registered apps (or filtered by appFilter).
func (c *Container) ListControls(ctx context.Context, appFilter string) ([]ControlSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	filter := strings.TrimSpace(appFilter)
	if parsed, ok := ParseAppURI(filter); ok {
		filter = parsed
	}
	apps := c.Apps()
	pinnedSet := map[string]bool{}
	for _, u := range c.PinnedControls() {
		pinnedSet[u] = true
	}
	var out []ControlSnapshot
	for _, app := range apps {
		if filter != "" && app.ID != filter {
			continue
		}
		st := c.Storage(app.ID)
		for _, ctrl := range app.Controls {
			snap := c.buildControlSnapshot(ctx, app, ctrl, st, nil)
			snap.Pinned = pinnedSet[snap.URI]
			out = append(out, snap)
		}
	}
	return out, nil
}

// InspectControl resolves a single live ControlSnapshot by its control URI.
func (c *Container) InspectControl(ctx context.Context, rawControlURI string) (ControlSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	uri, appID, ctrlID, params, ok := NormalizeControlURI(rawControlURI)
	if !ok {
		return ControlSnapshot{}, fmt.Errorf("%w: invalid control URI %q", ErrControlNotFound, rawControlURI)
	}
	app, ctrl, err := c.lookupControl(appID, ctrlID)
	if err != nil {
		return ControlSnapshot{}, err
	}
	snap := c.buildControlSnapshot(ctx, app, ctrl, c.Storage(appID), params)
	snap.URI = uri
	snap.Pinned = c.IsPinned(uri)
	return snap, nil
}

func (c *Container) buildControlSnapshot(ctx context.Context, app AppDescriptor, ctrl ControlSpec, st *AppStorage, params map[string]string) ControlSnapshot {
	uri := ControlURI(app.ID, ctrl.ID, params)
	base := ControlSnapshot{
		URI:         uri,
		AppID:       app.ID,
		ControlID:   ctrl.ID,
		Kind:        ctrl.Kind,
		Label:       ctrl.Label,
		Subtitle:    ctrl.Subtitle,
		Enabled:     true,
		Detachable:  ctrl.Detachable,
		Action:      ctrl.Action,
		Seed:        app.Seed,
		CompactSize: ctrl.CompactSize,
	}
	if ctrl.Snapshot != nil {
		custom := ctrl.Snapshot(ctx, st, params)
		if custom.URI == "" {
			custom.URI = base.URI
		}
		if custom.AppID == "" {
			custom.AppID = base.AppID
		}
		if custom.ControlID == "" {
			custom.ControlID = base.ControlID
		}
		if custom.Kind == "" {
			custom.Kind = base.Kind
		}
		if custom.Label == "" {
			custom.Label = base.Label
		}
		if custom.Action == "" {
			custom.Action = base.Action
		}
		if custom.Seed == "" {
			custom.Seed = base.Seed
		}
		if custom.CompactSize == ([2]int{}) {
			custom.CompactSize = base.CompactSize
		}
		custom.Detachable = ctrl.Detachable || custom.Detachable
		return custom
	}
	if st != nil && st.Host() != nil {
		if ctrl.BindKVKey != "" {
			var v any
			if ok, err := st.KVGetValue(ctx, ctrl.BindKVKey, &v); err == nil && ok {
				base.Value = v
			}
		}
		if ctrl.BindCountQuery != "" {
			if cnt, err := st.EvalCountQuery(ctx, ctrl.BindCountQuery); err == nil {
				base.Value = cnt
				if base.Meta == nil {
					base.Meta = map[string]any{}
				}
				base.Meta["count"] = cnt
				base.Meta["query"] = ctrl.BindCountQuery
				if base.Subtitle == "" {
					base.Subtitle = fmt.Sprintf("%d", cnt)
				}
			}
		}
	}
	return base
}

// ---------- Skill Disclosure for skill_read("app:<id>") ----------

// ReadAppSkill renders the progressive skill playbook for appID (supporting "app:<id>" or "<id>").
func (c *Container) ReadAppSkill(rawID string) (appID string, content string, ok bool) {
	id := strings.TrimSpace(rawID)
	id = strings.TrimPrefix(id, "app:")
	if parsed, valid := ParseAppURI(id); valid {
		id = parsed
	}
	app, found := c.App(id)
	if !found {
		return "", "", false
	}
	var sb strings.Builder
	if strings.TrimSpace(app.SkillMD) != "" {
		sb.WriteString(strings.TrimSpace(app.SkillMD))
		sb.WriteString("\n")
	} else {
		fmt.Fprintf(&sb, "# %s (`app://%s`)\n", app.Name, app.ID)
		if app.Description != "" {
			sb.WriteString("\n" + strings.TrimSpace(app.Description) + "\n")
		}
	}
	if len(app.Actions) > 0 && !strings.Contains(app.SkillMD, "action://"+app.ID+"/") {
		sb.WriteString("\n## Actions (invoke via `app_control`)\n")
		for _, a := range app.Actions {
			if !a.ExposeAgent {
				continue
			}
			fmt.Fprintf(&sb, "- `action://%s/%s` [risk=%s]: %s\n", app.ID, a.Name, NormalizeRisk(a.Risk, false), a.Description)
		}
	}
	if len(app.Controls) > 0 && !strings.Contains(app.SkillMD, "surface:control:"+app.ID+":") {
		sb.WriteString("\n## Addressable & Detachable Controls\n")
		for _, ctrl := range app.Controls {
			pinTag := ""
			if ctrl.Detachable {
				pinTag = " (detachable to Pin Dock)"
			}
			fmt.Fprintf(&sb, "- `surface:control:%s:%s` [%s] %q%s\n", app.ID, ctrl.ID, ctrl.Kind, ctrl.Label, pinTag)
		}
	}
	return app.ID, strings.TrimSpace(sb.String()), true
}

// SkillCatalogSection returns a compact skill index block for registered apps.
func (c *Container) SkillCatalogSection() string {
	apps := c.Apps()
	if len(apps) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, a := range apps {
		desc := strings.TrimSpace(a.Description)
		if desc == "" {
			desc = fmt.Sprintf("%d actions, %d controls", len(a.Actions), len(a.Controls))
		}
		fmt.Fprintf(&sb, "- app:%s (%s): %s\n", a.ID, a.Name, desc)
	}
	if sb.Len() == 0 {
		return ""
	}
	return "\nAppKit Applications (inspect/invoke via tool_search(\"app_control\")):\n" + sb.String()
}

// ---------- Subscriptions ----------

func (c *Container) OnStateChanged(fn func(appID string)) func() {
	if c == nil || fn == nil {
		return func() {}
	}
	c.subsMu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.stateSubs[id] = fn
	c.subsMu.Unlock()
	return func() {
		c.subsMu.Lock()
		delete(c.stateSubs, id)
		c.subsMu.Unlock()
	}
}

func (c *Container) OnAgentFX(fn func(ev AgentFXEvent)) func() {
	if c == nil || fn == nil {
		return func() {}
	}
	c.subsMu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.fxSubs[id] = fn
	c.subsMu.Unlock()
	return func() {
		c.subsMu.Lock()
		delete(c.fxSubs, id)
		c.subsMu.Unlock()
	}
}

func (c *Container) OnInlineCardRef(fn func(ev InlineCardRefEvent)) func() {
	if c == nil || fn == nil {
		return func() {}
	}
	c.subsMu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.cardRefSubs[id] = fn
	c.subsMu.Unlock()
	return func() {
		c.subsMu.Lock()
		delete(c.cardRefSubs, id)
		c.subsMu.Unlock()
	}
}

func (c *Container) OnPinChanged(fn func(pinned []string)) func() {
	if c == nil || fn == nil {
		return func() {}
	}
	c.subsMu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.pinSubs[id] = fn
	c.subsMu.Unlock()
	return func() {
		c.subsMu.Lock()
		delete(c.pinSubs, id)
		c.subsMu.Unlock()
	}
}

func (c *Container) notifyStateChanged(appID string) {
	c.subsMu.RLock()
	fns := make([]func(string), 0, len(c.stateSubs))
	for _, fn := range c.stateSubs {
		fns = append(fns, fn)
	}
	c.subsMu.RUnlock()
	for _, fn := range fns {
		fn(appID)
	}
}

func (c *Container) notifyAgentFX(ev AgentFXEvent) {
	c.subsMu.RLock()
	fns := make([]func(AgentFXEvent), 0, len(c.fxSubs))
	for _, fn := range c.fxSubs {
		fns = append(fns, fn)
	}
	c.subsMu.RUnlock()
	for _, fn := range fns {
		fn(ev)
	}
}

func (c *Container) notifyInlineCardRef(ev InlineCardRefEvent) {
	c.subsMu.RLock()
	fns := make([]func(InlineCardRefEvent), 0, len(c.cardRefSubs))
	for _, fn := range c.cardRefSubs {
		fns = append(fns, fn)
	}
	c.subsMu.RUnlock()
	for _, fn := range fns {
		fn(ev)
	}
}

func (c *Container) notifyPinChanged(pinned []string) {
	c.subsMu.RLock()
	fns := make([]func([]string), 0, len(c.pinSubs))
	for _, fn := range c.pinSubs {
		fns = append(fns, fn)
	}
	c.subsMu.RUnlock()
	for _, fn := range fns {
		fn(slices.Clone(pinned))
	}
}

func cloneDescriptor(d AppDescriptor) AppDescriptor {
	d.Collections = slices.Clone(d.Collections)
	for i := range d.Collections {
		d.Collections[i].Fields = slices.Clone(d.Collections[i].Fields)
	}
	d.Actions = slices.Clone(d.Actions)
	for i := range d.Actions {
		if len(d.Actions[i].InputSchema) > 0 {
			d.Actions[i].InputSchema = slices.Clone(d.Actions[i].InputSchema)
		}
	}
	d.Controls = slices.Clone(d.Controls)
	for i := range d.Controls {
		if d.Controls[i].DefaultArgs != nil {
			d.Controls[i].DefaultArgs = maps.Clone(d.Controls[i].DefaultArgs)
		}
	}
	d.Surfaces = slices.Clone(d.Surfaces)
	d.Triggers = slices.Clone(d.Triggers)
	return d
}

// MarshalJSON helper for inspecting AppDescriptors cleanly without function fields.
func (d AppDescriptor) SummaryMap() map[string]any {
	actions := make([]map[string]any, 0, len(d.Actions))
	for _, a := range d.Actions {
		item := map[string]any{
			"name":         a.Name,
			"uri":          ActionURI(d.ID, a.Name),
			"description":  a.Description,
			"risk":         NormalizeRisk(a.Risk, false),
			"expose_agent": a.ExposeAgent,
		}
		if len(a.InputSchema) > 0 && json.Valid(a.InputSchema) {
			item["input_schema"] = a.InputSchema
		}
		actions = append(actions, item)
	}
	controls := make([]map[string]any, 0, len(d.Controls))
	for _, ctrl := range d.Controls {
		controls = append(controls, map[string]any{
			"id":          ctrl.ID,
			"uri":         ControlURI(d.ID, ctrl.ID, nil),
			"kind":        ctrl.Kind,
			"label":       ctrl.Label,
			"action":      ctrl.Action,
			"detachable":  ctrl.Detachable,
		})
	}
	return map[string]any{
		"id":          d.ID,
		"uri":         AppURI(d.ID),
		"name":        d.Name,
		"version":     d.Version,
		"description": d.Description,
		"seed":        d.Seed,
		"icon":        d.Icon,
		"actions":     actions,
		"controls":    controls,
	}
}
