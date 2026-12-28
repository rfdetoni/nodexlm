package dashboard

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/catalog"
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
)

// Invalidate performance samples on metadata or sampled content changes.
// This inexpensive fingerprint is independent of artifact integrity checks.
func (m *Manager) benchmarkSignature(s Settings, model string) string {
	path, err := modelPath(m.modelDir, model)
	if err != nil {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	names, err := catalog.ShardNames(filepath.Base(path))
	if err != nil {
		return ""
	}
	parts := sha256.New()
	var block [4096]byte
	for _, name := range names {
		if !sampleBenchmarkFile(filepath.Join(filepath.Dir(path), name), block[:], parts) {
			return ""
		}
	}
	if strings.Contains(strings.ToLower(model), "-nople") {
		ple := filepath.Join(m.modelDir, "Qwen3.8-Flash-Next-PLE-Q8_0.gguf")
		if _, err := os.Lstat(ple); !os.IsNotExist(err) && !sampleBenchmarkFile(ple, block[:], parts) {
			return ""
		}
	}
	if m.binary != "" && m.binary != "llama-server" {
		binary, err := exec.LookPath(m.binary)
		if err != nil {
			return ""
		}
		binary, err = filepath.EvalSymlinks(binary)
		if err != nil || !sampleBenchmarkFile(binary, block[:], parts) {
			return ""
		}
	}
	s.Model, s.Distributed, s.PlacementStrategy = "", false, ""
	if s.PrimaryNode == "auto" {
		s.PrimaryNode = ""
	}
	runtimeVersion, bundle := llamaruntime.Version, llamaruntime.BundledRPCRelease()
	if local.EffectiveBackend(s.Backend) == local.BackendKitt {
		runtimeVersion, bundle = local.KittVersion, local.KittRevision
	}
	value, err := json.Marshal(struct {
		Options  Settings `json:"options"`
		Bytes    int64    `json:"bytes"`
		Modified int64    `json:"modified"`
		Runtime  string   `json:"runtime"`
		Bundle   string   `json:"bundle"`
		Schema   int      `json:"schema"`

		Parts      []byte `json:"parts"`
		Trellis    string `json:"trellis"`
		TrellisRPC string `json:"trellis_rpc"`
	}{s, info.Size(), info.ModTime().UnixNano(), runtimeVersion, bundle, 7, parts.Sum(nil), llamaruntime.TrellisSourceCommit, llamaruntime.TrellisRPCRelease})
	if err != nil {
		return ""
	}
	sha := sha256.Sum256(value)
	return fmt.Sprintf("%x", sha[:])
}

func sampleBenchmarkFile(path string, block []byte, digest io.Writer) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	_, _ = fmt.Fprintf(digest, "%d:%d:", info.Size(), info.ModTime().UnixNano())
	tail := max(int64(0), info.Size()-int64(len(block)))
	for _, offset := range []int64{0, tail / 2, tail} {
		n := int(min(info.Size()-offset, int64(len(block))))
		if _, err := file.ReadAt(block[:n], offset); err != nil {
			return false
		}
		_, _ = digest.Write(block[:n])
		if tail == 0 {
			break
		}
	}
	return true
}

func benchmarkModel(key string) string {
	if strings.HasSuffix(key, "@bench-cluster") {
		return strings.TrimSuffix(key, "@bench-cluster")
	}
	if at := strings.LastIndex(key, "@"); at > 0 && len(key)-at-1 == 64 {
		return key[:at]
	}
	return key
}

func (m *Manager) loadBenchmarks() {
	file, err := os.Open(filepath.Join(m.dir, "benchmarks.json"))
	if err != nil {
		return
	}
	defer file.Close()
	const maxBenchmarkCacheBytes = 1 << 20
	body, err := io.ReadAll(io.LimitReader(file, maxBenchmarkCacheBytes+1))
	if err != nil || len(body) > maxBenchmarkCacheBytes {
		slog.Warn("Ignoring unreadable or oversized benchmark cache")
		return
	}
	var records []InferenceSample
	if err := json.Unmarshal(body, &records); err != nil {
		slog.Warn("Ignoring invalid benchmark cache", "error", err)
		return
	}
	now := time.Now()
	for _, sample := range records {
		if len(m.samples) >= 32 {
			break
		}
		if sample.Kind != "benchmark" || sample.TokensPerSecond <= 0 ||
			sample.MeasuredAt.After(now) || now.Sub(sample.MeasuredAt) >= 24*time.Hour ||
			sample.Fingerprint == "" ||
			sample.Fingerprint != m.benchmarkSignature(m.settings, benchmarkModel(sample.Model)) {
			continue
		}
		m.samples[sample.Model] = sample
	}
}

// Requires m.mu. Only controlled, validated benchmarks are persisted;
// conversational contents and live telemetry are never written to disk.
func (m *Manager) persistBenchmarksLocked() error {
	records := make([]InferenceSample, 0, len(m.samples))
	now := time.Now()
	for _, sample := range m.samples {
		if sample.Kind == "benchmark" && sample.Fingerprint != "" &&
			!sample.MeasuredAt.After(now) && now.Sub(sample.MeasuredAt) < 24*time.Hour {
			records = append(records, sample)
		}
	}
	body, err := json.Marshal(records)
	if err != nil {
		return err
	}
	return writePrivate(filepath.Join(m.dir, "benchmarks.json"), body)
}
