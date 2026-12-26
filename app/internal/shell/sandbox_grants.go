package shell

import (
	"sync"
	"time"
)

// sandboxGrantTTL is how long one user approval in Ask mode covers later
// calls in the same (session, tool namespace).
const sandboxGrantTTL = 30 * time.Minute

type sandboxGrantKey struct {
	sessionID string
	namespace string
}

// sandboxGrantCache remembers Ask-mode approvals per (sessionID, namespace)
// until they expire. Namespaces come from sandbox.GrantNamespace, which
// refuses shell, filesystem and High/Critical risk decisions, so those are
// never covered by a grant. Safe for concurrent use.
type sandboxGrantCache struct {
	mu     sync.Mutex
	ttl    time.Duration
	now    func() time.Time
	grants map[sandboxGrantKey]time.Time // expiry
}

func newSandboxGrantCache(ttl time.Duration, now func() time.Time) *sandboxGrantCache {
	if ttl <= 0 {
		ttl = sandboxGrantTTL
	}
	if now == nil {
		now = time.Now
	}
	return &sandboxGrantCache{ttl: ttl, now: now, grants: map[sandboxGrantKey]time.Time{}}
}

// allowed reports whether an unexpired grant covers (sessionID, namespace).
func (c *sandboxGrantCache) allowed(sessionID, namespace string) bool {
	if c == nil || namespace == "" {
		return false
	}
	key := sandboxGrantKey{sessionID: normalizeSessID(sessionID), namespace: namespace}
	c.mu.Lock()
	defer c.mu.Unlock()
	exp, ok := c.grants[key]
	if !ok {
		return false
	}
	if !c.now().Before(exp) {
		delete(c.grants, key)
		return false
	}
	return true
}

// grant records an approval for (sessionID, namespace) for the cache's TTL,
// and drops expired grants so the map stays bounded.
func (c *sandboxGrantCache) grant(sessionID, namespace string) {
	if c == nil || namespace == "" {
		return
	}
	key := sandboxGrantKey{sessionID: normalizeSessID(sessionID), namespace: namespace}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	for k, exp := range c.grants {
		if !now.Before(exp) {
			delete(c.grants, k)
		}
	}
	c.grants[key] = now.Add(c.ttl)
}

// revokeSession drops every grant held by sessionID.
func (c *sandboxGrantCache) revokeSession(sessionID string) {
	if c == nil {
		return
	}
	id := normalizeSessID(sessionID)
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.grants {
		if k.sessionID == id {
			delete(c.grants, k)
		}
	}
}

// sandboxGrantsByShell holds one grant cache per Shell (kept outside the
// Shell struct so this feature stays in its own file).
var sandboxGrantsByShell sync.Map // *Shell -> *sandboxGrantCache

func (s *Shell) sandboxGrants() *sandboxGrantCache {
	if v, ok := sandboxGrantsByShell.Load(s); ok {
		return v.(*sandboxGrantCache)
	}
	v, _ := sandboxGrantsByShell.LoadOrStore(s, newSandboxGrantCache(sandboxGrantTTL, nil))
	return v.(*sandboxGrantCache)
}

// RevokeSandboxGrants forgets every Ask-mode approval remembered for
// sessionID, so its next sensitive tool call prompts again.
func (s *Shell) RevokeSandboxGrants(sessionID string) {
	if s == nil {
		return
	}
	s.sandboxGrants().revokeSession(sessionID)
}
