package control

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/hybrid/wire"
	"agentlite/internal/langateway"
	"agentlite/internal/lanhub"
	"agentlite/internal/passport"
)

func TestTeamDevicePeerLinksStrictlyAnnounceRoleClientOnlyOverPinnedTLS(t *testing.T) {
	tmp := t.TempDir()
	cert, fp, err := passport.LoadOrCreateTLSCert(
		filepath.Join(tmp, "peer_cert.pem"),
		filepath.Join(tmp, "peer_key.pem"),
		"peer-lan-host",
	)
	if err != nil {
		t.Fatalf("LoadOrCreateTLSCert: %v", err)
	}

	var mu sync.Mutex
	var gotRoles []string
	welcomedCh := make(chan string, 1)

	mux := http.NewServeMux()
	mux.HandleFunc("/v2/info", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok": true,
			"data": ServerInfo{
				ServerID:       "srv-peer-xiaolin",
				Name:           "小林的 Mac",
				TLSFingerprint: fp,
				LANOnly:        true,
			},
		})
	})
	mux.HandleFunc("/v2/ws", func(w http.ResponseWriter, r *http.Request) {
		ws, uerr := lanhub.UpgradeWS(w, r)
		if uerr != nil {
			return
		}
		defer ws.Close()
		raw, rerr := ws.ReadMessage()
		if rerr != nil {
			return
		}
		var f wire.Frame
		var hello wire.Hello
		if json.Unmarshal(raw, &f) == nil && f.Type == wire.TypeHello && json.Unmarshal(f.Body, &hello) == nil {
			mu.Lock()
			gotRoles = append([]string(nil), hello.Roles...)
			mu.Unlock()
		}
		_ = ws.SendReliable(wire.New(wire.TypeWelcome, wire.Welcome{
			ServerID: "srv-peer-xiaolin",
			UID:      "u-bob",
		}))
		// Push a changed notification over pinned wss://
		_ = ws.SendReliable(wire.New(wire.TypeChanged, wire.Changed{
			Kind: "projects",
			ID:   "t-shared1234",
			Seq:  3,
		}))
		time.Sleep(250 * time.Millisecond)
	})

	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	dualLn := passport.WrapTLSListener(rawLn, cert)
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(dualLn) }()
	defer srv.Close()

	peerURL := "https://" + rawLn.Addr().String()
	dev := NewTeamDevice(filepath.Join(tmp, "device"), nil)
	defer dev.Close()

	_, err = dev.updateServerClient(func(c *ServerClientConfig) {
		c.DeviceID = NewDeviceID()
		c.DeviceName = "Bob-MacBook"
		c.UpsertPeer(PeerHostConn{
			ServerID:       "srv-peer-xiaolin",
			ServerName:     "小林的 Mac",
			URL:            peerURL,
			TLSFingerprint: fp,
			Token:          "tok-peer-bob",
			Handle:         "bob",
			Role:           "member",
			LANOnly:        true,
		})
	})
	if err != nil {
		t.Fatalf("updateServerClient: %v", err)
	}

	changedCh := make(chan wire.Changed, 1)
	dev.SyncPeerLinks(func(sid string) {
		select {
		case welcomedCh <- sid:
		default:
		}
	}, func(sid string, c wire.Changed) {
		if sid == "srv-peer-xiaolin" {
			select {
			case changedCh <- c:
			default:
			}
		}
	})

	select {
	case sid := <-welcomedCh:
		if sid != "srv-peer-xiaolin" {
			t.Fatalf("unexpected serverID welcomed: %q", sid)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for pinned TLS peer WS welcome")
	}

	select {
	case c := <-changedCh:
		if c.ID != "t-shared1234" || c.Seq != 3 {
			t.Fatalf("unexpected Changed frame: %+v", c)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("timed out waiting for Changed frame over pinned TLS peer WS")
	}

	mu.Lock()
	roles := append([]string(nil), gotRoles...)
	mu.Unlock()
	if !slices.Contains(roles, wire.RoleClient) || slices.Contains(roles, wire.RoleExecutor) {
		t.Fatalf("SECURITY VIOLATION: peer link announced roles=%v (must contain RoleClient and NEVER RoleExecutor!)", roles)
	}

	statuses := dev.PeerStatuses(context.Background())
	if len(statuses) != 1 || !statuses[0].Reachable {
		t.Fatalf("expected PeerStatuses reachable over pinned TLS, got %+v", statuses)
	}
}

func TestTeamDeviceLANGatewayLifecycleAndMeteredRelay(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-host-real-secret" {
			http.Error(w, "missing host upstream secret", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "chatcmpl-1",
			"model": "deepseek-chat",
			"choices": []map[string]any{
				{"message": map[string]any{"role": "assistant", "content": "Hello from LAN Gateway!"}},
			},
			"usage": map[string]any{
				"prompt_tokens":     12,
				"completion_tokens": 8,
				"total_tokens":      20,
			},
		})
	}))
	defer upstream.Close()

	dev := NewTeamDevice(t.TempDir(), nil)
	defer dev.Close()

	key, secret, err := dev.CreateLANGatewayKey("Bob 的笔记本", []string{"deepseek-*"}, 5000)
	if err != nil || !strings.HasPrefix(secret, langateway.KeyPrefix) {
		t.Fatalf("CreateLANGatewayKey: key=%+v secret=%q err=%v", key, secret, err)
	}

	st, err := dev.StartLANGateway("127.0.0.1:0", []langateway.Upstream{{
		Dialect:  "openai-completions",
		BaseURL:  upstream.URL + "/v1",
		APIKey:   "sk-host-real-secret",
		AuthKind: "api_key",
		Models:   []string{"deepseek-chat"},
	}}, true)
	if err != nil || !st.Running || st.LocalBaseURL == "" || st.TLSFingerprint == "" {
		t.Fatalf("StartLANGateway: st=%+v err=%v", st, err)
	}

	reqBody, _ := json.Marshal(map[string]any{
		"model":    "deepseek-chat",
		"messages": []map[string]string{{"role": "user", "content": "ping"}},
	})
	req, _ := http.NewRequest(http.MethodPost, st.LocalBaseURL+"/chat/completions", bytes.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST LAN gateway completions: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from LAN gateway, got %d", resp.StatusCode)
	}

	stAfter, err := dev.LANGatewayStatus()
	if err != nil || len(stAfter.Keys) != 1 || stAfter.Keys[0].UsedTokens != 20 {
		t.Fatalf("expected UsedTokens=20 metered on key, got %+v err=%v", stAfter, err)
	}
}
