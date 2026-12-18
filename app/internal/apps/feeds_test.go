package apps

import (
	"testing"
	"time"

	"agentlite/internal/store"
)

func TestFeeds_ScheduleSync_And_DigestIngestion(t *testing.T) {
	dir, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	d, err := Open(dir, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	// 1. AddSource creates linked recurring ScheduledTask (Category="monitor", DeliveryMode="feed").
	src, err := d.Feeds.AddSource(NewFeedSource{
		Name:           "开源技术巡检",
		Target:         "github.com · Agent, MCP",
		SchedulePreset: "workday_morning",
	})
	if err != nil {
		t.Fatalf("AddSource: %v", err)
	}
	if src.ScheduleID == "" {
		t.Fatal("expected non-empty linked ScheduleID")
	}
	sc, ok := d.Schedules.Get(src.ScheduleID)
	if !ok || sc.Category != "monitor" || sc.DeliveryMode != "feed" || sc.Paused {
		t.Fatalf("unexpected linked schedule: ok=%v %+v", ok, sc)
	}

	// 2. Pausing FeedSource pauses linked schedule; resuming unpauses it.
	if _, err := d.Feeds.SetSourceEnabled(src.ID, false); err != nil {
		t.Fatal(err)
	}
	if sc2, _ := d.Schedules.Get(src.ScheduleID); !sc2.Paused {
		t.Fatalf("expected linked schedule paused, got %+v", sc2)
	}
	if _, err := d.Feeds.SetSourceEnabled(src.ID, true); err != nil {
		t.Fatal(err)
	}
	if sc3, _ := d.Schedules.Get(src.ScheduleID); sc3.Paused {
		t.Fatalf("expected linked schedule resumed, got %+v", sc3)
	}

	// 3. NO_REPLY emits 0 posts; real output extracts title, overview, and URL without touching Inbox.
	if posts := d.Feeds.IngestScheduleOutput(sc, "NO_REPLY"); len(posts) != 0 {
		t.Fatalf("expected 0 posts for NO_REPLY, got %+v", posts)
	}
	posts := d.Feeds.IngestScheduleOutput(sc, "1. Go 1.27.4 安全补丁发布\n修复了 HTTP/3 连接池边界问题，建议升级。\n原文：https://go.dev/doc/devel/release")
	if len(posts) != 1 {
		t.Fatalf("expected 1 ingested post, got %+v", posts)
	}
	if posts[0].Title != "Go 1.27.4 安全补丁发布" || posts[0].URL != "https://go.dev/doc/devel/release" {
		t.Fatalf("unexpected parsed post: %+v", posts[0])
	}
	if d.Feeds.UnreadCount() != 1 {
		t.Fatalf("expected UnreadCount=1, got %d", d.Feeds.UnreadCount())
	}
	if len(d.Inbox.List("all", "all")) != 0 {
		t.Fatalf("feed digest must NEVER leak into Inbox!")
	}

	// 4. DeleteSource removes both FeedSource and linked ScheduledTask.
	if err := d.Feeds.DeleteSource(src.ID); err != nil {
		t.Fatal(err)
	}
	if _, stillExists := d.Schedules.Get(src.ScheduleID); stillExists {
		t.Fatal("expected linked ScheduledTask deleted with FeedSource")
	}
}
