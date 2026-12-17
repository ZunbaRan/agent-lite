// Package botroster implements Multi-Bot identity profiles, machine-name
// fallback resolution, logical session addressing, multi-part thread rollover
// (Steward 80%/95% dual-mode context governance), and KV-Cache prefix-frozen
// Always/Catalog/Off capability packs.
package botroster

import (
	"context"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// FallbackAgentName is used only when all OS machine-name probes yield empty.
	FallbackAgentName = "Agent Lite"
	// MaxAgentNameRunes caps resolved machine names to keep UI chrome crisp.
	MaxAgentNameRunes = 32
	scutilTimeout     = 250 * time.Millisecond
)

var (
	machineNameOnce  sync.Once
	cachedMachineRaw string
)

// ResolveMachineAgentName probes the local machine's friendly host name once
// per process (<1ms cached thereafter).
// On macOS it prefers `scutil --get LocalHostName` -> `scutil --get ComputerName`
// to avoid public Wi-Fi DHCP reverse-DNS pollution in os.Hostname(), falling
// back to os.Hostname() with LAN domain stripping (.local, .lan, .home.arpa),
// invisible rune scrubbing, 32-rune truncation, and "Agent Lite" fallback.
func ResolveMachineAgentName() string {
	machineNameOnce.Do(func() {
		cachedMachineRaw = ResolveMachineAgentNameWith(probeDarwinScutil, os.Hostname)
	})
	if cachedMachineRaw == "" {
		return FallbackAgentName
	}
	return cachedMachineRaw
}

// ResolveMachineAgentNameWith runs the resolution pipeline with injectable OS
// probes for deterministic cross-platform unit testing.
func ResolveMachineAgentNameWith(scutilFn func(key string) string, hostnameFn func() (string, error)) string {
	if scutilFn != nil {
		for _, key := range []string{"LocalHostName", "ComputerName"} {
			if cleaned := CleanMachineAgentName(scutilFn(key)); cleaned != FallbackAgentName && cleaned != "" {
				return cleaned
			}
		}
	}
	if hostnameFn != nil {
		if raw, err := hostnameFn(); err == nil {
			if cleaned := CleanMachineAgentName(raw); cleaned != "" {
				return cleaned
			}
		}
	}
	return FallbackAgentName
}

func probeDarwinScutil(key string) string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), scutilTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", key).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

var lanDomainSuffixes = []string{
	".home.arpa",
	".localdomain",
	".internal",
	".local",
	".lan",
}

// CleanMachineAgentName strips LAN domain suffixes (.local, .lan, .home.arpa),
// invisible/control characters, collapses whitespace, truncates to 32 runes,
// and falls back to "Agent Lite" when empty.
func CleanMachineAgentName(raw string) string {
	if raw == "" {
		return FallbackAgentName
	}
	// Scrub control characters and zero-width invisible runes first.
	var sb strings.Builder
	sb.Grow(len(raw))
	for _, r := range raw {
		if r == '\n' || r == '\r' || r == '\t' {
			sb.WriteByte(' ')
			continue
		}
		if unicode.IsControl(r) || isInvisibleFormatRune(r) {
			continue
		}
		sb.WriteRune(r)
	}
	s := strings.TrimSpace(sb.String())
	s = strings.TrimRight(s, ".")
	s = strings.TrimSpace(s)

	// Iteratively strip trailing LAN suffixes case-insensitively.
	for changed := true; changed && s != ""; {
		changed = false
		low := strings.ToLower(s)
		for _, suf := range lanDomainSuffixes {
			if strings.HasSuffix(low, suf) {
				s = strings.TrimSpace(strings.TrimRight(s[:len(s)-len(suf)], "."))
				changed = true
				break
			}
		}
	}

	// Collapse consecutive whitespace.
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return FallbackAgentName
	}
	runes := []rune(s)
	if len(runes) > MaxAgentNameRunes {
		s = strings.TrimSpace(string(runes[:MaxAgentNameRunes]))
	}
	if s == "" {
		return FallbackAgentName
	}
	return s
}

func isInvisibleFormatRune(r rune) bool {
	switch r {
	case '\u200b', '\u200c', '\u200d', '\u200e', '\u200f',
		'\u202a', '\u202b', '\u202c', '\u202d', '\u202e',
		'\u2060', '\u2066', '\u2067', '\u2068', '\u2069',
		'\ufeff', '\ufffd':
		return true
	}
	return unicode.Is(unicode.Cf, r)
}
