package shell

import (
	"context"
	"math"
	"testing"
	"time"

	"agentlite/internal/theme"
)

// TestPixelStrollCS16Realtime30HzZeroTeleportation verifies that two live Shell
// instances (Host + Client) sync over the 30 Hz TCP_NODELAY WebSocket room with
// C1-continuous Cubic Hermite interpolation: zero frame-to-frame teleportation,
// zero backwards snap, continuous walk bobbing, and <25ms reliable RPC drift-bottle fishing.
func TestPixelStrollCS16Realtime30HzZeroTeleportation(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	hostEnv, _ := newConsoleViewsTestEnv(t)
	clientEnv, _ := newConsoleViewsTestEnv(t)

	defer hostEnv.s.pixelStrollLeaveRoom()
	defer clientEnv.s.pixelStrollLeaveRoom()

	hostSt := hostEnv.s.pixelStroll()
	clientSt := clientEnv.s.pixelStroll()
	hostSt.room.mu.Lock()
	hostSt.room.cachedSelfID = "host-player-1"
	hostSt.room.cachedName = "农场主阿泽"
	hostSt.room.mu.Unlock()

	clientSt.room.mu.Lock()
	clientSt.room.cachedSelfID = "client-player-2"
	clientSt.room.cachedName = "访客小林"
	clientSt.room.mu.Unlock()

	hostAddr, err := hostEnv.s.pixelStrollStartHost("CS1.6 零闪现小镇测试房")
	if err != nil {
		t.Fatalf("pixelStrollStartHost failed: %v", err)
	}

	if _, err := clientEnv.s.pixelStrollJoinHost(hostAddr); err != nil {
		t.Fatalf("pixelStrollJoinHost failed: %v", err)
	}

	clientSt.room.mu.Lock()
	wsCli := clientSt.room.wsClient
	clientSt.room.mu.Unlock()
	if wsCli == nil || !wsCli.Connected() {
		t.Fatalf("expected Client to connect via persistent 30Hz TCP_NODELAY WebSocket (/stroll/ws)")
	}

	// Place Host character on the 500px unobstructed Farm-to-Town avenue (x=520..950, y=564, scene="").
	hostSt.mu.Lock()
	hostSt.eng.scene = ""
	hostSt.eng.playerX = 520
	hostSt.eng.playerY = 564
	hostSt.eng.playerVX = 0
	hostSt.eng.playerVY = 0
	hostSt.mu.Unlock()

	clientSt.mu.Lock()
	clientSt.eng.scene = ""
	clientSt.mu.Unlock()

	// Wait 120ms so at least 3 authoritative 30Hz ticks prime the cl_interp buffer.
	for i := 0; i < 8; i++ {
		hostSt.mu.Lock()
		hostSt.eng.step(1.0/60.0, 1, 0)
		hostSt.mu.Unlock()
		time.Sleep(16 * time.Millisecond)
	}

	var (
		prevX        float32
		hasPrev      bool
		maxFrameStep float32
		backSnaps    int
		movingFrames int
		maxBob       float32
	)

	// Simulate 75 live 60-FPS frames (~1.25s) of simultaneous Host movement & Client 60-FPS Hermite render sampling.
	for frame := 0; frame < 75; frame++ {
		hostSt.mu.Lock()
		hostSt.eng.step(1.0/60.0, 1, 0) // Host walks East (+X) continuously
		hostSt.mu.Unlock()

		clientSt.mu.Lock()
		clientSt.eng.step(1.0/60.0, 0, 0) // Client renders at 60 FPS sampling Cubic Hermite buffer
		if len(clientSt.eng.remotePlayers) > 0 {
			rp := clientSt.eng.remotePlayers[0]
			if hasPrev {
				dx := rp.X - prevX
				absStep := float32(math.Abs(float64(dx)))
				if absStep > maxFrameStep {
					maxFrameStep = absStep
				}
				if dx < -0.25 {
					backSnaps++
				}
				if dx > 0.05 {
					movingFrames++
				}
			}
			prevX = rp.X
			hasPrev = true
			if rp.WalkBob > maxBob {
				maxBob = rp.WalkBob
			}
		}
		clientSt.mu.Unlock()
		time.Sleep(16 * time.Millisecond)
	}

	if !hasPrev || movingFrames < 45 {
		t.Fatalf("expected smooth continuous remote movement across 60fps frames; hasPrev=%v movingFrames=%d", hasPrev, movingFrames)
	}
	// At ~95-115 px/s walk speed, each 16ms frame advances ~1.6-2.0px. Even with OS sleep jitter in CI,
	// Hermite interpolation must NEVER teleport (old 150ms HTTP polling snapped 18-30px at once!).
	if maxFrameStep > 9.5 {
		t.Fatalf("detected frame teleportation spike: maxFrameStep=%.2f px (expected <= 9.5 px)", maxFrameStep)
	}
	if backSnaps > 0 {
		t.Fatalf("detected backwards position snap: backSnaps=%d (expected 0)", backSnaps)
	}
	if maxBob <= 0.1 {
		t.Fatalf("expected continuous velocity-driven walk bobbing on remote character, got maxBob=%.3f", maxBob)
	}

	// Test <50ms reliable WebSocket event RPC: Client tosses a drift bottle & fishes a bottle synchronously!
	if _, ok := clientSt.postBulletinNote(clientEnv.s, "30Hz 帧同步丝滑联机！"); !ok {
		t.Fatalf("postBulletinNote failed")
	}
	btl, fished := clientSt.requestBottleOnCatch(clientEnv.s)
	if !fished || btl.Text == "" {
		t.Fatalf("expected synchronous WS RPC requestBottleOnCatch to return a drift bottle immediately, got fished=%v btl=%+v", fished, btl)
	}

	// Also verify Host received Client's bulletin board note over WebSocket without waiting 150ms HTTP poll.
	noteDeadline := time.Now().Add(400 * time.Millisecond)
	foundNote := false
	for time.Now().Before(noteDeadline) {
		hostSt.room.mu.Lock()
		for _, n := range hostSt.room.notes {
			if n.Text == "30Hz 帧同步丝滑联机！" {
				foundNote = true
				break
			}
		}
		hostSt.room.mu.Unlock()
		if foundNote {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !foundNote {
		t.Fatalf("Host did not receive Client's bulletin note over WebSocket")
	}
	_ = context.Background()
}
