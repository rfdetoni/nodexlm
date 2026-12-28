package dashboard

import (
	"context"
	"strings"
	"testing"

	"github.com/rfdetoni/nodexlm/internal/local"
)

func TestKittDistributedRefusesNoEligibleGuests(t *testing.T) {
	m := &Manager{}
	calls := 0
	m.SetKittRPCController(func(ctx context.Context, path, kv, strategy string) (string, int, error) {
		if path != "/model.gguf" || kv != "f16" {
			t.Fatalf("unexpected policy request %s %s", path, kv)
		}
		return "key", 0, nil
	}, func() { calls++ }, func() []RPCGuest { return nil })
	err := m.loadKittDistributed(context.Background(), Settings{Backend: local.BackendKitt, HostGPU: "cuda", GPULayers: "auto", Distributed: true}, "/model.gguf", local.GGUFInfo{Architecture: "qwen3", BlockCount: 32})
	if err == nil || !strings.Contains(err.Error(), "local execution not substituted") || calls != 1 || m.engine != nil {
		t.Fatalf("expected explicit failure and cleanup; err %v resets %d", err, calls)
	}
}
func TestKittDistributedWaitCancelsAndResets(t *testing.T) {
	m := &Manager{}
	calls := 0
	ctx, cancel := context.WithCancel(context.Background())
	m.SetKittRPCController(func(context.Context, string, string, string) (string, int, error) { cancel(); return "key", 1, nil }, func() { calls++ }, func() []RPCGuest { return nil })
	err := m.loadKittDistributed(ctx, Settings{Backend: local.BackendKitt, HostGPU: "cuda", GPULayers: "auto", Distributed: true}, "/model.gguf", local.GGUFInfo{Architecture: "qwen3", BlockCount: 32})
	if err != context.Canceled || calls != 1 || m.engine != nil {
		t.Fatalf("expected cancellation and reset %v %d", err, calls)
	}
}
func TestKittRejectsUnsupportedRPCBeforeProvision(t *testing.T) {
	m := &Manager{}
	m.SetKittRPCController(func(context.Context, string, string, string) (string, int, error) {
		t.Fatal("unsupported model provisioned")
		return "", 0, nil
	}, func() {}, func() []RPCGuest { return nil })
	if err := m.loadKittDistributed(context.Background(), Settings{Backend: local.BackendKitt, HostGPU: "cuda", GPULayers: "auto", Distributed: true}, "/model.gguf", local.GGUFInfo{Architecture: "inkling2_loop", BlockCount: 24}); err == nil {
		t.Fatal("unsupported RPC accepted")
	}
}
