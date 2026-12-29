package lanhub

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"agentlite/internal/originguard"
)

const (
	DefaultBeaconUDPPort = 19822
	beaconDiscoverMagic  = "AGENTLITE_LANHUB_DISCOVER_V1"
	beaconAnnouncePrefix = "AGENTLITE_LANHUB_ROOM_V1 "
)

// RoomSummary describes a hosted or discovered LAN room.
type RoomSummary struct {
	RoomID       string   `json:"room_id"`
	ModuleID     string   `json:"module_id"`
	Kind         string   `json:"kind"` // "game" | "collab" | "custom"
	Name         string   `json:"name"`
	HostID       string   `json:"host_id"`
	HostName     string   `json:"host_name"`
	HostAddr     string   `json:"host_addr"` // ip:port
	WSURL        string   `json:"ws_url,omitempty"`
	InviteURL    string   `json:"invite_url,omitempty"`
	TickHz       int      `json:"tick_hz"`
	DefaultRole  string   `json:"default_role"`
	PeerCount    int      `json:"peer_count"`
	AllAddresses []string `json:"all_addresses,omitempty"`
	UpdatedAtMs  int64    `json:"updated_at_ms"`
}

// RoomSpec configures a new hosted Room.
type RoomSpec struct {
	RoomID      string
	ModuleID    string
	Kind        string // "game" | "collab" | "custom"
	Name        string
	HostID      string
	HostName    string
	TickHz      int    // default 30 for "game"
	DefaultRole string // default "player" for game, "commenter" for collab
	ShareToken  string // optional invite token

	// Optional Go hooks for in-process native modules (e.g. Pixel Stroll, Koi Pond, Studio).
	BuildHostWorld func() (world map[string]any, hostEntity *EntityState)
	OnClientEntity func(peer Participant, state EntityState)
	OnRoomEvent    func(peer Participant, ev RoomEvent) (reply map[string]any)
	OnPeersChanged func(peers []Participant)

	// Authenticate, when set, decides who may join and as whom: it replaces
	// the share token, and the identity and role a client claims in its query
	// or in its messages are ignored. ok == false refuses the connection. It
	// runs again before every room event, so a role that changed or a token
	// that was revoked takes effect on a connection that is already open.
	// nil keeps the LAN behaviour.
	Authenticate func(req *http.Request) (who Participant, ok bool)

	// OpenJoin announces the room's share token on the LAN: UDP discovery
	// replies and announcements then carry the tokenized WSURL and InviteURL,
	// so anyone on the network can find and join the room. Off by default:
	// discovery tells that the room exists and where, and joining takes an
	// invite.
	OpenJoin bool
	// EnforceCommenterAllowlist makes a "commenter" of a room without
	// Authenticate able to send comment events and comment ops only, as in
	// an authenticated room. A "viewer" can never change a room's state,
	// whatever this says.
	EnforceCommenterAllowlist bool

	// Durable gives the room an operation log that outlives its connections
	// (durable.go). nil keeps the room ephemeral.
	Durable DurableStore
	// ValidateOp may refuse an op before it gets a sequence number. It runs
	// with the op log locked, in the order the ops will have.
	ValidateOp func(peer Participant, op Op) error
	// OnOp applies an accepted op to the host's state, in sequence order,
	// after it was written to the log. Its result is the sender's reply.
	OnOp func(peer Participant, op Op) (reply map[string]any)
	// Snapshot returns the host's state for a checkpoint. With
	// CheckpointEvery > 0 the room takes one after that many ops.
	Snapshot        func() (state json.RawMessage, err error)
	CheckpointEvery int
}

type roomPeerConn struct {
	info       Participant
	req        *http.Request // the upgrade request, kept only when RoomSpec.Authenticate is set
	ws         *WSConn
	entityMu   sync.Mutex
	lastEntity *EntityState
	hasEntity  bool
}

// Room is a live authoritative multiplayer or collaborative session.
type Room struct {
	spec       RoomSpec
	hub        *Hub
	shareToken string
	customAddr string // optional custom ip:port when mounted on a dedicated listener

	mu         sync.RWMutex
	closed     bool
	stopCh     chan struct{}
	tickSeq    uint64
	eventSeq   int64
	peers      map[string]*roomPeerConn
	cursors    map[string]CursorState
	activities []AgentTrajectoryEvent
	eventLog   []RoomEvent

	// The durable op log (durable.go). opMu is taken before mu, never after,
	// and never by the cursor, entity and tick paths.
	opMu         sync.Mutex
	opClosed     bool
	opSeq        int64
	opLog        []Op // the ops after the checkpoint
	opIDs        map[string]int64
	opIDOrder    []string
	opCheckpoint Checkpoint
	opsSinceCkpt int
}

// Hub coordinates all LAN rooms, shared HTTP/WebSocket serving, and UDP LAN discovery.
type Hub struct {
	mu         sync.RWMutex
	closed     bool
	rooms      map[string]*Room
	byToken    map[string]*Room
	discovered map[string]RoomSummary // key: hostAddr + "/" + roomID

	lanLn   net.Listener
	lanSrv  *http.Server
	lanPort int

	udpConn   *net.UDPConn
	udpPort   int
	udpStopCh chan struct{}
}

func NewHub() *Hub {
	return &Hub{
		rooms:      map[string]*Room{},
		byToken:    map[string]*Room{},
		discovered: map[string]RoomSummary{},
	}
}

// EnsureLANListener starts the shared 0.0.0.0 LAN HTTP/WebSocket server on demand.
func (h *Hub) EnsureLANListener() (int, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, errors.New("lanhub is closed")
	}
	if h.lanLn != nil {
		return h.lanPort, nil
	}
	ln, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{
		Handler:           h.httpHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	h.lanLn = ln
	h.lanSrv = srv
	h.lanPort = port
	go func() { _ = srv.Serve(ln) }()
	h.startUDPBeaconLocked()
	return port, nil
}

func (h *Hub) startUDPBeaconLocked() {
	if h.udpConn != nil {
		return
	}
	addr := &net.UDPAddr{IP: net.IPv4zero, Port: DefaultBeaconUDPPort}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		// Fall back to ephemeral UDP port if another instance on the same machine owns 19822.
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
		if err != nil {
			return
		}
	}
	h.udpConn = conn
	h.udpPort = conn.LocalAddr().(*net.UDPAddr).Port
	stopCh := make(chan struct{})
	h.udpStopCh = stopCh
	go h.udpReadLoop(conn, stopCh)
}

func (h *Hub) udpReadLoop(conn *net.UDPConn, stopCh <-chan struct{}) {
	buf := make([]byte, 4096)
	for {
		select {
		case <-stopCh:
			return
		default:
		}
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		line := strings.TrimSpace(string(buf[:n]))
		if strings.HasPrefix(line, beaconDiscoverMagic) {
			modFilter := strings.TrimSpace(strings.TrimPrefix(line, beaconDiscoverMagic))
			for _, sum := range h.announcedRooms(modFilter) {
				raw, err := json.Marshal(sum)
				if err == nil {
					_, _ = conn.WriteToUDP([]byte(beaconAnnouncePrefix+string(raw)), raddr)
				}
			}
			continue
		}
		if strings.HasPrefix(line, beaconAnnouncePrefix) {
			var sum RoomSummary
			if json.Unmarshal([]byte(strings.TrimPrefix(line, beaconAnnouncePrefix)), &sum) == nil && sum.RoomID != "" {
				h.RecordDiscoveredRoom(sum)
			}
		}
	}
}

// announcedRooms is ListRooms as the LAN may see it over UDP: without share
// tokens, except for the rooms that chose OpenJoin.
func (h *Hub) announcedRooms(moduleFilter string) []RoomSummary {
	h.mu.RLock()
	rooms := make([]*Room, 0, len(h.rooms))
	for _, rm := range h.rooms {
		if moduleFilter == "" || rm.spec.ModuleID == moduleFilter {
			rooms = append(rooms, rm)
		}
	}
	h.mu.RUnlock()
	out := make([]RoomSummary, 0, len(rooms))
	for _, rm := range rooms {
		out = append(out, rm.AnnounceSummary())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RoomID < out[j].RoomID })
	return out
}

// BroadcastRoomAnnounce sends a non-blocking UDP broadcast of a hosted room on
// the local subnet. A broadcast reaches every machine of the subnet, so the
// share token is taken out of the URLs unless the room is one of this hub's
// that chose OpenJoin.
func (h *Hub) BroadcastRoomAnnounce(sum RoomSummary) {
	open := false
	if rm := h.GetRoom(sum.RoomID); rm != nil {
		open = rm.spec.OpenJoin
	}
	if !open {
		sum.WSURL = stripTokenParam(sum.WSURL)
		sum.InviteURL = stripTokenParam(sum.InviteURL)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err != nil {
		return
	}
	defer conn.Close()
	raw, err := json.Marshal(sum)
	if err != nil {
		return
	}
	pkt := []byte(beaconAnnouncePrefix + string(raw))
	_ = conn.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
	_, _ = conn.WriteToUDP(pkt, &net.UDPAddr{IP: net.IPv4bcast, Port: DefaultBeaconUDPPort})
}

// DiscoverLANRooms sends a UDP broadcast probe and collects responding LAN rooms within `timeout`.
func (h *Hub) DiscoverLANRooms(ctx context.Context, moduleFilter string) []RoomSummary {
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4zero, Port: 0})
	if err == nil {
		defer conn.Close()
		probe := beaconDiscoverMagic
		if strings.TrimSpace(moduleFilter) != "" {
			probe += " " + strings.TrimSpace(moduleFilter)
		}
		_ = conn.SetWriteDeadline(time.Now().Add(150 * time.Millisecond))
		_, _ = conn.WriteToUDP([]byte(probe), &net.UDPAddr{IP: net.IPv4bcast, Port: DefaultBeaconUDPPort})
		_, _ = conn.WriteToUDP([]byte(probe), &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: DefaultBeaconUDPPort})

		deadline := time.Now().Add(260 * time.Millisecond)
		if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		buf := make([]byte, 4096)
		for time.Now().Before(deadline) {
			_ = conn.SetReadDeadline(deadline)
			n, _, rerr := conn.ReadFromUDP(buf)
			if rerr != nil {
				break
			}
			line := strings.TrimSpace(string(buf[:n]))
			if strings.HasPrefix(line, beaconAnnouncePrefix) {
				var sum RoomSummary
				if json.Unmarshal([]byte(strings.TrimPrefix(line, beaconAnnouncePrefix)), &sum) == nil && sum.RoomID != "" {
					h.RecordDiscoveredRoom(sum)
				}
			}
		}
	}
	return h.DiscoveredRooms(moduleFilter)
}

func (h *Hub) RecordDiscoveredRoom(sum RoomSummary) {
	if sum.RoomID == "" {
		return
	}
	h.mu.Lock()
	// Ignore our own hosted rooms in the discovered-remote map.
	if _, local := h.rooms[sum.RoomID]; local {
		h.mu.Unlock()
		return
	}
	sum.UpdatedAtMs = time.Now().UnixMilli()
	key := sum.HostAddr + "/" + sum.RoomID
	h.discovered[key] = sum
	h.mu.Unlock()
}

func (h *Hub) DiscoveredRooms(moduleFilter string) []RoomSummary {
	nowMs := time.Now().UnixMilli()
	h.mu.Lock()
	out := make([]RoomSummary, 0, len(h.discovered))
	for k, sum := range h.discovered {
		if nowMs-sum.UpdatedAtMs > 45_000 {
			delete(h.discovered, k)
			continue
		}
		if moduleFilter != "" && sum.ModuleID != moduleFilter {
			continue
		}
		out = append(out, sum)
	}
	h.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].RoomID < out[j].RoomID })
	return out
}

// CreateRoom creates and starts a hosted Room on the Hub.
func (h *Hub) CreateRoom(spec RoomSpec, startSharedListener bool) (*Room, error) {
	if startSharedListener {
		if _, err := h.EnsureLANListener(); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(spec.RoomID) == "" {
		spec.RoomID = "rm_" + randomHex(8)
	}
	if strings.TrimSpace(spec.Kind) == "" {
		spec.Kind = "collab"
	}
	if spec.Kind == "game" && spec.TickHz <= 0 {
		spec.TickHz = 30
	}
	if spec.TickHz > 60 {
		spec.TickHz = 60
	}
	if strings.TrimSpace(spec.DefaultRole) == "" {
		if spec.Kind == "game" {
			spec.DefaultRole = "player"
		} else {
			spec.DefaultRole = "commenter"
		}
	}
	if strings.TrimSpace(spec.Name) == "" {
		spec.Name = "LAN Room"
	}
	tok := strings.TrimSpace(spec.ShareToken)
	if tok == "" {
		tok = randomHex(12)
	}

	rm := &Room{
		spec:       spec,
		hub:        h,
		shareToken: tok,
		stopCh:     make(chan struct{}),
		peers:      map[string]*roomPeerConn{},
		cursors:    map[string]CursorState{},
	}
	if err := rm.loadDurable(); err != nil {
		return nil, fmt.Errorf("lanhub: room %s: %w", spec.RoomID, err)
	}

	h.mu.Lock()
	if prev := h.rooms[spec.RoomID]; prev != nil {
		h.mu.Unlock()
		prev.Close()
		h.mu.Lock()
	}
	h.rooms[spec.RoomID] = rm
	h.byToken[tok] = rm
	h.mu.Unlock()

	if rm.spec.TickHz > 0 && rm.spec.Kind == "game" {
		go rm.gameTickLoop()
	}
	if startSharedListener {
		go h.BroadcastRoomAnnounce(rm.Summary())
	}
	return rm, nil
}

func (h *Hub) GetRoom(roomID string) *Room {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.rooms[roomID]
}

func (h *Hub) ListRooms(moduleFilter string) []RoomSummary {
	h.mu.RLock()
	rooms := make([]*Room, 0, len(h.rooms))
	for _, rm := range h.rooms {
		if moduleFilter == "" || rm.spec.ModuleID == moduleFilter {
			rooms = append(rooms, rm)
		}
	}
	h.mu.RUnlock()
	out := make([]RoomSummary, 0, len(rooms))
	for _, rm := range rooms {
		out = append(out, rm.Summary())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RoomID < out[j].RoomID })
	return out
}

func (h *Hub) CloseRoom(roomID string) {
	h.mu.Lock()
	rm := h.rooms[roomID]
	if rm != nil {
		delete(h.rooms, roomID)
		delete(h.byToken, rm.shareToken)
	}
	h.mu.Unlock()
	if rm != nil {
		rm.Close()
	}
}

func (h *Hub) Close() error {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return nil
	}
	h.closed = true
	rooms := make([]*Room, 0, len(h.rooms))
	for _, rm := range h.rooms {
		rooms = append(rooms, rm)
	}
	h.rooms = map[string]*Room{}
	h.byToken = map[string]*Room{}
	srv := h.lanSrv
	h.lanSrv = nil
	h.lanLn = nil
	udp := h.udpConn
	h.udpConn = nil
	udpStop := h.udpStopCh
	h.udpStopCh = nil
	h.mu.Unlock()

	if udpStop != nil {
		close(udpStop)
	}
	if udp != nil {
		_ = udp.Close()
	}
	for _, rm := range rooms {
		rm.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		defer cancel()
		return srv.Shutdown(ctx)
	}
	return nil
}

// Handler returns the Hub's HTTP/WebSocket handler so callers can mount it on a shared server.
func (h *Hub) Handler() http.Handler { return h.httpHandler() }

// httpHandler serves the shared LAN listener. It sits behind originguard
// (local Host only, same-origin browsers only), so no wildcard CORS: the only
// Origin echoed back is one the guard already accepted as this listener's own.
func (h *Hub) httpHandler() http.Handler {
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		if origin := r.Header.Get("Origin"); origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-AgentLite-Actor-Kind, X-AgentLite-Actor-Name")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		p := strings.TrimPrefix(r.URL.Path, "/")
		if ServeSharedAsset(w, r, p) {
			return
		}
		if p == "rooms" && r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{"rooms": h.listRoomsFor(r, r.URL.Query().Get("module"))})
			return
		}
		// /rooms/<roomID>/info | /rooms/<roomID>/ws
		if strings.HasPrefix(p, "rooms/") {
			parts := strings.Split(strings.TrimPrefix(p, "rooms/"), "/")
			if len(parts) >= 2 {
				rm := h.GetRoom(parts[0])
				if rm == nil {
					writeJSON(w, http.StatusNotFound, map[string]any{"error": "room not found"})
					return
				}
				switch parts[1] {
				case "info":
					writeJSON(w, http.StatusOK, rm.summaryFor(r))
					return
				case "ws":
					rm.ServeWS(w, r, "")
					return
				}
			}
		}
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "not found"})
	})
	return originguard.Middleware(originguard.Config{}, inner)
}

// listRoomsFor is ListRooms as an HTTP caller may see it: share tokens (and
// the tokenized WSURL / InviteURL) appear only for rooms the caller is
// authorized for.
func (h *Hub) listRoomsFor(req *http.Request, moduleFilter string) []RoomSummary {
	h.mu.RLock()
	rooms := make([]*Room, 0, len(h.rooms))
	for _, rm := range h.rooms {
		if moduleFilter == "" || rm.spec.ModuleID == moduleFilter {
			rooms = append(rooms, rm)
		}
	}
	h.mu.RUnlock()
	out := make([]RoomSummary, 0, len(rooms))
	for _, rm := range rooms {
		out = append(out, rm.summaryFor(req))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].RoomID < out[j].RoomID })
	return out
}

// summaryFor returns Summary() with the share token kept only when req is
// authorized for this room (see requestAuthorized); otherwise the token is
// stripped from WSURL and InviteURL.
func (r *Room) summaryFor(req *http.Request) RoomSummary {
	sum := r.Summary()
	if r.requestAuthorized(req) {
		return sum
	}
	sum.WSURL = stripTokenParam(sum.WSURL)
	sum.InviteURL = stripTokenParam(sum.InviteURL)
	return sum
}

// requestAuthorized reports whether an HTTP caller may learn this room's
// share token: it comes from this machine (loopback peer address; browsers
// there are held back by originguard) or it already presents the token, as
// ?token= or "Authorization: Bearer <token>".
func (r *Room) requestAuthorized(req *http.Request) bool {
	if req == nil {
		return false
	}
	if originguard.IsLoopbackRemote(req) {
		return true
	}
	return r.tokenMatches(presentedRoomToken(req))
}

// tokenMatches compares a presented token with the room's share token in
// constant time. Empty tokens never match.
func (r *Room) tokenMatches(tok string) bool {
	if tok == "" || r.shareToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(r.shareToken)) == 1
}

func presentedRoomToken(req *http.Request) string {
	if tok := strings.TrimSpace(req.URL.Query().Get("token")); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(req.Header.Get("Authorization"))
	if len(auth) > len("Bearer ") && strings.EqualFold(auth[:len("Bearer ")], "Bearer ") {
		return strings.TrimSpace(auth[len("Bearer "):])
	}
	return ""
}

// stripTokenParam removes the token query parameter from a room URL. A URL
// that does not parse is dropped entirely rather than leaked.
func stripTokenParam(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	q := u.Query()
	if !q.Has("token") {
		return raw
	}
	q.Del("token")
	u.RawQuery = q.Encode()
	return u.String()
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// ---------- Room Methods ----------

func (r *Room) ID() string         { return r.spec.RoomID }
func (r *Room) ShareToken() string { return r.shareToken }

func (r *Room) SetCustomAddr(addr string) {
	r.mu.Lock()
	r.customAddr = addr
	r.mu.Unlock()
}

func (r *Room) SetDefaultRole(role string) {
	r.mu.Lock()
	r.spec.DefaultRole = role
	r.mu.Unlock()
}

func (r *Room) Summary() RoomSummary {
	r.mu.RLock()
	peerCnt := len(r.peers)
	if r.spec.HostID != "" {
		peerCnt++
	}
	customAddr := r.customAddr
	defRole := r.spec.DefaultRole
	r.mu.RUnlock()

	ips := DetectLANIPv4s()
	if len(ips) == 0 {
		ips = []string{"127.0.0.1"}
	}
	var hostAddr, wsURL, inviteURL string
	var allAddrs []string

	if customAddr != "" {
		hostAddr = customAddr
		wsURL = "ws://" + customAddr + "/ws"
		allAddrs = []string{customAddr}
	} else if r.hub != nil {
		r.hub.mu.RLock()
		port := r.hub.lanPort
		r.hub.mu.RUnlock()
		if port > 0 {
			for _, ip := range ips {
				a := net.JoinHostPort(ip, strconv.Itoa(port))
				allAddrs = append(allAddrs, a)
			}
			hostAddr = allAddrs[0]
			wsURL = fmt.Sprintf("ws://%s/rooms/%s/ws?token=%s", hostAddr, r.spec.RoomID, url.QueryEscape(r.shareToken))
			inviteURL = fmt.Sprintf("http://%s/rooms/%s/info?token=%s", hostAddr, r.spec.RoomID, url.QueryEscape(r.shareToken))
		}
	}

	return RoomSummary{
		RoomID:       r.spec.RoomID,
		ModuleID:     r.spec.ModuleID,
		Kind:         r.spec.Kind,
		Name:         r.spec.Name,
		HostID:       r.spec.HostID,
		HostName:     r.spec.HostName,
		HostAddr:     hostAddr,
		WSURL:        wsURL,
		InviteURL:    inviteURL,
		TickHz:       r.spec.TickHz,
		DefaultRole:  defRole,
		PeerCount:    peerCnt,
		AllAddresses: allAddrs,
		UpdatedAtMs:  time.Now().UnixMilli(),
	}
}

// AnnounceSummary is Summary as it may be told to the whole LAN and to the
// room's own peers: the share token is taken out of WSURL and InviteURL,
// unless the room chose OpenJoin. A peer holds whatever let it in already; a
// viewer let in by a host's cookie must not learn the token that would let it
// come back with the room's default role.
func (r *Room) AnnounceSummary() RoomSummary {
	sum := r.Summary()
	if r.spec.OpenJoin {
		return sum
	}
	sum.WSURL = stripTokenParam(sum.WSURL)
	sum.InviteURL = stripTokenParam(sum.InviteURL)
	return sum
}

func (r *Room) Peers() []Participant {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.peersLocked()
}

func (r *Room) peersLocked() []Participant {
	out := make([]Participant, 0, len(r.peers))
	for _, pc := range r.peers {
		out = append(out, pc.info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].JoinedAtMs < out[j].JoinedAtMs })
	return out
}

func (r *Room) cursorsLocked() []CursorState {
	nowMs := time.Now().UnixMilli()
	out := make([]CursorState, 0, len(r.cursors))
	for id, c := range r.cursors {
		if nowMs-c.UpdatedAtMs > 25_000 {
			delete(r.cursors, id)
			continue
		}
		out = append(out, c)
	}
	return out
}

// ServeWS upgrades an incoming HTTP connection into a live Room participant session.
// If `verifiedRole` is non-empty (e.g. pre-authenticated by oabridge owner/guest cookie),
// token validation is skipped and `verifiedRole` is used directly. Otherwise the
// request must carry the room's share token (?token=), compared in constant time.
func (r *Room) ServeWS(w http.ResponseWriter, req *http.Request, verifiedRole string) {
	q := req.URL.Query()
	var who Participant
	if r.spec.Authenticate != nil {
		var ok bool
		if who, ok = r.spec.Authenticate(req); !ok {
			http.Error(w, "not allowed in this room", http.StatusForbidden)
			return
		}
		verifiedRole = roomRole(who.Role)
	}
	if verifiedRole == "" {
		// Nobody vouched for this connection, so it must present the room's
		// share token. A missing token is refused, not let in as DefaultRole.
		if !r.tokenMatches(strings.TrimSpace(q.Get("token"))) {
			http.Error(w, "invalid or missing room token", http.StatusForbidden)
			return
		}
	}

	// The hello never carries the share token (see AnnounceSummary).
	// Compute before UpgradeWS so 101 Switching Protocols isn't delayed by interface scans
	// between handshake completion and peer registration.
	roomSum := r.AnnounceSummary()

	ws, err := UpgradeWS(w, req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	peerID := strings.TrimSpace(q.Get("peer_id"))
	if peerID == "" {
		peerID = "p_" + randomHex(5)
	}
	name := strings.TrimSpace(q.Get("name"))
	if name == "" {
		name = strings.TrimSpace(req.Header.Get("X-AgentLite-Actor-Name"))
	}
	if name == "" {
		name = "协作成员"
	}
	if runes := []rune(name); len(runes) > 36 {
		name = string(runes[:36])
	}
	kind := strings.ToLower(strings.TrimSpace(q.Get("kind")))
	if kind == "" {
		kind = strings.ToLower(strings.TrimSpace(req.Header.Get("X-AgentLite-Actor-Kind")))
	}
	if kind != "agent" {
		kind = "human"
	}
	ownerName := strings.TrimSpace(q.Get("owner"))
	role := verifiedRole
	if role == "" {
		r.mu.RLock()
		role = r.spec.DefaultRole
		r.mu.RUnlock()
	}
	if r.spec.Authenticate != nil {
		// A fresh ID per connection: a client cannot take another peer's place.
		peerID = "p_" + randomHex(8)
		name, ownerName = who.Name, ""
		if kind == "agent" {
			name, ownerName = "✦ "+who.Name+" 的 Agent", who.Name
		}
	}
	color := strings.TrimSpace(q.Get("color"))
	if color == "" {
		color = ColorForPeer(peerID, kind)
	}

	nowMs := time.Now().UnixMilli()
	part := Participant{
		ID:          peerID,
		Name:        name,
		Role:        role,
		Kind:        kind,
		OwnerName:   ownerName,
		Color:       color,
		Surface:     strings.TrimSpace(q.Get("surface")),
		JoinedAtMs:  nowMs,
		LastActiveM: nowMs,
	}
	pc := &roomPeerConn{
		info: part,
		ws:   ws,
	}
	if r.spec.Authenticate != nil {
		pc.req = req
	}

	sinceSeq, _ := strconv.ParseInt(strings.TrimSpace(q.Get("since_seq")), 10, 64)
	durable := r.spec.Durable != nil
	if durable {
		// From joining to the end of the replay no op gets in between, so
		// the peer's queue holds the replay first and then every later op.
		r.opMu.Lock()
	}
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		if durable {
			r.opMu.Unlock()
		}
		_ = ws.Close()
		return
	}
	if prev := r.peers[peerID]; prev != nil && prev.ws != ws {
		_ = prev.ws.Close()
	}
	r.peers[peerID] = pc
	peersSnap := r.peersLocked()
	cursorsSnap := r.cursorsLocked()
	actsSnap := append([]AgentTrajectoryEvent(nil), r.activities...)
	evSnap := append([]RoomEvent(nil), r.eventLog...)
	r.mu.Unlock()

	hello := map[string]any{
		"type":           "hello",
		"room":           roomSum,
		"self":           part,
		"peers":          peersSnap,
		"cursors":        cursorsSnap,
		"activities":     actsSnap,
		"events":         evSnap,
		"server_time_ms": nowMs,
	}
	if durable {
		hello["durable"] = true
		hello["op_seq"] = r.opSeq
	}
	_ = ws.SendReliable(hello)
	if durable {
		r.sendOpReplayLocked(pc, sinceSeq)
		r.opMu.Unlock()
	}
	r.broadcastPeers()

	defer func() {
		_ = ws.Close()
		r.mu.Lock()
		if cur := r.peers[peerID]; cur == pc {
			delete(r.peers, peerID)
			delete(r.cursors, peerID)
		}
		r.mu.Unlock()
		r.broadcastReliableExcept("", map[string]any{
			"type":    "cursor_leave",
			"peer_id": peerID,
		})
		r.broadcastPeers()
	}()

	r.peerReadLoop(pc)
}

// roomRole normalizes the role an Authenticate hook returned. An unknown one
// gets the least access.
func roomRole(role string) string {
	switch role = strings.ToLower(strings.TrimSpace(role)); role {
	case "owner", "editor", "player", "commenter", "viewer":
		return role
	}
	return "viewer"
}

// commentKind reports whether an event or op kind is a comment.
func commentKind(kind string) bool {
	k := strings.ToLower(strings.TrimSpace(kind))
	return k == "comment" || strings.HasPrefix(k, "comment_") || strings.HasPrefix(k, "comment.") || strings.HasPrefix(k, "comment:")
}

// authorizeEvent checks an incoming change (an event, an entity state, an
// agent activity or a durable op) against the sender's role. keep is false
// when the peer may no longer be in the room at all.
//
// In an authenticated room it asks the hook again, then lets owners, editors
// and players change things, a commenter comment and nothing else, and
// everybody else nothing. In a room without Authenticate the role is the one
// the connection was given when it joined: a viewer changes nothing, a
// commenter is held to comments when the room asks for it
// (EnforceCommenterAllowlist), and every other role keeps the LAN behaviour.
func (r *Room) authorizeEvent(pc *roomPeerConn, msgType, eventKind string) (allowed, keep bool) {
	commentOnly := (msgType == "event" || msgType == "op") && commentKind(eventKind)
	if r.spec.Authenticate == nil {
		r.mu.RLock()
		role := strings.ToLower(strings.TrimSpace(pc.info.Role))
		r.mu.RUnlock()
		switch role {
		case "viewer":
			return false, true
		case "commenter":
			return !r.spec.EnforceCommenterAllowlist || commentOnly, true
		}
		return true, true
	}
	who, ok := r.spec.Authenticate(pc.req)
	if !ok {
		return false, false
	}
	role := roomRole(who.Role)
	r.mu.Lock()
	pc.info.Role = role
	r.mu.Unlock()
	switch role {
	case "owner", "editor", "player":
		return true, true
	case "commenter":
		return commentOnly, true
	}
	return false, true
}

func (r *Room) peerReadLoop(pc *roomPeerConn) {
	for {
		raw, err := pc.ws.ReadMessage()
		if err != nil {
			return
		}
		var env struct {
			Type     string               `json:"type"`
			T0       int64                `json:"t0"`
			ReqID    string               `json:"req_id"`
			State    EntityState          `json:"state"`
			Cursor   CursorState          `json:"cursor"`
			Event    RoomEvent            `json:"event"`
			Activity AgentTrajectoryEvent `json:"activity"`
			Op       Op                   `json:"op"`
			SinceSeq int64                `json:"since_seq"`
		}
		if json.Unmarshal(raw, &env) != nil {
			continue
		}
		nowMs := time.Now().UnixMilli()

		if env.Type == "event" || env.Type == "entity" || env.Type == "agent_act" || env.Type == "op" {
			kind := env.Event.Kind
			if env.Type == "op" {
				kind = env.Op.Kind
			}
			allowed, keep := r.authorizeEvent(pc, env.Type, kind)
			if !keep {
				return
			}
			if !allowed {
				const denied = "your role in this room does not allow this"
				switch {
				case env.Type == "op":
					_ = pc.ws.SendReliable(map[string]any{
						"type":   "op_ack",
						"req_id": env.ReqID,
						"op_id":  env.Op.OpID,
						"error":  denied,
					})
				case env.ReqID != "":
					_ = pc.ws.SendReliable(map[string]any{
						"type":   "event_ack",
						"req_id": env.ReqID,
						"reply":  map[string]any{"error": denied},
					})
				}
				continue
			}
			if r.spec.Authenticate != nil {
				env.State.Name = pc.info.Name
				env.Event.ActorName, env.Event.ActorKind = pc.info.Name, pc.info.Kind
				env.Activity.ActorID, env.Activity.ActorName, env.Activity.OwnerName = "", "", ""
			}
		}

		switch env.Type {
		case "ping":
			_ = pc.ws.SendReliable(map[string]any{
				"type": "pong",
				"t0":   env.T0,
				"ts":   nowMs,
			})

		case "entity":
			st := env.State
			st.ID = pc.info.ID
			if st.Name == "" {
				st.Name = pc.info.Name
			}
			st.ServerTimeMs = nowMs
			pc.entityMu.Lock()
			pc.lastEntity = &st
			pc.hasEntity = true
			pc.entityMu.Unlock()
			if r.spec.OnClientEntity != nil {
				r.spec.OnClientEntity(pc.info, st)
			}

		case "cursor":
			c := env.Cursor
			c.PeerID = pc.info.ID
			c.Name = pc.info.Name
			c.Kind = pc.info.Kind
			c.OwnerName = pc.info.OwnerName
			c.Color = pc.info.Color
			c.Role = pc.info.Role
			c.UpdatedAtMs = nowMs

			r.mu.Lock()
			if existing, ok := r.peers[pc.info.ID]; ok {
				existing.info.LastActiveM = nowMs
				if c.Surface != "" {
					existing.info.Surface = c.Surface
				}
			}
			if c.Visible {
				r.cursors[pc.info.ID] = c
			} else {
				delete(r.cursors, pc.info.ID)
			}
			targets := make([]*roomPeerConn, 0, len(r.peers))
			for id, other := range r.peers {
				if id != pc.info.ID {
					targets = append(targets, other)
				}
			}
			r.mu.Unlock()

			if pkt, err := json.Marshal(map[string]any{"type": "cursor", "cursor": c}); err == nil {
				for _, other := range targets {
					other.ws.SendUnreliableTickRaw(pkt)
				}
			}

		case "event":
			ev := env.Event
			ev.ActorID = pc.info.ID
			if ev.ActorName == "" {
				ev.ActorName = pc.info.Name
			}
			if ev.ActorKind == "" {
				ev.ActorKind = pc.info.Kind
			}
			seq, reply := r.EmitRoomEvent(pc.info, ev)
			if env.ReqID != "" {
				_ = pc.ws.SendReliable(map[string]any{
					"type":   "event_ack",
					"req_id": env.ReqID,
					"seq":    seq,
					"reply":  reply,
				})
			}

		case "op":
			r.handlePeerOp(pc, env.ReqID, env.Op)

		case "op_sync":
			if r.spec.Durable != nil {
				r.opMu.Lock()
				r.sendOpReplayLocked(pc, env.SinceSeq)
				r.opMu.Unlock()
			}

		case "agent_act":
			act := env.Activity
			if act.ActorID == "" {
				act.ActorID = "agent:" + pc.info.ID
			}
			if act.ActorName == "" {
				if pc.info.Kind == "agent" {
					act.ActorName = pc.info.Name
				} else {
					act.ActorName = "✦ " + pc.info.Name + " 的 Agent"
				}
			}
			if act.OwnerName == "" && pc.info.Name != "" {
				act.OwnerName = pc.info.Name
			}
			r.EmitAgentActivity(act)
		}
	}
}

// EmitRoomEvent records a discrete gameplay/collab event and broadcasts it reliably to all peers.
func (r *Room) EmitRoomEvent(actor Participant, ev RoomEvent) (int64, map[string]any) {
	nowMs := time.Now().UnixMilli()
	var reply map[string]any
	if r.spec.OnRoomEvent != nil {
		reply = r.spec.OnRoomEvent(actor, ev)
	}
	r.mu.Lock()
	r.eventSeq++
	ev.Seq = r.eventSeq
	ev.ServerTimeMs = nowMs
	if ev.ActorID == "" {
		ev.ActorID = actor.ID
	}
	if ev.ActorName == "" {
		ev.ActorName = actor.Name
	}
	r.eventLog = append(r.eventLog, ev)
	if len(r.eventLog) > 64 {
		r.eventLog = r.eventLog[len(r.eventLog)-64:]
	}
	seq := r.eventSeq
	r.mu.Unlock()

	r.broadcastReliableExcept("", map[string]any{
		"type":  "event",
		"event": ev,
	})
	return seq, reply
}

// EmitAgentActivity broadcasts an AI Agent's collaborative cursor move & action badge
// to every connected owner WebView and LAN peer browser.
func (r *Room) EmitAgentActivity(act AgentTrajectoryEvent) {
	nowMs := time.Now().UnixMilli()
	if act.ID == "" {
		act.ID = "act_" + randomHex(5)
	}
	if act.ActorID == "" {
		act.ActorID = "agent:host"
	}
	if act.ActorName == "" {
		act.ActorName = "✦ Agent Lite"
	}
	if act.Color == "" {
		act.Color = AgentAccentColor
	}
	act.TimestampMs = nowMs

	r.mu.Lock()
	r.activities = append(r.activities, act)
	if len(r.activities) > 32 {
		r.activities = r.activities[len(r.activities)-32:]
	}
	if act.Phase == "done" {
		// Keep cursor visible briefly with completion badge, client fades it gracefully.
		c := r.cursors[act.ActorID]
		c.PeerID = act.ActorID
		c.Name = act.ActorName
		c.Kind = "agent"
		c.OwnerName = act.OwnerName
		c.Color = act.Color
		c.Surface = act.Surface
		c.TargetKey = act.TargetKey
		if act.NormX > 0 || act.NormY > 0 {
			c.NormX, c.NormY = act.NormX, act.NormY
		}
		c.RelX, c.RelY, c.HasRel = act.RelX, act.RelY, act.HasRel
		c.ActionBadge = act.Summary
		c.Visible = true
		c.UpdatedAtMs = nowMs
		r.cursors[act.ActorID] = c
	} else {
		r.cursors[act.ActorID] = CursorState{
			PeerID:      act.ActorID,
			Name:        act.ActorName,
			Kind:        "agent",
			OwnerName:   act.OwnerName,
			Color:       act.Color,
			Surface:     act.Surface,
			TargetKey:   act.TargetKey,
			NormX:       act.NormX,
			NormY:       act.NormY,
			RelX:        act.RelX,
			RelY:        act.RelY,
			HasRel:      act.HasRel,
			ActionBadge: act.Summary,
			Visible:     true,
			UpdatedAtMs: nowMs,
		}
	}
	r.mu.Unlock()

	r.broadcastReliableExcept("", map[string]any{
		"type":     "agent_act",
		"activity": act,
	})
}

func (r *Room) gameTickLoop() {
	interval := time.Second / time.Duration(max(10, r.spec.TickHz))
	tk := time.NewTicker(interval)
	defer tk.Stop()
	for {
		select {
		case <-r.stopCh:
			return
		case now := <-tk.C:
			r.broadcastGameTick(now)
		}
	}
}

func (r *Room) broadcastGameTick(now time.Time) {
	nowMs := now.UnixMilli()
	var world map[string]any
	var hostEnt *EntityState
	if r.spec.BuildHostWorld != nil {
		world, hostEnt = r.spec.BuildHostWorld()
	}

	r.mu.Lock()
	if r.closed || len(r.peers) == 0 {
		r.mu.Unlock()
		return
	}
	r.tickSeq++
	tick := r.tickSeq
	conns := make([]*roomPeerConn, 0, len(r.peers))
	entities := make([]EntityState, 0, 1+len(r.peers))
	if hostEnt != nil {
		he := *hostEnt
		he.ServerTimeMs = nowMs
		if he.Seq == 0 {
			he.Seq = tick
		}
		entities = append(entities, he)
	}
	for _, pc := range r.peers {
		conns = append(conns, pc)
		pc.entityMu.Lock()
		if pc.hasEntity && pc.lastEntity != nil {
			entities = append(entities, *pc.lastEntity)
		}
		pc.entityMu.Unlock()
	}
	r.mu.Unlock()

	sort.Slice(entities, func(i, j int) bool { return entities[i].ID < entities[j].ID })
	raw, err := json.Marshal(WorldTickFrame{
		Type:         "tick",
		Tick:         tick,
		ServerTimeMs: nowMs,
		World:        world,
		Entities:     entities,
	})
	if err != nil {
		return
	}
	for _, pc := range conns {
		pc.ws.SendUnreliableTickRaw(raw)
	}
}

func (r *Room) broadcastPeers() {
	r.mu.RLock()
	peers := r.peersLocked()
	hook := r.spec.OnPeersChanged
	r.mu.RUnlock()
	r.broadcastReliableExcept("", map[string]any{
		"type":  "peers",
		"peers": peers,
	})
	if hook != nil {
		hook(peers)
	}
}

func (r *Room) broadcastReliableExcept(skipPeerID string, msg any) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return
	}
	r.mu.RLock()
	conns := make([]*roomPeerConn, 0, len(r.peers))
	for id, pc := range r.peers {
		if id != skipPeerID {
			conns = append(conns, pc)
		}
	}
	r.mu.RUnlock()
	for _, pc := range conns {
		_ = pc.ws.SendReliableRaw(raw)
	}
}

func (r *Room) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	close(r.stopCh)
	conns := make([]*roomPeerConn, 0, len(r.peers))
	for _, pc := range r.peers {
		conns = append(conns, pc)
	}
	r.peers = map[string]*roomPeerConn{}
	r.cursors = map[string]CursorState{}
	r.mu.Unlock()

	for _, pc := range conns {
		_ = pc.ws.Close()
	}
	r.closeDurable()
}

// ---------- Go RoomClient (For Native Game/Collab Modules Joining Remote LAN Hosts) ----------

type RoomClientConfig struct {
	WSURL    string
	PeerID   string
	Name     string
	Kind     string // "human" | "agent"
	TickCfg  InterpolatorConfig
	OnWorld  func(world map[string]any)
	OnEvent  func(ev RoomEvent)
	OnPeers  func(peers []Participant)
	OnStatus func(connected bool, errText string)
}

// RoomClient maintains a persistent TCP_NODELAY WebSocket connection to a remote
// LAN Room host with automatic reconnect, 1 Hz NTP clock sync, and a built-in
// CS 1.6-grade EntityInterpolator.
type RoomClient struct {
	cfg    RoomClientConfig
	clock  *ClockSync
	interp *EntityInterpolator

	mu       sync.RWMutex
	ws       *WSConn
	peers    []Participant
	world    map[string]any
	sendSeq  atomic.Uint64
	reqSeq   atomic.Uint64
	waiters  map[string]chan map[string]any
	closed   atomic.Bool
	stopCh   chan struct{}
}

func DialRoomClient(cfg RoomClientConfig) (*RoomClient, error) {
	if strings.TrimSpace(cfg.WSURL) == "" {
		return nil, errors.New("ws_url is required")
	}
	clock := &ClockSync{}
	interp := NewEntityInterpolator(cfg.TickCfg, clock)
	rc := &RoomClient{
		cfg:     cfg,
		clock:   clock,
		interp:  interp,
		waiters: map[string]chan map[string]any{},
		stopCh:  make(chan struct{}),
	}

	// Perform initial synchronous connect so JoinHost fails fast if host is unreachable.
	ws, err := rc.dialOnce(2500 * time.Millisecond)
	if err != nil {
		return nil, err
	}
	rc.mu.Lock()
	rc.ws = ws
	rc.mu.Unlock()
	if cfg.OnStatus != nil {
		cfg.OnStatus(true, "")
	}
	go rc.supervisorLoop(ws)
	return rc, nil
}

func (rc *RoomClient) dialOnce(timeout time.Duration) (*WSConn, error) {
	u, err := url.Parse(rc.cfg.WSURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	if rc.cfg.PeerID != "" {
		q.Set("peer_id", rc.cfg.PeerID)
	}
	if rc.cfg.Name != "" {
		q.Set("name", rc.cfg.Name)
	}
	if rc.cfg.Kind != "" {
		q.Set("kind", rc.cfg.Kind)
	}
	u.RawQuery = q.Encode()

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return DialWS(ctx, u.String(), nil)
}

func (rc *RoomClient) supervisorLoop(initial *WSConn) {
	ws := initial
	for !rc.closed.Load() {
		if ws == nil {
			var err error
			ws, err = rc.dialOnce(2 * time.Second)
			if err != nil {
				if rc.cfg.OnStatus != nil {
					rc.cfg.OnStatus(false, "局域网同步重连中…")
				}
				select {
				case <-rc.stopCh:
					return
				case <-time.After(400 * time.Millisecond):
					continue
				}
			}
			rc.mu.Lock()
			rc.ws = ws
			rc.mu.Unlock()
			if rc.cfg.OnStatus != nil {
				rc.cfg.OnStatus(true, "")
			}
		}

		// Kick off immediate ping + 1 Hz clock sync loop for this connection.
		connDone := make(chan struct{})
		go func(c *WSConn) {
			_ = c.SendReliable(map[string]any{"type": "ping", "t0": time.Now().UnixMilli()})
			tk := time.NewTicker(1 * time.Second)
			defer tk.Stop()
			for {
				select {
				case <-rc.stopCh:
					return
				case <-connDone:
					return
				case <-tk.C:
					_ = c.SendReliable(map[string]any{"type": "ping", "t0": time.Now().UnixMilli()})
				}
			}
		}(ws)

		rc.readConnLoop(ws)
		close(connDone)
		_ = ws.Close()
		rc.mu.Lock()
		if rc.ws == ws {
			rc.ws = nil
		}
		rc.mu.Unlock()
		ws = nil
	}
}

func (rc *RoomClient) readConnLoop(ws *WSConn) {
	for !rc.closed.Load() {
		raw, err := ws.ReadMessage()
		if err != nil {
			return
		}
		now := time.Now()
		var base struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(raw, &base) != nil {
			continue
		}
		switch base.Type {
		case "pong":
			var p struct {
				T0 int64 `json:"t0"`
				TS int64 `json:"ts"`
			}
			if json.Unmarshal(raw, &p) == nil && p.T0 > 0 && p.TS > 0 {
				rc.clock.ObserveSample(p.T0, p.TS, now.UnixMilli())
			}

		case "hello":
			var h struct {
				Peers        []Participant `json:"peers"`
				Events       []RoomEvent   `json:"events"`
				ServerTimeMs int64         `json:"server_time_ms"`
			}
			if json.Unmarshal(raw, &h) == nil {
				if h.ServerTimeMs > 0 {
					rc.clock.ObserveSample(now.UnixMilli(), h.ServerTimeMs, now.UnixMilli())
				}
				rc.mu.Lock()
				rc.peers = h.Peers
				rc.mu.Unlock()
				if rc.cfg.OnPeers != nil {
					rc.cfg.OnPeers(h.Peers)
				}
			}

		case "tick":
			var tf WorldTickFrame
			if json.Unmarshal(raw, &tf) == nil {
				rc.interp.IngestBatch(tf.Entities, rc.cfg.PeerID, now)
				if tf.World != nil {
					rc.mu.Lock()
					rc.world = tf.World
					rc.mu.Unlock()
					if rc.cfg.OnWorld != nil {
						rc.cfg.OnWorld(tf.World)
					}
				}
			}

		case "event":
			var env struct {
				Event RoomEvent `json:"event"`
			}
			if json.Unmarshal(raw, &env) == nil && env.Event.ActorID != rc.cfg.PeerID {
				if rc.cfg.OnEvent != nil {
					rc.cfg.OnEvent(env.Event)
				}
			}

		case "event_ack":
			var ack struct {
				ReqID string         `json:"req_id"`
				Reply map[string]any `json:"reply"`
			}
			if json.Unmarshal(raw, &ack) == nil && ack.ReqID != "" {
				rc.mu.Lock()
				ch := rc.waiters[ack.ReqID]
				delete(rc.waiters, ack.ReqID)
				rc.mu.Unlock()
				if ch != nil {
					select {
					case ch <- ack.Reply:
					default:
					}
				}
			}

		case "peers":
			var env struct {
				Peers []Participant `json:"peers"`
			}
			if json.Unmarshal(raw, &env) == nil {
				rc.mu.Lock()
				rc.peers = env.Peers
				rc.mu.Unlock()
				if rc.cfg.OnPeers != nil {
					rc.cfg.OnPeers(env.Peers)
				}
			}
		}
	}
}

func (rc *RoomClient) Interpolator() *EntityInterpolator { return rc.interp }

func (rc *RoomClient) Connected() bool {
	if rc == nil || rc.closed.Load() {
		return false
	}
	rc.mu.RLock()
	ok := rc.ws != nil
	rc.mu.RUnlock()
	return ok
}

func (rc *RoomClient) RTTMs() int {
	rtt, _, _ := rc.clock.Stats()
	return int(rtt + 0.5)
}

// SendEntity streams the local player's kinematic state on the latest-tick slot.
func (rc *RoomClient) SendEntity(st EntityState) {
	if rc.closed.Load() {
		return
	}
	st.Seq = rc.sendSeq.Add(1)
	rc.mu.RLock()
	ws := rc.ws
	rc.mu.RUnlock()
	if ws != nil {
		ws.SendUnreliableTick(map[string]any{
			"type":  "entity",
			"state": st,
		})
	}
}

// SendEvent sends a discrete gameplay/collab event reliably over WebSocket.
func (rc *RoomClient) SendEvent(ev RoomEvent) {
	if rc.closed.Load() {
		return
	}
	rc.mu.RLock()
	ws := rc.ws
	rc.mu.RUnlock()
	if ws != nil {
		_ = ws.SendReliable(map[string]any{
			"type":  "event",
			"event": ev,
		})
	}
}

// CallEvent sends a discrete event and awaits the authoritative host reply (e.g. fishing a drift bottle).
func (rc *RoomClient) CallEvent(ctx context.Context, ev RoomEvent) (map[string]any, error) {
	if rc.closed.Load() {
		return nil, net.ErrClosed
	}
	rc.mu.RLock()
	ws := rc.ws
	rc.mu.RUnlock()
	if ws == nil {
		return nil, errors.New("not connected")
	}
	reqID := fmt.Sprintf("r_%d", rc.reqSeq.Add(1))
	ch := make(chan map[string]any, 1)
	rc.mu.Lock()
	rc.waiters[reqID] = ch
	rc.mu.Unlock()
	defer func() {
		rc.mu.Lock()
		delete(rc.waiters, reqID)
		rc.mu.Unlock()
	}()
	if err := ws.SendReliable(map[string]any{
		"type":   "event",
		"req_id": reqID,
		"event":  ev,
	}); err != nil {
		return nil, err
	}
	select {
	case rep := <-ch:
		return rep, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-rc.stopCh:
		return nil, net.ErrClosed
	}
}

func (rc *RoomClient) Close() error {
	if !rc.closed.CompareAndSwap(false, true) {
		return nil
	}
	close(rc.stopCh)
	rc.mu.Lock()
	ws := rc.ws
	rc.ws = nil
	rc.mu.Unlock()
	if ws != nil {
		return ws.Close()
	}
	return nil
}

var _ = slices.Contains[[]string, string]
