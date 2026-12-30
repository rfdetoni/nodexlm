package clusterplan

import (
	"fmt"
	"math"
	"testing"
)

func TestPlanKittStagesMeasuredChoice(t *testing.T) {
	host := KittStageCandidate{ID: "host", CapacityBytes: 3, StageMS: 20, MeasuredLayers: 2}
	slow := KittStageCandidate{ID: "a", CapacityBytes: 4, StageMS: 100, MeasuredLayers: 2}
	fast := KittStageCandidate{ID: "b", CapacityBytes: 4, StageMS: 4, MeasuredLayers: 2}
	plan, err := PlanKittStages([]uint64{1, 1, 1, 1}, 1, host, []KittStageCandidate{slow, fast}, 4096, "speed")
	if err != nil || len(plan) != 2 || plan[0] != (KittStageRange{"b", 0, 3}) || plan[1] != (KittStageRange{"host", 3, 4}) {
		t.Fatalf("%+v %v", plan, err)
	}
}

func TestPlanKittStagesCapacityAndThermal(t *testing.T) {
	hot := 3
	host := KittStageCandidate{ID: "host", CapacityBytes: 4}
	a := KittStageCandidate{ID: "a", CapacityBytes: 4, ThermalStatus: &hot}
	b := KittStageCandidate{ID: "b", CapacityBytes: 2}
	c := KittStageCandidate{ID: "c", CapacityBytes: 2}
	plan, err := PlanKittStages([]uint64{1, 2, 1, 2}, 1, host, []KittStageCandidate{a, b, c}, 0, "capacity")
	if err != nil || len(plan) != 3 || plan[0] != (KittStageRange{"b", 0, 1}) || plan[1] != (KittStageRange{"c", 1, 2}) {
		t.Fatalf("%+v %v", plan, err)
	}
}

func TestPlanKittStagesUnknownDoesNotInventRate(t *testing.T) {
	host := KittStageCandidate{ID: "host", CapacityBytes: 2, StageMS: math.NaN(), MeasuredLayers: 1}
	a := KittStageCandidate{ID: "a", CapacityBytes: 2}
	b := KittStageCandidate{ID: "b", CapacityBytes: 2, StageMS: 1, MeasuredLayers: 1}
	plan, err := PlanKittStages([]uint64{1, 1, 1}, 0, host, []KittStageCandidate{b, a}, 0, "speed")
	if err != nil || len(plan) != 2 || plan[0].ID != "a" {
		t.Fatalf("%+v %v", plan, err)
	}
	if _, err := PlanKittStages([]uint64{1, 3}, 0, host, []KittStageCandidate{a}, 0, "speed"); err == nil {
		t.Fatal("unsafe budget accepted")
	}
}

func TestKittExplicitHeadWidthBudget(t *testing.T) {
	a, err := KittLayerCosts([]uint64{1024}, 1024, 2560, 32, 8, "f16")
	b, err2 := KittLayerCosts([]uint64{1024}, 1024, 2560, 32, 8, "f16", 128, 128)
	if err != nil || err2 != nil || b[0] <= a[0] {
		t.Fatalf("explicit head width not budgeted: %v %v, %v %v", a, b, err, err2)
	}
}

func TestKittCostDoesNotScaleDownUnknownLinkLatency(t *testing.T) {
	g := KittStageCandidate{StageMS: 100, MeasuredLayers: 4}
	if got := g.cost(1, 4096); got != 100 {
		t.Fatalf("unknown RPC overhead was credited as removable: %.2f", got)
	}
	if got := g.cost(1, 0); got != 25 {
		t.Fatalf("host with no transport cannot be charged for a link: %.2f", got)
	}
}

func BenchmarkKittMeasuredPlacement(b *testing.B) {
	weights := make([]uint64, 128)
	for i := range weights {
		weights[i] = 1
	}
	host := KittStageCandidate{ID: "host", CapacityBytes: 81, StageMS: 4, MeasuredLayers: 4}
	guests := make([]KittStageCandidate, 24)
	for i := range guests {
		guests[i] = KittStageCandidate{ID: fmt.Sprintf("node-%02d", i), CapacityBytes: 48, StageMS: float64(30 - i), MeasuredLayers: 1}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := PlanKittStages(weights, 1, host, guests, 4096, "speed"); err != nil {
			b.Fatal(err)
		}
	}
}

func TestKittSpeedRepricesNetworkAfterCalibration(t *testing.T) {
	host := KittStageCandidate{ID: "host", CapacityBytes: 2, StageMS: 10, MeasuredLayers: 1}
	g := KittStageCandidate{ID: "a", CapacityBytes: 4, StageMS: 20, MeasuredLayers: 2, MeasuredLinkMS: 2,
		RTTMS: 40, UploadMiBPS: 100, DownloadMiBPS: 100}
	fastLink := g
	fastLink.ID, fastLink.RTTMS = "b", 1
	plan, err := PlanKittStages([]uint64{1, 1, 1}, 1, host, []KittStageCandidate{g, fastLink}, 4096, "speed")
	if err != nil || len(plan) != 2 || plan[0].ID != "b" || plan[0].End != 2 {
		t.Fatalf("stale link hid a slowdown: %+v, %v", plan, err)
	}
}

func TestKittAlternativeRequiresComparableSpeedAndCapacity(t *testing.T) {
	gpu := KittStageCandidate{ID: "phone", CapacityBytes: 8, StageMS: 15, MeasuredLayers: 2}
	cpu := KittStageCandidate{ID: "phone", CapacityBytes: 10, StageMS: 10, MeasuredLayers: 2}
	if !cpu.FasterAlternative(gpu, 6, 4096) {
		t.Fatal("consistently faster eligible backend not accepted")
	}
	cpu.StageMS = 14
	if cpu.FasterAlternative(gpu, 6, 4096) {
		t.Fatal("measurement noise switched backends")
	}
	cpu.StageMS = 10
	cpu.CapacityBytes = 7
	if cpu.FasterAlternative(gpu, 6, 4096) {
		t.Fatal("faster backend may force a worse topology")
	}
	cpu.CapacityBytes, cpu.MeasuredLayers = 10, 0
	if cpu.FasterAlternative(gpu, 6, 4096) {
		t.Fatal("unmeasured backend accepted")
	}
}
