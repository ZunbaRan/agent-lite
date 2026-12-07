package shell

import (
	"context"
	"testing"

	"github.com/egoist/mygo/ui"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/bus"
	"agentlite/internal/capability"
	"agentlite/internal/mcpserver"
	"agentlite/internal/pbhost"
	"agentlite/internal/store"
)

func TestL2SelfBuiltAppEndToEndLifecycle(t *testing.T) {
	baseDir := t.TempDir()
	dir, err := store.Open(baseDir + "/data")
	if err != nil {
		t.Fatal(err)
	}
	data, err := apps.Open(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := capability.New()
	pluginsDir := baseDir + "/plugins"
	pb := pbhost.NewHost(baseDir + "/pb_data")
	t.Cleanup(func() { _ = pb.Close() })

	s, err := New(Options{
		Data: data, Registry: reg, Bus: bus.New(), Backend: agent.NewFake(),
		Dir: dir, PluginsDir: pluginsDir, PB: pb, HasKey: true, PiOK: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Connect an in-memory MCP client to exercise the exact agent tool flow.
	srv := mcpserver.New(data, reg, s.UI())
	srv.SetPluginRuntime(pluginsDir, pb, func() {
		s.plugins.Reload()
	})
	ct, st := gomcp.NewInMemoryTransports()
	if _, err := srv.MCP().Connect(context.Background(), st, nil); err != nil {
		t.Fatal(err)
	}
	client := gomcp.NewClient(&gomcp.Implementation{Name: "test", Version: "1.0"}, nil)
	cs, err := client.Connect(context.Background(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	// 1. Agent calls plugin_create with the "ledger" golden template.
	callDone := make(chan error, 1)
	go func() {
		res, err := cs.CallTool(context.Background(), &gomcp.CallToolParams{
			Name:      "plugin_create",
			Arguments: map[string]any{"template": "ledger"},
		})
		if err == nil && res.IsError {
			t.Errorf("plugin_create returned tool error: %+v", res.Content)
		}
		callDone <- err
	}()
	// Pump shell's queued onMain call (OpenFragment from MCP handler).
	for {
		s.runQueued()
		select {
		case err := <-callDone:
			if err != nil {
				t.Fatalf("plugin_create: %v", err)
			}
			goto created
		default:
		}
	}
created:
	s.runQueued()

	// 2. Verify ledger:main fragment popped open immediately with live seed KPIs (¥136 / 2).
	s.setLanguage(LangEN)
	lf := s.frags.byID("ledger:main")
	if lf == nil {
		t.Fatalf("expected ledger:main card to open automatically")
	}
	lt := ui.NewTester(lf.view, 360, 560)
	settle(lt)
	for _, want := range []string{"Quick Ledger", "¥136", "Specialty Coffee", "DeepSeek API Top-up", "Board"} {
		if !lt.HasText(want) {
			t.Errorf("L2 card missing %q; texts=%q", want, lt.Texts())
		}
	}

	// 3. Add a new expense inline -> live KPIs recalculate immediately (136 + 84 = ¥220).
	if err := lt.Click("Quick add title"); err != nil {
		t.Fatalf("focus quick add title: %v", err)
	}
	lt.Type("Team Lunch")
	if err := lt.Click("Quick add amount"); err != nil {
		t.Fatalf("focus quick add amount: %v", err)
	}
	lt.Type("84")
	lt.Frame()
	if err := lt.Click("+"); err != nil {
		t.Fatalf("click +: %v", err)
	}
	lt.Frame()
	if !lt.HasText("Team Lunch") || !lt.HasText("¥220") {
		t.Errorf("expected Team Lunch and updated total ¥220; texts=%q", lt.Texts())
	}

	// 4. Click Team Lunch -> horizontal Master-Detail L2 sidecar opens with schema fields.
	if err := lt.Click("Team Lunch"); err != nil {
		t.Fatalf("click Team Lunch row: %v", err)
	}
	lt.Frame()
	if kind, _, _ := s.SidecarOpen(); kind != "l2" {
		t.Fatalf("expected L2 sidecar open, got %q", kind)
	}
	sct := ui.NewTester(s.sidecarView, sidecarW, sidecarH)
	settle(sct)
	if !sct.HasText("Quick Ledger › Detail") || !sct.HasText("Save") {
		t.Errorf("L2 sidecar missing expected controls; texts=%q", sct.Texts())
	}
	s.closeSidecar()
	lt.Frame()

	// 5. Assemble the L2 plugin's own Blueprint Board (ledger-board) -> 1 GPU Surface.
	if err := lt.Click("Board"); err != nil {
		t.Fatalf("click Board on L2 card: %v", err)
	}
	lt.Frame()
	if s.BoardActive() != "ledger-board" {
		t.Fatalf("BoardActive = %q, want ledger-board", s.BoardActive())
	}
	bt := ui.NewTester(s.boardView, 900, 720)
	settle(bt)
	for _, want := range []string{"Personal Finance", "Spending Overview", "Transactions", "¥220"} {
		if !bt.HasText(want) {
			t.Errorf("L2 board view missing %q; texts=%q", want, bt.Texts())
		}
	}

	// 6. Simulate app restart with fresh Shell + pbhost -> plugin and Team Lunch persist.
	reg2 := capability.New()
	pb2 := pbhost.NewHost(baseDir + "/pb_data")
	defer pb2.Close()
	s2, err := New(Options{
		Data: data, Registry: reg2, Bus: bus.New(), Backend: agent.NewFake(),
		Dir: dir, PluginsDir: pluginsDir, PB: pb2, HasKey: true, PiOK: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.plugins.Get("ledger"); !ok {
		t.Fatalf("expected ledger plugin to persist across restart")
	}
	if _, ok := reg2.Get("ledger:main"); !ok {
		t.Fatalf("expected ledger:main capability to re-register after restart")
	}
	recs, err := pb2.List(context.Background(), "ledger_entries")
	if err != nil || len(recs) != 3 {
		t.Fatalf("expected 3 persisted records after restart, got %d (err=%v)", len(recs), err)
	}
}
