package llamaruntime

import (
	"compress/gzip"
	"context"
	"crypto/sha512"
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

const llmsterVersion = "0.1.2-1"
const llmsterBase = "https://llmster.lmstudio.ai/download/"
const llmsterMaxArchive = 4 << 30

func llmsterArtifact(goos, arch string) (string, string, bool) {
	var osToken, archToken, extension string
	switch goos {
	case "linux", "darwin":
		osToken, extension = goos, ".tar.gz"
	case "windows":
		osToken, extension = "win32", ".zip"
	default:
		return "", "", false
	}
	switch arch {
	case "amd64":
		archToken = "x64"
	case "arm64":
		archToken = "arm64"
	default:
		return "", "", false
	}
	// The vendor's unsuffixed full Linux bundle is used rather than
	// assuming CUDA compatibility. Native inference is not certified.
	return llmsterVersion + "-" + osToken + "-" + archToken + ".full", extension, true
}

func parseLLMsterChecksum(raw []byte) (string, error) {
	value := strings.TrimSpace(string(raw))
	decoded, err := hex.DecodeString(value)
	if err != nil || len(decoded) != sha512.Size {
		return "", errors.New("missing or invalid vendor SHA-512 checksum")
	}
	return strings.ToLower(value), nil
}

func llmsterGet(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("llmster vendor download returned HTTP %d", resp.StatusCode)
	}
	return resp, nil
}

// EnsureLMStudio uses the vendor's fixed-version full distribution and
// mandatory SHA-512 sidecar. The checksum is pinned on first successful
// verification; it is not an independently reviewed release hash.
// Only the verified vendor bootstrap runs, never a remote shell script.
func EnsureLMStudio(ctx context.Context, home string) (string, error) {
	if os.Getenv("NODEXLM_EXPERIMENTAL_LMSTUDIO") != "1" {
		return "", errors.New("llmster requires NODEXLM_EXPERIMENTAL_LMSTUDIO=1 (vendor checksum trust on first use)")
	}
	name, extension, ok := llmsterArtifact(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return "", errors.New("no llmster bundle for this platform")
	}
	root := filepath.Join(home, "runtimes", "lmstudio", name)
	dir := filepath.Join(root, "installed")
	unlock, err := lockRuntimeInstall(dir)
	if err != nil {
		return "", err
	}
	defer unlock()
	installed := func() string {
		if verifyRuntimeCacheBounded(dir, 100000, 32<<20) != nil {
			return ""
		}
		return executable(dir, "lms")
	}
	if binary := installed(); binary != "" {
		return binary, nil
	}
	free, err := safedownload.FreeBytes(root)
	if err != nil || free < 16<<30 {
		return "", errors.New("cannot verify 16 GiB of free disk for llmster")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	client := safedownload.Client()
	defer client.CloseIdleConnections()
	sidecar, err := llmsterGet(ctx, client, llmsterBase+name+".sha512")
	if err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(sidecar.Body, 1025))
	sidecar.Body.Close()
	if err != nil || len(raw) > 1024 {
		return "", errors.New("invalid llmster checksum response")
	}
	digest, err := parseLLMsterChecksum(raw)
	if err != nil {
		return "", err
	}
	pinPath := filepath.Join(root, "vendor.sha512")
	old, err := os.ReadFile(pinPath)
	if err == nil {
		pinned, err := parseLLMsterChecksum(old)
		if err != nil || pinned != digest {
			return "", errors.New("llmster version checksum changed; refusing automatic replacement")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	stage, err := os.MkdirTemp(root, ".llmster-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	archive, err := os.CreateTemp(stage, "download-")
	if err != nil {
		return "", err
	}
	defer archive.Close()
	resp, err := llmsterGet(ctx, client, llmsterBase+name+extension)
	if err != nil {
		return "", err
	}
	if resp.ContentLength > llmsterMaxArchive {
		resp.Body.Close()
		return "", errors.New("llmster archive exceeds size limit")
	}
	hash := sha512.New()
	n, err := io.Copy(io.MultiWriter(archive, hash), io.LimitReader(resp.Body, llmsterMaxArchive+1))
	resp.Body.Close()
	if err != nil || n <= 0 || n > llmsterMaxArchive || (resp.ContentLength >= 0 && n != resp.ContentLength) || hex.EncodeToString(hash.Sum(nil)) != digest {
		return "", errors.New("llmster archive length or SHA-512 mismatch")
	}
	if old == nil {
		pin, err := os.OpenFile(pinPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return "", err
		}
		_, writeErr := pin.WriteString(digest + "\n")
		if err := errors.Join(writeErr, pin.Close()); err != nil {
			return "", err
		}
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return "", err
	}
	bundle := filepath.Join(stage, "bundle")
	if err := os.Mkdir(bundle, 0700); err != nil {
		return "", err
	}
	if extension == ".zip" {
		err = extractZipBounded(archive, bundle, 8<<30)
	} else {
		gz, openErr := gzip.NewReader(archive)
		if openErr != nil {
			return "", openErr
		}
		err = extractTarStream(gz, bundle, 8<<30)
		gz.Close()
	}
	if err != nil {
		return "", err
	}
	bootstrap := executable(bundle, "llmster")
	if bootstrap == "" {
		return "", errors.New("verified llmster bundle lacks bootstrap executable")
	}
	if err := quarantineRuntimeCache(dir); err != nil {
		return "", err
	}
	// The vendor bootstrap may embed absolute paths. Use a stable private
	// destination and publish readiness only after the CLI probe and seal.
	if err := os.Mkdir(dir, 0700); err != nil {
		return "", err
	}
	log, err := os.CreateTemp(root, "bootstrap-*.log")
	if err != nil {
		return "", err
	}
	defer log.Close()
	cmd := exec.CommandContext(ctx, bootstrap, "bootstrap")
	cmd.Dir = bundle
	cmd.Env = llmsterPrivateEnvironment(os.Environ(), dir)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("llmster private bootstrap failed: %w (log: %s)", err, log.Name())
	}
	binary := executable(dir, "lms")
	if binary == "" {
		return "", errors.New("llmster did not install lms in its private directory")
	}
	probe, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	cmd = exec.CommandContext(probe, binary, "--version")
	cmd.Env = llmsterPrivateEnvironment(os.Environ(), dir)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("llmster CLI preflight failed: %w", err)
	}
	if err := sealRuntimeCacheBounded(dir, 100000, 32<<20); err != nil {
		return "", err
	}
	if binary := installed(); binary != "" {
		return binary, nil
	}
	return "", errors.New("llmster private installation failed integrity verification")
}

func llmsterPrivateEnvironment(base []string, home string) []string {
	var out []string
	for _, item := range base {
		key, _, _ := strings.Cut(item, "=")
		key = strings.ToUpper(key)
		switch key {
		case "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME":
			continue
		}
		if strings.HasPrefix(key, "LMS_") || strings.HasPrefix(key, "LMSTUDIO_") {
			continue
		}
		out = append(out, item)
	}
	return append(out, "HOME="+home, "USERPROFILE="+home, "APPDATA="+filepath.Join(home, "appdata"),
		"LOCALAPPDATA="+filepath.Join(home, "localappdata"), "XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"), "XDG_DATA_HOME="+filepath.Join(home, "data"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"), "LMS_BOOTSTRAP_INSTALL_SH=1", "LMS_NO_MODIFY_PATH=1")
}
