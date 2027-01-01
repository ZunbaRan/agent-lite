package shell

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/bgmgr"
	"agentlite/internal/theme"
)

// attentionItem represents a single actionable entry surfaced in the unified
// "需要我 (My Attention)" inbox and Mode 1 compact approval pill.
type attentionItem struct {
	ID        string
	Kind      string // "confirm" | "a2a_inbox" | "bg_task" | "unread_session"
	Title     string
	Subtitle  string
	Severity  string // "urgent" | "normal"
	SessionID string
	InboxID   string
	BGTaskID  string
	CreatedAt time.Time

	confirm      *confirmCard
	isCheckpoint bool
}

// myAttentionItems aggregates all live items needing user decision or review:
//  1. Active pending destructive confirmation cards (active & cached sessions)
//  2. Pending A2A / unified Inbox items
//  3. Failed or watchdog-paused (suspended_waiting_human) background tasks
//  4. Unread background sessions
//
// Note: routing.go already defines (s *Shell) attentionItems() []AttentionItem
// for legacy routing tests; myAttentionItems powers the unified Quiet M3E
// "需要我" view and Mode 1 floating approval pill without breaking routing_test.
func (s *Shell) myAttentionItems() []attentionItem {
	var out []attentionItem
	seen := map[string]bool{}
	seenConfirm := map[*confirmCard]bool{}
	seenBG := map[string]bool{}

	push := func(it attentionItem) {
		if it.ID == "" || seen[it.ID] {
			return
		}
		seen[it.ID] = true
		out = append(out, it)
	}

	activeSessID := s.sess.activeID
	if activeSessID == "" {
		activeSessID = mainSessionID
	}

	// 1. Active pending destructive confirmation cards (active session first,
	//    then any cached background session).
	collectConfirms := func(sessID string, msgs []*message) {
		for _, m := range msgs {
			if m == nil || m.confirm == nil || m.confirm.state != confirmPending {
				continue
			}
			if seenConfirm[m.confirm] {
				continue
			}
			seenConfirm[m.confirm] = true
			title := strings.TrimSpace(s.localizeConfirmTitle(m.confirm.req.Title))
			if title == "" {
				title = s.tr("待确认高风险操作", "Action awaiting confirmation")
			}
			sub := oneLine(strings.Join(m.confirm.req.Items, " · "), 120)
			if sub == "" {
				sub = s.tr("确认前不会执行任何改动", "Nothing changes until confirmed")
			}
			created := m.createdAt
			if created.IsZero() && s.data != nil {
				created = s.data.Now()
			}
			push(attentionItem{
				ID:        fmt.Sprintf("confirm:%s:%d", sessID, m.id),
				Kind:      "confirm",
				Title:     title,
				Subtitle:  sub,
				Severity:  "urgent",
				SessionID: sessID,
				CreatedAt: created,
				confirm:   m.confirm,
			})
		}
	}
	if s.pendingConfirm() {
		collectConfirms(activeSessID, s.chat.msgs)
	}
	for sessID, cached := range s.sess.cache {
		if cached == nil || sessID == activeSessID {
			continue
		}
		collectConfirms(sessID, cached.msgs)
	}

	// 2. Pending A2A / Inbox items.
	if s.data != nil && s.data.Inbox != nil {
		for _, ib := range s.data.Inbox.List("", apps.InboxPending) {
			sev := "normal"
			if ib.Kind == apps.InboxApproval || ib.Kind == apps.InboxA2A {
				sev = "urgent"
			}
			var subParts []string
			if src := strings.TrimSpace(ib.Source); src != "" {
				subParts = append(subParts, src)
			}
			if body := oneLine(ib.Body, 100); body != "" {
				subParts = append(subParts, body)
			}
			sub := strings.Join(subParts, " · ")
			if sub == "" {
				sub = s.tr("等待处理", "Pending review")
			}
			created := ib.UpdatedAt
			if created.IsZero() {
				created = ib.CreatedAt
			}
			push(attentionItem{
				ID:        "inbox:" + ib.ID,
				Kind:      "a2a_inbox",
				Title:     ib.Title,
				Subtitle:  sub,
				Severity:  sev,
				InboxID:   ib.ID,
				CreatedAt: created,
			})
		}
	}

	// 3. Background tasks in watchdog-paused (suspended) or failed state.
	if s.bgStore != nil {
		for _, cp := range s.bgStore.Suspended() {
			seenBG[cp.TaskID] = true
			title := strings.TrimSpace(cp.Title)
			if title == "" {
				title = cp.TaskID
			}
			sub := oneLine(cp.PendingQuestion, 120)
			if sub == "" && cp.SuspendReason != "" {
				sub = s.tr("看门狗已暂停：", "Watchdog paused: ") + cp.SuspendReason
			}
			if sub == "" {
				sub = s.tr("任务已暂停，等待你的指示或恢复", "Task paused, awaiting your input")
			}
			created := cp.UpdatedAt
			if created.IsZero() {
				created = cp.CreatedAt
			}
			push(attentionItem{
				ID:           "bg:" + cp.TaskID,
				Kind:         "bg_task",
				Title:        title,
				Subtitle:     sub,
				Severity:     "urgent",
				SessionID:    cp.OriginSessionID,
				BGTaskID:     cp.TaskID,
				CreatedAt:    created,
				isCheckpoint: true,
			})
		}
		for _, cp := range s.bgStore.List() {
			if cp.Status != bgmgr.StatusFailed || seenBG[cp.TaskID] {
				continue
			}
			seenBG[cp.TaskID] = true
			title := strings.TrimSpace(cp.Title)
			if title == "" {
				title = cp.TaskID
			}
			sub := oneLine(cp.PendingQuestion, 120)
			if sub == "" {
				sub = s.tr("后台任务执行失败", "Background task failed")
			}
			created := cp.UpdatedAt
			if created.IsZero() {
				created = cp.CreatedAt
			}
			push(attentionItem{
				ID:        "bg:" + cp.TaskID,
				Kind:      "bg_task",
				Title:     title,
				Subtitle:  sub,
				Severity:  "urgent",
				SessionID: cp.OriginSessionID,
				BGTaskID:  cp.TaskID,
				CreatedAt: created,
			})
		}
	}
	for _, t := range s.bgTasks() {
		if seenBG[t.ID] {
			continue
		}
		if t.Status != "failed" && t.Status != "paused" && t.Status != string(bgmgr.StatusSuspendedWaitingHuman) {
			continue
		}
		seenBG[t.ID] = true
		title := strings.TrimSpace(t.Title)
		if title == "" {
			title = t.ID
		}
		sub := oneLine(t.Error, 120)
		if sub == "" {
			sub = oneLine(t.Summary, 120)
		}
		if sub == "" {
			if t.Status == "failed" {
				sub = s.tr("后台任务执行失败", "Background task failed")
			} else {
				sub = s.tr("后台任务已暂停，需要确认", "Background task paused")
			}
		}
		var created time.Time
		if s.data != nil {
			created = s.data.Now()
		}
		push(attentionItem{
			ID:        "bg:" + t.ID,
			Kind:      "bg_task",
			Title:     title,
			Subtitle:  sub,
			Severity:  "urgent",
			SessionID: t.OriginSessionID,
			BGTaskID:  t.ID,
			CreatedAt: created,
		})
	}

	// 4. Unread background sessions (excluding the currently active session).
	for _, r := range s.sess.records {
		if !r.Unread || r.ID == activeSessID {
			continue
		}
		title := strings.TrimSpace(r.Title)
		if title == "" {
			title = r.ID
		}
		sub := oneLine(r.Preview, 100)
		if sub == "" {
			sub = s.tr("后台会话有新回复", "New reply in background session")
		}
		created := r.UpdatedAt
		if created.IsZero() {
			created = r.CreatedAt
		}
		push(attentionItem{
			ID:        "session:" + r.ID,
			Kind:      "unread_session",
			Title:     title,
			Subtitle:  sub,
			Severity:  "normal",
			SessionID: r.ID,
			CreatedAt: created,
		})
	}

	// 5. Pending IM Diplomatic Liaison owner-consult prompts (only when IM service is already open).
	if rt := imRT(s); rt != nil {
		rt.mu.Lock()
		svc := rt.svc
		rt.mu.Unlock()
		if svc != nil {
			if consults, err := svc.ListLiaisonConsults(); err == nil {
				for _, cp := range consults {
					push(attentionItem{
						ID:        "im_consult:" + cp.ExchangeID,
						Kind:      "a2a_inbox",
						Title:     fmt.Sprintf(s.tr("助理待你拍板（%s）", "Assistant consult (%s)"), cp.FromName),
						Subtitle:  oneLine(cp.Question, 100),
						Severity:  "urgent",
						CreatedAt: cp.CreatedAt,
					})
				}
			}
		}
	}

	// Order by urgency & category priority, then newest first.
	sort.SliceStable(out, func(i, j int) bool {
		ri, rj := attentionRank(out[i]), attentionRank(out[j])
		if ri != rj {
			return ri < rj
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out
}

func attentionRank(it attentionItem) int {
	switch it.Kind {
	case "confirm":
		return 0
	case "bg_task":
		return 1
	case "a2a_inbox":
		if it.Severity == "urgent" {
			return 2
		}
		return 3
	case "unread_session":
		return 4
	default:
		return 5
	}
}

// attentionCount returns the total number of live actionable items in "需要我".
func (s *Shell) attentionCount() int {
	return len(s.myAttentionItems())
}

// AttentionCount is the exported wrapper around attentionCount for external callers.
func (s *Shell) AttentionCount() int {
	return s.attentionCount()
}

// markAllAttentionRead clears unread flags on all background sessions and
// pending inbox items without discarding pending decisions.
func (s *Shell) markAllAttentionRead() {
	sessChanged := false
	for i := range s.sess.records {
		if s.sess.records[i].Unread {
			s.sess.records[i].Unread = false
			sessChanged = true
		}
	}
	if sessChanged {
		s.saveSessions()
	}
	if s.data != nil && s.data.Inbox != nil {
		for _, ib := range s.data.Inbox.List("", apps.InboxPending) {
			if ib.Unread {
				s.data.Inbox.MarkRead(ib.ID)
			}
		}
	}
	s.invalidate()
}

func (s *Shell) attentionHasUnread() bool {
	activeSessID := s.sess.activeID
	if activeSessID == "" {
		activeSessID = mainSessionID
	}
	for _, r := range s.sess.records {
		if r.Unread && r.ID != activeSessID {
			return true
		}
	}
	if s.data != nil && s.data.Inbox != nil && s.data.Inbox.UnreadCount() > 0 {
		return true
	}
	return false
}

// consoleAttentionView renders the Quiet M3E Bright "需要我 (My Attention)" panel.
// Strictly adheres to Step 2 rules: MD3 surface hierarchy, SecContainer/OnSecContainer
// badges, FontWeight <= 600, zero hardcoded hex colors, zero static shadows.
func (s *Shell) consoleAttentionView() {
	s.ensureConsoleState()
	items := s.myAttentionItems()
	count := len(items)
	hasUnread := s.attentionHasUnread()

	// Group items in canonical decision order.
	var confirms, inboxItems, bgItems, unreadSessions []attentionItem
	for _, it := range items {
		switch it.Kind {
		case "confirm":
			confirms = append(confirms, it)
		case "a2a_inbox":
			inboxItems = append(inboxItems, it)
		case "bg_task":
			bgItems = append(bgItems, it)
		case "unread_session":
			unreadSessions = append(unreadSessions, it)
		}
	}

	ui.ScrollView().Key("c-attn-scroll").TrackScroll(s.consoleScrollState("attention")).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.Background(theme.SurfaceLowest),
	).Children(func() {
		ui.Column().Style(
			style.MaxWidth(1040), style.Width(style.Fill), style.Margin(0, style.AutoMargin),
			style.Padding(24, 28, 36, 28), style.Gap(18),
		).Children(func() {
			// Header: "需要我" + live count badge (SecContainer / OnSecContainer) + "全部标为已读"
			ui.Row().Key("c-attn-header").Style(style.Align(style.Center), style.Gap(12)).Children(func() {
				ui.Column().Style(style.Gap(4), style.Grow(1), style.MinWidth(0)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
						ui.Text(s.tr("需要我", "My Attention")).Style(
							style.Font(theme.Display), style.FontSize(22), style.FontWeight(600),
							style.LetterSpacing(-0.4), style.TextColor(theme.Ink),
						)
						ui.Box().Key("c-attn-count").Style(
							style.Padding(2, 10), style.Radius(999), style.Background(theme.SecContainer),
						).Children(func() {
							ui.Text(fmt.Sprintf("%d", count)).Style(
								style.FontSize(12), style.FontWeight(600), style.FontFeatures("tnum"),
								style.TextColor(theme.OnSecContainer),
							)
						})
					})
					ui.Text(s.tr("统一汇聚待授权确认、收件箱待办、异常后台任务与未读会话。", "Unified inbox for approvals, A2A requests, paused background tasks, and unread sessions.")).Style(
						style.FontSize(12.5), style.TextColor(theme.Ink2),
					)
				})
				if hasUnread {
					s.consoleTintedBtn("c-attn-mark-read", s.tr("全部标为已读", "Mark all read"), func() {
						s.markAllAttentionRead()
						s.consoleToast(s.tr("已将未读事项全部标为已读", "Marked all unread items as read"))
					})
				}
			})

			// Empty state (Filled SurfaceLow card, borderless, zero shadow)
			if count == 0 {
				s.consoleFilledCard("c-attn-empty", func() {
					ui.Column().Style(style.Padding(18, 12), style.Align(style.Center), style.Gap(6)).Children(func() {
						ui.Text(s.tr("目前没有需要你决策的事项", "Nothing needs your decision right now")).Style(
							style.Font(theme.Display), style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink),
						)
						ui.Text(s.tr("当出现危险操作确认、新 A2A 来信、看门狗暂停或后台新回复时，会自动汇聚到这里。", "Confirmations, A2A requests, watchdog alerts, and unread replies will appear here automatically.")).Style(
							style.FontSize(12.5), style.TextColor(theme.Ink2),
						)
					})
				})
				return
			}

			// 1. Destructive confirmations
			if len(confirms) > 0 {
				s.attentionGroupSection("confirm", s.tr("待授权确认", "Approvals Required"), confirms)
			}
			// 2. Background tasks (failed / watchdog-paused)
			if len(bgItems) > 0 {
				s.attentionGroupSection("bg_task", s.tr("后台任务异常与暂停", "Background Tasks Needing Action"), bgItems)
			}
			// 3. A2A / Inbox pending items
			if len(inboxItems) > 0 {
				s.attentionGroupSection("a2a_inbox", s.tr("收件箱待处理", "Pending Inbox & A2A"), inboxItems)
			}
			// 4. Unread background sessions
			if len(unreadSessions) > 0 {
				s.attentionGroupSection("unread_session", s.tr("未读后台会话", "Unread Sessions"), unreadSessions)
			}
		})
	})
}

func (s *Shell) attentionGroupSection(groupKey, heading string, items []attentionItem) {
	ui.Column().Key("attn-grp-"+groupKey).Style(style.Width(style.Fill), style.Gap(10)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(heading).Style(
				style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2),
			)
			ui.Box().Style(
				style.Padding(1, 7), style.Radius(999), style.Background(theme.SurfaceContainer),
			).Children(func() {
				ui.Text(fmt.Sprintf("%d", len(items))).Style(
					style.FontSize(11), style.FontWeight(500), style.FontFeatures("tnum"), style.TextColor(theme.Ink2),
				)
			})
		})
		for _, it := range items {
			s.attentionItemCard(it)
		}
	})
}

func (s *Shell) attentionItemCard(it attentionItem) {
	accent := s.consoleAccent()
	badgeLbl, badgeBg, badgeFg := s.attentionKindMeta(it)

	// Outlined MD3 card: SurfaceLowest + 1px Outline, zero shadow, FontWeight <= 600.
	s.consoleCard("attn-card-"+it.ID, func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			dotColor := accent.Primary
			if it.Severity == "urgent" {
				dotColor = theme.Tomato
			}
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(dotColor), style.NoShrink(true))
			ui.Text(it.Title).Style(
				style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			ui.Box().Style(style.Padding(2, 8), style.Radius(999), style.Background(badgeBg), style.NoShrink(true)).Children(func() {
				ui.Text(badgeLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(badgeFg))
			})
			if !it.CreatedAt.IsZero() {
				ui.Text(it.CreatedAt.Format("15:04")).Style(
					style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3), style.NoShrink(true),
				)
			}
		})

		if strings.TrimSpace(it.Subtitle) != "" {
			ui.Text(it.Subtitle).Style(
				style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2),
			)
		}

		// 1-click actions row
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Justify(style.End)).Children(func() {
			switch it.Kind {
			case "confirm":
				s.consoleQuietBtn("attn-deny-"+it.ID, s.tr("取消", "Cancel"), func() {
					if it.confirm != nil {
						s.answerConfirm(it.confirm, false)
					}
				})
				s.consolePrimaryBtn("attn-allow-"+it.ID, s.tr("允许执行", "Allow"), func() {
					if it.confirm != nil {
						s.answerConfirm(it.confirm, true)
					}
				})

			case "a2a_inbox":
				s.consoleGhostBtn("attn-open-ibx-"+it.ID, s.tr("打开收件箱", "Open Inbox"), func() {
					if s.data != nil && s.data.Inbox != nil && it.InboxID != "" {
						s.data.Inbox.MarkRead(it.InboxID)
					}
					s.consoleSwitchView(cViewInbox)
				})
				s.consoleQuietBtn("attn-ignore-"+it.ID, s.tr("忽略", "Ignore"), func() {
					if s.data != nil && s.data.Inbox != nil && it.InboxID != "" {
						_, _ = s.data.Inbox.SetStatus(it.InboxID, apps.InboxSnoozed, "ignored")
						s.consoleToast(s.tr("已忽略该收件箱事项", "Ignored inbox item"))
						s.invalidate()
					}
				})
				s.consoleTintedBtn("attn-approve-"+it.ID, s.tr("批准", "Approve"), func() {
					if s.data != nil && s.data.Inbox != nil && it.InboxID != "" {
						_, _ = s.data.Inbox.SetStatus(it.InboxID, apps.InboxDone, "approved")
						s.consoleToast(s.tr("已批准并标记完成", "Approved and resolved"))
						s.invalidate()
					}
				})

			case "bg_task":
				s.consoleGhostBtn("attn-open-bg-"+it.ID, s.tr("查看后台任务", "View Background Tasks"), func() {
					if s.IsConsoleVisible() {
						s.consoleSwitchView(cViewTasks)
					} else {
						s.openFragment("builtin:tasks", nil, "user")
					}
				})
				s.consoleTintedBtn("attn-retry-bg-"+it.ID, s.tr("重试", "Retry"), func() {
					s.retryAttentionBGTask(it)
				})

			case "unread_session":
				s.consoleTintedBtn("attn-jump-"+it.ID, s.tr("立即查看 →", "View now →"), func() {
					s.switchSession(it.SessionID)
					s.saveSessions()
					s.consoleSwitchView(cViewChat)
				})
			}
		})
	})
}

func (s *Shell) attentionKindMeta(it attentionItem) (label string, bg, fg style.Color) {
	switch it.Kind {
	case "confirm":
		return s.tr("高风险确认", "Confirm"), theme.ErrBg, theme.ErrFg
	case "bg_task":
		if it.isCheckpoint {
			return s.tr("看门狗暂停", "Paused"), theme.WaitBg, theme.WaitFg
		}
		return s.tr("执行失败", "Failed"), theme.ErrBg, theme.ErrFg
	case "a2a_inbox":
		if it.Severity == "urgent" {
			return s.tr("待审批 / A2A", "Inbox"), theme.SecContainer, theme.OnSecContainer
		}
		return s.tr("收件箱", "Inbox"), theme.SurfaceContainer, theme.Ink2
	case "unread_session":
		return s.tr("未读会话", "Unread"), theme.SecContainer, theme.OnSecContainer
	default:
		return it.Kind, theme.SurfaceContainer, theme.Ink2
	}
}

func (s *Shell) retryAttentionBGTask(it attentionItem) {
	if it.isCheckpoint && it.BGTaskID != "" {
		if err := s.resumeBGCheckpoint(it.BGTaskID, "Approved — retry from My Attention inbox."); err != nil {
			s.consoleToast(err.Error())
		} else {
			s.consoleToast(s.tr("已恢复后台任务：", "Resumed background task: ") + it.Title)
		}
		s.invalidate()
		return
	}
	if it.SessionID != "" {
		s.switchSession(it.SessionID)
		s.consoleSwitchView(cViewChat)
	}
	if s.backend != nil && !s.needsSetup() && !s.chat.running {
		s.send(fmt.Sprintf(s.tr("请重试之前失败的后台任务：%s", "Please retry the failed background task: %s"), it.Title), "attention-retry")
	} else {
		s.consoleToast(s.tr("请前往后台任务面板查看详情", "Open Background Tasks to inspect details"))
	}
	s.invalidate()
}

// liteAttentionPill renders an ultra-compact floating Quiet M3E pill above the
// Mode 1 Lite capsule ONLY when s.attentionCount() > 0.
// Floating overlay rules: SurfaceLowest + 1px Outline + Elev2 + Radius(999).
func (s *Shell) liteAttentionPill() {
	items := s.myAttentionItems()
	count := len(items)
	if count == 0 {
		return
	}
	accent := s.consoleAccent()

	// Check if a destructive confirmation is pending at the top.
	var topConfirm *attentionItem
	for i := range items {
		if items[i].Kind == "confirm" && items[i].confirm != nil {
			topConfirm = &items[i]
			break
		}
	}

	pillSt := style.Of(
		style.AlignSelf(style.End),
		style.Gap(8), style.Align(style.Center),
		style.Padding(6, 10, 6, 12), style.Radius(999),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderColor(theme.Outline),
		style.Shadow(theme.Elev2),
	)

	if topConfirm != nil {
		tc := *topConfirm
		ui.Row().Key("lite-attn-pill").Style(pillSt).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(theme.Tomato), style.NoShrink(true))
			ui.Text(oneLine(tc.Title, 32)).Style(
				style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink),
				style.SingleLine(true), style.MaxWidth(240),
			)
			if count > 1 {
				ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(theme.SecContainer), style.NoShrink(true)).Children(func() {
					ui.Text(fmt.Sprintf("+%d", count-1)).Style(
						style.FontSize(10.5), style.FontWeight(600), style.FontFeatures("tnum"),
						style.TextColor(theme.OnSecContainer),
					)
				})
			}
			// Direct mini "拒绝" / "允许" buttons
			ui.Box().Key("lite-attn-deny").Style(
				style.Padding(3, 9), style.Radius(999),
				style.Background(style.Transparent), style.BorderWidth(1), style.BorderColor(theme.Outline),
				style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("拒绝", "Deny")).Children(func() {
				ui.Text(s.tr("拒绝", "Deny")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
			}).OnClick(func() {
				s.answerConfirm(tc.confirm, false)
			})
			ui.Box().Key("lite-attn-allow").Style(
				style.Padding(3, 10), style.Radius(999),
				style.Background(accent.Primary),
				style.Cursor(style.CursorPointer), style.NoShrink(true),
			).Role(ui.RoleButton).Label(s.tr("允许", "Allow")).Children(func() {
				ui.Text(s.tr("允许", "Allow")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.OnPrimary))
			}).OnClick(func() {
				s.answerConfirm(tc.confirm, true)
			})
		})
		return
	}

	// Non-confirm items: concise clickable summary pill.
	top := items[0]
	dotCol := accent.Primary
	if top.Severity == "urgent" {
		dotCol = theme.Tomato
	}
	summary := fmt.Sprintf(s.tr("%d 项需要你确认 · 点击处理", "%d items need attention · Click to review"), count)
	if count == 1 && top.Kind == "unread_session" {
		summary = fmt.Sprintf(s.tr("1 项未读回复 · %s", "1 unread reply · %s"), oneLine(top.Title, 24))
	}

	ui.Row().Key("lite-attn-pill").Style(
		style.Of(pillSt, style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer)),
	).Role(ui.RoleButton).Label(summary).Children(func() {
		ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(dotCol), style.NoShrink(true))
		ui.Text(summary).Style(
			style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true),
		)
	}).OnClick(func() {
		if count > 1 {
			s.ShowConsole("lite-attention")
			s.consoleSwitchView(cViewAttention)
			return
		}
		s.openAttentionItemFromLite(top)
	})
}

func (s *Shell) openAttentionItemFromLite(top attentionItem) {
	s.ShowConsole("lite-attention")
	if top.Kind == "unread_session" && top.SessionID != "" {
		s.switchSession(top.SessionID)
		s.saveSessions()
		s.consoleSwitchView(cViewChat)
		return
	}
	s.consoleSwitchView(cViewAttention)
}
