package apps

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/store"
)

func TestLanOfficeMigration_FeedsVisualScheduleAndEditorialReaderModel(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1. AddSource with visual weekly schedule + auto-extracted reference URLs.
	src, err := d.Feeds.AddSource(NewFeedSource{
		Name:      "跨境并购监管观察",
		Icon:      "⚖️",
		Target:    "跟踪最新跨境并购审查与反垄断公告 https://www.samr.gov.cn https://www.hkex.com.hk",
		Frequency: "weekly",
		TimeOfDay: "08:30",
		Weekdays:  []int{1, 4},
	})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if src.CronExpr != "30 8 * * 1,4" || len(src.URLs) != 2 {
		t.Fatalf("unexpected compiled source: cron=%q urls=%v", src.CronExpr, src.URLs)
	}

	// 2. UpdateSource synchronizes linked ScheduledTask cadence & title.
	updated, err := d.Feeds.UpdateSource(src.ID, NewFeedSource{
		Name:          "跨境并购与出口管制",
		Icon:          "🛡️",
		Target:        "跟踪并购与出口管制 https://www.mofcom.gov.cn",
		Frequency:     "interval",
		IntervalHours: 4,
	})
	if err != nil {
		t.Fatalf("UpdateSource: %v", err)
	}
	if updated.IntervalSec != 4*3600 || len(updated.URLs) != 1 {
		t.Fatalf("unexpected updated source: %+v", updated)
	}
	sc, ok := d.Schedules.Get(updated.ScheduleID)
	if !ok || sc.Kind != ScheduleInterval || sc.IntervalSeconds != 4*3600 {
		t.Fatalf("linked schedule out of sync: ok=%v %+v", ok, sc)
	}

	// 3. IngestScheduleOutput extracts structured Title, Overview, Takeaways, Markdown Body, and Sources.
	mdReport := "# 出口管制清单年度修订正式发布\n\n" +
		"商务部今日发布年度两用物项出口管制清单修订公告，将于下月起正式施行。\n\n" +
		"- 新增高端半导体检测设备与特定复合材料条目\n" +
		"- 明确技术资料跨境传输的合规申报时限\n\n" +
		"## 详细条款解读\n" +
		"详见官方原文 [商务部公告全文](https://www.mofcom.gov.cn/article/202612) 与合规指引 [港交所披露指引](https://www.hkex.com.hk/guide)。"
	posts := d.Feeds.IngestScheduleOutput(sc, mdReport)
	if len(posts) != 1 {
		t.Fatalf("expected 1 ingested post, got %d", len(posts))
	}
	p := posts[0]
	if p.Title != "出口管制清单年度修订正式发布" || len(p.Takeaways) != 2 || len(p.Sources) != 2 {
		t.Fatalf("unexpected parsed editorial post: title=%q takeaways=%v sources=%v", p.Title, p.Takeaways, p.Sources)
	}

	// 4. Starring and toggling read/unread.
	d.Feeds.SetStarred(p.ID, true)
	if d.Feeds.StarredCount() != 1 {
		t.Fatalf("expected StarredCount=1, got %d", d.Feeds.StarredCount())
	}
	d.Feeds.SetRead(p.ID, true)
	if d.Feeds.UnreadCount() != 0 {
		t.Fatalf("expected UnreadCount=0, got %d", d.Feeds.UnreadCount())
	}
	d.Feeds.SetRead(p.ID, false)
	if d.Feeds.UnreadCount() != 1 {
		t.Fatalf("expected UnreadCount=1 after marking unread, got %d", d.Feeds.UnreadCount())
	}
}

func TestLanOfficeMigration_CalendarConflictsAndAdvanceReminders(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	evA, err := d.Calendar.Add(NewCalendarEvent{
		Title:            "买方条款谈判",
		StartAt:          now.Add(3 * time.Hour), // 12:00
		EndAt:            now.Add(4 * time.Hour), // 13:00
		Category:         "meeting",
		RemindBeforeMins: []int{60, 15, 0},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(evA.AutoReminderIDs) != 3 || len(d.Reminders.Upcoming()) != 3 {
		t.Fatalf("expected 3 auto-synced reminders, got %v / %d", evA.AutoReminderIDs, len(d.Reminders.Upcoming()))
	}

	evB, err := d.Calendar.Add(NewCalendarEvent{
		Title:    "内部风控评审",
		StartAt:  now.Add(3*time.Hour + 30*time.Minute), // 12:30
		EndAt:    now.Add(4*time.Hour + 30*time.Minute), // 13:30
		Category: "deadline",
	})
	if err != nil {
		t.Fatal(err)
	}

	conflicts := DetectCalendarConflicts(d.Calendar.List())
	if len(conflicts) != 1 || conflicts[0].OverlapMins != 30 {
		t.Fatalf("expected 1 conflict with 30m overlap, got %+v", conflicts)
	}

	// Completing evA cancels its unfired auto-reminders and clears active time conflict.
	if _, err := d.Calendar.SetCompleted(evA.ID, true); err != nil {
		t.Fatal(err)
	}
	if len(d.Reminders.Upcoming()) != 0 {
		t.Fatalf("expected unfired reminders cancelled when completed, got %d", len(d.Reminders.Upcoming()))
	}
	if cfs := DetectCalendarConflicts(d.Calendar.List()); len(cfs) != 0 {
		t.Fatalf("completed events must not trigger active overlap warnings, got %+v", cfs)
	}
	_ = evB
}

func TestLanOfficeMigration_CloudAndStreamingASRMeetings(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// Mock cloud ASR endpoint handling BOTH streaming SSE (`stream=true`) and batch JSON (`/audio/transcriptions`).
	var gotModels []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/transcriptions" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mdl := r.FormValue("model")
		gotModels = append(gotModels, mdl)
		if r.FormValue("stream") == "true" {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, `data: {"type":"transcript.text.delta","delta":"补充协议定稿须在今日 17:00 前"}`)
			fmt.Fprintln(w, `data: {"type":"transcript.text.delta","delta":"发送买方律师。"}`)
			fmt.Fprintln(w, `data: [DONE]`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintln(w, `{"text":"违约金上限统一调整为合同总额的 15%。"}`)
	}))
	defer srv.Close()

	cfg := SpeechASRConfig{
		Provider:       "openai",
		BaseURL:        srv.URL + "/v1",
		APIKey:         "sk-test-cloud-asr",
		Model:          "gpt-4o-transcribe",
		StreamingModel: "gpt-4o-mini-transcribe",
		Language:       "zh",
	}

	// 1. Live streaming chunk uses StreamingModel via SSE.
	mtg, err := d.Meetings.Create("补充协议定稿例会", "recording")
	if err != nil {
		t.Fatal(err)
	}
	seg, err := d.Meetings.TranscribeStreamingChunk(context.Background(), mtg.ID, 1, []byte("RIFFmockwav"), ".wav", 0, 10, cfg)
	if err != nil {
		t.Fatalf("TranscribeStreamingChunk: %v", err)
	}
	if !strings.Contains(seg.Text, "补充协议定稿须在今日 17:00 前发送买方律师") {
		t.Fatalf("unexpected streaming SSE segment: %+v", seg)
	}

	// 2. Uploaded audio file uses batch Model.
	audioPath := filepath.Join(t.TempDir(), "sample.wav")
	if err := os.WriteFile(audioPath, []byte("RIFFmockfull"), 0o644); err != nil {
		t.Fatal(err)
	}
	mtg2, err := d.Meetings.Create("违约金条款复核", "upload")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Meetings.TranscribeAudioFile(context.Background(), mtg2.ID, audioPath, cfg); err != nil {
		t.Fatalf("TranscribeAudioFile: %v", err)
	}
	if len(gotModels) != 2 || gotModels[0] != "gpt-4o-mini-transcribe" || gotModels[1] != "gpt-4o-transcribe" {
		t.Fatalf("expected [streamingModel, batchModel], got %v", gotModels)
	}

	// 3. GenerateMinutesWithLLM + PromoteActionToTodo + AskQuestion with timestamp citations.
	summarized, err := d.Meetings.GenerateMinutesWithLLM(context.Background(), mtg.ID, func(_ context.Context, _, _ string) (string, error) {
		return "## 核心摘要\n确认今日 17:00 前发送补充协议定稿 ([00:00])。\n\n```actions-json\n[{\"title\":\"17:00 前发送补充协议定稿\",\"priority\":\"high\"}]\n```", nil
	})
	if err != nil {
		t.Fatalf("GenerateMinutesWithLLM: %v", err)
	}
	if len(summarized.ActionItems) != 1 || summarized.ActionItems[0].Title != "17:00 前发送补充协议定稿" {
		t.Fatalf("unexpected extracted actions: %+v", summarized.ActionItems)
	}
	td, err := d.Meetings.PromoteActionToTodo(mtg.ID, 0)
	if err != nil || td.Title != "17:00 前发送补充协议定稿" {
		t.Fatalf("PromoteActionToTodo: td=%+v err=%v", td, err)
	}
	qaTurn, err := d.Meetings.AskQuestion(context.Background(), mtg.ID, "什么时候发定稿？", func(_ context.Context, _, _ string) (string, error) {
		return "应在今日 17:00 前发送买方律师（参见 [00:00]）。", nil
	})
	if err != nil || len(qaTurn.Citations) != 1 || qaTurn.Citations[0] != "00:00" {
		t.Fatalf("unexpected QA turn: %+v err=%v", qaTurn, err)
	}
}
