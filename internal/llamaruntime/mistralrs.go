package llamaruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

const mistralRSVersion = "0.9.5"
const mistralRSBaseURL = "https://github.com/EricLBuehler/mistral.rs/releases/download/v" + mistralRSVersion + "/"

// Only reviewed CPU and Apple Metal assets. Do not guess CUDA SM/driver
// compatibility or install a gigabyte-scale GPU build on an arbitrary Host.
func mistralRSArtifact(goos, arch string) (Artifact, bool, bool) {
	switch goos + "/" + arch {
	case "linux/amd64":
		return Artifact{"mistralrs-cpu-x86_64-unknown-linux-gnu.tar.gz", "9b542da90b6541abd599ff275e3246fa6e144885bdcd67d1f0aefdba1729f7b5"}, true, true
	case "linux/arm64":
		return Artifact{"mistralrs-cpu-aarch64-unknown-linux-gnu-v8_0.tar.gz", "9419764cb21c990b7778de62a3a9e23c16bd6c9ee33e7ac5149cf4bd720ecd98"}, true, true
	case "windows/amd64":
		return Artifact{"mistralrs-cpu-x86_64-pc-windows-msvc.zip", "64d567c299a5c97ef265aa0362649aafb968af47706810df640f74fe8ea4702a"}, true, true
	case "darwin/arm64":
		return Artifact{"mistralrs-metal-aarch64-apple-darwin.tar.gz", "dcfb2e6c43692e391e3bfa8a0f1e3140447a492d5af0ae00731476eb67641815"}, false, true
	default:
		return Artifact{}, false, false
	}
}

// EnsureMistralRS provisions only a pinned, hash-verified whole-model backend.
// Reuse the existing safe archive extractor, install lock and cache seal.
func EnsureMistralRS(ctx context.Context, home string, requireGPU bool) (string, bool, error) {
	artifact, cpuOnly, supported := mistralRSArtifact(runtime.GOOS, runtime.GOARCH)
	if !supported || (requireGPU && cpuOnly) {
		return "", false, errors.New("no reviewed mistral.rs artifact for this platform/GPU; configure an explicit local binary")
	}
	dir := filepath.Join(home, "runtimes", "mistralrs", mistralRSVersion, runtime.GOOS+"-"+runtime.GOARCH, "sealed-v1")
	installed := func() string {
		if verifyRuntimeCache(dir) != nil {
			return ""
		}
		return executable(dir, "mistralrs")
	}
	if binary := installed(); binary != "" {
		return binary, cpuOnly, nil
	}
	unlock, err := lockRuntimeInstall(dir)
	if err != nil {
		return "", false, err
	}
	defer unlock()
	if binary := installed(); binary != "" {
		return binary, cpuOnly, nil
	}
	if err := quarantineRuntimeCache(dir); err != nil {
		return "", false, err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".mistralrs-install-")
	if err != nil {
		return "", false, err
	}
	defer os.RemoveAll(stage)
	if err := downloadMistralRS(ctx, artifact, stage); err != nil {
		return "", false, err
	}
	payload := filepath.Join(stage, "payload")
	binary := executable(payload, "mistralrs")
	if binary == "" {
		return "", false, errors.New("verified archive has no mistralrs executable")
	}
	probeCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(probeCtx, binary, "--version").Output()
	if err != nil || !strings.Contains(string(output), mistralRSVersion) {
		return "", false, errors.New("pinned mistral.rs executable did not report the expected version")
	}
	if err := sealRuntimeCache(payload); err != nil {
		return "", false, err
	}
	if err := ctx.Err(); err != nil {
		return "", false, err
	}
	if err := os.Rename(payload, dir); err != nil {
		return "", false, err
	}
	if binary = installed(); binary == "" {
		return "", false, errors.New("installed mistral.rs runtime failed integrity check")
	}
	return binary, cpuOnly, nil
}

func downloadMistralRS(ctx context.Context, artifact Artifact, stage string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mistralRSBaseURL+artifact.Name, nil)
	if err != nil {
		return err
	}
	resp, err := safedownload.Client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mistral.rs archive HTTP %d", resp.StatusCode)
	}
	const limit = int64(64 << 20)
	if resp.ContentLength > limit {
		return errors.New("mistral.rs archive exceeds size limit")
	}
	file, err := os.CreateTemp(stage, "archive-")
	if err != nil {
		return err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return err
	}
	if n > limit || hex.EncodeToString(hash.Sum(nil)) != artifact.SHA256 {
		return errors.New("mistral.rs archive size or SHA-256 mismatch")
	}
	if _, err := file.Seek(0, 0); err != nil {
		return err
	}
	payload := filepath.Join(stage, "payload")
	if err := os.Mkdir(payload, 0700); err != nil {
		return err
	}
	if strings.HasSuffix(artifact.Name, ".zip") {
		return extractZip(file, payload)
	}
	return extractTar(file, payload)
}
