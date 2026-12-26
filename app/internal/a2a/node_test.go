package a2a

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestTwoNodesExposeDiscoverAndExchangeMessages(t *testing.T) {
	const pair = "pair-two-nodes"
	nodeA := NewNode("ag-alice", "Alice 助理", "0.8.2")
	nodeA.disableUDP = true
	nodeA.SetPairingToken(pair)
	nodeB := NewNode("ag-bob", "Bob 助理", "0.8.2")
	nodeB.disableUDP = true
	nodeB.SetPairingToken(pair)

	gotB := make(chan Message, 2)
	nodeB.SetCallbacks(func(m Message) { gotB <- m }, nil)

	if err := nodeA.Start(0); err != nil {
		t.Fatalf("start A: %v", err)
	}
	defer nodeA.Stop()
	if err := nodeB.Start(0); err != nil {
		t.Fatalf("start B: %v", err)
	}
	defer nodeB.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Node A probes Node B's exposed /a2a/identity endpoint and confirms status & name.
	bAddr := nodeB.Status().Identity.Addr()
	peerB, err := nodeA.ProbePeer(ctx, bAddr, true)
	if err != nil {
		t.Fatalf("ProbePeer B (%s): %v", bAddr, err)
	}
	if peerB.AgentID != "ag-bob" || peerB.AgentName != "Bob 助理" || peerB.Status != "online" {
		t.Fatalf("unexpected peerB: %+v", peerB)
	}

	// 2. Rename Node B live and confirm Discover refreshes the name.
	nodeB.UpdateIdentity("", "Bob 的法务助理")
	peers := nodeA.Discover(ctx, 0)
	if len(peers) != 1 || peers[0].AgentName != "Bob 的法务助理" {
		t.Fatalf("expected refreshed name after Discover, got %+v", peers)
	}

	// 3. Node A sends a message by agent name -> Node B receives it via /a2a/receive.
	sent, ack, err := nodeA.Send(ctx, "Bob 的法务助理", "合同进展", "麻烦看下赔偿上限", "question", "", "")
	if err != nil {
		t.Fatalf("Send A->B: %v", err)
	}
	if !ack.OK || ack.ReceiverID != "ag-bob" {
		t.Fatalf("unexpected ack: %+v", ack)
	}
	select {
	case recv := <-gotB:
		if recv.ID != sent.ID || recv.FromName != "Alice 助理" || recv.Body != "麻烦看下赔偿上限" {
			t.Fatalf("unexpected received msg: %+v", recv)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Node B to receive message")
	}

	// 4. Node B automatically learned Node A as an online peer and can reply by name!
	gotA := make(chan Message, 2)
	nodeA.SetCallbacks(func(m Message) { gotA <- m }, nil)
	if _, _, err := nodeB.Send(ctx, "Alice 助理", "Re: 合同进展", "已确认是 500 万", "reply", sent.ThreadID, sent.ID); err != nil {
		t.Fatalf("Reply B->A: %v", err)
	}
	select {
	case rep := <-gotA:
		if rep.Body != "已确认是 500 万" || rep.ThreadID != sent.ThreadID {
			t.Fatalf("unexpected reply on A: %+v", rep)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for Node A to receive reply")
	}
}

func TestPairingTokenAuthentication(t *testing.T) {
	const sharedToken = "pair-secret-2026"

	nodeA := NewNodeWithConfig(NodeConfig{
		AgentID:      "ag-alice-auth",
		AgentName:    "Alice Auth",
		Version:      "0.9.0",
		PairingToken: sharedToken,
	})
	nodeA.disableUDP = true

	nodeB := NewNode("ag-bob-auth", "Bob Auth", "0.9.0")
	nodeB.disableUDP = true
	nodeB.SetPairingToken(sharedToken)

	nodeRogue := NewNode("ag-rogue", "Rogue", "0.9.0")
	nodeRogue.disableUDP = true
	nodeRogue.SetPairingToken("wrong-token")

	gotB := make(chan Message, 2)
	nodeB.SetCallbacks(func(m Message) { gotB <- m }, nil)

	for name, n := range map[string]*Node{"A": nodeA, "B": nodeB, "Rogue": nodeRogue} {
		if err := n.Start(0); err != nil {
			t.Fatalf("start %s: %v", name, err)
		}
		defer n.Stop()
	}

	if !nodeA.Status().PairingEnabled || !nodeB.Status().PairingEnabled {
		t.Fatalf("expected PairingEnabled=true on nodes with pairing token")
	}

	bAddr := nodeB.Status().Identity.Addr()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	// 1. Public discovery ping (/a2a/identity) stays accessible without token.
	respID, err := http.Get("http://" + bAddr + "/a2a/identity")
	if err != nil {
		t.Fatalf("GET /a2a/identity: %v", err)
	}
	respID.Body.Close()
	if respID.StatusCode != http.StatusOK {
		t.Fatalf("GET /a2a/identity status = %d, want 200", respID.StatusCode)
	}

	// 2. Missing token on protected endpoints -> 401 Unauthorized. /a2a/send is
	// loopback-only, so it is exercised through 127.0.0.1.
	loopB := net.JoinHostPort("127.0.0.1", strconv.Itoa(nodeB.Status().Identity.Port))
	for _, tc := range []struct {
		method string
		addr   string
		path   string
		body   string
	}{
		{http.MethodPost, bAddr, "/a2a/receive", `{"body":"unauth"}`},
		{http.MethodPost, loopB, "/a2a/send", `{"target":"127.0.0.1:1","body":"unauth"}`},
		{http.MethodGet, bAddr, "/a2a/peers", ""},
	} {
		req, _ := http.NewRequest(tc.method, "http://"+tc.addr+tc.path, bytes.NewBufferString(tc.body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s (missing token): %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s missing token status = %d, want 401", tc.method, tc.path, resp.StatusCode)
		}

		// Wrong token -> 401 Unauthorized.
		reqWrong, _ := http.NewRequest(tc.method, "http://"+tc.addr+tc.path, bytes.NewBufferString(tc.body))
		reqWrong.Header.Set(HeaderPairingToken, "definitely-wrong")
		respWrong, err := http.DefaultClient.Do(reqWrong)
		if err != nil {
			t.Fatalf("%s %s (wrong token): %v", tc.method, tc.path, err)
		}
		respWrong.Body.Close()
		if respWrong.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s wrong token status = %d, want 401", tc.method, tc.path, respWrong.StatusCode)
		}
	}

	// 3. Rogue node with wrong token fails to send to B with HTTP 401.
	if _, _, err := nodeRogue.Send(ctx, bAddr, "intrude", "hello", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 error from rogue node, got: %v", err)
	}

	// 4. Matching token succeeds on outbound Send and direct /a2a/peers call.
	sent, ack, err := nodeA.Send(ctx, bAddr, "paired", "secret payload", "chat", "", "")
	if err != nil {
		t.Fatalf("authenticated Send A->B failed: %v", err)
	}
	if !ack.OK || ack.ReceiverID != "ag-bob-auth" {
		t.Fatalf("unexpected ack: %+v", ack)
	}
	select {
	case recv := <-gotB:
		if recv.ID != sent.ID || recv.Body != "secret payload" {
			t.Fatalf("unexpected received msg: %+v", recv)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for authenticated message")
	}

	reqPeers, _ := http.NewRequest(http.MethodGet, "http://"+bAddr+"/a2a/peers", nil)
	reqPeers.Header.Set(HeaderPairingToken, sharedToken)
	respPeers, err := http.DefaultClient.Do(reqPeers)
	if err != nil {
		t.Fatalf("GET /a2a/peers with valid token: %v", err)
	}
	respPeers.Body.Close()
	if respPeers.StatusCode != http.StatusOK {
		t.Fatalf("GET /a2a/peers with valid token status = %d, want 200", respPeers.StatusCode)
	}

	// 5. Clearing the pairing token fails closed: nobody (not even a former
	// pair, nor a sender without a token) can deliver messages any more.
	nodeB.SetPairingToken("")
	if nodeB.Status().PairingEnabled {
		t.Fatalf("expected PairingEnabled=false after clearing token")
	}
	if _, _, err := nodeRogue.Send(ctx, bAddr, "open", "must be refused", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 when receiver has no pairing token, got: %v", err)
	}
	if _, _, err := nodeA.Send(ctx, bAddr, "open", "must be refused", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("expected HTTP 401 for former pair when receiver has no pairing token, got: %v", err)
	}
	bare, _ := http.NewRequest(http.MethodPost, "http://"+bAddr+"/a2a/receive", bytes.NewBufferString(`{"body":"no token anywhere"}`))
	respBare, err := http.DefaultClient.Do(bare)
	if err != nil {
		t.Fatalf("POST /a2a/receive without any token: %v", err)
	}
	respBare.Body.Close()
	if respBare.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /a2a/receive with no token configured status = %d, want 401", respBare.StatusCode)
	}
	select {
	case m := <-gotB:
		t.Fatalf("unpaired node accepted a message: %+v", m)
	default:
	}
}

func TestVerifyPairingTokenFailsClosed(t *testing.T) {
	n := NewNode("ag-x", "X", "1")
	r := httptest.NewRequest(http.MethodPost, "/a2a/receive", nil)
	if n.verifyPairingToken(r) {
		t.Fatal("no configured token must never verify")
	}
	r.Header.Set(HeaderPairingToken, "")
	if n.verifyPairingToken(r) {
		t.Fatal("empty presented token must never verify")
	}
	n.SetPairingToken("s3cret")
	if n.verifyPairingToken(r) {
		t.Fatal("empty presented token must not match a configured token")
	}
	r.Header.Set(HeaderPairingToken, "s3cre")
	if n.verifyPairingToken(r) {
		t.Fatal("prefix of the token must not verify")
	}
	r.Header.Set(HeaderPairingToken, " s3cret ")
	if !n.verifyPairingToken(r) {
		t.Fatal("matching token should verify")
	}
}

func TestSendEndpointLoopbackOnlyAndHopCap(t *testing.T) {
	const tok = "pair-hop"
	n := NewNode("ag-hop", "Hop", "1")
	n.disableUDP = true
	n.SetPairingToken(tok)
	got := make(chan Message, 1)
	n.SetCallbacks(func(m Message) { got <- m }, nil)

	send := func(remote, body string, withToken bool) int {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:19820/a2a/send", strings.NewReader(body))
		r.RemoteAddr = remote
		if withToken {
			r.Header.Set(HeaderPairingToken, tok)
		}
		rec := httptest.NewRecorder()
		n.handleSend(rec, r)
		return rec.Code
	}
	// A LAN peer, even with the right token, cannot drive /a2a/send.
	if code := send("192.168.1.77:50000", `{"target":"10.0.0.1:1","body":"hi"}`, true); code != http.StatusForbidden {
		t.Fatalf("LAN /a2a/send status = %d, want 403", code)
	}
	if code := send("[fe80::2]:50000", `{"target":"10.0.0.1:1","body":"hi"}`, true); code != http.StatusForbidden {
		t.Fatalf("link-local /a2a/send status = %d, want 403", code)
	}
	// Loopback without a token is still unauthorized.
	if code := send("127.0.0.1:50000", `{"target":"10.0.0.1:1","body":"hi"}`, false); code != http.StatusUnauthorized {
		t.Fatalf("loopback /a2a/send without token status = %d, want 401", code)
	}
	// Loopback with token but a hop past the cap is refused before any dial.
	if code := send("[::1]:50000", `{"target":"10.0.0.1:1","body":"hi","hop":`+strconv.Itoa(MaxHop+1)+`}`, true); code != http.StatusUnprocessableEntity {
		t.Fatalf("over-cap hop /a2a/send status = %d, want 422", code)
	}
	if code := send("127.0.0.1:50000", `{"target":"10.0.0.1:1","body":"hi","hop":-1}`, true); code != http.StatusUnprocessableEntity {
		t.Fatalf("negative hop /a2a/send status = %d, want 422", code)
	}

	// SendWithHop refuses over-cap hops without contacting the target.
	if _, _, err := n.SendWithHop(context.Background(), "203.0.113.9:1", "", "hi", "chat", "", "", MaxHop+1); !errors.Is(err, ErrHopLimit) {
		t.Fatalf("SendWithHop over cap err = %v, want ErrHopLimit", err)
	}

	// Inbound /a2a/receive also refuses forged over-cap hops.
	r := httptest.NewRequest(http.MethodPost, "http://192.168.1.5:19820/a2a/receive", strings.NewReader(`{"body":"loop","hop":`+strconv.Itoa(MaxHop+5)+`}`))
	r.RemoteAddr = "192.168.1.77:50000"
	r.Header.Set(HeaderPairingToken, tok)
	rec := httptest.NewRecorder()
	n.handleReceive(rec, r)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("over-cap hop /a2a/receive status = %d, want 422", rec.Code)
	}
	select {
	case m := <-got:
		t.Fatalf("over-cap hop message was delivered: %+v", m)
	default:
	}

	// A legitimate in-cap hop is accepted.
	r = httptest.NewRequest(http.MethodPost, "http://192.168.1.5:19820/a2a/receive", strings.NewReader(`{"body":"ok","hop":2,"from_agent_id":"ag-peer","from_addr":"192.168.1.77:19820"}`))
	r.RemoteAddr = "192.168.1.77:50000"
	r.Header.Set(HeaderPairingToken, tok)
	rec = httptest.NewRecorder()
	n.handleReceive(rec, r)
	if rec.Code != http.StatusOK {
		t.Fatalf("in-cap hop /a2a/receive status = %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
	select {
	case m := <-got:
		if m.Hop != 2 || m.Body != "ok" {
			t.Fatalf("unexpected delivered message: %+v", m)
		}
	case <-time.After(time.Second):
		t.Fatal("in-cap message was not delivered")
	}
}

func TestNodeListenerRejectsRebindingAndCrossOrigin(t *testing.T) {
	const tok = "pair-guard"
	n := NewNode("ag-guard", "Guard", "1")
	n.disableUDP = true
	n.SetPairingToken(tok)
	if err := n.Start(0); err != nil {
		t.Fatalf("start: %v", err)
	}
	defer n.Stop()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(n.Status().Identity.Port))

	do := func(method, path string, hdr map[string]string, host string) int {
		req, _ := http.NewRequest(method, "http://"+addr+path, bytes.NewBufferString(`{"body":"x"}`))
		if host != "" {
			req.Host = host
		}
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if code := do(http.MethodGet, "/a2a/identity", nil, ""); code != http.StatusOK {
		t.Fatalf("plain identity status = %d, want 200", code)
	}
	if code := do(http.MethodGet, "/a2a/identity", nil, "rebind.attacker.example"); code != http.StatusForbidden {
		t.Fatalf("rebinding Host status = %d, want 403", code)
	}
	if code := do(http.MethodPost, "/a2a/receive", map[string]string{"Origin": "https://attacker.example", HeaderPairingToken: tok}, ""); code != http.StatusForbidden {
		t.Fatalf("cross-origin receive status = %d, want 403", code)
	}
	if code := do(http.MethodPost, "/a2a/send", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", HeaderPairingToken: tok}, ""); code != http.StatusForbidden {
		t.Fatalf("no-cors cross-site send status = %d, want 403", code)
	}
}
