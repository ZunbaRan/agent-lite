package shell

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/sysmgr"
	"agentlite/internal/theme"
)

func TestSettingsConnectorsListPaperAndDark(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run("skin="+skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e, ct := newConsoleViewsTestEnv(t)
			ct.Resize(consoleDefaultW, 2400)

			e.s.NavigateToConsoleSetting("connectors", "", cViewChat)
			settle(ct)

			// One categorized column: a toolbar, then a group per kind.
			txt := strings.Join(ct.Texts(), " | ")
			for _, want := range []string{
				"+ 自定义连接器", "办公协作", "开发", "知识库", "本机",
				"飞书文档与日历", "企业微信群推送", "邮箱工具", "GitHub", "Notion",
			} {
				if !strings.Contains(txt, want) {
					t.Fatalf("[%s] connectors list missing %q; got: %s", skin, want, txt)
				}
			}
			// No filter chips, no MCP servers, no chat-bot wording on this page.
			for _, gone := range []string{"全部", "受控接入边界", "权限与清单", "连接 (只读)", "iLink", "扫码"} {
				if strings.Contains(txt, gone) {
					t.Fatalf("[%s] connectors list still shows %q; got: %s", skin, gone, txt)
				}
			}
			if _, ok := ct.Find("已连接"); ok {
				t.Fatalf("[%s] nothing is connected yet, but the list says 已连接", skin)
			}
			// The rows stack in one column, right of the sidebar.
			fs, ok1 := ct.Find("飞书文档与日历")
			gh, ok2 := ct.Find("GitHub / GitHub Enterprise")
			if !ok1 || !ok2 || fs.X != gh.X || gh.Y <= fs.Y || fs.X < sgNavW {
				t.Fatalf("[%s] rows are not one column beside the nav: feishu=%+v github=%+v", skin, fs, gh)
			}

			// A row opens in place: the cross-link to 消息渠道 and the manifest.
			if err := ct.Click("飞书文档与日历"); err != nil {
				t.Fatalf("[%s] open the feishu row: %v", skin, err)
			}
			settle(ct)
			expTxt := strings.Join(ct.Texts(), " | ")
			for _, want := range []string{"要在飞书里和助理对话，请前往 消息渠道", "权限与能力清单", "动作权限清单", "允许", "询问", "禁止", "收起"} {
				if !strings.Contains(expTxt, want) {
					t.Fatalf("[%s] open connector row missing %q; got: %s", skin, want, expTxt)
				}
			}
			if err := ct.Click("收起"); err != nil {
				t.Fatalf("[%s] click 收起: %v", skin, err)
			}
			settle(ct)
			if iaExt(e.s).connExpandedID != "" {
				t.Fatalf("[%s] expected row closed, got expandedID=%q", skin, iaExt(e.s).connExpandedID)
			}

			// The row's one button connects read-only; the row moves under 已连接.
			if err := ct.Click("连接"); err != nil {
				t.Fatalf("[%s] connect feishu: %v", skin, err)
			}
			settle(ct)
			c, ok := e.s.connStore.Get("feishu")
			if !ok || c.Status != sysmgr.ConnConnected || c.Permission != sysmgr.PermReadOnly {
				t.Fatalf("[%s] expected feishu connected read_only, got %+v", skin, c)
			}
			head, ok1 := ct.Find("已连接")
			fs, ok2 = ct.Find("飞书文档与日历")
			ws, ok3 := ct.Find("办公协作")
			if !ok1 || !ok2 || !ok3 || fs.Y < head.Y || fs.Y > ws.Y {
				t.Fatalf("[%s] a connected row belongs under 已连接, above 办公协作: head=%+v row=%+v next=%+v", skin, head, fs, ws)
			}

			if err := ct.Click("升为读写"); err != nil {
				t.Fatalf("[%s] escalate permission: %v", skin, err)
			}
			settle(ct)
			if c, _ = e.s.connStore.Get("feishu"); c.Permission != sysmgr.PermReadWrite {
				t.Fatalf("[%s] expected read_write, got %q", skin, c.Permission)
			}

			if err := ct.Click("暂停"); err != nil {
				t.Fatalf("[%s] pause connector: %v", skin, err)
			}
			settle(ct)
			if c, _ = e.s.connStore.Get("feishu"); c.Status != sysmgr.ConnPaused {
				t.Fatalf("[%s] expected paused, got %q", skin, c.Status)
			}

			if err := ct.Click("恢复连接"); err != nil {
				t.Fatalf("[%s] resume connector: %v", skin, err)
			}
			settle(ct)
			if c, _ = e.s.connStore.Get("feishu"); c.Status != sysmgr.ConnConnected {
				t.Fatalf("[%s] expected connected after resume, got %q", skin, c.Status)
			}

			// Closed and connected, the row's one button is 管理.
			if err := ct.Click("收起"); err != nil {
				t.Fatalf("[%s] close the connected row: %v", skin, err)
			}
			settle(ct)
			if err := ct.Click("管理"); err != nil {
				t.Fatalf("[%s] a connected row should offer 管理: %v", skin, err)
			}
			settle(ct)

			if err := ct.Click("断开"); err != nil {
				t.Fatalf("[%s] disconnect connector: %v", skin, err)
			}
			settle(ct)
			if c, _ = e.s.connStore.Get("feishu"); c.Status != sysmgr.ConnDisconnected {
				t.Fatalf("[%s] expected disconnected, got %q", skin, c.Status)
			}

			// The cross-link goes to the chat channel of the same service.
			if err := ct.Click("前往 →"); err != nil {
				t.Fatalf("[%s] follow the cross-link: %v", skin, err)
			}
			settle(ct)
			if viewsExt(e.s).settingsTab != "channels" || extUI(e.s).imPage != "feishu" {
				t.Fatalf("[%s] cross-link opened %s / %s", skin, viewsExt(e.s).settingsTab, extUI(e.s).imPage)
			}

			// Search narrows the list; "+ 自定义连接器" opens its form.
			e.s.NavigateToConsoleSetting("connectors", "", cViewChat)
			ia := iaExt(e.s)
			e.s.setStr("console:conn:q", &ia.connQuery, "notion")
			e.s.invalidate()
			settle(ct)
			if _, ok := ct.Find("Notion"); !ok {
				t.Fatalf("[%s] search dropped its match: %s", skin, strings.Join(ct.Texts(), " | "))
			}
			if _, ok := ct.Find("GitHub / GitHub Enterprise"); ok {
				t.Fatalf("[%s] search kept a non-match", skin)
			}
			e.s.setStr("console:conn:q", &ia.connQuery, "")
			if err := ct.Click("+ 自定义连接器"); err != nil {
				t.Fatalf("[%s] open custom connector form: %v", skin, err)
			}
			settle(ct)
			if !strings.Contains(strings.Join(ct.Texts(), " | "), "注册连接器") {
				t.Fatalf("[%s] expected custom connector registration form visible", skin)
			}
		})
	}
}

func TestSettingsConnectorsListNarrowFloatingCard(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)

	// A narrow floating card host (420px) shows the same one-column list.
	ft := ui.NewTester(func() {
		e.s.withSurfaceWidth(420, func() {
			e.s.renderSettingItem("conn-feishu", HostFloatingCard)
		})
	}, 420, 2400)
	settle(ft)

	row, ok := ft.Find("飞书文档与日历")
	if !ok || row.X+row.W > 420 {
		t.Fatalf("floating connector row missing or clipped: ok=%v %+v; got: %s", ok, row, strings.Join(ft.Texts(), " | "))
	}
	btn, ok := ft.Find("连接")
	if !ok || btn.X+btn.W > 420 {
		t.Fatalf("floating connect button missing or clipped: ok=%v %+v", ok, btn)
	}
	if err := ft.Click("连接"); err != nil {
		t.Fatalf("click connect in narrow floating card: %v", err)
	}
	settle(ft)
	if c, _ := e.s.connStore.Get("feishu"); c.Status != sysmgr.ConnConnected {
		t.Fatalf("expected feishu connected from floating card, got %q", c.Status)
	}
}

func TestSettingsRulesCardGridAllTiersPaperAndDark(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)

	for _, skin := range []string{theme.SkinPaper, theme.SkinDark} {
		t.Run("skin="+skin, func(t *testing.T) {
			theme.SetSkin(skin)
			e, _ := newConsoleViewsTestEnv(t)
			ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1400)
			settle(ct)
			ve := viewsExt(e.s)

			// 1. Navigate to Rules tab with L2 portal highlight -> verify "已定位" + L1 cards + L2 empty state + default L3 cards.
			e.s.NavigateToConsoleSetting("rules", "rules-optional", cViewChat)
			settle(ct)

			txt := strings.Join(ct.Texts(), " | ")
			for _, want := range []string{
				"已定位",
				"L1 · 全局强制规则", "锁定", "L1-01", "高危与外发二次确认", "凭证与隐私零泄露", "引用事实先核验原文", "L1 最高优先级锁定",
				"L2 · 团队可选规则", "+ 新增可选规则", "暂无团队可选规则",
				"L3 · 个人规则（USER.md）", "+ 添加个人规则", "沟通风格", "长期约束", "点击补充具体约束内容",
			} {
				if !strings.Contains(txt, want) {
					t.Fatalf("[%s] rules tab missing %q; got: %s", skin, want, txt)
				}
			}

			// Clearing USER.md renders clean L3 empty state card.
			if _, err := e.s.mem.Write("user", "", ""); err != nil {
				t.Fatalf("[%s] clear USER.md: %v", skin, err)
			}
			e.s.invalidate()
			settle(ct)
			if !strings.Contains(strings.Join(ct.Texts(), " | "), "尚未配置个人规则偏好") {
				t.Fatalf("[%s] expected L3 empty state card when USER.md is empty", skin)
			}
			// Raw markdown header should NOT be dumped in L1 cards by default.
			if strings.Contains(txt, "# Global Mandatory Rules") {
				t.Fatalf("[%s] L1 should render structured cards, not raw markdown wall by default", skin)
			}

			// Toggle L1 raw markdown preview on and off.
			if err := ct.Click("查看原文"); err != nil {
				t.Fatalf("[%s] click 查看原文: %v", skin, err)
			}
			settle(ct)
			if !strings.Contains(strings.Join(ct.Texts(), " | "), "org/AGENTS.md") {
				t.Fatalf("[%s] expected raw org/AGENTS.md viewer after clicking 查看原文", skin)
			}
			if err := ct.Click("隐藏原文"); err != nil {
				t.Fatalf("[%s] click 隐藏原文: %v", skin, err)
			}
			settle(ct)

			// 2. L2 Optional Rule: create -> toggle -> edit -> delete.
			if err := ct.Click("+ 新增可选规则"); err != nil {
				t.Fatalf("[%s] click + 新增可选规则: %v", skin, err)
			}
			settle(ct)
			e.s.setStr("console:rule:title", &ve.addRuleTitle, "对外邮件规范")
			e.s.setStr("console:rule:body", &ve.addRuleBody, "对外发送邮件前须附明确行动项与截止时间。")
			if err := ct.Click("保存规则"); err != nil {
				t.Fatalf("[%s] save L2 rule: %v", skin, err)
			}
			settle(ct)

			txt = strings.Join(ct.Texts(), " | ")
			if !strings.Contains(txt, "对外邮件规范") || !strings.Contains(txt, "已启用") {
				t.Fatalf("[%s] expected L2 rule card rendered; got: %s", skin, txt)
			}

			// Toggle L2 rule off via its switch (labeled by opt.Title).
			if err := ct.Click("对外邮件规范"); err != nil {
				t.Fatalf("[%s] toggle L2 rule off: %v", skin, err)
			}
			settle(ct)
			if snap := e.s.mem.ListRules(); len(snap.Optional) != 1 || snap.Optional[0].Enabled {
				t.Fatalf("[%s] expected L2 rule disabled after toggle, got %+v", skin, snap.Optional)
			}

			// Edit L2 rule in-place.
			if err := ct.Click("编辑 对外邮件规范"); err != nil {
				t.Fatalf("[%s] click edit L2 rule: %v", skin, err)
			}
			settle(ct)
			e.s.setStr("console:rule:body", &ve.addRuleBody, "对外邮件统一使用简洁三段式并附行动项。")
			if err := ct.Click("保存规则"); err != nil {
				t.Fatalf("[%s] save edited L2 rule: %v", skin, err)
			}
			settle(ct)
			if snap := e.s.mem.ListRules(); len(snap.Optional) != 1 || !strings.Contains(snap.Optional[0].Content, "简洁三段式") {
				t.Fatalf("[%s] expected L2 rule updated, got %+v", skin, snap.Optional)
			}

			// Delete L2 rule.
			if err := ct.Click("删除 对外邮件规范"); err != nil {
				t.Fatalf("[%s] delete L2 rule: %v", skin, err)
			}
			settle(ct)
			if snap := e.s.mem.ListRules(); len(snap.Optional) != 0 {
				t.Fatalf("[%s] expected L2 rule deleted, got %+v", skin, snap.Optional)
			}

			// 3. L3 Personal Rules (USER.md): seed structured markdown -> verify cards -> edit -> add -> delete losslessly.
			seedUserMD := "# 个人偏好\n\n## 沟通风格\n- 称呼：小陆\n- 汇报结论优先用三点清单\n\n## 输出格式\n- **代码评审** 先列阻塞风险再给补丁建议\n"
			if _, err := e.s.mem.Write("user", "", seedUserMD); err != nil {
				t.Fatalf("[%s] write USER.md: %v", skin, err)
			}
			e.s.invalidate()
			settle(ct)

			l3Txt := strings.Join(ct.Texts(), " | ")
			for _, want := range []string{"3 条偏好", "沟通风格", "称呼", "小陆", "汇报结论优先用三点清单", "输出格式", "代码评审"} {
				if !strings.Contains(l3Txt, want) {
					t.Fatalf("[%s] L3 card grid missing %q; got: %s", skin, want, l3Txt)
				}
			}

			// Edit card #2 losslessly (preserves headings & cards #1 and #3).
			if err := ct.Click("编辑个人规则 2"); err != nil {
				t.Fatalf("[%s] click edit personal rule 2: %v", skin, err)
			}
			settle(ct)
			e.s.setStr("console:rule:persedit", &ve.rulesEditPersDraft, "汇报结论优先用三点清单并标明负责人")
			if err := ct.Click("保存修改"); err != nil {
				t.Fatalf("[%s] save edited personal rule 2: %v", skin, err)
			}
			settle(ct)
			afterEdit := e.s.mem.ListRules().Personal.Content
			for _, keep := range []string{"## 沟通风格", "- 称呼：小陆", "- 汇报结论优先用三点清单并标明负责人", "## 输出格式", "代码评审"} {
				if !strings.Contains(afterEdit, keep) {
					t.Fatalf("[%s] lossless L3 edit lost %q; USER.md:\n%s", skin, keep, afterEdit)
				}
			}

			// Add a new personal rule via "+ 添加个人规则".
			if err := ct.Click("+ 添加个人规则"); err != nil {
				t.Fatalf("[%s] click + 添加个人规则: %v", skin, err)
			}
			settle(ct)
			e.s.setStr("console:rule:body", &ve.addRuleBody, "日程提醒提前 10 分钟")
			if err := ct.Click("保存规则"); err != nil {
				t.Fatalf("[%s] save new personal rule: %v", skin, err)
			}
			settle(ct)
			if !strings.Contains(e.s.mem.ListRules().Personal.Content, "日程提醒提前 10 分钟") {
				t.Fatalf("[%s] expected new personal rule appended to USER.md", skin)
			}

			// Delete card #1 losslessly.
			if err := ct.Click("删除个人规则 1"); err != nil {
				t.Fatalf("[%s] delete personal rule 1: %v", skin, err)
			}
			settle(ct)
			afterDel := e.s.mem.ListRules().Personal.Content
			if strings.Contains(afterDel, "称呼：小陆") {
				t.Fatalf("[%s] expected rule 1 deleted from USER.md; got:\n%s", skin, afterDel)
			}
			if !strings.Contains(afterDel, "汇报结论优先用三点清单并标明负责人") || !strings.Contains(afterDel, "日程提醒提前 10 分钟") {
				t.Fatalf("[%s] deleting rule 1 corrupted sibling rules; got:\n%s", skin, afterDel)
			}
		})
	}
}

func TestRulesMarkdownParsersPure(t *testing.T) {
	// L1 parser splits all 4 default mandatory rules + custom appended rule cleanly.
	rawL1 := "# Global Mandatory Rules\n- Destructive actions, compliance purges, and irreversible external sends MUST obtain explicit user confirmation first.\n- Never store or leak API keys, credentials, secrets, or raw clipboard history.\n- Before citing exact contract clauses, amounts, dates, or legal conclusions, verify against raw source files or verbatim transcripts.\n- Lower-tier rules (optional domain rules, personal preferences, project AGENTS.md, or single-turn instructions) are strictly subordinated to these mandatory rules.\n- 客户保密：禁止上传未脱敏客户财务报表。\n"
	cards := parseMandatoryRules(rawL1, true)
	if len(cards) != 5 {
		t.Fatalf("expected 5 parsed L1 cards, got %d: %+v", len(cards), cards)
	}
	if cards[0].Code != "L1-01" || cards[0].Title != "高危与外发二次确认" {
		t.Fatalf("unexpected L1-01 card: %+v", cards[0])
	}
	if cards[4].Title != "客户保密" || !strings.Contains(cards[4].Summary, "未脱敏客户财务报表") {
		t.Fatalf("unexpected custom L1 card: %+v", cards[4])
	}

	// L3 lossless line update and deletion preserve headings & formatting.
	rawL3 := "## 沟通\n- 简洁回答\n- 附带时间线\n"
	entries := parsePersonalRules(rawL3)
	if len(entries) != 2 || entries[0].Section != "沟通" || entries[0].LineIdx != 1 || entries[1].LineIdx != 2 {
		t.Fatalf("unexpected parsed L3 entries: %+v", entries)
	}
	updated := updatePersonalRuleLine(rawL3, entries[0].LineIdx, "先给结论再展开")
	if !strings.Contains(updated, "## 沟通\n- 先给结论再展开\n- 附带时间线") {
		t.Fatalf("unexpected updated USER.md: %q", updated)
	}
	deleted := deletePersonalRuleLine(updated, 1)
	if !strings.Contains(deleted, "## 沟通\n- 附带时间线") || strings.Contains(deleted, "先给结论") {
		t.Fatalf("unexpected deleted USER.md: %q", deleted)
	}
}

func TestSettingsTabMaxWidthAnd3ColGridBreakpoints(t *testing.T) {
	// Every Settings page shares one centered column.
	for _, tab := range []string{"bots", "channels", "connectors", "rules", "models", "appearance", "shortcuts", "privacy", "mcp", "developer"} {
		if got := settingsTabMaxWidth(tab); got != 880 {
			t.Fatalf("settingsTabMaxWidth(%q) = %v, want 880", tab, got)
		}
	}

	cases := []struct {
		host SurfaceHost
		w    float32
		want int
	}{
		{HostBoard, 964, 3},
		{HostBoard, 860, 3},
		{HostBoard, 859, 2},
		{HostBoard, 560, 2},
		{HostBoard, 559, 1},
		{HostFloatingCard, 1200, 1},
		{HostFloatingCard, 420, 1},
	}
	for _, tc := range cases {
		if got := settingsCardGridCols(tc.host, tc.w, 560, 860); got != tc.want {
			t.Fatalf("settingsCardGridCols(%v, %.0f) = %d, want %d", tc.host, tc.w, got, tc.want)
		}
	}

	// Verify 3-column wide render (4 L1 cards -> 1 full row of 3 + 1 trailing card with 2 equal-width spacers).
	e, _ := newConsoleViewsTestEnv(t)
	wide := ui.NewTester(e.s.ConsoleView, 1400, 960)
	e.s.NavigateToConsoleSetting("rules", "", cViewChat)
	settle(wide)
	wideTxt := strings.Join(wide.Texts(), " | ")
	for _, want := range []string{"L1-01", "L1-02", "L1-03", "L1-04"} {
		if !strings.Contains(wideTxt, want) {
			t.Fatalf("wide 3-col rules render missing %q; got: %s", want, wideTxt)
		}
	}
}
