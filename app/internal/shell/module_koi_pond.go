package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/a2a"
	"agentlite/internal/theme"
)

// ==================== BUILT-IN MODULE: 金鱼池塘 (KOI POND) ====================
//
// A playful, Zen-styled LAN presence & slack-off aquarium built on Agent Lite's
// pluggable Module Harness:
//   - Dedicated Board page (`koi-pond` / `pond`) + 1-click Tear-Out floating
//     desktop card (`surface:module:koi-pond/pond`) so the pond can float on
//     your desktop while you work or take a breather.
//   - Live LAN presence: each online LAN A2A peer discovered via s.A2ANode()
//     spawns its own unique swimming koi in the pond ("how many people are
//     slacking off right now"), alongside your own fish. Optional local demo
//     buddies let single-machine users test multi-fish swimming & bubbles too.
//   - Real LAN bubble messaging (`kind: "pond_bubble"` / `"pond_feed"`):
//     sending a message makes your fish blow rising water bubbles and float a
//     speech bubble overhead while broadcasting to LAN peers without spamming
//     formal Inbox items or spending LLM tokens.
//   - 60fps GPU vector canvas via ui.Painter (smooth steering physics, wagging
//     tail fins, fluttering pectorals, soft underwater shadows, lotus pads,
//     expanding water ripples, feeding pellets, rising bubbles, speech pills).
//   - Agent Lite autonomous control via `module_control` (5 declared native
//     actions + bundled SKILL) with tamper-proof isolated storage under
//     `<workspace>/modules_data/koi-pond/pond.json`.

const (
	koiPondModuleID   = "koi-pond"
	koiPondPageID     = "pond"
	koiPondSurfaceID  = "module:koi-pond/pond"
	koiPondBubbleTTL  = 9 * time.Second
	koiPondMaxHistory = 30
)

func init() {
	registerBuiltinModuleInstaller(func(s *Shell) {
		s.RegisterModule(s.koiPondModuleWithShell())
	})
}

type koiColorway struct {
	Name       string
	Body       style.Color
	Spot       style.Color
	Fin        style.Color
	BellySheen style.Color
}

var koiPalette = []koiColorway{
	// 0: 朱砂红白锦鲤 (Vermilion Kohaku — default for self)
	{
		Name:       "kohaku",
		Body:       style.Hex("#F25C3B"),
		Spot:       style.Hex("#FFF7F0"),
		Fin:        style.RGBA(255, 178, 148, 0.85),
		BellySheen: style.RGBA(255, 232, 214, 0.45),
	},
	// 1: 琉璃黄金鲤 (Yamabuki Gold)
	{
		Name:       "yamabuki",
		Body:       style.Hex("#F5A623"),
		Spot:       style.Hex("#FFF4C2"),
		Fin:        style.RGBA(255, 214, 120, 0.85),
		BellySheen: style.RGBA(255, 246, 200, 0.45),
	},
	// 2: 珊瑚樱粉 (Sakura Coral)
	{
		Name:       "sakura",
		Body:       style.Hex("#EC6E8D"),
		Spot:       style.Hex("#FFF0F5"),
		Fin:        style.RGBA(255, 184, 204, 0.85),
		BellySheen: style.RGBA(255, 230, 238, 0.45),
	},
	// 3: 青瓷锦鲤 (Asagi Azure)
	{
		Name:       "asagi",
		Body:       style.Hex("#3E92CC"),
		Spot:       style.Hex("#EBF7FF"),
		Fin:        style.RGBA(146, 208, 245, 0.85),
		BellySheen: style.RGBA(224, 244, 255, 0.45),
	},
	// 4: 丹顶墨玉 (Tancho Ink)
	{
		Name:       "tancho",
		Body:       style.Hex("#F4F6FA"),
		Spot:       style.Hex("#E6453A"),
		Fin:        style.RGBA(215, 224, 238, 0.85),
		BellySheen: style.RGBA(255, 255, 255, 0.55),
	},
	// 5: 翡翠青鲤 (Jade Emerald)
	{
		Name:       "jade",
		Body:       style.Hex("#2FA889"),
		Spot:       style.Hex("#E2FBF2"),
		Fin:        style.RGBA(126, 226, 198, 0.85),
		BellySheen: style.RGBA(214, 252, 240, 0.45),
	},
}

type pondFish struct {
	ID            string
	Name          string
	Mood          string // e.g. "摸鱼中", "喝咖啡", "搬砖中", "划水中"
	IsSelf        bool
	IsDemo        bool
	PeerAddr      string
	ColorIdx      int
	Scale         float32 // 0.88 .. 1.15
	X, Y          float32 // normalized 0..1 inside pond
	Angle         float32 // radians
	Speed         float32 // normalized units / sec
	TurnVel       float32 // smooth angular steering
	TailPhase     float32
	BubbleText    string
	BubbleUntil   time.Time
	BubbleStarted time.Time
	LastSeen      time.Time
}

type pondAirBubble struct {
	X, Y   float32 // normalized 0..1
	Radius float32 // DIPs
	Rise   float32 // normalized / sec
	Wobble float32
	Born   time.Time
	Life   time.Duration
}

type pondRipple struct {
	X, Y float32 // normalized 0..1
	Born time.Time
	MaxR float32 // DIPs
	Life time.Duration
}

type pondPellet struct {
	X, Y float32 // normalized 0..1
	Born time.Time
}

// PondBubbleLogEntry is persisted in <workspace>/modules_data/koi-pond/pond.json.
type PondBubbleLogEntry struct {
	ID        string `json:"id"`
	FromID    string `json:"from_id"`
	FromName  string `json:"from_name"`
	Text      string `json:"text"`
	Source    string `json:"source"` // "self" | "lan" | "demo"
	Timestamp string `json:"timestamp"`
}

type koiPondPersisted struct {
	MyMood        string               `json:"my_mood,omitempty"`
	DemoFishCount int                  `json:"demo_fish_count,omitempty"`
	FeedCount     int                  `json:"feed_count,omitempty"`
	History       []PondBubbleLogEntry `json:"history,omitempty"`
}

type koiPondState struct {
	mu           sync.Mutex
	loaded       bool
	myMood       string
	demoCount    int
	feedCount    int
	fish         []*pondFish
	bubbles      []pondAirBubble
	ripples      []pondRipple
	pellets      []pondPellet
	history      []PondBubbleLogEntry
	lastStepTime time.Time
	lastPeerSync time.Time
	lastLANScan  time.Time
	scanningLAN  bool
	draftMsg     string
	statusToast  string
	rng          uint64
}

var (
	koiPondMu  sync.Mutex
	koiPondMap = map[*Shell]*koiPondState{}
)

func (s *Shell) koiPond() *koiPondState {
	koiPondMu.Lock()
	defer koiPondMu.Unlock()
	st, ok := koiPondMap[s]
	if !ok {
		st = &koiPondState{
			myMood: "摸鱼中",
			rng:    uint64(time.Now().UnixNano()) ^ 0x9e3779b97f4a7c15,
		}
		koiPondMap[s] = st
	}
	st.ensureInitialized(s)
	return st
}

func (st *koiPondState) nextFloat() float32 {
	st.rng ^= st.rng << 13
	st.rng ^= st.rng >> 7
	st.rng ^= st.rng << 17
	return float32(st.rng&0xFFFFFF) / float32(0x1000000)
}

func koiPondStorePath(s *Shell) string {
	dir := s.moduleDataDir(koiPondModuleID)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "pond.json")
}

func (st *koiPondState) ensureInitialized(s *Shell) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.loaded {
		return
	}
	st.loaded = true
	if p := koiPondStorePath(s); p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			var saved koiPondPersisted
			if json.Unmarshal(raw, &saved) == nil {
				if strings.TrimSpace(saved.MyMood) != "" {
					st.myMood = saved.MyMood
				}
				st.demoCount = saved.DemoFishCount
				st.feedCount = saved.FeedCount
				st.history = saved.History
			}
		}
	}
	if st.myMood == "" {
		st.myMood = "摸鱼中"
	}
	st.syncSelfAndPeersLocked(s)
	st.reconcileDemoFishLocked()
}

func (st *koiPondState) persistLocked(s *Shell) {
	p := koiPondStorePath(s)
	if p == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(p), 0o700)
	hist := st.history
	if len(hist) > koiPondMaxHistory {
		hist = hist[len(hist)-koiPondMaxHistory:]
	}
	payload := koiPondPersisted{
		MyMood:        st.myMood,
		DemoFishCount: st.demoCount,
		FeedCount:     st.feedCount,
		History:       hist,
	}
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

func fishColorForID(id string) int {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	// Reserve index 0 (Kohaku red-white) primarily for self; pick 1..len-1 for others.
	return 1 + int(h.Sum32())%(len(koiPalette)-1)
}

func (st *koiPondState) selfAgentIdentity(s *Shell) (id, name string) {
	id = "self"
	name = s.tr("我", "Me")
	if s.settings != nil {
		cfg := s.settings.get()
		if cfg.AgentID != "" {
			id = cfg.AgentID
		}
		if n := strings.TrimSpace(cfg.EffectiveAgentName()); n != "" && n != "Agent Lite" {
			name = n
		}
	}
	return id, name
}

func (st *koiPondState) syncSelfAndPeersLocked(s *Shell) {
	now := time.Now()
	st.lastPeerSync = now
	selfID, selfName := st.selfAgentIdentity(s)

	// 1. Ensure self fish exists.
	var selfFish *pondFish
	for _, f := range st.fish {
		if f.IsSelf {
			selfFish = f
			break
		}
	}
	if selfFish == nil {
		selfFish = &pondFish{
			ID:        selfID,
			Name:      selfName,
			Mood:      st.myMood,
			IsSelf:    true,
			ColorIdx:  0,
			Scale:     1.26,
			X:         0.44,
			Y:         0.52,
			Angle:     -0.25,
			Speed:     0.072,
			TailPhase: 0,
			LastSeen:  now,
		}
		st.fish = append([]*pondFish{selfFish}, st.fish...)
	} else {
		selfFish.ID = selfID
		selfFish.Name = selfName
		selfFish.Mood = st.myMood
		selfFish.LastSeen = now
	}

	// 2. Sync live LAN A2A peers into the pond.
	var onlinePeers []a2a.Peer
	if node := s.A2ANode(); node != nil {
		for _, peer := range node.Peers() {
			if strings.EqualFold(peer.Status, "online") {
				onlinePeers = append(onlinePeers, peer)
			}
		}
	}

	seenPeer := map[string]bool{}
	for _, peer := range onlinePeers {
		pid := strings.TrimSpace(peer.AgentID)
		if pid == "" {
			pid = strings.TrimSpace(peer.Addr)
		}
		if pid == "" || pid == selfID {
			continue
		}
		seenPeer[pid] = true
		pname := strings.TrimSpace(peer.AgentName)
		if pname == "" {
			pname = peer.Addr
		}
		var existing *pondFish
		for _, f := range st.fish {
			if !f.IsSelf && !f.IsDemo && (f.ID == pid || (peer.Addr != "" && f.PeerAddr == peer.Addr)) {
				existing = f
				break
			}
		}
		if existing != nil {
			existing.Name = pname
			existing.PeerAddr = peer.Addr
			existing.LastSeen = now
		} else {
			st.fish = append(st.fish, &pondFish{
				ID:        pid,
				Name:      pname,
				Mood:      "摸鱼中",
				PeerAddr:  peer.Addr,
				ColorIdx:  fishColorForID(pid),
				Scale:     1.08 + st.nextFloat()*0.22,
				X:         0.18 + st.nextFloat()*0.64,
				Y:         0.20 + st.nextFloat()*0.60,
				Angle:     st.nextFloat() * 2 * math.Pi,
				Speed:     0.06 + st.nextFloat()*0.03,
				TailPhase: st.nextFloat() * 6.28,
				LastSeen:  now,
			})
		}
	}

	// Remove offline LAN peers cleanly.
	filtered := st.fish[:0]
	for _, f := range st.fish {
		if f.IsSelf || f.IsDemo || seenPeer[f.ID] {
			filtered = append(filtered, f)
		}
	}
	st.fish = filtered
}

var koiDemoBuddies = []struct {
	id, name, mood string
	colorIdx       int
}{
	{"demo-koi-1", "摸鱼搭子·小橘", "喝咖啡", 1},
	{"demo-koi-2", "摸鱼搭子·阿桃", "划水中", 2},
	{"demo-koi-3", "摸鱼搭子·青瓷", "等下班", 3},
	{"demo-koi-4", "摸鱼搭子·丹顶", "摸鱼中", 4},
	{"demo-koi-5", "摸鱼搭子·翡翠", "干饭前摇", 5},
}

var koiDemoReplies = []string{
	"咕噜咕噜…也在摸鱼 🫧",
	"今天午饭吃啥呀？",
	"☕ 刚续完第二杯美式",
	"先划水 5 分钟再写！",
	"🐟 池塘好凉快～",
}

func (st *koiPondState) reconcileDemoFishLocked() {
	if st.demoCount < 0 {
		st.demoCount = 0
	}
	if st.demoCount > len(koiDemoBuddies) {
		st.demoCount = len(koiDemoBuddies)
	}
	want := map[string]bool{}
	for i := 0; i < st.demoCount; i++ {
		b := koiDemoBuddies[i]
		want[b.id] = true
		found := false
		for _, f := range st.fish {
			if f.ID == b.id {
				found = true
				break
			}
		}
		if !found {
			st.fish = append(st.fish, &pondFish{
				ID:        b.id,
				Name:      b.name,
				Mood:      b.mood,
				IsDemo:    true,
				ColorIdx:  b.colorIdx,
				Scale:     1.08 + st.nextFloat()*0.22,
				X:         0.20 + st.nextFloat()*0.60,
				Y:         0.22 + st.nextFloat()*0.56,
				Angle:     st.nextFloat() * 2 * math.Pi,
				Speed:     0.055 + st.nextFloat()*0.032,
				TailPhase: st.nextFloat() * 6.28,
				LastSeen:  time.Now(),
			})
		}
	}
	out := st.fish[:0]
	for _, f := range st.fish {
		if !f.IsDemo || want[f.ID] {
			out = append(out, f)
		}
	}
	st.fish = out
}

func (st *koiPondState) spawnBubblesForFishLocked(f *pondFish, count int, now time.Time) {
	// Mouth sits slightly ahead of the fish center along its heading angle.
	mouthX := f.X + float32(math.Cos(float64(f.Angle)))*0.045
	mouthY := f.Y + float32(math.Sin(float64(f.Angle)))*0.045
	for i := 0; i < count; i++ {
		st.bubbles = append(st.bubbles, pondAirBubble{
			X:      clampF32(mouthX+(st.nextFloat()-0.5)*0.03, 0.04, 0.96),
			Y:      clampF32(mouthY+(st.nextFloat()-0.5)*0.025, 0.06, 0.94),
			Radius: 2.5 + st.nextFloat()*3.8,
			Rise:   0.045 + st.nextFloat()*0.045,
			Wobble: st.nextFloat() * 6.28,
			Born:   now.Add(time.Duration(i*70) * time.Millisecond),
			Life:   time.Duration(1800+int(st.nextFloat()*1200)) * time.Millisecond,
		})
	}
	st.ripples = append(st.ripples, pondRipple{
		X:    clampF32(mouthX, 0.05, 0.95),
		Y:    clampF32(mouthY, 0.05, 0.95),
		Born: now,
		MaxR: 26 + st.nextFloat()*14,
		Life: 1400 * time.Millisecond,
	})
}

func (st *koiPondState) stepPhysics(s *Shell, now time.Time) {
	st.mu.Lock()
	defer st.mu.Unlock()

	if now.Sub(st.lastPeerSync) >= 2*time.Second {
		st.syncSelfAndPeersLocked(s)
	}
	// Auto-scan the LAN every 15s while the pond is actively visible on desktop
	// (skipped in headless unit tests where s.panel == nil).
	needAutoScan := s.panel != nil && !st.scanningLAN && (st.lastLANScan.IsZero() || now.Sub(st.lastLANScan) >= 15*time.Second)
	if needAutoScan {
		st.lastLANScan = now
		go s.koiPondScanLAN()
	}

	if st.lastStepTime.IsZero() {
		st.lastStepTime = now
		return
	}
	dt := float32(now.Sub(st.lastStepTime).Seconds())
	st.lastStepTime = now
	if dt <= 0 {
		return
	}
	if dt > 0.05 {
		dt = 0.05 // cap step when resuming from hidden window
	}

	// 1. Update each fish's free-swimming steering + pellet attraction.
	for _, f := range st.fish {
		// Gently drift angular velocity for organic koi wandering.
		f.TurnVel += (st.nextFloat() - 0.5) * 2.4 * dt
		f.TurnVel *= (1 - 1.8*dt)
		f.TurnVel = clampF32(f.TurnVel, -1.6, 1.6)

		targetSpeed := float32(0.062)
		if f.IsSelf {
			targetSpeed = 0.070
		}

		// If food pellets exist, steer smoothly toward the nearest pellet!
		if len(st.pellets) > 0 {
			bestIdx := -1
			bestDist := float32(999)
			for pi, pel := range st.pellets {
				dx := pel.X - f.X
				dy := pel.Y - f.Y
				d := float32(math.Hypot(float64(dx), float64(dy)))
				if d < bestDist {
					bestDist = d
					bestIdx = pi
				}
			}
			if bestIdx >= 0 {
				pel := st.pellets[bestIdx]
				desired := float32(math.Atan2(float64(pel.Y-f.Y), float64(pel.X-f.X)))
				diff := wrapAngle(desired - f.Angle)
				f.Angle += clampF32(diff, -3.2*dt, 3.2*dt)
				targetSpeed = 0.135
				if bestDist < 0.032 {
					// Nibble the pellet with a happy ripple & mini bubble!
					st.ripples = append(st.ripples, pondRipple{
						X: pel.X, Y: pel.Y, Born: now, MaxR: 34, Life: 1200 * time.Millisecond,
					})
					st.spawnBubblesForFishLocked(f, 3, now)
					st.pellets = append(st.pellets[:bestIdx], st.pellets[bestIdx+1:]...)
				}
			}
		} else {
			f.Angle += f.TurnVel * dt
		}

		// Soft edge steering: curve gracefully back toward pond interior before edges.
		const margin = float32(0.11)
		if f.X < margin || f.X > 1-margin || f.Y < margin || f.Y > 1-margin {
			toCenter := float32(math.Atan2(float64(0.5-f.Y), float64(0.5-f.X)))
			diff := wrapAngle(toCenter - f.Angle)
			f.Angle += clampF32(diff, -2.8*dt, 2.8*dt)
		}

		f.Speed += (targetSpeed - f.Speed) * clampF32(3.5*dt, 0, 1)
		f.X += float32(math.Cos(float64(f.Angle))) * f.Speed * dt
		f.Y += float32(math.Sin(float64(f.Angle))) * f.Speed * dt
		f.X = clampF32(f.X, 0.06, 0.94)
		f.Y = clampF32(f.Y, 0.08, 0.92)
		f.TailPhase += dt * (4.5 + f.Speed*42)

		// Occasional ambient water bubble so the pond feels alive.
		if st.nextFloat() < 0.35*dt {
			st.bubbles = append(st.bubbles, pondAirBubble{
				X:      f.X + float32(math.Cos(float64(f.Angle)))*0.04,
				Y:      f.Y + float32(math.Sin(float64(f.Angle)))*0.04,
				Radius: 1.8 + st.nextFloat()*2.2,
				Rise:   0.032 + st.nextFloat()*0.025,
				Wobble: st.nextFloat() * 6.28,
				Born:   now,
				Life:   1500 * time.Millisecond,
			})
		}

		// Expire old speech bubbles.
		if f.BubbleText != "" && now.After(f.BubbleUntil) {
			f.BubbleText = ""
		}
	}

	// 2. Advance rising water bubbles.
	keptBubbles := st.bubbles[:0]
	for _, b := range st.bubbles {
		if now.Before(b.Born) {
			keptBubbles = append(keptBubbles, b)
			continue
		}
		age := now.Sub(b.Born)
		if age >= b.Life {
			continue
		}
		b.Y -= b.Rise * dt
		b.X += float32(math.Sin(age.Seconds()*5+float64(b.Wobble))) * 0.008 * dt
		if b.Y > 0.02 {
			keptBubbles = append(keptBubbles, b)
		}
	}
	st.bubbles = keptBubbles

	// 3. Prune completed ripples & stale pellets.
	keptRipples := st.ripples[:0]
	for _, rp := range st.ripples {
		if now.Sub(rp.Born) < rp.Life {
			keptRipples = append(keptRipples, rp)
		}
	}
	st.ripples = keptRipples

	keptPellets := st.pellets[:0]
	for _, pel := range st.pellets {
		if now.Sub(pel.Born) < 18*time.Second {
			keptPellets = append(keptPellets, pel)
		}
	}
	st.pellets = keptPellets
}

// SendBubble makes the local fish blow bubbles & broadcasts to all live LAN peers.
func (s *Shell) koiPondSendBubble(text string) (broadcastCount int) {
	text = strings.TrimSpace(text)
	if text == "" {
		return 0
	}
	if rs := []rune(text); len(rs) > 48 {
		text = string(rs[:48]) + "…"
	}

	st := s.koiPond()
	now := time.Now()
	st.mu.Lock()
	st.syncSelfAndPeersLocked(s)
	var selfFish *pondFish
	for _, f := range st.fish {
		if f.IsSelf {
			selfFish = f
			break
		}
	}
	if selfFish != nil {
		selfFish.BubbleText = text
		selfFish.BubbleStarted = now
		selfFish.BubbleUntil = now.Add(koiPondBubbleTTL)
		st.spawnBubblesForFishLocked(selfFish, 6, now)
		st.history = append(st.history, PondBubbleLogEntry{
			ID:        fmt.Sprintf("pb-%d", now.UnixNano()),
			FromID:    selfFish.ID,
			FromName:  selfFish.Name,
			Text:      text,
			Source:    "self",
			Timestamp: now.Format("15:04:05"),
		})
		if len(st.history) > koiPondMaxHistory {
			st.history = st.history[len(st.history)-koiPondMaxHistory:]
		}
	}
	// Collect online LAN peer addresses & optional demo fish response.
	var peerAddrs []string
	var demoFish []*pondFish
	for _, f := range st.fish {
		if !f.IsSelf && !f.IsDemo && f.PeerAddr != "" {
			peerAddrs = append(peerAddrs, f.PeerAddr)
		}
		if f.IsDemo {
			demoFish = append(demoFish, f)
		}
	}
	st.persistLocked(s)
	st.mu.Unlock()

	// Broadcast over real LAN A2A node asynchronously (zero UI stall).
	if node := s.A2ANode(); node != nil && len(peerAddrs) > 0 {
		broadcastCount = len(peerAddrs)
		for _, addr := range peerAddrs {
			target := addr
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_, _, _ = node.Send(ctx, target, "金鱼池塘气泡", text, "pond_bubble", "koi-pond", "")
			}()
		}
	}

	// If local demo buddies are swimming and no real LAN peer replied yet, let
	// one playful demo buddy blow a cute echo bubble after ~1.1s!
	if len(demoFish) > 0 {
		pick := demoFish[int(now.UnixNano())%len(demoFish)]
		reply := koiDemoReplies[int(now.UnixNano()/7)%len(koiDemoReplies)]
		go func(fishID, replyTxt string) {
			time.Sleep(1100 * time.Millisecond)
			st.mu.Lock()
			t := time.Now()
			for _, f := range st.fish {
				if f.ID == fishID {
					f.BubbleText = replyTxt
					f.BubbleStarted = t
					f.BubbleUntil = t.Add(koiPondBubbleTTL)
					st.spawnBubblesForFishLocked(f, 5, t)
					st.history = append(st.history, PondBubbleLogEntry{
						ID:        fmt.Sprintf("pb-%d", t.UnixNano()),
						FromID:    f.ID,
						FromName:  f.Name,
						Text:      replyTxt,
						Source:    "demo",
						Timestamp: t.Format("15:04:05"),
					})
					if len(st.history) > koiPondMaxHistory {
						st.history = st.history[len(st.history)-koiPondMaxHistory:]
					}
					break
				}
			}
			st.mu.Unlock()
			s.koiPondInvalidate()
		}(pick.ID, reply)
	}

	s.koiPondInvalidate()
	return broadcastCount
}

// koiPondFeed drops food pellets into the pond and optionally broadcasts a
// lightweight "pond_feed" splash to LAN peers.
func (s *Shell) koiPondFeed(count int, broadcastLAN bool) {
	if count <= 0 {
		count = 4
	}
	if count > 10 {
		count = 10
	}
	st := s.koiPond()
	now := time.Now()
	st.mu.Lock()
	for i := 0; i < count; i++ {
		px := 0.22 + st.nextFloat()*0.56
		py := 0.24 + st.nextFloat()*0.52
		st.pellets = append(st.pellets, pondPellet{X: px, Y: py, Born: now})
		st.ripples = append(st.ripples, pondRipple{
			X: px, Y: py, Born: now.Add(time.Duration(i*80) * time.Millisecond),
			MaxR: 28, Life: 1100 * time.Millisecond,
		})
	}
	st.feedCount++
	var peerAddrs []string
	if broadcastLAN {
		for _, f := range st.fish {
			if !f.IsSelf && !f.IsDemo && f.PeerAddr != "" {
				peerAddrs = append(peerAddrs, f.PeerAddr)
			}
		}
	}
	st.persistLocked(s)
	st.mu.Unlock()

	if node := s.A2ANode(); node != nil && len(peerAddrs) > 0 {
		for _, addr := range peerAddrs {
			target := addr
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				_, _, _ = node.Send(ctx, target, "撒鱼食", "🥣 撒了一把鱼食", "pond_feed", "koi-pond", "")
			}()
		}
	}
	s.koiPondInvalidate()
}

// handleKoiPondLANMessage handles incoming LAN A2A "pond_bubble" and "pond_feed"
// events directly inside the pond without creating Inbox clutter or LLM wakeups.
func (s *Shell) handleKoiPondLANMessage(msg a2a.Message) {
	st := s.koiPond()
	now := time.Now()

	st.mu.Lock()
	senderID := strings.TrimSpace(msg.FromAgentID)
	if senderID == "" {
		senderID = strings.TrimSpace(msg.FromAddr)
	}
	senderName := strings.TrimSpace(msg.FromName)
	if senderName == "" {
		senderName = senderID
	}

	// Ensure the LAN sender's fish is swimming in the pond right now!
	var senderFish *pondFish
	for _, f := range st.fish {
		if !f.IsSelf && !f.IsDemo && (f.ID == senderID || (msg.FromAddr != "" && f.PeerAddr == msg.FromAddr)) {
			senderFish = f
			break
		}
	}
	if senderFish == nil && senderID != "" {
		senderFish = &pondFish{
			ID:        senderID,
			Name:      senderName,
			Mood:      "摸鱼中",
			PeerAddr:  msg.FromAddr,
			ColorIdx:  fishColorForID(senderID),
			Scale:     0.95 + st.nextFloat()*0.15,
			X:         0.20 + st.nextFloat()*0.60,
			Y:         0.22 + st.nextFloat()*0.56,
			Angle:     st.nextFloat() * 2 * math.Pi,
			Speed:     0.068,
			TailPhase: st.nextFloat() * 6.28,
			LastSeen:  now,
		}
		st.fish = append(st.fish, senderFish)
	}

	if msg.Kind == "pond_feed" {
		for i := 0; i < 4; i++ {
			px := 0.25 + st.nextFloat()*0.50
			py := 0.25 + st.nextFloat()*0.50
			st.pellets = append(st.pellets, pondPellet{X: px, Y: py, Born: now})
			st.ripples = append(st.ripples, pondRipple{X: px, Y: py, Born: now, MaxR: 30, Life: 1200 * time.Millisecond})
		}
	}

	body := strings.TrimSpace(msg.Body)
	if body != "" && senderFish != nil {
		if rs := []rune(body); len(rs) > 48 {
			body = string(rs[:48]) + "…"
		}
		senderFish.Name = senderName
		senderFish.LastSeen = now
		senderFish.BubbleText = body
		senderFish.BubbleStarted = now
		senderFish.BubbleUntil = now.Add(koiPondBubbleTTL)
		st.spawnBubblesForFishLocked(senderFish, 6, now)
		st.history = append(st.history, PondBubbleLogEntry{
			ID:        msg.ID,
			FromID:    senderID,
			FromName:  senderName,
			Text:      body,
			Source:    "lan",
			Timestamp: now.Format("15:04:05"),
		})
		if len(st.history) > koiPondMaxHistory {
			st.history = st.history[len(st.history)-koiPondMaxHistory:]
		}
		st.persistLocked(s)
	}
	st.mu.Unlock()
	s.koiPondInvalidate()
}

func (s *Shell) koiPondScanLAN() {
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

	go func() {
		defer func() {
			st.mu.Lock()
			st.scanningLAN = false
			st.syncSelfAndPeersLocked(s)
			st.mu.Unlock()
			s.koiPondInvalidate()
		}()
		node := s.A2ANode()
		if node == nil {
			s.initA2A()
			node = s.A2ANode()
		}
		if node != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2500*time.Millisecond)
			defer cancel()
			node.Discover(ctx, 0)
		}
	}()
}

func (s *Shell) koiPondInvalidate() {
	if s.panel != nil {
		s.panel.Update(func() {
			s.invalidate()
			if s.console.win != nil && s.console.win.IsVisible() {
				s.console.win.Update(func() {})
			}
		})
		return
	}
	s.invalidate()
}

// ==================== MODULE REGISTRATION & NATIVE ACTIONS ====================

func koiPondModuleDefinition() AgentLiteModule {
	return AgentLiteModule{
		ID:          koiPondModuleID,
		Name:        "金鱼池塘",
		Version:     "1.0.0",
		Author:      "Agent Lite",
		Description: "局域网摸鱼感知与气泡互动小池塘：在线同事化作自由游动的锦鲤，发消息吐气泡，支持一键弹出桌面悬浮卡片。",
		Enabled:     true,
		SkillName:   "koi-pond",
		SkillMarkdown: `# 金鱼池塘 (koi-pond)
通过 ` + "`module_control`" + ` 操控局域网「金鱼池塘」模块（禁止直接读写 ` + "`modules_data/koi-pond/`" + `）：
- ` + "`list_fish`" + `：查看当前池塘里有几条鱼（含本机、局域网在线摸鱼同事与体验鱼）及最近气泡。
- ` + "`send_bubble`" + `：参数 ` + "`text`" + `，让我的小鱼吐气泡并同步广播给局域网里的在线池塘。
- ` + "`feed_pond`" + `：参数 ` + "`count`" + `（可选 1–10），向池塘撒鱼食吸引所有小鱼游过来。
- ` + "`set_mood`" + `：参数 ` + "`mood`" + `（如「摸鱼中」「喝咖啡」「搬砖中」「划水中」），更新我的小鱼状态标签。
- ` + "`toggle_demo_fish`" + `：参数 ` + "`count`" + `（0–5），增减本地模拟摸鱼搭子方便单机体验。
- 打开看板内页：` + "`module_control(action:\"open_page\", module_id:\"koi-pond\", page_id:\"pond\")`" + `；或用 ` + "`open_fragment(\"surface:module:koi-pond/pond\")`" + ` 弹出独立桌面悬浮鱼塘卡片。`,
		Actions: []ModuleActionSpec{
			{Name: "list_fish", Description: "查看当前池塘鱼群数量、局域网摸鱼在线成员与近期气泡", ReadOnly: true},
			{Name: "send_bubble", Description: "让我的小鱼吐气泡并广播给局域网在线池塘", ParamsHint: `{"text":"下午茶喝什么？"}`},
			{Name: "feed_pond", Description: "向池塘撒鱼食吸引鱼群游过来抢食", ParamsHint: `{"count":4}`},
			{Name: "set_mood", Description: "设置我的小鱼摸鱼状态标签", ParamsHint: `{"mood":"喝咖啡"}`},
			{Name: "toggle_demo_fish", Description: "设置本地体验鱼数量 (0-5)", ParamsHint: `{"count":3}`},
		},
		Pages: []ModulePageSpec{
			{
				ID:       koiPondPageID,
				Title:    "金鱼池塘",
				Subtitle: "局域网摸鱼感知与自由游动气泡池塘",
				RenderPage: func(s *Shell) {
					s.renderKoiPondPage()
				},
			},
		},
		HandleAction: func(s *Shell) func(ctx context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
				return s.handleKoiPondAction(action, payload)
			}
		}(nil),
	}
}

func (s *Shell) koiPondModuleWithShell() AgentLiteModule {
	m := koiPondModuleDefinition()
	m.HandleAction = func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
		return s.handleKoiPondAction(action, payload)
	}
	return m
}

func (s *Shell) handleKoiPondAction(action string, payload map[string]any) (ModuleActionResult, error) {
	if payload == nil {
		payload = map[string]any{}
	}
	st := s.koiPond()
	switch strings.TrimSpace(action) {
	case "list_fish":
		st.mu.Lock()
		st.syncSelfAndPeersLocked(s)
		lanCount := 0
		demoCount := 0
		fishList := make([]map[string]any, 0, len(st.fish))
		for _, f := range st.fish {
			kind := "lan"
			if f.IsSelf {
				kind = "self"
			} else if f.IsDemo {
				kind = "demo"
				demoCount++
			} else {
				lanCount++
			}
			fishList = append(fishList, map[string]any{
				"id":          f.ID,
				"name":        f.Name,
				"mood":        f.Mood,
				"kind":        kind,
				"bubble_text": f.BubbleText,
			})
		}
		recent := append([]PondBubbleLogEntry(nil), st.history...)
		if len(recent) > 8 {
			recent = recent[len(recent)-8:]
		}
		total := len(st.fish)
		st.mu.Unlock()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("池塘里现在共有 %d 条鱼（本机 1 + 局域网在线 %d + 体验鱼 %d）", total, lanCount, demoCount),
			Data: map[string]any{
				"total_fish": total,
				"lan_peers":  lanCount,
				"demo_fish":  demoCount,
				"fish":       fishList,
				"recent":     recent,
			},
		}, nil

	case "send_bubble":
		text, _ := payload["text"].(string)
		text = strings.TrimSpace(text)
		if text == "" {
			return ModuleActionResult{}, fmt.Errorf("text is required for send_bubble")
		}
		sentPeers := s.koiPondSendBubble(text)
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("小鱼吐出了气泡「%s」（已向 %d 个局域网在线节点广播）", text, sentPeers),
			Data: map[string]any{
				"text":            text,
				"broadcast_peers": sentPeers,
			},
		}, nil

	case "feed_pond":
		cnt := koiAsInt(payload["count"], 4)
		s.koiPondFeed(cnt, true)
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("已向金鱼池塘撒下 %d 粒鱼食，小鱼们正在游过来！", cnt),
			Data:    map[string]any{"pellets": cnt},
		}, nil

	case "set_mood":
		mood, _ := payload["mood"].(string)
		mood = strings.TrimSpace(mood)
		if mood == "" {
			return ModuleActionResult{}, fmt.Errorf("mood is required")
		}
		st.mu.Lock()
		st.myMood = mood
		st.syncSelfAndPeersLocked(s)
		st.persistLocked(s)
		st.mu.Unlock()
		s.koiPondInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: "已更新我的小鱼状态为「" + mood + "」",
			Data:    map[string]any{"mood": mood},
		}, nil

	case "toggle_demo_fish":
		cnt := koiAsInt(payload["count"], 2)
		st.mu.Lock()
		st.demoCount = cnt
		st.reconcileDemoFishLocked()
		st.persistLocked(s)
		actual := st.demoCount
		st.mu.Unlock()
		s.koiPondInvalidate()
		return ModuleActionResult{
			OK:      true,
			Message: fmt.Sprintf("本地模拟摸鱼搭子数量已设为 %d 条", actual),
			Data:    map[string]any{"demo_fish": actual},
		}, nil

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown koi-pond action %q", action)
	}
}

// ==================== UI RENDERER (BOARD PAGE + FLOATING CARD) ====================

func (s *Shell) renderKoiPondPage() {
	st := s.koiPond()
	host := s.currentSurfaceHost()
	compact := host == HostFloatingCard
	accent := s.consoleAccent()

	st.mu.Lock()
	st.syncSelfAndPeersLocked(s)
	needInitScan := s.panel != nil && !st.scanningLAN && (st.lastLANScan.IsZero() || time.Since(st.lastLANScan) >= 15*time.Second)
	if needInitScan {
		st.lastLANScan = time.Now()
	}
	totalFish := len(st.fish)
	lanPeers := 0
	demoFish := st.demoCount
	type fishChipInfo struct {
		id, name, mood, addr string
		colorIdx             int
		isSelf, isDemo       bool
	}
	fishRoster := make([]fishChipInfo, 0, len(st.fish))
	for _, f := range st.fish {
		if !f.IsSelf && !f.IsDemo {
			lanPeers++
		}
		fishRoster = append(fishRoster, fishChipInfo{
			id: f.ID, name: f.Name, mood: f.Mood, addr: f.PeerAddr,
			colorIdx: f.ColorIdx, isSelf: f.IsSelf, isDemo: f.IsDemo,
		})
	}
	curMood := st.myMood
	scanning := st.scanningLAN
	recent := append([]PondBubbleLogEntry(nil), st.history...)
	st.mu.Unlock()
	if needInitScan {
		go s.koiPondScanLAN()
	}

	msgSig := s.strSig("koi:pond:msg", &st.draftMsg)
	sendMsg := func() {
		v := strings.TrimSpace(msgSig.Peek())
		if v == "" {
			return
		}
		n := s.koiPondSendBubble(v)
		s.setStr("koi:pond:msg", &st.draftMsg, "")
		if n > 0 {
			s.consoleToast(fmt.Sprintf(s.tr("气泡已发出，并同步给 %d 位局域网鱼友", "Bubble sent to %d LAN peer(s)"), n))
		}
	}

	renderBody := func() {
		// Compact status + controls bar above the water
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			onlineLAN := 1 + lanPeers
			lbl := fmt.Sprintf(s.tr("🐟 %d 条鱼在摸鱼", "🐟 %d fish in pond"), totalFish)
			s.consolePill(lbl, accent.Container, accent.OnContainer)
			lanTxt := fmt.Sprintf(s.tr("局域网 %d 人在线", "%d on LAN"), onlineLAN)
			if demoFish > 0 {
				lanTxt += fmt.Sprintf(s.tr(" · 含 %d 体验鱼", " · %d demo"), demoFish)
			}
			s.consolePill(lanTxt, theme.Paper2, theme.Ink2)

			ui.Spacer()

			scanLbl := s.tr("刷新局域网", "Refresh LAN")
			if scanning {
				scanLbl = s.tr("自动扫描中…", "Auto-scanning…")
			}
			s.consoleQuietBtn("koi-scan-lan", scanLbl, func() {
				s.koiPondScanLAN()
			})
			s.consoleQuietBtn("koi-feed-btn", s.tr("撒鱼食", "Feed"), func() {
				s.koiPondFeed(5, true)
			})
			demoLbl := s.tr("+ 招摸鱼搭子", "+ Demo fish")
			if demoFish >= 3 {
				demoLbl = s.tr("清空体验鱼", "Clear demo")
			}
			s.consoleQuietBtn("koi-demo-btn", demoLbl, func() {
				st.mu.Lock()
				if st.demoCount >= 3 {
					st.demoCount = 0
				} else {
					st.demoCount++
				}
				st.reconcileDemoFishLocked()
				st.persistLocked(s)
				st.mu.Unlock()
				s.koiPondInvalidate()
			})
			if !compact {
				torn := s.IsSurfaceTornOut(koiPondSurfaceID)
				popLbl := s.tr("↗ 弹出池塘卡片", "↗ Pop out card")
				if torn {
					popLbl = s.tr("✓ 已弹出 · 收回", "✓ Dock card")
				}
				s.consolePrimaryBtn("koi-pop-card", popLbl, func() {
					if s.IsSurfaceTornOut(koiPondSurfaceID) {
						_ = s.DockSurfaceToBoard(koiPondSurfaceID)
						return
					}
					f, err := s.TearOutSurface(koiPondSurfaceID)
					if err == nil && f != nil && f.win != nil {
						f.win.Show()
						f.win.Focus()
					}
				})
			}
		})

		// Live LAN Fish Roster Strip (shows everyone auto-discovered on LAN + self)
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			for _, fi := range fishRoster {
				pal := koiPalette[fi.colorIdx%len(koiPalette)]
				tag := fi.name
				if fi.isSelf {
					tag = fi.name + s.tr(" (我)", " (Me)")
				} else if fi.isDemo {
					tag = fi.name + s.tr(" · 体验", " · Demo")
				} else if fi.addr != "" {
					tag = fi.name + " · LAN"
				}
				ui.Row().Key("koi-roster-"+fi.id).Style(
					style.Height(22), style.Padding(0, 8), style.Radius(999), style.Gap(5), style.Align(style.Center),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(pal.Body))
					ui.Text(tag).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
				})
			}
			if lanPeers == 0 {
				hint := s.tr("每 15s 自动扫描局域网，同事上线将自动游入池塘", "Auto-scanning LAN every 15s — peers swim in automatically")
				if scanning {
					hint = s.tr("正在自动扫描局域网在线同事…", "Auto-scanning LAN for online peers…")
				}
				ui.Text(hint).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
			}
		})

		// Living 60fps GPU-painted Koi Pond Canvas!
		pondH := float32(360)
		if compact {
			pondH = 268
		}
		ui.Box().Key("koi-pond-canvas").Style(
			style.Width(style.Fill), style.Height(pondH), style.Radius(16),
			style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("金鱼池塘水面（点击撒鱼食）", "Koi Pond water (click to feed)")).OnClick(func() {
			s.koiPondFeed(3, true)
		}).Draw(func(p *ui.Painter, r ui.Rect) {
			s.paintKoiPondCanvas(p, r, st)
		})

		// Mood pills + quick bubble chips
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("状态：", "Mood:")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			for _, mood := range []string{"摸鱼中", "喝咖啡", "划水中", "搬砖中"} {
				mood := mood
				active := curMood == mood
				bg, fg := theme.Paper2, theme.Ink2
				if active {
					bg, fg = accent.Container, accent.OnContainer
				}
				ui.Row().Key("koi-mood-"+mood).Style(
					style.Height(24), style.Padding(0, 9), style.Radius(999), style.Align(style.Center),
					style.Background(bg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("状态：", "Mood: ") + mood).Children(func() {
					ui.Text(mood).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(fg))
				}).OnClick(func() {
					st.mu.Lock()
					st.myMood = mood
					st.syncSelfAndPeersLocked(s)
					st.persistLocked(s)
					st.mu.Unlock()
					s.koiPondInvalidate()
				})
			}
			if !compact {
				ui.Spacer()
				for _, chip := range []string{"🐟 摸鱼 5 分钟", "☕ 续杯中", "🍚 干饭啦"} {
					chip := chip
					s.consoleGhostBtn("koi-q-"+chip, chip, func() {
						s.koiPondSendBubble(chip)
					})
				}
			}
		})

		// Bubble composer input bar
		ui.Row().Key("koi-composer-row").Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			s.bindInput("koi:pond:msg", &st.draftMsg, nil).
				Placeholder(s.tr("吐个气泡给局域网鱼友（回车发送）…", "Blow a bubble to LAN peers (Enter)…")).
				OnSubmit(sendMsg).
				Key("koi-msg-in").Label(s.tr("池塘气泡消息", "Pond bubble message")).
				Style(style.Grow(1), s.consoleInputStyle())
			s.consolePrimaryBtn("koi-msg-send", s.tr("吐气泡", "Bubble"), sendMsg)
		})

		// Recent LAN/Pond bubbles ticker (Board mode only to keep floating card sleek)
		if !compact && len(recent) > 0 {
			ui.Column().Style(
				style.Width(style.Fill), style.Padding(11, 13), style.Radius(12), style.Gap(6),
				style.Background(theme.Paper2),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Icon(lucide.MessageCircle()).Style(style.FontSize(13), style.TextColor(accent.Primary))
					ui.Text(fmt.Sprintf(s.tr("近期池塘气泡 (%d)", "Recent Pond Bubbles (%d)"), len(recent))).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					ui.Text(s.tr("受保护隔离存储 · modules_data/koi-pond/pond.json", "Protected store · modules_data/koi-pond/pond.json")).Style(style.FontSize(10.5), style.TextColor(theme.Ink3))
				})
				start := len(recent) - 5
				if start < 0 {
					start = 0
				}
				for i := len(recent) - 1; i >= start; i-- {
					entry := recent[i]
					srcTag := s.tr("我", "Me")
					if entry.Source == "lan" {
						srcTag = "LAN"
					} else if entry.Source == "demo" {
						srcTag = s.tr("体验鱼", "Demo")
					}
					ui.Row().Key("koi-log-"+entry.ID).Style(style.Align(style.Center), style.Gap(8)).Children(func() {
						s.consolePill(srcTag, theme.SurfaceLowest, theme.Ink3)
						ui.Text(entry.FromName+"：").Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(entry.Text).Style(style.Grow(1), style.FontSize(12), style.TextColor(theme.Ink2), style.SingleLine(true))
						ui.Text(entry.Timestamp).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
					})
				}
			})
		}
	}

	if compact {
		// Floating Desktop Card mode: sleek, directly framed inside the card
		ui.Column().Key("koi-pond-card").Style(style.Width(style.Fill), style.Gap(10), style.Padding(2, 0)).Children(renderBody)
		return
	}

	// Board Page mode: consoleModulePageView() already provides the page header
	// ("金鱼池塘" + "← 返回扩展"), so render directly inside a clean Quiet M3E card.
	s.consoleCard("koi-pond-main-card", renderBody)
}

// ==================== 60FPS GPU VECTOR POND PAINTER ====================

func (s *Shell) paintKoiPondCanvas(p *ui.Painter, r ui.Rect, st *koiPondState) {
	if r.W <= 4 || r.H <= 4 {
		return
	}
	now := p.Now()
	if now.IsZero() {
		now = time.Now()
	}
	st.stepPhysics(s, now)
	if !p.ReduceMotion() {
		p.AnimationFrameRate(60)
	}

	dark := theme.Skin() == theme.SkinDark

	p.Clip(r, 16, func() {
		// 1. Luminous jade-aqua radial pond water gradient
		waterGrad := ui.RadialGradient{
			Center: ui.Point{X: 0.42, Y: 0.36},
			Radius: maxF32(r.W, r.H) * 0.85,
			Stops: []ui.GradientStop{
				{Color: style.Hex("#E3F5F4"), At: 0},
				{Color: style.Hex("#BCE4E6"), At: 0.52},
				{Color: style.Hex("#8BC5CE"), At: 1},
			},
		}
		if dark {
			waterGrad.Stops = []ui.GradientStop{
				{Color: style.Hex("#163947"), At: 0},
				{Color: style.Hex("#0F2834"), At: 0.55},
				{Color: style.Hex("#081720"), At: 1},
			}
		}
		p.FillRadialGradient(r, waterGrad, 16)

		// 2. Soft submerged river pebbles on pond floor
		pebbleCol := style.RGBA(92, 146, 156, 0.18)
		if dark {
			pebbleCol = style.RGBA(140, 210, 224, 0.08)
		}
		pebbles := [][4]float32{
			{0.16, 0.78, 34, 20},
			{0.23, 0.83, 20, 13},
			{0.78, 0.24, 30, 18},
			{0.84, 0.76, 28, 17},
			{0.52, 0.20, 24, 14},
		}
		for _, pb := range pebbles {
			px := r.X + pb[0]*r.W - pb[2]/2
			py := r.Y + pb[1]*r.H - pb[3]/2
			p.Fill(ui.Rect{X: px, Y: py, W: pb[2], H: pb[3]}, pebbleCol, pb[3]/2)
		}

		// Snapshot pond actors cleanly under lock for lock-free GPU painting
		st.mu.Lock()
		fishSnap := make([]pondFish, len(st.fish))
		for i, f := range st.fish {
			fishSnap[i] = *f
		}
		ripplesSnap := append([]pondRipple(nil), st.ripples...)
		pelletsSnap := append([]pondPellet(nil), st.pellets...)
		bubblesSnap := append([]pondAirBubble(nil), st.bubbles...)
		st.mu.Unlock()

		// 3. Expanding water ripples
		for _, rp := range ripplesSnap {
			age := now.Sub(rp.Born)
			if age < 0 || age >= rp.Life {
				continue
			}
			prog := float32(age.Seconds() / rp.Life.Seconds())
			rad := 4 + rp.MaxR*prog
			alpha := (1 - prog) * 0.48
			cx := r.X + rp.X*r.W
			cy := r.Y + rp.Y*r.H
			var ring ui.Path
			ring.Circle(cx, cy, rad)
			p.StrokePath(&ring, 1.4, style.RGBA(255, 255, 255, alpha))
		}

		// 4. Floating fish food pellets
		for _, pel := range pelletsSnap {
			cx := r.X + pel.X*r.W
			cy := r.Y + pel.Y*r.H
			p.Fill(ui.Rect{X: cx - 3.5, Y: cy - 3.5, W: 7, H: 7}, style.Hex("#C57B32"), 3.5)
			p.Fill(ui.Rect{X: cx - 2, Y: cy - 2, W: 2.2, H: 2.2}, style.RGBA(255, 236, 198, 0.7), 1.1)
		}

		// 5. Swimming goldfish / koi (shadow -> tail -> fins -> body -> eyes -> name)
		for _, f := range fishSnap {
			paintSingleKoi(p, r, f, dark)
		}

		// 6. Floating lotus pads & pastel pink lotus blossom in corners
		tSec := float32(now.UnixNano()%60_000_000_000) / 1e9
		sway := float32(math.Sin(float64(tSec)*1.2)) * 2.5
		paintLotusPad(p, r.X+r.W*0.11+sway, r.Y+r.H*0.17, 28, 35, dark, true)
		paintLotusPad(p, r.X+r.W*0.89-sway*0.8, r.Y+r.H*0.82, 34, 210, dark, false)
		paintLotusPad(p, r.X+r.W*0.81+sway*0.5, r.Y+r.H*0.88, 19, 165, dark, false)

		// 7. Rising shimmering water bubbles
		for _, b := range bubblesSnap {
			age := now.Sub(b.Born)
			if age < 0 || age >= b.Life {
				continue
			}
			prog := float32(age.Seconds() / b.Life.Seconds())
			alpha := float32(0.75) * (1 - prog*0.65)
			cx := r.X + b.X*r.W
			cy := r.Y + b.Y*r.H
			var circ ui.Path
			circ.Circle(cx, cy, b.Radius)
			p.FillPath(&circ, style.RGBA(255, 255, 255, alpha*0.32))
			p.StrokePath(&circ, 1.1, style.RGBA(255, 255, 255, alpha))
			// Tiny specular dot
			p.Fill(ui.Rect{X: cx - b.Radius*0.45, Y: cy - b.Radius*0.45, W: b.Radius * 0.45, H: b.Radius * 0.45}, style.RGBA(255, 255, 255, alpha*0.95), b.Radius*0.25)
		}

		// 8. Floating speech bubbles above speaking fish (always on top & clamped inside pond)
		for _, f := range fishSnap {
			if f.BubbleText == "" || now.After(f.BubbleUntil) {
				continue
			}
			paintFishSpeechBubble(p, r, f, now, dark)
		}
	})
}

func paintSingleKoi(p *ui.Painter, r ui.Rect, f pondFish, dark bool) {
	cx := r.X + f.X*r.W
	cy := r.Y + f.Y*r.H
	deg := f.Angle * 180 / math.Pi
	sc := f.Scale
	if sc <= 0 {
		sc = 1
	}
	pal := koiPalette[f.ColorIdx%len(koiPalette)]
	tailWag := float32(math.Sin(float64(f.TailPhase))) * 7.5 * sc
	finWag := float32(math.Sin(float64(f.TailPhase)*0.9+0.8)) * 2.5 * sc

	drawFishShape := func(ox, oy float32, shadowOnly bool) {
		m := ui.Translation(ox, oy).Then(ui.Rotation(deg).Around(cx+ox, cy+oy))
		p.Transform(m, func() {
			// Tapered flowing double-lobed goldfish tail behind body (-16..-35)
			var tail ui.Path
			tail.MoveTo(cx-14*sc, cy)
			tail.QuadTo(cx-24*sc, cy-9*sc+tailWag*0.6, cx-33*sc, cy-11*sc+tailWag)
			tail.QuadTo(cx-27*sc, cy+tailWag*0.5, cx-33*sc, cy+11*sc+tailWag)
			tail.QuadTo(cx-24*sc, cy+9*sc+tailWag*0.6, cx-14*sc, cy)
			tail.Close()

			// Left & right pectoral fins
			var finL, finR ui.Path
			finL.MoveTo(cx+3*sc, cy-5*sc)
			finL.QuadTo(cx-4*sc, cy-15*sc+finWag, cx-9*sc, cy-11*sc+finWag)
			finL.QuadTo(cx-4*sc, cy-6*sc, cx+3*sc, cy-5*sc)
			finL.Close()

			finR.MoveTo(cx+3*sc, cy+5*sc)
			finR.QuadTo(cx-4*sc, cy+15*sc-finWag, cx-9*sc, cy+11*sc-finWag)
			finR.QuadTo(cx-4*sc, cy+6*sc, cx+3*sc, cy+5*sc)
			finR.Close()

			// Smooth teardrop koi body (head at +18*sc, tail root at -16*sc)
			var body ui.Path
			body.MoveTo(cx+18*sc, cy)
			body.CubeTo(cx+15*sc, cy-10*sc, cx-4*sc, cy-9.5*sc, cx-16*sc, cy+tailWag*0.18)
			body.CubeTo(cx-4*sc, cy+9.5*sc, cx+15*sc, cy+10*sc, cx+18*sc, cy)
			body.Close()

			if shadowOnly {
				shCol := style.RGBA(20, 62, 76, 0.16)
				if dark {
					shCol = style.RGBA(0, 0, 0, 0.32)
				}
				p.FillPath(&tail, shCol)
				p.FillPath(&finL, shCol)
				p.FillPath(&finR, shCol)
				p.FillPath(&body, shCol)
				return
			}

			p.FillPath(&finL, pal.Fin)
			p.FillPath(&finR, pal.Fin)
			p.FillPath(&tail, pal.Fin)
			p.FillPath(&body, pal.Body)

			// Authentic koi dorsal spot markings
			if pal.Name == "tancho" {
				// Classic red crown circle on white body
				var crown ui.Path
				crown.Circle(cx+9*sc, cy, 4.2*sc)
				p.FillPath(&crown, pal.Spot)
			} else {
				var spot1, spot2 ui.Path
				spot1.Circle(cx+4*sc, cy-2*sc, 4.5*sc)
				spot2.Circle(cx-6*sc, cy+1.5*sc, 3.2*sc)
				p.FillPath(&spot1, pal.Spot)
				p.FillPath(&spot2, pal.Spot)
			}

			// Soft dorsal sheen highlight
			var sheen ui.Path
			sheen.MoveTo(cx+12*sc, cy-2*sc)
			sheen.QuadTo(cx+2*sc, cy-4.5*sc, cx-7*sc, cy-1.5*sc)
			p.StrokePath(&sheen, 1.4*sc, pal.BellySheen)

			// Cute glossy eyes near snout
			eyeCol := style.Hex("#1A242D")
			var eyeL, eyeR ui.Path
			eyeL.Circle(cx+12.5*sc, cy-3.6*sc, 1.7*sc)
			eyeR.Circle(cx+12.5*sc, cy+3.6*sc, 1.7*sc)
			p.FillPath(&eyeL, eyeCol)
			p.FillPath(&eyeR, eyeCol)
		})
	}

	// Underwater soft shadow + live fish
	drawFishShape(4, 6, true)
	drawFishShape(0, 0, false)

	// Crisp floating name + mood label underneath each fish
	tag := f.Name
	if f.Mood != "" {
		tag = f.Name + " · " + f.Mood
	}
	stAttr := style.Of(style.FontSize(10), style.FontWeight(600))
	lay := p.ShapeText(tag, stAttr, 160)
	if lay != nil {
		padX, padY := float32(6), float32(2)
		bw := lay.Width + padX*2
		bh := lay.Height + padY*2
		bx := clampF32(cx-bw/2, r.X+6, r.X+r.W-bw-6)
		by := clampF32(cy+16*sc, r.Y+6, r.Y+r.H-bh-6)
		bg := style.RGBA(255, 255, 255, 0.72)
		fg := style.Hex("#1A3B47")
		if dark {
			bg = style.RGBA(12, 32, 42, 0.78)
			fg = style.Hex("#D5EEF5")
		}
		if f.IsSelf {
			bg = style.RGBA(255, 245, 240, 0.88)
			if dark {
				bg = style.RGBA(62, 32, 26, 0.85)
			}
		}
		p.Fill(ui.Rect{X: bx, Y: by, W: bw, H: bh}, bg, bh/2)
		p.Text(lay, bx+padX, by+padY, fg)
	}
}

func paintLotusPad(p *ui.Painter, cx, cy, rad, notchDeg float32, dark, withBlossom bool) {
	padCol := style.RGBA(74, 162, 118, 0.78)
	veinCol := style.RGBA(144, 218, 174, 0.45)
	if dark {
		padCol = style.RGBA(42, 110, 82, 0.78)
		veinCol = style.RGBA(108, 186, 146, 0.35)
	}
	// Soft shadow underneath pad
	var sh ui.Path
	sh.Circle(cx+3, cy+4, rad)
	p.FillPath(&sh, style.RGBA(16, 54, 62, 0.14))

	// Classic notched lily pad
	var pad ui.Path
	notchRad := float64(notchDeg) * math.Pi / 180
	gap := 0.24
	steps := 28
	pad.MoveTo(cx, cy)
	for i := 0; i <= steps; i++ {
		a := notchRad + gap + (2*math.Pi-2*gap)*float64(i)/float64(steps)
		x := cx + rad*float32(math.Cos(a))
		y := cy + rad*float32(math.Sin(a))
		pad.LineTo(x, y)
	}
	pad.Close()
	p.FillPath(&pad, padCol)

	// Delicate radial veins
	for i := 0; i < 6; i++ {
		a := notchRad + 0.65 + float64(i)*0.92
		p.Line(cx, cy, cx+rad*0.78*float32(math.Cos(a)), cy+rad*0.78*float32(math.Sin(a)), 1, veinCol)
	}

	if withBlossom {
		// Tiny pastel pink lotus blossom
		bx, by := cx-rad*0.25, cy-rad*0.18
		for i := 0; i < 6; i++ {
			ang := float32(i * 60)
			p.Transform(ui.Rotation(ang).Around(bx, by), func() {
				var petal ui.Path
				petal.MoveTo(bx, by)
				petal.QuadTo(bx+4.5, by-7, bx, by-12)
				petal.QuadTo(bx-4.5, by-7, bx, by)
				petal.Close()
				p.FillPath(&petal, style.RGBA(252, 168, 192, 0.92))
			})
		}
		var core ui.Path
		core.Circle(bx, by, 3.2)
		p.FillPath(&core, style.Hex("#F7C948"))
	}
}

func paintFishSpeechBubble(p *ui.Painter, r ui.Rect, f pondFish, now time.Time, dark bool) {
	rem := f.BubbleUntil.Sub(now)
	if rem <= 0 {
		return
	}
	alpha := float32(1)
	if since := now.Sub(f.BubbleStarted); since < 220*time.Millisecond {
		alpha = float32(since.Seconds() / 0.22)
	} else if rem < 900*time.Millisecond {
		alpha = float32(rem.Seconds() / 0.9)
	}
	alpha = clampF32(alpha, 0, 1)

	cx := r.X + f.X*r.W
	cy := r.Y + f.Y*r.H

	stAttr := style.Of(style.FontSize(11.5), style.FontWeight(500))
	lay := p.ShapeText(f.BubbleText, stAttr, 190)
	if lay == nil {
		return
	}
	padX, padY := float32(10), float32(6)
	bw := lay.Width + padX*2
	bh := lay.Height + padY*2
	bx := clampF32(cx-bw/2, r.X+8, r.X+r.W-bw-8)
	by := clampF32(cy-bh-22, r.Y+8, r.Y+r.H-bh-8)
	rect := ui.Rect{X: bx, Y: by, W: bw, H: bh}

	bg := style.RGBA(255, 255, 255, 0.95*alpha)
	fg := style.RGBA(22, 34, 46, alpha)
	if dark {
		bg = style.RGBA(24, 46, 58, 0.95*alpha)
		fg = style.RGBA(236, 248, 255, alpha)
	}

	p.Shadow(rect, 11, 0, 3, 10, 0, style.RGBA(12, 42, 54, 0.16*alpha))
	p.Fill(rect, bg, 11)
	p.Border(rect, style.RGBA(255, 255, 255, 0.65*alpha), 1, 11)

	// Cute little bubble tail dot pointing down toward the fish
	tailX := clampF32(cx, bx+12, bx+bw-12)
	p.Fill(ui.Rect{X: tailX - 3, Y: by + bh + 1, W: 6, H: 6}, bg, 3)
	p.Fill(ui.Rect{X: tailX - 1.8, Y: by + bh + 8, W: 3.6, H: 3.6}, bg, 1.8)

	p.Text(lay, bx+padX, by+padY, fg)
}

func wrapAngle(a float32) float32 {
	for a > math.Pi {
		a -= 2 * math.Pi
	}
	for a < -math.Pi {
		a += 2 * math.Pi
	}
	return a
}

func clampF32(v, lo, hi float32) float32 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func maxF32(a, b float32) float32 {
	if a > b {
		return a
	}
	return b
}

func koiAsInt(v any, def int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return def
}
