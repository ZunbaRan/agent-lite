package supervisor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var (
	spawnDescendant func(*testing.T, string)
	usePipes        bool
	servePipe       func(*testing.T, string, http.Handler)
	dialPipe        func(string) func(context.Context, string, string) (net.Conn, error)
)

func TestMain(m *testing.M) {
	// No test-only variables or flags are added by the production launcher.
	if os.Getenv("AGENTLITE_REVERSE_TOKEN") != "" && os.Getenv("AGENTLITE_MODULE_ID") != "" {
		os.Args = []string{os.Args[0], "-test.run=^TestHelperSidecarProcess$"}
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err == nil {
		ln.Close()
	} else if errors.Is(err, os.ErrPermission) && servePipe != nil {
		usePipes = true
		fmt.Println("Loopback unavailable, testing HTTP over named pipes")
	}
	os.Exit(m.Run())
}

func TestHelperSidecarProcess(t *testing.T) {
	reverse := os.Getenv("AGENTLITE_REVERSE_TOKEN")
	if reverse == "" {
		return // The parent runs the assertions in the tests below.
	}
	id := os.Getenv("AGENTLITE_MODULE_ID")
	data := os.Getenv("AGENTLITE_DATA_DIR")
	host := os.Getenv("AGENTLITE_HOST_URL")
	token := os.Getenv("AGENTLITE_MODULE_TOKEN")
	for _, key := range []string{"DEEPSEEK_API_KEY", "OPENAI_API_KEY", "AGENT_LITE_DATA", "HOST_ONLY"} {
		if _, ok := os.LookupEnv(key); ok {
			t.Fatal("inherited " + key)
		}
	}
	if os.Getenv("HOME") != data || os.Getenv("TMPDIR") != filepath.Join(data, "tmp") || os.Getenv("PATH") != systemPath {
		t.Fatal("unexpected environment")
	}
	raw, err := io.ReadAll(os.Stdin)
	var init map[string]string
	if err != nil || bytes.Count(raw, []byte("\n")) != 1 || !bytes.HasSuffix(raw, []byte("\n")) ||
		json.Unmarshal(raw, &init) != nil || len(init) != 5 || init["module_id"] != id || init["data_dir"] != data ||
		init["host_url"] != host || init["module_token"] != token || init["reverse_token"] != reverse {
		t.Fatal("invalid stdin frame")
	}
	switch id {
	case "stubborn", "orphan":
		spawnDescendant(t, data)
	case "silent":
		time.Sleep(time.Minute)
	case "bad-port":
		fmt.Println(`{"ready":true,"port":65536,"protocol":"http-v1"}`)
	case "bad-protocol":
		fmt.Println(`{"ready":true,"port":12345,"protocol":"http-v2"}`)
	case "logs":
		fmt.Print(strings.Repeat("log\n", 64))
	}
	gatewayClient := http.DefaultClient
	if usePipes && id == "gateway" {
		gatewayClient = httptest.NewTestServer(t, gatewayHandler(t)).Client()
	}
	var health atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+reverse {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /healthz":
			if id == "health-redirect" {
				http.Redirect(w, r, host, http.StatusFound)
				return
			}
			if id == "slow-health" {
				time.Sleep(time.Minute)
			}
			health.Store(true)
			w.WriteHeader(http.StatusOK)
		case "POST /shutdown":
			if err := os.WriteFile(filepath.Join(data, "shutdown"), []byte("ok"), 0600); err != nil {
				os.Exit(2)
			}
			if id == "stubborn" {
				w.WriteHeader(503)
				return
			}
			os.Exit(0)
		case "POST /actions/crash":
			os.Exit(23)
		case "POST /actions/redirect":
			http.Redirect(w, r, host, http.StatusTemporaryRedirect)
		case "POST /actions/large":
			fmt.Fprint(w, `{"ok":true}`, strings.Repeat(" ", (1<<20)-10))
		case "POST /actions/null":
			fmt.Fprint(w, "null")
		case "POST /actions/invalid":
			fmt.Fprint(w, `{"ok":true}{}`)
		case "POST /actions/gateway":
			req, _ := http.NewRequest(http.MethodGet, host+"/kv", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			resp, err := gatewayClient.Do(req)
			if err != nil {
				w.WriteHeader(502)
				return
			}
			defer resp.Body.Close()
			w.WriteHeader(resp.StatusCode)
			io.Copy(w, resp.Body)
		default:
			if !health.Load() || r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
				w.WriteHeader(400)
				return
			}
			if r.URL.Path == "/actions/slow" {
				time.Sleep(250 * time.Millisecond)
			}
			var payload map[string]any
			if json.NewDecoder(r.Body).Decode(&payload) != nil {
				w.WriteHeader(400)
				return
			}
			json.NewEncoder(w).Encode(ActionResponse{OK: true, Message: r.URL.EscapedPath(), Data: map[string]any{"home": os.Getenv("HOME"), "value": payload["value"], "pid": os.Getpid()}})
		}
	})
	if usePipes {
		servePipe(t, data, handler)
		return
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	announce(ln.Addr().(*net.TCPAddr).Port)
	if err := http.Serve(ln, handler); err != nil {
		t.Fatal(err)
	}
}

func announce(port int) {
	fmt.Println("sidecar starting")
	fmt.Printf(`{"ready":true,"port":%d,"protocol":"http-v1"}`+"\n", port)
}

func fixture(t *testing.T, id string, cfg SupervisorConfig) (*Supervisor, LaunchSpec) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	spec := LaunchSpec{ModuleID: id, Generation: 1, ModuleDir: filepath.Dir(exe), ExecutableRel: filepath.Base(exe), DataDir: filepath.Join(t.TempDir(), id), ModuleToken: "gateway-test-token"}
	if usePipes {
		original := client.Transport
		transport := original.(*http.Transport).Clone()
		transport.DialContext = dialPipe(spec.DataDir)
		client.Transport = transport
		t.Cleanup(func() { client.Transport = original })
	}
	s := New(cfg)
	t.Cleanup(func() {
		if err := s.StopAll(); err != nil {
			t.Error(err)
		}
	})
	return s, spec
}

func TestOnDemand(t *testing.T) {
	s, spec := fixture(t, "echo", SupervisorConfig{})
	for _, k := range []string{"DEEPSEEK_API_KEY", "OPENAI_API_KEY", "AGENT_LITE_DATA", "HOST_ONLY"} {
		t.Setenv(k, "must-not-leak")
	}
	if s.Status(spec.ModuleID).State != "stopped" {
		t.Fatal("started too soon")
	}
	ctx, cancel := context.WithCancel(t.Context())
	endpoint, token, err := s.EnsureRunning(ctx, spec)
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	st := s.Status(spec.ModuleID)
	if st.State != "running" || st.PID <= 0 || st.Port <= 0 || st.StartedAt.IsZero() || st.LastUsedAt.IsZero() ||
		endpoint != fmt.Sprintf("http://127.0.0.1:%d", st.Port) || token == spec.ModuleToken || len(token) != 64 {
		t.Fatalf("bad launch: %+v", st)
	}
	result, err := s.InvokeAction(t.Context(), spec, "echo/a ?#", map[string]any{"value": "hello"})
	if err != nil || !result.OK || result.Message != "/actions/echo%2Fa%20%3F%23" || result.Data["value"] != "hello" || result.Data["home"] != spec.DataDir || result.Data["pid"] != float64(st.PID) {
		t.Fatalf("unexpected response %+v: %v", result, err)
	}
}

func gatewayHandler(t *testing.T) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/kv" || r.Header.Get("Authorization") != "Bearer gateway-test-token" {
			t.Error("unexpected request to gateway")
			w.WriteHeader(403)
			return
		}
		fmt.Fprint(w, `{"ok":true,"data":{"key":"value"}}`)
	})
}
func TestGatewayAndHTTPBoundaries(t *testing.T) {
	host := httptest.NewTestServer(t, gatewayHandler(t))
	if !usePipes {
		host.Start()
	} else {
		host.Client()
	}
	s, spec := fixture(t, "gateway", SupervisorConfig{})
	spec.HostGatewayURL = host.URL
	resp, err := s.InvokeAction(t.Context(), spec, "gateway", nil)
	if err != nil || !resp.OK || resp.Data["key"] != "value" {
		t.Fatalf("gateway: %+v %v", resp, err)
	}
	for action, want := range map[string]string{"redirect": "HTTP 307", "large": "exceeds", "invalid": "invalid sidecar response", "null": "invalid sidecar response"} {
		if _, err := s.InvokeAction(t.Context(), spec, action, nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: expected %s, got %v", action, want, err)
		}
	}
	spec.ModuleID = "health-redirect"
	if _, _, err := s.EnsureRunning(t.Context(), spec); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect: %v", err)
	}
}

func waitState(t *testing.T, s *Supervisor, id, state string) ProcessStatus {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := s.Status(id)
		if st.State == state {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s, got %+v", state, st)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestExecutableValidation(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "version")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "escape")
	if err := os.WriteFile(outside, []byte("data"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "plain"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{"", ".", "../escape", "bin/../plain", "..\\escape", "C:/escape", outside, "missing", "bin..exe"} {
		if _, err := executable(dir, rel); err == nil {
			t.Errorf("accepted %q", rel)
		}
	}
	if runtime.GOOS != "windows" {
		if _, err := executable(dir, "plain"); err == nil {
			t.Fatal("accepted non-executable")
		}
	}
	if err := os.Symlink(root, filepath.Join(dir, "link")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip(err)
		}
		t.Fatal(err)
	}
	if _, err := executable(dir, "link/escape"); err == nil {
		t.Fatal("accepted symlink escape")
	}
}

func TestStartFailures(t *testing.T) {
	for _, id := range []string{"silent", "bad-port", "bad-protocol", "logs", "slow-health"} {
		t.Run(id, func(t *testing.T) {
			s, spec := fixture(t, id, SupervisorConfig{StartTimeout: time.Second})
			spec.StartTimeout = 300 * time.Millisecond
			_, _, err := s.EnsureRunning(t.Context(), spec)
			if err == nil {
				t.Fatal("invalid startup succeeded")
			}
			if (id == "silent" || id == "slow-health") && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("expected timeout: %v", err)
			}
			st := s.Status(id)
			if st.State != "failed" || st.PID != 0 || st.Port != 0 || st.LastError == "" || strings.Contains(st.LastError, spec.ModuleToken) {
				t.Fatalf("after failure: %+v", st)
			}
		})
	}
}

func TestStopDuringStartup(t *testing.T) {
	s, spec := fixture(t, "silent", SupervisorConfig{})
	done := make(chan error, 1)
	go func() {
		_, _, err := s.EnsureRunning(t.Context(), spec)
		done <- err
	}()
	waitState(t, s, spec.ModuleID, "starting")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
	defer cancel()
	if _, _, err := s.EnsureRunning(ctx, spec); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiting caller: %v", err)
	}
	if err := s.Stop(spec.ModuleID); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("startup: %v", err)
	}
	if st := s.Status(spec.ModuleID); st.State != "stopped" || st.Restarts != 0 {
		t.Fatalf("interrupted launch: %+v", st)
	}
}

func TestConcurrentStartAndUpgrade(t *testing.T) {
	s, spec := fixture(t, "upgrade", SupervisorConfig{})
	spec.Activation = "eager"
	const count = 12
	tokens := make(chan string, count)
	for range count {
		go func() {
			_, token, err := s.EnsureRunning(t.Context(), spec)
			if err != nil {
				t.Error(err)
			}
			tokens <- token
		}()
	}
	first := <-tokens
	for range count - 1 {
		if token := <-tokens; token == "" || token != first {
			t.Fatal("started more than one process")
		}
	}
	before := s.Status(spec.ModuleID)
	spec.Generation++
	_, next, err := s.EnsureRunning(t.Context(), spec)
	if err != nil {
		t.Fatal(err)
	}
	after := s.Status(spec.ModuleID)
	if first == next || before.PID == after.PID || after.Restarts != 0 {
		t.Fatalf("failed to replace: %+v -> %+v", before, after)
	}
	assertShutdown(t, spec)
}

func assertShutdown(t *testing.T, spec LaunchSpec) {
	t.Helper()
	if b, err := os.ReadFile(filepath.Join(spec.DataDir, "shutdown")); err != nil || string(b) != "ok" {
		t.Fatalf("missing authenticated shutdown for %s: %v", spec.ModuleID, err)
	}
}

func TestCrashCircuit(t *testing.T) {
	s, spec := fixture(t, "crashy", SupervisorConfig{MaxRestarts: 2})
	for i := 1; i <= 2; i++ {
		if _, err := s.InvokeAction(t.Context(), spec, "crash", nil); err == nil {
			t.Fatal("crash succeeded")
		}
		st := waitState(t, s, spec.ModuleID, "failed")
		if st.Restarts != i || st.LastError == "" || st.PID != 0 || st.Port != 0 {
			t.Fatalf("after crash %d: %+v", i, st)
		}
	}
	if err := s.Stop(spec.ModuleID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnsureRunning(t.Context(), spec); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected circuit open: %v", err)
	}
	if err := s.Reset(spec.ModuleID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EnsureRunning(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(spec.ModuleID); st.Restarts != 0 || st.State != "running" {
		t.Fatalf("after reset: %+v", st)
	}
}

func TestReinstallClearsCircuit(t *testing.T) {
	s, spec := fixture(t, "reinstall", SupervisorConfig{MaxRestarts: 1})
	if _, err := s.InvokeAction(t.Context(), spec, "crash", nil); err == nil {
		t.Fatal("expected crash")
	}
	waitState(t, s, spec.ModuleID, "failed")
	if _, _, err := s.EnsureRunning(t.Context(), spec); !errors.Is(err, ErrCircuitOpen) {
		t.Fatalf("expected open circuit: %v", err)
	}
	spec.Generation++
	if _, _, err := s.EnsureRunning(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	if st := s.Status(spec.ModuleID); st.Restarts != 0 || st.LastError != "" {
		t.Fatalf("after reinstall: %+v", st)
	}
}

func TestIdleAndActiveAction(t *testing.T) {
	s, spec := fixture(t, "idle", SupervisorConfig{IdleTimeout: 75 * time.Millisecond})
	if resp, err := s.InvokeAction(t.Context(), spec, "slow", nil); err != nil || !resp.OK {
		t.Fatalf("in-flight action interrupted: %v", err)
	}
	if st := waitState(t, s, spec.ModuleID, "stopped"); st.PID != 0 || st.Restarts != 0 {
		t.Fatalf("after idle: %+v", st)
	}
	assertShutdown(t, spec)
	spec.IdleTimeout = -1
	if _, _, err := s.EnsureRunning(t.Context(), spec); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if st := s.Status(spec.ModuleID); st.State != "running" || st.PID == 0 {
		t.Fatalf("unexpected idle shutdown: %+v", st)
	}
}

func TestStopAndStopAll(t *testing.T) {
	s, spec := fixture(t, "one", SupervisorConfig{})
	waited := make(map[string]<-chan struct{})
	for _, id := range []string{"one", "two", "three"} {
		spec.ModuleID = id
		if _, _, err := s.EnsureRunning(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
		m := s.get(id)
		m.mu.Lock()
		waited[id] = m.current.done
		m.mu.Unlock()
	}
	if err := s.Stop("one"); err != nil {
		t.Fatal(err)
	}
	if s.Status("one").State != "stopped" || s.Status("two").State != "running" {
		t.Fatal("stopped the wrong module")
	}
	if err := s.StopAll(); err != nil {
		t.Fatal(err)
	}
	for id, done := range waited {
		select {
		case <-done:
		default:
			t.Errorf("%s: StopAll returned before Wait", id)
		}
		if st := s.Status(id); st.State != "stopped" || st.PID != 0 || st.Port != 0 || st.Restarts != 0 {
			t.Fatalf("%s: %+v", id, st)
		}
	}
}
