package shell

import (
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/botroom"
	"agentlite/internal/botroster"
	"agentlite/internal/theme"
)

// ==================== NEW BOT / NEW BOT GROUP DIALOG ====================
//
// One dialog with two tabs. Both "+" buttons of the sidebar open it, so the
// sidebar itself never moves.

func (s *Shell) botCreateOpen() bool {
	bu := botUIExt(s)
	return bu.createBotOpen || bu.createGroupOpen
}

func (s *Shell) closeBotCreateModal() {
	bu := botUIExt(s)
	bu.createBotOpen, bu.createGroupOpen = false, false
}

// openBotCreateModal opens the dialog with empty forms on one of its tabs.
func (s *Shell) openBotCreateModal(group bool) {
	s.closeConsoleOverlays()
	bu := botUIExt(s)
	s.setStr("bot:new:name", &bu.newBotName, "")
	s.setStr("bot:new:handle", &bu.newBotHandle, "")
	s.setStr("bot:new:role", &bu.newBotRole, "")
	s.setStr("bot:new:prompt", &bu.newBotPrompt, "")
	bu.newBotPrivate = false
	bu.newBotMascot, bu.newBotSeed = "", ""
	bu.newBotRunner = botroster.RunnerLocal
	s.setStr("grp:new:name", &bu.newGroupName, "")
	bu.newGroupMode = string(botroom.ModeAdmin)
	bu.newGroupMembers = map[string]bool{botroster.MainBotID: true}
	bu.botsExpanded = true
	bu.createBotOpen, bu.createGroupOpen = !group, group
	s.invalidate()
}

func (s *Shell) openCreateBotModal()      { s.openBotCreateModal(false) }
func (s *Shell) openCreateBotGroupModal() { s.openBotCreateModal(true) }

func (s *Shell) consoleBotCreateModal() {
	if s.botSvc == nil || !s.botCreateOpen() {
		return
	}
	bu := botUIExt(s)
	accent := s.consoleAccent()
	closeModal := func() {
		s.closeBotCreateModal()
		s.invalidate()
	}
	tab := 0
	if bu.createGroupOpen {
		tab = 1
	}
	ui.Box().Key("c-newbots-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(18, 20, 26, 0.40)), style.ZIndex(52),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Column().Key("c-newbots-card").Style(
			style.Width(476), style.Padding(22, 24), style.Radius(28), style.Gap(14),
			style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Line),
			style.Shadow(theme.Elev3),
		).OnClick(func() {}).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
				ui.Box().Style(style.Width(28), style.Height(28), style.Radius(8), style.Background(accent.Container), style.NoShrink(true)).Children(func() {
					ui.Icon(lucide.Bot()).Style(style.FontSize(14), style.TextColor(accent.OnContainer), style.Margin(style.AutoMargin))
				})
				ui.Text(s.tr("Bot & 群聊", "Bots & Groups")).Style(
					style.Grow(1), style.MinWidth(0), style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink),
				)
				iconBtn("c-newbots-close", s.tr("关闭弹窗", "Close modal"), iconClose, iconStyle{
					size: 28, fg: theme.Ink3, hover: theme.SurfaceHigh, iconPx: 14,
				}).OnClick(closeModal)
			})
			ui.Row().Children(func() {
				s.consoleSegmentedLabeled("c-newbots-tabs", []string{
					s.tr("新建专职 Bot", "New Specialist Bot"), s.tr("组建 Bot 群聊", "New Bot Group"),
				}, nil, tab, func(i int) {
					bu.createBotOpen, bu.createGroupOpen = i == 0, i == 1
					s.invalidate()
				})
			})
			if tab == 0 {
				s.renderCreateBotForm()
			} else {
				s.renderCreateGroupForm()
			}
		})
	})
}

// renderCreateBotForm is the first tab: a specialist Bot.
func (s *Shell) renderCreateBotForm() {
	bu := botUIExt(s)
	submit := func() {
		name := strings.TrimSpace(s.strSig("bot:new:name", &bu.newBotName).Peek())
		if name == "" {
			name = strings.TrimSpace(bu.newBotName)
		}
		if name == "" {
			s.consoleToast(s.tr("请输入专职 Bot 名称", "Bot name is required"))
			return
		}
		handle := strings.TrimSpace(s.strSig("bot:new:handle", &bu.newBotHandle).Peek())
		role := strings.TrimSpace(s.strSig("bot:new:role", &bu.newBotRole).Peek())
		prompt := strings.TrimSpace(s.strSig("bot:new:prompt", &bu.newBotPrompt).Peek())
		_, rec, err := s.CreateSpecialistBotSession(botroster.CreateBotRequest{
			Name:         name,
			Handle:       handle,
			Role:         role,
			SystemPrompt: prompt,
			Mascot:       bu.newBotMascot,
			AvatarSeed:   bu.newBotSeed,
			Runner:       bu.newBotRunner,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		bu.createBotOpen = false
		s.switchSession(rec.ID)
		s.consoleSwitchView(cViewChat)
		s.console.rightDrawerOpen = true
		s.console.rightDrawerTab = "botcfg"
		s.invalidate()
	}

	ui.Column().Key("c-create-bot-card").Style(
		style.Width(style.Fill), style.Gap(10),
	).Children(func() {
		s.bindInput("bot:new:name", &bu.newBotName, nil).
			Placeholder(s.tr("名称（如：前端架构师）", "Bot name")).
			OnSubmit(submit).Key("c-newbot-name").Label(s.tr("专职 Bot 名称", "Specialist Bot name")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))
		s.bindInput("bot:new:handle", &bu.newBotHandle, nil).
			Placeholder(s.tr("@handle（可选）", "@handle (optional)")).
			OnSubmit(submit).Key("c-newbot-handle").Label("Bot Handle").
			Style(s.consoleInputStyle(), style.Width(style.Fill))
		s.bindInput("bot:new:role", &bu.newBotRole, nil).
			Placeholder(s.tr("一句话职责定位", "One-line role summary")).
			OnSubmit(submit).Key("c-newbot-role").Label(s.tr("职责定位", "Bot role")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))
		s.renderRunnerPickerRow("c-newbot-runner", bu.newBotRunner, func(r string) {
			bu.newBotRunner = r
			s.invalidate()
		})
		s.newBotMascotField("c-newbot-mascot", true)
		ui.Row().Style(style.Gap(6), style.Justify(style.End)).Children(func() {
			s.consoleQuietBtn("c-newbot-cancel", s.tr("取消", "Cancel"), func() {
				s.closeBotCreateModal()
				s.invalidate()
			})
			s.consolePrimaryBtn("c-newbot-ok", s.tr("创建 Bot", "Create Bot"), submit)
		})
	})
}

// renderCreateGroupForm is the second tab: a room of several Bots.
func (s *Shell) renderCreateGroupForm() {
	bu := botUIExt(s)
	accent := s.consoleAccent()
	availableBots := s.botSvc.Roster.List(false) // Private bots cannot join groups!

	submit := func() {
		name := strings.TrimSpace(s.strSig("grp:new:name", &bu.newGroupName).Peek())
		if name == "" {
			name = strings.TrimSpace(bu.newGroupName)
		}
		if name == "" {
			s.consoleToast(s.tr("请输入群聊名称", "Group name is required"))
			return
		}
		var members []string
		for _, b := range availableBots {
			if bu.newGroupMembers[b.ID] {
				members = append(members, b.ID)
			}
		}
		if len(members) == 0 {
			s.consoleToast(s.tr("请至少勾选 1 位群成员", "Select at least 1 group member"))
			return
		}
		adminID := members[0]
		if slices.Contains(members, botroster.MainBotID) {
			adminID = botroster.MainBotID
		}
		_, rec, err := s.CreateBotGroupSession(botroom.CreateGroupRequest{
			Name:       name,
			Mode:       botroom.ParseRoomMode(bu.newGroupMode),
			AdminBotID: adminID,
			MemberIDs:  members,
		})
		if err != nil {
			s.consoleToast(err.Error())
			return
		}
		bu.createGroupOpen = false
		s.switchSession(rec.ID)
		s.consoleSwitchView(cViewChat)
		s.invalidate()
	}

	ui.Column().Key("c-create-grp-card").Style(
		style.Width(style.Fill), style.Gap(10),
	).Children(func() {
		s.bindInput("grp:new:name", &bu.newGroupName, nil).
			Placeholder(s.tr("群名称（如：发版评审群）", "Group name")).
			OnSubmit(submit).Key("c-newgrp-name").Label(s.tr("群聊名称", "Group name")).
			Style(s.consoleInputStyle(), style.Width(style.Fill))

		ui.Row().Style(style.Gap(4), style.Align(style.Center)).Children(func() {
			for _, m := range []string{"admin", "everyone"} {
				m := m
				sel := bu.newGroupMode == m
				bg, fg := theme.SurfaceLow, theme.Ink2
				if sel {
					bg, fg = accent.Container, accent.OnContainer
				}
				lbl := "Admin"
				if m == "everyone" {
					lbl = "Everyone"
				}
				ui.Box().Key("c-newgrp-mode-"+m).Style(
					style.Padding(3, 9), style.Radius(999), style.Background(bg),
					style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Text(lbl).Style(style.FontSize(11), style.FontWeight(600), style.TextColor(fg))
				}).OnClick(func() {
					bu.newGroupMode = m
					s.invalidate()
				})
			}
		})

		selectedCount := 0
		for _, b := range availableBots {
			if bu.newGroupMembers[b.ID] {
				selectedCount++
			}
		}
		ui.ScrollView().Key("c-newgrp-members").Style(style.Width(style.Fill), style.MaxHeight(220)).Children(func() {
			for _, b := range availableBots {
				b := b
				checked := bu.newGroupMembers[b.ID]
				ui.Row().Key("c-newgrp-mem-"+b.ID).Style(
					style.Padding(3, 6), style.Radius(8), style.Gap(6), style.Align(style.Center),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleCheckBox).Checked(checked).Label(b.Name).Children(func() {
					mark := "☐"
					if checked {
						mark = "☑"
					}
					ui.Text(mark).Style(style.FontSize(12), style.TextColor(accent.Primary))
					s.mascotAvatar(b, 20, mascotStill)
					ui.Text(b.Name + " (@" + b.Handle + ")").Style(style.FontSize(11.5), style.TextColor(theme.Ink), style.SingleLine(true))
				}).OnClick(func() {
					bu.newGroupMembers[b.ID] = !checked
					s.invalidate()
				})
			}
		})

		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Justify(style.End)).Children(func() {
			ui.Text(fmt.Sprintf(s.tr("已选 %d 位", "%d selected"), selectedCount)).Style(style.FontSize(11), style.TextColor(theme.Ink3), style.Grow(1))
			s.consoleQuietBtn("c-newgrp-cancel", s.tr("取消", "Cancel"), func() {
				s.closeBotCreateModal()
				s.invalidate()
			})
			s.consolePrimaryBtn("c-newgrp-ok", s.tr("组建群聊", "Create Group"), submit)
		})
	})
}
