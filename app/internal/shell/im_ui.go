package shell

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/a2a"
	"agentlite/internal/apps"
	"agentlite/internal/control"
	"agentlite/internal/im"
	"agentlite/internal/theme"
)

// ==================== UNIFIED AI-NATIVE IM & CONTACTS UI (QUIET MD3E) ====================

func (s *Shell) isIMCenterActive() bool {
	if s == nil || s.console.view != cViewChat {
		return false
	}
	rt := imRT(s)
	return rt.subrailTab == "im" || rt.subrailTab == "contacts"
}

func (s *Shell) hasActiveIMExchangeDrawer() bool {
	if s == nil {
		return false
	}
	rt := imRT(s)
	return rt.activeConvID != "" && rt.activeExchangeID != ""
}

func (s *Shell) imTotalUnreadCount() int {
	svc := s.existingIMService()
	if svc == nil {
		return 0
	}
	convs, err := svc.ListConversations("all")
	if err != nil {
		return 0
	}
	total := 0
	for _, c := range convs {
		if !c.Muted && c.UnreadCount > 0 {
			total += c.UnreadCount
		}
	}
	if consults, err := svc.ListLiaisonConsults(); err == nil {
		total += len(consults)
	}
	return total
}

func (s *Shell) imPendingContactsBadge() int {
	svc := s.existingIMService()
	if svc == nil {
		return 0
	}
	contacts, err := svc.ListContacts()
	if err != nil {
		return 0
	}
	n := 0
	for _, c := range contacts {
		if c.Trust == im.TrustPendingIn {
			n++
		}
	}
	return n
}

// renderSubrailIMModeTabs renders the compact 3-way subrail mode switcher:
// 对话 (Personal AI Workspace) | 消息 (Unified IM) | 联系人 (Contacts & Exposed Bots).
func (s *Shell) renderSubrailIMModeTabs() string {
	rt := imRT(s)
	if rt.subrailTab == "" {
		rt.subrailTab = "chats"
	}
	accent := s.consoleAccent()
	imUnread := s.imTotalUnreadCount()
	contactBadge := s.imPendingContactsBadge()

	ui.Row().Key("c-sr-im-tabs").Style(
		style.Height(32), style.Padding(2), style.Radius(999), style.Gap(2),
		style.Background(theme.SurfaceContainer), style.Align(style.Center), style.NoShrink(true),
	).Children(func() {
		tab := func(id, label string, badge int) {
			active := rt.subrailTab == id
			bg, fg, fw := style.Transparent, theme.Ink2, style.Weight(500)
			if active {
				bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
			}
			ui.Row().Key("c-sr-imtab-"+id).Style(
				style.Grow(1), style.Height(28), style.Padding(0, 6), style.Radius(999),
				style.Gap(4), style.Align(style.Center), style.Justify(style.Center),
				style.Background(bg),
				style.Hover(style.Background(func() style.Color {
					if active {
						return bg
					}
					return theme.SurfaceHigh
				}())),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(label).Children(func() {
				ui.Text(label).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
				if badge > 0 {
					ui.Box().Style(
						style.Padding(0, 5), style.Radius(999), style.Background(accent.Primary), style.NoShrink(true),
					).Children(func() {
						ui.Text(fmt.Sprint(badge)).Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnPrimary))
					})
				}
			}).OnClick(func() {
				rt.subrailTab = id
				if svc := s.IMService(); svc != nil {
					if id == "im" {
						svc.SetFocusedConversation(rt.activeConvID)
					} else {
						svc.SetFocusedConversation("")
					}
				}
				if id != "chats" {
					s.SyncIMRuntimeHosts()
				}
				s.consoleSwitchView(cViewChat)
			})
		}
		tab("chats", s.tr("对话", "Workspace"), 0)
		tab("im", s.tr("消息", "Messages"), imUnread)
		tab("contacts", s.tr("联系人", "Contacts"), contactBadge)
	})
	return rt.subrailTab
}

// renderIMSubrailBody renders either the IM Messages subrail or the Contacts subrail.
func (s *Shell) renderIMSubrailBody(rawQ string) {
	rt := imRT(s)
	q := strings.ToLower(strings.TrimSpace(rawQ))
	if rt.subrailTab == "contacts" {
		s.renderIMContactsSubrail(q)
		return
	}
	s.renderIMMessagesSubrail(q)
}

func (s *Shell) renderIMMessagesSubrail(q string) {
	svc := s.IMService()
	rt := imRT(s)
	accent := s.consoleAccent()

	// 1. Collapsible Whisper Secretary Digest Banner + Busy Toggle
	if svc != nil {
		snap, _ := svc.GetSecretarySnapshot()
		consults, _ := svc.ListLiaisonConsults()
		totalDigest := snap.DecideCount + snap.ReplyCount + snap.FYICount + len(consults)

		ui.Column().Key("c-im-sec-card").Style(
			style.Padding(8, 10), style.Radius(14), style.Gap(6),
			style.Background(theme.SurfaceContainer), style.NoShrink(true),
		).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Icon(lucide.Sparkles()).Style(style.FontSize(13), style.TextColor(accent.Primary), style.NoShrink(true))
				title := s.tr("AI 秘书", "AI Secretary")
				if totalDigest > 0 {
					title = fmt.Sprintf(s.tr("未读汇总 (%d)", "Unread Digest (%d)"), totalDigest)
				}
				ui.Text(title).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))

				// Busy Auto-Reception quick pill
				busyOn := snap.Busy.Enabled
				bBg, bFg := theme.SurfaceLow, theme.Ink3
				if busyOn {
					bBg, bFg = accent.Container, accent.OnContainer
				}
				ui.Box().Key("c-im-busy-toggle").Style(
					style.Padding(2, 7), style.Radius(999), style.Background(bBg), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("忙碌代接", "Busy Auto-Reply")).Tooltip(s.tr("开启后私聊来信由助理礼貌接待并汇总", "Polite assistant auto-reception while busy")).Children(func() {
					lbl := s.tr("忙碌代接", "Busy")
					if busyOn {
						lbl = s.tr("代接中", "Busy On")
					}
					ui.Text(lbl).Style(style.FontSize(10.5), style.FontWeight(500), style.TextColor(bFg))
				}).OnClick(func() {
					next := snap.Busy
					next.Enabled = !next.Enabled
					if next.Enabled && strings.TrimSpace(next.StatusNote) == "" {
						next.StatusNote = "正在专注处理事务，稍后查看"
					}
					_ = svc.SetBusyConfig(next)
					s.invalidate()
				})

				// Refresh triage button
				ui.Box().Key("c-im-triage-run").Style(
					style.Width(22), style.Height(22), style.Radius(999),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(s.tr("汇总未读", "Summarize Unreads")).Tooltip(s.tr("立即汇总未读并预拟回复", "Summarize unreads & draft replies")).Children(func() {
					ui.Icon(lucide.RefreshCw()).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
				}).OnClick(func() {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
						defer cancel()
						_, _ = svc.RunTriage(ctx, "")
					}()
				})
			})

			if totalDigest > 0 {
				summaryLine := fmt.Sprintf(
					s.tr("%d 待拍板 · %d 待回复 · %d 知会", "%d decide · %d reply · %d FYI"),
					snap.DecideCount+len(consults), snap.ReplyCount, snap.FYICount,
				)
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					ui.Text(summaryLine).Style(style.FontSize(11), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
					expLbl := s.tr("展开", "Expand")
					if rt.secretaryExpanded {
						expLbl = s.tr("收起", "Hide")
					}
					ui.Text(expLbl).Key("c-im-sec-exp").Style(
						style.FontSize(11), style.FontWeight(600), style.TextColor(accent.Primary), style.Cursor(style.CursorPointer),
					).OnClick(func() {
						rt.secretaryExpanded = !rt.secretaryExpanded
						s.invalidate()
					})
				})
			}

			if rt.secretaryExpanded && len(snap.Items) > 0 {
				ui.Column().Style(style.Gap(4), style.Padding(4, 0, 0, 0)).Children(func() {
					for _, it := range snap.Items {
						it := it
						if it.Dismissed {
							continue
						}
						ui.Column().Key("c-im-sec-it-"+it.ConvID).Style(
							style.Padding(6, 8), style.Radius(10), style.Gap(2),
							style.Background(theme.SurfaceLowest), style.Cursor(style.CursorPointer),
						).OnClick(func() {
							s.selectIMConversation(it.ConvID)
						}).Children(func() {
							catTag := "知会"
							switch it.Category {
							case im.TriageDecide:
								catTag = "待拍板"
							case im.TriageReply:
								catTag = "待回复"
							}
							ui.Text("[" + catTag + "] " + apps.Shorten(it.Summary, 42)).Style(
								style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink),
							)
							if strings.TrimSpace(it.DraftReply) != "" {
								ui.Text("✎ " + apps.Shorten(it.DraftReply, 40)).Style(
									style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true),
								)
							}
						})
					}
				})
			}
		})
	}

	// 2. Filter Chips + New Group Button
	ui.Row().Key("c-im-filters").Style(style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		chip := func(id, lbl string) {
			on := rt.imFilter == id
			bg, fg := style.Transparent, theme.Ink3
			if on {
				bg, fg = theme.SecContainer, theme.OnSecContainer
			}
			ui.Box().Key("c-im-flt-"+id).Style(
				style.Padding(3, 8), style.Radius(999), style.Background(bg),
				style.Hover(style.Background(func() style.Color {
					if on {
						return bg
					}
					return theme.SurfaceHigh
				}())),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(lbl).Children(func() {
				ui.Text(lbl).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(fg))
			}).OnClick(func() {
				rt.imFilter = id
				s.invalidate()
			})
		}
		chip("all", s.tr("全部", "All"))
		chip("people", s.tr("联系人", "People"))
		chip("bots", "Bot")
		chip("groups", s.tr("群聊", "Groups"))
		ui.Spacer()
		ui.Box().Key("c-im-new-grp").Style(
			style.Width(24), style.Height(24), style.Radius(999),
			style.Background(theme.SurfaceContainer), style.Hover(style.Background(theme.SurfaceHigh)),
			style.Cursor(style.CursorPointer), style.NoShrink(true),
		).Role(ui.RoleButton).Label(s.tr("发起群聊", "New Group")).Tooltip(s.tr("组建人 + Bot 混合群聊", "Create Human + Bot mixed group")).Children(func() {
			ui.Icon(lucide.Plus()).Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.Margin(style.AutoMargin))
		}).OnClick(func() {
			rt.newGroupOpen = true
			rt.newGroupTitle = ""
			rt.newGroupMembers = map[string]bool{}
			rt.newGroupBots = map[string]bool{}
			s.setStr("im:newgrp-title", &rt.newGroupTitle, "")
			s.invalidate()
		})
	})

	// 3. Conversation List
	var convs []im.Conversation
	if svc != nil {
		convs, _ = svc.ListConversations(rt.imFilter)
	}
	ui.ScrollView().Key("c-im-conv-list").TrackScroll(s.imScrollFor("conv-list")).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Gap(3)).Children(func() {
			shown := 0
			for _, conv := range convs {
				conv := conv
				title := s.imConversationDisplayTitle(conv)
				if q != "" && !strings.Contains(strings.ToLower(title+" "+conv.LastPreview), q) {
					continue
				}
				shown++
				active := rt.activeConvID == conv.ID
				bg, fg, fw := style.Transparent, theme.Ink, style.Weight(500)
				if active {
					bg, fg, fw = theme.SecContainer, theme.OnSecContainer, style.Weight(600)
				}
				ui.Row().Key("c-im-conv-"+conv.ID).Style(
					style.Padding(8, 10), style.Radius(14), style.Gap(9), style.Align(style.Center),
					style.Background(bg),
					style.Hover(style.Background(func() style.Color {
						if active {
							return bg
						}
						return theme.SurfaceHigh
					}())),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(title).OnClick(func() {
					s.selectIMConversation(conv.ID)
				}).Children(func() {
					s.renderIMConvAvatar(conv, 30)
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Row().Style(style.Align(style.Center), style.Gap(4)).Children(func() {
							ui.Text(title).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg), style.Grow(1), style.SingleLine(true))
							if conv.HomeRoute == "lan" {
								ui.Icon(lucide.Network()).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.NoShrink(true))
							}
						})
						sub := strings.TrimSpace(conv.LastPreview)
						if sub == "" {
							sub = s.tr("点击开始对话", "Start chatting")
						}
						ui.Text(sub).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					ui.Column().Style(style.Align(style.End), style.Gap(3), style.NoShrink(true)).Children(func() {
						if conv.UnreadCount > 0 {
							ui.Box().Style(
								style.Padding(1, 6), style.Radius(999), style.Background(accent.Primary),
							).Children(func() {
								ui.Text(fmt.Sprint(conv.UnreadCount)).Style(style.FontSize(10.5), style.FontWeight(600), style.TextColor(accent.OnPrimary))
							})
						}
						if conv.HasDraft {
							ui.Box().Style(
								style.Padding(1, 5), style.Radius(6), style.Background(accent.Container),
							).Children(func() {
								ui.Text(s.tr("✎ 草稿", "✎ Draft")).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(accent.OnContainer))
							})
						}
					})
				})
			}
			if shown == 0 {
				ui.Column().Style(style.Padding(18, 12), style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("暂无消息会话", "No IM conversations yet")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2))
					ui.Text(s.tr("切到「联系人」点击同事、局域网伙伴或公开 Bot 即可发起聊天。", "Open Contacts to message a teammate, LAN peer, or exposed Bot.")).
						Style(style.FontSize(11), style.TextColor(theme.Ink3), style.TextAlign(style.Center))
				})
			}
		})
	})
}

func (s *Shell) selectIMConversation(convID string) {
	rt := imRT(s)
	rt.subrailTab = "im"
	rt.activeConvID = strings.TrimSpace(convID)
	rt.collabPickerOpen = false
	if svc := s.IMService(); svc != nil && rt.activeConvID != "" {
		svc.SetFocusedConversation(rt.activeConvID)
		go func(cid string) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if conv, ok, _ := svc.GetConversation(cid); ok {
				if conv.HomeServerID != "" {
					_ = svc.SyncHost(ctx, conv.HomeServerID, cid)
				}
				if conv.LastSeq > conv.ReadSeq {
					_ = svc.MarkRead(ctx, cid, conv.LastSeq)
				}
			}
		}(rt.activeConvID)
	}
	s.consoleSwitchView(cViewChat)
}

func (s *Shell) imConversationDisplayTitle(conv im.Conversation) string {
	if conv.Kind == im.ConvGroup && strings.TrimSpace(conv.Title) != "" {
		return conv.Title
	}
	selfUID, selfPID, _, _ := s.selfIdentityOnHost(conv.HomeServerID)
	for _, m := range conv.Members {
		if m.Kind == "bot" && m.BotID != "" {
			if strings.TrimSpace(m.DisplayName) != "" {
				return m.DisplayName
			}
			return "@" + m.Handle
		}
	}
	for _, m := range conv.Members {
		if (selfUID != "" && m.UID == selfUID) || (selfPID != "" && m.PersonID != "" && m.PersonID == selfPID) {
			continue
		}
		if strings.TrimSpace(m.DisplayName) != "" {
			return m.DisplayName
		}
		if strings.TrimSpace(m.Handle) != "" {
			return "@" + strings.TrimPrefix(m.Handle, "@")
		}
	}
	if strings.TrimSpace(conv.Title) != "" {
		return conv.Title
	}
	return conv.ID
}

func (s *Shell) renderIMConvAvatar(conv im.Conversation, size float32) {
	accent := s.consoleAccent()
	isBot := s.isBotDM(conv)
	seed := theme.Seed(theme.SeedSlate)
	if isBot {
		seed = theme.Seed(theme.SeedTeal)
	} else if conv.Kind == im.ConvGroup {
		seed = theme.Seed(theme.SeedTerracotta)
	}
	_ = accent
	ui.Box().Style(
		style.Width(size), style.Height(size), style.Radius(size/2),
		style.Background(seed.Container), style.NoShrink(true),
	).Children(func() {
		switch {
		case conv.Kind == im.ConvGroup:
			ui.Icon(lucide.Users()).Style(style.FontSize(size*0.46), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
		case isBot:
			ui.Icon(lucide.Bot()).Style(style.FontSize(size*0.48), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
		default:
			title := s.imConversationDisplayTitle(conv)
			r := []rune(strings.TrimPrefix(strings.TrimSpace(title), "@"))
			ch := "U"
			if len(r) > 0 {
				ch = strings.ToUpper(string(r[0]))
			}
			ui.Text(ch).Style(style.FontSize(size*0.44), style.FontWeight(600), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
		}
	})
}

// ---------- Contacts Subrail & Center Directory ----------

func (s *Shell) renderIMContactsSubrail(q string) {
	svc := s.IMService()
	rt := imRT(s)
	var contacts []im.Contact
	var knocks []im.ContactKnockRecord
	if svc != nil {
		contacts, _ = svc.ListContacts()
	}
	if lrt := lanCollab(s); lrt.lanHost != nil && lrt.lanServerID != "" && svc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		knocks, _ = svc.ListHostKnocks(ctx, lrt.lanServerID)
		cancel()
	}

	ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		ui.Text(s.tr("通讯录与局域网互联", "Directory & LAN Peers")).Style(
			style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2), style.Grow(1),
		)
		ui.Box().Key("c-im-disc-btn").Style(
			style.Padding(3, 8), style.Radius(999), style.Background(theme.SurfaceContainer),
			style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
		).Role(ui.RoleButton).Label(s.tr("扫描局域网", "Scan LAN")).Children(func() {
			ui.Text(s.tr("扫描局域网", "Scan LAN")).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink2))
		}).OnClick(func() {
			go func() {
				if s.a2aNode != nil {
					dctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					_ = s.a2aNode.Discover(dctx, a2a.DefaultHTTPPort)
					cancel()
				}
				_, _ = s.EnsureLANIMHost()
				s.SyncIMRuntimeHosts()
			}()
		})
	})

	ui.ScrollView().Key("c-im-contacts-list").TrackScroll(s.imScrollFor("contacts-list")).Style(style.Grow(1), style.MinHeight(0)).Children(func() {
		ui.Column().Style(style.Gap(4)).Children(func() {
			// Pending inbound knocks
			for _, kn := range knocks {
				kn := kn
				if kn.Status != "pending" {
					continue
				}
				ui.Column().Key("c-im-kn-"+kn.ID).Style(
					style.Padding(8, 10), style.Radius(12), style.Gap(5),
					style.Background(theme.SurfaceContainer),
				).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("好友申请：%s", "Contact Request: %s"), kn.DisplayName)).
						Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink))
					if strings.TrimSpace(kn.Note) != "" {
						ui.Text(kn.Note).Style(style.FontSize(11), style.TextColor(theme.Ink2))
					}
					ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
						s.consoleQuietBtn("c-kn-deny-"+kn.ID, s.tr("拒绝", "Deny"), func() {
							go func() {
								cb := &ControlBridge{s: s}
								_, _ = cb.IMDecideKnock(context.Background(), kn.ID, false)
							}()
						})
						s.consolePrimaryBtn("c-kn-ok-"+kn.ID, s.tr("同意", "Approve"), func() {
							go func() {
								cb := &ControlBridge{s: s}
								_, _ = cb.IMDecideKnock(context.Background(), kn.ID, true)
							}()
						})
					})
				})
			}

			for _, ct := range contacts {
				ct := ct
				if q != "" && !strings.Contains(strings.ToLower(ct.DisplayName+" "+ct.Handle+" "+ct.PersonID), q) {
					continue
				}
				sel := rt.activeContactKey == ct.Key
				bg := style.Transparent
				if sel {
					bg = theme.SecContainer
				}
				ui.Row().Key("c-im-ct-"+ct.Key).Style(
					style.Padding(7, 10), style.Radius(12), style.Gap(8), style.Align(style.Center),
					style.Background(bg),
					style.Hover(style.Background(func() style.Color {
						if sel {
							return bg
						}
						return theme.SurfaceHigh
					}())),
					style.Cursor(style.CursorPointer),
				).OnClick(func() {
					rt.activeContactKey = ct.Key
					s.invalidate()
				}).Children(func() {
					dotCol := theme.Ink3
					if ct.Online {
						dotCol = theme.Seed(theme.SeedTeal).Primary
					}
					ui.Box().Style(style.Width(8), style.Height(8), style.Radius(4), style.Background(dotCol), style.NoShrink(true))
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
						name := ct.DisplayName
						if strings.TrimSpace(name) == "" {
							name = "@" + ct.Handle
						}
						ui.Text(name).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.SingleLine(true))
						meta := ct.Route
						if ct.Handle != "" {
							meta = "@" + strings.TrimPrefix(ct.Handle, "@") + " · " + ct.Route
						}
						if ct.Trust == im.TrustDiscovered {
							meta = s.tr("附近局域网 · 未添加", "Nearby LAN · Unpaired")
						} else if ct.Trust == im.TrustPendingOut {
							meta = s.tr("等待对方通过", "Pending approval")
						}
						ui.Text(meta).Style(style.FontSize(10.5), style.TextColor(theme.Ink3), style.SingleLine(true))
					})
					if len(ct.ExposedBots) > 0 {
						ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(theme.SurfaceContainer)).Children(func() {
							ui.Text(fmt.Sprintf("%d Bot", len(ct.ExposedBots))).Style(style.FontSize(10), style.TextColor(theme.Ink2))
						})
					}
				})
			}
		})
	})
}

// ---------- Center View Dispatcher for IM & Contacts ----------

func (s *Shell) consoleIMCenterView() {
	rt := imRT(s)
	if rt.subrailTab == "contacts" {
		s.renderIMContactsCenterView()
		return
	}
	if strings.TrimSpace(rt.activeConvID) == "" {
		if svc := s.IMService(); svc != nil {
			if list, err := svc.ListConversations(rt.imFilter); err == nil && len(list) > 0 {
				rt.activeConvID = list[0].ID
			}
		}
	}
	if strings.TrimSpace(rt.activeConvID) == "" {
		s.renderIMEmptyWelcome()
		return
	}
	s.renderIMConversationStage(rt.activeConvID)
}

func (s *Shell) renderIMEmptyWelcome() {
	rt := imRT(s)
	ui.Column().Key("c-im-welcome").Style(
		style.Width(style.Fill), style.Height(style.Fill),
		style.Align(style.Center), style.Justify(style.Center), style.Gap(12), style.Padding(32),
	).Children(func() {
		ui.Icon(lucide.MessageCircle()).Style(style.FontSize(32), style.TextColor(theme.Ink3))
		ui.Text(s.tr("统一团队与局域网即时通信", "Unified Team & LAN Instant Messaging")).
			Style(style.FontSize(16), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("同时适配团队服务器与无服务器局域网直连：支持人与人、人与公开 Bot、人机混合群聊、实时协作卡片，以及本地 AI 秘书汇总预拟和双方助理外交交涉。",
			"Works seamlessly across Team Server and serverless LAN Direct: people, exposed Bots, mixed groups, live LanOffice/Studio cards, Whisper Secretary drafts, and Agent-to-Agent Liaison.")).
			Style(style.FontSize(12.5), style.TextColor(theme.Ink2), style.MaxWidth(480), style.TextAlign(style.Center), style.LineHeight(1.5))
		ui.Row().Style(style.Gap(10)).Children(func() {
			s.consolePrimaryBtn("c-im-go-contacts", s.tr("查看联系人", "Browse Contacts"), func() {
				rt.subrailTab = "contacts"
				s.SyncIMRuntimeHosts()
				s.invalidate()
			})
			s.consoleQuietBtn("c-im-open-lan", s.tr("开启本机局域网直连", "Enable Local LAN Direct"), func() {
				go func() {
					if _, err := s.EnsureLANIMHost(); err != nil {
						s.onMain(func() { s.consoleToast(err.Error()) })
						return
					}
					s.onMain(func() {
						s.consoleToast(s.tr("已开启本机局域网 IM 直连 (:19882)", "Enabled local LAN IM host (:19882)"))
						rt.subrailTab = "contacts"
						s.invalidate()
					})
				}()
			})
		})
	})
}

func (s *Shell) renderIMContactsCenterView() {
	svc := s.IMService()
	rt := imRT(s)
	accent := s.consoleAccent()
	var contacts []im.Contact
	if svc != nil {
		contacts, _ = svc.ListContacts()
	}
	var selected *im.Contact
	for i := range contacts {
		if contacts[i].Key == rt.activeContactKey {
			selected = &contacts[i]
			break
		}
	}
	if selected == nil && len(contacts) > 0 {
		selected = &contacts[0]
		rt.activeContactKey = selected.Key
	}

	ui.ScrollView().Key("c-im-ct-center").TrackScroll(s.imScrollFor("contacts-center")).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Padding(24, 28), style.Gap(16), style.MaxWidth(720)).Children(func() {
			// Manual LAN Direct Pairing Card
			ui.Column().Key("c-im-lan-pair-box").Style(
				style.Padding(14, 16), style.Radius(16), style.Gap(10),
				style.Background(theme.SurfaceContainer),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Icon(lucide.Network()).Style(style.FontSize(15), style.TextColor(accent.Primary))
					ui.Text(s.tr("添加局域网直连联系人（无需中心服务器）", "Add Direct LAN Contact (Serverless)")).
						Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1))
					s.consoleQuietBtn("c-im-ensure-lan-host", s.tr("开启本机直连监听", "Start Local LAN Host"), func() {
						go func() {
							st, err := s.EnsureLANIMHost()
							s.onMain(func() {
								if err != nil {
									s.consoleToast(err.Error())
								} else {
									s.consoleToast("本机局域网直连已就绪：" + st.LocalURL)
									s.invalidate()
								}
							})
						}()
					})
				})
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					s.bindInput("im:peer-url", &rt.addPeerURLDraft, nil).
						Placeholder("https://192.168.31.46:19882").
						Style(s.consoleInputStyle(), style.Grow(1))
					s.bindInput("im:peer-note", &rt.addPeerNoteDraft, nil).
						Placeholder(s.tr("备注（可选）", "Greeting note (optional)")).
						Style(s.consoleInputStyle(), style.Width(180))
					s.consolePrimaryBtn("c-im-send-knock", s.tr("发送好友申请", "Send Request"), func() {
						rawURL := strings.TrimSpace(s.strSig("im:peer-url", &rt.addPeerURLDraft).Peek())
						note := strings.TrimSpace(s.strSig("im:peer-note", &rt.addPeerNoteDraft).Peek())
						if rawURL == "" {
							s.consoleToast(s.tr("请输入对方局域网地址（如 192.168.31.46:19882）", "Enter peer LAN address"))
							return
						}
						go func() {
							cb := &ControlBridge{s: s}
							_, err := cb.IMKnock(context.Background(), control.IMKnockClientRequest{URL: rawURL, Note: note})
							s.onMain(func() {
								if err != nil {
									s.consoleToast(err.Error())
								} else {
									s.consoleToast(s.tr("已发送加密身份好友申请，等待对方通过", "Passport-signed contact request sent"))
									s.setStr("im:peer-url", &rt.addPeerURLDraft, "")
									s.invalidate()
								}
							})
						}()
					})
				})
			})

			// Selected Contact Card + Exposed Bots
			if selected != nil {
				ct := *selected
				ui.Column().Key("c-im-ct-detail").Style(
					style.Padding(18, 20), style.Radius(18), style.Gap(14),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
				).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(12)).Children(func() {
						ui.Column().Style(style.Grow(1), style.Gap(3)).Children(func() {
							ui.Text(ct.DisplayName).Style(style.FontSize(17), style.FontWeight(600), style.TextColor(theme.Ink))
							sub := ct.Route
							if ct.Handle != "" {
								sub = "@" + strings.TrimPrefix(ct.Handle, "@") + " · " + ct.Route
							}
							if ct.PersonID != "" {
								sub += " · " + apps.Shorten(ct.PersonID, 18)
							}
							ui.Text(sub).Style(style.FontSize(12), style.TextColor(theme.Ink3))
						})
						if ct.Trust == im.TrustAccepted {
							s.consolePrimaryBtn("c-im-ct-dm", s.tr("发消息", "Message"), func() {
								go func() {
									ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
									defer cancel()
									conv, err := s.IMOpenDM(ctx, ct.Key, "")
									s.onMain(func() {
										if err != nil {
											s.consoleToast(err.Error())
											return
										}
										s.selectIMConversation(conv.ID)
									})
								}()
							})
							s.consoleQuietBtn("c-im-ct-liaison", s.tr("✦ 让助理去沟通", "✦ Send Assistant"), func() {
								go func() {
									ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
									defer cancel()
									conv, err := s.IMOpenDM(ctx, ct.Key, "")
									s.onMain(func() {
										if err != nil {
											s.consoleToast(err.Error())
											return
										}
										rt.liaisonQuickOpen = true
										s.selectIMConversation(conv.ID)
									})
								}()
							})
						} else if ct.Trust == im.TrustDiscovered && ct.LANAddr != "" {
							s.consolePrimaryBtn("c-im-ct-knock", s.tr("添加联系人", "Add Contact"), func() {
								go func() {
									cb := &ControlBridge{s: s}
									_, err := cb.IMKnock(context.Background(), control.IMKnockClientRequest{URL: ct.LANAddr})
									s.onMain(func() {
										if err != nil {
											s.consoleToast(err.Error())
										} else {
											s.consoleToast(s.tr("好友申请已发出", "Contact request sent"))
											s.invalidate()
										}
									})
								}()
							})
						}
					})

					if len(ct.ExposedBots) > 0 {
						ui.Box().Style(style.Height(1), style.Background(theme.Line))
						ui.Text(s.tr("对方公开的专职 Bot（跨用户隐私隔离保护）", "Exposed Specialist Bots (Privacy-Gated)")).
							Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
						for _, eb := range ct.ExposedBots {
							eb := eb
							ui.Row().Key("c-im-eb-"+eb.BotID).Style(
								style.Padding(10, 12), style.Radius(12), style.Gap(10), style.Align(style.Center),
								style.Background(theme.SurfaceLow),
							).Children(func() {
								ui.Icon(lucide.Bot()).Style(style.FontSize(16), style.TextColor(accent.Primary))
								ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
									ui.Text(eb.Name + " (@" + eb.Handle + ")").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
									if strings.TrimSpace(eb.Role) != "" {
										ui.Text(eb.Role).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
									}
								})
								s.consoleQuietBtn("c-im-eb-chat-"+eb.BotID, s.tr("直接对话", "Chat with Bot"), func() {
									go func() {
										ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
										defer cancel()
										conv, err := s.IMOpenDM(ctx, ct.Key, eb.BotID)
										s.onMain(func() {
											if err != nil {
												s.consoleToast(err.Error())
												return
											}
											s.selectIMConversation(conv.ID)
										})
									}()
								})
							})
						}
					}
				})
			}
		})
	})
}

// ---------- Center IM Conversation Stage ----------

func (s *Shell) renderIMConversationStage(convID string) {
	svc := s.IMService()
	if svc == nil {
		return
	}
	conv, ok, _ := svc.GetConversation(convID)
	if !ok {
		s.renderIMEmptyWelcome()
		return
	}
	rt := imRT(s)
	accent := s.consoleAccent()
	title := s.imConversationDisplayTitle(conv)
	msgs, _ := svc.ListMessages(convID, im.LaneChat, "", 120)
	draft, hasDraft, _ := svc.GetWhisperDraft(convID)
	consults, _ := svc.ListLiaisonConsults()

	ui.Column().Key("c-im-stage-"+convID).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		// 1. Conversation Header
		ui.Row().Key("c-im-hd").Style(
			style.Padding(10, 18), style.Gap(10), style.Align(style.Center),
			style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line), style.NoShrink(true),
		).Children(func() {
			s.renderIMConvAvatar(conv, 28)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
					ui.Text(title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
					routeBadge := s.tr("团队服务器", "Team Server")
					if conv.HomeRoute == "lan" {
						routeBadge = s.tr("局域网直连", "LAN Direct")
					}
					ui.Box().Style(style.Padding(1, 7), style.Radius(999), style.Background(theme.SurfaceContainer)).Children(func() {
						ui.Text(routeBadge).Style(style.FontSize(10.5), style.TextColor(theme.Ink2))
					})
				})
				if conv.Kind == im.ConvGroup {
					ui.Text(fmt.Sprintf(s.tr("%d 位成员（在群聊中 @Bot 可唤醒专职 Bot 协同）", "%d members (@mention any Bot to wake it)"), len(conv.Members))).
						Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
				}
			})

			s.consoleQuietBtn("c-im-hd-collab", s.tr("+ 协作卡片", "+ Share Collab"), func() {
				rt.collabPickerOpen = !rt.collabPickerOpen
				s.invalidate()
			})
			if conv.Kind == im.ConvDM && !s.isBotDM(conv) {
				s.consoleQuietBtn("c-im-hd-liaison", s.tr("✦ 让助理去沟通", "✦ Send Assistant"), func() {
					rt.liaisonQuickOpen = !rt.liaisonQuickOpen
					s.invalidate()
				})
			}
		})

		// Optional inline Liaison Quick-Dispatch bar (type casual instruction to your assistant)
		if rt.liaisonQuickOpen {
			s.renderIMLiaisonQuickBar(conv)
		}

		// Optional Collaboration Card Picker bar (Studio artifacts & Shared Projects)
		if rt.collabPickerOpen {
			s.renderIMCollabPickerBar(conv)
		}

		// Pending Owner Liaison Consult Prompts for this conversation (or global)
		for _, cp := range consults {
			if cp.ConvID == "" || cp.ConvID == convID {
				s.renderIMOwnerConsultBanner(cp)
			}
		}

		// 2. Message Timeline (LaneChat)
		ui.ScrollView().Key("c-im-timeline-"+convID).TrackScroll(s.imScrollFor("tl:"+convID)).Style(style.Grow(1), style.MinHeight(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Padding(16, 20), style.Gap(10)).Children(func() {
				for _, m := range msgs {
					s.renderIMTimelineMessage(conv, m)
				}
			})
		})

		// 3. Local-Only Whisper Secretary Draft Bar ("✦ 仅你可见 · 预拟回复" with dashed border)
		if hasDraft && !draft.Dismissed && (strings.TrimSpace(draft.DraftReply) != "" || strings.TrimSpace(draft.Summary) != "") {
			s.renderIMWhisperDraftBar(conv, draft)
		}

		// 4. Composer (with quick @Bot mention chips in mixed groups)
		ui.Column().Key("c-im-composer").Style(
			style.Padding(10, 16, 14, 16), style.Gap(6),
			style.BorderWidth(1, 0, 0, 0), style.BorderColor(theme.Line), style.NoShrink(true),
		).Children(func() {
			// Quick @Bot mention pills in mixed groups
			var botMembers []im.Member
			for _, mem := range conv.Members {
				if mem.Kind == "bot" && mem.Handle != "" {
					botMembers = append(botMembers, mem)
				}
			}
			if len(botMembers) > 0 {
				ui.Row().Style(style.Gap(5), style.Align(style.Center), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("点击 @ 唤醒：", "Mention Bot:")).Style(style.FontSize(11), style.TextColor(theme.Ink3))
					for _, bm := range botMembers {
						bm := bm
						ui.Box().Key("c-im-at-"+bm.SeatKey()).Style(
							style.Padding(2, 8), style.Radius(999), style.Background(theme.SurfaceContainer),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).OnClick(func() {
							cur := rt.composerDrafts[convID]
							prefix := "@" + strings.TrimPrefix(bm.Handle, "@") + " "
							if !strings.Contains(cur, prefix) {
								cur = prefix + cur
							}
							rt.composerDrafts[convID] = cur
							s.setStr("im:input:"+convID, nil, cur)
							s.invalidate()
						}).Children(func() {
							ui.Text("@" + strings.TrimPrefix(bm.Handle, "@") + " (" + bm.DisplayName + ")").
								Style(style.FontSize(11), style.FontWeight(500), style.TextColor(accent.Primary))
						})
					}
				})
			}

			draftVal := rt.composerDrafts[convID]
			inSig := s.strSig("im:input:"+convID, &draftVal)
			sendNow := func() {
				txt := strings.TrimSpace(inSig.Peek())
				if txt == "" {
					return
				}
				rt.composerDrafts[convID] = ""
				inSig.Set("")
				go func(body string) {
					ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					msg, err := svc.SendMessage(ctx, convID, im.SendMessageRequest{
						Lane:       im.LaneChat,
						Kind:       im.MsgText,
						SenderKind: im.SenderPerson,
						Body:       body,
					})
					if err == nil {
						_ = svc.DismissWhisperDraft(convID)
						_ = svc.MarkRead(ctx, convID, msg.Seq)
					} else {
						s.onMain(func() { s.consoleToast(err.Error()) })
					}
				}(txt)
				s.invalidate()
			}

			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				ui.TextInput(inSig).
					Placeholder(s.tr("输入消息回车发送（所有预拟草稿仅你可见，点发送才真正发出）...", "Type a message and press Enter to send...")).
					OnChange(func() { rt.composerDrafts[convID] = inSig.Peek() }).
					OnSubmit(sendNow).
					Key("c-im-input-"+convID).
					Style(s.consoleInputStyle(), style.Grow(1), style.Height(38))
				s.consolePrimaryBtn("c-im-send-"+convID, s.tr("发送", "Send"), sendNow)
			})
		})
	})
}

func (s *Shell) renderIMTimelineMessage(conv im.Conversation, m im.Message) {
	rt := imRT(s)
	accent := s.consoleAccent()

	// Centered collapsible Diplomatic Liaison summary pill
	if m.Kind == im.MsgExchangeSummary {
		goal := m.Body
		stateLbl := s.tr("交涉中", "In progress")
		if m.Exchange != nil {
			if strings.TrimSpace(m.Exchange.Goal) != "" {
				goal = m.Exchange.Goal
			}
			switch m.Exchange.State {
			case im.ExchangeWaitingHuman:
				stateLbl = s.tr("等待主人拍板", "Awaiting owner")
			case im.ExchangeAnswered, im.ExchangeSettled:
				stateLbl = s.tr("已达成结论", "Settled")
				if strings.TrimSpace(m.Exchange.Conclusion) != "" {
					goal += " · " + apps.Shorten(m.Exchange.Conclusion, 44)
				}
			case im.ExchangeStopped:
				stateLbl = s.tr("已停止", "Stopped")
			}
		}
		ui.Row().Key("c-im-ex-pill-"+m.MsgID).Style(style.Width(style.Fill), style.Justify(style.Center)).Children(func() {
			ui.Row().Style(
				style.Padding(6, 14), style.Radius(999), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceContainer), style.BorderWidth(1), style.BorderColor(theme.Line),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(goal).OnClick(func() {
				rt.activeExchangeID = m.ExchangeID
				s.console.rightDrawerOpen = true
				s.console.rightDrawerTab = "im-exchange"
				s.invalidate()
				s.invalidateRight()
			}).Children(func() {
				ui.Icon(lucide.Sparkles()).Style(style.FontSize(12.5), style.TextColor(accent.Primary))
				ui.Text("⇄ " + apps.Shorten(goal, 64)).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink))
				ui.Box().Style(style.Padding(1, 6), style.Radius(999), style.Background(accent.Container)).Children(func() {
					ui.Text(stateLbl + " ▸").Style(style.FontSize(10), style.FontWeight(600), style.TextColor(accent.OnContainer))
				})
			})
		})
		return
	}

	isMine := s.isSelfMessage(conv, m) && m.SenderKind == im.SenderPerson
	align := style.Start
	bubbleBg := theme.SurfaceContainer
	bubbleFg := theme.Ink
	if isMine {
		align = style.End
		bubbleBg = accent.Container
		bubbleFg = accent.OnContainer
	}

	ui.Column().Key("c-im-msg-"+m.MsgID).Style(style.Width(style.Fill), style.Align(align), style.Gap(3)).Children(func() {
		// Sender attribution row
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			sender := strings.TrimSpace(m.SenderName)
			if sender == "" {
				sender = m.SenderHandle
			}
			ui.Text(sender).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(theme.Ink3))
			if m.SenderKind == im.SenderBot {
				ui.Box().Style(style.Padding(0, 5), style.Radius(4), style.Background(theme.SurfaceHigh)).Children(func() {
					ui.Text("BOT").Style(style.FontSize(9.5), style.FontWeight(700), style.TextColor(accent.Primary))
				})
			} else if m.SenderKind == im.SenderAssistant {
				ui.Box().Style(style.Padding(0, 5), style.Radius(4), style.Background(theme.SurfaceHigh)).Children(func() {
					ui.Text(s.tr("✦ 助理", "✦ Assistant")).Style(style.FontSize(9.5), style.FontWeight(600), style.TextColor(accent.Primary))
				})
			}
			if m.DeliveryState == "queued" {
				ui.Text(s.tr("离线待发", "Queued offline")).Style(style.FontSize(10), style.TextColor(theme.Ink3))
			}
		})

		// Live Collaboration Card (`MsgCollabCard`)
		if m.Kind == im.MsgCollabCard && m.Collab != nil {
			s.renderIMCollabCardBubble(m.Collab, m.Body)
			return
		}

		// Standard message bubble
		ui.Column().Style(
			style.Padding(9, 13), style.Radius(14), style.MaxWidth(520),
			style.Background(bubbleBg),
		).Children(func() {
			ui.Text(m.Body).Style(style.FontSize(13), style.TextColor(bubbleFg), style.LineHeight(1.48))
		})
	})
}

func (s *Shell) renderIMCollabCardBubble(card *im.CollabCard, caption string) {
	seed := theme.Seed(theme.SeedTeal)
	ico := lucide.FileText()
	kindLabel := s.tr("实时协作文档", "Live Document")
	switch strings.ToLower(strings.TrimSpace(card.ArtifactKind)) {
	case "sheet", "sheets":
		seed = theme.Seed(theme.SeedMoss)
		ico = lucide.Sheet()
		kindLabel = s.tr("实时协作表格", "Live Spreadsheet")
	case "slides", "ppt":
		seed = theme.Seed(theme.SeedTerracotta)
		ico = lucide.Presentation()
		kindLabel = s.tr("实时协作演示", "Live Slides")
	case "canvas", "whiteboard", "design":
		seed = theme.Seed(theme.SeedIris)
		ico = lucide.Palette()
		kindLabel = s.tr("实时协作画布", "Live Canvas")
	case "project":
		seed = theme.Seed(theme.SeedSlate)
		ico = lucide.FolderOpen()
		kindLabel = s.tr("共享项目空间", "Shared Project")
	case "readex":
		seed = theme.Seed(theme.SeedOchre)
		ico = lucide.BookOpen()
		kindLabel = "Intelligent UI"
	}

	ui.Column().Style(
		style.Width(340), style.Padding(12, 14), style.Radius(16), style.Gap(8),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
	).Children(func() {
		if strings.TrimSpace(caption) != "" {
			ui.Text(caption).Style(style.FontSize(12.5), style.TextColor(theme.Ink), style.LineHeight(1.4))
		}
		ui.Row().Style(style.Gap(10), style.Align(style.Center)).Children(func() {
			ui.Box().Style(
				style.Width(36), style.Height(36), style.Radius(10),
				style.Background(seed.Container), style.NoShrink(true),
			).Children(func() {
				ui.Icon(ico).Style(style.FontSize(17), style.TextColor(seed.OnContainer), style.Margin(style.AutoMargin))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
				ui.Text(card.Title).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
				sub := kindLabel
				if strings.TrimSpace(card.Summary) != "" {
					sub += " · " + card.Summary
				}
				ui.Text(sub).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.SingleLine(true))
			})
		})
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("c-im-open-collab-"+card.Title, s.tr("打开实时协作 ↗", "Open Live Collab ↗"), func() {
				go func() {
					if err := s.OpenIMCollabCard(card); err != nil {
						s.onMain(func() { s.consoleToast(err.Error()) })
					}
				}()
			})
		})
	})
}

func (s *Shell) renderIMWhisperDraftBar(conv im.Conversation, draft im.WhisperDraft) {
	svc := s.IMService()
	rt := imRT(s)
	accent := s.consoleAccent()

	ui.Column().Key("c-im-whisper-"+conv.ID).Style(
		style.Margin(4, 16, 4, 16), style.Padding(10, 14), style.Radius(14), style.Gap(6),
		style.Background(theme.SurfaceLowest),
		style.BorderWidth(1), style.BorderStyle(style.Dashed), style.BorderColor(accent.Primary),
		style.NoShrink(true),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Icon(lucide.Sparkles()).Style(style.FontSize(12.5), style.TextColor(accent.Primary))
			hdr := s.tr("✦ 仅你可见 · AI 秘书预拟回复", "✦ Visible only to you · Pre-drafted Reply")
			if draft.Outdated {
				hdr = s.tr("✦ 仅你可见 · 对方发来了新消息，该预拟草稿已锁定防误发", "✦ Visible only to you · Outdated (new message arrived)")
			}
			ui.Text(hdr).Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(accent.Primary), style.Grow(1))
			ui.Box().Key("c-im-wh-close-"+conv.ID).Style(
				style.Width(20), style.Height(20), style.Radius(999),
				style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
			).OnClick(func() {
				_ = svc.DismissWhisperDraft(conv.ID)
				s.invalidate()
			}).Children(func() {
				ui.Icon(lucide.X()).Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Margin(style.AutoMargin))
			})
		})
		if strings.TrimSpace(draft.Summary) != "" {
			ui.Text(s.tr("要点：", "Summary: ") + draft.Summary).Style(style.FontSize(11.5), style.TextColor(theme.Ink2))
		}
		if strings.TrimSpace(draft.DraftReply) != "" {
			ui.Text("“" + draft.DraftReply + "”").Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
		}
		ui.Row().Style(style.Gap(8), style.Justify(style.End)).Children(func() {
			if draft.Outdated {
				s.consolePrimaryBtn("c-im-wh-regen-"+conv.ID, s.tr("按最新消息重新生成", "Regenerate"), func() {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
						defer cancel()
						_, _ = svc.RunTriage(ctx, conv.ID)
					}()
				})
			} else if strings.TrimSpace(draft.DraftReply) != "" {
				s.consolePrimaryBtn("c-im-wh-send-"+conv.ID, s.tr("直接发送", "Send Now"), func() {
					go func() {
						cb := &ControlBridge{s: s}
						_, err := cb.IMSendDraft(context.Background(), control.IMDraftActionRequest{ConvID: conv.ID})
						if err != nil {
							s.onMain(func() { s.consoleToast(err.Error()) })
						}
					}()
				})
			}
			if strings.TrimSpace(draft.DraftReply) != "" {
				s.consoleQuietBtn("c-im-wh-edit-"+conv.ID, s.tr("填入输入框修改", "Edit in Composer"), func() {
					rt.composerDrafts[conv.ID] = draft.DraftReply
					s.setStr("im:input:"+conv.ID, nil, draft.DraftReply)
					_ = svc.DismissWhisperDraft(conv.ID)
					s.invalidate()
				})
			}
		})
	})
}

func (s *Shell) renderIMLiaisonQuickBar(conv im.Conversation) {
	rt := imRT(s)
	target := ""
	selfUID, selfPID, _, _ := s.selfIdentityOnHost(conv.HomeServerID)
	for _, m := range conv.Members {
		if (selfUID != "" && m.UID == selfUID) || (selfPID != "" && m.PersonID == selfPID) {
			continue
		}
		if m.PersonID != "" {
			target = m.PersonID
		} else if m.Handle != "" {
			target = "@" + strings.TrimPrefix(m.Handle, "@")
		} else {
			target = m.UID
		}
		break
	}
	ui.Column().Key("c-im-liaison-bar").Style(
		style.Padding(10, 18), style.Gap(6),
		style.Background(theme.SurfaceLow), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(s.tr("✦ 随口交代你的助理去跟对方助理交涉（自动过滤口语吐槽，得体传达诉求）：", "✦ Tell your Assistant casually what to negotiate with their Assistant:")).
			Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.bindInput("im:liaison-goal", &rt.liaisonGoalDraft, nil).
				Placeholder(s.tr("例如：周四下午评审撞期了，问问能不能改周五下午，顺便要下新接口文档", "e.g. Ask if Thursday's review can move to Friday PM & where the API doc is")).
				Style(s.consoleInputStyle(), style.Grow(1))
			s.consolePrimaryBtn("c-im-liaison-go", s.tr("派助理交涉", "Dispatch Assistant"), func() {
				goal := strings.TrimSpace(s.strSig("im:liaison-goal", &rt.liaisonGoalDraft).Peek())
				if goal == "" || target == "" {
					return
				}
				rt.liaisonQuickOpen = false
				s.setStr("im:liaison-goal", &rt.liaisonGoalDraft, "")
				go func() {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					_, err := s.IMLiaisonAsk(ctx, mainSessionID, im.LiaisonAskRequest{
						Target:    target,
						Goal:      goal,
						Questions: []string{goal},
					})
					if err != nil {
						s.onMain(func() { s.consoleToast(err.Error()) })
					}
				}()
				s.invalidate()
			})
		})
	})
}

func (s *Shell) renderIMCollabPickerBar(conv im.Conversation) {
	rt := imRT(s)
	ui.Column().Key("c-im-collab-bar").Style(
		style.Padding(10, 18), style.Gap(8),
		style.Background(theme.SurfaceLow), style.BorderWidth(0, 0, 1, 0), style.BorderColor(theme.Line),
	).Children(func() {
		ui.Text(s.tr("发送实时协作卡片到当前会话（点击即可双端同步打开）：", "Share a live LanOffice / Artifacts Studio / Project card into this chat:")).
			Style(style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			sentAny := false
			if s.isArtifactStudioEnabled() {
				for _, art := range s.ArtifactStudioServer().ListOpen() {
					art := art
					sentAny = true
					s.consoleQuietBtn("c-im-share-st-"+art.Root, "✦ "+art.Title+" ("+art.Type+")", func() {
						rt.collabPickerOpen = false
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							_, _ = s.IMShareCollab(ctx, "", conv.ID, im.CollabCard{
								ArtifactKind: art.Type,
								StudioRoot:   art.Root,
								Title:        art.Title,
								Summary:      "Artifacts Studio 实时共创",
							}, "")
						}()
						s.invalidate()
					})
				}
			}
			if s.mem != nil {
				for _, p := range s.mem.ListProjects(false) {
					p := p
					if viewsExt(s).projectScope(p) == "isolated" {
						continue
					}
					sentAny = true
					s.consoleQuietBtn("c-im-share-pr-"+p.ID, "📁 "+p.Title, func() {
						rt.collabPickerOpen = false
						go func() {
							ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
							defer cancel()
							_, _ = s.IMShareCollab(ctx, "", conv.ID, im.CollabCard{
								ArtifactKind: "project",
								ProjectID:    p.ID,
								Title:        p.Title,
								Summary:      p.Description,
							}, "")
						}()
						s.invalidate()
					})
				}
			}
			if !sentAny {
				ui.Text(s.tr("暂无可分享的工坊文档或共享项目", "No Studio artifacts or shared projects yet")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			}
		})
	})
}

func (s *Shell) renderIMOwnerConsultBanner(cp im.LiaisonConsultPrompt) {
	rt := imRT(s)
	accent := s.consoleAccent()
	ui.Column().Key("c-im-consult-"+cp.ExchangeID).Style(
		style.Margin(8, 18, 0, 18), style.Padding(12, 14), style.Radius(14), style.Gap(8),
		style.Background(accent.Container), style.NoShrink(true),
	).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("✦ 你的助理请示（回应 %s）：%s", "✦ Your Assistant asks (for %s): %s"), cp.FromName, cp.Question)).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.OnContainer))
		opts := cp.QuickOptions
		if len(opts) == 0 {
			opts = []string{"可以，按这个定", "时间不方便，改天", "稍后我亲自回他"}
		}
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			for i, opt := range opts {
				opt := opt
				s.consoleQuietBtn(fmt.Sprintf("c-im-cp-opt-%s-%d", cp.ExchangeID, i), opt, func() {
					go func() {
						_ = s.AnswerLiaisonConsult(context.Background(), cp.ExchangeID, opt)
					}()
				})
			}
		})
		ansDraft := rt.consultDrafts[cp.ExchangeID]
		sig := s.strSig("im:consult:"+cp.ExchangeID, &ansDraft)
		submitAns := func() {
			txt := strings.TrimSpace(sig.Peek())
			if txt == "" {
				return
			}
			sig.Set("")
			delete(rt.consultDrafts, cp.ExchangeID)
			go func() {
				_ = s.AnswerLiaisonConsult(context.Background(), cp.ExchangeID, txt)
			}()
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			ui.TextInput(sig).
				Placeholder(s.tr("或随口输入你的答复，助理想好措辞替你回...", "Or type a casual answer for your Assistant to phrase politely...")).
				OnChange(func() { rt.consultDrafts[cp.ExchangeID] = sig.Peek() }).
				OnSubmit(submitAns).
				Style(s.consoleInputStyle(), style.Grow(1))
			s.consolePrimaryBtn("c-im-cp-sub-"+cp.ExchangeID, s.tr("让助理回复", "Reply via Assistant"), submitAns)
		})
	})
}

// ---------- Right Drawer: Diplomatic Liaison Transcript (`im-exchange`) ----------

func (s *Shell) consoleRightDrawerIMExchange() {
	rt := imRT(s)
	svc := s.IMService()
	if svc == nil || rt.activeConvID == "" || rt.activeExchangeID == "" {
		ui.Text(s.tr("未选中交涉记录", "No Liaison exchange selected")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
		return
	}
	msgs, _ := svc.ListMessages(rt.activeConvID, im.LaneExchange, rt.activeExchangeID, 50)
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("⇄ 双方助理外交交涉全记录（透明可审计）", "⇄ Agent-to-Agent Diplomatic Liaison Transcript")).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		for _, m := range msgs {
			ui.Column().Key("c-rd-exm-"+m.MsgID).Style(
				style.Padding(10, 12), style.Radius(12), style.Gap(4),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			).Children(func() {
				ui.Text(m.SenderName).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(theme.Ink2))
				ui.Text(m.Body).Style(style.FontSize(12), style.TextColor(theme.Ink), style.LineHeight(1.45))
			})
		}
		ui.Row().Style(style.Gap(8)).Children(func() {
			s.consoleQuietBtn("c-rd-ex-takeover", s.tr("我亲自接管输入", "Take Over Manually"), func() {
				s.console.rightDrawerOpen = false
				s.invalidate()
			})
			s.consoleQuietBtn("c-rd-ex-stop", s.tr("停止本次交涉", "Stop Exchange"), func() {
				convID, exID := rt.activeConvID, rt.activeExchangeID
				go func() {
					_, _ = s.IMLiaisonReply(context.Background(), "", convID, exID, "主人已转为亲自沟通。", im.ExchangeStopped)
				}()
			})
		})
	})
}

// ---------- Modal: Create Mixed Human + Bot IM Group ----------

func (s *Shell) consoleIMNewGroupModal() {
	rt := imRT(s)
	if !rt.newGroupOpen {
		return
	}
	svc := s.IMService()
	var contacts []im.Contact
	if svc != nil {
		contacts, _ = svc.ListContacts()
	}

	ui.Box().Key("c-im-grp-modal-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(0, 0, 0, 0.36)), style.ZIndex(90),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(func() {
		rt.newGroupOpen = false
		s.invalidate()
	}).Children(func() {
		ui.Column().Key("c-im-grp-modal").Style(
			style.Width(440), style.MaxHeight(520), style.Padding(20), style.Radius(20), style.Gap(12),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.PopShadow),
		).OnClick(func() {}).Children(func() {
			ui.Text(s.tr("组建人 + Bot 混合群聊", "Create Mixed Human + Bot Group")).
				Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
			s.bindInput("im:newgrp-title", &rt.newGroupTitle, nil).
				Placeholder(s.tr("群聊名称（如：产品评审与法务协同）", "Group title")).
				Style(s.consoleInputStyle(), style.Width(style.Fill))

			ui.Text(s.tr("勾选联系人与公开专职 Bot：", "Select contacts and exposed Bots:")).
				Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.Ink2))

			ui.ScrollView().Style(style.MaxHeight(260), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Gap(4)).Children(func() {
					for _, ct := range contacts {
						ct := ct
						if ct.Trust != im.TrustAccepted {
							continue
						}
						checked := rt.newGroupMembers[ct.Key]
						ui.Row().Key("c-im-gm-"+ct.Key).Style(
							style.Padding(6, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
							style.Background(func() style.Color {
								if checked {
									return theme.SecContainer
								}
								return theme.SurfaceLow
							}()),
							style.Cursor(style.CursorPointer),
						).OnClick(func() {
							rt.newGroupMembers[ct.Key] = !checked
							s.invalidate()
						}).Children(func() {
							ui.Text(ct.DisplayName).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink), style.Grow(1))
							if checked {
								ui.Icon(lucide.Check()).Style(style.FontSize(13), style.TextColor(theme.OnSecContainer))
							}
						})
						for _, eb := range ct.ExposedBots {
							eb := eb
							bKey := ct.ServerUID + "/" + eb.BotID
							bChecked := rt.newGroupBots[bKey]
							ui.Row().Key("c-im-gb-"+bKey).Style(
								style.Margin(0, 0, 0, 16), style.Padding(5, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
								style.Background(func() style.Color {
									if bChecked {
										return theme.SecContainer
									}
									return style.Transparent
								}()),
								style.Cursor(style.CursorPointer),
							).OnClick(func() {
								rt.newGroupBots[bKey] = !bChecked
								s.invalidate()
							}).Children(func() {
								ui.Icon(lucide.Bot()).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
								ui.Text(eb.Name + " (@" + eb.Handle + ")").Style(style.FontSize(12), style.TextColor(theme.Ink), style.Grow(1))
								if bChecked {
									ui.Icon(lucide.Check()).Style(style.FontSize(12.5), style.TextColor(theme.OnSecContainer))
								}
							})
						}
					}
					// Also allow inviting our OWN exposed Bots into the mixed group!
					if s.botSvc != nil && s.botSvc.Roster != nil {
						selfUID, selfPID, selfHandle, selfName := s.selfIdentityOnHost("")
						for _, bp := range s.botSvc.Roster.List(false) {
							if !bp.IsExposedToContacts() {
								continue
							}
							bp := bp
							bKey := "self/" + bp.ID
							bChecked := rt.newGroupBots[bKey]
							_ = selfPID
							_ = selfHandle
							_ = selfName
							_ = selfUID
							ui.Row().Key("c-im-gselfb-"+bp.ID).Style(
								style.Padding(5, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
								style.Background(func() style.Color {
									if bChecked {
										return theme.SecContainer
									}
									return theme.SurfaceLow
								}()),
								style.Cursor(style.CursorPointer),
							).OnClick(func() {
								rt.newGroupBots[bKey] = !bChecked
								s.invalidate()
							}).Children(func() {
								ui.Icon(lucide.Bot()).Style(style.FontSize(12.5), style.TextColor(theme.Ink2))
								ui.Text(bp.Name + " (@" + bp.Handle + " · 我的公开 Bot)").Style(style.FontSize(12), style.TextColor(theme.Ink), style.Grow(1))
								if bChecked {
									ui.Icon(lucide.Check()).Style(style.FontSize(12.5), style.TextColor(theme.OnSecContainer))
								}
							})
						}
					}
				})
			})

			ui.Row().Style(style.Justify(style.End), style.Gap(8)).Children(func() {
				s.consoleQuietBtn("c-im-grp-cancel", s.tr("取消", "Cancel"), func() {
					rt.newGroupOpen = false
					s.invalidate()
				})
				s.consolePrimaryBtn("c-im-grp-create", s.tr("创建群聊", "Create Group"), func() {
					title := strings.TrimSpace(s.strSig("im:newgrp-title", &rt.newGroupTitle).Peek())
					if title == "" {
						s.consoleToast(s.tr("请输入群聊名称", "Enter group title"))
						return
					}
					var memberKeys []string
					for k, on := range rt.newGroupMembers {
						if on {
							memberKeys = append(memberKeys, k)
						}
					}
					var botSeats []im.Member
					selfUID, selfPID, selfHandle, selfName := s.selfIdentityOnHost("")
					for _, ct := range contacts {
						for _, eb := range ct.ExposedBots {
							if rt.newGroupBots[ct.ServerUID+"/"+eb.BotID] {
								botSeats = append(botSeats, im.Member{
									Kind:        "bot",
									UID:         ct.ServerUID,
									PersonID:    ct.PersonID,
									Handle:      eb.Handle,
									BotID:       eb.BotID,
									DisplayName: eb.Name,
									OwnerHandle: ct.Handle,
									OwnerName:   ct.DisplayName,
								})
							}
						}
					}
					if s.botSvc != nil && s.botSvc.Roster != nil {
						for _, bp := range s.botSvc.Roster.List(false) {
							if rt.newGroupBots["self/"+bp.ID] {
								botSeats = append(botSeats, im.Member{
									Kind:        "bot",
									UID:         selfUID,
									PersonID:    selfPID,
									Handle:      bp.Handle,
									BotID:       bp.ID,
									DisplayName: bp.Name,
									OwnerHandle: selfHandle,
									OwnerName:   selfName,
								})
							}
						}
					}
					rt.newGroupOpen = false
					go func() {
						cb := &ControlBridge{s: s}
						conv, err := cb.IMCreateConversation(context.Background(), im.CreateConversationRequest{
							Kind:       im.ConvGroup,
							Title:      title,
							MemberUIDs: memberKeys,
							BotSeats:   botSeats,
						})
						s.onMain(func() {
							if err != nil {
								s.consoleToast(err.Error())
								return
							}
							s.selectIMConversation(conv.ID)
						})
					}()
					s.invalidate()
				})
			})
		})
	})
}
