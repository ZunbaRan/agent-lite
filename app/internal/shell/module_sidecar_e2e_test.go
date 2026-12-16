package shell

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"agentlite/internal/modelbroker"
	"agentlite/internal/modules"
)

// TestModuleE2EMindDeckSidecar exercises the complete Milestone 2 full-stack
// dynamic module lifecycle with a real compiled Go Sidecar process:
//   - Local import of app/examples/modules/mind-deck (+ freshly compiled binary)
//   - Strict native_execution permission gate (denied until explicitly granted)
//   - On-demand Sidecar launch, JSON handshake & authenticated /healthz
//   - module_control(list_cards / add_card / review_card) running real SM-2
//   - Sidecar backend calling back into Agent Lite Host Gateway (/v1/llm/chat)
//     -> ModelBroker -> host LLM provider to auto-generate & persist flashcards
//   - Immediate Sidecar teardown on disable/uninstall (zero orphan processes)
func TestModuleE2EMindDeckSidecar(t *testing.T) {
	srcRoot := filepath.Join("..", "..", "examples", "modules", "mind-deck")
	if _, err := os.Stat(filepath.Join(srcRoot, "module.json")); err != nil {
		t.Fatalf("mind-deck example missing: %v", err)
	}

	// Build a clean copy of mind-deck with a freshly compiled platform sidecar binary
	// so the test works on any host OS/arch regardless of gitignored artifacts.
	pkgDir := t.TempDir()
	for _, rel := range []string{"module.json", "SKILL.md", "web/index.html", "web/panel.html", "web/style.css"} {
		raw, err := os.ReadFile(filepath.Join(srcRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		dst := filepath.Join(pkgDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dst, err)
		}
		if err := os.WriteFile(dst, raw, 0o600); err != nil {
			t.Fatalf("write %s: %v", dst, err)
		}
	}

	platformKey := runtime.GOOS + "-" + runtime.GOARCH
	binName := "mind-deck"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binOut := filepath.Join(pkgDir, "backend", platformKey, binName)
	if err := os.MkdirAll(filepath.Dir(binOut), 0o755); err != nil {
		t.Fatalf("mkdir bin dir: %v", err)
	}
	buildCmd := exec.Command("go", "build", "-o", binOut, ".")
	buildCmd.Dir = filepath.Join(srcRoot, "backend")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build mind-deck sidecar: %v\n%s", err, string(out))
	}

	env := newEnv(t)
	s := env.s
	t.Cleanup(func() { s.CloseModules() })

	// Wire host ModelBroker fallback simulating Agent Lite's configured LLM provider.
	llmCalls := 0
	s.modelBroker = modelbroker.New(modelbroker.Config{
		FallbackFunc: func(_ context.Context, system, input string, _ int) (string, error) {
			llmCalls++
			return `{"cards":[{"front":"Go context.WithCancel 的作用是什么？","back":"派发可主动取消的 Context，通知下游 goroutine 尽快退出并释放资源。","tags":["go","context"]},{"front":"为什么 defer cancel() 必须调用？","back":"防止取消通道与父 Context 中的引用泄漏。","tags":["go","memory"]},{"front":"context.Value 适合传递什么？","back":"仅限跨 API 边界的请求级元数据（如 trace ID），不应用于可选函数参数。","tags":["go","best-practice"]}]}`, nil
		},
	})

	// 1. Install MindDeck initially WITHOUT native_execution permission.
	initialGrant := &modules.ModuleGrant{
		ModuleID:           "mind-deck",
		GrantedPermissions: []string{"storage", "llm"},
		LLMTiers:           []string{"fast", "default"},
		DailyTokenLimit:    50000,
		ApprovedAt:         time.Now().UTC(),
	}
	rec, err := s.InstallModuleFromDir(pkgDir, initialGrant)
	if err != nil {
		t.Fatalf("InstallModuleFromDir(mind-deck): %v", err)
	}
	if rec.ID != "mind-deck" || rec.Version != "1.0.0" {
		t.Fatalf("unexpected installed record: %+v", rec)
	}

	cs, _ := connectStudioMCPForModuleTest(t, s)

	// 2. Verify native_execution gate blocks sidecar launch until explicitly approved.
	out, isErr := callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "mind-deck",
		"operation": "list_cards",
	})
	if !isErr || !strings.Contains(out, "native_execution") {
		t.Fatalf("expected native_execution permission_denied, got isErr=%v out=%s", isErr, out)
	}
	if st := s.SidecarStatus("mind-deck"); st.State == "running" {
		t.Fatalf("sidecar must not start without native_execution grant: %+v", st)
	}

	// 3. Explicitly grant native_execution + llm + storage and invoke list_cards.
	if err := s.UpdateModuleGrant(modules.ModuleGrant{
		ModuleID:           "mind-deck",
		GrantedPermissions: []string{"storage", "llm", "native_execution"},
		LLMTiers:           []string{"fast", "default"},
		DailyTokenLimit:    50000,
		ApprovedAt:         time.Now().UTC(),
	}); err != nil {
		t.Fatalf("UpdateModuleGrant: %v", err)
	}

	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "mind-deck",
		"operation": "list_cards",
	})
	if isErr {
		t.Fatalf("list_cards via real sidecar failed: %s", out)
	}
	var listRes struct {
		OK   bool `json:"ok"`
		Data struct {
			Total int              `json:"total"`
			Cards []map[string]any `json:"cards"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &listRes); err != nil || !listRes.OK || listRes.Data.Total < 2 {
		t.Fatalf("expected seeded welcome cards from real sidecar, got err=%v raw=%s", err, out)
	}
	if st := s.SidecarStatus("mind-deck"); st.State != "running" || st.PID <= 0 {
		t.Fatalf("expected running sidecar process status, got %+v", st)
	}

	// 4. Add a card & review it with SM-2 via module_control.
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "mind-deck",
		"operation": "add_card",
		"payload": map[string]any{
			"front": "什么是 SM-2 算法？",
			"back":  "基于回忆质量动态调整复习间隔和简易度因子的间隔重复算法。",
			"deck":  "认知科学",
			"tags":  []string{"memory"},
		},
	})
	if isErr {
		t.Fatalf("add_card failed: %s", out)
	}
	var addRes struct {
		OK   bool `json:"ok"`
		Data struct {
			Card struct {
				ID string `json:"id"`
			} `json:"card"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &addRes); err != nil || addRes.Data.Card.ID == "" {
		t.Fatalf("parse add_card response: err=%v raw=%s", err, out)
	}

	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "mind-deck",
		"operation": "review_card",
		"payload": map[string]any{
			"card_id": addRes.Data.Card.ID,
			"quality": 4,
		},
	})
	if isErr || !strings.Contains(out, `"repetitions":1`) {
		t.Fatalf("review_card SM-2 update unexpected: isErr=%v out=%s", isErr, out)
	}

	// 5. Sidecar backend calls back into Agent Lite Host Gateway -> ModelBroker
	//    to auto-generate 3 flashcards and persist them into modules_data/mind-deck!
	out, isErr = callModuleControl(t, cs, map[string]any{
		"action":    "call",
		"module_id": "mind-deck",
		"operation": "generate_cards",
		"payload": map[string]any{
			"topic": "Go Context 最佳实践",
			"count": 3,
		},
	})
	if isErr {
		t.Fatalf("generate_cards (Sidecar -> Host Gateway -> ModelBroker) failed: %s", out)
	}
	if llmCalls != 1 {
		t.Fatalf("expected Sidecar to invoke host ModelBroker once, got %d calls", llmCalls)
	}
	if !strings.Contains(out, "context.WithCancel") {
		t.Fatalf("expected generated cards in sidecar response, got: %s", out)
	}

	// Confirm generated cards persisted to isolated modules_data/mind-deck/cards.json.
	if _, err := os.Stat(filepath.Join(s.moduleDataDir("mind-deck"), "cards.json")); err != nil {
		t.Fatalf("expected persisted cards.json in modules_data: %v", err)
	}

	// 6. Disabling the module immediately stops the Sidecar process.
	s.moduleRegistry().SetEnabled("mind-deck", false)
	if st := s.SidecarStatus("mind-deck"); st.State != "stopped" {
		t.Fatalf("expected sidecar stopped on disable, got %+v", st)
	}

	// 7. Uninstall with purge cleans both install dir and modules_data.
	if err := s.UninstallModule("mind-deck", true); err != nil {
		t.Fatalf("UninstallModule(mind-deck): %v", err)
	}
	if _, ok := s.moduleRegistry().Lookup("mind-deck"); ok {
		t.Fatalf("mind-deck should be absent after uninstall")
	}
}
