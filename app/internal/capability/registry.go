// Package capability is the registry of what Agent Lite can do, and the
// ranker that picks the chips. Chips come only from here: the agent passes
// IDs and the registry validates them.
package capability

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
)

// Kind tells how a chip runs.
type Kind string

const (
	Open Kind = "open" // opens a fragment, no model call
	Ask  Kind = "ask"  // sends a prepared prompt to the agent
)

// Capability is one thing the user can do.
type Capability struct {
	ID       string
	Kind     Kind
	App      string // "todo", "clip", …: groups the catalog
	Label    string // default chip label
	When     string // for SYSTEM.md: when the agent should offer it
	Fragment string // Open: the fragment it opens (defaults to ID)
	Prompt   string // Ask: the prompt; {param} placeholders are filled
	// Needs lists params an Ask prompt cannot run without (for example a
	// clipboard text); chips without them are not shown.
	Needs []string
}

// Chip is a capability ready to show, with its label and params filled.
type Chip struct {
	ID     string
	Label  string
	Kind   Kind
	Params map[string]string
	Source string // "ranker" or "agent"
	Why    string // why the ranker picked it ("2 overdue", "just copied"), for Lite mode's suggestions
}

// Registry holds every capability (built-in + dynamically registered plugins).
type Registry struct {
	mu    sync.RWMutex
	byID  map[string]Capability
	order []string
}

// New returns a registry with the builtin capabilities.
func New() *Registry {
	r := &Registry{byID: map[string]Capability{}}
	for _, c := range builtins {
		r.addLocked(c)
	}
	return r
}

func (r *Registry) addLocked(c Capability) {
	if c.Kind == Open && c.Fragment == "" {
		c.Fragment = c.ID
	}
	if _, exists := r.byID[c.ID]; !exists {
		r.order = append(r.order, c.ID)
	}
	r.byID[c.ID] = c
}

// Register adds or updates a capability at runtime (used by discovered plugins).
func (r *Registry) Register(c Capability) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addLocked(c)
}

// Unregister removes a capability by ID.
func (r *Registry) Unregister(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.byID[id]; !ok {
		return
	}
	delete(r.byID, id)
	r.order = slices.DeleteFunc(r.order, func(x string) bool { return x == id })
}

// Get returns a capability.
func (r *Registry) Get(id string) (Capability, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c, ok := r.byID[id]
	return c, ok
}

// All returns every capability in registry order.
func (r *Registry) All() []Capability {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Capability, 0, len(r.order))
	for _, id := range r.order {
		out = append(out, r.byID[id])
	}
	return out
}

// IDs returns every ID, sorted, for error messages.
func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	ids := slices.Clone(r.order)
	sort.Strings(ids)
	return ids
}

// Chip makes a chip from an ID and params. The label is the capability's
// unless label is given.
func (r *Registry) Chip(id, label string, params map[string]string, source string) (Chip, error) {
	c, ok := r.byID[id]
	if !ok {
		return Chip{}, fmt.Errorf("unknown capability %q", id)
	}
	for _, n := range c.Needs {
		if params[n] == "" {
			return Chip{}, fmt.Errorf("capability %q needs param %q", id, n)
		}
	}
	if label == "" {
		label = fill(c.Label, params)
	}
	return Chip{ID: id, Label: label, Kind: c.Kind, Params: params, Source: source}, nil
}

// Validate checks agent chips: 1–4 known IDs without duplicates and with
// the params they need. The error is written for the model: what was
// expected, what came, and the valid options.
func (r *Registry) Validate(ids []string) error {
	if len(ids) < 1 || len(ids) > 4 {
		return fmt.Errorf("expected 1 to 4 chips, got %d. Valid IDs: %s", len(ids), strings.Join(r.agentIDs(), ", "))
	}
	var unknown, needy []string
	seen := map[string]bool{}
	for _, id := range ids {
		c, ok := r.byID[id]
		switch {
		case !ok:
			unknown = append(unknown, id)
		case len(c.Needs) > 0:
			needy = append(needy, id)
		case seen[id]:
			return fmt.Errorf("chip %q is listed twice", id)
		}
		seen[id] = true
	}
	if len(unknown) > 0 {
		return fmt.Errorf("unknown chip IDs %s. Valid IDs: %s", quoteAll(unknown), strings.Join(r.agentIDs(), ", "))
	}
	if len(needy) > 0 {
		return fmt.Errorf("chips %s act on something the user copied and only the app offers them. Valid IDs: %s", quoteAll(needy), strings.Join(r.agentIDs(), ", "))
	}
	return nil
}

// agentIDs are the IDs the agent may send (those that need no params).
func (r *Registry) agentIDs() []string {
	var out []string
	for _, id := range r.IDs() {
		if len(r.byID[id].Needs) == 0 {
			out = append(out, id)
		}
	}
	return out
}

// SystemList is the capability section of SYSTEM.md: "ID — When".
func (r *Registry) SystemList() string {
	var b strings.Builder
	for _, c := range r.All() {
		if len(c.Needs) > 0 {
			continue
		}
		fmt.Fprintf(&b, "- %s — %s\n", c.ID, c.When)
	}
	return b.String()
}

// Prompt fills an Ask capability's prompt.
func (r *Registry) Prompt(ch Chip) string {
	c := r.byID[ch.ID]
	return fill(c.Prompt, ch.Params)
}

func fill(s string, params map[string]string) string {
	for k, v := range params {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

func quoteAll(xs []string) string {
	q := make([]string, len(xs))
	for i, x := range xs {
		q[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(q, ", ")
}
