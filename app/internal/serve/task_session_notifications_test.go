package serve

import (
	"testing"

	"agentlite/internal/project"
)

func TestTaskSessionUpdatesNeverWakeGuestLongPoll(t *testing.T) {
	s := &Server{}
	const id = "t-abcdefgh23"
	ch := s.guests.bell(id)
	for _, kind := range []string{project.ChangeKindSession, project.ChangeKindSessionAssignment} {
		s.onProjectChange(project.ChangeEvent{Kind: kind, ProjectID: id})
		select {
		case <-ch:
			t.Fatalf("guest woke for %s", kind)
		default:
		}
	}
	s.onProjectChange(project.ChangeEvent{Kind: project.ChangeKindChat, ProjectID: id})
	select {
	case <-ch:
	default:
		t.Fatal("missed public chat")
	}
}
