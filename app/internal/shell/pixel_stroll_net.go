package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"agentlite/internal/a2a"
)

// ==================== PIXEL STROLL LAN MULTIPLAYER (HOST / JOIN) ====================
//
// Zero-token, ultra-lightweight LAN multiplayer room for Pixel Stroll (微风小镇):
//   - Host mode: spins up a dedicated LAN HTTP room server (default :19826,
//     ephemeral fallback :0) maintaining authoritative town state:
//       * Live player positions, outfits, status tags, fishing state & bubbles
//       * Shared Pelican Town Bulletin Board sticky notes
//       * Shared Pelican River Drift Bottles (throw & fish up colleagues' notes!)
//       * Synced micro-interaction events (water ripples, sakura petal bursts)
//     And broadcasts a lightweight `stroll_host_announce` A2A ping to LAN peers
//     (zero formal Inbox clutter, zero LLM tokens).
//   - Client mode: polls `POST /stroll/sync` at ~6.6 Hz (150ms), smoothly
//     interpolated on the client at 30fps; stops cleanly on Leave() with zero
//     background goroutines when in solo mode.

const (
	psDefaultRoomPort = 19826
	psMaxBoardNotes   = 24
	psMaxDriftBottles = 24
	psMaxNetEvents    = 36
	psPeerStaleTTL    = 12 * time.Second
)

type psTownNote struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	Likes     int    `json:"likes"`
	CreatedAt string `json:"created_at"`
}

type psDriftBottle struct {
	ID        string `json:"id"`
	Author    string `json:"author"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at"`
}

type psNetEvent struct {
	Scene     string  `json:"scene,omitempty"`
	Seq       int64   `json:"seq"`
	Kind      string  `json:"kind"` // "ripple" | "wave" | "note_add" | "note_like" | "bottle_toss" | "bottle_fish"
	ActorID   string  `json:"actor_id"`
	ActorName string  `json:"actor_name"`
	X         float32 `json:"x"`
	Y         float32 `json:"y"`
	Text      string  `json:"text,omitempty"`
	TargetID  string  `json:"target_id,omitempty"`
}

type psPlayerWire struct {
	Scene     string  `json:"scene,omitempty"`
	Effect    string  `json:"effect,omitempty"`
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Outfit    int     `json:"outfit"`
	Status    string  `json:"status"`
	X         float32 `json:"x"`
	Y         float32 `json:"y"`
	Facing    float32 `json:"facing"`
	Moving    bool    `json:"moving"`
	Fishing   bool    `json:"fishing"`
	Bubble    string  `json:"bubble,omitempty"`
	BubbleSeq int64   `json:"bubble_seq,omitempty"`
}

type psRoomInfo struct {
	RoomName    string `json:"room_name"`
	HostID      string `json:"host_id"`
	HostName    string `json:"host_name"`
	HostAddr    string `json:"host_addr"`
	PlayerCount int    `json:"player_count"`
	TimeMode    string `json:"time_mode"`
	WindMode    string `json:"wind_mode"`
}

type psDiscoveredHost struct {
	RoomName    string
	HostName    string
	Addr        string
	PlayerCount int
	LastSeen    time.Time
}

type psSyncRequest struct {
	Player       psPlayerWire `json:"player"`
	LastEventSeq int64        `json:"last_event_seq"`
	Events       []psNetEvent `json:"events,omitempty"`
}

type psSyncResponse struct {
	RoomName      string         `json:"room_name"`
	HostName      string         `json:"host_name"`
	DayPhase      float32        `json:"day_phase"`
	WeatherMode   string         `json:"weather_mode"`
	WeatherTimer  float32        `json:"weather_timer"`
	RainIntensity float32        `json:"rain_intensity"`
	Players       []psPlayerWire `json:"players"`
	BottleCount   int            `json:"bottle_count"`
	FishedBottle  *psDriftBottle `json:"fished_bottle,omitempty"`
	Events        []psNetEvent   `json:"events,omitempty"`
	LatestSeq     int64          `json:"latest_seq"`
}

type psRemotePlayer struct {
	Effect    string
	ID        string
	Name      string
	Outfit    int
	Status    string
	X, Y      float32 // smoothly interpolated display coordinates
	TargetX   float32
	TargetY   float32
	Facing    float32
	Moving    bool
	Fishing   bool
	WalkBob   float32
	Bubble    string
	BubbleSeq int64
	BubbleTTL float32
	LastSeen  time.Time
}

type psLANRoom struct {
	mu          sync.Mutex
	mode        string // "solo" | "host" | "client"
	roomName    string
	hostAddr    string // local listen addr when hosting, or target host addr when client
	hostName    string
	lastErr     string
	myStatus    string
	myBubbleSeq int64

	// Host HTTP server
	httpLn     net.Listener
	httpSrv    *http.Server
	hostStopCh chan struct{}

	// Client sync loop
	clientStopCh chan struct{}
	httpClient   *http.Client
	lastEventSeq int64
	outboxEvents []psNetEvent
	cachedSelfID string
	cachedName   string

	// Authoritative (when solo/host) or mirrored (when client) shared state
	hostPlayers map[string]*psHostPlayerRec
	notes       []psTownNote
	bottles     []psDriftBottle
	eventLog    []psNetEvent
	eventSeq    int64

	// Discovered LAN hosts from A2A announces / scans
	discovered map[string]psDiscoveredHost
}

type psHostPlayerRec struct {
	wire     psPlayerWire
	lastSeen time.Time
}

func newPSLANRoom() *psLANRoom {
	return &psLANRoom{
		mode:        "solo",
		myStatus:    "逛街溜达中",
		httpClient:  &http.Client{Timeout: 1800 * time.Millisecond},
		hostPlayers: map[string]*psHostPlayerRec{},
		discovered:  map[string]psDiscoveredHost{},
		notes: []psTownNote{
			{
				ID:        "note-pierre-1",
				Author:    "皮埃尔",
				Text:      "本周防风草与草莓种子上新！欢迎镇民在公告栏贴拼单与约饭纸条～",
				Likes:     3,
				CreatedAt: "09:00",
			},
			{
				ID:        "note-gus-2",
				Author:    "格斯",
				Text:      "星之果实餐吧傍晚 6 点亮灯，今天供应蜂蜜烤面包和热番茄汤！",
				Likes:     5,
				CreatedAt: "11:30",
			},
		},
		bottles: []psDriftBottle{
			{ID: "btl-npc-1", Author: "威利", Text: "顺着鹈鹕河漂来的老渔夫祝语：慢下来吹吹风，好鱼总会咬钩。", CreatedAt: "清晨"},
			{ID: "btl-npc-2", Author: "阿比盖尔", Text: "我偷偷在桥下打了个水漂，居然弹了 6 下！你也能做到吗？", CreatedAt: "午后"},
			{ID: "btl-npc-3", Author: "艾芙琳", Text: "广场的樱花开得正好，今天记得给自己倒一杯热茶呀。", CreatedAt: "傍晚"},
		},
	}
}

func (st *pixelStrollState) selfIdentity(s *Shell) (id, name string) {
	if st.room != nil {
		st.room.mu.Lock()
		cid, cname := st.room.cachedSelfID, st.room.cachedName
		st.room.mu.Unlock()
		if cid != "" && cname != "" {
			return cid, cname
		}
	}
	if s != nil && s.settings != nil {
		cfg := s.settings.get()
		if cfg.AgentID != "" {
			id = cfg.AgentID
		}
		if n := strings.TrimSpace(cfg.EffectiveAgentName()); n != "" {
			name = n
		}
	}
	if id == "" {
		id = fmt.Sprintf("stroll-%p", st)
	}
	if name == "" {
		name = "旅人"
	}
	if st.room != nil {
		st.room.mu.Lock()
		st.room.cachedSelfID = id
		st.room.cachedName = name
		st.room.mu.Unlock()
	}
	return id, name
}

// StartHost starts a local LAN town room server and announces it to LAN A2A peers.
func (s *Shell) pixelStrollStartHost(roomName string) (string, error) {
	st := s.pixelStroll()
	selfID, selfName := st.selfIdentity(s)
	roomName = strings.TrimSpace(roomName)
	if roomName == "" {
		roomName = selfName + "的鹈鹕镇"
	}

	// Cleanly leave any prior client/host session first
	s.pixelStrollLeaveRoom()

	ln, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", psDefaultRoomPort))
	if err != nil {
		ln, err = net.Listen("tcp", "0.0.0.0:0")
		if err != nil {
			return "", fmt.Errorf("listen town host: %w", err)
		}
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ip := psDetectLocalIPv4()
	addr := net.JoinHostPort(ip, fmt.Sprintf("%d", port))

	mux := http.NewServeMux()
	mux.HandleFunc("/stroll/info", func(w http.ResponseWriter, r *http.Request) {
		s.handlePixelStrollInfoHTTP(w, r, st)
	})
	mux.HandleFunc("/stroll/sync", func(w http.ResponseWriter, r *http.Request) {
		s.handlePixelStrollSyncHTTP(w, r, st)
	})
	mux.HandleFunc("/stroll/leave", func(w http.ResponseWriter, r *http.Request) {
		s.handlePixelStrollLeaveHTTP(w, r, st)
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 4 * time.Second}
	stopCh := make(chan struct{})

	r := st.room
	r.mu.Lock()
	r.mode = "host"
	r.roomName = roomName
	r.hostAddr = addr
	r.hostName = selfName
	r.lastErr = ""
	r.httpLn = ln
	r.httpSrv = srv
	r.hostStopCh = stopCh
	r.hostPlayers = map[string]*psHostPlayerRec{}
	r.mu.Unlock()

	st.mu.Lock()
	st.eng.playerBubble = "小镇主机已开启！欢迎同事加入～"
	st.eng.playerBubTTL = 3.6
	st.mu.Unlock()

	go func() {
		_ = srv.Serve(ln)
	}()

	// Capture A2A node synchronously before spawning announce goroutine (avoids lazy-init race with UI thread).
	announceNode := s.A2ANode()
	// Periodically announce our open town host to LAN A2A peers so colleagues see it with zero typing!
	go func(node *a2a.Node) {
		s.pixelStrollAnnounceHostToLAN(node, roomName, selfID, selfName, addr)
		tk := time.NewTicker(12 * time.Second)
		defer tk.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				s.pixelStrollAnnounceHostToLAN(node, roomName, selfID, selfName, addr)
			}
		}
	}(announceNode)

	s.pixelStrollInvalidate()
	return addr, nil
}

func (s *Shell) pixelStrollAnnounceHostToLAN(node *a2a.Node, roomName, hostID, hostName, addr string) {
	if node == nil {
		return
	}
	peers := node.Peers()
	if len(peers) == 0 {
		return
	}
	payload, _ := json.Marshal(psRoomInfo{
		RoomName: roomName,
		HostID:   hostID,
		HostName: hostName,
		HostAddr: addr,
	})
	for _, p := range peers {
		if p.Addr == "" {
			continue
		}
		go func(peerAddr string) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_, _, _ = node.Send(ctx, peerAddr, "微风小镇开房通知", string(payload), "stroll_host_announce", "pixel-stroll", "")
		}(p.Addr)
	}
}

// JoinHost connects to a colleague's LAN Pixel Stroll host at `addr` (e.g. "192.168.1.12:19826").
func (s *Shell) pixelStrollJoinHost(addr string) (psRoomInfo, error) {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "http://")
	addr = strings.TrimPrefix(addr, "https://")
	addr = strings.TrimSuffix(addr, "/")
	if addr == "" {
		return psRoomInfo{}, fmt.Errorf("请输入房主局域网地址（例如 192.168.1.20:19826）")
	}
	if !strings.Contains(addr, ":") {
		addr = fmt.Sprintf("%s:%d", addr, psDefaultRoomPort)
	}

	st := s.pixelStroll()
	// Probe /stroll/info first to validate host reachability cleanly.
	ctx, cancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/stroll/info", nil)
	if err != nil {
		return psRoomInfo{}, err
	}
	resp, err := st.room.httpClient.Do(req)
	if err != nil {
		return psRoomInfo{}, fmt.Errorf("无法连接小镇主机 %s：%w", addr, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return psRoomInfo{}, fmt.Errorf("主机返回异常状态 %d", resp.StatusCode)
	}
	var info psRoomInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return psRoomInfo{}, fmt.Errorf("解析主机信息失败：%w", err)
	}

	s.pixelStrollLeaveRoom()

	// Cache identity on caller goroutine before launching background sync loop.
	_, _ = st.selfIdentity(s)

	stopCh := make(chan struct{})
	r := st.room
	r.mu.Lock()
	r.mode = "client"
	r.roomName = info.RoomName
	r.hostAddr = addr
	r.hostName = info.HostName
	r.lastErr = ""
	r.clientStopCh = stopCh
	r.lastEventSeq = 0
	r.outboxEvents = nil
	r.mu.Unlock()

	st.mu.Lock()
	st.eng.playerBubble = "空降「" + info.RoomName + "」啦！"
	st.eng.playerBubTTL = 3.4
	st.mu.Unlock()

	// Run one immediate sync so remote players & notes appear right away, then 150ms ticker.
	go func() {
		s.pixelStrollClientSyncOnce(st, addr)
		tk := time.NewTicker(150 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-stopCh:
				return
			case <-tk.C:
				s.pixelStrollClientSyncOnce(st, addr)
			}
		}
	}()

	s.pixelStrollInvalidate()
	return info, nil
}

// LeaveRoom stops hosting or disconnects cleanly from a remote host, returning to solo mode.
func (s *Shell) pixelStrollLeaveRoom() {
	pixelStrollMu.Lock()
	st, ok := pixelStrollMap[s]
	pixelStrollMu.Unlock()
	if !ok || st == nil || st.room == nil {
		return
	}
	r := st.room
	r.mu.Lock()
	prevMode := r.mode
	prevAddr := r.hostAddr
	srv := r.httpSrv
	ln := r.httpLn
	hStop := r.hostStopCh
	cStop := r.clientStopCh
	r.mode = "solo"
	r.roomName = ""
	r.hostAddr = ""
	r.hostName = ""
	r.lastErr = ""
	r.httpSrv = nil
	r.httpLn = nil
	r.hostStopCh = nil
	r.clientStopCh = nil
	r.hostPlayers = map[string]*psHostPlayerRec{}
	r.outboxEvents = nil
	r.mu.Unlock()

	if hStop != nil {
		close(hStop)
	}
	if cStop != nil {
		close(cStop)
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_ = srv.Shutdown(ctx)
		cancel()
	} else if ln != nil {
		_ = ln.Close()
	}
	if prevMode == "client" && prevAddr != "" {
		selfID, _ := st.selfIdentity(s)
		go func(target, id string) {
			body, _ := json.Marshal(map[string]string{"id": id})
			ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+target+"/stroll/leave", bytes.NewReader(body))
			if err == nil {
				req.Header.Set("Content-Type", "application/json")
				if resp, err := r.httpClient.Do(req); err == nil {
					_ = resp.Body.Close()
				}
			}
		}(prevAddr, selfID)
	}

	st.mu.Lock()
	if st.eng != nil {
		st.eng.remotePlayers = nil
	}
	st.mu.Unlock()
	s.pixelStrollInvalidate()
}

// ScanLANHosts discovers open Pixel Stroll hosts on the LAN by probing A2A peers.
func (s *Shell) pixelStrollScanLANHosts() {
	st := s.pixelStroll()
	node := s.A2ANode()
	if node == nil {
		return
	}
	go func() {
		dCtx, dCancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
		node.Discover(dCtx, 0)
		dCancel()
		peers := node.Peers()
		for _, p := range peers {
			host, _, err := net.SplitHostPort(p.Addr)
			if err != nil || host == "" {
				continue
			}
			probeAddr := fmt.Sprintf("%s:%d", host, psDefaultRoomPort)
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Millisecond)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+probeAddr+"/stroll/info", nil)
			if err == nil {
				if resp, err := st.room.httpClient.Do(req); err == nil {
					if resp.StatusCode == http.StatusOK {
						var info psRoomInfo
						if json.NewDecoder(resp.Body).Decode(&info) == nil && info.HostAddr != "" {
							st.room.mu.Lock()
							st.room.discovered[info.HostAddr] = psDiscoveredHost{
								RoomName:    info.RoomName,
								HostName:    info.HostName,
								Addr:        info.HostAddr,
								PlayerCount: info.PlayerCount,
								LastSeen:    time.Now(),
							}
							st.room.mu.Unlock()
						}
					}
					_ = resp.Body.Close()
				}
			}
			cancel()
		}
		s.pixelStrollInvalidate()
	}()
}

// handlePixelStrollLANMessage ingests lightweight A2A room announcements cleanly.
func (s *Shell) handlePixelStrollLANMessage(msg a2a.Message) {
	if msg.Kind != "stroll_host_announce" {
		return
	}
	var info psRoomInfo
	if err := json.Unmarshal([]byte(msg.Body), &info); err != nil || info.HostAddr == "" {
		return
	}
	// Do NOT force-initialize the 5.6MB engine just because someone else hosted a room!
	pixelStrollMu.Lock()
	st, ok := pixelStrollMap[s]
	pixelStrollMu.Unlock()
	if !ok || st == nil || st.room == nil {
		return
	}
	st.room.mu.Lock()
	if st.room.hostAddr != info.HostAddr {
		st.room.discovered[info.HostAddr] = psDiscoveredHost{
			RoomName:    info.RoomName,
			HostName:    info.HostName,
			Addr:        info.HostAddr,
			PlayerCount: max(1, info.PlayerCount),
			LastSeen:    time.Now(),
		}
	}
	st.room.mu.Unlock()
	s.pixelStrollInvalidate()
}

// pixelStrollOnA2AMessage triggers the A2A Courier Cat animation when a real A2A
// message arrives or is sent (strictly a no-op if Pixel Stroll isn't initialized!).
func (s *Shell) pixelStrollOnA2AMessage(peerName, subject string, incoming bool) {
	pixelStrollMu.Lock()
	st, ok := pixelStrollMap[s]
	pixelStrollMu.Unlock()
	if !ok || st == nil {
		return
	}
	st.mu.Lock()
	if st.eng != nil {
		st.eng.spawnA2ACourier(peerName, subject, incoming)
	}
	st.mu.Unlock()
}

// ==================== HOST HTTP HANDLERS ====================

func (s *Shell) buildSelfPlayerWire(st *pixelStrollState) psPlayerWire {
	selfID, selfName := st.selfIdentity(s)
	st.mu.Lock()
	e := st.eng
	moving := (e.playerVX*e.playerVX + e.playerVY*e.playerVY) > 4
	w := psPlayerWire{
		Scene:   e.scene,
		ID:      selfID,
		Name:    selfName,
		Outfit:  e.playerOutfit,
		X:       e.playerX,
		Y:       e.playerY,
		Facing:  e.playerFacing,
		Moving:  moving,
		Fishing: e.fishing.active,
	}
	w.Effect = e.activeEffect()
	if e.playerBubble != "" && e.playerBubTTL > 0 {
		w.Bubble = e.playerBubble
	}
	st.mu.Unlock()

	st.room.mu.Lock()
	w.Status = st.room.myStatus
	w.BubbleSeq = st.room.myBubbleSeq
	st.room.mu.Unlock()
	return w
}

func (s *Shell) handlePixelStrollInfoHTTP(w http.ResponseWriter, r *http.Request, st *pixelStrollState) {
	selfID, selfName := st.selfIdentity(s)
	st.mu.Lock()
	tMode, wMode := st.eng.timeMode, st.eng.weatherMode
	if wMode != "breeze" && wMode != "wind" {
		wMode = "gentle"
	}
	st.mu.Unlock()

	rm := st.room
	rm.mu.Lock()
	rm.pruneStaleHostPlayersLocked(time.Now())
	info := psRoomInfo{
		RoomName:    rm.roomName,
		HostID:      selfID,
		HostName:    selfName,
		HostAddr:    rm.hostAddr,
		PlayerCount: 1 + len(rm.hostPlayers),
		TimeMode:    tMode,
		WindMode:    wMode,
	}
	rm.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(info)
}

func (s *Shell) handlePixelStrollSyncHTTP(w http.ResponseWriter, r *http.Request, st *pixelStrollState) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req psSyncRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(req.Player.ID) == "" {
		http.Error(w, "player.id required", http.StatusBadRequest)
		return
	}

	now := time.Now()
	hostWire := s.buildSelfPlayerWire(st)
	st.mu.Lock()
	dayPhase, weatherMode := st.eng.dayPhase, st.eng.weatherMode
	weatherTimer, rainIntensity := st.eng.weatherTimer, st.eng.rainIntensity
	st.mu.Unlock()

	rm := st.room
	rm.mu.Lock()
	rm.pruneStaleHostPlayersLocked(now)
	rm.hostPlayers[req.Player.ID] = &psHostPlayerRec{
		wire:     req.Player,
		lastSeen: now,
	}

	var fished *psDriftBottle
	var hostLocalEvents []psNetEvent
	for _, ev := range req.Events {
		ev.ActorID = req.Player.ID
		ev.Scene = req.Player.Scene
		if ev.ActorName == "" {
			ev.ActorName = req.Player.Name
		}
		switch ev.Kind {
		case "note_add":
			if txt := strings.TrimSpace(ev.Text); txt != "" {
				rm.addNoteLocked(ev.ActorName, txt)
			}
		case "note_like":
			rm.likeNoteLocked(ev.TargetID)
		case "bottle_toss":
			if txt := strings.TrimSpace(ev.Text); txt != "" {
				rm.tossBottleLocked(ev.ActorName, txt)
			}
		case "bottle_fish":
			if b, ok := rm.popBottleLocked(); ok {
				fished = &b
			}
		case "ripple", "wave":
			rm.appendEventLocked(ev)
			hostLocalEvents = append(hostLocalEvents, ev)
		}
	}

	players := make([]psPlayerWire, 0, 1+len(rm.hostPlayers))
	players = append(players, hostWire)
	remoteWiresForHost := make([]psPlayerWire, 0, len(rm.hostPlayers))
	for _, rec := range rm.hostPlayers {
		players = append(players, rec.wire)
		remoteWiresForHost = append(remoteWiresForHost, rec.wire)
	}
	sort.Slice(players, func(i, j int) bool { return players[i].ID < players[j].ID })

	newEvents := make([]psNetEvent, 0)
	for _, ev := range rm.eventLog {
		if ev.Seq > req.LastEventSeq && ev.ActorID != req.Player.ID {
			newEvents = append(newEvents, ev)
		}
	}

	resp := psSyncResponse{
		RoomName:      rm.roomName,
		HostName:      rm.hostName,
		DayPhase:      dayPhase,
		WeatherMode:   weatherMode,
		WeatherTimer:  weatherTimer,
		RainIntensity: rainIntensity,
		Players:       players,
		BottleCount:   len(rm.bottles),
		FishedBottle:  fished,
		Events:        newEvents,
		LatestSeq:     rm.eventSeq,
	}
	rm.mu.Unlock()

	// Apply remote client players & ripple/wave events into Host's live pixel engine!
	st.mu.Lock()
	st.eng.syncRemotePlayers(remoteWiresForHost, hostWire.ID)
	for _, ev := range hostLocalEvents {
		st.eng.applyRemoteEvent(ev)
	}
	st.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Shell) handlePixelStrollLeaveHTTP(w http.ResponseWriter, r *http.Request, st *pixelStrollState) {
	var body struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body)
	if body.ID != "" {
		rm := st.room
		rm.mu.Lock()
		delete(rm.hostPlayers, body.ID)
		rem := make([]psPlayerWire, 0, len(rm.hostPlayers))
		for _, rec := range rm.hostPlayers {
			rem = append(rem, rec.wire)
		}
		rm.mu.Unlock()

		st.mu.Lock()
		selfID, _ := st.selfIdentity(s)
		st.eng.syncRemotePlayers(rem, selfID)
		st.mu.Unlock()
	}
	w.WriteHeader(http.StatusOK)
}

// ==================== CLIENT SYNC LOOP ====================

func (s *Shell) pixelStrollClientSyncOnce(st *pixelStrollState, addr string) {
	selfWire := s.buildSelfPlayerWire(st)
	rm := st.room
	rm.mu.Lock()
	if rm.mode != "client" || rm.hostAddr != addr {
		rm.mu.Unlock()
		return
	}
	outbox := append([]psNetEvent(nil), rm.outboxEvents...)
	rm.outboxEvents = nil
	lastSeq := rm.lastEventSeq
	rm.mu.Unlock()

	reqBody, _ := json.Marshal(psSyncRequest{
		Player:       selfWire,
		LastEventSeq: lastSeq,
		Events:       outbox,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/stroll/sync", bytes.NewReader(reqBody))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := rm.httpClient.Do(req)
	if err != nil {
		rm.mu.Lock()
		rm.lastErr = "同步重连中…"
		rm.mu.Unlock()
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return
	}
	var sr psSyncResponse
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
	// Keep bottle count reflective on client even though host owns the bottle pool
	if len(rm.bottles) != sr.BottleCount {
		dummy := make([]psDriftBottle, sr.BottleCount)
		rm.bottles = dummy
	}
	rm.mu.Unlock()

	st.mu.Lock()
	if _, known := psWeather[sr.WeatherMode]; known {
		st.eng.weatherMode = sr.WeatherMode
		st.eng.dayPhase = sr.DayPhase
		// Older hosts send only the mode and day phase.
		if sr.WeatherTimer > 0 {
			st.eng.weatherTimer = sr.WeatherTimer
			st.eng.rainIntensity = clampF32(sr.RainIntensity, 0, 1)
		}
		st.eng.gust = psGust(st.eng.weatherMode, st.eng.weatherTimer)
	}
	st.eng.syncRemotePlayers(sr.Players, selfWire.ID)
	for _, ev := range sr.Events {
		st.eng.applyRemoteEvent(ev)
	}
	if sr.FishedBottle != nil {
		st.eng.receiveFishedBottle(*sr.FishedBottle)
	}
	st.mu.Unlock()
}

// ==================== SHARED ROOM HELPERS (SOLO / HOST / CLIENT) ====================

func (rm *psLANRoom) pruneStaleHostPlayersLocked(now time.Time) {
	for id, rec := range rm.hostPlayers {
		if now.Sub(rec.lastSeen) > psPeerStaleTTL {
			delete(rm.hostPlayers, id)
		}
	}
}

func (rm *psLANRoom) appendEventLocked(ev psNetEvent) {
	rm.eventSeq++
	ev.Seq = rm.eventSeq
	rm.eventLog = append(rm.eventLog, ev)
	if len(rm.eventLog) > psMaxNetEvents {
		rm.eventLog = rm.eventLog[len(rm.eventLog)-psMaxNetEvents:]
	}
}

func (rm *psLANRoom) addNoteLocked(author, text string) psTownNote {
	if rs := []rune(text); len(rs) > 64 {
		text = string(rs[:64]) + "…"
	}
	n := psTownNote{
		ID:        fmt.Sprintf("note-%d", time.Now().UnixNano()),
		Author:    author,
		Text:      text,
		Likes:     0,
		CreatedAt: time.Now().Format("15:04"),
	}
	rm.notes = append([]psTownNote{n}, rm.notes...)
	if len(rm.notes) > psMaxBoardNotes {
		rm.notes = rm.notes[:psMaxBoardNotes]
	}
	return n
}

func (rm *psLANRoom) likeNoteLocked(id string) {
	for i := range rm.notes {
		if rm.notes[i].ID == id {
			rm.notes[i].Likes++
			return
		}
	}
}

func (rm *psLANRoom) tossBottleLocked(author, text string) psDriftBottle {
	if rs := []rune(text); len(rs) > 72 {
		text = string(rs[:72]) + "…"
	}
	b := psDriftBottle{
		ID:        fmt.Sprintf("btl-%d", time.Now().UnixNano()),
		Author:    author,
		Text:      text,
		CreatedAt: time.Now().Format("15:04"),
	}
	rm.bottles = append(rm.bottles, b)
	if len(rm.bottles) > psMaxDriftBottles {
		rm.bottles = rm.bottles[len(rm.bottles)-psMaxDriftBottles:]
	}
	return b
}

func (rm *psLANRoom) popBottleLocked() (psDriftBottle, bool) {
	if len(rm.bottles) == 0 {
		return psDriftBottle{}, false
	}
	b := rm.bottles[0]
	rm.bottles = rm.bottles[1:]
	return b, true
}

// EmitEvent records a local player action (ripple / wave) for multiplayer sync.
func (st *pixelStrollState) emitRoomEvent(s *Shell, kind string, x, y float32, text string) {
	selfID, selfName := st.selfIdentity(s)
	st.mu.Lock()
	scene := st.eng.scene
	st.mu.Unlock()
	ev := psNetEvent{Scene: scene, Kind: kind, ActorID: selfID, ActorName: selfName, X: x, Y: y, Text: text}
	rm := st.room
	rm.mu.Lock()
	switch rm.mode {
	case "host":
		rm.appendEventLocked(ev)
	case "client":
		rm.outboxEvents = append(rm.outboxEvents, ev)
	}
	rm.mu.Unlock()
}

func (st *pixelStrollState) postBulletinNote(s *Shell, text string) (psTownNote, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return psTownNote{}, false
	}
	selfID, selfName := st.selfIdentity(s)
	rm := st.room
	rm.mu.Lock()
	var note psTownNote
	if rm.mode == "client" {
		rm.outboxEvents = append(rm.outboxEvents, psNetEvent{
			Kind: "note_add", ActorID: selfID, ActorName: selfName, Text: text,
		})
		note = rm.addNoteLocked(selfName, text) // optimistic local preview until next 150ms sync
	} else {
		note = rm.addNoteLocked(selfName, text)
	}
	rm.mu.Unlock()

	st.mu.Lock()
	st.eng.playerBubble = "在公告栏贴了一张新便签！"
	st.eng.playerBubTTL = 3.0
	st.persistLocked(s)
	st.mu.Unlock()
	return note, true
}

func (st *pixelStrollState) likeBulletinNote(s *Shell, noteID string) {
	selfID, selfName := st.selfIdentity(s)
	rm := st.room
	rm.mu.Lock()
	rm.likeNoteLocked(noteID)
	if rm.mode == "client" {
		rm.outboxEvents = append(rm.outboxEvents, psNetEvent{
			Kind: "note_like", ActorID: selfID, ActorName: selfName, TargetID: noteID,
		})
	}
	rm.mu.Unlock()
}

func (st *pixelStrollState) tossDriftBottle(s *Shell, text string) (psDriftBottle, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return psDriftBottle{}, false
	}
	selfID, selfName := st.selfIdentity(s)
	rm := st.room
	rm.mu.Lock()
	var b psDriftBottle
	if rm.mode == "client" {
		rm.outboxEvents = append(rm.outboxEvents, psNetEvent{
			Kind: "bottle_toss", ActorID: selfID, ActorName: selfName, Text: text,
		})
		b = psDriftBottle{Author: selfName, Text: text, CreatedAt: time.Now().Format("15:04")}
	} else {
		b = rm.tossBottleLocked(selfName, text)
	}
	rm.mu.Unlock()

	st.mu.Lock()
	rx := streamCenterX(668)
	st.eng.ripples = append(st.eng.ripples, psWaterRipple{wx: rx, wy: 668, maxAge: 2.0, maxR: 36})
	st.eng.playerBubble = "🍾 把漂流瓶扔进鹈鹕河啦！"
	st.eng.playerBubTTL = 3.4
	st.persistLocked(s)
	st.mu.Unlock()
	st.emitRoomEvent(s, "ripple", rx, 668, "")
	return b, true
}

// requestBottleOnCatch tries to fish up a shared Drift Bottle when a fishing session completes!
func (st *pixelStrollState) requestBottleOnCatch(s *Shell) (psDriftBottle, bool) {
	selfID, selfName := st.selfIdentity(s)
	rm := st.room
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if rm.mode == "client" {
		if len(rm.bottles) > 0 {
			rm.outboxEvents = append(rm.outboxEvents, psNetEvent{
				Kind: "bottle_fish", ActorID: selfID, ActorName: selfName,
			})
		}
		return psDriftBottle{}, false
	}
	return rm.popBottleLocked()
}

func psDetectLocalIPv4() string {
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
			if !ok || ipNet.IP == nil {
				continue
			}
			v4 := ipNet.IP.To4()
			if v4 != nil && !v4.IsLoopback() {
				return v4.String()
			}
		}
	}
	return "127.0.0.1"
}
