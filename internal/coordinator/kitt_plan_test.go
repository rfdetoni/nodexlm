package coordinator

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestKittStagePlannerCreatesRealRanges(t *testing.T) {
	s := &Server{nodes: map[string]*nodeState{}, storePath: filepath.Join(t.TempDir(), "state.json")}
	host := protocol.Device{ID: "host", Runtime: protocol.RuntimeCapability{KittBackend: "cuda"}, GPUs: []protocol.GPUDevice{{Vendor: "nvidia", FreeVRAMBytes: 2 << 30}}}
	guest := protocol.Device{ID: "phone", Platform: "android", AvailableRAMBytes: 4 << 30}
	s.nodes[guest.ID] = &nodeState{device: guest}
	p := &kittPlacement{digest: strings.Repeat("a", 64), origin: strings.Repeat("b", 64), kv: "f16", nodes: map[string]string{guest.ID: "cpu"}, transfer: map[string]*kittTransfer{guest.ID: {}}}
	meta := local.GGUFInfo{Architecture: "qwen2", BlockCount: 4, BlockBytes: []uint64{100 << 20, 100 << 20, 100 << 20, 100 << 20}, NonBlockBytes: 100 << 20, EmbeddingLength: 2048, HeadCount: 16, KVHeadCount: 2}
	if err := s.planKittStagesLocked(p, meta, 2048, "speed", host); err != nil {
		t.Fatal(err)
	}
	if r, ok := p.ranges[guest.ID]; !ok || r[0] != 0 || r[1] < 1 || r[1] >= int(meta.BlockCount) {
		t.Fatalf("wrong stage ranges: %+v", p.ranges)
	}
}

func TestKittStageObservationIdentityAndExpiry(t *testing.T) {
	s := &Server{storePath: filepath.Join(t.TempDir(), "state.json")}
	p := &kittPlacement{digest: "a", origin: "b", kv: "f16", ctxTokens: 2048}
	d := protocol.Device{ID: "phone", Platform: "android"}
	k := kittStageObservationKey(p, d, "cpu")
	p.ctxTokens = 4096
	if k == kittStageObservationKey(p, d, "cpu") {
		t.Fatal("different context reused timing")
	}
	p.ctxTokens = 2048
	if k == kittStageObservationKey(p, d, "vulkan") {
		t.Fatal("different backend reused timing")
	}
	d.Runtime.KittCPUThreads = 3
	if k == kittStageObservationKey(p, d, "cpu") {
		t.Fatal("different thread cap reused timing")
	}
	threaded := kittStageObservationKey(p, d, "cpu")
	d.Runtime.RPCReady = true
	if threaded != kittStageObservationKey(p, d, "cpu") {
		t.Fatal("volatile readiness invalidated unchanged timing")
	}
	now := time.Now()
	if err := s.saveKittObservationsLocked(map[string]kittStageObservation{k: {Time: now, Layers: 2, StageMS: 3.4}, "stale": {Time: now.Add(-25 * time.Hour), Layers: 2, StageMS: 3.4}}); err != nil {
		t.Fatal(err)
	}
	out := s.loadKittObservationsLocked()
	if len(out) != 1 || out[k].Layers != 2 {
		t.Fatalf("invalid stored samples %+v", out)
	}
}

func TestKittStageBudgetUsesSmallestUsableHeap(t *testing.T) {
	const mib = 1 << 20
	d := protocol.Device{GPUs: []protocol.GPUDevice{
		{Vendor: "AMD", FreeVRAMBytes: 8 << 30},
		{Vendor: "NVIDIA", FreeVRAMBytes: 3 << 30},
		{Vendor: "nvidia", FreeVRAMBytes: 1 << 30},
	}}
	if got := kittStageBudget(d, "cuda"); got != (512*mib)*4/5 {
		t.Fatalf("budget %d ignores device-zero uncertainty or mixed vendor", got)
	}
	d.Platform = "android"
	d.AvailableRAMBytes = 3 << 30
	d.MemoryReserveBytes = 768 * mib
	d.GPUs = []protocol.GPUDevice{{MemoryType: "shared", VRAMBytes: 2 << 30, FreeVRAMBytes: 1280 * mib}}
	if got := kittStageBudget(d, "vulkan"); got != (512*mib)*4/5 {
		t.Fatalf("shared heap and RAM not intersected: %d", got)
	}
	d.GPUs[0].FreeVRAMBytes = 0
	if got := kittStageBudget(d, "vulkan"); got != 0 {
		t.Fatalf("reported exhausted heap reopened: %d", got)
	}
	d.GPUs = nil
	d.MaxContributionBytes = 256 * mib
	if got := kittStageBudget(d, "vulkan"); got != d.MaxContributionBytes {
		t.Fatalf("preflight used uncapped RAM fallback: %d", got)
	}
}

func TestKittStagePlannerHonorsGPUOnlyWithFasterCPUSample(t *testing.T) {
	s := &Server{nodes: map[string]*nodeState{}, storePath: filepath.Join(t.TempDir(), "state.json")}
	host := protocol.Device{ID: "host", Runtime: protocol.RuntimeCapability{KittBackend: "cuda"}, GPUs: []protocol.GPUDevice{{Vendor: "nvidia", FreeVRAMBytes: 3 << 30}}}
	guest := protocol.Device{ID: "phone", Platform: "android", AvailableRAMBytes: 4 << 30, Runtime: protocol.RuntimeCapability{KittRPCAndroidCandidate: true, KittRPCVulkanCandidate: true}}
	meta := local.GGUFInfo{Architecture: "qwen3", BlockCount: 4, BlockBytes: []uint64{100 << 20, 100 << 20, 100 << 20, 100 << 20}, NonBlockBytes: 100 << 20, EmbeddingLength: 2048, HeadCount: 16, KVHeadCount: 2}
	for _, allowCPU := range []bool{false, true} {
		guest.Runtime.KittRPCCPUCandidate = allowCPU
		s.nodes[guest.ID] = &nodeState{device: guest}
		p := &kittPlacement{digest: "a", origin: "b", kv: "f16", ctxTokens: 2048, nodes: map[string]string{guest.ID: "vulkan"}, transfer: map[string]*kittTransfer{guest.ID: {}}}
		now := time.Now()
		obs := map[string]kittStageObservation{
			kittStageObservationKey(p, guest, "cpu"):    {Time: now, Layers: 2, StageMS: 8},
			kittStageObservationKey(p, guest, "vulkan"): {Time: now, Layers: 2, StageMS: 30},
		}
		if err := s.saveKittObservationsLocked(obs); err != nil {
			t.Fatal(err)
		}
		if err := s.planKittStagesLocked(p, meta, 2048, "speed", host); err != nil {
			t.Fatal(err)
		}
		if (p.nodes[guest.ID] == "cpu") != allowCPU {
			t.Fatalf("allowCPU=%v: %+v", allowCPU, p.nodes)
		}
	}
}
