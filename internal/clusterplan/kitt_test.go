package clusterplan

import (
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
