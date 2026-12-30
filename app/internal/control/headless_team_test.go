package control

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"testing"
	"time"
)

// backendOnly hides every method that is not part of Backend, the way a
// Backend written before the team routes looks to NewMux.
type backendOnly struct{ Backend }

func TestTeamRoutesAreOptional(t *testing.T) {
	dir := t.TempDir()
	h, err := NewHeadless(HeadlessOptions{DataDir: dir, Isolated: true, FakeAgent: true})
	if err != nil {
		t.Fatalf("NewHeadless: %v", err)
	}
	defer h.Close()
	ctx := context.Background()
	asAPI := func(err error) *APIError {
		t.Helper()
		var ae *APIError
		if !errors.As(err, &ae) {
			t.Fatalf("expected an API error, got %v", err)
		}
		return ae
	}

	// A Backend without the team surface has no /v1/server/* and is otherwise intact.
	plain := NewInProcessClient(backendOnly{h}, TransportHeadless, nil)
	if _, ok := any(backendOnly{h}).(TeamBackend); ok {
		t.Fatalf("the wrapper must not implement TeamBackend")
	}
	_, err = plain.Do(ctx, http.MethodGet, "/v1/server/status", nil, nil)
	if ae := asAPI(err); ae.Status != http.StatusNotFound || ae.Code != CodeNotFound {
		t.Fatalf("team route on a plain backend = %+v, want 404", ae)
	}
	var st StatusResponse
	if _, err := plain.Do(ctx, http.MethodGet, "/v1/status", nil, &st); err != nil || st.Version != AppVersion {
		t.Fatalf("plain backend /v1/status: %v", err)
	}

	// Headless implements it. With no server joined the client routes say so.
	cli := NewInProcessClient(h, TransportHeadless, nil)
	var conn ServerStatusResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/status", nil, &conn); err != nil || conn.Connected {
		t.Fatalf("server status: %v %+v", err, conn)
	}
	for _, path := range []string{"/v1/server/users", "/v1/server/devices"} {
		_, err = cli.Do(ctx, http.MethodGet, path, nil, nil)
		if ae := asAPI(err); ae.Status != http.StatusBadRequest || ae.Code != CodeInvalidArg {
			t.Fatalf("%s with no server = %+v, want 400", path, ae)
		}
	}
	_, err = cli.Do(ctx, http.MethodPost, "/v1/server/leave", nil, nil)
	if ae := asAPI(err); ae.Status != http.StatusBadRequest {
		t.Fatalf("leave with no server = %+v, want 400", ae)
	}
	_, err = cli.Do(ctx, http.MethodPost, "/v1/server/join", ServerJoinRequest{URL: "ftp://nope", Code: "AL-AAAA-AAAA-AAAA"}, nil)
	if ae := asAPI(err); ae.Status != http.StatusBadRequest {
		t.Fatalf("join with a bad url = %+v, want 400", ae)
	}
	_, err = cli.Do(ctx, http.MethodGet, "/v1/server/join", nil, nil)
	if ae := asAPI(err); ae.Status != http.StatusMethodNotAllowed {
		t.Fatalf("GET join = %+v, want 405", ae)
	}

	// Hosting needs a TeamHost; a plain headless process has none.
	var host HostServerStatusResponse
	if _, err := cli.Do(ctx, http.MethodGet, "/v1/server/host", nil, &host); err != nil {
		t.Fatalf("host status: %v", err)
	}
	if host.Supported || host.Running || host.Listen != DefaultServerListen || host.Name != DefaultServerName || host.DataDir != filepath.Join(dir, "team-server") {
		t.Fatalf("unexpected host status: %+v", host)
	}
	_, err = cli.Do(ctx, http.MethodPost, "/v1/server/host/start", nil, nil)
	if ae := asAPI(err); ae.Status != http.StatusNotImplemented || ae.Code != CodeUnsupportedHeadless {
		t.Fatalf("host start = %+v, want 501", ae)
	}

	// Reading the team state writes no connection file.
	if _, err := os.Stat(filepath.Join(dir, ServerClientFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s must not be created by read-only team calls (err=%v)", ServerClientFile, err)
	}
}

func TestServerClientConfigRoundTrip(t *testing.T) {
	dir := t.TempDir()
	if cfg := LoadServerClient(dir); cfg.Connected() || cfg.DeviceID != "" {
		t.Fatalf("missing file must load empty: %+v", cfg)
	}
	in := ServerClientConfig{
		DeviceID: NewDeviceID(), DeviceName: "Leo-MBP",
		URL:           "http://10.0.0.5:19880",
		AlternateURLs: []string{"http://100.88.1.2:19880", "https://studio.tail1234.ts.net"},
		LastGoodURL:   "http://100.88.1.2:19880",
		Token:         "secret", UID: "u-abcdefghij", Handle: "leo", Role: "admin",
		ServerID: "01J", ServerName: "Studio",
		Host: ServerHostPrefs{Enabled: true, Listen: ":19880", Name: "Studio", IdleUnload: "30m"},
	}
	if err := SaveServerClient(dir, in); err != nil {
		t.Fatalf("SaveServerClient: %v", err)
	}
	if out := LoadServerClient(dir); !reflect.DeepEqual(out, in) || !out.Connected() {
		t.Fatalf("round trip: %+v", out)
	}

	for raw, want := range map[string]string{
		"10.0.0.5:19880":           "http://10.0.0.5:19880",
		" http://host:19880/ ":     "http://host:19880",
		"https://team.example/x/y": "https://team.example",
	} {
		got, err := NormalizeServerURL(raw)
		if err != nil || got != want {
			t.Fatalf("NormalizeServerURL(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "ftp://host", "http://"} {
		if _, err := NormalizeServerURL(raw); err == nil {
			t.Fatalf("NormalizeServerURL(%q) must fail", raw)
		}
	}
}

func TestULIDAndPathWithin(t *testing.T) {
	ulidRE := regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{26}$`)
	early := NewULID(time.UnixMilli(1_700_000_000_000))
	late := NewULID(time.UnixMilli(1_700_000_000_001))
	if !ulidRE.MatchString(early) || !ulidRE.MatchString(late) {
		t.Fatalf("not ULIDs: %q %q", early, late)
	}
	if early[:10] >= late[:10] {
		t.Fatalf("the time part must sort: %q then %q", early[:10], late[:10])
	}
	if early[:10] != "01HF7YAT00" {
		t.Fatalf("time part of 1700000000000 ms = %q, want 01HF7YAT00", early[:10])
	}
	if a, b := NewULID(time.Now()), NewULID(time.Now()); a == b {
		t.Fatalf("two ULIDs must differ")
	}
	if id := NewDeviceID(); len(id) != 28 || id[:2] != "d-" {
		t.Fatalf("device id = %q", id)
	}

	root := filepath.Join(t.TempDir(), "workspace")
	if err := os.MkdirAll(filepath.Join(root, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{
		root:                              true,
		filepath.Join(root, "a"):          true,
		filepath.Join(root, "new", "x"):   true,
		"relative/file.md":                true,
		filepath.Join(root, "..", "peer"): false,
		filepath.Dir(root):                false,
		root + "-sibling":                 false,
		"~/x":                             false,
		"":                                false,
	} {
		if got := PathWithin(root, p); got != want {
			t.Fatalf("PathWithin(root, %q) = %v, want %v", p, got, want)
		}
	}
	if PathWithin("", root) {
		t.Fatalf("an empty root contains nothing")
	}
}
