package a2a

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"sync"
	"time"
)

// The pairing check.
//
// The pairing token is a secret two nodes share. Sending it to an address
// only because something there answered /a2a/identity with the right name
// hands it to whoever is listening. So before a node puts the token on a
// request, the other side must prove that it already holds it:
//
//	POST /a2a/pair  {"nonce": N, "mac": HMAC(token, "client", N)}
//	200             {"proof": HMAC(token, "server", N, <the address it listens on>)}
//	401             the caller's mac is wrong, or no token is configured here
//
// The proof covers the address the connection reached. A node in the middle
// that passes the question on to a real pair gets a proof for that pair's
// address, not for its own, and the asker compares it with the address it is
// actually connected to.
const (
	pairDomain      = "agentlite-a2a-pair-v1"
	pairVerifiedTTL = 5 * time.Minute
	pairRatePerMin  = 30
)

type verifiedPeer struct {
	until time.Time
	token string // the token the proof was made with
}

func pairMAC(token, role, nonce, addr string) string {
	m := hmac.New(sha256.New, []byte(token))
	_, _ = io.WriteString(m, pairDomain+"\n"+role+"\n"+
		strconv.Itoa(len(nonce))+":"+nonce+"\n"+
		strconv.Itoa(len(addr))+":"+addr+"\n")
	return hex.EncodeToString(m.Sum(nil))
}

// rateWindow counts events per key over a sliding window.
type rateWindow struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

// allow records one event for key and reports whether it stays within limit
// events per window.
func (rw *rateWindow) allow(key string, limit int, window time.Duration, now time.Time) bool {
	rw.mu.Lock()
	defer rw.mu.Unlock()
	if rw.hits == nil {
		rw.hits = map[string][]time.Time{}
	}
	if len(rw.hits) > 2048 {
		for k, list := range rw.hits {
			if len(list) == 0 || now.Sub(list[len(list)-1]) > window {
				delete(rw.hits, k)
			}
		}
	}
	list := rw.hits[key]
	kept := list[:0]
	for _, t := range list {
		if now.Sub(t) <= window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= limit {
		rw.hits[key] = kept
		return false
	}
	rw.hits[key] = append(kept, now)
	return true
}

func remoteIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || host == "" {
		return r.RemoteAddr
	}
	return host
}

// listenerAddr is the address this request's connection reached here.
func listenerAddr(r *http.Request) string {
	if a, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && a != nil {
		return a.String()
	}
	return r.Host
}

func (n *Node) handlePair(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !n.limiter.allow("pair/"+remoteIP(r), pairRatePerMin, time.Minute, time.Now()) {
		http.Error(w, "too many pairing checks; wait a minute", http.StatusTooManyRequests)
		return
	}
	tok := n.PairingToken()
	if tok == "" {
		n.writeUnauthorized(w)
		return
	}
	var req struct {
		Nonce string `json:"nonce"`
		MAC   string `json:"mac"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		http.Error(w, "invalid JSON: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(req.Nonce) < 16 || len(req.Nonce) > 128 {
		http.Error(w, "nonce must be 16-128 characters", http.StatusBadRequest)
		return
	}
	if !hmac.Equal([]byte(req.MAC), []byte(pairMAC(tok, "client", req.Nonce, ""))) {
		n.writeUnauthorized(w)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"proof":    pairMAC(tok, "server", req.Nonce, listenerAddr(r)),
		"agent_id": n.Status().Identity.AgentID,
	})
}

func (n *Node) peerVerified(addr, tok string) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	v, ok := n.verified[addr]
	return ok && v.token == tok && time.Now().Before(v.until)
}

func (n *Node) forgetVerified(addr string) {
	n.mu.Lock()
	delete(n.verified, addr)
	n.mu.Unlock()
}

// verifyPeerPairing makes sure the node at addr holds this node's pairing
// token, asking it when the last proof is older than pairVerifiedTTL. The
// token itself is not sent. With no token configured here there is nothing to
// protect and nothing to check.
func (n *Node) verifyPeerPairing(ctx context.Context, addr string) error {
	tok := n.PairingToken()
	if tok == "" || n.peerVerified(addr, tok) {
		return nil
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return err
	}
	nonce := hex.EncodeToString(raw[:])
	body, _ := json.Marshal(map[string]string{"nonce": nonce, "mac": pairMAC(tok, "client", nonce, "")})

	var reached string
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if info.Conn != nil && info.Conn.RemoteAddr() != nil {
			reached = info.Conn.RemoteAddr().String()
		}
	}}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, "http://"+addr+"/a2a/pair", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	// A connection of its own: the address the proof must name is the one of
	// this very connection.
	client := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, Proxy: nil}}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("pairing check with %s: %w", addr, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		return fmt.Errorf("peer %s cannot prove that it holds the pairing token (HTTP %d): it runs an older Agent Lite", addr, resp.StatusCode)
	case resp.StatusCode != http.StatusOK:
		return fmt.Errorf("peer %s refused the pairing check (HTTP %d): the pairing tokens do not match, or it has none", addr, resp.StatusCode)
	}
	var out struct {
		Proof string `json:"proof"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&out); err != nil {
		return fmt.Errorf("pairing check with %s: %w", addr, err)
	}
	if reached == "" {
		reached = addr
	}
	if !hmac.Equal([]byte(out.Proof), []byte(pairMAC(tok, "server", nonce, reached))) {
		return fmt.Errorf("peer %s failed the pairing check: its proof is not for this connection, so the pairing token was not sent", addr)
	}
	n.mu.Lock()
	if n.verified == nil {
		n.verified = map[string]verifiedPeer{}
	}
	n.verified[addr] = verifiedPeer{until: time.Now().Add(pairVerifiedTTL), token: tok}
	n.mu.Unlock()
	return nil
}
