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

func (m *Managed) watchNativeHealth(exit *nativeProcessExit, endpoint *Engine, path, backend string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-exit.done:
			return
		case <-ticker.C:
		}
		// Hold the lock only for idle verification. A newly arriving request
		// may wait at most five seconds; active serial/parallel generation is
		// never probed or interrupted by the monitor.
		if !m.mu.TryLock() {
			failures = 0
			continue
		}
		if m.processExit != exit || m.endpoint != endpoint {
			m.mu.Unlock()
			return
		}
		if m.activeRequests != 0 {
			failures = 0
			m.mu.Unlock()
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		ready := nativeHealthReady(ctx, endpoint, path, backend)
		cancel()
		if ready {
			failures = 0
			m.unhealthy = false
		} else {
			failures++
			if failures >= 2 && !m.unhealthy {
				m.unhealthy = true
				slog.Warn("Resident native runtime failed idle health checks; reload required", "backend", backend)
			}
		}
		m.mu.Unlock()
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
	return backendIsReady(backend, res)
}
