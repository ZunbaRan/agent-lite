package shell

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/oneo-me/onevra/source/icons/lucide"

	"agentlite/internal/apps"
	"agentlite/internal/mcpserver"
	"agentlite/internal/memory"
	"agentlite/internal/project"
	"agentlite/internal/theme"
)

// ==================== CLAUDE PROJECT COCKPIT & SETTINGS UI ====================
//
// Faithful Quiet M3E Bright implementation of Anthropic's 2026 Claude Projects:
//   - Left Pane : Persistent Project Main Chat (The Orchestrator / Coordinator)
//                 with starter chips, /btw & /fork, local folder chooser pill,
//                 and live clickable "需要你拍板 (Needs you)" thread rollups.
//   - Right Pane: Multi-tab workspace (线程 Threads | 上下文 Context | 定时 Scheduled | 视图 Views)
//                 with Waiting on you / Working / Idle buckets, ☁️ Cloud vs 💻 Local badges,
//                 1-click Resolve / Snooze, and in-place Sub-Thread Drill-Down inspector.
//   - Settings  : 4-section Project Settings modal (General, Notifications, Memory, Environment).

type claudeProjUIState struct {
	rightTab        string // "threads" | "context" | "scheduled" | "views"
	openThreadID    string // non-empty -> right pane drills into this sub-thread
	showResolved    bool
	threadSearch    string
	newThreadOpen   bool
	newThreadTitle  string
	newThreadPrompt string
	newThreadTarget string // "auto" | "cloud" | "local"
	newThreadDir    string

	coordDrafts    map[string]string
	coordBtwMode   map[string]bool // project -> the next message becomes a thread
	coordModelOpen bool            // the Coordinator's model & thinking options
	subDrafts      map[string]string
	localDirOpen   bool
	localDirDraft  string

	// Persistent focus & scroll states (NEVER recreated on s.invalidate()!)
	coordFocusSig *ui.Signal[bool]
	subFocusSig   *ui.Signal[bool]
	coordInput    cockpitInput
	subInput      cockpitInput
	coordScroll   *ui.ScrollState
	subScroll     *ui.ScrollState
	lastCoordProj string
	lastSubSess   string

	// Context tab drafts
	ctxLoadedProj string
	ctxInstrDraft string
	ctxMemDraft   string
	ctxMemQuick   string
	ctxMemEditing bool

	// Scheduled tab drafts
	schedNewOpen bool
	schedTitle   string
	schedSpec    string
	schedPrompt  string

	// Project Settings modal
	settingsOpen    bool
	settingsTab     string // "general" | "notifications" | "memory" | "environment"
	settingsLoaded  string
	setGoalDraft    string
	setInstrDraft   string
	setEnvNameDraft string
	setRepoURL      string
	setRepoBranch   string
	setRepoLocal    string
	setTrustedDir   string
	setDomainsDraft string
	setSetupScript  string
	setDotEnvDraft  string
	setFeedback     string
}

var (
	cpUIMu  sync.Mutex
	cpUIMap = map[*Shell]*claudeProjUIState{}
)

func cpUI(s *Shell) *claudeProjUIState {
	cpUIMu.Lock()
	defer cpUIMu.Unlock()
	if st, ok := cpUIMap[s]; ok {
		return st
	}
	st := &claudeProjUIState{
		rightTab:        "threads",
		newThreadTarget: ProjTargetAuto,
		settingsTab:     "general",
		coordDrafts:     map[string]string{},
		coordBtwMode:    map[string]bool{},
		subDrafts:       map[string]string{},
		coordFocusSig:   ui.NewSignal(false),
		subFocusSig:     ui.NewSignal(false),
		coordScroll:     ui.NewScrollState(),
		subScroll:       ui.NewScrollState(),
	}
	cpUIMap[s] = st
	return st
}

func (s *Shell) openClaudeProjectSettings(p memory.ProjectMeta) {
	st := cpUI(s)
	cfg := s.GetClaudeProjectConfig(p.ID)
	rules := ""
	if s.mem != nil {
		rules = strings.TrimSpace(s.mem.ReadProjectRules(p.ID))
	}
	st.settingsOpen = true
	if st.settingsTab == "" {
		st.settingsTab = "general"
	}
	st.settingsLoaded = p.ID
	st.setFeedback = ""
	s.setStr("cp:set:goal", &st.setGoalDraft, cfg.InitialGoal)
	s.setStr("cp:set:instr", &st.setInstrDraft, rules)
	s.setStr("cp:set:envname", &st.setEnvNameDraft, cfg.Environment.Name)
	s.setStr("cp:set:domains", &st.setDomainsDraft, strings.Join(cfg.Environment.AllowedDomains, "\n"))
	s.setStr("cp:set:setup", &st.setSetupScript, cfg.Environment.SetupScript)
	s.setStr("cp:set:dotenv", &st.setDotEnvDraft, s.FormatProjectEnvVarsDotEnv(p.ID))
	s.setStr("cp:ctx:mem", &st.ctxMemDraft, s.ReadProjectAutoMemory(p.ID))
	s.invalidate()
}

// consoleClaudeProjectCockpit renders the full-height dual-pane Claude Project
// Orchestrator cockpit inside Mode 3 Console.
func (s *Shell) consoleClaudeProjectCockpit(p memory.ProjectMeta, dm consoleDomainModule, rc moduleRenderCtx) {
	accent := s.consoleAccent()
	ve := viewsExt(s)
	st := cpUI(s)
	cfg := s.GetClaudeProjectConfig(p.ID)
	coordRec := s.EnsureProjectCoordinatorSession(p.ID)

	if st.lastCoordProj != p.ID {
		st.lastCoordProj = p.ID
		st.openThreadID = ""
		st.localDirOpen = false
		st.coordScroll.ScrollTo(0, math.MaxFloat32)
	}

	threadsList, _ := s.ListProjectThreads(context.Background(), "", p.ID, true)
	waitingCnt := len(threadsList.Waiting)
	workingCnt := len(threadsList.Working)
	idleCnt := len(threadsList.Idle)
	activeThreadTotal := waitingCnt + workingCnt + idleCnt

	sc := ve.projectScope(p)
	glyph, _, projSeed := s.resolveProjectIdentity(p)
	if sc == "isolated" {
		glyph = "密"
	}

	s.consoleModalRoot("cp-cockpit", ui.Column().Key("cp-cockpit-"+p.ID).Style(
		style.Width(style.Fill), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.Surface), modalHostStyle(),
	), func() {
		// 1. Compact Top Cockpit Header Bar (48px)
		ui.Row().Key("cp-top-bar").Style(
			style.Height(48), style.Width(style.Fill), style.Padding(0, 16),
			style.Align(style.Center), style.Gap(10), style.NoShrink(true),
			style.Background(theme.Surface),
		).Children(func() {
			s.consoleQuietBtn("cp-back", s.tr("← 项目", "← Projects"), func() {
				st.settingsOpen = false
				st.openThreadID = ""
				s.consoleSwitchView(cViewProjects)
			})
			s.consoleMonogramGlyph(glyph, projSeed)
			ui.Text(p.Title).Style(
				style.FontSize(14.5), style.FontWeight(600), style.TextColor(theme.Ink),
				style.SingleLine(true),
			)

			// Where this project lives and runs (Primary Team Server vs LAN Peer vs Local)
			s.renderProjectOriginBadge(p, sc)

			if waitingCnt > 0 {
				s.consolePill(fmt.Sprintf(s.tr("● %d 项待你拍板", "● %d waiting"), waitingCnt), theme.WaitBg, theme.WaitFg)
			}
			if workingCnt > 0 {
				s.consolePill(fmt.Sprintf(s.tr("◌ %d 运行中", "◌ %d working"), workingCnt), theme.RunBg, theme.RunFg)
			}

			ui.Spacer()

			// Mode switcher preserving 1-click access to classic Overview / Collab / Files / Rules
			tabIDs := []string{"cockpit", "business", "collab", "files", "rules"}
			s.consoleSegmented("pd-tabs", []string{
				s.tr("指挥舱", "Cockpit"),
				s.tr("概览", "Overview"),
				s.tr("会话", "Threads"),
				s.tr("文件", "Files"),
				s.tr("规则", "Rules"),
			}, 0, func(i int) {
				s.console.projectDetailTab = tabIDs[i]
				s.invalidate()
			})

			s.renderProjectLANShareButton(p, sc)
			s.consoleQuietBtn("cp-open-wb", s.tr("独立工作台 ↗", "Workbench ↗"), func() {
				s.StartWorkbenchSessionForProject(p.Title, p.ID)
			})
			iconBtn("cp-settings-btn", s.tr("项目设置", "Project Settings"), lucide.Settings(), iconStyle{
				size: 30, fg: theme.Ink2, hover: theme.SurfaceHigh, iconPx: 15,
				on: theme.SecContainer, onFg: theme.OnSecContainer, isOn: st.settingsOpen,
			}).OnClick(func() {
				if st.settingsOpen {
					st.settingsOpen = false
					s.invalidate()
				} else {
					s.openClaudeProjectSettings(p)
				}
			})
		})

		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Immediate Cloud Server Reachability Probe & Offline Alert Banner (for primary cloud server projects)
		if s.isPrimaryServerTeamProject(p.ID) {
			s.ensureCloudReachabilityProbe()
			if !s.isCloudReachable() {
				ui.Box().Key("cp-offline-wrap").Style(
					style.Width(style.Fill), style.Padding(8, 16), style.NoShrink(true),
					style.Background(theme.Surface),
				).Children(func() {
					s.renderCloudUnreachableBanner("cp-offline-" + p.ID)
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))
			}
		}

		if note := strings.TrimSpace(ve.notice); note != "" && (ve.noticeView == "" || ve.noticeView == s.console.view) {
			ui.Row().Key("cp-notice").Style(
				style.Padding(7, 16), style.Background(accent.Container), style.Align(style.Center), style.Gap(8), style.NoShrink(true),
			).Children(func() {
				ui.Text(note).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(accent.OnContainer), style.Grow(1))
			})
		}

		// 2. Dual-Pane Split Workspace: Left Main Chat (52%) | Right Threads/Context/Views (48%)
		ui.Row().Key("cp-split").Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		).Children(func() {
			// LEFT PANE: Main Chat (The Orchestrator)
			s.renderClaudeProjectMainChatPane(p, cfg, coordRec, threadsList)

			// 1px vertical divider
			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))

			// RIGHT PANE: Threads | Context | Scheduled | Custom Views
			s.renderClaudeProjectRightPane(p, dm, cfg, threadsList, activeThreadTotal)
		})

		// 3. Project Settings & Ad-Hoc LAN Share Modal Overlays
		if st.settingsOpen {
			s.renderClaudeProjectSettingsModal(p, cfg)
		}
		s.renderProjectLANShareModal(p)
	})
}

// ==================== LEFT PANE: MAIN CHAT (THE ORCHESTRATOR) ====================

func (s *Shell) renderClaudeProjectMainChatPane(
	p memory.ProjectMeta,
	cfg ClaudeProjectConfig,
	coordRec *SessionRecord,
	threadsList mcpserver.ProjectThreadListResult,
) {
	accent := s.consoleAccent()
	st := cpUI(s)
	team := project.TeamProjectID(p.ID)
	coordID := cfg.CoordinatorSessionID
	if coordRec != nil {
		coordID = coordRec.ID
	}
	msgs := s.sessionMsgsLocked(coordID)
	running := s.isSessionRunningLocked(coordID)

	effModel, effThink := s.wbEffectiveModelThinking(coordRec)

	ui.Column().Key("cp-left-main").Style(
		style.Grow(11), style.MinWidth(340), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.Surface), style.Position(style.Relative),
	).Children(func() {
		// Sub-header: Main Chat title + Coordinator model badge + quick "+ 新子线程"
		ui.Row().Key("cp-main-hdr").Style(
			style.Height(38), style.Padding(0, 18), style.Align(style.Center), style.Gap(8), style.NoShrink(true),
		).Children(func() {
			// In a Team Project every member talks to a Lead of their own.
			hdr := s.tr("主控对话 · Main Chat", "Main Chat · Coordinator")
			if team {
				hdr = s.tr("我的主控 · My Lead", "My Lead")
			}
			ui.Text(hdr).Style(
				style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink2),
			)
			s.coordinatorModelChip(effModel, effThink)
			ui.Spacer()
			s.consoleQuietBtn("cp-quick-spawn", s.tr("+ 派发子线程", "+ New Thread"), func() {
				st.rightTab = "threads"
				st.openThreadID = ""
				st.newThreadOpen = true
				s.invalidate()
			})
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Conversation ScrollView
		sv := ui.ScrollView().Key("cp-coord-sv-"+coordID).TrackScroll(st.coordScroll).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		var inner ui.Element
		sv.Children(func() {
			inner = ui.Column().Style(
				style.Width(style.Fill), style.MaxWidth(720), style.Margin(0, style.AutoMargin),
				style.Padding(18, 20, 24, 20), style.Gap(16),
			)
			inner.Children(func() {
				if len(msgs) == 0 {
					s.renderClaudeProjectMainEmptyState(p, cfg)
				} else {
					for i, m := range msgs {
						if m == nil || m.role == roleStep {
							continue
						}
						if m.role == roleAgent && m.provisional && m.done {
							continue
						}
						s.renderClaudeProjectMessageItem(fmt.Sprintf("cpm-%d-%d", m.id, i), m)
					}
				}

				if running {
					ui.Row().Key("cp-coord-running").Style(style.Gap(8), style.Align(style.Center), style.Padding(4, 2)).Children(func() {
						theme.Mark(4.5, true, ui.Current().Now())
						ui.Text(s.tr("主控正在拆解与协调…", "Coordinator is orchestrating…")).Style(
							style.Font(mono), style.FontSize(12), style.TextColor(theme.Ink3),
						)
					})
				}

				// Proactive "Needs you" (需要你拍板) card right inside Main Chat (Claude Projects 07:05!)
				if len(threadsList.Waiting) > 0 {
					s.renderClaudeProjectNeedsYouCard(p.ID, threadsList.Waiting)
				}
			})
		})

		svSz := sv.Size()
		inSz := inner.Size()
		msgCnt := len(msgs)
		ui.Effect(func() {
			sh := svSz.Get().Height
			ih := inSz.Get().Height
			if sh > 0 && ih > sh && (msgCnt > 0 || running) {
				st.coordScroll.ScrollTo(0, math.MaxFloat32)
			}
		})

		// Local folder chooser: a dialog over the cockpit, the chat does not move.
		if st.localDirOpen && !team {
			closeLocalDir := func() {
				st.localDirOpen = false
				s.invalidate()
			}
			s.consoleModalDialog("cp-localdir-bar", s.tr("绑定本地工作目录", "Bind a Local Folder"),
				s.tr("选择此项目可直接访问的本地工作目录（无需每次重复确认）。", "Choose a local folder this project can use without asking."),
				460, closeLocalDir, func() {
					applyFolder := func() {
						dir := strings.TrimSpace(s.strSig("cp:localdir", &st.localDirDraft).Peek())
						if dir != "" {
							exp := expandHomeTilde(dir)
							if fi, err := os.Stat(exp); err != nil || !fi.IsDir() {
								s.viewsSetNotice(s.tr("目录不存在：", "Folder not found: ") + dir)
								return
							}
							_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
								c.ActiveLocalFolder = exp
								if !slices.Contains(c.Environment.TrustedFolders, exp) {
									c.Environment.TrustedFolders = append(c.Environment.TrustedFolders, exp)
								}
							})
						} else {
							_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
								c.ActiveLocalFolder = ""
							})
						}
						st.localDirOpen = false
						s.invalidate()
					}
					s.bindInput("cp:localdir", &st.localDirDraft, nil).
						Placeholder(s.tr("例如 ~/Downloads 或 ~/Documents/my-repo（留空清除）", "e.g. ~/Downloads or ~/code/repo")).
						OnSubmit(applyFolder).Key("cp-localdir-in").Style(style.Width(style.Fill), s.consoleInputStyle())
					modalFooter(func() {
						s.consoleQuietBtn("cp-localdir-cancel", s.tr("取消", "Cancel"), closeLocalDir)
						s.consolePrimaryBtn("cp-localdir-save", s.tr("绑定目录", "Bind Folder"), applyFolder)
					})
				})
		}

		// Bottom Main Chat Composer
		draftKey := "cp:coord:in:" + p.ID
		curDraft := st.coordDrafts[p.ID]
		inSig := s.strSig(draftKey, &curDraft)

		setDraft := func(txt string) {
			inSig.Set(txt)
			st.coordDrafts[p.ID] = txt
		}
		btw := st.coordBtwMode[p.ID]
		setBtw := func(on bool) {
			st.coordBtwMode[p.ID] = on
			st.coordFocusSig.Set(true) // the rebuild gives it the focus
			s.invalidate()
		}
		// submitCoord is the one way out of this composer, for Enter and the
		// button alike. The draft and its attachments go only once they are
		// taken: after an error the user has them, and the mode, as they were.
		submitCoord := func(steer bool) {
			txt := strings.TrimSpace(inSig.Peek())
			imgs, files := s.pendingAttachments(coordID)
			media := promptMedia{imgs: imgs, files: files}
			spinOff := btw
			if isBtwCommand(txt) {
				txt, spinOff = strings.TrimSpace(txt[4:]), true
				if txt == "" && media.empty() {
					setDraft("")
					setBtw(true)
					return
				}
			} else if handled, fb := s.TryHandleProjectCoordinatorCommand(p.ID, txt); handled { // /fork takes no attachments
				if fb != "" {
					s.viewsSetNotice(fb)
				}
				setDraft("")
				s.invalidate()
				return
			}
			if txt == "" && media.empty() {
				return
			}
			typed := txt
			if txt == "" {
				txt = media.defaultText(s)
			}
			if spinOff {
				fb, err := s.spawnBtwThread(p.ID, txt, media)
				s.viewsSetNotice(fb)
				if err != nil {
					s.consoleToast(fb)
					setDraft(typed)
					setBtw(true)
					return
				}
				st.coordBtwMode[p.ID] = false
				if st.openThreadID == "" {
					st.rightTab = "threads"
				}
			} else if err := s.sendToProjectCoordinator(p.ID, txt, steer, media); err != nil {
				s.viewsSetNotice(err.Error())
				s.invalidate()
				return
			}
			setDraft("")
			if !media.empty() {
				s.setPendingAttachments(coordID, nil, nil)
			}
			st.coordScroll.ScrollTo(0, math.MaxFloat32)
			s.invalidate()
		}

		compWrap := ui.Column().Key("cp-comp-wrap")
		compSize := compWrap.Size()
		compWrap.Style(
			style.Width(style.Fill), style.MaxWidth(720), style.Margin(0, style.AutoMargin),
			style.Padding(6, 18, 14, 18), style.Gap(4), style.NoShrink(true),
		).Children(func() {
			if s.isPrimaryServerTeamProject(p.ID) {
				ui.Row().Key("cp-comp-cloud-row").Style(style.Align(style.Center), style.Padding(0, 4)).Children(func() {
					s.renderCloudRunnerPill("cp-comp-cloud-" + p.ID)
				})
			}
			ui.Column().Key("cp-comp-card").Style(
				style.Padding(10, 12, 8, 14), style.Radius(18), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					if st.coordFocusSig.Get() {
						return style.BorderColor(accent.Primary)
					}
					return style.BorderColor(theme.Outline)
				}),
			).Children(func() {
				s.sessionPendingStrip("cp-coord", coordID)
				placeholder := s.tr("向项目主控提问或交代任务（支持一次发多条链接拆多线程、/btw 顺手派单、/fork 分叉）…", "Ask Coordinator or drop tasks… (/btw to spin off a thread, /fork to branch)")
				if btw {
					placeholder = s.tr("输入要顺手拆成独立子线程推进的任务，Enter 立即派发（Esc 退出）…", "Type a side task to spin off in a new thread — Enter to dispatch (Esc to exit)…")
				}
				keepInput := s.keepCockpitInput(&st.coordInput, st.coordFocusSig, coordID)
				coordTA := ui.TextArea(inSig).Lines(1, 5).Placeholder(placeholder).OnPaste(func(text string) bool {
					return s.TryPasteComposerAttachmentForSession(coordID, text)
				}).OnChange(func() {
					st.coordDrafts[p.ID] = inSig.Peek()
				}).OnTextKey(func(k ui.TextKey) bool {
					switch {
					case k.Key == ui.KeyEnter && (k.Mods == 0 || k.Mods == ui.Cmd):
						inSig.Set(k.Text())
						submitCoord(k.Mods == ui.Cmd)
						k.SetText(inSig.Peek())
						return true
					case btw && k.Mods == 0 && (k.Key == ui.KeyEscape || k.Key == ui.KeyBackspace && k.Text() == ""):
						setBtw(false)
						return true
					}
					return false
				})
				coordTA.Key("cp-coord-ta-"+coordID).Style(
					style.Width(style.Fill), style.MinHeight(32), style.FontSize(13), style.LineHeight(1.45),
					style.Background(style.Transparent), style.BorderWidth(0), style.Padding(2, 0),
				)
				keepInput(coordTA)

				// Bottom toolbar inside Main Chat composer
				ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
					s.sessionUploadButton("cp-coord-upload", 24, coordID)
					// Local folder pill (Claude Projects 04:15 "Local · Herk-2").
					// A Team Project never uses a folder of this Mac.
					if !team {
						folderLbl := s.tr("💻 选择本地目录", "💻 Local folder")
						folderBg, folderFg := theme.SurfaceLow, theme.Ink2
						if strings.TrimSpace(cfg.ActiveLocalFolder) != "" {
							folderLbl = "💻 " + filepath.Base(cfg.ActiveLocalFolder)
							folderBg, folderFg = theme.SecContainer, theme.OnSecContainer
						}
						ui.Box().Key("cp-folder-pill").Style(
							style.Height(24), style.Padding(0, 9), style.Radius(999),
							style.Background(folderBg), style.Hover(style.Background(theme.SurfaceHigh)),
							style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(folderLbl).Children(func() {
							ui.Text(folderLbl).Style(style.FontSize(11), style.FontWeight(500), style.TextColor(folderFg), style.SingleLine(true))
						}).OnClick(func() {
							st.localDirOpen = !st.localDirOpen
							if st.localDirOpen {
								s.setStr("cp:localdir", &st.localDirDraft, cfg.ActiveLocalFolder)
							}
							s.invalidate()
						})
					}

					// One-shot "/btw" mode: the next message becomes a thread
					btwLbl, btwBg, btwFg := "/btw", theme.SurfaceLow, theme.Ink2
					btwTip := s.tr("顺手拆出独立子线程 (/btw)", "Spin off side thread (/btw)")
					if btw {
						btwLbl, btwBg, btwFg = s.tr("↗ 拆子线程 · /btw ×", "↗ New thread · /btw ×"), theme.SecContainer, theme.OnSecContainer
						btwTip = s.tr("退出拆子线程模式 (Esc)", "Leave thread mode (Esc)")
					}
					ui.Box().Key("cp-btw-chip").KeepFocus().Style(
						style.Height(24), style.Padding(0, 8), style.Radius(999),
						style.Background(btwBg), style.Hover(style.Background(theme.SurfaceHigh)),
						style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(btwLbl).Tooltip(btwTip).Children(func() {
						ui.Text(btwLbl).Style(style.Font(mono), style.FontSize(11), style.FontWeight(500), style.TextColor(btwFg), style.SingleLine(true))
					}).OnClick(func() {
						if cur := strings.TrimSpace(inSig.Peek()); !btw && isBtwCommand(cur) {
							setDraft(strings.TrimSpace(cur[4:]))
						}
						setBtw(!btw)
					})
					s.permissionChip(permAtCoord, coordID, nil)

					ui.Spacer()

					if running {
						s.consoleQuietBtn("cp-coord-stop", s.tr("停止", "Stop"), func() {
							_, _ = s.StopChatSession(context.Background(), coordID)
						})
					}
					ui.Dynamic(func() {
						imgs, files := s.pendingAttachments(coordID)
						hasTxt := strings.TrimSpace(inSig.Get()) != "" || len(imgs)+len(files) > 0
						btnBg, btnFg := theme.SurfaceContainer, theme.Ink3
						if hasTxt {
							btnBg, btnFg = accent.Primary, accent.OnPrimary
						}
						lbl := s.tr("发送", "Send")
						if btw {
							lbl = s.tr("派发子线程", "Dispatch Thread")
						} else if running && hasTxt {
							lbl = s.tr("排队", "Queue")
						}
						ui.Box().Key("cp-coord-send").Style(
							style.Height(28), style.Padding(0, 14), style.Radius(999),
							style.Background(btnBg), style.Align(style.Center), style.Justify(style.Center),
							style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(lbl).Children(func() {
							ui.Text(lbl).Style(style.FontSize(12), style.FontWeight(600), style.TextColor(btnFg))
						}).OnClick(func() {
							submitCoord(false)
						})
					})
				})
			})
		})

		if s.permPopOpen(permAtCoord) {
			s.cockpitPopScrim("cp-main-scrim")
			s.permissionPopover(permAtCoord, coordID, cockpitPopAbove(compSize))
		}
		if st.coordModelOpen {
			s.cockpitPopScrim("cp-main-scrim")
			s.coordinatorModelPopover(p.ID, effModel, effThink)
		}
	})
}

func (s *Shell) renderClaudeProjectMainEmptyState(p memory.ProjectMeta, cfg ClaudeProjectConfig) {
	st := cpUI(s)
	ui.Column().Key("cp-empty-greeting").Style(
		style.Padding(26, 8, 12, 8), style.Gap(14),
	).Children(func() {
		ui.Text(fmt.Sprintf(s.tr("准备好推进「%s」了，你想从哪一步开始？", "Excited to get started on %s. Here are a few ways to begin:"), p.Title)).
			Style(style.FontSize(15), style.FontWeight(600), style.TextColor(theme.Ink))
		if strings.TrimSpace(cfg.InitialGoal) != "" {
			ui.Text(cfg.InitialGoal).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		} else if strings.TrimSpace(p.Description) != "" {
			ui.Text(p.Description).Style(style.FontSize(12.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		}

		// 4 Claude-style starter chips (03:10 in video: Pick up recent work, Add a repo, Make a plan, Use my tools)
		ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
			chip := func(key, label string, action func()) {
				ui.Row().Key(key).Style(
					style.Height(32), style.Padding(0, 13), style.Radius(999), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Text(label).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink))
				}).OnClick(action)
			}
			chip("cp-st-plan", s.tr("制定项目计划", "Make a plan"), func() {
				_ = s.SendToProjectCoordinator(p.ID, s.tr("帮我为这个项目制定一个清晰的执行计划，并把第一步拆成独立子线程推进。", "Help me work out an execution plan for this project and spin off a thread for step 1."), false)
			})
			chip("cp-st-recent", s.tr("盘点近期进展", "Pick up recent work"), func() {
				_ = s.SendToProjectCoordinator(p.ID, s.tr("盘点一下当前项目的资料、待办与子线程进展，告诉我接下来最优先处理什么。", "Review current project files, todos, and threads, and tell me what to tackle next."), false)
			})
			chip("cp-st-repo", s.tr("关联代码仓与环境", "Add a repo"), func() {
				st.settingsTab = "environment"
				s.openClaudeProjectSettings(p)
			})
			chip("cp-st-spawn", s.tr("派发并行子线程", "Spin off a thread"), func() {
				st.rightTab = "threads"
				st.openThreadID = ""
				st.newThreadOpen = true
				s.invalidate()
			})
		})
	})
}

func (s *Shell) renderClaudeProjectNeedsYouCard(projectID string, waiting []mcpserver.ProjectThreadItem) {
	accent := s.consoleAccent()
	st := cpUI(s)
	ui.Column().Key("cp-needs-you-card").Style(
		style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
		style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
	).Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(theme.WaitFg))
			ui.Text(fmt.Sprintf(s.tr("需要你拍板 · Needs you (%d)", "Needs you (%d)"), len(waiting))).
				Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink))
		})
		for _, it := range waiting {
			it := it
			ui.Row().Key("cp-ny-"+it.SessionID).Style(
				style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
				style.Background(theme.SurfaceLowest), style.Hover(style.Background(theme.SurfaceHigh)),
				style.Cursor(style.CursorPointer),
			).Role(ui.RoleButton).Label(it.Title).Children(func() {
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
					ui.Text(targetEmoji(it.Target)+" "+it.Title).Style(
						style.FontSize(12.5), style.FontWeight(600), style.TextColor(accent.Primary), style.SingleLine(true),
					)
					reason := it.WaitReason
					if reason == "" {
						reason = it.LastSummary
					}
					if reason != "" {
						ui.Text(reason).Style(style.FontSize(11.5), style.TextColor(theme.Ink2), style.SingleLine(true))
					}
				})
				s.consoleQuietBtn("cp-ny-open-"+it.SessionID, s.tr("审阅 →", "Review →"), func() {
					st.rightTab = "threads"
					st.openThreadID = it.SessionID
					s.invalidate()
				})
			}).OnClick(func() {
				st.rightTab = "threads"
				st.openThreadID = it.SessionID
				s.invalidate()
			})
		}
	})
}

func (s *Shell) renderClaudeProjectMessageItem(key string, m *message) {
	accent := s.consoleAccent()
	if m.confirm != nil {
		// A tool call of this session waits for the answer given here.
		s.consoleConfirmCard(m)
		return
	}
	switch m.role {
	case roleUser:
		ui.Row().Key(key).Style(style.Width(style.Fill), style.Justify(style.End)).Children(func() {
			ui.Column().Style(
				style.MaxWidth(520), style.Padding(9, 14), style.Radius(16), style.Gap(6),
				style.Background(accent.Container),
			).Children(func() {
				ui.Text(m.text).Style(style.FontSize(13), style.LineHeight(1.48), style.TextColor(accent.OnContainer))
				s.projectMessageParts(m)
			})
		})
	case roleNotice:
		fg := theme.Ink3
		bg := theme.SurfaceLow
		if m.isErr {
			fg = theme.ErrFg
			bg = theme.ErrBg
		}
		ui.Box().Key(key).Style(
			style.Padding(7, 12), style.Radius(10), style.Background(bg),
		).Children(func() {
			ui.Text(m.text).Style(style.FontSize(11.5), style.TextColor(fg))
		})
	default:
		txt := strings.TrimSpace(m.text)
		if txt == "" && len(m.parts) == 0 {
			return
		}
		if txt != "" && !m.done {
			txt += " ▍"
		}
		ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(4)).Children(func() {
			if txt != "" {
				markdown.View(txt, s.wbMarkdownOpts())
			}
			s.projectMessageParts(m)
		})
	}
}

func targetEmoji(target string) string {
	if target == ProjTargetCloud {
		return "☁️"
	}
	return "💻"
}

// ==================== RIGHT PANE: THREADS | CONTEXT | SCHEDULED | VIEWS ====================

func (s *Shell) renderClaudeProjectRightPane(
	p memory.ProjectMeta,
	dm consoleDomainModule,
	cfg ClaudeProjectConfig,
	threadsList mcpserver.ProjectThreadListResult,
	activeThreadTotal int,
) {
	accent := s.consoleAccent()
	st := cpUI(s)
	if st.rightTab == "" {
		st.rightTab = "threads"
	}

	ui.Column().Key("cp-right-pane").Style(
		style.Grow(10), style.MinWidth(320), style.Height(style.Fill), style.MinHeight(0),
		style.Background(theme.SurfaceLow),
	).Children(func() {
		// Right Pane Tab Strip: Threads | Context | Scheduled | Views
		ui.Row().Key("cp-right-tabs").Style(
			style.Height(38), style.Padding(0, 12), style.Align(style.Center), style.Gap(4),
			style.Background(theme.Surface), style.NoShrink(true),
		).Children(func() {
			tabBtn := func(id, label string, badge int) {
				isOn := st.rightTab == id
				bg, fg := style.Transparent, theme.Ink2
				fw := style.Weight(500)
				if isOn {
					bg, fg = theme.SecContainer, theme.OnSecContainer
					fw = 600
				}
				ui.Row().Key("cp-rtab-"+id).Style(
					style.Height(28), style.Padding(0, 10), style.Radius(999), style.Gap(5),
					style.Align(style.Center), style.Background(bg),
					style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
				).Role(ui.RoleButton).Label(label).Children(func() {
					ui.Text(label).Style(style.FontSize(12), style.FontWeight(fw), style.TextColor(fg), style.SingleLine(true))
					if badge > 0 {
						bBg, bFg := theme.SurfaceContainer, theme.Ink2
						if id == "threads" && len(threadsList.Waiting) > 0 {
							bBg, bFg = theme.WaitBg, theme.WaitFg
						} else if isOn {
							bBg, bFg = accent.Primary, accent.OnPrimary
						}
						ui.Box().Style(style.Padding(0, 6), style.Radius(999), style.Background(bBg)).Children(func() {
							ui.Text(fmt.Sprint(badge)).Style(style.Font(mono), style.FontSize(10), style.FontWeight(600), style.TextColor(bFg))
						})
					}
				}).OnClick(func() {
					st.rightTab = id
					if id != "threads" {
						st.openThreadID = ""
					}
					s.invalidate()
				})
			}

			badgeCnt := activeThreadTotal
			if len(threadsList.Waiting) > 0 {
				badgeCnt = len(threadsList.Waiting)
			}
			tabBtn("threads", s.tr("线程", "Threads"), badgeCnt)
			tabBtn("room", s.tr("共创", "Room"), s.projectRoomBadgeCount(p.ID))
			tabBtn("context", s.tr("上下文", "Context"), p.SourceCount)
			tabBtn("scheduled", s.tr("定时", "Scheduled"), len(s.projectSchedulesFor(p.ID)))
			tabBtn("views", s.tr("视图", "Views"), len(cfg.PinnedArtifacts))
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		switch st.rightTab {
		case "room":
			s.renderClaudeProjectRoomTab(p, cfg)
		case "context":
			s.renderClaudeProjectContextTab(p, cfg)
		case "scheduled":
			s.renderClaudeProjectScheduledTab(p)
		case "views":
			s.renderClaudeProjectViewsTab(p, dm, cfg)
		default:
			if st.openThreadID != "" {
				s.renderClaudeProjectThreadDrillDown(p, cfg, st.openThreadID)
			} else {
				s.renderClaudeProjectThreadsBoard(p, cfg, threadsList)
			}
		}
	})
}

func (s *Shell) renderClaudeProjectThreadsBoard(
	p memory.ProjectMeta,
	cfg ClaudeProjectConfig,
	list mcpserver.ProjectThreadListResult,
) {
	accent := s.consoleAccent()
	st := cpUI(s)

	sv := ui.ScrollView().Key("cp-threads-sv").TrackScroll(s.consoleScrollState("cp-threads:"+p.ID)).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, 14, 24, 14), style.Gap(12)).Children(func() {
			// Search & Action toolbar
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				s.bindInput("cp:th:search", &st.threadSearch, func(string) { s.invalidate() }).
					Placeholder(s.tr("搜索子线程…", "Search threads…")).
					Key("cp-th-search").Style(style.Grow(1), s.consoleInputStyle())
				filterLbl := s.tr("含已结项", "Show Resolved")
				if st.showResolved {
					filterLbl = s.tr("仅看活跃", "Active Only")
				}
				s.consoleQuietBtn("cp-th-resolved-tog", filterLbl, func() {
					st.showResolved = !st.showResolved
					s.invalidate()
				})
				s.consolePrimaryBtn("cp-th-new-btn", s.tr("+ 新线程", "+ Thread"), func() {
					st.newThreadOpen = true
					s.invalidate()
				})
			})

			// New Thread creator: a dialog over the cockpit, the list stays put.
			if st.newThreadOpen {
				closeNewThread := func() {
					st.newThreadOpen = false
					s.invalidate()
				}
				s.consoleModalDialog("cp-new-th-card", s.tr("派发新项目子线程", "Start a Project Thread"),
					s.tr("子线程在项目内独立并行执行，完成后向主对话汇报。", "A thread runs on its own inside the project and reports back to the main chat."),
					500, closeNewThread, func() {
						modalFieldLabel(s.tr("标题", "Title"))
						s.bindInput("cp:newth:title", &st.newThreadTitle, nil).
							Placeholder(s.tr("子线程标题（可选，留空自动提取）", "Thread title (optional)")).
							Key("cp-newth-title").Style(style.Width(style.Fill), s.consoleInputStyle())
						modalFieldLabel(s.tr("任务", "Task"))
						s.bindArea("cp:newth:prompt", &st.newThreadPrompt, nil).Lines(2, 5).
							Placeholder(s.tr("描述要独立并行执行的任务…", "Describe the independent task for this thread…")).
							Key("cp-newth-prompt").Style(modalAreaStyle())
						targets, picked := s.newThreadTargets(p.ID, st.newThreadTarget)
						modalFieldLabel(s.tr("执行位置", "Run on"))
						ui.Row().Style(style.Width(style.Fill)).Children(func() {
							tabs := make([]sgTab, 0, len(targets))
							for _, opt := range targets {
								tabs = append(tabs, sgTab{ID: opt.id, Label: opt.lbl})
							}
							sgTabStrip("cp-nt-tgt", tabs, picked, false, func(id string) {
								st.newThreadTarget = id
								s.invalidate()
							})
						})
						modalFooter(func() {
							s.consoleQuietBtn("cp-nt-cancel", s.tr("取消", "Cancel"), closeNewThread)
							s.consolePrimaryBtn("cp-nt-submit", s.tr("立即派发", "Start Thread"), func() {
								pr := strings.TrimSpace(s.strSig("cp:newth:prompt", &st.newThreadPrompt).Peek())
								ti := strings.TrimSpace(s.strSig("cp:newth:title", &st.newThreadTitle).Peek())
								if pr == "" {
									s.viewsSetNotice(s.tr("请输入子线程任务描述", "Please enter a task prompt"))
									return
								}
								item, err := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
									ProjectID: p.ID,
									Title:     ti,
									Prompt:    pr,
									Target:    picked,
								})
								if err != nil {
									s.viewsSetNotice(err.Error())
									return
								}
								s.setStr("cp:newth:title", &st.newThreadTitle, "")
								s.setStr("cp:newth:prompt", &st.newThreadPrompt, "")
								st.newThreadOpen = false
								st.openThreadID = item.SessionID
								s.invalidate()
							})
						})
					})
			}

			s.renderWorkClaimsCard(p)

			query := strings.ToLower(strings.TrimSpace(st.threadSearch))
			filterItems := func(src []mcpserver.ProjectThreadItem) []mcpserver.ProjectThreadItem {
				if query == "" {
					return src
				}
				var out []mcpserver.ProjectThreadItem
				for _, it := range src {
					if strings.Contains(strings.ToLower(it.Title), query) ||
						strings.Contains(strings.ToLower(it.LastSummary), query) ||
						strings.Contains(strings.ToLower(it.WaitReason), query) {
						out = append(out, it)
					}
				}
				return out
			}

			waiting := filterItems(list.Waiting)
			working := filterItems(list.Working)
			idle := filterItems(list.Idle)
			resolved := filterItems(list.Resolved)

			if len(waiting) == 0 && len(working) == 0 && len(idle) == 0 && (!st.showResolved || len(resolved) == 0) {
				ui.Column().Key("cp-th-empty").Style(
					style.Width(style.Fill), style.Padding(36, 18), style.Align(style.Center), style.Gap(8),
					style.Radius(14), style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					ui.Text(s.tr("暂无活跃子线程", "No threads yet")).Style(style.FontSize(13.5), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("在左侧主控对话中交代任务（或点右上角「+ 新线程」），子线程会在这里按「等待你确认 / 运行中 / 空闲」实时分组展示。", "Ask Main Chat for work and each independent task thread will appear here.")).
						Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				})
				return
			}

			renderGroup := func(groupKey, heading string, dotColor style.Color, items []mcpserver.ProjectThreadItem) {
				if len(items) == 0 {
					return
				}
				ui.Column().Key("cp-grp-"+groupKey).Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
					ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(2, 2)).Children(func() {
						ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999), style.Background(dotColor))
						ui.Text(fmt.Sprintf("%s · %d", heading, len(items))).Style(
							style.FontSize(11.5), style.FontWeight(600), style.TextColor(theme.Ink2),
						)
					})
					for _, it := range items {
						it := it
						ui.Column().Key("cp-th-row-"+it.SessionID).Style(
							style.Width(style.Fill), style.Padding(10, 12), style.Radius(12), style.Gap(5),
							style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
							style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
						).Role(ui.RoleButton).Label(it.Title).Children(func() {
							ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
								ui.Text(targetEmoji(it.Target)).Style(style.FontSize(12))
								ui.Text(it.Title).Style(
									style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
									style.Grow(1), style.MinWidth(0), style.SingleLine(true),
								)
								if it.Target == ProjTargetCloud {
									s.renderCloudRunnerBadge("cp-th-cloud-" + it.SessionID)
								}
								if it.QueuedForDevice != "" {
									s.consolePill(s.tr("⏸ 排队等本机", "⏸ Queued"), theme.WaitBg, theme.WaitFg)
								}
							})
							sub := it.WaitReason
							if sub == "" {
								sub = it.LastSummary
							}
							if sub == "" && it.Status == ProjThreadWorking {
								sub = s.tr("正在独立环境中执行任务…", "Running in isolated thread…")
							}
							if sub != "" {
								ui.Text(sub).Style(style.FontSize(11.5), style.LineHeight(1.42), style.TextColor(theme.Ink2))
							}

							ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Padding(2, 0, 0, 0)).Children(func() {
								targetTxt := s.tr("本机执行", "Local Mac")
								if it.Target == ProjTargetCloud {
									targetTxt = s.tr("云端执行", "Cloud")
								}
								ui.Text(fmt.Sprintf("%s · %d msgs", targetTxt, it.MsgCount)).Style(
									style.Font(mono), style.FontSize(10.5), style.TextColor(theme.Ink3),
								)
								ui.Spacer()
								if it.Status == ProjThreadWaiting && it.QueuedForDevice == "" {
									s.consoleTintedBtn("cp-th-app-"+it.SessionID, s.tr("批准继续", "Approve"), func() {
										s.sendToThreadFromUI(p.ID, it.SessionID, "approve")
									})
								}
								if it.Status == ProjThreadWorking {
									s.consoleQuietBtn("cp-th-stop-"+it.SessionID, s.tr("停止", "Stop"), func() {
										_, _ = s.StopChatSession(context.Background(), it.SessionID)
									})
								}
								if it.Status != ProjThreadResolved && it.Status != ProjThreadWorking {
									s.consoleQuietBtn("cp-th-snooze-"+it.SessionID, s.tr("稍后提醒", "Snooze"), func() {
										_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
											ProjectID:     p.ID,
											SessionID:     it.SessionID,
											SnoozeMinutes: 30,
										})
										s.viewsSetNotice(s.tr("已推迟 30 分钟后再次提醒：", "Snoozed for 30m: ") + it.Title)
									})
									s.consoleQuietBtn("cp-th-res-"+it.SessionID, s.tr("✓ 结项", "✓ Resolve"), func() {
										_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
											ProjectID: p.ID,
											SessionID: it.SessionID,
											Status:    ProjThreadResolved,
										})
									})
								}
								if it.Status == ProjThreadResolved {
									s.consoleQuietBtn("cp-th-reopen-"+it.SessionID, s.tr("重新打开", "Reopen"), func() {
										_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
											ProjectID: p.ID,
											SessionID: it.SessionID,
											Status:    ProjThreadIdle,
										})
									})
								}
							})
						}).OnClick(func() {
							st.openThreadID = it.SessionID
							s.invalidate()
						})
					}
				})
			}

			renderGroup("waiting", s.tr("等待你确认 · Waiting on you", "Waiting on you"), theme.WaitFg, waiting)
			renderGroup("working", s.tr("运行中 · Working", "Working"), accent.Primary, working)
			renderGroup("idle", s.tr("空闲 · Idle", "Idle"), theme.Ink3, idle)
			if st.showResolved {
				renderGroup("resolved", s.tr("已结项 · Resolved", "Resolved"), theme.OkFg, resolved)
			}
		})
	})
}

// renderClaudeProjectThreadDrillDown renders a sub-thread's full transcript and
// reply composer in-place inside the Right Pane (Claude Projects 07:10-07:25!).
func (s *Shell) renderClaudeProjectThreadDrillDown(p memory.ProjectMeta, cfg ClaudeProjectConfig, subID string) {
	accent := s.consoleAccent()
	st := cpUI(s)
	rec := s.sessionByID(subID)
	if rec == nil {
		st.openThreadID = ""
		return
	}
	if st.lastSubSess != subID {
		st.lastSubSess = subID
		st.subScroll.ScrollTo(0, math.MaxFloat32)
	}
	th := cfg.Threads[subID]
	msgs := s.sessionMsgsLocked(subID)
	running := s.isSessionRunningLocked(subID)

	ui.Column().Key("cp-sub-drill-"+subID).Style(
		style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Background(theme.Surface), style.Position(style.Relative),
	).Children(func() {
		// Drill-down header
		ui.Row().Key("cp-sub-hdr").Style(
			style.Height(40), style.Padding(0, 12), style.Align(style.Center), style.Gap(8),
			style.Background(theme.SurfaceLow), style.NoShrink(true),
		).Children(func() {
			s.consoleQuietBtn("cp-sub-back", s.tr("← 线程", "← Threads"), func() {
				st.openThreadID = ""
				s.invalidate()
			})
			ui.Text(targetEmoji(th.Target)+" "+rec.Title).Style(
				style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink),
				style.Grow(1), style.MinWidth(0), style.SingleLine(true),
			)
			s.consoleQuietBtn("cp-sub-wb", s.tr("全屏工作台 ↗", "Workbench ↗"), func() {
				s.switchSession(subID)
				s.consoleSwitchView(cViewChat)
			})
			if th.Status != ProjThreadResolved {
				s.consoleTintedBtn("cp-sub-resolve", s.tr("✓ 结项", "✓ Resolve"), func() {
					_, _ = s.SetProjectThreadStatus(context.Background(), mcpserver.ProjectThreadStatusRequest{
						ProjectID: p.ID,
						SessionID: subID,
						Status:    ProjThreadResolved,
					})
					st.openThreadID = ""
					s.invalidate()
				})
			}
		})
		ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

		// Approval / Wait banner when in Waiting on you
		if th.Status == ProjThreadWaiting {
			ui.Row().Key("cp-sub-wait-bar").Style(
				style.Padding(8, 12), style.Gap(8), style.Align(style.Center),
				style.Background(theme.WaitBg), style.NoShrink(true),
			).Children(func() {
				reason := th.WaitReason
				if reason == "" {
					reason = s.tr("此线程正在等待你的确认或补充回复", "Waiting for your approval or input")
				}
				ui.Text("● "+reason).Style(style.FontSize(11.5), style.FontWeight(500), style.TextColor(theme.WaitFg), style.Grow(1))
				if th.QueuedForDevice == "" {
					s.consolePrimaryBtn("cp-sub-approve-now", s.tr("批准执行", "Approve"), func() {
						s.sendToThreadFromUI(p.ID, subID, "approve")
					})
				}
			})
		}

		// Sub-thread transcript ScrollView
		sv := ui.ScrollView().Key("cp-sub-sv-"+subID).TrackScroll(st.subScroll).Style(
			style.Width(style.Fill), style.Grow(1), style.MinHeight(0),
		)
		var inner ui.Element
		sv.Children(func() {
			inner = ui.Column().Style(style.Width(style.Fill), style.Padding(14, 16, 20, 16), style.Gap(14))
			inner.Children(func() {
				for i, m := range msgs {
					if m == nil || m.role == roleStep {
						continue
					}
					if m.role == roleAgent && m.provisional && m.done {
						continue
					}
					s.renderClaudeProjectMessageItem(fmt.Sprintf("cpsm-%d-%d", m.id, i), m)
				}
				if running {
					ui.Row().Key("cp-sub-running").Style(style.Gap(8), style.Align(style.Center)).Children(func() {
						theme.Mark(4.5, true, ui.Current().Now())
						ui.Text(s.tr("子线程正在执行…", "Working in thread…")).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
				}
			})
		})

		svSz := sv.Size()
		inSz := inner.Size()
		mCnt := len(msgs)
		ui.Effect(func() {
			sh := svSz.Get().Height
			ih := inSz.Get().Height
			if sh > 0 && ih > sh && (mCnt > 0 || running) {
				st.subScroll.ScrollTo(0, math.MaxFloat32)
			}
		})

		// Sub-thread in-place Reply composer
		subKey := "cp:sub:in:" + subID
		curSubDraft := st.subDrafts[subID]
		subSig := s.strSig(subKey, &curSubDraft)
		submitSub := func() {
			txt := strings.TrimSpace(subSig.Peek())
			imgs, files := s.pendingAttachments(subID)
			media := promptMedia{imgs: imgs, files: files}
			if txt == "" {
				if media.empty() {
					return
				}
				txt = media.defaultText(s)
			}
			if !s.sendMediaToThreadFromUI(p.ID, subID, txt, media) {
				return
			}
			subSig.Set("")
			st.subDrafts[subID] = ""
			if !media.empty() {
				s.setPendingAttachments(subID, nil, nil)
			}
			st.subScroll.ScrollTo(0, math.MaxFloat32)
			s.invalidate()
		}

		compWrap := ui.Box().Key("cp-sub-comp-wrap")
		compSize := compWrap.Size()
		compWrap.Style(
			style.Width(style.Fill), style.Padding(6, 12, 12, 12), style.NoShrink(true),
		).Children(func() {
			ui.Column().Key("cp-sub-comp").Style(
				style.Padding(8, 10, 8, 12), style.Radius(14), style.Gap(6),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1),
				style.Dynamic(func() style.Attr {
					_ = s.themeSig().Get()
					if st.subFocusSig.Get() {
						return style.BorderColor(accent.Primary)
					}
					return style.BorderColor(theme.Outline)
				}),
			).Children(func() {
				s.sessionPendingStrip("cp-sub", subID)
				keepInput := s.keepCockpitInput(&st.subInput, st.subFocusSig, subID)
				subTA := ui.TextArea(subSig).Lines(1, 4).
					OnPaste(func(text string) bool { return s.TryPasteComposerAttachmentForSession(subID, text) }).
					Placeholder(s.tr("在此子线程回复（例如 approve / 修改建议）…", "Reply in thread (e.g. approve / revision notes)…")).
					OnChange(func() {
						st.subDrafts[subID] = subSig.Peek()
					}).
					OnTextKey(func(k ui.TextKey) bool {
						if k.Key == ui.KeyEnter && k.Mods == 0 {
							subSig.Set(k.Text())
							submitSub()
							k.SetText(subSig.Peek())
							return true
						}
						return false
					})
				subTA.Key("cp-sub-ta-"+subID).Style(
					style.Width(style.Fill), style.MinHeight(28), style.FontSize(12.5),
					style.Background(style.Transparent), style.BorderWidth(0),
				)
				keepInput(subTA)
				ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
					s.sessionUploadButton("cp-sub-upload", 24, subID)
					s.permissionChip(permAtThread, subID, nil)
					ui.Spacer()
					if running {
						s.consoleQuietBtn("cp-sub-abort", s.tr("停止", "Stop"), func() {
							_, _ = s.StopChatSession(context.Background(), subID)
						})
					}
					s.consolePrimaryBtn("cp-sub-send", s.tr("回复线程", "Reply"), submitSub)
				})
			})
		})
		if s.permPopOpen(permAtThread) {
			s.cockpitPopScrim("cp-sub-scrim")
			s.permissionPopover(permAtThread, subID, cockpitPopAbove(compSize))
		}
	})
}

// ==================== RIGHT PANE TAB 2: CONTEXT ====================

func (s *Shell) renderClaudeProjectContextTab(p memory.ProjectMeta, cfg ClaudeProjectConfig) {
	st := cpUI(s)
	rules := ""
	if s.mem != nil {
		rules = strings.TrimSpace(s.mem.ReadProjectRules(p.ID))
	}
	autoMem := s.ReadProjectAutoMemory(p.ID)
	if st.ctxLoadedProj != p.ID {
		st.ctxLoadedProj = p.ID
		s.setStr("cp:ctx:instr", &st.ctxInstrDraft, rules)
		s.setStr("cp:ctx:mem", &st.ctxMemDraft, autoMem)
	}

	sv := ui.ScrollView().Key("cp-ctx-sv").TrackScroll(s.consoleScrollState("cp-ctx:"+p.ID)).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 28, 14), style.Gap(14)).Children(func() {
			// 1. Project Instructions (AGENTS.md)
			ui.Column().Key("cp-ctx-instr-card").Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
						ui.Text(s.tr("项目指令 · Instructions", "Instructions")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("主控与每个子线程启动时都会遵循的工作规范与风格要求。", "Rules and instructions every thread in this project reads and follows.")).
							Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
					s.consolePrimaryBtn("cp-ctx-save-instr", s.tr("保存指令", "Save"), func() {
						draft := s.strSig("cp:ctx:instr", &st.ctxInstrDraft).Peek()
						if s.mem != nil {
							if _, err := s.mem.SetProjectRules(p.ID, draft); err != nil {
								s.viewsSetNotice(s.teamErrText(err))
								return
							}
							s.viewsSetNotice(s.tr("已保存项目指令（对所有新线程生效）", "Saved project instructions"))
						}
					})
				})
				s.bindArea("cp:ctx:instr", &st.ctxInstrDraft, nil).Lines(4, 8).
					Placeholder(s.tr("告诉 Agent 在此项目中如何工作（如代码规范、发布前必须等我确认、参考哪些技能…）", "Tell Agent how to work in this project…")).
					Key("cp-ctx-instr-ta").Style(
					style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
					style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
					style.Font(mono), style.FontSize(12),
				)
			})

			// 2. Auto-Memory (MEMORY.md — Claude Projects 09:35-09:45)
			ui.Column().Key("cp-ctx-mem-card").Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
					ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
						ui.Text(s.tr("自动记忆 · MEMORY.md", "Auto-Memory · MEMORY.md")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("Agent 在项目推进中自动沉淀的经验教训，所有子线程共享读取。", "Notes Agent writes itself across threads in this project.")).
							Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
					})
					togLbl := s.tr("自动记忆：开", "Auto: On")
					if !cfg.AutoMemory {
						togLbl = s.tr("自动记忆：关", "Auto: Off")
					}
					s.consoleQuietBtn("cp-ctx-mem-tog", togLbl, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.AutoMemory = !c.AutoMemory
						})
						s.invalidate()
					})
				})

				addQuickMem := func() {
					note := strings.TrimSpace(s.strSig("cp:ctx:memquick", &st.ctxMemQuick).Peek())
					if note == "" {
						return
					}
					_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) { c.AutoMemory = true })
					added := func(err error) {
						if err != nil {
							s.viewsSetNotice(s.tr("写入记忆失败：", "Could not save the note: ") + s.teamErrText(err))
							return
						}
						s.setStr("cp:ctx:memquick", &st.ctxMemQuick, "")
						s.setStr("cp:ctx:mem", &st.ctxMemDraft, s.ReadProjectAutoMemory(p.ID))
						s.viewsSetNotice(s.tr("已写入项目 MEMORY.md", "Appended to MEMORY.md"))
					}
					if project.TeamProjectID(p.ID) {
						s.collabRun("memory-add", func(ctx context.Context) error {
							return s.appendTeamMemory(ctx, p.ID, "", note)
						}, added)
						return
					}
					added(s.AppendProjectAutoMemory(p.ID, note))
				}
				ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
					s.bindInput("cp:ctx:memquick", &st.ctxMemQuick, nil).
						Placeholder(s.tr("补充一条固定记忆（如：每周二发版、禁止自动直接发帖）…", "Tell project what to remember…")).
						OnSubmit(addQuickMem).Key("cp-ctx-memquick-in").Style(style.Grow(1), s.consoleInputStyle())
					s.consoleTintedBtn("cp-ctx-memquick-add", s.tr("记录", "Add"), addQuickMem)
				})

				curMem := s.ReadProjectAutoMemory(p.ID)
				if curMem == "" {
					curMem = s.tr("暂无 MEMORY.md 记录。", "No memory notes yet.")
				}
				ui.Box().Style(style.Padding(10, 12), style.Radius(10), style.Background(theme.SurfaceLow)).Children(func() {
					ui.Text(truncateRunes(curMem, 1600, "\n…")).Style(style.Font(mono), style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink2))
				})
			})

			// 3. Project Files & Sources (reuses existing consoleProjectFilesTab!)
			deliverables := s.tr("项目交付物", "Project Deliverables")
			if project.TeamProjectID(p.ID) {
				deliverables = s.tr("团队交付物", "Team Deliverables")
			}
			ui.Text(deliverables).Key("cp-ctx-deliverables").Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(2, 2, 0, 2))
			s.consoleProjectFilesTab(p)
		})
	})
}

// ==================== RIGHT PANE TAB 3: SCHEDULED TASKS ====================

func (s *Shell) projectSchedulesFor(projectID string) []apps.ScheduledTask {
	if s == nil || s.data == nil || s.data.Schedules == nil {
		return nil
	}
	prefix := "[project:" + projectID + "]"
	var out []apps.ScheduledTask
	for _, sc := range s.data.Schedules.List(true) {
		if sc.ProjectID == projectID || sc.TargetSession == "proj-coord-"+projectID || slices.Contains(sc.MountedProjects, projectID) || strings.Contains(sc.Prompt, prefix) {
			out = append(out, sc)
		}
	}
	return out
}

func toCronExpr(spec string) string {
	spec = strings.TrimSpace(spec)
	if len(strings.Fields(spec)) == 5 {
		return spec
	}
	if parts := strings.Split(spec, ":"); len(parts) == 2 {
		h, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		m, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59 {
			return fmt.Sprintf("%d %d * * *", m, h)
		}
	}
	return "0 9 * * *"
}

func (s *Shell) renderClaudeProjectScheduledTab(p memory.ProjectMeta) {
	st := cpUI(s)
	list := s.projectSchedulesFor(p.ID)

	sv := ui.ScrollView().Key("cp-sched-sv").TrackScroll(s.consoleScrollState("cp-sched:"+p.ID)).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 24, 14), style.Gap(12)).Children(func() {
			ui.Row().Style(style.Align(style.Center)).Children(func() {
				ui.Text(fmt.Sprintf(s.tr("项目定时任务（%d）", "Project Scheduled Tasks (%d)"), len(list))).
					Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Spacer()
				s.consolePrimaryBtn("cp-sched-new", s.tr("+ 新建定时任务", "+ New Schedule"), func() {
					st.schedNewOpen = true
					if st.schedSpec == "" {
						s.setStr("cp:sched:spec", &st.schedSpec, "09:00")
					}
					s.invalidate()
				})
			})

			if st.schedNewOpen {
				closeSched := func() {
					st.schedNewOpen = false
					s.invalidate()
				}
				s.consoleModalDialog("cp-sched-form", s.tr("新建项目定时任务", "New Project Schedule"),
					s.tr("每天到点在项目子线程中执行一次。", "Runs once a day in a project thread."),
					480, closeSched, func() {
						s.bindInput("cp:sched:title", &st.schedTitle, nil).
							Placeholder(s.tr("定时任务标题（如：每日竞品动态巡检）", "Task title")).
							Key("cp-sched-title").Style(style.Width(style.Fill), s.consoleInputStyle())
						s.bindInput("cp:sched:spec", &st.schedSpec, nil).
							Placeholder(s.tr("每日触发时间 HH:MM（如 09:00）", "Daily HH:MM (e.g. 09:00)")).
							Key("cp-sched-spec").Style(style.Width(style.Fill), s.consoleInputStyle())
						s.bindArea("cp:sched:prompt", &st.schedPrompt, nil).Lines(2, 4).
							Placeholder(s.tr("每次触发时在项目子线程中执行的指令…", "Prompt to execute in a project thread…")).
							Key("cp-sched-prompt").Style(modalAreaStyle())
						modalFooter(func() {
							s.consoleQuietBtn("cp-sched-cancel", s.tr("取消", "Cancel"), closeSched)
							s.consolePrimaryBtn("cp-sched-save", s.tr("保存定时任务", "Create"), func() {
								if s.data == nil || s.data.Schedules == nil {
									return
								}
								ti := strings.TrimSpace(s.strSig("cp:sched:title", &st.schedTitle).Peek())
								sp := strings.TrimSpace(s.strSig("cp:sched:spec", &st.schedSpec).Peek())
								pr := strings.TrimSpace(s.strSig("cp:sched:prompt", &st.schedPrompt).Peek())
								if ti == "" || pr == "" {
									return
								}
								if sp == "" {
									sp = "09:00"
								}
								_, err := s.data.Schedules.Add(apps.NewSchedule{
									Title:           ti,
									Kind:            apps.ScheduleKind("cron"),
									CronExpr:        toCronExpr(sp),
									Action:          apps.ActionPrompt,
									Prompt:          "[project:" + p.ID + "] " + pr,
									TargetSession:   "proj-coord-" + p.ID,
									MountedProjects: []string{p.ID},
								})
								if err != nil {
									s.viewsSetNotice(err.Error())
									return
								}
								s.setStr("cp:sched:title", &st.schedTitle, "")
								s.setStr("cp:sched:prompt", &st.schedPrompt, "")
								st.schedNewOpen = false
								s.invalidate()
							})
						})
					})
			}

			if len(list) == 0 {
				ui.Box().Style(
					style.Padding(28, 16), style.Radius(14), style.Background(theme.SurfaceLowest),
					style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					ui.Text(s.tr("暂无项目定时任务。可创建每日自动巡检、内容草拟或仓库同步任务。", "No project scheduled tasks yet.")).
						Style(style.FontSize(12), style.TextColor(theme.Ink3))
				})
				return
			}
			for _, sc := range list {
				sc := sc
				ui.Row().Key("cp-sc-"+sc.ID).Style(
					style.Padding(10, 12), style.Radius(12), style.Gap(8), style.Align(style.Center),
					style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
				).Children(func() {
					ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(2)).Children(func() {
						ui.Text(sc.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.SingleLine(true))
						schedSub := string(sc.Kind)
						if sc.CronExpr != "" {
							schedSub += " · " + sc.CronExpr
						}
						ui.Text(schedSub).Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
					})
					s.consoleTintedBtn("cp-sc-run-"+sc.ID, s.tr("立即派发线程", "Run in Thread"), func() {
						cleanPrompt := strings.TrimSpace(strings.TrimPrefix(sc.Prompt, "[project:"+p.ID+"]"))
						if cleanPrompt == "" {
							cleanPrompt = sc.Title
						}
						item, err := s.SpawnProjectThread(context.Background(), mcpserver.ProjectThreadSpawnRequest{
							ProjectID: p.ID,
							Title:     "⏰ " + sc.Title,
							Prompt:    cleanPrompt,
						})
						if err != nil {
							s.viewsSetNotice(s.tr("派发失败：", "Could not start the thread: ") + err.Error())
							return
						}
						st.rightTab = "threads"
						st.openThreadID = item.SessionID
						s.invalidate()
					})
				})
			}
		})
	})
}

// ==================== RIGHT PANE TAB 4: CUSTOM VIEWS & ARTIFACTS ====================

func (s *Shell) renderClaudeProjectViewsTab(p memory.ProjectMeta, dm consoleDomainModule, cfg ClaudeProjectConfig) {
	sv := ui.ScrollView().Key("cp-views-sv").TrackScroll(s.consoleScrollState("cp-views:"+p.ID)).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
	sv.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(14, 14, 28, 14), style.Gap(12)).Children(func() {
			// Pinned Artifacts (Claude Projects 04:00 "Custom view -> Pin an artifact to see it here")
			var allArts []apps.CardArtifact
			if s.data != nil && s.data.Artifacts != nil {
				for _, a := range s.data.Artifacts.ListCards("", "") {
					if a.ProjectID == p.ID || slices.Contains(cfg.PinnedArtifacts, a.ID) {
						allArts = append(allArts, a)
					}
				}
			}

			ui.Column().Key("cp-custom-views").Style(
				style.Width(style.Fill), style.Padding(12, 14), style.Radius(14), style.Gap(8),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(s.tr("自定义固定视图 · Custom Views", "Custom Views · Pinned Artifacts")).
						Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					s.consoleQuietBtn("cp-ask-dashboard", s.tr("让主控生成项目看板", "Ask Coordinator for Dashboard"), func() {
						_ = s.SendToProjectCoordinator(p.ID, s.tr("帮我为当前项目生成一个可视化进度仪表盘或核对清单 Artifact。", "Create an interactive project dashboard or checklist artifact for this project."), false)
					})
				})
				if len(allArts) == 0 {
					ui.Text(s.tr("暂无固定产物。可让主控或子线程生成仪表盘、检查单、周报卡片并固定在此处。", "Nothing here yet. Pin an artifact or ask Coordinator to build a dashboard or checklist.")).
						Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink3))
				} else {
					for _, art := range allArts {
						art := art
						pinned := slices.Contains(cfg.PinnedArtifacts, art.ID)
						ui.Row().Key("cp-art-"+art.ID).Style(
							style.Padding(8, 10), style.Radius(10), style.Gap(8), style.Align(style.Center),
							style.Background(theme.SurfaceLow),
						).Children(func() {
							ui.Text(art.Title).Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
							pinLbl := s.tr("固定", "Pin")
							if pinned {
								pinLbl = s.tr("取消固定", "Unpin")
							}
							s.consoleQuietBtn("cp-pin-"+art.ID, pinLbl, func() {
								_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
									if pinned {
										c.PinnedArtifacts = slices.DeleteFunc(c.PinnedArtifacts, func(x string) bool { return x == art.ID })
									} else {
										c.PinnedArtifacts = append(c.PinnedArtifacts, art.ID)
									}
								})
								s.invalidate()
							})
						})
					}
				}
			})

			// Quick bridge to Business Slot (Kanban / Milestones / Growth KPIs)
			ui.Row().Key("cp-biz-bridge").Style(
				style.Padding(12, 14), style.Radius(14), style.Align(style.Center), style.Gap(10),
				style.Background(theme.SurfaceLowest), style.BorderWidth(1), style.BorderColor(theme.Outline),
			).Children(func() {
				ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
					ui.Text(s.tr("项目业务台账 · ", "Business Ledger · ")+dm.Badge).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Text(s.tr("查看完整的待办看板、PR 预审、交付里程碑或增长 KPI 台账。", "Open full Kanban, PR reviews, milestones, or KPI ledger.")).
						Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})
				s.consoleTintedBtn("cp-goto-biz", s.tr("打开台账 →", "Open Ledger →"), func() {
					s.console.projectDetailTab = "business"
					s.invalidate()
				})
			})
		})
	})
}

// ==================== 4-SECTION PROJECT SETTINGS MODAL ====================

func (s *Shell) renderClaudeProjectSettingsModal(p memory.ProjectMeta, cfg ClaudeProjectConfig) {
	st := cpUI(s)
	closeModal := func() {
		st.settingsOpen = false
		s.invalidate()
	}

	ui.Box().Key("cp-set-scrim").Style(
		style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
		style.Background(style.RGBA(18, 20, 26, 0.42)), style.ZIndex(60),
		style.Align(style.Center), style.Justify(style.Center),
	).OnClick(closeModal).Children(func() {
		ui.Row().Key("cp-set-dialog").Style(
			style.Width(760), style.Height(540), style.Radius(20),
			style.Background(theme.Surface), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Overflow(style.Clip),
		).OnClick(func() {}).Children(func() {
			// Left Sidebar inside Project Settings (General / Notifications / Memory / Environment)
			ui.Column().Key("cp-set-nav").Style(
				style.Width(188), style.Height(style.Fill), style.Padding(16, 12), style.Gap(4),
				style.Background(theme.SurfaceLow), style.NoShrink(true),
			).Children(func() {
				ui.Text(s.tr("项目设置", "Project settings")).Style(
					style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(2, 8, 10, 8),
				)
				navItem := func(id, label string) {
					on := st.settingsTab == id
					bg, fg := style.Transparent, theme.Ink2
					fw := style.Weight(500)
					if on {
						bg, fg = theme.SecContainer, theme.OnSecContainer
						fw = 600
					}
					ui.Row().Key("cp-snav-"+id).Style(
						style.Height(34), style.Padding(0, 10), style.Radius(10), style.Align(style.Center),
						style.Background(bg), style.Hover(style.Background(theme.SurfaceHigh)), style.Cursor(style.CursorPointer),
					).Role(ui.RoleButton).Label(label).Children(func() {
						ui.Text(label).Style(style.FontSize(12.5), style.FontWeight(fw), style.TextColor(fg))
					}).OnClick(func() {
						st.settingsTab = id
						st.setFeedback = ""
						s.invalidate()
					})
				}
				navItem("general", s.tr("通用 · General", "General"))
				navItem("notifications", s.tr("通知与渠道 · Channels", "Notifications & IM"))
				navItem("memory", s.tr("记忆 · Memory", "Memory"))
				navItem("environment", s.tr("运行环境 · Environment", "Environment"))
			})

			ui.Box().Style(style.Width(1), style.Height(style.Fill), style.Background(theme.Line), style.NoShrink(true))

			// Right Content Area
			ui.Column().Key("cp-set-body").Style(
				style.Grow(1), style.MinWidth(0), style.Height(style.Fill),
			).Children(func() {
				ui.Row().Style(style.Height(46), style.Padding(0, 18), style.Align(style.Center)).Children(func() {
					ui.Text(p.Title).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					if st.setFeedback != "" {
						ui.Text(st.setFeedback).Style(style.FontSize(11.5), style.TextColor(theme.OkFg), style.Padding(0, 10, 0, 0))
					}
					s.consoleQuietBtn("cp-set-close", s.tr("关闭", "Close"), closeModal)
				})
				ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line), style.NoShrink(true))

				sv := ui.ScrollView().Key("cp-set-sv-"+st.settingsTab).TrackScroll(s.consoleScrollState("cp-set:"+p.ID+":"+st.settingsTab)).Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0))
				sv.Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Padding(16, 20, 28, 20), style.Gap(16)).Children(func() {
						switch st.settingsTab {
						case "notifications":
							s.renderProjSettingsNotifications(p, cfg, st)
						case "memory":
							s.renderProjSettingsMemory(p, cfg, st)
						case "environment":
							s.renderProjSettingsEnvironment(p, cfg, st)
						default:
							s.renderProjSettingsGeneral(p, cfg, st)
						}
					})
				})
			})
		})
	})
}

func (s *Shell) renderProjSettingsGeneral(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	// Project instructions
	ui.Column().Style(style.Gap(6)).Children(func() {
		ui.Text(s.tr("项目指令 · Project instructions", "Project instructions")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("每个新建子线程与主控都会读取并遵循的工作指令（持久化于 AGENTS.md）。", "Instructions and rules every thread reads and follows.")).
			Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
		s.bindArea("cp:set:instr", &st.setInstrDraft, nil).Lines(4, 7).
			Placeholder(s.tr("例如：发帖或推送远端仓库前必须停下等待我回复 approve…", "e.g. Never publish without my explicit approve…")).
			Key("cp-set-instr-ta").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Font(mono), style.FontSize(12),
		)
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("cp-set-save-instr", s.tr("保存项目指令", "Save Instructions"), func() {
				draft := s.strSig("cp:set:instr", &st.setInstrDraft).Peek()
				if s.mem != nil {
					_, _ = s.mem.SetProjectRules(p.ID, draft)
					s.setStr("cp:ctx:instr", &st.ctxInstrDraft, draft)
					st.setFeedback = s.tr("已保存指令", "Saved")
					s.invalidate()
				}
			})
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// Dual Model Configuration: Coordinator vs Threads (Claude Projects 09:05-09:20)
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("分层模型配置 · Models", "Models (Coordinator vs Threads)")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))

		coordM := cfg.CoordinatorModel
		if coordM == "" {
			coordM = "deepseek-v4-flash"
		}
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("主控模型 · Coordinator：", "Coordinator:")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Width(160))
			for _, m := range wbModelCatalog {
				m := m
				if coordM == m {
					s.consoleTintedBtn("cp-cm-"+m, m, func() {})
				} else {
					s.consoleQuietBtn("cp-cm-"+m, m, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.CoordinatorModel = m
							c.CoordinatorThinking = wbClampThinkingForModel(m, c.CoordinatorThinking)
						})
						s.EnsureProjectCoordinatorSession(p.ID)
						st.setFeedback = s.tr("已更新主控模型", "Updated Coordinator model")
						s.invalidate()
					})
				}
			}
		})

		threadM := cfg.ThreadModel
		if threadM == "" {
			threadM = "deepseek-v4-flash"
		}
		threadT := wbClampThinkingForModel(threadM, cfg.ThreadThinking)
		ui.Row().Style(style.Align(style.Center), style.Gap(8), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("子线程模型 · Threads：", "Threads:")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Width(160))
			for _, m := range wbModelCatalog {
				m := m
				if threadM == m {
					s.consoleTintedBtn("cp-tm-"+m, m, func() {})
				} else {
					s.consoleQuietBtn("cp-tm-"+m, m, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.ThreadModel = m
							c.ThreadThinking = wbClampThinkingForModel(m, c.ThreadThinking)
						})
						st.setFeedback = s.tr("已更新子线程模型", "Updated Threads model")
						s.invalidate()
					})
				}
			}
		})

		ui.Row().Style(style.Align(style.Center), style.Gap(6), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("子线程思考深度 · Effort：", "Threads Effort:")).Style(style.FontSize(12), style.TextColor(theme.Ink2), style.Width(160))
			for _, lv := range wbSupportedThinkingLevels(threadM) {
				lv := lv
				if threadT == lv {
					s.consoleTintedBtn("cp-tt-"+lv, lv, func() {})
				} else {
					s.consoleQuietBtn("cp-tt-"+lv, lv, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.ThreadModel = threadM
							c.ThreadThinking = lv
						})
						st.setFeedback = s.tr("已更新子线程思考深度", "Updated effort")
						s.invalidate()
					})
				}
			}
		})
	})
}

func (s *Shell) renderProjSettingsNotifications(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("主控与子线程通知 · Notifications", "Notifications")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("启用主控自动汇报 · Coordinator Callbacks", "Coordinator Callbacks")).Style(style.FontSize(12.5), style.FontWeight(500), style.TextColor(theme.Ink))
				ui.Text(s.tr("子线程完成或需要确认时自动唤醒主控汇总进度。", "Wake Coordinator automatically when sub-threads finish or pause.")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			lbl := s.tr("已开启", "On")
			if !cfg.CoordinatorEnabled {
				lbl = s.tr("已关闭", "Off")
			}
			s.consoleTintedBtn("cp-set-coord-tog", lbl, func() {
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.CoordinatorEnabled = !c.CoordinatorEnabled
				})
				s.invalidate()
			})
		})

		ui.Text(s.tr("子线程提醒时机 · Threads：", "Threads notify policy:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
		ui.Row().Style(style.Gap(6), style.Wrap(true)).Children(func() {
			for _, opt := range []struct{ id, lbl string }{
				{ProjNotifyNeedsYou, s.tr("仅在需要我拍板时（推荐）", "When they need you")},
				{ProjNotifyEveryReply, s.tr("每次子线程回复", "Every reply")},
				{ProjNotifyNever, s.tr("静默不打扰", "Never")},
			} {
				opt := opt
				if cfg.NotifyPolicy == opt.id {
					s.consoleTintedBtn("cp-np-"+opt.id, opt.lbl, func() {})
				} else {
					s.consoleQuietBtn("cp-np-"+opt.id, opt.lbl, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.NotifyPolicy = opt.id
						})
						s.invalidate()
					})
				}
			}
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// Mobile IM Channel Bridge Binding (Feishu & Telegram!)
	ui.Column().Style(style.Gap(10)).Children(func() {
		ui.Text(s.tr("移动渠道直连 · Feishu / Telegram Bridge", "Mobile IM Channel Bridge")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		ui.Text(s.tr("绑定后，你在外面用手机飞书或 Telegram 发消息（或甩多条链接）会直接进入此项目的 Main Chat 主控派单，并支持 /threads、/reply #1 approve 远程批复。", "Route mobile Feishu / Telegram messages directly to this Project's Coordinator and approve waiting threads from your phone.")).
			Style(style.FontSize(11.5), style.LineHeight(1.5), style.TextColor(theme.Ink3))

		feishuWild := slices.Contains(cfg.BoundChannels, "feishu:*")
		tgWild := slices.Contains(cfg.BoundChannels, "telegram:*")
		ui.Row().Style(style.Gap(8), style.Wrap(true)).Children(func() {
			fLbl := s.tr("绑定为飞书默认项目", "Bind Feishu Default")
			if feishuWild {
				fLbl = s.tr("✓ 已绑定飞书默认项目", "✓ Feishu Bound")
			}
			s.consoleTintedBtn("cp-bind-feishu", fLbl, func() {
				s.BindChannelToClaudeProject("feishu:*", p.ID, !feishuWild)
				st.setFeedback = s.tr("已更新飞书渠道绑定", "Updated Feishu binding")
				s.invalidate()
			})

			tLbl := s.tr("绑定为 Telegram 默认项目", "Bind Telegram Default")
			if tgWild {
				tLbl = s.tr("✓ 已绑定 Telegram 默认项目", "✓ Telegram Bound")
			}
			s.consoleTintedBtn("cp-bind-tg", tLbl, func() {
				s.BindChannelToClaudeProject("telegram:*", p.ID, !tgWild)
				st.setFeedback = s.tr("已更新 Telegram 渠道绑定", "Updated Telegram binding")
				s.invalidate()
			})
		})
		if len(cfg.BoundChannels) > 0 {
			ui.Text(s.tr("当前已绑定会话：", "Bound channels: ")+strings.Join(cfg.BoundChannels, ", ")).
				Style(style.Font(mono), style.FontSize(11), style.TextColor(theme.Ink3))
		}
	})
}

func (s *Shell) renderProjSettingsMemory(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Text(s.tr("初始目标 · Initial goal", "Initial goal")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		s.bindArea("cp:set:goal", &st.setGoalDraft, nil).Lines(2, 4).
			Placeholder(s.tr("这个项目希望达成的长期目标…", "What this project set out to do…")).
			Key("cp-set-goal-ta").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.FontSize(12.5),
		)
		ui.Text(s.tr("自动记忆文件 · MEMORY.md", "Auto-memory · MEMORY.md")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(6, 0, 0, 0))
		s.bindArea("cp:ctx:mem", &st.ctxMemDraft, nil).Lines(6, 11).
			Placeholder(s.tr("跨线程共享的经验、教训与业务事实…", "Shared project memory notes…")).
			Key("cp-set-mem-ta").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Font(mono), style.FontSize(12),
		)
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("cp-set-save-mem", s.tr("保存目标与记忆", "Save Goal & Memory"), func() {
				goal := s.strSig("cp:set:goal", &st.setGoalDraft).Peek()
				memBody := s.strSig("cp:ctx:mem", &st.ctxMemDraft).Peek()
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.InitialGoal = strings.TrimSpace(goal)
				})
				st.setFeedback = s.tr("已保存目标与 MEMORY.md", "Saved")
				if strings.TrimSpace(memBody) != s.ReadProjectAutoMemory(p.ID) {
					if err := s.WriteProjectAutoMemory(p.ID, memBody); err != nil {
						st.setFeedback = s.tr("保存失败：", "Could not save: ") + err.Error()
					} else if project.TeamProjectID(p.ID) {
						s.SyncTeamProjects()
					}
				}
				s.invalidate()
			})
		})
	})
}

func (s *Shell) renderProjSettingsEnvironment(p memory.ProjectMeta, cfg ClaudeProjectConfig, st *claudeProjUIState) {
	team := s.isPrimaryServerTeamProject(p.ID)
	// 1. Cloud Environment & Default Target
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Text(s.tr("云端与默认环境 · Cloud environment", "Cloud environment")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
		if team {
			ui.Text(s.tr("团队项目支持云端沙箱与本机线程混合派发；下方「你的电脑」受信目录与环境变量仅保存在你当前设备，不会同步给其他成员。", "Team projects support hybrid cloud sandbox + local Mac threads; your local folders and .env secrets below stay strictly on this device and are never shared with teammates.")).
				Key("cp-env-team-note").Style(style.FontSize(12), style.LineHeight(1.5), style.TextColor(theme.Ink2))
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
			ui.Text(s.tr("默认子线程位置：", "Default target:")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
			targets, picked := s.newThreadTargets(p.ID, cfg.DefaultTarget)
			for _, opt := range targets {
				opt := opt
				if picked == opt.id {
					s.consoleTintedBtn("cp-env-dt-"+opt.id, opt.lbl, func() {})
				} else {
					s.consoleQuietBtn("cp-env-dt-"+opt.id, opt.lbl, func() {
						_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
							c.DefaultTarget = opt.id
						})
						s.invalidate()
					})
				}
			}
		})

		// Repositories in every thread (Claude Projects 09:50)
		ui.Text(s.tr("关联代码仓库 · Repositories in every thread", "Repositories in every thread")).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(4, 0, 0, 0))
		for idx, rp := range cfg.Environment.Repos {
			idx, rp := idx, rp
			lbl := rp.URL
			if lbl == "" {
				lbl = rp.LocalPath
			}
			if rp.Branch != "" {
				lbl += " (" + rp.Branch + ")"
			}
			ui.Row().Key(fmt.Sprintf("cp-rp-%d", idx)).Style(
				style.Padding(6, 10), style.Radius(8), style.Background(theme.SurfaceLow), style.Align(style.Center),
			).Children(func() {
				ui.Text(lbl).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				s.consoleQuietBtn(fmt.Sprintf("cp-rp-del-%d", idx), "×", func() {
					_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
						if idx < len(c.Environment.Repos) {
							c.Environment.Repos = slices.Delete(c.Environment.Repos, idx, idx+1)
						}
					})
					s.invalidate()
				})
			})
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput("cp:set:repourl", &st.setRepoURL, nil).
				Placeholder(s.tr("Git 仓库 URL 或 owner/repo", "Git URL or owner/repo")).
				Key("cp-set-repourl").Style(style.Grow(1), s.consoleInputStyle())
			s.bindInput("cp:set:repolocal", &st.setRepoLocal, nil).
				Placeholder(s.tr("本地检出路径（可选）", "Local checkout path (optional)")).
				Key("cp-set-repolocal").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleTintedBtn("cp-set-repoadd", s.tr("+ 添加", "+ Add"), func() {
				u := strings.TrimSpace(s.strSig("cp:set:repourl", &st.setRepoURL).Peek())
				lp := strings.TrimSpace(s.strSig("cp:set:repolocal", &st.setRepoLocal).Peek())
				if u == "" && lp == "" {
					return
				}
				if lp != "" {
					lp = expandHomeTilde(lp)
				}
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.Environment.Repos = append(c.Environment.Repos, ClaudeProjectRepo{URL: u, LocalPath: lp})
				})
				s.setStr("cp:set:repourl", &st.setRepoURL, "")
				s.setStr("cp:set:repolocal", &st.setRepoLocal, "")
				s.invalidate()
			})
		})

		// Secret Environment Variables (.env format -> project_env_secrets.json, 0600!)
		ui.Text(s.tr("环境变量与密钥 · Environment variables (.env，独立加密存储不进 Git)", "Environment variables (.env, stored outside Git)")).
			Style(style.FontSize(12.5), style.FontWeight(600), style.TextColor(theme.Ink), style.Padding(6, 0, 0, 0))
		s.bindArea("cp:set:dotenv", &st.setDotEnvDraft, nil).Lines(3, 6).
			Placeholder("API_KEY=sk-...\nNODE_ENV=production").
			Key("cp-set-dotenv").Style(
			style.Width(style.Fill), style.Padding(8, 10), style.Radius(10),
			style.Background(theme.SurfaceLow), style.BorderWidth(1), style.BorderColor(theme.Outline),
			style.Font(mono), style.FontSize(11.5),
		)
		ui.Row().Style(style.Justify(style.End)).Children(func() {
			s.consolePrimaryBtn("cp-set-save-dotenv", s.tr("保存环境变量", "Save Env Vars"), func() {
				raw := s.strSig("cp:set:dotenv", &st.setDotEnvDraft).Peek()
				if err := s.SetProjectEnvVarsFromDotEnv(p.ID, raw); err != nil {
					st.setFeedback = err.Error()
				} else {
					st.setFeedback = s.tr("已保存环境变量（新线程自动注入）", "Saved env vars")
				}
				s.invalidate()
			})
		})
	})

	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(theme.Line))

	// 2. Your Computer & Trusted Local Folders (Claude Projects 09:50)
	ui.Column().Style(style.Gap(8)).Children(func() {
		ui.Row().Style(style.Align(style.Center)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Gap(2)).Children(func() {
				ui.Text(s.tr("你的电脑 · Your computer", "Your computer")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
				ui.Text(s.tr("关闭时本机子线程会安全挂起排队，重新开启后自动唤醒执行。", "When off, local threads queue safely and auto-resume when turned back on.")).
					Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
			})
			cLbl := s.tr("已开启 · On", "On")
			if !cfg.Environment.LocalComputerEnabled {
				cLbl = s.tr("已暂停 · Off", "Off")
			}
			s.consoleTintedBtn("cp-set-local-tog", cLbl, func() {
				var enabledNow bool
				_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
					c.Environment.LocalComputerEnabled = !c.Environment.LocalComputerEnabled
					enabledNow = c.Environment.LocalComputerEnabled
				})
				if enabledNow {
					resumed := s.ResumeQueuedLocalProjectThreads(p.ID)
					if resumed > 0 {
						st.setFeedback = fmt.Sprintf(s.tr("已唤醒 %d 个排队的本地子线程", "Resumed %d queued local threads"), resumed)
					}
				}
				s.invalidate()
			})
		})

		ui.Text(s.tr("免询问受信本地目录 · Folders Agent can use without asking", "Folders Agent can use without asking")).
			Style(style.FontSize(12), style.FontWeight(600), style.TextColor(theme.Ink2))
		for idx, dir := range cfg.Environment.TrustedFolders {
			idx, dir := idx, dir
			ui.Row().Key(fmt.Sprintf("cp-tf-%d", idx)).Style(
				style.Padding(6, 10), style.Radius(8), style.Background(theme.SurfaceLow), style.Align(style.Center),
			).Children(func() {
				ui.Text(dir).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
				s.consoleQuietBtn(fmt.Sprintf("cp-tf-del-%d", idx), "×", func() {
					_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
						if idx < len(c.Environment.TrustedFolders) {
							c.Environment.TrustedFolders = slices.Delete(c.Environment.TrustedFolders, idx, idx+1)
						}
					})
					s.invalidate()
				})
			})
		}
		addTrusted := func() {
			raw := strings.TrimSpace(s.strSig("cp:set:trustdir", &st.setTrustedDir).Peek())
			if raw == "" {
				return
			}
			exp := filepath.Clean(expandHomeTilde(raw))
			_, _ = s.UpdateClaudeProjectConfig(p.ID, func(c *ClaudeProjectConfig) {
				if !slices.Contains(c.Environment.TrustedFolders, exp) {
					c.Environment.TrustedFolders = append(c.Environment.TrustedFolders, exp)
				}
			})
			s.setStr("cp:set:trustdir", &st.setTrustedDir, "")
			s.invalidate()
		}
		ui.Row().Style(style.Gap(6), style.Align(style.Center)).Children(func() {
			s.bindInput("cp:set:trustdir", &st.setTrustedDir, nil).
				Placeholder(s.tr("输入本地文件夹路径（如 ~/Downloads）…", "Local folder path (e.g. ~/Downloads)…")).
				OnSubmit(addTrusted).Key("cp-set-trustdir").Style(style.Grow(1), s.consoleInputStyle())
			s.consoleTintedBtn("cp-set-trustadd", s.tr("+ 添加目录", "+ Add Folder"), addTrusted)
		})
	})
}
