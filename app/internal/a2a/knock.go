package a2a

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"agentlite/internal/passport"
)

// Knock-to-join.
//
// A node that does not hold the pairing token can ask for it:
//
//	POST /a2a/knock        a request signed with the knocker's passport
//	GET  /a2a/knock/{id}   pending | approved | denied
//
// The owner of the host sees who knocks (ListKnocks) and decides
// (ApproveKnock, DenyKnock). The signature proves the knocker's PersonID and
// covers a fresh X25519 key; on approval the host seals the pairing token to
// that key, so it is never on the wire in clear and a node in the middle
// cannot read it.
const (
	knockPending  = "pending"
	knockApproved = "approved"
	knockDenied   = "denied"

	knockTTL        = 15 * time.Minute
	knockClockSkew  = 5 * time.Minute
	knockMaxKept    = 64
	knockRatePerMin = 6
	knockPollPerMin = 120
	knockSealDomain = "agentlite-a2a-knock-seal-v1"
)

// Knock is one request to join, as the host sees it. PersonID is verified;
// the names are what the knocker says about itself.
type Knock struct {
	ID          string    `json:"id"`
	PersonID    string    `json:"person_id"`
	DeviceID    string    `json:"device_id"`
	DisplayName string    `json:"display_name,omitempty"`
	AgentID     string    `json:"agent_id,omitempty"`
	AgentName   string    `json:"agent_name,omitempty"`
	Addr        string    `json:"addr,omitempty"` // where the knocker's own node listens
	RemoteIP    string    `json:"remote_ip"`
	Status      string    `json:"status"` // "pending" | "approved" | "denied"
	CreatedAt   time.Time `json:"created_at"`
	DecidedAt   time.Time `json:"decided_at,omitempty"`

	ecdhPub   []byte
	hostPub   []byte
	sealed    []byte
	sealNonce []byte
}

type knockRequest struct {
	PersonID    string `json:"person_id"`
	DevicePub   string `json:"device_pub"`
	DeviceCert  string `json:"device_cert"`
	DisplayName string `json:"display_name,omitempty"`
	AgentID     string `json:"agent_id,omitempty"`
	AgentName   string `json:"agent_name,omitempty"`
	Port        int    `json:"port,omitempty"`
	// Nonce is "<unix ms>.<random hex>.<X25519 public key, base64url>". The
	// signature covers it, and so the key.
	Nonce string `json:"nonce"`
	Sig   string `json:"sig"`
}

type knockAnswer struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	HostAgentID   string `json:"host_agent_id,omitempty"`
	HostAgentName string `json:"host_agent_name,omitempty"`
	HostKey       string `json:"host_key,omitempty"`   // X25519 public key, base64url
	Sealed        string `json:"sealed,omitempty"`     // AES-256-GCM of the pairing token, base64url
	SealNonce     string `json:"seal_nonce,omitempty"` // base64url
}

// KnockTicket is what a knocker keeps while it waits for an answer.
type KnockTicket struct {
	ID            string
	Addr          string
	HostAgentID   string
	HostAgentName string

	key *ecdh.PrivateKey
}

// KnockResult is the host's answer to a knock.
type KnockResult struct {
	Status string // "pending" | "approved" | "denied"
	// PairingToken is set when Status is "approved". Pass it to
	// SetPairingToken to pair with the host.
	PairingToken string
}

var b64url = base64.RawURLEncoding

func clipRunes(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

func knockSealKey(shared []byte, id string) []byte {
	h := sha256.New()
	_, _ = io.WriteString(h, knockSealDomain+"\n"+id+"\n")
	_, _ = h.Write(shared)
	return h.Sum(nil)
}

func knockAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// parseKnockNonce checks the nonce's shape and age and returns its key.
func parseKnockNonce(nonce string, now time.Time) (*ecdh.PublicKey, error) {
	parts := strings.Split(nonce, ".")
	if len(parts) != 3 || len(parts[1]) < 16 || len(nonce) > 256 {
		return nil, errors.New("malformed knock nonce")
	}
	ms, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return nil, errors.New("malformed knock nonce")
	}
	if d := now.Sub(time.UnixMilli(ms)); d > knockClockSkew || d < -knockClockSkew {
		return nil, errors.New("the knock is too old, or the two clocks disagree by more than five minutes")
	}
	raw, err := b64url.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("malformed knock key")
	}
	pub, err := ecdh.X25519().NewPublicKey(raw)
	if err != nil {
		return nil, errors.New("malformed knock key")
	}
	return pub, nil
}

// pruneKnocksLocked drops knocks and nonces past their time.
func (n *Node) pruneKnocksLocked(now time.Time) {
	for id, k := range n.knocks {
		if now.Sub(k.CreatedAt) > knockTTL {
			delete(n.knocks, id)
		}
	}
	for nonce, until := range n.knockNonces {
		if now.After(until) {
			delete(n.knockNonces, nonce)
		}
	}
}

func (n *Node) handleKnock(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now()
	ip := remoteIP(r)
	if !n.limiter.allow("knock/"+ip, knockRatePerMin, time.Minute, now) {
		http.Error(w, "too many knocks; wait a minute", http.StatusTooManyRequests)
		return
	}
	var req knockRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	pub, err := parseKnockNonce(req.Nonce, now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	self := n.Status().Identity
	if err := passport.VerifyChallenge(req.DevicePub, req.DeviceCert, req.PersonID, req.Nonce, self.AgentID, "", passport.PurposeKnock, req.Sig); err != nil {
		http.Error(w, "unauthorized: the knock's signature does not verify", http.StatusUnauthorized)
		return
	}
	info, err := passport.VerifyDeviceCert(req.DeviceCert)
	if err != nil {
		http.Error(w, "unauthorized: the knock's signature does not verify", http.StatusUnauthorized)
		return
	}
	k := &Knock{
		ID:          newID("knock") + newID(""),
		PersonID:    info.PersonID,
		DeviceID:    info.DeviceID,
		DisplayName: clipRunes(req.DisplayName, 80),
		AgentID:     clipRunes(req.AgentID, 80),
		AgentName:   clipRunes(req.AgentName, 80),
		RemoteIP:    ip,
		Status:      knockPending,
		CreatedAt:   now,
		ecdhPub:     pub.Bytes(),
	}
	if req.Port > 0 && req.Port < 65536 {
		k.Addr = net.JoinHostPort(ip, strconv.Itoa(req.Port))
	}

	n.mu.Lock()
	if n.knocks == nil {
		n.knocks = map[string]*Knock{}
	}
	if n.knockNonces == nil {
		n.knockNonces = map[string]time.Time{}
	}
	n.pruneKnocksLocked(now)
	if _, replay := n.knockNonces[req.Nonce]; replay {
		n.mu.Unlock()
		http.Error(w, "this knock was already used", http.StatusConflict)
		return
	}
	// One open knock per device: knocking again replaces the earlier one.
	for id, old := range n.knocks {
		if old.Status == knockPending && old.PersonID == k.PersonID && old.DeviceID == k.DeviceID {
			delete(n.knocks, id)
		}
	}
	if len(n.knocks) >= knockMaxKept {
		n.mu.Unlock()
		http.Error(w, "too many knocks are waiting here", http.StatusTooManyRequests)
		return
	}
	n.knockNonces[req.Nonce] = now.Add(2 * knockClockSkew)
	n.knocks[k.ID] = k
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(knockAnswer{ID: k.ID, Status: knockPending, HostAgentID: self.AgentID, HostAgentName: self.AgentName})
}

func (n *Node) handleKnockStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now()
	if !n.limiter.allow("knock-poll/"+remoteIP(r), knockPollPerMin, time.Minute, now) {
		http.Error(w, "polling too fast", http.StatusTooManyRequests)
		return
	}
	id := strings.Trim(strings.TrimPrefix(r.URL.Path, "/a2a/knock/"), "/")
	n.mu.Lock()
	n.pruneKnocksLocked(now)
	k := n.knocks[id]
	var ans knockAnswer
	if k != nil {
		ans = knockAnswer{ID: k.ID, Status: k.Status}
		if k.Status == knockApproved {
			ans.HostKey = b64url.EncodeToString(k.hostPub)
			ans.Sealed = b64url.EncodeToString(k.sealed)
			ans.SealNonce = b64url.EncodeToString(k.sealNonce)
		}
	}
	n.mu.Unlock()
	if k == nil || id == "" {
		http.Error(w, "no such knock (it may have expired)", http.StatusNotFound)
		return
	}
	self := n.Status().Identity
	ans.HostAgentID, ans.HostAgentName = self.AgentID, self.AgentName
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(ans)
}

// ListKnocks returns the knocks this node holds, newest first. Knocks older
// than fifteen minutes are gone.
func (n *Node) ListKnocks() []Knock {
	n.mu.Lock()
	n.pruneKnocksLocked(time.Now())
	out := make([]Knock, 0, len(n.knocks))
	for _, k := range n.knocks {
		cp := *k
		cp.ecdhPub, cp.hostPub, cp.sealed, cp.sealNonce = nil, nil, nil, nil
		out = append(out, cp)
	}
	n.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// ApproveKnock lets the knocker in: the pairing token is sealed to the key
// the knock was signed with, for the knocker to fetch. The node must have a
// pairing token to give.
func (n *Node) ApproveKnock(id string) error {
	hostKey, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	n.mu.Lock()
	n.pruneKnocksLocked(time.Now())
	k := n.knocks[strings.TrimSpace(id)]
	tok := n.pairingToken
	switch {
	case k == nil:
		n.mu.Unlock()
		return errors.New("no such knock (it may have expired)")
	case k.Status == knockDenied:
		n.mu.Unlock()
		return errors.New("this knock was already denied")
	case tok == "":
		n.mu.Unlock()
		return errors.New("set a pairing token on this node before letting anyone in")
	}
	seal := func() error {
		peer, err := ecdh.X25519().NewPublicKey(k.ecdhPub)
		if err != nil {
			return err
		}
		shared, err := hostKey.ECDH(peer)
		if err != nil {
			return err
		}
		aead, err := knockAEAD(knockSealKey(shared, k.ID))
		if err != nil {
			return err
		}
		nonce := make([]byte, aead.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		k.sealed = aead.Seal(nil, nonce, []byte(tok), []byte(k.ID))
		k.sealNonce = nonce
		k.hostPub = hostKey.PublicKey().Bytes()
		return nil
	}
	if err := seal(); err != nil {
		n.mu.Unlock()
		return fmt.Errorf("seal the pairing token: %w", err)
	}
	k.Status, k.DecidedAt = knockApproved, time.Now()
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

// DenyKnock refuses a knock. A knock that was approved is taken back: the
// sealed token is dropped, though a knocker that already fetched it keeps it.
func (n *Node) DenyKnock(id string) error {
	n.mu.Lock()
	n.pruneKnocksLocked(time.Now())
	k := n.knocks[strings.TrimSpace(id)]
	if k == nil {
		n.mu.Unlock()
		return errors.New("no such knock (it may have expired)")
	}
	k.Status, k.DecidedAt = knockDenied, time.Now()
	k.sealed, k.sealNonce, k.hostPub = nil, nil, nil
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
	return nil
}

// ---------- The knocker ----------

// Knock asks the node at rawAddr to be let in, as the person of pp. Keep the
// ticket and call PollKnock until the host's owner has decided.
func (n *Node) Knock(ctx context.Context, rawAddr string, pp *passport.Passport) (*KnockTicket, error) {
	if pp == nil {
		return nil, errors.New("a passport is required to knock")
	}
	addr := normalizePeerAddr(rawAddr, n.currentPort())
	if addr == "" {
		return nil, errors.New("peer address is required (e.g. 192.168.1.50:19820)")
	}
	client := &http.Client{Timeout: 4 * time.Second}

	// Whom are we knocking at? The signature names it, so the knock cannot be
	// passed on to another node.
	idReq, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/a2a/identity", nil)
	if err != nil {
		return nil, err
	}
	idResp, err := client.Do(idReq)
	if err != nil {
		return nil, fmt.Errorf("knock at %s: %w", addr, err)
	}
	var host Identity
	derr := json.NewDecoder(io.LimitReader(idResp.Body, 32<<10)).Decode(&host)
	_ = idResp.Body.Close()
	if idResp.StatusCode != http.StatusOK || derr != nil || host.AgentID == "" {
		return nil, fmt.Errorf("knock at %s: no Agent Lite node answered there", addr)
	}

	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	var rnd [12]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	nonce := strconv.FormatInt(time.Now().UnixMilli(), 10) + "." + hex.EncodeToString(rnd[:]) + "." + b64url.EncodeToString(key.PublicKey().Bytes())
	sig, err := pp.SignChallenge(nonce, host.AgentID, "", passport.PurposeKnock)
	if err != nil {
		return nil, err
	}
	self := n.Status()
	body := knockRequest{
		PersonID:    pp.PersonID,
		DevicePub:   pp.DevicePub,
		DeviceCert:  pp.DeviceCert,
		DisplayName: pp.DisplayName,
		AgentID:     self.Identity.AgentID,
		AgentName:   self.Identity.AgentName,
		Nonce:       nonce,
		Sig:         sig,
	}
	if self.Running {
		body.Port = self.Identity.Port
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/a2a/knock", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("knock at %s: %w", addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("knock at %s was refused (HTTP %d): %s", addr, resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var ans knockAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&ans); err != nil || ans.ID == "" {
		return nil, fmt.Errorf("knock at %s: unreadable answer", addr)
	}
	return &KnockTicket{ID: ans.ID, Addr: addr, HostAgentID: host.AgentID, HostAgentName: host.AgentName, key: key}, nil
}

// PollKnock asks the host what became of a knock. On approval it opens the
// sealed pairing token.
func (n *Node) PollKnock(ctx context.Context, t *KnockTicket) (KnockResult, error) {
	if t == nil || t.key == nil || t.ID == "" || t.Addr == "" {
		return KnockResult{}, errors.New("not a knock ticket of this process")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+t.Addr+"/a2a/knock/"+t.ID, nil)
	if err != nil {
		return KnockResult{}, err
	}
	resp, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
	if err != nil {
		return KnockResult{}, fmt.Errorf("poll knock at %s: %w", t.Addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return KnockResult{}, fmt.Errorf("poll knock at %s: HTTP %d", t.Addr, resp.StatusCode)
	}
	var ans knockAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&ans); err != nil {
		return KnockResult{}, fmt.Errorf("poll knock at %s: %w", t.Addr, err)
	}
	switch ans.Status {
	case knockPending, knockDenied:
		return KnockResult{Status: ans.Status}, nil
	case knockApproved:
	default:
		return KnockResult{}, fmt.Errorf("poll knock at %s: unknown status %q", t.Addr, ans.Status)
	}
	hostRaw, err1 := b64url.DecodeString(ans.HostKey)
	sealed, err2 := b64url.DecodeString(ans.Sealed)
	sealNonce, err3 := b64url.DecodeString(ans.SealNonce)
	if err1 != nil || err2 != nil || err3 != nil {
		return KnockResult{}, errors.New("the host's answer to the knock is malformed")
	}
	hostPub, err := ecdh.X25519().NewPublicKey(hostRaw)
	if err != nil {
		return KnockResult{}, errors.New("the host's answer to the knock is malformed")
	}
	shared, err := t.key.ECDH(hostPub)
	if err != nil {
		return KnockResult{}, errors.New("the host's answer to the knock is malformed")
	}
	aead, err := knockAEAD(knockSealKey(shared, t.ID))
	if err != nil {
		return KnockResult{}, err
	}
	if len(sealNonce) != aead.NonceSize() {
		return KnockResult{}, errors.New("the host's answer to the knock is malformed")
	}
	tok, err := aead.Open(nil, sealNonce, sealed, []byte(t.ID))
	if err != nil {
		return KnockResult{}, errors.New("the pairing token of this knock was sealed for somebody else")
	}
	return KnockResult{Status: knockApproved, PairingToken: string(tok)}, nil
}
