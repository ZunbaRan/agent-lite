package imbridge

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

// The client against an implementation that is not ours.
func TestWSAgainstAnotherImplementation(t *testing.T) {
	srv := httptest.NewServer(websocket.Handler(func(c *websocket.Conn) {
		for {
			var b []byte
			if websocket.Message.Receive(c, &b) != nil {
				return
			}
			_ = websocket.Message.Send(c, string(b))
		}
	}))
	defer srv.Close()
	hdr := map[string][]string{"Origin": {srv.URL}}
	c, err := wsDial(context.Background(), nil, "ws"+strings.TrimPrefix(srv.URL, "http"), hdr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close(1000)
	for _, n := range []int{0, 1, 125, 126, 65535, 65536, 300_000} {
		want := bytes.Repeat([]byte("x"), n)
		if err := c.Write(wsText, want); err != nil {
			t.Fatal(err)
		}
		op, got, err := c.Read()
		if err != nil || op != wsText || !bytes.Equal(got, want) {
			t.Fatalf("%d bytes: op %d, %d back, %v", n, op, len(got), err)
		}
	}
}

func TestWSControlFramesFragmentsAndClose(t *testing.T) {
	f := newFakeAPI(t)
	pong := make(chan string, 1)
	f.ws("/ws", func(c *wsConn, _ apiCall) {
		_, _ = c.rwc.Write([]byte{0x01, 3, 'o', 'n', 'e'}) // a first fragment
		_ = c.Write(wsPing, []byte("hi"))                  // a ping in between
		_, _ = c.rwc.Write([]byte{0x80, 3, 't', 'w', 'o'})
		_ = c.Write(wsClose, append(binary.BigEndian.AppendUint16(nil, 4004), "bad token"...))
		_, _, _, _ = c.readFrame(0)
		pong <- "seen"
	})
	c, err := wsDial(context.Background(), nil, f.wsURL("/ws"), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, data, err := c.Read()
	if err != nil || string(data) != "onetwo" {
		t.Fatalf("%q %v", data, err)
	}
	recv(t, pong, "the pong")
	_, _, err = c.Read()
	var ce *wsCloseError
	if !errors.As(err, &ce) || ce.Code != 4004 || ce.Reason != "bad token" {
		t.Fatalf("close: %v", err)
	}
	if c.Write(wsText, nil) == nil {
		t.Fatal("wrote to a closed connection")
	}
}

func TestWSLimitsIdleAndCancel(t *testing.T) {
	f := newFakeAPI(t)
	f.ws("/big", func(c *wsConn, _ apiCall) {
		_ = c.Write(wsBinary, make([]byte, 2000))
		c.drain()
	})
	f.ws("/quiet", func(c *wsConn, _ apiCall) { c.drain() })
	big, err := wsDial(context.Background(), nil, f.wsURL("/big"), nil)
	if err != nil {
		t.Fatal(err)
	}
	big.limit = 1000
	if _, _, err := big.Read(); err == nil {
		t.Fatal("an oversized message was read")
	}
	quiet, _ := wsDial(context.Background(), nil, f.wsURL("/quiet"), nil)
	quiet.idle = 30 * time.Millisecond
	if _, _, err := quiet.Read(); err == nil {
		t.Fatal("a dead line was not noticed")
	}
	ctx, cancel := context.WithCancel(context.Background())
	c, _ := wsDial(ctx, nil, f.wsURL("/quiet"), nil)
	time.AfterFunc(20*time.Millisecond, cancel)
	if _, _, err := c.Read(); err == nil {
		t.Fatal("cancelling did not end the read")
	}
	_, err = wsDial(context.Background(), nil, f.wsURL("/missing?ticket=s3cret"), nil)
	var he *wsHandshakeError
	if !errors.As(err, &he) || he.Status != 404 || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("refused handshake: %v", err)
	}
}
