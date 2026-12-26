package pigo

import (
	"context"
	"sync"
	"testing"
)

func TestCancelCompaction_CancelsInFlightAndClearsHandle(t *testing.T) {
	b := &Backend{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	b.compactMu.Lock()
	b.compactRun = &compactHandle{cancel: cancel}
	b.compactMu.Unlock()

	b.cancelCompaction()
	if ctx.Err() == nil {
		t.Fatalf("in-flight compaction context was not cancelled")
	}
	b.compactMu.Lock()
	left := b.compactRun
	b.compactMu.Unlock()
	if left != nil {
		t.Fatalf("compaction handle not cleared after cancel")
	}

	// Cancelling with nothing in flight is a no-op, also under concurrency.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b.cancelCompaction()
		}()
	}
	wg.Wait()
}
