package shell

import (
	"path/filepath"
	"strings"
	"testing"

	"agentlite/internal/memory"
)

// TestSessionProject1ToN_DetachNeverInterruptsAndPassiveHitAmbiguity verifies
// PRD Chapter 5 (rev 539):
//  1. UnmountProjectFromAllSessions detaches a Project from Main Chat & Side
//     Chats without interrupting or clearing any session's state or history.
//  2. Main Chat autoRecallPrefix emits passive_project_hit on a unique match and
//     project_ambiguity hard guard when >=2 projects match ambiguously.
func TestSessionProject1ToN_DetachNeverInterruptsAndPassiveHitAmbiguity(t *testing.T) {
	e := newEnv(t)
	s := e.s
	mem := memory.Open(filepath.Join(t.TempDir(), "workspace"))
	s.mem = mem

	if _, err := mem.CreateProjectSpace("xinghai-ma", "星海并购案", "deal", "M&A"); err != nil {
		t.Fatalf("create xinghai-ma: %v", err)
	}
	if _, err := mem.CreateProjectSpace("xinghai-fin", "星海融资案", "deal", "Financing"); err != nil {
		t.Fatalf("create xinghai-fin: %v", err)
	}
	if _, err := mem.CreateProjectSpace("beta-audit", "Beta Audit", "matter", "Audit"); err != nil {
		t.Fatalf("create beta-audit: %v", err)
	}

	// Mount xinghai-ma on Main Chat and open a Side Chat also bound to xinghai-ma.
	if err := s.MountProject(mainSessionID, "xinghai-ma"); err != nil {
		t.Fatalf("MountProject main: %v", err)
	}
	s.startSideChat("星海讨论", "xinghai-ma")
	sideID := s.sess.activeID
	if sideID == mainSessionID {
		t.Fatalf("expected active session to be new side chat")
	}
	// Simulate active chat history in Side Chat before revoking access to xinghai-ma.
	s.addMsg(&message{role: roleUser, text: "先记录下讨论要点", done: true})

	// Detach xinghai-ma across ALL sessions (simulating archive / purge / member removal).
	affected := s.UnmountProjectFromAllSessions("xinghai-ma")
	if len(affected) != 2 {
		t.Fatalf("expected both main and side sessions detached, got %v", affected)
	}
	if got := s.SessionMountedProjects(mainSessionID); len(got) != 0 {
		t.Fatalf("expected main mounts empty, got %v", got)
	}
	if got := s.SessionMountedProjects(sideID); len(got) != 0 {
		t.Fatalf("expected side mounts empty, got %v", got)
	}
	// Session MUST stay active and keep its messages uninterrupted!
	if s.sess.activeID != sideID {
		t.Fatalf("active session must not be switched or closed on project detach")
	}
	if len(s.chat.msgs) == 0 || s.chat.msgs[0].text != "先记录下讨论要点" {
		t.Fatalf("session history must remain intact after project detach")
	}

	// Verify chatScopePrefix declares 1:N decoupled directory architecture.
	s.sess.scopeSent = false
	scope := s.chatScopePrefix()
	if !strings.Contains(scope, "1:N decoupled") {
		t.Fatalf("expected 1:N decoupled note in chatScopePrefix, got:\n%s", scope)
	}

	// Switch back to Main Chat to verify passive hit & ambiguity guard.
	s.switchSession(mainSessionID)
	recallSingle := s.autoRecallPrefix("帮我看下 Beta Audit 的最新进展")
	if !strings.Contains(recallSingle, "passive_project_hit") || !strings.Contains(recallSingle, "beta-audit") {
		t.Fatalf("expected passive_project_hit for unique Beta Audit match, got:\n%s", recallSingle)
	}

	recallAmbiguous := s.autoRecallPrefix("星海那边的协议改好了")
	if !strings.Contains(recallAmbiguous, "project_ambiguity") ||
		!strings.Contains(recallAmbiguous, "xinghai-ma") ||
		!strings.Contains(recallAmbiguous, "xinghai-fin") {
		t.Fatalf("expected project_ambiguity guard for ambiguous 星海 mention, got:\n%s", recallAmbiguous)
	}
}
