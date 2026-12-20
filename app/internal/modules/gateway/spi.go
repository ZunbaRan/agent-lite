package gateway

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"agentlite/internal/lanhub"
)

const collabSDKPath = "/_sdk/agentlite-collab.js"

// BlobDescriptor is returned by the Module Blobs SPI.
type BlobDescriptor struct {
	ID          string `json:"id"`
	URL         string `json:"url"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
}

// AgentWakeRequest asks the host to deliver a prompt (and optional module blob
// images) to the active or bound Agent Lite session (`deliver: "send" | "draft"`).
type AgentWakeRequest struct {
	Title   string   `json:"title"`
	Prompt  string   `json:"prompt"`
	Deliver string   `json:"deliver,omitempty"` // "send" (default) | "draft"
	BlobIDs []string `json:"blob_ids,omitempty"`
}

// ExtendedHostHooks provides the Phase-2 Host SPIs (Blobs, Agent Session Wakeup,
// Desktop UI Feedback/Clipboard, and LAN Peer Directory) to modules. Hosts that
// only implement base HostHooks continue working unchanged.
type ExtendedHostHooks interface {
	HostHooks
	BlobPut(moduleID string, data []byte, contentType string) (BlobDescriptor, error)
	BlobGet(moduleID, blobID string) (BlobDescriptor, []byte, bool, error)
	BlobList(moduleID string) ([]BlobDescriptor, error)
	BlobDelete(moduleID, blobID string) error

	WakeAgentSession(moduleID string, req AgentWakeRequest) error
	ShowToast(moduleID, message string) error
	CopyClipboard(moduleID, text string) error
	OpenExternalURL(moduleID, rawURL string) error

	HostActorIdentity(moduleID string) (actorID, actorName string)
	LANPeersSnapshot(moduleID string) []map[string]any
}

type wsTicket struct {
	ModuleID  string
	ActorID   string
	ActorName string
	ExpiresAt time.Time
}

type wsTicketStore struct {
	mu      sync.Mutex
	tickets map[string]wsTicket
}

func newWSTicketStore() *wsTicketStore {
	return &wsTicketStore{tickets: map[string]wsTicket{}}
}

func (s *wsTicketStore) issue(moduleID, actorID, actorName string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, v := range s.tickets {
		if now.After(v.ExpiresAt) {
			delete(s.tickets, k)
		}
	}
	b := make([]byte, 16)
	_, _ = io.ReadFull(cryptoRandReader{}, b)
	id := base64.RawURLEncoding.EncodeToString(b)
	s.tickets[id] = wsTicket{
		ModuleID:  moduleID,
		ActorID:   actorID,
		ActorName: actorName,
		ExpiresAt: now.Add(60 * time.Second),
	}
	return id
}

func (s *wsTicketStore) consume(id string) (wsTicket, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tickets[id]
	if !ok {
		return wsTicket{}, false
	}
	delete(s.tickets, id)
	if time.Now().After(t.ExpiresAt) {
		return wsTicket{}, false
	}
	return t, true
}

type cryptoRandReader struct{}

func (cryptoRandReader) Read(p []byte) (int, error) {
	// Delegate via lanhub random or crypto/rand indirectly through net/tls stdlib-safe helper.
	return readCryptoRand(p)
}

func (g *Gateway) SetLANHub(hub *lanhub.Hub) {
	g.mu.Lock()
	g.lan = hub
	g.mu.Unlock()
}

func (g *Gateway) lanHub() *lanhub.Hub {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lan == nil {
		g.lan = lanhub.NewHub()
	}
	return g.lan
}

func (g *Gateway) extHooks() (ExtendedHostHooks, bool) {
	ext, ok := g.hooks.(ExtendedHostHooks)
	return ext, ok
}

// serveModuleBlobPublic serves GET /m-blob/<moduleID>/<blobID> on the same-origin
// loopback gateway so `<img src="/m-blob/...">` and `<audio>` load cleanly under CSP `'self'`.
func (g *Gateway) serveModuleBlobPublic(w http.ResponseWriter, r *http.Request) {
	ext, ok := g.extHooks()
	if !ok {
		notFound(w)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/m-blob/")
	parts := strings.Split(rest, "/")
	if len(parts) != 2 || !validSegment(parts[0]) || !validSegment(parts[1]) {
		notFound(w)
		return
	}
	meta, raw, found, err := ext.BlobGet(parts[0], parts[1])
	if err != nil || !found {
		notFound(w)
		return
	}
	w.Header().Set("Content-Type", meta.ContentType)
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

func (g *Gateway) handleBlobsAPI(w http.ResponseWriter, r *http.Request, module string) {
	ext, ok := g.extHooks()
	if !ok {
		fail(w, 501, "unsupported_spi", "Blobs SPI not configured on host")
		return
	}
	if r.URL.Path == "/v1/storage/blobs" {
		switch r.Method {
		case http.MethodGet:
			list, err := ext.BlobList(module)
			if list == nil {
				list = []BlobDescriptor{}
			}
			for i := range list {
				list[i].URL = "/m-blob/" + module + "/" + list[i].ID
			}
			respond(w, map[string]any{"blobs": list}, err)
			return
		case http.MethodPost:
			ct := strings.TrimSpace(r.Header.Get("Content-Type"))
			var raw []byte
			var mimeType string
			if strings.HasPrefix(strings.ToLower(ct), "application/json") {
				var body struct {
					DataBase64  string `json:"data_base64"`
					ContentType string `json:"content_type"`
				}
				if !decode(w, r, &body) {
					return
				}
				payload := body.DataBase64
				if idx := strings.Index(payload, ";base64,"); idx >= 0 {
					payload = payload[idx+8:]
				}
				dec, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(payload))
				if derr != nil || len(dec) == 0 {
					invalid(w)
					return
				}
				raw = dec
				mimeType = body.ContentType
			} else {
				const maxBlobUpload = 32 << 20
				b, rerr := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBlobUpload))
				if rerr != nil || len(b) == 0 {
					invalid(w)
					return
				}
				raw = b
				mimeType = ct
			}
			desc, err := ext.BlobPut(module, raw, mimeType)
			if err == nil {
				desc.URL = "/m-blob/" + module + "/" + desc.ID
			}
			respond(w, desc, err)
			return
		default:
			notFound(w)
			return
		}
	}

	id := strings.TrimPrefix(r.URL.Path, "/v1/storage/blobs/")
	if !validSegment(id) {
		notFound(w)
		return
	}
	switch r.Method {
	case http.MethodGet:
		meta, raw, found, err := ext.BlobGet(module, id)
		if err != nil {
			respond(w, nil, err)
			return
		}
		if !found {
			notFound(w)
			return
		}
		w.Header().Set("Content-Type", meta.ContentType)
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(raw)
	case http.MethodDelete:
		respond(w, map[string]bool{"ok": true}, ext.BlobDelete(module, id))
	default:
		notFound(w)
	}
}

func (g *Gateway) handleAgentSPI(w http.ResponseWriter, r *http.Request, grant SessionGrant) {
	if r.Method != http.MethodPost {
		notFound(w)
		return
	}
	switch r.URL.Path {
	case "/v1/agent/wake":
		ext, ok := g.extHooks()
		if !ok {
			fail(w, 501, "unsupported_spi", "Agent wakeup SPI not configured")
			return
		}
		var req AgentWakeRequest
		if !decode(w, r, &req) || strings.TrimSpace(req.Prompt) == "" {
			invalid(w)
			return
		}
		if req.Deliver == "" {
			req.Deliver = "send"
		}
		if req.Deliver != "send" && req.Deliver != "draft" {
			invalid(w)
			return
		}
		if err := ext.WakeAgentSession(grant.ModuleID, req); err != nil {
			fail(w, 400, "wake_failed", err.Error())
			return
		}
		respond(w, map[string]bool{"ok": true}, nil)

	case "/v1/agent/activity":
		var body struct {
			RoomID   string                      `json:"room_id"`
			Activity lanhub.AgentTrajectoryEvent `json:"activity"`
		}
		if !decode(w, r, &body) {
			return
		}
		hub := g.lanHub()
		var targets []*lanhub.Room
		if body.RoomID != "" {
			if rm := hub.GetRoom(body.RoomID); rm != nil {
				targets = append(targets, rm)
			}
		} else {
			for _, sum := range hub.ListRooms(grant.ModuleID) {
				if rm := hub.GetRoom(sum.RoomID); rm != nil {
					targets = append(targets, rm)
				}
			}
		}
		for _, rm := range targets {
			rm.EmitAgentActivity(body.Activity)
		}
		respond(w, map[string]any{"ok": true, "broadcast_rooms": len(targets)}, nil)

	default:
		notFound(w)
	}
}

func (g *Gateway) handleExtendedUISPI(w http.ResponseWriter, r *http.Request, module string) bool {
	if r.Method != http.MethodPost {
		return false
	}
	ext, ok := g.extHooks()
	switch r.URL.Path {
	case "/v1/ui/toast":
		if !ok {
			fail(w, 501, "unsupported_spi", "UI toast SPI not configured")
			return true
		}
		var req struct {
			Message string `json:"message"`
		}
		if !decode(w, r, &req) || strings.TrimSpace(req.Message) == "" {
			invalid(w)
			return true
		}
		respond(w, map[string]bool{"ok": true}, ext.ShowToast(module, req.Message))
		return true

	case "/v1/ui/clipboard":
		if !ok {
			fail(w, 501, "unsupported_spi", "UI clipboard SPI not configured")
			return true
		}
		var req struct {
			Text string `json:"text"`
		}
		if !decode(w, r, &req) {
			return true
		}
		respond(w, map[string]bool{"ok": true}, ext.CopyClipboard(module, req.Text))
		return true

	case "/v1/ui/open-external":
		if !ok {
			fail(w, 501, "unsupported_spi", "UI open-external SPI not configured")
			return true
		}
		var req struct {
			URL string `json:"url"`
		}
		if !decode(w, r, &req) || strings.TrimSpace(req.URL) == "" {
			invalid(w)
			return true
		}
		if err := ext.OpenExternalURL(module, req.URL); err != nil {
			fail(w, 400, "invalid_url", err.Error())
			return true
		}
		respond(w, map[string]bool{"ok": true}, nil)
		return true
	}
	return false
}

func (g *Gateway) handleLANSPI(ctx context.Context, w http.ResponseWriter, r *http.Request, grant SessionGrant) {
	if !grant.Permissions["lan"] {
		forbidden(w)
		return
	}
	hub := g.lanHub()
	module := grant.ModuleID
	actorID, actorName := "host-"+module, "Host"
	var peers []map[string]any
	if ext, ok := g.extHooks(); ok {
		if id, nm := ext.HostActorIdentity(module); id != "" {
			actorID, actorName = id, nm
		}
		peers = ext.LANPeersSnapshot(module)
	}
	if peers == nil {
		peers = []map[string]any{}
	}

	switch {
	case r.URL.Path == "/v1/lan/info" && r.Method == http.MethodGet:
		ips := lanhub.DetectLANIPv4s()
		if ips == nil {
			ips = []string{}
		}
		respond(w, map[string]any{
			"primary_ip": lanhub.PrimaryLANIPv4(),
			"all_ips":    ips,
			"actor_id":   actorID,
			"actor_name": actorName,
			"peers":      peers,
		}, nil)

	case r.URL.Path == "/v1/lan/rooms" && r.Method == http.MethodGet:
		respond(w, map[string]any{
			"hosted":     hub.ListRooms(module),
			"discovered": hub.DiscoveredRooms(module),
		}, nil)

	case r.URL.Path == "/v1/lan/rooms/discover" && r.Method == http.MethodPost:
		dCtx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer cancel()
		found := hub.DiscoverLANRooms(dCtx, module)
		respond(w, map[string]any{"discovered": found}, nil)

	case r.URL.Path == "/v1/lan/rooms/open" && r.Method == http.MethodPost:
		var req struct {
			RoomID      string `json:"room_id"`
			Name        string `json:"name"`
			Kind        string `json:"kind"` // "game" | "collab" | "custom"
			TickHz      int    `json:"tick_hz"`
			DefaultRole string `json:"default_role"`
		}
		if !decode(w, r, &req) {
			return
		}
		rm, err := hub.CreateRoom(lanhub.RoomSpec{
			RoomID:      req.RoomID,
			ModuleID:    module,
			Kind:        req.Kind,
			Name:        req.Name,
			HostID:      actorID,
			HostName:    actorName,
			TickHz:      req.TickHz,
			DefaultRole: req.DefaultRole,
		}, true)
		if err != nil {
			fail(w, 500, "room_open_failed", err.Error())
			return
		}
		ticket := g.wsTickets.issue(module, actorID, actorName)
		sum := rm.Summary()
		respond(w, map[string]any{
			"room":         sum,
			"local_ws_url": "/v1/lan/ws/" + sum.RoomID + "?ticket=" + url.QueryEscape(ticket),
		}, nil)

	case r.URL.Path == "/v1/lan/ws-ticket" && r.Method == http.MethodPost:
		var req struct {
			Name string `json:"name"`
		}
		_ = decode(w, r, &req)
		nm := strings.TrimSpace(req.Name)
		if nm == "" {
			nm = actorName
		}
		ticket := g.wsTickets.issue(module, actorID, nm)
		respond(w, map[string]any{"ticket": ticket}, nil)

	case strings.HasPrefix(r.URL.Path, "/v1/lan/rooms/") && r.Method == http.MethodDelete:
		roomID := strings.TrimPrefix(r.URL.Path, "/v1/lan/rooms/")
		if !validSegment(roomID) {
			notFound(w)
			return
		}
		rm := hub.GetRoom(roomID)
		if rm != nil {
			sum := rm.Summary()
			if sum.ModuleID != module {
				forbidden(w)
				return
			}
			hub.CloseRoom(roomID)
		}
		respond(w, map[string]bool{"ok": true}, nil)

	default:
		notFound(w)
	}
}

// serveLANWebSocket upgrades GET /v1/lan/ws/<roomID>?ticket=... (or /v1/lan/ws/_remote?ticket=...&ws_url=...)
// on the loopback Gateway so sandboxed module WebViews (`connect-src 'self'`) can both host
// and join 30–60 Hz LAN multiplayer/collab rooms without opening cross-origin CSP holes.
func (g *Gateway) serveLANWebSocket(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	t, ok := g.wsTickets.consume(strings.TrimSpace(q.Get("ticket")))
	if !ok {
		unauthorized(w)
		return
	}
	target := strings.TrimPrefix(r.URL.Path, "/v1/lan/ws/")
	if target == "_remote" {
		remoteWS := strings.TrimSpace(q.Get("ws_url"))
		if !isSafeLANWebSocketTarget(remoteWS) {
			forbidden(w)
			return
		}
		g.proxyRemoteLANWS(w, r, remoteWS, t)
		return
	}
	if !validSegment(target) {
		notFound(w)
		return
	}
	rm := g.lanHub().GetRoom(target)
	if rm == nil {
		notFound(w)
		return
	}
	// Inject verified actor identity into query before handing off to ServeWS.
	nq := r.URL.Query()
	if nq.Get("peer_id") == "" {
		nq.Set("peer_id", t.ActorID)
	}
	if nq.Get("name") == "" {
		nq.Set("name", t.ActorName)
	}
	r2 := r.Clone(r.Context())
	r2.URL.RawQuery = nq.Encode()
	rm.ServeWS(w, r2, "owner")
}

func isSafeLANWebSocketTarget(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(u.Scheme, "ws") {
		return false
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4.IsLoopback() || v4.IsPrivate() {
		return true
	}
	// Also permit Tailscale CGNAT 100.64.0.0/10 for corporate intranet overlays.
	return v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

func (g *Gateway) proxyRemoteLANWS(w http.ResponseWriter, r *http.Request, remoteWS string, t wsTicket) {
	u, err := url.Parse(remoteWS)
	if err != nil {
		invalid(w)
		return
	}
	rq := u.Query()
	if rq.Get("peer_id") == "" {
		rq.Set("peer_id", t.ActorID)
	}
	if rq.Get("name") == "" {
		rq.Set("name", t.ActorName)
	}
	u.RawQuery = rq.Encode()

	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	upConn, err := lanhub.DialWS(ctx, u.String(), nil)
	cancel()
	if err != nil {
		fail(w, 502, "lan_connect_failed", "Could not connect to LAN room")
		return
	}
	defer upConn.Close()

	downConn, err := lanhub.UpgradeWS(w, r)
	if err != nil {
		return
	}
	defer downConn.Close()

	done := make(chan struct{}, 2)
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			msg, rerr := downConn.ReadMessage()
			if rerr != nil {
				return
			}
			if looksUnreliableTick(msg) {
				upConn.SendUnreliableTickRaw(msg)
			} else if upConn.SendReliableRaw(msg) != nil {
				return
			}
		}
	}()
	go func() {
		defer func() { done <- struct{}{} }()
		for {
			msg, rerr := upConn.ReadMessage()
			if rerr != nil {
				return
			}
			if looksUnreliableTick(msg) {
				downConn.SendUnreliableTickRaw(msg)
			} else if downConn.SendReliableRaw(msg) != nil {
				return
			}
		}
	}()
	<-done
}

func looksUnreliableTick(raw []byte) bool {
	s := string(raw)
	return strings.Contains(s, `"type":"tick"`) ||
		strings.Contains(s, `"type":"cursor"`) ||
		strings.Contains(s, `"type":"entity"`)
}

var _ = errors.New
