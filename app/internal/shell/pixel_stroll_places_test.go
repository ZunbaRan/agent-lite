package shell

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/theme"
)

func TestPixelStrollTavernChatUI(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	env, board := newConsoleViewsTestEnv(t)
	if err := env.s.OpenModulePage(pixelStrollModuleID, pixelStrollPageID); err != nil {
		t.Fatal(err)
	}
	state := env.s.pixelStroll()
	eng := state.eng
	eng.setVillagerAI(false)
	settle(board)
	click := func(label string) {
		t.Helper()
		if err := board.Click(label); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		settle(board)
	}
	click("🍻 酒馆")
	if eng.scene != "tavern" {
		t.Fatal("travel failed")
	}
	click("找人聊聊")
	for range 150 {
		eng.step(1.0/60, 0, 0)
	}
	env.s.pixelStrollInvalidate()
	settle(board)
	click("给阿棠发私信")
	board.Type("苹果气泡饮来一杯")
	board.Key(0, ui.KeyEnter)
	settle(board)
	if !strings.Contains(strings.Join(eng.resident("npc-tang").memory, " "), "苹果气泡饮来一杯") || strings.Contains(env.s.buildSelfPlayerWire(state).Bubble, "来一杯") {
		t.Fatal("private message was lost or made public")
	}
	click("告别")
	click("掷骰子")
	for range 200 {
		eng.step(1.0/60, 0, 0)
	}
	wire := env.s.buildSelfPlayerWire(state)
	if len(wire.Effect) != 5 || !strings.HasPrefix(wire.Effect, "dice") || !strings.Contains(wire.Bubble, wire.Effect[4:]) {
		t.Fatalf("wrong dice feedback: %+v", wire)
	}
	click("推门出去")
	if eng.scene != "" || eng.selected != "" || eng.activeEffect() != "" {
		t.Fatal("room state survived exit")
	}
}

func TestPixelStrollRoomDice(t *testing.T) {
	host, guest := newEnv(t).s, newEnv(t).s
	town := host.pixelStroll()
	visitor := guest.pixelStroll()
	address, err := host.pixelStrollStartHost("after hours")
	if err != nil {
		t.Fatal(err)
	}
	defer host.pixelStrollLeaveRoom()
	if _, err = guest.pixelStrollJoinHost(address); err != nil {
		t.Fatal(err)
	}
	defer guest.pixelStrollLeaveRoom()
	town.mu.Lock()
	town.eng.travel("tavern")
	town.eng.useStop("dice")
	face := town.eng.activeEffect()
	town.mu.Unlock()
	visitor.mu.Lock()
	visitor.eng.travel("tavern")
	visitor.mu.Unlock()
	wait := func(visible bool) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			visitor.mu.Lock()
			players := visitor.eng.remotePlayers
			seen := len(players) == 1 && players[0].Effect == face
			empty := len(players) == 0
			visitor.mu.Unlock()
			if visible && seen || !visible && empty {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("expected dice visible=%t", visible)
	}
	wait(true)
	town.mu.Lock()
	town.eng.travel("exit")
	town.mu.Unlock()
	wait(false)
}

func TestPixelStrollNorthernTrail(t *testing.T) {
	eng := newPixelStrollEngine()
	eng.setVillagerAI(false)
	for _, phase := range []float32{0.23, 0.75} {
		eng.dayPhase = phase
		eng.ripples = []psWaterRipple{{wx: 1800, wy: 2, maxR: 24, maxAge: 1, age: 0.5}}
		for _, left := range []float32{0, 680, 1440} {
			eng.camX, eng.camY = left, -186
			eng.render()
			if eng.fb.Pix[3] != 255 || eng.fb.Pix[4*(psViewW*180-1)+3] != 255 {
				t.Fatal("transparent skyline")
			}
		}
	}
}

func TestPixelStrollWalkThroughTown(t *testing.T) {
	eng := newPixelStrollEngine()
	eng.setVillagerAI(false)
	follow := func() {
		for range 1200 {
			eng.step(1.0/60, 0, 0)
			if !eng.hasTarget && len(eng.trip) == 0 {
				break
			}
		}
	}
	for _, gate := range psStops {
		if gate.scene != "" {
			continue
		}
		eng.travel("plaza")
		eng.visitAt(gate.x, gate.y-20)
		follow()
		if eng.scene != gate.id {
			t.Errorf("cannot walk from plaza into %s: %v,%v target %v,%v", gate.id, eng.playerX, eng.playerY, eng.targetX, eng.targetY)
			continue
		}
		eng.render()
		for _, stop := range psStops {
			if stop.scene != gate.id || stop.id == "exit" {
				continue
			}
			eng.approach(stop.id, stop.x, stop.y+17)
			follow()
			if eng.effect != stop.id || eng.effectTTL <= 0 {
				t.Errorf("missed stop %s, got %s at %.1f %.1f", stop.id, eng.effect, eng.playerX, eng.playerY)
			}
		}
		for _, resident := range eng.npcs {
			if resident.scene != gate.id {
				continue
			}
			eng.visitAt(resident.wx, resident.wy-17)
			follow()
			if eng.selected != resident.id {
				t.Errorf("cannot talk to %s", resident.id)
			}
			eng.closeDialogue()
		}
		if !eng.travel("exit") || eng.scene != "" || !eng.canWalk(eng.playerX, eng.playerY) {
			t.Fatal("failed to return to walkable point")
		}
	}
}

func TestPixelStrollPrivateMessagesAndScenes(t *testing.T) {
	env := newEnv(t)
	state := env.s.pixelStroll()
	eng := state.eng
	eng.travel("tavern")
	resident := eng.resident("npc-tang")
	prompts := make(chan string, 2)
	env.s.wikiLLM = func(ctx context.Context, system, input string, tokens int) (string, error) {
		prompts <- system + input
		return "我给你留一杯。", nil
	}
	for _, line := range []string{"私密苹果", "那明天呢？"} {
		state.mu.Lock()
		eng.queueDialogue(resident, line)
		trigger := eng.pendingAITriggers[0]
		eng.pendingAITriggers = nil
		state.mu.Unlock()
		env.s.dispatchPixelStrollAINPCDialogue(state, trigger)
		select {
		case prompt := <-prompts:
			if !strings.Contains(prompt, "私密苹果") || !strings.Contains(prompt, resident.persona) {
				t.Fatal("lost history or identity")
			}
		case <-time.After(time.Second):
			t.Fatal("no model request")
		}
		for deadline := time.Now().Add(time.Second); ; {
			state.mu.Lock()
			pending := resident.aiPending
			state.mu.Unlock()
			if !pending {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("reply timed out")
			}
			time.Sleep(time.Millisecond)
		}
	}
	if len(eng.resident("npc-mu").memory) != 0 {
		t.Fatal("dialogue leaked to another resident")
	}
	wire := env.s.buildSelfPlayerWire(state)
	if wire.Bubble != "" || wire.Scene != "tavern" {
		t.Fatalf("private text in public player state: %+v", wire)
	}
	eng.syncRemotePlayers([]psPlayerWire{{ID: "a", Scene: "ridge"}, {ID: "b", Scene: "tavern", Effect: "ale"}}, "self")
	if len(eng.remotePlayers) != 1 || eng.remotePlayers[0].Effect != "ale" {
		t.Fatal("remote player crossed scenes")
	}
	state.persistLocked(env.s)
	data, err := os.ReadFile(pixelStrollStorePath(env.s))
	var saved pixelStrollPersisted
	if err != nil || json.Unmarshal(data, &saved) != nil || !eng.canWalk(saved.PlayerX, saved.PlayerY) || saved.PlayerX < 1200 || strings.Contains(string(data), "私密苹果") {
		t.Fatal("invalid town return or private dialogue persisted")
	}
	eng.setVillagerAI(false)
	eng.queueDialogue(resident, "离线测试")
	if resident.aiPending || resident.bubble == "" || len(eng.pendingAITriggers) > 0 {
		t.Fatal("offline dialogue failed")
	}
}
