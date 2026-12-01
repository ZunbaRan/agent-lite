// Package card is the declarative card schema v0 (plan §7.4): a title,
// blocks (markdown, list, kv) and actions (copy, open, ask). The host adds
// undo actions of its own; the agent cannot send them.
package card

import (
	"fmt"
	"strings"
)

// Card is a result, confirm or setup card in the chat.
type Card struct {
	Title   string   `json:"title"`
	Blocks  []Block  `json:"blocks,omitempty"`
	Actions []Action `json:"actions,omitempty"`
	// Host-only fields.
	Kind  string `json:"-"` // "", "confirm", "setup", "error"
	Undo  func() `json:"-"` // shows an Undo action
	Faded bool   `json:"-"` // undone or expired
}

// Block is one part of a card.
type Block struct {
	Type  string      `json:"type"` // markdown | list | kv
	Text  string      `json:"text,omitempty"`
	Items []Item      `json:"items,omitempty"`
	Pairs [][2]string `json:"pairs,omitempty"`
}

// Item is a row of a list block.
type Item struct {
	ID    string `json:"id,omitempty"`
	Title string `json:"title"`
	Meta  string `json:"meta,omitempty"`
}

// Action is a button on a card.
type Action struct {
	ID     string `json:"id"`
	Label  string `json:"label"`
	Kind   string `json:"kind"`             // copy | open | ask
	Value  string `json:"value,omitempty"`  // copy: the text
	Target string `json:"target,omitempty"` // open: a capability ID
	Prompt string `json:"prompt,omitempty"` // ask: the message to send
}

// Limits keep cards small.
const (
	MaxBlocks  = 8
	MaxActions = 4
	MaxItems   = 30
)

// Validate checks a card from the agent and returns an error the model can
// act on: what was expected, what came, and the valid options. isOpenable
// reports whether a capability ID can be opened.
func (c Card) Validate(isOpenable func(id string) bool) error {
	var errs []string
	if strings.TrimSpace(c.Title) == "" {
		errs = append(errs, "title is required")
	}
	if len(c.Blocks) == 0 && len(c.Actions) == 0 {
		errs = append(errs, "a card needs at least one block or action")
	}
	if len(c.Blocks) > MaxBlocks {
		errs = append(errs, fmt.Sprintf("at most %d blocks, got %d", MaxBlocks, len(c.Blocks)))
	}
	if len(c.Actions) > MaxActions {
		errs = append(errs, fmt.Sprintf("at most %d actions, got %d", MaxActions, len(c.Actions)))
	}
	for i, b := range c.Blocks {
		switch b.Type {
		case "markdown":
			if strings.TrimSpace(b.Text) == "" {
				errs = append(errs, fmt.Sprintf("blocks[%d]: markdown needs text", i))
			}
		case "list":
			if len(b.Items) == 0 || len(b.Items) > MaxItems {
				errs = append(errs, fmt.Sprintf("blocks[%d]: list needs 1 to %d items, got %d", i, MaxItems, len(b.Items)))
			}
			for j, it := range b.Items {
				if strings.TrimSpace(it.Title) == "" {
					errs = append(errs, fmt.Sprintf("blocks[%d].items[%d]: title is required", i, j))
				}
			}
		case "kv":
			if len(b.Pairs) == 0 {
				errs = append(errs, fmt.Sprintf("blocks[%d]: kv needs pairs, as [[\"Due\",\"18:00\"]]", i))
			}
		default:
			errs = append(errs, fmt.Sprintf("blocks[%d]: unknown type %q; valid types: markdown, list, kv", i, b.Type))
		}
	}
	ids := map[string]bool{}
	for i, a := range c.Actions {
		if a.Label == "" {
			errs = append(errs, fmt.Sprintf("actions[%d]: label is required", i))
		}
		if a.ID != "" && ids[a.ID] {
			errs = append(errs, fmt.Sprintf("actions[%d]: id %q is used twice", i, a.ID))
		}
		ids[a.ID] = true
		switch a.Kind {
		case "copy":
			if a.Value == "" {
				errs = append(errs, fmt.Sprintf("actions[%d]: copy needs value, the text to copy", i))
			}
		case "open":
			if !isOpenable(a.Target) {
				errs = append(errs, fmt.Sprintf("actions[%d]: open needs target, a capability ID of kind open (as todo:list); got %q", i, a.Target))
			}
		case "ask":
			if strings.TrimSpace(a.Prompt) == "" {
				errs = append(errs, fmt.Sprintf("actions[%d]: ask needs prompt, the message to send when clicked", i))
			}
		default:
			errs = append(errs, fmt.Sprintf("actions[%d]: unknown kind %q; valid kinds: copy, open, ask", i, a.Kind))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("invalid card: %s", strings.Join(errs, "; "))
	}
	return nil
}

// Text is the card as plain text, for copying and tests.
func (c Card) Text() string {
	var b strings.Builder
	b.WriteString(c.Title)
	for _, bl := range c.Blocks {
		b.WriteString("\n")
		switch bl.Type {
		case "markdown":
			b.WriteString(bl.Text)
		case "list":
			for _, it := range bl.Items {
				b.WriteString("• " + it.Title)
				if it.Meta != "" {
					b.WriteString(" (" + it.Meta + ")")
				}
				b.WriteString("\n")
			}
		case "kv":
			for _, p := range bl.Pairs {
				b.WriteString(p[0] + ": " + p[1] + "\n")
			}
		}
	}
	return strings.TrimSpace(b.String())
}
