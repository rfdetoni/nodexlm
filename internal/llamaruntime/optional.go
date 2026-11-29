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

type optionalArtifact struct {
	version, repository, name, digest, binary string
	size                                      int64
	archive                                   bool
}

// Reviewed immutable release assets. No latest URLs, arbitrary installer
// scripts, package manager mutations, or unverified GPU variants.
func optionalRuntimeArtifact(id, goos, arch string) (optionalArtifact, bool) {
	switch id {
	case "llamafile":
		if (goos == "linux" || goos == "darwin" || goos == "windows") && (arch == "amd64" || arch == "arm64") && !(goos == "windows" && arch == "arm64") {
			return optionalArtifact{"0.10.6", "mozilla-ai/llamafile", "llamafile-0.10.6-thin", "756bf97febae557084e8ced9bde7a1cb0c7f6ce778530d582afa219406237a50", "llamafile", 43856395, false}, true
		}
	case "koboldcpp":
		switch goos + "/" + arch {
		case "linux/amd64":
			return optionalArtifact{"v1.125.1", "LostRuins/koboldcpp", "koboldcpp-linux-x64-nocuda", "bac6758da1a72e04175bf619d32cc09c33b1891b8dd224fd6b8afbc182801397", "koboldcpp", 110715296, false}, true
		case "windows/amd64":
			return optionalArtifact{"v1.125.1", "LostRuins/koboldcpp", "koboldcpp-nocuda.exe", "eb2bf8f8ef81745592c8a3d6032676871ffe708e17c6cd3e6698484b8605c5f4", "koboldcpp", 93204495, false}, true
		case "darwin/arm64":
			return optionalArtifact{"v1.125.1", "LostRuins/koboldcpp", "koboldcpp-mac-arm64", "e9599602eb79d57e80c374b4e60130581b118dfd23e88fbbefb45f8014cb18a8", "koboldcpp", 71239136, false}, true
		}
	case "litertlm":
		if goos == "darwin" && arch == "arm64" {
			return optionalArtifact{"v0.20.0", "google-ai-edge/LiteRT-LM", "litert_lm_macos_arm64.tar.gz", "c6203f0a9d31a4e313e6ec5a75c55e78bb4cee113a5997c9ec0a52f21aefa3ab", "litert_lm_main", 18142761, true}, true
		}
	case "openvino":
		if arch == "amd64" {
			switch goos {
			case "windows":
				return optionalArtifact{"v2026.4.1", "openvinotoolkit/model_server", "ovms_windows_2026.4.1_python_off.zip", "1bc2372d81bb4767829a7bf513745bd481ccbfec9550e278804ebe2051e3b678", "ovms", 118155392, true}, true
			case "linux-ubuntu22":
				return optionalArtifact{"v2026.4.1", "openvinotoolkit/model_server", "ovms_ubuntu22_2026.4.1_python_off.tar.gz", "9c6f438fa5ef861870af0884f0c65bee7f84f9d00ebc7b8c9ed0703c0dd90046", "ovms", 177596821, true}, true
			case "linux-ubuntu24":
				return optionalArtifact{"v2026.4.1", "openvinotoolkit/model_server", "ovms_ubuntu24_2026.4.1_python_off.tar.gz", "2b7198671a9e99e030b408601733fbd61798d8a741337c867b96eb41c295b3f8", "ovms", 181432801, true}, true
			}
		}
	case "ollama":
		switch goos + "/" + arch {
		case "darwin/arm64", "darwin/amd64":
			return optionalArtifact{"v0.40.19", "ollama/ollama", "ollama-darwin.tgz", "c335802128e9ac33fc0599fa9da661c3d44fbe0dc0176bb6a2f4134386205942", "ollama", 189225505, true}, true
		case "linux/amd64":
			return optionalArtifact{"v0.40.19", "ollama/ollama", "ollama-linux-amd64.tar.zst", "8eb99f9dd91c82f4c51a2c891415bfbdf07bd43f627d82514c47dfd613d2070f", "ollama", 1649689331, true}, true
		case "linux/arm64":
			return optionalArtifact{"v0.40.19", "ollama/ollama", "ollama-linux-arm64.tar.zst", "29e1dd8826628d73c49655b497c70cb3f3c40f7d0d43ca8f8a150a4e6e4dbc72", "ollama", 1705316386, true}, true
		case "windows/amd64":
			return optionalArtifact{"v0.40.19", "ollama/ollama", "ollama-windows-amd64.zip", "0114b9f103d783b96f14390cf7f11d0fa360040b3ee9941f370fdee503cca308", "ollama", 1718318809, true}, true
		case "windows/arm64":
			return optionalArtifact{"v0.40.19", "ollama/ollama", "ollama-windows-arm64.zip", "8f082879da3dca04b04941f4a1f949a1f5ac760bd4ee94461bae42947492c491", "ollama", 404875478, true}, true
		}
	}
	return optionalArtifact{}, false
}

func optionalRuntimePlatform(id string) string {
	if id != "openvino" || runtime.GOOS != "linux" {
		return runtime.GOOS
	}
	raw, err := os.ReadFile("/etc/os-release")
	if err != nil || len(raw) > 16384 {
		return runtime.GOOS
	}
	return openVINOPlatform(string(raw))
}

func openVINOPlatform(raw string) string {
	values := make(map[string]string)
	for _, line := range strings.Split(raw, "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = strings.Trim(value, "\"'")
		}
	}
	if values["ID"] == "ubuntu" {
		switch values["VERSION_ID"] {
		case "22.04":
			return "linux-ubuntu22"
		case "24.04":
			return "linux-ubuntu24"
		}
	}
	return "linux"
}

func OptionalRuntimeAvailable(id string) bool {
	if id == "lmstudio" {
		_, _, ok := llmsterArtifact(runtime.GOOS, runtime.GOARCH)
		return ok
	}
	if IsOCIRuntime(id) {
		_, cpu := ociRuntimeArtifact(id, runtime.GOOS, runtime.GOARCH, false)
		_, gpu := ociRuntimeArtifact(id, runtime.GOOS, runtime.GOARCH, true)
		return cpu || gpu
	}
	if _, ok := pythonRuntimeArtifact(id, runtime.GOOS, runtime.GOARCH); ok {
		return true
	}
	if id == "ik_llama.cpp" {
		return ikPlatform(runtime.GOOS, runtime.GOARCH)
	}
	_, ok := optionalRuntimeArtifact(id, optionalRuntimePlatform(id), runtime.GOARCH)
	return ok
}

// EnsureOptionalRuntime installs into a private, per-platform sealed cache.
// The exact published digest is checked before extraction or execution.
func EnsureOptionalRuntime(ctx context.Context, home, id string) (string, error) {
	if id == "lmstudio" {
		return EnsureLMStudio(ctx, home)
	}
	if IsOCIRuntime(id) {
		return "", errors.New("OCI runtimes must be provisioned with EnsureOCIRuntime, not as local executables")
	}
	if id == "mlx-lm" || id == "vllm" || id == "sglang" {
		return EnsurePythonRuntime(ctx, home, id)
	}
	if id == "ik_llama.cpp" {
		return EnsureIK(ctx, home)
	}
	platform := optionalRuntimePlatform(id)
	artifact, ok := optionalRuntimeArtifact(id, platform, runtime.GOARCH)
	if !ok {
		return "", fmt.Errorf("no reviewed %s artifact for %s/%s", id, runtime.GOOS, runtime.GOARCH)
	}
	dir := filepath.Join(home, "runtimes", id, artifact.version, platform+"-"+runtime.GOARCH, "sealed-v1")
	installed := func() string {
		if verifyRuntimeCache(dir) != nil {
			return ""
		}
		return executable(dir, artifact.binary)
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
	// Check the full staging budget before a multi-GiB runtime download.
	need := uint64(artifact.size) + 64<<20
	if artifact.archive {
		if id == "ollama" {
			need += 8 << 30
		} else {
			need += 2 << 30
		}
	}
	free, err := safedownload.FreeBytes(filepath.Dir(dir))
	if err != nil || free < need {
		return "", errors.New("insufficient verified free disk for runtime staging")
	}
	if strings.HasSuffix(artifact.name, ".tar.zst") {
		if _, err := exec.LookPath("zstd"); err != nil {
			return "", errors.New("pinned Ollama Linux archive requires the local zstd executable; no system packages are installed automatically")
		}
	}
	if err := quarantineRuntimeCache(dir); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".optional-install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	payload := filepath.Join(stage, "payload")
	if err := os.Mkdir(payload, 0700); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	file, err := os.CreateTemp(stage, "download-")
	if err != nil {
		return "", err
	}
	defer file.Close()
	url := "https://github.com/" + artifact.repository + "/releases/download/" + artifact.version + "/" + artifact.name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := safedownload.Client().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || (resp.ContentLength >= 0 && resp.ContentLength != artifact.size) {
		return "", fmt.Errorf("%s release download HTTP %d or unexpected size", id, resp.StatusCode)
	}
	if err := copyOptionalArtifact(file, resp.Body, artifact); err != nil {
		return "", err
	}
	if artifact.archive {
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		if err := unpackOptionalArchive(ctx, file, payload, artifact.name); err != nil {
			return "", err
		}
	} else {
		if err := file.Close(); err != nil {
			return "", err
		}
		target := filepath.Join(payload, exe(artifact.binary))
		if err := os.Rename(file.Name(), target); err != nil {
			return "", err
		}
		if err := os.Chmod(target, 0700); err != nil {
			return "", err
		}
	}
	if executable(payload, artifact.binary) == "" {
		return "", errors.New("verified package has no expected runtime executable")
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
	binary := installed()
	if binary == "" {
		return "", errors.New("optional runtime failed integrity verification")
	}
	return binary, nil
}

func copyOptionalArtifact(dst io.Writer, src io.Reader, artifact optionalArtifact) error {
	if artifact.size <= 0 || len(artifact.digest) != 64 {
		return errors.New("invalid pinned runtime artifact")
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, artifact.size+1))
	if err != nil {
		return err
	}
	if n != artifact.size || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), artifact.digest) {
		return errors.New("optional runtime size or SHA-256 mismatch")
	}
	return nil
}

func unpackOptionalArchive(ctx context.Context, file *os.File, root, name string) error {
	const limit = 8 << 30
	switch {
	case strings.HasSuffix(name, ".zip"):
		return extractZipBounded(file, root, limit)
	case strings.HasSuffix(name, ".tar.zst"):
		// Decompress only the already verified release asset; extraction
		// still uses the existing traversal-safe, bounded TAR parser.
		cmd := exec.CommandContext(ctx, "zstd", "-d", "-c", "--", file.Name())
		stream, err := cmd.StdoutPipe()
		if err != nil {
			return err
		}
		if err := cmd.Start(); err != nil {
			return err
		}
		reader := &io.LimitedReader{R: stream, N: limit + 64<<20}
		err = extractTarStream(reader, root, limit)
		if err == nil {
			_, err = io.Copy(io.Discard, reader)
			if reader.N == 0 && err == nil {
				err = errors.New("expanded runtime archive exceeds stream limit")
			}
		}
		if err != nil {
			_ = cmd.Process.Kill()
		}
		return errors.Join(err, cmd.Wait())
	default:
		return extractTar(file, root)
	}
}
