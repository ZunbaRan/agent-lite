package shell

import (
	"context"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/passport"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

const (
	passportKeyDisplay    = "passport:display_name"
	passportKeyHandle     = "passport:handle"
	passportKeyInviteLink = "passport:invite_link"
)

var passportSwatchPalette = []string{
	"#5B8DEF", "#3FA796", "#E5674F", "#8C7BE8", "#E0A33A", "#D9608F",
}

type passportUIState struct {
	mu            sync.Mutex
	cached        *passport.Passport
	loadedDir     string
	displayDraft  string
	handleDraft   string
	colorDraft    string
	inviteDraft   string
	pendingInvite *control.InviteLinkParams
	welcomeOpen   bool
	feedback      string
	isErr         bool
}

var (
	passportUIMu  sync.Mutex
	passportUIMap = map[*Shell]*passportUIState{}
)

func passportUI(s *Shell) *passportUIState {
	passportUIMu.Lock()
	defer passportUIMu.Unlock()
	st, ok := passportUIMap[s]
	if !ok {
		st = &passportUIState{}
		passportUIMap[s] = st
	}
	return st
}

func (s *Shell) passportDataDir() string {
	if s == nil {
		return ""
	}
	s.team.mu.Lock()
	explicit := strings.TrimSpace(s.team.dataDir)
	s.team.mu.Unlock()
	if explicit != "" {
		return explicit
	}
	if s.dir != nil {
		return strings.TrimSpace(s.dir.Path())
	}
	return ""
}

// LocalPassport returns this device's cryptographic Ed25519 Local Passport, or nil
// when the Shell runs purely in memory without a data directory.
func (s *Shell) LocalPassport() *passport.Passport {
	dir := s.passportDataDir()
	if dir == "" {
		return nil
	}
	st := passportUI(s)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cached != nil && st.loadedDir == dir {
		return st.cached
	}
	pp, err := passport.LoadOrCreate(dir)
	if err != nil {
		return nil
	}
	st.cached = pp
	st.loadedDir = dir
	return pp
}

// shellLocalMember returns the user's onboarded Local Passport identity for
// local projects, proposals, and studio annotations, falling back to OS username.
func (s *Shell) shellLocalMember() project.Member {
	if pp := s.LocalPassport(); pp != nil && pp.Onboarded {
		h := strings.TrimSpace(pp.PreferredHandle)
		if h == "" {
			h = "me"
		}
		return project.Member{
			UID:         pp.PersonID,
			Handle:      h,
			DisplayName: strings.TrimSpace(pp.DisplayName),
			Role:        project.RoleOwner,
		}
	}
	return localMember()
}

// OpenPassportWelcome opens the 3-second first-launch Local Passport card.
func (s *Shell) OpenPassportWelcome() {
	pp := s.LocalPassport()
	if pp == nil {
		return
	}
	st := passportUI(s)
	st.welcomeOpen = true
	st.colorDraft = pp.AvatarColor
	s.setStr(passportKeyDisplay, &st.displayDraft, pp.DisplayName)
	s.setStr(passportKeyHandle, &st.handleDraft, pp.PreferredHandle)
	s.invalidate()
}

// SaveLocalPassportProfile validates and saves DisplayName, @handle, and AvatarColor.
func (s *Shell) SaveLocalPassportProfile(displayName, handle, color string) (*passport.Passport, error) {
	dir := s.passportDataDir()
	if dir == "" {
		return nil, passport.ErrInvalid
	}
	pp, err := passport.SaveProfile(dir, displayName, handle, color)
	if err != nil {
		return nil, err
	}
	st := passportUI(s)
	st.mu.Lock()
	st.cached = pp
	st.loadedDir = dir
	st.mu.Unlock()
	st.colorDraft = pp.AvatarColor
	st.welcomeOpen = false
	s.setStr(passportKeyDisplay, &st.displayDraft, pp.DisplayName)
	s.setStr(passportKeyHandle, &st.handleDraft, pp.PreferredHandle)
	return pp, nil
}

// HandleInviteDeepLink parses an `agentlite://join?...` or `agentlite://project/<pid>/thing/<tid>`
// link and either navigates directly to the target project/object or opens a 1-step
// join confirmation sheet prefilled with the user's Local Passport.
func (s *Shell) HandleInviteDeepLink(rawLink string) bool {
	parsed, ok := control.ParseInviteLink(rawLink)
	if !ok {
		return false
	}
	st := passportUI(s)
	// Direct internal object link (`agentlite://project/<pid>/thing/<tid>`)
	if parsed.URL == "" && (parsed.ProjectID != "" || parsed.ThingID != "") {
		s.navigateToInviteTarget(parsed)
		return true
	}
	if pp := s.LocalPassport(); pp != nil {
		if strings.TrimSpace(st.displayDraft) == "" {
			s.setStr(passportKeyDisplay, &st.displayDraft, pp.DisplayName)
		}
		if strings.TrimSpace(st.handleDraft) == "" {
			s.setStr(passportKeyHandle, &st.handleDraft, pp.PreferredHandle)
		}
	}
	st.pendingInvite = &parsed
	st.feedback = ""
	st.isErr = false
	s.invalidate()
	return true
}

func (s *Shell) navigateToInviteTarget(p control.InviteLinkParams) {
	if p.ProjectID != "" {
		s.console.activeProjectID = p.ProjectID
		s.console.view = "projects"
	}
	if p.ThingID != "" {
		s.consoleToast(s.tr("已定位协作对象：", "Opened shared object: ") + p.ThingID)
	}
	s.invalidate()
}

func (s *Shell) renderTeamPassportCard() {
	pp := s.LocalPassport()
	if pp == nil {
		return
	}
	st := passportUI(s)
	lk := curLook()
	accent := s.consoleAccent()

	if st.displayDraft == "" && pp.DisplayName != "" {
		st.displayDraft = pp.DisplayName
	}
	if st.handleDraft == "" && pp.PreferredHandle != "" {
		st.handleDraft = pp.PreferredHandle
	}
	if st.colorDraft == "" {
		st.colorDraft = pp.AvatarColor
	}
	if st.colorDraft == "" {
		st.colorDraft = "#5B8DEF"
	}

	ui.Column().Key("team-passport-card").Style(
		style.Width(style.Fill), style.Padding(16, 18), style.Radius(lk.ROuter), style.Gap(12),
		style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(lk.TileBorder),
	).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10), style.Wrap(true)).Children(func() {
			initial := "A"
			if r := []rune(strings.TrimSpace(pp.DisplayName)); len(r) > 0 {
				initial = strings.ToUpper(string(r[0]))
			}
			ui.Box().Style(
				style.Width(34), style.Height(34), style.Radius(999),
				style.Background(style.Hex(st.colorDraft)),
				style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true),
			).Children(func() {
				ui.Text(initial).Style(style.FontSize(14), style.FontWeight(700), style.TextColor(style.Hex("#FFFFFF")))
			})
			ui.Column().Style(style.Grow(1), style.MinWidth(160), style.Gap(2)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
					ui.Text(s.tr("本地身份护照", "Local Identity Passport")).
						Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					if pp.Onboarded {
						s.consolePill("@"+pp.PreferredHandle, theme.OkBg, theme.OkFg)
					} else {
						s.consolePill(s.tr("待确认预填昵称", "Prefilled · Confirm"), accent.Container, accent.OnContainer)
					}
					s.consolePill(pp.PersonID, theme.SurfaceLow, theme.Ink3)
				})
				ui.Text(s.tr("免云端注册 · Ed25519 本机密钥签名，同时通用于局域网共享项目与独立团队服务器邀请。",
					"Zero cloud signup · Ed25519 cryptographic identity shared across LAN projects and Dedicated Servers.")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
		})

		ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.bindInput(passportKeyDisplay, &st.displayDraft, func(v string) {
				st.displayDraft = v
				if !pp.Onboarded {
					derived := passport.DeriveHandle(v)
					s.setStr(passportKeyHandle, &st.handleDraft, derived)
				}
			}).Placeholder(s.tr("显示昵称（如：小林）", "Display Name")).
				Key("passport-display-in").Style(style.Width(180), s.consoleInputStyle())

			s.bindInput(passportKeyHandle, &st.handleDraft, func(v string) { st.handleDraft = v }).
				Placeholder("@handle").
				Key("passport-handle-in").Style(style.Width(160), s.consoleInputStyle())

			ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
				for _, hexCol := range passportSwatchPalette {
					hexCol := hexCol
					selected := strings.EqualFold(st.colorDraft, hexCol)
					bw := float32(1)
					bc := lk.TileBorder
					if selected {
						bw = 2
						bc = theme.Ink
					}
					ui.Box().Key("pp-col-"+hexCol).Role(ui.RoleButton).Label(hexCol).Style(
						style.Width(20), style.Height(20), style.Radius(999),
						style.Background(style.Hex(hexCol)),
						style.BorderWidth(bw), style.BorderColor(bc),
						style.Cursor(style.CursorPointer),
					).OnClick(func() {
						st.colorDraft = hexCol
						s.invalidate()
					})
				}
			})

			s.consolePrimaryBtn("passport-save-btn", s.tr("确认身份护照", "Save Passport"), func() {
				disp := strings.TrimSpace(s.strSig(passportKeyDisplay, &st.displayDraft).Peek())
				hdl := strings.TrimSpace(s.strSig(passportKeyHandle, &st.handleDraft).Peek())
				saved, err := s.SaveLocalPassportProfile(disp, hdl, st.colorDraft)
				if err != nil {
					st.feedback = err.Error()
					st.isErr = true
				} else {
					st.feedback = s.tr("已保存身份护照：@", "Saved Local Passport: @") + saved.PreferredHandle
					st.isErr = false
				}
				s.invalidate()
			})
		})

		// 1-Click Invite Link Redemption Bar (`agentlite://join?...`)
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(func() {
			s.bindInput(passportKeyInviteLink, &st.inviteDraft, func(v string) { st.inviteDraft = v }).
				Placeholder(s.tr("粘贴局域网或团队服务器邀请链接（agentlite://join?...）一键加入", "Paste LAN or Server invite link (agentlite://join?...)")).
				Key("passport-invite-in").Style(style.Grow(1), style.MinWidth(240), s.consoleInputStyle())
			s.consoleTintedBtn("passport-redeem-link-btn", s.tr("解析并加入", "Join via Link"), func() {
				raw := strings.TrimSpace(s.strSig(passportKeyInviteLink, &st.inviteDraft).Peek())
				if !s.HandleInviteDeepLink(raw) {
					st.feedback = s.tr("无效的邀请链接格式（需为 agentlite://join?...）", "Invalid invite link (expected agentlite://join?...)")
					st.isErr = true
					s.invalidate()
				}
			})
		})

		if st.pendingInvite != nil {
			inv := *st.pendingInvite
			hostTitle := inv.ServerName
			if hostTitle == "" {
				hostTitle = inv.URL
			}
			modeTag := s.tr("独立团队服务器", "Dedicated Server")
			if inv.AsPeer {
				modeTag = s.tr("局域网同事共享宿主（不影响主服务器连接）", "LAN Peer Host (keeps primary server connected)")
			}
			ui.Column().Key("passport-invite-confirm").Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(12), style.Gap(8),
				style.Background(accent.Container.Alpha(0.35)), style.BorderWidth(1), style.BorderColor(accent.Primary.Alpha(0.35)),
			).Children(func() {
				ui.Text(s.tr("确认加入：", "Confirm joining: ") + hostTitle + " · " + modeTag).
					Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
				if inv.TLSFingerprint != "" {
					ui.Text("🔒 Pinned TLS: " + truncateRunes(inv.TLSFingerprint, 32, "…")).
						Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					s.consolePrimaryBtn("passport-confirm-join", s.tr("立即加入", "Join Now"), func() {
						disp := strings.TrimSpace(s.strSig(passportKeyDisplay, &st.displayDraft).Peek())
						hdl := strings.TrimPrefix(strings.TrimSpace(s.strSig(passportKeyHandle, &st.handleDraft).Peek()), "@")
						s.teamAct("join-link", "client", func(ctx context.Context) (func(), error) {
							dev, _ := s.teamCore()
							_, err := dev.ServerJoin(ctx, control.ServerJoinRequest{
								URL:            inv.URL,
								AlternateURLs:  inv.AlternateURLs,
								TLSFingerprint: inv.TLSFingerprint,
								AsPeer:         inv.AsPeer,
								Code:           inv.Code,
								DisplayName:    disp,
								Handle:         hdl,
							})
							if err != nil {
								return nil, err
							}
							return func() {
								st.pendingInvite = nil
								s.setStr(passportKeyInviteLink, &st.inviteDraft, "")
								st.feedback = s.tr("已成功加入：", "Joined: ") + hostTitle
								st.isErr = false
								s.navigateToInviteTarget(inv)
							}, nil
						})
					})
					s.consoleQuietBtn("passport-cancel-join", s.tr("取消", "Cancel"), func() {
						st.pendingInvite = nil
						s.invalidate()
					})
				})
			})
		}

		if st.feedback != "" {
			fg := theme.OkFg
			if st.isErr {
				fg = theme.ErrFg
			}
			ui.Text(st.feedback).Style(style.FontSize(12), style.TextColor(fg))
		}
	})
}
