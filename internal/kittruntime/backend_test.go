package kittruntime

import (
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"strings"
	"testing"
)

func TestSelectComputeBackend(t *testing.T) {
	if SelectComputeBackend(nil) != "cpu" {
		t.Fatal("GPU absent")
	}
	if SelectComputeBackend([]protocol.GPUDevice{{Vendor: "AMD", FreeVRAMBytes: 4 << 30}}) != "vulkan" {
		t.Fatal("AMD")
	}
	if SelectComputeBackend([]protocol.GPUDevice{{Vendor: "AMD", FreeVRAMBytes: 4 << 30}, {Vendor: "NVIDIA", FreeVRAMBytes: 2 << 30}}) != "cuda" {
		t.Fatal("NVIDIA")
	}
	if SelectComputeBackend([]protocol.GPUDevice{{Vendor: "NVIDIA", FreeVRAMBytes: 32 << 20}}) != "cpu" {
		t.Fatal("memory reserve ignored")
	}
}

func TestGPUScopedStageRequiresExactReviewedRevision(t *testing.T) {
	approved := strings.Repeat("a", 40)
	for _, input := range []struct{ pin, approved, want string }{
		{"", "", ""},
		{"bad", "bad", ""},
		{approved, "", ""},
		{strings.Repeat("b", 40), approved, ""},
		{approved, approved, approved},
	} {
		if got := gpuScopedStageRevision(input.pin, input.approved); got != input.want {
			t.Fatalf("unexpected qualification: %+v -> %q", input, got)
		}
	}
}
