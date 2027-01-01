package artifact

import (
	"errors"
	"strings"
	"testing"
)

func TestWidgetStateEpochSeqPartitionForkAndRewind(t *testing.T) {
	dir := t.TempDir()
	st, err := OpenStore(dir + "/artifacts.sqlite")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc := NewService(st, NewBlobStore(dir+"/blobs"))

	art, err := svc.Create(CreateInput{
		Kind:      "html",
		Title:     "Refund Chart",
		MIME:      "text/html",
		SessionID: "sess-1",
		Author:    "agent",
		Content:   []byte("<div>chart</div>"),
	})
	if err != nil {
		t.Fatal(err)
	}
	del, err := svc.RecordDelivery(DeliveryRecord{
		SessionID:  "sess-1",
		Role:       "assistant",
		EntryID:    "entry-1",
		Kind:       DeliveryArtifact,
		ArtifactID: art.ID,
		RevisionID: art.HeadRevisionID,
		Name:       "Refund Chart",
		MIME:       "text/html",
		Widget:     &WidgetMeta{Version: 1, Alias: "refund-by-channel", Display: "inline"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Save epoch=1, seq=1 succeeds.
	ok, err := svc.SaveWidgetState(WidgetStateRecord{
		SessionID:      "sess-1",
		DeliveryID:     del.ID,
		RevisionID:     del.RevisionID,
		Epoch:          1,
		Seq:            1,
		ModelContent:   []byte(`{"excludePromo":true}`),
		PrivateContent: []byte(`{"selected":"A"}`),
	})
	if err != nil || !ok {
		t.Fatalf("expected initial save ok=true, got ok=%v err=%v", ok, err)
	}

	// 2. Duplicate or older (epoch, seq) is ignored without overwriting newer state.
	ok, err = svc.SaveWidgetState(WidgetStateRecord{
		SessionID:    "sess-1",
		DeliveryID:   del.ID,
		RevisionID:   del.RevisionID,
		Epoch:        1,
		Seq:          1,
		ModelContent: []byte(`{"excludePromo":false}`),
	})
	if err != nil || ok {
		t.Fatalf("expected duplicate (1,1) rejected ok=false, got ok=%v err=%v", ok, err)
	}

	// 3. Expanded view takes epoch=2, seq=1 -> succeeds; late inline write (epoch=1, seq=99) is dropped!
	ok, err = svc.SaveWidgetState(WidgetStateRecord{
		SessionID:      "sess-1",
		DeliveryID:     del.ID,
		RevisionID:     del.RevisionID,
		Epoch:          2,
		Seq:            1,
		ModelContent:   []byte(`{"excludePromo":true,"channel":"B"}`),
		PrivateContent: []byte(`{"selected":"B"}`),
	})
	if err != nil || !ok {
		t.Fatalf("expected epoch 2 save ok=true, got ok=%v err=%v", ok, err)
	}
	ok, err = svc.SaveWidgetState(WidgetStateRecord{
		SessionID:    "sess-1",
		DeliveryID:   del.ID,
		RevisionID:   del.RevisionID,
		Epoch:        1,
		Seq:          99,
		ModelContent: []byte(`{"stale":true}`),
	})
	if err != nil || ok {
		t.Fatalf("expected stale epoch=1 write dropped, got ok=%v err=%v", ok, err)
	}

	got, err := svc.GetWidgetState("sess-1", del.ID, del.RevisionID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Epoch != 2 || got.Seq != 1 || !strings.Contains(string(got.ModelContent), `"channel":"B"`) {
		t.Fatalf("unexpected stored state: %+v model=%s", got, string(got.ModelContent))
	}

	// 4. Size limit (> 16 KiB combined) and excessive nesting (> 16) fail closed.
	bigPayload := `{"pad":"` + strings.Repeat("x", MaxWidgetStateBytes) + `"}`
	if _, err := svc.SaveWidgetState(WidgetStateRecord{
		SessionID: "sess-1", DeliveryID: del.ID, RevisionID: del.RevisionID,
		Epoch: 3, Seq: 1, ModelContent: []byte(bigPayload),
	}); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("expected ErrTooLarge, got %v", err)
	}
	deep := strings.Repeat(`{"a":`, 18) + "1" + strings.Repeat("}", 18)
	if _, err := svc.SaveWidgetState(WidgetStateRecord{
		SessionID: "sess-1", DeliveryID: del.ID, RevisionID: del.RevisionID,
		Epoch: 3, Seq: 1, ModelContent: []byte(deep),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid on deep JSON, got %v", err)
	}

	// 5. ForkDeliveries copies WidgetMeta (Alias & Display) while keeping forked widget_states empty!
	if err := svc.ForkDeliveries("sess-1", "sess-fork", "entry-1"); err != nil {
		t.Fatal(err)
	}
	forkedList, err := svc.ListDeliveries("sess-fork")
	if err != nil || len(forkedList) != 1 {
		t.Fatalf("expected 1 forked delivery, got %d err=%v", len(forkedList), err)
	}
	if forkedList[0].ID == del.ID || forkedList[0].Widget == nil || forkedList[0].Widget.Alias != "refund-by-channel" || forkedList[0].Widget.Display != "inline" {
		t.Fatalf("expected forked delivery with new ID and preserved WidgetMeta, got %+v widget=%+v", forkedList[0], forkedList[0].Widget)
	}
	if _, err := svc.GetWidgetState("sess-fork", forkedList[0].ID, forkedList[0].RevisionID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected forked session to start without inherited private widget state, got err=%v", err)
	}

	// 6. HideDeliveriesAfter (rewind) purges stored widget_states for hidden deliveries.
	if err := svc.HideDeliveriesAfter("sess-1", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetWidgetState("sess-1", del.ID, del.RevisionID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected rewound delivery's widget_state deleted, got err=%v", err)
	}
}
