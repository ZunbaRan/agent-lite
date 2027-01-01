package shell

import (
	"log"
	"strings"
	"time"

	"github.com/egoist/mygo"

	"agentlite/internal/apps"
	"agentlite/internal/macos"
)

// hitlNotice describes a Human-in-the-Loop moment (authorization confirm card,
// macOS permission request, incoming A2A message, background decision/completion,
// reminder/timer/schedule alert, or upgrade card) that:
//   1. Proactively pops up in Lite mode when the user is not already in Chat Panel;
//   2. Fires a linked macOS system notification whose click ALWAYS jumps into
//      Chat mode and opens/focuses the exact corresponding authorization or card.
type hitlNotice struct {
	ID          string // unique OS notification ID
	Title       string // notification title
	Subtitle    string // optional notification subtitle
	Body        string // concise summary
	Group       string // optional notification group
	MsgID       int    // optional chat message ID (ensures Lite displays it when popping up)
	SessionID   string // optional target session ID (for routing inside Console / multi-session)
	TargetCard  string // optional fragment ID to open alongside Chat on notification click
	SidecarKind string // optional Card 3 sidecar kind (e.g. "inbox_item")
	SidecarID   string // optional Card 3 sidecar item ID
	PopLite     bool   // proactively pop in Lite mode when Chat Panel is not open
}

// surfaceHITL handles a Human-in-the-Loop moment end-to-end:
//   - Pulses the floating ball so the user gets immediate peripheral feedback.
//   - If PopLite is set and the full Chat Panel is not already open, proactively
//     pops up Lite mode displaying the pending authorization/decision card.
//   - Always sends a linked macOS system notification whose click jumps directly
//     into Chat mode and opens the matching authorization card or target fragment.
func (s *Shell) surfaceHITL(ev hitlNotice) {
	s.pulseUntil = time.Now().Add(4 * time.Second)
	s.pulseRun++

	if ev.PopLite {
		switch {
		case s.IsConsoleVisible():
			// Mode 3 Console is visible: NEVER pop Mode 1 Lite floating window over it!
			// Stay inside Console; inline card and Attention badge surface the action.
			s.invalidate()
		case s.panelShowing():
			// User is already in full Chat mode: keep them there and focus gently.
			s.showPanel("hitl")
		default:
			s.showLiteForHITL(ev.MsgID, "hitl")
		}
	}

	s.sendLinkedNotification(ev)
}

// showLiteForHITL proactively pops up Lite mode for a Human-in-the-Loop moment
// (confirm card, permission gate, timer/schedule action, background completion),
// guaranteeing msgID stays visible in Lite (never wiped by s.lite.from = s.chat.next).
func (s *Shell) showLiteForHITL(msgID int, source string) {
	if msgID > 0 && s.lite.from >= msgID {
		s.lite.from = msgID - 1
	}
	s.hitlLitePops++
	if s.panel == nil {
		return
	}
	if s.needsSetup() {
		s.showPanel(source)
		return
	}
	s.showLite(source)
	// Ensure Lite floats cleanly above other apps when proactively surfacing HITL.
	if s.lite.win != nil {
		s.lite.win.Show()
	}
}

// sendLinkedNotification emits a macOS system notification wired to
// jumpFromNotification so clicking the banner ALWAYS switches to Chat mode and
// opens the exact authorization/card associated with ev.
func (s *Shell) sendLinkedNotification(ev hitlNotice) {
	// Defense in depth: never leak detected credentials or PII into OS
	// notification banners or lock-screen previews.
	if len(ScanOutboundSecrets(ev.Body+"\n"+ev.Subtitle+"\n"+ev.Title, nil)) > 0 {
		ev.Body = s.tr("检测到敏感凭证，请回到应用内查看并脱敏审批", "Sensitive credential detected; review and redact inside Agent Lite")
		ev.Subtitle = RedactOutboundSecrets(ev.Subtitle)
		ev.Title = RedactOutboundSecrets(ev.Title)
	}
	if s.hitlNotifyHook != nil {
		s.hitlNotifyHook(ev)
	}
	if s.panel == nil || !mygo.NotificationsSupported() {
		return
	}
	title := strings.TrimSpace(ev.Title)
	if title == "" {
		title = "Agent Lite"
	}
	body := apps.Shorten(strings.TrimSpace(ev.Body), 140)
	if body == "" && strings.TrimSpace(ev.Subtitle) != "" {
		body = apps.Shorten(strings.TrimSpace(ev.Subtitle), 140)
	}
	n := mygo.NewNotification(mygo.NotificationOptions{
		ID:       ev.ID,
		Title:    title,
		Subtitle: apps.Shorten(strings.TrimSpace(ev.Subtitle), 80),
		Body:     body,
		Group:    ev.Group,
	})
	n.OnClick(func() {
		s.onMain(func() {
			s.jumpFromNotification(ev)
		})
	})
	go func() {
		if err := n.Show(); err != nil {
			log.Printf("notification (%s): %v", ev.ID, err)
		}
	}()
}

// jumpFromNotification handles clicking a system notification banner:
//   1. Activates Agent Lite and ALWAYS switches to full Chat mode (dismissing Lite);
//   2. Opens/focuses the exact target card (permissions, inbox, tasks, update,
//      reminder, timer, or pinned interactive card) alongside Chat;
//   3. Optionally opens the specific Card 3 detail sidecar (e.g. exact A2A item).
func (s *Shell) jumpFromNotification(ev hitlNotice) {
	if s.panel != nil {
		macos.ActivateApp()
	}
	// If Mode 3 Console is active (or configured as default mode), stay inside
	// Console instead of forcing Mode 2 Panel.
	if s.IsConsoleVisible() || (s.settings != nil && s.settings.get().Mode == ModeConsole) {
		s.ShowConsole("notification")
		switch {
		case ev.SessionID != "" && ev.SessionID != s.sess.activeID && (ev.Group == "hitl-confirm" || ev.Group == "hitl-takeover"):
			s.switchSession(ev.SessionID)
			s.consoleSwitchView(cViewChat)
		case ev.Group == "hitl-confirm" || ev.Group == "hitl-takeover":
			s.consoleSwitchView(cViewChat)
		case ev.TargetCard == "builtin:tasks":
			s.consoleSwitchView(cViewTasks)
		case ev.TargetCard == "builtin:inbox":
			s.consoleSwitchView(cViewInbox)
		case ev.TargetCard == "builtin:permissions":
			s.NavigateToConsoleSetting("privacy", "perm-screen", cViewChat)
		case ev.TargetCard == "builtin:update":
			s.NavigateToConsoleSetting("appearance", "update-alerts", cViewChat)
		case ev.SessionID != "" && ev.SessionID != s.sess.activeID:
			s.switchSession(ev.SessionID)
			s.consoleSwitchView(cViewChat)
		}
		s.invalidate()
		return
	}
	if s.liteVisible() {
		s.liteToPanel()
	} else {
		s.showPanel("notification")
	}
	if target := strings.TrimSpace(ev.TargetCard); target != "" {
		if strings.HasPrefix(target, "pinned:") {
			if f := s.frags.byID(target); f != nil {
				s.openFragment(target, nil, "notification")
			}
		} else {
			frag := s.openFragment(target, nil, "notification")
			if frag != nil && strings.TrimSpace(ev.SidecarKind) != "" && strings.TrimSpace(ev.SidecarID) != "" {
				s.openSidecar(frag, ev.SidecarKind, ev.SidecarID)
			}
		}
	}
	s.invalidate()
}
