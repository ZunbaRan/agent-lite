package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/a2a"
	"agentlite/internal/lanhub"
)

// ==================== KOI POND LAN ROOM (HOST / JOIN) ====================
//
// Real multiplayer LAN room for 金鱼池塘 (koi-pond):
//   - Replaces passive LAN scanning ("自嗨") with explicit Host / Join rooms so
//     ONLY colleagues who actually enter the same pond swim together, share
//     live bubbles, mood tags, and feeding pellets/ripples (zero LLM tokens,
//     zero formal Inbox spam, zero background goroutines in solo mode).

const (
	koiPondDefaultPort  = 19827
	koiPondMaxNetEvents = 32
	koiPondPeerStaleTTL = 12 * time.Second
)

type koiFishWire struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Mood         string  `json:"mood"`
	ColorIdx     int     `json:"color_idx"`
	X            float32 `json:"x"`
	Y            float32 `json:"y"`
	VX           float32 `json:"vx,omitempty"`
	VY           float32 `json:"vy,omitempty"`
	Angle        float32 `json:"angle"`
	Bubble       string  `json:"bubble,omitempty"`
	BubbleSeq    int64   `json:"bubble_seq,omitempty"`
	Seq          uint64  `json:"seq,omitempty"`
	ServerTimeMs int64   `json:"server_time_ms,omitempty"`
}

func koiWireToEntity(w koiFishWire) lanhub.EntityState {
	return lanhub.EntityState{
		ID:           w.ID,
		Name:         w.Name,
		Seq:          w.Seq,
		ServerTimeMs: w.ServerTimeMs,
		X:            w.X,
		Y:            w.Y,
		VX:           w.VX,
		VY:           w.VY,
		Angle:        w.Angle,
		Moving:       true,
		ColorIdx:     w.ColorIdx,
		Status:       w.Mood,
		Bubble:       w.Bubble,
		BubbleSeq:    w.BubbleSeq,
	}
}

func koiEntityToWire(st lanhub.EntityState) koiFishWire {
	return koiFishWire{
		ID:           st.ID,
		Name:         st.Name,
		Mood:         st.Status,
		ColorIdx:     st.ColorIdx,
		X:            st.X,
		Y:            st.Y,
		VX:           st.VX,
		VY:           st.VY,
		Angle:        st.Angle,
		Bubble:       st.Bubble,
		BubbleSeq:    st.BubbleSeq,
		Seq:          st.Seq,
		ServerTimeMs: st.ServerTimeMs,
	}
}

type koiRoomInfo struct {
	RoomName  string `json:"room_name"`
	HostID    string `json:"host_id"`
	HostName  string `json:"host_name"`
	HostAddr  string `json:"host_addr"`
	FishCount int    `json:"fish_count"`
}

type koiDiscoveredRoom struct {
	RoomName  string
	HostName  string
	Addr      string
	FishCount int
	LastSeen  time.Time
}

type koiNetEvent struct {
	Seq       int64   `json:"seq"`
	Kind      string  `json:"kind"` // "bubble" | "feed"
	ActorID   string  `json:"actor_id"`
	ActorName string  `json:"actor_name"`
	Text      string  `json:"text,omitempty"`
	Count     int     `json:"count,omitempty"`
	X         float32 `json:"x,omitempty"`
	Y         float32 `json:"y,omitempty"`
}

type koiSyncRequest struct {
	Fish         koiFishWire   `json:"fish"`
	LastEventSeq int64         `json:"last_event_seq"`
	Events       []koiNetEvent `json:"events,omitempty"`
}

type koiSyncResponse struct {
	RoomName  string               `json:"room_name"`
	HostName  string               `json:"host_name"`
	Fish      []koiFishWire        `json:"fish"`
	History   []PondBubbleLogEntry `json:"history"`
	Events    []koiNetEvent        `json:"events,omitempty"`
	LatestSeq int64                `json:"latest_seq"`
}

type koiHostFishRec struct {
	wire     koiFishWire
	lastSeen time.Time
}

type koiLANRoom struct {
	mu           sync.Mutex
	mode         string // "solo" | "host" | "client"
	roomName     string
	hostAddr     string
	hostName     string
	lastErr      string
	myBubbleSeq  int64
	cachedSelfID string
	cachedName   string

	httpLn       net.Listener
	httpSrv      *http.Server
	hostStopCh   chan struct{}
	hubRoom      *lanhub.Room
	hostInterp   *lanhub.EntityInterpolator
	clientStopCh chan struct{}
	httpClient   *http.Client
	wsClient     *lanhub.RoomClient

	lastEventSeq int64
	outboxEvents []koiNetEvent
	hostMembers  map[string]*koiHostFishRec
	eventLog     []koiNetEvent
	eventSeq     int64
	discovered   map[string]koiDiscoveredRoom
}

func newKoiLANRoom() *koiLANRoom {
	return &koiLANRoom{
		mode:        "solo",
		httpClient:  &http.Client{Timeout: 1800 * time.Millisecond},
		hostMembers: map[string]*koiHostFishRec{},
		discovered:  map[string]koiDiscoveredRoom{},
	}
}

func (st *koiPondState) cachedSelfIdentity(s *Shell) (id, name string) {
	if st.room != nil {
		st.room.mu.Lock()
		cid, cname := st.room.cachedSelfID, st.room.cachedName
		st.room.mu.Unlock()
		if cid != "" && cname != "" {
			return cid, cname
		}
	}
	id, name = st.selfAgentIdentity(s)
	if id == "self" {
		id = fmt.Sprintf("koi-%p", st)
	}
	if st.room != nil {
		st.room.mu.Lock()
		st.room.cachedSelfID = id
		st.room.cachedName = name
		st.room.mu.Unlock()
	}
	return id, name
}

// koiPondStartHost starts a LAN Koi Pond room host and announces it to LAN A2A peers.
func (s *Shell) koiPondStartHost(roomName string) (string, error) {
	st := s.koiPond()
	selfID, selfName := st.cachedSelfIdentity(s)
	roomName = strings.TrimSpace(roomName)
	if roomName == "" {
		roomName = selfName + "的摸鱼池塘"
	}

	s.koiPondLeaveRoom()

	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", koiPondDefaultPort))
	if err != nil {
		ln, err = net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			return "", fmt.Errorf("listen koi pond host: %w", err)
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	addr := net.JoinHostPort(psDetectLocalIPv4(), fmt.Sprintf("%d", port))

	rm := st.room
	hostInterp := lanhub.NewEntityInterpolator(lanhub.InterpolatorConfig{
		TickHz:        30.0,
		MinInterpMs:   55.0,
		MaxInterpMs:   130.0,
		MaxExtrapMs:   120.0,
		SnapThreshold: 0.65,
		StaleTTL:      koiPondPeerStaleTTL,
	}, nil)

	hubRoom, _ := s.LANHub().CreateRoom(lanhub.RoomSpec{
		RoomID:      "koi-pond-host",
		ModuleID:    koiPondModuleID,
		Kind:        "game",
		Name:        roomName,
		TickHz:      30,
		DefaultRole: "player",
		HostID:      selfID,
		HostName:    selfName,
		BuildHostWorld: func() (map[string]any, *lanhub.EntityState) {
			hw := s.buildSelfFishWire(st)
			rm.mu.Lock()
			rName, hName := rm.roomName, rm.hostName
			rm.mu.Unlock()
			ent := koiWireToEntity(hw)
			ent.ServerTimeMs = time.Now().UnixMilli()
			return map[string]any{
				"room_name": rName,
				"host_name": hName,
			}, &ent
		},
		OnClientEntity: func(peer lanhub.Participant, ent lanhub.EntityState) {
			now := time.Now()
			w := koiEntityToWire(ent)
			rm.mu.Lock()
			rm.hostMembers[peer.ID] = &koiHostFishRec{wire: w, lastSeen: now}
			rm.mu.Unlock()
			hostInterp.IngestBatch([]lanhub.EntityState{ent}, selfID, now)
			sampled := hostInterp.Sample(now)
			wires := make([]koiFishWire, 0, len(sampled))
			for _, es := range sampled {
				wires = append(wires, koiEntityToWire(es))
			}
			st.mu.Lock()
			st.applyHermiteRemoteFishLocked(wires, selfID, now, 0)
			st.mu.Unlock()
		},
		OnPeersChanged: func(peers []lanhub.Participant) {
			alive := make(map[string]bool, len(peers))
			for _, p := range peers {
				alive[p.ID] = true
			}
			rm.mu.Lock()
			for id := range rm.hostMembers {
				if !alive[id] {
					delete(rm.hostMembers, id)
					hostInterp.Remove(id)
				}
			}
			rm.mu.Unlock()
			now := time.Now()
			sampled := hostInterp.Sample(now)
			wires := make([]koiFishWire, 0, len(sampled))
			for _, es := range sampled {
				wires = append(wires, koiEntityToWire(es))
			}
			st.mu.Lock()
			st.applyHermiteRemoteFishLocked(wires, selfID, now, 0)
			st.mu.Unlock()
		},
		OnRoomEvent: func(actor lanhub.Participant, ev lanhub.RoomEvent) map[string]any {
			netEv := koiNetEvent{
				Kind:      ev.Kind,
				ActorID:   actor.ID,
				ActorName: actor.Name,
				Text:      ev.Text,
				Count:     ev.Count,
				X:         ev.X,
				Y:         ev.Y,
			}
			rm.mu.Lock()
			rm.appendEventLocked(netEv)
			rm.mu.Unlock()
			st.mu.Lock()
			st.applyRemoteEventLocked(s, netEv, time.Now())
			st.mu.Unlock()
			return nil
		},
	}, false)
	if hubRoom != nil {
		hubRoom.SetCustomAddr(addr)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/pond/info", func(w http.ResponseWriter, r *http.Request) {
		s.handleKoiPondInfoHTTP(w, r, st)
	})
	mux.HandleFunc("/pond/sync", func(w http.ResponseWriter, r *http.Request) {
		s.handleKoiPondSyncHTTP(w, r, st)
	})
	mux.HandleFunc("/pond/leave", func(w http.ResponseWriter, r *http.Request) {
		s.handleKoiPondLeaveHTTP(w, r, st)
	})
	mux.HandleFunc("/pond/ws", func(w http.ResponseWriter, req *http.Request) {
		if hubRoom == nil {
			http.Error(w, "ws pond closed", http.StatusServiceUnavailable)
			return
		}
		hubRoom.ServeWS(w, req, "player")
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 4 * time.Second}
	stopCh := make(chan struct{})

	rm.mu.Lock()
	rm.mode = "host"
	rm.roomName = roomName
	rm.hostAddr = addr
	rm.hostName = selfName
	rm.lastErr = ""
	rm.httpLn = ln
	rm.httpSrv = srv
	rm.hostStopCh = stopCh
	rm.hubRoom = hubRoom
	rm.hostInterp = hostInterp
	rm.hostMembers = map[string]*koiHostFishRec{}
	rm.mu.Unlock()

	st.mu.Lock()
	st.netSampleFn = func(now time.Time) ([]koiFishWire, string) {
		sampled := hostInterp.Sample(now)
		out := make([]koiFishWire, 0, len(sampled))
		for _, es := range sampled {
			out = append(out, koiEntityToWire(es))
		}
		return out, selfID
	}
	st.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	// Capture A2A node synchronously before spawning periodic announce goroutine.
	announceNode := s.A2ANode()
	go func(node *a2a.Node) {
		s.koiPondAnnounceHostToLAN(node, roomName, selfID, selfName, addr)
		tk := time.NewTicker(12 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				s.koiPondAnnounceHostToLAN(node, roomName, selfID, selfName, addr)
			}
		}
	}(announceNode)

	s.koiPondInvalidate()
	return addr, nil
}

func (s *Shell) koiPondAnnounceHostToLAN(node *a2a.Node, roomName, hostID, hostName, addr string) {
	if hub := s.LANHub(); hub != nil {
		hub.BroadcastRoomAnnounce(lanhub.RoomSummary{
			RoomID:    "pond-" + hostID,
			ModuleID:  koiPondModuleID,
			Kind:      "game",
			Name:      roomName,
			HostID:    hostID,
			HostName:  hostName,
			HostAddr:  addr,
			WSURL:     "ws://" + addr + "/pond/ws",
			TickHz:    30,
			PeerCount: 1,
		})
	}
	if node == nil {
		return
	}
	peers := node.Peers()
	if len(peers) == 0 {
		return
	}
	payload, _ := json.Marshal(koiRoomInfo{
		RoomName:  roomName,
		HostID:    hostID,
		HostName:  hostName,
		HostAddr:  addr,
		FishCount: 1,
	})
	for _, p := range peers {
		if p.Addr == "" {
			continue
		}
		go func(peerAddr string) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _, _ = node.Send(ctx, peerAddr, "金鱼池塘开房通知", string(payload), "pond_host_announce", "koi-pond", "")
		}(p.Addr)
	}
}

// koiPondJoinHost joins a colleague's LAN Koi Pond room at `addr`.
func (s *Shell) koiPondJoinHost(addr string) (koiRoomInfo, error) {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimSuffix(addr, "/")
	if addr == "" {
		return koiRoomInfo{}, fmt.Errorf("请输入鱼塘房主地址（例如 192.168.1.20:19827）")
	}
	if !strings.Contains(addr, ":") {
		addr = fmt.Sprintf("%s:%d", addr, koiPondDefaultPort)
	}

	st := s.koiPond()
	ctx, cancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/pond/info", nil)
	if err != nil {
		return koiRoomInfo{}, err
	}
	resp, err := st.room.httpClient.Do(req)
	if err != nil {
		return koiRoomInfo{}, fmt.Errorf("无法连接鱼塘房间 %s：%w", addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return koiRoomInfo{}, fmt.Errorf("鱼塘房主返回异常状态 %d", resp.StatusCode)
	}
	var info koiRoomInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return koiRoomInfo{}, fmt.Errorf("解析鱼塘房间信息失败：%w", err)
	}

	s.koiPondLeaveRoom()
	selfID, selfName := st.cachedSelfIdentity(s)

	stopCh := make(chan struct{})
	rm := st.room
	rm.mu.Lock()
	rm.mode = "client"
	rm.roomName = info.RoomName
	rm.hostAddr = addr
	rm.hostName = info.HostName
	rm.lastErr = ""
	rm.clientStopCh = stopCh
	rm.lastEventSeq = 0
	rm.outboxEvents = nil
	rm.mu.Unlock()

	// Seed initial fish & history immediately, then upgrade to 30Hz TCP_NODELAY WebSocket!
	s.koiPondClientSyncOnce(st, addr)

	var wsClient *lanhub.RoomClient
	wsClient, _ = lanhub.DialRoomClient(lanhub.RoomClientConfig{
		WSURL:  "ws://" + addr + "/pond/ws",
		PeerID: selfID,
		Name:   selfName,
		Kind:   "human",
		TickCfg: lanhub.InterpolatorConfig{
			TickHz:        30.0,
			MinInterpMs:   55.0,
			MaxInterpMs:   130.0,
			MaxExtrapMs:   120.0,
			SnapThreshold: 0.65,
			StaleTTL:      koiPondPeerStaleTTL,
		},
		OnStatus: func(connected bool, errText string) {
			rm.mu.Lock()
			if connected {
				rm.lastErr = ""
			} else if errText != "" {
				rm.lastErr = errText
			}
			rm.mu.Unlock()
		},
		OnWorld: func(world map[string]any) {
			rName, _ := world["room_name"].(string)
			hName, _ := world["host_name"].(string)
			rm.mu.Lock()
			rm.lastErr = ""
			if rName != "" {
				rm.roomName = rName
			}
			if hName != "" {
				rm.hostName = hName
			}
			rm.mu.Unlock()

			now := time.Now()
			var sampled []lanhub.EntityState
			if wsClient != nil {
				sampled = wsClient.Interpolator().Sample(now)
			}
			wires := make([]koiFishWire, 0, len(sampled))
			for _, es := range sampled {
				wires = append(wires, koiEntityToWire(es))
			}
			st.mu.Lock()
			st.applyHermiteRemoteFishLocked(wires, selfID, now, 0)
			st.mu.Unlock()
		},
		OnEvent: func(ev lanhub.RoomEvent) {
			now := time.Now()
			st.mu.Lock()
			st.applyRemoteEventLocked(s, koiNetEvent{
				Seq:       ev.Seq,
				Kind:      ev.Kind,
				ActorID:   ev.ActorID,
				ActorName: ev.ActorName,
				Text:      ev.Text,
				Count:     ev.Count,
				X:         ev.X,
				Y:         ev.Y,
			}, now)
			st.mu.Unlock()
		},
	})

	rm.mu.Lock()
	rm.wsClient = wsClient
	rm.mu.Unlock()

	st.mu.Lock()
	if wsClient != nil {
		rc := wsClient
		st.netSampleFn = func(now time.Time) ([]koiFishWire, string) {
			sampled := rc.Interpolator().Sample(now)
			out := make([]koiFishWire, 0, len(sampled))
			for _, es := range sampled {
				out = append(out, koiEntityToWire(es))
			}
			return out, selfID
		}
	}
	st.mu.Unlock()

	go func(rc *lanhub.RoomClient) {
		if rc != nil && rc.Connected() {
			rc.SendEntity(koiWireToEntity(s.buildSelfFishWire(st)))
		}
		tk := time.NewTicker(33 * time.Millisecond)
		defer tk.Stop()
		fallbackTick := 0
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				if rc != nil && rc.Connected() {
					rc.SendEntity(koiWireToEntity(s.buildSelfFishWire(st)))
				} else {
					fallbackTick++
					if fallbackTick%6 == 1 {
						s.koiPondClientSyncOnce(st, addr)
					}
				}
			}
		}
	}(wsClient)

	s.koiPondInvalidate()
	return info, nil
}

// koiPondLeaveRoom stops hosting or leaves a remote LAN Pond room cleanly.
func (s *Shell) koiPondLeaveRoom() {
	koiPondMu.Lock()
	st, ok := koiPondMap[s]
	koiPondMu.Unlock()
	if !ok || st == nil || st.room == nil {
		return
	}
	rm := st.room
	rm.mu.Lock()
	prevMode := rm.mode
	prevAddr := rm.hostAddr
	srv := rm.httpSrv
	ln := rm.httpLn
	hStop := rm.hostStopCh
	cStop := rm.clientStopCh
	hubRm := rm.hubRoom
	wsCli := rm.wsClient
	rm.mode = "solo"
	rm.roomName = ""
	rm.hostAddr = ""
	rm.hostName = ""
	rm.lastErr = ""
	rm.httpSrv = nil
	rm.httpLn = nil
	rm.hostStopCh = nil
	rm.clientStopCh = nil
	rm.hubRoom = nil
	rm.hostInterp = nil
	rm.wsClient = nil
	rm.hostMembers = map[string]*koiHostFishRec{}
	rm.outboxEvents = nil
	rm.mu.Unlock()

	if hStop != nil {
		close(hStop)
	}
	if cStop != nil {
		close(cStop)
	}
	if wsCli != nil {
		_ = wsCli.Close()
	}
	if hubRm != nil {
		hubRm.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = srv.Shutdown(ctx)
		cancel()
	} else if ln != nil {
		_ = ln.Close()
	}
	if prevMode == "client" && prevAddr != "" {
		selfID, _ := st.cachedSelfIdentity(s)
		go func(target, id string) {
			body, _ := json.Marshal(map[string]string{"id": id})
			ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+target+"/pond/leave", bytes.NewReader(body))
			if err == nil {
				req.Header.Set("Content-Type", "application/json")
				if resp, err := rm.httpClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
		}(prevAddr, selfID)
	}

	// Remove remote room fish cleanly, keeping only your own koi.
	st.mu.Lock()
	st.netSampleFn = nil
	kept := st.fish[:0]
	for _, f := range st.fish {
		if f.IsSelf {
			kept = append(kept, f)
		}
	}
	st.fish = kept
	st.mu.Unlock()
	s.koiPondInvalidate()
}

// koiPondScanRooms discovers open LAN Koi Pond hosts via A2A peers on port 19827.
func (s *Shell) koiPondScanRooms() {
	st := s.koiPond()
	st.mu.Lock()
	if st.scanningLAN {
		st.mu.Unlock()
		return
	}
	st.scanningLAN = true
	st.lastLANScan = time.Now()
	st.mu.Unlock()
	s.koiPondInvalidate()

	node := s.A2ANode()
	hub := s.LANHub()
	go func(n *a2a.Node) {
		defer func() {
			st.mu.Lock()
			st.scanningLAN = false
			st.mu.Unlock()
			s.koiPondInvalidate()
		}()
		if hub != nil {
			uCtx, uCancel := context.WithTimeout(context.Background(), 380*time.Millisecond)
			sums := hub.DiscoverLANRooms(uCtx, koiPondModuleID)
			uCancel()
			for _, sum := range sums {
				if sum.HostAddr == "" {
					continue
				}
				st.room.mu.Lock()
				if st.room.hostAddr != sum.HostAddr {
					st.room.discovered[sum.HostAddr] = koiDiscoveredRoom{
						RoomName:  sum.Name,
						HostName:  sum.HostName,
						Addr:      sum.HostAddr,
						FishCount: max(1, sum.PeerCount),
						LastSeen:  time.Now(),
					}
				}
				st.room.mu.Unlock()
			}
		}
		if n == nil {
			return
		}
		dCtx, dCancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
		n.Discover(dCtx, 0)
		dCancel()
		for _, p := range n.Peers() {
			host, _, err := net.SplitHostPort(p.Addr)
			if err != nil || host == "" {
				continue
			}
			probeAddr := fmt.Sprintf("%s:%d", host, koiPondDefaultPort)
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+probeAddr+"/pond/info", nil)
			if err == nil {
				if resp, err := st.room.httpClient.Do(req); err == nil {
					if resp.StatusCode == http.StatusOK {
						var info koiRoomInfo
						if json.NewDecoder(resp.Body).Decode(&info) == nil && info.HostAddr != "" {
							st.room.mu.Lock()
							if st.room.hostAddr != info.HostAddr {
								st.room.discovered[info.HostAddr] = koiDiscoveredRoom{
									RoomName:  info.RoomName,
									HostName:  info.HostName,
									Addr:      info.HostAddr,
									FishCount: max(1, info.FishCount),
									LastSeen:  time.Now(),
								}
							}
							st.room.mu.Unlock()
						}
					}
					_ = resp.Body.Close()
				}
			}
			cancel()
		}
	}(node)
}

func (s *Shell) handleKoiPondHostAnnounce(msg a2a.Message) {
	var info koiRoomInfo
	if err := json.Unmarshal([]byte(msg.Body), &info); err != nil || info.HostAddr == "" {
		return
	}
	koiPondMu.Lock()
	st, ok := koiPondMap[s]
	koiPondMu.Unlock()
	if !ok || st == nil || st.room == nil {
		return
	}
	st.room.mu.Lock()
	if st.room.hostAddr != info.HostAddr {
		st.room.discovered[info.HostAddr] = koiDiscoveredRoom{
			RoomName:  info.RoomName,
			HostName:  info.HostName,
			Addr:      info.HostAddr,
			FishCount: max(1, info.FishCount),
			LastSeen:  time.Now(),
		}
	}
	st.room.mu.Unlock()
	s.koiPondInvalidate()
}

// ==================== HOST HTTP HANDLERS ====================

func (s *Shell) buildSelfFishWire(st *koiPondState) koiFishWire {
	selfID, selfName := st.cachedSelfIdentity(s)
	now := time.Now()
	st.mu.Lock()
	var w koiFishWire
	w.ID = selfID
	w.Name = selfName
	w.Mood = st.myMood
	w.ColorIdx = 0
	for _, f := range st.fish {
		if f.IsSelf {
			w.X = f.X
			w.Y = f.Y
			spd := f.Speed
			if spd <= 0 {
				spd = 0.070
			}
			w.VX = float32(math.Cos(float64(f.Angle))) * spd
			w.VY = float32(math.Sin(float64(f.Angle))) * spd
			w.Angle = f.Angle
			w.ColorIdx = f.ColorIdx
			if f.BubbleText != "" && now.Before(f.BubbleUntil) {
				w.Bubble = f.BubbleText
			}
			break
		}
	}
	st.mu.Unlock()

	st.room.mu.Lock()
	w.BubbleSeq = st.room.myBubbleSeq
	st.room.mu.Unlock()
	return w
}

func (s *Shell) handleKoiPondInfoHTTP(w http.ResponseWriter, r *http.Request, st *koiPondState) {
	selfID, selfName := st.cachedSelfIdentity(s)
	rm := st.room
	rm.mu.Lock()
	rm.pruneStaleLocked(time.Now())
	info := koiRoomInfo{
		RoomName:  rm.roomName,
		HostID:    selfID,
		HostName:  selfName,
		HostAddr:  rm.hostAddr,
		FishCount: 1 + len(rm.hostMembers),
	}
	rm.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

func (s *Shell) handleKoiPondSyncHTTP(w http.ResponseWriter, r *http.Request, st *koiPondState) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req koiSyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Fish.ID) == "" {
		http.Error(w, "fish.id required", http.StatusBadRequest)
		return
	}

	now := time.Now()
	hostWire := s.buildSelfFishWire(st)

	rm := st.room
	rm.mu.Lock()
	rm.pruneStaleLocked(now)
	rm.hostMembers[req.Fish.ID] = &koiHostFishRec{
		wire:     req.Fish,
		lastSeen: now,
	}

	var hostLocalEvents []koiNetEvent
	for _, ev := range req.Events {
		ev.ActorID = req.Fish.ID
		if ev.ActorName == "" {
			ev.ActorName = req.Fish.Name
		}
		rm.appendEventLocked(ev)
		hostLocalEvents = append(hostLocalEvents, ev)
	}

	fishList := make([]koiFishWire, 0, 1+len(rm.hostMembers))
	fishList = append(fishList, hostWire)
	remoteForHost := make([]koiFishWire, 0, len(rm.hostMembers))
	for _, rec := range rm.hostMembers {
		fishList = append(fishList, rec.wire)
		remoteForHost = append(remoteForHost, rec.wire)
	}
	sort.Slice(fishList, func(i, j int) bool { return fishList[i].ID < fishList[j].ID })

	newEvents := make([]koiNetEvent, 0)
	for _, ev := range rm.eventLog {
		if ev.Seq > req.LastEventSeq && ev.ActorID != req.Fish.ID {
			newEvents = append(newEvents, ev)
		}
	}
	roomName, hostName, latestSeq := rm.roomName, rm.hostName, rm.eventSeq
	rm.mu.Unlock()

	// Sync remote members & events into Host's live pond state!
	st.mu.Lock()
	st.applyRemoteFishLocked(remoteForHost, hostWire.ID, now)
	for _, ev := range hostLocalEvents {
		st.applyRemoteEventLocked(s, ev, now)
	}
	histSnap := append([]PondBubbleLogEntry(nil), st.history...)
	st.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(koiSyncResponse{
		RoomName:  roomName,
		HostName:  hostName,
		Fish:      fishList,
		History:   histSnap,
		Events:    newEvents,
		LatestSeq: latestSeq,
	})
}

func (s *Shell) handleKoiPondLeaveHTTP(w http.ResponseWriter, r *http.Request, st *koiPondState) {
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	if body.ID != "" {
		rm := st.room
		rm.mu.Lock()
		delete(rm.hostMembers, body.ID)
		rem := make([]koiFishWire, 0, len(rm.hostMembers))
		for _, rec := range rm.hostMembers {
			rem = append(rem, rec.wire)
		}
		rm.mu.Unlock()

		selfID, _ := st.cachedSelfIdentity(s)
		st.mu.Lock()
		st.applyRemoteFishLocked(rem, selfID, time.Now())
		st.mu.Unlock()
	}
	w.WriteHeader(http.StatusOK)
}

// ==================== CLIENT SYNC LOOP ====================

func (s *Shell) koiPondClientSyncOnce(st *koiPondState, addr string) {
	selfWire := s.buildSelfFishWire(st)
	rm := st.room
	rm.mu.Lock()
	if rm.mode != "client" || rm.hostAddr != addr {
		rm.mu.Unlock()
		return
	}
	outbox := append([]koiNetEvent(nil), rm.outboxEvents...)
	rm.outboxEvents = nil
	lastSeq := rm.lastEventSeq
	rm.mu.Unlock()

	reqBody, _ := json.Marshal(koiSyncRequest{
		Fish:         selfWire,
		LastEventSeq: lastSeq,
		Events:       outbox,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/pond/sync", bytes.NewReader(reqBody))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := rm.httpClient.Do(req)
	if err != nil {
		rm.mu.Lock()
		rm.lastErr = "鱼塘重连中…"
		rm.mu.Unlock()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var sr koiSyncResponse
	if err := json.NewDecoder(resp.Body).Decode(&sr); err != nil {
		return
	}

	rm.mu.Lock()
	rm.lastErr = ""
	rm.roomName = sr.RoomName
	rm.hostName = sr.HostName
	if sr.LatestSeq > rm.lastEventSeq {
		rm.lastEventSeq = sr.LatestSeq
	}
	rm.mu.Unlock()

	now := time.Now()
	st.mu.Lock()
	st.applyRemoteFishLocked(sr.Fish, selfWire.ID, now)
	for _, ev := range sr.Events {
		st.applyRemoteEventLocked(s, ev, now)
	}
	if len(sr.History) > 0 {
		st.history = sr.History
	}
	st.mu.Unlock()
}

func (rm *koiLANRoom) pruneStaleLocked(now time.Time) {
	for id, rec := range rm.hostMembers {
		if now.Sub(rec.lastSeen) > koiPondPeerStaleTTL {
			delete(rm.hostMembers, id)
		}
	}
}

func (rm *koiLANRoom) appendEventLocked(ev koiNetEvent) {
	rm.eventSeq++
	ev.Seq = rm.eventSeq
	rm.eventLog = append(rm.eventLog, ev)
	if len(rm.eventLog) > koiPondMaxNetEvents {
		rm.eventLog = rm.eventLog[len(rm.eventLog)-koiPondMaxNetEvents:]
	}
}

func (st *koiPondState) emitRoomEvent(s *Shell, ev koiNetEvent) int {
	rm := st.room
	if rm == nil {
		return 0
	}
	selfID, selfName := st.cachedSelfIdentity(s)
	ev.ActorID = selfID
	ev.ActorName = selfName

	rm.mu.Lock()
	mode := rm.mode
	hubRm := rm.hubRoom
	wsCli := rm.wsClient
	var peerCnt int
	switch mode {
	case "host":
		rm.appendEventLocked(ev)
		peerCnt = len(rm.hostMembers)
		if hubRm != nil && len(hubRm.Peers()) > peerCnt {
			peerCnt = len(hubRm.Peers())
		}
	case "client":
		if wsCli == nil || !wsCli.Connected() {
			rm.outboxEvents = append(rm.outboxEvents, ev)
		}
		peerCnt = 1
	}
	rm.mu.Unlock()

	if mode == "host" && hubRm != nil {
		hubRm.EmitRoomEvent(lanhub.Participant{ID: selfID, Name: selfName}, lanhub.RoomEvent{
			Kind: ev.Kind, ActorID: selfID, ActorName: selfName, Text: ev.Text, Count: ev.Count, X: ev.X, Y: ev.Y,
		})
	} else if mode == "client" && wsCli != nil && wsCli.Connected() {
		wsCli.SendEvent(lanhub.RoomEvent{
			Kind: ev.Kind, ActorID: selfID, ActorName: selfName, Text: ev.Text, Count: ev.Count, X: ev.X, Y: ev.Y,
		})
	}
	return peerCnt
}

func (st *koiPondState) applyHermiteRemoteFishLocked(wires []koiFishWire, selfID string, now time.Time, dt float32) {
	seen := make(map[string]bool, len(wires))
	for _, w := range wires {
		if w.ID == "" || w.ID == selfID {
			continue
		}
		seen[w.ID] = true
		var existing *pondFish
		for _, f := range st.fish {
			if !f.IsSelf && f.ID == w.ID {
				existing = f
				break
			}
		}
		if existing == nil {
			existing = &pondFish{
				ID:        w.ID,
				Name:      w.Name,
				Mood:      w.Mood,
				ColorIdx:  fishColorForID(w.ID),
				Scale:     1.12 + st.nextFloat()*0.18,
				X:         clampF32(w.X, 0.08, 0.92),
				Y:         clampF32(w.Y, 0.10, 0.90),
				Angle:     w.Angle,
				Speed:     0.068,
				TailPhase: st.nextFloat() * 6.28,
				LastSeen:  now,
			}
			st.fish = append(st.fish, existing)
		}
		existing.Name = w.Name
		if w.Mood != "" {
			existing.Mood = w.Mood
		}
		existing.X = clampF32(w.X, 0.05, 0.95)
		existing.Y = clampF32(w.Y, 0.07, 0.93)
		existing.TargetX = existing.X
		existing.TargetY = existing.Y
		existing.Angle = w.Angle
		existing.HasRemoteTarget = true
		existing.HermiteControlled = true
		existing.LastSeen = now
		if dt > 0 {
			spd := float32(math.Hypot(float64(w.VX), float64(w.VY)))
			existing.TailPhase += dt * (5.2 + spd*32.0)
		}
		if w.Bubble != "" && w.BubbleSeq != existing.LastBubbleSeq {
			existing.LastBubbleSeq = w.BubbleSeq
			existing.BubbleText = w.Bubble
			existing.BubbleStarted = now
			existing.BubbleUntil = now.Add(koiPondBubbleTTL)
			st.spawnBubblesForFishLocked(existing, 6, now)
		}
	}
	kept := st.fish[:0]
	for _, f := range st.fish {
		if f.IsSelf || seen[f.ID] {
			kept = append(kept, f)
		}
	}
	st.fish = kept
}

func (st *koiPondState) applyRemoteFishLocked(wires []koiFishWire, selfID string, now time.Time) {
	seen := make(map[string]bool, len(wires))
	for _, w := range wires {
		if w.ID == "" || w.ID == selfID {
			continue
		}
		seen[w.ID] = true
		var existing *pondFish
		for _, f := range st.fish {
			if !f.IsSelf && f.ID == w.ID {
				existing = f
				break
			}
		}
		if existing == nil {
			existing = &pondFish{
				ID:        w.ID,
				Name:      w.Name,
				Mood:      w.Mood,
				ColorIdx:  fishColorForID(w.ID),
				Scale:     1.12 + st.nextFloat()*0.18,
				X:         clampF32(w.X, 0.12, 0.88),
				Y:         clampF32(w.Y, 0.14, 0.86),
				Angle:     w.Angle,
				Speed:     0.068,
				TailPhase: st.nextFloat() * 6.28,
				LastSeen:  now,
			}
			if existing.X == 0 && existing.Y == 0 {
				existing.X = 0.25 + st.nextFloat()*0.50
				existing.Y = 0.25 + st.nextFloat()*0.50
			}
			st.fish = append(st.fish, existing)
		}
		existing.Name = w.Name
		if w.Mood != "" {
			existing.Mood = w.Mood
		}
		existing.TargetX = clampF32(w.X, 0.08, 0.92)
		existing.TargetY = clampF32(w.Y, 0.10, 0.90)
		existing.HasRemoteTarget = w.X > 0 || w.Y > 0
		existing.LastSeen = now
		if w.Bubble != "" && w.BubbleSeq != existing.LastBubbleSeq {
			existing.LastBubbleSeq = w.BubbleSeq
			existing.BubbleText = w.Bubble
			existing.BubbleStarted = now
			existing.BubbleUntil = now.Add(koiPondBubbleTTL)
			st.spawnBubblesForFishLocked(existing, 6, now)
		}
	}
	kept := st.fish[:0]
	for _, f := range st.fish {
		if f.IsSelf || seen[f.ID] {
			kept = append(kept, f)
		}
	}
	st.fish = kept
}

func (st *koiPondState) applyRemoteEventLocked(s *Shell, ev koiNetEvent, now time.Time) {
	switch ev.Kind {
	case "feed":
		cnt := ev.Count
		if cnt <= 0 || cnt > 10 {
			cnt = 4
		}
		for i := 0; i < cnt; i++ {
			px := 0.22 + st.nextFloat()*0.56
			py := 0.24 + st.nextFloat()*0.52
			st.pellets = append(st.pellets, pondPellet{X: px, Y: py, Born: now})
			st.ripples = append(st.ripples, pondRipple{
				X: px, Y: py, Born: now.Add(time.Duration(i*70) * time.Millisecond),
				MaxR: 28, Life: 1100 * time.Millisecond,
			})
		}
	case "bubble":
		txt := strings.TrimSpace(ev.Text)
		if txt == "" {
			return
		}
		for _, f := range st.fish {
			if !f.IsSelf && f.ID == ev.ActorID {
				f.BubbleText = txt
				f.BubbleStarted = now
				f.BubbleUntil = now.Add(koiPondBubbleTTL)
				st.spawnBubblesForFishLocked(f, 6, now)
				break
			}
		}
		st.history = append(st.history, PondBubbleLogEntry{
			ID:        fmt.Sprintf("krm-%d-%d", ev.Seq, now.UnixNano()),
			FromID:    ev.ActorID,
			FromName:  ev.ActorName,
			Text:      txt,
			Source:    "lan",
			Timestamp: now.Format("15:04:05"),
		})
		if len(st.history) > koiPondMaxHistory {
			st.history = st.history[len(st.history)-koiPondMaxHistory:]
		}
		st.persistLocked(s)
	}
}
