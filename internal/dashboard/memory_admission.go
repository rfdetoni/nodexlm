package dashboard

import (
	"errors"
	"fmt"

	"github.com/rfdetoni/nodexlm/internal/clusterplan"
	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// estimateKVBytes returns the shared, lower-bound KV estimate used by
// admission and the plan preview. Unknown metadata stays unknown.
func estimateKVBytes(meta local.GGUFInfo, s Settings) *uint64 {
	if meta.BlockCount == 0 || meta.BlockCount > 4096 ||
		meta.EmbeddingLength == 0 || meta.EmbeddingLength > 1<<20 ||
		meta.HeadCount == 0 || meta.KVHeadCount == 0 ||
		meta.KVHeadCount > meta.HeadCount || meta.EmbeddingLength%meta.HeadCount != 0 {
		return nil
	}
	width := uint64(meta.EmbeddingLength/meta.HeadCount) * uint64(meta.KVHeadCount)
	contextTokens := uint64(s.ContextTokens) * uint64(max(1, s.ParallelSlots))
	kv := uint64(4) * contextTokens * uint64(meta.BlockCount) * width
	switch s.KVCacheType {
	case "q8_0":
		kv = (uint64(2)*contextTokens*uint64(meta.BlockCount)*width*34 + 31) / 32
	case "q4_0":
		kv = (uint64(2)*contextTokens*uint64(meta.BlockCount)*width*18 + 31) / 32
	}
	return &kv
}

// estimateTransientBytes adds a minimum activation allowance to KV.
// Architectures with unknown KV layout return nil.
func estimateTransientBytes(meta local.GGUFInfo, s Settings) *uint64 {
	if s.ContextTokens <= 0 {
		return nil
	}
	kv := estimateKVBytes(meta, s)
	if kv == nil {
		return nil
	}
	batch := s.BatchSize
	if batch == 0 {
		batch = 512 // Minimum provisional allowance, not the native full footprint.
	}
	if s.UBatchSize > batch {
		batch = s.UBatchSize
	}
	activation := uint64(batch) * uint64(meta.EmbeddingLength) * 4
	estimated := *kv + activation
	return &estimated
}

// Preserve the historical whole-model check, including integer rounding.
// Placement admission has its own additional context/batch calculation.
func modelExceedsBudget(modelBytes, budget uint64) bool {
	return modelBytes > budget/115*100
}

// The per-node weight budget already reserves 20% of post-OS memory for
// temporary buffers. Charge only context/batch estimates in EXCESS of that
// reserve, avoiding duplicate deductions for ordinary contexts.
func validatePlacementMemory(meta local.GGUFInfo, s Settings, modelBytes, hostBudget uint64, guests []clusterplan.Candidate) error {
	estimate := estimateTransientBytes(meta, s)
	if estimate == nil {
		if s.ParallelSlots > 1 || s.PromptCacheMiB > 0 || s.ContextTokens > 4096 || s.BatchSize > 1024 || s.UBatchSize > 1024 {
			return errors.New("high context/batch requires GGUF KV metadata to validate cluster memory")
		}
		return nil
	}
	total := hostBudget
	for _, guest := range guests {
		if guest.CapacityBytes > ^uint64(0)-total {
			return errors.New("node memory budget total overflow")
		}
		total += guest.CapacityBytes
	}
	if modelBytes > ^uint64(0)/115 {
		return errors.New("GGUF weight size exceeds memory planner range")
	}
	required := modelBytes * 115 / 100
	// Prompt cache is Host RAM, not remote weight capacity. Account for its
	// configured ceiling separately from the active KV and graph allowance.
	cache := uint64(s.PromptCacheMiB) * clusterplan.MiB
	if cache > hostBudget || cache > ^uint64(0)-required {
		return errors.New("prompt cache exceeds Host memory budget")
	}
	required += cache
	genericReserve := total / 4
	if *estimate > genericReserve {
		extra := *estimate - genericReserve
		if extra > ^uint64(0)-required {
			return errors.New("context reserve exceeds planner range")
		}
		required += extra
	}
	if required > total {
		return fmt.Errorf("estimated context/batch memory plus model weights needs %d MiB, selected nodes offer %d MiB; reduce context/batch or add RAM",
			(required+clusterplan.MiB-1)/clusterplan.MiB, total/clusterplan.MiB)
	}
	return nil
}

func (m *Manager) measureModelBudget(path string, s Settings, meta local.GGUFInfo) (int64, uint64, string, error) {
	size, err := local.ModelSize(path)
	if err != nil {
		return 0, 0, "", err
	}
	profile := m.admissionHostProfile(hardware.Collect("Host", nil), s, meta)
	budget, err := m.hostBudget(s, profile)
	return size, budget, hardware.BenchmarkIdentity(profile), err
}

func (m *Manager) admissionHostProfile(profile protocol.Device, s Settings, meta local.GGUFInfo) protocol.Device {
	if meta.Trellis {
		return trellisHostProfile(profile, s)
	}
	cpu := s.HostGPU == "cpu" || s.GPULayers == "0"
	if local.EffectiveBackend(s.Backend) == local.BackendLlama && (m.binary == "" || m.binary == "llama-server") {
		backend, _ := llamaruntime.Backend(s.HostGPU)
		cpu = cpu || backend == "cpu"
	}
	if cpu {
		profile.GPUs = nil
		profile.Runtime.RPCDevices = nil
	}
	return profile
}
