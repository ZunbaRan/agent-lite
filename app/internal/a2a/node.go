// Package a2a implements zero-config LAN Agent-to-Agent (A2A) discovery and
// messaging for Agent Lite nodes on a local corporate/home network.
//
// When manually enabled by the user, each Agent Lite node exposes:
//   - GET  /a2a/identity : expose this agent's name, ID, host, IP/port & status
//   - POST /a2a/receive  : receive an A2A message from another Agent Lite node
//   - POST /a2a/send     : send an A2A message to a peer by ID, name, or ip:port
//     (loopback callers only)
//   - GET  /a2a/peers    : inspect discovered / verified LAN peers
//   - POST /a2a/pair     : prove, without showing it, that both sides hold the
//     same pairing token (pairing.go)
//   - POST /a2a/knock    : ask to be let in, signed with a passport (knock.go)
//
// /a2a/receive, /a2a/send and /a2a/peers require the shared pairing token and
// fail closed when none is configured. The token is never sent on discovery
// (/a2a/identity), and goes out with a message only after the receiver proved
// that it already holds it. The listener sits behind originguard, which
// refuses DNS-rebinding Host headers and browser cross-origin requests.
//
// Peer discovery combines a UDP LAN broadcast beacon (port 19821) with a fast
// bounded HTTP /a2a/identity sweep of the local /24 subnet (plus manual ip:port
// probing for cross-VLAN corporate networks).
package a2a

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentlite/internal/originguard"
)

const (
	DefaultHTTPPort      = 19820
	DefaultDiscoveryPort = 19821
	HeaderPairingToken   = "X-AgentLite-Token"
	discoverMagic        = "AGENTLITE_A2A_DISCOVER"

	// MaxHop caps the autonomous reply hop depth carried by A2A messages.
	// Agent Lite stops auto-replying at hop >= 2, so a legitimate message never
	// exceeds hop 2; anything above MaxHop is a loop or a forged message and is
	// refused on /a2a/receive, /a2a/send and SendWithHop.
	MaxHop = 3
)

// ErrHopLimit is returned when an A2A message exceeds MaxHop.
var ErrHopLimit = fmt.Errorf("a2a hop exceeds the limit of %d", MaxHop)

// Identity describes an Agent Lite node exposed over the LAN.
type Identity struct {
	AgentID      string    `json:"agent_id"`
	AgentName    string    `json:"agent_name"`
	Hostname     string    `json:"hostname"`
	IP           string    `json:"ip"`
	Port         int       `json:"port"`
	Version      string    `json:"version"`
	Status       string    `json:"status"` // "online" | "offline"
	Capabilities []string  `json:"capabilities,omitempty"`
	StartedAt    time.Time `json:"started_at"`
}

// Addr returns the reachable host:port address for this node.
func (id Identity) Addr() string {
	if id.IP == "" || id.Port <= 0 {
		return ""
	}
	return net.JoinHostPort(id.IP, strconv.Itoa(id.Port))
}

// Peer represents another Agent Lite instance discovered or added on the LAN.
type Peer struct {
	AgentID   string    `json:"agent_id"`
	AgentName string    `json:"agent_name"`
	Hostname  string    `json:"hostname,omitempty"`
	Addr      string    `json:"addr"`   // ip:port
	Status    string    `json:"status"` // "online" | "offline"
	Version   string    `json:"version,omitempty"`
	LatencyMs int64     `json:"latency_ms,omitempty"`
	LastSeen  time.Time `json:"last_seen"`
	Manual    bool      `json:"manual,omitempty"`
}

// Message is one A2A message exchanged between two Agent Lite instances.
type Message struct {
	ID          string    `json:"id"`
	Direction   string    `json:"direction,omitempty"` // "in" | "out" (local log only)
	FromAgentID string    `json:"from_agent_id"`
	FromName    string    `json:"from_name"`
	FromAddr    string    `json:"from_addr"`
	ToAgentID   string    `json:"to_agent_id,omitempty"`
	ToName      string    `json:"to_name,omitempty"`
	ToAddr      string    `json:"to_addr,omitempty"`
	Subject     string    `json:"subject,omitempty"`
	Body        string    `json:"body"`
	Kind        string    `json:"kind,omitempty"` // "chat" | "question" | "reply" | "ping"
	ThreadID    string    `json:"thread_id,omitempty"`
	ReplyTo     string    `json:"reply_to,omitempty"`
	Hop         int       `json:"hop,omitempty"` // autonomous reply hop depth (anti-loop guard)
	SentAt      time.Time `json:"sent_at"`
}

// ReceiveAck is returned by POST /a2a/receive.
type ReceiveAck struct {
	OK           bool      `json:"ok"`
	MessageID    string    `json:"message_id"`
	ReceiverID   string    `json:"receiver_id"`
	ReceiverName string    `json:"receiver_name"`
	ReceivedAt   time.Time `json:"received_at"`
}

// StatusSnapshot summarizes the local A2A node state for UI & tools.
type StatusSnapshot struct {
	Running        bool      `json:"running"`
	Identity       Identity  `json:"identity"`
	ListenAddr     string    `json:"listen_addr,omitempty"`
	OnlinePeers    int       `json:"online_peers"`
	TotalPeers     int       `json:"total_peers"`
	MessageCount   int       `json:"message_count"`
	LastError      string    `json:"last_error,omitempty"`
	DiscoveryPort  int       `json:"discovery_port"`
	LastScanAt     time.Time `json:"last_scan_at,omitempty"`
	PairingEnabled bool      `json:"pairing_enabled,omitempty"`
}

// NodeConfig configures a LAN A2A Node with optional pairing token authentication.
type NodeConfig struct {
	AgentID      string
	AgentName    string
	Version      string
	PairingToken string
}

// Node hosts the local LAN A2A HTTP endpoints, UDP discovery responder, peer
// directory, and recent message log.
type Node struct {
	mu            sync.RWMutex
	id            Identity
	running       bool
	listenAddr    string
	lastErr       string
	lastScanAt    time.Time
	discoveryPort int
	disableUDP    bool
	pairingToken  string

	httpSrv   *http.Server
	httpLn    net.Listener
	udpConn   *net.UDPConn
	stopCh    chan struct{}
	peers     map[string]*Peer // keyed by normalized addr ("ip:port")
	messages  []Message
	onReceive func(Message)
	onChange  func()

	// verified holds the peers that proved they hold the pairing token.
	verified    map[string]verifiedPeer
	knocks      map[string]*Knock
	knockNonces map[string]time.Time
	limiter     rateWindow
}

// NewNode creates an initially stopped LAN A2A node.
func NewNode(agentID, agentName, version string) *Node {
	host, _ := os.Hostname()
	if strings.TrimSpace(agentName) == "" {
		agentName = "Agent Lite"
	}
	if strings.TrimSpace(agentID) == "" {
		agentID = newID("ag")
	}
	return &Node{
		id: Identity{
			AgentID:      agentID,
			AgentName:    agentName,
			Hostname:     host,
			IP:           detectLocalIPv4(),
			Port:         DefaultHTTPPort,
			Version:      version,
			Status:       "offline",
			Capabilities: []string{"a2a_identity", "a2a_receive", "a2a_send", "a2a_discover"},
		},
		discoveryPort: DefaultDiscoveryPort,
		peers:         map[string]*Peer{},
	}
}

// NewNodeWithConfig creates an initially stopped LAN A2A node using cfg.
func NewNodeWithConfig(cfg NodeConfig) *Node {
	n := NewNode(cfg.AgentID, cfg.AgentName, cfg.Version)
	n.SetPairingToken(cfg.PairingToken)
	return n
}

// SetPairingToken configures the shared pairing token required on protected
// incoming A2A endpoints and attached to outbound A2A requests. With an empty
// token the protected endpoints (/a2a/receive, /a2a/send, /a2a/peers) refuse
// every request: an unpaired node never accepts unauthenticated messages.
func (n *Node) SetPairingToken(token string) {
	n.mu.Lock()
	n.pairingToken = strings.TrimSpace(token)
	n.verified = nil // proofs were made with the previous token
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// PairingToken returns the currently configured pairing token.
func (n *Node) PairingToken() string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.pairingToken
}

// verifyPairingToken reports whether r carries the configured pairing token.
// It fails closed: no configured token, or no presented token, never verifies.
func (n *Node) verifyPairingToken(r *http.Request) bool {
	tok := n.PairingToken()
	if tok == "" {
		return false
	}
	got := strings.TrimSpace(r.Header.Get(HeaderPairingToken))
	if got == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(tok)) == 1
}

// writeUnauthorized explains why a protected endpoint refused the request.
func (n *Node) writeUnauthorized(w http.ResponseWriter) {
	if n.PairingToken() == "" {
		http.Error(w, "unauthorized: LAN A2A pairing token is not configured on this node", http.StatusUnauthorized)
		return
	}
	http.Error(w, "unauthorized: invalid or missing pairing token", http.StatusUnauthorized)
}

func (n *Node) attachPairingHeader(req *http.Request) {
	if tok := n.PairingToken(); tok != "" {
		req.Header.Set(HeaderPairingToken, tok)
	}
}

// SetCallbacks installs optional receive and state-change callbacks.
func (n *Node) SetCallbacks(onReceive func(Message), onChange func()) {
	n.mu.Lock()
	n.onReceive = onReceive
	n.onChange = onChange
	n.mu.Unlock()
}

// UpdateIdentity updates the node's exposed agent name / ID live without restart.
func (n *Node) UpdateIdentity(agentID, agentName string) {
	n.mu.Lock()
	if strings.TrimSpace(agentID) != "" {
		n.id.AgentID = strings.TrimSpace(agentID)
	}
	if strings.TrimSpace(agentName) != "" {
		n.id.AgentName = strings.TrimSpace(agentName)
	}
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// Start binds the LAN HTTP listener on 0.0.0.0:<port> (port=0 picks an ephemeral
// port) and starts the UDP discovery responder when enabled.
func (n *Node) Start(port int) error {
	n.mu.Lock()
	if n.running {
		n.mu.Unlock()
		return nil
	}
	if port < 0 {
		port = DefaultHTTPPort
	}
	bindAddr := fmt.Sprintf("0.0.0.0:%d", port)
	ln, err := net.Listen("tcp", bindAddr)
	if err != nil {
		n.lastErr = err.Error()
		n.mu.Unlock()
		return err
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	mux := http.NewServeMux()
	mux.HandleFunc("/a2a/identity", n.handleIdentity)
	mux.HandleFunc("/a2a/health", n.handleIdentity)
	mux.HandleFunc("/a2a/receive", n.handleReceive)
	mux.HandleFunc("/a2a/send", n.handleSend)
	mux.HandleFunc("/a2a/peers", n.handlePeers)
	mux.HandleFunc("/a2a/pair", n.handlePair)
	mux.HandleFunc("/a2a/knock", n.handleKnock)
	mux.HandleFunc("/a2a/knock/", n.handleKnockStatus)

	srv := &http.Server{
		// The guard refuses DNS-rebinding Hosts and browser cross-origin
		// requests; LAN peers and local tools send no Origin and pass.
		Handler:           originguard.Middleware(originguard.Config{AllowedHosts: localHostAliases()}, mux),
		ReadHeaderTimeout: 5 * time.Second,
	}
	stopCh := make(chan struct{})
	n.httpLn = ln
	n.httpSrv = srv
	n.stopCh = stopCh
	n.running = true
	n.lastErr = ""
	n.id.IP = detectLocalIPv4()
	n.id.Port = actualPort
	n.id.Status = "online"
	n.id.StartedAt = time.Now()
	n.listenAddr = net.JoinHostPort(n.id.IP, strconv.Itoa(actualPort))
	disableUDP := n.disableUDP
	discPort := n.discoveryPort
	cb := n.onChange
	n.mu.Unlock()

	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			n.mu.Lock()
			n.lastErr = err.Error()
			n.mu.Unlock()
		}
	}()

	if !disableUDP && discPort > 0 {
		go n.serveUDPDiscovery(discPort, stopCh)
	}

	if cb != nil {
		cb()
	}
	return nil
}

// Stop shuts down the LAN HTTP server and UDP discovery listener cleanly.
func (n *Node) Stop() {
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		return
	}
	srv := n.httpSrv
	udp := n.udpConn
	stopCh := n.stopCh
	n.running = false
	n.httpSrv = nil
	n.httpLn = nil
	n.udpConn = nil
	n.stopCh = nil
	n.id.Status = "offline"
	n.listenAddr = ""
	cb := n.onChange
	n.mu.Unlock()

	if stopCh != nil {
		close(stopCh)
	}
	if udp != nil {
		_ = udp.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = srv.Shutdown(ctx)
		cancel()
	}
	if cb != nil {
		cb()
	}
}

// Status returns a consistent snapshot of the node's state.
func (n *Node) Status() StatusSnapshot {
	n.mu.RLock()
	defer n.mu.RUnlock()
	online := 0
	for _, p := range n.peers {
		if p.Status == "online" {
			online++
		}
	}
	return StatusSnapshot{
		Running:        n.running,
		Identity:       n.id,
		ListenAddr:     n.listenAddr,
		OnlinePeers:    online,
		TotalPeers:     len(n.peers),
		MessageCount:   len(n.messages),
		LastError:      n.lastErr,
		DiscoveryPort:  n.discoveryPort,
		LastScanAt:     n.lastScanAt,
		PairingEnabled: n.pairingToken != "",
	}
}

// Peers returns all known peers sorted by online status then name.
func (n *Node) Peers() []Peer {
	n.mu.RLock()
	out := make([]Peer, 0, len(n.peers))
	for _, p := range n.peers {
		out = append(out, *p)
	}
	n.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Status != out[j].Status {
			return out[i].Status == "online"
		}
		if out[i].AgentName != out[j].AgentName {
			return out[i].AgentName < out[j].AgentName
		}
		return out[i].Addr < out[j].Addr
	})
	return out
}

// Messages returns recent A2A messages (newest first), optionally filtered by peer addr/id.
func (n *Node) Messages(peerFilter string, limit int) []Message {
	pf := strings.ToLower(strings.TrimSpace(peerFilter))
	n.mu.RLock()
	all := slices.Clone(n.messages)
	n.mu.RUnlock()
	var out []Message
	for _, m := range all {
		if pf != "" {
			if !strings.EqualFold(m.FromAgentID, pf) && !strings.EqualFold(m.ToAgentID, pf) &&
				!strings.EqualFold(m.FromAddr, pf) && !strings.EqualFold(m.ToAddr, pf) &&
				!strings.EqualFold(m.FromName, pf) && !strings.EqualFold(m.ToName, pf) {
				continue
			}
		}
		out = append(out, m)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

// RemovePeer removes a peer from the local directory.
func (n *Node) RemovePeer(addr string) {
	key := normalizePeerAddr(addr, DefaultHTTPPort)
	n.mu.Lock()
	delete(n.peers, key)
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
}

// ProbePeer calls GET http://<addr>/a2a/identity to verify a peer's online
// status, name, agent ID, and round-trip latency. The request carries no
// pairing token: whoever answers there has proved nothing yet.
func (n *Node) ProbePeer(ctx context.Context, rawAddr string, manual bool) (Peer, error) {
	addr := normalizePeerAddr(rawAddr, n.currentPort())
	if addr == "" {
		return Peer{}, errors.New("peer address is required (e.g. 192.168.1.50:19820)")
	}
	client := &http.Client{Timeout: 1200 * time.Millisecond}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/a2a/identity", nil)
	if err != nil {
		return Peer{}, err
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		n.markPeerOffline(addr)
		return Peer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		n.markPeerOffline(addr)
		return Peer{}, fmt.Errorf("peer %s returned HTTP %d", addr, resp.StatusCode)
	}
	var id Identity
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&id); err != nil {
		return Peer{}, fmt.Errorf("decode peer identity: %w", err)
	}
	if id.AgentID == "" {
		return Peer{}, fmt.Errorf("peer %s did not return an agent_id", addr)
	}
	// Ignore probing our own node.
	selfID := n.Status().Identity.AgentID
	if id.AgentID == selfID {
		return Peer{}, errors.New("cannot add self as peer")
	}
	lat := time.Since(start).Milliseconds()
	if lat <= 0 {
		lat = 1
	}
	peer := Peer{
		AgentID:   id.AgentID,
		AgentName: id.AgentName,
		Hostname:  id.Hostname,
		Addr:      addr,
		Status:    "online",
		Version:   id.Version,
		LatencyMs: lat,
		LastSeen:  time.Now(),
		Manual:    manual,
	}
	n.upsertPeer(peer)
	return peer, nil
}

// Discover scans the LAN for other running Agent Lite nodes via:
//  1. Re-verifying all existing/manual peers
//  2. UDP LAN broadcast beacon (port 19821)
//  3. Fast parallel HTTP /a2a/identity sweep of the local /24 subnet on scanPort
func (n *Node) Discover(ctx context.Context, scanPort int) []Peer {
	if scanPort <= 0 {
		scanPort = n.currentPort()
	}
	if scanPort <= 0 {
		scanPort = DefaultHTTPPort
	}
	// 1. Re-verify existing peers concurrently.
	existing := n.Peers()
	var wg sync.WaitGroup
	for _, ep := range existing {
		ep := ep
		wg.Add(1)
		go func() {
			defer wg.Done()
			pctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
			defer cancel()
			_, _ = n.ProbePeer(pctx, ep.Addr, ep.Manual)
		}()
	}

	// 2. UDP LAN broadcast discovery (fast when LAN permits broadcast).
	n.mu.RLock()
	disableUDP := n.disableUDP
	discPort := n.discoveryPort
	n.mu.RUnlock()
	if !disableUDP && discPort > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n.udpBroadcastDiscover(ctx, discPort)
		}()
	}

	// 3. Fast local /24 HTTP probe sweep (works even when corporate Wi-Fi drops UDP broadcast).
	if !disableUDP {
		wg.Add(1)
		go func() {
			defer wg.Done()
			n.scanLocalSubnets(ctx, scanPort)
		}()
	}

	wg.Wait()
	n.mu.Lock()
	n.lastScanAt = time.Now()
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
	return n.Peers()
}

// Send dispatches an A2A message to target (matching peer AgentID, AgentName,
// or direct ip:port) via HTTP POST /a2a/receive with hop 0.
func (n *Node) Send(ctx context.Context, target, subject, body, kind, threadID, replyTo string) (Message, ReceiveAck, error) {
	return n.SendWithHop(ctx, target, subject, body, kind, threadID, replyTo, 0)
}

// SendWithHop dispatches an A2A message carrying an explicit autonomous reply
// hop depth (used by the receiver to prevent infinite agent-to-agent ping-pong).
func (n *Node) SendWithHop(ctx context.Context, target, subject, body, kind, threadID, replyTo string, hop int) (Message, ReceiveAck, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return Message{}, ReceiveAck{}, errors.New("message body is required")
	}
	if hop < 0 {
		hop = 0
	}
	if hop > MaxHop {
		return Message{}, ReceiveAck{}, ErrHopLimit
	}
	peer, err := n.resolveTarget(ctx, target)
	if err != nil {
		return Message{}, ReceiveAck{}, err
	}
	if kind == "" {
		kind = "chat"
	}
	if threadID == "" {
		threadID = newID("thr")
	}
	self := n.Status().Identity
	msg := Message{
		ID:          newID("msg"),
		Direction:   "out",
		FromAgentID: self.AgentID,
		FromName:    self.AgentName,
		FromAddr:    self.Addr(),
		ToAgentID:   peer.AgentID,
		ToName:      peer.AgentName,
		ToAddr:      peer.Addr,
		Subject:     strings.TrimSpace(subject),
		Body:        body,
		Kind:        kind,
		ThreadID:    threadID,
		ReplyTo:     strings.TrimSpace(replyTo),
		Hop:         hop,
		SentAt:      time.Now(),
	}

	payload, err := json.Marshal(msg)
	if err != nil {
		return Message{}, ReceiveAck{}, err
	}
	// The message and the pairing token go only to a node that proved it
	// holds the token already.
	if err := n.verifyPeerPairing(ctx, peer.Addr); err != nil {
		return Message{}, ReceiveAck{}, fmt.Errorf("send to %s (%s): %w", peer.AgentName, peer.Addr, err)
	}
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+peer.Addr+"/a2a/receive", bytes.NewReader(payload))
	if err != nil {
		return Message{}, ReceiveAck{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	n.attachPairingHeader(req)
	resp, err := client.Do(req)
	if err != nil {
		n.markPeerOffline(peer.Addr)
		return Message{}, ReceiveAck{}, fmt.Errorf("send to %s (%s): %w", peer.AgentName, peer.Addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusUnauthorized {
			n.forgetVerified(peer.Addr)
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return Message{}, ReceiveAck{}, fmt.Errorf("peer %s rejected message (HTTP %d): %s", peer.Addr, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var ack ReceiveAck
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&ack); err != nil {
		return Message{}, ReceiveAck{}, fmt.Errorf("decode receive ack: %w", err)
	}
	if ack.ReceiverID != "" {
		msg.ToAgentID = ack.ReceiverID
	}
	if ack.ReceiverName != "" {
		msg.ToName = ack.ReceiverName
	}
	n.appendMessage(msg)
	return msg, ack, nil
}

func (n *Node) resolveTarget(ctx context.Context, target string) (Peer, error) {
	t := strings.TrimSpace(target)
	if t == "" {
		return Peer{}, errors.New("target peer (name, agent_id, or ip:port) is required")
	}
	n.mu.RLock()
	for _, p := range n.peers {
		if strings.EqualFold(p.AgentID, t) || strings.EqualFold(p.AgentName, t) || strings.EqualFold(p.Addr, t) {
			cp := *p
			n.mu.RUnlock()
			return cp, nil
		}
	}
	n.mu.RUnlock()
	// Fallback: treat target as direct ip or ip:port and probe it live.
	return n.ProbePeer(ctx, t, true)
}

// ---------- HTTP Handlers ----------

func (n *Node) handleIdentity(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	st := n.Status()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(st.Identity)
}

func (n *Node) handlePeers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !n.verifyPairingToken(r) {
		n.writeUnauthorized(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"self":  n.Status().Identity,
		"peers": n.Peers(),
	})
}

func (n *Node) handleReceive(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !n.verifyPairingToken(r) {
		n.writeUnauthorized(w)
		return
	}
	var msg Message
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&msg); err != nil {
		http.Error(w, "invalid JSON message: "+err.Error(), http.StatusBadRequest)
		return
	}
	msg.Body = strings.TrimSpace(msg.Body)
	if msg.Body == "" {
		http.Error(w, "message body is required", http.StatusBadRequest)
		return
	}
	if msg.Hop < 0 {
		msg.Hop = 0
	}
	if msg.Hop > MaxHop {
		http.Error(w, ErrHopLimit.Error(), http.StatusUnprocessableEntity)
		return
	}
	if msg.ID == "" {
		msg.ID = newID("msg")
	}
	if msg.SentAt.IsZero() {
		msg.SentAt = time.Now()
	}
	if msg.Kind == "" {
		msg.Kind = "chat"
	}
	if msg.ThreadID == "" {
		msg.ThreadID = newID("thr")
	}
	if msg.FromAddr == "" {
		if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
			msg.FromAddr = net.JoinHostPort(host, strconv.Itoa(DefaultHTTPPort))
		}
	}
	if msg.FromName == "" {
		msg.FromName = msg.FromAgentID
		if msg.FromName == "" {
			msg.FromName = msg.FromAddr
		}
	}
	self := n.Status().Identity
	msg.Direction = "in"
	msg.ToAgentID = self.AgentID
	msg.ToName = self.AgentName
	msg.ToAddr = self.Addr()

	// Automatically remember the sender as an online LAN peer.
	if msg.FromAddr != "" && msg.FromAgentID != self.AgentID {
		n.upsertPeer(Peer{
			AgentID:   msg.FromAgentID,
			AgentName: msg.FromName,
			Addr:      normalizePeerAddr(msg.FromAddr, DefaultHTTPPort),
			Status:    "online",
			LastSeen:  time.Now(),
		})
	}
	n.appendMessage(msg)

	n.mu.RLock()
	onRecv := n.onReceive
	n.mu.RUnlock()
	if onRecv != nil {
		onRecv(msg)
	}

	ack := ReceiveAck{
		OK:           true,
		MessageID:    msg.ID,
		ReceiverID:   self.AgentID,
		ReceiverName: self.AgentName,
		ReceivedAt:   time.Now(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ack)
}

func (n *Node) handleSend(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// /a2a/send makes this node speak for its owner, so only local processes
	// may drive it, never a LAN peer.
	if !originguard.IsLoopbackRemote(r) {
		http.Error(w, "forbidden: /a2a/send only accepts requests from this machine", http.StatusForbidden)
		return
	}
	if !n.verifyPairingToken(r) {
		n.writeUnauthorized(w)
		return
	}
	var req struct {
		Target   string `json:"target"`
		Subject  string `json:"subject,omitempty"`
		Body     string `json:"body"`
		Kind     string `json:"kind,omitempty"`
		ThreadID string `json:"thread_id,omitempty"`
		ReplyTo  string `json:"reply_to,omitempty"`
		Hop      int    `json:"hop,omitempty"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Target) == "" {
		http.Error(w, "target is required", http.StatusBadRequest)
		return
	}
	if req.Hop < 0 || req.Hop > MaxHop {
		http.Error(w, ErrHopLimit.Error(), http.StatusUnprocessableEntity)
		return
	}
	msg, ack, err := n.SendWithHop(r.Context(), req.Target, req.Subject, req.Body, req.Kind, req.ThreadID, req.ReplyTo, req.Hop)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":      true,
		"message": msg,
		"ack":     ack,
	})
}

// ---------- UDP & Subnet Discovery Helpers ----------

func (n *Node) serveUDPDiscovery(port int, stopCh <-chan struct{}) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: port})
	if err != nil {
		return
	}
	n.mu.Lock()
	if !n.running {
		n.mu.Unlock()
		_ = conn.Close()
		return
	}
	n.udpConn = conn
	n.mu.Unlock()

	buf := make([]byte, 2048)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
		k, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		if strings.TrimSpace(string(buf[:k])) != discoverMagic {
			continue
		}
		id := n.Status().Identity
		if payload, err := json.Marshal(id); err == nil {
			_, _ = conn.WriteToUDP(payload, remote)
		}
	}
}

func (n *Node) udpBroadcastDiscover(ctx context.Context, discPort int) {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()

	targets := []string{fmt.Sprintf("255.255.255.255:%d", discPort)}
	for _, bcast := range localBroadcastIPs() {
		targets = append(targets, net.JoinHostPort(bcast, strconv.Itoa(discPort)))
	}
	for _, dst := range targets {
		if ua, err := net.ResolveUDPAddr("udp4", dst); err == nil {
			_, _ = conn.WriteToUDP([]byte(discoverMagic), ua)
		}
	}

	deadline := time.Now().Add(550 * time.Millisecond)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	buf := make([]byte, 4096)
	selfID := n.Status().Identity.AgentID
	for time.Now().Before(deadline) {
		_ = conn.SetReadDeadline(deadline)
		k, remote, err := conn.ReadFromUDP(buf)
		if err != nil {
			break
		}
		var id Identity
		if err := json.Unmarshal(buf[:k], &id); err != nil || id.AgentID == "" || id.AgentID == selfID {
			continue
		}
		ip := id.IP
		if ip == "" || ip == "127.0.0.1" {
			ip = remote.IP.String()
		}
		port := id.Port
		if port <= 0 {
			port = DefaultHTTPPort
		}
		n.upsertPeer(Peer{
			AgentID:   id.AgentID,
			AgentName: id.AgentName,
			Hostname:  id.Hostname,
			Addr:      net.JoinHostPort(ip, strconv.Itoa(port)),
			Status:    "online",
			Version:   id.Version,
			LastSeen:  time.Now(),
		})
	}
}

func (n *Node) scanLocalSubnets(ctx context.Context, port int) {
	ips := localSubnetScanTargets()
	if len(ips) == 0 {
		return
	}
	sem := make(chan struct{}, 64)
	var wg sync.WaitGroup
	client := &http.Client{Timeout: 260 * time.Millisecond}
	selfID := n.Status().Identity.AgentID

	for _, ip := range ips {
		ip := ip
		select {
		case <-ctx.Done():
			return
		case sem <- struct{}{}:
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			addr := net.JoinHostPort(ip, strconv.Itoa(port))
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/a2a/identity", nil)
			if err != nil {
				return
			}
			start := time.Now()
			resp, err := client.Do(req)
			if err != nil {
				return
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				return
			}
			var id Identity
			if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&id); err != nil || id.AgentID == "" || id.AgentID == selfID {
				return
			}
			lat := time.Since(start).Milliseconds()
			if lat <= 0 {
				lat = 1
			}
			n.upsertPeer(Peer{
				AgentID:   id.AgentID,
				AgentName: id.AgentName,
				Hostname:  id.Hostname,
				Addr:      addr,
				Status:    "online",
				Version:   id.Version,
				LatencyMs: lat,
				LastSeen:  time.Now(),
			})
		}()
	}
	wg.Wait()
}

// ---------- Internal Helpers ----------

func (n *Node) currentPort() int {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.id.Port
}

func (n *Node) upsertPeer(p Peer) {
	key := normalizePeerAddr(p.Addr, DefaultHTTPPort)
	if key == "" {
		return
	}
	p.Addr = key
	n.mu.Lock()
	if prev, ok := n.peers[key]; ok && prev.Manual {
		p.Manual = true
	}
	cp := p
	n.peers[key] = &cp
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (n *Node) markPeerOffline(addr string) {
	key := normalizePeerAddr(addr, DefaultHTTPPort)
	n.mu.Lock()
	if p, ok := n.peers[key]; ok {
		p.Status = "offline"
	}
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func (n *Node) appendMessage(m Message) {
	n.mu.Lock()
	n.messages = append([]Message{m}, n.messages...)
	if len(n.messages) > 200 {
		n.messages = n.messages[:200]
	}
	cb := n.onChange
	n.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func normalizePeerAddr(raw string, defaultPort int) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "http://")
	s = strings.TrimPrefix(s, "https://")
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return ""
	}
	if _, _, err := net.SplitHostPort(s); err == nil {
		return s
	}
	if defaultPort <= 0 {
		defaultPort = DefaultHTTPPort
	}
	return net.JoinHostPort(s, strconv.Itoa(defaultPort))
}

// localHostAliases lists this machine's own names (hostname and its mDNS
// ".local" form) so peers that address the node by name pass the Host check.
// mDNS names resolve only on the LAN, so they can't be used for DNS rebinding
// from the internet.
func localHostAliases() []string {
	out := []string{"host.docker.internal", "host.containers.internal"}
	host, err := os.Hostname()
	if err != nil {
		return out
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" {
		return out
	}
	out = append(out, host)
	if short, _, found := strings.Cut(host, "."); found && short != "" {
		host = short
		out = append(out, short)
	}
	if !strings.HasSuffix(host, ".local") {
		out = append(out, host+".local")
	}
	return out
}

func detectLocalIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			return v4.String()
		}
	}
	return "127.0.0.1"
}

func localBroadcastIPs() []string {
	var out []string
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, _ := iface.Addrs()
		for _, a := range addrs {
			ipNet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || len(ipNet.Mask) != 4 {
				continue
			}
			bc := net.IPv4(
				v4[0]|^ipNet.Mask[0],
				v4[1]|^ipNet.Mask[1],
				v4[2]|^ipNet.Mask[2],
				v4[3]|^ipNet.Mask[3],
			).String()
			if !slices.Contains(out, bc) {
				out = append(out, bc)
			}
		}
	}
	return out
}

func localSubnetScanTargets() []string {
	selfIP := detectLocalIPv4()
	v4 := net.ParseIP(selfIP).To4()
	if v4 == nil || v4.IsLoopback() {
		return nil
	}
	out := make([]string, 0, 253)
	for last := 1; last <= 254; last++ {
		if byte(last) == v4[3] {
			continue
		}
		out = append(out, fmt.Sprintf("%d.%d.%d.%d", v4[0], v4[1], v4[2], last))
	}
	return out
}

func newID(prefix string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}
