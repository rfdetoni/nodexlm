package dashboard

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/rfdetoni/nodexlm/internal/clusterplan"
	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// Only a single physically measured dedicated pool can be associated with the
// single native device selected by discoverHostGPU. Shared/multi-GPU capacity
// is deliberately not credited here.
func trellisHostGPUCandidate(profile protocol.Device, requested, layers string) (string, uint64) {
	if (layers != "" && layers != "auto" && layers != "all") || requested == "cpu" || len(profile.GPUs) != 1 {
		return "", 0
	}
	gpu := profile.GPUs[0]
	if gpu.MemoryType != "dedicated" || gpu.VRAMBytes == 0 || gpu.VRAMBytes > 1<<50 ||
		gpu.FreeVRAMBytes == 0 || gpu.FreeVRAMBytes > gpu.VRAMBytes {
		return "", 0
	}
	backend := requested
	if backend == "" || backend == "auto" {
		switch {
		case profile.Platform == "darwin":
			backend = "metal"
		case gpu.Vendor == "nvidia" && (profile.Platform == "linux" || profile.Platform == "windows"):
			backend = "cuda"
		case (gpu.Vendor == "amd" || gpu.Vendor == "intel") && (profile.Platform == "linux" || profile.Platform == "windows"):
			backend = "vulkan"
		default:
			return "", 0
		}
	}
	switch backend {
	case "cuda":
		if gpu.Vendor != "nvidia" || (profile.Platform != "linux" && profile.Platform != "windows") {
			return "", 0
		}
	case "vulkan":
		if profile.Platform != "linux" && profile.Platform != "windows" {
			return "", 0
		}
	case "metal":
		if profile.Platform != "darwin" {
			return "", 0
		}
	default:
		return "", 0
	}
	profile.Runtime.RPCDevices = []string{"gpu"}
	budget := clusterplan.RPCMemory(profile).GPU
	if budget == 0 {
		return "", 0
	}
	return backend, budget
}

func trellisHostGPUFits(meta local.GGUFInfo, settings Settings, layers int, placement RPCDevicePlacement, budget uint64) bool {
	blocks := int(meta.BlockCount)
	if layers <= 0 || layers >= blocks || len(meta.BlockBytes) != blocks ||
		len(placement.Devices) == 0 || len(placement.Devices) != len(placement.Split) || budget == 0 {
		return false
	}
	var remote uint64
	for _, split := range placement.Split {
		if split == 0 || split > uint64(blocks)-remote {
			return false
		}
		remote += split
	}
	if remote != uint64(blocks-layers) {
		return false
	}
	// Count the Host's complete planned block partition, non-block weights
	// and full provisional KV/activation allowance. The CPU-only admission
	// already passed; GPU acceleration must not be needed to make it fit.
	need := meta.NonBlockBytes
	for _, size := range meta.BlockBytes[:layers] {
		if size == 0 || size > ^uint64(0)-need {
			return false
		}
		need += size
	}
	if need > ^uint64(0)/115 {
		return false
	}
	need = need * 115 / 100
	transient := estimateTransientBytes(meta, settings)
	return transient != nil && need <= budget && *transient <= budget-need
}

// Caller already admitted a CPU Host placement. A separately sealed GPU
// candidate is optional: verify the quantized native graph before selecting it.
// No unverified VRAM is counted as capacity, and cancellation never falls back.
func resolveTrellisHostRPC(ctx context.Context, home, requested, gpuLayers string, settings Settings,
	meta local.GGUFInfo, layers int, placement RPCDevicePlacement) (string, string, string, error) {
	if os.Getenv("NODEXLM_EXPERIMENTAL_TRELLIS_GPU") == "1" && gpuLayers != "0" {
		backend, budget := trellisHostGPUCandidate(hardware.Collect("Host", nil), requested, gpuLayers)
		if backend != "" && trellisHostGPUFits(meta, settings, layers, placement, budget) {
			candidateCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
			server, worker, err := llamaruntime.EnsureTrellisRPCBackend(candidateCtx, home, backend)
			if err == nil {
				device := discoverHostGPU(candidateCtx, server, backend)
				if device != "" {
					err = llamaruntime.VerifyTrellisDevices(candidateCtx, worker, device)
					if err == nil {
						// Memory can change while the native candidate compiles.
						freshBackend, freshBudget := trellisHostGPUCandidate(hardware.Collect("Host", nil), requested, gpuLayers)
						if freshBackend == backend && trellisHostGPUFits(meta, settings, layers, placement, freshBudget) && candidateCtx.Err() == nil {
							cancel()
							return server, backend, device, nil
						}
					}
				}
			}
			cancel()
			slog.Warn("Trellis Host GPU candidate not admitted; retaining compatible CPU placement", "backend", backend, "error", err)
		}
	}
	if err := ctx.Err(); err != nil {
		return "", "", "", err
	}
	server, _, err := llamaruntime.EnsureTrellisRPC(ctx, home)
	return server, "cpu", "", err
}
