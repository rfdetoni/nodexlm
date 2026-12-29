// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/coordinator"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// This opt-in gate starts the actual pinned native CPU worker through the
// production Guest lifecycle, then executes a layer over the real TLS tunnel.
// It does not claim GPU/Android physical execution.
func TestRealKittCPUStageThroughGuestTLS(t *testing.T) {
	model, binaryPath := os.Getenv("NODEXLM_TEST_KITT_MODEL"), os.Getenv("NODEXLM_TEST_KITT_BIN")
	if model == "" || binaryPath == "" {
		t.Skip("set verified model and exact pinned native executable")
	}
	if !kittruntime.Supported() {
		t.Skip("desktop integration fixture")
	}
	meta, err := local.InspectGGUF(model)
	if err != nil || meta.Architecture != "qwen2" && meta.Architecture != "qwen3" || meta.EmbeddingLength == 0 {
		t.Fatalf("dense fixture: %v", err)
	}
	old := buildCommit
	buildCommit = strings.Repeat("a", 40)
	defer func() { buildCommit = old }()
	home := t.TempDir()
	install := filepath.Join(home, "runtimes", kittruntime.Engine, kittruntime.SourceCommit)
	if err = os.MkdirAll(install, 0700); err != nil {
		t.Fatal(err)
	}
	// Fixture uses the exact already-compiled release; exercise the ordinary
	// cached-runtime hash and version gate, not an unverified command override.
	native, err := os.ReadFile(binaryPath)
	if err != nil {
		t.Fatal(err)
	}
	name := kittruntime.Engine
	if strings.HasSuffix(binaryPath, ".exe") {
		name += ".exe"
	}
	if err = os.WriteFile(filepath.Join(install, name), native, 0700); err != nil {
		t.Fatal(err)
	}
	exeSHA := sha256.Sum256(native)
	if err = os.WriteFile(filepath.Join(install, "sha256"), []byte(hex.EncodeToString(exeSHA[:])), 0600); err != nil {
		t.Fatal(err)
	}
	admin, join := strings.Repeat("b", 40), strings.Repeat("c", 40)
	server, err := coordinator.New(admin, join)
	if err != nil {
		t.Fatal(err)
	}
	defer server.CloseRPC()
	server.RequireBuild(buildCommit, version)
	tls := httptest.NewUnstartedServer(server.LANHandler())
	tls.EnableHTTP2 = true
	tls.StartTLS()
	defer tls.Close()
	cert := sha256.Sum256(tls.TLS.Certificates[0].Certificate[0])
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	enrollment, err := netclient.New(tls.URL, join, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = enrollment.UsePinnedCertificate(hex.EncodeToString(cert[:])); err != nil {
		t.Fatal(err)
	}
	profile := protocol.Device{Name: "real CPU Guest", Platform: "linux", Architecture: "amd64", CPUCount: 4, RAMBytes: 4 << 30, AvailableRAMBytes: 3 << 30, BuildCommit: buildCommit, Runtime: protocol.RuntimeCapability{KittRPCDesktopCandidate: true, KittRPCCPUCandidate: true, KittBackend: "cpu"}}
	var credential protocol.Credential
	if _, err = enrollment.Request(ctx, http.MethodPost, "/v1/nodes/enroll", protocol.Enrollment{Device: profile}, &credential); err != nil {
		t.Fatal(err)
	}
	client, err := netclient.New(tls.URL, credential.Token, credential.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.UsePinnedCertificate(hex.EncodeToString(cert[:])); err != nil {
		t.Fatal(err)
	}
	var directive protocol.UpdateDirective
	if _, err = client.Request(ctx, http.MethodPost, "/v1/nodes/heartbeat", profile, &directive); err != nil {
		t.Fatal(err)
	}
	t.Setenv("NODEXLM_HOME", home)
	// Use a synthetic Host memory profile only to exercise the real planner,
	// native exporter and TLS artifact path; this is not a GPU benchmark.
	host := protocol.Device{ID: "host", GPUs: []protocol.GPUDevice{{Vendor: "nvidia", VRAMBytes: 8 << 30, FreeVRAMBytes: 8 << 30}}, Runtime: protocol.RuntimeCapability{KittBackend: "cuda"}}
	key, count, err := server.SetKittRPCPlanned(ctx, model, "f16", "speed", nil, 16, host)
	if err != nil || count != 1 {
		t.Fatalf("placement: %d %v", count, err)
	}
	if _, err = client.Request(ctx, http.MethodPost, "/v1/nodes/heartbeat", profile, &directive); err != nil {
		t.Fatal(err)
	}
	if err = verifyHostRuntimePolicy(credential, directive.Runtime); err != nil {
		t.Fatal(err)
	}
	policy := directive.Runtime.Policy
	st, err := os.Stat(model)
	if err != nil {
		t.Fatal(err)
	}
	if policy.KittStageOrigin == "" || policy.KittStageStart != 0 || policy.KittStageEnd != 1 || policy.KittModelSize >= st.Size() {
		t.Fatalf("expected a single compact signed CPU stage, got %+v", policy)
	}
	if directive.Runtime.Policy.KittBackend != "cpu" {
		t.Fatal("signed CPU selection missing")
	}
	done := make(chan error, 1)
	go func() {
		done <- runKittGuest(ctx, client, credential, home, "cpu", "auto", 4, false, directive.Runtime.Policy, nil)
	}()
	defer func() {
		cancel()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			t.Error("Guest did not stop")
		}
	}()
	var relay string
	until := time.NewTimer(3 * time.Minute)
	defer until.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for relay == "" {
		select {
		case e := <-done:
			done <- e
			t.Fatalf("real worker exited before admission: %v", e)
		case <-until.C:
			t.Fatal("real worker readiness timeout")
		case <-ticker.C:
			relay = server.KittRPCIdleNodes()[credential.NodeID]
		}
	}
	conn, err := net.DialTimeout("tcp", relay, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(90 * time.Second))
	frame := func(op byte, body []byte, want byte) []byte {
		t.Helper()
		header := make([]byte, 5)
		binary.LittleEndian.PutUint32(header, uint32(len(body)))
		header[4] = op
		if _, err := conn.Write(append(header, body...)); err != nil {
			t.Fatal(err)
		}
		if want == 0 {
			return nil
		}
		if _, err := io.ReadFull(conn, header); err != nil {
			t.Fatal(err)
		}
		size := binary.LittleEndian.Uint32(header)
		if size > 8<<20 {
			t.Fatal("native frame size")
		}
		out := make([]byte, size)
		if _, err := io.ReadFull(conn, out); err != nil {
			t.Fatal(err)
		}
		if header[4] != want {
			t.Fatalf("native op=%d expected=%d payload=%q", header[4], want, out)
		}
		return out
	}
	field := func(b *bytes.Buffer, value string) {
		_ = binary.Write(b, binary.LittleEndian, uint32(len(value)))
		b.WriteString(value)
	}
	var hello bytes.Buffer
	field(&hello, "STRATA-RPC")
	_ = binary.Write(&hello, binary.LittleEndian, uint32(kittruntime.RPCMajor))
	field(&hello, key)
	field(&hello, kittruntime.Version+":"+kittruntime.SourceCommit)
	response := frame(1, hello.Bytes(), 2)
	if len(response) < 16 || binary.LittleEndian.Uint32(response) != uint32(kittruntime.RPCMajor) || !bytes.Contains(response, []byte("cpu")) {
		t.Fatalf("invalid CPU HELLO %q", response)
	}
	var load bytes.Buffer
	for _, value := range []uint32{0, 1} {
		_ = binary.Write(&load, binary.LittleEndian, value)
	}
	for _, value := range []uint64{16, 4} {
		_ = binary.Write(&load, binary.LittleEndian, value)
	}
	_ = binary.Write(&load, binary.LittleEndian, uint32(0))
	field(&load, "f16/f16")
	load.Write([]byte{0, 0})
	frame(3, load.Bytes(), 4)
	var step bytes.Buffer
	_ = binary.Write(&step, binary.LittleEndian, uint64(0))
	_ = binary.Write(&step, binary.LittleEndian, uint32(1))
	_ = binary.Write(&step, binary.LittleEndian, meta.EmbeddingLength)
	for i := uint32(0); i < meta.EmbeddingLength; i++ {
		_ = binary.Write(&step, binary.LittleEndian, float32(math.Sin(float64(i)*.1)*.02))
	}
	first := frame(5, step.Bytes(), 6)
	if len(first) != 4+int(meta.EmbeddingLength)*4 {
		t.Fatalf("unexpected output dimensions: %d", len(first))
	}
	for i := 4; i < len(first); i += 4 {
		v := math.Float32frombits(binary.LittleEndian.Uint32(first[i:]))
		if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
			t.Fatal("nonfinite layer output")
		}
	}
	frame(8, nil, 0)
	second := frame(5, step.Bytes(), 6)
	if !bytes.Equal(first, second) {
		t.Fatal("native RESET did not restore deterministic first step")
	}
	t.Log(fmt.Sprintf("real scoped CPU native layer via authenticated TLS: %d finite values, reset parity; %d of %d bytes", meta.EmbeddingLength, policy.KittModelSize, st.Size()))
	server.ResetKittRPC()
}
