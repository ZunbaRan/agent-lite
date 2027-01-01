package shell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/project"
	"agentlite/internal/store"
)

func TestTaskSessionLostClaimResponses(t *testing.T) {
	for _, lost := range []string{"take", "begin"} {
		t.Run(lost, func(t *testing.T) {
			request := project.SessionAction{Op: "take", Epoch: 2, ClaimID: "stable", Idle: true}
			cmd := project.SessionCommand{Number: 1, Epoch: 2, Action: "send", ClaimID: "stable"}
			begun, dropped := false, false
			call := func(action project.SessionAction) (project.SessionResult, error) {
				if action.ClaimID != cmd.ClaimID || action.Epoch != cmd.Epoch {
					t.Fatal(action)
				}
				result := project.SessionResult{Epoch: 2, Granted: true}
				switch action.Op {
				case "take":
					if !begun {
						result.Command = &cmd
					}
				case "begin":
					if begun || action.Number != cmd.Number {
						t.Fatal(action)
					}
					begun, result.Dispatch = true, true
				default:
					t.Fatal(action)
				}
				if !dropped && action.Op == lost {
					dropped = true
					return project.SessionResult{}, project.ErrOffline
				}
				return result, nil
			}
			if got, err := claimTaskCommand(request, call); got != nil || !errors.Is(err, project.ErrOffline) {
				t.Fatal(got, err)
			}
			got, err := claimTaskCommand(request, call)
			if err != nil || !begun || (got != nil) != (lost == "take") {
				t.Fatal(got, err)
			}
			if got, err := claimTaskCommand(request, call); got != nil || err != nil {
				t.Fatal("repeated dispatch", got, err)
			}
		})
	}
}

type testTaskReceiptHost struct {
	project.ServerConn
	next chan project.SessionAction
	err  error
}

func (h *testTaskReceiptHost) HostConnFor(string) (project.ServerConn, bool) {
	return h.ServerConn, true
}
func (h *testTaskReceiptHost) ActOnTaskSession(ctx context.Context, pid, id string, in project.SessionAction) (project.SessionResult, error) {
	select {
	case h.next <- in:
	case <-ctx.Done():
		return project.SessionResult{}, ctx.Err()
	}
	return project.SessionResult{}, h.err
}

func TestTaskSessionOfflineReceiptResumesWithoutContent(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	host := &testTaskReceiptHost{ServerConn: project.ServerConn{UID: "user", ServerID: "srv", Token: "PRIVATE_TOKEN"}, next: make(chan project.SessionAction, 2), err: project.ErrOffline}
	r := taskReceipt{ProjectID: "pid", RunID: "run", Epoch: 1, Number: 7, Status: "done", ClaimID: "id", At: time.Now().UnixMilli(), UID: "user", ServerID: "srv"}
	recv := func() project.SessionAction {
		t.Helper()
		select {
		case a := <-host.next:
			if a.Op != "receipt" || a.Number != r.Number || a.Status != r.Status || a.ClaimID != r.ClaimID {
				t.Fatal(a)
			}
			return a
		case <-time.After(3 * time.Second):
			t.Fatal("missing receipt")
			return project.SessionAction{}
		}
	}
	var before, after taskReceiptOutbox
	defer before.close()
	defer after.close()
	before.submit(dir, host, r, "PRIVATE_PREVIEW")
	if recv().Body != "PRIVATE_PREVIEW" {
		t.Fatal("missing initial preview")
	}
	before.close()
	paths, _ := filepath.Glob(filepath.Join(dir.Path(), receiptFolder, "*.json"))
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	data, err := os.ReadFile(paths[0])
	if err != nil || strings.Contains(string(data), "PRIVATE") {
		t.Fatal(string(data), err)
	}
	host.err = nil
	after.resume(dir, host)
	if recv().Body != "" {
		t.Fatal("replayed a preview after restart")
	}
	after.close()
	if _, err := os.Stat(paths[0]); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestTaskSessionReceiptStaysWithOriginalIdentity(t *testing.T) {
	r := taskReceipt{UID: "user", ServerID: "server", Status: "running", At: time.Now().UnixMilli()}
	host := &testTaskReceiptHost{next: make(chan project.SessionAction, 2)}
	for _, c := range []project.ServerConn{{ServerID: "server", UID: "other"}, {ServerID: "other", UID: "user"}} {
		host.ServerConn = c
		r.deliver(t.Context(), host, "", "")
	}
	if len(host.next) != 0 {
		t.Fatal("wrong receipt destination")
	}
}

func TestTaskSessionReclaimKeepsTurnIsolation(t *testing.T) {
	l := &taskLive{epoch: 7, previewEpoch: 7, sharePreview: true, text: true, active: &project.SessionCommand{Epoch: 7, Number: 9}, foreignDone: func() {}}
	l.record(agent.Event{Kind: agent.TextDelta, Text: "PRIVATE"})
	l.pending[0].Preview = "PRIVATE"
	l.disarm()
	s := &Shell{taskLive: map[string]*taskLive{"thread": l}}
	if l.foreignDone == nil || s.taskControlError("thread") == nil || l.text || l.pending[0].Preview != "" || l.body.Len() != 0 {
		t.Fatal("bad control transition")
	}
	l.record(agent.Event{Kind: agent.TurnDone})
	l.active = nil
	l.record(agent.Event{Kind: agent.StatusChg, Status: agent.Ready})
	if len(l.pending) != 2 || l.pending[1].Number != 9 || l.pending[1].Phase != "done" {
		t.Fatal(l.pending)
	}
}

func TestTaskSessionFailedTurnDoesNotReportSuccess(t *testing.T) {
	l := &taskLive{text: true, previewEpoch: 1}
	l.record(agent.Event{Kind: agent.Error, Text: "private error detail"})
	l.record(agent.Event{Kind: agent.TurnDone})
	if l.pending[len(l.pending)-1].Phase != "failed" || l.text {
		t.Fatal(l.pending)
	}
	l.record(agent.Event{Kind: agent.Error})
	l.record(agent.Event{Kind: agent.Retrying})
	l.record(agent.Event{Kind: agent.TurnDone})
	if l.pending[len(l.pending)-1].Phase != "done" {
		t.Fatal(l.pending)
	}
}
