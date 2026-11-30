//go:build linux

package hardware

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestCgroupMemoryUsesParentHeadroomAndPrivateMountRoot(t *testing.T) {
	dir := t.TempDir()
	child := filepath.Join(dir, "job")
	if err := os.Mkdir(child, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{
		"memory.max": "1000", "memory.current": "950",
		"job/memory.max": "max", "job/memory.current": "100",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mount := fmt.Sprintf("72 20 0:31 /containers/host %s rw - cgroup2 cgroup rw\n", dir)
	for _, membership := range []string{"0::/containers/host/job\n", "0::/job\n"} {
		total, available := applyCgroupMemory(16000, 12000, membership, mount)
		if total != 1000 || available != 50 {
			t.Fatalf("%s total=%d available=%d", membership, total, available)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.current"), []byte("1005"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, available := applyCgroupMemory(16000, 12000, "0::/job", mount); available != 0 {
		t.Fatalf("over-limit memory wrapped to %d", available)
	}
}
