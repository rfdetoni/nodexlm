package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestParallelAdmissionAndUnloadCancellation(t *testing.T) {
	m := &Manager{engine: &local.Managed{}, current: "model", admission: make(chan struct{}, 2)}
	started := make(chan struct{}, 2)
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() {
			done <- m.withGeneration(context.Background(), protocol.ChatRequest{Model: "model"}, func(ctx context.Context, _ *local.Managed, _ protocol.ChatRequest) error {
				started <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			})
		}()
	}
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("parallel requests did not start")
		}
	}
	m.Unload()
	for i := 0; i < 2; i++ {
		if err := <-done; err != context.Canceled {
			t.Fatalf("expected cancellation, got %v", err)
		}
	}
}

func TestParallelKVAccountsForEachContext(t *testing.T) {
	meta := local.GGUFInfo{BlockCount: 24, EmbeddingLength: 4096, HeadCount: 32, KVHeadCount: 8}
	s := Settings{ContextTokens: 2048}
	one := estimateKVBytes(meta, s)
	s.ParallelSlots = 4
	if four := estimateKVBytes(meta, s); one == nil || four == nil || *four != *one*4 {
		t.Fatal("incorrect parallel KV estimate")
	}
}

func TestAdmissionBoundsWaitingRequestsAndFreesCancelledSlot(t *testing.T) {
	m := &Manager{engine: &local.Managed{}, current: "model", admission: make(chan struct{}, 1)}
	req := protocol.ChatRequest{Model: "model"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, done := make(chan struct{}), make(chan error, 2)
	go func() {
		done <- m.withGeneration(ctx, req, func(ctx context.Context, _ *local.Managed, _ protocol.ChatRequest) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
	}()
	<-started
	waiting, stopWaiting := context.WithCancel(ctx)
	go func() { done <- m.withGeneration(waiting, req, nil) }()
	deadline := time.Now().Add(time.Second)
	for {
		m.mu.Lock()
		queued := m.generationRequests == 2
		m.mu.Unlock()
		if queued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("second request did not enter the waiting slot")
		}
		time.Sleep(time.Millisecond)
	}
	if err := m.withGeneration(ctx, req, nil); err != protocol.ErrInferenceCapacity {
		t.Fatalf("excess request: %v", err)
	}
	stopWaiting()
	if err := <-done; err != context.Canceled {
		t.Fatalf("cancelled waiter: %v", err)
	}
	cancel()
	if err := <-done; err != context.Canceled {
		t.Fatalf("cancelled active request: %v", err)
	}
	if err := m.withGeneration(t.Context(), req, func(context.Context, *local.Managed, protocol.ChatRequest) error { return nil }); err != nil {
		t.Fatalf("slots leaked: %v", err)
	}
}
