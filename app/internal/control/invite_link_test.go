package control

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentlite/internal/passport"
)

func TestInviteLinkRoundTripAndPinnedTLSTransport(t *testing.T) {
	dir := t.TempDir()
	cert, fp, err := passport.LoadOrCreateTLSCert(dir+"/cert.pem", dir+"/key.pem", "Xiaolin-Mac")
	if err != nil {
		t.Fatalf("LoadOrCreateTLSCert: %v", err)
	}

	// Start a dual-mode (0x16 TLS + plain HTTP) listener on a single port!
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	ln := passport.WrapTLSListener(rawLn, cert)
	mux := http.NewServeMux()
	mux.HandleFunc("/v2/info", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"server_id":"srv-lan-1","name":"Xiaolin Mac","tls_fingerprint":"` + fp + `","lan_only":true}}`))
	})
	srv := &http.Server{Handler: mux}
	go func() { _ = srv.Serve(ln) }()
	defer srv.Close()

	addr := rawLn.Addr().String()
	link := FormatInviteLink(InviteLinkParams{
		URL:            "https://" + addr,
		AlternateURLs:  []string{"http://" + addr, "https://100.88.1.9:19880"},
		ServerID:       "srv-lan-1",
		ServerName:     "Xiaolin Mac",
		TLSFingerprint: strings.ToUpper(fp),
		Code:           "AL-ABCD-EFGH-JKLM",
		ProjectID:      "t-roam1",
		ThingID:        "canvas-arch",
		AsPeer:         true,
	})
	parsed, ok := ParseInviteLink(link)
	if !ok || !parsed.AsPeer || parsed.ProjectID != "t-roam1" || parsed.ThingID != "canvas-arch" || parsed.TLSFingerprint != fp {
		t.Fatalf("ParseInviteLink(%q) -> ok=%v parsed=%+v", link, ok, parsed)
	}

	// 1. Pinned HTTPS probe with matching fingerprint succeeds!
	pr, info := ProbeServerEndpointPinned(context.Background(), parsed.URL, "srv-lan-1", parsed.TLSFingerprint, 2*time.Second)
	if !pr.Reachable || info.ServerID != "srv-lan-1" || !info.LANOnly {
		t.Fatalf("expected pinned HTTPS probe to succeed, got pr=%+v info=%+v", pr, info)
	}

	// 2. Pinned HTTPS probe with WRONG fingerprint fails closed!
	wrongFP := "sha256:" + strings.Repeat("0", 64)
	prBad, _ := ProbeServerEndpointPinned(context.Background(), parsed.URL, "srv-lan-1", wrongFP, 2*time.Second)
	if prBad.Reachable {
		t.Fatal("expected pinned HTTPS probe with wrong fingerprint to fail closed")
	}

	// 3. Plain HTTP on the EXACT SAME listener port ALSO succeeds (zero-install browser guest / legacy tests)!
	prHTTP, infoHTTP := ProbeServerEndpoint(context.Background(), "http://"+addr, "srv-lan-1", 2*time.Second)
	if !prHTTP.Reachable || infoHTTP.ServerID != "srv-lan-1" {
		t.Fatalf("expected plain HTTP probe on same port to succeed, got pr=%+v info=%+v", prHTTP, infoHTTP)
	}

	// 4. Parse object-addressable deep link agentlite://project/<pid>/thing/<tid>
	objLink, ok := ParseInviteLink("agentlite://project/t-roam1/thing/card-42")
	if !ok || objLink.ProjectID != "t-roam1" || objLink.ThingID != "card-42" {
		t.Fatalf("ParseInviteLink(object) -> ok=%v obj=%+v", ok, objLink)
	}

	// 5. PeerHostConn upsert/lookup/remove on ServerClientConfig
	var cfg ServerClientConfig
	cfg.UpsertPeer(PeerHostConn{ServerID: "srv-lan-1", URL: parsed.URL, Token: "tok-1"})
	cfg.UpsertPeer(PeerHostConn{ServerID: "srv-lan-1", URL: parsed.URL, Token: "tok-2"})
	if len(cfg.Peers) != 1 {
		t.Fatalf("expected 1 deduplicated peer, got %d", len(cfg.Peers))
	}
	if p, ok := cfg.PeerByServerID("srv-lan-1"); !ok || p.Token != "tok-2" {
		t.Fatalf("unexpected peer: ok=%v p=%+v", ok, p)
	}
	if !cfg.RemovePeer("srv-lan-1") || len(cfg.Peers) != 0 {
		t.Fatal("expected peer removal")
	}
}
