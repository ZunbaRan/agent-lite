package loop

import (
	"strings"

	"agentlite/internal/modules"
)

// PackCatalogEntry pairs a declarative LoopPackSpec with its pack metadata.
type PackCatalogEntry struct {
	ID          string               `json:"id"`
	Name        string               `json:"name"`
	Version     string               `json:"version"`
	Description string               `json:"description"`
	Seed        string               `json:"seed"`
	Builtin     bool                 `json:"builtin"`
	Spec        modules.LoopPackSpec `json:"spec"`
}

// BuiltinLoopPacks returns the 5 out-of-the-box pan-business declarative Loop Packs
// covering Knowledge Base/SOPs, ToB Sales & Customer Success, Legal & Contract
// Compliance, Customer Ops & Receivables, and Multi-Project Engineering Health.
func BuiltinLoopPacks() []PackCatalogEntry {
	return []PackCatalogEntry{
		{
			ID:          "loop-pack-kb-sop",
			Name:        "知识库与跨项目口径保鲜",
			Version:     "1.0.0",
			Description: "跨多个项目自动核对产品定价、服务承诺、制度 SOP 的数字口径冲突与长期失修文档。",
			Seed:        "teal",
			Builtin:     true,
			Spec: modules.LoopPackSpec{
				PackSchema: 1,
				Domain:     "kb",
				Templates: []modules.LoopTemplateSpec{
					{
						ID:              "kb-cross-project-consistency",
						Title:           "保持知识库与对外口径一致",
						Icon:            "📚",
						Objective:       "持续扫描所有可访问项目中的产品手册、报价方案、Wiki 与 SOP，揪出跨文档数字/价格/参数冲突与过期未维护条目。",
						DefaultSchedule: "workday_morning",
						Metrics:         []string{"kb_conflict_pairs", "kb_stale_docs"},
						RubricMarkdown: `# 知识库与口径评审准则
- 优先报告同一业务指标、报价、费率、席位或 SLA 时限在不同项目或不同文档中出现数值不一致的情况。
- 每一处冲突必须同时引用两份原文档的准确文件名与行号原文。
- 草稿、历史归档（notes_archive）不视为现行冲突。`,
					},
				},
				Metrics: []modules.LoopMetricDefSpec{
					{
						ID:         "kb_conflict_pairs",
						Name:       "跨文档数值/口径冲突组数",
						Unit:       "组",
						SourceKind: "project_files",
						Op:         "conflict_pairs",
						Direction:  "down",
					},
					{
						ID:         "kb_stale_docs",
						Name:       "超 30 天未更新的核心规范文档",
						Unit:       "篇",
						SourceKind: "project_files",
						Op:         "stale_files",
						Direction:  "down",
						Filters: []modules.LoopMetricFilter{
							{Field: "age_days", Op: "gt", Num: 30},
						},
					},
				},
			},
		},
		{
			ID:          "loop-pack-sales",
			Name:        "商机跟进与续约风险巡检",
			Version:     "1.0.0",
			Description: "交叉巡检销售台账、客户会议纪要与交付记录，预警高意向商机断联、纪要承诺逾期与续约流失信号。",
			Seed:        "ochre",
			Builtin:     true,
			Spec: modules.LoopPackSpec{
				PackSchema: 1,
				Domain:     "sales",
				MustReport: []string{"sales-commitment-overdue"},
				Templates: []modules.LoopTemplateSpec{
					{
						ID:              "sales-pipeline-renewal-guard",
						Title:           "预防商机断联与续约客户流失",
						Icon:            "📈",
						Objective:       "持续核查客户商机表与沟通纪要，识别报价/谈判期停滞超 14 天的商机、会议承诺未兑现事项及临近续约存在负面信号的客户。",
						DefaultSchedule: "workday_morning",
						Metrics:         []string{"stalled_deals_count", "unfulfilled_commitments"},
						Extractors:      []string{"meeting_commitments"},
						RubricMarkdown: `# 商机与客户成功巡检准则
- 重点关注处于「报价」「商务谈判」「试用」「待续约」阶段但超过 14 天未更新进展的重点客户。
- 从会议纪要或沟通记录中识别明确的待办承诺与竞品对比信号，必须引用原句。
- 方案 A 默认给出积极推进动作（专项复盘/技术支持方案），方案 B 给出稳妥低打扰过渡动作。`,
					},
				},
				Extractors: []modules.LoopExtractorSpec{
					{
						ID:       "meeting_commitments",
						Title:    "会议纪要客户承诺与异议抽取",
						FactType: "client_commitment",
						Fields: []modules.LoopExtractorFieldDef{
							{Name: "client", Kind: "string", Description: "客户或项目名称"},
							{Name: "commitment", Kind: "clause_quote", Description: "承诺事项或客户核心异议原句"},
							{Name: "due_date", Kind: "date", Description: "约定完成日期"},
							{Name: "status", Kind: "enum", EnumValues: []string{"open", "done"}, Description: "兑现状态"},
						},
					},
				},
				Metrics: []modules.LoopMetricDefSpec{
					{
						ID:         "stalled_deals_count",
						Name:       "超 14 天未推进重点商机数",
						Unit:       "个",
						SourceKind: "table_rows",
						Op:         "count",
						Direction:  "down",
						Filters: []modules.LoopMetricFilter{
							{Field: "stage", Op: "in", Values: []string{"报价", "商务谈判", "谈判", "试用", "待续约", "proposal", "negotiation"}},
							{Field: "last_contact", Op: "older_than_days", Days: 14},
						},
						NullPolicy: "count_as_hit",
					},
					{
						ID:         "unfulfilled_commitments",
						Name:       "纪要待兑现客户承诺项",
						Unit:       "项",
						SourceKind: "facts",
						FactType:   "client_commitment",
						Op:         "count",
						Direction:  "down",
						Filters: []modules.LoopMetricFilter{
							{Field: "status", Op: "eq", Value: "open"},
						},
					},
				},
			},
		},
		{
			ID:          "loop-pack-legal",
			Name:        "合同履约与条款合规风控",
			Version:     "1.0.0",
			Description: "对各项目中的合同草稿、采购协议与服务条款进行非结构化条款盘点，监控责任上限缺失与自动续期截止窗口。",
			Seed:        "terracotta",
			Builtin:     true,
			Spec: modules.LoopPackSpec{
				PackSchema: 1,
				Domain:     "legal",
				MustReport: []string{"legal-missing-liability-cap"},
				Templates: []modules.LoopTemplateSpec{
					{
						ID:              "contract-clause-compliance",
						Title:           "加固合同关键条款与履约风控",
						Icon:            "⚖️",
						Objective:       "巡检所有项目中的合同、协议与商务条款文档，核查违约责任上限缺失、自动续约终止通知窗口临近及付款账期不一致风险。",
						DefaultSchedule: "workday_morning",
						Metrics:         []string{"missing_liability_cap_contracts", "upcoming_renewal_deadlines"},
						Extractors:      []string{"contract_liability_cap", "contract_renewal_window"},
						RubricMarkdown: `# 合同与法务风控评审准则
- 严格区分「明确缺失违约责任上限（absent）」与「非合同文档或扫描件不可读（unknown）」。
- 任何条款风险提示必须附上合同原文段落引用或全文核查范围说明。
- 提供的修订方案应可直接落地为文档红批修订提案或补充协议要点清单。`,
					},
				},
				Extractors: []modules.LoopExtractorSpec{
					{
						ID:       "contract_liability_cap",
						Title:    "合同违约责任/赔偿上限条款核查",
						FactType: "liability_cap_clause",
						Fields: []modules.LoopExtractorFieldDef{
							{Name: "cap_amount", Kind: "string", Description: "赔偿上限金额或比例表述"},
							{Name: "clause_quote", Kind: "clause_quote", Description: "责任限制条款原文"},
						},
					},
					{
						ID:       "contract_renewal_window",
						Title:    "自动续期与终止通知期限抽取",
						FactType: "renewal_notice_clause",
						Fields: []modules.LoopExtractorFieldDef{
							{Name: "expiry_date", Kind: "date", Description: "到期或通知截止日期"},
							{Name: "notice_days", Kind: "number", Description: "提前书面通知天数"},
							{Name: "clause_quote", Kind: "clause_quote", Description: "续期条款原文"},
						},
					},
				},
				Metrics: []modules.LoopMetricDefSpec{
					{
						ID:         "missing_liability_cap_contracts",
						Name:       "缺少赔偿责任上限的合同数",
						Unit:       "份",
						SourceKind: "facts",
						FactType:   "liability_cap_clause",
						Op:         "missing_fact",
						Direction:  "down",
					},
					{
						ID:         "upcoming_renewal_deadlines",
						Name:       "30 天内临近到期/续约通知窗口合同",
						Unit:       "份",
						SourceKind: "facts",
						FactType:   "renewal_notice_clause",
						Op:         "count",
						Direction:  "down",
						Filters: []modules.LoopMetricFilter{
							{Field: "expiry_date", Op: "within_days", Days: 30},
						},
					},
				},
			},
		},
		{
			ID:          "loop-pack-ops",
			Name:        "客服反馈热点与应收运营巡检",
			Version:     "1.0.0",
			Description: "聚合用户反馈池、客服工单表与应收回款台账，自动归并高频重复投诉并追踪超期未回款项。",
			Seed:        "rose",
			Builtin:     true,
			Spec: modules.LoopPackSpec{
				PackSchema: 1,
				Domain:     "ops",
				Templates: []modules.LoopTemplateSpec{
					{
						ID:              "support-ar-operations-loop",
						Title:           "监控客户高频痛点与应收账款健康",
						Icon:            "🧭",
						Objective:       "持续扫描反馈台账与财务回款记录，捕捉重复出现却未沉淀标准解答的用户痛点，以及逾期超过 30 天的待催收账款。",
						DefaultSchedule: "workday_morning",
						Metrics:         []string{"open_complaint_rows", "overdue_receivables_count"},
						RubricMarkdown: `# 运营与客户反馈巡检准则
- 相同根因的客户反馈应合并为一条高信噪比 Insight，并罗列多条原始记录作为证据。
- 对逾期应收账款提供分级沟通话术（温和对账确认 vs 正式催收函草稿）。`,
					},
				},
				Metrics: []modules.LoopMetricDefSpec{
					{
						ID:         "open_complaint_rows",
						Name:       "未闭环高优客户反馈/工单数",
						Unit:       "单",
						SourceKind: "table_rows",
						Op:         "count",
						Direction:  "down",
						Filters: []modules.LoopMetricFilter{
							{Field: "status", Op: "in", Values: []string{"待处理", "未解决", "open", "pending"}},
						},
					},
					{
						ID:         "overdue_receivables_count",
						Name:       "逾期超 30 天未结清应收笔数",
						Unit:       "笔",
						SourceKind: "table_rows",
						Op:         "count",
						Direction:  "down",
						Filters: []modules.LoopMetricFilter{
							{Field: "due_date", Op: "older_than_days", Days: 30},
							{Field: "payment_status", Op: "in", Values: []string{"未付", "逾期", "unpaid", "overdue"}},
						},
					},
				},
			},
		},
		{
			ID:          "loop-pack-code",
			Name:        "多项目工程健康与产品体验卓越度",
			Version:     "1.0.0",
			Description: "面向绑定了代码目录的项目，跨仓巡检首次上手断点、未处理错误边界、CI 门禁缺失与待清理技术债。",
			Seed:        "iris",
			Builtin:     true,
			Spec: modules.LoopPackSpec{
				PackSchema: 1,
				Domain:     "code",
				Templates: []modules.LoopTemplateSpec{
					{
						ID:              "engineering-product-excellence",
						Title:           "保持工程健康与产品体验卓越度",
						Icon:            "🛠️",
						Objective:       "跨本地代码项目巡检首次体验断点、静默吞错、TODO/FIXME 遗留风险点与跨模块配置不一致。",
						DefaultSchedule: "workday_morning",
						Metrics:         []string{"code_debt_markers"},
						RubricMarkdown: `# 工程健康与产品卓越度准则
- 聚焦真正影响用户首次上手、数据完整性或跨模块契约的问题，不报纯代码格式偏好。
- 优先区分架构级改进（Big ideas）与局部体验毛刺（Papercuts）。`,
					},
				},
				Metrics: []modules.LoopMetricDefSpec{
					{
						ID:         "code_debt_markers",
						Name:       "待清理 FIXME/TODO 风险标记文档数",
						Unit:       "处",
						SourceKind: "facts",
						FactType:   "debt_marker",
						Op:         "count",
						Direction:  "down",
					},
				},
			},
		},
	}
}

// SynthesizeCustomLoopFromPrompt turns a user's 1-sentence natural-language
// description ("Generate ⌘↵") into a structured Loop draft + deterministic
// metric specifications grounded in domain keywords.
func SynthesizeCustomLoopFromPrompt(prompt string) (Loop, []modules.LoopMetricDefSpec) {
	clean := strings.TrimSpace(prompt)
	lower := strings.ToLower(clean)

	packs := BuiltinLoopPacks()
	choose := func(packID string) (Loop, []modules.LoopMetricDefSpec) {
		for _, p := range packs {
			if p.ID == packID && len(p.Spec.Templates) > 0 {
				tpl := p.Spec.Templates[0]
				title := tpl.Title
				if len([]rune(clean)) >= 4 && len([]rune(clean)) <= 26 {
					title = clean
				}
				semMode := SemanticModeOff
				if clean != "" {
					semMode = SemanticModeOn
				}
				return Loop{
					PackID:         p.ID,
					TemplateID:     tpl.ID,
					PackVersion:    p.Version,
					Title:          title,
					Icon:           tpl.Icon,
					Domain:         p.Spec.Domain,
					Objective:      clean + "\n\n巡检基线目标：" + tpl.Objective,
					SchedulePreset: tpl.DefaultSchedule,
					RubricMD:       tpl.RubricMarkdown,
					MustReport:     p.Spec.MustReport,
					SemanticMode:   semMode,
					Status:         StatusActive,
				}, p.Spec.Metrics
			}
		}
		return Loop{}, nil
	}

	switch {
	case containsAny(lower, "合同", "法务", "条款", "违约", "合规", "续签", "contract", "legal", "clause"):
		return choose("loop-pack-legal")
	case containsAny(lower, "销售", "商机", "客户", "续约", "跟进", "纪要", "crm", "sales", "deal"):
		return choose("loop-pack-sales")
	case containsAny(lower, "客服", "工单", "投诉", "应收", "回款", "催款", "账单", "support", "ticket", "invoice"):
		return choose("loop-pack-ops")
	case containsAny(lower, "代码", "工程", "仓库", "ci", "bug", "性能", "安全", "code", "repo"):
		return choose("loop-pack-code")
	default:
		title := clean
		if runes := []rune(title); len(runes) > 24 {
			title = string(runes[:24]) + "…"
		}
		if title == "" {
			title = "跨项目业务一致性巡检"
			clean = "持续巡检所有可访问项目中的核心文档、表格与交付物，识别口径冲突与超期未更新事项。"
		}
		semMode := SemanticModeOff
		if strings.TrimSpace(prompt) != "" {
			semMode = SemanticModeOn
		}
		return Loop{
				PackID:         "custom",
				Title:          title,
				Icon:           "🔄",
				Domain:         "custom",
				Objective:      clean,
				SchedulePreset: "workday_morning",
				RubricMD:       "# 自定义巡检准则\n- 所有发现必须附带准确的项目文件名、行号或表格行引用。\n- 为每项问题提供激进根治（A）与稳妥最小改动（B）两套对比方案。",
				SemanticMode:   semMode,
				Status:         StatusActive,
			}, []modules.LoopMetricDefSpec{
				{
					ID:         "custom_conflict_pairs",
					Name:       "跨文档数值/口径不一致项",
					Unit:       "组",
					SourceKind: "project_files",
					Op:         "conflict_pairs",
					Direction:  "down",
				},
				{
					ID:         "custom_open_rows",
					Name:       "表格待办/未闭环记录数",
					Unit:       "条",
					SourceKind: "table_rows",
					Op:         "count",
					Direction:  "down",
					Filters: []modules.LoopMetricFilter{
						{Field: "status", Op: "in", Values: []string{"待处理", "未解决", "逾期", "open", "pending", "overdue"}},
					},
				},
			}
	}
}

func containsAny(haystack string, needles ...string) bool {
	for _, n := range needles {
		if isPureASCIIWord(n) {
			if containsASCIIWord(haystack, n) {
				return true
			}
			continue
		}
		if strings.Contains(haystack, n) {
			return true
		}
	}
	return false
}

func isPureASCIIWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')) {
			return false
		}
	}
	return true
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func containsASCIIWord(haystack, word string) bool {
	start := 0
	for start <= len(haystack)-len(word) {
		idx := strings.Index(haystack[start:], word)
		if idx < 0 {
			return false
		}
		pos := start + idx
		end := pos + len(word)
		leftOK := pos == 0 || !isASCIIAlnum(haystack[pos-1])
		rightOK := end == len(haystack) || !isASCIIAlnum(haystack[end])
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
	return false
}
