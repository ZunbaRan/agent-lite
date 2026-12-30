package uilab

import (
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// ParsedLabLink is a decoded lab:// link. Exactly one of Preset, Values, and
// TabOnly is set. LabID is empty when the link means the active Lab.
type ParsedLabLink struct {
	LabID   string
	Preset  string
	Values  map[string]string
	TabOnly bool
}

// ParseLabLink decodes the lab:// links that prose uses to drive a Lab:
//
//	lab://set?theta=80&mode=AgX
//	lab://<labID>/set?foreign=100&biz=pilot
//	lab://preset/<presetName>
//	lab://<labID>/preset/<presetName>
//	lab://tab/<labIDOrTitle>
//
// Names may be percent-encoded or raw. It does not use url.Parse, which refuses
// spaces and some characters in the position of a lab ID.
func ParseLabLink(rawURL string) (ParsedLabLink, bool) {
	const scheme = "lab://"
	raw := strings.TrimSpace(rawURL)
	if len(raw) < len(scheme) || !strings.EqualFold(raw[:len(scheme)], scheme) {
		return ParsedLabLink{}, false
	}
	rest, _, _ := strings.Cut(raw[len(scheme):], "#")
	path, query, _ := strings.Cut(rest, "?")

	segs := strings.Split(strings.Trim(path, "/"), "/")
	for i, seg := range segs {
		segs[i] = unescapeLinkPart(seg)
	}
	// tail joins the remaining segments, since a preset or tab title may contain '/'.
	tail := func(from int) string {
		if from >= len(segs) {
			return ""
		}
		return strings.TrimSpace(strings.Join(segs[from:], "/"))
	}

	var link ParsedLabLink
	verb := 0
	switch strings.ToLower(segs[0]) {
	case "set", "preset", "tab":
	default:
		if segs[0] == "" || len(segs) < 2 {
			return ParsedLabLink{}, false
		}
		link.LabID = segs[0]
		verb = 1
	}

	switch strings.ToLower(segs[verb]) {
	case "set":
		if len(segs) != verb+1 {
			return ParsedLabLink{}, false
		}
		link.Values = parseLinkQuery(query)
		return link, len(link.Values) > 0
	case "preset":
		link.Preset = tail(verb + 1)
		return link, link.Preset != ""
	case "tab":
		if verb != 0 {
			return ParsedLabLink{}, false
		}
		link.LabID = tail(1)
		link.TabOnly = true
		return link, link.LabID != ""
	default:
		return ParsedLabLink{}, false
	}
}

func unescapeLinkPart(s string) string {
	if dec, err := url.PathUnescape(s); err == nil {
		s = dec
	}
	return strings.TrimSpace(s)
}

func parseLinkQuery(query string) map[string]string {
	vals := map[string]string{}
	for _, pair := range strings.Split(query, "&") {
		k, v, ok := strings.Cut(pair, "=")
		if k = unescapeLinkPart(k); ok && k != "" {
			vals[k] = unescapeLinkPart(v)
		}
	}
	return vals
}

// linkValue parses a link's raw value for this control. Unlike ParseRawValue it
// refuses a number outside [Min, Max] instead of clamping it, so that a link
// never shows a different value than its text promises.
func (c ControlSpec) linkValue(raw string) (Value, bool) {
	s := strings.TrimSpace(raw)
	switch c.Kind {
	case ControlSlider, ControlNumber:
		if c.Unit != "" {
			s = strings.TrimSpace(strings.TrimSuffix(s, c.Unit))
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return Value{}, false
		}
		if (c.HasMin && f < c.Min) || (c.HasMax && f > c.Max) {
			return Value{}, false
		}
		return NumberValue(f), true
	case ControlChoice:
		if len(c.Options) == 0 {
			return StringValue(s), true
		}
		// A form-encoded link writes a space as '+'.
		for _, cand := range []string{s, strings.ReplaceAll(s, "+", " ")} {
			for _, opt := range c.Options {
				if opt == cand {
					return StringValue(opt), true
				}
			}
			for _, opt := range c.Options {
				if strings.EqualFold(opt, cand) {
					return StringValue(opt), true
				}
			}
			// "value:label" options match by either part.
			for _, opt := range c.Options {
				value, label, ok := strings.Cut(opt, ":")
				if ok && cand != "" && (strings.EqualFold(strings.TrimSpace(value), cand) || strings.EqualFold(strings.TrimSpace(label), cand)) {
					return StringValue(opt), true
				}
			}
		}
		return Value{}, false
	case ControlToggle:
		return c.ParseRawValue(s)
	default:
		return Value{}, false
	}
}

// ApplyLinkValues sets controls from a lab://set link. Names match without
// regard to case, an exact match first. Unknown names, unparsable values, and
// numbers out of range are skipped. It returns the previous value of each
// control it set, for RestoreValues, and how many it set.
func (inst *LabInstance) ApplyLinkValues(vals map[string]string) (prev map[string]Value, applied int) {
	prev = map[string]Value{}
	if inst == nil || len(vals) == 0 {
		return prev, 0
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.LastCompiled == nil {
		return prev, 0
	}

	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	controls := inst.LastCompiled.Controls
	byName := inst.LastCompiled.ControlByName
	targets := map[int]string{} // control index -> link key
	for _, k := range keys {
		if idx, ok := byName[k]; ok {
			targets[idx] = k
		}
	}
	for _, k := range keys {
		if _, exact := byName[k]; exact {
			continue
		}
		for idx, ctrl := range controls {
			if _, taken := targets[idx]; !taken && strings.EqualFold(ctrl.Name, k) {
				targets[idx] = k
				break
			}
		}
	}

	for idx, k := range targets {
		ctrl := controls[idx]
		val, ok := ctrl.linkValue(vals[k])
		if !ok {
			continue
		}
		old, had := inst.Values[ctrl.Name]
		if !had {
			old = ctrl.DefaultValue()
		}
		prev[ctrl.Name] = old
		inst.Values[ctrl.Name] = val
		inst.ControlKinds[ctrl.Name] = ctrl.Kind
		inst.Touched[ctrl.Name] = true
		applied++
	}
	if applied > 0 {
		inst.DirtySinceSend = true
	}
	return prev, applied
}

// ApplyPresetByName applies the <Preset> whose label or ID is name, without
// regard to case. It returns the previous values of everything that changed.
func (inst *LabInstance) ApplyPresetByName(name string) (prev map[string]Value, ok bool) {
	name = strings.TrimSpace(name)
	if inst == nil || name == "" {
		return nil, false
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.LastCompiled == nil {
		return nil, false
	}
	preset, ok := findPreset(inst.LastCompiled.Presets, name)
	if !ok {
		return nil, false
	}
	before := make(map[string]Value, len(inst.Values))
	for k, v := range inst.Values {
		before[k] = v
	}
	inst.applyPresetLocked(preset)
	prev = map[string]Value{}
	for k, old := range before {
		if !inst.Values[k].Equal(old) {
			prev[k] = old
		}
	}
	return prev, true
}

func findPreset(presets []PresetSpec, name string) (PresetSpec, bool) {
	for _, p := range presets {
		if p.Label == name || p.ID == name {
			return p, true
		}
	}
	for _, p := range presets {
		if strings.EqualFold(p.Label, name) || strings.EqualFold(p.ID, name) {
			return p, true
		}
	}
	return PresetSpec{}, false
}

// RestoreValues puts back values returned by ApplyLinkValues or
// ApplyPresetByName. Names that the Lab no longer has are ignored. A control
// that returns to its default counts as untouched again.
func (inst *LabInstance) RestoreValues(prev map[string]Value) {
	if inst == nil || len(prev) == 0 {
		return
	}
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.LastCompiled == nil {
		return
	}
	restore := func(name string, val, def Value) {
		inst.Values[name] = val
		if val.Equal(def) {
			delete(inst.Touched, name)
		} else {
			inst.Touched[name] = true
		}
		inst.DirtySinceSend = true
	}
	for name, val := range prev {
		if idx, ok := inst.LastCompiled.ControlByName[name]; ok {
			ctrl := inst.LastCompiled.Controls[idx]
			restore(name, ctrl.ClampValue(val), ctrl.DefaultValue())
			continue
		}
		for _, ts := range inst.LastCompiled.TabsSpecs {
			if ts.Name == name {
				restore(name, val, StringValue(ts.Value))
				break
			}
		}
	}
}
