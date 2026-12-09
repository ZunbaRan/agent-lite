package memory

import (
	"strings"
	"testing"
)

func seedRoutingTestStore(t *testing.T) *Store {
	t.Helper()
	st := Open(t.TempDir())
	if _, err := st.CreateProjectSpace(
		"xinghai-hk",
		"星海资本香港并购",
		"deal",
		"Project Nebula / 港交所上市主体收购 / 客户联系人陈总 / SPA 赔偿上限原为 300 万港币",
	); err != nil {
		t.Fatalf("seed xinghai-hk: %v", err)
	}
	if _, err := st.CreateProjectSpace(
		"xinghai-sg",
		"星海资本新加坡并购",
		"deal",
		"星海新加坡子公司设立 / MAS 合规审批 / 赔偿上限 120 万新币",
	); err != nil {
		t.Fatalf("seed xinghai-sg: %v", err)
	}
	if _, err := st.CreateProjectSpace(
		"zhonghai-arb",
		"中海能源仲裁案",
		"matter",
		"贸仲 CIETAC 仲裁 / 对方索赔 2000 万 / 答辩状原截止日 12 月 22 日",
	); err != nil {
		t.Fatalf("seed zhonghai-arb: %v", err)
	}
	if _, err := st.CreateProjectSpace(
		"agent-lite-v2",
		"Agent Lite V2 研发",
		"research",
		"MyGo 桌面端 / PocketBase / 局域网 A2A 通信模块",
	); err != nil {
		t.Fatalf("seed agent-lite-v2: %v", err)
	}
	return st
}

// TestProjectRoutingMatrix exercises 48 representative real-world user messages
// across all 4 Project lifecycle dimensions:
//  1. Project Creation Triggers (positive, negative, 7d cooldown, cooldown override)
//  2. Off-Topic & Project-Switch Detection (Main Chat & Side Chat, aliases, stay)
//  3. Multi-Project Behavior (true ambiguity vs explicit multi-project vs targeted)
//  4. Side Chat Isolation (unbound guard, bound stay, bound drift)
func TestProjectRoutingMatrix(t *testing.T) {
	st := seedRoutingTestStore(t)
	st.RecordProjectSuggestionDismissed("蓝海基金香港IPO")

	type routingCase struct {
		name            string
		category        string
		sessionKind     string
		mounts          []string
		prompt          string
		wantKind        ProjectRoutingKind
		wantMatchedIDs  []string // optional: every listed ID must appear in MatchedProjects
		wantExactMatchN int      // optional (>0): exact count of MatchedProjects
		wantHintSubstr  string   // optional: FormatRoutingHint must contain this
		wantHintEmpty   bool
	}

	cases := []routingCase{
		// ========== A. Project Creation — Positive Triggers (10 cases) ==========
		{
			name:           "A01_explicit_create_cn",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "帮我新建一个项目：蓝盾医疗 B 轮融资，预计下个月交割。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A02_explicit_create_en",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "Please create a new project for Orion AI Series C due diligence.",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A03_explicit_create_while_other_mounted",
			category:       "create_yes",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "先放一边星海资本香港并购，帮我另建一个项目叫「云杉生物出海合规」。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A04_explicit_case_intake",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "帮我立个案子：华创科技专利侵权诉讼，后面要整理证据清单。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A05_implicit_new_deal_with_timeline",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "刚接了一个新客户「光年机器人」的股权收购案，合同金额 8000 万，预计 Q2 交割，后面要持续跟进尽调和 SPA 条款。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A06_implicit_new_arbitration_intake",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "新接了一个跨境供应链仲裁案，下周启动答辩状准备，后面要持续推进证据归档。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A07_implicit_new_rd_project",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "我们要启动一个新项目：内部知识库架构重构，预计三个月持续推进并按周归档里程碑。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A08_formal_doc_intake",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "这是新客户发来的 ~/Desktop/光年机器人_股权收购协议_v1.pdf，帮我收进项目里持续跟进。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A09_cooldown_bypass_explicit_ask",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "现在正式帮我新建一个项目空间：蓝海基金香港IPO。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},
		{
			name:           "A10_cooldown_bypass_formal_doc",
			category:       "create_yes",
			sessionKind:    "main",
			prompt:         "刚接了蓝海基金香港IPO的正式合同 ~/Documents/蓝海基金_正式合同_v2.pdf，预计 Q3 交割，帮我持续跟进。",
			wantKind:       RouteCreateSuggest,
			wantHintSubstr: "project_create_hint",
		},

		// ========== B. Project Creation — Negative / Non-Triggers & Cooldown (9 cases) ==========
		{
			name:          "B01_chitchat_greeting",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "早上好",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "B02_oneoff_translation",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "帮我把这段跨境并购条款翻译成英文，发个临时邮件用。",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "B03_oneoff_reminder",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "提醒我明天下午 3 点去拿快递。",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "B04_conceptual_qa_about_deals",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "SPA 里的 MAC 条款和交割先决条件有什么区别？",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "B05_list_existing_projects",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "我现在有哪些项目？帮我列一下项目列表。",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "B06_oneoff_email_draft",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "帮我写一封礼貌婉拒合作邀约的邮件。",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "B07_single_turn_math",
			category:      "create_no",
			sessionKind:   "main",
			prompt:        "帮我算一下 12800 乘以 1.06 是多少。",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:           "B08_cooldown_suppresses_implicit_intake",
			category:       "create_no",
			sessionKind:    "main",
			prompt:         "刚接了蓝海基金香港IPO的尽调跟进，预计下月持续推进，帮我梳理下思路。",
			wantKind:       RouteCreateCooldown,
			wantHintSubstr: "project_create_cooldown",
		},
		{
			name:           "B09_cooldown_suppresses_casual_mention",
			category:       "create_no",
			sessionKind:    "main",
			prompt:         "顺便聊聊蓝海基金香港IPO最近的估值区间怎么看。",
			wantKind:       RouteCreateCooldown,
			wantHintSubstr: "project_create_cooldown",
		},

		// ========== C. Project Switch, Passive Hit & Stay (10 cases) ==========
		{
			name:           "C01_main_mounted_A_mentions_B_full_title",
			category:       "switch",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "中海能源仲裁案的答辩状截止日改到 12 月 28 日了，帮我记一下。",
			wantKind:       RouteSwitchHint,
			wantMatchedIDs: []string{"zhonghai-arb"},
			wantHintSubstr: "project_switch_hint",
		},
		{
			name:           "C02_main_mounted_A_explicit_switch_to_B",
			category:       "switch",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "先切到 Agent Lite V2 研发，看看 PocketBase 的表结构。",
			wantKind:       RouteSwitchHint,
			wantMatchedIDs: []string{"agent-lite-v2"},
			wantHintSubstr: "project_switch_hint",
		},
		{
			name:           "C03_main_mounted_A_mentions_B_by_description_alias",
			category:       "switch",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "贸仲 CIETAC 那边发来延期通知了，帮我看看原截止日。",
			wantKind:       RouteSwitchHint,
			wantMatchedIDs: []string{"zhonghai-arb"},
			wantHintSubstr: "project_switch_hint",
		},
		{
			name:           "C04_main_mounted_A_mentions_sibling_B_explicitly",
			category:       "switch",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "先放一边香港这边，看看新加坡并购的 MAS 合规进度。",
			wantKind:       RouteSwitchHint,
			wantMatchedIDs: []string{"xinghai-sg"},
			wantHintSubstr: "project_switch_hint",
		},
		{
			name:           "C05_main_mounted_A_switch_to_other_sibling",
			category:       "switch",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "切到星海另外一个项目看看进展。",
			wantKind:       RouteSwitchHint,
			wantMatchedIDs: []string{"xinghai-sg"},
			wantHintSubstr: "project_switch_hint",
		},
		{
			name:           "C06_side_bound_A_drifts_to_B",
			category:       "switch",
			sessionKind:    "side",
			mounts:         []string{"xinghai-hk"},
			prompt:         "顺便把中海能源仲裁案的新进展写进 OVERVIEW 吧。",
			wantKind:       RouteSwitchHint,
			wantMatchedIDs: []string{"zhonghai-arb"},
			wantHintSubstr: "project_switch_hint",
		},
		{
			name:           "C07_main_unmounted_passive_hit_by_alias",
			category:       "passive_hit",
			sessionKind:    "main",
			prompt:         "Project Nebula 客户联系人陈总刚说赔偿上限改成 500 万港币，帮我更新一下。",
			wantKind:       RoutePassiveHit,
			wantMatchedIDs: []string{"xinghai-hk"},
			wantHintSubstr: "passive_project_hit",
		},
		{
			name:           "C08_main_unmounted_passive_hit_by_id",
			category:       "passive_hit",
			sessionKind:    "main",
			prompt:         "查一下 zhonghai-arb 目前对方索赔金额是多少。",
			wantKind:       RoutePassiveHit,
			wantMatchedIDs: []string{"zhonghai-arb"},
			wantHintSubstr: "passive_project_hit",
		},
		{
			name:          "C09_mounted_A_stays_on_topic_via_shared_prefix",
			category:      "stay",
			sessionKind:   "main",
			mounts:        []string{"xinghai-hk"},
			prompt:        "星海这边的赔偿上限改到 500 万港币，帮我同步更新一下。",
			wantKind:      RouteMountedStay,
			wantHintEmpty: true,
		},
		{
			name:          "C10_mounted_A_continues_without_repeating_name",
			category:      "stay",
			sessionKind:   "main",
			mounts:        []string{"xinghai-hk"},
			prompt:        "把今天的会议纪要重点补充到 OVERVIEW.md 里。",
			wantKind:      RouteMountedStay,
			wantHintEmpty: true,
		},

		// ========== D. Off-Topic Personal / Utility While Mounted (6 cases) ==========
		{
			name:           "D01_mounted_A_asks_restaurant",
			category:       "off_topic",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "晚上请朋友吃饭，帮我推荐几家国贸附近好吃的川菜馆。",
			wantKind:       RouteOffTopic,
			wantHintSubstr: "project_off_topic",
		},
		{
			name:           "D02_mounted_A_asks_flight_weather",
			category:       "off_topic",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "帮我看看明天北京天气怎么样，飞上海的航班会不会延误？",
			wantKind:       RouteOffTopic,
			wantHintSubstr: "project_off_topic",
		},
		{
			name:           "D03_mounted_A_personal_reminder",
			category:       "off_topic",
			sessionKind:    "main",
			mounts:         []string{"zhonghai-arb"},
			prompt:         "提醒我下班顺路去超市买牛奶。",
			wantKind:       RouteOffTopic,
			wantHintSubstr: "project_off_topic",
		},
		{
			name:           "D04_mounted_A_quick_code_utility",
			category:       "off_topic",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "帮我写一段 Python 代码，实现 CSV 转 JSON。",
			wantKind:       RouteOffTopic,
			wantHintSubstr: "project_off_topic",
		},
		{
			name:           "D05_mounted_A_exchange_rate_calc",
			category:       "off_topic",
			sessionKind:    "main",
			mounts:         []string{"agent-lite-v2"},
			prompt:         "帮我算下 500 美元按 7.25 汇率换算成人民币是多少。",
			wantKind:       RouteOffTopic,
			wantHintSubstr: "project_off_topic",
		},
		{
			name:           "D06_mounted_A_pomodoro_timer",
			category:       "off_topic",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk"},
			prompt:         "帮我开一个 25 分钟番茄钟，顺便给我讲个笑话放松下。",
			wantKind:       RouteOffTopic,
			wantHintSubstr: "project_off_topic",
		},

		// ========== E. Multi-Project Ambiguity (HARD GUARD — 6 cases) ==========
		{
			name:           "E01_unmounted_shared_prefix_xinghai",
			category:       "multi_ambig",
			sessionKind:    "main",
			prompt:         "星海那边刚发来新版合同，帮我把赔偿上限改一下写进项目笔记。",
			wantKind:       RouteAmbiguity,
			wantMatchedIDs: []string{"xinghai-hk", "xinghai-sg"},
			wantHintSubstr: "project_ambiguity",
		},
		{
			name:           "E02_unmounted_shared_suffix_binggou",
			category:       "multi_ambig",
			sessionKind:    "main",
			prompt:         "并购项目今天刚收到尽调反馈，帮我同步更新 OVERVIEW。",
			wantKind:       RouteAmbiguity,
			wantMatchedIDs: []string{"xinghai-hk", "xinghai-sg"},
			wantHintSubstr: "project_ambiguity",
		},
		{
			name:           "E03_two_mounted_unspecified_write_deadline",
			category:       "multi_ambig",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk", "zhonghai-arb"},
			prompt:         "把截止日改到 12 月 30 日，写进 OVERVIEW.md。",
			wantKind:       RouteAmbiguity,
			wantMatchedIDs: []string{"xinghai-hk", "zhonghai-arb"},
			wantHintSubstr: "project_ambiguity",
		},
		{
			name:           "E04_two_mounted_unspecified_note_append",
			category:       "multi_ambig",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk", "zhonghai-arb"},
			prompt:         "帮我记一条进展：对方律师刚回复接受初版方案。",
			wantKind:       RouteAmbiguity,
			wantMatchedIDs: []string{"xinghai-hk", "zhonghai-arb"},
			wantHintSubstr: "project_ambiguity",
		},
		{
			name:           "E05_two_mounted_both_siblings_shared_token",
			category:       "multi_ambig",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk", "xinghai-sg"},
			prompt:         "星海项目刚审批通过了，帮我更新一下状态。",
			wantKind:       RouteAmbiguity,
			wantMatchedIDs: []string{"xinghai-hk", "xinghai-sg"},
			wantHintSubstr: "project_ambiguity",
		},
		{
			name:           "E06_three_mounted_unspecified_write",
			category:       "multi_ambig",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk", "xinghai-sg", "zhonghai-arb"},
			prompt:         "把今天的客户口头确认内容落盘到项目笔记里。",
			wantKind:       RouteAmbiguity,
			wantMatchedIDs: []string{"xinghai-hk", "xinghai-sg", "zhonghai-arb"},
			wantHintSubstr: "project_ambiguity",
		},

		// ========== F. Multi-Project Explicit & Targeted (5 cases) ==========
		{
			name:           "F01_unmounted_explicit_compare_two",
			category:       "multi_explicit",
			sessionKind:    "main",
			prompt:         "帮我对比一下星海资本香港并购和中海能源仲裁案目前的核心风险点。",
			wantKind:       RouteMultiProjectExplicit,
			wantMatchedIDs: []string{"xinghai-hk", "zhonghai-arb"},
			wantHintSubstr: "multi_project_context",
		},
		{
			name:           "F02_unmounted_explicit_compare_siblings",
			category:       "multi_explicit",
			sessionKind:    "main",
			prompt:         "对比一下星海资本香港并购和星海资本新加坡并购两边的赔偿上限差异。",
			wantKind:       RouteMultiProjectExplicit,
			wantMatchedIDs: []string{"xinghai-hk", "xinghai-sg"},
			wantHintSubstr: "multi_project_context",
		},
		{
			name:           "F03_two_mounted_explicit_aggregate",
			category:       "multi_explicit",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk", "zhonghai-arb"},
			prompt:         "帮我把这两个项目本周最紧迫的截止日期汇总成一张清单。",
			wantKind:       RouteMultiProjectExplicit,
			wantMatchedIDs: []string{"xinghai-hk", "zhonghai-arb"},
			wantHintSubstr: "multi_project_context",
		},
		{
			name:           "F04_unmounted_cross_link_source",
			category:       "multi_explicit",
			sessionKind:    "main",
			prompt:         "把通用模板从星海资本香港并购共享链接到星海资本新加坡并购的 sources 里，不要复制两份。",
			wantKind:       RouteMultiProjectExplicit,
			wantMatchedIDs: []string{"xinghai-hk", "xinghai-sg"},
			wantHintSubstr: "multi_project_context",
		},
		{
			name:           "F05_two_mounted_target_one_specifically",
			category:       "multi_explicit",
			sessionKind:    "main",
			mounts:         []string{"xinghai-hk", "zhonghai-arb"},
			prompt:         "只更新中海能源仲裁案：把答辩状截止日改成 12 月 29 日，星海那边先不动。",
			wantKind:       RouteMountedTargeted,
			wantMatchedIDs: []string{"zhonghai-arb"},
			wantHintSubstr: "mounted_project_target",
		},

		// ========== G. Side Chat Isolation (3 cases) ==========
		{
			name:            "G01_side_unbound_mentions_project_for_write",
			category:        "side_chat",
			sessionKind:     "side",
			prompt:          "把星海资本香港并购的赔偿上限改到 600 万港币写进 OVERVIEW。",
			wantKind:        RouteSideChatUnboundRef,
			wantMatchedIDs:  []string{"xinghai-hk"},
			wantExactMatchN: 1,
			wantHintSubstr:  "side_chat_unbound_project_guard",
		},
		{
			name:          "G02_side_unbound_general_brainstorm",
			category:      "side_chat",
			sessionKind:   "side",
			prompt:        "帮我头脑风暴一下桌面端产品冷启动的 3 个增长点子。",
			wantKind:      RouteNone,
			wantHintEmpty: true,
		},
		{
			name:          "G03_side_bound_stays_in_mounted_project",
			category:      "side_chat",
			sessionKind:   "side",
			mounts:        []string{"agent-lite-v2"},
			prompt:        "整理一下 A2A 局域网扫描的状态机边界情况，写进 notes。",
			wantKind:      RouteMountedStay,
			wantHintEmpty: true,
		},
	}

	if len(cases) != 49 {
		t.Fatalf("expected 49 matrix cases, got %d", len(cases))
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dec := st.AnalyzeProjectRouting(ProjectRoutingRequest{
				UserText:        tc.prompt,
				SessionKind:     tc.sessionKind,
				MountedProjects: tc.mounts,
			})
			if dec.Kind != tc.wantKind {
				t.Errorf("[%s] prompt=%q mounts=%v -> got kind=%q (reason=%q, matched=%v), want %q",
					tc.category, tc.prompt, tc.mounts, dec.Kind, dec.Reason, projectIDs(dec.MatchedProjects), tc.wantKind)
			}
			gotIDs := projectIDs(dec.MatchedProjects)
			if tc.wantExactMatchN > 0 && len(gotIDs) != tc.wantExactMatchN {
				t.Errorf("expected exactly %d matched project(s), got %v", tc.wantExactMatchN, gotIDs)
			}
			for _, wantID := range tc.wantMatchedIDs {
				if !containsStr(gotIDs, wantID) {
					t.Errorf("expected matched project %q in %v", wantID, gotIDs)
				}
			}
			hint := st.FormatRoutingHint(dec)
			if tc.wantHintEmpty && hint != "" {
				t.Errorf("expected empty routing hint, got %q", hint)
			}
			if tc.wantHintSubstr != "" && !strings.Contains(hint, tc.wantHintSubstr) {
				t.Errorf("expected routing hint to contain %q, got %q", tc.wantHintSubstr, hint)
			}
		})
	}
}

func projectIDs(ps []ProjectMeta) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.ID)
	}
	return out
}

func containsStr(ss []string, target string) bool {
	for _, s := range ss {
		if s == target {
			return true
		}
	}
	return false
}
