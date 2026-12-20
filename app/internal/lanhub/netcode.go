package lanhub

import (
	"math"
	"sync"
	"time"
)

// ClockSync implements NTP-style client-server clock offset, RTT, and jitter
// estimation so clients render snapshot buffers at exact synchronized server time.
type ClockSync struct {
	mu          sync.RWMutex
	initialized bool
	offsetMs    float64 // serverTimeMs - clientLocalMs
	rttMs       float64
	jitterMs    float64
}

// ObserveSample updates clock offset, RTT, and jitter from a ping sent at
// clientSendMs, received/echoed by server at serverTimeMs, and received back at clientRecvMs.
func (cs *ClockSync) ObserveSample(clientSendMs, serverTimeMs, clientRecvMs int64) {
	rtt := float64(max(0, clientRecvMs-clientSendMs))
	// NTP midpoint estimate: serverTime occurred approximately halfway through RTT.
	estOffset := float64(serverTimeMs) - (float64(clientSendMs) + rtt*0.5)

	cs.mu.Lock()
	defer cs.mu.Unlock()
	if !cs.initialized {
		cs.initialized = true
		cs.offsetMs = estOffset
		cs.rttMs = rtt
		cs.jitterMs = 2.0
		return
	}
	diff := math.Abs(rtt - cs.rttMs)
	cs.jitterMs = cs.jitterMs*0.80 + diff*0.20
	cs.rttMs = cs.rttMs*0.80 + rtt*0.20
	// Trust lower-RTT samples more heavily for clock offset accuracy.
	alpha := 0.22
	if rtt <= cs.rttMs {
		alpha = 0.45
	}
	cs.offsetMs = cs.offsetMs*(1.0-alpha) + estOffset*alpha
}

// ServerNowMs converts a local UnixMilli timestamp into estimated server time.
func (cs *ClockSync) ServerNowMs(localNowMs int64) float64 {
	cs.mu.RLock()
	off := cs.offsetMs
	cs.mu.RUnlock()
	return float64(localNowMs) + off
}

// Stats returns current estimated (RTT ms, Jitter ms, Offset ms).
func (cs *ClockSync) Stats() (rttMs, jitterMs, offsetMs float64) {
	cs.mu.RLock()
	defer cs.mu.RUnlock()
	return cs.rttMs, cs.jitterMs, cs.offsetMs
}

// EntityState is a compact, velocity-carrying authoritative entity snapshot frame
// modeled after GoldSrc/Source multiplayer entity updates.
type EntityState struct {
	ID           string         `json:"id"`
	Name         string         `json:"name,omitempty"`
	Scene        string         `json:"scene,omitempty"`
	Seq          uint64         `json:"seq"`
	ServerTimeMs int64          `json:"t"`
	X            float32        `json:"x"`
	Y            float32        `json:"y"`
	VX           float32        `json:"vx"`
	VY           float32        `json:"vy"`
	Angle        float32        `json:"ang,omitempty"`
	Moving       bool           `json:"mv,omitempty"`
	ActionFlags  uint32         `json:"fl,omitempty"`
	Outfit       int            `json:"outfit,omitempty"`
	ColorIdx     int            `json:"cidx,omitempty"`
	Status       string         `json:"st,omitempty"`
	Effect       string         `json:"fx,omitempty"`
	Bubble       string         `json:"bub,omitempty"`
	BubbleSeq    int64          `json:"bseq,omitempty"`
	Teleport     bool           `json:"tp,omitempty"`
	Extra        map[string]any `json:"extra,omitempty"`
}

// RoomEvent is a reliable ordered discrete gameplay or collaboration event.
type RoomEvent struct {
	Seq          int64          `json:"seq"`
	Kind         string         `json:"kind"`
	Scene        string         `json:"scene,omitempty"`
	ActorID      string         `json:"actor_id"`
	ActorName    string         `json:"actor_name,omitempty"`
	ActorKind    string         `json:"actor_kind,omitempty"` // "human" | "agent"
	TargetID     string         `json:"target_id,omitempty"`
	X            float32        `json:"x,omitempty"`
	Y            float32        `json:"y,omitempty"`
	Text         string         `json:"text,omitempty"`
	Count        int            `json:"count,omitempty"`
	ServerTimeMs int64          `json:"t"`
	Payload      map[string]any `json:"payload,omitempty"`
}

// WorldTickFrame is broadcast at fixed tick rate (e.g. 30 Hz) by the room host.
type WorldTickFrame struct {
	Type         string         `json:"type"` // "tick"
	Tick         uint64         `json:"tick"`
	ServerTimeMs int64          `json:"t"`
	World        map[string]any `json:"world,omitempty"`
	Entities     []EntityState  `json:"entities"`
}

// InterpolatorConfig tunes CS 1.6-style `cl_interp` snapshot buffering & dead-reckoning.
type InterpolatorConfig struct {
	TickHz        float64 // e.g. 30.0
	MinInterpMs   float64 // e.g. 55.0 (approx 1.7 ticks at 30Hz)
	MaxInterpMs   float64 // e.g. 130.0
	MaxExtrapMs   float64 // e.g. 120.0 bounded dead-reckoning
	SnapThreshold float32 // e.g. 360.0 world units (or 0.65 normalized) -> instant teleport
	StaleTTL      time.Duration
}

// DefaultGameInterpolatorConfig returns 30 Hz GoldSrc-style LAN interpolation settings.
func DefaultGameInterpolatorConfig() InterpolatorConfig {
	return InterpolatorConfig{
		TickHz:        30.0,
		MinInterpMs:   55.0,
		MaxInterpMs:   130.0,
		MaxExtrapMs:   120.0,
		SnapThreshold: 320.0,
		StaleTTL:      8 * time.Second,
	}
}

type entityTrack struct {
	id         string
	frames     []EntityState // monotonic by ServerTimeMs & Seq (cap 24)
	lastSeq    uint64
	lastRecvAt time.Time

	// Visual error smoothing offset so transitions from dead-reckoning back to
	// newly arrived snapshots blend seamlessly with zero 1-frame pop/teleport.
	hasRendered bool
	lastRenderX float32
	lastRenderY float32
	corrX       float32
	corrY       float32
	lastSampleT float64
}

// EntityInterpolator buffers authoritative entity snapshots and evaluates smooth
// C1-continuous Cubic Hermite trajectories + bounded dead-reckoning at any frame rate (60–144 FPS).
type EntityInterpolator struct {
	mu     sync.Mutex
	cfg    InterpolatorConfig
	clock  *ClockSync
	tracks map[string]*entityTrack
}

func NewEntityInterpolator(cfg InterpolatorConfig, clock *ClockSync) *EntityInterpolator {
	if cfg.TickHz <= 0 {
		cfg.TickHz = 30.0
	}
	if cfg.MinInterpMs <= 0 {
		cfg.MinInterpMs = 55.0
	}
	if cfg.MaxInterpMs < cfg.MinInterpMs {
		cfg.MaxInterpMs = 130.0
	}
	if cfg.MaxExtrapMs <= 0 {
		cfg.MaxExtrapMs = 120.0
	}
	if cfg.SnapThreshold <= 0 {
		cfg.SnapThreshold = 320.0
	}
	if cfg.StaleTTL <= 0 {
		cfg.StaleTTL = 8 * time.Second
	}
	if clock == nil {
		clock = &ClockSync{}
	}
	return &EntityInterpolator{
		cfg:    cfg,
		clock:  clock,
		tracks: map[string]*entityTrack{},
	}
}

func (ei *EntityInterpolator) Clock() *ClockSync { return ei.clock }

func (ei *EntityInterpolator) Reset() {
	ei.mu.Lock()
	ei.tracks = map[string]*entityTrack{}
	ei.mu.Unlock()
}

func (ei *EntityInterpolator) Remove(id string) {
	ei.mu.Lock()
	delete(ei.tracks, id)
	ei.mu.Unlock()
}

// IngestBatch pushes a batch of authoritative entity states at `now`.
// Out-of-order frames (`Seq > 0 && Seq <= track.lastSeq`) are discarded.
func (ei *EntityInterpolator) IngestBatch(entities []EntityState, selfID string, now time.Time) {
	ei.mu.Lock()
	defer ei.mu.Unlock()

	for _, s := range entities {
		if s.ID == "" || s.ID == selfID {
			continue
		}
		tr, ok := ei.tracks[s.ID]
		if !ok {
			tr = &entityTrack{
				id:     s.ID,
				frames: make([]EntityState, 0, 24),
			}
			ei.tracks[s.ID] = tr
		}
		// Reject duplicate or out-of-order packets so characters never snap backwards.
		if s.Seq > 0 && tr.lastSeq > 0 && s.Seq <= tr.lastSeq {
			continue
		}
		if s.ServerTimeMs <= 0 {
			s.ServerTimeMs = int64(ei.clock.ServerNowMs(now.UnixMilli()))
		}
		if n := len(tr.frames); n > 0 {
			prev := tr.frames[n-1]
			if s.ServerTimeMs <= prev.ServerTimeMs {
				s.ServerTimeMs = prev.ServerTimeMs + 1
			}
			// Scene transition or large teleport resets the interpolation history cleanly.
			dist := float32(math.Hypot(float64(s.X-prev.X), float64(s.Y-prev.Y)))
			if s.Teleport || (s.Scene != "" && prev.Scene != "" && s.Scene != prev.Scene) || dist > ei.cfg.SnapThreshold {
				tr.frames = tr.frames[:0]
				tr.corrX, tr.corrY = 0, 0
				tr.hasRendered = false
			} else if s.VX == 0 && s.VY == 0 && s.Moving {
				// Derive velocity automatically if sender omitted explicit VX/VY.
				dtSec := float32(s.ServerTimeMs-prev.ServerTimeMs) / 1000.0
				if dtSec >= 0.005 && dtSec <= 0.5 {
					s.VX = (s.X - prev.X) / dtSec
					s.VY = (s.Y - prev.Y) / dtSec
				}
			}
		}
		// If currently rendered via dead-reckoning, compute residual visual error so we blend without a pop.
		if tr.hasRendered {
			rawX, rawY, _ := ei.evalTrackRawLocked(tr, ei.targetRenderTimeMsLocked(now))
			// Add newly pushed frame, then measure delta to new curve at the same render time.
			tr.frames = append(tr.frames, s)
			if len(tr.frames) > 24 {
				copy(tr.frames, tr.frames[len(tr.frames)-24:])
				tr.frames = tr.frames[:24]
			}
			newX, newY, _ := ei.evalTrackRawLocked(tr, ei.targetRenderTimeMsLocked(now))
			jump := float32(math.Hypot(float64(newX-rawX), float64(newY-rawY)))
			if jump > 0.001 && jump < ei.cfg.SnapThreshold {
				tr.corrX += rawX - newX
				tr.corrY += rawY - newY
			}
		} else {
			tr.frames = append(tr.frames, s)
			if len(tr.frames) > 24 {
				copy(tr.frames, tr.frames[len(tr.frames)-24:])
				tr.frames = tr.frames[:24]
			}
		}
		if s.Seq > 0 {
			tr.lastSeq = s.Seq
		}
		tr.lastRecvAt = now
	}
}

func (ei *EntityInterpolator) targetRenderTimeMsLocked(now time.Time) float64 {
	_, jitterMs, _ := ei.clock.Stats()
	tickMs := 1000.0 / ei.cfg.TickHz
	interpMs := math.Max(ei.cfg.MinInterpMs, 2.0*tickMs+1.5*jitterMs)
	if interpMs > ei.cfg.MaxInterpMs {
		interpMs = ei.cfg.MaxInterpMs
	}
	return ei.clock.ServerNowMs(now.UnixMilli()) - interpMs
}

func (ei *EntityInterpolator) evalTrackRawLocked(tr *entityTrack, renderMs float64) (x, y float32, state EntityState) {
	n := len(tr.frames)
	if n == 0 {
		return 0, 0, EntityState{}
	}
	if n == 1 {
		f := tr.frames[0]
		return f.X, f.Y, f
	}
	first := tr.frames[0]
	if renderMs <= float64(first.ServerTimeMs) {
		return first.X, first.Y, first
	}
	last := tr.frames[n-1]
	if renderMs < float64(last.ServerTimeMs) {
		// Find bracketing pair [a, b] where a.ServerTimeMs <= renderMs <= b.ServerTimeMs
		idx := n - 2
		for i := n - 2; i >= 0; i-- {
			if float64(tr.frames[i].ServerTimeMs) <= renderMs {
				idx = i
				break
			}
		}
		a := tr.frames[idx]
		b := tr.frames[idx+1]
		spanMs := float64(b.ServerTimeMs - a.ServerTimeMs)
		if spanMs <= 0.5 {
			return b.X, b.Y, b
		}
		u := float32((renderMs - float64(a.ServerTimeMs)) / spanMs)
		if u < 0 {
			u = 0
		} else if u > 1 {
			u = 1
		}
		dtSec := float32(spanMs / 1000.0)
		// Cubic Hermite basis functions: C1 continuous in both position & velocity!
		u2 := u * u
		u3 := u2 * u
		h00 := 2*u3 - 3*u2 + 1
		h10 := u3 - 2*u2 + u
		h01 := -2*u3 + 3*u2
		h11 := u3 - u2

		// Clamp tangent magnitudes to prevent overshoot across long idle gaps (> 250ms).
		tScale := dtSec
		if tScale > 0.20 {
			tScale = 0.20
		}
		hx := h00*a.X + h10*(a.VX*tScale) + h01*b.X + h11*(b.VX*tScale)
		hy := h00*a.Y + h10*(a.VY*tScale) + h01*b.Y + h11*(b.VY*tScale)

		out := b
		out.X = hx
		out.Y = hy
		out.VX = a.VX*(1-u) + b.VX*u
		out.VY = a.VY*(1-u) + b.VY*u
		out.Angle = lerpAngleRad(a.Angle, b.Angle, u)
		out.Moving = a.Moving || b.Moving || (out.VX*out.VX+out.VY*out.VY) > 2.0
		return hx, hy, out
	}

	// Render time is ahead of the newest packet: bounded dead-reckoning extrapolation!
	overMs := renderMs - float64(last.ServerTimeMs)
	if overMs > ei.cfg.MaxExtrapMs {
		overMs = ei.cfg.MaxExtrapMs
	}
	overSec := float32(overMs / 1000.0)
	// Gentle damping factor so extrapolated velocity tapers cleanly if peer stopped moving.
	damp := float32(math.Exp(-float64(overSec) * 3.5))
	effSec := overSec * (0.5 + 0.5*damp)
	ex := last.X + last.VX*effSec
	ey := last.Y + last.VY*effSec
	out := last
	out.X = ex
	out.Y = ey
	out.VX = last.VX * damp
	out.VY = last.VY * damp
	return ex, ey, out
}

// Sample evaluates all active remote entities at `now` (removing stale peers older than StaleTTL).
func (ei *EntityInterpolator) Sample(now time.Time) []EntityState {
	ei.mu.Lock()
	defer ei.mu.Unlock()

	renderMs := ei.targetRenderTimeMsLocked(now)
	nowSec := float64(now.UnixNano()) / 1e9
	out := make([]EntityState, 0, len(ei.tracks))

	for id, tr := range ei.tracks {
		if now.Sub(tr.lastRecvAt) > ei.cfg.StaleTTL || len(tr.frames) == 0 {
			delete(ei.tracks, id)
			continue
		}
		rx, ry, st := ei.evalTrackRawLocked(tr, renderMs)
		if tr.hasRendered && tr.lastSampleT > 0 {
			dt := float32(math.Max(0, math.Min(0.1, nowSec-tr.lastSampleT)))
			// Exponentially decay any dead-reckoning error offset with ~45ms time constant (~0 pop!).
			decay := float32(math.Exp(-float64(dt) * 22.0))
			tr.corrX *= decay
			tr.corrY *= decay
			if math.Abs(float64(tr.corrX)) < 0.0001 {
				tr.corrX = 0
			}
			if math.Abs(float64(tr.corrY)) < 0.0001 {
				tr.corrY = 0
			}
		}
		fx := rx + tr.corrX
		fy := ry + tr.corrY
		st.X = fx
		st.Y = fy
		tr.hasRendered = true
		tr.lastRenderX = fx
		tr.lastRenderY = fy
		tr.lastSampleT = nowSec
		out = append(out, st)
	}
	return out
}

func lerpAngleRad(a, b, t float32) float32 {
	diff := float64(b - a)
	for diff > math.Pi {
		diff -= 2 * math.Pi
	}
	for diff < -math.Pi {
		diff += 2 * math.Pi
	}
	return a + float32(diff)*t
}
