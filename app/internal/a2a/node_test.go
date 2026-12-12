package a2a

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestTwoNodesExposeDiscoverAndExchangeMessages(t *testing.T) {
	nodeA := NewNode("ag-alice", "Alice 助理", "0.8.2")
	nodeA.disableUDP = true
	nodeB := NewNode("ag-bob", "Bob 助理", "0.8.2")
	nodeB.disableUDP = true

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

	// 2. Missing token on protected endpoints -> 401 Unauthorized.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/a2a/receive", `{"body":"unauth"}`},
		{http.MethodPost, "/a2a/send", `{"target":"127.0.0.1:1","body":"unauth"}`},
		{http.MethodGet, "/a2a/peers", ""},
	} {
		req, _ := http.NewRequest(tc.method, "http://"+bAddr+tc.path, bytes.NewBufferString(tc.body))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s (missing token): %v", tc.method, tc.path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s %s missing token status = %d, want 401", tc.method, tc.path, resp.StatusCode)
		}

		// Wrong token -> 401 Unauthorized.
		reqWrong, _ := http.NewRequest(tc.method, "http://"+bAddr+tc.path, bytes.NewBufferString(tc.body))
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

	// 5. Clearing pairing token restores backward-compatible open access.
	nodeB.SetPairingToken("")
	if nodeB.Status().PairingEnabled {
		t.Fatalf("expected PairingEnabled=false after clearing token")
	}
	if _, _, err := nodeRogue.Send(ctx, bAddr, "open", "now allowed", "chat", "", ""); err != nil {
		t.Fatalf("expected open access when receiver pairing token is empty, got: %v", err)
	}
}
