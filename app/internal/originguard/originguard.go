// Package originguard is a small, dependency-free shield for the local
// HTTP/WebSocket listeners Agent Lite opens on loopback and on the LAN.
//
// A browser on the same machine (or on the LAN) can reach those listeners from
// any web page it visits. Two classic attacks follow from that:
//
//   - Drive-by CSRF: a foreign page POSTs to http://127.0.0.1:<port>/... or
//     opens a WebSocket to it. The browser attaches an Origin header (or, for
//     no-cors subresource loads, Sec-Fetch-Site) that names the foreign site.
//   - DNS rebinding: a foreign domain re-resolves to 127.0.0.1 so the browser
//     treats our listener as same-origin with the attacker. The request then
//     carries the attacker's domain in the Host header.
//
// Guard rejects both: the Host header must name a loopback address, a private
// LAN address, one of this machine's own interface addresses, localhost, or an
// explicitly allowed host; an Origin header, when
// present, must be the listener's own origin, an explicitly allowed origin, or a
// pinned chrome-extension:// ID on an allowed path; and without an Origin, a
// cross-site / same-site browser request is only let through for passive
// GET/HEAD document navigation or image/audio/video media loads. Non-browser
// clients (curl, Go clients, LAN peers) send neither Origin nor Sec-Fetch-Site
// and pass as long as the Host header is local.
package originguard

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
)

// ErrRejected is wrapped by every error Check returns, so callers can test for
// a guard rejection with errors.Is.
var ErrRejected = errors.New("originguard: request rejected")

// Error describes why a request was rejected.
type Error struct {
	// Reason is a short human-readable explanation (no secrets).
	Reason string
}

func (e *Error) Error() string { return "originguard: " + e.Reason }

// Unwrap lets errors.Is(err, ErrRejected) match.
func (e *Error) Unwrap() error { return ErrRejected }

// reject builds an *Error. String arguments are clipped so a hostile header
// can't bloat the error or the 403 response body.
func reject(format string, args ...any) error {
	for i, a := range args {
		if s, ok := a.(string); ok {
			args[i] = clip(s)
		}
	}
	return &Error{Reason: fmt.Sprintf(format, args...)}
}

func clip(s string) string {
	const limit = 120
	if len(s) > limit {
		return s[:limit] + "..."
	}
	return s
}

// Config configures a Guard. The zero value is a strict guard for a local
// listener: local Host only, same-origin Origin only, no extensions.
type Config struct {
	// AllowedHosts lists extra host names accepted in the Host header in
	// addition to loopback/LAN IP literals and localhost. Matching ignores the
	// port and case. An entry "*.example.lan" matches any subdomain of
	// example.lan (not example.lan itself).
	AllowedHosts []string
	// AllowedOrigins lists exact extra origins ("scheme://host[:port]") that
	// may call the listener cross-origin. Default ports are normalized
	// (http://x == http://x:80).
	AllowedOrigins []string
	// ExtensionIDs pins chrome-extension IDs allowed to call the listener.
	// They are only accepted on ExtensionPaths.
	ExtensionIDs []string
	// ExtensionPaths lists the URL path prefixes pinned extensions may call.
	// An empty list means extensions are not accepted on any path. A prefix
	// "/api/ext" matches "/api/ext" and "/api/ext/...", never "/api/extra".
	ExtensionPaths []string
}

// Guard is a compiled Config. It is safe for concurrent use.
type Guard struct {
	exactHosts  map[string]bool
	suffixHosts []string // ".example.lan" for "*.example.lan"
	origins     map[string]bool
	extIDs      map[string]bool
	extPaths    []string
}

// New compiles cfg into a Guard.
func New(cfg Config) *Guard {
	g := &Guard{
		exactHosts: map[string]bool{},
		origins:    map[string]bool{},
		extIDs:     map[string]bool{},
	}
	for _, h := range cfg.AllowedHosts {
		h = normalizeHostName(h)
		if h == "" {
			continue
		}
		if strings.HasPrefix(h, "*.") {
			if suffix := h[1:]; len(suffix) > 1 {
				g.suffixHosts = append(g.suffixHosts, suffix)
			}
			continue
		}
		g.exactHosts[h] = true
	}
	for _, o := range cfg.AllowedOrigins {
		if n, ok := normalizeOrigin(o); ok {
			g.origins[n] = true
		}
	}
	for _, id := range cfg.ExtensionIDs {
		if id = strings.ToLower(strings.TrimSpace(id)); id != "" {
			g.extIDs[id] = true
		}
	}
	for _, p := range cfg.ExtensionPaths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		p = path.Clean(p)
		g.extPaths = append(g.extPaths, p)
	}
	return g
}

// Check validates r against the configuration. It returns nil when the request
// may proceed, or an *Error (wrapping ErrRejected) describing the rejection.
func (c Config) Check(r *http.Request) error { return New(c).Check(r) }

// Middleware wraps next with a Guard built from cfg; rejected requests get
// HTTP 403.
func Middleware(cfg Config, next http.Handler) http.Handler { return New(cfg).Wrap(next) }

// Wrap returns a handler that rejects requests failing Check with HTTP 403 and
// passes the rest to next.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := g.Check(r); err != nil {
			w.Header().Set("Cache-Control", "no-store")
			http.Error(w, "forbidden: "+err.Error(), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Check validates r. See the package documentation for the rules.
func (g *Guard) Check(r *http.Request) error {
	if r == nil {
		return reject("nil request")
	}
	if err := g.checkHost(r.Host); err != nil {
		return err
	}
	origins := r.Header.Values("Origin")
	if len(origins) > 0 {
		return g.checkOrigin(r, origins)
	}
	return checkFetchMetadata(r)
}

// AllowsHost reports whether host (a Host header value, with or without port)
// is acceptable to g.
func (g *Guard) AllowsHost(host string) bool { return g.checkHost(host) == nil }

func (g *Guard) checkHost(hostHeader string) error {
	raw := strings.TrimSpace(hostHeader)
	if raw == "" {
		return reject("missing Host header")
	}
	name, _, ok := splitHostPort(raw)
	if !ok {
		return reject("malformed Host header %q", raw)
	}
	if isLocalHostName(name) || isOwnInterfaceAddr(name) {
		return nil
	}
	if g.exactHosts[name] {
		return nil
	}
	for _, suffix := range g.suffixHosts {
		if strings.HasSuffix(name, suffix) && len(name) > len(suffix) {
			return nil
		}
	}
	return reject("Host %q is not a loopback/LAN address or an allowed host", raw)
}

func (g *Guard) checkOrigin(r *http.Request, values []string) error {
	if len(values) != 1 {
		return reject("multiple Origin headers")
	}
	raw := strings.TrimSpace(values[0])
	if raw == "" {
		return reject("empty Origin header")
	}
	if strings.EqualFold(raw, "null") {
		return reject("opaque Origin \"null\" is not allowed")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return reject("malformed Origin %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "chrome-extension" {
		id := strings.ToLower(u.Host)
		if !g.extIDs[id] {
			return reject("extension Origin %q is not pinned", raw)
		}
		if !g.extensionPathAllowed(r.URL) {
			return reject("extension Origin %q is not allowed on this path", raw)
		}
		return nil
	}
	if n, ok := normalizeOrigin(raw); ok && g.origins[n] {
		return nil
	}
	if scheme != "http" && scheme != "https" {
		return reject("Origin %q has an unsupported scheme", raw)
	}
	if sameListener(u, scheme, r) {
		return nil
	}
	return reject("cross-origin request from %q to %q", raw, r.Host)
}

func (g *Guard) extensionPathAllowed(u *url.URL) bool {
	if u == nil || len(g.extPaths) == 0 {
		return false
	}
	p := u.Path
	if p == "" {
		p = "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = path.Clean(p)
	for _, prefix := range g.extPaths {
		if prefix == "/" || p == prefix || strings.HasPrefix(p, prefix+"/") {
			return true
		}
	}
	return false
}

// checkFetchMetadata handles requests without an Origin header. Browsers mark
// them with Sec-Fetch-Site; non-browser clients send nothing and pass.
func checkFetchMetadata(r *http.Request) error {
	site := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")))
	switch site {
	case "", "same-origin", "none":
		return nil
	case "cross-site", "same-site":
	default:
		return reject("unknown Sec-Fetch-Site %q", site)
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return reject("%q %q request without Origin", site, r.Method)
	}
	mode := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Mode")))
	dest := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Dest")))
	if isPassiveNavigation(mode, dest) || isPassiveMedia(mode, dest) {
		return nil
	}
	return reject("%q request (mode %q, dest %q) is not a passive navigation or media load", site, mode, dest)
}

// isPassiveNavigation is a top-level document navigation (a link click or a
// typed URL). Frames are excluded so foreign pages can't embed local UIs.
func isPassiveNavigation(mode, dest string) bool {
	switch {
	case mode == "navigate" && (dest == "document" || dest == ""):
		return true
	case mode == "" && dest == "document":
		return true
	}
	return false
}

// isPassiveMedia is an <img>/<audio>/<video>/<track> load. A cors-mode media
// fetch carries an Origin header and goes through checkOrigin instead.
func isPassiveMedia(mode, dest string) bool {
	switch dest {
	case "image", "audio", "video", "track":
		return mode == "" || mode == "no-cors"
	}
	return false
}

// sameListener reports whether the origin u names the same host:port the
// request was sent to (r.Host). Loopback aliases (localhost, 127.0.0.0/8, ::1)
// on the same port are treated as the same listener.
func sameListener(u *url.URL, scheme string, r *http.Request) bool {
	oName, oPort, ok := splitHostPort(u.Host)
	if !ok {
		return false
	}
	if oPort == "" {
		oPort = defaultPort(scheme)
	}
	hName, hPort, ok := splitHostPort(strings.TrimSpace(r.Host))
	if !ok {
		return false
	}
	if hPort == "" {
		if r.TLS != nil {
			hPort = "443"
		} else {
			hPort = "80"
		}
	}
	if oPort != hPort {
		return false
	}
	if oName == hName {
		return true
	}
	return isLoopbackName(oName) && isLoopbackName(hName)
}

func defaultPort(scheme string) string {
	if scheme == "https" {
		return "443"
	}
	return "80"
}

// normalizeOrigin lowercases scheme and host and strips default ports.
func normalizeOrigin(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.EqualFold(raw, "null") {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	name, port, ok := splitHostPort(u.Host)
	if !ok {
		return "", false
	}
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	host := name
	if strings.Contains(name, ":") {
		host = "[" + name + "]"
	}
	if port != "" {
		host += ":" + port
	}
	return scheme + "://" + host, true
}

// splitHostPort splits a Host header / URL host into a normalized host name
// (lowercase, no brackets, no trailing dot, no IPv6 zone) and an optional port.
func splitHostPort(hostport string) (name, port string, ok bool) {
	hostport = strings.TrimSpace(hostport)
	if hostport == "" {
		return "", "", false
	}
	if h, p, err := net.SplitHostPort(hostport); err == nil {
		if p != "" && !isDigits(p) {
			return "", "", false
		}
		name, port = h, p
	} else {
		// No port. A bracketed IPv6 literal without port, or a bare name.
		name = hostport
		if strings.HasPrefix(name, "[") {
			if !strings.HasSuffix(name, "]") {
				return "", "", false
			}
			name = name[1 : len(name)-1]
		} else if strings.Count(name, ":") == 1 {
			// "host:" with an empty or invalid port.
			return "", "", false
		}
	}
	name = normalizeHostName(name)
	if name == "" {
		return "", "", false
	}
	if strings.ContainsAny(name, "/\\@?#% \t") && !isIPWithZone(name) {
		return "", "", false
	}
	if i := strings.IndexByte(name, '%'); i >= 0 {
		name = name[:i]
	}
	return name, port, true
}

func isIPWithZone(s string) bool {
	i := strings.IndexByte(s, '%')
	if i <= 0 {
		return false
	}
	_, err := netip.ParseAddr(s)
	return err == nil
}

func normalizeHostName(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(h, ".")
	return h
}

func isDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}

// isLocalHostName reports whether a normalized host name is localhost, a
// *.localhost name, or a loopback / private LAN / link-local IP literal.
func isLocalHostName(name string) bool {
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(name)
	if err != nil {
		return false
	}
	addr = addr.WithZone("").Unmap()
	return addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast()
}

// ifaceAddrs caches this machine's interface addresses for isOwnInterfaceAddr.
var ifaceAddrs struct {
	mu    sync.Mutex
	at    time.Time
	addrs map[netip.Addr]bool
}

const ifaceAddrsTTL = 10 * time.Second

// isOwnInterfaceAddr reports whether name is an IP literal assigned to one of
// this machine's interfaces (e.g. a LAN address outside RFC 1918 on a
// corporate network). An IP-literal Host can't come from DNS rebinding, and
// one of our own addresses is exactly what a LAN peer dials.
func isOwnInterfaceAddr(name string) bool {
	addr, err := netip.ParseAddr(name)
	if err != nil {
		return false
	}
	addr = addr.WithZone("").Unmap()
	if addr.IsUnspecified() || addr.IsMulticast() {
		return false
	}
	ifaceAddrs.mu.Lock()
	defer ifaceAddrs.mu.Unlock()
	if ifaceAddrs.addrs == nil || time.Since(ifaceAddrs.at) > ifaceAddrsTTL {
		m := map[netip.Addr]bool{}
		if list, err := net.InterfaceAddrs(); err == nil {
			for _, a := range list {
				var ip net.IP
				switch v := a.(type) {
				case *net.IPNet:
					ip = v.IP
				case *net.IPAddr:
					ip = v.IP
				}
				if na, ok := netip.AddrFromSlice(ip); ok {
					m[na.Unmap()] = true
				}
			}
		}
		ifaceAddrs.addrs = m
		ifaceAddrs.at = time.Now()
	}
	return ifaceAddrs.addrs[addr]
}

// isLoopbackName reports whether a normalized host name always means this
// machine: localhost, *.localhost, 127.0.0.0/8 or ::1.
func isLoopbackName(name string) bool {
	if name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(name)
	if err != nil {
		return false
	}
	return addr.WithZone("").Unmap().IsLoopback()
}

// IsLoopbackRemote reports whether r arrived from a loopback peer address
// (127.0.0.0/8 or ::1), judged by RemoteAddr only (never by headers).
func IsLoopbackRemote(r *http.Request) bool {
	if r == nil {
		return false
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.WithZone("").Unmap().IsLoopback()
}
