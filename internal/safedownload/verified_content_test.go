package safedownload

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestRememberPinnedGGUFWithoutTransferMetadata(t *testing.T) {
	t.Setenv("NODEXLM_MODEL_P2P", "1")
	root := t.TempDir()
	ctx := WithContentCache(context.Background(), root)
	body := []byte("GGUF verified PLE fixture")
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	stage := filepath.Join(root, ".dependency.part")
	path := filepath.Join(root, "dependency.gguf")
	if err := os.WriteFile(stage, body, 0600); err != nil {
		t.Fatal(err)
	}
	verified, err := os.Lstat(stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(stage, path); err != nil {
		t.Fatal(err)
	}
	RememberVerifiedGGUF(ctx, path, digest, verified)
	file, err := OpenVerifiedContent(ctx, root, digest)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(got) != string(body) {
		t.Fatalf("wrong content: %q, %v", got, err)
	}
	if err := os.WriteFile(path, []byte("GGUF tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if file, err := OpenVerifiedContent(ctx, root, digest); err == nil {
		file.Close()
		t.Fatal("tampered registered content accepted")
	}
}

func TestRememberPinnedGGUFRejectsChangedIdentity(t *testing.T) {
	t.Setenv("NODEXLM_MODEL_P2P", "1")
	root := t.TempDir()
	ctx := WithContentCache(context.Background(), root)
	path := filepath.Join(root, "dependency.gguf")
	body := []byte("GGUF verified PLE fixture")
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	verified, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("GGUF replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	RememberVerifiedGGUF(ctx, path, digest, verified)
	if _, err := os.Stat(filepath.Join(root, ".nodexlm-content-index", digest)); !os.IsNotExist(err) {
		t.Fatalf("unverified identity indexed: %v", err)
	}
}
