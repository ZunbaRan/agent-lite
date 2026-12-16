//go:build darwin || linux

package supervisor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Only for sandboxes where bind(2) returns EPERM. Keep the real child,
// HTTP framing and authentication, using two named pipes in its temp dir.
func init() {
	servePipe = func(t *testing.T, dir string, handler http.Handler) {
		port := 1024 + os.Getpid()%64000
		base := filepath.Join(dir, fmt.Sprint(port))
		open := func(name string) *os.File {
			if err := syscall.Mkfifo(name, 0600); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(name, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			return f
		}
		in, out := open(base+".in"), open(base+".out")
		announce(port)
		reader := bufio.NewReader(in)
		for {
			r, err := http.ReadRequest(reader)
			if err != nil {
				t.Fatal(err)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, r)
			io.Copy(io.Discard, r.Body)
			r.Body.Close()
			result := rec.Result()
			result.ContentLength = int64(rec.Body.Len())
			if err := result.Write(out); err != nil {
				t.Fatal(err)
			}
		}
	}
	dialPipe = func(dir string) func(context.Context, string, string) (net.Conn, error) {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil || host != "127.0.0.1" {
				return nil, fmt.Errorf("bad sidecar address %s", addr)
			}
			base := filepath.Join(dir, port)
			in, err := os.OpenFile(base+".in", os.O_WRONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				return nil, err
			}
			out, err := os.OpenFile(base+".out", os.O_RDONLY|syscall.O_NONBLOCK, 0)
			if err != nil {
				in.Close()
				return nil, err
			}
			return &pipeConn{File: out, in: in}, nil
		}
	}
}

type pipeConn struct {
	*os.File
	in *os.File
}

func (c *pipeConn) Write(b []byte) (int, error)        { return c.in.Write(b) }
func (c *pipeConn) Close() error                       { c.in.Close(); return c.File.Close() }
func (c *pipeConn) LocalAddr() net.Addr                { return &net.TCPAddr{} }
func (c *pipeConn) RemoteAddr() net.Addr               { return &net.TCPAddr{} }
func (c *pipeConn) SetWriteDeadline(d time.Time) error { return c.in.SetWriteDeadline(d) }

// Darwin does not put named pipes in the Go runtime poller. A nonblocking
// read makes Close interruptible on request cancellation.
func (c *pipeConn) Read(b []byte) (int, error) {
	for {
		n, err := c.File.Read(b)
		if !errors.Is(err, syscall.EAGAIN) {
			return n, err
		}
		time.Sleep(time.Millisecond)
	}
}
