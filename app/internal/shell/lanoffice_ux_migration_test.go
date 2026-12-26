package shell

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentlite/internal/apps"
	"agentlite/internal/theme"
)

func TestLanOfficeMigration_FeedReaderAndVisualScheduleUI(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1180)
	settle(ct)

	src, err := e.data.Feeds.AddSource(apps.NewFeedSource{
		Name:      "全球法律 AI 动态",
		Icon:      "⚖️",
		Target:    "关注法律科技进展 https://example.com/legal-ai",
		Frequency: "weekdays",
		TimeOfDay: "08:30",
	})
	if err != nil {
		t.Fatal(err)
	}
	post, err := e.data.Feeds.AddPost(apps.NewFeedPost{
		SourceID:   src.ID,
		SourceName: src.Name,
		SourceIcon: src.Icon,
		Title:      "2026 法律大模型评测基准发布",
		Overview:   "最新评测涵盖合同审阅、检索证据链与合规推理三大维度。",
		Body:       "## 评测亮点\n本次基准覆盖 18 类真实商事交易场景，重点考察证据溯源准确率。",
		Takeaways:  []string{"覆盖 18 类真实商事交易场景", "要求每条结论绑定原文证据"},
		Sources: []apps.FeedCitation{
			{Title: "LegalBench 2026 官方报告", URL: "https://example.com/legalbench-2026", Domain: "example.com"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	e.s.consoleSwitchView(cViewFeed)
	settle(ct)

	txt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"2026 法律大模型评测基准发布", "1 条证据 · 阅读全文", "全部", "未读", "收藏"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("upgraded Feed stream missing %q; got: %s", want, txt)
		}
	}

	// Open Visual Schedule Picker form and verify zero cron/timezone clutter + frequency controls.
	if err := ct.Click("+ 添加监控源"); err != nil {
		t.Fatalf("click + 添加监控源: %v", err)
	}
	settle(ct)
	formTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"关注主题", "关注内容与要求", "更新周期", "每天", "工作日", "每周", "每月", "按小时"} {
		if !strings.Contains(formTxt, want) {
			t.Fatalf("visual feed schedule form missing %q; got: %s", want, formTxt)
		}
	}
	_ = ct.Click("取消")
	settle(ct)

	// Open Full-Article Editorial Reader and verify Takeaways + Evidence & Sources + Back navigation.
	if err := ct.Click("1 条证据 · 阅读全文"); err != nil {
		t.Fatalf("open full article reader: %v", err)
	}
	settle(ct)
	readerTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"← 返回动态", "核心要点", "覆盖 18 类真实商事交易场景", "证据与引用来源", "LegalBench 2026 官方报告"} {
		if !strings.Contains(readerTxt, want) {
			t.Fatalf("article reader missing %q; got: %s", want, readerTxt)
		}
	}
	if !e.data.Feeds.ListPosts("", false)[0].Read {
		t.Fatalf("opening article in reader should mark post read: %s", post.ID)
	}
	if err := ct.Click("← 返回动态"); err != nil {
		t.Fatalf("back from reader: %v", err)
	}
	settle(ct)
}

func TestLanOfficeMigration_ProviderSpeechASRandCalendarMeetingsUI(t *testing.T) {
	defer theme.SetSkin(theme.SkinPaper)
	e, _ := newConsoleViewsTestEnv(t)
	ct := ui.NewTester(e.s.ConsoleView, consoleDefaultW, 1280)
	settle(ct)

	// 1. Configure Speech Recognition & Streaming Speech Recognition models in Settings -> Providers.
	e.s.OpenSpeechASRProviderSettings(cViewCalendar)
	settle(ct)

	asrTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"语音识别与流式转写模型", "语音识别模型", "流式语音识别模型", "OpenAI Transcribe", "SiliconFlow 硅基流动"} {
		if !strings.Contains(asrTxt, want) {
			t.Fatalf("Provider Speech ASR page missing %q; got: %s", want, asrTxt)
		}
	}

	au := asrUI(e.s)
	e.s.setStr("prov:asr:model", &au.modelDraft, "gpt-4o-transcribe")
	e.s.setStr("prov:asr:smodel", &au.streamModelDraft, "gpt-4o-mini-transcribe")
	e.s.setStr("prov:asr:key", &au.apiKeyDraft, "sk-asr-live-key")
	if err := ct.Click("保存语音模型配置"); err != nil {
		t.Fatalf("save speech ASR config: %v", err)
	}
	settle(ct)

	eff := e.s.effectiveSpeechASRConfig(e.s.settings.get())
	if !eff.IsConfigured() || eff.Model != "gpt-4o-transcribe" || eff.StreamingModel != "gpt-4o-mini-transcribe" {
		t.Fatalf("unexpected saved SpeechASR config: %+v", eff)
	}

	// 2. Calendar Multi-View, Conflict Warning Callout, Inspector, and Cloud Meetings Tab.
	now := e.data.Now()
	baseDay := time.Date(now.Year(), now.Month(), now.Day(), 14, 0, 0, 0, now.Location())
	ev1, _ := e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:            "并购协议定稿会",
		StartAt:          baseDay,
		EndAt:            baseDay.Add(time.Hour),
		Category:         "meeting",
		Location:         "3号会议室",
		RemindBeforeMins: []int{30, 0},
	})
	_, _ = e.data.Calendar.Add(apps.NewCalendarEvent{
		Title:    "紧急客户电话",
		StartAt:  baseDay.Add(30 * time.Minute),
		EndAt:    baseDay.Add(90 * time.Minute),
		Category: "deadline",
	})

	// Seed a cloud-ASR meeting with AI minutes & an extracted action item.
	mtg, _ := e.data.Meetings.Create("补充协议条款例会", "upload")
	_ = e.data.Meetings.AppendSegment(mtg.ID, apps.MeetingSegment{
		Seq: 1, StartSec: 0, EndSec: 12, Text: "周五 17:00 前向买方发送定稿版本。",
	}, "gpt-4o-transcribe")
	_, _ = e.data.Meetings.SaveMinutes(mtg.ID, "## 核心摘要\n确认周五 17:00 前发送定稿。", []apps.MeetingActionItem{
		{Title: "周五 17:00 前向买方发送定稿版本", Priority: "high"},
	})

	e.s.consoleSwitchView(cViewCalendar)
	settle(ct)

	calTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"日程日历", "待办清单", "会议纪要", "周视图", "日视图", "时间冲突提示", "重叠 30 分钟"} {
		if !strings.Contains(calTxt, want) {
			t.Fatalf("upgraded Calendar workspace missing %q; got: %s", want, calTxt)
		}
	}

	// Switch to 24-hour Week Time-Grid view and open Event Inspector.
	if err := ct.Click("周视图"); err != nil {
		t.Fatalf("switch to Week view: %v", err)
	}
	settle(ct)
	if err := ct.Click(ev1.Title); err != nil {
		t.Fatalf("click event in Week grid: %v", err)
	}
	settle(ct)
	inspTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"日程详情", "3号会议室", "提前 30 分钟 · 准点提醒", "与以下日程时间重叠"} {
		if !strings.Contains(inspTxt, want) {
			t.Fatalf("Calendar right inspector missing %q; got: %s", want, inspTxt)
		}
	}

	// Switch to Meetings tab, verify Cloud ASR Ready banner (zero local offline model), and promote action item to Todos!
	if err := ct.Click("会议纪要"); err != nil {
		t.Fatalf("switch to Meetings tab: %v", err)
	}
	settle(ct)
	mtgTxt := strings.Join(ct.Texts(), " | ")
	for _, want := range []string{"云端语音识别已就绪", "gpt-4o-transcribe", "gpt-4o-mini-transcribe", "补充协议条款例会", "针对本次会议提问", "+ 加入待办"} {
		if !strings.Contains(mtgTxt, want) {
			t.Fatalf("Meetings workspace missing %q; got: %s", want, mtgTxt)
		}
	}
	if err := ct.Click("+ 加入待办"); err != nil {
		t.Fatalf("promote meeting action item to todo: %v", err)
	}
	settle(ct)
	todos := e.data.Todos.List(apps.FilterOpen)
	foundPromoted := false
	for _, td := range todos {
		if td.Title == "周五 17:00 前向买方发送定稿版本" {
			foundPromoted = true
			break
		}
	}
	if !foundPromoted {
		t.Fatalf("expected meeting action item promoted into Data.Todos; got %+v", todos)
	}
}
