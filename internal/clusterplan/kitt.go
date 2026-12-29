// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package clusterplan

import (
	"errors"
	"math"
	"sort"
)

// KittStageCandidate describes one native stage, not a GGML worker. StageMS
// is measured wall time of one token through MeasuredLayers including transport.
// Missing/incomparable measurements must be represented by zero.
type KittStageCandidate struct {
	ID                                         string
	CapacityBytes                              uint64
	StageMS, RTTMS, UploadMiBPS, DownloadMiBPS float64
	MeasuredLayers                             int
	ThermalStatus                              *int
}

type KittStageRange struct {
	ID         string
	Start, End int
}

func (c KittStageCandidate) eligible() bool {
	return c.ID != "" && c.CapacityBytes > 0 && (c.ThermalStatus == nil || *c.ThermalStatus < 3)
}

func (c KittStageCandidate) measured() bool {
	return c.MeasuredLayers > 0 && c.MeasuredLayers <= 512 && positiveRate(c.StageMS) && c.StageMS < 120000
}

func (c KittStageCandidate) cost(n int, activationBytes uint64) float64 {
	// The measured wall time already includes transport. Remove the known
	// link estimate before scaling by layers; do not double count network cost.
	link := 0.0
	if c.RTTMS >= 0 && c.RTTMS < c.StageMS && positiveRate(c.UploadMiBPS) && positiveRate(c.DownloadMiBPS) {
		estimate := c.RTTMS + float64(activationBytes)/float64(MiB)*1000*(1/c.UploadMiBPS+1/c.DownloadMiBPS)
		if estimate < c.StageMS {
			link = estimate
		}
	}
	return link + (c.StageMS-link)*float64(n)/float64(c.MeasuredLayers)
}

type kittPlanState struct {
	cost   float64
	count  int
	ranges []KittStageRange
	valid  bool
}

// PlanKittStages assigns real contiguous layer ranges in deterministic order.
// layerBytes includes the caller's per-layer KV and scratch allowances;
// hostNonBlockBytes includes embeddings/output and fixed host reserve.
// Native LOAD remains the authoritative memory check. Speed mode uses measured
// serial stage costs only when each eligible node and the host are calibrated.
// Otherwise it minimizes the number of remote links, never inventing rates.
func PlanKittStages(layerBytes []uint64, hostNonBlockBytes uint64, host KittStageCandidate, guests []KittStageCandidate, activationBytes uint64, strategy string) ([]KittStageRange, error) {
	n := len(layerBytes)
	if n < 2 || n > 512 || len(guests) == 0 || len(guests) > 64 || !host.eligible() || host.CapacityBytes <= hostNonBlockBytes || (strategy != "speed" && strategy != "capacity") {
		return nil, errors.New("invalid KITT stage plan input")
	}
	host.CapacityBytes -= hostNonBlockBytes
	prefix := make([]uint64, n+1)
	for i, b := range layerBytes {
		if b == 0 || b > ^uint64(0)-prefix[i] {
			return nil, errors.New("invalid KITT layer budget")
		}
		prefix[i+1] = prefix[i] + b
	}
	seen := map[string]bool{host.ID: true}
	candidates := make([]KittStageCandidate, 0, len(guests))
	measured := host.measured()
	for _, g := range guests {
		if g.ID == "" || seen[g.ID] {
			return nil, errors.New("duplicate or empty KITT stage ID")
		}
		seen[g.ID] = true
		if !g.eligible() {
			continue
		}
		candidates = append(candidates, g)
		measured = measured && g.measured()
	}
	if len(candidates) == 0 {
		return nil, errors.New("no eligible KITT stage candidates")
	}
	// Known candidates form a separate measured comparison. If they can
	// cover the checkpoint, do not block calibration forever just because an
	// unrelated Guest has never been measured. Capacity fallback uses all
	// candidates without scoring unknown rates.
	if strategy == "speed" && host.measured() && !measured {
		known := make([]KittStageCandidate, 0, len(candidates))
		for _, c := range candidates {
			if c.measured() {
				known = append(known, c)
			}
		}
		if len(known) > 0 {
			if plan, err := PlanKittStages(layerBytes, 0, host, known, activationBytes, strategy); err == nil {
				return plan, nil
			}
		}
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].ID < candidates[j].ID })
	// Capacity mode prefers using more nodes; speed mode prefers fewer
	// links until all measurements are comparable.
	better := func(a, b kittPlanState) bool {
		if !b.valid {
			return true
		}
		if strategy == "speed" && measured && math.Abs(a.cost-b.cost) > 1e-9 {
			return a.cost < b.cost
		}
		if a.count != b.count {
			if strategy == "capacity" {
				return a.count > b.count
			}
			return a.count < b.count
		}
		// Equal count: retain the first deterministic state.
		return false
	}
	dp := make([]kittPlanState, n)
	dp[0] = kittPlanState{valid: true}
	for _, g := range candidates {
		next := append([]kittPlanState(nil), dp...)
		for start, prev := range dp {
			if !prev.valid {
				continue
			}
			for end := start + 1; end < n; end++ {
				if prefix[end]-prefix[start] > g.CapacityBytes {
					break
				}
				candidate := kittPlanState{cost: prev.cost, count: prev.count + 1, valid: true}
				if measured {
					candidate.cost += g.cost(end-start, activationBytes)
				}
				if better(candidate, next[end]) {
					candidate.ranges = append(append([]KittStageRange(nil), prev.ranges...), KittStageRange{g.ID, start, end})
					next[end] = candidate
				}
			}
		}
		dp = next
	}
	best := kittPlanState{}
	for start := 1; start < n; start++ {
		prev := dp[start]
		if !prev.valid || prefix[n]-prefix[start] > host.CapacityBytes {
			continue
		}
		if measured {
			prev.cost += host.cost(n-start, 0)
		}
		if better(prev, best) {
			prev.ranges = append(append([]KittStageRange(nil), prev.ranges...), KittStageRange{host.ID, start, n})
			best = prev
		}
	}
	if !best.valid {
		return nil, errors.New("no memory-safe KITT stage placement")
	}
	return best.ranges, nil
}

// KittLayerCosts budgets each physical dense transformer block plus a
// conservative full F16 KV allowance. Smaller cache encodings are not
// credited until the native allocator has qualified them on the device.
// Extra 15% weights and 32 MiB per layer bound alignment/scratch variation;
// the native LOAD check remains authoritative.
func KittLayerCosts(blockBytes []uint64, ctx, emb, heads, kvHeads uint32, kv string, headDims ...uint32) ([]uint64, error) {
	if ctx == 0 || ctx > 131072 || emb == 0 || emb > 65536 || heads == 0 || kvHeads == 0 || kvHeads > heads || emb%heads != 0 || (kv != "f16" && kv != "q8" && kv != "q4") {
		return nil, errors.New("unsupported dense KITT KV geometry")
	}
	head := emb / heads
	for _, dim := range headDims {
		if dim > 65536 {
			return nil, errors.New("invalid KITT attention width")
		}
		head = max(head, dim)
	}
	kvBytes := uint64(ctx) * uint64(head) * uint64(kvHeads) * 4
	// CPU F16 cache grows Vecs by up to two times; reserve the larger footprint.
	kvBytes *= 2
	result := make([]uint64, len(blockBytes))
	for i, b := range blockBytes {
		if b == 0 || b > 1<<50 {
			return nil, errors.New("invalid KITT block weights")
		}
		result[i] = b + b*15/100 + kvBytes + 32*MiB
	}
	return result, nil
}
