package shell

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/a2a"
	"agentlite/internal/theme"
)

func TestKoiPondModuleRegistrationActionsAndTamperGuard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	mod, ok := e.s.moduleRegistry().Lookup(koiPondModuleID)
	if !ok {
		t.Fatalf("expected built-in koi-pond module to be auto-registered")
	}
	if mod.Name != "金鱼池塘" || mod.SkillName != "koi-pond" || len(mod.Actions) != 5 {
		t.Fatalf("unexpected koi-pond module metadata: name=%q skill=%q actions=%d", mod.Name, mod.SkillName, len(mod.Actions))
	}

	// Verify tamper-proof sandbox blocks direct writes to modules_data/koi-pond/pond.json
	guarded := filepath.Join(e.s.mem.Root(), "modules_data", koiPondModuleID, "pond.json")
	if blocked, _ := e.s.CheckModuleTamperGuard("write", map[string]any{"path": guarded}); !blocked {
		t.Fatalf("expected CheckModuleTamperGuard to block direct write to %s", guarded)
	}

	// Verify native actions via ModuleController (module_control path)
	res, err := e.s.CallModuleAction(context.Background(), koiPondModuleID, "toggle_demo_fish", map[string]any{"count": 2})
	if err != nil || !res.OK {
		t.Fatalf("toggle_demo_fish failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), koiPondModuleID, "set_mood", map[string]any{"mood": "喝咖啡"})
	if err != nil || !res.OK {
		t.Fatalf("set_mood failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), koiPondModuleID, "send_bubble", map[string]any{"text": "下午茶点啥？"})
	if err != nil || !res.OK {
		t.Fatalf("send_bubble failed: %v %+v", err, res)
	}
	res, err = e.s.CallModuleAction(context.Background(), koiPondModuleID, "feed_pond", map[string]any{"count": 5})
	if err != nil || !res.OK {
		t.Fatalf("feed_pond failed: %v %+v", err, res)
	}
	listRes, err := e.s.CallModuleAction(context.Background(), koiPondModuleID, "list_fish", nil)
	if err != nil || !listRes.OK {
		t.Fatalf("list_fish failed: %v %+v", err, listRes)
	}
	if !strings.Contains(listRes.Message, "3 条鱼") {
		t.Fatalf("expected 3 fish (1 self + 2 demo), got %q", listRes.Message)
	}

	// Step swimming physics and confirm fish move smoothly within pond bounds
	st := e.s.koiPond()
	st.mu.Lock()
	x0, y0 := st.fish[0].X, st.fish[0].Y
	st.lastStepTime = time.Now().Add(-40 * time.Millisecond)
	st.mu.Unlock()
	st.stepPhysics(e.s, time.Now())
	st.mu.Lock()
	x1, y1 := st.fish[0].X, st.fish[0].Y
	st.mu.Unlock()
	if x0 == x1 && y0 == y1 {
		t.Fatalf("expected fish to swim during stepPhysics, stayed at (%v, %v)", x0, y0)
	}
}

func TestKoiPondLANBubbleBypassesInboxAndSpawnsPeerFish(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	beforeInbox := len(e.s.data.Inbox.List("", ""))

	// Simulate an incoming LAN A2A pond_bubble from a colleague on the LAN
	e.s.handleIncomingA2AMessage(a2a.Message{
		ID:          "lan-pond-1",
		FromAgentID: "peer-alice-mac",
		FromName:    "Alice 的小鱼",
		FromAddr:    "192.168.1.42:19820",
		Kind:        "pond_bubble",
		Subject:     "金鱼池塘气泡",
		Body:        "走，去楼下买冰美式！",
	})

	if got := len(e.s.data.Inbox.List("", "")); got != beforeInbox {
		t.Fatalf("pond_bubble must NOT clutter formal Inbox: before=%d after=%d", beforeInbox, got)
	}

	st := e.s.koiPond()
	st.mu.Lock()
	defer st.mu.Unlock()
	foundPeer := false
	for _, f := range st.fish {
		if f.ID == "peer-alice-mac" {
			foundPeer = true
			if f.BubbleText != "走，去楼下买冰美式！" {
				t.Fatalf("expected LAN peer fish bubble text, got %q", f.BubbleText)
			}
		}
	}
	if !foundPeer {
		t.Fatalf("expected LAN peer fish peer-alice-mac to spawn in pond")
	}
	if len(st.bubbles) == 0 {
		t.Fatalf("expected rising water bubbles spawned for LAN peer message")
	}
}

func TestKoiPondBoardPageAndFloatingCardTearOut(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// Open dedicated Board page via ModuleController
	if err := e.s.OpenModulePage(koiPondModuleID, koiPondPageID); err != nil {
		t.Fatalf("OpenModulePage: %v", err)
	}
	settle(ct)
	txt := collectText(ct)
	for _, want := range []string{"金鱼池塘", "↗ 弹出池塘卡片", "扫描局域网", "撒鱼食", "吐气泡"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("expected %q on Koi Pond Board page, got:\n%s", want, txt)
		}
	}

	// Verify module page is registered in SurfaceCatalog and tears out into a floating card!
	spec, ok := e.s.LookupSurface(koiPondSurfaceID)
	if !ok || spec.Title != "金鱼池塘" {
		t.Fatalf("expected %q in SurfaceCatalog, got ok=%v spec=%+v", koiPondSurfaceID, ok, spec)
	}
	if _, err := e.s.TearOutSurface(koiPondSurfaceID); err != nil {
		t.Fatalf("TearOutSurface(%q): %v", koiPondSurfaceID, err)
	}
	if !e.s.IsSurfaceTornOut(koiPondSurfaceID) {
		t.Fatalf("expected koi pond surface to be torn out as a floating desktop card")
	}
	if err := e.s.DockSurfaceToBoard(koiPondSurfaceID); err != nil {
		t.Fatalf("DockSurfaceToBoard(%q): %v", koiPondSurfaceID, err)
	}
	if e.s.console.view != cViewModulePage || e.s.console.activeModuleID != koiPondModuleID {
		t.Fatalf("expected docking back to open koi-pond Board page, got view=%q mod=%q", e.s.console.view, e.s.console.activeModuleID)
	}
}
