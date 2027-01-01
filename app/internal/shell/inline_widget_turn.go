package shell

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui/markdown/parser"

	"agentlite/internal/agent"
)

var reValidWidgetAlias = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

type widgetFenceKind int

const (
	widgetFencePrimary widgetFenceKind = iota + 1
	widgetFenceDuplicate
	widgetFenceInvalid
	widgetFencePending
)

type widgetFenceResolution struct {
	Kind  widgetFenceKind
	Alias string
	Part  agent.MessagePart
}

type widgetParsedBlock struct {
	Ordinal    int
	SourceLine int
	TopLevel   bool
	Open       bool
	Alias      string
	Start      int
	End        int
}

type turnWidgetPlan struct {
	TurnDone          bool
	ClaimedDeliveries map[string]bool
	AllInlineParts    []agent.MessagePart
	TailFallbackParts []agent.MessagePart
	TailAnchorMsgID   int
	MsgFences         map[int][]widgetFenceResolution
}

func hasInlineWidgetFenceHint(text string) bool {
	return strings.Contains(strings.ToLower(text), "```al-widget") ||
		strings.Contains(strings.ToLower(text), "~~~al-widget")
}

// parseWidgetFenceAlias normalizes a raw al-widget code block body into a
// validated lowercase alias, stripping whitespace and at most one outer layer
// of quotes or backticks that smaller LLMs occasionally emit.
func parseWidgetFenceAlias(raw string) string {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '\n'); idx >= 0 {
		// Take first non-empty line only.
		for _, line := range strings.Split(s, "\n") {
			if t := strings.TrimSpace(line); t != "" {
				s = t
				break
			}
		}
	}
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') ||
			(s[0] == '\'' && s[len(s)-1] == '\'') ||
			(s[0] == '`' && s[len(s)-1] == '`') {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if !reValidWidgetAlias.MatchString(s) {
		return ""
	}
	return s
}

// parseMarkdownWidgetBlocks inspects markdownSrc with MyGo's Markdown AST
// parser so top-level `al-widget` fences are distinguished accurately from
// blockquotes, list items, and nested quoted text (D2-7).
func parseMarkdownWidgetBlocks(markdownSrc string) []widgetParsedBlock {
	if !hasInlineWidgetFenceHint(markdownSrc) {
		return nil
	}
	d := parser.New(0)
	d.Set(markdownSrc)
	n := d.Len()
	var out []widgetParsedBlock
	ord := 0
	for i := 0; i < n; i++ {
		b := d.Block(i)
		if b.Kind != parser.CodeBlock {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(b.Language()), "al-widget") {
			continue
		}
		start := min(max(0, b.Start), len(markdownSrc))
		out = append(out, widgetParsedBlock{
			Ordinal:    ord,
			SourceLine: 1 + strings.Count(markdownSrc[:start], "\n"),
			TopLevel:   b.Parent <= 0,
			Open:       b.Open,
			Alias:      parseWidgetFenceAlias(d.Lines(i)),
			Start:      b.Start,
			End:        b.End,
		})
		ord++
	}
	return out
}

func isInlineWidgetPart(p agent.MessagePart) bool {
	return strings.EqualFold(strings.TrimSpace(p.WidgetDisplay), "inline") &&
		(p.DeliveryID != "" || p.ArtifactID != "")
}

func (s *Shell) messagesForSession(sessID string) []*message {
	if s == nil {
		return nil
	}
	sid := normalizeSessID(sessID)
	if sid == "" || sid == normalizeSessID(s.activeSessID()) {
		return s.chat.msgs
	}
	if s.sess.cache != nil {
		if st := s.sess.cache[sid]; st != nil {
			return st.msgs
		}
	}
	return s.chat.msgs
}

// resolveTurnInlineWidgets computes Turn-scoped widget ownership and placement
// across all assistant messages (provisional + final) belonging to anchorMsg's turn.
func resolveTurnInlineWidgets(msgs []*message, anchorMsg *message) turnWidgetPlan {
	plan := turnWidgetPlan{
		TurnDone:          true,
		ClaimedDeliveries: map[string]bool{},
		MsgFences:         map[int][]widgetFenceResolution{},
	}
	if anchorMsg == nil || anchorMsg.role != roleAgent {
		return plan
	}
	idx := slices.Index(msgs, anchorMsg)
	var turnMsgs []*message
	if idx < 0 {
		turnMsgs = []*message{anchorMsg}
	} else {
		start := idx
		for start > 0 && msgs[start-1] != nil && msgs[start-1].role != roleUser {
			start--
		}
		end := idx + 1
		for end < len(msgs) && (msgs[end] == nil || msgs[end].role != roleUser) {
			end++
		}
		for _, m := range msgs[start:end] {
			if m != nil && m.role == roleAgent {
				turnMsgs = append(turnMsgs, m)
			}
		}
	}
	if len(turnMsgs) == 0 {
		return plan
	}

	byAlias := map[string]agent.MessagePart{}
	seenDelivery := map[string]bool{}
	autoIdx := 0
	for _, m := range turnMsgs {
		if !m.done {
			plan.TurnDone = false
		}
		if strings.TrimSpace(m.text) != "" || len(m.parts) > 0 {
			plan.TailAnchorMsgID = m.id
		}
		for _, p := range m.parts {
			if !isInlineWidgetPart(p) {
				continue
			}
			did := p.DeliveryID
			if did == "" {
				did = p.ID
			}
			if did != "" && seenDelivery[did] {
				continue
			}
			if did != "" {
				seenDelivery[did] = true
			}
			autoIdx++
			alias := strings.ToLower(strings.TrimSpace(p.WidgetAlias))
			if alias == "" {
				alias = fmt.Sprintf("widget-%d", autoIdx)
				p.WidgetAlias = alias
			}
			plan.AllInlineParts = append(plan.AllInlineParts, p)
			if _, exists := byAlias[alias]; !exists {
				byAlias[alias] = p
			}
		}
	}
	if plan.TailAnchorMsgID == 0 {
		plan.TailAnchorMsgID = turnMsgs[len(turnMsgs)-1].id
	}

	claimedAliases := map[string]bool{}
	for _, m := range turnMsgs {
		blocks := parseMarkdownWidgetBlocks(m.text)
		if len(blocks) == 0 {
			continue
		}
		resList := make([]widgetFenceResolution, len(blocks))
		for i, blk := range blocks {
			if !blk.TopLevel {
				// Quoted or list-nested fences stay strictly inert.
				resList[i] = widgetFenceResolution{Kind: widgetFenceInvalid, Alias: blk.Alias}
				continue
			}
			if blk.Open {
				resList[i] = widgetFenceResolution{Kind: widgetFencePending, Alias: blk.Alias}
				continue
			}
			if blk.Alias == "" {
				resList[i] = widgetFenceResolution{Kind: widgetFenceInvalid}
				continue
			}
			part, ok := byAlias[blk.Alias]
			if !ok {
				if !plan.TurnDone {
					resList[i] = widgetFenceResolution{Kind: widgetFencePending, Alias: blk.Alias}
				} else {
					resList[i] = widgetFenceResolution{Kind: widgetFenceInvalid, Alias: blk.Alias}
				}
				continue
			}
			if claimedAliases[blk.Alias] {
				resList[i] = widgetFenceResolution{Kind: widgetFenceDuplicate, Alias: blk.Alias, Part: part}
				continue
			}
			claimedAliases[blk.Alias] = true
			did := part.DeliveryID
			if did == "" {
				did = part.ID
			}
			if did != "" {
				plan.ClaimedDeliveries[did] = true
			}
			resList[i] = widgetFenceResolution{Kind: widgetFencePrimary, Alias: blk.Alias, Part: part}
		}
		plan.MsgFences[m.id] = resList
	}

	if plan.TurnDone {
		for _, p := range plan.AllInlineParts {
			did := p.DeliveryID
			if did == "" {
				did = p.ID
			}
			if did != "" && plan.ClaimedDeliveries[did] {
				continue
			}
			plan.TailFallbackParts = append(plan.TailFallbackParts, p)
		}
	}
	return plan
}

func resolveWidgetFenceAtSourceLine(plan turnWidgetPlan, m *message, sourceLine int, rawCode string, isOpen bool) widgetFenceResolution {
	alias := parseWidgetFenceAlias(rawCode)
	if m == nil {
		if isOpen {
			return widgetFenceResolution{Kind: widgetFencePending, Alias: alias}
		}
		return widgetFenceResolution{Kind: widgetFenceInvalid, Alias: alias}
	}
	blocks := parseMarkdownWidgetBlocks(m.text)
	resList := plan.MsgFences[m.id]
	for i, blk := range blocks {
		if blk.SourceLine == sourceLine && i < len(resList) {
			return resList[i]
		}
	}
	// Fallback match by alias if inline highlight markup shifted line count or single fence.
	for i, blk := range blocks {
		if blk.Alias == alias && i < len(resList) {
			return resList[i]
		}
	}
	if isOpen {
		return widgetFenceResolution{Kind: widgetFencePending, Alias: alias}
	}
	return widgetFenceResolution{Kind: widgetFenceInvalid, Alias: alias}
}

// sanitizeMessageTextForCopy replaces top-level `al-widget` machine fences with
// human-readable `[图表：Title]` / `[Chart: Title]` placeholders so Copy Reply,
// Reply Quote, and conversation exports never leak internal fence tokens (D2-6).
func (s *Shell) sanitizeMessageTextForCopy(sessID string, m *message) string {
	if m == nil {
		return ""
	}
	raw := m.text
	if !hasInlineWidgetFenceHint(raw) {
		return raw
	}
	blocks := parseMarkdownWidgetBlocks(raw)
	if len(blocks) == 0 {
		return raw
	}
	plan := resolveTurnInlineWidgets(s.messagesForSession(sessID), m)
	resList := plan.MsgFences[m.id]
	var out strings.Builder
	out.Grow(len(raw))
	pos := 0
	for i, blk := range blocks {
		if !blk.TopLevel || blk.Start < pos || blk.End > len(raw) {
			continue
		}
		out.WriteString(raw[pos:blk.Start])
		replacement := ""
		if i < len(resList) && (resList[i].Kind == widgetFencePrimary || resList[i].Kind == widgetFenceDuplicate) {
			title := strings.TrimSpace(resList[i].Part.Name)
			if title == "" {
				title = resList[i].Alias
			}
			capTxt := strings.TrimSpace(resList[i].Part.Caption)
			if capTxt != "" {
				replacement = fmt.Sprintf(s.tr("[图表：%s — %s]\n", "[Chart: %s — %s]\n"), title, capTxt)
			} else {
				replacement = fmt.Sprintf(s.tr("[图表：%s]\n", "[Chart: %s]\n"), title)
			}
		} else {
			replacement = s.tr("[图表]\n", "[Chart]\n")
		}
		out.WriteString(replacement)
		pos = blk.End
	}
	out.WriteString(raw[pos:])
	return strings.TrimSpace(out.String())
}
