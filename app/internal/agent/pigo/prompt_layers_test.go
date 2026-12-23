package pigo_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"pi-go/pkg/ai"

	"agentlite/internal/agent/pigo"
	"agentlite/internal/promptlayer"
)

// layerProbe records every LLM request of a session and lets a test change
// the member profile and the project update between turns.
type layerProbe struct {
	mu      sync.Mutex
	turns   [][]ai.Message
	profile string
	update  string
}

func (p *layerProbe) set(profile, update string) {
	p.mu.Lock()
	p.profile, p.update = profile, update
	p.mu.Unlock()
}

func (p *layerProbe) getProfile() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.profile
}

func (p *layerProbe) getUpdate() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.update
}

func (p *layerProbe) stream(_ context.Context, model ai.Model, tx ai.TranscriptContext, _ ai.StreamOptions) *ai.EventStream {
	snap := make([]ai.Message, len(tx.Messages))
	for i, m := range tx.Messages {
		snap[i] = m.Clone()
	}
	p.mu.Lock()
	p.turns = append(p.turns, snap)
	p.mu.Unlock()
	return textReplyStream(model, "ok")
}

func (p *layerProbe) turn(t *testing.T, i int) []ai.Message {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if i >= len(p.turns) {
		t.Fatalf("expected at least %d LLM requests, got %d", i+1, len(p.turns))
	}
	return p.turns[i]
}

// countText counts the non-system messages whose text contains needle.
func countText(msgs []ai.Message, needle string) int {
	n := 0
	for _, m := range msgs {
		if m.Role != ai.RoleSystem && strings.Contains(m.TextContent(), needle) {
			n++
		}
	}
	return n
}

func systemBytes(t *testing.T, msgs []ai.Message) []byte {
	t.Helper()
	var sys []ai.Message
	for _, m := range msgs {
		if m.Role == ai.RoleSystem {
			sys = append(sys, m)
		}
	}
	if len(sys) == 0 {
		t.Fatal("request carries no system message")
	}
	b, err := json.Marshal(sys)
	if err != nil {
		t.Fatalf("marshal system messages: %v", err)
	}
	return b
}

// TestPrefixMutationsZeroUnderProjectChurn drives a p2 session through the
// events that used to be tempting to fold into the system prompt: the member
// profile, project updates between turns, and a USER.md change. The system
// prompt must stay byte-identical, earlier transcript messages must never be
// rewritten, and each layer must be delivered exactly when it changed.
func TestPrefixMutationsZeroUnderProjectChurn(t *testing.T) {
	_, _, _, srv := newTestMCP(t)

	const l2 = "<project_context id=\"nova\">\n# Project: Nova\n- id: `nova` | kind: research | scope: shared\n</project_context>\n"
	sysPrompt := promptlayer.JoinPrefix("Canonical L1 for the layer test.", l2)
	profile1 := promptlayer.BuildMemberProfile(promptlayer.MemberProfileOpts{
		Layout: promptlayer.LayoutP2, Handle: "leo", Role: "owner",
		ProjectDir: "/data/projects/nova", UserProfile: "PROFILE_V1 prefers concise replies.",
	})
	probe := &layerProbe{}
	probe.set(profile1, "")

	b := pigo.New(pigo.Config{
		AgentDir:          t.TempDir(),
		Cwd:               t.TempDir(),
		SessionDir:        t.TempDir(),
		Provider:          "deepseek",
		Model:             "deepseek-v4-flash",
		Thinking:          "off",
		SystemPrompt:      sysPrompt,
		LiteServer:        srv.MCP(),
		StreamFn:          probe.stream,
		FirstTurnMessages: probe.getProfile,
		ProjectUpdate:     probe.getUpdate,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()

	prompt := func(text string) {
		t.Helper()
		if err := b.Prompt(text); err != nil {
			t.Fatalf("Prompt %s: %v", text, err)
		}
		waitForTurnDone(t, b, text)
	}

	// Turn 1: the member profile is the first transcript message, before the
	// user's prompt, and is not part of the system prompt.
	prompt("turn-1")
	t1 := probe.turn(t, 0)
	if got := countText(t1, "PROFILE_V1"); got != 1 {
		t.Fatalf("turn 1: member profile delivered %d times, want 1", got)
	}
	sys1 := systemBytes(t, t1)
	if bytes.Contains(sys1, []byte("PROFILE_V1")) || bytes.Contains(sys1, []byte("[member_profile]")) {
		t.Fatalf("member profile leaked into the system prompt: %s", sys1)
	}
	profileIdx, userIdx := -1, -1
	for i, m := range t1 {
		if m.Role == ai.RoleSystem {
			continue
		}
		txt := m.TextContent()
		if profileIdx < 0 && strings.Contains(txt, "[member_profile]") {
			profileIdx = i
		}
		if strings.Contains(txt, "turn-1") {
			userIdx = i
		}
	}
	if profileIdx < 0 || userIdx < 0 || profileIdx >= userIdx {
		t.Fatalf("member profile (index %d) must precede the first user prompt (index %d)", profileIdx, userIdx)
	}

	// Turn 2: the project changed. The update is appended once; the profile
	// is not repeated.
	update1 := "[project_update id=\"nova\" since_rev=\"3f9a1c2b77e0\"]\nchanged: OVERVIEW.md (@mei, 14:20)\n[/project_update]"
	probe.set(profile1, update1)
	prompt("turn-2")
	t2 := probe.turn(t, 1)
	if got := countText(t2, "PROFILE_V1"); got != 1 {
		t.Fatalf("turn 2: member profile present %d times, want 1", got)
	}
	if got := countText(t2, "OVERVIEW.md (@mei, 14:20)"); got != 1 {
		t.Fatalf("turn 2: project update present %d times, want 1", got)
	}

	// Turn 3: nothing changed, so nothing is appended.
	prompt("turn-3")
	t3 := probe.turn(t, 2)
	if got := countText(t3, "[project_update "); got != 1 {
		t.Fatalf("turn 3: unchanged project update present %d times, want 1", got)
	}

	// Turn 4: a new update and a changed USER.md arrive together, concatenated
	// into one message in the fixed order: member profile, then project update.
	profile2 := strings.Replace(profile1, "PROFILE_V1", "PROFILE_V2", 1)
	update2 := "[project_update id=\"nova\" since_rev=\"3f9a1c2b77e0\"]\nchanged: sources/api.md (@leo, 15:02)\n[/project_update]"
	probe.set(profile2, update2)
	prompt("turn-4")
	t4 := probe.turn(t, 3)
	if got := countText(t4, "PROFILE_V2"); got != 1 {
		t.Fatalf("turn 4: updated member profile present %d times, want 1", got)
	}
	if got := countText(t4, "sources/api.md (@leo, 15:02)"); got != 1 {
		t.Fatalf("turn 4: second project update present %d times, want 1", got)
	}
	combined := ""
	for _, m := range t4 {
		if m.Role != ai.RoleSystem && strings.Contains(m.TextContent(), "PROFILE_V2") {
			combined = m.TextContent()
		}
	}
	pi, ui := strings.Index(combined, "[member_profile]"), strings.Index(combined, "[project_update ")
	if pi < 0 || ui < 0 || pi > ui {
		t.Fatalf("expected member profile then project update in one message, got:\n%s", combined)
	}

	// Turn 5: still nothing new.
	prompt("turn-5")
	t5 := probe.turn(t, 4)
	if got := countText(t5, "[member_profile]"); got != 2 {
		t.Fatalf("turn 5: expected the two delivered profiles and no more, got %d", got)
	}
	if got := countText(t5, "[project_update "); got != 2 {
		t.Fatalf("turn 5: expected the two delivered updates and no more, got %d", got)
	}

	// The system prompt never changed, and every later request starts with
	// the exact bytes of the earlier one: the transcript is append-only.
	all := [][]ai.Message{t1, t2, t3, t4, t5}
	for i := 1; i < len(all); i++ {
		if !bytes.Equal(systemBytes(t, all[i]), sys1) {
			t.Fatalf("turn %d: system prompt changed", i+1)
		}
		prev := all[i-1]
		if len(all[i]) < len(prev) {
			t.Fatalf("turn %d: request is shorter than the previous one", i+1)
		}
		// Everything before the previous turn's final user prompt is a shared prefix.
		keep := len(prev) - 1
		pb, err := json.Marshal(prev[:keep])
		if err != nil {
			t.Fatal(err)
		}
		cb, err := json.Marshal(all[i][:keep])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(pb, cb) {
			t.Fatalf("turn %d rewrote the transcript prefix\nprev: %s\n cur: %s", i+1, pb, cb)
		}
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations() == 0 under project churn, got %d", muts)
	}
}

// TestV1SessionGetsNoLayerMessages: a session without the layer callbacks is a
// v1 session and its transcript carries nothing new.
func TestV1SessionGetsNoLayerMessages(t *testing.T) {
	_, _, _, srv := newTestMCP(t)
	probe := &layerProbe{}
	b := pigo.New(pigo.Config{
		AgentDir:     t.TempDir(),
		Cwd:          t.TempDir(),
		SessionDir:   t.TempDir(),
		Provider:     "deepseek",
		Model:        "deepseek-v4-flash",
		Thinking:     "off",
		SystemPrompt: "V1 prompt.",
		LiteServer:   srv.MCP(),
		StreamFn:     probe.stream,
	})
	if err := b.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer b.Close()
	if err := b.Prompt("hello"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	waitForTurnDone(t, b, "hello")
	msgs := probe.turn(t, 0)
	if n := countText(msgs, "[member_profile]") + countText(msgs, "[project_update "); n != 0 {
		t.Fatalf("v1 session received %d layer messages", n)
	}
	if muts := b.PrefixMutations(); muts != 0 {
		t.Fatalf("expected PrefixMutations() == 0, got %d", muts)
	}
}
