package shell

import (
	"testing"
	"time"

	"agentlite/internal/sandbox"
)

func TestSandboxGrantCacheExpiresPerSessionAndNamespace(t *testing.T) {
	now := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
	c := newSandboxGrantCache(30*time.Minute, func() time.Time { return now })

	if c.allowed("wb-1", "mcp__github") {
		t.Fatal("no grant yet")
	}
	c.grant("wb-1", "mcp__github")
	if !c.allowed("wb-1", "mcp__github") {
		t.Fatal("grant not honored")
	}
	if c.allowed("wb-2", "mcp__github") {
		t.Fatal("grant leaked to another session")
	}
	if c.allowed("wb-1", "mcp__gmail") {
		t.Fatal("grant leaked to another namespace")
	}

	// "" and "main" are the same session.
	c.grant("", "todo_add")
	if !c.allowed(mainSessionID, "todo_add") {
		t.Fatal("empty session id must mean the main session")
	}

	now = now.Add(29 * time.Minute)
	if !c.allowed("wb-1", "mcp__github") {
		t.Fatal("grant expired early")
	}
	now = now.Add(time.Minute)
	if c.allowed("wb-1", "mcp__github") {
		t.Fatal("grant outlived its 30 minutes")
	}

	c.grant("wb-3", "mcp__notion")
	c.grant("wb-3", "subagent")
	c.revokeSession("wb-3")
	if c.allowed("wb-3", "mcp__notion") || c.allowed("wb-3", "subagent") {
		t.Fatal("revokeSession left grants behind")
	}
}

func TestConfirmSandboxToolUsesAskModeGrants(t *testing.T) {
	s := &Shell{} // headless: an unanswered Ask in ModeAsk blocks
	t.Cleanup(func() { sandboxGrantsByShell.Delete(s) })
	ask := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "ask mode requires confirmation"}

	if block, _ := s.ConfirmSandboxToolForSession("wb-1", sandbox.ModeAsk, "mcp__github__create_issue", nil, ask); !block {
		t.Fatal("ungranted external MCP call in ask mode must block without a UI")
	}

	s.sandboxGrants().grant("wb-1", "mcp__github")
	if block, reason := s.ConfirmSandboxToolForSession("wb-1", sandbox.ModeAsk, "mcp__github__list_issues", nil, ask); block {
		t.Fatalf("granted namespace blocked: %s", reason)
	}
	if block, _ := s.ConfirmSandboxToolForSession("wb-2", sandbox.ModeAsk, "mcp__github__list_issues", nil, ask); !block {
		t.Fatal("grant applied to another session")
	}
	high := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskHigh, Reason: "high"}
	if block, _ := s.ConfirmSandboxToolForSession("wb-1", sandbox.ModeAsk, "mcp__github__delete_repo", nil, high); !block {
		t.Fatal("a High risk decision must never be covered by a grant")
	}

	// Shell tools are never granted by namespace, even if a grant exists.
	s.sandboxGrants().grant("wb-1", "bash")
	bashAsk := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskLow, Reason: "ask mode requires confirmation for bash commands"}
	if block, _ := s.ConfirmSandboxToolForSession("wb-1", sandbox.ModeAsk, "bash", map[string]any{"command": "ls"}, bashAsk); !block {
		t.Fatal("bash must always prompt in ask mode")
	}
}

func TestConfirmSandboxToolRecordsGrantAfterApproval(t *testing.T) {
	e, _, _, _ := setupRichShell(t)
	e.s.ShowConsole("test")
	t.Cleanup(func() { sandboxGrantsByShell.Delete(e.s) })
	sid := e.s.activeSessID()

	dec := sandbox.Decision{Ask: true, RiskLevel: sandbox.RiskMedium, Reason: "ask mode requires confirmation for external MCP tool"}
	result := make(chan bool, 1)
	go func() {
		block, _ := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__github__create_issue", map[string]any{"title": "x"}, dec)
		result <- block
	}()

	var card *confirmCard
	waitUntil(t, 2*time.Second, func() bool {
		e.s.runQueued()
		for _, m := range e.s.chat.msgs {
			if m.confirm != nil {
				card = m.confirm
				return true
			}
		}
		return false
	}, "confirm card for the external MCP call")
	e.s.answerConfirm(card, true)
	if blocked := <-result; blocked {
		t.Fatal("approved call blocked")
	}

	// A second call in the same namespace no longer prompts.
	before := 0
	for _, m := range e.s.chat.msgs {
		if m.confirm != nil {
			before++
		}
	}
	if block, reason := e.s.ConfirmSandboxToolForSession(sid, sandbox.ModeAsk, "mcp__github__add_label", nil, dec); block {
		t.Fatalf("granted namespace blocked: %s", reason)
	}
	e.s.runQueued()
	after := 0
	for _, m := range e.s.chat.msgs {
		if m.confirm != nil {
			after++
		}
	}
	if after != before {
		t.Fatalf("a granted call showed another confirm card (%d -> %d)", before, after)
	}

	if e.s.sandboxGrants().allowed(sid, "mcp__gmail") {
		t.Fatal("approval granted an unrelated namespace")
	}
}
