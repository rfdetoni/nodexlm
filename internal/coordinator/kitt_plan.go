// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package coordinator

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/rfdetoni/nodexlm/internal/clusterplan"
	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

type kittStageObservation struct {
	Time    time.Time
	Layers  int
	StageMS float64
}

// Identity includes model raw/native hashes, runtime pin, workload, device,
// driver and backend. Volatile runtime flags are not hardware identity.
func kittStageObservationKey(p *kittPlacement, d protocol.Device, backend string) string {
	d.Runtime = protocol.RuntimeCapability{}
	key, _ := json.Marshal([]any{p.digest, p.origin, kittruntime.SourceCommit, p.kv, p.ctxTokens, hardware.BenchmarkIdentity(d), backend})
	h := sha256.Sum256(key)
	return hex.EncodeToString(h[:])
}

func (s *Server) kittObservationPath() string {
	if s.storePath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(s.storePath), "kitt-stage-observations.json")
}

func (s *Server) loadKittObservationsLocked() map[string]kittStageObservation {
	out := map[string]kittStageObservation{}
	path := s.kittObservationPath()
	if path == "" {
		return out
	}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	if err = json.NewDecoder(io.LimitReader(f, 1<<20)).Decode(&out); err != nil || out == nil {
		return map[string]kittStageObservation{}
	}
	now := time.Now()
	for key, x := range out {
		if now.Sub(x.Time) < 0 || now.Sub(x.Time) > 24*time.Hour || x.Layers < 1 || x.Layers > 512 || x.StageMS <= 0 || x.StageMS > 120000 || math.IsNaN(x.StageMS) || math.IsInf(x.StageMS, 0) {
			delete(out, key)
		}
	}
	return out
}

func (s *Server) saveKittObservationsLocked(out map[string]kittStageObservation) error {
	path := s.kittObservationPath()
	if path == "" {
		return nil
	}
	// Bounded persistence; retain newest observations deterministically.
	if len(out) > 512 {
		keys := make([]string, 0, len(out))
		for k := range out {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return out[keys[i]].Time.After(out[keys[j]].Time) })
		for _, key := range keys[512:] {
			delete(out, key)
		}
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".kitt-observations-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(out); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// Memory budget for one actual backend: do not combine RAM and VRAM.
func kittStageBudget(d protocol.Device, backend string) uint64 {
	if backend == "cpu" || d.Platform == "android" {
		available := d.AvailableRAMBytes
		reserve := max(uint64(512<<20), d.MemoryReserveBytes)
		if available <= reserve {
			return 0
		}
		available = (available - reserve) * 80 / 100
		if d.MaxContributionBytes > 0 {
			available = min(available, d.MaxContributionBytes)
		}
		return available
	}
	var best uint64
	found := false
	for _, g := range d.GPUs {
		if backend == "cuda" && g.Vendor != "nvidia" || backend == "hip" && g.Vendor != "amd" {
			continue
		}
		// Default device index is zero; until driver ordinal mapping is available,
		// use the most conservative matching capacity.
		var budget uint64
		if g.FreeVRAMBytes > 512<<20 {
			budget = (g.FreeVRAMBytes - (512 << 20)) * 80 / 100
		}
		if !found || budget < best {
			best = budget
			found = true
		}
	}
	if d.MaxContributionBytes > 0 {
		best = min(best, d.MaxContributionBytes)
	}
	return best
}

// planKittStagesLocked creates exact signed ranges before export. Never use
// a GGML benchmark as native KITT compute throughput. Link observations are
// measured independently through an authenticated tunnel and only decompose
// the already-measured native stage wall time.
func (s *Server) planKittStagesLocked(p *kittPlacement, meta local.GGUFInfo, ctxTokens uint32, strategy string, host protocol.Device) error {
	if ctxTokens == 0 || host.ID == "" {
		return nil
	}
	if meta.Architecture != "qwen2" && meta.Architecture != "qwen3" || meta.IsMoE {
		return nil
	}
	if len(meta.BlockBytes) != int(meta.BlockCount) || meta.NonBlockBytes == 0 {
		return errors.New("KITT checkpoint lacks exact layer weights")
	}
	costs, err := clusterplan.KittLayerCosts(meta.BlockBytes, ctxTokens, meta.EmbeddingLength, meta.HeadCount, meta.KVHeadCount, p.kv, meta.KeyLength, meta.ValueLength)
	if err != nil {
		return err
	}
	p.ctxTokens = ctxTokens
	observations := s.loadKittObservationsLocked()
	makeCandidate := func(d protocol.Device, backend string) clusterplan.KittStageCandidate {
		c := clusterplan.KittStageCandidate{ID: d.ID, CapacityBytes: kittStageBudget(d, backend), ThermalStatus: d.ThermalStatus}
		if sample, ok := observations[kittStageObservationKey(p, d, backend)]; ok {
			c.StageMS, c.MeasuredLayers = sample.StageMS, sample.Layers
		}
		if history := s.measurements[d.ID]; len(history) > 0 {
			last := history[len(history)-1]
			age := time.Since(last.MeasuredAt)
			if age >= 0 && age < time.Hour && last.DirectionalSamples >= 2 {
				c.RTTMS, c.UploadMiBPS, c.DownloadMiBPS = last.RoundTripMS, last.UploadMiBPerSecond, last.DownloadMiBPerSecond
			}
		}
		return c
	}
	h := makeCandidate(host, host.Runtime.KittBackend)
	candidates := make([]clusterplan.KittStageCandidate, 0, len(p.nodes))
	for id, backend := range p.nodes {
		if n := s.nodes[id]; n != nil {
			candidates = append(candidates, makeCandidate(n.device, backend))
		}
	}
	ranges, err := clusterplan.PlanKittStages(costs, meta.NonBlockBytes+(256<<20), h, candidates, uint64(meta.EmbeddingLength)*4, strategy)
	if err != nil {
		return err
	}
	p.ranges = map[string][2]int{}
	for _, r := range ranges {
		if r.ID != host.ID {
			p.ranges[r.ID] = [2]int{r.Start, r.End}
		}
	}
	for id := range p.nodes {
		if _, ok := p.ranges[id]; !ok {
			delete(p.nodes, id)
			delete(p.transfer, id)
		}
	}
	return nil
}

func (s *Server) KittRPCStageRange(id string) (start, end int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kitt != nil {
		r := s.kitt.ranges[id]
		return r[0], r[1]
	}
	return 0, 0
}

// RecordKittCalibration accepts only the attached, exact, native report
// from the owning Host process. The callback is not a network endpoint.
func (s *Server) RecordKittCalibration(report local.KittCalibration, endpointNodes map[string]string, host protocol.Device) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.kitt
	if p == nil || report.Checkpoint != p.origin || report.Context != int(p.ctxTokens) || len(report.Samples) != len(p.nodes)+1 || host.ID == "" {
		return errors.New("stale KITT stage calibration")
	}
	out := s.loadKittObservationsLocked()
	now := time.Now()
	end := 0
	seen := map[string]bool{}
	for i, sample := range report.Samples {
		d, backend := host, host.Runtime.KittBackend
		if sample.Start != end || sample.End <= end || sample.End > 512 || sample.StageMS <= 0 || sample.StageMS > 120000 || math.IsNaN(sample.StageMS) || math.IsInf(sample.StageMS, 0) {
			return errors.New("invalid KITT stage calibration")
		}
		if i < len(report.Samples)-1 {
			id := endpointNodes[sample.Endpoint]
			n := s.nodes[id]
			r, ok := p.ranges[id]
			if n == nil || seen[id] || !ok || r != [2]int{sample.Start, sample.End} || p.nodes[id] == "" || !s.kittSelectedLocked(id) {
				return errors.New("KITT calibration range no longer authorized")
			}
			seen[id] = true
			d, backend = n.device, p.nodes[id]
		} else if sample.Endpoint != "" {
			return errors.New("missing KITT Host calibration")
		}
		end = sample.End
		out[kittStageObservationKey(p, d, backend)] = kittStageObservation{now, sample.End - sample.Start, sample.StageMS}
	}
	return s.saveKittObservationsLocked(out)
}
