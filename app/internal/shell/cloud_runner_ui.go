package shell

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/botroster"
	"agentlite/internal/control"
	"agentlite/internal/lanhub"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

const cloudFastProbeTTL = 6 * time.Second

// hasConfiguredTeamServer reports whether this device has a stored Team Server
// connection in server_client.json (whether currently reachable or offline).
func (s *Shell) hasConfiguredTeamServer() bool {
	if s == nil {
		return false
	}
	if s.team.ui.loaded {
		return s.team.ui.conn.Connected
	}
	if s.connectedDevice() != nil {
		return true
	}
	_, dir := s.teamCore()
	return control.LoadServerClient(dir).Connected()
}

// isCloudLinkUp reports whether the persistent WebSocket link to the Team Server is currently welcomed.
func (s *Shell) isCloudLinkUp() bool {
	if s == nil {
		return false
	}
	s.team.mu.Lock()
	dev := s.team.dev
	s.team.mu.Unlock()
	return dev != nil && dev.LinkConnected()
}

// activeCloudServerURL returns the active (or primary configured) Team Server URL for display.
func (s *Shell) activeCloudServerURL() string {
	if s == nil {
		return ""
	}
	if u := strings.TrimSpace(s.team.ui.conn.ActiveURL); u != "" {
		return u
	}
	if u := strings.TrimSpace(s.team.ui.conn.URL); u != "" {
		return u
	}
	_, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	if cands := cfg.CandidateURLs(); len(cands) > 0 {
		return cands[0]
	}
	return strings.TrimSpace(cfg.URL)
}

// isCloudReachable reports whether a Team Server is configured AND currently reachable
// (either via an active WebSocket link or a recent live reachability probe).
func (s *Shell) isCloudReachable() bool {
	if s == nil {
		return false
	}
	u := &s.team.ui
	if u.loaded && !u.conn.Connected {
		return false
	}
	if u.connChecked {
		return u.conn.Connected && u.conn.Reachable
	}
	return s.isCloudLinkUp()
}

// isCloudProbePending reports whether the initial fast reachability probe is still running.
func (s *Shell) isCloudProbePending() bool {
	if s == nil {
		return false
	}
	u := &s.team.ui
	if u.loaded && !u.conn.Connected {
		return false
	}
	if u.connChecked {
		return u.fastProbing
	}
	if s.isCloudLinkUp() {
		return false
	}
	return true
}

// ensureCloudReachabilityProbe triggers an immediate non-blocking <=1.5s probe
// across the primary URL and any backup / Tailscale URLs upon entering a Cloud
// Project, Cloud Session, Cloud Workbench, or Cloud Bot.
func (s *Shell) ensureCloudReachabilityProbe() {
	if s == nil {
		return
	}
	u := &s.team.ui
	if u.fastProbing || u.refreshing || u.busy != "" {
		return
	}
	if u.connChecked && time.Since(u.fastProbedAt) < cloudFastProbeTTL {
		return
	}
	s.probeCloudNow(false)
}

// probeCloudNow immediately races all configured server endpoints (primary + Tailscale/backup).
func (s *Shell) probeCloudNow(forceToast bool) {
	if s == nil {
		return
	}
	u := &s.team.ui
	if u.fastProbing {
		return
	}
	dev, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	if !cfg.Connected() {
		u.conn = control.ServerStatusResponse{
			LocalTailscaleIPs: lanhub.DetectTailscaleIPv4s(),
			AlternateURLs:     cfg.AlternateURLs,
		}
		u.connChecked = true
		u.loaded = true
		u.loadedAt = time.Now()
		u.fastProbedAt = time.Now()
		return
	}
	if !u.loaded {
		u.conn = control.ServerStatusResponse{
			Connected:         true,
			URL:               cfg.URL,
			ActiveURL:         cfg.URL,
			AlternateURLs:     cfg.AlternateURLs,
			LocalTailscaleIPs: lanhub.DetectTailscaleIPv4s(),
			ServerID:          cfg.ServerID,
			ServerName:        cfg.ServerName,
			UID:               cfg.UID,
			Handle:            cfg.Handle,
			DisplayName:       cfg.DisplayName,
			Role:              cfg.Role,
			DeviceID:          cfg.DeviceID,
		}
		u.loaded = true
	}
	if s.team.inline {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		st := dev.ProbeReachability(ctx)
		cancel()
		u.conn = st
		u.connErr = st.Error
		u.connChecked = true
		u.fastProbedAt = time.Now()
		u.loadedAt = time.Now()
		return
	}
	u.fastProbing = true
	epoch := u.epoch
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2200*time.Millisecond)
		defer cancel()
		st := dev.ProbeReachability(ctx)
		s.onMain(func() {
			u.fastProbing = false
			u.fastProbedAt = time.Now()
			if u.epoch != epoch || u.busy != "" {
				return
			}
			u.conn = st
			u.connErr = st.Error
			u.connChecked = true
			u.loaded = true
			u.loadedAt = time.Now()
			if forceToast {
				if st.Reachable {
					s.consoleToast(s.tr("云端已连通：", "Cloud connected: ") + st.ActiveURL)
				} else {
					s.consoleToast(s.tr("云端仍不可达：", "Cloud still unreachable: ") + s.activeCloudServerURL())
				}
			}
			s.invalidate()
		})
	}()
}

// isCloudSession reports whether rec executes on the Cloud Team Server.
// Note: A Team Project is a delivery container that can hold BOTH cloud
// sub-threads (HomeServer) and local sub-threads on this member's Mac, so
// runner residency is determined per session rather than per project.
func (s *Shell) isCloudSession(rec *SessionRecord) bool {
	if rec == nil {
		return false
	}
	if rec.ServerID == "" {
		if (project.TeamProjectID(rec.Project) && !s.isPrimaryServerTeamProject(rec.Project)) ||
			(project.TeamProjectID(rec.AnchorProject) && !s.isPrimaryServerTeamProject(rec.AnchorProject)) {
			return false
		}
	}
	if isSyncedRec(rec) {
		return true
	}
	if rec.Kind == "bot" && rec.BotID != "" && s != nil && s.botSvc != nil {
		if bp, ok := s.botSvc.Roster.Get(rec.BotID, true); ok && bp.IsCloudRunner() {
			return true
		}
	}
	return false
}

// checkCloudSendAllowed blocks dispatching a user message on a Cloud Runner item
// immediately when the Team Server is disconnected or unreachable, avoiding slow
// 15-second TCP dial timeouts.
func (s *Shell) checkCloudSendAllowed(isCloud bool) (bool, string) {
	if !isCloud || s == nil {
		return true, ""
	}
	if !(s.team.ui.connChecked && !s.team.ui.conn.Reachable) && s.isCloudLinkUp() {
		return true, ""
	}
	dev, dir := s.teamCore()
	cfg := control.LoadServerClient(dir)
	if !cfg.Connected() {
		return false, s.tr(
			"此项目/会话为云端运行，当前未连接团队服务器，无法进行对话。请前往「设置 → 团队与设备」连接服务器。",
			"This item runs in the cloud, and no Team Server is connected. Connect in Settings → Team & Devices.",
		)
	}
	u := &s.team.ui
	if !u.connChecked {
		// Perform one bounded 1.4s verification so the very first send never hangs for 15s.
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		st := dev.ProbeReachability(ctx)
		cancel()
		u.conn = st
		u.connErr = st.Error
		u.connChecked = true
		u.fastProbedAt = time.Now()
		u.loaded = true
		u.loadedAt = time.Now()
		if st.Reachable {
			return true, ""
		}
	}
	if u.conn.Reachable {
		return true, ""
	}
	addr := s.activeCloudServerURL()
	if len(cfg.AlternateURLs) > 0 {
		addr = fmt.Sprintf("%s (+%d 备用)", cfg.URL, len(cfg.AlternateURLs))
	}
	return false, fmt.Sprintf(
		s.tr("云端服务器网络不可达（%s），当前无法进行云端对话。请检查网络或在「设置 → 团队与设备」配置备用 / Tailscale 地址。",
			"Cloud server unreachable (%s). Cloud chat is disabled until reconnected or a backup/Tailscale URL responds."),
		addr,
	)
}

// renderCloudUnreachableBanner renders an immediate, unmistakable reachability
// alert bar at the top of any Cloud Project, Cloud Chat, Cloud Workbench, or Cloud Bot.
func (s *Shell) renderCloudUnreachableBanner(keyPrefix string) {
	if s == nil {
		return
	}
	s.ensureCloudReachabilityProbe()
	if s.isCloudReachable() {
		return
	}
	pending := s.isCloudProbePending()
	addr := s.activeCloudServerURL()
	if addr == "" {
		addr = s.tr("未配置服务器地址", "No server configured")
	}

	bg := theme.ErrBg
	fg := theme.ErrFg
	borderC := theme.ErrFg.Alpha(0.28)
	msg := fmt.Sprintf(
		s.tr("云端网络不可达（%s）· 当前无法进行云端对话，请检查网络或配置 Tailscale 备用地址",
			"Cloud server unreachable (%s) · Cloud chat is unavailable until reconnected"),
		addr,
	)
	if !s.hasConfiguredTeamServer() {
		msg = s.tr("尚未连接云端服务器 · 此云端项目/会话当前无法对话", "Not connected to a Team Server · Cloud chat is unavailable")
	} else if pending {
		bg = theme.WaitBg
		fg = theme.WaitFg
		borderC = theme.WaitFg.Alpha(0.25)
		msg = fmt.Sprintf(s.tr("正在快速检测云端服务器连通性（%s）…", "Checking cloud server reachability (%s)…"), addr)
	}

	ui.Row().Key(keyPrefix).Style(
		style.Width(style.Fill), style.Padding(8, 14), style.Radius(12),
		style.Align(style.Center), style.Gap(8), style.Wrap(true), style.NoShrink(true),
		style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
	).Children(func() {
		ui.Icon(lucide.Cloud()).Style(style.FontSize(14), style.TextColor(fg), style.NoShrink(true))
		ui.Text(msg).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg), style.Grow(1), style.MinWidth(180))
		if !pending && s.hasConfiguredTeamServer() {
			s.consoleQuietBtn(keyPrefix+"-retry", s.tr("重试连接", "Retry"), func() {
				s.probeCloudNow(true)
				s.invalidate()
			})
		}
		s.consoleQuietBtn(keyPrefix+"-cfg", s.tr("配置备用 / Tailscale 地址 →", "Configure Tailscale / Backup IP →"), func() {
			s.NavigateToConsoleSetting("team", "", s.console.view)
		})
	})
}

// renderCloudRunnerBadge renders a clean, icon-only trailing Cloud status
// indicator on any Cloud session, workbench, specialist Bot, or project:
//   - Connected & Reachable : soft sky-blue cloud icon
//   - Offline / Unreachable : muted light-gray cloud icon
// Local items render nothing at all.
func (s *Shell) renderCloudRunnerBadge(key string) {
	s.ensureCloudReachabilityProbe()
	online := s.isCloudReachable()

	var pillBg, iconFg style.Color
	tip := s.tr("云端 · 已连接", "Cloud · Connected")
	lbl := s.tr("云端（已连接）", "Cloud (connected)")
	if online {
		if theme.IsDark() {
			pillBg = style.RGBA(96, 165, 250, 0.15)
			iconFg = style.Hex("#7CC4FA")
		} else {
			pillBg = style.RGBA(37, 99, 235, 0.10)
			iconFg = style.Hex("#2563EB")
		}
		if activeURL := s.activeCloudServerURL(); activeURL != "" {
			tip = fmt.Sprintf(s.tr("云端 · 已连接 (%s)", "Cloud · Connected (%s)"), activeURL)
		}
	} else {
		pillBg = theme.SurfaceContainer
		iconFg = theme.Ink3.Alpha(0.62)
		tip = s.tr("云端 · 未连接或网络不可达", "Cloud · Offline / Unreachable")
		lbl = s.tr("云端（未连接）", "Cloud (offline)")
	}

	ui.Box().Key(key).Role(ui.RoleImage).Label(lbl).Style(
		style.Width(20), style.Height(18), style.Radius(6),
		style.NoShrink(true), style.Background(pillBg),
	).Tooltip(tip).Children(func() {
		ui.Icon(lucide.Cloud()).Style(style.FontSize(11.5), style.TextColor(iconFg), style.Margin(style.AutoMargin))
	})
}

// renderCloudRunnerPill renders the `[☁ Cloud ●]` status capsule shown above
// the composer input box on Cloud sessions, workbenches, Bots, and projects:
//   - Connected & Reachable : soft sky-blue Cloud pill + emerald online dot
//   - Offline / Unreachable : muted light-gray Cloud pill
func (s *Shell) renderCloudRunnerPill(key string) {
	s.ensureCloudReachabilityProbe()
	online := s.isCloudReachable()

	var pillBg, iconFg, textFg, dotCol style.Color
	tip := s.tr("云端 · 已连接", "Cloud · Connected")
	if online {
		if theme.IsDark() {
			pillBg = style.RGBA(96, 165, 250, 0.16)
			iconFg = style.Hex("#7CC4FA")
			textFg = style.Hex("#93C5FD")
			dotCol = style.Hex("#22C55E")
		} else {
			pillBg = style.RGBA(37, 99, 235, 0.11)
			iconFg = style.Hex("#2563EB")
			textFg = style.Hex("#1D4ED8")
			dotCol = style.Hex("#16A34A")
		}
		if activeURL := s.activeCloudServerURL(); activeURL != "" {
			tip = fmt.Sprintf(s.tr("云端 · 已连接 (%s)", "Cloud · Connected (%s)"), activeURL)
		}
	} else {
		pillBg = theme.SurfaceContainer
		iconFg = theme.Ink3
		textFg = theme.Ink3
		dotCol = theme.Ink3.Alpha(0.55)
		tip = s.tr("云端 · 未连接或网络不可达", "Cloud · Offline / Unreachable")
	}

	ui.Row().Key(key).Style(
		style.Height(18), style.Padding(0, 6), style.Radius(999),
		style.Gap(3.5), style.Align(style.Center), style.NoShrink(true),
		style.Background(pillBg),
	).Tooltip(tip).Children(func() {
		ui.Icon(lucide.Cloud()).Style(style.FontSize(10.5), style.TextColor(iconFg), style.NoShrink(true))
		ui.Text("Cloud").Style(style.FontSize(9.5), style.FontWeight(650), style.TextColor(textFg), style.SingleLine(true))
		ui.Box().Style(style.Width(4.5), style.Height(4.5), style.Radius(3), style.Background(dotCol), style.NoShrink(true))
	})
}

// renderRunnerPickerRow renders a creation-time immutable Runner selector
// (`本地 Runner` vs `云端 Runner`) for Projects, Workbenches/Sessions, and Bots.
func (s *Shell) renderRunnerPickerRow(keyPrefix, selected string, onPick func(runner string)) {
	accent := s.consoleAccent()
	if selected != botroster.RunnerCloud {
		selected = botroster.RunnerLocal
	}
	hasServer := s.hasConfiguredTeamServer()
	online := s.isCloudReachable()
	if hasServer {
		s.ensureCloudReachabilityProbe()
	}

	ui.Column().Key(keyPrefix+"-wrap").Style(style.Width(style.Fill), style.Gap(5)).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("运行环境：", "Environment:")).Style(style.FontSize(12), style.FontWeight(550), style.TextColor(theme.Ink2))

			optBtn := func(id, lbl string, ico *ui.SVG, enabled bool) {
				act := selected == id
				bg, fg, borderC := theme.SurfaceLow, theme.Ink2, theme.Line
				if act {
					bg, fg, borderC = accent.Container, accent.OnContainer, accent.Primary
				}
				if !enabled {
					fg = theme.Ink3
				}
				cursor := style.CursorPointer
				if !enabled {
					cursor = style.CursorDefault
				}
				ui.Row().Key(keyPrefix+"-"+id).Style(
					style.Height(28), style.Padding(0, 11), style.Radius(999),
					style.Align(style.Center), style.Gap(5),
					style.Background(bg), style.BorderWidth(1), style.BorderColor(borderC),
					style.Cursor(cursor),
				).Role(ui.RoleButton).Label(lbl).Children(func() {
					ui.Icon(ico).Style(style.FontSize(12), style.TextColor(fg))
					ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(fg))
				}).OnClick(func() {
					if !enabled {
						s.consoleToast(s.tr("请先在「设置 → 团队与设备」连接云端服务器", "Connect a Team Server in Settings → Team & Devices first"))
						return
					}
					onPick(id)
				})
			}

			optBtn(botroster.RunnerLocal, s.tr("本地", "Local"), lucide.Monitor(), true)
			optBtn(botroster.RunnerCloud, s.tr("云端", "Cloud"), lucide.Cloud(), hasServer)
		})

		hint := s.tr("创建后不可互转：本地项目/会话始终在本机执行；云端项目/会话在服务端沙箱运行。",
			"Fixed at creation: Local items always run on this Mac; Cloud items run on the server.")
		hintCol := theme.Ink3
		if selected == botroster.RunnerCloud && hasServer && !online && !s.isCloudProbePending() {
			hint = s.tr("⚠️ 当前云端服务器网络不可达，创建后需恢复连接才能开始对话。",
				"⚠️ Cloud server is currently unreachable; reconnect before chatting.")
			hintCol = theme.ErrFg
		} else if !hasServer {
			hint = s.tr("未连接团队服务器（仅可创建本地会话；连接后可创建云端会话）。",
				"No Team Server connected (connect one in Settings to create Cloud items).")
		}
		ui.Text(hint).Style(style.FontSize(11), style.TextColor(hintCol))
	})
}
