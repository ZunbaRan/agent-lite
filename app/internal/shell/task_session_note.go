package shell

import (
	"fmt"
	"strings"

	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// A handoff is a readable, ordinary comment even on older clients. Its
// formatting never conveys permissions, triggers AI, or changes task state.
type taskNoteDraft struct {
	owner  string
	fields [3]*ui.Signal[string]
}

func newTaskNoteDraft(owner string) *taskNoteDraft {
	n := &taskNoteDraft{owner: owner}
	for i := range n.fields {
		n.fields[i] = ui.NewSignal("")
	}
	return n
}

var taskNoteLabels = [2][4]string{
	{"交接说明", "已完成", "下一步", "注意事项"},
	{"Handoff", "Done", "Next", "Notes"},
}

func (s *Shell) taskNoteLabels() [4]string {
	if !s.isZH() {
		return taskNoteLabels[1]
	}
	return taskNoteLabels[0]
}

func (n *taskNoteDraft) body(labels [4]string) string {
	lines := []string{"【" + labels[0] + "】"}
	for i, f := range n.fields {
		value := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(f.Peek(), "\n", " "), "\r", " "))
		if i == 1 && value == "" {
			return ""
		}
		if value != "" {
			lines = append(lines, labels[i+1]+" · "+value)
		}
	}
	return strings.Join(lines, "\n")
}

// Recognize only the lossless format. Any other message stays verbatim.
func parseTaskNote(body string) [3]string {
	lines := strings.SplitN(body, "\n", 5)
	if len(lines) < 2 || len(lines) > 4 {
		return [3]string{}
	}
	for _, labels := range taskNoteLabels {
		if lines[0] != "【"+labels[0]+"】" {
			continue
		}
		var values [3]string
		line := 1
		for i := range values {
			if line == len(lines) {
				break
			}
			if text, ok := strings.CutPrefix(lines[line], labels[i+1]+" · "); ok && text != "" {
				values[i] = text
				line++
			}
		}
		if line == len(lines) && values[1] != "" {
			return values
		}
	}
	return [3]string{}
}

func (s *Shell) renderNoteComposer(v *taskSessionPanel, help func(string)) {
	n := v.note
	labels := s.taskNoteLabels()
	hints := []string{s.tr("已确认的事实或版本（选填）", "Progress or revision (optional)"), s.tr("需要对方完成什么？", "What should the recipient do?"), s.tr("截止时间、复核人或限制（选填）", "Deadline, reviewer or restrictions (optional)")}
	for i, f := range n.fields {
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Width(style.Fill)).Children(func() {
			ui.Text(labels[i+1]).Style(style.Width(62), style.FontSize(12), style.TextColor(theme.Ink2))
			ui.TextInput(f).Placeholder(hints[i]).Label(labels[i+1]).Key(fmt.Sprintf("cp-note-%s-%d", v.runID, i)).Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
		})
	}
	ui.Row().Style(style.Gap(8), style.Wrap(true), style.Align(style.Center)).Children(func() {
		help(s.tr("作为会话留言发送，不执行 AI 指令。", "Posted as a comment. AI will not run."))
		ui.Spacer()
		if v.busy {
			return
		}
		s.consoleQuietBtn("cp-note-cancel", s.tr("取消", "Cancel"), func() { v.note = nil; v.refreshView() })
		s.consolePrimaryBtn("cp-note-post", s.tr("发送交接说明", "Send handoff"), func() {
			if n.body(labels) == "" {
				s.viewsSetNotice(s.tr("请填写下一步的具体要求", "Describe the next step"))
				s.invalidate()
				return
			}
			s.syncTaskSession(v, true, n)
			v.refreshView()
		})
	})
}

func (s *Shell) renderTaskNote(values [3]string) {
	labels := s.taskNoteLabels()
	for i, text := range values {
		if text == "" {
			continue
		}
		color := theme.Ink2
		bg := style.Transparent
		weight := style.Weight(400)
		if i == 1 {
			color = theme.Blue
			bg = theme.SecContainer.Alpha(.45)
			weight = 600
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Background(bg), style.Radius(8), style.Padding(7, 10)).Children(func() {
			ui.Text(labels[i+1]).Style(style.Width(65), style.FontSize(12), style.FontWeight(600), style.TextColor(color), style.LineHeight(1.6))
			ui.Text(text).Style(style.Grow(1), style.MinWidth(0), style.FontSize(13.5), style.FontWeight(weight), style.TextColor(theme.Ink), style.LineHeight(1.48))
		})
	}
}
