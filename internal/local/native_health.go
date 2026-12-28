package local

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// NativeUnhealthy reports two consecutive failed idle readiness probes for
// the current resident process. The dashboard owns topology-safe recovery.
func (m *Managed) NativeUnhealthy() bool {
	if !m.mu.TryLock() {
		return false
	}
	defer m.mu.Unlock()
	return m.unhealthy
}

const nativeProbeTimeout = 5 * time.Second

func (m *Managed) watchNativeHealth(exit *nativeProcessExit, endpoint *Engine, path, backend string, interval time.Duration) {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	failures := 0
	for {
		select {
		case <-exit.done:
			return
		case <-timer.C:
		}
		if !m.mu.TryLock() {
			failures = 0
			timer.Reset(interval)
			continue
		}
		if m.processExit != exit || m.endpoint != endpoint {
			m.mu.Unlock()
			return
		}
		if m.activeRequests != 0 {
			failures = 0
			m.mu.Unlock()
			timer.Reset(interval)
			continue
		}
		sequence := m.requestSequence
		probe, cancel := context.WithTimeout(context.Background(), nativeProbeTimeout)
		m.idleProbe = cancel
		m.mu.Unlock()

		ready := nativeHealthReady(probe, endpoint, path, backend)
		cancel()

		m.mu.Lock()
		if m.processExit != exit || m.endpoint != endpoint {
			m.mu.Unlock()
			return
		}
		m.idleProbe = nil
		if m.requestSequence != sequence || ready {
			failures = 0
			// A fenced endpoint stays fenced until the owner replaces it.
		} else {
			failures++
			if failures == 2 {
				m.unhealthy = true
				slog.Warn("Resident native runtime failed idle health checks; reload required", "backend", backend)
				m.mu.Unlock()
				return
			}
		}
		m.mu.Unlock()
		timer.Reset(interval)
	}
}

func nativeHealthReady(ctx context.Context, endpoint *Engine, path, backend string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.BackendURL+path, nil)
	if err != nil {
		return false
	}
	if endpoint.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+endpoint.APIKey)
	}
	res, err := endpoint.HTTP.Do(req)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if backend == BackendKitt {
		status, ready := kittStatus(res)
		if !ready || status.LoadedModel != endpoint.KittExpectedAlias || (endpoint.KittExpectedContext > 0 && status.ContextWindow != endpoint.KittExpectedContext) || status.Backend != endpoint.KittExpectedBackend {
			return false
		}
		endpoint.KittReadyStatus = status
		return true
	}
	return backendIsReady(backend, res)
}
