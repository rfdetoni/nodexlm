package dashboard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

// Admission is cancellable and tied to the loaded engine generation.
func (m *Manager) withGeneration(ctx context.Context, req protocol.ChatRequest, generate func(context.Context, *local.Managed, protocol.ChatRequest) error, onTraffic ...func(*InferenceRPCTraffic)) error {
	m.mu.Lock()
	child := m.residents[req.Model]
	if child != nil {
		m.mu.Unlock()
		start := time.Now()
		err := child.generate(ctx, req, generate)
		m.recordGeneration(time.Since(start), err)
		return err
	}
	if m.generationRequests >= max(2, 2*cap(m.admission)) {
		m.mu.Unlock()
		return protocol.ErrInferenceCapacity
	}
	m.generationRequests++
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.generationRequests--
		m.mu.Unlock()
	}()

	// Recovery runs under the same admission bound as ordinary generation.
	if err := m.recoverPrimary(ctx, req.Model); err != nil {
		return err
	}
	m.mu.Lock()
	engine, admission := m.engine, m.admission
	m.mu.Unlock()
	if engine == nil {
		return errors.New("no model loaded")
	}
	select {
	case admission <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-admission }()
	m.chatMu.RLock()
	defer m.chatMu.RUnlock()
	m.mu.Lock()
	if m.engine != engine || m.unloading || m.closed || req.Model != "" && req.Model != m.current {
		m.mu.Unlock()
		return errors.New("model changed or unloaded")
	}
	generationCtx, cancel := context.WithCancel(ctx)
	m.generationSequence++
	id := m.generationSequence
	if m.generations == nil {
		m.generations = make(map[uint64]context.CancelFunc)
	}
	m.generations[id] = cancel
	if len(m.generations) == 1 {
		m.activityWindow = nil
	}
	if m.generationPhases == nil {
		m.generationPhases = make(map[uint64]string)
	}
	m.generationPhases[id] = "unknown"
	generationCtx = context.WithValue(generationCtx, generationActivityKey{}, generationActivity{manager: m, id: id})
	req.Model = m.current
	provider := m.rpcStatsProvider
	loadedSessions := m.loadedRPCSessions
	nodes := append([]string(nil), m.loadRPCNodes...)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.generations, id)
		delete(m.generationPhases, id)
		if len(m.generations) == 0 {
			m.activityWindow = nil
		}
		m.mu.Unlock()
		cancel()
	}()
	start := time.Now()
	if len(engine.RPCServers) > 0 && provider != nil && len(nodes) > 0 {
		baseline := provider()
		watchBaseline := baseline
		if len(loadedSessions) != 0 {
			watchBaseline = loadedSessions
		}
		generationCtx, stopWatch := watchRPCGeneration(generationCtx, nodes, watchBaseline, provider, 2*time.Second)
		defer stopWatch()
		var first map[string]rpcmesh.TunnelStats
		generationCtx = context.WithValue(generationCtx, rpcPhaseSnapshotKey{}, func() { first = provider() })
		err := generate(generationCtx, engine, req)
		if err != nil {
			var loss *rpcGuestLostError
			if !errors.As(context.Cause(generationCtx), &loss) {
				loss = rpcGenerationFailure(nodes, watchBaseline, provider())
			}
			if loss != nil {
				err = errors.Join(err, loss)
			} else if engine.ProcessExited() {
				err = errors.Join(err, protocol.ErrRuntimeUnhealthy)
			}
		}
		if err == nil {
			after := provider()
			traffic := m.recordRPCTraffic(req.Model, start, nodes, baseline, after, first)
			for _, callback := range onTraffic {
				callback(traffic)
			}
		}
		m.recordGeneration(time.Since(start), err)
		return err
	}
	err := generate(generationCtx, engine, req)
	if err != nil && engine.ProcessExited() {
		err = errors.Join(err, protocol.ErrRuntimeUnhealthy)
	}
	m.recordGeneration(time.Since(start), err)
	return err
}

type rpcPhaseSnapshotKey struct{}

type generationActivityKey struct{}
type generationActivity struct {
	manager *Manager
	id      uint64
}

func setGenerationPhase(ctx context.Context, phase string) {
	if activity, ok := ctx.Value(generationActivityKey{}).(generationActivity); ok {
		activity.manager.mu.Lock()
		if _, exists := activity.manager.generations[activity.id]; exists {
			activity.manager.generationPhases[activity.id] = phase
		}
		activity.manager.mu.Unlock()
	}
}

func (m *Manager) GenerateStream(ctx context.Context, req protocol.ChatRequest, emit func([]byte) error, onTraffic ...func(*InferenceRPCTraffic)) error {
	return m.withGeneration(ctx, req, func(ctx context.Context, engine *local.Managed, req protocol.ChatRequest) error {
		start := time.Now()
		var usage []byte
		latency := streamLatency{start: start}
		setGenerationPhase(ctx, "prefill")
		err := engine.GenerateStream(ctx, req, func(frame []byte) error {
			payload := bytes.TrimSpace(bytes.TrimPrefix(frame, []byte("data: ")))
			first := latency.first.IsZero()
			latency.observe(payload, time.Now())
			if first && !latency.first.IsZero() {
				if snapshot, ok := ctx.Value(rpcPhaseSnapshotKey{}).(func()); ok {
					snapshot()
				}
				setGenerationPhase(ctx, "decode")
			}
			if bytes.Contains(payload, []byte(`"usage"`)) {
				usage = append([]byte(nil), payload...)
			}
			return emit(frame)
		})
		if err == nil {
			m.recordInferenceWithLatency(req.Model, usage, time.Since(start), latency)
		}
		return err
	}, onTraffic...)
}

func (m *Manager) Complete(ctx context.Context, req protocol.ChatRequest) (json.RawMessage, error) {
	var raw json.RawMessage
	err := m.withGeneration(ctx, req, func(ctx context.Context, engine *local.Managed, req protocol.ChatRequest) error {
		var err error
		start := time.Now()
		raw, err = engine.Complete(ctx, req)
		if err == nil {
			m.recordInference(req.Model, raw, time.Since(start))
		}
		return err
	})
	return raw, err
}

func (d *Dashboard) chat(w http.ResponseWriter, r *http.Request) {
	var req protocol.ChatRequest
	if !decode(w, r, &req) {
		return
	}
	current, _ := d.Manager.State()["model"].(string)
	if req.Model == "" {
		req.Model = current
	}
	if why := protocol.ValidateChat(req); why != "" {
		failure(w, 400, errors.New(why))
		return
	}
	if req.TargetNode != "" {
		d.Cluster.QueueChat(w, r, req)
		return
	}
	canonical, loaded := d.Manager.resolveLoadedModel(req.Model)
	if !loaded {
		if current == "" {
			failure(w, 409, errors.New("load a model on the Host first"))
		} else {
			failure(w, 404, errors.New("requested model is not loaded"))
		}
		return
	}
	req.Model = canonical
	if req.Stream {
		started := false
		var traffic *InferenceRPCTraffic
		var doneFrame []byte
		emit := func(frame []byte) error {
			if !started {
				w.Header().Set("Content-Type", "text/event-stream")
				w.Header().Set("X-Accel-Buffering", "no")
				started = true
			}
			controller := http.NewResponseController(w)
			_ = controller.SetWriteDeadline(time.Now().Add(15 * time.Second))
			defer controller.SetWriteDeadline(time.Time{})
			if _, err := w.Write(frame); err != nil {
				return err
			}
			return controller.Flush()
		}
		err := d.Manager.GenerateStream(r.Context(), req, func(frame []byte) error {
			if r.URL.Path == "/api/chat" && bytes.Equal(bytes.TrimSpace(frame), []byte("data: [DONE]")) {
				doneFrame = append([]byte(nil), frame...)
				return nil
			}
			return emit(frame)
		}, func(value *InferenceRPCTraffic) { traffic = value })
		if err == nil && len(doneFrame) > 0 {
			if traffic != nil {
				if raw, marshalErr := json.Marshal(map[string]any{"nodexlm_rpc_traffic": traffic}); marshalErr == nil {
					err = emit(append(append([]byte("data: "), raw...), '\n', '\n'))
				}
			}
			if err == nil {
				err = emit(doneFrame)
			}
		}
		if err != nil && r.Context().Err() == nil {
			if !started {
				writeChatError(w, err)
			} else { // SSE errors are framed after headers have been sent.
				writeStreamError(w, err)
			}
		}
		return
	}

	raw, err := d.Manager.Complete(r.Context(), req)
	if err != nil {
		if r.Context().Err() == nil {
			writeChatError(w, err)
		}
		return
	}
	if r.URL.Path == "/api/chat" {
		var out struct {
			Choices []struct {
				Message protocol.Message `json:"message"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
			failure(w, 502, errors.New("invalid completion"))
			return
		}
		reply(w, 200, map[string]string{"answer": out.Choices[0].Message.Content})
		return
	}
	// Preserve the backend's completion ID, usage and finish_reason.
	reply(w, 200, raw)

}

func writeChatError(w http.ResponseWriter, err error) {
	code, message := protocol.InferenceError(err)
	status := http.StatusBadGateway
	if errors.Is(err, protocol.ErrInferenceCapacity) {
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", "1")
	}
	reply(w, status, map[string]string{"error": message, "code": code})
}

func writeStreamError(w http.ResponseWriter, err error) {
	code, message := protocol.InferenceError(err)
	raw, _ := json.Marshal(map[string]any{"error": map[string]string{"message": message, "type": "server_error", "code": code}})
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(15 * time.Second))
	_, _ = fmt.Fprintf(w, "data: %s\n\n", raw)
	_ = http.NewResponseController(w).Flush()
}
