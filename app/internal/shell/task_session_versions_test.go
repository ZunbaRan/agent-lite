package shell

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/artifact"
	"agentlite/internal/project"
)

type versionFixture struct {
	session project.TaskSession
	item    project.Artifact
	content map[string]string
	reads   []string
	checks  int
	revoke  bool
}

func (f *versionFixture) TaskSession(context.Context, string, string) (project.TaskSession, error) {
	f.checks++
	if f.revoke && f.checks > 1 {
		return project.TaskSession{}, project.ErrForbidden
	}
	return f.session, nil
}

func (f *versionFixture) Artifacts(context.Context, string) ([]project.Artifact, error) {
	return []project.Artifact{f.item}, nil
}

func (f *versionFixture) Artifact(context.Context, string, string) (project.Artifact, error) {
	return f.item, nil
}

func (f *versionFixture) ArtifactContent(_ context.Context, _, _, rev string) ([]byte, error) {
	f.reads = append(f.reads, rev)
	return []byte(f.content[rev]), nil
}

func taskVersionFixture() (*versionFixture, taskVersionRequest) {
	pin := project.SessionVersion{ArtifactID: "a", RevisionID: "second", ParentID: "first", Number: 2, Title: "合同"}
	q := taskVersionRequest{epoch: 4, me: "alice", turn: 6, pin: pin, compare: true}
	f := &versionFixture{
		session: project.TaskSession{
			Run: project.TaskRun{ProjectID: "p", ID: "r"}, Me: q.me, Epoch: q.epoch, Role: project.RoleViewer,
			Turns: []project.SessionTurn{{Number: q.turn, Action: "send", Versions: []project.SessionVersion{pin}}},
		},
		item:    project.Artifact{ProjectID: "p", ID: "a", HeadRevisionID: "third", Title: "合同"},
		content: map[string]string{"first": "支付 10 元\n", "second": "支付 20 元\n", "third": "支付 30 元\n"},
	}
	for i, id := range []string{"third", "second", "first"} {
		b := []byte(f.content[id])
		f.item.Revisions = append(f.item.Revisions, project.ArtifactRevision{
			ID: id, Number: 3 - i, ParentID: []string{"second", "first", ""}[i], Size: int64(len(b)), SHA256: artifact.Hash(b),
		})
	}
	return f, q
}

func TestTaskSessionVersionRead(t *testing.T) {
	f, q := taskVersionFixture()
	got, err := q.read(t.Context(), f, "p", "r")
	if err != nil || !strings.Contains(got.text, "-支付 10 元\n+支付 20 元") || strings.Contains(got.text, "30 元") ||
		!slices.Equal(f.reads, []string{"second", "first"}) || f.checks != 2 {
		t.Fatalf("incorrect pinned diff %q, %v, %v", got.text, f.reads, err)
	}
	q.compare = false
	got, err = q.read(t.Context(), f, "p", "r")
	if err != nil || got.text != f.content["second"] {
		t.Fatalf("pinned view %q: %v", got.text, err)
	}
	f.content["second"] = f.content["third"]
	if got, err = q.read(t.Context(), f, "p", "r"); !errors.Is(err, errTaskVersionMismatch) || got.text != "" {
		t.Fatalf("mismatched bytes accepted: %q %v", got.text, err)
	}
}

func TestTaskSessionVersionAccess(t *testing.T) {
	for name, change := range map[string]func(*versionFixture, *taskVersionRequest){
		"wrong member":   func(f *versionFixture, q *taskVersionRequest) { f.session.Me = "bob" },
		"stale ACL":      func(f *versionFixture, q *taskVersionRequest) { f.session.Epoch++ },
		"another turn":   func(f *versionFixture, q *taskVersionRequest) { q.turn++ },
		"not pinned":     func(f *versionFixture, q *taskVersionRequest) { f.session.Turns[0].Versions = nil },
		"wrong project":  func(f *versionFixture, q *taskVersionRequest) { f.item.ProjectID = "other" },
		"wrong parent":   func(f *versionFixture, q *taskVersionRequest) { f.item.Revisions[1].ParentID = "third" },
		"missing parent": func(f *versionFixture, q *taskVersionRequest) { f.item.Revisions = f.item.Revisions[:2] },
		"empty revision": func(f *versionFixture, q *taskVersionRequest) {
			q.pin.RevisionID = ""
			f.session.Turns[0].Versions[0] = q.pin
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, q := taskVersionFixture()
			change(f, &q)
			if got, err := q.read(t.Context(), f, "p", "r"); err == nil || len(f.reads) > 0 || got.text != "" {
				t.Fatalf("unexpected content %q, reads %v, err %v", got.text, f.reads, err)
			}
		})
	}
	f, q := taskVersionFixture()
	f.revoke = true
	if got, err := q.read(t.Context(), f, "p", "r"); !errors.Is(err, project.ErrForbidden) || got.text != "" || got.item.ID != "" {
		t.Fatalf("content returned after revocation: %+v, %v", got, err)
	}
}

func TestTaskSessionVersionBinaryAndSize(t *testing.T) {
	f, q := taskVersionFixture()
	f.content["second"] = "a\x00b"
	r := &f.item.Revisions[1]
	r.Size = 3
	r.SHA256 = artifact.Hash([]byte(f.content["second"]))
	got, err := q.read(t.Context(), f, "p", "r")
	if err != nil || !got.binary || got.text != "" || got.current.ID != "second" || got.parent.ID != "first" {
		t.Fatalf("binary preview: %+v, %v", got, err)
	}
	f.reads = nil
	r.Size = artifact.MaxDiffBytes + 1
	got, err = q.read(t.Context(), f, "p", "r")
	if err != nil || !got.large || len(f.reads) > 0 {
		t.Fatalf("oversize preview: %+v, %v", got, err)
	}
}

func TestTaskSessionVersionImageComparison(t *testing.T) {
	f, q := taskVersionFixture()
	for i, id := range []string{"first", "second"} {
		raw := makeTestPNG(t, 30+i, 20)
		f.content[id] = string(raw)
		rev := &f.item.Revisions[2-i]
		rev.Size = int64(len(raw))
		rev.SHA256 = artifact.Hash(raw)
	}
	got, err := q.read(t.Context(), f, "p", "r")
	if err != nil || got.parentImage == nil || got.currentImage == nil || got.text != "" {
		t.Fatalf("image versions not previewed: %+v, %v", got, err)
	}
}

func TestTaskSessionVersionPreviewLimits(t *testing.T) {
	f, q := taskVersionFixture()
	q.compare = false
	for _, text := range []string{strings.Repeat("甲", 8000), strings.Repeat("合同\n", 200)} {
		raw := text + "余下内容"
		f.content["second"] = raw
		r := &f.item.Revisions[1]
		r.Size, r.SHA256 = int64(len(raw)), artifact.Hash([]byte(raw))
		got, err := q.read(t.Context(), f, "p", "r")
		if err != nil || !got.truncated || got.text != strings.TrimSuffix(text, "\n") {
			t.Fatalf("preview bounds: length %d, truncated %v, %v", len(got.text), got.truncated, err)
		}
	}
}

func TestTaskSessionVersionPickerAndView(t *testing.T) {
	f, q := taskVersionFixture()
	e, _ := setupWorkbenchTestEnv(t)
	v := &taskSessionPanel{data: f.session}
	render := func() *ui.Tester {
		ct := ui.NewTester(func() {
			ui.Column().Children(func() {
				e.s.renderTaskVersions(v, v.data.Turns[0], func(label string) { ui.Text(label) })
			})
		}, 760, 700)
		settle(ct)
		return ct
	}
	preview, err := q.read(t.Context(), f, "p", "r")
	if err != nil {
		t.Fatal(err)
	}
	v.versions = taskVersionPanel{request: &q, result: preview}
	ct := render()
	if !ct.HasText("对比上一版") || ct.HasText("关联交付物") || !ct.HasText("收起") {
		t.Fatal(ct.Texts())
	}
	if err := ct.Click("收起"); err != nil || v.versions.request != nil {
		t.Fatalf("close: %v", err)
	}
	pick := taskVersionRequest{me: q.me, epoch: q.epoch, turn: q.turn}
	f.session.Role = project.RoleEditor
	f.session.Controller = f.session.Me
	if pick.allowed(f.session) {
		t.Fatal("controller can link without assignment")
	}
	f.session.Assignee = f.session.Me
	list, err := pick.read(t.Context(), f, "p", "r")
	if err != nil || len(list.items) != 1 {
		t.Fatalf("picker: %v %v", list, err)
	}
	pick.pickID = list.items[0].ID
	options, err := pick.read(t.Context(), f, "p", "r")
	if err != nil {
		t.Fatal(err)
	}
	v.data = f.session
	v.versions = taskVersionPanel{request: &pick, result: options}
	ct = render()
	if !ct.HasText("关联 v1") || !ct.HasText("已关联") || ct.HasText("关联 v2") {
		t.Fatal(ct.Texts())
	}
	v.data.Role = project.RoleViewer
	if ct = render(); ct.HasText("关联 v1") || ct.HasText("已关联") {
		t.Fatal(ct.Texts())
	}
}
