// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package llamaruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

// Each official NodexLM RPC bundle uses exactly the same pinned llama.cpp
// commit as the source-build fallback. No locally installed compiler is needed.
// This is a dedicated release, separate from the frequently updated CLI edge.
var publishedRPCBaseURL = "https://github.com/rfdetoni/nodexlm/releases/download/" + revision.RPCRelease

const maxPublishedArchive = int64(400 << 20)

const experimentalCUDARelease = "nodexlm-rpc-v1.0.0-linux-cuda-r4-experimental"
const experimentalCUDABaseURL = "https://github.com/rfdetoni/nodexlm/releases/download/" + experimentalCUDARelease
const experimentalCUDADigest = "73d7c5242c6072cb2bcf8973f63f5dd9e7e680350844ba6ed2ddba7b0ef5beef"

func experimentalCUDASelected(backend string) bool {
	return Version == "v1.0.0" && backend == "cuda" && runtime.GOOS == "linux" && runtime.GOARCH == "amd64" &&
		os.Getenv("NODEXLM_EXPERIMENTAL_CUDA") == "1" && !nativeTraceBuild()
}

func pinnedRPCDigest(baseURL, backend string) (string, bool) {
	switch strings.TrimRight(baseURL, "/") {
	case publishedRPCBaseURL:
		return revision.Published[runtime.GOOS+"/"+runtime.GOARCH+"/"+backend], true
	case experimentalCUDABaseURL:
		if backend == "cuda" && runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
			return experimentalCUDADigest, true
		}
		return "", true
	default:
		return "", false
	}
}

func publishedRPCSupported(backend string) bool {
	return revision.Published[runtime.GOOS+"/"+runtime.GOARCH+"/"+backend] != ""
}

func fetchPublishedRPC(ctx context.Context, home, backend, baseURL string) (string, string, error) {
	digest, known := pinnedRPCDigest(baseURL, backend)
	if !known || digest == "" {
		return "", "", errors.New("no compiled-in digest for this RPC runtime")
	}
	client := &http.Client{Timeout: 5 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" || req.URL.User != nil || req.URL.Port() != "" || len(via) > 8 {
			return errors.New("unsafe RPC runtime redirect")
		}
		switch req.URL.Hostname() {
		case "github.com", "release-assets.githubusercontent.com", "objects.githubusercontent.com":
			return nil
		default:
			return errors.New("RPC runtime redirect left the release service")
		}
	}}
	if mirror := os.Getenv("NODEXLM_RPC_MIRROR_URL"); mirror != "" && baseURL == publishedRPCBaseURL {
		u, err := url.Parse(mirror)
		if err != nil || safedownload.ValidateURL(u) != nil || u.RawQuery != "" || u.ForceQuery || u.RawPath != "" {
			return "", "", errors.New("invalid RPC mirror HTTPS base URL")
		}
		baseURL = strings.TrimRight(u.String(), "/") + "/" + revision.RPCRelease
		client = safedownload.Client()
		client.CheckRedirect = func(*http.Request, []*http.Request) error {
			return errors.New("RPC mirror redirects are disabled")
		}
	}
	defer client.CloseIdleConnections()
	return installPinnedRPC(ctx, home, backend, baseURL, digest, client)
}

func installPinnedRPC(ctx context.Context, home, backend, baseURL, expected string, client *http.Client) (string, string, error) {
	name := fmt.Sprintf("nodexlm-rpc_%s_%s_%s_%s.tar.gz", Version, runtime.GOOS, runtime.GOARCH, backend)
	dest := distributedDir(home, backend)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return "", "", err
	}
	stage, err := os.MkdirTemp(filepath.Dir(dest), ".rpc-download-")
	if err != nil {
		return "", "", err
	}
	defer os.RemoveAll(stage)

	// Stream the large archive to disk instead of buffering it in Go's heap.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(baseURL, "/")+"/"+name, nil)
	if err != nil {
		return "", "", err
	}
	response, err := client.Do(req)
	if err != nil {
		return "", "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", "", fmt.Errorf("RPC runtime archive HTTP %d", response.StatusCode)
	}
	if response.ContentLength > maxPublishedArchive {
		return "", "", errors.New("RPC runtime archive exceeds size limit")
	}
	file, err := os.CreateTemp(stage, "runtime-")
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, maxPublishedArchive+1))
	if err != nil {
		return "", "", err
	}
	if n > maxPublishedArchive {
		return "", "", errors.New("RPC runtime archive exceeds size limit")
	}
	actual := hex.EncodeToString(hash.Sum(nil))
	if actual != expected {
		return "", "", errors.New("RPC runtime archive SHA-256 mismatch")
	}
	if _, err := file.Seek(0, 0); err != nil {
		return "", "", err
	}
	payload := filepath.Join(stage, "payload")
	if err := os.Mkdir(payload, 0700); err != nil {
		return "", "", err
	}
	if err := extractTar(file, payload); err != nil {
		return "", "", err
	}
	if executable(payload, "llama-server") == "" ||
		(executable(payload, "ggml-rpc-server") == "" && executable(payload, "rpc-server") == "") {
		return "", "", errors.New("verified RPC runtime archive has no matching server pair")
	}
	if err := sealRuntimeCache(payload); err != nil {
		return "", "", err
	}
	if err := os.Rename(payload, dest); err != nil {
		if server, rpc, existingErr := installedDistributed(home, backend); existingErr == nil {
			return server, rpc, nil
		}
		return "", "", err
	}
	return installedDistributed(home, backend)
}
