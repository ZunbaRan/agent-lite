// Package lanhub implements Agent Lite's unified pure-Go LAN Realtime &
// Collaboration Foundation:
//   - Smart multi-NIC LAN IPv4 selection & UDP/A2A zero-config room discovery
//   - Pure-Go RFC 6455 TCP_NODELAY WebSocket transport with non-blocking
//     drop-stale unreliable tick queues (zero head-of-line burst teleportation)
//   - NTP-style RTT/jitter clock synchronization & CS 1.6-grade Hermite
//     velocity-aware snapshot interpolation + bounded dead-reckoning
//   - Figma-grade multiplayer colored named cursors + first-class AI Agent
//     collaborative presence & animated action trajectory broadcasting
package lanhub

import (
	"crypto/rand"
	"encoding/hex"
	"net"
	"net/url"
	"strings"
)

// IsTailscaleOrCGNATIP reports whether ip falls in RFC 6598 CGNAT / Tailscale range (100.64.0.0/10)
// or RFC 2544 / Fake-IP proxy TUN range (198.18.0.0/15).
func IsTailscaleOrCGNATIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
		return true
	}
	return false
}

// IsTailscaleOrCGNATURL reports whether rawURL targets a Tailscale/CGNAT/Fake-IP address or *.ts.net host.
func IsTailscaleOrCGNATURL(rawURL string) bool {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return false
	}
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return false
	}
	if strings.HasSuffix(host, ".ts.net") || host == "ts.net" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && IsTailscaleOrCGNATIP(ip) {
		return true
	}
	return false
}

// DetectLANIPv4s returns reachable non-loopback physical/private LAN IPv4 addresses sorted with
// physical private LAN interfaces (en0/eth0/wlan0 RFC1918) first, strictly excluding Tailscale/VPN/proxy
// tunnels (100.64.0.0/10, 198.18.0.0/15, tailscale*, utun*, tun*, wg*), link-local, and container bridges.
func DetectLANIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var preferredPhysical, secondaryPrivate []string
	seen := map[string]bool{}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		low := strings.ToLower(iface.Name)
		if strings.HasPrefix(low, "tailscale") ||
			strings.HasPrefix(low, "utun") ||
			strings.HasPrefix(low, "tun") ||
			strings.HasPrefix(low, "wg") ||
			strings.HasPrefix(low, "zt") ||
			strings.HasPrefix(low, "docker") ||
			strings.HasPrefix(low, "veth") ||
			strings.HasPrefix(low, "br-") ||
			strings.HasPrefix(low, "vmnet") ||
			strings.HasPrefix(low, "vboxnet") ||
			strings.HasPrefix(low, "awdl") ||
			strings.HasPrefix(low, "llw") {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		isLikelyPhysical := strings.HasPrefix(low, "en") ||
			strings.HasPrefix(low, "eth") ||
			strings.HasPrefix(low, "wl") ||
			strings.Contains(low, "wi-fi") ||
			strings.Contains(low, "ethernet")

		for _, a := range addrs {
			var ip net.IP
			switch v := a.(type) {
			case *net.IPNet:
				ip = v.IP
			case *net.IPAddr:
				ip = v.IP
			}
			v4 := ip.To4()
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() || IsTailscaleOrCGNATIP(v4) {
				continue
			}
			s := v4.String()
			if seen[s] {
				continue
			}
			seen[s] = true
			if isLikelyPhysical {
				preferredPhysical = append(preferredPhysical, s)
			} else {
				secondaryPrivate = append(secondaryPrivate, s)
			}
		}
	}
	out := make([]string, 0, len(preferredPhysical)+len(secondaryPrivate))
	out = append(out, preferredPhysical...)
	out = append(out, secondaryPrivate...)
	return out
}

// PrimaryLANIPv4 returns the best LAN IPv4 address or "127.0.0.1" when offline.
func PrimaryLANIPv4() string {
	ips := DetectLANIPv4s()
	if len(ips) > 0 {
		return ips[0]
	}
	return "127.0.0.1"
}

func configureLowLatencyConn(c net.Conn) {
	if tc, ok := c.(*net.TCPConn); ok {
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
	}
}

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
