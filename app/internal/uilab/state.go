package uilab

import (
	"sort"
	"strings"
	"sync"
)

// LabKey uniquely identifies a LabInstance inside a Registry.
type LabKey struct {
	SessionID    string
	MsgKey       string
	LabIndexOrID string
}

// ControlStateSnapshot captures one control's active and default values for
// [view_state] wire encoding and "追问当前参数" inspection.
type ControlStateSnapshot struct {
	Name    string
	Label   string
	Kind    ControlKind
	Value   Value
	Default Value
	Touched bool
	Min     float64
	Max     float64
	HasMin  bool
	HasMax  bool
	Unit    string
	Options []string
}

// OutputStateSnapshot captures one evaluated <Value> readout.
type OutputStateSnapshot struct {
	Label     string
	Formatted string
	Valid     bool
}

// LabStateSnapshot is an immutable point-in-time snapshot of a LabInstance's
// controls and computed <Value> readouts.
type LabStateSnapshot struct {
	SessionID    string
	MsgKey       string
	LabIndexOrID string
	ID           string
	Title        string
	Controls     []ControlStateSnapshot
	Outputs      []OutputStateSnapshot
	Azimuth      float64
	Elevation    float64
	OrbitTouched bool
}

// LabInstance holds persistent interactive widget state (slider positions,
// touched flags, dirty-since-send bit, and 3D drag orbit) across streaming
// updates and Stream -> View swaps.
type LabInstance struct {
	mu             sync.RWMutex
	Key            LabKey
	Values         map[string]Value
	ControlKinds   map[string]ControlKind
	Touched        map[string]bool
	DirtySinceSend bool
	Azimuth        float64
	Elevation      float64
	OrbitTouched   bool
	LastCompiled   *CompiledLab
	onJumpAnchor   func(anchor string)
	seq            int64
}

func newLabInstance(key LabKey, seq int64) *LabInstance {
	return &LabInstance{
		Key:          key,
		Values:       make(map[string]Value),
		ControlKinds: make(map[string]ControlKind),
		Touched:      make(map[string]bool),
		Azimuth:      32,
		Elevation:    24,
		seq:          seq,
	}
}

// Reconcile merges a newly compiled <Lab> snapshot into this instance:
//   - Untouched control: follows updated source value.
//   - User-touched control: preserves user's value, clamped to [min, max].
//   - Control type changed: resets to new default.
func (inst *LabInstance) Reconcile(compiled *CompiledLab) {
	if inst == nil || compiled == nil {
		return
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	inst.reconcileLocked(compiled)
}

func (inst *LabInstance) reconcileLocked(compiled *CompiledLab) {
	inst.LastCompiled = compiled

	activeNames := make(map[string]bool, len(compiled.Controls)+len(compiled.TabsSpecs))
	for _, ctrl := range compiled.Controls {
		activeNames[ctrl.Name] = true
		prevKind, hadKind := inst.ControlKinds[ctrl.Name]
		prevVal, hadVal := inst.Values[ctrl.Name]
		inst.ControlKinds[ctrl.Name] = ctrl.Kind

		// Control type changed: reset to new default.
		if hadVal && ((hadKind && prevKind != ctrl.Kind) || prevVal.Kind != ctrl.ValueKind()) {
			inst.Values[ctrl.Name] = ctrl.DefaultValue()
			delete(inst.Touched, ctrl.Name)
			continue
		}

		// User-touched control: preserve user's value clamped to [min, max] / options.
		if inst.Touched[ctrl.Name] && hadVal {
			inst.Values[ctrl.Name] = ctrl.ClampValue(prevVal)
			continue
		}

		// Untouched control: follow updated source value.
		inst.Values[ctrl.Name] = ctrl.DefaultValue()
	}

	// Reconcile <Tabs name="..." value="..."> active tab selection.
	for _, ts := range compiled.TabsSpecs {
		activeNames[ts.Name] = true
		if inst.Touched[ts.Name] {
			if cur, ok := inst.Values[ts.Name]; ok && cur.Kind == KindString {
				valid := len(ts.Tabs) == 0
				for _, tb := range ts.Tabs {
					if tb.ID == cur.Str {
						valid = true
						break
					}
				}
				if valid {
					continue
				}
			}
		}
		inst.Values[ts.Name] = StringValue(ts.Value)
	}

	// Once streaming completes, prune stale controls that no longer exist in final spec.
	if !compiled.Streaming {
		for k := range inst.Values {
			if !activeNames[k] {
				delete(inst.Values, k)
				delete(inst.Touched, k)
				delete(inst.ControlKinds, k)
			}
		}
	}

	// Initialize 3D orbit from first <Scene3D> unless user has already dragged orbit.
	if !inst.OrbitTouched && compiled.Spec != nil && len(compiled.Spec.Scenes3D) > 0 {
		inst.Azimuth = compiled.Spec.Scenes3D[0].Azimuth
		inst.Elevation = compiled.Spec.Scenes3D[0].Elevation
	}
}

// SetValue sets a control (or Tabs) value from user interaction, clamping to
// [min, max] and marking Touched=true, DirtySinceSend=true.
func (inst *LabInstance) SetValue(name string, val Value) bool {
	if inst == nil || name == "" {
		return false
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()

	clamped := val
	if inst.LastCompiled != nil {
		if idx, ok := inst.LastCompiled.ControlByName[name]; ok {
			ctrl := inst.LastCompiled.Controls[idx]
			clamped = ctrl.ClampValue(val)
			inst.ControlKinds[name] = ctrl.Kind
		}
	}
	inst.Values[name] = clamped
	inst.Touched[name] = true
	inst.DirtySinceSend = true
	return true
}

// GetValue returns the current Value for name.
func (inst *LabInstance) GetValue(name string) (Value, bool) {
	if inst == nil {
		return Value{}, false
	}
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	v, ok := inst.Values[name]
	return v, ok
}

// ValuesCopy returns a thread-safe shallow copy of current control values.
func (inst *LabInstance) ValuesCopy() map[string]Value {
	if inst == nil {
		return nil
	}
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	cp := make(map[string]Value, len(inst.Values))
	for k, v := range inst.Values {
		cp[k] = v
	}
	return cp
}

// IsTouched reports whether the user moved control name.
func (inst *LabInstance) IsTouched(name string) bool {
	if inst == nil {
		return false
	}
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.Touched[name]
}

// IsDirty reports whether the instance has user changes since the last turn send.
func (inst *LabInstance) IsDirty() bool {
	if inst == nil {
		return false
	}
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.DirtySinceSend
}

// SetOrbit records user-dragged 3D viewport azimuth and elevation (in degrees).
func (inst *LabInstance) SetOrbit(azimuth, elevation float64) {
	if inst == nil {
		return
	}
	if elevation < -89 {
		elevation = -89
	} else if elevation > 89 {
		elevation = 89
	}
	inst.mu.Lock()
	inst.Azimuth = azimuth
	inst.Elevation = elevation
	inst.OrbitTouched = true
	inst.mu.Unlock()
}

// Orbit returns current 3D azimuth and elevation angles in degrees.
func (inst *LabInstance) Orbit() (azimuth, elevation float64) {
	if inst == nil {
		return 32, 24
	}
	inst.mu.RLock()
	defer inst.mu.RUnlock()
	return inst.Azimuth, inst.Elevation
}

// ApplyPreset applies a <Preset> button click:
//   - If preset.Reset is true: resets all controls to their initial defaults (clearing Touched).
//   - For each k=v in preset.Set: parses and clamps v, sets Values[k], marks Touched[k]=true and DirtySinceSend=true.
func (inst *LabInstance) ApplyPreset(preset PresetSpec) {
	if inst == nil {
		return
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	inst.applyPresetLocked(preset)
}

func (inst *LabInstance) applyPresetLocked(preset PresetSpec) {
	if preset.Reset {
		inst.Touched = make(map[string]bool)
		if inst.LastCompiled != nil {
			for _, ctrl := range inst.LastCompiled.Controls {
				inst.Values[ctrl.Name] = ctrl.DefaultValue()
				inst.ControlKinds[ctrl.Name] = ctrl.Kind
			}
			for _, ts := range inst.LastCompiled.TabsSpecs {
				inst.Values[ts.Name] = StringValue(ts.Value)
			}
			if len(inst.LastCompiled.Spec.Scenes3D) > 0 {
				inst.Azimuth = inst.LastCompiled.Spec.Scenes3D[0].Azimuth
				inst.Elevation = inst.LastCompiled.Spec.Scenes3D[0].Elevation
			}
		}
		inst.OrbitTouched = false
		if len(preset.Set) == 0 {
			inst.DirtySinceSend = false
			return
		}
	}

	appliedAny := false
	for _, assign := range preset.Set {
		if assign.Name == "" {
			continue
		}
		if inst.LastCompiled != nil {
			if idx, ok := inst.LastCompiled.ControlByName[assign.Name]; ok {
				ctrl := inst.LastCompiled.Controls[idx]
				if parsed, ok := ctrl.ParseRawValue(assign.RawValue); ok {
					inst.Values[ctrl.Name] = parsed
					inst.ControlKinds[ctrl.Name] = ctrl.Kind
					inst.Touched[ctrl.Name] = true
					appliedAny = true
				}
				continue
			}
		}
		// Fallback if applied before control metadata is compiled.
		inst.Values[assign.Name] = inferLooseValue(assign.RawValue)
		inst.Touched[assign.Name] = true
		appliedAny = true
	}
	if appliedAny {
		inst.DirtySinceSend = true
	}
}

func inferLooseValue(raw string) Value {
	s := strings.TrimSpace(trimMatchingQuotes(strings.TrimSpace(raw)))
	if strings.EqualFold(s, "true") {
		return BoolValue(true)
	}
	if strings.EqualFold(s, "false") {
		return BoolValue(false)
	}
	if ce, err := CompileExpr(s); err == nil && ce.IsConst {
		return NumberValue(ce.ConstVal)
	}
	return StringValue(s)
}

// Evaluate computes an EvaluatedLab using this instance's current Values and 3D orbit.
func (inst *LabInstance) Evaluate() *EvaluatedLab {
	if inst == nil {
		return &EvaluatedLab{Values: map[string]Value{}}
	}
	inst.mu.RLock()
	compiled := inst.LastCompiled
	vals := make(map[string]Value, len(inst.Values))
	for k, v := range inst.Values {
		vals[k] = v
	}
	orbitTouched := inst.OrbitTouched
	az, el := inst.Azimuth, inst.Elevation
	inst.mu.RUnlock()

	ev := Evaluate(compiled, vals)
	if orbitTouched && ev != nil {
		for i := range ev.Scenes3D {
			ev.Scenes3D[i].Azimuth = az
			ev.Scenes3D[i].Elevation = el
		}
		applyOrbitToTree(ev.Children, az, el)
	}
	return ev
}

func applyOrbitToTree(nodes []EvalNode, az, el float64) {
	for i := range nodes {
		switch nodes[i].Kind {
		case NodeRow:
			if nodes[i].Row != nil {
				applyOrbitToTree(nodes[i].Row.Children, az, el)
			}
		case NodeTabs:
			if nodes[i].Tabs != nil {
				for j := range nodes[i].Tabs.Tabs {
					applyOrbitToTree(nodes[i].Tabs.Tabs[j].Children, az, el)
				}
			}
		case NodeScene3D:
			if nodes[i].Scene3D != nil {
				nodes[i].Scene3D.Azimuth = az
				nodes[i].Scene3D.Elevation = el
			}
		}
	}
}

// Snapshot captures ALL controls and computed <Value> readouts of this instance.
func (inst *LabInstance) Snapshot() LabStateSnapshot {
	return SnapshotLab(inst)
}

// SnapshotLab captures ALL controls + computed <Value> readouts regardless of
// whether touched (used both for [view_state] wire blocks and "💬 追问当前参数").
func SnapshotLab(inst *LabInstance) LabStateSnapshot {
	if inst == nil {
		return LabStateSnapshot{}
	}
	inst.mu.RLock()
	key := inst.Key
	compiled := inst.LastCompiled
	vals := make(map[string]Value, len(inst.Values))
	for k, v := range inst.Values {
		vals[k] = v
	}
	touched := make(map[string]bool, len(inst.Touched))
	for k, t := range inst.Touched {
		touched[k] = t
	}
	az, el, orbTouched := inst.Azimuth, inst.Elevation, inst.OrbitTouched
	inst.mu.RUnlock()

	snap := LabStateSnapshot{
		SessionID:    key.SessionID,
		MsgKey:       key.MsgKey,
		LabIndexOrID: key.LabIndexOrID,
		Azimuth:      az,
		Elevation:    el,
		OrbitTouched: orbTouched,
	}
	if compiled == nil {
		snap.ID = key.LabIndexOrID
		return snap
	}

	snap.ID = compiled.ID
	if snap.ID == "" {
		snap.ID = key.LabIndexOrID
	}
	snap.Title = compiled.Title

	evaluated := Evaluate(compiled, vals)
	for _, ec := range evaluated.Controls {
		optsCopy := append([]string(nil), ec.Spec.Options...)
		snap.Controls = append(snap.Controls, ControlStateSnapshot{
			Name:    ec.Spec.Name,
			Label:   ec.Spec.Label,
			Kind:    ec.Kind,
			Value:   ec.Value,
			Default: ec.Spec.DefaultValue(),
			Touched: touched[ec.Spec.Name],
			Min:     ec.Spec.Min,
			Max:     ec.Spec.Max,
			HasMin:  ec.Spec.HasMin,
			HasMax:  ec.Spec.HasMax,
			Unit:    ec.Spec.Unit,
			Options: optsCopy,
		})
	}
	for _, ro := range evaluated.Readouts {
		snap.Outputs = append(snap.Outputs, OutputStateSnapshot{
			Label:     ro.Label,
			Formatted: ro.Formatted,
			Valid:     ro.Valid,
		})
	}
	return snap
}

// Registry is a thread-safe external state store keyed by (sessionID, msgKey, labIndexOrID).
type Registry struct {
	mu    sync.RWMutex
	items map[LabKey]*LabInstance
	seq   int64
}

// NewRegistry creates an empty thread-safe Lab state Registry.
func NewRegistry() *Registry {
	return &Registry{
		items: make(map[LabKey]*LabInstance),
	}
}

func normalizeLabKey(sessionID, msgKey, labIndexOrID string, compiled *CompiledLab) LabKey {
	id := strings.TrimSpace(labIndexOrID)
	if id == "" && compiled != nil && compiled.ID != "" {
		id = compiled.ID
	}
	if id == "" {
		id = "0"
	}
	return LabKey{
		SessionID:    sessionID,
		MsgKey:       msgKey,
		LabIndexOrID: id,
	}
}

// Sync reconciles compiled into the LabInstance for (sessionID, msgKey, labIndexOrID),
// creating the instance if it does not yet exist.
func (r *Registry) Sync(sessionID, msgKey, labIndexOrID string, compiled *CompiledLab) *LabInstance {
	key := normalizeLabKey(sessionID, msgKey, labIndexOrID, compiled)

	r.mu.Lock()
	inst, ok := r.items[key]
	if !ok {
		// Check if an early streaming prefix created a provisional "0" instance before <Lab id="..."> closed.
		if strings.TrimSpace(labIndexOrID) == "" && compiled != nil && compiled.ID != "" {
			provKey := LabKey{SessionID: sessionID, MsgKey: msgKey, LabIndexOrID: "0"}
			if provInst, hadProv := r.items[provKey]; hadProv {
				delete(r.items, provKey)
				provInst.mu.Lock()
				provInst.Key = key
				provInst.mu.Unlock()
				r.items[key] = provInst
				inst = provInst
				ok = true
			}
		}
		if !ok {
			r.seq++
			inst = newLabInstance(key, r.seq)
			r.items[key] = inst
		}
	}
	r.mu.Unlock()

	if compiled != nil {
		inst.Reconcile(compiled)
	}
	return inst
}

// Get looks up an existing LabInstance without creating one.
func (r *Registry) Get(sessionID, msgKey, labIndexOrID string) *LabInstance {
	if r == nil {
		return nil
	}
	id := strings.TrimSpace(labIndexOrID)
	if id == "" {
		id = "0"
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	if inst, ok := r.items[LabKey{SessionID: sessionID, MsgKey: msgKey, LabIndexOrID: id}]; ok {
		return inst
	}
	return nil
}

// LabsForMessage returns all LabInstances under (sessionID, msgKey) in creation order.
func (r *Registry) LabsForMessage(sessionID, msgKey string) []*LabInstance {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	var list []*LabInstance
	for k, inst := range r.items {
		if k.SessionID == sessionID && k.MsgKey == msgKey {
			list = append(list, inst)
		}
	}
	r.mu.RUnlock()
	sort.Slice(list, func(i, j int) bool { return list[i].seq < list[j].seq })
	return list
}

// SetControl updates a control value on an instance, creating the instance if necessary.
func (r *Registry) SetControl(sessionID, msgKey, labIndexOrID, name string, val Value) bool {
	if r == nil {
		return false
	}
	inst := r.Get(sessionID, msgKey, labIndexOrID)
	if inst == nil {
		inst = r.Sync(sessionID, msgKey, labIndexOrID, nil)
	}
	return inst.SetValue(name, val)
}

// SetOrbit updates 3D drag orbit on an instance, creating the instance if necessary.
func (r *Registry) SetOrbit(sessionID, msgKey, labIndexOrID string, azimuth, elevation float64) {
	if r == nil {
		return
	}
	inst := r.Get(sessionID, msgKey, labIndexOrID)
	if inst == nil {
		inst = r.Sync(sessionID, msgKey, labIndexOrID, nil)
	}
	inst.SetOrbit(azimuth, elevation)
}

// ApplyPreset applies a PresetSpec to the targeted LabInstance.
func (r *Registry) ApplyPreset(sessionID, msgKey, labIndexOrID string, preset PresetSpec) bool {
	if r == nil {
		return false
	}
	inst := r.Get(sessionID, msgKey, labIndexOrID)
	if inst == nil {
		return false
	}
	inst.ApplyPreset(preset)
	return true
}

// ReKeyMessage seamlessly migrates all LabInstances of (sessionID, oldMsgKey)
// to (sessionID, newMsgKey) when TurnDone assigns a persistent entryID, without
// losing slider positions, touched state, dirty flag, or 3D orbit rotation.
func (r *Registry) ReKeyMessage(sessionID, oldMsgKey, newMsgKey string) {
	if r == nil || oldMsgKey == "" || newMsgKey == "" || oldMsgKey == newMsgKey {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()

	var toMove []LabKey
	for k := range r.items {
		if k.SessionID == sessionID && k.MsgKey == oldMsgKey {
			toMove = append(toMove, k)
		}
	}
	for _, oldKey := range toMove {
		inst := r.items[oldKey]
		delete(r.items, oldKey)
		newKey := LabKey{
			SessionID:    sessionID,
			MsgKey:       newMsgKey,
			LabIndexOrID: oldKey.LabIndexOrID,
		}
		if existing, collision := r.items[newKey]; collision && existing != inst {
			// Merge user-touched state & orbit from inst into existing.
			inst.mu.RLock()
			existing.mu.Lock()
			for name, t := range inst.Touched {
				if t {
					existing.Touched[name] = true
					if v, ok := inst.Values[name]; ok {
						existing.Values[name] = v
					}
				}
			}
			if inst.DirtySinceSend {
				existing.DirtySinceSend = true
			}
			if inst.OrbitTouched {
				existing.Azimuth = inst.Azimuth
				existing.Elevation = inst.Elevation
				existing.OrbitTouched = true
			}
			if existing.onJumpAnchor == nil {
				existing.onJumpAnchor = inst.onJumpAnchor
			}
			if existing.LastCompiled == nil && inst.LastCompiled != nil {
				existing.reconcileLocked(inst.LastCompiled)
			} else if existing.LastCompiled != nil {
				existing.reconcileLocked(existing.LastCompiled)
			}
			existing.mu.Unlock()
			inst.mu.RUnlock()
			continue
		}
		inst.mu.Lock()
		inst.Key = newKey
		inst.mu.Unlock()
		r.items[newKey] = inst
	}
}

// DirtyLabsForSession returns frozen snapshots for all dirty LabInstances in
// sessionID, ordered deterministically by instance creation order.
func (r *Registry) DirtyLabsForSession(sessionID string) []LabStateSnapshot {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	var dirty []*LabInstance
	for k, inst := range r.items {
		if k.SessionID == sessionID && inst.IsDirty() {
			dirty = append(dirty, inst)
		}
	}
	r.mu.RUnlock()

	sort.Slice(dirty, func(i, j int) bool { return dirty[i].seq < dirty[j].seq })
	out := make([]LabStateSnapshot, 0, len(dirty))
	for _, inst := range dirty {
		out = append(out, SnapshotLab(inst))
	}
	return out
}

// MarkSessionSent clears DirtySinceSend on all LabInstances in sessionID after
// a user turn attaches [view_state], while preserving Touched so sliders remain
// anchored at user positions across future re-renders.
func (r *Registry) MarkSessionSent(sessionID string) {
	if r == nil {
		return
	}
	r.mu.RLock()
	var list []*LabInstance
	for k, inst := range r.items {
		if k.SessionID == sessionID {
			list = append(list, inst)
		}
	}
	r.mu.RUnlock()

	for _, inst := range list {
		inst.mu.Lock()
		inst.DirtySinceSend = false
		inst.mu.Unlock()
	}
}

// SnapshotLab is a convenience method delegating to package-level SnapshotLab.
func (r *Registry) SnapshotLab(inst *LabInstance) LabStateSnapshot {
	return SnapshotLab(inst)
}
