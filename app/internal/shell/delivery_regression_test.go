package shell

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentlite/internal/agent"
	"agentlite/internal/artifact"
)

func TestMediaMarkdownSessionAndDirectoryChange(t *testing.T) {
	s, _, raw := mediaEnv(t)
	first, second := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(first, "first.png"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(second, "second.png"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	s.sess.records = []SessionRecord{{ID: "a", WorkDir: first}, {ID: "b", WorkDir: first}}
	s.sess.activeID = "a"
	a, err := s.artifactSvc.Create(artifact.CreateInput{SessionID: "a", Content: raw})
	if err != nil {
		t.Fatal(err)
	}
	p, l := s.panelStreamMarkdownOpts(13), s.liteStreamMarkdownOpts()
	if _, err = p.LoadImage("first.png"); err != nil {
		t.Fatal(err)
	}
	if _, err = l.LoadImage("artifact://" + a.ID); err != nil {
		t.Fatal(err)
	}
	s.sess.activeID = "b"
	p, l = s.panelStreamMarkdownOpts(13), s.liteStreamMarkdownOpts()
	if _, err = p.LoadImage("artifact://" + a.ID); err == nil {
		t.Fatal("panel kept session A")
	}
	if _, err = l.LoadImage("artifact://" + a.ID); err == nil {
		t.Fatal("lite kept session A")
	}
	s.sessionByID("b").WorkDir = second
	p, l = s.panelStreamMarkdownOpts(13), s.liteStreamMarkdownOpts()
	if _, err = p.LoadImage("second.png"); err != nil {
		t.Fatal(err)
	}
	if _, err = l.LoadImage("second.png"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.LoadImage("first.png"); err == nil {
		t.Fatal("reused old directory")
	}
}

func TestDeliveryAfterPreflightOnTwoIdenticalPrompts(t *testing.T) {
	s, b, raw := mediaEnv(t)
	for i := 1; i <= 2; i++ {
		id := fmt.Sprintf("u%d", i)
		img := agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(raw), Label: id + ".png", MimeType: "image/png"}
		s.dispatchUserMessageWithImages("inspect", "test", false, []agent.ImageAttachment{img})
		m := s.chat.msgs[len(s.chat.msgs)-1]
		mediaWait(t, s, func() bool { return !m.awaitingPrompt && len(m.parts) == 1 && m.parts[0].DeliveryID != "" })
		if m.entryID != "" {
			t.Fatalf("claimed previous user before persistence: %s", m.entryID)
		}
		b.mu.Lock()
		b.msgs = append(b.msgs, agent.SessionMessage{Role: "user", EntryID: id, Text: "inspect"})
		b.mu.Unlock()
		s.applyEvent(agent.Event{Kind: agent.TurnDone})
		mediaWait(t, s, func() bool {
			ds, _ := s.artifactSvc.ListDeliveries(s.activeSessID())
			return len(ds) == i && ds[i-1].EntryID == id && ds[i-1].Name == id+".png"
		})
	}
	s.chat.msgs = nil
	s.hydrateRestoredMessages(b.SessionMessages())
	for i, m := range s.chat.msgs {
		if len(m.parts) != 1 || m.parts[0].Name != fmt.Sprintf("u%d.png", i+1) {
			t.Fatal(i, m.parts)
		}
	}
}

func TestDeliveryHistoryTurnWindowsAndReceipts(t *testing.T) {
	s, b, raw := mediaEnv(t)
	at := func(n int64) time.Time { return time.UnixMilli(n) }
	msgs := s.sessionMessagesToMsgs([]agent.SessionMessage{
		{Role: "user", EntryID: "u1", Timestamp: 100}, {Role: "assistant", Text: "late", EntryID: "a1", Timestamp: 180},
		{Role: "user", EntryID: "u2", Timestamp: 200},
		{Role: "user", EntryID: "u3", Timestamp: 300}, {Role: "assistant", Text: "last", EntryID: "a3", Timestamp: 390},
	})
	for _, d := range []artifact.DeliveryRecord{
		{ID: "first", Role: "assistant", CreatedAt: at(110)},
		{ID: "only", CreatedAt: at(220)},
		{ID: "exact", EntryID: "a3", CreatedAt: at(120)},
		{ID: "unloaded", EntryID: "old", CreatedAt: at(130)},
	} {
		s.mergeDelivery(&msgs, d, true)
	}
	if len(msgs) != 6 {
		t.Fatal("wrong turn count", len(msgs))
	}
	for i, want := range map[int]string{1: "first", 3: "only", 5: "exact"} {
		if msgs[i].role != roleAgent || len(msgs[i].parts) != 1 || msgs[i].parts[0].DeliveryID != want {
			t.Fatal(i, msgs[i].parts)
		}
	}
	sid := s.activeSessID()
	hash, err := s.artifactSvc.Blobs.Put(raw)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := s.artifactSvc.RecordDelivery(artifact.DeliveryRecord{SessionID: sid, AssetID: hash, Kind: "file", Role: "assistant"})
	if err != nil {
		t.Fatal(err)
	}
	b.msgs = []agent.SessionMessage{
		{Role: "user", EntryID: "u1", Timestamp: 100},
		{Role: "assistant", EntryID: "a1", Steps: []agent.SessionStep{{Kind: "tool", Tool: "studio__send_file", ToolID: "t1", Result: fmt.Sprintf(`{"delivery_id":%q}`, rec.ID)}}},
		{Role: "user", EntryID: "u2", Timestamp: 200}, {Role: "assistant", EntryID: "a2", Text: "later"},
	}
	s.HandleDelivery(rec)
	s.runQueued()
	s.syncSessionEntries(sid, s.chat.msgs)
	mediaWait(t, s, func() bool {
		ds, _ := s.artifactSvc.ListDeliveries(sid)
		return len(ds) == 1 && ds[0].EntryID == "a1" && ds[0].ToolCallID == "t1"
	})
	s.chat.msgs = nil
	s.hydrateRestoredMessages(b.SessionMessages())
	if len(s.chat.msgs) != 5 || s.chat.msgs[2].entryID != "a1" || len(s.chat.msgs[2].parts) != 1 || len(s.chat.msgs[4].parts) != 0 {
		t.Fatal("tool-only turn moved to next reply")
	}
}

type rejectFirstPrompt struct {
	*compactMockBackend
	failure error
}

func (b *rejectFirstPrompt) PromptWithImages(text string, imgs []agent.ImageAttachment) error {
	if b.failure != nil {
		err := b.failure
		b.failure = nil
		return err
	}
	return b.compactMockBackend.PromptWithImages(text, imgs)
}

func TestAttachmentsRetryAndCompaction(t *testing.T) {
	for _, mode := range []string{"preflight", "agent", "compaction"} {
		t.Run(mode, func(t *testing.T) {
			s, b, raw := mediaEnv(t)
			sid := s.activeSessID()
			path := filepath.Join(t.TempDir(), "old.csv")
			if err := os.WriteFile(path, []byte("a,b"), 0600); err != nil {
				t.Fatal(err)
			}
			orig := agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(raw), MimeType: "image/png", Label: "initial"}
			s.chat.pendingImages = []agent.ImageAttachment{orig}
			s.chat.pendingFiles = []string{path}
			switch mode {
			case "preflight":
				s.backend = &rejectFirstPrompt{b, errors.New("offline")}
			case "compaction":
				s.backend = &rejectFirstPrompt{b, errors.New("compaction is in progress")}
			}
			s.send("try", "test")
			if mode == "agent" {
				mediaWait(t, s, func() bool { return len(b.getPrompts()) == 1 })
				s.applyEvent(agent.Event{Kind: agent.Error, Text: "failed"})
				s.applyEvent(agent.Event{Kind: agent.TurnDone})
			}
			s.chat.pendingImages = []agent.ImageAttachment{{Label: "draft"}}
			s.chat.pendingFiles = []string{"new.txt"}
			s.chat.input = "unsent"
			if mode == "compaction" {
				mediaWait(t, s, func() bool { return s.sessionCompactionQueueLen(sid) == 1 })
				s.setSessionCompacting(sid, false)
				s.flushCompactionQueueFor(sid)
			} else {
				var action func()
				mediaWait(t, s, func() bool {
					for _, m := range s.chat.msgs {
						if m.isErr && m.action != nil {
							action = m.action
							return true
						}
					}
					return false
				})
				action()
			}
			n := 1
			if mode == "agent" {
				n = 2
			}
			mediaWait(t, s, func() bool { return len(b.getPrompts()) == n })
			imgs := b.getImages()[n-1]
			wire := b.getPrompts()[n-1]
			if len(imgs) != 1 || imgs[0].Data != orig.Data || !strings.Contains(wire, path) || strings.Contains(wire, "new.txt") || strings.Count(wire, "[attached_files]") != 1 {
				t.Fatal("wrong retry snapshot", wire)
			}
			if s.chat.input != "unsent" || s.chat.pendingImages[0].Label != "draft" || s.chat.pendingFiles[0] != "new.txt" {
				t.Fatal("draft consumed")
			}
			mediaWait(t, s, func() bool {
				ds, _ := s.artifactSvc.ListDeliveries(sid)
				return len(ds) == 2*n && ds[len(ds)-1].MIME == "text/csv; charset=utf-8"
			})
		})
	}
}

func TestWorkbenchDeliveryForkTextBoundaryAndRewind(t *testing.T) {
	e, _, spawned, mu := setupRichShell(t)
	s := e.s
	svc, err := artifact.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s.SetArtifactService(svc)
	t.Cleanup(func() { s.CloseArtifactJobs(); svc.Close() })
	wb := s.StartWorkbenchSession("branch")
	mu.Lock()
	b := spawned[wb.ID]
	mu.Unlock()
	entries := []agent.SessionMessage{{Role: "user", EntryID: "u1", Text: "first"}, {Role: "assistant", EntryID: "a1", Text: "plain"}, {Role: "user", EntryID: "u2", Text: "next"}, {Role: "assistant", EntryID: "a2", Text: "last"}}
	b.mu.Lock()
	b.sessionMsgs = entries
	b.mu.Unlock()
	hash, err := svc.Blobs.Put([]byte("abc"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a2", "u1"} {
		role := "assistant"
		if id == "u1" {
			role = "user"
		}
		if _, err := svc.RecordDelivery(artifact.DeliveryRecord{SessionID: wb.ID, Role: role, EntryID: id, Kind: "file", AssetID: hash}); err != nil {
			t.Fatal(err)
		}
	}
	s.hydrateRestoredMessages(entries)
	orig := s.chat.msgs[0].parts[0].DeliveryID
	rewind := s.chat.msgs[2].id
	s.wbForkAtMessage(s.chat.msgs[1].id)
	child := s.activeSessID()
	ds, err := svc.ListDeliveries(child)
	if err != nil || child == wb.ID || len(ds) != 1 || ds[0].EntryID != "u1" || ds[0].ID == orig || ds[0].ID != s.chat.msgs[0].parts[0].DeliveryID {
		t.Fatal(child, ds, err)
	}
	s.chat.msgs = nil
	s.hydrateRestoredMessages(entries[:2])
	if len(s.chat.msgs) != 2 || len(s.chat.msgs[0].parts) != 1 {
		t.Fatal("lost child delivery")
	}
	s.switchSession(wb.ID)
	ext := wbExt(s)
	ext.rewindMsgID, ext.rewindTurnNum, ext.rewindPrompt = rewind, 2, "next"
	s.wbConfirmRewind()
	ds, err = svc.ListDeliveries(wb.ID)
	if err != nil || len(ds) != 1 || ds[0].ID != orig {
		t.Fatal(ds, err)
	}
	s.chat.msgs = nil
	s.hydrateRestoredMessages(b.SessionMessages())
	if len(s.chat.msgs) != 2 || len(s.chat.msgs[0].parts) != 1 || len(s.chat.msgs[1].parts) != 0 {
		t.Fatal("rewound attachment resurrected")
	}
}

// Block the writer until the user has already requested the rewind.
func TestWorkbenchDeliveryRewindDuringUpload(t *testing.T) {
	s, _, raw := mediaEnv(t)
	s.ensureConsoleState()
	gate := make(chan struct{})
	if !s.thumbs.persist(func() { <-gate }) {
		t.Fatal("writer closed")
	}
	m := s.addMsg(&message{role: roleUser, entryID: "remove", text: "upload"})
	s.archiveUserMedia(s.activeSessID(), m, []agent.ImageAttachment{{Label: "upload.png", MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(raw)}}, nil)
	ext := wbExt(s)
	ext.rewindModalOpen, ext.rewindMsgID, ext.rewindTurnNum = true, m.id, 1
	s.wbConfirmRewind()
	close(gate)
	mediaWait(t, s, func() bool { return m.mediaWrites == 0 && !ext.rewindModalOpen })
	ds, err := s.artifactSvc.ListDeliveries(s.activeSessID())
	if err != nil || len(ds) != 0 || len(s.chat.msgs) != 0 || len(m.parts) != 1 || m.parts[0].DeliveryID == "" {
		t.Fatal("late archive bypassed rewind", ds, err)
	}
}

func TestDeliveryBackgroundCompactionRetry(t *testing.T) {
	s, b, raw := mediaEnv(t)
	s.backend = &rejectFirstPrompt{b, errors.New("compaction in progress")}
	sid := "background"
	img := agent.ImageAttachment{Data: base64.StdEncoding.EncodeToString(raw), MimeType: "image/png", Label: "old.png"}
	s.dispatchBackgroundCompactionPrompt(sid, queuedPrompt{sessID: sid, text: "inspect", imgs: []agent.ImageAttachment{img}})
	mediaWait(t, s, func() bool { return s.sessionCompactionQueueLen(sid) == 1 })
	s.setSessionCompacting(sid, false)
	s.flushCompactionQueueFor(sid)
	mediaWait(t, s, func() bool {
		ds, _ := s.artifactSvc.ListDeliveries(sid)
		return len(ds) == 1 && ds[0].AssetID == artifact.Hash(raw)
	})
	if len(s.chat.msgs) != 0 || len(b.getImages()) != 1 || b.getImages()[0][0].Data != img.Data {
		t.Fatal("incorrect background retry")
	}
}

func TestUserAttachedImageNeverFailsThumbnailWhenSendFailsOrRetries(t *testing.T) {
	s, b, raw := mediaEnv(t)
	s.backend = &rejectFirstPrompt{b, errors.New("agent is offline")}

	img := agent.ImageAttachment{
		Data:     base64.StdEncoding.EncodeToString(raw),
		MimeType: "image/png",
		Label:    "readex-shot.png",
	}
	s.dispatchUserMessageWithImages("新建一个这个，讲讲什么是机器学习，什么是强化学习", "console", false, []agent.ImageAttachment{img})

	// Wait for the rejected prompt error notice ("发送失败：agent is offline").
	var userMsg, errNotice *message
	mediaWait(t, s, func() bool {
		for _, m := range s.chat.msgs {
			if m.role == roleUser {
				userMsg = m
			}
			if m.role == roleNotice && m.isErr && strings.Contains(m.text, "agent is offline") {
				errNotice = m
			}
		}
		return userMsg != nil && errNotice != nil && userMsg.mediaWrites == 0
	})

	// 1. Unaccepted prompt must NOT write durable blobs prematurely.
	if ds, err := s.artifactSvc.ListDeliveries(s.activeSessID()); err != nil || len(ds) != 0 {
		t.Fatalf("expected 0 durable deliveries on rejected send, got %v (err=%v)", ds, err)
	}

	// 2. The user's own bubble image must still decode its pending base64 draft cleanly (never "图片加载失败"!).
	if len(userMsg.parts) != 1 {
		t.Fatalf("expected 1 image part on user bubble, got %+v", userMsg.parts)
	}
	part := userMsg.parts[0]
	pending := userMsg.pendingImage(part)
	if pending == "" {
		t.Fatal("expected user bubble to retain in-memory pending image for preview after failed send")
	}
	req := s.thumbnail(part, artifact.ThumbMessage, pending)
	mediaWait(t, s, func() bool {
		out := req.Peek()
		return out.bitmap != nil || out.failed
	})
	if out := req.Peek(); out.failed || out.bitmap == nil {
		t.Fatalf("user bubble image thumbnail failed after send error: failed=%v bitmap=%v", out.failed, out.bitmap)
	}

	// 3. Clicking Retry on the error notice succeeds once backend is online, archives the blob,
	// clears pendingImgs, and hits the cached thumbnail bitmap with zero failure!
	if errNotice.action == nil {
		t.Fatal("expected Retry action on failed send notice")
	}
	errNotice.action()

	var retriedUser *message
	mediaWait(t, s, func() bool {
		for i := len(s.chat.msgs) - 1; i >= 0; i-- {
			if m := s.chat.msgs[i]; m.role == roleUser {
				retriedUser = m
				break
			}
		}
		return retriedUser != nil && retriedUser != userMsg && !retriedUser.awaitingPrompt &&
			len(retriedUser.parts) == 1 && retriedUser.parts[0].AssetID != ""
	})
	if len(retriedUser.pendingImgs) != 0 {
		t.Fatalf("expected pendingImgs cleared after durable archive completed, got %d", len(retriedUser.pendingImgs))
	}
	archivedReq := s.thumbnail(retriedUser.parts[0], artifact.ThumbMessage, "")
	if out := archivedReq.Peek(); out.failed || out.bitmap == nil {
		t.Fatalf("expected archived user image to hit bitmap cache immediately, got failed=%v bitmap=%v", out.failed, out.bitmap)
	}
}
