package uilab

import (
	"fmt"
	"strings"
)

// PlainText compiles and evaluates raw <Lab> source with vals and renders a
// clean human-readable Markdown summary (Title, parameters with current values,
// computed <Value> readouts, and interpolated <Text> notes) for Feishu/Slack
// IM bridges and clipboard export.
func PlainText(raw string, vals map[string]Value) string {
	compiled := Compile(raw, false)
	evaluated := Evaluate(compiled, vals)
	return FormatPlainText(evaluated)
}

// FormatPlainText formats a pre-evaluated EvaluatedLab into Markdown summary text.
func FormatPlainText(eval *EvaluatedLab) string {
	if eval == nil {
		return ""
	}
	var b strings.Builder

	title := strings.TrimSpace(eval.Title)
	if title == "" && strings.TrimSpace(eval.ID) != "" {
		title = eval.ID
	}
	if title != "" {
		b.WriteString("### ")
		b.WriteString(title)
		b.WriteString("\n")
	}

	if len(eval.Controls) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("**参数**\n")
		for _, c := range eval.Controls {
			label := strings.TrimSpace(c.Spec.Label)
			if label == "" {
				label = c.Spec.Name
			}
			b.WriteString("- **")
			b.WriteString(label)
			b.WriteString("**")
			if c.Spec.Name != "" && !strings.EqualFold(label, c.Spec.Name) {
				fmt.Fprintf(&b, " (`%s`)", c.Spec.Name)
			}
			fmt.Fprintf(&b, ": `%s`", c.Formatted)
			if c.Spec.HasMin && c.Spec.HasMax {
				fmt.Fprintf(&b, " (%s..%s%s)", FormatScalar(c.Spec.Min), FormatScalar(c.Spec.Max), c.Spec.Unit)
			} else if c.Kind == ControlChoice && len(c.Spec.Options) > 0 {
				fmt.Fprintf(&b, " [%s]", strings.Join(c.Spec.Options, " | "))
			}
			b.WriteByte('\n')
		}
	}

	if len(eval.Readouts) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("**计算结果**\n")
		for _, ro := range eval.Readouts {
			label := strings.TrimSpace(ro.Label)
			if label == "" {
				label = "输出"
			}
			fmt.Fprintf(&b, "- **%s**: `%s`\n", label, ro.Formatted)
		}
	}

	for _, c := range eval.Callouts {
		if c.Text == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("> ")
		b.WriteString(strings.ReplaceAll(c.Text, "\n", "\n> "))
		b.WriteByte('\n')
	}

	for _, t := range eval.Texts {
		txt := strings.TrimSpace(t.Text)
		if txt == "" {
			continue
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(txt)
		b.WriteByte('\n')
	}

	return strings.TrimSpace(b.String())
}
