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

// prepareStageArtifacts runs before publishing a signed policy. All artifacts
// are privately staged, hashed and held open, and discarded if any export fails.
// Only qualified CPU ranges use scoped files; other backends remain full-file.
func (p *kittPlacement) prepareStageArtifacts(ctx context.Context, home, path string, ranges map[string][2]int) error {
	hasCPU := false
	for id := range ranges {
		if p.nodes[id] == "cpu" {
			hasCPU = true
			break
		}
	}
	if !hasCPU {
		return nil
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
	for id, r := range ranges {
		if p.nodes[id] != "cpu" {
			continue
		}
		if r[0] < 0 || r[1] <= r[0] {
			return errors.New("invalid KITT CPU stage range")
		}
		file := filepath.Join(dir, fmt.Sprintf("stage-%d-%d.gguf", r[0], r[1]))
		cmd := exec.CommandContext(ctx, binary, "rpc-export", "--model", path, "--layer-range", fmt.Sprintf("%d:%d", r[0], r[1]), "--output", file)
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("KITT stage export: %w", err)
		}
		f, err := os.Open(file)
		if err != nil {
			return err
		}
		st, err := f.Stat()
		if err != nil || !st.Mode().IsRegular() || st.Size() < 8 {
			f.Close()
			return errors.New("invalid exported KITT stage")
		}
		h := sha256.New()
		n, err := io.Copy(h, f)
		if err != nil || n != st.Size() {
			f.Close()
			return errors.New("cannot hash exported KITT stage")
		}
		p.artifacts[id] = &kittStageArtifact{file: f, digest: hex.EncodeToString(h.Sum(nil)), size: n, start: r[0], end: r[1]}
	}
	ok = true
	return nil
}
