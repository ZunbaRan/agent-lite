package imbridge

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// splitMarkdown is Agent Lite's discord splitDiscordMessage (discord/chunks.go)
// with the unit of length as a parameter: a cut prefers a newline, then a
// space, in the back half of the window, never splits a rune, and closes a
// code fence it cuts inside, reopening it with its language in the next part.
// MIT License, Copyright (c) 2025-2026 yetone.

const (
	splitCloseReserve = 12 // room for "\n" and a closing fence
	splitMaxFence     = splitCloseReserve - 1
	splitMaxReopen    = 100
)

// utf16Width is a rune's length in UTF-16 units (Telegram, Discord).
func utf16Width(r rune) int {
	if r > 0xffff {
		return 2
	}
	return 1
}

// byteWidth is a rune's length in UTF-8 bytes (DingTalk, Feishu).
func byteWidth(r rune) int { return utf8.RuneLen(r) }

func textWidth(s string, width func(rune) int) int {
	n := 0
	for _, r := range s {
		n += width(r)
	}
	return n
}

// prefixWithin is the length in bytes of the longest prefix of s of at most
// limit units.
func prefixWithin(s string, limit int, width func(rune) int) int {
	n := 0
	for i, r := range s {
		if n += width(r); n > limit {
			return i
		}
	}
	return len(s)
}

func splitMarkdown(text string, limit int, width func(rune) int) []string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var out []string
	rest, reopen := text, ""
	for {
		prefix := ""
		if reopen != "" {
			prefix = reopen + "\n"
		}
		body := prefix + rest
		if textWidth(body, width) <= limit {
			if strings.TrimSpace(body) != "" {
				out = append(out, body)
			}
			return out
		}
		window := prefixWithin(body, limit-splitCloseReserve, width)
		floor := len(prefix) + (window-len(prefix))/2
		cut, skip := strings.LastIndexByte(body[:window], '\n'), 1
		if cut <= floor {
			cut = strings.LastIndexByte(body[:window], ' ')
		}
		if cut <= floor {
			cut, skip = window, 0
		}
		piece := body[:cut]
		rest = body[cut+skip:]
		reopen = ""
		if marker, line := openFence(piece); marker != "" {
			if len(marker) <= splitMaxFence {
				piece += "\n" + marker
				reopen = marker
				if len(line) <= splitMaxReopen && textWidth(line, width) < limit/4 {
					reopen = line
				}
			}
		}
		if strings.TrimSpace(piece) != "" {
			out = append(out, piece)
		}
	}
}

var fenceLineRE = regexp.MustCompile("^\\s*(`{3,}|~{3,})(.*)$")

// openFence is the code fence still open at the end of text: its marker and
// its whole opening line, or "".
func openFence(text string) (marker, line string) {
	for l := range strings.SplitSeq(text, "\n") {
		m := fenceLineRE.FindStringSubmatch(l)
		if m == nil {
			continue
		}
		switch {
		case marker == "":
			marker, line = m[1], strings.TrimSpace(l)
		case m[1][0] == marker[0] && len(m[1]) >= len(marker) && strings.TrimSpace(m[2]) == "":
			marker, line = "", ""
		}
	}
	return marker, line
}

// cutRunes shortens s to at most n runes.
func cutRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}
