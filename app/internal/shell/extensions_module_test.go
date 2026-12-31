package shell

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/theme"
)

func TestIdeasDismissTabAndPermanentDelete(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	idea, added := e.data.Ideas.AddCandidate(apps.IdeaCandidate{
		Title:           "清理过期缓存索引",
		Rationale:       "已超过 14 天未整理",
		SuggestedPrompt: "整理缓存",
	})
	if !added {
		t.Fatalf("expected idea added")
	}

	e.s.consoleSwitchView(cViewIdeas)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "清理过期缓存索引") {
		t.Fatalf("expected active idea in 待处理 tab")
	}

	// Dismiss -> disappears from 待处理 tab immediately!
	if err := ct.Click("忽略"); err != nil {
		t.Fatalf("click 忽略: %v", err)
	}
	settle(ct)
	activeTxt := strings.Join(ct.Texts(), " | ")
	if strings.Contains(activeTxt, "清理过期缓存索引") {
		t.Fatalf("dismissed idea must not remain in 待处理 tab; got: %s", activeTxt)
	}
	if !strings.Contains(activeTxt, "已忽略 (1)") {
		t.Fatalf("expected 已忽略 (1) badge; got: %s", activeTxt)
	}

	// Switch to 已忽略 (1) tab -> shows 恢复 and 删除 (no 交给 Agent 执行)
	if err := ct.Click("已忽略 (1)"); err != nil {
		t.Fatalf("click 已忽略 tab: %v", err)
	}
	settle(ct)
	disTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(disTxt, "清理过期缓存索引") || strings.Contains(disTxt, "交给 Agent 执行") {
		t.Fatalf("unexpected 已忽略 tab content: %s", disTxt)
	}

	// Permanent Delete -> two-step inline confirmation removes from disk!
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("click 删除: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("click 确认删除: %v", err)
	}
	settle(ct)
	for _, it := range e.data.Ideas.List("") {
		if it.ID == idea.ID {
			t.Fatalf("expected idea %s permanently deleted from store", idea.ID)
		}
	}
}

func TestCalendarMonthlyGridView(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	now := e.data.Now()
	_, _ = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "季度复盘会",
		StartAt:  time.Date(now.Year(), now.Month(), now.Day(), 14, 0, 0, 0, now.Location()),
		EndAt:    time.Date(now.Year(), now.Month(), now.Day(), 15, 0, 0, 0, now.Location()),
		Category: "meeting",
	})

	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)
	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"日历视图", "列表视图", "按日分组", "今天", "季度复盘会", "在当日新建"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("Calendar grid view missing %q; got: %s", want, txt)
		}
	}
}

func TestExtensionsHubAndAgentLiteModuleHarness(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, ct := newConsoleViewsTestEnv(t)

	// 1. Dynamically install a disk-backed Module (<memRoot>/modules/marketing-ops/module.json)
	modDir := filepath.Join(e.s.mem.Root(), "modules", "marketing-ops")
	if err := os.MkdirAll(modDir, 0o700); err != nil {
		t.Fatalf("mkdir module: %v", err)
	}
	modJSON := `{
		"id": "marketing-ops",
		"name": "营销业务模块",
		"version": "1.2.0",
		"description": "营销投放排期、素材库与转化归因后端联动",
		"backend_url": "http://127.0.0.1:19988",
		"project_categories": [
			{"id": "marketing-campaign", "label": "营销投放项目", "description": "投放排期与转化跟踪", "sort_order": 1}
		],
		"pages": [
			{"id": "campaign-board", "title": "营销投放中心", "subtitle": "全渠道投放数据与自动化审批", "endpoint": "/campaigns"}
		]
	}`
	if err := os.WriteFile(filepath.Join(modDir, "module.json"), []byte(modJSON), 0o600); err != nil {
		t.Fatalf("write module.json: %v", err)
	}

	// Also register an in-process Go module with live backend action + custom project panel.
	e.s.RegisterModule(AgentLiteModule{
		ID:      "legal-case",
		Name:    "法务案件模块",
		Version: "2.0.0",
		Categories: []ModuleProjectCategory{
			{ID: "legal-case", Label: "案件项目", SortOrder: 2},
		},
		Actions: []ModuleActionSpec{
			{Name: "sync_docket", Description: "Sync docket"},
		},
		RenderProjectPanel: func(s *Shell, p memory.ProjectMeta) {
			ui.Text("CUSTOM_LEGAL_MODULE_PANEL:" + p.Title)
		},
		HandleAction: func(_ context.Context, action string, payload map[string]any) (ModuleActionResult, error) {
			return ModuleActionResult{OK: true, Message: "ran:" + action}, nil
		},
	})
	if n := e.s.moduleRegistry().ReloadFromDisk(e.s.modulesDir()); n != 1 {
		t.Fatalf("expected 1 disk module reloaded, got %d", n)
	}

	// 2. Verify backend action invocation on Go Module
	res, err := e.s.InvokeModuleAction(context.Background(), "legal-case", "sync_docket", nil)
	if err != nil || !res.OK || res.Message != "ran:sync_docket" {
		t.Fatalf("InvokeModuleAction failed: res=%+v err=%v", res, err)
	}

	// 3. Verify Module affects Project Card Classification on Projects page & custom Project Detail panel
	_, _ = e.s.mem.CreateProjectSpace("proj-mkt-1", "双十二大促投放", "marketing-campaign", "全渠道投放")
	pLaw, _ := e.s.mem.CreateProjectSpace("proj-law-1", "股权并购专项", "legal-case", "尽调与交易文件")

	e.s.consoleSwitchView(cViewProjects)
	settle(ct)
	projTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"营销投放项目", "双十二大促投放", "案件项目", "股权并购专项"} {
		if !strings.Contains(projTxt, want) {
			t.Fatalf("Projects page missing module-grouped section/card %q; got: %s", want, projTxt)
		}
	}

	e.s.console.activeProjectID = pLaw.ID
	e.s.consoleSwitchView(cViewProjectDetail)
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "CUSTOM_LEGAL_MODULE_PANEL:股权并购专项") {
		t.Fatalf("expected custom Go module RenderProjectPanel invoked on Project Detail")
	}

	// 4. The retired Extensions view opens Settings, whose nav carries every
	// page the hub had; modules have their own dedicated 模组 tab.
	e.s.consoleSwitchView(cViewExtensions)
	settle(ct)
	if e.s.console.view != cViewSettings {
		t.Fatalf("the Extensions view should redirect to Settings, got %q", e.s.console.view)
	}
	e.s.setSettingsMoreOpen(true)
	e.s.invalidate()
	settle(ct)
	for _, want := range []string{"插件", "Skill", "连接器", "消息渠道", "子代理", "Hooks", "应用", "模组", "开发者"} {
		if _, ok := ct.Find(want); !ok {
			t.Fatalf("Settings nav missing %q; got: %s", want, strings.Join(ct.Texts(), " | "))
		}
	}
	ct.Resize(1120, 2600) // the nav scrolls; the test needs its last row on screen
	settle(ct)
	if err := ct.Click("模组"); err != nil {
		t.Fatalf("click 模组: %v", err)
	}
	settle(ct)
	modTxt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(modTxt, "营销业务模块") || !strings.Contains(modTxt, "营销投放中心 →") {
		t.Fatalf("Modules tab missing disk module or page link; got: %s", modTxt)
	}
	if err := ct.Click("营销投放中心 →"); err != nil {
		t.Fatalf("open module dedicated page: %v", err)
	}
	settle(ct)
	if e.s.console.view != cViewModulePage {
		t.Fatalf("expected cViewModulePage, got %q", e.s.console.view)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "营销投放中心") {
		t.Fatalf("dedicated module page did not render")
	}
}
