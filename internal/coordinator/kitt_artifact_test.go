// SPDX-License-Identifier: AGPL-3.0-only
package coordinator

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestGPUScopedArtifactRequiresHostAndGuestReviewedPin(t *testing.T) {
	revision := strings.Repeat("a", 40)
	bad := strings.Repeat("b", 40)
	for _, backend := range []string{"cuda", "hip", "vulkan"} {
		if !scopedGPUStageEligible(revision, revision, backend, "qwen3", "f16", false, true) {
			t.Fatalf("qualified backend %s denied", backend)
		}
		for _, guest := range []string{"", bad} {
			if scopedGPUStageEligible(revision, guest, backend, "qwen3", "f16", false, true) {
				t.Fatal("unqualified guest accepted")
			}
		}
		if scopedGPUStageEligible("", "", backend, "qwen3", "f16", false, true) ||
			scopedGPUStageEligible(revision, revision, backend, "qwen3", "f16", false, false) ||
			scopedGPUStageEligible(revision, revision, backend, "qwen2", "f16", false, true) ||
			scopedGPUStageEligible(revision, revision, backend, "qwen3", "q8", false, true) ||
			scopedGPUStageEligible(revision, revision, backend, "qwen3", "f16", true, true) {
			t.Fatal("unsupported scope accepted")
		}
	}
}

func TestStageExportRequestsNeverImplicitlyScopeGPU(t *testing.T) {
	p := &kittPlacement{kv: "f16", nodes: map[string]string{"cpu": "cpu", "gpu": "cuda", "phone": "vulkan"}}
	ranges := map[string][2]int{"cpu": {0, 2}, "gpu": {2, 3}, "phone": {3, 4}}
	plan, err := p.stageArtifactRequests(ranges, nil, 5)
	if err != nil || len(plan) != 1 || plan[0].id != "cpu" {
		t.Fatalf("old pin: %+v %v", plan, err)
	}
	plan, err = p.stageArtifactRequests(ranges, map[string]bool{"gpu": true}, 5)
	if err != nil || len(plan) != 2 {
		t.Fatalf("GPU plan: %+v %v", plan, err)
	}
	ranges["gpu"] = [2]int{2, 5}
	if _, err = p.stageArtifactRequests(ranges, map[string]bool{"gpu": true}, 5); err == nil {
		t.Fatal("scope included host remainder")
	}
}

func TestScopedGPUPreflightFailureLeavesNoPolicyArtifact(t *testing.T) {
	p := &kittPlacement{kv: "f16", nodes: map[string]string{"gpu": "vulkan"}}
	home := t.TempDir()
	err := p.prepareStageArtifacts(context.Background(), home, filepath.Join(home, "missing.gguf"),
		map[string][2]int{"gpu": {0, 1}}, map[string]bool{"gpu": true}, 2)
	if err == nil || len(p.artifacts) != 0 || p.artifactDir != "" {
		t.Fatalf("scoped export failure converted to fallback: %v %+v", err, p.artifacts)
	}
}
