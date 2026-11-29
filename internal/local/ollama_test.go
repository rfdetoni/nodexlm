package local

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestManagedOllamaRequiresOptInAndNoRPC(t *testing.T) {
	t.Setenv("NODEXLM_EXPERIMENTAL_OLLAMA", "")
	m := &Managed{Backend: BackendOllama, ModelPath: "model.gguf"}
	if _, err := m.backendLaunch(12345, 2048, 2, "0", GGUFInfo{}); err == nil {
		t.Fatal("unauthenticated local runtime enabled without opt-in")
	}
	t.Setenv("NODEXLM_EXPERIMENTAL_OLLAMA", "1")
	launch, err := m.backendLaunch(12345, 2048, 2, "0", GGUFInfo{})
	if err != nil || launch.Binary != "" || launch.ReadyPath != "/api/version" || !reflect.DeepEqual(launch.Args, []string{"serve"}) {
		t.Fatalf("unexpected Ollama launch: %+v %v", launch, err)
	}
	if !strings.Contains(strings.Join(launch.Env, "\n"), "OLLAMA_HOST=127.0.0.1:12345") {
		t.Fatal("missing loopback bind")
	}
	if _, err := m.backendLaunch(12345, 2048, 2, "all", GGUFInfo{}); err == nil {
		t.Fatal("unverified GPU mode accepted")
	}
	m.RPCServers = []string{"127.0.0.1:4567"}
	if _, err := m.backendLaunch(12345, 2048, 2, "0", GGUFInfo{}); err == nil {
		t.Fatal("Ollama admitted to incompatible tensor RPC")
	}
	req := protocol.ChatRequest{Model: "other"}
	m.normalizeModel(&req)
	if req.Model != ollamaModelID {
		t.Fatal("managed model routing did not use isolated model")
	}
}

func TestOllamaImportReusesExistingBlobAndWarmsUp(t *testing.T) {
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/api/blobs/sha256:test":
			if r.Method != http.MethodHead {
				t.Error("cached weight uploaded again")
			}
			w.WriteHeader(http.StatusOK)
		case "/api/create":
			var payload map[string]any
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			files, _ := payload["files"].(map[string]any)
			if payload["from"] != nil || payload["model"] != ollamaModelID || files["model.gguf"] != "sha256:test" {
				t.Errorf("unsafe import payload: %v", payload)
			}
			_, _ = io.WriteString(w, `{"status":"success"}`)
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"nodexlm:latest"}]}`)
		case "/api/generate":
			_, _ = io.WriteString(w, `{"done":true}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	e, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	i := &ollamaImport{digest: "sha256:test", dir: t.TempDir(), size: 4}
	if err := i.load(context.Background(), e, 2048, 2); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 4 || requests[3] != "POST /api/generate" {
		t.Fatalf("unexpected readiness sequence: %v", requests)
	}
}

func TestOllamaImportStreamsMissingBlob(t *testing.T) {
	path := filepath.Join(t.TempDir(), "model.gguf")
	if err := os.WriteFile(path, []byte("test"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	var posted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/blobs/sha256:test":
			if r.Method == http.MethodHead {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			posted.Store(true)
			body, err := io.ReadAll(r.Body)
			if err != nil || string(body) != "test" || r.ContentLength != 4 {
				t.Errorf("unexpected upload: %q %v", body, err)
			}
			w.WriteHeader(http.StatusCreated)
		case "/api/create":
			_, _ = io.WriteString(w, `{"status":"success"}`)
		case "/v1/models":
			_, _ = io.WriteString(w, `{"data":[{"id":"nodexlm:latest"}]}`)
		case "/api/generate":
			_, _ = io.WriteString(w, `{"done":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	e, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	i := &ollamaImport{file: file, digest: "sha256:test", dir: filepath.Dir(path), size: 4}
	if err := i.load(context.Background(), e, 2048, 2); err == nil {
		t.Fatal("failed native warmup admitted")
	}
	if !posted.Load() {
		t.Fatal("missing blob was not uploaded")
	}
}
