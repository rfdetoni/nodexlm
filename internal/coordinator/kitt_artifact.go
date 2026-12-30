// SPDX-License-Identifier: AGPL-3.0-only
package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
)

type kittStageArtifact struct {
	file       *os.File
	digest     string
	size       int64
	start, end int
}

func (p *kittPlacement) artifact(id string) kittStageArtifact {
	if a := p.artifacts[id]; a != nil {
		return *a
	}
	return kittStageArtifact{file: p.file, digest: p.digest, size: p.size}
}

func (p *kittPlacement) closeArtifacts() {
	for _, a := range p.artifacts {
		_ = a.file.Close()
	}
	if p.artifactDir != "" {
		_ = os.RemoveAll(p.artifactDir)
	}
	p.artifacts = nil
	p.artifactDir = ""
}

// scopedGPUStageEligible never guesses from a version string, device name or
// quantized model filename. Both endpoints must advertise the qualified pin.
func scopedGPUStageEligible(revision, guestRevision, backend, arch, kv string, moe, optIn bool) bool {
	return optIn && revision != "" && guestRevision == revision &&
		kittruntime.IsGPUStageBackend(backend) && arch == "qwen3" && !moe && kv == "f16"
}

type stageArtifactRequest struct {
	id, backend string
	start, end  int
}

// Plan exact artifact requests before touching disk or running an exporter.
func (p *kittPlacement) stageArtifactRequests(ranges map[string][2]int, gpuScoped map[string]bool, blockCount int) ([]stageArtifactRequest, error) {
	requests := make([]stageArtifactRequest, 0, len(ranges))
	for id, r := range ranges {
		backend := p.nodes[id]
		if backend != "cpu" && !gpuScoped[id] {
			continue
		}
		if r[0] < 0 || r[1] <= r[0] || r[1] >= blockCount || p.kv != "f16" ||
			(backend != "cpu" && !kittruntime.IsGPUStageBackend(backend)) {
			return nil, errors.New("invalid KITT scoped stage range or backend")
		}
		requests = append(requests, stageArtifactRequest{id, backend, r[0], r[1]})
	}
	return requests, nil
}

// CPU export remains compatible with the existing pin. GPU scope requires
// host opt-in plus prior qualified advertisement. Never retry full-model
// provisioning after an explicitly scoped export or integrity failure.
func (p *kittPlacement) prepareStageArtifacts(ctx context.Context, home, path string, ranges map[string][2]int, gpuScoped map[string]bool, blockCount int) error {
	requests, err := p.stageArtifactRequests(ranges, gpuScoped, blockCount)
	if err != nil || len(requests) == 0 {
		return err
	}
	for _, r := range requests {
		if r.backend != "cpu" {
			if err := local.ValidateKittGPUStageModel(path); err != nil {
				return err
			}
			break
		}
	}
	binary, err := kittruntime.Ensure(ctx, home)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(home, ".kitt-stages-")
	if err != nil {
		return err
	}
	p.artifactDir = dir
	p.artifacts = make(map[string]*kittStageArtifact)
	ok := false
	defer func() {
		if !ok {
			p.closeArtifacts()
		}
	}()
	for _, r := range requests {
		file := filepath.Join(dir, fmt.Sprintf("stage-%d-%d.gguf", r.start, r.end))
		args := []string{"rpc-export", "--model", path, "--layer-range", fmt.Sprintf("%d:%d", r.start, r.end), "--output", file}
		// The option was added with gpu_scoped_stage_v1. The qualified
		// exporter must check the requested GPU scope before writing.
		if r.backend != "cpu" {
			args = append(args, "--backend", r.backend)
		}
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("KITT stage export: %w", err)
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() < 8 || st.Size() >= p.size {
			f.Close()
			return errors.New("invalid exported KITT stage")
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil || n != st.Size() {
			f.Close()
			return errors.New("cannot hash exported KITT stage")
		}
		p.artifacts[r.id] = &kittStageArtifact{file: f, digest: hex.EncodeToString(h.Sum(nil)), size: n, start: r.start, end: r.end}
	}
	ok = true
	return nil
}
