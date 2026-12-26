package imbridge

import (
	"regexp"
	"strings"
)

// Ported from Alma (server-go/internal/chanops/silent.go).
// MIT License, Copyright (c) 2025-2026 yetone.

const silentWS = `\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`

var silentReplyRE = regexp.MustCompile(
	`(?i)^[` + silentWS + `"'` + "`" + `*_~(\[（【]*(?:NO_REPLY|SILENT_REPLY)[` + silentWS + `"'` + "`" + `*_~)\]）】。.]*$`,
)

// IsSilentReply reports whether text is an explicit silence marker (NO_REPLY
// or SILENT_REPLY, optionally in quotes, brackets or light Markdown), which a
// channel must swallow instead of posting.
func IsSilentReply(text string) bool {
	return silentReplyRE.MatchString(text)
}

// maybeSilentPrefix reports whether text, a reply still being written, could
// yet become a silence marker. Live drafts wait until it cannot.
func maybeSilentPrefix(text string) bool {
	t := strings.ToUpper(strings.TrimLeft(strings.TrimSpace(text), "\"'`*_~([（【"))
	return t == "" || strings.HasPrefix("NO_REPLY", t) || strings.HasPrefix("SILENT_REPLY", t) || IsSilentReply(text)
}
