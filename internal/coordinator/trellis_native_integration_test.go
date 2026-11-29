package coordinator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

// Real pinned desktop binaries through the actual authenticated Host mesh.
// One profile exercises the Android candidate policy, not Android hardware.
func TestTrellisNativeAuthenticatedCluster(t *testing.T) {
	worker := os.Getenv("NODEXLM_TRELLIS_TEST_WORKER")
	if worker == "" {
		t.Skip("Trellis candidate executable not supplied")
	}
	if !filepath.IsAbs(worker) {
		t.Fatal("candidate executable path must be absolute")
	}
	t.Setenv("NODEXLM_RPC_COMPRESSION", "auto")
	t.Setenv("NODEXLM_EXPERIMENTAL_TRELLIS_ANDROID", "1")
	t.Setenv("NODEXLM_EXPERIMENTAL_TRELLIS_GPU", "1")
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	build := strings.Repeat("a", 40)
	s.RequireBuild(build, "test")
	host := httptest.NewUnstartedServer(s.Handler())
	host.EnableHTTP2 = true
	host.StartTLS()
	defer host.Close()
	pin := sha256.Sum256(host.TLS.Certificates[0].Certificate[0])
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	type guest struct {
		profile protocol.Device
		cred    protocol.Credential
		client  *netclient.Client
		native  string
	}
	heartbeat := func(g *guest, engine string) {
		t.Helper()
		var directive protocol.UpdateDirective
		if _, err := g.client.Request(ctx, http.MethodPost, "/v1/nodes/heartbeat", g.profile, &directive); err != nil {
			t.Fatal(err)
		}
		if directive.UpdateRequired || directive.Runtime == nil {
			t.Fatal("missing compatible signed policy")
		}
		if err := protocol.VerifyRuntimePolicy(*directive.Runtime, g.cred, time.Now()); err != nil {
			t.Fatal(err)
		}
		p := directive.Runtime.Policy
		if p.Engine != engine || engine == "trellis" && (p.SourceCommit != llamaruntime.TrellisSourceCommit || p.RPCPatch != 3) {
			t.Fatalf("unexpected policy: %+v", p)
		}
		if g.profile.Platform == "android" && p.ExperimentalGPU {
			t.Fatal("Android CPU candidate must not receive GPU authorization")
		}
	}
	major, minor := llamaruntime.RPCProtocolVersion()
	stock := protocol.RuntimeCapability{
		Engine: "ggml-rpc-cpu", Installed: true, RPCDevices: []string{"cpu"},
		RPCSourceCommit: llamaruntime.SourceCommit, RPCProtocolMajor: int(major),
		RPCProtocolMinor: int(minor), RPCProtocolPatch: int(llamaruntime.RPCProtocolPatch()),
	}
	guests := []guest{
		{profile: protocol.Device{Name: "desktop-native", Platform: "linux", Architecture: "amd64"}},
		{profile: protocol.Device{Name: "android-policy-simulated", Platform: "android", Architecture: "arm64-v8a"}},
	}
	for i := range guests {
		g := &guests[i]
		g.profile.BuildCommit = build
		g.profile.CPUCount = 2
		g.profile.RAMBytes, g.profile.AvailableRAMBytes = 4<<30, 3<<30
		g.profile.Runtime = stock
		g.profile.Runtime.TrellisAndroidCandidate = g.profile.Platform == "android"
		joined := call(t, s.Handler(), http.MethodPost, "/v1/nodes/enroll", joinSecret, "",
			protocol.Enrollment{Device: g.profile})
		if joined.Code != http.StatusCreated {
			t.Fatalf("enroll: %d %s", joined.Code, joined.Body.String())
		}
		if err := json.Unmarshal(joined.Body.Bytes(), &g.cred); err != nil {
			t.Fatal(err)
		}
		g.client, err = netclient.New(host.URL, g.cred.Token, g.cred.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		if err := g.client.UsePinnedCertificate(hex.EncodeToString(pin[:])); err != nil {
			t.Fatal(err)
		}
		heartbeat(g, "llama.cpp")
	}
	if count := s.SetTrellisRPC(true); count != len(guests) {
		t.Fatalf("eligible Guests: %d", count)
	}
	for i := range guests {
		g := &guests[i]
		heartbeat(g, "trellis")
		// Old stock workers cannot establish a relay under the new policy.
		if err := rpcmesh.Connect(ctx, g.client, "127.0.0.1:1"); !errors.Is(err, rpcmesh.ErrTunnelCapacity) {
			t.Fatalf("stock ABI was not rejected: %v", err)
		}
		g.native = startTrellisTestWorker(t, ctx, worker)
		g.profile.Runtime.RPCSourceCommit = llamaruntime.TrellisSourceCommit
		g.profile.Runtime.RPCProtocolMajor = 10
		g.profile.Runtime.RPCProtocolMinor = 0
		g.profile.Runtime.RPCProtocolPatch = 3
		heartbeat(g, "trellis")
		go func() { _ = rpcmesh.RunAttachedGuest(ctx, g.client, g.native, 2) }()
	}
	var endpoints []string
	for len(endpoints) != len(guests) {
		endpoints = endpoints[:0]
		ready := s.RPCIdleNodes()
		for _, g := range guests {
			if endpoint := ready[g.cred.NodeID]; endpoint != "" {
				endpoints = append(endpoints, endpoint)
			}
		}
		if len(endpoints) == len(guests) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("both authenticated native Trellis Guests did not become ready")
		case <-time.After(20 * time.Millisecond):
		}
	}
	// Run the six-format tensor and numerical graph checks through the two
	// authenticated loopback relays rather than directly against native ports.
	selftest := filepath.Join(filepath.Dir(worker), "nodexlm-trellis-rpc-tensors")
	cmd := exec.CommandContext(ctx, selftest, endpoints...)
	cmd.Env = llamaruntime.NativeEnvironment(selftest)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("native Trellis graph via authenticated mesh: %v", err)
	}
	for _, g := range guests {
		stats := s.RPCStats()[g.cred.NodeID]
		if stats.FramedNativeToGuest == 0 || stats.FramedNativeFromGuest == 0 ||
			stats.FramedWireToGuest >= stats.FramedNativeToGuest {
			t.Fatalf("Trellis negotiated compression not demonstrated: %+v", stats)
		}
	}
	if model := os.Getenv("NODEXLM_TRELLIS_TEST_MODEL"); model != "" {
		server := filepath.Join(filepath.Dir(worker), "llama-server")
		testTrellisParallelModel(t, ctx, server, model, endpoints)
	}
	s.SetTrellisRPC(false)
	if len(s.RPCNodes()) != 0 {
		t.Fatal("Trellis relays survived stock policy restoration")
	}
	for i := range guests {
		g := &guests[i]
		heartbeat(g, "llama.cpp")
		if err := rpcmesh.Connect(ctx, g.client, g.native); !errors.Is(err, rpcmesh.ErrTunnelCapacity) {
			t.Fatalf("Trellis ABI was accepted under stock policy: %v", err)
		}
	}
	t.Log("six quantized graph formats matched through two authenticated CPU workers; Android policy simulated")
}

func startTrellisTestWorker(t *testing.T, ctx context.Context, worker string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	endpoint := ln.Addr().String()
	_, port, err := net.SplitHostPort(endpoint)
	_ = ln.Close()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, worker, "--host", "127.0.0.1", "--port", port, "--device", "CPU", "--threads", "2")
	cmd.Env = llamaruntime.NativeEnvironment(worker)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	for {
		conn, err := net.DialTimeout("tcp", endpoint, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return endpoint
		}
		select {
		case <-ctx.Done():
			t.Fatal("native worker did not open its loopback port")
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func testTrellisParallelModel(t *testing.T, ctx context.Context, server, model string, endpoints []string) {
	t.Helper()
	// A real model load exercises the patched loader rather than only the
	// native tensor transport. Both mmap and buffered paths must complete.
	for _, mode := range []string{"mmap", "none"} {
		t.Run(mode, func(t *testing.T) {
			runCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
			defer cancel()
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := ln.Addr().String()
			_, port, err := net.SplitHostPort(address)
			_ = ln.Close()
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			// The pinned Trellis fork maps native LLAMA_LOG_INFO to trace
			// (level 4), not the server's default info level 3.
			cmd := exec.CommandContext(runCtx, server, "--log-verbosity", "4", "--host", "127.0.0.1", "--port", port,
				"--model", model, "--rpc", strings.Join(endpoints, ","), "--gpu-layers", "all",
				"--split-mode", "layer", "--tensor-split", "1,1", "--load-mode", mode,
				"--ctx-size", "256", "--threads", "2", "--parallel", "1", "--no-webui")
			t.Setenv("NODEXLM_TRELLIS_PARALLEL_RPC_UPLOAD", "1")
			cmd.Env = llamaruntime.NativeEnvironment(server)
			cmd.Stdout, cmd.Stderr = &output, &output
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Timeout: 2 * time.Second}
			defer client.CloseIdleConnections()
			loaded := false
			for !loaded && runCtx.Err() == nil {
				response, err := client.Get("http://" + address + "/health")
				if err == nil {
					loaded = response.StatusCode == http.StatusOK
					response.Body.Close()
				}
				if !loaded {
					select {
					case <-runCtx.Done():
					case <-time.After(100 * time.Millisecond):
					}
				}
			}
			var generated bool
			if loaded {
				response, err := client.Post("http://"+address+"/completion", "application/json",
					strings.NewReader(`{"prompt":"Once upon a time","n_predict":4,"temperature":0,"seed":1}`))
				if err == nil {
					var result struct {
						Content string `json:"content"`
					}
					generated = response.StatusCode == http.StatusOK &&
						json.NewDecoder(response.Body).Decode(&result) == nil && result.Content != ""
					response.Body.Close()
				}
			}
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			log := output.String()
			if !loaded || !generated || !strings.Contains(log, "Trellis parallel RPC workers=2 peak_concurrent_tensor_calls=2") {
				t.Fatalf("parallel Trellis load/inference not proven (mode=%s loaded=%v generated=%v):\n%s", mode, loaded, generated, log)
			}
		})
	}
}
