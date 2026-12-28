package kittruntime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/rfdetoni/nodexlm/internal/netclient"
)

func TestEnsureModelExactIdentity(t *testing.T) {
	data := []byte("GGUF fake checkpoint")
	hash := sha256.Sum256(data)
	digest := hex.EncodeToString(hash[:])
	requests := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/nodes/kitt/model/"+digest || r.Header.Get("Authorization") != "Bearer token" || r.Header.Get("X-Nodex-Node") != "guest" {
			t.Error("bad request identity")
			http.Error(w, "bad identity", 400)
			return
		}
		w.Header().Set("ETag", "\""+digest+"\"")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Write(data)
	}))
	defer srv.Close()
	c := &netclient.Client{Base: srv.URL, Token: "token", NodeID: "guest", HTTP: srv.Client()}
	home := t.TempDir()
	path, err := EnsureModel(context.Background(), c, home, digest, int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(data) {
		t.Fatalf("checkpoint mismatch: %v", err)
	}
	if _, err = EnsureModel(context.Background(), c, home, digest, int64(len(data))); err != nil || requests != 1 {
		t.Fatalf("cache: %d %v", requests, err)
	}
	if err = os.WriteFile(path, []byte("GGUF fake checkpoinx"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = EnsureModel(context.Background(), c, home, digest, int64(len(data))); err == nil {
		t.Fatal("corrupt model accepted")
	}
}
func TestEnsureModelRejectsBadTransfer(t *testing.T) {
	data := []byte("GGUF fake checkpoint")
	hash := sha256.Sum256(data)
	digest := hex.EncodeToString(hash[:])
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", "\""+digest+"\"")
		w.Header().Set("Content-Length", fmt.Sprint(len(data)))
		w.Write([]byte("GGUF fake checkpoinx"))
	}))
	defer srv.Close()
	c := &netclient.Client{Base: srv.URL, Token: "token", NodeID: "guest", HTTP: srv.Client()}
	home := t.TempDir()
	if _, err := EnsureModel(context.Background(), c, home, digest, int64(len(data))); err == nil {
		t.Fatal("corrupt transfer accepted")
	}
	files, err := os.ReadDir(filepath.Join(home, "runtimes", Engine, "models"))
	if err != nil || len(files) != 1 || files[0].Name() != digest+".gguf.lock" {
		t.Fatalf("unexpected staged model %v %v", files, err)
	}
}
