package shell

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"agentlite/internal/modules"
	"agentlite/internal/store"
)

var reValidModuleSlug = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)

// ModuleDeepLinkRequest represents a validated agentlite:// module deep link.
type ModuleDeepLinkRequest struct {
	Action   string // "install_review" | "browse"
	ModuleID string
	Version  string
	SourceID string
	Query    string
}

// ParseModuleDeepLink validates an agentlite:// deep link.
// Security contract (per github_marketplace_research.md):
//   - Only scheme "agentlite" is accepted.
//   - Raw download URLs, file paths, or ad-hoc registry URLs in query parameters
//     are strictly rejected so untrusted web links can never smuggle arbitrary packages.
//   - Module IDs must match ^[a-z][a-z0-9-]{1,62}$.
func ParseModuleDeepLink(rawURL string) (ModuleDeepLinkRequest, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ModuleDeepLinkRequest{}, errors.New("empty deep link URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ModuleDeepLinkRequest{}, fmt.Errorf("invalid deep link URL: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "agentlite") {
		return ModuleDeepLinkRequest{}, fmt.Errorf("unsupported URL scheme %q (expected agentlite://)", u.Scheme)
	}

	q := u.Query()
	// Reject any attempt to pass arbitrary remote/local package or registry URLs.
	forbiddenKeys := []string{
		"url", "download_url", "downloadUrl", "archive", "pkg",
		"registry", "registry_url", "registryUrl", "file", "path",
	}
	for _, fk := range forbiddenKeys {
		for actualKey := range q {
			if strings.EqualFold(actualKey, fk) && strings.TrimSpace(q.Get(actualKey)) != "" {
				return ModuleDeepLinkRequest{}, fmt.Errorf("security policy rejected deep link parameter %q: modules can only be resolved from trusted configured sources", actualKey)
			}
		}
	}

	host := strings.ToLower(strings.TrimSpace(u.Host))
	cleanPath := strings.Trim(strings.ToLower(strings.TrimSpace(u.Path)), "/")
	route := host
	if cleanPath != "" {
		route = host + "/" + cleanPath
	}

	switch route {
	case "module/install", "modules/install", "module":
		id := strings.ToLower(strings.TrimSpace(q.Get("id")))
		if !reValidModuleSlug.MatchString(id) {
			return ModuleDeepLinkRequest{}, fmt.Errorf("invalid or missing module id %q", id)
		}
		ver := strings.TrimSpace(q.Get("version"))
		if ver != "" && (strings.Contains(ver, "/") || strings.Contains(ver, "..") || strings.Contains(ver, "\\")) {
			return ModuleDeepLinkRequest{}, fmt.Errorf("invalid version parameter %q", ver)
		}
		return ModuleDeepLinkRequest{
			Action:   "install_review",
			ModuleID: id,
			Version:  ver,
			SourceID: strings.TrimSpace(q.Get("source")),
			Query:    id,
		}, nil

	case "modules", "modules/marketplace", "marketplace":
		return ModuleDeepLinkRequest{
			Action: "browse",
			Query:  strings.TrimSpace(q.Get("q")),
		}, nil

	default:
		return ModuleDeepLinkRequest{}, fmt.Errorf("unsupported agentlite:// route %q", route)
	}
}

func (s *Shell) ensureModulesHub() *modulesHub {
	value, _ := moduleHubs.LoadOrStore(s, &modulesHub{Shell: s})
	return value.(*modulesHub)
}

// OpenModulesMarketplace opens Console -> Extensions -> Modules -> Marketplace,
// runs a search for query, and optionally opens the permission confirmation review
// panel for autoReviewID (never silent-installing).
func (s *Shell) OpenModulesMarketplace(query, autoReviewID string) {
	if s == nil {
		return
	}
	s.ShowConsole("modules-marketplace")
	s.openExtensionsTab("modules")
	h := s.ensureModulesHub()
	h.stopRequest()
	h.tab = hubMarket
	h.problem = ""
	h.editing, h.removing = "", ""
	h.review, h.detail, h.local = "", "", nil
	h.results, h.searchErr = nil, nil
	h.previews = make(map[string]modules.ManifestV2)
	s.setStr("mod-market-query", &h.query, strings.TrimSpace(query))

	targetID := strings.TrimSpace(autoReviewID)
	h.fetch(func(ctx context.Context) func() {
		items, err := h.SearchMarketplace(ctx, strings.TrimSpace(query))
		var matched *modules.MarketplaceModule
		var matchedRel modules.ReleaseSpec
		var preview modules.ManifestV2
		var previewErr error
		if targetID != "" {
			for i := range items {
				if items[i].ID == targetID {
					matched = &items[i]
					if rel, ok := matched.LatestRelease(); ok {
						matchedRel = rel
						preview, previewErr = h.releasePreview(ctx, *matched, rel)
					}
					break
				}
			}
		}
		return func() {
			h.results, h.searchErr = items, err
			if targetID == "" {
				return
			}
			if matched == nil {
				h.problem = fmt.Sprintf(s.tr("未在当前已启用商店来源中找到模块 %q", "Module %q not found in enabled Marketplace sources"), targetID)
				return
			}
			if previewErr != nil {
				h.problem = previewErr.Error()
				return
			}
			if matchedRel.Version != "" {
				h.review = matched.ID
				h.previews[matched.ID] = preview
				h.prepareGrant(preview)
			}
		}
	})
}

// DispatchOpenURL schedules HandleOpenURL safely onto the Shell main UI thread.
func (s *Shell) DispatchOpenURL(rawURL string) {
	if s == nil {
		return
	}
	s.onMain(func() { _ = s.HandleOpenURL(rawURL) })
}

// DispatchOpenFile schedules HandleOpenFile safely onto the Shell main UI thread.
func (s *Shell) DispatchOpenFile(rawPath string) {
	if s == nil {
		return
	}
	s.onMain(func() { _ = s.HandleOpenFile(rawPath) })
}

// HandleOpenURL processes an OS custom-scheme deep link (agentlite://...) safely.
// `agentlite://join?...` links redeem a pinned-TLS LAN or Team invite; module
// links route to the Module Marketplace review UI without ever silent-installing.
func (s *Shell) HandleOpenURL(rawURL string) error {
	if s == nil {
		return errors.New("shell is nil")
	}
	trimmed := strings.TrimSpace(rawURL)
	if strings.HasPrefix(strings.ToLower(trimmed), "agentlite://join") {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			dev, _ := s.teamCore()
			_, parsed, err := dev.JoinInviteURL(ctx, trimmed, "", "")
			if err == nil {
				s.syncTeamPeerLinksAndProjects()
				if parsed.ProjectID != "" {
					_, _ = s.joinProjectOnSpecificOrAnyHost(ctx, parsed.ServerID, parsed.ProjectID)
				}
			}
			s.onMain(func() {
				if err != nil {
					s.ShowConsole("join-link-error")
					s.consoleToast(s.tr("加入局域网协作失败：", "Failed to join LAN invite: ") + err.Error())
					s.invalidate()
					return
				}
				lanGWUI(s).loaded = false
				s.team.ui.loaded = false
				if parsed.ProjectID != "" {
					s.console.activeProjectID = parsed.ProjectID
					s.ShowConsole("join-link-project")
					s.consoleSwitchView(cViewProjects)
				} else {
					s.ShowConsole("join-link-team")
					s.NavigateToConsoleSetting("team", "", cViewChat)
				}
				s.viewsSetNotice(s.tr("已通过邀请链接加入局域网协作", "Joined LAN collaboration via invite link"))
				s.invalidate()
			})
		}()
		return nil
	}
	req, err := ParseModuleDeepLink(rawURL)
	if err != nil {
		s.ShowConsole("deeplink-error")
		s.openExtensionsTab("modules")
		h := s.ensureModulesHub()
		h.problem = err.Error()
		s.consoleToast(s.tr("已拦截无效或不安全的唤起链接：", "Blocked invalid or unsafe deep link: ") + err.Error())
		s.invalidate()
		return err
	}
	switch req.Action {
	case "install_review":
		s.OpenModulesMarketplace(req.ModuleID, req.ModuleID)
		s.consoleToast(s.tr("已定位模块，请核对申请权限后手动确认安装：", "Review module permissions before confirming install: ") + req.ModuleID)
	default:
		s.OpenModulesMarketplace(req.Query, "")
	}
	return nil
}

// HandleOpenFile processes an OS file-open event (.almod / .zip / module folder)
// by opening Console -> Extensions -> Modules -> Local Import and running preview
// so the user inspects permissions and clicks "导入并安装".
func (s *Shell) HandleOpenFile(rawPath string) error {
	if s == nil {
		return errors.New("shell is nil")
	}
	cleanPath := strings.TrimSpace(rawPath)
	if cleanPath == "" {
		return errors.New("empty module file path")
	}
	ext := strings.ToLower(filepath.Ext(cleanPath))
	info, err := os.Stat(cleanPath)
	if err != nil {
		s.ShowConsole("openfile-error")
		s.openExtensionsTab("modules")
		h := s.ensureModulesHub()
		h.tab = hubLocal
		h.problem = err.Error()
		s.invalidate()
		return err
	}
	if !info.IsDir() && ext != ".almod" && ext != ".zip" {
		err := fmt.Errorf("unsupported file extension %q (expected .almod or .zip)", ext)
		s.consoleToast(err.Error())
		return err
	}

	s.ShowConsole("open-almod")
	s.openExtensionsTab("modules")
	h := s.ensureModulesHub()
	h.stopRequest()
	h.tab = hubLocal
	h.problem = ""
	h.local = nil
	s.setStr("mod-local-path", &h.path, cleanPath)
	h.previewLocal()
	s.consoleToast(s.tr("已载入模块包预览，请确认权限后安装：", "Loaded module preview; confirm permissions to install: ") + filepath.Base(cleanPath))
	return nil
}

// ScaffoldModuleTemplate generates a complete ready-to-pack intranet Module SDK
// project (<targetDir>/<moduleID>/) calling HostBroker LLM & private storage.
func (s *Shell) ScaffoldModuleTemplate(targetDir, moduleID, moduleName string) (string, error) {
	id := strings.ToLower(strings.TrimSpace(moduleID))
	if id == "" {
		id = "intranet-helper"
	}
	if !reValidModuleSlug.MatchString(id) {
		return "", fmt.Errorf("invalid module ID %q (expected lowercase letters, digits, hyphens)", id)
	}
	name := strings.TrimSpace(moduleName)
	if name == "" {
		name = "内网业务助手模块"
	}

	base := strings.TrimSpace(targetDir)
	if base == "" && s != nil && s.mem != nil && strings.TrimSpace(s.mem.Root()) != "" {
		base = filepath.Join(s.mem.Root(), "module-sdk")
	}
	if base == "" {
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			base = filepath.Join(home, "Downloads")
		} else {
			base = os.TempDir()
		}
	}

	modRoot := filepath.Join(base, id)
	webDir := filepath.Join(modRoot, "web")
	if err := os.MkdirAll(webDir, 0o700); err != nil {
		return "", err
	}

	manifest := map[string]any{
		"schema_version":   2,
		"id":               id,
		"name":             name,
		"version":          "0.1.0",
		"min_host_version": "0.9.0",
		"author":           "Intranet Team",
		"description":      "基于 Agent Lite HostBroker 的自定义模块模板：复用宿主大模型与隔离存储，同时向主助理暴露 Skill 与原生 Action。",
		"seed":             "teal",
		"permissions": map[string]any{
			"llm": map[string]any{
				"tiers":             []string{"fast", "default"},
				"max_output_tokens": 1024,
				"daily_token_limit": 50000,
			},
			"storage":      map[string]any{"max_mb": 10},
			"project_read": map[string]any{"scope": "current"},
		},
		"pages": []map[string]any{
			{
				"id":       "main",
				"title":    name,
				"subtitle": "直连宿主 Provider · 本地私有存储",
				"entry":    "web/index.html",
				"board":    true,
				"surface":  map[string]any{"enabled": true, "width": 600, "height": 500},
			},
		},
		"actions": []map[string]any{
			{
				"name":            "summarize_note",
				"description":     "调用宿主模型将输入笔记提炼为三条可执行要点。",
				"handler":         "llm",
				"read_only":       true,
				"expose_to_agent": true,
				"llm_prompt":      "请将用户输入提炼为 3 条简明可执行要点，保留关键数字与专名。",
				"params_hint":     `{"text":"..."}`,
			},
			{
				"name":            "records_kv",
				"description":     "读写模块私有键值存储记录。",
				"handler":         "storage",
				"read_only":       false,
				"expose_to_agent": true,
				"params_hint":     `{"op":"list|get|set|delete","key":"...","value":"..."}`,
			},
		},
		"skill": map[string]any{
			"name":  id,
			"entry": "SKILL.md",
		},
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return "", err
	}
	if err := store.WriteAtomic(filepath.Join(modRoot, "module.json"), append(manifestBytes, '\n')); err != nil {
		return "", err
	}

	skillMD := fmt.Sprintf(`---
name: %q
description: %q
---

# %s (%s)

当用户需要调用「%s」处理业务文本或读写该模块私有台账时：
1. 调用模块暴露的 `+"`%s__summarize_note`"+` 动作快速提炼要点。
2. 调用 `+"`%s__records_kv`"+`（`+"`op: \"list\" | \"get\" | \"set\"`"+`）查询或沉淀结构化记录。
`, name, "调用 "+name+" 的原生动作与私有存储", name, id, name, strings.ReplaceAll(id, "-", "_"), strings.ReplaceAll(id, "-", "_"))
	if err := store.WriteAtomic(filepath.Join(modRoot, "SKILL.md"), []byte(skillMD)); err != nil {
		return "", err
	}

	indexHTML := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>%s</title>
<style>
  :root {
    color-scheme: var(--al-mode, light);
    font: 14px/1.55 system-ui, -apple-system, sans-serif;
    color: var(--al-ink, #1a1c21);
    background: var(--al-canvas, #f8f9fc);
  }
  body { margin: 0; padding: 20px; }
  .card { background: var(--al-card, #fff); border: 1px solid var(--al-border, #dde0e8); border-radius: 16px; padding: 16px; margin-bottom: 12px; }
  h1 { font-size: 18px; margin: 0 0 6px; }
  .meta { font-size: 12px; color: var(--al-ink2, #6b6e77); margin-bottom: 12px; }
  textarea { width: 100%%; box-sizing: border-box; min-height: 96px; border-radius: 12px; border: 1px solid var(--al-border, #dde0e8); padding: 10px; font: inherit; background: transparent; color: inherit; }
  button { margin-top: 10px; height: 36px; padding: 0 16px; border: 0; border-radius: 999px; background: var(--al-accent, #006b60); color: var(--al-onAccent, #fff); font-weight: 600; cursor: pointer; }
  pre { white-space: pre-wrap; margin: 10px 0 0; font: 13.5px/1.6 system-ui, sans-serif; }
</style>
</head>
<body>
  <div class="card">
    <h1>%s</h1>
    <div class="meta" id="quota">正在连接 Agent Lite HostBroker…</div>
    <textarea id="inp" placeholder="输入业务文本，直接复用 Agent Lite 本体模型流式生成…"></textarea>
    <div>
      <button id="runBtn" type="button">调用宿主模型提炼</button>
    </div>
    <pre id="out"></pre>
  </div>
<script>
  const host = window.AgentLite;
  const quotaEl = document.getElementById('quota');
  const outEl = document.getElementById('out');
  const inpEl = document.getElementById('inp');

  host.ready.then(async () => {
    try {
      const u = await host.llm.usage();
      quotaEl.textContent = 'HostBroker 已就绪 · 今日剩余 ' + u.remaining_tokens.toLocaleString() + ' tokens';
    } catch (e) {
      quotaEl.textContent = '请在「权限与额度」中为此模块开启 LLM 授权';
    }
  });

  document.getElementById('runBtn').addEventListener('click', async () => {
    const text = inpEl.value.trim();
    if (!text) return;
    outEl.textContent = '';
    try {
      const stream = host.llm.stream({
        tier: 'fast',
        max_output_tokens: 512,
        system: '请将用户输入提炼为 3 条简明可执行要点。',
        messages: [{ role: 'user', content: text }]
      });
      for await (const ev of stream) {
        if (ev.type === 'error') throw new Error(ev.error);
        if (ev.type === 'delta') outEl.append(ev.text);
      }
      await host.storage.set('last_summary', { input: text, output: outEl.textContent, at: Date.now() });
    } catch (err) {
      outEl.textContent = '调用失败：' + err.message;
    }
  });
</script>
</body>
</html>
`, name, name)
	if err := store.WriteAtomic(filepath.Join(webDir, "index.html"), []byte(indexHTML)); err != nil {
		return "", err
	}

	packSH := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
OUT="%s-0.1.0.almod"
rm -f "$OUT"
zip -rq "$OUT" module.json SKILL.md web/
SHA=$(shasum -a 256 "$OUT" | awk '{print $1}')
SIZE=$(wc -c < "$OUT" | tr -d ' ')
echo "Packed: $(pwd)/$OUT"
echo "SHA256: $SHA"
echo "Size:   $SIZE bytes"
`, id)
	packPath := filepath.Join(modRoot, "pack-almod.sh")
	if err := store.WriteAtomic(packPath, []byte(packSH)); err != nil {
		return "", err
	}
	_ = os.Chmod(packPath, 0o755)
	return modRoot, nil
}
