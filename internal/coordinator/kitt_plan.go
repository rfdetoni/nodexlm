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
	"strings"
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
	LinkMS  float64 `json:",omitempty"`
}

// Identity includes model raw/native hashes, runtime pin, workload, device,
// driver and backend. Volatile runtime flags are not hardware identity.
func kittStageObservationKey(p *kittPlacement, d protocol.Device, backend string) string {
	d.Runtime = protocol.RuntimeCapability{KittCPUThreads: d.Runtime.KittCPUThreads}
	if backend == "cpu" {
		d.GPUs = nil // CPU stage timings do not depend on which graphics heaps are advertised
	}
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
	const margin = uint64(512 << 20)
	reserve := max(margin, d.MemoryReserveBytes)
	// Work with remaining bytes before multiplying; malformed telemetry must
	// not wrap an unsigned product. No GPU heap is added to shared RAM.
	headroom := func(free, keep uint64) uint64 {
		if free <= keep {
			return 0
		}
		b := free - keep
		return (b/5)*4 + (b%5)*4/5
	}
	ram := headroom(d.AvailableRAMBytes, reserve)
	var budget uint64
	switch backend {
	case "cpu":
		budget = ram
	case "cuda", "hip", "vulkan":
		// Device ordinal zero is not mapped to the Host inventory. Stay safe
		// on mixed GPUs by using the smallest matching physical budget.
		found := false
		for _, g := range d.GPUs {
			vendor := strings.ToLower(g.Vendor)
			if backend == "cuda" && !strings.Contains(vendor, "nvidia") ||
				backend == "hip" && !strings.Contains(vendor, "amd") && !strings.Contains(vendor, "ati") {
				continue
			}
			if d.Platform == "android" && g.VRAMBytes == 0 && g.FreeVRAMBytes == 0 {
				continue // may be unpublished before native preflight
			}
			free := g.FreeVRAMBytes
			if g.VRAMBytes != 0 {
				free = min(free, g.VRAMBytes)
			}
			heapReserve := margin
			if d.Platform == "android" {
				heapReserve = reserve
			}
			heap := headroom(free, heapReserve)
			if d.Platform == "android" || g.MemoryType == "shared" {
				heap = min(heap, ram)
			}
			if !found || heap < budget {
				budget, found = heap, true
			}
		}
		if !found && d.Platform == "android" && backend == "vulkan" {
			budget = ram // no heap report yet; worker LOAD still enforces the limit
		}
	}
	if d.MaxContributionBytes != 0 {
		budget = min(budget, d.MaxContributionBytes)
	}
	return budget
}

// Use only recent bidirectional observations on the authenticated link.
func (s *Server) kittLinkLocked(id string) clusterplan.KittStageCandidate {
	c := clusterplan.KittStageCandidate{ID: id}
	if history := s.measurements[id]; len(history) > 0 {
		last := history[len(history)-1]
		if age := time.Since(last.MeasuredAt); age >= 0 && age < time.Hour && last.DirectionalSamples >= 2 {
			c.RTTMS, c.UploadMiBPS, c.DownloadMiBPS = last.RoundTripMS, last.UploadMiBPerSecond, last.DownloadMiBPerSecond
		}
	}
	return c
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
	p.activationBytes = uint64(meta.EmbeddingLength) * 4
	observations := s.loadKittObservationsLocked()
	makeCandidate := func(d protocol.Device, backend string) clusterplan.KittStageCandidate {
		c := s.kittLinkLocked(d.ID)
		c.CapacityBytes, c.ThermalStatus = kittStageBudget(d, backend), d.ThermalStatus
		if sample, ok := observations[kittStageObservationKey(p, d, backend)]; ok {
			c.StageMS, c.MeasuredLayers, c.MeasuredLinkMS = sample.StageMS, sample.Layers, sample.LinkMS
		}
		return c
	}
	h := makeCandidate(host, host.Runtime.KittBackend)
	candidates := make([]clusterplan.KittStageCandidate, 0, len(p.nodes))
	for id, backend := range p.nodes {
		if n := s.nodes[id]; n != nil {
			c := makeCandidate(n.device, backend)
			// The candidate flag is false when the Guest explicitly requested
			// GPU-only. Only these dense F16 models allow CPU native stages.
			if strategy == "speed" && backend != "cpu" && p.kv == "f16" &&
				n.device.Runtime.KittRPCCPUCandidate && n.device.AvailableRAMBytes > max(uint64(512<<20), n.device.MemoryReserveBytes)+(512<<20) {
				cpu := makeCandidate(n.device, "cpu")
				if cpu.FasterAlternative(c, len(costs), p.activationBytes) {
					c = cpu
					p.nodes[id] = "cpu"
				}
			}
			candidates = append(candidates, c)
		}
	}
	ranges, err := clusterplan.PlanKittStages(costs, meta.NonBlockBytes+(256<<20), h, candidates, p.activationBytes, strategy)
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
		obs := kittStageObservation{Time: now, Layers: sample.End - sample.Start, StageMS: sample.StageMS}
		if sample.Endpoint != "" {
			if link := s.kittLinkLocked(d.ID).LinkMS(p.activationBytes); link > 0 && link < obs.StageMS {
				obs.LinkMS = link
			}
		}
		out[kittStageObservationKey(p, d, backend)] = obs
	}
	return s.saveKittObservationsLocked(out)
}
