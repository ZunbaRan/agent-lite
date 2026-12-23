package serve

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/lanhub"
	"agentlite/internal/project"
)

// wsHub holds the WebSocket connections of signed-in devices. The socket
// carries notifications only: a "changed" frame tells a device that a Team
// Project moved on, and the device then asks the REST API for the difference.
// A device that misses a frame therefore loses nothing; it catches up at its
// next pull.
type wsHub struct {
	mu     sync.Mutex
	conns  map[string]map[*lanhub.WSConn]struct{} // user ID → connections
	closed bool
	wg     sync.WaitGroup
}

func newWSHub() *wsHub {
	return &wsHub{conns: map[string]map[*lanhub.WSConn]struct{}{}}
}

// add registers a connection and counts its handler in wg; first reports
// whether the user had none.
func (h *wsHub) add(uid string, c *lanhub.WSConn) (first, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false, false
	}
	set := h.conns[uid]
	if set == nil {
		set = map[*lanhub.WSConn]struct{}{}
		h.conns[uid] = set
	}
	set[c] = struct{}{}
	h.wg.Add(1) // under mu, so never concurrent with closeAll's Wait
	return len(set) == 1, true
}

// remove unregisters a connection; last reports whether it was the user's last.
func (h *wsHub) remove(uid string, c *lanhub.WSConn) (last bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.conns[uid]
	if set == nil {
		return false
	}
	delete(set, c)
	if len(set) == 0 {
		delete(h.conns, uid)
		return true
	}
	return false
}

func (h *wsHub) online() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, 0, len(h.conns))
	for uid := range h.conns {
		out = append(out, uid)
	}
	return out
}

// send queues a frame for every connection of the given users. It never
// blocks: a connection whose queue is full is closed by lanhub.
func (h *wsHub) send(uids []string, f wire.Frame) {
	raw, err := json.Marshal(f)
	if err != nil {
		return
	}
	var targets []*lanhub.WSConn
	h.mu.Lock()
	sent := map[string]bool{}
	for _, uid := range uids {
		if sent[uid] {
			continue
		}
		sent[uid] = true
		for c := range h.conns[uid] {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	for _, c := range targets {
		_ = c.SendReliableRaw(raw)
	}
}

// closeAll closes every connection and waits for their handlers to return.
func (h *wsHub) closeAll() {
	h.mu.Lock()
	h.closed = true
	var all []*lanhub.WSConn
	for _, set := range h.conns {
		for c := range set {
			all = append(all, c)
		}
	}
	h.mu.Unlock()
	for _, c := range all {
		_ = c.Close()
	}
	h.wg.Wait()
}

// onProjectChange is project.Shared's change callback: it tells the online
// members of the project that there is something to pull.
func (s *Server) onProjectChange(ev project.ChangeEvent) {
	if ev.Kind == wire.KindMembers && s.rooms != nil {
		s.rooms.closeProject(ev.ProjectID)
	}
	if s.hub == nil || len(ev.Notify) == 0 {
		return
	}
	f := wire.New(wire.TypeChanged, wire.Changed{Kind: ev.Kind, ID: ev.ProjectID, Seq: ev.Seq})
	f.Seq = ev.Seq
	s.hub.send(ev.Notify, f)
}

// onlineUsers merges the users seen on REST recently with those holding a
// WebSocket connection.
func (s *Server) onlineUsers() map[string]bool {
	out := s.onlineSet()
	if s.hub != nil {
		for _, uid := range s.hub.online() {
			out[uid] = true
		}
	}
	return out
}

func (s *Server) presence(id identity, online bool) {
	if s.shared == nil {
		return
	}
	peers := s.shared.CoMembers(id.UID)
	if len(peers) == 0 {
		return
	}
	s.hub.send(peers, wire.New(wire.TypePresence, wire.Presence{UID: id.UID, Handle: id.Handle, Online: online}))
}

// handleWS serves GET /v2/ws: bearer authentication on the upgrade request,
// then hello → welcome, ping → pong, and server-pushed presence and changed
// frames until either side closes.
func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, methodNotAllowed(r.Method))
		return
	}
	id, err := s.authenticate(r)
	if err != nil {
		writeError(w, err)
		return
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		writeError(w, control.ErrInvalidArg("/v2/ws is a WebSocket endpoint"))
		return
	}
	conn, err := lanhub.UpgradeWS(w, r)
	if err != nil {
		s.logf("serve: websocket upgrade for @%s failed: %v", id.Handle, err)
		return
	}
	first, ok := s.hub.add(id.UID, conn)
	if !ok {
		_ = conn.Close()
		return
	}
	defer s.hub.wg.Done()
	if first {
		s.presence(id, true)
	}
	defer func() {
		_ = conn.Close()
		if s.hub.remove(id.UID, conn) {
			s.presence(id, false)
		}
	}()

	for {
		raw, err := conn.ReadMessage()
		if err != nil {
			return
		}
		f, err := wire.Decode(raw)
		if err != nil {
			continue
		}
		switch f.Type {
		case wire.TypeHello:
			_ = conn.SendReliable(wire.New(wire.TypeWelcome, wire.Welcome{
				ServerID: s.meta.ServerID, UID: id.UID, Handle: id.Handle, ServerTime: s.now().Unix(),
			}))
		case wire.TypePing:
			s.markSeen(id.UID, s.now())
			pong := wire.New(wire.TypePong, nil)
			pong.ID = f.ID
			_ = conn.SendReliable(pong)
		}
	}
}
