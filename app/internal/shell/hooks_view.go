package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/store"
	"agentlite/internal/theme"
)

// ==================== HOOKS.JSON SCHEMA (MATCHES pigo/hooks.go) ====================

var hookEventNames = []string{
	"SessionStart",
	"PreToolUse",
	"PostToolUse",
	"Stop",
	"PreCompact",
}

type hookConfigDisk struct {
	Hooks []hookRuleDisk `json:"hooks"`
}

type hookRuleDisk struct {
	Event     string `json:"event"`
	Name      string `json:"name"`
	Command   string `json:"command"`
	ToolMatch string `json:"tool_match,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
	Enabled   *bool  `json:"enabled,omitempty"`
}

func (r hookRuleDisk) isEnabled() bool {
	if r.Enabled == nil {
		return true
	}
	return *r.Enabled
}

func boolPtr(v bool) *bool { return &v }

// ==================== MERGE-SAFE PER-SHELL HOOKS UI STATE ====================

type hooksUIState struct {
	addOpen   bool
	event     string
	name      string
	command   string
	toolMatch string
	timeout   string
	lastErr   string

	// mtime/size-keyed disk cache so per-frame UI rendering never re-reads hooks.json
	cacheMu      sync.Mutex
	cacheValid   bool
	cachePath    string
	cacheExists  bool
	cacheModTime time.Time
	cacheSize    int64
	cacheCfg     hookConfigDisk
}

var (
	hooksExtMu sync.Mutex
	hooksExt   = map[*Shell]*hooksUIState{}
)

func hooksViewExt(s *Shell) *hooksUIState {
	hooksExtMu.Lock()
	defer hooksExtMu.Unlock()
	st, ok := hooksExt[s]
	if !ok {
		st = &hooksUIState{
			event:   "PreToolUse",
			timeout: "5000",
		}
		hooksExt[s] = st
	}
	return st
}

// ==================== PERSISTENCE & CONTROLLER HELPERS ====================

func (s *Shell) activeHookController() agent.HookController {
	if b := s.backendForSession(s.sess.activeID); b != nil {
		if hc, ok := b.(agent.HookController); ok && hc != nil {
			return hc
		}
	}
	if s.backend != nil {
		if hc, ok := s.backend.(agent.HookController); ok && hc != nil {
			return hc
		}
	}
	return nil
}

// hooksConfigPath resolves the active <AgentDir>/hooks.json path.
func (s *Shell) hooksConfigPath() string {
	if hc := s.activeHookController(); hc != nil {
		if p := strings.TrimSpace(hc.HookConfigPath()); p != "" {
			return p
		}
	}
	if strings.TrimSpace(s.agentDir) != "" {
		return filepath.Join(strings.TrimSpace(s.agentDir), "hooks.json")
	}
	if s.dir != nil {
		return filepath.Join(s.dir.Path(), "hooks.json")
	}
	return ""
}

func cloneHookConfig(cfg hookConfigDisk) hookConfigDisk {
	out := hookConfigDisk{}
	if len(cfg.Hooks) > 0 {
		out.Hooks = make([]hookRuleDisk, len(cfg.Hooks))
		for i, r := range cfg.Hooks {
			cp := r
			if r.Enabled != nil {
				v := *r.Enabled
				cp.Enabled = &v
			}
			out.Hooks[i] = cp
		}
	}
	return out
}

func (s *Shell) loadHooksConfig() (hookConfigDisk, error) {
	var cfg hookConfigDisk
	p := s.hooksConfigPath()
	if p == "" {
		return cfg, nil
	}
	st := hooksViewExt(s)
	fi, statErr := os.Stat(p)
	if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
		return cfg, statErr
	}
	exists := statErr == nil
	var modTime time.Time
	var size int64
	if exists {
		modTime = fi.ModTime()
		size = fi.Size()
	}

	st.cacheMu.Lock()
	if st.cacheValid && st.cachePath == p && st.cacheExists == exists &&
		(!exists || (st.cacheModTime.Equal(modTime) && st.cacheSize == size)) {
		cached := cloneHookConfig(st.cacheCfg)
		st.cacheMu.Unlock()
		return cached, nil
	}
	st.cacheMu.Unlock()

	if !exists {
		st.cacheMu.Lock()
		st.cacheValid = true
		st.cachePath = p
		st.cacheExists = false
		st.cacheModTime = time.Time{}
		st.cacheSize = 0
		st.cacheCfg = hookConfigDisk{}
		st.cacheMu.Unlock()
		return cfg, nil
	}

	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return cfg, nil
		}
		return cfg, err
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return hookConfigDisk{}, err
		}
	}
	st.cacheMu.Lock()
	st.cacheValid = true
	st.cachePath = p
	st.cacheExists = true
	st.cacheModTime = modTime
	st.cacheSize = size
	st.cacheCfg = cloneHookConfig(cfg)
	st.cacheMu.Unlock()
	return cfg, nil
}

func (s *Shell) saveHooksConfig(cfg hookConfigDisk) error {
	p := s.hooksConfigPath()
	if p == "" {
		return errors.New("hooks.json path unavailable")
	}
	if cfg.Hooks == nil {
		cfg.Hooks = []hookRuleDisk{}
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := store.WriteAtomic(p, raw); err != nil {
		return err
	}
	st := hooksViewExt(s)
	st.cacheMu.Lock()
	st.cacheValid = false
	st.cacheMu.Unlock()
	return nil
}

func (s *Shell) hooksAddRule(rule hookRuleDisk) error {
	rule.Event = strings.TrimSpace(rule.Event)
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Command = strings.TrimSpace(rule.Command)
	rule.ToolMatch = strings.TrimSpace(rule.ToolMatch)
	if rule.Event == "" {
		rule.Event = "PreToolUse"
	}
	if rule.Name == "" {
		rule.Name = rule.Event + " Hook"
	}
	if rule.Command == "" {
		return errors.New(s.tr("Hook 命令不能为空", "Hook command is required"))
	}
	if rule.TimeoutMs < 0 {
		rule.TimeoutMs = 5000
	}
	if rule.Enabled == nil {
		rule.Enabled = boolPtr(true)
	}
	cfg, err := s.loadHooksConfig()
	if err != nil {
		return err
	}
	cfg.Hooks = append(cfg.Hooks, rule)
	if err := s.saveHooksConfig(cfg); err != nil {
		return err
	}
	s.invalidate()
	return nil
}

func (s *Shell) hooksToggleRule(idx int, enabled bool) error {
	cfg, err := s.loadHooksConfig()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(cfg.Hooks) {
		return fmt.Errorf("hook index %d out of range", idx)
	}
	cfg.Hooks[idx].Enabled = boolPtr(enabled)
	if err := s.saveHooksConfig(cfg); err != nil {
		return err
	}
	s.invalidate()
	return nil
}

func (s *Shell) hooksDeleteRule(idx int) error {
	cfg, err := s.loadHooksConfig()
	if err != nil {
		return err
	}
	if idx < 0 || idx >= len(cfg.Hooks) {
		return fmt.Errorf("hook index %d out of range", idx)
	}
	cfg.Hooks = slices.Delete(cfg.Hooks, idx, idx+1)
	if err := s.saveHooksConfig(cfg); err != nil {
		return err
	}
	s.invalidate()
	return nil
}

// hooksAddSafetyPresets appends a disabled-by-default PreToolUse git force-push
// guard and a disabled-by-default PostToolUse command logger to hooks.json.
func (s *Shell) hooksAddSafetyPresets() (int, error) {
	cfg, err := s.loadHooksConfig()
	if err != nil {
		return 0, err
	}
	presets := []hookRuleDisk{
		{
			Event:     "PreToolUse",
			Name:      s.tr("阻止 Git 强推守卫", "Git Force-Push Guard"),
			Command:   `grep -qE 'git[[:space:]]+push.*(--force|-f)' && { echo "Blocked git force-push by safety hook" >&2; exit 2; } || exit 0`,
			ToolMatch: "bash",
			TimeoutMs: 5000,
			Enabled:   boolPtr(false),
		},
		{
			Event:     "PostToolUse",
			Name:      s.tr("工具调用审计日志", "Tool Execution Logger"),
			Command:   `cat >> /tmp/agentlite-hooks.log; printf '\n' >> /tmp/agentlite-hooks.log`,
			ToolMatch: "",
			TimeoutMs: 3000,
			Enabled:   boolPtr(false),
		},
	}
	existing := make(map[string]bool, len(cfg.Hooks))
	for _, r := range cfg.Hooks {
		existing[strings.ToLower(strings.TrimSpace(r.Event))+"|"+strings.TrimSpace(r.Name)] = true
	}
	added := 0
	for _, p := range presets {
		key := strings.ToLower(p.Event) + "|" + p.Name
		if existing[key] {
			continue
		}
		cfg.Hooks = append(cfg.Hooks, p)
		existing[key] = true
		added++
	}
	if added > 0 {
		if err := s.saveHooksConfig(cfg); err != nil {
			return 0, err
		}
		s.invalidate()
	}
	return added, nil
}

func (s *Shell) hookEventColors(ev string) (style.Color, style.Color) {
	switch ev {
	case "PreToolUse":
		return theme.WaitBg, theme.WaitFg
	case "PostToolUse":
		return theme.OkBg, theme.OkFg
	case "PreCompact":
		return theme.RunBg, theme.RunFg
	case "Stop":
		return theme.SurfaceContainer, theme.Ink2
	default:
		return theme.SecContainer, theme.OnSecContainer
	}
}

// ==================== QUIET M3E BRIGHT HOOKS VIEW ====================

// consoleHooksView renders the Quiet M3E Bright Lifecycle Hooks manager backed
// by <AgentDir>/hooks.json and live agent.HookController execution history.
func (s *Shell) consoleHooksView() {
	st := hooksViewExt(s)
	cfgPath := s.hooksConfigPath()
	cfg, loadErr := s.loadHooksConfig()

	var history []agent.HookExecution
	if hc := s.activeHookController(); hc != nil {
		history = hc.LastTurnHooks()
	}

	s.consolePage(
		"c-hooks",
		s.tr("Hooks", "Hooks"),
		s.tr("在会话启动、工具调用前后或上下文压缩前自动运行本地 Shell 钩子（退出码 2 可拦截工具执行）。", "Run local shell hooks around session start, tool calls, and compaction (exit code 2 blocks PreToolUse / PreCompact)."),
		func() {
			s.consoleTintedBtn("hooks-preset-btn", s.tr("一键添加安全示例", "Add Safety Presets"), func() {
				added, err := s.hooksAddSafetyPresets()
				if err != nil {
					st.lastErr = err.Error()
					s.invalidate()
					return
				}
				st.lastErr = ""
				if added == 0 {
					s.viewsSetNotice(s.tr("安全示例已存在，可直接切换开关启用。", "Safety presets already exist; toggle switches to enable."))
				} else {
					s.viewsSetNotice(fmt.Sprintf(s.tr("已添加 %d 条默认关闭的安全示例 Hook，按需开启即可。", "Added %d disabled safety preset hooks."), added))
				}
			})
			s.consolePrimaryBtn("hooks-add-btn", s.tr("+ 新增 Hook", "+ New Hook"), func() {
				st.addOpen = true
				st.lastErr = ""
				s.invalidate()
			})
		},
		func() {
			// File path hint bar (Quiet M3E Filled card)
			s.consoleFilledCard("hooks-path-bar", func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					s.consolePill(s.tr("配置文件", "Config"), theme.SecContainer, theme.OnSecContainer)
					displayPath := cfgPath
					if displayPath == "" {
						displayPath = "<AgentDir>/hooks.json"
					}
					ui.Text(displayPath).Style(style.Font(mono), style.FontSize(11.5), style.TextColor(theme.Ink2), style.Grow(1), style.SingleLine(true))
					enabledCnt := 0
					for _, r := range cfg.Hooks {
						if r.isEnabled() {
							enabledCnt++
						}
					}
					s.consolePill(fmt.Sprintf(s.tr("已启用 %d / %d", "%d / %d active"), enabledCnt, len(cfg.Hooks)), theme.SurfaceContainer, theme.Ink2)
				})
				if loadErr != nil {
					ui.Text(s.tr("读取 hooks.json 失败：", "Failed to read hooks.json: ")+loadErr.Error()).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
				if st.lastErr != "" {
					ui.Text(st.lastErr).Style(style.FontSize(12), style.TextColor(theme.ErrFg))
				}
			})

			// "+ 新增 Hook" dialog: over the page (or over Settings, inside
			// 更多 → Hooks), the list under it does not move.
			if st.addOpen {
				submitHook := func() {
					name := strings.TrimSpace(s.strSig("hooks:in:name", &st.name).Peek())
					cmd := strings.TrimSpace(s.strSig("hooks:in:cmd", &st.command).Peek())
					match := strings.TrimSpace(s.strSig("hooks:in:match", &st.toolMatch).Peek())
					toStr := strings.TrimSpace(s.strSig("hooks:in:timeout", &st.timeout).Peek())
					timeoutMs := 5000
					if n, err := strconv.Atoi(toStr); err == nil && n > 0 {
						timeoutMs = n
					}
					err := s.hooksAddRule(hookRuleDisk{
						Event:     st.event,
						Name:      name,
						Command:   cmd,
						ToolMatch: match,
						TimeoutMs: timeoutMs,
						Enabled:   boolPtr(true),
					})
					if err != nil {
						st.lastErr = err.Error()
						s.invalidate()
						return
					}
					st.lastErr = ""
					st.addOpen = false
					s.setStr("hooks:in:name", &st.name, "")
					s.setStr("hooks:in:cmd", &st.command, "")
					s.setStr("hooks:in:match", &st.toolMatch, "")
					s.setStr("hooks:in:timeout", &st.timeout, "5000")
					s.viewsSetNotice(s.tr("已保存 Hook 到 hooks.json", "Hook saved to hooks.json"))
				}

				closeHookForm := func() {
					st.addOpen = false
					st.lastErr = ""
					s.invalidate()
				}
				s.consoleModalDialog("hooks-add-form", s.tr("新增生命周期 Hook", "Create Lifecycle Hook"),
					s.tr("命令通过 stdin 接收事件 JSON；退出码 2 可拦截工具执行。", "The command gets the event JSON on stdin; exit code 2 blocks the tool."),
					500, closeHookForm, func() {
						if st.lastErr != "" {
							ui.Text(st.lastErr).Key("hk-form-err").Style(style.FontSize(sgTextDesc), style.TextColor(theme.ErrFg))
						}
						// Event selector
						ui.Row().Style(style.Gap(6), style.Align(style.Center), style.Wrap(true)).Children(func() {
							ui.Text(s.tr("触发事件：", "Event:")).Style(style.FontSize(12), style.FontWeight(500), style.TextColor(theme.Ink2))
							for _, ev := range hookEventNames {
								ev := ev
								active := st.event == ev
								bg, fg := theme.SurfaceContainer, theme.Ink2
								weight := 500
								if active {
									bg, fg = theme.SecContainer, theme.OnSecContainer
									weight = 600
								}
								ui.Box().Key("hk-ev-"+ev).Style(
									style.Padding(4, 10), style.Radius(mgBtnRadius), style.Background(bg),
									style.Cursor(style.CursorPointer), style.NoShrink(true),
								).Role(ui.RoleButton).Label(ev).Children(func() {
									ui.Text(ev).Style(style.Font(mono), style.FontSize(11.5), style.FontWeight(weight), style.TextColor(fg))
								}).OnClick(func() {
									st.event = ev
									s.invalidate()
								})
							}
						})
						s.bindInput("hooks:in:name", &st.name, nil).
							Placeholder(s.tr("Hook 名称（如：命令审计）", "Hook name")).
							OnSubmit(submitHook).Key("hk-in-name").Style(style.Width(style.Fill), s.consoleInputStyle())
						ui.Row().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
							s.bindInput("hooks:in:match", &st.toolMatch, nil).
								Placeholder(s.tr("工具过滤 tool_match（如 bash，留空匹配全部）", "Tool match (optional, e.g. bash)")).
								OnSubmit(submitHook).Key("hk-in-match").Style(style.Grow(1), style.MinWidth(0), s.consoleInputStyle())
							s.bindInput("hooks:in:timeout", &st.timeout, nil).
								Placeholder(s.tr("超时 ms", "Timeout ms")).
								OnSubmit(submitHook).Key("hk-in-timeout").Style(style.Width(100), s.consoleInputStyle())
						})
						s.bindInput("hooks:in:cmd", &st.command, nil).
							Placeholder(s.tr("Shell 命令（通过 stdin 接收事件 JSON，例如：cat >> /tmp/hooks.log）", "Shell command (receives JSON payload on stdin)")).
							OnSubmit(submitHook).Key("hk-in-cmd").Style(style.Width(style.Fill), s.consoleInputStyle())
						modalFooter(func() {
							s.consoleQuietBtn("hk-cancel", s.tr("取消", "Cancel"), closeHookForm)
							s.consolePrimaryBtn("hk-save", s.tr("保存 Hook", "Save Hook"), submitHook)
						})
					})
			}

			// Configured Hooks List
			s.consoleCard("hooks-list-card", func() {
				ui.Row().Style(style.Align(style.Center)).Children(func() {
					ui.Text(fmt.Sprintf(s.tr("已配置 Hooks（%d）", "Configured Hooks (%d)"), len(cfg.Hooks))).Style(style.FontSize(14), style.FontWeight(600), style.TextColor(theme.Ink))
					ui.Spacer()
					ui.Text(s.tr("修改即时写入 hooks.json，下一轮对话自动生效", "Saved directly to hooks.json; hot-reloaded on next turn")).Style(style.FontSize(11.5), style.TextColor(theme.Ink3))
				})

				if len(cfg.Hooks) == 0 {
					s.consoleFilledCard("hooks-empty", func() {
						ui.Text(s.tr("暂未配置生命周期 Hook", "No lifecycle hooks configured yet")).Style(style.FontSize(13), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Text(s.tr("点击右上角「一键添加安全示例」快速创建默认关闭的防强推守卫与审计日志，或点击「+ 新增 Hook」自定义脚本。", "Click Add Safety Presets for a ready-to-enable force-push guard & audit logger, or create a custom hook.")).Style(style.FontSize(12), style.TextColor(theme.Ink2))
					})
				} else {
					lk := curLook()
					s.consoleList("hk-rules-list", len(cfg.Hooks), func(idx int) {
						rule := cfg.Hooks[idx]
						on := rule.isEnabled()
						evBg, evFg := s.hookEventColors(rule.Event)
						timeoutMs := rule.TimeoutMs
						if timeoutMs <= 0 {
							timeoutMs = 5000
						}
						name := strings.TrimSpace(rule.Name)
						if name == "" {
							name = rule.Event
						}

						s.consoleRow(fmt.Sprintf("hk-item-%d", idx), nil, func() {
							ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinWidth(0), style.Gap(5)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).Children(func() {
									s.consoleToggleSwitch(fmt.Sprintf("hk-sw-%d", idx), fmt.Sprintf("Toggle %s", name), on, func() {
										if err := s.hooksToggleRule(idx, !on); err != nil {
											st.lastErr = err.Error()
											s.invalidate()
										}
									})
									s.consolePill(rule.Event, evBg, evFg)
									ui.Text(name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
									if strings.TrimSpace(rule.ToolMatch) != "" {
										s.consolePill("tool:"+rule.ToolMatch, lk.TonalBg, theme.Ink2)
									}
									s.consolePill(fmt.Sprintf("%dms", timeoutMs), lk.TonalBg, theme.Ink3)
									s.consoleGhostBtn(fmt.Sprintf("hk-del-%d", idx), s.tr("删除", "Delete"), func() {
										if err := s.hooksDeleteRule(idx); err != nil {
											st.lastErr = err.Error()
											s.invalidate()
										}
									})
								})
								ui.Text(rule.Command).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.Padding(0, 0, 0, 46))
							})
						})
					})
				}
			})

			// Recent LastTurnHooks Execution History (if available)
			if len(history) > 0 {
				lk := curLook()
				s.consoleCard("hooks-history-card", func() {
					ui.Row().Style(style.Align(style.Center)).Children(func() {
						ui.Text(fmt.Sprintf(s.tr("最近一轮执行记录（%d）", "Last Turn Hook Executions (%d)"), len(history))).Style(style.FontSize(lk.Type.Heading), style.FontWeight(600), style.TextColor(theme.Ink))
						ui.Spacer()
						s.consolePill(s.tr("实时遥测", "Live"), lk.TonalBg, lk.TonalFg)
					})
					s.consoleList("hk-hist-list", len(history), func(i int) {
						execRec := history[i]
						evBg, evFg := s.hookEventColors(execRec.Event)
						stLbl, stBg, stFg := s.tr("通过", "OK"), theme.OkBg, theme.OkFg
						if execRec.Blocked {
							stLbl, stBg, stFg = s.tr("已拦截", "Blocked"), theme.ErrBg, theme.ErrFg
						} else if execRec.Error != "" {
							stLbl, stBg, stFg = s.tr("异常", "Error"), theme.WaitBg, theme.WaitFg
						}
						ts := ""
						if execRec.Timestamp > 0 {
							ts = time.UnixMilli(execRec.Timestamp).Format("15:04:05")
						}
						s.consoleRow(fmt.Sprintf("hk-hist-%d", i), nil, func() {
							ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinWidth(0), style.Gap(3)).Children(func() {
								ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
									s.consolePill(execRec.Event, evBg, evFg)
									ui.Text(execRec.Name).Style(style.FontSize(lk.Type.Body), style.FontWeight(600), style.TextColor(theme.Ink), style.Grow(1), style.SingleLine(true))
									s.consolePill(stLbl, stBg, stFg)
									ui.Text(fmt.Sprintf("%dms", execRec.DurationMs)).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
									if ts != "" {
										ui.Text(ts).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3))
									}
								})
								if execRec.Command != "" {
									ui.Text(execRec.Command).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink3), style.SingleLine(true))
								}
								if execRec.Error != "" {
									ui.Text(execRec.Error).Style(style.FontSize(lk.Type.Meta), style.TextColor(theme.ErrFg))
								}
							})
						})
					})
				})
			}
		},
	)
}
