package local

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func goodKittStatus() KittStatus {
	return KittStatus{Provider: BackendKitt, State: "ready", LoadedModel: "demo", Backend: "cpu", ContextWindow: 2048, BuildInfo: BackendKitt + " " + KittVersion, BuildRevision: KittRevision}
}
func TestKittReadinessPinAndAlias(t *testing.T) {
	var mu sync.Mutex
	status := goodKittStatus()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/props" || r.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		_ = json.NewEncoder(w).Encode(status)
	}))
	defer server.Close()
	engine, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	engine.APIKey = "secret"
	engine.KittExpectedAlias = "demo"
	engine.KittExpectedBackend = "cpu"
	engine.KittExpectedContext = 2048
	if !nativeHealthReady(context.Background(), engine, "/props", BackendKitt) {
		t.Fatal("expected readiness")
	}
	for _, mutate := range []func(*KittStatus){func(s *KittStatus) { s.State = "loading" }, func(s *KittStatus) { s.LoadedModel = "other" }, func(s *KittStatus) { s.BuildRevision = "other" }, func(s *KittStatus) { s.BuildInfo = "other" }, func(s *KittStatus) { s.ContextWindow = 1024 }, func(s *KittStatus) { s.Backend = "cuda" }} {
		mu.Lock()
		status = goodKittStatus()
		mutate(&status)
		mu.Unlock()
		if nativeHealthReady(context.Background(), engine, "/props", BackendKitt) {
			t.Fatal("accepted invalid status")
		}
	}
}
func TestKittLaunchScopedRPCAndCredential(t *testing.T) {
	t.Setenv("NODEXLM_KITT_BIN", "")
	m := Managed{Backend: BackendKitt, Alias: "demo", ModelPath: "/model/demo.gguf"}
	spec, err := m.kittLaunch(8080, 2048, 4, "auto", GGUFInfo{})
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(spec.Args, " ")
	if !strings.Contains(argv, "--addr 127.0.0.1:8080") || !strings.Contains(argv, "--alias demo") || spec.ReadyPath != "/props" || len(spec.APIKey) < 32 || strings.Contains(argv, spec.APIKey) {
		t.Fatalf("unsafe launch %+v", spec.Args)
	}
	m.RPCServers = []string{"127.0.0.1:43210"}
	m.KittComputeBackend = "cuda"
	if _, err = m.kittLaunch(8080, 2048, 4, "all", GGUFInfo{}); err == nil {
		t.Fatal("RPC without key accepted")
	}
	m.KittRPCKey = "private-secret"
	spec, err = m.kittLaunch(8080, 2048, 4, "all", GGUFInfo{})
	if err != nil {
		t.Fatal(err)
	}
	argv = strings.Join(spec.Args, " ")
	if !strings.Contains(argv, "--rpc 127.0.0.1:43210") || strings.Contains(argv, m.KittRPCKey) {
		t.Fatal("incorrect RPC launch")
	}
	m.RPCServers = []string{"192.0.2.1:43210"}
	if _, err = m.kittLaunch(8080, 2048, 4, "all", GGUFInfo{}); err == nil {
		t.Fatal("public RPC accepted")
	}
}
func TestKittReadyRejectsNonLoaded(t *testing.T) {
	res := &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"state":"loading"}`))}
	if backendIsReady(BackendKitt, res) {
		t.Fatal("liveness not readiness")
	}
}
func TestKittAutoContextUsesNativePlanner(t *testing.T) {
	m := Managed{Backend: BackendKitt, Alias: "demo", ModelPath: "/model/demo.gguf", KittComputeBackend: "cpu"}
	spec, err := m.kittLaunch(8080, 0, 4, "0", GGUFInfo{})
	if err != nil || !strings.Contains(strings.Join(spec.Args, " "), "--ctx auto") {
		t.Fatalf("native auto ctx: %v %v", spec.Args, err)
	}
	m.KittComputeBackend = "cuda"
	m.RPCServers = []string{"127.0.0.1:43210"}
	m.KittRPCKey = strings.Repeat("a", 64)
	if _, err = m.kittLaunch(8080, 0, 4, "all", GGUFInfo{}); err == nil {
		t.Fatal("unqualified distributed auto context accepted")
	}
}

func TestKittDenseCPUQ8CacheLaunch(t *testing.T) {
	m := Managed{Backend: BackendKitt, ModelPath: "/model/demo.gguf", KittComputeBackend: "cpu", KVCacheType: "q8_0"}
	spec, err := m.kittLaunch(8080, 2048, 4, "0", GGUFInfo{Architecture: "qwen2"})
	if err != nil || !strings.Contains(strings.Join(spec.Args, " "), "--cpu-kv q8 --kv f16") {
		t.Fatalf("dense CPU Q8 not selected: %v %v", spec.Args, err)
	}
	if _, err = m.kittLaunch(8080, 2048, 4, "0", GGUFInfo{Architecture: "qwen3moe", IsMoE: true}); err == nil {
		t.Fatal("unqualified CPU Q8 accepted")
	}
}
