package gateway

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"agentlite/internal/modelbroker"
)

type SessionGrant struct {
	Token           string `json:"-"`
	ModuleID        string
	Generation      uint64
	CallerKind      string // webview or sidecar
	InstanceID      string
	ProjectID       string
	Permissions     map[string]bool
	AllowedTiers    []modelbroker.Tier
	MaxOutputTokens int
	DailyTokenLimit int
	ExpiresAt       time.Time // zero means valid until revoked
}

func (g SessionGrant) clone() SessionGrant {
	g.Permissions = maps.Clone(g.Permissions)
	g.AllowedTiers = slices.Clone(g.AllowedTiers)
	return g
}

type session struct {
	grant  SessionGrant
	expiry *time.Timer
	nextID uint64
	active map[uint64]context.CancelFunc
}

// TokenManager's zero value is ready to use. Never call host callbacks under mu.
type TokenManager struct {
	mu       sync.Mutex
	sessions map[string]*session
}

func NewTokenManager() *TokenManager { return &TokenManager{} }

func readCryptoRand(p []byte) (int, error) { return rand.Read(p) }

func (m *TokenManager) Issue(grant SessionGrant) (string, error) {
	if strings.TrimSpace(grant.ModuleID) == "" || (grant.CallerKind != "webview" && grant.CallerKind != "sidecar") {
		return "", errors.New("invalid module or caller kind")
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		return "", err
	}
	grant.Token = hex.EncodeToString(secret[:])
	s := &session{grant: grant.clone(), active: make(map[uint64]context.CancelFunc)}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions == nil {
		m.sessions = make(map[string]*session)
	}
	m.sessions[grant.Token] = s
	if !grant.ExpiresAt.IsZero() {
		s.expiry = time.AfterFunc(time.Until(grant.ExpiresAt), func() { m.RevokeToken(grant.Token) })
	}
	return grant.Token, nil
}

func (m *TokenManager) Lookup(token string) (SessionGrant, bool) {
	g, _, ok := m.acquire(token, nil)
	return g, ok
}

// acquire authenticates and registers cancellation atomically. release removes
// the callback when a request finishes, even on long-lived webviews.
func (m *TokenManager) acquire(token string, cancel context.CancelFunc) (SessionGrant, func(), bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[token]
	if s == nil || (!s.grant.ExpiresAt.IsZero() && !time.Now().Before(s.grant.ExpiresAt)) {
		return SessionGrant{}, nil, false
	}
	if cancel == nil {
		return s.grant.clone(), nil, true
	}
	s.nextID++
	id := s.nextID
	s.active[id] = cancel
	return s.grant.clone(), func() {
		m.mu.Lock()
		delete(s.active, id)
		m.mu.Unlock()
	}, true
}

// BindCancel immediately cancels work if the token was already revoked.
func (m *TokenManager) BindCancel(token string, cancel context.CancelFunc) {
	if _, _, ok := m.acquire(token, cancel); !ok && cancel != nil {
		cancel()
	}
}

func (m *TokenManager) RevokeToken(token string) {
	m.mu.Lock()
	pending := m.detach(token, true, nil)
	m.mu.Unlock()
	for _, cancel := range pending {
		cancel()
	}
}

// Caller holds m.mu.
func (m *TokenManager) detach(token string, revoke bool, pending []context.CancelFunc) []context.CancelFunc {
	s := m.sessions[token]
	if s == nil {
		return pending
	}
	if revoke {
		delete(m.sessions, token)
		if s.expiry != nil {
			s.expiry.Stop()
		}
	}
	for _, cancel := range s.active {
		pending = append(pending, cancel)
	}
	clear(s.active)
	return pending
}

func (m *TokenManager) RevokeInstance(instanceID string) {
	m.cancelMatching(func(g SessionGrant) bool { return g.InstanceID == instanceID }, true)
}

func (m *TokenManager) RevokeModule(moduleID string) {
	m.cancelMatching(func(g SessionGrant) bool { return g.ModuleID == moduleID }, true)
}

// CancelAllForModule interrupts current work without invalidating the grants.
func (m *TokenManager) CancelAllForModule(moduleID string) {
	m.cancelMatching(func(g SessionGrant) bool { return g.ModuleID == moduleID }, false)
}

func (m *TokenManager) cancelMatching(match func(SessionGrant) bool, revoke bool) {
	m.mu.Lock()
	var pending []context.CancelFunc
	for token, s := range m.sessions {
		if match(s.grant) {
			pending = m.detach(token, revoke, pending)
		}
	}
	m.mu.Unlock()
	for _, cancel := range pending {
		cancel()
	}
}
