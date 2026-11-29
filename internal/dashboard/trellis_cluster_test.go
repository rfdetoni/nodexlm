package dashboard

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestTrellisHostGPUCandidateRequiresSingleDedicatedPool(t *testing.T) {
	gpu := protocol.GPUDevice{Vendor: "nvidia", MemoryType: "dedicated", VRAMBytes: 8 << 30, FreeVRAMBytes: 6 << 30}
	host := protocol.Device{Platform: "linux", RAMBytes: 16 << 30, AvailableRAMBytes: 12 << 30, GPUs: []protocol.GPUDevice{gpu}}
	backend, budget := trellisHostGPUCandidate(host, "auto", "auto")
	if backend != "cuda" || budget == 0 || budget >= gpu.FreeVRAMBytes {
		t.Fatalf("unexpected admitted GPU: %s %d", backend, budget)
	}
	for _, layers := range []string{"0"} {
		if backend, _ := trellisHostGPUCandidate(host, "auto", layers); backend != "" {
			t.Fatal("disabled GPU admitted")
		}
	}
	host.GPUs = append(host.GPUs, gpu)
	if backend, _ := trellisHostGPUCandidate(host, "auto", "auto"); backend != "" {
		t.Fatal("ambiguous multi-GPU telemetry admitted")
	}
	host.GPUs = []protocol.GPUDevice{gpu}
	host.GPUs[0].MemoryType = "shared"
	if backend, _ := trellisHostGPUCandidate(host, "auto", "auto"); backend != "" {
		t.Fatal("shared memory counted as dedicated")
	}
	profile := trellisHostProfile(host, Settings{HostGPU: "cpu"})
	if len(profile.GPUs) != 0 || len(host.GPUs) != 1 {
		t.Fatal("CPU budget credited VRAM or mutated original")
	}
}

func TestTrellisHostGPUFitsExactPartition(t *testing.T) {
	meta := local.GGUFInfo{BlockCount: 4, BlockBytes: []uint64{1 << 30, 1 << 30, 1 << 30, 1 << 30},
		NonBlockBytes: 256 << 20, EmbeddingLength: 1024, HeadCount: 8, KVHeadCount: 4}
	settings := Settings{ContextTokens: 2048, ParallelSlots: 1}
	placement := RPCDevicePlacement{Devices: []string{"RPC0"}, Split: []uint64{2}}
	if !trellisHostGPUFits(meta, settings, 2, placement, 4<<30) {
		t.Fatal("known partition should fit")
	}
	if trellisHostGPUFits(meta, settings, 2, placement, 2<<30) {
		t.Fatal("GPU budget did not include overhead")
	}
	placement.Split[0] = 3
	if trellisHostGPUFits(meta, settings, 2, placement, 4<<30) {
		t.Fatal("invalid split accepted")
	}
	placement.Split[0] = 2
	meta.BlockBytes = nil
	if trellisHostGPUFits(meta, settings, 2, placement, 4<<30) {
		t.Fatal("unknown block sizes accepted")
	}
}

func TestTrellisBenchmarkSwitchAndRestore(t *testing.T) {
	var modes []bool
	mode := func(enabled bool) int { modes = append(modes, enabled); return 1 }
	provider := func() []RPCGuest { return []RPCGuest{{ID: "trellis-node"}} }
	restore, err := startTrellisBenchmark(context.Background(), "trellis-node", mode, provider)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(modes, []bool{true}) {
		t.Fatalf("switched more than once: %v", modes)
	}
	restore()
	if !reflect.DeepEqual(modes, []bool{true, false}) {
		t.Fatalf("stock not restored: %v", modes)
	}
	modes = nil
	ctx, cancel := context.WithCancel(context.Background())
	mode = func(enabled bool) int {
		modes = append(modes, enabled)
		if enabled {
			cancel()
		}
		return 1
	}
	if _, err := startTrellisBenchmark(ctx, "missing", mode, provider); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled provisioning: %v", err)
	}
	if !reflect.DeepEqual(modes, []bool{true, false}) {
		t.Fatalf("cancel did not restore stock: %v", modes)
	}
}

func TestTrellisBenchmarkUsesSameCPUHost(t *testing.T) {
	original := Settings{HostGPU: "cuda", GPULayers: "all", Distributed: true, RPCNativeScheduler: true, SpeculativeMode: "draft", ParallelSlots: 2}
	host := trellisBenchmarkSettings(original, "")
	cluster := trellisBenchmarkSettings(original, "cluster")
	if host.HostGPU != "cpu" || cluster.HostGPU != "cpu" || host.GPULayers != "0" ||
		cluster.GPULayers != "auto" || host.Distributed || !cluster.Distributed || cluster.PlacementStrategy != "capacity" ||
		cluster.RPCNativeScheduler || cluster.SpeculativeMode != "off" || cluster.ParallelSlots != 1 {
		t.Fatalf("incomparable benchmark settings: host=%+v cluster=%+v", host, cluster)
	}
	if original.HostGPU != "cuda" || !original.RPCNativeScheduler {
		t.Fatal("benchmark changed user settings")
	}
}

func TestTrellisBenchmarkWaitsForAllExpectedGuests(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var restored bool
	mode := func(enabled bool) int {
		if !enabled {
			restored = true
		}
		return 2
	}
	provider := func() []RPCGuest {
		cancel()
		return []RPCGuest{{ID: "only-one"}}
	}
	if _, err := startTrellisBenchmark(ctx, "cluster", mode, provider); !errors.Is(err, context.Canceled) {
		t.Fatalf("partial cluster accepted: %v", err)
	}
	if !restored {
		t.Fatal("stock policy was not restored")
	}
}
