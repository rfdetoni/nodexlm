// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
// Package kittruntime provisions a separately licensed executable, never linked
// into NodexLM. Uses RustingStrata by Vasyl Trefilov.
package kittruntime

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
	"runtime"
	"strings"

	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

const (
	Engine   = "kitt-inference"
	Version  = "0.2.14"
	RPCMajor = 3
	// SourceCommit pins the reviewed KITT native RPC revision.
	SourceCommit = "51fd7f52b5562c69f0164586c83f72ee3e6d3f46"
	sourceURL    = "https://github.com/rfdetoni/kitt-inference.git"
	// GPUScopedStageV1Revision is a reviewed feature pin, not an environment
	// override. Set it only after the exact source revision is qualified on
	// explicit GPU backends with the scoped export/load integrity contract.
	GPUScopedStageV1Revision = ""
)

// GPUScopedStageRevision exposes an exact build capability to authenticated
// Hosts. A future release/version alone does not qualify the feature.
func GPUScopedStageRevision() string {
	return gpuScopedStageRevision(SourceCommit, GPUScopedStageV1Revision)
}

func gpuScopedStageRevision(pin, qualified string) string {
	if protocol.ValidBuildCommit(pin) && pin == qualified {
		return pin
	}
	return ""
}

func IsGPUStageBackend(backend string) bool {
	return backend == "cuda" || backend == "hip" || backend == "vulkan"
}

func Supported() bool {
	return (runtime.GOOS == "linux" || runtime.GOOS == "windows") && runtime.GOARCH == "amd64"
}

func digestFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func checkVersion(ctx context.Context, binary string) error {
	b, err := exec.CommandContext(ctx, binary, "--version").Output()
	if err != nil || strings.TrimSpace(string(b)) != Engine+" "+Version {
		return errors.New("KITT runtime version mismatch")
	}
	return nil
}

// Ensure prefers the attested prebuilt for the reviewed revision and otherwise
// builds that exact source with the checked-in Cargo.lock. A signed Host policy cannot substitute a different download URL
// or command. Previously built artifacts are checked against the local digest.
func Ensure(ctx context.Context, home string) (string, error) {
	if !Supported() {
		return "", errors.New("KITT managed runtime unavailable on this platform")
	}
	if !protocol.ValidBuildCommit(SourceCommit) {
		return "", errors.New("no qualified KITT source pin")
	}
	root := filepath.Join(home, "runtimes", Engine)
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	install := filepath.Join(root, SourceCommit)
	name := Engine
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	prebuiltInstall := install + "-v3"
	// Isolate optimized executables from the native source cache. An older
	// CPU must never run even --version on an optimized cached executable.
	cached := func(install string) bool {
		binary := filepath.Join(install, name)
		want, err := os.ReadFile(filepath.Join(install, "sha256"))
		if err != nil {
			return false
		}
		actual, err := digestFile(binary)
		return err == nil && string(want) == actual && checkVersion(ctx, binary) == nil
	}
	findCached := func() string {
		if prebuiltCompatible() && cached(prebuiltInstall) {
			return filepath.Join(prebuiltInstall, name)
		}
		if cached(install) {
			return filepath.Join(install, name)
		}
		return ""
	}
	if binary := findCached(); binary != "" {
		return binary, nil
	}
	unlock, err := safedownload.LockTransfer(filepath.Join(root, SourceCommit+".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	if binary := findCached(); binary != "" {
		return binary, nil
	}

	if _, err := os.Lstat(install); err == nil {
		return "", errors.New("cached KITT runtime integrity verification failed; remove the invalid local runtime explicitly")
	}
	stage, err := os.MkdirTemp(root, ".build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	out := filepath.Join(stage, "install")
	publish := func(target string) error {
		digest, err := digestFile(filepath.Join(out, name))
		if err != nil {
			return err
		}
		if err = os.WriteFile(filepath.Join(out, "sha256"), []byte(digest), 0600); err != nil {
			return err
		}
		return os.Rename(out, target)
	}
	if err = fetchPrebuilt(ctx, stage, name, out); err == nil {
		if err = checkVersion(ctx, filepath.Join(out, name)); err == nil {
			if err = publish(prebuiltInstall); err == nil || cached(prebuiltInstall) {
				return filepath.Join(prebuiltInstall, name), nil
			}
			return "", err
		}
	}
	// Verification failure never executes downloaded bytes. Keep the existing
	// source fallback available without requiring GitHub CLI credentials.
	fmt.Fprintf(os.Stderr, "KITT prebuilt unavailable; building pinned source: %v\n", err)
	if err = os.RemoveAll(out); err != nil {
		return "", err
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	src := filepath.Join(stage, "src")
	if err = os.Mkdir(src, 0700); err != nil {
		return "", err
	}
	run := func(dir, command string, args ...string) error {
		cmd := exec.CommandContext(ctx, command, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "KITT_INFERENCE_BUILD_REVISION="+SourceCommit)
		cmd.Stdout = os.Stderr
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("KITT runtime %s: %w", command, err)
		}
		return nil
	}
	if err = run(src, "git", "init", "--quiet"); err != nil {
		return "", err
	}
	if err = run(src, "git", "fetch", "--depth=1", sourceURL, SourceCommit); err != nil {
		return "", err
	}
	if err = run(src, "git", "checkout", "--detach", "FETCH_HEAD"); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, "git", "rev-parse", "HEAD")
	cmd.Dir = src
	actual, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(actual)) != SourceCommit {
		return "", errors.New("KITT source pin mismatch")
	}
	if err = run(src, "cargo", "build", "--release", "--locked", "--target-dir", filepath.Join(stage, "target")); err != nil {
		return "", err
	}
	built := filepath.Join(stage, "target", "release", name)
	if err = checkVersion(ctx, built); err != nil {
		return "", err
	}
	if err = os.Mkdir(out, 0700); err != nil {
		return "", err
	}
	if err = os.Rename(built, filepath.Join(out, name)); err != nil {
		return "", err
	}
	for _, notice := range []string{"LICENSE.md", "NOTICE.md", "UPSTREAM.md"} {
		body, readErr := os.ReadFile(filepath.Join(src, notice))
		if readErr != nil {
			return "", readErr
		}
		if err = os.WriteFile(filepath.Join(out, notice), body, 0600); err != nil {
			return "", err
		}
	}

	if err = publish(install); err != nil {
		if binary := findCached(); binary != "" {
			return binary, nil
		}
		return "", err
	}
	return filepath.Join(install, name), nil
}
