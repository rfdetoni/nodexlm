package local

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/safedownload"
)

const ollamaModelID = "nodexlm:latest"

type ollamaImport struct {
	file    *os.File
	size    int64
	digest  string
	dir     string
	release func()
}

// The cache is private and content-addressed. Only one managed Ollama
// process may operate on a given model store at a time.
func prepareOllamaImport(ctx context.Context, path string) (*ollamaImport, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_ = file.Close()
		}
	}()
	before, err := file.Stat()
	if err != nil || !before.Mode().IsRegular() || before.Size() <= 0 {
		return nil, errors.New("invalid Ollama GGUF input")
	}
	hash := sha256.New()
	buffer := make([]byte, 128<<10)
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		n, readErr := file.Read(buffer)
		total += int64(n)
		if total > before.Size() {
			return nil, errors.New("GGUF changed during hashing")
		}
		_, _ = hash.Write(buffer[:n])
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return nil, readErr
		}
	}
	after, err := file.Stat()
	if err != nil || total != before.Size() || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("GGUF changed during hashing")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, err
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	dir := filepath.Join(config.DefaultDir(), "runtimes", "ollama", "models-by-sha256", digest)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	release, err := safedownload.LockTransfer(dir + ".lock")
	if err != nil {
		return nil, err
	}
	ok = true
	return &ollamaImport{file: file, size: total, digest: "sha256:" + digest, dir: dir, release: release}, nil
}

func ollamaRequest(ctx context.Context, e *Engine, method, path string, body io.Reader, length int64, contentType string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, e.BackendURL+path, body)
	if err != nil {
		return 0, nil, err
	}
	if length >= 0 {
		req.ContentLength = length
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := e.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err == nil && len(raw) > 256<<10 {
		err = errors.New("Ollama import response exceeds limit")
	}
	return resp.StatusCode, raw, err
}

func ollamaJSON(ctx context.Context, e *Engine, path string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	status, response, err := ollamaRequest(ctx, e, http.MethodPost, path, bytes.NewReader(raw), int64(len(raw)), "application/json")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("Ollama %s HTTP %d", path, status)
	}
	return response, nil
}

// No pull or remote model name is used. Stream the local file only if the
// exact digest is missing, then construct a local model and warm it up.
func (i *ollamaImport) load(ctx context.Context, e *Engine, nctx, threads int) error {
	path := "/api/blobs/" + i.digest
	status, _, err := ollamaRequest(ctx, e, http.MethodHead, path, nil, 0, "")
	if err != nil {
		return err
	}
	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		free, err := safedownload.FreeBytes(i.dir)
		if err != nil || free < uint64(i.size)+(512<<20) {
			return errors.New("insufficient disk for Ollama local GGUF import")
		}
		status, _, err = ollamaRequest(ctx, e, http.MethodPost, path, i.file, i.size, "application/octet-stream")
		if err != nil {
			return err
		}
		if status != http.StatusCreated && status != http.StatusOK {
			return fmt.Errorf("Ollama blob import HTTP %d", status)
		}
	default:
		return fmt.Errorf("Ollama blob lookup HTTP %d", status)
	}
	options := map[string]int{"num_ctx": nctx, "num_thread": threads, "num_gpu": 0}
	created, err := ollamaJSON(ctx, e, "/api/create", map[string]any{
		"model": ollamaModelID, "stream": false,
		"files": map[string]string{"model.gguf": i.digest}, "parameters": options,
	})
	if err != nil {
		return err
	}
	var result struct {
		Status string `json:"status"`
		Error  string `json:"error"`
	}
	if json.Unmarshal(created, &result) != nil || result.Status != "success" || result.Error != "" {
		return errors.New("Ollama did not confirm local model creation")
	}
	if err := e.CheckModel(ctx, ollamaModelID); err != nil {
		return err
	}
	warm, err := ollamaJSON(ctx, e, "/api/generate", map[string]any{
		"model": ollamaModelID, "stream": false, "keep_alive": -1, "options": options,
	})
	if err != nil {
		return err
	}
	var ready struct {
		Done  bool   `json:"done"`
		Error string `json:"error"`
	}
	if json.Unmarshal(warm, &ready) != nil || !ready.Done || ready.Error != "" {
		return errors.New("Ollama model warmup failed")
	}
	return nil
}

func ollamaEnvironment(base []string, overrides []string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	for _, item := range base {
		if !strings.HasPrefix(item, "OLLAMA_") && !strings.HasPrefix(item, "CUDA_VISIBLE_DEVICES=") &&
			!strings.HasPrefix(item, "HIP_VISIBLE_DEVICES=") && !strings.HasPrefix(item, "ROCR_VISIBLE_DEVICES=") {
			out = append(out, item)
		}
	}
	return append(out, overrides...)
}
