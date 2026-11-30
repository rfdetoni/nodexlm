// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package llamaruntime

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
)

func testRPCArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tarWriter := tar.NewWriter(gz)
	for _, name := range []string{"bin/llama-server", "bin/ggml-rpc-server"} {
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		contents := []byte("#!/bin/sh\necho ok\n")
		if err := tarWriter.WriteHeader(&tar.Header{Name: name, Mode: 0755, Size: int64(len(contents)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tarWriter.Write(contents); err != nil {
			t.Fatal(err)
		}
	}
	if err := tarWriter.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPublishedRPCVerifiedInstall(t *testing.T) {
	archive := testRPCArchive(t)
	digest := sha256.Sum256(archive)
	name := fmt.Sprintf("nodexlm-rpc_%s_%s_%s_cpu.tar.gz", Version, runtime.GOOS, runtime.GOARCH)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + name:
			w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	home := t.TempDir()
	srv, rpc, err := installPinnedRPC(context.Background(), home, "cpu", server.URL, hex.EncodeToString(digest[:]), server.Client())
	if err != nil {
		t.Fatal(err)
	}
	if srv == "" || rpc == "" {
		t.Fatalf("missing binaries: %q %q", srv, rpc)
	}
	if _, _, err := installedDistributed(home, "cpu"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv, []byte("tampered"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := installedDistributed(home, "cpu"); err == nil {
		t.Fatal("tampered published cache accepted")
	}
}

func TestPublishedRPCTamperRejected(t *testing.T) {
	archive := testRPCArchive(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(archive)
	}))
	defer server.Close()
	if _, _, err := installPinnedRPC(context.Background(), t.TempDir(), "cpu", server.URL, fmt.Sprintf("%064x", 1), server.Client()); err == nil {
		t.Fatal("accepted corrupted runtime")
	}
}
