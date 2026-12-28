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
	Version  = "0.2.13"
	RPCMajor = 3
	// SourceCommit pins the reviewed KITT native RPC revision.
	SourceCommit = "3801ec82566d021f5bd0eae6ddce0fc9b161d99d"
	sourceURL    = "https://github.com/rfdetoni/kitt-inference.git"
)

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

// Ensure builds only a locally reviewed source revision with the checked-in
// Cargo.lock. A signed Host policy cannot substitute a different download URL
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
	binary := filepath.Join(install, name)
	cached := func() bool {
		want, err := os.ReadFile(filepath.Join(install, "sha256"))
		if err != nil {
			return false
		}
		actual, err := digestFile(binary)
		return err == nil && string(want) == actual && checkVersion(ctx, binary) == nil
	}
	if cached() {
		return binary, nil
	}
	unlock, err := safedownload.LockTransfer(filepath.Join(root, SourceCommit+".lock"))
	if err != nil {
		return "", err
	}
	defer unlock()
	if cached() {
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
	out := filepath.Join(stage, "install")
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

	digest, err := digestFile(filepath.Join(out, name))
	if err != nil {
		return "", err
	}
	if err = os.WriteFile(filepath.Join(out, "sha256"), []byte(digest), 0600); err != nil {
		return "", err
	}
	if err = os.Rename(out, install); err != nil {
		if cached() {
			return binary, nil
		}
		return "", err
	}
	return binary, nil
}
