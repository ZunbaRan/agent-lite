package lanhub

import (
	"context"
	"encoding/json"
	"math"
	"testing"
	"time"
)

func TestEntityInterpolatorZeroTeleportUnderJitterAndOutOfOrder(t *testing.T) {
	clock := &ClockSync{}
	baseMs := int64(1_000_000)
	clock.ObserveSample(baseMs, baseMs, baseMs+2) // ~2ms LAN RTT, 0 offset

	interp := NewEntityInterpolator(DefaultGameInterpolatorConfig(), clock)

	// Simulate a remote player walking steadily at 120 px/sec in X and 60 px/sec in Y (30 Hz ticks = 33.33ms).
	// Inject realistic Wi-Fi jitter (up to +45ms delay) and an out-of-order stale packet!
	const vx, vy = float32(120.0), float32(60.0)
	baseWall := time.UnixMilli(baseMs)

	// Pre-seed first 4 ticks (0ms, 33ms, 67ms, 100ms)
	for seq := uint64(1); seq <= 4; seq++ {
		tMs := baseMs + int64(seq-1)*33
		dtSec := float32(tMs-baseMs) / 1000.0
		interp.IngestBatch([]EntityState{{
			ID:           "peer-1",
			Name:         "小林",
			Scene:        "town",
			Seq:          seq,
			ServerTimeMs: tMs,
			X:            100 + vx*dtSec,
			Y:            200 + vy*dtSec,
			VX:           vx,
			VY:           vy,
			Moving:       true,
		}}, "self", baseWall.Add(time.Duration(tMs-baseMs)*time.Millisecond))
	}

	// Sample at 120 FPS (every 8.33ms) from t=90ms to t=450ms while feeding jittered 30Hz packets
	// AND injecting an out-of-order old packet (seq=3) mid-walk!
	nextTickSeq := uint64(5)
	jitterScheduleMs := map[uint64]int64{
		6: 38, // delayed by 38ms -> triggers dead-reckoning then smooth error-decay blend!
		9: 48, // delayed by 48ms
	}

	var prevX, prevY float32
	hasPrev := false
	for frame := 0; frame < 44; frame++ {
		nowMs := baseMs + 90 + int64(frame*8)
		now := time.UnixMilli(nowMs)

		// Deliver any server ticks whose (tickTime + jitter) <= nowMs
		for {
			tickServerMs := baseMs + int64(nextTickSeq-1)*33
			arrivalMs := tickServerMs + jitterScheduleMs[nextTickSeq]
			if arrivalMs > nowMs {
				break
			}
			dtSec := float32(tickServerMs-baseMs) / 1000.0
			interp.IngestBatch([]EntityState{{
				ID:           "peer-1",
				Name:         "小林",
				Scene:        "town",
				Seq:          nextTickSeq,
				ServerTimeMs: tickServerMs,
				X:            100 + vx*dtSec,
				Y:            200 + vy*dtSec,
				VX:           vx,
				VY:           vy,
				Moving:       true,
			}}, "self", now)

			// Inject an out-of-order stale packet right after seq 7!
			if nextTickSeq == 7 {
				interp.IngestBatch([]EntityState{{
					ID:           "peer-1",
					Scene:        "town",
					Seq:          3,
					ServerTimeMs: baseMs + 66,
					X:            100, // stale old coordinate!
					Y:            200,
				}}, "self", now)
			}
			nextTickSeq++
		}

		sampled := interp.Sample(now)
		if len(sampled) != 1 {
			t.Fatalf("frame %d: expected 1 sampled entity, got %d", frame, len(sampled))
		}
		cur := sampled[0]
		if hasPrev {
			dx := cur.X - prevX
			dy := cur.Y - prevY
			stepDist := math.Hypot(float64(dx), float64(dy))
			// Expected 8ms step at hypot(120, 60)=134.16 px/s is ~1.07px.
			// Must NEVER move backwards (dx < -0.05) and NEVER snap/teleport (> 3.5px in 8ms)!
			if dx < -0.05 || dy < -0.05 {
				t.Fatalf("frame %d: backward snap detected! prev=(%.2f,%.2f) cur=(%.2f,%.2f)", frame, prevX, prevY, cur.X, cur.Y)
			}
			if stepDist > 3.5 {
				t.Fatalf("frame %d: teleport jump detected! stepDist=%.2fpx in 8ms (prev=%.2f,%.2f -> cur=%.2f,%.2f)", frame, stepDist, prevX, prevY, cur.X, cur.Y)
			}
		}
		prevX, prevY = cur.X, cur.Y
		hasPrev = true
	}

	// Verify explicit scene transition snaps immediately to the new indoor room coordinates.
	sceneTime := baseMs + 600
	interp.IngestBatch([]EntityState{{
		ID:           "peer-1",
		Scene:        "tavern",
		Seq:          99,
		ServerTimeMs: sceneTime,
		X:            40,
		Y:            50,
	}}, "self", time.UnixMilli(sceneTime+80))
	afterScene := interp.Sample(time.UnixMilli(sceneTime + 80))
	if len(afterScene) != 1 || afterScene[0].Scene != "tavern" || afterScene[0].X != 40 || afterScene[0].Y != 50 {
		t.Fatalf("expected clean scene transition snap to tavern (40,50), got %+v", afterScene)
	}
}

func TestStrictLANOnlyExcludesTailscaleAndFakeIP(t *testing.T) {
	if !IsTailscaleOrCGNATURL("http://100.93.114.5:7890") {
		t.Fatal("expected Tailscale CGNAT IP URL to be rejected")
	}
	if !IsTailscaleOrCGNATURL("http://198.18.0.1:7890") {
		t.Fatal("expected Fake-IP TUN 198.18.0.1 URL to be rejected")
	}
	if !IsTailscaleOrCGNATURL("https://dev-box.tail12345.ts.net:7890") {
		t.Fatal("expected *.ts.net URL to be rejected")
	}
	if IsTailscaleOrCGNATURL("http://10.10.10.44:7890") {
		t.Fatal("expected RFC1918 LAN IP URL to be allowed")
	}
	if IsTailscaleOrCGNATURL("http://192.168.31.146:7890") {
		t.Fatal("expected 192.168 LAN IP URL to be allowed")
	}
	for _, ip := range DetectLANIPv4s() {
		if IsTailscaleOrCGNATURL("http://" + ip + ":7890") {
			t.Fatalf("DetectLANIPv4s leaked virtual/CGNAT IP: %s", ip)
		}
	}
}

func TestHubRealtimeGameTicksCursorsAndAgentTrajectories(t *testing.T) {
	hub := NewHub()
	defer hub.Close()

	eventGotCh := make(chan RoomEvent, 4)
	rm, err := hub.CreateRoom(RoomSpec{
		RoomID:      "test-room",
		ModuleID:    "pixel-stroll",
		Kind:        "game",
		Name:        "测试鹈鹕镇",
		HostID:      "host-1",
		HostName:    "房主阿泽",
		TickHz:      30,
		DefaultRole: "player",
		BuildHostWorld: func() (map[string]any, *EntityState) {
			return map[string]any{"weather": "breeze"}, &EntityState{
				ID:     "host-1",
				Name:   "房主阿泽",
				Scene:  "town",
				X:      320,
				Y:      480,
				VX:     45,
				Moving: true,
			}
		},
		OnRoomEvent: func(peer Participant, ev RoomEvent) map[string]any {
			eventGotCh <- ev
			return map[string]any{"bottle_text": "你好，远方的朋友！"}
		},
	}, true)
	if err != nil {
		t.Fatalf("CreateRoom: %v", err)
	}

	sum := rm.Summary()
	if sum.WSURL == "" {
		t.Fatalf("expected non-empty WSURL in summary: %+v", sum)
	}

	// Connect native Go RoomClient #1 (game player)
	worldCh := make(chan string, 4)
	rc, err := DialRoomClient(RoomClientConfig{
		WSURL:   sum.WSURL,
		PeerID:  "client-1",
		Name:    "访客小林",
		TickCfg: DefaultGameInterpolatorConfig(),
		OnWorld: func(w map[string]any) {
			if s, ok := w["weather"].(string); ok {
				select {
				case worldCh <- s:
				default:
				}
			}
		},
	})
	if err != nil {
		t.Fatalf("DialRoomClient: %v", err)
	}
	defer rc.Close()

	rc.SendEntity(EntityState{
		Scene:  "town",
		X:      150,
		Y:      210,
		VX:     80,
		Moving: true,
	})

	select {
	case w := <-worldCh:
		if w != "breeze" {
			t.Fatalf("unexpected world weather: %q", w)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for 30Hz game tick world frame")
	}

	// Verify CallEvent request/ack round-trip over persistent WebSocket
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	rep, err := rc.CallEvent(ctx, RoomEvent{Kind: "bottle_fish", Scene: "town"})
	if err != nil {
		t.Fatalf("CallEvent: %v", err)
	}
	if rep["bottle_text"] != "你好，远方的朋友！" {
		t.Fatalf("unexpected CallEvent reply: %+v", rep)
	}

	// Connect raw WebSocket client #2 to verify multiplayer cursor relay & Agent trajectory broadcast!
	ws2, err := DialWS(ctx, sum.WSURL+"&peer_id=browser-2&name=设计师小周", nil)
	if err != nil {
		t.Fatalf("DialWS(browser-2): %v", err)
	}
	defer ws2.Close()

	// Emit an AI Agent collaborative action trajectory from the host!
	rm.EmitAgentActivity(AgentTrajectoryEvent{
		ActorID:     "agent:host",
		ActorName:   "✦ Agent Lite",
		Phase:       "act",
		ActionKind:  "comment_reply",
		TargetKey:   "board:OptionA-Editorial.dc.html",
		TargetLabel: "OptionA-Editorial.dc.html",
		Summary:     "添加了批注回复 #1 并更新主按钮圆角",
		NormX:       0.42,
		NormY:       0.35,
	})

	deadline := time.Now().Add(2 * time.Second)
	foundAgentAct := false
	for time.Now().Before(deadline) {
		raw, rerr := ws2.ReadMessage()
		if rerr != nil {
			t.Fatalf("ws2.ReadMessage: %v", rerr)
		}
		var msg struct {
			Type     string               `json:"type"`
			Activity AgentTrajectoryEvent `json:"activity"`
		}
		if json.Unmarshal(raw, &msg) == nil && msg.Type == "agent_act" {
			if msg.Activity.ActorName == "✦ Agent Lite" && msg.Activity.ActionKind == "comment_reply" {
				foundAgentAct = true
				break
			}
		}
	}
	if !foundAgentAct {
		t.Fatal("did not receive broadcast agent_act trajectory frame on browser-2 WebSocket")
	}
}
