// Package sandboxrun provides OS-native process sandboxing (macOS Seatbelt
// sandbox-exec, Linux Bubblewrap bwrap, and optional Anthropic sandbox-runtime
// srt CLI), per-environment domain-allowlist HTTP/CONNECT proxy filtering, and
// persistent cloud execution environments (<data>/users/<uid>/envs/<env_id>/)
// for multi-tenant `agent-lite serve`.
package sandboxrun

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

var (
	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")
	tsV6Prefix  = netip.MustParsePrefix("fd7a:115c:a1e0::/48")
	fakeIPRange = netip.MustParsePrefix("198.18.0.0/15")
)

// ProxyPolicy controls outbound network access from inside a cloud sandbox.
type ProxyPolicy struct {
	// DisableNetwork blocks all outbound traffic even through the proxy.
	DisableNetwork bool
	// AllowedDomains restricts outbound HTTP/HTTPS to matching hostnames
	// (exact match "github.com" or subdomain wildcard "*.npmjs.org").
	// When empty and DisableNetwork is false, public internet hosts are allowed
	// while loopback, LAN, link-local, metadata, and Tailscale/CGNAT IPs remain
	// unconditionally blocked.
	AllowedDomains []string
	// AllowedPorts defaults to [80, 443] when empty.
	AllowedPorts []int
}

// Proxy is a local loopback HTTP + HTTPS CONNECT filtering proxy for one
// sandboxed cloud environment. On Linux it also binds a private Unix domain
// socket so `bwrap --unshare-net` can bridge traffic without sharing the host
// network namespace.
type Proxy struct {
	ln       net.Listener
	unixLn   net.Listener
	unixDir  string
	unixPath string
	srv      *http.Server
	port     int
	token    string
	mu       sync.RWMutex
	policy   ProxyPolicy
}

// StartProxy starts an authenticated loopback HTTP/CONNECT proxy on 127.0.0.1:0
// (plus a private Unix socket on Linux for `bwrap --unshare-net` bridging).
func StartProxy(policy ProxyPolicy) (*Proxy, error) {
	var rnd [16]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	addr, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return nil, errors.New("sandboxrun: proxy listener is not TCP")
	}
	p := &Proxy{
		ln:     ln,
		port:   addr.Port,
		token:  hex.EncodeToString(rnd[:]),
		policy: normalizeProxyPolicy(policy),
	}
	if runtime.GOOS == "linux" {
		if uDir, uerr := os.MkdirTemp("", "al-px-*"); uerr == nil {
			_ = os.Chmod(uDir, 0o700)
			uPath := filepath.Join(uDir, "http.sock")
			if uLn, lerr := net.Listen("unix", uPath); lerr == nil {
				_ = os.Chmod(uPath, 0o600)
				p.unixDir = uDir
				p.unixPath = uPath
				p.unixLn = uLn
			} else {
				_ = os.RemoveAll(uDir)
			}
		}
	}
	p.srv = &http.Server{
		Handler:           http.HandlerFunc(p.serveHTTP),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	go func() { _ = p.srv.Serve(ln) }()
	if p.unixLn != nil {
		uLn := p.unixLn
		go func() { _ = p.srv.Serve(uLn) }()
	}
	return p, nil
}

// Port returns the loopback TCP port of the proxy.
func (p *Proxy) Port() int {
	if p == nil {
		return 0
	}
	return p.port
}

// ProxyURL returns the authenticated proxy URL for HTTP_PROXY / HTTPS_PROXY.
func (p *Proxy) ProxyURL() string {
	if p == nil || p.port == 0 {
		return ""
	}
	return p.ProxyURLForPort(p.port)
}

// ProxyURLForPort formats an authenticated loopback proxy URL for a specific
// local port (e.g. 3128 inside a Linux `bwrap --unshare-net` socat bridge).
func (p *Proxy) ProxyURLForPort(port int) string {
	if p == nil || port <= 0 {
		return ""
	}
	return fmt.Sprintf("http://al:%s@127.0.0.1:%d", p.token, port)
}

// UnixSocketPath returns the host Unix domain socket path of the proxy on Linux.
func (p *Proxy) UnixSocketPath() string {
	if p == nil {
		return ""
	}
	return p.unixPath
}

// SetPolicy updates the proxy's live domain policy atomically.
func (p *Proxy) SetPolicy(policy ProxyPolicy) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.policy = normalizeProxyPolicy(policy)
	p.mu.Unlock()
}

// Close stops the proxy listener(s) immediately and removes any Unix socket dir.
func (p *Proxy) Close() error {
	if p == nil {
		return nil
	}
	if p.unixLn != nil {
		_ = p.unixLn.Close()
	}
	var err error
	if p.srv != nil {
		err = p.srv.Close()
	}
	if p.unixDir != "" {
		_ = os.RemoveAll(p.unixDir)
	}
	return err
}

func normalizeProxyPolicy(in ProxyPolicy) ProxyPolicy {
	out := ProxyPolicy{DisableNetwork: in.DisableNetwork}
	for _, raw := range in.AllowedDomains {
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
			return r == ',' || r == '\n' || r == '\r' || r == ';' || r == ' ' || r == '\t'
		}) {
			d := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(part)), ".")
			if d == "" || d == "*" || d == "*." {
				continue
			}
			out.AllowedDomains = append(out.AllowedDomains, d)
		}
	}
	if len(in.AllowedPorts) > 0 {
		out.AllowedPorts = append([]int(nil), in.AllowedPorts...)
	} else {
		out.AllowedPorts = []int{80, 443}
	}
	return out
}

func (p *Proxy) authorized(r *http.Request) bool {
	hdr := strings.TrimSpace(r.Header.Get("Proxy-Authorization"))
	rest, ok := strings.CutPrefix(hdr, "Basic ")
	if !ok {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil {
		return false
	}
	want := "al:" + p.token
	return subtle.ConstantTimeCompare(raw, []byte(want)) == 1
}

func (p *Proxy) checkAndDial(ctx context.Context, hostPort string, defaultPort int) (net.Conn, int, string) {
	p.mu.RLock()
	pol := p.policy
	p.mu.RUnlock()

	if pol.DisableNetwork {
		return nil, http.StatusForbidden, "outbound network is disabled in this cloud sandbox"
	}
	host, portStr, err := net.SplitHostPort(hostPort)
	if err != nil {
		host = hostPort
		portStr = fmt.Sprint(defaultPort)
	}
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "" || strings.ContainsAny(host, " \t\r\n%\x00") {
		return nil, http.StatusBadRequest, "invalid target host"
	}
	var port int
	if _, err := fmt.Sscanf(portStr, "%d", &port); err != nil || port <= 0 || port > 65535 {
		return nil, http.StatusBadRequest, "invalid target port"
	}
	portOK := false
	for _, ap := range pol.AllowedPorts {
		if ap == port {
			portOK = true
			break
		}
	}
	if !portOK {
		return nil, http.StatusForbidden, fmt.Sprintf("port %d is not permitted by cloud sandbox policy", port)
	}
	// Never allow raw IP literals (prevents bypassing domain allowlists and probing private IPs).
	if _, err := netip.ParseAddr(host); err == nil {
		return nil, http.StatusForbidden, "direct IP literal connections are blocked by cloud sandbox"
	}
	if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".ts.net") {
		return nil, http.StatusForbidden, "local and overlay hostnames are blocked by cloud sandbox"
	}
	if len(pol.AllowedDomains) > 0 && !domainMatchesAllowlist(host, pol.AllowedDomains) {
		return nil, http.StatusForbidden, fmt.Sprintf("domain %q is not in this project's AllowedDomains", host)
	}

	// Resolve DNS inside the proxy and reject if ANY returned IP is non-public
	// (prevents DNS rebinding to 127.0.0.1, 169.254.169.254, LAN, or Tailscale).
	dCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(dCtx, "ip", host)
	if err != nil || len(addrs) == 0 {
		return nil, http.StatusBadGateway, "DNS lookup failed"
	}
	for _, ip := range addrs {
		if isBlockedTargetIP(ip) {
			return nil, http.StatusForbidden, fmt.Sprintf("resolved non-public address for %q is blocked by cloud sandbox", host)
		}
	}
	dialer := &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range addrs {
		target := net.JoinHostPort(ip.Unmap().String(), fmt.Sprint(port))
		conn, derr := dialer.DialContext(dCtx, "tcp", target)
		if derr == nil {
			return conn, http.StatusOK, ""
		}
		lastErr = derr
	}
	return nil, http.StatusBadGateway, fmt.Sprintf("upstream dial failed: %v", lastErr)
}

func domainMatchesAllowlist(host string, patterns []string) bool {
	for _, pat := range patterns {
		if strings.HasPrefix(pat, "*.") {
			suffix := pat[1:] // ".npmjs.org"
			if len(suffix) > 2 && strings.HasSuffix(host, suffix) && len(host) > len(suffix) {
				return true
			}
			continue
		}
		if host == pat {
			return true
		}
	}
	return false
}

func isBlockedTargetIP(addr netip.Addr) bool {
	ip := addr.Unmap()
	if !ip.IsValid() || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	if cgnatPrefix.Contains(ip) || tsV6Prefix.Contains(ip) || fakeIPRange.Contains(ip) {
		return true
	}
	return false
}

func (p *Proxy) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !p.authorized(r) {
		w.Header().Set("Proxy-Authenticate", `Basic realm="agent-lite-sandbox"`)
		http.Error(w, "sandbox proxy authentication required", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		up, code, msg := p.checkAndDial(r.Context(), r.Host, 443)
		if up == nil {
			http.Error(w, msg, code)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			_ = up.Close()
			http.Error(w, "hijack unsupported", http.StatusInternalServerError)
			return
		}
		clientConn, buf, err := hj.Hijack()
		if err != nil {
			_ = up.Close()
			return
		}
		_, _ = clientConn.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n"))
		pipeBidirectional(clientConn, buf, up)
		return
	}

	if r.URL == nil || (r.URL.Scheme != "http" && r.URL.Scheme != "https") || r.URL.Host == "" {
		http.Error(w, "only HTTP proxy requests are supported", http.StatusBadRequest)
		return
	}
	defPort := 80
	if r.URL.Scheme == "https" {
		defPort = 443
	}
	up, code, msg := p.checkAndDial(r.Context(), r.URL.Host, defPort)
	if up == nil {
		http.Error(w, msg, code)
		return
	}
	defer up.Close()

	tr := &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			return up, nil
		},
		DisableKeepAlives: true,
	}
	outReq := r.Clone(r.Context())
	outReq.RequestURI = ""
	outReq.Header.Del("Proxy-Authorization")
	outReq.Header.Del("Proxy-Connection")
	resp, err := tr.RoundTrip(outReq)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 64<<20))
}

func pipeBidirectional(clientConn net.Conn, clientBuf *bufio.ReadWriter, upstream net.Conn) {
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if clientBuf != nil && clientBuf.Reader.Buffered() > 0 {
			_, _ = io.CopyN(upstream, clientBuf, int64(clientBuf.Reader.Buffered()))
		}
		_, _ = io.Copy(upstream, clientConn)
		_ = upstream.Close()
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(clientConn, upstream)
		_ = clientConn.Close()
	}()
	wg.Wait()
}
