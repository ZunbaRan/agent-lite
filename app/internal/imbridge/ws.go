package imbridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A small RFC 6455 client over net/http: the transport does the dial, the
// proxy and TLS, and hands over the connection of a 101 answer. Written here
// rather than using x/net/websocket because Discord's reconnect rules depend
// on the close code, which that package does not report.

const (
	wsText   byte = 1
	wsBinary byte = 2
	wsClose  byte = 8
	wsPing   byte = 9
	wsPong   byte = 10

	wsHandshakeTimeout = 20 * time.Second
	wsWriteTimeout     = 15 * time.Second
	wsDefaultLimit     = 16 << 20
)

var wsTransport = sync.OnceValue(func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ForceAttemptHTTP2 = false
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	t.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	return t
})

// wsCloseError is a close frame from the server.
type wsCloseError struct {
	Code   int
	Reason string
}

func (e *wsCloseError) Error() string {
	if e.Reason != "" {
		return fmt.Sprintf("websocket closed by server (%d: %s)", e.Code, e.Reason)
	}
	return fmt.Sprintf("websocket closed by server (%d)", e.Code)
}

// wsHandshakeError is an answer other than 101.
type wsHandshakeError struct {
	Status int
	Header http.Header
}

func (e *wsHandshakeError) Error() string {
	return fmt.Sprintf("websocket handshake refused: HTTP %d", e.Status)
}

type wsConn struct {
	rwc  io.ReadWriteCloser
	br   *bufio.Reader
	mask bool // clients mask what they send

	limit int64
	// idle, when set, closes a connection that sends nothing for so long.
	idle time.Duration

	wmu    sync.Mutex
	closed atomic.Bool
	stop   func() bool
	cancel context.CancelFunc
}

// wsDial opens rawURL (ws, wss, http or https). Errors never carry the URL,
// which holds a ticket on several platforms.
func wsDial(ctx context.Context, rt http.RoundTripper, rawURL string, hdr http.Header) (*wsConn, error) {
	if rest, ok := strings.CutPrefix(rawURL, "ws"); ok {
		rawURL = "http" + rest
	}
	reqCtx, cancel := context.WithCancel(ctx)
	timer := time.AfterFunc(wsHandshakeTimeout, cancel)
	defer timer.Stop()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		cancel()
		return nil, errors.New("invalid websocket address")
	}
	for k, v := range hdr {
		req.Header[k] = v
	}
	var nonce [16]byte
	_, _ = rand.Read(nonce[:])
	key := base64.StdEncoding.EncodeToString(nonce[:])
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", key)
	if rt == nil {
		rt = wsTransport()
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		cancel()
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("websocket dial: %w", stripURL(err))
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		resp.Body.Close()
		cancel()
		return nil, &wsHandshakeError{Status: resp.StatusCode, Header: resp.Header}
	}
	rwc, ok := resp.Body.(io.ReadWriteCloser)
	if !ok || resp.Header.Get("Sec-WebSocket-Accept") != wsAccept(key) {
		resp.Body.Close()
		cancel()
		return nil, errors.New("websocket handshake: bad accept key")
	}
	c := &wsConn{rwc: rwc, br: bufio.NewReader(rwc), mask: true, limit: wsDefaultLimit}
	c.cancel = cancel
	c.stop = context.AfterFunc(ctx, c.shut)
	return c, nil
}

func wsAccept(key string) string {
	sum := sha1.Sum([]byte(key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	return base64.StdEncoding.EncodeToString(sum[:])
}

func (c *wsConn) shut() {
	if c.closed.CompareAndSwap(false, true) {
		_ = c.rwc.Close()
		if c.cancel != nil {
			c.cancel()
		}
	}
}

// Read returns the next text or binary message; pings are answered here.
func (c *wsConn) Read() (op byte, data []byte, err error) {
	defer func() {
		if err != nil {
			c.shut()
		}
	}()
	var msgOp byte
	for {
		fin, op, payload, err := c.readFrame(int64(len(data)))
		if err != nil {
			return 0, nil, err
		}
		switch op {
		case wsPing:
			if err := c.Write(wsPong, payload); err != nil {
				return 0, nil, err
			}
			continue
		case wsPong:
			continue
		case wsClose:
			ce := &wsCloseError{Code: 1005}
			if len(payload) >= 2 {
				ce.Code = int(binary.BigEndian.Uint16(payload))
				ce.Reason = strings.ToValidUTF8(string(payload[2:]), "")
				_ = c.Write(wsClose, payload[:2])
			}
			return 0, nil, ce
		case 0:
			if msgOp == 0 {
				return 0, nil, errors.New("websocket: continuation without a message")
			}
		case wsText, wsBinary:
			if msgOp != 0 {
				return 0, nil, errors.New("websocket: message inside a message")
			}
			msgOp = op
		default:
			return 0, nil, errors.New("websocket: unknown opcode")
		}
		data = append(data, payload...)
		if fin {
			return msgOp, data, nil
		}
	}
}

func (c *wsConn) readFrame(have int64) (fin bool, op byte, payload []byte, err error) {
	if c.idle > 0 {
		t := time.AfterFunc(c.idle, c.shut)
		defer t.Stop()
	}
	var h [2]byte
	if _, err = io.ReadFull(c.br, h[:]); err != nil {
		return
	}
	fin, op = h[0]&0x80 != 0, h[0]&0x0f
	if h[0]&0x70 != 0 {
		err = errors.New("websocket: reserved bits set")
		return
	}
	n := int64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err = io.ReadFull(c.br, b[:]); err != nil {
			return
		}
		n = int64(binary.BigEndian.Uint64(b[:]))
	}
	if op >= 8 && (n > 125 || !fin) {
		err = errors.New("websocket: bad control frame")
		return
	}
	if n < 0 || n > c.limit-have {
		err = errors.New("websocket: message too large")
		return
	}
	var key [4]byte
	masked := h[1]&0x80 != 0
	if masked {
		if _, err = io.ReadFull(c.br, key[:]); err != nil {
			return
		}
	}
	payload = make([]byte, n)
	if _, err = io.ReadFull(c.br, payload); err != nil {
		return
	}
	if masked {
		for i := range payload {
			payload[i] ^= key[i&3]
		}
	}
	return
}

// Write sends one unfragmented message or control frame.
func (c *wsConn) Write(op byte, data []byte) error {
	buf := make([]byte, 0, len(data)+14)
	buf = append(buf, 0x80|op)
	m := byte(0)
	if c.mask {
		m = 0x80
	}
	switch n := len(data); {
	case n < 126:
		buf = append(buf, m|byte(n))
	case n < 1<<16:
		buf = append(buf, m|126)
		buf = binary.BigEndian.AppendUint16(buf, uint16(n))
	default:
		buf = append(buf, m|127)
		buf = binary.BigEndian.AppendUint64(buf, uint64(n))
	}
	if c.mask {
		var key [4]byte
		_, _ = rand.Read(key[:])
		buf = append(buf, key[:]...)
		at := len(buf)
		buf = append(buf, data...)
		for i := range data {
			buf[at+i] ^= key[i&3]
		}
	} else {
		buf = append(buf, data...)
	}
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.closed.Load() {
		return errors.New("websocket is closed")
	}
	// A peer that stopped reading must not block the writer for good.
	t := time.AfterFunc(wsWriteTimeout, c.shut)
	defer t.Stop()
	_, err := c.rwc.Write(buf)
	return err
}

// Close says goodbye with code and drops the connection.
func (c *wsConn) Close(code int) {
	if !c.closed.Load() {
		_ = c.Write(wsClose, binary.BigEndian.AppendUint16(nil, uint16(code)))
	}
	if c.stop != nil {
		c.stop()
	}
	c.shut()
}
