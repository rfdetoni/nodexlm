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
	now := time.Now()
	if err := s.saveKittObservationsLocked(map[string]kittStageObservation{k: {now, 2, 3.4}, "stale": {now.Add(-25 * time.Hour), 2, 3.4}}); err != nil {
		t.Fatal(err)
	}
	out := s.loadKittObservationsLocked()
	if len(out) != 1 || out[k].Layers != 2 {
		t.Fatalf("invalid stored samples %+v", out)
	}
}
