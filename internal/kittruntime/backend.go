// SPDX-License-Identifier: AGPL-3.0-only
package kittruntime

import (
	"strings"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// SelectComputeBackend uses measured device facts, not a claim of measured
// speed. The native engine is still responsible for memory/driver admission.
func SelectComputeBackend(gpus []protocol.GPUDevice) string {
	other := false
	for _, gpu := range gpus {
		if gpu.FreeVRAMBytes <= 512<<20 {
			continue
		}
		vendor := strings.ToLower(gpu.Vendor)
		if strings.Contains(vendor, "nvidia") {
			return "cuda"
		}
		if strings.Contains(vendor, "amd") || strings.Contains(vendor, "intel") || strings.Contains(vendor, "ati") {
			other = true
		}
	}
	if other {
		return "vulkan"
	}
	return "cpu"
}
