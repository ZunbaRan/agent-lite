package imbridge

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// Feishu's long connection: the app asks for a wss address and gets its
// events there, in "pbbp2" protobuf frames. The protocol follows Lark's Go
// SDK (github.com/larksuite/oapi-sdk-go/v3/ws, MIT License, Copyright (c)
// 2022 Lark Technologies Pte. Ltd.); the code is our own.

const (
	pbControl = 0 // Method of ping and pong
	pbData    = 1

	feishuPingEvery   = 2 * time.Minute
	feishuHealthEvery = 5 * time.Minute
	maxFrameParts     = 256
	maxPendingParts   = 16
	partsKeep         = time.Minute
)

type pbHeader struct{ Key, Value string }

// pbFrame is pbbp2.Frame.
type pbFrame struct {
	SeqID           uint64 // 1
	LogID           uint64 // 2
	Service         int32  // 3
	Method          int32  // 4
	Headers         []pbHeader
	PayloadEncoding string // 6
	PayloadType     string // 7
	Payload         []byte // 8
	LogIDNew        string // 9
}

func (f *pbFrame) header(key string) string {
	for _, h := range f.Headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}

func pbVarint(b []byte, field int, v uint64) []byte {
	return binary.AppendUvarint(binary.AppendUvarint(b, uint64(field)<<3), v)
}

func pbBytes[T string | []byte](b []byte, field int, v T) []byte {
	b = binary.AppendUvarint(b, uint64(field)<<3|2)
	return append(binary.AppendUvarint(b, uint64(len(v))), v...)
}

func (f *pbFrame) marshal() []byte {
	// 1 to 4 are required in the schema: written even when zero.
	b := pbVarint(nil, 1, f.SeqID)
	b = pbVarint(b, 2, f.LogID)
	b = pbVarint(b, 3, uint64(int64(f.Service)))
	b = pbVarint(b, 4, uint64(int64(f.Method)))
	for _, h := range f.Headers {
		b = pbBytes(b, 5, pbBytes(pbBytes([]byte(nil), 1, h.Key), 2, h.Value))
	}
	if f.PayloadEncoding != "" {
		b = pbBytes(b, 6, f.PayloadEncoding)
	}
	if f.PayloadType != "" {
		b = pbBytes(b, 7, f.PayloadType)
	}
	if f.Payload != nil {
		b = pbBytes(b, 8, f.Payload)
	}
	if f.LogIDNew != "" {
		b = pbBytes(b, 9, f.LogIDNew)
	}
	return b
}

var errPB = errors.New("malformed protobuf frame")

// pbFields calls f for every field; v is set for numbers, data for bytes.
func pbFields(b []byte, f func(field int, v uint64, data []byte) error) error {
	for len(b) > 0 {
		tag, n := binary.Uvarint(b)
		if n <= 0 || tag>>3 == 0 || tag>>3 > 1<<29 {
			return errPB
		}
		b = b[n:]
		var v uint64
		var data []byte
		switch tag & 7 {
		case 0:
			if v, n = binary.Uvarint(b); n <= 0 {
				return errPB
			}
			b = b[n:]
		case 1, 5:
			size := 8
			if tag&7 == 5 {
				size = 4
			}
			if len(b) < size {
				return errPB
			}
			b = b[size:]
			continue // no field we know has these
		case 2:
			size, n := binary.Uvarint(b)
			if n <= 0 || size > uint64(len(b)-n) {
				return errPB
			}
			data, b = b[n:n+int(size)], b[n+int(size):]
		default:
			return errPB
		}
		if err := f(int(tag>>3), v, data); err != nil {
			return err
		}
	}
	return nil
}

func (f *pbFrame) unmarshal(b []byte) error {
	*f = pbFrame{}
	return pbFields(b, func(field int, v uint64, data []byte) error {
		switch field {
		case 1:
			f.SeqID = v
		case 2:
			f.LogID = v
		case 3:
			f.Service = int32(v)
		case 4:
			f.Method = int32(v)
		case 5:
			var h pbHeader
			if err := pbFields(data, func(field int, _ uint64, data []byte) error {
				switch field {
				case 1:
					h.Key = string(data)
				case 2:
					h.Value = string(data)
				}
				return nil
			}); err != nil {
				return err
			}
			f.Headers = append(f.Headers, h)
		case 6:
			f.PayloadEncoding = string(data)
		case 7:
			f.PayloadType = string(data)
		case 8:
			f.Payload = bytes.Clone(data)
		case 9:
			f.LogIDNew = string(data)
		}
		return nil
	})
}

// frameParts puts messages back together that came in several frames.
type frameParts struct {
	open  map[string]*partial
	bytes int
}

type partial struct {
	parts [][]byte
	left  int
	size  int
	at    time.Time
}

func (p *frameParts) drop(id string) {
	if x := p.open[id]; x != nil {
		p.bytes -= x.size
		delete(p.open, id)
	}
}

// add returns the whole message once its last part is in, else nil.
func (p *frameParts) add(id string, sum, seq int, data []byte, now time.Time) []byte {
	if id == "" || seq < 0 || seq >= sum || sum > maxFrameParts {
		return nil
	}
	oldest := ""
	for k, x := range p.open {
		if now.Sub(x.at) > partsKeep {
			p.drop(k)
		} else if oldest == "" || x.at.Before(p.open[oldest].at) {
			oldest = k
		}
	}
	x := p.open[id]
	if x == nil {
		if len(p.open) >= maxPendingParts {
			p.drop(oldest)
		}
		if p.open == nil {
			p.open = map[string]*partial{}
		}
		x = &partial{parts: make([][]byte, sum), left: sum, at: now}
		p.open[id] = x
	}
	if len(x.parts) != sum || x.parts[seq] != nil {
		return nil
	}
	if p.bytes+len(data) > wsDefaultLimit {
		p.drop(id)
		return nil
	}
	x.parts[seq] = append([]byte{}, data...)
	x.left--
	x.size += len(data)
	p.bytes += len(data)
	if x.left > 0 {
		return nil
	}
	p.drop(id)
	return bytes.Join(x.parts, nil)
}

type feishuClientConfig struct {
	ReconnectCount    int `json:"ReconnectCount"`
	ReconnectInterval int `json:"ReconnectInterval"`
	ReconnectNonce    int `json:"ReconnectNonce"`
	PingInterval      int `json:"PingInterval"`
}

// feishuEndpointError is a refusal to hand out a connection address.
type feishuEndpointError struct {
	Code int
	Msg  string
}

func (e *feishuEndpointError) Error() string {
	hint := ""
	switch e.Code {
	case 403:
		hint = " (turn on the long connection in the developer console, under Events and callbacks)"
	case 514:
		hint = " (check the App ID and App Secret)"
	case 1000040350:
		hint = " (too many connections are open for this app)"
	}
	return fmt.Sprintf("feishu long connection refused (%d): %s%s", e.Code, e.Msg, hint)
}

func (b *FeishuBridge) wsEndpoint(ctx context.Context) (string, feishuClientConfig, error) {
	var cc feishuClientConfig
	raw, _ := json.Marshal(map[string]string{"AppID": b.cfg.AppID, "AppSecret": b.cfg.AppSecret})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.cfg.APIBase+"/callback/ws/endpoint", bytes.NewReader(raw))
	if err != nil {
		return "", cc, stripURL(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("locale", "zh")
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", cc, fmt.Errorf("feishu long connection: %w", stripURL(err))
	}
	defer resp.Body.Close()
	raw, err = readLimited(resp.Body, maxAPIResponseBytes)
	if err != nil {
		return "", cc, err
	}
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			URL          string              `json:"URL"`
			ClientConfig *feishuClientConfig `json:"ClientConfig"`
		} `json:"data"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", cc, fmt.Errorf("feishu long connection: HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", cc, errors.New("feishu long connection: unreadable answer")
	}
	if out.Code != 0 {
		return "", cc, &feishuEndpointError{out.Code, out.Msg}
	}
	if out.Data.ClientConfig != nil {
		cc = *out.Data.ClientConfig
	}
	if !trustedHost(strings.Replace(out.Data.URL, "ws", "http", 1), b.cfg.APIBase, "feishu.cn", "larksuite.com") {
		return "", cc, errors.New("feishu long connection: unexpected server address")
	}
	return out.Data.URL, cc, nil
}

// wsLoop keeps the long connection up until ctx ends. It gives up only on
// credentials that Feishu calls wrong.
func (b *FeishuBridge) wsLoop(ctx context.Context, route feishuRoute) {
	failures := 0
	for {
		started := time.Now()
		cc, err := b.wsSession(ctx, route)
		b.mu.Lock()
		b.connected = false
		b.mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		b.recordError(err)
		var ee *feishuEndpointError
		if errors.As(err, &ee) && ee.Code == 514 {
			return
		}
		if time.Since(started) > b.backoffMax {
			failures = 0
		}
		failures++
		wait := expBackoff(failures, b.backoffMin, b.backoffMax)
		if nonce := min(time.Duration(cc.ReconnectNonce)*time.Second, wait); nonce > 0 {
			wait = min(wait+rand.N(nonce), b.backoffMax) // so not all bots come back at once
		}
		if !sleepContext(ctx, wait) {
			return
		}
	}
}

// wsSession is one connection, from asking for the address to its end.
func (b *FeishuBridge) wsSession(ctx context.Context, route feishuRoute) (cc feishuClientConfig, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	addr, cc, err := b.wsEndpoint(ctx)
	if err != nil {
		return cc, err
	}
	conn, err := wsDial(ctx, wsTransport(), addr, nil)
	if err != nil {
		var he *wsHandshakeError
		if errors.As(err, &he) && he.Header.Get("Handshake-Msg") != "" {
			code, _ := strconv.Atoi(cmp.Or(he.Header.Get("Handshake-Autherrcode"), he.Header.Get("Handshake-Status")))
			err = &feishuEndpointError{code, he.Header.Get("Handshake-Msg")}
		}
		return cc, err
	}
	defer conn.Close(1000)
	var service int32
	if u, err := url.Parse(addr); err == nil {
		n, _ := strconv.ParseInt(u.Query().Get("service_id"), 10, 32)
		service = int32(n)
	}
	b.identity(ctx) // before the first group message asks for it
	b.mu.Lock()
	b.connected, b.lastErr = true, ""
	b.mu.Unlock()

	var every atomic.Int64
	configure := func(c feishuClientConfig) {
		d := feishuPingEvery
		if c.PingInterval > 0 {
			d = time.Duration(c.PingInterval) * time.Second
		}
		every.Store(int64(d))
		conn.idle = 2*d + 30*time.Second // two pings unanswered: dead
	}
	configure(cc)
	go func() {
		ping := &pbFrame{Service: service, Method: pbControl, Headers: []pbHeader{{"type", "ping"}}}
		for conn.Write(wsBinary, ping.marshal()) == nil && sleepContext(ctx, time.Duration(every.Load())) {
		}
	}()
	go b.watchHealth(ctx, conn)

	var parts frameParts
	for {
		op, data, err := conn.Read()
		if err != nil {
			return cc, err
		}
		var f pbFrame
		if op != wsBinary || f.unmarshal(data) != nil {
			continue
		}
		kind := f.header("type")
		if f.Method == pbControl {
			var c feishuClientConfig
			if kind == "pong" && json.Unmarshal(f.Payload, &c) == nil && c.PingInterval > 0 {
				cc = c
				configure(c)
			}
			continue
		}
		if f.Method != pbData || kind != "event" && kind != "card" {
			continue
		}
		payload := f.Payload
		if sum, _ := strconv.Atoi(f.header("sum")); sum > 1 {
			seq, err := strconv.Atoi(f.header("seq"))
			if err != nil {
				continue
			}
			if payload = parts.add(f.header("message_id"), sum, seq, payload, time.Now()); payload == nil {
				continue
			}
		}
		b.wsEvent(ctx, conn, f, payload, route)
	}
}

// wsEvent answers an event frame and handles the event. A message is
// answered first: Feishu wants it within three seconds, and delivery only
// queues. A card action's answer carries its toast.
func (b *FeishuBridge) wsEvent(ctx context.Context, conn *wsConn, f pbFrame, payload []byte, route feishuRoute) {
	start := time.Now()
	ack := func(data any) {
		resp := map[string]any{"code": http.StatusOK, "headers": nil, "data": nil}
		if data != nil {
			resp["data"], _ = json.Marshal(data) // []byte: base64, as Feishu has it
		}
		f.Payload, _ = json.Marshal(resp)
		f.Headers = append(f.Headers, pbHeader{"biz_rt", strconv.FormatInt(time.Since(start).Milliseconds(), 10)})
		_ = conn.Write(wsBinary, f.marshal())
	}
	var ev feishuEventEnvelope
	if json.Unmarshal(payload, &ev) != nil {
		ack(nil) // asking for it again would not make it readable
		return
	}
	if ev.Header.EventType != "card.action.trigger" {
		ack(nil)
		b.handleEvent(ctx, ev, route)
		return
	}
	_, answer := b.handleEvent(ctx, ev, route)
	ack(answer)
}

// watchHealth asks for the bot's info now and then: the connection can look
// alive after the app was disabled. Two failures in a row end the session.
func (b *FeishuBridge) watchHealth(ctx context.Context, conn *wsConn) {
	failed := 0
	for sleepContext(ctx, b.healthEvery) {
		err := b.checkHealth(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			failed = 0
			continue
		}
		b.recordError(fmt.Errorf("feishu health check: %w", err))
		if failed++; failed >= 2 {
			conn.Close(1000)
			return
		}
	}
}
