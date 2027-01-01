package shell

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/control"
	"agentlite/internal/modules"
	"agentlite/internal/theme"
)

const (
	hubInstalled = iota
	hubMarket
	hubLocal
	hubSources
)

// Like extUI, drafts belong to one Shell. Only UI callbacks mutate them.
type modulesHub struct {
	*Shell
	tab               int
	editing, removing string
	grant             modules.ModuleGrant
	busy, problem     string

	query     string
	results   []modules.MarketplaceModule
	searchErr error
	cancel    context.CancelFunc
	request   int
	review    string
	detail    string
	previews  map[string]modules.ManifestV2

	path                                string
	local                               *modules.ManifestV2
	sourceName, sourceURL, sourcePubKey string
}

var moduleHubs sync.Map

func (s *Shell) consoleModulesHub() {
	value, _ := moduleHubs.LoadOrStore(s, &modulesHub{Shell: s})
	h := value.(*modulesHub)
	mods := s.moduleRegistry().All()
	tabs := []string{
		fmt.Sprintf(s.tr("已安装 (%d)", "Installed (%d)"), len(mods)),
		s.tr("商店 Marketplace", "Marketplace"), s.tr("本地导入", "Local import"), s.tr("来源管理", "Sources"),
	}
	body := func() {
		ui.Row().Key("ext-mod-tabs").Role(ui.RoleTabList).Style(style.Wrap(true), style.Gap(8), style.Align(style.Center)).Children(func() {
			for i, title := range tabs {
				btn := s.consoleQuietBtn
				if h.tab == i {
					btn = s.consolePrimaryBtn
				}
				tab := btn(fmt.Sprintf("ext-mod-tab-%d", i), title, func() { h.selectTab(i) })
				if i == hubInstalled {
					tab.Label(s.tr("已安装", "Installed"))
				}
			}
		})
		if h.problem != "" {
			ui.Text(h.problem).Style(style.TextColor(theme.ErrFg), style.FontSize(curLook().Type.Meta))
		}
		if h.busy != "" {
			hubHeading(h.busy)
			return
		}
		switch h.tab {
		case hubMarket:
			h.market(mods)
		case hubLocal:
			h.localImport()
		case hubSources:
			h.sources()
		default:
			h.installed(mods)
		}
	}
	sub := s.tr("管理模组页面、项目分类和原生动作。模组代码与私有数据受防篡改保护。", "Manage module pages, project categories and native actions. Module code and private data are tamper-protected.")
	if inSettingsKit() {
		s.settingsInlinePage("c-ext-modules", sub, nil, body)
		return
	}
	s.consolePage("c-ext-modules", s.tr("模组", "Modules"), sub, nil, body)
}

func hubRow(body func()) {
	ui.Row().Style(style.Gap(8), style.Align(style.Center), style.Wrap(true)).Children(body)
}

func hubHeading(text string) {
	ui.Text(text).Style(style.FontSize(curLook().Type.Body), style.FontWeight(600), style.TextColor(theme.Ink))
}

func hubNote(text string) {
	if text != "" {
		ui.Text(text).Style(style.FontSize(curLook().Type.Meta), style.LineHeight(1.4), style.TextColor(theme.Ink2))
	}
}

func (h *modulesHub) selectTab(tab int) {
	if h.busy != "" {
		return
	}
	h.stopRequest()
	h.tab, h.problem = tab, ""
	h.editing, h.removing = "", ""
	h.review, h.detail, h.local = "", "", nil
	h.results, h.previews, h.searchErr = nil, nil, nil
	if tab == hubMarket {
		h.search()
	}
	h.invalidate()
}

func (h *modulesHub) installed(mods []AgentLiteModule) {
	s := h.Shell
	hubRow(func() {
		s.consoleQuietBtn("ext-mod-reload", s.tr("重新扫描 modules/", "Reload modules/"), func() {
			n := s.moduleRegistry().ReloadFromDisk(s.modulesDir())
			s.syncModuleSkills()
			h.editing, h.removing = "", ""
			s.viewsSetNotice(fmt.Sprintf(s.tr("已扫描模块目录，加载 %d 个本地模块", "Loaded %d disk modules"), n))
		})
		s.consoleTintedBtn("ext-mod-shop", s.tr("前往商店", "Browse Marketplace"), func() { h.selectTab(hubMarket) })
		s.consoleQuietBtn("ext-mod-import", s.tr("本地导入", "Local import"), func() { h.selectTab(hubLocal) })
		s.consoleQuietBtn("ext-mod-scaffold", s.tr("生成开发模板 (SDK)", "Generate SDK Template"), func() {
			outDir, err := s.ScaffoldModuleTemplate("", "intranet-helper", s.tr("内网业务助手模块", "Intranet Helper Module"))
			if err != nil {
				h.problem = err.Error()
				s.invalidate()
				return
			}
			s.copyText(outDir)
			h.selectTab(hubLocal)
			s.setStr("mod-local-path", &h.path, outDir)
			h.previewLocal()
			s.viewsSetNotice(s.tr("已生成 Module 开发模板并载入预览（路径已复制）：", "Generated Module SDK template & loaded preview (path copied): ") + outDir)
		})
	})
	if len(mods) == 0 {
		s.consoleCard("ext-mod-list", func() {
			hubNote(s.tr("尚未安装模组。可前往商店或导入本地模组包。", "No modules installed. Browse Marketplace or import a local package."))
		})
		return
	}
	s.renderSettingsCardGrid("ext-mod-grid", s.currentSurfaceHost(), 560, len(mods), func(i int) {
		m := mods[i]
		lk := curLook()
		ui.Column().Key("ext-mod-" + m.ID).Style(settingsGridCardStyle(lk, false)).Children(func() {
			withContainerDepth(1, func() {
				h.installedModule(m)
			})
		})
	}, nil)
}

func (h *modulesHub) installedModule(m AgentLiteModule) {
	s, lk := h.Shell, curLook()
	hubRow(func() {
		s.consoleToggleSwitch("ext-mod-sw-"+m.ID, "Toggle "+m.Name, m.Enabled, func() {
			// SetEnabled updates existing records only. SDK and manually
			// copied modules may not have one until their first toggle.
			store := s.moduleRuntime().state
			if _, ok, err := store.GetInstalled(m.ID); err != nil {
				s.viewsSetNotice(err.Error())
				return
			} else if !ok {
				if err := store.SetInstalled(modules.InstalledRecord{ID: m.ID, Version: m.Version, SourceKind: m.SourceKind, Enabled: !m.Enabled}); err != nil {
					s.viewsSetNotice(err.Error())
					return
				}
			}
			s.moduleRegistry().SetEnabled(m.ID, !m.Enabled)
			s.syncModuleSkills()
			s.invalidate()
		})
		hubHeading(m.Name)
		if m.Version != "" {
			s.consolePill("v"+m.Version, lk.TonalBg, theme.Ink2)
		}
		switch {
		case m.SourcePath == "":
			s.consolePill("Go SDK", theme.OkBg, theme.OkFg)
		case m.SourceKind == modules.SourceMarketplace:
			s.consolePill(s.tr("商店", "Marketplace"), lk.Accent.Container, lk.Accent.OnContainer)
		default:
			s.consolePill(s.tr("本地导入", "Local import"), lk.Accent.Container, lk.Accent.OnContainer)
		}
		switch m.TrustLevel {
		case modules.TrustOfficial:
			s.consolePill(s.tr("官方 Ed25519 签名", "Official Ed25519"), theme.OkBg, theme.OkFg)
		case modules.TrustSigned:
			s.consolePill(s.tr("Ed25519 已签名", "Ed25519 signed"), lk.Accent.Container, lk.Accent.OnContainer)
		}
		if m.PendingRestart {
			s.consolePill(s.tr("重启后生效", "Restart required"), theme.WaitBg, theme.WaitFg)
		}
		if sn := strings.TrimSpace(m.SkillName); sn != "" {
			s.consolePill("SKILL · "+sn, lk.TonalBg, lk.TonalFg)
		} else if strings.TrimSpace(m.SkillMarkdown) != "" {
			s.consolePill("SKILL", lk.TonalBg, lk.TonalFg)
		}
		if len(m.Actions) > 0 {
			s.consolePill(fmt.Sprintf(s.tr("%d 个原生动作", "%d Actions"), len(m.Actions)), lk.TonalBg, theme.Ink2)
		}
		s.consolePill(s.tr("防篡改", "Tamper-proof"), lk.TonalBg, theme.Ink2)
	})
	hubNote(m.Description)
	if len(m.Categories) > 0 {
		var names []string
		for _, c := range m.Categories {
			names = append(names, c.Label)
		}
		hubNote(s.tr("项目分类扩展：", "Project categories: ") + strings.Join(names, " · "))
	}
	if len(m.Actions) > 0 {
		hubRow(func() {
			hubNote(s.tr("原生动作 API", "Native Actions"))
			for _, act := range m.Actions {
				label := act.Name
				if act.ReadOnly {
					label += " · RO"
				}
				s.consolePill(label, lk.TonalBg, theme.Ink2)
			}
		})
	}
	if len(m.Pages) > 0 || m.SourcePath != "" {
		hubRow(func() {
			for _, pg := range m.Pages {
				s.consoleTintedBtn("ext-mod-pg-"+m.ID+"-"+pg.ID, pg.Title+" →", func() {
					if !m.Enabled {
						s.viewsSetNotice(s.tr("请先启用模块", "Enable this module first"))
						return
					}
					s.console.activeModuleID, s.console.activeModulePageID = m.ID, pg.ID
					s.consoleSwitchView(cViewModulePage)
				})
			}
			if m.SourcePath == "" {
				return
			}
			for _, ver := range s.RetainedModuleVersions(m.ID) {
				if ver == m.Version {
					continue
				}
				targetVer := ver
				s.consoleQuietBtn("ext-mod-rollback-"+m.ID+"-"+targetVer, fmt.Sprintf(s.tr("回滚至 v%s", "Rollback to v%s"), targetVer), func() {
					h.mutate(s.tr("正在回滚版本…", "Rolling back…"), func() error {
						_, err := s.RollbackModule(m.ID, targetVer)
						return err
					}, func() {
						s.viewsSetNotice(fmt.Sprintf(s.tr("%s 已回滚至 v%s", "%s rolled back to v%s"), m.Name, targetVer))
					})
				})
				break
			}
			s.consoleQuietBtn("ext-mod-grant-"+m.ID, s.tr("权限与额度", "Permissions & quota"), func() {
				if h.editing == m.ID {
					h.editing = ""
				} else {
					h.editing, h.removing = m.ID, ""
					h.grant = s.ModuleGrantFor(m.ID)
				}
				s.invalidate()
			})
			s.consoleMutedGhostBtn("ext-mod-remove-"+m.ID, s.tr("卸载", "Uninstall"), true, func() {
				h.removing, h.editing = m.ID, ""
				s.invalidate()
			})
		})
	}
	if m.SourcePath != "" && h.editing == m.ID {
		h.editGrant(m)
	}
	if m.SourcePath != "" && h.removing == m.ID {
		hubNote(fmt.Sprintf(s.tr("卸载 %s？清空后无法恢复模块的私有数据。", "Uninstall %s? Clearing private data cannot be undone."), m.Name))
		hubRow(func() {
			remove := func(purge bool) {
				h.mutate(s.tr("正在卸载…", "Uninstalling…"), func() error { return s.UninstallModule(m.ID, purge) }, func() {
					// A disabled override belongs to the removed installation.
					reg := s.moduleRegistry()
					reg.mu.Lock()
					delete(reg.disabledIDs, m.ID)
					reg.mu.Unlock()
					h.removing = ""
					s.viewsSetNotice(s.tr("已卸载 ", "Uninstalled ") + m.Name)
				})
			}
			s.consoleQuietBtn("ext-mod-keep-"+m.ID, s.tr("卸载（保留数据）", "Uninstall and keep data"), func() { remove(false) })
			s.consoleMutedGhostBtn("ext-mod-purge-"+m.ID, s.tr("卸载并清空数据", "Uninstall and clear data"), true, func() { remove(true) })
			s.consoleTintedBtn("ext-mod-cancel-"+m.ID, s.tr("取消", "Cancel"), func() { h.removing = ""; s.invalidate() })
		})
	}
}

func (h *modulesHub) grantSwitches(allowNative bool) {
	hubRow(func() {
		items := []struct{ key, label string }{
			{"llm", "LLM"},
			{"project_read", h.tr("项目读取", "Project read")},
		}
		if allowNative {
			items = append(items, struct{ key, label string }{
				"native_execution",
				h.tr("本机后端进程（高风险）", "Local sidecar (high risk)"),
			})
		}
		for _, p := range items {
			on := hasGrantPermission(h.grant, p.key)
			h.consoleToggleSwitch("mod-grant-"+p.key, h.tr("授予", "Allow ")+p.label, on, func() {
				perms := h.grant.GrantedPermissions
				if on {
					perms = slices.DeleteFunc(perms, func(v string) bool { return strings.EqualFold(strings.TrimSpace(v), p.key) })
				} else {
					perms = append(perms, p.key)
				}
				h.grant.GrantedPermissions = perms
				h.invalidate()
			})
			hubNote(p.label)
		}
	})
}

func (h *modulesHub) editGrant(m AgentLiteModule) {
	u := h.ModuleUsageFor(m.ID)
	hubNote(fmt.Sprintf(h.tr("今日已用 %d / %d Token", "Today · %d / %d tokens"), u.UsedTokens, u.DailyTokenLimit))
	isSidecar := strings.EqualFold(m.Backend.Type, "sidecar") || m.Permissions.NativeExecution
	if isSidecar {
		st := h.SidecarStatus(m.ID)
		statusTxt := h.tr("Sidecar 待命", "Sidecar idle")
		switch st.State {
		case "running":
			statusTxt = fmt.Sprintf(h.tr("Sidecar 运行中 · PID %d", "Sidecar running · PID %d"), st.PID)
		case "starting":
			statusTxt = h.tr("Sidecar 启动中…", "Sidecar starting…")
		case "failed":
			statusTxt = h.tr("Sidecar 异常：", "Sidecar failed: ") + st.LastError
		}
		hubRow(func() {
			hubNote(statusTxt)
			if st.State == "running" || st.State == "failed" {
				h.consoleQuietBtn("mod-sidecar-reset-"+m.ID, h.tr("停止/重置后端", "Stop / Reset sidecar"), func() {
					h.resetModuleSidecar(m.ID)
					h.viewsSetNotice(h.tr("已重置模块后端进程", "Module sidecar reset"))
					h.invalidate()
				})
			}
		})
	}
	h.grantSwitches(isSidecar)
	hubRow(func() {
		hubNote(h.tr("每日 Token 上限", "Daily token limit"))
		for _, n := range []int{10000, 50000, 200000} {
			label := fmt.Sprintf("%dK", n/1000)
			btn := h.consoleQuietBtn
			if h.grant.DailyTokenLimit == n {
				btn = h.consoleTintedBtn
			}
			btn("mod-budget-"+label, label, func() { h.grant.DailyTokenLimit = n; h.invalidate() })
		}
		h.consolePrimaryBtn("mod-grant-save", h.tr("保存", "Save"), func() {
			g := h.grant
			g.ApprovedAt = time.Now().UTC()
			h.mutate(h.tr("正在保存…", "Saving…"), func() error { return h.UpdateModuleGrant(g) }, func() {
				h.viewsSetNotice(h.tr("权限与额度已更新", "Permissions and quota updated"))
			})
		})
	})
}

// Runtime mutations synchronously dispatch back to the window. Never block
// its event loop waiting for them. Headless shells have no window dispatcher.
func (h *modulesHub) mutate(label string, work func() error, done func()) {
	if h.busy != "" {
		return
	}
	h.busy, h.problem = label, ""
	h.invalidate()
	finish := func(err error) {
		h.busy = ""
		if err != nil {
			h.problem = err.Error()
		} else {
			done()
		}
	}
	if h.panel == nil {
		h.onMain(func() { finish(work()) })
		return
	}
	go func() {
		err := work()
		h.onMain(func() { finish(err) })
	}()
}

// A superseded search or preview must never publish into a newer review.
func (h *modulesHub) stopRequest() {
	if h.cancel != nil {
		h.cancel()
		h.cancel = nil
	}
	h.request++
}

func (h *modulesHub) fetch(work func(context.Context) func()) {
	h.stopRequest()
	id := h.request
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	h.cancel = cancel
	h.problem = ""
	h.invalidate()
	go func() {
		defer cancel()
		apply := work(ctx)
		h.onMain(func() {
			if id == h.request {
				h.cancel = nil
				apply()
			}
		})
	}()
}

func (h *modulesHub) search() {
	query := strings.TrimSpace(h.query)
	h.review, h.detail, h.results, h.searchErr = "", "", nil, nil
	h.previews = make(map[string]modules.ManifestV2)
	h.fetch(func(ctx context.Context) func() {
		items, err := h.SearchMarketplace(ctx, query)
		return func() { h.results, h.searchErr = items, err }
	})
}

func formatModuleBytes(n int64) string {
	if n <= 0 {
		return ""
	}
	const mb = 1024 * 1024
	if n >= mb {
		return fmt.Sprintf("%.1f MB", float64(n)/float64(mb))
	}
	if n >= 1024 {
		return fmt.Sprintf("%.0f KB", float64(n)/1024.0)
	}
	return fmt.Sprintf("%d B", n)
}

func (h *modulesHub) trustBadge(trust string) {
	lk := curLook()
	switch trust {
	case modules.TrustOfficial:
		h.consolePill(h.tr("官方 Ed25519 签名", "Official Ed25519"), theme.OkBg, theme.OkFg)
	case modules.TrustSigned:
		h.consolePill(h.tr("Ed25519 已签名", "Ed25519 signed"), lk.Accent.Container, lk.Accent.OnContainer)
	case modules.TrustInvalid:
		h.consolePill(h.tr("签名校验失败", "Invalid signature"), theme.ErrBg, theme.ErrFg)
	}
}

func (h *modulesHub) beginReleaseReview(m modules.MarketplaceModule, rel modules.ReleaseSpec) {
	h.review = m.ID
	h.stopRequest()
	h.problem = ""
	if preview, ready := h.previews[m.ID]; ready {
		h.prepareGrant(preview)
		h.invalidate()
		return
	}
	h.fetch(func(ctx context.Context) func() {
		p, err := h.releasePreview(ctx, m, rel)
		return func() {
			if err != nil {
				h.problem = err.Error()
				h.review = ""
				return
			}
			h.previews[m.ID] = p
			h.prepareGrant(p)
		}
	})
}

func (h *modulesHub) openMarketDetail(m modules.MarketplaceModule) {
	h.detail = m.ID
	h.problem = ""
	// Auto-inspect manifest for local file:// packages or compact archives (<= 2 MiB)
	// without stalling slow connections on 25+ MB optional engine downloads.
	if _, ready := h.previews[m.ID]; !ready {
		if rel, ok := m.LatestRelease(); ok && (strings.HasPrefix(rel.URL, "file://") || (rel.SizeBytes > 0 && rel.SizeBytes <= 2<<20)) {
			h.fetch(func(ctx context.Context) func() {
				p, err := h.releasePreview(ctx, m, rel)
				return func() {
					if err == nil {
						h.previews[m.ID] = p
					}
				}
			})
			return
		}
	}
	h.invalidate()
}

func (h *modulesHub) market(mods []AgentLiteModule) {
	installed := make(map[string]AgentLiteModule, len(mods))
	for _, m := range mods {
		installed[m.ID] = m
	}
	if h.detail != "" {
		for _, m := range h.results {
			if m.ID == h.detail {
				h.marketDetail(m, installed[m.ID])
				return
			}
		}
		h.detail = ""
	}
	hubRow(func() {
		h.bindInput("mod-market-query", &h.query, nil).Placeholder(h.tr("按名称、作者或标签搜索", "Search by name, author or tag")).OnSubmit(h.search).
			Key("mod-market-query").Label(h.tr("搜索模块", "Search modules")).Style(h.consoleInputStyle(), style.Grow(1), style.MinWidth(180))
		h.consolePrimaryBtn("mod-market-refresh", h.tr("刷新商店", "Refresh Marketplace"), h.search)
	})
	if h.cancel != nil && h.review == "" {
		hubNote(h.tr("正在加载商店…", "Loading Marketplace…"))
		return
	}
	if h.searchErr != nil {
		h.consoleCard("mod-market-err", func() {
			errMsg := h.searchErr.Error()
			if strings.Contains(errMsg, "404") && strings.Contains(errMsg, "official") {
				hubHeading(h.tr("官方远端商店索引尚未上线", "Official remote registry is not published yet"))
				hubNote(h.tr("当前默认官方源返回 404。你可以前往「来源管理」添加自定义静态 registry.json（支持 https:// 或本地 file://），或直接使用「本地导入」安装 .almod 模块包。", "The default official registry URL returned 404. Add a custom static registry.json (https:// or local file://) in Sources, or install a .almod package via Local import."))
			} else {
				hubHeading(h.tr("加载商店失败", "Failed to load Marketplace"))
			}
			ui.Text(errMsg).Style(style.Font(mono), style.FontSize(curLook().Type.Caption), style.TextColor(theme.ErrFg))
			hubRow(func() {
				h.consoleQuietBtn("mod-market-retry", h.tr("重试", "Retry"), h.search)
				h.consoleTintedBtn("mod-market-goto-sources", h.tr("前往来源管理", "Manage sources"), func() { h.selectTab(hubSources) })
				h.consoleQuietBtn("mod-market-goto-local", h.tr("本地导入", "Local import"), func() { h.selectTab(hubLocal) })
			})
		})
	} else if len(h.results) == 0 {
		hubNote(h.tr("没有匹配的模块，请更换关键词或检查已启用的来源。", "No matches. Try another search or check enabled sources."))
	}
	for _, m := range h.results {
		h.consoleCard("mod-market-"+m.ID, func() { h.marketCard(m, installed[m.ID]) })
	}
}

func (h *modulesHub) marketCard(m modules.MarketplaceModule, current AgentLiteModule) {
	lk := curLook()
	rel, available := m.LatestRelease()
	status := m.StatusFor(control.AppVersion, current.Version)
	hubRow(func() {
		name := m.Name
		if name == "" {
			name = m.ID
		}
		hubHeading(name)
		if available {
			h.consolePill("v"+rel.Version, lk.TonalBg, lk.TonalFg)
		}
		if m.Category != "" {
			h.consolePill(m.Category, lk.TonalBg, theme.Ink2)
		}
		if sz := formatModuleBytes(rel.SizeBytes); sz != "" {
			h.consolePill(sz, lk.TonalBg, theme.Ink2)
		}
		h.trustBadge(m.TrustLevel)
		hubNote(m.Author)
		switch status {
		case modules.StatusInstalled:
			h.consolePill(h.tr("已安装", "Installed"), theme.OkBg, theme.OkFg)
		case modules.StatusHostTooOld:
			h.consolePill(h.tr("需升级宿主", "Host update required"), theme.WaitBg, theme.WaitFg)
		case modules.StatusUpdateAvailable:
			h.consolePill(h.tr("可更新", "Update available"), lk.Accent.Container, lk.Accent.OnContainer)
		default:
			h.consolePill(h.tr("未安装", "Not installed"), lk.TonalBg, theme.Ink2)
		}
	})
	hubNote(m.Description)
	if len(m.Tags) > 0 {
		hubNote("#" + strings.Join(m.Tags, "  #"))
	}
	preview, ready := h.previews[m.ID]
	hubRow(func() {
		if ready {
			h.permissionPills(preview)
		} else if status == modules.StatusInstalled && current.Version == rel.Version {
			h.permissionPills(modules.ManifestV2{Permissions: current.Permissions})
		} else {
			h.consolePill(h.tr("私有存储", "Private storage"), lk.TonalBg, lk.TonalFg)
		}
		h.consoleQuietBtn("mod-market-detail-"+m.ID, h.tr("查看详情", "Details"), func() { h.openMarketDetail(m) })
		if !available {
			hubNote(h.tr("暂无可用版本", "No release available"))
			return
		}
		if h.review == m.ID {
			return
		}
		if status == modules.StatusHostTooOld {
			minimum := rel.MinHostVersion
			if !modules.HostVersionSatisfies(minimum, m.MinHostVersion) {
				minimum = m.MinHostVersion
			}
			hubNote("Agent Lite ≥ " + minimum)
			return
		}
		if status == modules.StatusInstalled {
			return
		}
		open := func() { h.beginReleaseReview(m, rel) }
		if !ready {
			h.consoleQuietBtn("mod-market-perms-"+m.ID, h.tr("查看申请权限", "Review permissions"), open)
		}
		label := h.tr("安装", "Install")
		if status == modules.StatusUpdateAvailable {
			label = h.tr("更新", "Update")
		}
		h.consolePrimaryBtn("mod-market-install-"+m.ID, label, open)
	})
	if h.review != m.ID {
		return
	}
	h.renderReleaseReviewPanel(m, rel, preview, ready)
}

func (h *modulesHub) renderReleaseReviewPanel(m modules.MarketplaceModule, rel modules.ReleaseSpec, preview modules.ManifestV2, ready bool) {
	hubHeading(h.tr("安装前权限确认", "Review permissions before installing"))
	hubNote(m.ID + " · v" + rel.Version + " · " + rel.URL)
	if !ready {
		hubNote(h.tr("正在校验安装包（SHA-256 + Ed25519）并读取权限…", "Verifying package (SHA-256 + Ed25519) and reading permissions…"))
	} else {
		h.installPermissions(strings.EqualFold(preview.Backend.Type, "sidecar") || preview.Permissions.NativeExecution)
	}
	hubRow(func() {
		if ready {
			h.consolePrimaryBtn("mod-market-confirm-"+m.ID, h.tr("确认安装", "Confirm install"), func() {
				h.install(func(g *modules.ModuleGrant) (modules.InstalledRecord, error) {
					return h.InstallModuleFromMarketplace(context.Background(), m, rel, g)
				})
			})
		}
		h.consoleQuietBtn("mod-market-cancel-"+m.ID, h.tr("取消", "Cancel"), func() {
			h.stopRequest()
			h.review, h.problem = "", ""
			h.invalidate()
		})
	})
}

func (h *modulesHub) marketDetail(m modules.MarketplaceModule, current AgentLiteModule) {
	lk := curLook()
	rel, available := m.LatestRelease()
	status := m.StatusFor(control.AppVersion, current.Version)
	preview, ready := h.previews[m.ID]

	hubRow(func() {
		h.consoleQuietBtn("mod-detail-back", "←", func() {
			h.stopRequest()
			h.detail, h.review, h.problem = "", "", ""
			h.invalidate()
		})
		name := m.Name
		if name == "" {
			name = m.ID
		}
		hubHeading(name)
		if available {
			h.consolePill("v"+rel.Version, lk.TonalBg, lk.TonalFg)
		}
		h.trustBadge(m.TrustLevel)
		switch status {
		case modules.StatusInstalled:
			h.consolePill(h.tr("已安装", "Installed"), theme.OkBg, theme.OkFg)
		case modules.StatusHostTooOld:
			h.consolePill(h.tr("需升级宿主", "Host update required"), theme.WaitBg, theme.WaitFg)
		case modules.StatusUpdateAvailable:
			h.consolePill(h.tr("可更新", "Update available"), lk.Accent.Container, lk.Accent.OnContainer)
		default:
			h.consolePill(h.tr("未安装", "Not installed"), lk.TonalBg, theme.Ink2)
		}
		if available && status != modules.StatusInstalled && status != modules.StatusHostTooOld && h.review != m.ID {
			label := h.tr("安装模组", "Install module")
			if status == modules.StatusUpdateAvailable {
				label = h.tr("更新模组", "Update module")
			}
			h.consolePrimaryBtn("mod-detail-install-"+m.ID, label, func() { h.beginReleaseReview(m, rel) })
		}
	})

	h.consoleCard("mod-detail-hero-"+m.ID, func() {
		hubNote(m.Description)
		hubRow(func() {
			if m.Author != "" {
				h.consolePill(h.tr("发布者：", "Publisher: ")+m.Author, lk.TonalBg, theme.Ink2)
			}
			if m.Category != "" {
				h.consolePill(m.Category, lk.TonalBg, theme.Ink2)
			}
			if m.License != "" {
				h.consolePill(m.License, lk.TonalBg, theme.Ink2)
			}
			if sz := formatModuleBytes(rel.SizeBytes); sz != "" {
				h.consolePill(h.tr("包体积：", "Size: ")+sz, lk.TonalBg, theme.Ink2)
			}
			minHost := rel.MinHostVersion
			if minHost == "" {
				minHost = m.MinHostVersion
			}
			if minHost != "" {
				h.consolePill("Agent Lite ≥ "+minHost, lk.TonalBg, theme.Ink2)
			}
			if rel.PublishedAt != "" {
				h.consolePill(rel.PublishedAt, lk.TonalBg, theme.Ink2)
			}
		})
		if len(m.Tags) > 0 {
			hubNote("#" + strings.Join(m.Tags, "  #"))
		}
		if available && len(rel.SHA256) >= 16 {
			shortSHA := rel.SHA256[:12] + "…" + rel.SHA256[len(rel.SHA256)-6:]
			hubRow(func() {
				ui.Text("SHA-256: " + shortSHA).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink2))
				if len(rel.PublicKey) >= 16 && m.TrustLevel != modules.TrustUnsigned {
					shortPub := rel.PublicKey[:10] + "…" + rel.PublicKey[len(rel.PublicKey)-6:]
					ui.Text("Ed25519 PubKey: " + shortPub).Style(style.Font(mono), style.FontSize(lk.Type.Caption), style.TextColor(theme.Ink2))
				}
				h.consoleQuietBtn("mod-detail-copy-sha-"+m.ID, h.tr("复制 SHA-256", "Copy SHA-256"), func() {
					h.copyText(rel.SHA256)
					h.viewsSetNotice(h.tr("已复制安装包 SHA-256 摘要", "Copied package SHA-256"))
				})
			})
		}
		if h.review == m.ID {
			h.renderReleaseReviewPanel(m, rel, preview, ready)
		}
	})

	if len(m.Highlights) > 0 || strings.TrimSpace(m.Readme) != "" {
		h.consoleCard("mod-detail-readme-"+m.ID, func() {
			if len(m.Highlights) > 0 {
				hubHeading(h.tr("核心能力亮点", "Highlights"))
				for _, item := range m.Highlights {
					hubNote("• " + item)
				}
			}
			if md := strings.TrimSpace(m.Readme); md != "" {
				hubHeading(h.tr("详细介绍", "Overview"))
				for _, line := range strings.Split(md, "\n") {
					trimmed := strings.TrimSpace(line)
					if trimmed == "" {
						continue
					}
					if strings.HasPrefix(trimmed, "### ") {
						hubHeading(strings.TrimPrefix(trimmed, "### "))
					} else {
						hubNote(strings.ReplaceAll(trimmed, "**", ""))
					}
				}
			}
		})
	}

	h.consoleCard("mod-detail-caps-"+m.ID, func() {
		hubHeading(h.tr("权限声明与组件清单", "Permissions & package manifest"))
		if ready {
			hubRow(func() { h.permissionPills(preview) })
			if len(preview.Pages) > 0 {
				var titles []string
				for _, pg := range preview.Pages {
					titles = append(titles, pg.Title)
				}
				hubNote(h.tr("工作台页面：", "Pages: ") + strings.Join(titles, " · "))
			}
			if len(preview.Actions) > 0 {
				hubRow(func() {
					hubNote(h.tr("动作接口：", "Actions:"))
					for _, act := range preview.Actions {
						lbl := act.Name
						if act.ReadOnly || act.Risk == "read" {
							lbl += " · RO"
						}
						h.consolePill(lbl, lk.TonalBg, theme.Ink2)
					}
				})
			}
			if len(preview.Collections) > 0 {
				var cols []string
				for _, c := range preview.Collections {
					cols = append(cols, c.Name)
				}
				hubNote(h.tr("结构化数据表：", "Collections: ") + strings.Join(cols, ", "))
			}
		} else if status == modules.StatusInstalled && current.Version == rel.Version {
			hubRow(func() { h.permissionPills(modules.ManifestV2{Permissions: current.Permissions}) })
		} else if available {
			hubNote(h.tr("安装包默认仅拥有独立私有存储空间；点击下方按钮可在线下载校验安装包并透视完整 module.json 权限清单。", "Modules start with isolated private storage only. Verify the archive below to inspect its full module.json manifest."))
			hubRow(func() {
				h.consoleQuietBtn("mod-detail-inspect-"+m.ID, h.tr("校验安装包并预览权限清单", "Verify package & inspect manifest"), func() {
					h.beginReleaseReview(m, rel)
				})
			})
		}
	})

	if len(m.Releases) > 0 {
		h.consoleCard("mod-detail-releases-"+m.ID, func() {
			hubHeading(h.tr("版本记录与变更日志", "Release history & changelog"))
			for _, r := range m.Releases {
				r := r
				hubRow(func() {
					h.consolePill("v"+r.Version, lk.TonalBg, lk.TonalFg)
					if r.PublishedAt != "" {
						hubNote(r.PublishedAt)
					}
					if sz := formatModuleBytes(r.SizeBytes); sz != "" {
						hubNote(sz)
					}
					if trust, verr := modules.VerifyReleaseSignature(m, r); verr == nil {
						h.trustBadge(trust)
					} else {
						h.trustBadge(modules.TrustInvalid)
					}
				})
				if r.Changelog != "" {
					hubNote(r.Changelog)
				}
			}
		})
	}
}

func (h *modulesHub) permissionPills(m modules.ManifestV2) {
	lk := curLook()
	pill := func(label string) { h.consolePill(label, lk.Accent.Container, lk.Accent.OnContainer) }
	p := m.Permissions
	storage := h.tr("私有存储", "Private storage")
	if p.Storage.MaxMB > 0 {
		storage += fmt.Sprintf(" · %d MB", p.Storage.MaxMB)
	}
	pill(storage)
	if hasGrantPermission(defaultGrantForManifest(m), "llm") || slices.ContainsFunc(m.Actions, func(a modules.ActionSpec) bool { return a.Handler == "llm" || a.LLMPrompt != "" }) {
		pill("LLM")
	}
	if p.ProjectRead.Scope != "" {
		pill(h.tr("项目读取", "Project read") + " · " + p.ProjectRead.Scope)
	}
	if p.LAN {
		pill(h.tr("局域网", "LAN"))
	}
	if p.NativeExecution {
		pill(h.tr("本机执行", "Native execution"))
	}
	for _, host := range p.Network.Hosts {
		pill(host)
	}
}

func (h *modulesHub) prepareGrant(m modules.ManifestV2) {
	// New modules start with storage only. An update keeps the user's
	// existing choices and budget until they explicitly change them.
	h.grant = h.ModuleGrantFor(m.ID)
	if len(h.grant.LLMTiers) == 0 {
		h.grant.LLMTiers = slices.Clone(m.Permissions.LLM.Tiers)
	}
	if h.grant.DailyTokenLimit <= 0 {
		h.grant.DailyTokenLimit = 50000
	}
}

func (h *modulesHub) installPermissions(allowNative bool) {
	limit := fmt.Sprint(h.grant.DailyTokenLimit)
	if h.grant.DailyTokenLimit%1000 == 0 {
		limit = fmt.Sprintf("%dK", h.grant.DailyTokenLimit/1000)
	}
	hubNote(fmt.Sprintf(h.tr("每日 Token 上限 %s · 仅授予你信任的模块所需权限。", "Daily token limit %s · Only grant permissions to modules you trust."), limit))
	h.grantSwitches(allowNative)
}

func (h *modulesHub) install(run func(*modules.ModuleGrant) (modules.InstalledRecord, error)) {
	g := h.grant
	g.ApprovedAt = time.Now().UTC()
	var rec modules.InstalledRecord
	var grantErr error
	h.mutate(h.tr("正在安装模块…", "Installing module…"), func() error {
		_, exists, err := h.moduleRuntime().state.GetInstalled(g.ModuleID)
		if err != nil {
			return err
		}
		rec, err = run(&g)
		// The installer only consumes InitialGrant on a fresh install.
		if err == nil && exists {
			grantErr = h.UpdateModuleGrant(g)
		}
		return err
	}, func() {
		msg := h.tr("模块已安装，立即可用", "Module installed and ready")
		if !rec.Enabled {
			msg = h.tr("模块已安装，当前未启用", "Module installed but disabled")
		}
		if rec.PendingRestart {
			msg = h.tr("已就绪，重启一次即可生效", "Ready. Restart once to activate.")
		}
		h.selectTab(hubInstalled)
		if grantErr != nil {
			h.problem = h.tr("权限保存失败，请在「权限与额度」中重试。", "Permissions could not be saved. Retry in Permissions & quota. ") + grantErr.Error()
		}
		h.viewsSetNotice(rec.ID + " · " + msg)
	})
}

func (h *modulesHub) localImport() {
	h.consoleCard("mod-local", func() {
		hubHeading(h.tr("导入模块包或文件夹", "Import a package or folder"))
		hubNote(h.tr("支持 .almod、.zip 或包含 module.json 的模块目录。", "Choose a .almod, .zip or folder containing module.json."))
		h.bindInput("mod-local-path", &h.path, func(string) {
			h.stopRequest()
			h.local, h.problem = nil, ""
			h.invalidate()
		}).Placeholder(h.tr("输入本地路径", "Enter local path")).OnSubmit(h.previewLocal).
			Key("mod-local-path").Label(h.tr("模块路径", "Module path")).Style(h.consoleInputStyle(), style.Width(style.Fill))
		hubRow(func() {
			h.consoleQuietBtn("mod-pick-file", h.tr("选择归档", "Choose archive"), func() { h.pickLocal(false) })
			h.consoleQuietBtn("mod-pick-dir", h.tr("选择文件夹", "Choose folder"), func() { h.pickLocal(true) })
			h.consoleTintedBtn("mod-preview", h.tr("预览", "Preview"), h.previewLocal)
		})
		if h.cancel != nil {
			hubNote(h.tr("正在读取模块…", "Reading module…"))
			return
		}
		if h.local == nil {
			return
		}
		m := *h.local
		hubHeading(m.Name + " · " + m.ID + " · v" + m.Version)
		hubNote(m.Author)
		hubNote(m.Description)
		hubRow(func() { h.permissionPills(m) })
		h.installPermissions(strings.EqualFold(m.Backend.Type, "sidecar") || m.Permissions.NativeExecution)
		hubRow(func() {
			h.consolePrimaryBtn("mod-local-install", h.tr("导入并安装", "Import and install"), func() {
				path := h.path
				h.install(func(g *modules.ModuleGrant) (modules.InstalledRecord, error) {
					current, err := localModuleManifest(path)
					if err != nil {
						return modules.InstalledRecord{}, err
					}
					if !reflect.DeepEqual(current, m) {
						return modules.InstalledRecord{}, fmt.Errorf("%s", h.tr("模块清单已变更，请重新预览。", "The manifest has changed. Preview it again."))
					}
					info, err := os.Lstat(path)
					if err != nil {
						return modules.InstalledRecord{}, err
					}
					if info.IsDir() {
						return h.InstallModuleFromDir(path, g)
					}
					return h.InstallModuleFromArchive(path, g)
				})
			})
		})
	})
}

func (h *modulesHub) pickLocal(dir bool) {
	opts := mygo.OpenDialogOptions{Title: h.tr("选择模块包", "Select package"), Directory: dir}
	if dir {
		opts.Title = h.tr("选择模块文件夹", "Choose module folder")
	} else {
		opts.Filters = []mygo.FileFilter{{Name: "Agent Lite", Extensions: []string{"almod", "zip"}}}
	}
	opts.DefaultPath, _ = os.UserHomeDir()
	apply := func(path string, err error) {
		if err != nil {
			h.problem = err.Error()
			h.invalidate()
			return
		}
		if path != "" && h.tab == hubLocal {
			h.setStr("mod-local-path", &h.path, path)
			h.previewLocal()
		}
	}
	if dir && h.pickFolder != nil {
		apply(h.pickFolder(opts.Title, opts.DefaultPath))
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(opts)
		h.onMain(func() {
			if len(paths) > 0 {
				apply(paths[0], err)
			} else if err != nil {
				apply("", err)
			}
		})
	}()
}

func (h *modulesHub) previewLocal() {
	path := strings.TrimSpace(h.path)
	h.local = nil
	if path == "" {
		h.problem = h.tr("请输入模块路径", "Enter a module path")
		h.invalidate()
		return
	}
	if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, path[2:])
		}
	}
	h.setStr("mod-local-path", &h.path, path)
	h.fetch(func(context.Context) func() {
		m, err := localModuleManifest(path)
		if err == nil {
			err = h.validatePreview(m)
		}
		return func() {
			if err != nil {
				h.problem = err.Error()
				return
			}
			h.local = &m
			h.prepareGrant(m)
		}
	})
}

func (h *modulesHub) validatePreview(m modules.ManifestV2) error {
	if err := modules.ValidateManifest(m, h.builtinModuleIDSet()); err != nil {
		return err
	}
	if !modules.HostVersionSatisfies(control.AppVersion, m.MinHostVersion) {
		return fmt.Errorf(h.tr("需升级宿主至 %s", "Requires Agent Lite %s"), m.MinHostVersion)
	}
	return nil
}

func localModuleManifest(path string) (modules.ManifestV2, error) {
	var empty modules.ManifestV2
	info, err := os.Lstat(path)
	if err != nil {
		return empty, err
	}
	if info.IsDir() {
		file, err := openModuleFile(filepath.Join(path, "module.json"))
		if err != nil {
			return empty, err
		}
		defer file.Close()
		return readModuleManifest(file)
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".zip", ".almod":
	default:
		return empty, fmt.Errorf("expected .almod, .zip or a module directory")
	}
	if !info.Mode().IsRegular() || info.Size() > modules.MaxArchiveBytes {
		return empty, fmt.Errorf("invalid module archive")
	}
	file, err := os.Open(path)
	if err != nil {
		return empty, err
	}
	defer file.Close()
	return archiveModuleManifest(file, info.Size())
}

func openModuleFile(path string) (*os.File, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file: %s", path)
	}
	return os.Open(path)
}

func readModuleManifest(r io.Reader) (modules.ManifestV2, error) {
	b, err := io.ReadAll(io.LimitReader(r, modules.MaxUnpackedBytes+1))
	if err != nil {
		return modules.ManifestV2{}, err
	}
	if len(b) > modules.MaxUnpackedBytes {
		return modules.ManifestV2{}, fmt.Errorf("module.json too large")
	}
	return modules.ParseManifest(b)
}

func archiveModuleManifest(r io.ReaderAt, size int64) (modules.ManifestV2, error) {
	var empty modules.ManifestV2
	z, err := zip.NewReader(r, size)
	if err != nil {
		return empty, err
	}
	// The installer accepts either the archive root or a single wrapper folder.
	root := ""
	if entries, err := fs.ReadDir(z, "."); err == nil && len(entries) == 1 && entries[0].IsDir() {
		root = entries[0].Name() + "/"
	}
	f, err := z.Open(root + "module.json")
	if err != nil {
		return empty, err
	}
	defer f.Close()
	return readModuleManifest(f)
}

// RegistryIndex does not carry permission declarations. Inspect only a chosen
// release, without extracting it, and bind the review to the same hash, Ed25519
// signature, ID and version that InstallModuleFromMarketplace will enforce.
func (h *modulesHub) releasePreview(ctx context.Context, mod modules.MarketplaceModule, rel modules.ReleaseSpec) (modules.ManifestV2, error) {
	var empty modules.ManifestV2
	if _, err := modules.VerifyReleaseSignature(mod, rel); err != nil {
		return empty, err
	}
	var r io.ReadCloser
	if rt := h.moduleRuntime(); rt != nil && rt.marketplace != nil {
		rc, _, err := rt.marketplace.OpenRelease(ctx, rel)
		if err != nil {
			return empty, err
		}
		r = rc
	} else {
		u, err := url.Parse(rel.URL)
		if err != nil {
			return empty, err
		}
		switch u.Scheme {
		case "file":
			if !validModuleFileURL(u) {
				return empty, fmt.Errorf("invalid local package URL")
			}
			f, err := openModuleFile(filepath.FromSlash(u.Path))
			if err != nil {
				return empty, err
			}
			r = f
		case "http", "https":
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, rel.URL, nil)
			if err != nil {
				return empty, err
			}
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				return empty, err
			}
			if resp.StatusCode != http.StatusOK {
				resp.Body.Close()
				return empty, fmt.Errorf("marketplace: %s", resp.Status)
			}
			r = resp.Body
		default:
			return empty, fmt.Errorf("invalid package URL")
		}
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, modules.MaxArchiveBytes+1))
	if err != nil {
		return empty, err
	}
	if len(b) > modules.MaxArchiveBytes || rel.SizeBytes > 0 && int64(len(b)) != rel.SizeBytes {
		return empty, fmt.Errorf("invalid archive size")
	}
	if !strings.EqualFold(fmt.Sprintf("%x", sha256.Sum256(b)), rel.SHA256) {
		return empty, fmt.Errorf("SHA256 mismatch")
	}
	m, err := archiveModuleManifest(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return empty, err
	}
	if m.ID != mod.ID || m.Version != rel.Version {
		return empty, fmt.Errorf("package identity mismatch")
	}
	return m, h.validatePreview(m)
}

func validModuleFileURL(u *url.URL) bool {
	return u.Scheme == "file" && u.User == nil && (u.Host == "" || u.Host == "localhost") && strings.HasPrefix(u.Path, "/") && !strings.HasPrefix(u.Path, "//") && u.Path != "/"
}

func (h *modulesHub) sources() {
	list := h.MarketplaceSources()
	save := func(next []modules.MarketplaceSource) bool {
		if err := h.SaveMarketplaceSources(next); err != nil {
			h.problem = err.Error()
			h.invalidate()
			return false
		}
		h.problem = ""
		h.viewsSetNotice(h.tr("商店来源已保存", "Marketplace sources saved"))
		return true
	}
	h.consoleCard("mod-source-list", func() {
		hubHeading(h.tr("商店来源", "Marketplace sources"))
		hubNote(h.tr("同一模块出现多次时，优先使用排在前面的已启用来源。", "The first enabled source wins when module IDs overlap."))
		h.consoleList("mod-sources", len(list), func(i int) {
			src := list[i]
			h.consoleRow("mod-source-"+src.ID, nil, func() {
				h.consoleToggleSwitch("mod-source-toggle-"+src.ID, h.tr("切换来源 ", "Toggle source ")+src.Name, src.Enabled, func() {
					next := slices.Clone(list)
					next[i].Enabled = !src.Enabled
					save(next)
				})
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(4)).Children(func() {
					hubHeading(src.Name)
					hubNote(src.URL)
				})
				if src.PublicKey != "" {
					h.consolePill("Ed25519", theme.OkBg, theme.OkFg)
				}
				if src.Builtin {
					h.consolePill(h.tr("内置", "Built-in"), curLook().TonalBg, curLook().TonalFg)
				} else {
					h.consoleMutedGhostBtn("mod-source-delete-"+src.ID, h.tr("删除", "Delete"), true, func() { save(slices.Delete(slices.Clone(list), i, i+1)) })
				}
			})
		})
	})
	h.consoleCard("mod-source-add", func() {
		hubHeading(h.tr("添加自定义来源", "Add custom source"))
		hubNote(h.tr("填写可信的 registry.json 地址，支持 https:// 和 file://。", "Enter a trusted registry.json URL using https:// or file://."))
		add := func() {
			name, raw, pubRaw := strings.TrimSpace(h.sourceName), strings.TrimSpace(h.sourceURL), strings.TrimSpace(h.sourcePubKey)
			u, err := url.Parse(raw)
			var pubErr error
			if pubRaw != "" {
				_, pubErr = modules.DecodeEd25519PublicKey(pubRaw)
			}
			switch {
			case name == "" || raw == "":
				h.problem = h.tr("请填写名称和 URL", "Enter a name and URL")
			case err != nil || !(u.Scheme == "https" && u.Hostname() != "" && u.User == nil || strings.HasPrefix(raw, "file://") && validModuleFileURL(u)):
				h.problem = h.tr("请输入有效的 https:// 或 file:// 地址", "Enter a valid https:// or file:// URL")
			case pubErr != nil:
				h.problem = h.tr("请输入有效的 64 位十六进制或 Base64 Ed25519 公钥", "Enter a valid 32-byte Ed25519 public key (hex or base64)")
			case slices.ContainsFunc(list, func(src modules.MarketplaceSource) bool { return src.URL == raw }):
				h.problem = h.tr("此来源已存在", "Source already exists")
			default:
				hash := sha256.Sum256([]byte(raw))
				src := modules.MarketplaceSource{
					ID: fmt.Sprintf("custom-%x", hash[:8]), Name: name, URL: raw,
					PublicKey: pubRaw, RequireSignature: pubRaw != "",
					Enabled: true, AddedAt: time.Now().UTC(),
				}
				if save(append(list, src)) {
					h.setStr("mod-source-name", &h.sourceName, "")
					h.setStr("mod-source-url", &h.sourceURL, "")
					h.setStr("mod-source-pubkey", &h.sourcePubKey, "")
				}
			}
			h.invalidate()
		}
		h.bindInput("mod-source-name", &h.sourceName, nil).Placeholder(h.tr("来源名称", "Source name")).Key("mod-source-name").Label(h.tr("来源名称", "Source name")).Style(h.consoleInputStyle(), style.Width(style.Fill))
		h.bindInput("mod-source-url", &h.sourceURL, nil).Placeholder("https://example.org/registry.json").OnSubmit(add).Key("mod-source-url").Label(h.tr("来源 URL", "Source URL")).Style(h.consoleInputStyle(), style.Width(style.Fill))
		h.bindInput("mod-source-pubkey", &h.sourcePubKey, nil).Placeholder(h.tr("发布者 Ed25519 公钥（可选，填写后强制校验签名）", "Publisher Ed25519 public key (optional, enforces signature check)")).OnSubmit(add).Key("mod-source-pubkey").Label(h.tr("Ed25519 公钥", "Ed25519 public key")).Style(h.consoleInputStyle(), style.Width(style.Fill))
		hubRow(func() { h.consolePrimaryBtn("mod-source-save", h.tr("添加来源", "Add source"), add) })
	})
}
