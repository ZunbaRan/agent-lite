package shell

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/bus"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
)

type captureSteerBackend struct {
	*compactMockBackend
	smu       sync.Mutex
	followUps []string
	steers    []string
}

func newCaptureSteerBackend() *captureSteerBackend {
	return &captureSteerBackend{compactMockBackend: newCompactMockBackend()}
}

func (b *captureSteerBackend) Steer(text string, _ []agent.ImageAttachment) error {
	b.smu.Lock()
	b.steers = append(b.steers, text)
	b.smu.Unlock()
	return nil
}

func (b *captureSteerBackend) FollowUp(text string, _ []agent.ImageAttachment) error {
	b.smu.Lock()
	b.followUps = append(b.followUps, text)
	b.smu.Unlock()
	return nil
}

func (b *captureSteerBackend) PromptWithImages(text string, _ []agent.ImageAttachment) error {
	return b.Prompt(text)
}

func TestPromptAssembly_QueuedAndSteerKeepContextAndPostCompaction(t *testing.T) {
	e := newEnv(t)
	mem := memory.Open(t.TempDir())
	_ = mem.EnsureInitialized()
	_, _ = mem.AppendMandatoryRule("ALWAYS cite exact file paths.")
	e.s.mem = mem

	bk := newCaptureSteerBackend()
	e.s.backend = bk

	// Simulate an active running turn right after compaction so post-compaction
	// re-injection + [active_rules] MUST survive queued FollowUp and Steer paths.
	e.s.chat.running = true
	e.s.setSessionPostCompaction(mainSessionID, true)
	e.s.send("继续检查安全边界", "console")

	mediaWait(t, e.s, func() bool {
		bk.smu.Lock()
		defer bk.smu.Unlock()
		return len(bk.followUps) == 1
	})
	bk.smu.Lock()
	fu := bk.followUps[0]
	bk.smu.Unlock()
	for _, want := range []string{"[context]", "[session_context]", "[active_rules]", "ALWAYS cite exact file paths."} {
		if !strings.Contains(fu, want) {
			t.Fatalf("queued FollowUp missing %q:\n%s", want, fu)
		}
	}

	// Now mount a project while still running and send a mid-flight Steer:
	// the Steer payload must carry the mount delta.
	p, err := mem.CreateProjectSpace("alpha-sec", "Alpha Security", "eng", "audit")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	if err := e.s.MountProject(mainSessionID, p.ID); err != nil {
		t.Fatalf("MountProject: %v", err)
	}
	e.s.sendSteer("优先检查 Alpha Security 漏洞", "console")

	mediaWait(t, e.s, func() bool {
		bk.smu.Lock()
		defer bk.smu.Unlock()
		return len(bk.steers) == 1
	})
	bk.smu.Lock()
	st := bk.steers[0]
	bk.smu.Unlock()
	for _, want := range []string{"[context]", "[session_context]", "delta: true", "alpha-sec"} {
		if !strings.Contains(st, want) {
			t.Fatalf("Steer payload missing %q:\n%s", want, st)
		}
	}
	if strings.Contains(st, "dir_model:") || strings.Contains(st, "[active_rules]") {
		t.Fatalf("incremental delta should not re-emit unchanged dir_model/active_rules:\n%s", st)
	}
}

func TestPromptAssembly_BackgroundCompactionQueueReinjectsContext(t *testing.T) {
	e := newEnv(t)
	mem := memory.Open(t.TempDir())
	_ = mem.EnsureInitialized()
	_, _ = mem.AppendMandatoryRule("RULE-BG-COMPACT-77")
	e.s.mem = mem

	bgBk := newCaptureSteerBackend()
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		return bgBk, nil
	}
	wb := e.s.StartWorkbenchSession("BG Compact WB")
	wbID := wb.ID

	// Switch back to Main so wbID is a background session.
	e.s.switchSession(mainSessionID)
	e.s.setSessionPostCompaction(wbID, true)
	e.s.dispatchBackgroundCompactionPrompt(wbID, queuedPrompt{
		sessID:   wbID,
		text:     "压缩完继续跑构建",
		wbPrefix: "[workbench_context]\n- (file) build.go: /repo/build.go\n[/workbench_context]\n",
		origin:   "console-workbench",
	})

	mediaWait(t, e.s, func() bool {
		bgBk.mu.Lock()
		defer bgBk.mu.Unlock()
		return len(bgBk.prompts) == 1
	})
	bgBk.mu.Lock()
	got := bgBk.prompts[0]
	bgBk.mu.Unlock()
	for _, want := range []string{"[context]", "[session_context]", "[active_rules]", "RULE-BG-COMPACT-77", "[workbench_context]", "build.go", "压缩完继续跑构建"} {
		if !strings.Contains(got, want) {
			t.Fatalf("background compaction dispatch missing %q:\n%s", want, got)
		}
	}
}

func TestPromptAssembly_WorkbenchContextBusAndGreetingIsolation(t *testing.T) {
	e := newEnv(t)
	mem := memory.Open(t.TempDir())
	_ = mem.EnsureInitialized()
	e.s.mem = mem

	mainBk := newCaptureSteerBackend()
	wbBk := newCaptureSteerBackend()
	e.s.backend = mainBk
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		return wbBk, nil
	}

	// Publish a personal desktop event on the global bus BEFORE switching to Workbench.
	e.s.bus.Publish(bus.Event{Name: "todo:item:completed", Text: `user completed todo "Buy milk"`})

	e.s.StartWorkbenchSession("Code WB")
	ext := wbExt(e.s)
	ext.chips = append(ext.chips, wbContextChip{id: "f1", kind: "file", label: "main.go", value: "/repo/main.go"})
	e.s.console.replyQuoteText = "上一段分析"
	e.s.console.replyQuoteFrom = "Assistant"
	e.s.wbSendWithChips("帮我优化这个函数")

	mediaWait(t, e.s, func() bool {
		wbBk.mu.Lock()
		defer wbBk.mu.Unlock()
		return len(wbBk.prompts) == 1
	})

	// 1. Visible user bubble must NOT contain raw [workbench_context] tags, and MUST contain replyQuote.
	lastMsg := e.s.chat.msgs[len(e.s.chat.msgs)-1]
	if strings.Contains(lastMsg.text, "[workbench_context]") || strings.Contains(lastMsg.text, "[Workbench Context]") {
		t.Fatalf("visible workbench bubble leaked internal context block: %q", lastMsg.text)
	}
	if !strings.Contains(lastMsg.text, "上一段分析") {
		t.Fatalf("workbench send dropped replyQuote: %q", lastMsg.text)
	}

	// 2. Wire payload must contain [workbench_context], permission_mode, and NO personal bus event.
	wbBk.mu.Lock()
	wbWire := wbBk.prompts[0]
	wbBk.mu.Unlock()
	for _, want := range []string{"[workbench_context]", "/repo/main.go", "[/workbench_context]", "permission_mode: full"} {
		if !strings.Contains(wbWire, want) {
			t.Fatalf("workbench wire payload missing %q:\n%s", want, wbWire)
		}
	}
	if strings.Contains(wbWire, "Buy milk") {
		t.Fatalf("personal desktop bus event leaked into isolated Workbench:\n%s", wbWire)
	}

	// 3. Greeting in Workbench ("你好") must NOT trigger personal desktop greeting observation.
	e.s.chat.running = false
	e.s.wbSendWithChips("你好")
	mediaWait(t, e.s, func() bool {
		wbBk.mu.Lock()
		defer wbBk.mu.Unlock()
		return len(wbBk.prompts) == 2
	})
	wbBk.mu.Lock()
	greetWire := wbBk.prompts[1]
	wbBk.mu.Unlock()
	if strings.Contains(greetWire, "[contextual_greeting_context]") {
		t.Fatalf("workbench greeting unexpectedly triggered desktop observation:\n%s", greetWire)
	}

	// 4. Switching back to Main Chat must STILL receive the undrained personal desktop bus event!
	e.s.switchSession(mainSessionID)
	e.s.send("总结一下今天进展", "console")
	mediaWait(t, e.s, func() bool {
		mainBk.mu.Lock()
		defer mainBk.mu.Unlock()
		return len(mainBk.prompts) == 1
	})
	mainBk.mu.Lock()
	mainWire := mainBk.prompts[0]
	mainBk.mu.Unlock()
	if !strings.Contains(mainWire, "Buy milk") {
		t.Fatalf("Main Chat lost personal bus event after Workbench turn:\n%s", mainWire)
	}
}

func TestPromptAssembly_PermissionModeDeltaAndDelegatedSideTaskRules(t *testing.T) {
	e := newEnv(t)
	mem := memory.Open(t.TempDir())
	_ = mem.EnsureInitialized()
	_, _ = mem.AppendMandatoryRule("RULE-MANDATORY-ISO-9001")
	e.s.mem = mem

	var mu sync.Mutex
	backends := map[string]*captureSteerBackend{}
	e.s.backendFactory = func(sessID, sDir, sBGDir string) (agent.Backend, error) {
		b := newCaptureSteerBackend()
		mu.Lock()
		backends[sessID] = b
		mu.Unlock()
		return b, nil
	}

	wb := e.s.StartWorkbenchSession("Gov WB")
	first := e.s.chatScopePrefix()
	// No tier of its own: the prompt states the one the sandbox enforces.
	if !strings.Contains(first, "permission_mode: full") || !strings.Contains(first, "RULE-MANDATORY-ISO-9001") {
		t.Fatalf("expected initial workbench scope with permission_mode and active_rules, got:\n%s", first)
	}
	if again := e.s.chatScopePrefix(); again != "" {
		t.Fatalf("expected empty scope when unchanged, got:\n%s", again)
	}

	// Changing PermissionMode emits a compact delta WITHOUT re-emitting active_rules.
	for i := range e.s.sess.records {
		if e.s.sess.records[i].ID == wb.ID {
			e.s.sess.records[i].PermissionMode = "ask"
		}
	}
	delta := e.s.chatScopePrefix()
	if !strings.Contains(delta, "delta: true") || !strings.Contains(delta, "permission_mode: ask") {
		t.Fatalf("expected permission_mode delta, got:\n%s", delta)
	}
	if strings.Contains(delta, "[active_rules]") {
		t.Fatalf("permission_mode delta should not repeat [active_rules]:\n%s", delta)
	}

	// Delegated child session must receive [context] timestamp + [active_rules] + <delegated_source>.
	info, err := e.s.CreateDelegatedChatSession(context.Background(), mcpserver.CreateChatSessionRequest{
		CallerSessionID: wb.ID,
		Title:           "Child Audit",
		Prompt:          "核对配置文件权限",
	})
	if err != nil {
		t.Fatalf("CreateDelegatedChatSession: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	var childWire string
	for time.Now().Before(deadline) {
		mu.Lock()
		cb := backends[info.SessionID]
		mu.Unlock()
		if cb != nil {
			cb.mu.Lock()
			if len(cb.prompts) > 0 {
				childWire = cb.prompts[0]
			}
			cb.mu.Unlock()
		}
		if childWire != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{"[context]", "[session_context]", "[active_rules]", "RULE-MANDATORY-ISO-9001", "<delegated_source>", "核对配置文件权限"} {
		if !strings.Contains(childWire, want) {
			t.Fatalf("delegated child wire prompt missing %q:\n%s", want, childWire)
		}
	}

	// SideTask must also receive [context] timestamp + [active_rules] + [side_task_scope:].
	stRec, err := e.s.StartSideTask(wb.ID, "局部追问")
	if err != nil {
		t.Fatalf("OpenOrCreateSideTask: %v", err)
	}
	e.s.SendSideTaskPrompt(stRec.ID, "这段是什么意思？")
	deadline = time.Now().Add(2 * time.Second)
	var stWire string
	for time.Now().Before(deadline) {
		mu.Lock()
		sb := backends[stRec.ID]
		mu.Unlock()
		if sb != nil {
			sb.mu.Lock()
			if len(sb.prompts) > 0 {
				stWire = sb.prompts[0]
			}
			sb.mu.Unlock()
		}
		if stWire != "" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	for _, want := range []string{"[context]", "[session_context]", "[active_rules]", "RULE-MANDATORY-ISO-9001", "[side_task_scope:", "这段是什么意思？"} {
		if !strings.Contains(stWire, want) {
			t.Fatalf("side task wire prompt missing %q:\n%s", want, stWire)
		}
	}
}
