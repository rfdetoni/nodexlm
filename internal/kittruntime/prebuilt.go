// SPDX-License-Identifier: AGPL-3.0-only
package kittruntime

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/klauspost/cpuid/v2"
)

const prebuiltRepo = "rfdetoni/kitt-inference"
const maxRuntimeArchive = 256 << 20

// fetchPrebuilt obtains only an exact commit-scoped release and authenticates
// its bytes with GitHub's signed build provenance before unpacking or executing
// anything. If gh/attestation support is unavailable, callers build source.
func prebuiltCompatible() bool {
	return runtime.GOARCH == "amd64" && cpuid.CPU.X64Level() >= 3
}

func fetchPrebuilt(ctx context.Context, stage, name, out string) error {
	// A v3 artifact contains unconditional AVX2/FMA instructions. CPUID's
	// X64Level checks the complete psABI level including OS-enabled AVX
	// state through XGETBV. Never probe support by running that artifact.
	if !prebuiltCompatible() {
		return errors.New("CPU/OS does not support x86-64-v3; build for local CPU")
	}
	gh, err := exec.LookPath("gh")
	if err != nil {
		return err
	}
	if err := exec.CommandContext(ctx, gh, "attestation", "verify", "--help").Run(); err != nil {
		return fmt.Errorf("GitHub attestation verifier unavailable: %w", err)
	}
	downloadCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	asset := fmt.Sprintf("kitt-inference-%s-%s-v3.zip", runtime.GOOS, runtime.GOARCH)
	url := "https://github.com/" + prebuiltRepo + "/releases/download/runtime-" + SourceCommit + "/" + asset
	req, err := http.NewRequestWithContext(downloadCtx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	client := &http.Client{CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || len(via) >= 5 {
			return errors.New("invalid prebuilt redirect")
		}
		return nil
	}}
	response, err := client.Do(req)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > maxRuntimeArchive {
		return fmt.Errorf("prebuilt unavailable: HTTP %d", response.StatusCode)
	}
	archive := filepath.Join(stage, asset)
	file, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	n, copyErr := io.Copy(file, io.LimitReader(response.Body, maxRuntimeArchive+1))
	closeErr := file.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if n == 0 || n > maxRuntimeArchive {
		return errors.New("invalid prebuilt archive size")
	}
	verify := exec.CommandContext(downloadCtx, gh, "attestation", "verify", archive,
		"--repo", prebuiltRepo, "--signer-workflow", prebuiltRepo+"/.github/workflows/ci.yml",
		"--source-ref", "refs/heads/main", "--source-digest", SourceCommit, "--deny-self-hosted-runners")
	if err := verify.Run(); err != nil {
		return fmt.Errorf("prebuilt provenance verification failed: %w", err)
	}
	return extractPrebuilt(archive, name, out)
}

func extractPrebuilt(archive, name, out string) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return err
	}
	defer reader.Close()
	allowed := map[string]uint64{name: maxRuntimeArchive, "LICENSE.md": 1 << 20, "NOTICE.md": 1 << 20, "UPSTREAM.md": 1 << 20}
	if len(reader.File) != len(allowed) {
		return errors.New("invalid prebuilt entry count")
	}
	if err := os.Mkdir(out, 0700); err != nil {
		return err
	}
	for _, entry := range reader.File {
		limit, known := allowed[entry.Name]
		if !known || !entry.Mode().IsRegular() || entry.UncompressedSize64 == 0 || entry.UncompressedSize64 > limit {
			return errors.New("invalid prebuilt entry")
		}
		delete(allowed, entry.Name)
		src, err := entry.Open()
		if err != nil {
			return err
		}
		mode := os.FileMode(0600)
		if entry.Name == name {
			mode = 0700
		}
		dst, err := os.OpenFile(filepath.Join(out, entry.Name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			src.Close()
			return err
		}
		n, copyErr := io.Copy(dst, io.LimitReader(src, int64(limit)+1))
		src.Close()
		closeErr := dst.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		if uint64(n) != entry.UncompressedSize64 {
			return errors.New("invalid prebuilt expanded size")
		}
	}
	return nil
}
