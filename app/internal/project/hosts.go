package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// A Team talks to one primary server (the Dedicated Server of Connect) and to
// any number of peers (LAN hosts, ConnectPeers). Every replica belongs to the
// server its replica.json names, and everything that needs the network goes
// to that server only. Each server has its own client and its own
// online/error state: a laptop that left the network makes its own projects
// stale and nothing else.

// hostSlot is one connected server.
type hostSlot struct {
	conn    ServerConn
	cli     *Client
	primary bool

	offline atomic.Bool
	lastErr atomic.Value // string: the last error, "" after a success
}

func newHostSlot(conn ServerConn, primary bool) *hostSlot {
	conn.ServerID = strings.TrimSpace(conn.ServerID)
	h := &hostSlot{conn: conn, cli: NewClient(conn), primary: primary}
	h.lastErr.Store("")
	return h
}

func (h *hostSlot) online() bool { return h != nil && !h.offline.Load() }

func (h *hostSlot) setOnline(on bool) {
	if h == nil {
		return
	}
	h.offline.Store(!on)
	if on {
		h.lastErr.Store("")
	}
}

// note records what err says about the server: a success means it answers,
// ErrOffline that it does not. Any other error is an answer, so it leaves
// the online state alone. It returns err.
func (h *hostSlot) note(err error) error {
	if h == nil {
		return err
	}
	switch {
	case err == nil:
		h.setOnline(true)
	case errors.Is(err, ErrOffline):
		h.offline.Store(true)
		h.lastErr.Store(err.Error())
	default:
		h.lastErr.Store(err.Error())
	}
	return err
}

func (h *hostSlot) lastError() string {
	if h == nil {
		return ""
	}
	s, _ := h.lastErr.Load().(string)
	return s
}

// ---------- Lookups ----------

// hostOfLocked returns the slot for an origin's server ID. An origin that
// names no server (a replica made before origins recorded it) belongs to
// the primary, and a primary that does not know its own ID takes any
// origin: only two different IDs are a mismatch. t.mu is held.
func (t *Team) hostOfLocked(serverID string) *hostSlot {
	if serverID == "" {
		return t.primary
	}
	if h := t.hosts[serverID]; h != nil {
		return h
	}
	if t.primary != nil && t.primary.conn.ServerID == "" {
		return t.primary
	}
	return nil
}

// hostFor returns the connected server the replica slug belongs to, or nil
// when that server is not connected.
func (t *Team) hostFor(slug string) *hostSlot {
	// An unreadable origin must not send a peer's requests to the primary.
	// Unjoined projects and valid pre-server-ID records still use the primary.
	origin, err := t.readOrigin(slug)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	sid := origin.ServerID
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hostOfLocked(sid)
}

// hostByID returns the connected server with exactly this ID, or nil.
func (t *Team) hostByID(serverID string) *hostSlot {
	serverID = strings.TrimSpace(serverID)
	t.mu.Lock()
	defer t.mu.Unlock()
	if serverID == "" {
		return nil
	}
	return t.hosts[serverID]
}

// peerSlot returns the connected peer with this ID, or nil.
func (t *Team) peerSlot(serverID string) *hostSlot {
	if h := t.hostByID(serverID); h != nil && !h.primary {
		return h
	}
	return nil
}

// namedHost resolves the serverID argument of the *OnHost methods: a
// connected server's ID, or "" for the primary.
func (t *Team) namedHost(serverID string) (*hostSlot, error) {
	serverID = strings.TrimSpace(serverID)
	h := t.hostByID(serverID)
	if serverID == "" {
		h = t.primarySlot()
	}
	if h == nil {
		if serverID == "" {
			return nil, fmt.Errorf("%w: no team server connected", ErrOffline)
		}
		return nil, fmt.Errorf("%w: the server %s is not connected", ErrOffline, serverID)
	}
	return h, nil
}

// syncHost returns the server a replica syncs with. ok is false, with no
// error, for a replica of a server that is not connected while others are:
// syncing leaves it alone. With no server at all the error is ErrOffline.
func (t *Team) syncHost(slug string) (h *hostSlot, ok bool, err error) {
	if h = t.hostFor(slug); h != nil {
		return h, true, nil
	}
	if !t.AnyConnected() {
		return nil, false, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	return nil, false, nil
}

// clientOf returns the client of the server the project slug belongs to.
func (t *Team) clientOf(slug string) (*Client, error) {
	if h := t.hostFor(slug); h != nil {
		return h.cli, nil
	}
	if !t.AnyConnected() {
		return nil, fmt.Errorf("%w: no team server connected", ErrOffline)
	}
	return nil, fmt.Errorf("%w: the server of %s is not connected", ErrOffline, slug)
}

// noteFor is hostSlot.note on the server of the project slug.
func (t *Team) noteFor(slug string, err error) error {
	return t.hostFor(slug).note(err)
}

// connOf returns the connection to the server of the project slug (zero
// when it is not connected): who the caller is there.
func (t *Team) connOf(slug string) ServerConn {
	if h := t.hostFor(slug); h != nil {
		return h.conn
	}
	return ServerConn{}
}

// handleFor returns the caller's handle on the server of the project slug,
// for what is written locally in their name. With that server away it is
// the handle on the primary, and "me" when there is none.
func (t *Team) handleFor(slug string) string {
	if h := t.connOf(slug).Handle; h != "" {
		return h
	}
	if h := t.Conn().Handle; h != "" {
		return h
	}
	return "me"
}

// syncLock returns the lock that lets one pull or scan of a replica run at a
// time. It is per replica, so a server that does not answer holds up only
// its own projects.
func (t *Team) syncLock(slug string) *sync.Mutex {
	t.mu.Lock()
	defer t.mu.Unlock()
	mu := t.syncLocks[slug]
	if mu == nil {
		mu = &sync.Mutex{}
		t.syncLocks[slug] = mu
	}
	return mu
}

// ---------- Peers ----------

// AnyConnected reports whether any server is configured, the primary or a
// peer.
func (t *Team) AnyConnected() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.hosts) > 0
}

// ConnectPeers attaches the workspace to LAN hosts next to the primary
// server. Each peer is added, or replaces the connection held under the same
// ServerID; peers that are not named stay (DisconnectPeer removes one). A
// peer needs a ServerID, and one with the primary's ID is ignored: the
// primary keeps its connection. Like Connect it does not touch the network.
func (t *Team) ConnectPeers(peers []ServerConn) {
	if t == nil || t.mem == nil {
		return
	}
	t.mu.Lock()
	for _, conn := range peers {
		slot := newHostSlot(conn, false)
		id := slot.conn.ServerID
		if id == "" {
			continue
		}
		if cur := t.hosts[id]; cur != nil && cur.primary {
			continue
		}
		t.hosts[id] = slot
	}
	some := len(t.hosts) > 0
	t.mu.Unlock()
	if some {
		t.mem.SetProjectOverlay(t)
	}
}

// DisconnectPeer detaches one peer. Its replicas stay on disk as read-only
// caches unless deleteReplicas is set. The primary is not a peer: Disconnect
// detaches it.
func (t *Team) DisconnectPeer(serverID string, deleteReplicas bool) {
	if t == nil || t.mem == nil {
		return
	}
	serverID = strings.TrimSpace(serverID)
	t.mu.Lock()
	h := t.hosts[serverID]
	if serverID == "" || h == nil || h.primary {
		t.mu.Unlock()
		return
	}
	delete(t.hosts, serverID)
	left := len(t.hosts)
	t.mu.Unlock()
	if left == 0 {
		t.mem.SetProjectOverlay(nil)
	}
	if !deleteReplicas {
		return
	}
	for _, id := range t.Replicas() {
		if t.origin(id).ServerID == serverID {
			_, _ = t.dropIfPresent(id, nil, false)
		}
	}
}

// Peers returns the connections to the peers, by ServerID.
func (t *Team) Peers() []ServerConn {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]ServerConn, 0, len(t.hosts))
	for _, h := range t.hosts {
		if !h.primary {
			out = append(out, h.conn)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ServerID < out[j].ServerID })
	return out
}

// HostConnFor returns the connection to the server a joined Team Project
// belongs to. ok is false for a project that is not a replica and for one
// whose server is not connected.
func (t *Team) HostConnFor(id string) (ServerConn, bool) {
	if t == nil || t.mem == nil {
		return ServerConn{}, false
	}
	slug := t.mem.ResolveProjectAlias(id)
	if !t.isReplica(slug) {
		return ServerConn{}, false
	}
	h := t.hostFor(slug)
	if h == nil {
		return ServerConn{}, false
	}
	return h.conn, true
}

// HostState reports what the last requests to a connected server said:
// whether it answered and the last error ("" after a success). serverID ""
// is the primary. ok is false for a server that is not connected.
func (t *Team) HostState(serverID string) (online bool, lastErr string, ok bool) {
	if t == nil {
		return false, "", false
	}
	h, err := t.namedHost(serverID)
	if err != nil {
		return false, "", false
	}
	return h.online(), h.lastError(), true
}

// PublishToHost is Publish to the connected server serverID (a peer, or the
// primary): the local project becomes a Team Project of that server.
func (t *Team) PublishToHost(ctx context.Context, serverID, id string) (Info, error) {
	h, err := t.namedHost(serverID)
	if err != nil {
		return Info{}, err
	}
	return t.publishOn(ctx, h, id)
}

// JoinOnHost is Join for a Team Project of the connected server serverID.
func (t *Team) JoinOnHost(ctx context.Context, serverID, id string) (Info, error) {
	h, err := t.namedHost(serverID)
	if err != nil {
		return Info{}, err
	}
	return t.joinOn(ctx, h, id)
}

// AvailableOnHost is Available for the connected server serverID: its Team
// Projects the caller belongs to that have no replica on this device.
func (t *Team) AvailableOnHost(ctx context.Context, serverID string) ([]Info, error) {
	h, err := t.namedHost(serverID)
	if err != nil {
		return nil, err
	}
	list, err := h.cli.List(ctx, false)
	if err != nil {
		return nil, h.note(err)
	}
	h.setOnline(true)
	out := make([]Info, 0, len(list))
	for _, inf := range list {
		if !t.isReplica(inf.ID) {
			out = append(out, inf)
		}
	}
	return out, nil
}

// SyncHost is SyncAll for the replicas of one connected server. It returns
// that server's first error; a server that is not connected is ErrOffline.
func (t *Team) SyncHost(ctx context.Context, serverID string) error {
	h, err := t.namedHost(serverID)
	if err != nil {
		return err
	}
	var ids []string
	for _, id := range t.Replicas() {
		if t.hostFor(id) == h {
			ids = append(ids, id)
		}
	}
	return t.syncList(ctx, ids)
}

// ---------- A project that moved to another server ----------

const replicaMovedFile = "moved.json"

// MovedTo returns where a joined Team Project moved, when its server said so
// and this device could not follow yet: the new server is not connected, or
// the caller is not a member there.
func (t *Team) MovedTo(id string) (ProjectMovedRedirect, bool) {
	if t == nil || t.mem == nil {
		return ProjectMovedRedirect{}, false
	}
	var redir ProjectMovedRedirect
	ok := readJSON(t.metaPath(t.mem.ResolveProjectAlias(id), replicaMovedFile), &redir)
	return redir, ok && redir.MovedToServerID != ""
}

// movedSwitch follows a move when err is the old server's "moved" answer.
// It reports whether the replica now belongs to another server.
func (t *Team) movedSwitch(ctx context.Context, slug string, err error) bool {
	var moved *MovedError
	if !errors.As(err, &moved) {
		return false
	}
	return t.followMove(ctx, slug, moved.Redirect)
}

// followMove points the replica slug at the server its project moved to.
// A redirect is only a hint: the replica switches only to a server this
// device is already connected to, with the address and the credentials it
// already has for it, and only after that server confirmed that the caller
// is a member of the project there. Otherwise the replica stays as it is, a
// cache of the old server, and the redirect is remembered (MovedTo).
func (t *Team) followMove(ctx context.Context, slug string, redir ProjectMovedRedirect) bool {
	cur := t.hostFor(slug)
	target := t.hostByID(redir.MovedToServerID)
	wait := func(why string) bool {
		var known ProjectMovedRedirect
		p := t.metaPath(slug, replicaMovedFile)
		if !readJSON(p, &known) || known.MovedToServerID != redir.MovedToServerID {
			_ = writeJSON(p, redir)
			t.notice(slug, "该团队项目已迁移到另一台服务器（"+redir.MovedToURL+"）；"+why)
		}
		return false
	}
	if target == nil || target == cur {
		return wait("连接到那台服务器后会自动切换。")
	}
	if _, err := target.cli.Info(ctx, slug); err != nil {
		_ = target.note(err)
		if errors.Is(err, ErrOffline) {
			return wait("那台服务器暂时连接不上，稍后会自动切换。")
		}
		return wait("你还不是那台服务器上该项目的成员，请向项目所有者要一份邀请。")
	}
	target.setOnline(true)
	o := t.origin(slug)
	o.ServerID, o.ServerURL = target.conn.ServerID, target.conn.URL
	if err := t.saveOrigin(slug, o); err != nil {
		return false
	}
	_ = os.Remove(t.metaPath(slug, replicaMovedFile))
	name := strings.TrimSpace(target.conn.ServerName)
	if name == "" {
		name = target.conn.URL
	}
	t.notice(slug, "该团队项目已迁移到 "+name+"，本机副本已切换过去。")
	if t.hooks.Changed != nil {
		t.hooks.Changed(slug)
	}
	return true
}

// originOn rewrites a replica's origin to the server of h.
func (t *Team) originOn(slug string, h *hostSlot, role Role) error {
	o := t.origin(slug)
	o.ServerID, o.ServerURL = h.conn.ServerID, h.conn.URL
	if role != "" {
		o.Role = string(role)
	}
	return t.saveOrigin(slug, o)
}
