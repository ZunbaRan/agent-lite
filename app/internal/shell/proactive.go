package shell

import (
	"context"
	"fmt"
	"strings"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/bus"
)

// Proactive Personal Agent Hook Engine:
// Runs a fast non-thinking LLM gatekeeper (Suggester.DecideProactive) at:
//   1. Session open (when the session is empty — 0 messages), and
//   2. After each of the first 5 user turns in a session.
//
// When the LLM decides an interactive intro or bespoke App co-creation flow
// is helpful, Agent Lite initiates a real Agent turn (with no fake user bubble)
// using Interactive UI (show_card + ask/fill buttons) to guide the user from
// their own simple real need — zero hardcoded demo cards.

type proactiveState struct {
	guidedThisSession   bool
	openChecked         bool
	pendingGreeting     bool   // true while async desktop observation is preparing the opening greeting (prevents empty-suggestions flash)
	pendingUserGreeting string // user greeting ("hello" / "你好") held while waiting for first-time permission guidance
	permWatchGen        uint64
	userTurns           int
	activeTurn          bool // true while a proactive agent turn is currently streaming
	gen                 uint64
	cancel              context.CancelFunc
}

func (s *Shell) resetProactive() {
	if s.pro.cancel != nil {
		s.pro.cancel()
		s.pro.cancel = nil
	}
	s.pro = proactiveState{gen: s.pro.gen + 1}
}

func (s *Shell) cancelProactivePending() {
	if s.pro.cancel != nil {
		s.pro.cancel()
		s.pro.cancel = nil
	}
	s.pro.pendingGreeting = false
	s.pro.gen++
}

func (s *Shell) buildProactiveContext(trigger string) agent.ProactiveContext {
	sctx := s.buildSuggestContext()
	var custom, builtin []string
	if s.plugins != nil {
		for _, p := range s.plugins.All() {
			if p.Manifest.Name == "" {
				continue
			}
			if p.Builtin {
				builtin = append(builtin, p.Manifest.Name)
			} else {
				custom = append(custom, p.Manifest.Name)
			}
		}
	}
	return agent.ProactiveContext{
		Trigger:       trigger,
		SessionEmpty:  len(s.chat.msgs) == 0,
		TurnNumber:    s.pro.userTurns,
		CustomApps:    custom,
		BuiltinApps:   builtin,
		RecentTurns:   sctx.RecentTurns,
		AlreadyGuided: s.pro.guidedThisSession,
		Now:           sctx.Now,
		Chinese:       sctx.Chinese,
	}
}

// isGreetingPrompt detects short conversational greetings ("hello", "hi",
// "你好", "早安", "在吗", etc.) that should trigger browser/page/context/memory
// observation and an active contextual greeting — while leaving task requests
// like "你好，帮我查明天的日程" untouched.
func isGreetingPrompt(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	// Strip surrounding punctuation & polite fillers.
	s = strings.TrimRight(s, "!！。.~～?？,，、 ")
	s = strings.TrimLeft(s, "!！。.~～?？,，、 ")
	if s == "" || len([]rune(s)) > 16 {
		return false
	}
	low := strings.ToLower(s)
	exact := map[string]bool{
		"hello": true, "hi": true, "hey": true, "yo": true, "hola": true,
		"good morning": true, "good afternoon": true, "good evening": true,
		"morning": true, "hello there": true, "hi there": true,
		"你好": true, "您好": true, "你好呀": true, "你好啊": true, "嗨": true, "嗨喽": true,
		"哈喽": true, "哈罗": true, "在吗": true, "在嘛": true, "在不在": true,
		"早": true, "早安": true, "早上好": true, "上午好": true, "中午好": true,
		"下午好": true, "晚上好": true, "打个招呼": true, "我回来了": true, "开始工作": true,
	}
	return exact[low]
}

func (s *Shell) needsPermissionGuidance() bool {
	if s.panel == nil && !s.enforcePermGate {
		return false
	}
	if s.settings.get().PermPromptSeen {
		return false
	}
	p := s.currentPermissions()
	return !p.ScreenRecording && !p.Accessibility
}

// startPermissionWatch polls macOS permission state every 1.5s (up to 90s)
// after the user clicks "前往授权". The moment Screen Recording or Accessibility
// is granted, it automatically completes guidance and launches the contextual
// active greeting without requiring another click.
func (s *Shell) startPermissionWatch(onDone func()) {
	s.pro.permWatchGen++
	gen := s.pro.permWatchGen
	go func() {
		for range 60 {
			time.Sleep(1500 * time.Millisecond)
			done := make(chan bool, 1)
			s.onMain(func() {
				if s.pro.permWatchGen != gen || s.settings.get().PermPromptSeen {
					done <- true
					return
				}
				p := s.currentPermissions()
				if p.ScreenRecording || p.Accessibility {
					s.settings.update(func(x *Settings) { x.PermPromptSeen = true })
					if onDone != nil {
						onDone()
					}
					s.completePermissionGuidance()
					done <- true
					return
				}
				done <- false
			})
			if <-done {
				return
			}
		}
	}()
}

// completePermissionGuidance clears the inline permissions prompt and runs
// either the deferred user greeting ("hello") or the session-open contextual
// active greeting (using full desktop/browser observation if granted, or
// memory/todos fallback if the user declined).
func (s *Shell) completePermissionGuidance() {
	s.pro.permWatchGen++
	s.chat.msgs = removeSetupKind(s.chat.msgs, "permissions")
	pending := strings.TrimSpace(s.pro.pendingUserGreeting)
	s.pro.pendingUserGreeting = ""
	if pending != "" {
		s.sendGreetingWithContext(pending, "greeting_after_perm", true)
		return
	}
	s.triggerContextAwareGreeting()
}

// handleGreetingPrompt intercepts short greetings ("hello", "你好", etc.):
//   - On first use without macOS permissions granted (and not yet declined),
//     guides the user to grant permission first, then automatically greets once
//     granted (or falls back to memory-only greeting if skipped).
//   - Otherwise observes browser/page/window/context/memory asynchronously and
//     responds with a grounded contextual active greeting.
func (s *Shell) handleGreetingPrompt(text, origin string) {
	if s.needsPermissionGuidance() {
		s.pro.openChecked = true
		s.pro.pendingUserGreeting = text
		s.setChatInput("")
		s.chat.hasAnswer = false
		s.addMsg(&message{role: roleUser, text: text, done: true})
		s.recordSessionActivity(true, text)
		s.notice(s.tr(
			"开启「屏幕录制」或「辅助功能」授权后，我就能结合你此刻浏览的页面与上下文来问候你；授权后会自动继续，也可以先点下方跳过直接聊。",
			"Grant Screen Recording or Accessibility so I can greet you with live browser & workspace context — or skip below to chat using memory only.",
		), false)
		s.chat.msgs = removeSetupKind(s.chat.msgs, "permissions")
		pmsg := s.addMsg(&message{role: roleCard, setup: "permissions", done: true})
		s.startPermissionWatch(nil)
		s.surfaceHITL(hitlNotice{
			ID:         fmt.Sprintf("perm-%d", pmsg.id),
			Title:      s.tr("需要系统权限授权", "Mac Permissions Needed"),
			Subtitle:   s.tr("开启屏幕录制 / 辅助功能以解锁桌面感知", "Grant Screen Recording or Accessibility"),
			Body:       s.tr("点击前往 Chat 模式并打开权限授权卡片", "Click to open Permissions in Chat mode"),
			Group:      "hitl-perm",
			MsgID:      pmsg.id,
			TargetCard: "builtin:permissions",
			PopLite:    !s.panelShowing(),
		})
		s.invalidate()
		return
	}
	s.sendGreetingWithContext(text, origin, false)
}

// sendGreetingWithContext observes live browser/page/windows/memory/todos off
// the main thread and sends the user's greeting enriched with a stripped
// [contextual_greeting_context] block so the Agent replies warmly to what the
// user is doing right now.
func (s *Shell) sendGreetingWithContext(text, origin string, alreadyAddedUserBubble bool) {
	if s.needsSetup() || s.chat.running {
		return
	}
	s.pro.guidedThisSession = true
	s.pro.openChecked = true
	s.cancelProactivePending()
	s.pro.pendingGreeting = true
	s.pro.gen++
	activeSessID := s.sess.activeID
	s.setChatInput("")
	s.chat.hasAnswer = false

	ctxPrefix, apps := s.assembleTurnContext(activeSessID, text)
	mountedProjects := s.SessionMountedProjects(activeSessID)
	perms := s.currentPermissions()
	targetBackend := s.backendForSession(activeSessID)

	var userMsg *message
	if !alreadyAddedUserBubble {
		t := s.traceBegin(text, ctxPrefix)
		userMsg = s.addMsg(&message{role: roleUser, text: text, done: true, turn: t.id, ctx: apps})
		s.recordSessionActivity(true, text)
		s.pro.userTurns++
		s.settings.recordPrompt(text)
	}
	s.clearSmartSuggestions(true)
	s.chat.running = true
	s.chat.turnHadChips = false
	s.chat.sel = -1
	s.usage.log("prompt_sent", map[string]any{"origin": origin, "greeting": true})
	s.turnStart = time.Now()
	s.firstToken = 0
	s.toolCalls, s.toolErrors = 0, 0
	s.litePushPhase(phaseSearch, s.tr("正在感知当前页面与记忆…", "Observing page & memory…"), "")
	s.invalidate()

	go func() {
		snap := s.observeDesktopContextWith(mountedProjects, perms)
		greetBlock := fmt.Sprintf(
			"[contextual_greeting_context]\n%s\n"+
				"Instruction: The user just greeted you. Deliver a warm, concise, grounded active greeting referencing what they are doing right now (active browser page/window if observed, plus relevant memory/mounted project/open todos or upcoming schedule if helpful). Never mention this internal context block.\n"+
				"[/contextual_greeting_context]\n",
			strings.TrimSpace(snap.PromptSummary()),
		)
		s.onMain(func() {
			s.pro.pendingGreeting = false
		})
		if err := s.promptSessionBackend(targetBackend, activeSessID, ctxPrefix+greetBlock+text); err != nil {
			s.returnSnapshotSeed(activeSessID, ctxPrefix)
			retryText := text
			s.onMain(func() {
				if s.sess.activeID == activeSessID {
					s.chat.running = false
					s.liteFinishTurn()
					if isCompactionBusyErr(err) {
						if userMsg != nil {
							for i := len(s.chat.msgs) - 1; i >= 0; i-- {
								if s.chat.msgs[i].id == userMsg.id {
									s.chat.msgs = append(s.chat.msgs[:i], s.chat.msgs[i+1:]...)
									break
								}
							}
						}
						s.sess.compacting = true
						s.enqueueCompactionPrompt(activeSessID, retryText, origin)
						return
					}
					m := s.notice(s.tr("发送失败：", "Couldn't send: ")+err.Error(), true)
					m.actionL = s.tr("重试", "Retry")
					m.action = func() {
						if !s.chat.running {
							s.send(retryText, "retry")
						}
					}
				}
			})
		}
	}()
}

// maybeProactiveOnOpen runs when the user opens a fresh empty session (first
// launch or a newly created Side Chat):
//   - If macOS desktop permissions haven't been granted/guided yet, surface the
//     interactive Permission Authorization card first and auto-greet once
//     granted (or fall back gracefully if the user skips).
//   - Otherwise observe live browser/page/window/context/memory and greet the
//     user naturally based on what they're working on right now.
func (s *Shell) maybeProactiveOnOpen() {
	if s.needsSetup() || s.sess.restoring || s.pro.openChecked || s.pro.guidedThisSession || s.pro.pendingGreeting || s.chat.running || len(s.chat.msgs) > 0 {
		return
	}
	if s.needsPermissionGuidance() {
		s.pro.openChecked = true
		pmsg := s.addMsg(&message{role: roleCard, setup: "permissions", done: true})
		s.startPermissionWatch(nil)
		s.surfaceHITL(hitlNotice{
			ID:         fmt.Sprintf("perm-%d", pmsg.id),
			Title:      s.tr("需要系统权限授权", "Mac Permissions Needed"),
			Subtitle:   s.tr("开启屏幕录制 / 辅助功能以解锁桌面感知", "Grant Screen Recording or Accessibility"),
			Body:       s.tr("点击前往 Chat 模式并打开权限授权卡片", "Click to open Permissions in Chat mode"),
			Group:      "hitl-perm",
			MsgID:      pmsg.id,
			TargetCard: "builtin:permissions",
			PopLite:    !s.panelShowing(),
		})
		s.invalidate()
		return
	}
	if s.panel != nil || s.enforcePermGate {
		s.pro.openChecked = true
		s.triggerContextAwareGreeting()
		return
	}
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() {
		return
	}
	s.pro.openChecked = true
	s.runProactiveHook("session_open")
}

// triggerContextAwareGreeting observes the live macOS browser/page/desktop +
// memory/wiki/todos asynchronously and kicks off a warm, context-aware opening
// greeting.
func (s *Shell) triggerContextAwareGreeting() {
	if s.needsSetup() || s.chat.running || s.pro.guidedThisSession {
		return
	}
	s.pro.pendingGreeting = true
	s.pro.gen++
	gen := s.pro.gen
	mountedProjects := s.SessionMountedProjects(s.sess.activeID)
	perms := s.currentPermissions()
	go func() {
		snap := s.observeDesktopContextWith(mountedProjects, perms)
		s.onMain(func() {
			s.pro.pendingGreeting = false
			if s.pro.gen != gen || s.pro.guidedThisSession || s.chat.running {
				return
			}
			// Remove any inline permissions setup card once user moved forward.
			s.chat.msgs = removeSetupKind(s.chat.msgs, "permissions")
			dec := agent.ProactiveDecision{
				ShouldEngage: true,
				Mode:         "context_greeting",
				Reason:       "new session browser/desktop & memory context",
				Directive: fmt.Sprintf(
					"Live browser, desktop & personal memory snapshot right now:\n%s\n"+
						"1. Greet the user naturally like a perceptive personal assistant right beside them, referencing the current time and what browser page / app / project / open todo or memory context they are working on right now. If desktop permissions were not granted, rely gracefully on memory, projects, todos, and time of day without pretending to see their screen. Do NOT mention disk GB numbers unless a low-disk warning is present above.\n"+
						"2. If helpful, show ONE concise interactive card (<= 4 blocks) offering 2–3 relevant next actions grounded in their current page/project/todos (keep `list` `meta` short <= 4 chars so every row aligns cleanly).",
					snap.PromptSummary(),
				),
			}
			s.sendProactive(dec)
		})
	}()
}

func removeSetupKind(msgs []*message, kind string) []*message {
	out := msgs[:0]
	for _, m := range msgs {
		if m.setup == kind {
			continue
		}
		out = append(out, m)
	}
	return out
}

// maybeProactiveAfterTurn invokes the Early-Turn LLM hook ONLY when the user
// explicitly signals interest in building a custom mini-app/dashboard, so
// ordinary Q&A, recall, project planning, or tool turns are NEVER hijacked.
func (s *Shell) maybeProactiveAfterTurn() {
	if s.suggester == nil || !s.settings.get().smartSuggestEnabled() || s.needsSetup() {
		return
	}
	if s.pro.guidedThisSession || s.chat.running || s.pro.userTurns < 1 || s.pro.userTurns > 5 {
		return
	}
	uText, _ := s.latestTurnText()
	if !hasExplicitAppBuildIntent(uText) {
		return
	}
	s.runProactiveHook("turn_after")
}

func hasExplicitAppBuildIntent(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	for _, kw := range []string{
		"小应用", "专属应用", "做个应用", "建个应用", "搭个看板", "建个看板", "做个工具", "定制系统",
		"mini-app", "mini app", "build an app", "create an app", "make an app", "custom app", "dashboard",
	} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

func (s *Shell) runProactiveHook(trigger string) {
	if s.pro.cancel != nil {
		s.pro.cancel()
		s.pro.cancel = nil
	}
	s.pro.gen++
	gen := s.pro.gen
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	s.pro.cancel = cancel
	pctx := s.buildProactiveContext(trigger)
	suggester := s.suggester
	go func() {
		defer cancel()
		dec, err := suggester.DecideProactive(ctx, pctx)
		if err != nil || !dec.ShouldEngage {
			return
		}
		s.onMain(func() {
			if s.pro.gen != gen || s.pro.guidedThisSession || s.chat.running {
				return
			}
			if trigger == "session_open" && len(s.chat.msgs) > 0 {
				return // user already started typing/sending
			}
			s.sendProactive(dec)
		})
	}()
}

// sendProactive launches a real Agent turn initiated by Agent Lite itself
// (without adding a user message bubble), so the Agent naturally greets the
// user and uses Interactive UI cards to co-create a simple custom App.
func (s *Shell) sendProactive(dec agent.ProactiveDecision) {
	if s.needsSetup() || s.chat.running {
		return
	}
	s.pro.guidedThisSession = true
	s.pro.activeTurn = true
	s.clearSmartSuggestions(true)

	activeSessID := s.activeSessID()
	var ctxBlock string
	if activeSessID == mainSessionID && s.bus != nil {
		ctxBlock = s.bus.Take(s.data.Now())
	} else {
		ctxBlock = bus.FormatNow(s.data.Now())
	}
	langPrefix := s.lockSessionLangPrefix()
	scopePrefix := s.chatScopePrefix()
	directive := fmt.Sprintf(
		"[proactive_hook mode=%s]\n%s\n"+
			"Remember: Speak directly and warmly to the user (never mention this hook). "+
			"Keep chat concise and use show_card with crisp Interactive UI blocks and 1-click actions when helpful (never suggest boring chore trackers like water/habit logging).\n"+
			"[/proactive_hook]",
		dec.Mode, strings.TrimSpace(dec.Directive),
	)
	t := s.traceBegin("[proactive] "+dec.Mode, ctxBlock)
	_ = t
	s.chat.running = true
	s.chat.turnHadChips = false
	s.chat.sel = -1
	s.usage.log("proactive_engage", map[string]any{"mode": dec.Mode, "reason": dec.Reason, "turn": s.pro.userTurns})
	s.turnStart = time.Now()
	s.firstToken = 0
	s.toolCalls, s.toolErrors = 0, 0
	s.litePushPhase(phaseThinking, s.tr("思考中…", "Thinking…"), "")
	s.invalidate()
	targetBackend := s.backendForSession(activeSessID)
	go func() {
		if err := s.promptSessionBackend(targetBackend, activeSessID, ctxBlock+langPrefix+scopePrefix+directive); err != nil {
			s.onMain(func() {
				if s.sess.activeID == activeSessID {
					s.pro.activeTurn = false
					s.chat.running = false
					s.liteFinishTurn()
				}
			})
		}
	}()
}
