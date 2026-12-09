package a2a

import (
	"context"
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
