package llamaruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

type ociRuntimePin struct {
	reference, arch string
	disk            uint64
	gpu             bool
}

// Published manifest digests from GHCR and NVIDIA NGC, not mutable tags.
func ociRuntimeArtifact(id, goos, arch string, gpu bool) (ociRuntimePin, bool) {
	if goos != "linux" {
		return ociRuntimePin{}, false
	}
	switch id {
	case "tgi":
		if arch == "amd64" {
			if gpu {
				return ociRuntimePin{"ghcr.io/huggingface/text-generation-inference@sha256:c01c6b7c308798b66db1f37175c2e937325d2f19b212a5f220dbafb230821f11", arch, 32 << 30, true}, true
			}
			return ociRuntimePin{"ghcr.io/huggingface/text-generation-inference@sha256:89b4cc8d6e4f7c184c63485a63094760ac9454be658a90f68bc8ecc3cde228bc", arch, 24 << 30, false}, true
		}
	case "tabbyapi":
		if arch == "amd64" && gpu {
			return ociRuntimePin{"ghcr.io/theroyallab/tabbyapi@sha256:2952b4a0a426bcc7c8c69786cb7249498205c0faf1ac5938df56dbf2e81d0da7", arch, 40 << 30, true}, true
		}
	case "tensorrt-llm":
		if gpu {
			switch arch {
			case "amd64":
				return ociRuntimePin{"nvcr.io/nvidia/tensorrt-llm/release@sha256:ff9c2bd9b71734cc2d9fd395fce830a02a289ad3cbea0027955016447f240056", arch, 64 << 30, true}, true
			case "arm64":
				return ociRuntimePin{"nvcr.io/nvidia/tensorrt-llm/release@sha256:e363013c6fd6d2d2568af5c52f7b2f99f9625560bc14bd53fd2466ad1ceb2e07", arch, 64 << 30, true}, true
			}
		}
	}
	return ociRuntimePin{}, false
}

func IsOCIRuntime(id string) bool {
	return id == "tgi" || id == "tabbyapi" || id == "tensorrt-llm"
}

// Never use a remote Docker context or arbitrary client-supplied image.
func localDockerSocket() (string, error) {
	candidates := []string{"/var/run/docker.sock"}
	if root := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(root) {
		candidates = append([]string{filepath.Join(root, "docker.sock")}, candidates...)
	}
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
			return "unix://" + path, nil
		}
	}
	return "", errors.New("local Docker socket unavailable; configure a local Docker engine first")
}

type ociImageInfo struct {
	OS           string   `json:"Os"`
	Architecture string   `json:"Architecture"`
	RepoDigests  []string `json:"RepoDigests"`
}

func matchesOCIImage(raw []byte, pin ociRuntimePin) bool {
	var info ociImageInfo
	return json.Unmarshal(raw, &info) == nil && info.OS == "linux" &&
		info.Architecture == pin.arch && slices.Contains(info.RepoDigests, pin.reference)
}

// EnsureOCIRuntime provisions a local image without creating or running a
// container. GPU admission is conservative, not a model execution proof.
// Docker's content store validates the pinned manifest and layer digests.
func EnsureOCIRuntime(ctx context.Context, home, id string) (string, error) {
	if os.Getenv("NODEXLM_EXPERIMENTAL_OCI_RUNTIMES") != "1" {
		return "", errors.New("OCI candidates require NODEXLM_EXPERIMENTAL_OCI_RUNTIMES=1")
	}
	// A CPU TGI image is a supported alternative. All other reviewed images
	// require explicit CUDA candidate admission and a physical device.
	gpu := os.Getenv("NODEXLM_EXPERIMENTAL_CUDA_RUNTIMES") == "1" && probeCUDADevice(ctx) == nil
	pin, ok := ociRuntimeArtifact(id, runtime.GOOS, runtime.GOARCH, gpu)
	if !ok {
		return "", errors.New("no pinned OCI image for this platform and admitted accelerator")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		return "", errors.New("local Docker CLI required")
	}
	socket, err := localDockerSocket()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 45*time.Minute)
	defer cancel()
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, docker, append([]string{"--host", socket}, args...)...)
		for _, item := range os.Environ() {
			if !strings.HasPrefix(item, "DOCKER_HOST=") && !strings.HasPrefix(item, "DOCKER_CONTEXT=") &&
				!strings.HasPrefix(item, "DOCKER_TLS") && !strings.HasPrefix(item, "DOCKER_CERT_PATH=") {
				cmd.Env = append(cmd.Env, item)
			}
		}
		return cmd
	}
	inspect := func() bool {
		raw, err := command("image", "inspect", "--format", "{{json .}}", pin.reference).Output()
		return err == nil && matchesOCIImage(raw, pin)
	}
	if inspect() {
		return pin.reference, nil
	}
	// One large OCI pull at a time across NodexLM processes.
	dir := filepath.Join(home, "runtimes", "oci", "pull")
	unlock, err := lockRuntimeInstall(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	if inspect() {
		return pin.reference, nil
	}
	raw, err := command("info", "--format", "{{.DockerRootDir}}").Output()
	root := strings.TrimSpace(string(raw))
	if err != nil || !filepath.IsAbs(root) || strings.ContainsAny(root, "\r\n\x00") {
		return "", errors.New("cannot determine local Docker storage directory")
	}
	free, err := safedownload.FreeBytes(root)
	if err != nil || free < pin.disk {
		return "", fmt.Errorf("cannot verify at least %d GiB free in Docker storage; use an accessible local or rootless engine", pin.disk>>30)
	}
	log, err := os.CreateTemp(filepath.Dir(dir), "oci-pull-*.log")
	if err != nil {
		return "", err
	}
	defer log.Close()
	pull := command("pull", "--platform", "linux/"+pin.arch, pin.reference)
	pull.Stdout, pull.Stderr = log, log
	if err := pull.Run(); err != nil {
		return "", fmt.Errorf("pinned OCI pull failed: %w (log: %s)", err, log.Name())
	}
	if !inspect() {
		return "", errors.New("OCI image digest or platform mismatch after pull")
	}
	return pin.reference, nil
}
