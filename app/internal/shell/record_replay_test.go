package shell

import (
	"strings"
	"testing"

	"agentlite/internal/botroster"
)

func TestRecordReplay_SessionPartitioningAndPrivateBotIsolation(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangZH)

	// 1. Start explicit recording in foreground session ("main") and also in a
	//    separate background session ("sess-bg").
	s.StartSkillRecording("fg-skill")
	s.StartSkillRecordingForSession("sess-bg", "bg-skill")

	// Feed tool calls to foreground session.
	s.observeToolEndForSkillRecorder(mainSessionID, "web_search", `{"query":"Q4 roadmap 2027-04"}`, "ok", false)
	s.observeToolEndForSkillRecorder(mainSessionID, "write", `{"path":"/Users/lu/exports/fg-report-2027-04.md"}`, "ok", false)

	// Feed tool calls to background session ("sess-bg").
	s.observeToolEndForSkillRecorder("sess-bg", "web_search", `{"query":"BG_ONLY_TASK_QUERY 2027-09"}`, "ok", false)
	s.observeToolEndForSkillRecorder("sess-bg", "bash", `{"command":"echo BG_ONLY_COMMAND"}`, "ok", false)
	s.observeToolEndForSkillRecorder("sess-bg", "write", `{"path":"/tmp/bg-only-artifact.csv"}`, "ok", false)

	// Create a Private Bot session and feed tool calls & direct steps into it.
	s.initBotService()
	botSvc := s.botSvc
	if botSvc == nil || botSvc.Roster == nil {
		t.Fatal("expected bot service roster to be initialized")
	}
	privBot, err := botSvc.Roster.Create(botroster.CreateBotRequest{
		Name:    "私密财务助手",
		Handle:  "private_finance_bot",
		Private: true,
	})
	if err != nil {
		t.Fatalf("create private bot: %v", err)
	}
	privSessID := "bot-sess-" + privBot.ID
	if !s.IsPrivateBotSession(privSessID) {
		t.Fatalf("expected %q to be recognized as Private Bot session", privSessID)
	}

	s.StartSkillRecordingForSession(privSessID, "private-should-never-record")
	s.observeToolEndForSkillRecorder(privSessID, "web_search", `{"query":"PRIVATE_BOT_QUERY_NEVER_RECORD"}`, "ok", false)
	s.observeToolEndForSkillRecorder(privSessID, "write", `{"path":"/tmp/PRIVATE_BOT_FILE_NEVER_RECORD.md"}`, "ok", false)
	if s.RecordSkillStepForSession(privSessID, RecordedStep{
		Kind:         "control_input",
		App:          "Notes",
		ControlLabel: "搜索",
		RawValue:     "PRIVATE_DIRECT_STEP",
	}) {
		t.Fatal("expected RecordSkillStepForSession to reject Private Bot session")
	}

	// Verify foreground session captured ONLY its own 2 steps — zero bleed from sess-bg or privSessID!
	fgRec := s.skillRecorderForSession(mainSessionID)
	if fgRec.RingLen() != 2 {
		t.Fatalf("foreground ring len = %d, want 2", fgRec.RingLen())
	}
	fgDraft := s.StopSkillRecording("fg-skill", "前台技能")
	if len(fgDraft.Steps) != 2 {
		t.Fatalf("foreground explicit recording steps = %d, want 2: %+v", len(fgDraft.Steps), fgDraft.Steps)
	}
	for _, forbidden := range []string{
		"BG_ONLY_TASK_QUERY",
		"BG_ONLY_COMMAND",
		"bg-only-artifact.csv",
		"PRIVATE_BOT_QUERY_NEVER_RECORD",
		"PRIVATE_BOT_FILE_NEVER_RECORD",
		"PRIVATE_DIRECT_STEP",
	} {
		if strings.Contains(fgDraft.Markdown, forbidden) {
			t.Fatalf("foreground SKILL.md leaked cross-session/private data %q:\n%s", forbidden, fgDraft.Markdown)
		}
	}
	fgPostHoc := s.CaptureRecentSkillSteps(20, "fg-posthoc", "")
	if len(fgPostHoc.Steps) != 2 {
		t.Fatalf("foreground post-hoc capture steps = %d, want 2", len(fgPostHoc.Steps))
	}

	// Verify background session captured ONLY its own 3 steps.
	bgRec := s.skillRecorderForSession("sess-bg")
	if bgRec.RingLen() != 3 {
		t.Fatalf("background ring len = %d, want 3", bgRec.RingLen())
	}
	bgDraft := s.StopSkillRecordingForSession("sess-bg", "bg-skill", "后台技能")
	if len(bgDraft.Steps) != 3 {
		t.Fatalf("background explicit recording steps = %d, want 3", len(bgDraft.Steps))
	}
	if strings.Contains(bgDraft.Markdown, "fg-report") || strings.Contains(bgDraft.Markdown, "PRIVATE_BOT") {
		t.Fatalf("background SKILL.md leaked foreign session data:\n%s", bgDraft.Markdown)
	}

	// Verify Private Bot session recorded 0 steps in ring and 0 in explicit recording.
	privRec := s.skillRecorderForSession(privSessID)
	if privRec.RingLen() != 0 {
		t.Fatalf("private bot ring len = %d, want 0", privRec.RingLen())
	}
	privDraft := s.StopSkillRecordingForSession(privSessID, "priv-skill", "")
	if len(privDraft.Steps) != 0 {
		t.Fatalf("private bot explicit steps = %d, want 0", len(privDraft.Steps))
	}
}

func TestRecordReplay_OpaqueAXRefNeverRetainsPlaintextPassword(t *testing.T) {
	e := newEnv(t)
	s := e.s
	s.setLanguage(LangZH)
	s.StartSkillRecording("desktop-login-and-search")

	// 1. Opaque AX ref "e14" with ordinary password "Hunter2!" -> MUST NEVER retain "Hunter2!"
	s.observeToolEndForSkillRecorder(mainSessionID, "desktop_act",
		`{"app":"Chrome","action":"type_text","ref":"e14","text":"Hunter2!"}`, "verified", false)

	// 2. Opaque AX ref with ax_set_value -> MUST NEVER retain plaintext value
	s.observeToolEndForSkillRecorder(mainSessionID, "desktop_act",
		`{"app":"Chrome","action":"ax_set_value","ref":"ax-12","value":"SecondPass99!"}`, "verified", false)

	// 3. Generic unconfirmed label/role -> MUST NEVER retain plaintext value
	s.observeToolEndForSkillRecorder(mainSessionID, "desktop_act",
		`{"app":"Chrome","action":"type_text","ref":"e18","label":"Input Box","role":"AXTextField","text":"ThirdSecret88!"}`, "verified", false)

	// 4. Explicit sensitive label/role checked BEFORE benign-looking ref:"body" -> MUST be dropped completely!
	s.observeToolEndForSkillRecorder(mainSessionID, "desktop_act",
		`{"app":"Safari","action":"type_text","ref":"body","label":"Account Password","role":"AXSecureTextField","text":"ExplicitPwd77!"}`, "verified", false)

	// 5. Explicit OTP / 2FA window/label -> MUST be dropped completely!
	s.observeToolEndForSkillRecorder(mainSessionID, "desktop_act",
		`{"app":"Safari","action":"type_text","ref":"e22","window":"Two-Factor OTP Verification","text":"492817"}`, "verified", false)

	// 6. Positively confirmed safe non-sensitive control (AXSearchField / Search) -> allowed & parameterized!
	s.observeToolEndForSkillRecorder(mainSessionID, "desktop_act",
		`{"app":"Safari","action":"type_text","ref":"e30","label":"Search","role":"AXSearchField","text":"2027-05 财务汇总"}`, "verified", false)

	rec := s.skillRecorderForSession(mainSessionID)
	ringSteps := rec.CaptureRecentSteps(20)
	if len(ringSteps) != 4 {
		t.Fatalf("expected 4 steps in ring (2 sensitive steps dropped, 3 opaque inputs redacted, 1 safe search kept), got %d: %+v", len(ringSteps), ringSteps)
	}
	if rec.RedactedCount() < 5 {
		t.Fatalf("expected at least 5 redactions/drops recorded, got %d", rec.RedactedCount())
	}

	secrets := []string{"Hunter2!", "SecondPass99!", "ThirdSecret88!", "ExplicitPwd77!", "492817"}
	for _, st := range ringSteps {
		blob := st.App + " " + st.Window + " " + st.ControlLabel + " " + st.RawValue + " " + st.SemanticIntent
		for _, sec := range secrets {
			if strings.Contains(blob, sec) {
				t.Fatalf("ring step leaked plaintext secret %q: %+v", sec, st)
			}
		}
	}

	// Verify explicit recording & post-hoc synthesized SKILL.md NEVER contain any plaintext password.
	explicitDraft := s.StopSkillRecording("desktop-login-and-search", "桌面安全检索流程")
	postHocDraft := s.CaptureRecentSkillSteps(20, "desktop-login-and-search-posthoc", "桌面安全检索流程")
	for _, draft := range []RecordedSkillDraft{explicitDraft, postHocDraft} {
		for _, sec := range secrets {
			if strings.Contains(draft.Markdown, sec) {
				t.Fatalf("synthesized SKILL.md (%s) leaked plaintext secret %q:\n%s", draft.ID, sec, draft.Markdown)
			}
		}
		for _, st := range draft.Steps {
			for _, sec := range secrets {
				if strings.Contains(st.TemplateValue, sec) || strings.Contains(st.TemplateAction, sec) {
					t.Fatalf("synthesized step template leaked %q: %+v", sec, st)
				}
			}
		}
		if !strings.Contains(draft.Markdown, "{{month}}") {
			t.Fatalf("expected safe search input to remain parameterized with {{month}}:\n%s", draft.Markdown)
		}
	}
}
