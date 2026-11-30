package dashboard

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/local"
)

type TuneCandidate struct {
	Name     string           `json:"name"`
	Settings Settings         `json:"settings"`
	Sample   *InferenceSample `json:"sample,omitempty"`
	Error    string           `json:"error,omitempty"`
}

type TuneReport struct {
	Fingerprint     string          `json:"fingerprint"`
	Runtime         string          `json:"runtime,omitempty"`
	PlacementFixed  bool            `json:"placement_fixed,omitempty"`
	BudgetExhausted bool            `json:"budget_exhausted,omitempty"`
	MeasuredAt      time.Time       `json:"measured_at"`
	Candidates      []TuneCandidate `json:"candidates"`
	Recommended     *Settings       `json:"recommended,omitempty"`
}

func tuneCandidates(s Settings, physical int, slowRPC bool, link ...string) []TuneCandidate {
	physical = min(256, max(1, physical))
	rows := []TuneCandidate{{Name: "baseline", Settings: s}}
	add := func(name string, candidate Settings) {
		for _, row := range rows {
			if row.Settings == candidate {
				return
			}
		}
		rows = append(rows, TuneCandidate{Name: name, Settings: candidate})
	}
	for _, threads := range []int{max(1, physical/2), max(1, physical-2), physical} {
		candidate := s
		candidate.Threads, candidate.ThreadsBatch = threads, physical
		add("cpu", candidate)
	}
	ubatches := []int{512, 1024}
	if len(link) > 0 {
		switch link[0] {
		case "slow":
			ubatches = []int{128, 256}
		case "fast":
			ubatches = []int{2048}
		}
	}
	for _, ubatch := range ubatches {
		candidate := s
		candidate.UBatchSize = ubatch
		candidate.BatchSize = max(ubatch, s.BatchSize)
		add("prefill", candidate)
	}
	// N-gram is measured against the same workload without downloading or
	// guessing a compatible draft model. Recommendations never silently apply.
	if slowRPC {
		for _, tokens := range []int{4, 8, 16} {
			candidate := s
			candidate.SpeculativeMode, candidate.DraftModel = "ngram", ""
			candidate.SpeculativeTokens = tokens
			candidate.BatchSize = max(s.BatchSize, s.UBatchSize)
			add("ngram", candidate)
		}
	} else if s.SpeculativeMode == "" || s.SpeculativeMode == "off" {
		candidate := s
		candidate.SpeculativeMode = "ngram"
		add("ngram", candidate)
	}
	return rows
}

// Trellis candidates vary only options used by its pinned CPU-host adapter.
// Speculation and the stock native scheduler are deliberately excluded.
func trellisTuneCandidates(s Settings, physical int, link string) []TuneCandidate {
	rows := tuneCandidates(s, physical, false, link)
	out := rows[:0]
	for _, row := range rows {
		if row.Name == "baseline" || row.Name == "cpu" || row.Name == "prefill" {
			out = append(out, row)
		}
	}
	return out
}

// A controlled cluster benchmark records selected Guest IDs as a prefix of
// BenchmarkTopology. Single-node benchmarks record only the Guest ID.
func (m *Manager) slowBenchmarkRPC(topology string) bool {
	for _, id := range strings.Split(topology, ":") {
		if len(id) != 64 {
			break
		}
		if network := m.networkSample(id); network != nil && network.RoundTripMS >= speculativeRTTThresholdMS {
			return true
		}
	}
	return false
}

func (m *Manager) prefillLink(topology string) string {
	measured, missing := false, false
	for _, id := range strings.Split(topology, ":") {
		if len(id) != 64 {
			break
		}
		network := m.networkSample(id)
		if network == nil {
			missing = true
			continue
		}
		measured = true
		if network.RoundTripMS > 15 || network.MiBPerSecond < 25 {
			return "slow"
		}
	}
	if measured && !missing {
		return "fast"
	}
	return ""
}

// TuneInference owns the same model pool lock as load/benchmark and uses
// one runtime at a time. It never writes runtime.json or changes user settings.
func (m *Manager) TuneInference(ctx context.Context, model string) (TuneReport, error) {
	return m.tuneInferenceTarget(ctx, model, "")
}

func (m *Manager) tuneInferenceTarget(ctx context.Context, model, node string) (TuneReport, error) {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m.mu.Lock()
	if m.closed || m.loading || m.unloading || m.engine != nil || len(m.residents) > 0 {
		m.mu.Unlock()
		return TuneReport{}, errors.New("unload all models before autotuning")
	}
	s := m.settings
	provider := m.rpcEndpoints
	trellisMode, trellisProvider := m.trellisRPCMode, m.trellisRPCProvider
	m.poolCancel = cancel
	m.mu.Unlock()
	defer func() { m.mu.Lock(); m.poolCancel = nil; m.mu.Unlock() }()
	if s.ParallelSlots > 1 || local.EffectiveBackend(s.Backend) != local.BackendLlama {
		return TuneReport{}, errors.New("autotuning requires one llama.cpp slot")
	}
	s.Model = model
	path, err := modelPath(m.modelDir, model)
	if err != nil {
		return TuneReport{}, err
	}
	meta, err := m.inspectInferenceGGUF(path, s)
	if err != nil {
		return TuneReport{}, err
	}
	if meta.Trellis {
		if err := validateTrellisBenchmark(); err != nil {
			return TuneReport{}, err
		}
		// A first-use PLE download changes the benchmark identity. Resolve
		// it before capturing the baseline rather than rejecting the report.
		benchmarkPhase(ctx, "runtime", "resolving PLE dependencies")
		if _, err := local.EnsureTrellisPLE(ctx, path, meta, nil); err != nil {
			return TuneReport{}, err
		}
		if node != "" {
			benchmarkPhase(ctx, "runtime", "provisioning compatible Trellis Guests")
			restore, err := startTrellisBenchmark(ctx, node, trellisMode, trellisProvider)
			if err != nil {
				return TuneReport{}, err
			}
			defer restore()
			provider = trellisProvider
		}
	}
	fingerprint := m.benchmarkSignature(s, model)
	if fingerprint == "" {
		return TuneReport{}, errors.New("invalid model for autotuning")
	}
	report := TuneReport{Fingerprint: fingerprint, MeasuredAt: time.Now()}
	if meta.Trellis {
		report.Runtime = "trellis-cpu-host"
	}
	var fixed *benchmarkPlacement
	if node == "cluster" {
		fixed = &benchmarkPlacement{}
	}
	tuneCtx, stopBudget := context.WithTimeout(ctx, 20*time.Minute)
	defer stopBudget()
	measure := func(row TuneCandidate, medianCeiling float64) {
		if fixed != nil && row.Name != "baseline" && !report.PlacementFixed {
			row.Error = "baseline did not establish explicit native cluster placement"
			report.Candidates = append(report.Candidates, row)
			return
		}
		if fixed != nil && fixed.ready && row.Name != "baseline" {
			if err := fixed.waitForRPCIdle(tuneCtx, provider); err != nil {
				row.Error = err.Error()
				report.Candidates = append(report.Candidates, row)
				return
			}
		}
		benchmarkPhase(ctx, "tune_candidate", row.Name)
		sample, err := m.measureInferenceDuration(tuneCtx, row.Settings, model, node, false, provider, 0, medianCeiling, fixed)
		if err != nil {
			row.Error = err.Error()
		} else {
			row.Sample = &sample
			if medianCeiling > 0 && sample.Runs < 3 {
				row.Error = "two runs exceeded the latency threshold"
			}
		}
		report.Candidates = append(report.Candidates, row)
	}
	if ctx.Err() != nil {
		return report, ctx.Err()
	}
	measure(TuneCandidate{Name: "baseline", Settings: s}, math.Inf(1))
	first := report.Candidates[0].Sample
	if first == nil {
		if err := tuneCtx.Err(); err != nil {
			return report, err
		}
		return report, errors.New(report.Candidates[0].Error)
	}
	report.PlacementFixed = fixed != nil && fixed.ready && first != nil && len(fixed.devices.Devices) > 0
	slowRPC := node != "" && first != nil && m.slowBenchmarkRPC(first.BenchmarkTopology)
	link := ""
	if node != "" && first != nil {
		link = m.prefillLink(first.BenchmarkTopology)
	}
	candidates := tuneCandidates(s, hardware.PhysicalCPUCount(), slowRPC, link)[1:]
	if meta.Trellis {
		candidates = trellisTuneCandidates(s, hardware.PhysicalCPUCount(), link)[1:]
	}
	if node != "" && !meta.Trellis {
		candidate := s
		candidate.RPCNativeScheduler = !s.RPCNativeScheduler
		candidates = append(candidates, TuneCandidate{Name: "native_scheduler", Settings: candidate})
		candidate = s
		if s.FlashAttention == "on" {
			candidate.FlashAttention = "off"
		} else {
			candidate.FlashAttention = "on"
		}
		candidates = append(candidates, TuneCandidate{Name: "flash_attention", Settings: candidate})
	}
	for _, row := range candidates {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		if tuneCtx.Err() != nil {
			break
		}
		measure(row, first.ElapsedMilliseconds*0.95)
	}
	if err := ctx.Err(); err != nil {
		return report, err
	}
	report.BudgetExhausted = errors.Is(tuneCtx.Err(), context.DeadlineExceeded)
	// Optimize actual latency, including prefill, on identical workloads.
	// These measurements do not describe an experimental GPU Host.
	// Keep the report, but never recommend CPU tuning for a GPU placement.
	if !meta.Trellis || (os.Getenv("NODEXLM_EXPERIMENTAL_TRELLIS_GPU") != "1" &&
		(s.HostGPU == "" || s.HostGPU == "auto" || s.HostGPU == "cpu" || s.GPULayers == "0")) {
		report.Recommended = recommendLatencySettings(report.Candidates)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if fingerprint != m.benchmarkSignature(m.settings, model) {
		return report, errors.New("settings changed during autotuning")
	}
	raw, err := json.Marshal(report)
	if err != nil {
		return report, err
	}
	filename := "autotune.json"
	if node != "" {
		// Hash the target instead of using an untrusted node ID as a path.
		filename = fmt.Sprintf("autotune-%x.json", sha256.Sum256([]byte(node)))
	}
	return report, writePrivate(filepath.Join(m.dir, filename), raw)
}

func recommendLatencySettings(rows []TuneCandidate) *Settings {
	if len(rows) == 0 || rows[0].Sample == nil {
		return nil
	}
	baseline := rows[0].Sample
	if baseline.ElapsedMilliseconds <= 0 || baseline.Tokens <= 0 || baseline.Suspect {
		return nil
	}
	best := baseline.ElapsedMilliseconds * 0.95
	var result *Settings
	for _, row := range rows[1:] {
		sample := row.Sample
		if row.Error != "" || sample == nil || sample.Suspect || sample.RateBasis != baseline.RateBasis ||
			sample.BenchmarkTopology != baseline.BenchmarkTopology || sample.Tokens != baseline.Tokens ||
			sample.PromptTokens != baseline.PromptTokens || sample.ElapsedMilliseconds <= 0 || sample.ElapsedMilliseconds >= best ||
			sample.TokensPerSecond < baseline.TokensPerSecond*0.9 ||
			(baseline.PromptMilliseconds > 0 && (sample.PromptMilliseconds <= 0 || sample.PromptMilliseconds > baseline.PromptMilliseconds*1.1)) {
			continue
		}
		if row.Settings.SpeculativeMode == "ngram" && (sample.DraftAcceptance == nil || *sample.DraftAcceptance < 0.25) {
			continue
		}
		best = sample.ElapsedMilliseconds
		candidate := row.Settings
		result = &candidate
	}
	return result
}
