package dashboard

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// Resident models own independent native processes and KV caches. Loads are
// serialized against the primary runtime and conservatively budgeted against
// currently reported memory. No automatic eviction interrupts another client.
func (m *Manager) LoadModel(ctx context.Context, name string) error {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.mu.Lock()
	m.poolCancel = cancel
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.poolCancel = nil; m.mu.Unlock() }()
	m.mu.Lock()
	settings := m.settings
	if settings.VisionProjector != "" {
		m.mu.Unlock()
		return errors.New("additional residents cannot inherit a vision projector; clear the projector setting first")
	}
	// Pinned GGML RPC serves one client per Guest. Additional resident models
	// run on the Host rather than blocking on an already-owned native backend.
	settings.Distributed = false
	settings.PrimaryNode = ""
	if m.closed {
		m.mu.Unlock()
		return errors.New("manager closed")
	}
	if name == m.current || m.residents[name] != nil {
		m.mu.Unlock()
		return errors.New("model already resident")
	}
	count := len(m.residents)
	if m.engine != nil {
		count++
	}
	m.mu.Unlock()
	if count >= 4 {
		return errors.New("at most four models may be resident")
	}
	settings.Model = name
	engine, err := m.startHostResident(ctx, settings)
	if err != nil {
		return err
	}
	lifetime, stop := context.WithCancel(context.Background())
	slots := max(1, settings.ParallelSlots)
	child := &residentModel{
		ctx: lifetime, cancel: stop, engine: engine, slots: make(chan struct{}, slots),
		requests: make(chan struct{}, 2*slots),
		restart:  func(ctx context.Context) (*local.Managed, error) { return m.startHostResident(ctx, settings) },
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		child.Close()
		return errors.New("manager closed")
	}
	m.residents[name] = child
	m.mu.Unlock()
	return nil
}
func (m *Manager) LoadedModels() []string {
	return m.modelIDs(false)
}

// SetModelAliases accepts comma-separated alias=filename.gguf bindings.
func (m *Manager) SetModelAliases(spec string) error {
	aliases := make(map[string]string)
	if spec != "" {
		for entry := range strings.SplitSeq(spec, ",") {
			alias, name, ok := strings.Cut(entry, "=")
			if !ok || len(alias) == 0 || len(alias) > 64 ||
				strings.ContainsFunc(alias, func(r rune) bool {
					return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
				}) || len(name) > 255 || !strings.EqualFold(filepath.Ext(name), ".gguf") ||
				strings.ContainsAny(name, "/\\\r\n\x00") {
				return errors.New("model aliases require lowercase alias=filename.gguf bindings")
			}
			if _, exists := aliases[alias]; exists {
				return fmt.Errorf("duplicate model alias %q", alias)
			}
			if len(aliases) == 128 {
				return errors.New("at most 128 model aliases are supported")
			}
			aliases[alias] = name
		}
	}
	m.mu.Lock()
	m.modelAliases = aliases
	m.mu.Unlock()
	return nil
}

func (m *Manager) hasLoadedModelLocked(name string) bool {
	return m.engine != nil && name == m.current || m.residents[name] != nil
}

func (m *Manager) resolveLoadedModel(name string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hasLoadedModelLocked(name) {
		return name, true
	}
	canonical, ok := m.modelAliases[name]
	return canonical, ok && m.hasLoadedModelLocked(canonical)
}

func (m *Manager) HasModel(name string) bool {
	_, ok := m.resolveLoadedModel(name)
	return ok
}

func (m *Manager) modelIDs(aliases bool) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	names := make([]string, 0, 1+len(m.residents))
	if m.engine != nil {
		names = append(names, m.current)
	}
	for name := range m.residents {
		names = append(names, name)
	}
	if aliases {
		for alias, name := range m.modelAliases {
			if m.hasLoadedModelLocked(name) && !m.hasLoadedModelLocked(alias) {
				names = append(names, alias)
			}
		}
	}
	sort.Strings(names)
	return names
}
func (m *Manager) UnloadModel(name string) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	m.mu.Lock()
	child := m.residents[name]
	delete(m.residents, name)
	primary := name == m.current
	m.mu.Unlock()
	if child != nil {
		child.Close()
	}
	if primary {
		m.Unload()
	}
}

// A secondary resident owns its native process and admission only. The Host
// manager owns the model library, settings and benchmark history.
type residentModel struct {
	mu       sync.RWMutex
	ctx      context.Context
	cancel   context.CancelFunc
	engine   *local.Managed
	slots    chan struct{}
	requests chan struct{}
	restart  func(context.Context) (*local.Managed, error)
}

func (r *residentModel) Close() {
	r.cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.engine != nil {
		r.engine.Close()
		r.engine = nil
	}
}

func (r *residentModel) generate(ctx context.Context, req protocol.ChatRequest, run func(context.Context, *local.Managed, protocol.ChatRequest) error) error {
	select {
	case r.requests <- struct{}{}:
	default:
		return protocol.ErrInferenceCapacity
	}
	defer func() { <-r.requests }()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(r.ctx, cancel)
	defer stop()
	defer cancel()
	select {
	case r.slots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.slots }()
	for attempt := range 2 {
		r.mu.RLock()
		if r.ctx.Err() != nil || ctx.Err() != nil {
			r.mu.RUnlock()
			return context.Canceled
		}
		if r.engine != nil && !r.engine.NativeUnhealthy() && !r.engine.ProcessExited() {
			defer r.mu.RUnlock()
			return run(ctx, r.engine, req)
		}
		r.mu.RUnlock()
		if attempt == 0 {
			if err := r.recover(ctx); err != nil {
				return err
			}
		}
	}
	return protocol.ErrRuntimeUnhealthy
}

func (r *residentModel) recover(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ctx.Err() != nil || ctx.Err() != nil {
		return context.Canceled
	}
	if r.engine != nil && !r.engine.NativeUnhealthy() && !r.engine.ProcessExited() {
		return nil
	}
	if r.engine != nil {
		r.engine.Close()
	}
	var err error
	r.engine, err = r.restart(ctx)
	return err
}

func (m *Manager) startHostResident(ctx context.Context, s Settings) (*local.Managed, error) {
	path, err := modelPath(m.modelDir, s.Model)
	if err != nil {
		return nil, err
	}
	meta, err := m.inspectInferenceGGUF(path, s)
	if err != nil {
		return nil, err
	}
	if meta.Trellis {
		s = trellisHostSettings(s)
	}
	size, budget, _, err := m.measureModelBudget(path, s, meta)
	if err != nil {
		return nil, err
	}
	if modelExceedsBudget(uint64(size), budget) {
		return nil, errors.New("insufficient available memory for another resident model")
	}
	if err = validatePlacementMemory(meta, s, uint64(size), budget, nil); err != nil {
		return nil, err
	}
	binary, err := m.resolveServer(ctx, s, meta, false)
	if err != nil {
		return nil, err
	}
	if meta.Trellis {
		if _, err := local.EnsureTrellisPLE(ctx, path, meta, nil); err != nil {
			return nil, err
		}
	}
	if s.HostGPU == "cuda" && s.GPULayers != "0" && discoverHostGPU(ctx, binary, "cuda") == "" {
		return nil, errors.New("explicit CUDA requires exactly one initialized native CUDA device")
	}
	draft, err := m.resolveDraftModel(s)
	if err != nil {
		return nil, err
	}
	engine := managedFromSettings(s, binary, path, s.Model, draft)
	engine.TrellisRuntime, engine.UnboundedStartup = meta.Trellis, meta.Trellis
	if err := engine.Load(ctx); err != nil {
		engine.Close()
		return nil, err
	}
	return engine, nil
}
