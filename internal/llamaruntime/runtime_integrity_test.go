package llamaruntime

import (
	"os"
	"path/filepath"
	"testing"
)

func integrityFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "server"), []byte("runtime"), 0700); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestRuntimeCacheIntegrity(t *testing.T) {
	for _, action := range []string{"modified", "added", "removed"} {
		t.Run(action, func(t *testing.T) {
			root := integrityFixture(t)
			if verifyRuntimeCache(root) == nil {
				t.Fatal("unsealed cache accepted")
			}
			if err := sealRuntimeCache(root); err != nil {
				t.Fatal(err)
			}
			if err := verifyRuntimeCache(root); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "bin", "server")
			var err error
			switch action {
			case "modified":
				err = os.WriteFile(path, []byte("changed"), 0700)
			case "added":
				err = os.WriteFile(filepath.Join(root, "extra.so"), []byte("extra"), 0600)
			case "removed":
				err = os.Remove(path)
			}
			if err != nil {
				t.Fatal(err)
			}
			if verifyRuntimeCache(root) == nil {
				t.Fatal("changed cache accepted")
			}
		})
	}
}

func TestRuntimeCacheLibraryAliases(t *testing.T) {
	root := integrityFixture(t)
	alias := filepath.Join(root, "bin", "alias")
	if err := os.Symlink("server", alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if err := sealRuntimeCache(root); err != nil {
		t.Fatal(err)
	}
	if err := verifyRuntimeCache(root); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), alias); err != nil {
		t.Fatal(err)
	}
	if verifyRuntimeCache(root) == nil {
		t.Fatal("external alias accepted")
	}
}

func TestRuntimeCacheQuarantinePreservesFiles(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "runtime")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "binary"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := quarantineRuntimeCache(root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("cache not removed from active location")
	}
	entries, err := filepath.Glob(filepath.Join(parent, ".invalid-runtime-*", "runtime", "binary"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("missing retained file: %v %v", entries, err)
	}
	if data, err := os.ReadFile(entries[0]); err != nil || string(data) != "old" {
		t.Fatalf("retained file invalid: %q %v", data, err)
	}
}
