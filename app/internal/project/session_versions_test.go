package project

import (
	"errors"
	"testing"
)

func TestTaskSessionVersionPinsProjectRevision(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	defer s.Close()
	create := func(id string) Artifact {
		t.Helper()
		a, err := s.CreateArtifact(ada, id, ArtifactInput{Kind: "markdown", Title: "合同", Content: []byte("first")})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := create(pid)
	second, err := s.UpdateArtifact(ada, pid, first.ID, ArtifactInput{ExpectedRevisionID: first.HeadRevisionID, Content: []byte("second")})
	if err != nil {
		t.Fatal(err)
	}
	other := create(pid)
	info, err := s.Create(ada, CreateInput{Title: "Other", Kind: "product-dev", Description: "Other project"})
	if err != nil {
		t.Fatal(err)
	}
	foreign := create(info.ID)

	s.lock()
	defer s.unlock()
	r, _, err := s.access(ada, pid, needView)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []SessionVersion{
		{ArtifactID: first.ID, RevisionID: first.HeadRevisionID, Title: "合同", Number: 1},
		{ArtifactID: first.ID, RevisionID: second.HeadRevisionID, ParentID: first.HeadRevisionID, Title: "合同", Number: 2},
	} {
		got, err := s.sessionVersion(r, want.ArtifactID, want.RevisionID)
		if err != nil || got != want {
			t.Fatalf("version %+v, %v, want %+v", got, err, want)
		}
	}
	for _, tc := range []struct {
		aid, rev string
		want     error
	}{
		{first.ID, "", ErrInvalid},
		{first.ID, "  ", ErrInvalid},
		{"", first.HeadRevisionID, ErrInvalid},
		{first.ID, other.HeadRevisionID, ErrNotFound},
		{foreign.ID, foreign.HeadRevisionID, ErrNotFound},
	} {
		if got, err := s.sessionVersion(r, tc.aid, tc.rev); !errors.Is(err, tc.want) || got != (SessionVersion{}) {
			t.Fatalf("unexpected version for %q/%q: %+v, %v", tc.aid, tc.rev, got, err)
		}
	}
}

func TestTaskSessionVersionAttachAuthority(t *testing.T) {
	s, pid, _ := newSharedForTest(t)
	defer s.Close()
	host := ada
	host.DeviceID = "original"
	id := mustPost(t, s, host, pid, RoomMessageInput{Body: "@agent review"}).TaskRun.ID
	if _, err := s.UpdateTaskRun(host, pid, id, TaskRunUpdate{Status: TaskRunRunning, StartIfQueued: true}); err != nil {
		t.Fatal(err)
	}
	v, err := s.TaskSession(host, pid, id)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.CreateArtifact(host, pid, ArtifactInput{Kind: "markdown", Title: "合同", Content: []byte("first")})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.UpdateArtifact(host, pid, first.ID, ArtifactInput{ExpectedRevisionID: first.HeadRevisionID, Content: []byte("second")})
	if err != nil {
		t.Fatal(err)
	}
	epoch := v.Epoch
	act := func(a Actor, in SessionAction, want error) {
		t.Helper()
		if in.Epoch == 0 {
			in.Epoch = epoch
		}
		res, err := s.ActOnTaskSession(a, pid, id, in)
		if !errors.Is(err, want) {
			t.Fatalf("%s %s: %v, want %v", a.At(), in.Op, err, want)
		}
		if err == nil {
			epoch = res.Epoch
		}
	}
	act(host, SessionAction{Op: "grant", UID: bob.UID}, nil)
	act(bob, SessionAction{Op: "send", Body: "review", Number: 1}, nil)
	link := SessionAction{Op: "attach", ArtifactID: first.ID, RevisionID: first.HeadRevisionID, Number: 1}
	act(bob, link, ErrForbidden) // controlling AI does not grant filing authority
	act(vic, link, ErrForbidden)
	act(host, link, nil)
	act(host, link, nil)
	act(bob, SessionAction{Op: "stop", Number: 2}, nil)
	link.Number = 2
	act(host, link, ErrInvalid)
	originalEpoch := epoch
	act(host, SessionAction{Op: "reclaim"}, nil)
	act(host, SessionAction{Op: "assign", UID: bob.UID}, nil)
	link.Number, link.RevisionID, link.Epoch = 1, second.HeadRevisionID, originalEpoch
	act(bob, link, ErrForbidden)
	link.Epoch = epoch
	act(bob, link, nil)
	act(bob, link, nil)
	act(host, SessionAction{Op: "assign"}, nil)
	act(bob, link, ErrForbidden)
	// An authorized viewer sees the exact historical references. No version
	// is silently moved onto the stop action or to another control epoch.
	v, err = s.TaskSession(vic, pid, id)
	if err != nil || len(v.Turns) != 2 || len(v.Turns[0].Versions) != 2 || len(v.Turns[1].Versions) != 0 ||
		v.Turns[0].Epoch != originalEpoch || v.Turns[0].Versions[0].RevisionID != first.HeadRevisionID ||
		v.Turns[0].Versions[1].RevisionID != second.HeadRevisionID || v.Turns[0].Versions[1].ParentID != first.HeadRevisionID {
		t.Fatalf("turns after attachment %+v, %v", v.Turns, err)
	}
	act(host, SessionAction{Op: "restrict"}, nil)
	if hidden, err := s.TaskSession(vic, pid, id); !errors.Is(err, ErrForbidden) || len(hidden.Turns) != 0 {
		t.Fatalf("links visible after revocation: %+v, %v", hidden.Turns, err)
	}
	if _, err := s.Artifact(vic, pid, first.ID); err != nil {
		t.Fatalf("session revocation changed project artifact visibility: %v", err)
	}
}
