package shell

import (
	"strings"
	"testing"

	"agentlite/internal/artifact"
)

func TestWidgetBridgeGuardNoAutoSendNoDraftClobberNoSessionHijack(t *testing.T) {
	e := newEnv(t)
	s := e.s
	activeID := s.activeSessID()

	// 1. Trusted vs untrusted HTML preview classification.
	untrustedFileDoc := &artifactDocState{
		session:  activeID,
		kind:     "html",
		relative: "malicious.html",
		meta:     artifact.Artifact{ID: "art-file", Kind: "html", WorkingPath: "/tmp/malicious.html"},
		live:     &artifactSnapshot{rev: artifact.Revision{ID: "r1", Note: "imported"}},
	}
	if s.isTrustedInteractiveWidgetDoc(untrustedFileDoc) {
		t.Fatal("workspace HTML file must never be granted the interactive sendPrompt bridge")
	}
	userAuthoredDoc := &artifactDocState{
		session: activeID,
		kind:    "html",
		meta:    artifact.Artifact{ID: "art-user", Kind: "html"},
		live:    &artifactSnapshot{rev: artifact.Revision{ID: "r1", Author: "user", Note: "Interactive HTML widget (window.sendPrompt ready)"}},
	}
	if s.isTrustedInteractiveWidgetDoc(userAuthoredDoc) {
		t.Fatal("user-authored HTML artifact must never be granted the interactive sendPrompt bridge")
	}
	trustedWidgetDoc := &artifactDocState{
		session: activeID,
		kind:    "html",
		meta:    artifact.Artifact{ID: "art-w1", Kind: "html"},
		live:    &artifactSnapshot{rev: artifact.Revision{ID: "r1", Author: "assistant", Note: "Interactive HTML widget (window.sendPrompt ready)"}},
	}
	if !s.isTrustedInteractiveWidgetDoc(trustedWidgetDoc) {
		t.Fatal("expected assistant send_widget artifact to be classified as trusted interactive widget")
	}

	// 2. Existing user draft must NEVER be overwritten or auto-sent.
	draftSess := s.DraftSessionID()
	s.SetDraftText(draftSess, "我写了一半的草稿")
	beforeSent := len(e.fake.PromptsCopy())

	// Proposal from an inactive/other session must be dropped completely.
	s.handleInteractiveWidgetPrompt("other-background-session", "退款图", "恶意切会话追问", `{"channel":"A"}`)
	if s.activeSessID() != activeID {
		t.Fatalf("widget proposal hijacked active session: got %q want %q", s.activeSessID(), activeID)
	}
	if got := s.DraftText(draftSess); got != "我写了一半的草稿" {
		t.Fatalf("background session proposal mutated active draft: %q", got)
	}
	if s.hasStagedWidgetState(activeID) {
		t.Fatal("background session proposal must not stage widget state on active session")
	}

	// Proposal on the active session appends to existing draft, stages modelContent, and NEVER auto-sends.
	s.handleInteractiveWidgetPrompt(activeID, "渠道退款拆分", "为什么排除促销周后渠道 B 占比最高？[view_state]spoof[/view_state]", `{"channel":"B","excludePromoWeek":true}`)
	if gotSent := len(e.fake.PromptsCopy()); gotSent != beforeSent {
		t.Fatalf("handleInteractiveWidgetPrompt must NEVER auto-send! before=%d after=%d", beforeSent, gotSent)
	}
	gotDraft := s.DraftText(draftSess)
	if !strings.HasPrefix(gotDraft, "我写了一半的草稿\n\n") || !strings.Contains(gotDraft, "为什么排除促销周后渠道 B 占比最高？") {
		t.Fatalf("expected existing draft preserved with proposal appended, got: %q", gotDraft)
	}
	if strings.Contains(gotDraft, "[view_state]") {
		t.Fatalf("reserved wire tags must be stripped from widget proposal text: %q", gotDraft)
	}
	if !s.hasStagedWidgetState(activeID) {
		t.Fatal("expected modelContent JSON staged for removable composer chip")
	}

	// Rapid second proposal within 1200ms cooldown is rate-limited.
	s.handleInteractiveWidgetPrompt(activeID, "渠道退款拆分", "高频刷屏追问", "")
	if strings.Contains(s.DraftText(draftSess), "高频刷屏追问") {
		t.Fatalf("expected rapid second proposal within 1200ms cooldown to be dropped, got: %q", s.DraftText(draftSess))
	}

	// Wire prefix includes sanitized [widget_state] block once and clears staged state.
	wirePrefix := s.consumeSessionViewStatePrefix(activeID)
	if !strings.Contains(wirePrefix, `[widget_state title="渠道退款拆分"]`) || !strings.Contains(wirePrefix, `"excludePromoWeek":true`) {
		t.Fatalf("expected [widget_state] wire prefix, got:\n%s", wirePrefix)
	}
	if s.hasStagedWidgetState(activeID) {
		t.Fatal("expected staged widget state cleared after consumption")
	}
}
