package originguard

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const extID = "abcdefghijklmnopabcdefghijklmnop"

func newReq(method, target string, headers map[string]string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	for k, v := range headers {
		if k == "Host" {
			r.Host = v
			continue
		}
		r.Header.Set(k, v)
	}
	return r
}

func TestCheckHostOriginAndFetchMetadata(t *testing.T) {
	cfg := Config{
		AllowedHosts:   []string{"agent-box.local", "*.studio.lan"},
		AllowedOrigins: []string{"http://localhost:5173", "HTTPS://Trusted.Example:443"},
		ExtensionIDs:   []string{strings.ToUpper(extID)},
		ExtensionPaths: []string{"/api/ext", "/bridge/"},
	}
	for _, tc := range []struct {
		name    string
		method  string
		target  string
		headers map[string]string
		ok      bool
	}{
		// Host validation (DNS rebinding).
		{"loopback v4", "GET", "http://127.0.0.1:8080/x", nil, true},
		{"loopback v4 other /8", "GET", "http://127.4.5.6:8080/x", nil, true},
		{"loopback v6", "GET", "http://[::1]:8080/x", nil, true},
		{"v4-mapped loopback", "GET", "http://[::ffff:127.0.0.1]:8080/x", nil, true},
		{"localhost", "GET", "http://localhost:8080/x", nil, true},
		{"localhost trailing dot", "GET", "/x", map[string]string{"Host": "LocalHost.:8080"}, true},
		{"sub.localhost", "GET", "http://app.localhost:8080/x", nil, true},
		{"lan 192.168", "GET", "http://192.168.31.146:7890/x", nil, true},
		{"lan 10/8", "GET", "http://10.10.10.22:7890/x", nil, true},
		{"lan 172.16/12", "GET", "http://172.20.1.1:7890/x", nil, true},
		{"link-local v4", "GET", "http://169.254.10.20:7890/x", nil, true},
		{"ipv6 ula", "GET", "http://[fd12:3456::1]:7890/x", nil, true},
		{"ipv6 link-local with zone", "GET", "/x", map[string]string{"Host": "[fe80::1%25en0]:7890"}, true},
		{"host without port", "GET", "/x", map[string]string{"Host": "127.0.0.1"}, true},
		{"allowed exact host", "GET", "/x", map[string]string{"Host": "Agent-Box.local:19820"}, true},
		{"allowed wildcard host", "GET", "/x", map[string]string{"Host": "a.studio.lan"}, true},
		{"wildcard does not match apex", "GET", "/x", map[string]string{"Host": "studio.lan"}, false},
		{"rebinding evil.com", "GET", "/x", map[string]string{"Host": "evil.com:8080"}, false},
		{"rebinding localhost lookalike", "GET", "/x", map[string]string{"Host": "localhost.evil.com"}, false},
		{"public ip", "GET", "/x", map[string]string{"Host": "8.8.8.8:80"}, false},
		{"cgnat not lan", "GET", "/x", map[string]string{"Host": "100.93.114.5:7890"}, false},
		{"unspecified", "GET", "/x", map[string]string{"Host": "0.0.0.0:8080"}, false},
		{"empty host", "GET", "/x", map[string]string{"Host": ""}, false},
		{"bad port", "GET", "/x", map[string]string{"Host": "127.0.0.1:abc"}, false},
		{"userinfo trick", "GET", "/x", map[string]string{"Host": "127.0.0.1@evil.com"}, false},

		// Origin validation (CSRF).
		{"same origin", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "http://127.0.0.1:8080"}, true},
		{"same origin case", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "HTTP://127.0.0.1:8080"}, true},
		{"loopback alias same port", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "http://localhost:8080"}, true},
		{"loopback alias other port", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "http://localhost:9090"}, false},
		{"same lan origin", "POST", "http://192.168.1.5:7890/api", map[string]string{"Origin": "http://192.168.1.5:7890"}, true},
		{"other lan host", "POST", "http://192.168.1.5:7890/api", map[string]string{"Origin": "http://192.168.1.9:7890"}, false},
		{"default port origin", "POST", "/api", map[string]string{"Host": "127.0.0.1", "Origin": "http://127.0.0.1"}, true},
		{"ipv6 same origin", "POST", "http://[::1]:8080/api", map[string]string{"Origin": "http://[::1]:8080"}, true},
		{"cross-site post", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "https://evil.com"}, false},
		{"cross-site same host other port", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "http://127.0.0.1:3000"}, false},
		{"null origin", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "null"}, false},
		{"empty origin", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": " "}, false},
		{"malformed origin", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "evil"}, false},
		{"origin with path", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "http://127.0.0.1:8080/x"}, false},
		{"file origin", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "file://"}, false},
		{"allowed origin", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "http://localhost:5173"}, true},
		{"allowed origin normalized", "POST", "http://127.0.0.1:8080/api", map[string]string{"Origin": "https://trusted.example"}, true},
		{"origin cannot rescue bad host", "POST", "/api", map[string]string{"Host": "evil.com", "Origin": "http://evil.com"}, false},
		{"foreign websocket upgrade", "GET", "http://127.0.0.1:8080/rooms/r1/ws", map[string]string{
			"Origin": "https://evil.com", "Upgrade": "websocket", "Connection": "Upgrade",
			"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "websocket", "Sec-Fetch-Dest": "websocket",
		}, false},
		{"same-origin websocket upgrade", "GET", "http://127.0.0.1:8080/rooms/r1/ws", map[string]string{
			"Origin": "http://127.0.0.1:8080", "Upgrade": "websocket", "Connection": "Upgrade",
		}, true},

		// Chrome extension pinning.
		{"pinned extension allowed path", "POST", "http://127.0.0.1:8080/api/ext/save", map[string]string{"Origin": "chrome-extension://" + extID}, true},
		{"pinned extension exact prefix", "POST", "http://127.0.0.1:8080/api/ext", map[string]string{"Origin": "chrome-extension://" + extID}, true},
		{"pinned extension second prefix", "GET", "http://127.0.0.1:8080/bridge/x.js", map[string]string{"Origin": "chrome-extension://" + extID}, true},
		{"pinned extension prefix lookalike", "POST", "http://127.0.0.1:8080/api/extra", map[string]string{"Origin": "chrome-extension://" + extID}, false},
		{"pinned extension traversal", "POST", "http://127.0.0.1:8080/api/ext/../admin", map[string]string{"Origin": "chrome-extension://" + extID}, false},
		{"pinned extension disallowed path", "POST", "http://127.0.0.1:8080/api/admin", map[string]string{"Origin": "chrome-extension://" + extID}, false},
		{"wrong extension id", "POST", "http://127.0.0.1:8080/api/ext/save", map[string]string{"Origin": "chrome-extension://pppppppppppppppppppppppppppppppp"}, false},
		{"moz extension", "POST", "http://127.0.0.1:8080/api/ext/save", map[string]string{"Origin": "moz-extension://" + extID}, false},

		// No Origin: Sec-Fetch-Site metadata.
		{"curl no metadata", "POST", "http://127.0.0.1:8080/api", nil, true},
		{"same-origin fetch", "POST", "http://127.0.0.1:8080/api", map[string]string{"Sec-Fetch-Site": "same-origin"}, true},
		{"user typed url", "GET", "http://127.0.0.1:8080/", map[string]string{"Sec-Fetch-Site": "none", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{"cross-site navigation", "GET", "http://127.0.0.1:8080/office/", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{"cross-site head navigation", "HEAD", "http://127.0.0.1:8080/office/", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{"cross-site image", "GET", "http://127.0.0.1:8080/a.png", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "image"}, true},
		{"same-site video", "GET", "http://127.0.0.1:8080/a.mp4", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "video"}, true},
		{"cross-site no-cors fetch", "GET", "http://127.0.0.1:8080/api/status", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "empty"}, false},
		{"cross-site script", "GET", "http://127.0.0.1:8080/x.js", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "script"}, false},
		{"cross-site iframe", "GET", "http://127.0.0.1:8080/office/", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}, false},
		{"same-site iframe", "GET", "http://127.0.0.1:8080/office/", map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}, false},
		{"cross-site form post navigation", "POST", "http://127.0.0.1:8080/api", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, false},
		{"cross-site image via post", "POST", "http://127.0.0.1:8080/a.png", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "image"}, false},
		{"cross-site cors image without origin", "GET", "http://127.0.0.1:8080/a.png", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "image"}, false},
		{"unknown sec-fetch-site", "GET", "http://127.0.0.1:8080/", map[string]string{"Sec-Fetch-Site": "bogus"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newReq(tc.method, tc.target, tc.headers)
			err := cfg.Check(r)
			if tc.ok && err != nil {
				t.Fatalf("Check(%s %s Host=%q) = %v, want allowed", tc.method, tc.target, r.Host, err)
			}
			if !tc.ok {
				if err == nil {
					t.Fatalf("Check(%s %s Host=%q headers=%v) allowed, want rejected", tc.method, tc.target, r.Host, tc.headers)
				}
				if !errors.Is(err, ErrRejected) {
					t.Fatalf("error %v does not wrap ErrRejected", err)
				}
				var ge *Error
				if !errors.As(err, &ge) || ge.Reason == "" {
					t.Fatalf("error %v is not a descriptive *Error", err)
				}
			}
		})
	}
}

func TestZeroConfigRejectsExtensionsAndForeignOrigins(t *testing.T) {
	var cfg Config
	for _, origin := range []string{"chrome-extension://" + extID, "http://localhost:5173", "https://evil.com"} {
		r := newReq("POST", "http://127.0.0.1:8080/api/ext/save", map[string]string{"Origin": origin})
		if err := cfg.Check(r); err == nil {
			t.Fatalf("zero Config allowed Origin %q", origin)
		}
	}
	// Extensions pinned without paths are accepted nowhere.
	g := New(Config{ExtensionIDs: []string{extID}})
	r := newReq("POST", "http://127.0.0.1:8080/api/ext/save", map[string]string{"Origin": "chrome-extension://" + extID})
	if err := g.Check(r); err == nil {
		t.Fatal("pinned extension without ExtensionPaths should be rejected")
	}
}

func TestMiddlewareBlocksWith403AndPassesLegitRequests(t *testing.T) {
	hits := 0
	h := Middleware(Config{}, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.WriteHeader(http.StatusNoContent)
	}))

	for _, tc := range []struct {
		name    string
		method  string
		target  string
		headers map[string]string
		code    int
	}{
		{"local curl", "POST", "http://127.0.0.1:9000/a2a/send", nil, http.StatusNoContent},
		{"lan peer", "POST", "http://192.168.1.20:19820/a2a/receive", nil, http.StatusNoContent},
		{"same origin spa", "POST", "http://127.0.0.1:9000/api/office/files/create", map[string]string{"Origin": "http://127.0.0.1:9000", "Sec-Fetch-Site": "same-origin"}, http.StatusNoContent},
		{"dns rebinding", "GET", "/a2a/peers", map[string]string{"Host": "attacker.example:19820"}, http.StatusForbidden},
		{"drive-by csrf", "POST", "http://127.0.0.1:9000/a2a/send", map[string]string{"Origin": "https://attacker.example", "Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"foreign websocket", "GET", "http://127.0.0.1:9000/rooms/x/ws", map[string]string{"Origin": "https://attacker.example", "Upgrade": "websocket", "Connection": "Upgrade"}, http.StatusForbidden},
		{"no-cors fetch", "GET", "http://127.0.0.1:9000/rooms", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "empty"}, http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := hits
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, newReq(tc.method, tc.target, tc.headers))
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d (body %q)", rec.Code, tc.code, rec.Body.String())
			}
			passed := hits > before
			if passed != (tc.code != http.StatusForbidden) {
				t.Fatalf("next handler called = %v for status %d", passed, rec.Code)
			}
			if tc.code == http.StatusForbidden && !strings.Contains(rec.Body.String(), "originguard") {
				t.Fatalf("403 body should explain the rejection, got %q", rec.Body.String())
			}
		})
	}
}

func TestMultipleOriginHeadersRejected(t *testing.T) {
	r := newReq("POST", "http://127.0.0.1:8080/api", nil)
	r.Header.Add("Origin", "http://127.0.0.1:8080")
	r.Header.Add("Origin", "https://evil.com")
	if err := (Config{}).Check(r); err == nil {
		t.Fatal("multiple Origin headers should be rejected")
	}
}

func TestIsLoopbackRemote(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:5555":        true,
		"127.9.9.9:1":           true,
		"[::1]:5555":            true,
		"[::ffff:127.0.0.1]:80": true,
		"192.168.1.9:5555":      false,
		"10.0.0.1:80":           false,
		"[fe80::1%en0]:80":      false,
		"":                      false,
		"garbage":               false,
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = addr
		if got := IsLoopbackRemote(r); got != want {
			t.Errorf("IsLoopbackRemote(%q) = %v, want %v", addr, got, want)
		}
	}
	if IsLoopbackRemote(nil) {
		t.Error("IsLoopbackRemote(nil) = true")
	}
}

func TestAllowsHost(t *testing.T) {
	g := New(Config{AllowedHosts: []string{"agent-box.local"}})
	if !g.AllowsHost("agent-box.local:19820") || !g.AllowsHost("127.0.0.1") || g.AllowsHost("evil.com") {
		t.Fatal("AllowsHost does not follow the host rules")
	}
}

func TestOwnInterfaceAddressesAreAcceptedHosts(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("no interface addresses: %v", err)
	}
	g := New(Config{})
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok || ipn.IP.IsUnspecified() || ipn.IP.IsMulticast() {
			continue
		}
		host := net.JoinHostPort(ipn.IP.String(), "19820")
		if ipn.IP.To4() == nil && ipn.IP.IsLinkLocalUnicast() {
			continue // zone-less link-local v6 is covered by the table test
		}
		if !g.AllowsHost(host) {
			t.Errorf("own interface address %s rejected as Host", host)
		}
	}
}
