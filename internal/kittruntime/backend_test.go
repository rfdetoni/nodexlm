package kittruntime

import (
	"github.com/rfdetoni/nodexlm/internal/protocol"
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
