package lanhub

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	wsOpContinuation = 0x0
	wsOpText         = 0x1
	wsOpBinary       = 0x2
	wsOpClose        = 0x8
	wsOpPing         = 0x9
	wsOpPong         = 0xA
)

// WSConn is a low-latency, pure-Go RFC 6455 WebSocket connection tuned for LAN
// realtime games and collaborative cursors:
//   - TCP_NODELAY enabled immediately on upgrade/dial
//   - Separate Reliable Queue (events, RPC, join/leave, Agent actions) and
//     Single-Slot Overwritable Unreliable Tick Slot (latest cursor / world tick
//     always wins; stale queued ticks are dropped automatically so temporary
//     Wi-Fi jitter never causes head-of-line queue buildup or burst snaps).
type WSConn struct {
	conn     net.Conn
	br       *bufio.Reader
	isClient bool

	writeMu    sync.Mutex
	closed     atomic.Bool
	closeOnce  sync.Once
	doneCh     chan struct{}
	reliableCh chan []byte
	tickWakeCh chan struct{}

	tickMu     sync.Mutex
	latestTick []byte
}

func newWSConn(conn net.Conn, br *bufio.Reader, isClient bool) *WSConn {
	configureLowLatencyConn(conn)
	if br == nil {
		br = bufio.NewReaderSize(conn, 32<<10)
	}
	c := &WSConn{
		conn:       conn,
		br:         br,
		isClient:   isClient,
		doneCh:     make(chan struct{}),
		reliableCh: make(chan []byte, 128),
		tickWakeCh: make(chan struct{}, 1),
	}
	go c.writeLoop()
	return c
}

// UpgradeWS upgrades an HTTP request to a TCP_NODELAY WebSocket connection.
func UpgradeWS(w http.ResponseWriter, r *http.Request) (*WSConn, error) {
	if !headerContainsToken(r.Header, "Connection", "upgrade") ||
		!strings.EqualFold(strings.TrimSpace(r.Header.Get("Upgrade")), "websocket") {
		return nil, errors.New("not a websocket upgrade request")
	}
	key := strings.TrimSpace(r.Header.Get("Sec-WebSocket-Key"))
	if key == "" {
		return nil, errors.New("missing Sec-WebSocket-Key")
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		return nil, errors.New("response writer does not support hijacking")
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return nil, err
	}
	accept := computeWSAccept(key)
	resp := "HTTP/1.1 101 Switching Protocols\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Accept: " + accept + "\r\n\r\n"
	if _, err := conn.Write([]byte(resp)); err != nil {
		_ = conn.Close()
		return nil, err
	}
	var br *bufio.Reader
	if rw != nil {
		br = rw.Reader
	}
	return newWSConn(conn, br, false), nil
}

// DialWS connects to a ws:// or wss:// endpoint with TCP_NODELAY enabled. A
// wss:// server is verified the ordinary way, against the system's roots; for
// a self-signed LAN server use DialWSWithTLS with a pinned configuration.
func DialWS(ctx context.Context, rawURL string, headers map[string]string) (*WSConn, error) {
	return dialWS(ctx, rawURL, headers, nil)
}

// DialWSWithTLS is DialWS with the TLS configuration to use for a wss://
// endpoint, such as passport.PinnedTLSConfig. For ws:// it is not used.
func DialWSWithTLS(ctx context.Context, rawURL string, tlsCfg *tls.Config) (*WSConn, error) {
	return dialWS(ctx, rawURL, nil, tlsCfg)
}

// DialWSWithHeadersTLS is DialWSWithTLS with request headers, such as
// Authorization.
func DialWSWithHeadersTLS(ctx context.Context, rawURL string, headers map[string]string, tlsCfg *tls.Config) (*WSConn, error) {
	return dialWS(ctx, rawURL, headers, tlsCfg)
}

func dialWS(ctx context.Context, rawURL string, headers map[string]string, tlsCfg *tls.Config) (*WSConn, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	secure := false
	switch strings.ToLower(u.Scheme) {
	case "ws", "http":
	case "wss", "https":
		secure = true
	default:
		return nil, fmt.Errorf("websocket url must be ws:// or wss://, got %q", u.Scheme)
	}
	host := u.Host
	if u.Port() == "" {
		port := "80"
		if secure {
			port = "443"
		}
		host = net.JoinHostPort(u.Hostname(), port)
	}
	var d net.Dialer
	var conn net.Conn
	conn, err = d.DialContext(ctx, "tcp", host)
	if err != nil {
		return nil, err
	}
	configureLowLatencyConn(conn)
	if secure {
		cfg := tlsCfg
		if cfg == nil {
			cfg = &tls.Config{MinVersion: tls.VersionTLS12}
		}
		if cfg.ServerName == "" {
			cfg = cfg.Clone()
			cfg.ServerName = u.Hostname()
		}
		tc := tls.Client(conn, cfg)
		hctx := ctx
		if _, ok := ctx.Deadline(); !ok {
			var cancel context.CancelFunc
			hctx, cancel = context.WithTimeout(ctx, 8*time.Second)
			defer cancel()
		}
		if err := tc.HandshakeContext(hctx); err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("websocket tls handshake: %w", err)
		}
		conn = tc
	}

	keyBytes := make([]byte, 16)
	_, _ = rand.Read(keyBytes)
	wsKey := base64.StdEncoding.EncodeToString(keyBytes)

	reqURI := u.RequestURI()
	if reqURI == "" {
		reqURI = "/"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("GET %s HTTP/1.1\r\n", reqURI))
	sb.WriteString(fmt.Sprintf("Host: %s\r\n", u.Host))
	sb.WriteString("Upgrade: websocket\r\n")
	sb.WriteString("Connection: Upgrade\r\n")
	sb.WriteString("Sec-WebSocket-Version: 13\r\n")
	sb.WriteString(fmt.Sprintf("Sec-WebSocket-Key: %s\r\n", wsKey))
	for k, v := range headers {
		if !strings.ContainsAny(k+v, "\r\n") {
			sb.WriteString(fmt.Sprintf("%s: %s\r\n", k, v))
		}
	}
	sb.WriteString("\r\n")

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	} else {
		_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	}
	if _, err := conn.Write([]byte(sb.String())); err != nil {
		_ = conn.Close()
		return nil, err
	}
	br := bufio.NewReaderSize(conn, 32<<10)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = resp.Body.Close()
		_ = conn.Close()
		return nil, fmt.Errorf("websocket dial failed with HTTP %d", resp.StatusCode)
	}
	if resp.Header.Get("Sec-WebSocket-Accept") != computeWSAccept(wsKey) {
		_ = conn.Close()
		return nil, errors.New("invalid Sec-WebSocket-Accept")
	}
	return newWSConn(conn, br, true), nil
}

func computeWSAccept(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func headerContainsToken(h http.Header, key, token string) bool {
	for _, v := range h.Values(key) {
		for _, part := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(part), token) {
				return true
			}
		}
	}
	return false
}

// SendReliable enqueues a reliable JSON message (events, presence join/leave, Agent actions).
func (c *WSConn) SendReliable(v any) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.SendReliableRaw(raw)
}

// SendReliableRaw enqueues pre-serialized JSON text on the reliable channel.
func (c *WSConn) SendReliableRaw(raw []byte) error {
	if c.closed.Load() {
		return net.ErrClosed
	}
	cp := append([]byte(nil), raw...)
	select {
	case c.reliableCh <- cp:
		return nil
	case <-c.doneCh:
		return net.ErrClosed
	default:
		// Reliable queue full -> peer connection is dead/stalled; close rather than block room tick.
		_ = c.Close()
		return errors.New("websocket reliable queue overflow")
	}
}

// SendUnreliableTick overwrites the pending tick slot with the latest snapshot/cursor
// frame so stale intermediate ticks never accumulate behind a slow packet.
func (c *WSConn) SendUnreliableTick(v any) {
	if c.closed.Load() {
		return
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return
	}
	c.SendUnreliableTickRaw(raw)
}

// SendUnreliableTickRaw stores pre-serialized JSON in the single-slot latest-tick buffer.
func (c *WSConn) SendUnreliableTickRaw(raw []byte) {
	if c.closed.Load() {
		return
	}
	c.tickMu.Lock()
	c.latestTick = raw
	c.tickMu.Unlock()
	select {
	case c.tickWakeCh <- struct{}{}:
	default:
	}
}

func (c *WSConn) writeLoop() {
	pingTk := time.NewTicker(15 * time.Second)
	defer pingTk.Stop()
	for {
		// Always drain reliable messages with priority first.
		select {
		case <-c.doneCh:
			return
		case msg := <-c.reliableCh:
			if err := c.writeFrame(wsOpText, msg); err != nil {
				_ = c.Close()
				return
			}
			continue
		default:
		}

		select {
		case <-c.doneCh:
			return
		case msg := <-c.reliableCh:
			if err := c.writeFrame(wsOpText, msg); err != nil {
				_ = c.Close()
				return
			}
		case <-c.tickWakeCh:
			c.tickMu.Lock()
			tick := c.latestTick
			c.latestTick = nil
			c.tickMu.Unlock()
			if len(tick) > 0 {
				if err := c.writeFrame(wsOpText, tick); err != nil {
					_ = c.Close()
					return
				}
			}
		case <-pingTk.C:
			if err := c.writeFrame(wsOpPing, nil); err != nil {
				_ = c.Close()
				return
			}
		}
	}
}

func (c *WSConn) writeFrame(opcode byte, payload []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if c.closed.Load() {
		return net.ErrClosed
	}

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0F)
	maskBit := byte(0)
	if c.isClient {
		maskBit = 0x80
	}
	n := len(payload)
	pos := 2
	switch {
	case n < 126:
		hdr[1] = maskBit | byte(n)
	case n <= 65535:
		hdr[1] = maskBit | 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		pos = 4
	default:
		hdr[1] = maskBit | 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		pos = 10
	}

	var maskKey [4]byte
	var body []byte
	if c.isClient {
		_, _ = rand.Read(maskKey[:])
		copy(hdr[pos:pos+4], maskKey[:])
		pos += 4
		body = make([]byte, n)
		for i := 0; i < n; i++ {
			body[i] = payload[i] ^ maskKey[i&3]
		}
	} else {
		body = payload
	}

	_ = c.conn.SetWriteDeadline(time.Now().Add(4 * time.Second))
	if len(body) > 0 {
		bufs := net.Buffers{hdr[:pos], body}
		if _, err := bufs.WriteTo(c.conn); err != nil {
			return err
		}
	} else {
		if _, err := c.conn.Write(hdr[:pos]); err != nil {
			return err
		}
	}
	return nil
}

// SendBinary writes a raw binary WebSocket frame directly using writev (TCP_NODELAY) for
// zero-copy low-latency tile/frame streaming.
func (c *WSConn) SendBinary(payload []byte) error {
	return c.writeFrame(wsOpBinary, payload)
}

// ReadMessage reads the next complete text or binary WebSocket message, handling
// fragmentation and control frames (ping/pong/close) transparently.
func (c *WSConn) ReadMessage() ([]byte, error) {
	_, payload, err := c.ReadMessageTyped()
	return payload, err
}

// ReadMessageTyped reads the next complete WebSocket message and reports whether it was binary.
func (c *WSConn) ReadMessageTyped() (bool, []byte, error) {
	var msgBuf []byte
	isBinary := false
	for {
		if c.closed.Load() {
			return false, nil, net.ErrClosed
		}
		_ = c.conn.SetReadDeadline(time.Now().Add(75 * time.Second))
		var b01 [2]byte
		if _, err := io.ReadFull(c.br, b01[:]); err != nil {
			return false, nil, err
		}
		fin := (b01[0] & 0x80) != 0
		opcode := b01[0] & 0x0F
		masked := (b01[1] & 0x80) != 0
		length := uint64(b01[1] & 0x7F)

		switch length {
		case 126:
			var ext [2]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return false, nil, err
			}
			length = uint64(binary.BigEndian.Uint16(ext[:]))
		case 127:
			var ext [8]byte
			if _, err := io.ReadFull(c.br, ext[:]); err != nil {
				return false, nil, err
			}
			length = binary.BigEndian.Uint64(ext[:])
		}
		if length > 16<<20 {
			_ = c.Close()
			return false, nil, errors.New("websocket frame exceeds 16MB limit")
		}
		var maskKey [4]byte
		if masked {
			if _, err := io.ReadFull(c.br, maskKey[:]); err != nil {
				return false, nil, err
			}
		}
		payload := make([]byte, int(length))
		if length > 0 {
			if _, err := io.ReadFull(c.br, payload); err != nil {
				return false, nil, err
			}
			if masked {
				for i := range payload {
					payload[i] ^= maskKey[i&3]
				}
			}
		}

		switch opcode {
		case wsOpClose:
			_ = c.Close()
			return false, nil, io.EOF
		case wsOpPing:
			_ = c.writeFrame(wsOpPong, payload)
			continue
		case wsOpPong:
			continue
		case wsOpText, wsOpBinary:
			isBinary = opcode == wsOpBinary
			msgBuf = append(msgBuf[:0], payload...)
			if fin {
				return isBinary, msgBuf, nil
			}
		case wsOpContinuation:
			msgBuf = append(msgBuf, payload...)
			if len(msgBuf) > 16<<20 {
				_ = c.Close()
				return false, nil, errors.New("fragmented websocket message exceeds 16MB limit")
			}
			if fin {
				return isBinary, msgBuf, nil
			}
		}
	}
}

// Close shuts down the WebSocket connection idempotently.
func (c *WSConn) Close() error {
	var err error
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		close(c.doneCh)
		c.writeMu.Lock()
		_ = c.conn.SetWriteDeadline(time.Now().Add(200 * time.Millisecond))
		hdr := []byte{0x80 | wsOpClose, 0x00}
		if c.isClient {
			hdr = []byte{0x80 | wsOpClose, 0x80, 0, 0, 0, 0}
		}
		_, _ = c.conn.Write(hdr)
		c.writeMu.Unlock()
		err = c.conn.Close()
	})
	return err
}

func (c *WSConn) Done() <-chan struct{} {
	return c.doneCh
}
