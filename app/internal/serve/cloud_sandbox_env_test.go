package serve

import (
	"context"
	"net/http"
	"runtime"
	"testing"

	"agentlite/internal/control"
	"agentlite/internal/sandboxrun"
)

func TestServerCloudEnvsAPIAndSandboxInfo(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS-native sandbox requires darwin or linux")
	}
	srv, err := New(Options{
		DataDir:     t.TempDir(),
		Listen:      "127.0.0.1:0",
		Name:        "CloudSandboxSrv",
		ServerShell: true,
		FakeAgent:   true,
		Logf:        func(string, ...any) {},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer srv.Stop()

	if runtime.GOOS == "darwin" && (!srv.Info().SandboxActive || srv.Info().SandboxDriver != "seatbelt") {
		t.Fatalf("expected seatbelt sandbox active on darwin, got info=%+v", srv.Info())
	}
	if !srv.sandbox.Active() {
		t.Skipf("OS sandbox unavailable in test environment: %v", srv.sandbox.InitError())
	}

	ctx := context.Background()
	devDir := t.TempDir()
	dev := control.NewTeamDevice(devDir, nil)
	defer dev.Close()
	st, err := dev.ServerJoin(ctx, control.ServerJoinRequest{
		URL:         srv.LocalURL(),
		Code:        srv.BootstrapCode(),
		DisplayName: "Alice",
		Handle:      "alice",
	})
	if err != nil || !st.Reachable {
		t.Fatalf("ServerJoin: %v %+v", err, st)
	}

	cli, err := control.NewHTTPClientWithToken(srv.LocalURL(), control.LoadServerClient(devDir).Token)
	if err != nil {
		t.Fatalf("NewHTTPClientWithToken: %v", err)
	}
	defer cli.Close()

	// Configure persistent cloud environment via PUT /v2/envs/default
	var updated sandboxrun.EnvInfo
	if _, err := cli.Do(ctx, http.MethodPut, "/v2/envs/default", sandboxrun.Recipe{
		SetupScript:    "echo ready > .cloud_ready",
		DotEnv:         "CLOUD_API_KEY=secret_cloud_123456\nSERVICE_MODE=sandbox\n",
		AllowedDomains: []string{"github.com", "*.golang.org"},
	}, &updated); err != nil {
		t.Fatalf("PUT /v2/envs/default: %v", err)
	}
	if !updated.SandboxActive || len(updated.VariableNames) != 2 || updated.WorkDir == "" {
		t.Fatalf("unexpected updated EnvInfo: %+v", updated)
	}

	// Verify GET /v2/envs lists the persistent environment even after UnloadIdleTenants!
	srv.UnloadIdleTenants()

	var listResp struct {
		SandboxDriver string               `json:"sandbox_driver"`
		SandboxActive bool                 `json:"sandbox_active"`
		Environments  []sandboxrun.EnvInfo `json:"environments"`
	}
	if _, err := cli.Do(ctx, http.MethodGet, "/v2/envs", nil, &listResp); err != nil {
		t.Fatalf("GET /v2/envs: %v", err)
	}
	if !listResp.SandboxActive || len(listResp.Environments) != 1 || listResp.Environments[0].EnvID != "default" {
		t.Fatalf("unexpected GET /v2/envs response: %+v", listResp)
	}
}
