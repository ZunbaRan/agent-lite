package uilab

import (
	"fmt"
	"strings"
)

const (
	viewStateOpenTag  = "[view_state]"
	viewStateCloseTag = "[/view_state]"
)

// FormatViewStateBlock serializes one or more LabStateSnapshots into a sanitized
// [view_state]...[/view_state] wire block for LLM turn context attachment:
//
//	[view_state]
//	lab=fresnel-terrarium title="菲涅尔流形与生态瓶折射"
//	theta=80° (default 67°, range 0..89)
//	n=1.52 (unchanged)
//	output "点 P 菲涅尔反射率 R(θ_i)" = 38.77%
//	[/view_state]
func FormatViewStateBlock(snaps []LabStateSnapshot) string {
	if len(snaps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString(viewStateOpenTag)
	b.WriteByte('\n')

	for idx, snap := range snaps {
		if idx > 0 {
			b.WriteByte('\n')
		}
		labID := sanitizeWireIdent(snap.ID)
		if labID == "" {
			labID = sanitizeWireIdent(snap.LabIndexOrID)
		}
		if labID == "" {
			labID = "lab"
		}
		b.WriteString("lab=")
		b.WriteString(labID)
		if strings.TrimSpace(snap.Title) != "" {
			b.WriteString(` title="`)
			b.WriteString(sanitizeWireQuoted(snap.Title))
			b.WriteByte('"')
		}
		b.WriteByte('\n')

		for _, c := range snap.Controls {
			name := sanitizeWireIdent(c.Name)
			if name == "" {
				continue
			}
			valStr := sanitizeWireInline(formatWireValue(c.Value, c.Unit))
			if c.Value.Equal(c.Default) {
				fmt.Fprintf(&b, "%s=%s (unchanged)\n", name, valStr)
				continue
			}
			defStr := sanitizeWireInline(formatWireValue(c.Default, c.Unit))
			if c.HasMin && c.HasMax {
				fmt.Fprintf(&b, "%s=%s (default %s, range %s..%s)\n",
					name, valStr, defStr, FormatScalar(c.Min), FormatScalar(c.Max))
			} else {
				fmt.Fprintf(&b, "%s=%s (default %s)\n", name, valStr, defStr)
			}
		}

		for _, o := range snap.Outputs {
			lbl := sanitizeWireQuoted(o.Label)
			val := sanitizeWireInline(o.Formatted)
			fmt.Fprintf(&b, "output \"%s\" = %s\n", lbl, val)
		}
	}

	b.WriteString(viewStateCloseTag)
	return b.String()
}

// StripViewStateBlocks removes all [view_state]...[/view_state] blocks (case-insensitive)
// from text while keeping surrounding user or assistant prose clean.
func StripViewStateBlocks(text string) string {
	if text == "" {
		return ""
	}
	if indexFold(text, viewStateOpenTag) < 0 {
		return text
	}

	var out strings.Builder
	pos := 0
	n := len(text)
	for pos < n {
		openRel := indexFold(text[pos:], viewStateOpenTag)
		if openRel < 0 {
			out.WriteString(text[pos:])
			break
		}
		blockStart := pos + openRel
		afterOpen := blockStart + len(viewStateOpenTag)
		if afterOpen > n {
			afterOpen = n
		}
		closeRel := indexFold(text[afterOpen:], viewStateCloseTag)

		// Trim excessive blank lines right before the stripped block when at start or preceded by newline.
		prefix := text[pos:blockStart]
		if closeRel < 0 {
			// Unclosed trailing [view_state]: strip to end of string so raw wire state never leaks.
			out.WriteString(strings.TrimRight(prefix, " \t\r\n"))
			pos = n
			break
		}
		blockEnd := afterOpen + closeRel + len(viewStateCloseTag)

		// Cleanly bridge whitespace around stripped block.
		hadBefore := out.Len() > 0 || strings.TrimSpace(prefix) != ""
		if !hadBefore {
			// Leading [view_state] block: drop leading blank lines/spaces after [/view_state].
			for blockEnd < n && (text[blockEnd] == ' ' || text[blockEnd] == '\t' || text[blockEnd] == '\r' || text[blockEnd] == '\n') {
				blockEnd++
			}
		} else {
			endedWithNewline := strings.HasSuffix(prefix, "\n") || strings.HasSuffix(prefix, "\r")
			if endedWithNewline {
				out.WriteString(prefix)
				// Prefix already carries the paragraph break(s); consume whitespace/newlines donated by the block.
				for blockEnd < n && (text[blockEnd] == ' ' || text[blockEnd] == '\t' || text[blockEnd] == '\r' || text[blockEnd] == '\n') {
					blockEnd++
				}
			} else {
				trimmedPrefix := strings.TrimRight(prefix, " \t")
				out.WriteString(trimmedPrefix)
				hadTrailingSpace := len(trimmedPrefix) < len(prefix)
				hadAfterSpace := blockEnd < n && (text[blockEnd] == ' ' || text[blockEnd] == '\t')
				for blockEnd < n && (text[blockEnd] == ' ' || text[blockEnd] == '\t') {
					blockEnd++
				}
				if blockEnd < n && (hadTrailingSpace || hadAfterSpace) && text[blockEnd] != '\r' && text[blockEnd] != '\n' {
					out.WriteByte(' ')
				}
			}
		}
		pos = blockEnd
	}
	return strings.TrimRight(out.String(), " \t\r\n")
}

func formatWireValue(v Value, unit string) string {
	return v.AsString() + unit
}

func sanitizeWireIdent(s string) string {
	s = sanitizeWireInline(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '=' || r == '"' {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeWireQuoted(s string) string {
	clean := sanitizeWireInline(s)
	clean = strings.ReplaceAll(clean, `\`, `\\`)
	clean = strings.ReplaceAll(clean, `"`, `\"`)
	return clean
}

// sanitizeWireInline flattens control characters / newlines and neutralizes any
// [view_state] or [/view_state] tags (including nested trick payloads like
// "[/[/view_state]view_state]") so untrusted model strings can NEVER escape the block.
func sanitizeWireInline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20:
			continue
		default:
			b.WriteRune(r)
		}
	}
	res := strings.TrimSpace(b.String())
	for {
		changed := false
		if idx := indexFold(res, viewStateCloseTag); idx >= 0 {
			res = res[:idx] + `[\/view_state]` + res[idx+len(viewStateCloseTag):]
			changed = true
		}
		if idx := indexFold(res, viewStateOpenTag); idx >= 0 {
			res = res[:idx] + `[\view_state]` + res[idx+len(viewStateOpenTag):]
			changed = true
		}
		if !changed {
			break
		}
	}
	return res
}

func indexFold(haystack, needle string) int {
	m := len(needle)
	if m == 0 {
		return 0
	}
	n := len(haystack)
	if n < m {
		return -1
	}
	first := needle[0]
	if first >= 'A' && first <= 'Z' {
		first += 'a' - 'A'
	}
	limit := n - m
	for i := 0; i <= limit; i++ {
		c := haystack[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		match := true
		for j := 1; j < m; j++ {
			hc := haystack[i+j]
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			nc := needle[j]
			if nc >= 'A' && nc <= 'Z' {
				nc += 'a' - 'A'
			}
			if hc != nc {
				match = false
				break
			}
		}
		if match {
			return i
		}
	}
	return -1
}
