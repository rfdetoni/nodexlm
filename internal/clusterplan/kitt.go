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
	ID                                                         string
	CapacityBytes                                              uint64
	StageMS, MeasuredLinkMS, RTTMS, UploadMiBPS, DownloadMiBPS float64
	MeasuredLayers                                             int
	ThermalStatus                                              *int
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

// LinkMS estimates a round trip of one activation from both measured
// directions. Zero means unavailable, not a zero-cost remote stage.
func (c KittStageCandidate) LinkMS(activationBytes uint64) float64 {
	if activationBytes == 0 || c.RTTMS < 0 || !positiveRate(c.UploadMiBPS) || !positiveRate(c.DownloadMiBPS) {
		return 0
	}
	t := c.RTTMS + float64(activationBytes)/float64(MiB)*1000*(1/c.UploadMiBPS+1/c.DownloadMiBPS)
	if !positiveRate(t) {
		return 0
	}
	return t
}

func (c KittStageCandidate) cost(n int, activationBytes uint64) float64 {
	ratio := float64(n) / float64(c.MeasuredLayers)
	if activationBytes == 0 {
		return c.StageMS * ratio // local Host
	}
	if link := c.LinkMS(activationBytes); link > 0 && c.MeasuredLinkMS > 0 && c.MeasuredLinkMS < c.StageMS {
		// Separate the link cost observed at calibration from the current
		// link estimate. Subtracting today's RTT from yesterday's sample
		// would hide a slowdown after e.g. a switch from Ethernet to Wi-Fi.
		return link + (c.StageMS-c.MeasuredLinkMS)*ratio
	}
	// Without comparable link measurements, scaling the entire RPC sample
	// down would also scale its fixed latency. Do not award that saving.
	return c.StageMS * max(1.0, ratio)
}

// FasterAlternative checks an alternative backend on the *same* Guest. Switch
// only when both have comparable native samples and the alternative can fit
// everything the preferred backend could. Use the existing 15% performance
// margin for a backend change so a noisy sample does not flip the runtime.
func (c KittStageCandidate) FasterAlternative(preferred KittStageCandidate, layers int, activationBytes uint64) bool {
	if c.ID != preferred.ID || !c.eligible() || !c.measured() || !preferred.measured() ||
		c.CapacityBytes < preferred.CapacityBytes || layers < 2 || layers > 512 {
		return false
	}
	for n := 1; n < layers; n++ {
		if c.cost(n, activationBytes)*1.15 >= preferred.cost(n, activationBytes) {
			return false
		}
	}
	return true
}

type kittPlanState struct {
	cost  float64
	count int
	valid bool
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
	// One predecessor per node and end offset is enough to reconstruct the
	// winning path. Do not allocate or copy an entire path in the search loop.
	dp, next := make([]kittPlanState, n), make([]kittPlanState, n)
	dp[0] = kittPlanState{valid: true}
	from := make([]uint16, len(candidates)*n) // start + 1; zero means skipped node
	costByLength := make([]float64, n)
	for i, g := range candidates {
		copy(next, dp)
		if measured {
			for length := 1; length < n; length++ {
				costByLength[length] = g.cost(length, activationBytes)
			}
		}
		for start, prev := range dp {
			if !prev.valid {
				continue
			}
			for end := start + 1; end < n; end++ {
				if prefix[end]-prefix[start] > g.CapacityBytes {
					break
				}
				candidate := kittPlanState{cost: prev.cost + costByLength[end-start], count: prev.count + 1, valid: true}
				if better(candidate, next[end]) {
					next[end] = candidate
					from[i*n+end] = uint16(start + 1)
				}
			}
		}
		dp, next = next, dp
	}
	best, hostStart := kittPlanState{}, 0
	for start := 1; start < n; start++ {
		prev := dp[start]
		if !prev.valid || prefix[n]-prefix[start] > host.CapacityBytes {
			continue
		}
		if measured {
			prev.cost += host.cost(n-start, 0)
		}
		if better(prev, best) {
			best, hostStart = prev, start
		}
	}
	if !best.valid {
		return nil, errors.New("no memory-safe KITT stage placement")
	}
	ranges := make([]KittStageRange, best.count+1)
	ranges[best.count] = KittStageRange{host.ID, hostStart, n}
	for i, at, end := len(candidates)-1, best.count, hostStart; i >= 0 && at > 0; i-- {
		prev := from[i*n+end]
		if prev == 0 {
			continue
		}
		start := int(prev) - 1
		at--
		ranges[at] = KittStageRange{candidates[i].ID, start, end}
		end = start
	}
	return ranges, nil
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
