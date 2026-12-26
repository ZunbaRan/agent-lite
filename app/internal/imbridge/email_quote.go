package imbridge

import (
	"regexp"
	"strings"
)

// Taking a reply out of an email: what the sender wrote, without the copy of
// the conversation their mail program put below (or above) it, in English,
// Chinese and Outlook's styles.

var (
	reWroteEN = regexp.MustCompile(`(?i)^>*\s*on\s.{6,300}\bwrote\s*[:：]\s*$`)
	reWroteZH = regexp.MustCompile(`^>*\s*(?:在\s*)?.{0,300}(?:\d{4}\s*年|\d{4}[-/]\d{1,2}[-/]\d{1,2}|\d{1,2}\s*月|@).{0,300}(?:写道|寫道|编写|撰写)\s*[:：]\s*$`)

	// "-----Original Message-----", "---- 回复的原邮件 ----" and the like. A
	// forwarded message is no quote: it is what the sender wants read.
	reOriginal = regexp.MustCompile(`(?i)^\s*-{2,}\s*(?:original message|original email|replied message|原始邮件|原始郵件|原邮件|回复的原邮件|回复的邮件|回覆的原郵件)\s*-{2,}\s*$`)
	reForward  = regexp.MustCompile(`(?i)^\s*(?:-{2,}\s*(?:forwarded message|转发的邮件|转发邮件|轉寄郵件)\s*-{2,}|begin forwarded message\s*[:：])\s*$`)

	reHeadFrom = regexp.MustCompile(`(?i)^\s*\*?(?:from|发件人|發件人|寄件者|寄件人)\s*[:：]\s*\*?\s*\S`)
	reHeadRest = regexp.MustCompile(`(?i)^\s*\*?(sent|date|to|cc|subject|发送时间|发送日期|時間|时间|日期|寄件日期|傳送時間|收件人|收件者|抄送|副本|主题|主題|主旨)\s*[:：]`)
	reUnderbar = regexp.MustCompile(`^\s*_{8,}\s*$`)

	reMobileSig = regexp.MustCompile(`(?i)^\s*(?:sent from my .{2,40}|sent from (?:mail|outlook) for .{2,30}|get outlook for .{2,30}|发自我的\s*.{1,30}|從我的\s*.{1,30}\s*傳送|来自我的\s*.{1,30}|发自.{1,20}邮箱.{0,20})\s*$`)
)

// splitEmailReply separates the reply in text from the quoted conversation.
func splitEmailReply(text string) (reply, quoted string) {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\u00a0", " "), "\n")
	cut, skip := len(lines), 0
	attribution := false
scan:
	for i, l := range lines {
		switch {
		case reForward.MatchString(l):
			break scan
		case reOriginal.MatchString(l):
			cut, skip = i, 1
			break scan
		case isMailHeaderBlock(lines, i):
			cut = i
			if j := lastText(lines[:i]); j >= 0 && reUnderbar.MatchString(lines[j]) {
				cut, skip = j, i-j
			}
			break scan
		}
		if n := attributionLines(lines, i); n > 0 {
			cut, skip, attribution = i, n, true
			break scan
		}
		if strings.HasPrefix(l, ">") && onlyQuotes(lines[i:]) {
			cut = i
			break scan
		}
	}
	before, after := lines[:cut], lines[cut:]
	if attribution {
		// Somebody may write below the quote, or between its lines.
		rest := after[skip:]
		first := lastQuoteOfFirstBlock(rest)
		if first >= 0 && hasOwnText(rest[first+1:]) {
			quoted = unquote(rest[:first+1])
			own := append(append([]string{}, before...), rest[first+1:]...)
			return trimSignature(own), quoted
		}
	}
	return trimSignature(before), unquote(after[min(skip, len(after)):])
}

// attributionLines is how many lines from i on make up an "On …, X wrote:",
// which mail programs wrap; 0 when there is none.
func attributionLines(lines []string, i int) int {
	first := strings.TrimSpace(strings.TrimLeft(lines[i], "> "))
	if first == "" {
		return 0
	}
	joined := ""
	for n := 1; n <= 4 && i+n <= len(lines); n++ {
		l := strings.TrimSpace(lines[i+n-1])
		if l == "" {
			return 0
		}
		joined = strings.TrimSpace(joined + " " + l)
		// A date or an address tells it from a sentence that ends in "wrote:".
		if reWroteEN.MatchString(joined) && strings.ContainsAny(joined, "0123456789@") {
			return n
		}
		if n <= 2 && reWroteZH.MatchString(joined) {
			return n
		}
	}
	return 0
}

// isMailHeaderBlock reports a "From: … Sent: … To: …" block starting at i.
func isMailHeaderBlock(lines []string, i int) bool {
	if !reHeadFrom.MatchString(lines[i]) {
		return false
	}
	found := map[string]bool{}
	for _, l := range lines[i+1 : min(i+8, len(lines))] {
		if m := reHeadRest.FindStringSubmatch(l); m != nil {
			found[strings.ToLower(m[1])] = true
		}
	}
	return len(found) >= 2
}

func lastText(lines []string) int {
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.TrimSpace(lines[i]) != "" {
			return i
		}
	}
	return -1
}

// onlyQuotes reports that nothing but quoted lines and a signature follow.
func onlyQuotes(lines []string) bool { return !hasOwnText(lines) }

func hasOwnText(lines []string) bool {
	for _, l := range lines {
		if strings.TrimRight(l, " ") == "--" {
			return false
		}
		if t := strings.TrimSpace(l); t != "" && !strings.HasPrefix(t, ">") && !reMobileSig.MatchString(t) {
			return true
		}
	}
	return false
}

// lastQuoteOfFirstBlock is where the first run of ">" lines ends, blank ones
// inside included; -1 when lines do not begin with one.
func lastQuoteOfFirstBlock(lines []string) int {
	last := -1
	for i, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, ">") {
			last = i
		} else if t != "" {
			break
		}
	}
	return last
}

func unquote(lines []string) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		l = strings.TrimLeft(l, " ")
		for strings.HasPrefix(l, ">") {
			l = strings.TrimPrefix(strings.TrimPrefix(l, ">"), " ")
		}
		out[i] = strings.TrimRight(l, " ")
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

func trimSignature(lines []string) string {
	for i, l := range lines {
		if strings.TrimRight(l, " ") == "--" { // RFC 3676's "-- "
			lines = lines[:i]
			break
		}
	}
	if i := lastText(lines); i >= 0 && reMobileSig.MatchString(lines[i]) {
		lines = lines[:i]
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}
