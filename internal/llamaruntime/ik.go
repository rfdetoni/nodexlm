package llamaruntime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

const ikSourceCommit = "c9643aeba313e38bf49d03596c0c14484b2021f9"

func ikPlatform(goos, arch string) bool {
	return (goos == "linux" || goos == "darwin" || goos == "windows") && (arch == "amd64" || arch == "arm64")
}

// EnsureIK provisions an isolated whole-model CPU fork from the exact
// reviewed source revision, never a stock RPC worker or shared library.
func EnsureIK(ctx context.Context, home string) (string, error) {
	if !ikPlatform(runtime.GOOS, runtime.GOARCH) {
		return "", errors.New("ik_llama.cpp source candidate requires a supported desktop platform")
	}
	dir := filepath.Join(home, "runtimes", "ik_llama.cpp", ikSourceCommit, runtime.GOOS+"-"+runtime.GOARCH, "cpu-sealed-v1")
	installed := func() string {
		if verifyRuntimeCache(dir) != nil {
			return ""
		}
		return executable(dir, "llama-server")
	}
	if binary := installed(); binary != "" {
		return binary, nil
	}
	unlock, err := lockRuntimeInstall(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	if binary := installed(); binary != "" {
		return binary, nil
	}
	for _, tool := range []string{"git", "cmake"} {
		if _, err := exec.LookPath(tool); err != nil {
			return "", fmt.Errorf("ik_llama.cpp provisioning requires local %s", tool)
		}
	}
	free, err := safedownload.FreeBytes(filepath.Dir(dir))
	if err != nil || free < 4<<30 {
		return "", errors.New("insufficient verified free disk for ik_llama.cpp source build")
	}
	if err := quarantineRuntimeCache(dir); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".ik-install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	log, err := os.CreateTemp(filepath.Dir(dir), "ik-build-*.log")
	if err != nil {
		return "", err
	}
	defer log.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("ik_llama.cpp %s failed: %w (log: %s)", name, err, log.Name())
		}
		return nil
	}
	src, build := filepath.Join(stage, "src"), filepath.Join(stage, "build")
	if err := run("git", "init", "-q", src); err != nil {
		return "", err
	}
	if err := run("git", "-C", src, "fetch", "--depth=1", "https://github.com/ikawrakow/ik_llama.cpp.git", ikSourceCommit); err != nil {
		return "", err
	}
	if err := run("git", "-C", src, "checkout", "-q", "--detach", "FETCH_HEAD"); err != nil {
		return "", err
	}
	revision, err := exec.CommandContext(ctx, "git", "-C", src, "rev-parse", "HEAD").Output()
	if err != nil || strings.TrimSpace(string(revision)) != ikSourceCommit {
		return "", errors.New("ik_llama.cpp source revision mismatch")
	}
	if err := run("cmake", "-S", src, "-B", build, "-DCMAKE_BUILD_TYPE=Release",
		"-DBUILD_SHARED_LIBS=OFF", "-DGGML_NATIVE=ON", "-DGGML_RPC=OFF", "-DGGML_OPENMP=OFF",
		"-DGGML_CUDA=OFF", "-DGGML_VULKAN=OFF", "-DGGML_METAL=OFF", "-DLLAMA_CURL=OFF",
		"-DLLAMA_BUILD_TESTS=OFF", "-DLLAMA_BUILD_EXAMPLES=ON", "-DLLAMA_BUILD_SERVER=ON"); err != nil {
		return "", err
	}
	if err := run("cmake", "--build", build, "--config", "Release", "--parallel", "2", "--target", "llama-server"); err != nil {
		return "", err
	}
	server := executable(build, "llama-server")
	if server == "" {
		return "", errors.New("ik_llama.cpp build did not produce llama-server")
	}
	payload := filepath.Join(stage, "payload")
	if err := os.Mkdir(payload, 0700); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(filepath.Dir(server))
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || (name != filepath.Base(server) && !strings.HasSuffix(name, ".dll") && !strings.HasSuffix(name, ".dylib") && !strings.Contains(name, ".so")) {
			continue
		}
		if err := copyTrellisFile(filepath.Join(filepath.Dir(server), name), filepath.Join(payload, name)); err != nil {
			return "", err
		}
	}
	if err := copyTrellisFile(filepath.Join(src, "LICENSE"), filepath.Join(payload, "LICENSE")); err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(payload, "source-commit.txt"), []byte(ikSourceCommit+"\n"), 0600); err != nil {
		return "", err
	}
	probe, stop := context.WithTimeout(ctx, 15*time.Second)
	defer stop()
	binary := executable(payload, "llama-server")
	cmd := exec.CommandContext(probe, binary, "--help")
	cmd.Env = NativeEnvironment(binary)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("ik_llama.cpp startup probe failed: %w (log: %s)", err, log.Name())
	}
	if err := sealRuntimeCache(payload); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(payload, dir); err != nil {
		return "", err
	}
	binary = installed()
	if binary == "" {
		return "", errors.New("ik_llama.cpp failed post-install integrity verification")
	}
	return binary, nil
}
