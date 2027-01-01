package serve

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"agentlite/internal/control"
	"agentlite/internal/hybrid/link"
	"agentlite/internal/hybrid/wire"
	"agentlite/internal/lanhub"
	"agentlite/internal/project"
)

// wsHub holds the WebSocket connections of signed-in devices.
//
// For Team Projects the socket carries notifications only: a "changed" frame
// tells a device that a project moved on, and the device then asks the REST
// API for the difference. A device that misses a frame loses nothing; it
// catches up at its next pull. Synced threads use the socket for their events
// and for tool calls: events are numbered, so a gap is filled over REST, and
// calls are settled by exec.Router, which survives a lost connection.
type wsHub struct {
	mu     sync.Mutex
	conns  map[string]map[*lanhub.WSConn]*wsPeer // user ID → connections
	closed bool
	wg     sync.WaitGroup
}

// wsPeer is who a connection belongs to: the device of the token it was
// opened with, never what the client says it is.
type wsPeer struct {
	device string
	ready  bool // said hello, so it understands calls
}

func newWSHub() *wsHub {
	return &wsHub{conns: map[string]map[*lanhub.WSConn]*wsPeer{}}
}

// add registers a connection and counts its handler in wg; first reports
// whether the user had none.
func (h *wsHub) add(uid, device string, c *lanhub.WSConn) (first, ok bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return false, false
	}
	set := h.conns[uid]
	if set == nil {
		set = map[*lanhub.WSConn]*wsPeer{}
		h.conns[uid] = set
	}
	set[c] = &wsPeer{device: device}
	h.wg.Add(1) // under mu, so never concurrent with closeAll's Wait
	return len(set) == 1, true
}

// remove unregisters a connection. last reports whether it was the user's
// last one, deviceGone whether its device was connected and no longer is.
func (h *wsHub) remove(uid string, c *lanhub.WSConn) (last, deviceGone bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.conns[uid]
	peer := set[c]
	if peer == nil {
		return false, false
	}
	delete(set, c)
	deviceGone = peer.ready && !h.deviceOnlineLocked(uid, peer.device)
	if len(set) == 0 {
		delete(h.conns, uid)
		return true, deviceGone
	}
	return false, deviceGone
}

// markReady notes that a connection said hello; first reports whether its
// device was not connected before.
func (h *wsHub) markReady(uid string, c *lanhub.WSConn) (first bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	peer := h.conns[uid][c]
	if peer == nil || peer.ready {
		return false
	}
	first = !h.deviceOnlineLocked(uid, peer.device)
	peer.ready = true
	return first
}

func (h *wsHub) deviceOnlineLocked(uid, device string) bool {
	for _, p := range h.conns[uid] {
		if p.ready && p.device == device {
			return true
		}
	}
	return false
}

// deviceOnline reports whether a device of uid is connected.
func (h *wsHub) deviceOnline(uid, device string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return device != "" && h.deviceOnlineLocked(uid, device)
}

// firstOnlineDevice returns one ready device ID connected for uid, or "".
func (h *wsHub) firstOnlineDevice(uid string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range h.conns[uid] {
		if p != nil && p.ready && p.device != "" {
			return p.device
		}
	}
	return ""
}

// sendDevice queues a frame for one device. A device has one connection; for
// the moment in which a new one replaces a dead one, both get the frame, and
// the device runs a call once however often it hears of it.
func (h *wsHub) sendDevice(uid, device string, f wire.Frame) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	var targets []*lanhub.WSConn
	h.mu.Lock()
	for c, p := range h.conns[uid] {
		if p.ready && p.device == device {
			targets = append(targets, c)
		}
	}
	h.mu.Unlock()
	err = link.ErrOffline
	for _, c := range targets {
		if c.SendReliableRaw(raw) == nil {
			err = nil
		}
	}
	return err
}

// drop closes the connections of a user, or of one device when device is set.
func (h *wsHub) drop(uid, device string) {
	var targets []*lanhub.WSConn
	h.mu.Lock()
	for u, set := range h.conns {
		for c, p := range set {
			if (uid == "" || u == uid) && (device == "" || p.device == device) {
				targets = append(targets, c)
			}
		}
	}
	h.mu.Unlock()
	for _, c := range targets {
		_ = c.Close()
	}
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
	// A web guest cannot see a task session, including its activity timing.
	if ev.Kind != project.ChangeKindSession && ev.Kind != project.ChangeKindSessionAssignment {
		s.guests.ring(ev.ProjectID)
	}
	if s.hub == nil || len(ev.Notify) == 0 {
		return
	}
	if !s.projectAllowed(ev.ProjectID) {
		// A server limited to some projects says nothing about the others:
		// not that they exist, not that they change.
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
	if allowed := s.AllowedProjects(); allowed != nil {
		// Only the people the caller shares a served project with.
		peers = s.shared.CoMembersIn(id.UID, allowed)
	}
	if len(peers) == 0 {
		return
	}
	s.hub.send(peers, wire.New(wire.TypePresence, wire.Presence{UID: id.UID, Handle: id.Handle, Online: online}))
}

// handleWS serves GET /v2/ws: bearer authentication on the upgrade request,
// then hello → welcome, ping → pong, the frames of the caller's own synced
// threads, and server-pushed frames until either side closes.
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
	first, ok := s.hub.add(id.UID, id.DeviceID, conn)
	if !ok {
		_ = conn.Close()
		return
	}
	defer s.hub.wg.Done()
	if first {
		s.presence(id, true)
	}
	sess := &wsSession{s: s, id: id, conn: conn, subs: map[string]func(){}, inputs: map[string]chan wire.Frame{}}
	defer func() {
		sess.close()
		_ = conn.Close()
		last, deviceGone := s.hub.remove(id.UID, conn)
		if deviceGone {
			s.router.DeviceDisconnected(id.UID, id.DeviceID)
			s.notifyUser(id.UID, wire.KindDevices, id.DeviceID, 0)
		}
		if last {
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
		sess.handle(f)
	}
}

// notifyUser tells the user's own connections that something of theirs changed.
func (s *Server) notifyUser(uid, kind, ref string, seq uint64) {
	f := wire.New(wire.TypeChanged, wire.Changed{Kind: kind, ID: ref, Seq: seq})
	f.Seq = seq
	s.hub.send([]string{uid}, f)
}

const (
	// subBurst is how many missed events a sub answers over the socket. With
	// more missing the device sees a gap and asks the REST API.
	subBurst = 64
	// inputBacklog bounds the messages waiting for one thread on one connection.
	inputBacklog = 32

	heartbeatSeconds = int(link.PingInterval / 1e9)
)

// wsSession is the state of one connection. Its maps belong to the read loop.
type wsSession struct {
	s      *Server
	id     identity
	conn   *lanhub.WSConn
	subs   map[string]func()          // thread → unsubscribe
	inputs map[string]chan wire.Frame // thread → messages, handed in one by one
}

func (c *wsSession) close() {
	for _, cancel := range c.subs {
		cancel()
	}
	for _, ch := range c.inputs {
		close(ch)
	}
}

func (c *wsSession) handle(f wire.Frame) {
	s, id := c.s, c.id
	if s.opts.LANOnly {
		switch f.Type {
		case wire.TypeSub, wire.TypeInput, wire.TypeAbort:
			c.refuse(f, errLANOnly("synced threads"))
			return
		}
	}
	switch f.Type {
	case wire.TypeHello:
		var h wire.Hello
		_ = json.Unmarshal(f.Body, &h)
		if h.ToolHash != "" || h.L1Hash != "" {
			_, _ = s.db.Exec(`UPDATE devices SET tool_hash = ?, l1_hash = ? WHERE device_id = ? AND uid = ?`,
				clip(h.ToolHash, 64), clip(h.L1Hash, 64), id.DeviceID, id.UID)
		}
		first := s.hub.markReady(id.UID, c.conn)
		s.router.DeviceConnected(id.UID, id.DeviceID)
		_ = c.conn.SendReliable(wire.New(wire.TypeWelcome, s.welcome(id)))
		if first {
			s.notifyUser(id.UID, wire.KindDevices, id.DeviceID, 0)
		}
	case wire.TypePing:
		s.markSeen(id.UID, s.now())
		pong := wire.New(wire.TypePong, nil)
		pong.ID = f.ID
		_ = c.conn.SendReliable(pong)

	case wire.TypeSub:
		var sub wire.Sub
		_ = json.Unmarshal(f.Body, &sub)
		c.subscribe(f, sub.Since)
	case wire.TypeUnsub:
		if cancel := c.subs[f.Thread]; cancel != nil {
			cancel()
			delete(c.subs, f.Thread)
		}
	case wire.TypeInput:
		c.input(f)
	case wire.TypeAbort:
		a, err := s.threads.Actor(id.UID, f.Thread)
		if err != nil {
			c.refuse(f, err)
			return
		}
		s.hub.wg.Add(1) // the handler holds one, so Wait has not returned
		go func() {
			defer s.hub.wg.Done()
			_ = a.Abort()
		}()

	case wire.TypeResult:
		var res wire.ToolResult
		if json.Unmarshal(f.Body, &res) == nil {
			s.router.Result(id.UID, id.DeviceID, res)
		}
	case wire.TypeJournal:
		var j wire.Journal
		if json.Unmarshal(f.Body, &j) == nil {
			s.router.Journal(id.UID, id.DeviceID, j)
		}
	}
}

func (c *wsSession) refuse(f wire.Frame, err error) {
	var ae *control.APIError
	if !errors.As(threadAPIError(err), &ae) {
		ae = control.ErrInternal(err.Error())
	}
	out := wire.New(wire.TypeError, wire.ErrorBody{Status: ae.Status, Code: ae.Code, Message: ae.Message})
	out.ID, out.Thread = f.ID, f.Thread
	_ = c.conn.SendReliable(out)
}

func (c *wsSession) subscribe(f wire.Frame, since uint64) {
	a, err := c.s.threads.Actor(c.id.UID, f.Thread)
	if err != nil {
		c.refuse(f, err)
		return
	}
	if cancel := c.subs[f.Thread]; cancel != nil {
		cancel()
		delete(c.subs, f.Thread)
	}
	conn, thread := c.conn, f.Thread
	cancel, err := a.Subscribe(since, subBurst, func(env wire.EventEnvelope) {
		ev := wire.New(wire.TypeEvent, env)
		ev.Thread, ev.Seq = thread, env.Seq
		_ = conn.SendReliable(ev) // queues; a full queue closes the connection
	})
	if err != nil {
		c.refuse(f, err)
		return
	}
	c.subs[f.Thread] = cancel
}

// input queues a message for its thread. Starting a thread's agent can take a
// while; that holds up neither this connection nor any other thread.
func (c *wsSession) input(f wire.Frame) {
	if _, err := c.s.threads.Actor(c.id.UID, f.Thread); err != nil {
		c.ack(f, wire.InputAck{Error: threadAPIError(err).Error()})
		return
	}
	ch := c.inputs[f.Thread]
	if ch == nil {
		ch = make(chan wire.Frame, inputBacklog)
		c.inputs[f.Thread] = ch
		c.s.hub.wg.Add(1) // the handler holds one, so Wait has not returned
		go func() {
			defer c.s.hub.wg.Done()
			for f := range ch {
				c.submit(f)
			}
		}()
	}
	select {
	case ch <- f:
	default:
		c.ack(f, wire.InputAck{Error: "too many messages are waiting for this thread"})
	}
}

func (c *wsSession) submit(f wire.Frame) {
	var in wire.ThreadInput
	if err := json.Unmarshal(f.Body, &in); err != nil {
		c.ack(f, wire.InputAck{Error: "invalid input: " + err.Error()})
		return
	}
	a, err := c.s.threads.Actor(c.id.UID, f.Thread)
	if err != nil {
		c.ack(f, wire.InputAck{Error: threadAPIError(err).Error()})
		return
	}
	ack, err := a.Submit(context.Background(), in)
	if err != nil {
		ack = wire.InputAck{Error: threadAPIError(err).Error()}
	}
	c.ack(f, ack)
}

func (c *wsSession) ack(f wire.Frame, ack wire.InputAck) {
	out := wire.New(wire.TypeInputAck, ack)
	out.ID, out.Thread = f.ID, f.Thread
	_ = c.conn.SendReliable(out)
}

// welcome describes the server to a device that said hello, with the state of
// everything it may want to catch up on.
func (s *Server) welcome(id identity) wire.Welcome {
	w := wire.Welcome{
		ServerID: s.meta.ServerID, UID: id.UID, Handle: id.Handle, ServerTime: s.now().Unix(),
		HeartbeatS: heartbeatSeconds,
	}
	if list, err := s.threads.List(id.UID); err == nil {
		for _, t := range list {
			w.Threads = append(w.Threads, wire.WelcomeThread{ID: t.ID, LastSeq: t.LastSeq, Running: t.Running})
		}
	}
	if list, err := s.shared.List(actorOf(id), false); err == nil {
		for _, p := range list {
			w.Projects = append(w.Projects, wire.WelcomeProject{ID: p.ID, Seq: p.ChangeSeq})
		}
	}
	return w
}
