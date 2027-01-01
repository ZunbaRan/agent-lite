package shell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"slices"
	"strings"
	"unicode/utf8"

	"agentlite/internal/theme"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/artifact"
	"agentlite/internal/project"
)

// One inline picker or preview at a time. Replacing the request pointer
// also invalidates any pending read when the user closes or leaves it.
type taskVersionPanel struct {
	request *taskVersionRequest
	result  taskVersionResult
	busy    bool
	problem string
}

type taskVersionRequest struct {
	me          string
	epoch, turn int64
	pickID      string                 // picker: empty for the list, otherwise a shared artifact
	pin         project.SessionVersion // nonzero for an attached version
	compare     bool
}

type taskVersionResult struct {
	items                     []project.Artifact
	item                      project.Artifact
	current, parent           project.ArtifactRevision
	currentImage, parentImage *ui.Bitmap
	text                      string
	binary, large, truncated  bool
}

func canAttachTaskVersion(d project.TaskSession) bool {
	return d.Me != "" && d.Role.CanEdit() && (d.Manager || d.Assignee == d.Me)
}

func (q taskVersionRequest) allowed(d project.TaskSession) bool {
	if d.Me == "" || d.Me != q.me || d.Epoch != q.epoch || d.Role == "" {
		return false
	}
	for _, turn := range d.Turns {
		if turn.Number == q.turn && turn.Action == "send" {
			if q.pin == (project.SessionVersion{}) {
				return !q.compare && canAttachTaskVersion(d)
			}
			return q.pin.ArtifactID != "" && strings.TrimSpace(q.pin.RevisionID) != "" &&
				(!q.compare || strings.TrimSpace(q.pin.ParentID) != "") && slices.Contains(turn.Versions, q.pin)
		}
	}
	return false
}

type taskVersionSource interface {
	TaskSession(context.Context, string, string) (project.TaskSession, error)
	Artifacts(context.Context, string) ([]project.Artifact, error)
	Artifact(context.Context, string, string) (project.Artifact, error)
	ArtifactContent(context.Context, string, string, string) ([]byte, error)
}

// The project deliverables API has broader visibility than a restricted
// task. Recheck the session on both sides of the read, including the exact
// attachment, so that a late response cannot repopulate a revoked panel.
func (q taskVersionRequest) read(ctx context.Context, t taskVersionSource, pid, run string) (taskVersionResult, error) {
	check := func() error {
		d, err := t.TaskSession(ctx, pid, run)
		if err != nil {
			return err
		}
		if d.Run.ID != run || d.Run.ProjectID != pid || !q.allowed(d) {
			return project.ErrForbidden
		}
		return nil
	}
	var out taskVersionResult
	if err := check(); err != nil {
		return out, err
	}
	aid := q.pickID
	if q.pin.ArtifactID != "" {
		aid = q.pin.ArtifactID
	}
	if aid == "" {
		items, err := t.Artifacts(ctx, pid)
		if err != nil {
			return out, err
		}
		for _, item := range items {
			if item.ProjectID == pid && item.ID != "" {
				out.items = append(out.items, item)
			}
		}
	} else {
		item, err := t.Artifact(ctx, pid, aid)
		if err != nil {
			return out, err
		}
		if item.ID != aid || item.ProjectID != pid {
			return out, project.ErrNotFound
		}
		out.item = item
		if q.pin.RevisionID != "" {
			if err := out.preview(ctx, t, q); err != nil {
				return taskVersionResult{}, err
			}
		}
	}
	if err := check(); err != nil {
		return taskVersionResult{}, err
	}
	return out, nil
}

var errTaskVersionMismatch = errors.New("incorrect project revision content")

func (out *taskVersionResult) preview(ctx context.Context, t taskVersionSource, q taskVersionRequest) error {
	for _, rev := range out.item.Revisions {
		if rev.ID == q.pin.RevisionID && rev.Number == q.pin.Number && rev.ParentID == q.pin.ParentID {
			out.current = rev
		}
		if q.compare && rev.ID == q.pin.ParentID && rev.Number < q.pin.Number {
			out.parent = rev
		}
	}
	if out.current.ID == "" || (q.compare && out.parent.ID == "") {
		return project.ErrNotFound
	}
	if out.current.Size > artifact.MaxDiffBytes || out.parent.Size > artifact.MaxDiffBytes {
		out.large = true
		return nil
	}
	read := func(r project.ArtifactRevision) (string, *ui.Bitmap, error) {
		b, err := t.ArtifactContent(ctx, out.item.ProjectID, out.item.ID, r.ID)
		if err != nil {
			return "", nil, err
		}
		if int64(len(b)) != r.Size || artifact.Hash(b) != r.SHA256 {
			return "", nil, errTaskVersionMismatch
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			out.binary = true
			// Decode only bounded raster images, in memory. No local thumbnail
			// cache, file-backed renderer or external viewer for remote content.
			cfg, _, err := image.DecodeConfig(bytes.NewReader(b))
			if err == nil && min(cfg.Width, cfg.Height) > 0 && max(cfg.Width, cfg.Height) <= 32768 &&
				int64(cfg.Width)*int64(cfg.Height) <= 32<<20 {
				preview, _ := ui.DecodeBitmapScaled(b, 1024)
				return "", preview, nil
			}
			return "", nil, nil
		}
		return string(b), nil, nil
	}
	text, imageNow, err := read(out.current)
	if err != nil {
		return err
	}
	out.currentImage = imageNow
	if q.compare {
		before, imageBefore, err := read(out.parent)
		out.parentImage = imageBefore
		if err != nil || out.binary {
			return err
		}
		text, err = artifact.DiffText(fmt.Sprintf("v%d", out.parent.Number), fmt.Sprintf("v%d", out.current.Number), before, text)
		if errors.Is(err, artifact.ErrTooLarge) {
			out.large = true
			return nil
		}
		if err != nil {
			return err
		}
	}
	// Bound both the number of UI rows and the size of a single long line.
	fullLen := len(text)
	if lines := strings.SplitN(text, "\n", 201); len(lines) > 200 && lines[200] != "" {
		text = strings.Join(lines[:200], "\n")
	}
	out.text = strings.Clone(truncateRunes(text, 8000, ""))
	out.truncated = len(out.text) < fullLen
	return nil
}

func (s *Shell) openTaskVersion(v *taskSessionPanel, q taskVersionRequest) {
	t := s.teamProjects()
	if t == nil || lanCollab(s).sessionPanel != v || teamProj(s).cu.acting != "" || !q.allowed(v.data) {
		return
	}
	v.versions = taskVersionPanel{request: &q, busy: true}
	var result taskVersionResult
	s.collabRun("task-version", func(ctx context.Context) (err error) {
		result, err = q.read(ctx, t, v.pid, v.runID)
		return err
	}, func(err error) {
		if lanCollab(s).sessionPanel != v || v.versions.request != &q || !q.allowed(v.data) {
			return
		}
		v.versions.busy = false
		switch {
		case err == nil:
			v.versions.result = result
		case errors.Is(err, errTaskVersionMismatch):
			v.versions.problem = s.tr("内容与版本记录不一致，已停止预览", "Revision mismatch. Preview stopped.")
		default:
			v.versions.problem = s.tr("暂时无法读取此版本，请刷新后重试", "Could not load this version. Refresh and try again.")
			v.dirty = true
		}
	})
}

func (s *Shell) renderTaskVersions(v *taskSessionPanel, turn project.SessionTurn, help func(string)) {
	if turn.Action != "send" {
		return
	}
	key := fmt.Sprintf("cp-version-%d-", turn.Number)
	open := func(id string, pin project.SessionVersion, compare bool) {
		s.openTaskVersion(v, taskVersionRequest{
			me: v.data.Me, epoch: v.data.Epoch, turn: turn.Number,
			pickID: id, pin: pin, compare: compare,
		})
	}
	row := func(children func()) {
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(children)
	}
	for _, pin := range turn.Versions {
		row(func() {
			ui.Icon(lucide.FileText()).Style(style.TextColor(theme.Blue), style.FontSize(16))
			ui.Text(fmt.Sprintf("%s · v%d", pin.Title, pin.Number)).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
			s.consoleQuietBtn(key+"read-"+pin.RevisionID, s.tr("查看版本", "View version"), func() {
				open("", pin, false)
			})
			if pin.ParentID != "" {
				s.consoleQuietBtn(key+"compare-"+pin.RevisionID, s.tr("对比上一版", "Compare to previous"), func() {
					open("", pin, true)
				})
			}
		})
	}
	panel := &v.versions
	q := panel.request
	active := q != nil && q.turn == turn.Number && q.allowed(v.data)
	if canAttachTaskVersion(v.data) && (!active || q.pin.RevisionID != "") {
		row(func() {
			s.consoleQuietBtn(key+"pick", s.tr("关联交付物", "Link deliverable"), func() { open("", project.SessionVersion{}, false) })
		})
	}
	if !active {
		return
	}
	clear := func() {
		v.versions = taskVersionPanel{}
		s.invalidate()
	}
	out := panel.result
	row(func() {
		if q.pin.RevisionID != "" {
			label := fmt.Sprintf("%s · v%d", q.pin.Title, q.pin.Number)
			if q.compare && out.parent.ID != "" {
				label = fmt.Sprintf("%s · v%d → v%d", q.pin.Title, out.parent.Number, q.pin.Number)
			}
			help(label)
		} else if q.pickID != "" {
			s.consoleQuietBtn(key+"back", s.tr("← 交付物", "← Deliverables"), func() { open("", project.SessionVersion{}, false) })
			help(out.item.Title)
		} else {
			help(s.tr("选择项目内已共享的版本。关联后，原交付物仍对项目成员可见。", "Choose a shared version. Project members keep access to the original."))
		}
		s.consoleQuietBtn(key+"close", s.tr("收起", "Close"), clear)
	})
	switch {
	case panel.busy:
		help(s.tr("正在读取…", "Loading…"))
	case panel.problem != "":
		help(panel.problem)
	case q.pin.RevisionID != "":
		meta := func(rev project.ArtifactRevision, bitmap *ui.Bitmap) {
			help(fmt.Sprintf("v%d · %s · %s · %s", rev.Number, wbHumanBytes(rev.Size), rev.Author, rev.CreatedAt.Local().Format("2006-01-02 15:04")))
			if bitmap != nil {
				ui.Image(bitmap).Fit(ui.Contain).Style(style.Width(style.Fill), style.Height(190))
			}
		}
		if q.compare {
			meta(out.parent, out.parentImage)
		}
		meta(out.current, out.currentImage)
		switch {
		case out.binary && (out.currentImage != nil || out.parentImage != nil):
			return
		case out.binary:
			help(s.tr("二进制版本，仅显示版本信息", "Binary content. Showing version details only."))
		case out.large:
			help(s.tr("内容过大，仅显示版本信息", "Too large for preview. Showing version details only."))
		case q.compare && out.text == "":
			help(s.tr("两版内容相同", "No changes"))
		case q.compare:
			s.renderTaskTextChanges(key+"diff-"+q.pin.RevisionID, out.text, out.parent.Number, out.current.Number)
		case out.text == "":
			help(s.tr("此版本内容为空", "This version is empty"))
		default:
			ui.ScrollView().Key(key+"text-"+q.pin.RevisionID).Style(style.Width(style.Fill), style.MaxHeight(240)).Children(func() {
				collabMonoBox(key+"body", out.text)
			})
		}
		if out.truncated {
			help(s.tr("以上仅为部分内容，完整版本见项目交付物。", "Partial preview. See the project deliverable for the full version."))
		}
	case q.pickID == "":
		if len(out.items) == 0 {
			help(s.tr("暂无共享交付物，可先在项目的「交付物」中发布。", "Publish a deliverable in the project first."))
		}
		for _, a := range out.items {
			row(func() {
				help(fmt.Sprintf("%s · v%d", a.Title, a.Revision))
				s.consoleQuietBtn(key+"select-"+a.ID, s.tr("选择版本", "Choose version"), func() { open(a.ID, project.SessionVersion{}, false) })
			})
		}
	default:
		for _, rev := range out.item.Revisions {
			row(func() {
				help(fmt.Sprintf("v%d · %s · %s · %s", rev.Number, wbHumanBytes(rev.Size), rev.Author, rev.CreatedAt.Local().Format("01-02 15:04")))
				if slices.ContainsFunc(turn.Versions, func(pin project.SessionVersion) bool {
					return pin.ArtifactID == q.pickID && pin.RevisionID == rev.ID
				}) {
					help(s.tr("已关联", "Linked"))
					return
				}
				s.consoleTintedBtn(key+"link-"+rev.ID, fmt.Sprintf(s.tr("关联 v%d", "Link v%d"), rev.Number), func() {
					if !v.busy && v.versions.request == q && q.allowed(v.data) {
						clear()
						s.changeTaskSession(v, "", project.SessionAction{Op: "attach", Number: q.turn, ArtifactID: q.pickID, RevisionID: rev.ID})
					}
				})
			})
		}
	}
}

// The comparison is already bounded and checked against the selected
// revisions. Use their version numbers in place of patch file headers.
func (s *Shell) renderTaskTextChanges(key, patch string, from, to int) {
	lines := strings.Split(strings.TrimRight(patch, "\n"), "\n")
	ui.ScrollView().Key(key).Style(style.Width(style.Fill), style.MaxHeight(240), style.Radius(10)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
			first := true
			for i, line := range lines {
				if i < 2 || line == "" {
					continue
				}
				bg, fg := theme.SurfaceLow, theme.Ink2
				label, content := "", line[1:]
				switch line[0] {
				case '@':
					if first {
						first = false
						continue
					}
					content = "…"
				case '-':
					label, fg, bg = fmt.Sprintf("−  v%d", from), theme.ErrFg, theme.ErrBg
				case '+':
					label, fg, bg = fmt.Sprintf("+  v%d", to), theme.OkFg, theme.OkBg
				case '\\':
					content = s.tr("文件末尾没有换行", "No newline at end of file")
				case ' ':
				default:
					content = line
				}
				ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Padding(8, 12), style.Background(bg)).Children(func() {
					ui.Text(label).Style(style.Font(mono), style.FontSize(12), style.Width(64), style.TextColor(fg))
					ui.Text(content).Style(style.FontSize(13), style.LineHeight(1.5), style.TextColor(fg), style.Grow(1), style.MinWidth(0))
				})
			}
		})
	})
}
