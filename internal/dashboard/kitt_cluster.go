package dashboard

import (
	"context"
	"errors"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

// KITT whole-layer RPC is not GGML tensor RPC. Provisioning is performed by
// the coordinator and uses its separate authenticated TCP relay pool.
func (m *Manager) SetKittRPCController(mode func(context.Context, string, string, string) (string, int, error), reset func(), provider func() []RPCGuest) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.kittRPCMode, m.kittRPCReset, m.kittRPCProvider = mode, reset, provider
}
func (m *Manager) resetKittRPC() {
	m.mu.Lock()
	reset := m.kittRPCReset
	m.mu.Unlock()
	if reset != nil {
		reset()
	}
}
func (m *Manager) loadKittDistributed(ctx context.Context, s Settings, path string, meta local.GGUFInfo) error {
	m.mu.Lock()
	mode, provider, stats := m.kittRPCMode, m.kittRPCProvider, m.rpcStatsProvider
	m.mu.Unlock()
	if mode == nil || provider == nil {
		return errors.New("KITT RPC requires coordinator support")
	}
	if meta.Trellis || meta.BlockCount == 0 || strings.Contains(strings.ToLower(filepath.Base(path)), "-00001-of-") || !kittRPCArchitecture(meta.Architecture) {
		return errors.New("KITT RPC requires a single supported Qwen-family GGUF; other models may work locally")
	}
	if s.HostGPU == "" || s.HostGPU == "auto" {
		s.HostGPU = kittruntime.SelectComputeBackend(hardware.Collect("host", nil).GPUs)
	}
	if s.HostGPU != "cuda" && s.HostGPU != "vulkan" {
		return errors.New("KITT RPC requires explicit CUDA or Vulkan Host GPU")
	}
	if s.GPULayers == "0" || explicitPrimary(s.PrimaryNode) {
		return errors.New("KITT RPC requires automatic layer placement")
	}
	m.resetTrellisRPC()
	m.setPhase("provisioning_kitt_guests")
	kv := s.KVCacheType
	switch kv {
	case "", "f16":
		kv = "f16"
	case "q8_0":
		kv = "q8"
	case "q4_0":
		kv = "q4"
	default:
		return errors.New("unsupported KITT RPC KV")
	}
	key, count, err := mode(ctx, path, kv, effectivePlacementStrategy(s.PlacementStrategy))
	if err != nil {
		return err
	}
	success := false
	defer func() {
		if !success {
			m.resetKittRPC()
		}
	}()
	if count == 0 {
		return errors.New("no eligible KITT Guests; local execution not substituted")
	}
	if err = waitRuntimeCondition(ctx, 20*time.Minute, func() bool { return len(provider()) >= count }); err != nil {
		return err
	}
	guests := provider()
	sort.Slice(guests, func(i, j int) bool { return guests[i].ID < guests[j].ID })
	if len(guests) > int(meta.BlockCount)-1 {
		return errors.New("too many Guests for KITT RPC layer stages")
	}
	engine := managedFromSettings(s, "", path, s.Model, "")
	engine.KittRPCKey = key
	engine.GPULayers = "all"
	ids := make([]string, 0, len(guests))
	for _, guest := range guests {
		engine.RPCServers = append(engine.RPCServers, guest.Endpoint)
		ids = append(ids, guest.ID)
	}
	var before map[string]rpcmesh.TunnelStats
	if stats != nil {
		before = stats()
	}
	m.setPhase("loading_model")
	start := time.Now()
	if err = engine.Load(ctx); err != nil {
		engine.Close()
		return err
	}
	finish := time.Now()
	fingerprint := m.benchmarkSignature(s, s.Model)
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil || m.unloading {
		engine.Close()
		return errors.New("KITT model load cancelled")
	}
	m.engine = engine
	m.current = s.Model
	m.loadRPCNodes = ids
	m.loadedTopology = nil // KITT decides stage boundaries; never report a GGML estimate as actual.
	if stats != nil {
		m.loadedRPCSessions = modelRPCSessions(ids, before, stats())
	} else {
		m.loadedRPCSessions = nil
	}
	m.loadFingerprint = fingerprint
	m.lastLoad = &modelLoadReport{TotalMilliseconds: finish.Sub(m.loadStartedAt).Milliseconds(), NativeMilliseconds: finish.Sub(start).Milliseconds()}
	success = true
	return nil
}

func kittRPCArchitecture(arch string) bool {
	switch arch {
	case "qwen2", "qwen3", "qwen3moe", "qwen3next", "qwen35moe", "qwen35", "qwen4exp":
		return true
	default:
		return false
	}
}
