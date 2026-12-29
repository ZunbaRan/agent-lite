package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/passport"
)

// fakePeer is something on the LAN that answers /a2a/identity like a node
// and records what it is sent.
type fakePeer struct {
	*httptest.Server
	mu       sync.Mutex
	tokens   []string // every pairing token header it was shown
	received int      // POST /a2a/receive calls
}

func (f *fakePeer) addr() string { return strings.TrimPrefix(f.URL, "http://") }

func (f *fakePeer) seen() (tokens []string, received int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tokens...), f.received
}

// newFakePeer starts a fake peer. pair, when not nil, answers POST /a2a/pair.
func newFakePeer(t *testing.T, agentID string, pair http.HandlerFunc) *fakePeer {
	t.Helper()
	f := &fakePeer{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if tok := r.Header.Get(HeaderPairingToken); tok != "" {
			f.tokens = append(f.tokens, tok)
		}
		if r.URL.Path == "/a2a/receive" {
			f.received++
		}
		f.mu.Unlock()
		switch r.URL.Path {
		case "/a2a/identity":
			_ = json.NewEncoder(w).Encode(Identity{AgentID: agentID, AgentName: "Fake " + agentID, Status: "online"})
		case "/a2a/pair":
			if pair == nil {
				http.NotFound(w, r)
				return
			}
			pair(w, r)
		case "/a2a/receive":
			_ = json.NewEncoder(w).Encode(ReceiveAck{OK: true, ReceiverID: agentID})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func TestPairingTokenNeverLeavesForUnprovenPeers(t *testing.T) {
	const tok = "pair-never-leaks-0123456789"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	a := NewNode("ag-a", "A", "1")
	a.disableUDP = true
	a.SetPairingToken(tok)
	if err := a.Start(0); err != nil {
		t.Fatalf("start A: %v", err)
	}
	defer a.Stop()

	// 1. Discovery: probing and re-verifying show no token.
	old := newFakePeer(t, "ag-old", nil)
	if _, err := a.ProbePeer(ctx, old.addr(), true); err != nil {
		t.Fatalf("ProbePeer: %v", err)
	}
	a.Discover(ctx, 0)
	if toks, _ := old.seen(); len(toks) != 0 {
		t.Fatalf("discovery sent the pairing token: %v", toks)
	}

	// 2. A node that cannot run the pairing check gets neither the token nor
	// the message.
	if _, _, err := a.Send(ctx, old.addr(), "", "secret", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "older Agent Lite") {
		t.Fatalf("sending to a node without /a2a/pair: got %v", err)
	}
	if toks, n := old.seen(); len(toks) != 0 || n != 0 {
		t.Fatalf("an unproven peer was sent the token %v or the message (%d)", toks, n)
	}

	// 3. A node that answers the check with nonsense.
	liar := newFakePeer(t, "ag-liar", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"proof": strings.Repeat("0", 64)})
	})
	if _, _, err := a.Send(ctx, liar.addr(), "", "secret", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "pairing check") {
		t.Fatalf("sending to a node with a made-up proof: got %v", err)
	}
	if toks, n := liar.seen(); len(toks) != 0 || n != 0 {
		t.Fatalf("a lying peer was sent the token %v or the message (%d)", toks, n)
	}

	// 4. A node in the middle that passes the check on to a real pair: the
	// proof it brings back is for the pair's address, not its own.
	b := NewNode("ag-b", "B", "1")
	b.disableUDP = true
	b.SetPairingToken(tok)
	gotB := make(chan Message, 1)
	b.SetCallbacks(func(m Message) { gotB <- m }, nil)
	if err := b.Start(0); err != nil {
		t.Fatalf("start B: %v", err)
	}
	defer b.Stop()
	bAddr := b.Status().Identity.Addr()
	relay := newFakePeer(t, "ag-relay", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		resp, err := http.Post("http://"+bAddr+"/a2a/pair", "application/json", bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	if _, _, err := a.Send(ctx, relay.addr(), "", "secret", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "not for this connection") {
		t.Fatalf("sending through a relay: got %v", err)
	}
	if toks, n := relay.seen(); len(toks) != 0 || n != 0 {
		t.Fatalf("the relay was sent the token %v or the message (%d)", toks, n)
	}

	// 5. The real pair still gets its message.
	if _, _, err := a.Send(ctx, bAddr, "", "hello B", "chat", "", ""); err != nil {
		t.Fatalf("send to the real pair: %v", err)
	}
	select {
	case m := <-gotB:
		if m.Body != "hello B" {
			t.Fatalf("unexpected message: %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the real pair did not get the message")
	}

	// 6. A changed token forgets every proof: the old pair must prove again,
	// and cannot.
	a.SetPairingToken(tok + "-rotated")
	if _, _, err := a.Send(ctx, bAddr, "", "after rotation", "chat", "", ""); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("after rotating the token: got %v", err)
	}
}

func TestPairEndpointFailsClosed(t *testing.T) {
	n := NewNode("ag-p", "P", "1")
	post := func(body string) int {
		r := httptest.NewRequest(http.MethodPost, "http://192.168.1.5:19820/a2a/pair", strings.NewReader(body))
		r.RemoteAddr = "192.168.1.77:50000"
		rec := httptest.NewRecorder()
		n.handlePair(rec, r)
		return rec.Code
	}
	nonce := strings.Repeat("a", 32)
	good := func(tok string) string {
		b, _ := json.Marshal(map[string]string{"nonce": nonce, "mac": pairMAC(tok, "client", nonce, "")})
		return string(b)
	}
	if code := post(good("anything")); code != http.StatusUnauthorized {
		t.Fatalf("a node with no token must refuse the check, got %d", code)
	}
	n.SetPairingToken("s3cret-token")
	if code := post(good("other-token")); code != http.StatusUnauthorized {
		t.Fatalf("a wrong mac must be refused, got %d", code)
	}
	if code := post(`{"nonce":"short","mac":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("a short nonce must be refused, got %d", code)
	}
	if code := post(good("s3cret-token")); code != http.StatusOK {
		t.Fatalf("the right mac must be answered, got %d", code)
	}
	// The limit holds whatever the caller sends.
	last := 0
	for i := 0; i < pairRatePerMin+2; i++ {
		last = post(good("other-token"))
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("pairing checks must be rate limited, got %d", last)
	}
}

func TestKnockToJoin(t *testing.T) {
	const tok = "pair-knock-0123456789abcdef"
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	host := NewNode("ag-host", "Host", "1")
	host.disableUDP = true
	changes := make(chan struct{}, 16)
	host.SetCallbacks(nil, func() {
		select {
		case changes <- struct{}{}:
		default:
		}
	})
	if err := host.Start(0); err != nil {
		t.Fatalf("start host: %v", err)
	}
	defer host.Stop()
	hostAddr := host.Status().Identity.Addr()

	guest := NewNode("ag-guest", "Guest", "1")
	guest.disableUDP = true
	if err := guest.Start(0); err != nil {
		t.Fatalf("start guest: %v", err)
	}
	defer guest.Stop()
	pp, err := passport.SaveProfile(t.TempDir(), "Mia", "mia", "")
	if err != nil {
		t.Fatalf("passport: %v", err)
	}

	ticket, err := guest.Knock(ctx, hostAddr, pp)
	if err != nil {
		t.Fatalf("Knock: %v", err)
	}
	if ticket.HostAgentID != "ag-host" || ticket.ID == "" {
		t.Fatalf("unexpected ticket: %+v", ticket)
	}
	knocks := host.ListKnocks()
	if len(knocks) != 1 || knocks[0].PersonID != pp.PersonID || knocks[0].DeviceID != pp.DeviceID ||
		knocks[0].DisplayName != "Mia" || knocks[0].AgentID != "ag-guest" || knocks[0].Status != "pending" || knocks[0].Addr == "" {
		t.Fatalf("the host must see who knocks: %+v", knocks)
	}
	if res, err := guest.PollKnock(ctx, ticket); err != nil || res.Status != "pending" || res.PairingToken != "" {
		t.Fatalf("a knock nobody answered is pending: %v %+v", err, res)
	}

	// A host with no token has nothing to give.
	if err := host.ApproveKnock(ticket.ID); err == nil {
		t.Fatalf("approving without a pairing token must fail")
	}
	host.SetPairingToken(tok)
	if err := host.ApproveKnock("knock_nope"); err == nil {
		t.Fatalf("approving an unknown knock must fail")
	}
	if err := host.ApproveKnock(ticket.ID); err != nil {
		t.Fatalf("ApproveKnock: %v", err)
	}

	// What is on the wire is sealed: the token is not in it.
	resp, err := http.Get("http://" + hostAddr + "/a2a/knock/" + ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || strings.Contains(string(wire), tok) || !strings.Contains(string(wire), `"sealed"`) {
		t.Fatalf("the answer must carry the token sealed, never in clear: %d %s", resp.StatusCode, wire)
	}
	// Somebody else who learned the knock's ID cannot open it.
	thief := &KnockTicket{ID: ticket.ID, Addr: ticket.Addr}
	if _, err := guest.PollKnock(ctx, thief); err == nil {
		t.Fatalf("a ticket without its key must not open the answer")
	}

	res, err := guest.PollKnock(ctx, ticket)
	if err != nil || res.Status != "approved" || res.PairingToken != tok {
		t.Fatalf("the approved knocker must get the token: %v %+v", err, res)
	}
	guest.SetPairingToken(res.PairingToken)
	got := make(chan Message, 1)
	host.SetCallbacks(func(m Message) { got <- m }, nil)
	if _, _, err := guest.Send(ctx, hostAddr, "", "let in", "chat", "", ""); err != nil {
		t.Fatalf("the paired guest must be able to send: %v", err)
	}
	select {
	case m := <-got:
		if m.Body != "let in" {
			t.Fatalf("unexpected message: %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the host did not get the guest's message")
	}
	select {
	case <-changes:
	default:
		t.Fatalf("a knock must tell the host's UI that something changed")
	}

	// Deny: the second knocker stays out.
	other, err := passport.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stranger := NewNode("ag-stranger", "Stranger", "1")
	t2, err := stranger.Knock(ctx, hostAddr, other)
	if err != nil {
		t.Fatalf("second Knock: %v", err)
	}
	if err := host.DenyKnock(t2.ID); err != nil {
		t.Fatalf("DenyKnock: %v", err)
	}
	if res, err := stranger.PollKnock(ctx, t2); err != nil || res.Status != "denied" || res.PairingToken != "" {
		t.Fatalf("a denied knock gives nothing: %v %+v", err, res)
	}
	if err := host.ApproveKnock(t2.ID); err == nil {
		t.Fatalf("a denied knock cannot be approved afterwards")
	}
	if _, err := stranger.Knock(ctx, hostAddr, nil); err == nil {
		t.Fatalf("knocking without a passport must fail")
	}
}

func TestKnockRejectsForgeriesReplaysAndFloods(t *testing.T) {
	host := NewNode("ag-host2", "Host", "1")
	host.SetPairingToken("pair-knock-forgery-0123456789")
	pp, err := passport.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := passport.LoadOrCreate(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	// build signs a knock for targetAgent the way Knock does.
	build := func(signer *passport.Passport, targetAgent string, at time.Time) knockRequest {
		key := make([]byte, 32)
		key[0] = 9 // any 32 bytes are an X25519 public key
		nonce := strconv.FormatInt(at.UnixMilli(), 10) + "." + strings.Repeat("ab", 12) + "." + b64url.EncodeToString(key)
		sig, err := signer.SignChallenge(nonce, targetAgent, "", passport.PurposeKnock)
		if err != nil {
			t.Fatalf("sign: %v", err)
		}
		return knockRequest{PersonID: signer.PersonID, DevicePub: signer.DevicePub, DeviceCert: signer.DeviceCert, DisplayName: "X", Nonce: nonce, Sig: sig}
	}
	post := func(ip string, req knockRequest) int {
		raw, _ := json.Marshal(req)
		r := httptest.NewRequest(http.MethodPost, "http://192.168.1.5:19820/a2a/knock", bytes.NewReader(raw))
		r.RemoteAddr = ip + ":50000"
		rec := httptest.NewRecorder()
		host.handleKnock(rec, r)
		return rec.Code
	}
	now := time.Now()

	// Signed for another node: a knock cannot be passed on.
	if code := post("10.0.0.1", build(pp, "ag-somebody-else", now)); code != http.StatusUnauthorized {
		t.Fatalf("a knock signed for another node: got %d, want 401", code)
	}
	// Somebody else's person id on one's own signature.
	forged := build(other, "ag-host2", now)
	forged.PersonID = pp.PersonID
	if code := post("10.0.0.1", forged); code != http.StatusUnauthorized {
		t.Fatalf("a knock claiming another person: got %d, want 401", code)
	}
	// A key swapped after signing.
	swapped := build(pp, "ag-host2", now)
	parts := strings.Split(swapped.Nonce, ".")
	swapped.Nonce = parts[0] + "." + parts[1] + "." + b64url.EncodeToString(bytes.Repeat([]byte{7}, 32))
	if code := post("10.0.0.1", swapped); code != http.StatusUnauthorized {
		t.Fatalf("a knock whose key was swapped: got %d, want 401", code)
	}
	// An old knock.
	if code := post("10.0.0.1", build(pp, "ag-host2", now.Add(-time.Hour))); code != http.StatusBadRequest {
		t.Fatalf("a stale knock: got %d, want 400", code)
	}
	if len(host.ListKnocks()) != 0 {
		t.Fatalf("a refused knock must not be listed: %+v", host.ListKnocks())
	}

	// A good knock is taken once.
	good := build(pp, "ag-host2", now)
	if code := post("10.0.0.2", good); code != http.StatusAccepted {
		t.Fatalf("a good knock: got %d, want 202", code)
	}
	if code := post("10.0.0.2", good); code != http.StatusConflict {
		t.Fatalf("the same knock again: got %d, want 409", code)
	}
	// Knocking again from the same device replaces the open knock.
	if code := post("10.0.0.2", build(pp, "ag-host2", now.Add(time.Second))); code != http.StatusAccepted {
		t.Fatalf("a second knock of the same device: got %d, want 202", code)
	}
	if ks := host.ListKnocks(); len(ks) != 1 || ks[0].PersonID != pp.PersonID {
		t.Fatalf("one open knock per device: %+v", ks)
	}

	// One address cannot flood the host's list.
	last := 0
	for i := 0; i < knockRatePerMin+2; i++ {
		last = post("10.0.0.3", build(other, "ag-host2", now.Add(time.Duration(i)*time.Millisecond)))
	}
	if last != http.StatusTooManyRequests {
		t.Fatalf("knocks must be rate limited per address, got %d", last)
	}
	if ks := host.ListKnocks(); len(ks) != 2 {
		t.Fatalf("a flood from one device leaves one knock: %+v", ks)
	}
}
