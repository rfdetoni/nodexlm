package dashboard

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func (m *Manager) resetTrellisRPC() {
	m.mu.Lock()
	mode := m.trellisRPCMode
	m.mu.Unlock()
	if mode != nil {
		mode(false)
	}
}

func waitTrellisGuests(ctx context.Context, provider func() []RPCGuest) error {
	return waitRuntimeGuests(ctx, provider, 20*time.Minute)
}

func waitRuntimeGuests(ctx context.Context, provider func() []RPCGuest, limit time.Duration) error {
	return waitRuntimeCondition(ctx, limit, func() bool { return len(provider()) != 0 })
}

func waitRuntimeCondition(ctx context.Context, limit time.Duration, ready func() bool) error {
	timer := time.NewTimer(limit)
	defer timer.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if ready() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("no compatible RPC Guest finished provisioning")
		case <-ticker.C:
		}
	}
}

// trellisHostProfile prevents CPU-only admission from crediting inaccessible
// VRAM. The stock planner's legacy budget can otherwise choose max(RAM, VRAM).
func trellisHostProfile(profile protocol.Device, s Settings) protocol.Device {
	if s.HostGPU == "" || s.HostGPU == "auto" || s.HostGPU == "cpu" || s.GPULayers == "0" {
		profile.GPUs = nil
		profile.Runtime.RPCDevices = nil
	}
	return profile
}

func trellisBenchmarkSettings(s Settings, target string) Settings {
	s = trellisHostSettings(s)
	// A/B uses the same CPU Host backend in both modes; GPU Guests still
	// require their native graph gate and compatible wire preflight.
	s.HostGPU = "cpu"
	s.GPULayers = "0"
	if target != "" {
		s.Distributed = true
		s.GPULayers = "auto"
		if target == "cluster" {
			s.PlacementStrategy = "capacity"
		}
	}
	return s
}

func validateTrellisBenchmark() error {
	if os.Getenv("NODEXLM_TRELLIS_BIN") != "" {
		return errors.New("controlled Trellis benchmarks require the pinned managed runtime, not a custom binary")
	}
	return nil
}

// Caller owns the model pool for the entire series. Switch once, preserve the
// selected ABI between rounds, and restore stock only after engine cleanup.
func startTrellisBenchmark(ctx context.Context, target string, mode func(bool) int, provider func() []RPCGuest) (func(), error) {
	if mode == nil || provider == nil {
		return nil, errors.New("Trellis RPC benchmark requires the experimental Host runtime controller")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	restore := func() { mode(false) }
	expected := mode(true)
	if expected == 0 {
		restore()
		return nil, errors.New("no enrolled compatible Trellis RPC Guest")
	}
	ready := func() []RPCGuest {
		guests := provider()
		if target == "cluster" {
			// A controlled series must not silently benchmark only the
			// first provisioned worker of a mixed cluster.
			if len(guests) < expected {
				return nil
			}
			return guests
		}
		for _, guest := range guests {
			if guest.ID == target {
				return []RPCGuest{guest}
			}
		}
		return nil
	}
	if err := waitTrellisGuests(ctx, ready); err != nil {
		restore()
		return nil, err
	}
	return restore, nil
}
