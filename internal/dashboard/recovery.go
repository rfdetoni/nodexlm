package dashboard

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

type rpcPlacementFailure struct {
	guests []string
	cause  error
}

func (e *rpcPlacementFailure) Error() string { return e.cause.Error() }
func (e *rpcPlacementFailure) Unwrap() error { return e.cause }

func filterRPCGuests(guests []RPCGuest, excluded map[string]bool) []RPCGuest {
	out := make([]RPCGuest, 0, len(guests))
	for _, guest := range guests {
		if !excluded[guest.ID] {
			out = append(out, guest)
		}
	}
	return out
}

// Capture sessions established after preflight. A concurrent close of an
// earlier probe cannot be mistaken for loss of the resident model's session.
func modelRPCSessions(nodes []string, before, after map[string]rpcmesh.TunnelStats) map[string]rpcmesh.TunnelStats {
	sessions := make(map[string]rpcmesh.TunnelStats, len(nodes))
	for _, id := range nodes {
		current, ok := after[id]
		if !ok {
			continue
		}
		previous := before[id]
		if current.Epoch == previous.Epoch {
			for i, session := range current.NativeSessions {
				if session != 0 && slices.Contains(previous.NativeSessions[:], session) {
					current.NativeSessions[i] = 0
				}
			}
		}
		sessions[id] = current
	}
	return sessions
}

// Detect only observable relay loss, not idle capacity or transient latency.
// Established native sessions must not be silently reused after a relay epoch
// change or the disappearance of all previously claimed connections.
func lostRPCGuests(nodes []string, before, after map[string]rpcmesh.TunnelStats, established bool) []string {
	var failed []string
	for _, id := range nodes {
		old, known := before[id]
		now, present := after[id]
		if !known || old.Epoch == 0 {
			continue
		}
		missingSession := false
		if established {
			for _, session := range old.NativeSessions {
				if session != 0 && !slices.Contains(now.NativeSessions[:], session) {
					missingSession = true
					break
				}
			}
		}
		if !present || now.Epoch != old.Epoch || now.Connected == 0 || missingSession ||
			(established && old.Connected > old.Idle && now.Connected == now.Idle) {
			failed = append(failed, id)
		}
	}
	return failed
}

func (m *Manager) loadWithReplanning(ctx context.Context) error {
	excluded := make(map[string]bool)
	for attempt := 0; ; attempt++ {
		err := m.load(ctx, excluded)
		var failure *rpcPlacementFailure
		if err == nil || ctx.Err() != nil || attempt >= 2 || !errors.As(err, &failure) {
			return err
		}
		changed := false
		for _, id := range failure.guests {
			if !excluded[id] {
				excluded[id] = true
				changed = true
			}
		}
		if !changed {
			return err
		}
		m.mu.Lock()
		explicit := explicitPrimary(m.settings.PrimaryNode)
		m.loadRPCNodes = nil
		m.loadUploadPlan = nil
		m.mu.Unlock()
		if explicit {
			return err
		}
		m.setPhase("replanning_guests")
		slog.Warn("Replanning model load after RPC failure", "attempt", attempt+1, "excluded", len(excluded))
	}
}

// Serialize recovery with an automatic model replacement. No request is
// replayed: recovery is invoked only before the next generation starts.
func (m *Manager) recoverPrimary(ctx context.Context, model string) error {
	m.mu.Lock()
	engine, current := m.engine, m.current
	provider := m.rpcStatsProvider
	baseline := m.loadedRPCSessions
	nodes := append([]string(nil), m.loadRPCNodes...)
	eligible := !m.closed && !m.loading && !m.unloading && engine != nil &&
		(model == "" || model == current)
	m.mu.Unlock()
	if !eligible {
		return nil
	}
	lost := func() bool {
		return engine.NativeUnhealthy() || engine.ProcessExited() ||
			(len(engine.RPCServers) > 0 && provider != nil && len(lostRPCGuests(nodes, baseline, provider(), true)) > 0)
	}
	if !lost() {
		return nil
	}
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.mu.Lock()
	same := m.engine == engine && !m.closed && !m.loading && !m.unloading
	m.mu.Unlock()
	if !same || !lost() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	slog.Warn("Recovering primary model from native process or RPC session failure", "model", current)
	m.Unload()
	return m.Load(ctx)
}

type rpcGuestLostError struct {
	guests []string
	stall  bool
}

func (e *rpcGuestLostError) Error() string { return e.Unwrap().Error() }
func (e *rpcGuestLostError) Unwrap() error {
	if e.stall {
		return protocol.ErrNativeStalled
	}
	return protocol.ErrGuestLost
}

func rpcGenerationFailure(nodes []string, baseline, snapshot map[string]rpcmesh.TunnelStats) *rpcGuestLostError {
	lost := lostRPCGuests(nodes, baseline, snapshot, true)
	if len(lost) == 0 {
		return nil
	}
	failure := &rpcGuestLostError{guests: lost}
	for _, id := range lost {
		old, current := baseline[id], snapshot[id]
		if old.Epoch != current.Epoch {
			continue
		}
		for _, session := range old.NativeSessions {
			if session != 0 && slices.Contains(current.RecentStalls[:], session) {
				failure.stall = true
				return failure
			}
		}
	}
	return failure
}

// Only confirmed relay loss can cancel a generation. A slow Guest or a long
// prefill is not a failure. No response is replayed after cancellation.
func watchRPCGeneration(ctx context.Context, nodes []string, baseline map[string]rpcmesh.TunnelStats, provider func() map[string]rpcmesh.TunnelStats, interval time.Duration) (context.Context, func()) {
	watched, cancel := context.WithCancelCause(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-watched.Done():
				return
			case <-ticker.C:
				if failure := rpcGenerationFailure(nodes, baseline, provider()); failure != nil {
					cancel(failure)
					return
				}
			}
		}
	}()
	return watched, func() {
		cancel(nil)
		<-stopped
	}
}
