package appkit

import (
	"maps"
	"strings"
	"sync"
)

// StateBag stores ephemeral UI-only draft state (search query, text input draft,
// active filter index, selected row ID) scoped to a single view/window instanceID.
// Business state never lives in StateBag, and view containers (like shell.fragment)
// never need app-specific draft fields.
type StateBag struct {
	instanceID string
	mu         sync.RWMutex
	values     map[string]any
	onChange   func(key string, val any)
}

// NewStateBag creates an isolated StateBag for instanceID.
func NewStateBag(instanceID string) *StateBag {
	return &StateBag{
		instanceID: strings.TrimSpace(instanceID),
		values:     map[string]any{},
	}
}

// InstanceID returns the view instance identifier owning this bag.
func (b *StateBag) InstanceID() string {
	if b == nil {
		return ""
	}
	return b.instanceID
}

// SetOnChange registers an optional listener invoked after a key changes.
func (b *StateBag) SetOnChange(fn func(key string, val any)) {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.onChange = fn
	b.mu.Unlock()
}

func (b *StateBag) GetAny(key string) (any, bool) {
	if b == nil {
		return nil, false
	}
	b.mu.RLock()
	v, ok := b.values[key]
	b.mu.RUnlock()
	return v, ok
}

func (b *StateBag) SetAny(key string, val any) {
	if b == nil || key == "" {
		return
	}
	b.mu.Lock()
	b.values[key] = val
	cb := b.onChange
	b.mu.Unlock()
	if cb != nil {
		cb(key, val)
	}
}

func (b *StateBag) GetString(key string) string {
	v, ok := b.GetAny(key)
	if !ok || v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func (b *StateBag) SetString(key, val string) {
	b.SetAny(key, val)
}

func (b *StateBag) GetInt(key string) int {
	v, ok := b.GetAny(key)
	if !ok || v == nil {
		return 0
	}
	if n, ok := v.(int); ok {
		return n
	}
	return 0
}

func (b *StateBag) SetInt(key string, val int) {
	b.SetAny(key, val)
}

func (b *StateBag) GetBool(key string) bool {
	v, ok := b.GetAny(key)
	if !ok || v == nil {
		return false
	}
	if bl, ok := v.(bool); ok {
		return bl
	}
	return false
}

func (b *StateBag) SetBool(key string, val bool) {
	b.SetAny(key, val)
}

func (b *StateBag) Delete(key string) {
	if b == nil || key == "" {
		return
	}
	b.mu.Lock()
	delete(b.values, key)
	cb := b.onChange
	b.mu.Unlock()
	if cb != nil {
		cb(key, nil)
	}
}

func (b *StateBag) Clear() {
	if b == nil {
		return
	}
	b.mu.Lock()
	clear(b.values)
	b.mu.Unlock()
}

func (b *StateBag) Snapshot() map[string]any {
	if b == nil {
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return maps.Clone(b.values)
}

// StateBagRegistry manages per-instance StateBags across open views/cards.
type StateBagRegistry struct {
	mu   sync.Mutex
	bags map[string]*StateBag
}

func NewStateBagRegistry() *StateBagRegistry {
	return &StateBagRegistry{bags: map[string]*StateBag{}}
}

// ForInstance returns (creating on first use) the isolated StateBag for instanceID.
func (r *StateBagRegistry) ForInstance(instanceID string) *StateBag {
	id := strings.TrimSpace(instanceID)
	if id == "" {
		id = "default"
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, ok := r.bags[id]; ok {
		return b
	}
	b := NewStateBag(id)
	r.bags[id] = b
	return b
}

// Release removes the StateBag for a closed view instance so ephemeral memory is freed.
func (r *StateBagRegistry) Release(instanceID string) {
	if r == nil {
		return
	}
	id := strings.TrimSpace(instanceID)
	r.mu.Lock()
	delete(r.bags, id)
	r.mu.Unlock()
}

// Count returns the number of active instance StateBags.
func (r *StateBagRegistry) Count() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.bags)
}
