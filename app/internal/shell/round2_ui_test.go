package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentlite/internal/agent"
	"agentlite/internal/apps"
	"agentlite/internal/memory"
	"agentlite/internal/plugindsl"
	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func wrapHeadlessConsoleView(s *Shell, body func()) func() {
	return func() {
		c := ui.Current()
		s.attachView(c)
		c.SetTheme(theme.Pieces())
		s.ensureConsoleState()
		ui.Themed(s.themeSig()).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_ = s.revSig().Get()
				_ = s.themeSig().Get()
				body()
			})
		})
	}
}

type testHookBackend struct {
	*agent.Fake
	cfgPath string
	history []agent.HookExecution
}

func (b *testHookBackend) LastTurnHooks() []agent.HookExecution {
	out := make([]agent.HookExecution, len(b.history))
	copy(out, b.history)
	return out
}

func (b *testHookBackend) HookConfigPath() string {
	return b.cfgPath
}

func TestBizStorePersistedViewsRenderAndInteract(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	e.s.mem = memory.Open(t.TempDir())
	p, err := e.s.mem.CreateProjectSpace("proj-r2", "Round 2 核心项目", "product-dev", "持久化业务槽验证")
	if err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}

	mode := "product-dev"
	ct := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consolePage("test-biz", "Biz Test", "", nil, func() {
			switch mode {
			case "product-dev":
				e.s.consoleBizProductDevPersisted(p, nil, 0, 0, nil)
			case "client-delivery":
				e.s.consoleBizClientDeliveryPersisted(p)
			case "growth-campaign":
				e.s.consoleBizGrowthCampaignPersisted(p)
			}
		})
	}), consoleDefaultW, consoleDefaultH)
	settle(ct)

	// 1. ProductDev: add PR via UI form, cycle status, verify persisted
	txt := strings.Join(ct.Texts(), " | ")
	if !strings.Contains(txt, "PR 与 Agent 自动预审台账") {
		t.Fatalf("missing ProductDev PR table: %s", txt)
	}
	if err := ct.Click("+ 新增 PR"); err != nil {
		t.Fatalf("click + 新增 PR: %v", err)
	}
	settle(ct)
	st := bizExt(e.s)
	e.s.setStr("biz:pr:title", &st.prTitle, "新增持久化槽位")
	e.s.setStr("biz:pr:branch", &st.prBranch, "feat/r2-persist")
	e.s.setStr("biz:pr:author", &st.prAuthor, "路")
	if err := ct.Click("保存 PR"); err != nil {
		t.Fatalf("click 保存 PR: %v", err)
	}
	settle(ct)
	txt = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(txt, "新增持久化槽位") || !strings.Contains(txt, "feat/r2-persist") {
		t.Fatalf("new PR not rendered: %s", txt)
	}
	if err := ct.Click("待审"); err != nil {
		t.Fatalf("cycle PR status click: %v", err)
	}
	settle(ct)
	if got := e.s.bizStateFor(p.ID).DevPRs[0].Status; got != "review" {
		t.Fatalf("expected PR status 'review', got %q", got)
	}

	// 2. ClientDelivery: add milestone & deliverable via UI form
	mode = "client-delivery"
	e.s.invalidate()
	settle(ct)
	txt = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(txt, "交付里程碑推进") || !strings.Contains(txt, "交付物与客户签收台账") {
		t.Fatalf("missing ClientDelivery sections: %s", txt)
	}
	if err := ct.Click("+ 新增里程碑"); err != nil {
		t.Fatalf("click + 新增里程碑: %v", err)
	}
	settle(ct)
	e.s.setStr("biz:ms:title", &st.msTitle, "5. 上线护航")
	e.s.setStr("biz:ms:owner", &st.msOwner, "陈")
	e.s.setStr("biz:ms:due", &st.msDueDate, "05-30")
	if err := ct.Click("保存里程碑"); err != nil {
		t.Fatalf("click 保存里程碑: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "5. 上线护航") {
		t.Fatalf("new milestone not rendered")
	}

	if err := ct.Click("+ 新增交付物"); err != nil {
		t.Fatalf("click + 新增交付物: %v", err)
	}
	settle(ct)
	e.s.setStr("biz:dl:title", &st.delivTitle, "验收确认函 v2")
	e.s.setStr("biz:dl:kind", &st.delivKind, "确认函")
	if err := ct.Click("保存交付物"); err != nil {
		t.Fatalf("click 保存交付物: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "验收确认函 v2") {
		t.Fatalf("new deliverable not rendered")
	}

	// 3. GrowthCampaign: update KPI & add content row via UI
	mode = "growth-campaign"
	e.s.invalidate()
	settle(ct)
	txt = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(txt, "多渠道内容排期矩阵") || !strings.Contains(txt, "曝光触达") {
		t.Fatalf("missing GrowthCampaign sections: %s", txt)
	}
	if err := ct.Click("曝光触达"); err != nil {
		t.Fatalf("click KPI card to edit: %v", err)
	}
	settle(ct)
	e.s.setStr("biz:kpi:val", &st.kpiEditValue, "72.5K")
	e.s.setStr("biz:kpi:delta", &st.kpiEditDelta, "+41% WoW")
	if err := ct.Click("更新"); err != nil {
		t.Fatalf("click 更新 KPI: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "72.5K") {
		t.Fatalf("updated KPI not rendered")
	}

	if err := ct.Click("+ 新增内容"); err != nil {
		t.Fatalf("click + 新增内容: %v", err)
	}
	settle(ct)
	e.s.setStr("biz:cnt:title", &st.contentTitle, "桌面控制台升级公告")
	e.s.setStr("biz:cnt:channel", &st.contentChannel, "视频号")
	e.s.setStr("biz:cnt:owner", &st.contentOwner, "周")
	if err := ct.Click("保存内容"); err != nil {
		t.Fatalf("click 保存内容: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "桌面控制台升级公告") {
		t.Fatalf("new content row not rendered")
	}

	// Verify console_biz.json persisted cleanly on disk
	if _, err := os.Stat(filepath.Join(e.s.dir.Path(), bizStoreFilename)); err != nil {
		t.Fatalf("expected persisted console_biz.json: %v", err)
	}
}

func TestHooksViewRoundTripPresetsToggleAndRender(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	agentDir := t.TempDir()
	e.s.agentDir = agentDir
	cfgPath := filepath.Join(agentDir, "hooks.json")

	// Attach mock HookController with recent turn executions
	hb := &testHookBackend{
		Fake:    e.fake,
		cfgPath: cfgPath,
		history: []agent.HookExecution{
			{
				Event:      "PreToolUse",
				Name:       "Git Force-Push Guard",
				Command:    "grep -q force && exit 2",
				DurationMs: 14,
				Blocked:    true,
				Error:      "Blocked git force-push by safety hook",
				Timestamp:  time.Now().UnixMilli(),
			},
			{
				Event:      "PostToolUse",
				Name:       "Audit Logger",
				Command:    "cat >> /tmp/hooks.log",
				DurationMs: 6,
				Timestamp:  time.Now().UnixMilli(),
			},
		},
	}
	e.s.backend = hb

	ct := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleHooksView()
	}), consoleDefaultW, consoleDefaultH)
	settle(ct)

	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"Hooks", "+ 新增 Hook", "暂未配置生命周期 Hook", "最近一轮执行记录", "Git Force-Push Guard", "已拦截"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("initial hooks view missing %q; got: %s", want, joined)
		}
	}
	for _, forbidden := range []string{"一键添加安全示例", "配置文件", cfgPath} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("hooks view must NOT display %q; got: %s", forbidden, joined)
		}
	}

	// 1. Seed 2 disabled-by-default presets via helper -> writes hooks.json
	added, err := e.s.hooksAddSafetyPresets()
	if err != nil || added != 2 {
		t.Fatalf("hooksAddSafetyPresets: added=%d err=%v", added, err)
	}
	settle(ct)

	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read hooks.json after preset: %v", err)
	}
	var disk hookConfigDisk
	if err := json.Unmarshal(raw, &disk); err != nil {
		t.Fatalf("unmarshal hooks.json: %v", err)
	}
	if len(disk.Hooks) != 2 {
		t.Fatalf("expected 2 preset hooks, got %d", len(disk.Hooks))
	}
	if disk.Hooks[0].Event != "PreToolUse" || disk.Hooks[0].isEnabled() {
		t.Fatalf("expected disabled PreToolUse preset first, got %+v", disk.Hooks[0])
	}
	if disk.Hooks[1].Event != "PostToolUse" || disk.Hooks[1].isEnabled() {
		t.Fatalf("expected disabled PostToolUse preset second, got %+v", disk.Hooks[1])
	}

	// 2. Toggle first preset switch ON via UI and verify persistence
	if err := ct.Click("Toggle " + disk.Hooks[0].Name); err != nil {
		t.Fatalf("click toggle switch: %v", err)
	}
	settle(ct)

	reloaded, err := e.s.loadHooksConfig()
	if err != nil {
		t.Fatalf("loadHooksConfig: %v", err)
	}
	if !reloaded.Hooks[0].isEnabled() {
		t.Fatalf("expected first hook enabled=true after switch click")
	}

	// 3. Add a custom hook via inline form
	if err := ct.Click("+ 新增 Hook"); err != nil {
		t.Fatalf("click + 新增 Hook: %v", err)
	}
	settle(ct)
	if err := ct.Click("Stop"); err != nil {
		t.Fatalf("select Stop event pill: %v", err)
	}
	settle(ct)
	st := hooksViewExt(e.s)
	e.s.setStr("hooks:in:name", &st.name, "会话结束通知")
	e.s.setStr("hooks:in:cmd", &st.command, "echo done")
	e.s.setStr("hooks:in:match", &st.toolMatch, "")
	e.s.setStr("hooks:in:timeout", &st.timeout, "2500")
	if err := ct.Click("保存 Hook"); err != nil {
		t.Fatalf("click 保存 Hook: %v", err)
	}
	settle(ct)

	reloaded, err = e.s.loadHooksConfig()
	if err != nil {
		t.Fatalf("loadHooksConfig after add: %v", err)
	}
	if len(reloaded.Hooks) != 3 {
		t.Fatalf("expected 3 hooks, got %d", len(reloaded.Hooks))
	}
	last := reloaded.Hooks[2]
	if last.Event != "Stop" || last.Name != "会话结束通知" || last.Command != "echo done" || last.TimeoutMs != 2500 || !last.isEnabled() {
		t.Fatalf("unexpected saved hook: %+v", last)
	}
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "会话结束通知") {
		t.Fatalf("new hook not rendered in UI")
	}
}

func TestAutomationsViewCRUDToggleRunAndRender(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)

	ct := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleAutomationsView()
	}), consoleDefaultW, consoleDefaultH)
	settle(ct)

	// 1. Clean empty state: 任务 with 一次性任务 / 周期任务 + status filters
	joined := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"任务", "+ 新建任务", "一次性任务 (0)", "周期任务 (0)", "暂无匹配任务"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("empty automations view missing %q; got: %s", want, joined)
		}
	}

	// 2. Open form, select "每小时", create interval job
	if err := ct.Click("+ 新建任务"); err != nil {
		t.Fatalf("click + 新建任务: %v", err)
	}
	settle(ct)
	if err := ct.Click("每小时"); err != nil {
		t.Fatalf("click 每小时 pill: %v", err)
	}
	settle(ct)
	st := autoViewExt(e.s)
	e.s.setStr("auto:in:name", &st.name, "每小时竞品巡检")
	e.s.setStr("auto:in:expr", &st.expr, "1h")
	e.s.setStr("auto:in:prompt", &st.prompt, "检查最新更新日志并汇总变化")
	if err := ct.Click("创建任务"); err != nil {
		t.Fatalf("click 创建任务: %v", err)
	}
	settle(ct)

	jobs := e.data.Schedules.List(true)
	if len(jobs) != 1 {
		t.Fatalf("expected 1 scheduled job, got %d", len(jobs))
	}
	if jobs[0].Title != "每小时竞品巡检" || jobs[0].Kind != apps.ScheduleInterval || jobs[0].IntervalSeconds != 3600 {
		t.Fatalf("unexpected created job: %+v", jobs[0])
	}

	joined = strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"每小时竞品巡检", "interval · 1h0m0s", "立即执行"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("automations list missing %q; got: %s", want, joined)
		}
	}

	// 3. Toggle pause/resume via MD3 switch
	if err := ct.Click("Toggle 每小时竞品巡检"); err != nil {
		t.Fatalf("click toggle switch: %v", err)
	}
	settle(ct)
	got, ok := e.data.Schedules.Get(jobs[0].ID)
	if !ok || !got.Paused {
		t.Fatalf("expected job paused=true after toggle, got %+v", got)
	}
	// Resume before triggering Run Now (TriggerNow intentionally blocks paused schedules)
	if err := ct.Click("Toggle 每小时竞品巡检"); err != nil {
		t.Fatalf("click toggle switch to resume: %v", err)
	}
	settle(ct)
	got, ok = e.data.Schedules.Get(jobs[0].ID)
	if !ok || got.Paused {
		t.Fatalf("expected job paused=false after resume toggle, got %+v", got)
	}

	// 4. Trigger "立即执行"
	if err := ct.Click("立即执行"); err != nil {
		t.Fatalf("click 立即执行: %v", err)
	}
	settle(ct)
	got, _ = e.data.Schedules.Get(jobs[0].ID)
	if got.RunCount < 1 {
		t.Fatalf("expected RunCount >= 1 after Run Now, got %d", got.RunCount)
	}

	// 5. Create a daily job with HH:MM shorthand and verify cron normalization
	dailyJob, err := e.s.automationsCreate("每日早报", "daily", "09:30", "生成今日日程与待办早报")
	if err != nil {
		t.Fatalf("automationsCreate daily: %v", err)
	}
	if dailyJob.Kind != apps.ScheduleCron || dailyJob.CronExpr != "30 9 * * *" {
		t.Fatalf("expected daily cron '30 9 * * *', got kind=%q expr=%q", dailyJob.Kind, dailyJob.CronExpr)
	}
	settle(ct)

	// 6. Delete first job via UI button (two-step inline confirmation)
	if err := ct.Click("删除"); err != nil {
		t.Fatalf("click 删除: %v", err)
	}
	settle(ct)
	if err := ct.Click("确认删除"); err != nil {
		t.Fatalf("click 确认删除: %v", err)
	}
	settle(ct)
	if len(e.data.Schedules.List(true)) != 1 {
		t.Fatalf("expected 1 job remaining after delete, got %d", len(e.data.Schedules.List(true)))
	}
}

func TestRound2QuietM3EDesignCompliance(t *testing.T) {
	files := []string{
		"biz_store.go",
		"hooks_view.go",
		"automations_view.go",
		"skill_suggestion_card.go",
	}
	hexRe := regexp.MustCompile(`style\.Hex\(|#[0-9a-fA-F]{3,8}\b`)
	weightRe := regexp.MustCompile(`FontWeight\(\s*([7-9]\d\d|\d{4,})\s*\)`)
	shadowRe := regexp.MustCompile(`style\.Shadow\(|style\.BoxShadow`)

	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		src := string(raw)
		if m := hexRe.FindString(src); m != "" {
			t.Errorf("%s contains hardcoded hex color %q (violates Quiet M3E Bright Step 2)", name, m)
		}
		if m := weightRe.FindString(src); m != "" {
			t.Errorf("%s contains FontWeight > 600: %q (violates Quiet M3E Bright Step 2)", name, m)
		}
		if m := shadowRe.FindString(src); m != "" {
			t.Errorf("%s contains static in-page shadow %q (violates Quiet M3E Bright Step 2)", name, m)
		}
	}
}

func TestSubagentSplitManagerPluginsAppsGridAndFeedClean(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	agentDir := t.TempDir()
	e.s.agentDir = agentDir
	e.s.skStore = sysmgr.NewSkillStore(agentDir)
	e.s.mem = memory.Open(t.TempDir())

	// Seed a project space & a feed post to verify Feed NEVER renders project updates.
	if _, err := e.s.mem.CreateProjectSpace("proj-clean", "绝不出现在动态的内部项目", "product-dev", "secret project"); err != nil {
		t.Fatalf("CreateProjectSpace: %v", err)
	}
	src, err := e.data.Feeds.AddSource(apps.NewFeedSource{Name: "AI 周报", Target: "AI Weekly"})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if _, err := e.data.Feeds.AddPost(apps.NewFeedPost{SourceID: src.ID, SourceName: src.Name, Title: "大模型推理缓存进展", Body: "KV-Cache 优化分析"}); err != nil {
		t.Fatalf("AddPost: %v", err)
	}

	feedTester := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleFeedView()
	}), consoleDefaultW, consoleDefaultH)
	settle(feedTester)
	feedTxt := strings.Join(feedTester.Texts(), " | ")
	if !strings.Contains(feedTxt, "大模型推理缓存进展") {
		t.Fatalf("expected feed post in consoleFeedView: %s", feedTxt)
	}
	if strings.Contains(feedTxt, "项目与团队空间进展") || strings.Contains(feedTxt, "绝不出现在动态的内部项目") {
		t.Fatalf("Feed view must not render project/workspace updates: %s", feedTxt)
	}

	// Test Subagents Left-List (256px) / Right-Detail manager
	subTester := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleExtensionsAgentTab()
	}), consoleDefaultW, consoleDefaultH)
	settle(subTester)

	subTxt := strings.Join(subTester.Texts(), " | ")
	for _, want := range []string{"专家子代理 (subagent)", "scout", "reviewer", "oracle", "planner", "worker", "delegate", "核心角色", "个人助理", "+ 新建子代理"} {
		if !strings.Contains(subTxt, want) {
			t.Fatalf("subagent manager missing %q; got: %s", want, subTxt)
		}
	}

	// Override built-in "oracle" and then restore default
	if err := subTester.Click("oracle"); err != nil {
		t.Fatalf("click oracle: %v", err)
	}
	settle(subTester)
	st := extUI(e.s)
	e.s.setStr("ext:sub:desc", &st.subDesc, "定制架构决策顾问")
	if err := subTester.Click("保存修改"); err != nil {
		t.Fatalf("click 保存修改 on oracle: %v", err)
	}
	settle(subTester)
	if _, err := os.Stat(filepath.Join(agentDir, "agents", "oracle.md")); err != nil {
		t.Fatalf("expected oracle.md override on disk: %v", err)
	}
	if err := subTester.Click("恢复默认"); err != nil {
		t.Fatalf("click 恢复默认 on oracle: %v", err)
	}
	settle(subTester)
	if _, err := os.Stat(filepath.Join(agentDir, "agents", "oracle.md")); !os.IsNotExist(err) {
		t.Fatalf("expected oracle.md override deleted after restore")
	}

	// Create & delete a custom subagent
	if err := subTester.Click("+ 新建子代理"); err != nil {
		t.Fatalf("click + 新建子代理: %v", err)
	}
	settle(subTester)
	e.s.setStr("ext:sub:name", &st.subName, "sec-auditor")
	e.s.setStr("ext:sub:desc", &st.subDesc, "安全边界审计专家")
	e.s.setStr("ext:sub:prompt", &st.subSystemPrompt, "Check auth boundaries and secret redaction.")
	if err := subTester.Click("创建子代理"); err != nil {
		t.Fatalf("click 创建子代理: %v", err)
	}
	settle(subTester)
	if _, err := os.Stat(filepath.Join(agentDir, "agents", "sec-auditor.md")); err != nil {
		t.Fatalf("expected sec-auditor.md on disk: %v", err)
	}
	if err := subTester.Click("删除"); err != nil {
		t.Fatalf("click 删除 custom subagent: %v", err)
	}
	settle(subTester)
	if _, err := os.Stat(filepath.Join(agentDir, "agents", "sec-auditor.md")); !os.IsNotExist(err) {
		t.Fatalf("expected sec-auditor.md removed after delete")
	}

	// Test Plugins & Apps Card-Grid layout + custom app uninstall
	plgDir := filepath.Join(e.s.mem.Root(), "agent_plugins", "demo-bundle")
	if err := os.MkdirAll(filepath.Join(plgDir, "skills"), 0o755); err != nil {
		t.Fatalf("mkdir plugin bundle: %v", err)
	}
	plgTester := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleExtensionsPluginsTab(e.s.scanStandardAgentPlugins())
	}), consoleDefaultW, consoleDefaultH)
	settle(plgTester)
	plgTxt := strings.Join(plgTester.Texts(), " | ")
	if !strings.Contains(plgTxt, "demo-bundle") || !strings.Contains(plgTxt, "v1.0") {
		t.Fatalf("expected plugin card in grid: %s", plgTxt)
	}

	if _, err := plugindsl.InstallBundle(e.s.plugins.Dir(), plugindsl.LedgerTemplate()); err != nil {
		t.Fatalf("InstallBundle(ledger): %v", err)
	}
	e.s.plugins.Reload()
	appsTester := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.consoleExtensionsAppsTab()
	}), consoleDefaultW, consoleDefaultH)
	settle(appsTester)
	appsTxt := strings.Join(appsTester.Texts(), " | ")
	for _, want := range []string{"自定义", "内置", "打开", "卸载"} {
		if !strings.Contains(appsTxt, want) {
			t.Fatalf("apps card grid missing %q; got: %s", want, appsTxt)
		}
	}
	if err := appsTester.Click("卸载"); err != nil {
		t.Fatalf("click 卸载 on custom app card: %v", err)
	}
	settle(appsTester)
	if _, stillThere := e.s.plugins.Get("ledger"); stillThere {
		t.Fatalf("expected ledger custom app to be uninstalled")
	}
}

func TestSkillSuggestionCardTriggerSanitizeSaveAndDismiss(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	theme.SetSkin(theme.SkinPaper)
	e := newEnv(t)
	agentDir := t.TempDir()
	e.s.agentDir = agentDir
	e.s.skStore = sysmgr.NewSkillStore(agentDir)

	// Seed a multi-step session containing a secret token to verify sanitization
	e.s.addMsg(&message{role: roleUser, text: "扫描仓库依赖并生成安全升级检查单 token=sk-secret1234567890abcd", done: true})
	e.s.addMsg(&message{
		role: roleStep,
		done: true,
		steps: []stepItem{
			{kind: "tool", tool: "read", doneL: "Read go.mod", done: true},
			{kind: "tool", tool: "grep", doneL: "Grep direct dependencies", done: true},
			{kind: "tool", tool: "bash", doneL: "go list -m all", done: true},
			{kind: "tool", tool: "write", doneL: "Write upgrade-checklist.md", done: true},
		},
	})
	ans := e.s.addMsg(&message{role: roleAgent, text: "已完成依赖审计并输出升级清单。", done: true})

	sid := e.s.activeSessID()
	e.s.MaybeScheduleSkillSuggestion(sid, ans.id, 4)

	draft, stage, ok := e.s.ActiveSkillSuggestionDraft(sid, ans.id)
	if !ok || stage != "suggested" {
		t.Fatalf("expected active skill suggestion card, got ok=%v stage=%q", ok, stage)
	}
	if strings.Contains(draft.Content, "sk-secret1234567890abcd") || strings.Contains(draft.Description, "sk-secret1234567890abcd") {
		t.Fatalf("secret leaked into SuggestedSkillDraft: %+v", draft)
	}

	// Non-doubled subsequent turn in same session must NOT trigger a new suggestion
	ans2 := e.s.addMsg(&message{role: roleAgent, text: "补充说明。", done: true})
	e.s.MaybeScheduleSkillSuggestion(sid, ans2.id, 1)
	if _, _, ok2 := e.s.ActiveSkillSuggestionDraft(sid, ans2.id); ok2 {
		t.Fatalf("expected non-doubled tool call count to skip re-suggesting")
	}

	// Render inline card, toggle preview, then save skill
	ct := ui.NewTester(wrapHeadlessConsoleView(e.s, func() {
		e.s.RenderInlineSkillSuggestion(sid, ans.id)
	}), 720, 480)
	settle(ct)

	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"建议提炼为 Skill", "创建 Skill", "预览 SKILL.md", "忽略"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("skill suggestion card missing %q; got: %s", want, txt)
		}
	}
	if err := ct.Click("预览 SKILL.md"); err != nil {
		t.Fatalf("click 预览 SKILL.md: %v", err)
	}
	settle(ct)
	if !strings.Contains(strings.Join(ct.Texts(), " | "), "收起") {
		t.Fatalf("expected expanded preview with 收起 button")
	}

	if err := ct.Click("创建 Skill"); err != nil {
		t.Fatalf("click 创建 Skill: %v", err)
	}
	settle(ct)
	txt = strings.Join(ct.Texts(), " | ")
	if !strings.Contains(txt, "已保存为个人 Skill") || !strings.Contains(txt, "查看 Skill →") {
		t.Fatalf("expected saved confirmation state; got: %s", txt)
	}
	if _, found := e.s.skStore.Read(draft.SkillID, nil); !found {
		t.Fatalf("expected saved skill %q in SkillStore", draft.SkillID)
	}
}
