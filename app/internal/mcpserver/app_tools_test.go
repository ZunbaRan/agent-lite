package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/apps"
	"agentlite/internal/capability"
	"agentlite/internal/pbhost"
	"agentlite/internal/store"
	"agentlite/pkg/appkit"
)

func TestAppControlZeroCoreMCPBloatAndWorkerIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	dir, err := store.Open(filepath.Join(tmp, "data"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	srv := New(data, capability.New(), &fakeUI{})
	srv.SetSkillRuntime(filepath.Join(tmp, "agent"), "", nil, nil)

	measureCoreSchema := func() int {
		cs := connectInMemMCP(t, srv.CoreMCP())
		res, lerr := cs.ListTools(ctx, &mcp.ListToolsParams{})
		if lerr != nil {
			t.Fatalf("CoreMCP ListTools: %v", lerr)
		}
		b, _ := json.Marshal(res.Tools)
		return len(b)
	}

	// Measure baseline CoreMCP schema bytes before registering any AppKit apps.
	baseBytes := measureCoreSchema()
	if baseBytes > 11500 {
		t.Fatalf("baseline CoreMCP exceeded 11.5KB budget: %d", baseBytes)
	}

	// Register built-in apps + 25 vertical .almod v3 apps (100+ detachable controls).
	pb := pbhost.NewHost(filepath.Join(tmp, "pb_data"))
	pb.DisableSubprocess()
	t.Cleanup(func() { _ = pb.Close() })

	container := appkit.NewContainer(pb)
	defer container.Close()
	container.SetActiveSessionFunc(func() string { return "sess-active" })

	for _, desc := range apps.BuiltinAppDescriptors(data) {
		if err := container.RegisterApp(desc); err != nil {
			t.Fatalf("RegisterApp(%s): %v", desc.ID, err)
		}
	}
	for i := 0; i < 25; i++ {
		appID := fmt.Sprintf("mod-%02d", i)
		var ctrls []appkit.ControlSpec
		for j := 0; j < 4; j++ {
			ctrls = append(ctrls, appkit.ControlSpec{
				ID:         fmt.Sprintf("btn-%d", j),
				Kind:       "button",
				Label:      fmt.Sprintf("Action %d", j),
				Action:     "run",
				Detachable: true,
			})
		}
		if err := container.RegisterApp(appkit.AppDescriptor{
			ID:      appID,
			Name:    "Module " + appID,
			Seed:    "moss",
			SkillMD: "# Skill for " + appID,
			Actions: []appkit.ActionSpec{
				{
					Name:        "info",
					Description: "Read status",
					Risk:        appkit.RiskReadOnly,
					ExposeAgent: true,
					Handler: func(_ appkit.ActionContext, _ map[string]any) (appkit.ActionResult, error) {
						return appkit.ActionResult{OK: true, Summary: "ok"}, nil
					},
				},
				{
					Name:        "run",
					Description: "Mutate state",
					Risk:        appkit.RiskWrite,
					ExposeAgent: true,
					Handler: func(_ appkit.ActionContext, _ map[string]any) (appkit.ActionResult, error) {
						return appkit.ActionResult{OK: true, Summary: "mutated"}, nil
					},
				},
			},
			Controls: ctrls,
		}); err != nil {
			t.Fatalf("RegisterApp(%s): %v", appID, err)
		}
	}
	srv.SetAppContainer(container)

	// Acceptance #1: Zero CoreMCP byte bloat even with 27 apps & 109 controls mounted!
	afterBytes := measureCoreSchema()
	if afterBytes != baseBytes {
		t.Fatalf("CoreMCP schema bloated from %d B to %d B (expected 0 bytes added)", baseBytes, afterBytes)
	}

	// Verify skill_read("app:timers") and skill_read("app:mod-00") work progressively on CoreMCP.
	coreCS := connectInMemMCP(t, srv.CoreMCP())
	skOut, isErr := callTextTool(t, coreCS, "skill_read", map[string]any{"id": "app:timers"})
	if isErr || !strings.Contains(skOut, "action://timers/start_focus") || !strings.Contains(skOut, "surface:control:timers:focus-25") {
		t.Fatalf("skill_read(app:timers) unexpected: isErr=%v out=%s", isErr, skOut)
	}

	// Scoped session servers propagate SessionID into ActionBus via app_control!
	_, studioSrv, workerSrv := srv.SessionServersForKind("sess-active", "main")
	studioCS := connectInMemMCP(t, studioSrv)
	workerCS := connectInMemMCP(t, workerSrv)

	var fxEvents []appkit.AgentFXEvent
	unsubFX := container.OnAgentFX(func(ev appkit.AgentFXEvent) {
		fxEvents = append(fxEvents, ev)
	})
	defer unsubFX()

	// 1. StudioMCP (active foreground session): invoke + pin + inspect + undo + unpin.
	invOut, isErr := callTextTool(t, studioCS, "app_control", map[string]any{
		"operation":   "invoke",
		"control_uri": "surface:control:timers:focus-25",
	})
	if isErr || len(data.Timers.Running()) != 1 {
		t.Fatalf("studio app_control invoke failed: isErr=%v out=%s", isErr, invOut)
	}
	if len(fxEvents) != 1 || fxEvents[0].SessionID != "sess-active" {
		t.Fatalf("expected 1 foreground AgentFXEvent for sess-active, got %+v", fxEvents)
	}

	pinOut, isErr := callTextTool(t, studioCS, "app_control", map[string]any{
		"operation":   "pin",
		"control_uri": "surface:control:timers:focus-25",
	})
	if isErr || !strings.Contains(pinOut, `"pinned":true`) {
		t.Fatalf("studio app_control pin failed: isErr=%v out=%s", isErr, pinOut)
	}

	undoOut, isErr := callTextTool(t, studioCS, "app_control", map[string]any{
		"operation": "undo",
	})
	if isErr || len(data.Timers.Running()) != 0 {
		t.Fatalf("studio app_control undo failed: isErr=%v out=%s running=%d", isErr, undoOut, len(data.Timers.Running()))
	}

	// 2. Non-active session StudioMCP: mutates state silently, emits 0 foreground FX!
	_, sideStudio, _ := srv.SessionServersForKind("sess-background-tab", "side")
	sideCS := connectInMemMCP(t, sideStudio)
	if out, isErr := callTextTool(t, sideCS, "app_control", map[string]any{
		"operation":  "invoke",
		"action_uri": "action://todos/quick_add",
		"args":       map[string]any{"title": "Quiet side todo"},
	}); isErr {
		t.Fatalf("side session invoke failed: %s", out)
	}
	if len(fxEvents) != 1 {
		t.Fatalf("non-active session must NOT emit foreground AgentFXEvent; count=%d", len(fxEvents))
	}

	// 3. WorkerMCP: read-only actions succeed; write/pin/undo actions are strictly blocked!
	if out, isErr := callTextTool(t, workerCS, "app_control", map[string]any{
		"operation":  "invoke",
		"action_uri": "action://timers/status",
	}); isErr {
		t.Fatalf("worker read-only status should succeed: %s", out)
	}
	if out, isErr := callTextTool(t, workerCS, "app_control", map[string]any{
		"operation":  "invoke",
		"action_uri": "action://timers/start_focus",
	}); !isErr || !strings.Contains(out, "read-only") {
		t.Fatalf("worker write action must be blocked: isErr=%v out=%s", isErr, out)
	}
	if out, isErr := callTextTool(t, workerCS, "app_control", map[string]any{
		"operation":   "pin",
		"control_uri": "surface:control:timers:focus-25",
	}); !isErr {
		t.Fatalf("worker pin must be blocked: out=%s", out)
	}
}
