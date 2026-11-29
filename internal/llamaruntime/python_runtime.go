package llamaruntime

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
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

type pythonRuntimePin struct {
	version, requirement, wheelPrefix, digest, module string
	disk                                              uint64
}

func pythonRuntimeArtifact(id, goos, arch string) (pythonRuntimePin, bool) {
	if goos == "darwin" && arch == "arm64" {
		switch id {
		case "mlx-lm":
			return pythonRuntimePin{"0.32.2", "mlx-lm==0.32.2", "mlx_lm-0.32.2-", "5c0991248cfff5872503d74f466d2532dd8cb7fb3670cb9be7a06d7305dadc04", "mlx_lm.server", 8 << 30}, true
		case "vllm":
			return pythonRuntimePin{"0.34.0+cpu", "https://github.com/vllm-project/vllm/releases/download/v0.34.0/vllm-0.34.0%2Bcpu-cp38-abi3-macosx_11_0_arm64.whl", "vllm-0.34.0+cpu-", "cd0abe2a9d698bc0bef36ac9aa38da34307c53572ddee60ca35faef280af99d2", "vllm.entrypoints.openai.api_server", 24 << 30}, true
		}
	}
	if goos == "linux" && arch == "amd64" {
		switch id {
		case "sglang":
			return pythonRuntimePin{"0.5.23", "sglang==0.5.23", "sglang-0.5.23-cp312-cp312-manylinux_2_34_x86_64", "8d257a319395b322bb1be327d05e5528859358153c8563b04c0a4a3c8af164b6", "sglang.launch_server", 48 << 30}, true
		case "vllm":
			return pythonRuntimePin{"0.34.0-cuda", "https://github.com/vllm-project/vllm/releases/download/v0.34.0/vllm-0.34.0-cp38-abi3-manylinux_2_28_x86_64.whl", "vllm-0.34.0-cp38-", "79ca4b3cd74aec08c4bf476bdf0cb15735b605ae5368526a2faae1e30f044ca2", "vllm.entrypoints.openai.api_server", 48 << 30}, true
		}
	}
	return pythonRuntimePin{}, false
}

// Python candidates resolve dependencies once from PyPI using binary wheels,
// never source installers. The pinned root is checked before resolution; every
// resolved wheel is subsequently hash-locked and installed offline. This is
// trust-on-first-resolution for dependencies, not a reviewed transitive lock.
func EnsurePythonRuntime(ctx context.Context, home, id string) (string, error) {
	pin, ok := pythonRuntimeArtifact(id, runtime.GOOS, runtime.GOARCH)
	if !ok {
		return "", errors.New("no reviewed Python runtime root for this platform")
	}
	if os.Getenv("NODEXLM_EXPERIMENTAL_PYTHON_RUNTIMES") != "1" {
		return "", errors.New("Python runtime candidates require NODEXLM_EXPERIMENTAL_PYTHON_RUNTIMES=1")
	}
	cuda := runtime.GOOS == "linux"
	if cuda && os.Getenv("NODEXLM_EXPERIMENTAL_CUDA_RUNTIMES") != "1" {
		return "", errors.New("CUDA runtime candidates require NODEXLM_EXPERIMENTAL_CUDA_RUNTIMES=1")
	}
	pythonName := "python3"
	if cuda {
		pythonName = "python3.12"
	}
	python, err := exec.LookPath(pythonName)
	if err != nil {
		return "", errors.New("Python 3.11–3.13 with pip required")
	}
	python, err = filepath.Abs(python)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	versionProbe := "import sys,platform; assert sys.version_info.major == 3 and 11 <= sys.version_info.minor <= 13 and platform.machine() == 'arm64'; print(f'{sys.version_info.major}.{sys.version_info.minor}')"
	if cuda {
		versionProbe = "import sys,platform; assert sys.version_info[:2] == (3,12) and platform.machine() == 'x86_64'; print('3.12')"
		if err := probeCUDADevice(ctx); err != nil {
			return "", err
		}
	}
	version, err := exec.CommandContext(ctx, python, "-I", "-c", versionProbe).Output()
	if err != nil {
		return "", errors.New("compatible native Python 3.11–3.13 required")
	}
	dir := filepath.Join(home, "runtimes", id, pin.version, runtime.GOOS+"-"+runtime.GOARCH+"-py"+strings.TrimSpace(string(version)), "sealed-v1")
	installed := func() string {
		if verifyRuntimeCacheBounded(dir, 100000, 32<<20) != nil {
			return ""
		}
		return executable(dir, "serve")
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
	free, err := safedownload.FreeBytes(filepath.Dir(dir))
	if err != nil || free < pin.disk {
		return "", errors.New("insufficient free disk for Python runtime")
	}
	if err := quarantineRuntimeCache(dir); err != nil {
		return "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dir), ".python-install-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	wheels, payload := filepath.Join(stage, "wheels"), filepath.Join(stage, "payload")
	for _, path := range []string{wheels, payload} {
		if err := os.Mkdir(path, 0700); err != nil {
			return "", err
		}
	}
	log, err := os.CreateTemp(filepath.Dir(dir), "python-build-*.log")
	if err != nil {
		return "", err
	}
	defer log.Close()
	pip := func(args ...string) error {
		cmd := exec.CommandContext(ctx, python, append([]string{"-I", "-m", "pip", "--isolated", "--disable-pip-version-check", "--no-input", "--no-cache-dir"}, args...)...)
		cmd.Dir = wheels
		cmd.Env = pythonInstallEnv()
		cmd.Stdout, cmd.Stderr = log, log
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s pip failed: %w (log: %s)", id, err, log.Name())
		}
		return nil
	}
	rootReq := filepath.Join(stage, "root.txt")
	if err := os.WriteFile(rootReq, []byte(pin.requirement+" --hash=sha256:"+pin.digest+"\n"), 0600); err != nil {
		return "", err
	}
	if err := pip("download", "--only-binary=:all:", "--no-deps", "--require-hashes", "--index-url", "https://pypi.org/simple", "--dest", wheels, "-r", rootReq); err != nil {
		return "", err
	}
	entries, err := os.ReadDir(wheels)
	if err != nil || len(entries) != 1 || !strings.HasPrefix(entries[0].Name(), pin.wheelPrefix) {
		return "", errors.New("unexpected root wheel")
	}
	root := entries[0].Name()
	if err := pip("download", "--only-binary=:all:", "--index-url", "https://pypi.org/simple", "--dest", wheels, filepath.Join(wheels, root)); err != nil {
		return "", err
	}
	lock, err := wheelLock(ctx, wheels, root, pin.digest, pin.disk/2)
	if err != nil {
		return "", err
	}
	lockPath := filepath.Join(payload, "requirements.lock")
	if err := os.WriteFile(lockPath, []byte(lock), 0600); err != nil {
		return "", err
	}
	if err := pip("install", "--no-index", "--no-deps", "--only-binary=:all:", "--no-compile", "--require-hashes", "--target", filepath.Join(payload, "site"), "-r", lockPath); err != nil {
		return "", err
	}
	// A relative launcher avoids broken virtualenv shebangs after atomic
	// publication. The interpreter is the admitted system Python only.
	script := "#!/bin/sh\nset -eu\nroot=$(CDPATH= cd -- \"$(dirname -- \"$0\")\" && pwd)\nexec " + pythonShellQuote(python) + " -I -B \"$root/serve.py\" \"$@\"\n"
	if err := os.WriteFile(filepath.Join(payload, "serve"), []byte(script), 0700); err != nil {
		return "", err
	}
	launcher := "import pathlib,runpy,sys\nsys.path.insert(0,str(pathlib.Path(__file__).resolve().parent/'site'))\nrunpy.run_module(" + fmt.Sprintf("%q", pin.module) + ",run_name='__main__')\n"
	if err := os.WriteFile(filepath.Join(payload, "serve.py"), []byte(launcher), 0600); err != nil {
		return "", err
	}
	probe, stop := context.WithTimeout(ctx, 60*time.Second)
	defer stop()
	cmd := exec.CommandContext(probe, filepath.Join(payload, "serve"), "--help")
	cmd.Env = pythonInstallEnv()
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s entrypoint probe failed: %w (log: %s)", id, err, log.Name())
	}
	if cuda {
		// A successful wheel install and CLI help are insufficient: require
		// the resolved torch build to actually initialize a CUDA device.
		code := "import sys; sys.path.insert(0,sys.argv[1]); import torch; assert torch.cuda.is_available(); torch.zeros(1,device='cuda'); torch.cuda.synchronize()"
		deviceCtx, stopDevice := context.WithTimeout(ctx, 60*time.Second)
		device := exec.CommandContext(deviceCtx, python, "-I", "-B", "-c", code, filepath.Join(payload, "site"))
		device.Env = pythonInstallEnv()
		device.Stdout, device.Stderr = log, log
		err := device.Run()
		stopDevice()
		if err != nil {
			return "", fmt.Errorf("%s CUDA execution preflight failed: %w (log: %s)", id, err, log.Name())
		}
	}
	if err := sealRuntimeCacheBounded(payload, 100000, 32<<20); err != nil {
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := os.Rename(payload, dir); err != nil {
		return "", err
	}
	if binary := installed(); binary != "" {
		return binary, nil
	}
	return "", errors.New("Python runtime integrity verification failed")
}

func pythonInstallEnv() []string {
	var env []string
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "PIP_") && !strings.HasPrefix(v, "PYTHON") {
			env = append(env, v)
		}
	}
	return append(env, "PIP_CONFIG_FILE="+os.DevNull, "HF_HUB_OFFLINE=1", "TRANSFORMERS_OFFLINE=1")
}

func pythonShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

var wheelFilename = regexp.MustCompile(`^[A-Za-z0-9_.+!-]+\.whl$`)

func wheelLock(ctx context.Context, dir, root, digest string, limit uint64) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) == 0 || len(entries) > 512 {
		return "", errors.New("invalid resolved wheel inventory")
	}
	var lines []string
	var total uint64
	rootFound := false
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		name := entry.Name()
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !wheelFilename.MatchString(name) || info.Size() <= 0 || uint64(info.Size()) > limit-total {
			return "", errors.New("unsafe or oversized resolved wheel inventory")
		}
		total += uint64(info.Size())
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return "", err
		}
		h := sha256.New()
		_, err = io.Copy(h, file)
		closeErr := file.Close()
		if err := errors.Join(err, closeErr); err != nil {
			return "", err
		}
		hash := hex.EncodeToString(h.Sum(nil))
		if name == root {
			if hash != digest {
				return "", errors.New("pinned root wheel digest mismatch")
			}
			rootFound = true
		}
		lines = append(lines, "./"+name+" --hash=sha256:"+hash)
	}
	if !rootFound {
		return "", errors.New("pinned root wheel missing")
	}
	return strings.Join(lines, "\n") + "\n", nil
}

func probeCUDADevice(ctx context.Context) error {
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(probe, "nvidia-smi", "--query-gpu=compute_cap", "--format=csv,noheader,nounits").Output()
	if err != nil {
		return errors.New("CUDA candidate requires a working NVIDIA driver and nvidia-smi")
	}
	// Conservative candidate admission: Ampere or newer. Do not promise
	// support for older GPUs or all kernels solely from CUDA availability.
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		major, _, ok := strings.Cut(strings.TrimSpace(line), ".")
		if ok && (major == "8" || major == "9" || major == "10" || major == "11" || major == "12") {
			return nil
		}
	}
	return errors.New("CUDA candidate requires an NVIDIA GPU with compute capability >= 8.0")
}
