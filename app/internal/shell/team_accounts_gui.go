package shell

import (
	"context"
	"errors"
	"unicode/utf8"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/theme"
)

// Settings -> Team: accounts. An admin creates accounts, changes roles,
// resets passwords and disables accounts, in Card A for the server hosted
// here and in Card B for a remote one. Everybody can set their own password.

const (
	teamKeyResetPass  = "team:reset:password"
	teamKeyOwnCurrent = "team:own:current"
	teamKeyOwnNew     = "team:own:new"

	teamMinPassword = 8 // the server checks it again
)

// teamAccountsUI is part of teamUIState: only the UI thread touches it.
type teamAccountsUI struct {
	manage     string // card + "|" + uid of the open account panel, or ""
	resetDraft string

	newUser map[string]*teamNewUserDraft // by card

	ownOpen    bool
	ownCurrent string
	ownNew     string
}

type teamNewUserDraft struct {
	open                   bool
	handle, name, password string
	role                   string
	invite                 *control.ServerInvite // of the account created last, when it has no password
	inviteFor              string
}

// forget drops what belongs to a server this card no longer shows.
func (a *teamAccountsUI) forget(card string) {
	if d := a.newUser[card]; d != nil {
		d.open, d.invite, d.inviteFor = false, nil, ""
	}
	if len(a.manage) > len(card) && a.manage[:len(card)+1] == card+"|" {
		a.manage = ""
	}
	if card == "client" {
		a.ownOpen = false
	}
}

func (s *Shell) teamNewUserDraft(card string) *teamNewUserDraft {
	a := &s.team.ui.accounts
	if a.newUser == nil {
		a.newUser = map[string]*teamNewUserDraft{}
	}
	d := a.newUser[card]
	if d == nil {
		d = &teamNewUserDraft{role: "member"}
		a.newUser[card] = d
	}
	return d
}

// teamPasswordProblem says what is wrong with a new password, or "".
func (s *Shell) teamPasswordProblem(pw string) string {
	if utf8.RuneCountInString(pw) < teamMinPassword {
		return s.tr("密码至少需要 8 个字符", "A password needs at least 8 characters")
	}
	return ""
}

// ---------- Actions ----------

// teamAdminOps are the account operations of one card's server.
type teamAdminOps struct {
	create   func(req control.ServerUserCreateRequest) (control.ServerUserCreateResponse, error)
	update   func(uid string, patch control.ServerUserPatch) error
	password func(uid, password string) error
}

func (s *Shell) teamAdmin(ctx context.Context, card string) (teamAdminOps, error) {
	dev, host, dir := s.teamCore()
	if card != "host" {
		return teamAdminOps{
			create: func(req control.ServerUserCreateRequest) (control.ServerUserCreateResponse, error) {
				res, err := dev.ServerCreateUser(ctx, req)
				if err == nil && res.Invite != nil {
					cfg := control.LoadServerClient(dir)
					res.Invite.JoinCommand = teamJoinCommand(s.teamShareURL(cfg.URL, cfg.ServerID), res.Invite.Code)
				}
				return res, err
			},
			update: func(uid string, patch control.ServerUserPatch) error {
				_, err := dev.ServerUpdateUser(ctx, uid, patch)
				return err
			},
			password: func(uid, password string) error {
				_, err := dev.ServerSetPassword(ctx, control.ServerPasswordRequest{User: uid, New: password})
				return err
			},
		}, nil
	}
	srv := host.Server()
	if srv == nil {
		return teamAdminOps{}, errors.New(s.tr("团队服务端未运行", "The team server is not running"))
	}
	return teamAdminOps{
		create: func(req control.ServerUserCreateRequest) (control.ServerUserCreateResponse, error) {
			res, err := srv.CreateUser(req)
			if err == nil && res.Invite != nil {
				res.Invite.JoinCommand = teamJoinCommand(srv.PrimaryURL(), res.Invite.Code)
			}
			return res, err
		},
		update: func(uid string, patch control.ServerUserPatch) error {
			_, err := srv.UpdateUser(uid, patch)
			return err
		},
		password: func(uid, password string) error {
			// This Mac stays signed in when its own user's password is reset.
			_, err := srv.SetPassword(uid, password, control.LoadServerClient(dir).DeviceID)
			return err
		},
	}, nil
}

func (s *Shell) teamToggleManage(card, uid string) {
	a := &s.team.ui.accounts
	id := card + "|" + uid
	if a.manage == id {
		id = ""
	}
	a.manage = id
	s.setStr(teamKeyResetPass, &a.resetDraft, "")
	s.invalidate()
}

func (s *Shell) teamActCreateUser(card string) {
	d := s.teamNewUserDraft(card)
	key := "team:new:" + card
	req := control.ServerUserCreateRequest{
		Handle:      s.teamDraft(key+":handle", &d.handle),
		DisplayName: s.teamDraft(key+":name", &d.name),
		Role:        d.role,
		Password:    s.strSig(key+":password", &d.password).Peek(),
	}
	if req.Handle == "" {
		s.teamFail(card, s.tr("请填写 @handle", "Enter a @handle"))
		return
	}
	if msg := s.teamPasswordProblem(req.Password); req.Password != "" && msg != "" {
		s.teamFail(card, msg)
		return
	}
	s.teamAct("create-user-"+card, card, func(ctx context.Context) (func(), error) {
		ops, err := s.teamAdmin(ctx, card)
		if err != nil {
			return nil, err
		}
		res, err := ops.create(req)
		if err != nil {
			return nil, err
		}
		return func() {
			s.setStr(key+":handle", &d.handle, "")
			s.setStr(key+":name", &d.name, "")
			s.setStr(key+":password", &d.password, "")
			d.open, d.role = false, "member"
			d.invite, d.inviteFor = res.Invite, res.User.Handle
			s.viewsSetNotice(s.tr("已创建账号 @", "Created @") + res.User.Handle)
		}, nil
	})
}

func (s *Shell) teamActUpdateUser(card, uid string, patch control.ServerUserPatch, notice string) {
	s.teamAct("update-user", card, func(ctx context.Context) (func(), error) {
		ops, err := s.teamAdmin(ctx, card)
		if err != nil {
			return nil, err
		}
		if err := ops.update(uid, patch); err != nil {
			return nil, err
		}
		return func() { s.viewsSetNotice(notice) }, nil
	})
}

func (s *Shell) teamActResetPassword(card string, usr control.ServerUser) {
	a := &s.team.ui.accounts
	pw := s.strSig(teamKeyResetPass, &a.resetDraft).Peek()
	if msg := s.teamPasswordProblem(pw); msg != "" {
		s.teamFail(card, msg)
		return
	}
	s.teamAct("reset-password", card, func(ctx context.Context) (func(), error) {
		ops, err := s.teamAdmin(ctx, card)
		if err != nil {
			return nil, err
		}
		if err := ops.password(usr.UID, pw); err != nil {
			return nil, err
		}
		return func() {
			s.setStr(teamKeyResetPass, &a.resetDraft, "")
			a.manage = ""
			s.viewsSetNotice(s.tr("已重置密码：@", "Password reset: @") + usr.Handle)
		}, nil
	})
}

func (s *Shell) teamActOwnPassword(hasPassword bool) {
	a := &s.team.ui.accounts
	req := control.ServerPasswordRequest{
		Current: s.strSig(teamKeyOwnCurrent, &a.ownCurrent).Peek(),
		New:     s.strSig(teamKeyOwnNew, &a.ownNew).Peek(),
	}
	if hasPassword && req.Current == "" {
		s.teamFail("client", s.tr("请填写当前密码", "Enter the current password"))
		return
	}
	if msg := s.teamPasswordProblem(req.New); msg != "" {
		s.teamFail("client", msg)
		return
	}
	s.teamAct("own-password", "client", func(ctx context.Context) (func(), error) {
		dev, _, _ := s.teamCore()
		if _, err := dev.ServerSetPassword(ctx, req); err != nil {
			return nil, err
		}
		return func() {
			s.setStr(teamKeyOwnCurrent, &a.ownCurrent, "")
			s.setStr(teamKeyOwnNew, &a.ownNew, "")
			a.ownOpen = false
			s.viewsSetNotice(s.tr("登录密码已保存", "Password saved"))
		}, nil
	})
}

// ---------- Rendering ----------

func (s *Shell) teamPasswordRow(key, label, placeholder string, ptr *string, submit func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
		ui.Text(label).Style(style.Width(92), style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink2), style.NoShrink(true))
		s.bindInput(key, ptr, nil).
			Password(true).Placeholder(placeholder).
			OnSubmit(submit).Key("in-" + key).Label(label).
			Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
	})
}

// teamPlainHTTPNote warns before a password is typed for a server that is
// reached without encryption.
func (s *Shell) teamPlainHTTPNote(url string) {
	if !control.PlainRemoteURL(url) {
		return
	}
	ui.Text(s.tr("该地址使用未加密的 http，密码会明文经过网络；请只在可信的局域网内使用。", "This address uses plain http: the password crosses the network unencrypted. Use it only on a LAN you trust.")).
		Style(style.FontSize(12), style.TextColor(theme.WaitFg))
}

func (s *Shell) teamRoleSegment(key, role string, onSelect func(role string)) {
	roles := []string{"member", "admin"}
	active := 0
	if role == "admin" {
		active = 1
	}
	s.consoleSegmentedLabeled(key,
		[]string{s.tr("成员", "Member"), s.tr("管理员", "Admin")},
		[]string{s.tr("角色：成员", "Role: member"), s.tr("角色：管理员", "Role: admin")},
		active, func(i int) { onSelect(roles[i]) })
}

// renderTeamNewUser renders the button and the form that create an account.
func (s *Shell) renderTeamNewUser(card string) {
	d := s.teamNewUserDraft(card)
	key := "team:new:" + card
	if !d.open {
		ui.Row().Key(key + "-row").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			s.consoleQuietBtn(key+"-open", s.tr("新建账号", "New Account"), func() {
				d.open = true
				d.invite, d.inviteFor = nil, ""
				s.invalidate()
			})
		})
		if d.invite != nil {
			s.teamInviteBox(key+"-invite", s.tr("首次登录码 · @", "First sign-in code · @")+d.inviteFor, d.invite)
		}
		return
	}
	submit := func() { s.teamActCreateUser(card) }
	ui.Column().Key(key+"-form").Style(
		style.Width(style.Fill), style.Gap(8), style.Padding(12), style.Radius(10), style.Background(theme.Paper2),
	).Children(func() {
		s.teamFieldRow(key+":handle", s.tr("账号", "Account"), s.tr("@handle（小写字母、数字、下划线）", "@handle (a-z, 0-9, _)"), &d.handle, submit)
		s.teamFieldRow(key+":name", s.tr("昵称", "Name"), s.tr("留空使用 @handle", "Empty: the @handle"), &d.name, submit)
		s.teamPasswordRow(key+":password", s.tr("初始密码", "Password"), s.tr("至少 8 位；留空则生成一次性登录码", "8+ characters; empty: a single-use sign-in code"), &d.password, submit)
		ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.teamRoleSegment(key+"-role", d.role, func(role string) {
				d.role = role
				s.invalidate()
			})
			ui.Spacer()
			s.consoleCardGhostBtn(key+"-cancel", s.tr("取消", "Cancel"), func() {
				d.open = false
				s.setStr(key+":password", &d.password, "")
				s.invalidate()
			})
			s.consoleQuietBtn(key+"-create", s.teamBusyLabel("create-user-"+card, s.tr("创建账号", "Create Account")), submit)
		})
	})
}

// renderTeamAccountPanel renders the admin controls of one account. An admin
// cannot change their own role or status here: that could lock them out.
func (s *Shell) renderTeamAccountPanel(key, card string, usr control.ServerUser, self bool) {
	a := &s.team.ui.accounts
	reset := func() { s.teamActResetPassword(card, usr) }
	ui.Column().Key(key).Style(
		style.Width(style.Fill), style.Gap(8), style.Padding(12), style.Radius(10), style.Background(theme.Paper2),
	).Children(func() {
		if !self {
			ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
				s.teamRoleSegment(key+"-role", usr.Role, func(role string) {
					s.teamActUpdateUser(card, usr.UID, control.ServerUserPatch{Role: &role}, s.tr("已更改角色：@", "Role changed: @")+usr.Handle)
				})
				ui.Spacer()
				if usr.Status == "disabled" {
					status := "active"
					s.consoleCardQuietBtn(key+"-enable", s.tr("启用账号", "Enable Account"), func() {
						s.teamActUpdateUser(card, usr.UID, control.ServerUserPatch{Status: &status}, s.tr("已启用 @", "Enabled @")+usr.Handle)
					})
				} else {
					status := "disabled"
					s.consoleCardMutedGhostBtn(key+"-disable", s.tr("停用账号", "Disable Account"), true, func() {
						s.teamActUpdateUser(card, usr.UID, control.ServerUserPatch{Status: &status}, s.tr("已停用 @", "Disabled @")+usr.Handle)
					})
				}
			})
		}
		s.teamPasswordRow(teamKeyResetPass, s.tr("新密码", "New password"), s.tr("至少 8 位", "8+ characters"), &a.resetDraft, reset)
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text(s.tr("重置后，该账号的其他设备都需要重新登录。", "After a reset the account's other devices have to sign in again.")).
				Style(style.FontSize(11.5), style.TextColor(theme.Ink3), style.Grow(1), style.MinWidth(0))
			s.consoleCardQuietBtn(key+"-reset", s.teamBusyLabel("reset-password", s.tr("重置密码", "Reset Password")), reset)
		})
	})
}

// renderTeamOwnPassword lets the signed-in user set or change their password.
func (s *Shell) renderTeamOwnPassword(hasPassword bool) {
	a := &s.team.ui.accounts
	label := s.tr("设置登录密码", "Set Password")
	if hasPassword {
		label = s.tr("修改登录密码", "Change Password")
	}
	if !a.ownOpen {
		ui.Row().Key("team-own-pass").Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.consoleCardQuietBtn("team-own-pass-open", label, func() {
				a.ownOpen = true
				s.invalidate()
			})
			if !hasPassword {
				ui.Text(s.tr("设置后，可在其他设备上用 @handle 和密码登录。", "With a password you can sign in on your other devices.")).Style(style.FontSize(12), style.TextColor(theme.Ink3))
			}
		})
		return
	}
	submit := func() { s.teamActOwnPassword(hasPassword) }
	ui.Column().Key("team-own-pass-form").Style(
		style.Width(style.Fill), style.Gap(8), style.Padding(12), style.Radius(10), style.Background(theme.Paper2),
	).Children(func() {
		if hasPassword {
			s.teamPasswordRow(teamKeyOwnCurrent, s.tr("当前密码", "Current"), "", &a.ownCurrent, submit)
		}
		s.teamPasswordRow(teamKeyOwnNew, s.tr("新密码", "New password"), s.tr("至少 8 位", "8+ characters"), &a.ownNew, submit)
		s.teamPlainHTTPNote(s.team.ui.conn.URL)
		ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Spacer()
			s.consoleCardGhostBtn("team-own-pass-cancel", s.tr("取消", "Cancel"), func() {
				a.ownOpen = false
				s.setStr(teamKeyOwnCurrent, &a.ownCurrent, "")
				s.setStr(teamKeyOwnNew, &a.ownNew, "")
				s.invalidate()
			})
			s.consoleQuietBtn("team-own-pass-save", s.teamBusyLabel("own-password", s.tr("保存密码", "Save Password")), submit)
		})
	})
}
