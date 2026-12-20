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
	"strings"
)

// DetectLANIPv4s returns reachable non-loopback IPv4 addresses sorted with
// physical private LAN interfaces (en0/eth0/wlan0 RFC1918) first and virtual/VPN
// (Tailscale 100.64.0.0/10) second, filtering out link-local and container bridges.
func DetectLANIPv4s() []string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var preferredPhysical, secondaryPrivate, tailnet []string
	seen := map[string]bool{}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		low := strings.ToLower(iface.Name)
		if strings.HasPrefix(low, "docker") ||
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
			if v4 == nil || v4.IsLoopback() || v4.IsLinkLocalUnicast() {
				continue
			}
			s := v4.String()
			if seen[s] {
				continue
			}
			seen[s] = true
			if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
				tailnet = append(tailnet, s)
			} else if isLikelyPhysical && !strings.HasPrefix(low, "utun") && !strings.HasPrefix(low, "tun") {
				preferredPhysical = append(preferredPhysical, s)
			} else {
				secondaryPrivate = append(secondaryPrivate, s)
			}
		}
	}
	out := make([]string, 0, len(preferredPhysical)+len(secondaryPrivate)+len(tailnet))
	out = append(out, preferredPhysical...)
	out = append(out, secondaryPrivate...)
	out = append(out, tailnet...)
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
