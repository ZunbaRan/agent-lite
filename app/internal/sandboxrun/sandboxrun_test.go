package sandboxrun

import (
	"context"
	"encoding/base64"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestParseDotEnvNoShellExpansionAndReservedFilter(t *testing.T) {
	raw := `
# comment
export APP_ENV="production"
API_SECRET='sk-super-secret-value-12345'
LITERAL_CMD="$(whoami)"
LD_PRELOAD=/tmp/evil.so
DYLD_INSERT_LIBRARIES=/tmp/evil.dylib
PATH=/tmp/hijack
DEEPSEEK_API_KEY=leak
`
	got := ParseDotEnv(raw)
	if got["APP_ENV"] != "production" {
		t.Fatalf("APP_ENV = %q", got["APP_ENV"])
	}
	if got["API_SECRET"] != "sk-super-secret-value-12345" {
		t.Fatalf("API_SECRET = %q", got["API_SECRET"])
	}
	if got["LITERAL_CMD"] != "$(whoami)" {
		t.Fatalf("expected literal $(whoami) with zero expansion, got %q", got["LITERAL_CMD"])
	}
	for _, forbidden := range []string{"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PATH", "DEEPSEEK_API_KEY"} {
		if _, exists := got[forbidden]; exists {
			t.Fatalf("reserved key %s must be filtered out", forbidden)
		}
	}
}

func TestSandboxProxyDomainAllowlistAndSSRFGuard(t *testing.T) {
	px, err := StartProxy(ProxyPolicy{
		AllowedDomains: []string{"github.com", "*.npmjs.org"},
	})
	if err != nil {
		t.Fatalf("StartProxy: %v", err)
	}
	defer px.Close()

	// 1. Unauthenticated request must return 407.
	req, _ := http.NewRequest(http.MethodConnect, "http://127.0.0.1:"+itoa(px.Port()), nil)
	req.Host = "github.com:443"
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatalf("unauth RoundTrip: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("expected 407 without auth, got %d", resp.StatusCode)
	}

	authHdr := "Basic " + base64.StdEncoding.EncodeToString([]byte("al:"+px.token))
	tryConnect := func(hostPort string) int {
		r, _ := http.NewRequest(http.MethodConnect, "http://127.0.0.1:"+itoa(px.Port()), nil)
		r.Host = hostPort
		r.Header.Set("Proxy-Authorization", authHdr)
		rs, rerr := http.DefaultTransport.RoundTrip(r)
		if rerr != nil {
			t.Fatalf("RoundTrip(%s): %v", hostPort, rerr)
		}
		_ = rs.Body.Close()
		return rs.StatusCode
	}

	// 2. Non-allowlisted domain must return 403.
	if code := tryConnect("evil.example.com:443"); code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-allowlisted domain, got %d", code)
	}
	// 3. Direct IP literals (loopback, LAN, Tailscale) must return 403.
	for _, target := range []string{"127.0.0.1:443", "10.10.10.44:443", "100.88.1.2:443", "localhost:443"} {
		if code := tryConnect(target); code != http.StatusForbidden {
			t.Fatalf("expected 403 for %s, got %d", target, code)
		}
	}
	// 4. Disallowed port must return 403.
	if code := tryConnect("github.com:22"); code != http.StatusForbidden {
		t.Fatalf("expected 403 for port 22, got %d", code)
	}
}

func TestSandboxSelectCrossTenantIsolationAndPersistentEnv(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("OS-native sandbox requires darwin or linux")
	}
	ctx := context.Background()
	dataDir := t.TempDir()

	// Seed server.db and two tenant directories (Alice and Bob).
	if err := os.WriteFile(filepath.Join(dataDir, "server.db"), []byte("SUPER_SECRET_SERVER_DB"), 0o600); err != nil {
		t.Fatal(err)
	}
	aliceDir := filepath.Join(dataDir, "users", "u-alice23456")
	bobDir := filepath.Join(dataDir, "users", "u-bob2345678")
	for _, d := range []string{aliceDir, bobDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	aliceSetting := filepath.Join(aliceDir, "setting.json")
	bobSecret := filepath.Join(bobDir, "bob_private.txt")
	_ = os.WriteFile(aliceSetting, []byte(`{"apiKey":"sk-alice-llm-key"}`), 0o600)
	_ = os.WriteFile(bobSecret, []byte("BOB_CONFIDENTIAL_DATA"), 0o600)

	mgr := NewManager(ctx, dataDir, true, "")
	defer mgr.Close()
	if !mgr.Active() {
		if runtime.GOOS == "linux" {
			t.Skipf("bwrap unavailable in this Linux container: %v", mgr.InitError())
		}
		t.Fatalf("expected sandbox manager active on %s, got err: %v", runtime.GOOS, mgr.InitError())
	}

	// Configure persistent environment recipe with setup_script and .env secret.
	info, err := mgr.UpdateRecipe("u-alice23456", "project:tp_demo", Recipe{
		SetupScript:    `echo "initialized-once" >> setup_marker.txt`,
		DotEnv:         "DEPLOY_TOKEN=tok_secret_987654321\nGREETING=hello-cloud\n",
		AllowedDomains: []string{"github.com"},
	})
	if err != nil {
		t.Fatalf("UpdateRecipe: %v", err)
	}
	if len(info.VariableNames) != 2 || info.VariableNames[0] != "DEPLOY_TOKEN" || info.VariableNames[1] != "GREETING" {
		t.Fatalf("unexpected VariableNames: %+v", info.VariableNames)
	}

	// 1. Run command inside Alice's persistent environment: setup_script runs once,
	// env vars are injected, and secret values are redacted from returned logs.
	out, isErr, err := mgr.RunBash(ctx, RunRequest{
		UID:     "u-alice23456",
		Scope:   "project:tp_demo",
		Command: `echo "greeting=$GREETING token=$DEPLOY_TOKEN" && cat setup_marker.txt && echo "persisted-artifact" > keep.txt`,
	})
	if err != nil || isErr {
		t.Fatalf("RunBash positive failed (isErr=%v err=%v): %s", isErr, err, out)
	}
	if !strings.Contains(out, "greeting=hello-cloud") || !strings.Contains(out, "initialized-once") {
		t.Fatalf("unexpected output: %s", out)
	}
	if strings.Contains(out, "tok_secret_987654321") || !strings.Contains(out, "[redacted:DEPLOY_TOKEN]") {
		t.Fatalf("expected DEPLOY_TOKEN redacted in output, got: %s", out)
	}

	// 2. Simulate 30m tenant idle unload + manager reopen: setup_script MUST NOT re-run
	// for the same hash, and keep.txt MUST still exist!
	mgr.Close()
	mgr2 := NewManager(ctx, dataDir, true, "")
	defer mgr2.Close()
	out2, isErr2, err := mgr2.RunBash(ctx, RunRequest{
		UID:     "u-alice23456",
		Scope:   "project:tp_demo",
		Command: `wc -l < setup_marker.txt && cat keep.txt`,
	})
	if err != nil || isErr2 {
		t.Fatalf("RunBash after reopen failed: %v %s", err, out2)
	}
	lines := strings.Fields(strings.TrimSpace(out2))
	if len(lines) < 2 || lines[0] != "1" || lines[1] != "persisted-artifact" {
		t.Fatalf("expected setup_marker line count 1 and persisted-artifact, got: %q", out2)
	}

	// 3. Cross-tenant isolation: Alice MUST NOT read Bob's file, server.db, or Alice's own setting.json!
	for _, target := range []string{bobSecret, filepath.Join(dataDir, "server.db"), aliceSetting} {
		leakOut, leakErr, _ := mgr2.RunBash(ctx, RunRequest{
			UID:     "u-alice23456",
			Scope:   "project:tp_demo",
			Command: "cat " + target,
		})
		if !leakErr || strings.Contains(leakOut, "BOB_CONFIDENTIAL") || strings.Contains(leakOut, "SUPER_SECRET_SERVER_DB") || strings.Contains(leakOut, "sk-alice-llm-key") {
			t.Fatalf("sandbox failed to block reading %s! isErr=%v out=%q", target, leakErr, leakOut)
		}
	}

	// 4. Loopback network isolation: Alice MUST NOT connect directly to an arbitrary local port on the server!
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	accepted := make(chan struct{}, 1)
	go func() {
		if c, aerr := ln.Accept(); aerr == nil {
			_ = c.Close()
			accepted <- struct{}{}
		}
	}()
	_, netIsErr, _ := mgr2.RunBash(ctx, RunRequest{
		UID:     "u-alice23456",
		Scope:   "project:tp_demo",
		Command: "(exec 3<>/dev/tcp/127.0.0.1/" + itoa(port) + ")",
	})
	_ = ln.Close()
	select {
	case <-accepted:
		t.Fatalf("sandbox allowed unauthorized connection to local port %d!", port)
	default:
	}
	if !netIsErr {
		t.Fatalf("expected direct /dev/tcp loopback connection to fail inside sandbox")
	}
}

func TestSRTSidecarHybridDriverIsolationAndViolations(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("SRT OS sandbox requires darwin or linux")
	}
	ctx := context.Background()
	dataDir := t.TempDir()
	if ResolveSRTModuleIndex(dataDir) == "" {
		t.Skip("@anthropic-ai/sandbox-runtime not installed on this test host (set AGENT_LITE_SRT_MODULE or run `agent-lite serve --install-sandbox`)")
	}

	if err := os.WriteFile(filepath.Join(dataDir, "server.db"), []byte("SRT_SERVER_DB_SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	aliceDir := filepath.Join(dataDir, "users", "u-alice23456")
	bobDir := filepath.Join(dataDir, "users", "u-bob2345678")
	otherEnvWork := filepath.Join(aliceDir, "envs", "project_other", "work")
	for _, d := range []string{aliceDir, bobDir, otherEnvWork} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	aliceSetting := filepath.Join(aliceDir, "setting.json")
	bobSecret := filepath.Join(bobDir, "bob_private.txt")
	otherEnvSecret := filepath.Join(otherEnvWork, "other_env.txt")
	_ = os.WriteFile(aliceSetting, []byte(`{"apiKey":"sk-alice-srt-key"}`), 0o600)
	_ = os.WriteFile(bobSecret, []byte("BOB_SRT_CONFIDENTIAL"), 0o600)
	_ = os.WriteFile(otherEnvSecret, []byte("OTHER_ENV_CONFIDENTIAL"), 0o600)

	mgr := NewManager(ctx, dataDir, true, "srt")
	defer mgr.Close()
	if !mgr.Active() || mgr.DriverName() != "srt" {
		t.Fatalf("expected active srt hybrid sidecar driver, got active=%v driver=%q err=%v", mgr.Active(), mgr.DriverName(), mgr.InitError())
	}

	_, err := mgr.UpdateRecipe("u-alice23456", "project:srt_demo", Recipe{
		SetupScript:    `echo "srt-ready" > srt_setup.txt`,
		DotEnv:         "API_TOKEN=tok_srt_super_secret_999\nMODE=hybrid-node\n",
		AllowedDomains: []string{"api.github.com"},
	})
	if err != nil {
		t.Fatalf("UpdateRecipe: %v", err)
	}

	// 1. Positive workspace read/write + warm sidecar execution.
	out, isErr, err := mgr.RunBash(ctx, RunRequest{
		UID:     "u-alice23456",
		Scope:   "project:srt_demo",
		Command: `cat srt_setup.txt && echo "mode=$MODE tok=$API_TOKEN" && echo "ok" > out.txt && cat out.txt`,
	})
	if err != nil || isErr {
		t.Fatalf("SRT RunBash positive failed (isErr=%v err=%v): %s", isErr, err, out)
	}
	if !strings.Contains(out, "srt-ready") || !strings.Contains(out, "mode=hybrid-node") || !strings.Contains(out, "[redacted:API_TOKEN]") {
		t.Fatalf("unexpected SRT positive output: %s", out)
	}

	// 2. Cross-tenant, server.db, setting.json, and sibling-env read isolation.
	for _, target := range []string{bobSecret, filepath.Join(dataDir, "server.db"), aliceSetting, otherEnvSecret} {
		leakOut, leakErr, _ := mgr.RunBash(ctx, RunRequest{
			UID:     "u-alice23456",
			Scope:   "project:srt_demo",
			Command: "cat " + target,
		})
		if !leakErr ||
			strings.Contains(leakOut, "BOB_SRT_CONFIDENTIAL") ||
			strings.Contains(leakOut, "SRT_SERVER_DB_SECRET") ||
			strings.Contains(leakOut, "sk-alice-srt-key") ||
			strings.Contains(leakOut, "OTHER_ENV_CONFIDENTIAL") {
			t.Fatalf("SRT failed to block reading %s! isErr=%v out=%q", target, leakErr, leakOut)
		}
	}

	// 3. Proxy domain allowlist denial + `<sandbox_violations>` attribution.
	denyNetOut, _, _ := mgr.RunBash(ctx, RunRequest{
		UID:            "u-alice23456",
		Scope:          "project:srt_demo",
		Command:        `curl -sS -i --max-time 4 http://forbidden.example.com/`,
		TimeoutSeconds: 10,
	})
	if !strings.Contains(denyNetOut, "403") && !strings.Contains(denyNetOut, "sandbox_violations") && !strings.Contains(denyNetOut, "blocked") {
		t.Fatalf("expected SRT proxy to deny forbidden.example.com with 403 / <sandbox_violations>, got: %q", denyNetOut)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}
