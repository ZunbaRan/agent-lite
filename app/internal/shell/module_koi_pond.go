package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"path/filepath"
	"sort"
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
	ID              string
	Name            string
	Mood            string // e.g. "摸鱼中", "喝咖啡", "搬砖中", "划水中"
	IsSelf          bool
	PeerAddr        string
	ColorIdx        int
	Scale           float32 // 1.08 .. 1.30
	X, Y            float32 // normalized 0..1 inside pond
	TargetX           float32 // synced target for remote room fish
	TargetY           float32
	HasRemoteTarget   bool
	HermiteControlled bool
	Angle           float32 // radians
	Speed           float32 // normalized units / sec
	TurnVel         float32 // smooth angular steering
	TailPhase       float32
	BubbleText      string
	BubbleUntil     time.Time
	BubbleStarted   time.Time
	LastBubbleSeq   int64
	LastSeen        time.Time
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
	Source    string `json:"source"` // "self" | "lan"
	Timestamp string `json:"timestamp"`
}

type koiPondPersisted struct {
	MyMood    string               `json:"my_mood,omitempty"`
	FeedCount int                  `json:"feed_count,omitempty"`
	History   []PondBubbleLogEntry `json:"history,omitempty"`
}

type koiPondState struct {
	mu             sync.Mutex
	loaded         bool
	room           *koiLANRoom
	netSampleFn    func(now time.Time) ([]koiFishWire, string)
	myMood         string
	feedCount      int
	fish           []*pondFish
	bubbles        []pondAirBubble
	ripples        []pondRipple
	pellets        []pondPellet
	history        []PondBubbleLogEntry
	lastStepTime   time.Time
	lastPeerSync   time.Time
	lastLANScan    time.Time
	scanningLAN    bool
	showRoomDrawer bool
	draftMsg       string
	draftJoin      string
	statusToast    string
	rng            uint64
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
	st.room = newKoiLANRoom()
	if p := koiPondStorePath(s); p != "" {
		if raw, err := os.ReadFile(p); err == nil {
			var saved koiPondPersisted
			if json.Unmarshal(raw, &saved) == nil {
				if strings.TrimSpace(saved.MyMood) != "" {
					st.myMood = saved.MyMood
				}
				st.feedCount = saved.FeedCount
				for _, entry := range saved.History {
					if entry.Source != "demo" {
						st.history = append(st.history, entry)
					}
				}
			}
		}
	}
	if st.myMood == "" {
		st.myMood = "摸鱼中"
	}
	st.syncSelfAndPeersLocked(s)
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
		MyMood:    st.myMood,
		FeedCount: st.feedCount,
		History:   hist,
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

	// Ensure self fish exists (remote colleagues only join via explicit LAN Pond Room!).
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

	if st.netSampleFn != nil {
		wires, selfID := st.netSampleFn(now)
		st.applyHermiteRemoteFishLocked(wires, selfID, now, dt)
	}

	// 1. Update each fish's free-swimming steering + pellet attraction (or smooth room interpolation for remote fish).
	for _, f := range st.fish {
		if !f.IsSelf && f.HermiteControlled {
			if f.BubbleText != "" && now.After(f.BubbleUntil) {
				f.BubbleText = ""
			}
			continue
		}
		if !f.IsSelf && f.HasRemoteTarget {
			dx := f.TargetX - f.X
			dy := f.TargetY - f.Y
			dist := float32(math.Hypot(float64(dx), float64(dy)))
			if dist > 0.002 {
				desired := float32(math.Atan2(float64(dy), float64(dx)))
				diff := wrapAngle(desired - f.Angle)
				f.Angle = wrapAngle(f.Angle + diff*min(1, dt*8.0))
				step := min(dist, maxF32(0.06, dist*4.5)*dt)
				f.X = clampF32(f.X+(dx/dist)*step, 0.05, 0.95)
				f.Y = clampF32(f.Y+(dy/dist)*step, 0.07, 0.93)
				f.TailPhase += dt * (6.0 + dist*18.0)
			} else {
				f.TailPhase += dt * 4.5
			}
			if f.BubbleText != "" && now.After(f.BubbleUntil) {
				f.BubbleText = ""
			}
			continue
		}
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
	if st.room != nil {
		st.room.mu.Lock()
		st.room.myBubbleSeq++
		st.room.mu.Unlock()
	}
	st.persistLocked(s)
	st.mu.Unlock()

	// Sync bubble through active LAN Pond Room (Host <-> joined Clients).
	broadcastCount = st.emitRoomEvent(s, koiNetEvent{Kind: "bubble", Text: text})

	s.koiPondInvalidate()
	return broadcastCount
}

// koiPondFeed drops food pellets into the pond and broadcasts to joined room members.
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
	st.persistLocked(s)
	st.mu.Unlock()

	if broadcastLAN {
		st.emitRoomEvent(s, koiNetEvent{Kind: "feed", Count: count})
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
		if !f.IsSelf && (f.ID == senderID || (msg.FromAddr != "" && f.PeerAddr == msg.FromAddr)) {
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
- ` + "`list_fish`" + `：查看当前池塘里有几条鱼（本机 + 局域网在线摸鱼同事）及最近气泡。
- ` + "`send_bubble`" + `：参数 ` + "`text`" + `，让我的小鱼吐气泡并实时同步给同房间鱼友。
- ` + "`feed_pond`" + `：参数 ` + "`count`" + `（可选 1–10），向池塘撒鱼食吸引全房间小鱼游过来。
- ` + "`set_mood`" + `：参数 ` + "`mood`" + `（如「摸鱼中」「喝咖啡」「搬砖中」「划水中」），更新我的小鱼状态标签。
- ` + "`lan_room`" + `：参数 ` + "`op`" + `（` + "`host`" + ` 开启鱼塘房间 / ` + "`join`" + ` 加入房间 / ` + "`leave`" + ` 离开 / ` + "`status`" + `），可选 ` + "`room_name`" + ` 或 ` + "`addr`" + `。
- 打开看板内页：` + "`module_control(action:\"open_page\", module_id:\"koi-pond\", page_id:\"pond\")`" + `；或用 ` + "`open_fragment(\"surface:module:koi-pond/pond\")`" + ` 弹出独立桌面悬浮鱼塘卡片。`,
		Actions: []ModuleActionSpec{
			{Name: "list_fish", Description: "查看当前鱼塘房间里的鱼群数量、同塘鱼友与近期气泡", ReadOnly: true},
			{Name: "send_bubble", Description: "让我的小鱼吐气泡并同步给同房间鱼友", ParamsHint: `{"text":"下午茶喝什么？"}`},
			{Name: "feed_pond", Description: "向池塘撒鱼食吸引全房间鱼群游过来抢食", ParamsHint: `{"count":4}`},
			{Name: "set_mood", Description: "设置我的小鱼摸鱼状态标签", ParamsHint: `{"mood":"喝咖啡"}`},
			{Name: "lan_room", Description: "局域网鱼塘开房/加入/离开（op: host|join|leave|status）", ParamsHint: `{"op":"host","room_name":"产品组的摸鱼池塘"}`},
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
		fishList := make([]map[string]any, 0, len(st.fish))
		for _, f := range st.fish {
			kind := "lan"
			if f.IsSelf {
				kind = "self"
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
			Message: fmt.Sprintf("池塘里现在共有 %d 条鱼（本机 1 + 局域网在线 %d）", total, lanCount),
			Data: map[string]any{
				"total_fish": total,
				"lan_peers":  lanCount,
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

	case "lan_room":
		op, _ := payload["op"].(string)
		switch strings.ToLower(strings.TrimSpace(op)) {
		case "host":
			roomName, _ := payload["room_name"].(string)
			addr, err := s.koiPondStartHost(roomName)
			if err != nil {
				return ModuleActionResult{}, err
			}
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("局域网鱼塘房间已开启！同事可加入地址：%s", addr),
				Data:    map[string]any{"mode": "host", "addr": addr},
			}, nil
		case "join":
			addr, _ := payload["addr"].(string)
			info, err := s.koiPondJoinHost(addr)
			if err != nil {
				return ModuleActionResult{}, err
			}
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("已游入鱼塘房间「%s」（房主：%s）", info.RoomName, info.HostName),
				Data:    map[string]any{"mode": "client", "room_name": info.RoomName, "host_name": info.HostName, "addr": addr},
			}, nil
		case "leave", "stop":
			s.koiPondLeaveRoom()
			return ModuleActionResult{OK: true, Message: "已离开鱼塘房间，回到单机池塘", Data: map[string]any{"mode": "solo"}}, nil
		default:
			st.room.mu.Lock()
			mode, rName, addr := st.room.mode, st.room.roomName, st.room.hostAddr
			st.room.mu.Unlock()
			return ModuleActionResult{
				OK:      true,
				Message: fmt.Sprintf("当前鱼塘联机状态：%s（房间：%s · 地址：%s）", mode, rName, addr),
				Data:    map[string]any{"mode": mode, "room_name": rName, "addr": addr},
			}, nil
		}

	default:
		return ModuleActionResult{}, fmt.Errorf("unknown koi-pond action %q", action)
	}
}

// ==================== UI RENDERER (BOARD PAGE + FLOATING CARD) ====================

func (s *Shell) renderKoiPondPage() {
	st := s.koiPond()
	host := s.currentSurfaceHost()
	compact := host == HostFloatingCard

	st.mu.Lock()
	st.syncSelfAndPeersLocked(s)
	totalFish := len(st.fish)
	lanPeers := 0
	type fishChipInfo struct {
		id, name, mood string
		colorIdx       int
		isSelf         bool
	}
	fishRoster := make([]fishChipInfo, 0, len(st.fish))
	for _, f := range st.fish {
		if !f.IsSelf {
			lanPeers++
		}
		fishRoster = append(fishRoster, fishChipInfo{
			id: f.ID, name: f.Name, mood: f.Mood,
			colorIdx: f.ColorIdx, isSelf: f.IsSelf,
		})
	}
	curMood := st.myMood
	scanning := st.scanningLAN
	showDrawer := st.showRoomDrawer
	recent := append([]PondBubbleLogEntry(nil), st.history...)
	st.mu.Unlock()

	st.room.mu.Lock()
	lanMode := st.room.mode
	roomName := st.room.roomName
	roomAddr := st.room.hostAddr
	roomErr := st.room.lastErr
	discovered := make([]koiDiscoveredRoom, 0, len(st.room.discovered))
	for _, d := range st.room.discovered {
		if time.Since(d.LastSeen) < 60*time.Second {
			discovered = append(discovered, d)
		}
	}
	st.room.mu.Unlock()
	sort.Slice(discovered, func(i, j int) bool { return discovered[i].Addr < discovered[j].Addr })

	msgSig := s.strSig("koi:pond:msg", &st.draftMsg)
	sendMsg := func() {
		v := strings.TrimSpace(msgSig.Peek())
		if v == "" {
			return
		}
		n := s.koiPondSendBubble(v)
		s.setStr("koi:pond:msg", &st.draftMsg, "")
		if n > 0 {
			s.consoleToast(fmt.Sprintf(s.tr("气泡已发出，并同步给同房间 %d 位鱼友", "Bubble synced to %d room peer(s)"), n))
		}
	}

	joinSig := s.strSig("koi:pond:join", &st.draftJoin)
	doJoin := func(addr string) {
		info, err := s.koiPondJoinHost(addr)
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		s.consoleToast("已游入鱼塘房间「" + info.RoomName + "」")
	}

	renderBody := func() {
		// Compact status + controls bar above the water
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			lbl := fmt.Sprintf(s.tr("🐟 %d 条鱼同塘", "🐟 %d fish in pond"), totalFish)
			s.consolePill(lbl, theme.SurfaceContainer, theme.Ink2)

			roomPill := s.tr("🌐 单机鱼塘", "🌐 Solo Pond")
			if lanMode == "host" {
				roomPill = fmt.Sprintf("🌐 房主 · %d人", 1+lanPeers)
			} else if lanMode == "client" {
				roomPill = fmt.Sprintf("🌐 %s · %d人", roomName, 1+lanPeers)
			}
			s.consolePill(roomPill, theme.SurfaceLow, theme.Ink2)

			ui.Spacer()

			roomBtnLbl := s.tr("🌐 联机房间", "🌐 LAN Room")
			if lanMode == "host" {
				roomBtnLbl = s.tr("🌐 房间运行中", "🌐 Hosting")
			} else if lanMode == "client" {
				roomBtnLbl = s.tr("🌐 已入房", "🌐 Joined")
			}
			s.consoleQuietBtn("koi-room-toggle", roomBtnLbl, func() {
				st.mu.Lock()
				st.showRoomDrawer = !st.showRoomDrawer
				openNow := st.showRoomDrawer
				st.mu.Unlock()
				if openNow {
					s.koiPondScanRooms()
				}
				s.koiPondInvalidate()
			})
			s.consoleQuietBtn("koi-feed-btn", s.tr("撒鱼食", "Feed"), func() {
				s.koiPondFeed(5, true)
			})
			if !compact {
				s.renderTearOutBtn(koiPondSurfaceID, "koi-pop-card")
			}
		})

		// Toggleable Quiet M3E LAN Room Drawer (Host / Discover / Join by IP)
		if showDrawer {
			s.consoleCard("koi-room-drawer", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("🌐 局域网鱼塘房间", "🌐 LAN Pond Room")).Style(style.FontSize(curLook().Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
					if lanMode == "host" {
						s.consolePill("房主地址："+roomAddr, theme.SurfaceContainer, theme.Ink)
						s.consoleQuietBtn("koi-stop-host", "停止房间", func() {
							s.koiPondLeaveRoom()
							s.consoleToast("已关闭鱼塘房间")
						})
					} else if lanMode == "client" {
						s.consolePill("当前房间："+roomName+" ("+roomAddr+")", theme.SurfaceContainer, theme.Ink)
						s.consoleQuietBtn("koi-leave-room", "离开房间", func() {
							s.koiPondLeaveRoom()
							s.consoleToast("已回到单机鱼塘")
						})
					} else {
						s.consolePrimaryBtn("koi-start-host", "开启鱼塘房间", func() {
							addr, err := s.koiPondStartHost("")
							if err != nil {
								s.consoleToast(err.Error())
								return
							}
							s.consoleToast("鱼塘房间已开启：" + addr)
						})
					}
					ui.Spacer()
					scanLbl := s.tr("刷新局域网房间", "Scan Rooms")
					if scanning {
						scanLbl = s.tr("扫描中…", "Scanning…")
					}
					s.consoleGhostBtn("koi-scan-rooms", scanLbl, func() {
						s.koiPondScanRooms()
					})
				})

				if roomErr != "" {
					ui.Text(roomErr).Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
				}

				if lanMode == "solo" {
					if len(discovered) > 0 {
						ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
							ui.Text("发现的局域网鱼塘：").Style(style.FontSize(curLook().Type.Caption), style.TextColor(theme.Ink3))
							for _, rm := range discovered {
								rm := rm
								s.consoleQuietBtn("koi-join-"+rm.Addr, fmt.Sprintf("加入 %s (%d条鱼)", rm.RoomName, rm.FishCount), func() {
									doJoin(rm.Addr)
								})
							}
						})
					}
					ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
						s.bindInput("koi:pond:join", &st.draftJoin, nil).
							Placeholder("输入房主地址加入（例如 192.168.1.20:19827）…").
							OnSubmit(func() { doJoin(joinSig.Peek()) }).
							Key("koi-join-in").Label("鱼塘房主地址").
							Style(style.Grow(1), s.consoleInputStyle())
						s.consoleQuietBtn("koi-join-go", "加入房间", func() { doJoin(joinSig.Peek()) })
					})
				}
			})
		}

		// Live Room Fish Roster Strip (only real room members + self)
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			for _, fi := range fishRoster {
				pal := koiPalette[psMod(fi.colorIdx, len(koiPalette))]
				tag := fi.name
				if fi.isSelf {
					tag = fi.name + s.tr(" (我)", " (Me)")
				} else if fi.mood != "" {
					tag = fi.name + " · " + fi.mood
				}
				ui.Row().Key("koi-roster-"+fi.id).Style(
					style.Height(22), style.Padding(0, 8), style.Radius(999), style.Gap(5), style.Align(style.Center),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Box().Style(
						style.Width(8), style.Height(8), style.Radius(4),
						style.Background(pal.Body), style.BorderWidth(1), style.BorderColor(theme.Ink.Alpha(0.18)),
					)
					ui.Text(tag).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.SingleLine(true))
				})
			}
			if lanPeers == 0 {
				hint := s.tr("点「🌐 联机房间」开房或加入同事鱼塘，真同塘一起摸鱼吐气泡", "Open or join a LAN Pond Room to swim & bubble together")
				if lanMode == "host" {
					hint = fmt.Sprintf("房间已开放（%s），等待同事加入同塘摸鱼…", roomAddr)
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
			ui.Text(s.tr("状态：", "Mood:")).Style(style.FontSize(curLook().Type.Meta), style.TextColor(theme.Ink3))
			moods := []string{"摸鱼中", "喝咖啡", "划水中", "搬砖中"}
			moodIdx := 0
			for i, m := range moods {
				if curMood == m {
					moodIdx = i
					break
				}
			}
			s.consoleFilterChips("koi-mood-chips", moods, moodIdx, func(i int) {
				st.mu.Lock()
				st.myMood = moods[i]
				st.syncSelfAndPeersLocked(s)
				st.persistLocked(s)
				st.mu.Unlock()
				s.koiPondInvalidate()
			})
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

		// Recent LAN/Pond bubbles ticker (Board mode only, flattened at depth >= 1)
		if !compact && len(recent) > 0 {
			lk := curLook()
			s.consoleCard("koi-recent-bubbles", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Icon(lucide.MessageCircle()).Style(style.FontSize(13), style.TextColor(lk.Accent.Primary))
					ui.Text(fmt.Sprintf(s.tr("近期池塘气泡 (%d)", "Recent Pond Bubbles (%d)"), len(recent))).Style(style.FontSize(lk.Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					ui.Text(s.tr("受保护隔离存储 · modules_data/koi-pond/pond.json", "Protected store · modules_data/koi-pond/pond.json")).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
				})
				start := len(recent) - 5
				if start < 0 {
					start = 0
				}
				count := len(recent) - start
				s.consoleList("koi-log-list", count, func(i int) {
					entry := recent[len(recent)-1-i]
					srcTag := s.tr("我", "Me")
					if entry.Source == "lan" {
						srcTag = "LAN"
					}
					s.consoleRow("koi-log-"+entry.ID, nil, func() {
						s.consolePill(srcTag, lk.TonalBg, theme.Ink3)
						ui.Text(entry.FromName+"：").Style(style.FontSize(lk.Type.Meta), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(entry.Text).Style(style.Grow(1), style.FontSize(lk.Type.Meta), style.TextColor(theme.Ink2), style.SingleLine(true))
						ui.Text(entry.Timestamp).Style(style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.NoShrink(true))
					})
				})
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

	dark := theme.IsDark()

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
	pal := koiPalette[psMod(f.ColorIdx, len(koiPalette))]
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
