package llamaruntime

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPythonRuntimePins(t *testing.T) {
	for _, id := range []string{"mlx-lm", "vllm"} {
		p, ok := pythonRuntimeArtifact(id, "darwin", "arm64")
		if !ok || len(p.digest) != 64 || p.disk == 0 || p.version == "" {
			t.Fatalf("missing reviewed root for %s", id)
		}
		for _, platform := range []string{"android", "linux", "windows"} {
			if _, ok := pythonRuntimeArtifact(id, platform, "arm64"); ok {
				t.Fatalf("unreviewed platform admitted: %s", platform)
			}
		}
	}
}

func TestPythonWheelLockRejectsCorruptionAndNonWheels(t *testing.T) {
	dir := t.TempDir()
	root := "root-1.0-py3-none-any.whl"
	dep := "dep-2.0-py3-none-any.whl"
	for _, name := range []string{root, dep} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(root)))
	lock, err := wheelLock(context.Background(), dir, root, digest, 1024)
	if err != nil || !strings.Contains(lock, "./"+root+" --hash=sha256:"+digest) || strings.Count(lock, "--hash=sha256:") != 2 {
		t.Fatalf("invalid lock: %q %v", lock, err)
	}
	if _, err := wheelLock(context.Background(), dir, root, strings.Repeat("0", 64), 1024); err == nil {
		t.Fatal("corrupt root wheel accepted")
	}
	if _, err := wheelLock(context.Background(), dir, root, digest, 1); err == nil {
		t.Fatal("oversized inventory accepted")
	}
	if err := os.WriteFile(filepath.Join(dir, "source.tar.gz"), []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := wheelLock(context.Background(), dir, root, digest, 1024); err == nil {
		t.Fatal("source distribution accepted")
	}
}

func TestLinuxCUDAWheelPins(t *testing.T) {
	for _, id := range []string{"vllm", "sglang"} {
		p, ok := pythonRuntimeArtifact(id, "linux", "amd64")
		if !ok || len(p.digest) != 64 || p.disk < 24<<30 {
			t.Fatalf("missing Linux CUDA candidate for %s", id)
		}
		if _, ok := pythonRuntimeArtifact(id, "windows", "amd64"); ok {
			t.Fatal("Linux wheel accepted on Windows")
		}
	}
}
