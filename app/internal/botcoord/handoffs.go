package botcoord

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	// MaxGoalKeyDirectRunes caps direct normalized goal keys before SHA-256 hashing.
	MaxGoalKeyDirectRunes = 300
	// DefaultMaxInlineResultBytes spills larger handoff results to handoff-results/<callId>.txt.
	DefaultMaxInlineResultBytes = 2048
	// DefaultStagnationThreshold pauses a wait chain after 3 consecutive identical ProgressSignatures.
	DefaultStagnationThreshold = 3

	// spillMarker separates a spilled result's preview from its file pointer.
	spillMarker = "\n… [spilled "
)

var (
	leadingMentionRe = regexp.MustCompile(`^(?:\s*[@＠][\p{L}\p{N}_-]+[:：,]?\s*)+`)
	cssHexColorRe    = regexp.MustCompile(`(?i)\b(?:color|background(?:-color)?|bg|border(?:-color)?|fill|stroke)\s*[:=]\s*#[0-9a-f]{3,8}\b`)
	fileAnchorRe     = regexp.MustCompile(`[\p{L}\p{N}_./-]+#(?:L\d+(?:-L?\d+)?|[0-9a-zA-Z_-]+)`)
	hashIssueRe      = regexp.MustCompile(`(?:^|[\s(\[{,:：])#(\d{1,7})\b`)
	ticketKeyRe      = regexp.MustCompile(`\b([A-Z]{2,10}-\d{1,7})\b`)
)

// StripLeadingMentions strips leading @Name / @handle prefixes from a delegated goal.
func StripLeadingMentions(text string) string {
	return strings.TrimSpace(leadingMentionRe.ReplaceAllString(strings.TrimSpace(text), ""))
}

// NormalizeGoalKey strips leading @mentions, lowercases, collapses whitespace,
// and hashes strings longer than 300 runes via SHA-256.
func NormalizeGoalKey(raw string) string {
	s := StripLeadingMentions(raw)
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	if s == "" {
		return ""
	}
	rs := []rune(s)
	if len(rs) > MaxGoalKeyDirectRunes {
		sum := sha256.Sum256([]byte(s))
		return "sha256:" + hex.EncodeToString(sum[:])
	}
	return s
}

// ExtractClaimKeys extracts canonical issue/ticket anchors (such as "#123", "GH-45")
// while scrubbing out CSS hex colors (#fff, #1a2b3c, color: #000) and file line
// anchors (foo.go#L12, app/main.go#L10-L25).
func ExtractClaimKeys(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	cleaned := cssHexColorRe.ReplaceAllString(raw, " ")
	cleaned = fileAnchorRe.ReplaceAllString(cleaned, " ")

	seen := map[string]bool{}
	var out []string

	for _, m := range hashIssueRe.FindAllStringSubmatch(cleaned, -1) {
		if len(m) >= 2 && m[1] != "" {
			// Skip pure-zero padding like #000 or #000000 which are almost always hex colors.
			trimmedZeros := strings.TrimLeft(m[1], "0")
			if trimmedZeros == "" {
				continue
			}
			key := "#" + trimmedZeros
			if !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
	}

	for _, m := range ticketKeyRe.FindAllStringSubmatch(cleaned, -1) {
		if len(m) >= 2 && m[1] != "" {
			prefix := strings.SplitN(m[1], "-", 2)[0]
			// Exclude common non-ticket tech tokens like UTF-8, SHA-256, AES-256, ISO-8601.
			switch prefix {
			case "UTF", "SHA", "AES", "RSA", "ISO", "RFC", "HTTP", "TLS", "SSL", "CPU", "GPU":
				continue
			}
			key := strings.ToUpper(m[1])
			if !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
	}
	sort.Strings(out)
	return out
}

func claimKeysOverlap(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, k := range a {
		set[k] = true
	}
	for _, k := range b {
		if set[k] {
			return true
		}
	}
	return false
}

// ComputeProgressSignature computes the 4D SHA-256 hard-signal progress digest:
//
//	SHA256(chainRevisionsSum || workspaceDiffDigest || normalizedOutputDigest || errorSignature)
func ComputeProgressSignature(chainRevisionsSum int, workspaceDiffDigest, outputText, errorSig string) string {
	normOut := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(outputText)), " "))
	outSum := sha256.Sum256([]byte(normOut))
	normErr := strings.ToLower(strings.Join(strings.Fields(strings.TrimSpace(errorSig)), " "))
	payload := fmt.Sprintf("rev=%d|diff=%s|out=%s|err=%s",
		chainRevisionsSum,
		strings.TrimSpace(workspaceDiffDigest),
		hex.EncodeToString(outSum[:16]),
		normErr,
	)
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:])
}

func spillResultIfNeeded(handoffDir, callID, fullText string, maxInline int) (summary, refPath string, err error) {
	trimmed := strings.TrimSpace(fullText)
	if maxInline <= 0 {
		maxInline = DefaultMaxInlineResultBytes
	}
	if len(trimmed) <= maxInline {
		return trimmed, "", nil
	}
	if err := os.MkdirAll(handoffDir, 0o700); err != nil {
		return "", "", fmt.Errorf("create handoff-results dir: %w", err)
	}
	safeID := filepath.Base(strings.TrimSpace(callID))
	if safeID == "" || safeID == "." || safeID == ".." {
		safeID = "result"
	}
	target := filepath.Join(handoffDir, safeID+".txt")
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, []byte(trimmed), 0o600); err != nil {
		return "", "", fmt.Errorf("write handoff result spill: %w", err)
	}
	if err := os.Rename(tmp, target); err != nil {
		return "", "", fmt.Errorf("commit handoff result spill: %w", err)
	}

	// Build O(1) high-signal inline preview + file pointer handle.
	rs := []rune(trimmed)
	previewLimit := min(len(rs), maxInline/2)
	preview := strings.TrimSpace(string(rs[:previewLimit]))
	summary = fmt.Sprintf("%s%s%d bytes to result_ref: %s]", preview, spillMarker, len(trimmed), target)
	return summary, target, nil
}
