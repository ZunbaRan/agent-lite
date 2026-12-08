package plugindsl

import (
	"agentlite/internal/pbhost"
	"agentlite/internal/plugin"
)

// GoldenTemplates returns 3 high-craft L2 App templates (Quick Ledger, Habit
// Tracker, Lightweight CRM) ready for agent adaptation or one-click install.
func GoldenTemplates() []Bundle {
	return []Bundle{
		LedgerTemplate(),
		HabitsTemplate(),
		CRMTemplate(),
	}
}

// LedgerTemplate is a personal expense tracker supporting both Master-Detail
// editing and a 2-slot Blueprint Board (Summary KPIs + Expense Ledger).
func LedgerTemplate() Bundle {
	return Bundle{
		Manifest: plugin.Manifest{
			ID: "ledger", Name: "Quick Ledger", Description: "Personal expense tracker with category filters and live totals",
			Version: "1.0.0", Kind: plugin.KindL2, Category: plugin.CategoryCustom, Tone: "moss", Icon: "wallet",
			PrimaryView: "ledger:main", SplashView: "ledger:home",
			Collections: []string{"ledger_entries"},
			Capabilities: []plugin.CapabilityDef{
				{ID: "ledger:main", Kind: "open", Label: "Quick Ledger", When: "the user wants to log or review expenses"},
				{ID: "ledger:summary", Kind: "open", Label: "Spending Summary", When: "the user wants an overview of total spending"},
			},
			Board: &plugin.BoardSpec{
				ID: "ledger-board", Title: "Personal Finance", Desc: "Spending overview and transaction list",
				Slots: []plugin.BoardSlotSpec{
					{FragmentID: "ledger:summary", Label: "Spending Overview", Tone: "moss", Row: 0, ColSpan: 12},
					{FragmentID: "ledger:main", Label: "Transactions", Tone: "moss", Row: 1, ColSpan: 12},
				},
			},
		},
		Schema: pbhost.Schema{
			Collections: []pbhost.CollectionSpec{{
				Name: "ledger_entries",
				Fields: []pbhost.FieldSpec{
					{Name: "title", Type: "text", Label: "Item", Required: true},
					{Name: "amount", Type: "number", Label: "Amount", Required: true},
					{Name: "category", Type: "select", Label: "Category", Options: []string{"Food", "Transport", "SaaS", "Other"}, Default: "Food"},
					{Name: "note", Type: "text", Label: "Note"},
				},
			}},
		},
		Views: ViewsSpec{
			Views: []ViewSpec{
				{
					ID: "ledger:main", Title: "Quick Ledger", Template: "master_detail",
					Collection: "ledger_entries", TitleField: "title", SubtitleField: "note",
					BadgeField: "category", ValueField: "amount", ValuePrefix: "¥",
					FilterField: "category",
					SummaryKPIs: []SummaryKPI{
						{Label: "Total", Op: "sum", Field: "amount", Prefix: "¥", Tone: "ok"},
						{Label: "Entries", Op: "count", Tone: "neutral"},
						{Label: "Avg", Op: "avg", Field: "amount", Prefix: "¥", Tone: "neutral"},
					},
					QuickAdd: []QuickAddItem{
						{Field: "title", Placeholder: "Coffee, lunch, subway…"},
						{Field: "amount", Placeholder: "Amount"},
					},
					DetailFields: []string{"title", "amount", "category", "note"},
				},
				{
					ID: "ledger:summary", Title: "Spending Summary", Template: "summary",
					Collection: "ledger_entries",
					SummaryKPIs: []SummaryKPI{
						{Label: "Total Spent", Op: "sum", Field: "amount", Prefix: "¥", Tone: "ok"},
						{Label: "Transactions", Op: "count", Tone: "neutral"},
						{Label: "Average Ticket", Op: "avg", Field: "amount", Prefix: "¥", Tone: "warn"},
					},
				},
				{
					ID: "ledger:home", Title: "Quick Ledger", Template: "splash", Collection: "ledger_entries",
					Kicker: "PERSONAL FINANCE", Headline: "每一笔花销，心里有数",
					Subtitle: "轻量记账与分类汇总，点按进入完整账单。",
					CTALabel: "打开记账本", TargetView: "ledger:main", ArtKind: "ring",
					QuickLinks: []SplashLink{{Label: "消费概览", TargetView: "ledger:summary"}},
				},
			},
		},
		SkillMD: "# Quick Ledger\n\n- Open `ledger:main` whenever the user logs spending or asks about expenses.\n- Use `plugin_records` on collection `ledger_entries` to add or update items.",
		SeedRecords: map[string][]map[string]any{
			"ledger_entries": {
				{"title": "Specialty Coffee", "amount": 36, "category": "Food", "note": "Morning oat latte"},
				{"title": "DeepSeek API Top-up", "amount": 100, "category": "SaaS", "note": "Monthly quota"},
			},
		},
	}
}

// HabitsTemplate is a daily habit check-in app with checkbox rows and streak KPIs.
func HabitsTemplate() Bundle {
	return Bundle{
		Manifest: plugin.Manifest{
			ID: "habits", Name: "Habit Check-in", Description: "Daily habit tracker with one-click check-ins and completion KPIs",
			Version: "1.0.0", Kind: plugin.KindL2, Category: plugin.CategoryCustom, Tone: "terracotta", Icon: "flame",
			PrimaryView: "habits:main", SplashView: "habits:home",
			Collections: []string{"habits"},
			Capabilities: []plugin.CapabilityDef{
				{ID: "habits:main", Kind: "open", Label: "Habit Check-in", When: "the user wants to track or check off daily habits"},
			},
		},
		Schema: pbhost.Schema{
			Collections: []pbhost.CollectionSpec{{
				Name: "habits",
				Fields: []pbhost.FieldSpec{
					{Name: "title", Type: "text", Label: "Habit", Required: true},
					{Name: "cadence", Type: "select", Label: "Cadence", Options: []string{"Daily", "Weekday", "Weekly"}, Default: "Daily"},
					{Name: "done", Type: "bool", Label: "Done Today", Default: false},
					{Name: "note", Type: "text", Label: "Why"},
				},
			}},
		},
		Views: ViewsSpec{
			Views: []ViewSpec{
				{
					ID: "habits:main", Title: "Habit Check-in", Template: "master_detail",
					Collection: "habits", TitleField: "title", SubtitleField: "note",
					BadgeField: "cadence", CheckField: "done", FilterField: "cadence",
					SummaryKPIs: []SummaryKPI{
						{Label: "Done Today", Op: "count_true", Field: "done", Tone: "ok"},
						{Label: "Total Habits", Op: "count", Tone: "neutral"},
					},
					QuickAdd:     []QuickAddItem{{Field: "title", Placeholder: "New habit, e.g. Read 20 min"}},
					DetailFields: []string{"title", "cadence", "done", "note"},
				},
				{
					ID: "habits:home", Title: "Habit Check-in", Template: "splash", Collection: "habits",
					Kicker: "DAILY RHYTHM", Headline: "每天一点点，保持好节奏",
					Subtitle: "轻点打卡，专注你真正在意的小习惯。",
					CTALabel: "开始今日打卡", TargetView: "habits:main", ArtKind: "check",
				},
			},
		},
		SkillMD: "# Habit Check-in\n\n- Open `habits:main` when the user checks off or reviews daily habits.",
		SeedRecords: map[string][]map[string]any{
			"habits": {
				{"title": "Read 20 minutes", "cadence": "Daily", "done": true, "note": "Before sleep"},
				{"title": "Stretch & walk", "cadence": "Weekday", "done": false, "note": "Afternoon break"},
			},
		},
	}
}

// CRMTemplate is a lightweight deal/project tracker with stage filters and pipeline total.
func CRMTemplate() Bundle {
	return Bundle{
		Manifest: plugin.Manifest{
			ID: "crm", Name: "Deal Tracker", Description: "Lightweight CRM pipeline with stage filters and deal values",
			Version: "1.0.0", Kind: plugin.KindL2, Category: plugin.CategoryCustom, Tone: "rose", Icon: "briefcase",
			PrimaryView: "crm:main", SplashView: "crm:home",
			Collections: []string{"crm_deals"},
			Capabilities: []plugin.CapabilityDef{
				{ID: "crm:main", Kind: "open", Label: "Deal Tracker", When: "the user wants to track leads, clients, or project deals"},
			},
		},
		Schema: pbhost.Schema{
			Collections: []pbhost.CollectionSpec{{
				Name: "crm_deals",
				Fields: []pbhost.FieldSpec{
					{Name: "name", Type: "text", Label: "Account / Deal", Required: true},
					{Name: "stage", Type: "select", Label: "Stage", Options: []string{"Lead", "Active", "Won"}, Default: "Lead"},
					{Name: "value", Type: "number", Label: "Value (K)", Default: 0},
					{Name: "next_step", Type: "text", Label: "Next Step"},
				},
			}},
		},
		Views: ViewsSpec{
			Views: []ViewSpec{
				{
					ID: "crm:main", Title: "Deal Tracker", Template: "master_detail",
					Collection: "crm_deals", TitleField: "name", SubtitleField: "next_step",
					BadgeField: "stage", ValueField: "value", ValuePrefix: "$", FilterField: "stage",
					SummaryKPIs: []SummaryKPI{
						{Label: "Pipeline", Op: "sum", Field: "value", Prefix: "$", Suffix: "K", Tone: "ok"},
						{Label: "Deals", Op: "count", Tone: "neutral"},
					},
					QuickAdd: []QuickAddItem{
						{Field: "name", Placeholder: "Account or project name"},
						{Field: "value", Placeholder: "Value (K)"},
					},
					DetailFields: []string{"name", "stage", "value", "next_step"},
				},
				{
					ID: "crm:home", Title: "Deal Tracker", Template: "splash", Collection: "crm_deals",
					Kicker: "PIPELINE", Headline: "关键商机，一步不漏",
					Subtitle: "按阶段推进跟进事项，点击条目独立展开详情卡。",
					CTALabel: "进入商机看板", TargetView: "crm:main", ArtKind: "deck",
				},
			},
		},
		SkillMD: "# Deal Tracker\n\n- Open `crm:main` to review deals or update pipeline stages.",
	}
}
