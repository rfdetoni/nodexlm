// SPDX-License-Identifier: AGPL-3.0-only
package coordinator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

func TestKittPlacementScopesSignedCheckpoint(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	s.RequireBuild(strings.Repeat("a", 40), "test")
	token := strings.Repeat("b", 32)
	s.nodes["gpu"] = &nodeState{credential: sha256.Sum256([]byte(token)), device: protocol.Device{
		Platform: "linux", Architecture: "amd64", BuildCommit: s.buildCommit, Status: "online", LastSeen: time.Now(),
		GPUs: []protocol.GPUDevice{{Vendor: "nvidia", VRAMBytes: 6 << 30, FreeVRAMBytes: 5 << 30}}, Runtime: protocol.RuntimeCapability{KittRPCDesktopCandidate: true},
	}}
	s.nodes["phone"] = &nodeState{credential: sha256.Sum256([]byte(token + "2")), device: protocol.Device{
		Platform: "android", Architecture: "arm64-v8a", BuildCommit: s.buildCommit, Status: "online", LastSeen: time.Now(),
		GPUs: []protocol.GPUDevice{{VRAMBytes: 6 << 30, FreeVRAMBytes: 5 << 30}},
	}}
	model := []byte("GGUF synthetic checkpoint")
	path := filepath.Join(t.TempDir(), "model.gguf")
	if err = os.WriteFile(path, model, 0600); err != nil {
		t.Fatal(err)
	}
	key, count, err := s.SetKittRPC(context.Background(), path, "q8")
	if err != nil || count != 1 || !protocol.IsSHA256Hex(key) {
		t.Fatalf("placement count=%d err=%v", count, err)
	}
	sum := sha256.Sum256(model)
	digest := hex.EncodeToString(sum[:])
	s.mu.Lock()
	policy := s.runtimePolicyLocked("gpu")
	phone := s.runtimePolicyLocked("phone")
	s.mu.Unlock()
	if policy == nil || policy.Policy.Engine != kittruntime.Engine || policy.Policy.KittModelSHA256 != digest || policy.Policy.KittRPCKey != key || policy.Policy.KittModelSize != int64(len(model)) || policy.Policy.KittKV != "q8" {
		t.Fatal("KITT signed policy missing identity")
	}
	if phone == nil || phone.Policy.Engine == kittruntime.Engine || phone.Policy.KittRPCKey != "" {
		t.Fatal("Android received unqualified KITT policy")
	}
	h := s.LANHandler()
	request := func(id, bearer, pathDigest string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/v1/nodes/kitt/model/"+pathDigest, nil)
		r.Header.Set("X-Nodex-Node", id)
		r.Header.Set("Authorization", "Bearer "+bearer)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	w := request("gpu", token, digest)
	if w.Code != http.StatusOK || w.Body.String() != string(model) || w.Header().Get("ETag") != "\""+digest+"\"" || w.Header().Get("Content-Length") != strconv.Itoa(len(model)) {
		t.Fatalf("transfer %d %s", w.Code, w.Body.String())
	}
	if w := request("gpu", "invalid", digest); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated transfer: %d", w.Code)
	}
	if w := request("phone", token+"2", digest); w.Code != http.StatusNotFound {
		t.Fatalf("unassigned transfer: %d", w.Code)
	}
	if w := request("gpu", token, strings.Repeat("0", 64)); w.Code != http.StatusNotFound {
		t.Fatalf("wrong digest: %d", w.Code)
	}
	s.mu.Lock()
	// Actual loading may consume available VRAM; do not invalidate a running
	// placement just because the same worker's resident weights reduce free VRAM.
	s.nodes["gpu"].device.GPUs[0].FreeVRAMBytes = 1
	if !s.kittSelectedLocked("gpu") {
		s.mu.Unlock()
		t.Fatal("resident GPU lost signed policy")
	}
	p := s.kitt
	reader := &kittModelReader{s: s, id: "gpu", placement: p, r: io.NewSectionReader(p.file, 0, p.size), ctx: context.Background()}
	s.mu.Unlock()
	s.ResetKittRPC()
	if n, err := reader.Read(make([]byte, 8)); n != 0 || err == nil {
		t.Fatal("revoked transfer continued")
	}
	if w := request("gpu", token, digest); w.Code != http.StatusNotFound {
		t.Fatalf("stale transfer: %d", w.Code)
	}
	s.mu.Lock()
	restored := s.runtimePolicyLocked("gpu")
	s.mu.Unlock()
	if restored == nil || restored.Policy.Engine == kittruntime.Engine || restored.Policy.KittRPCKey != "" {
		t.Fatal("stock policy not restored")
	}
}

func TestKittNativeIdentityIncludesCheckpoint(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	d := strings.Repeat("c", 64)
	s.kitt = &kittPlacement{digest: d, nodes: map[string]string{"gpu": "cuda"}}
	defer func() { s.kitt = nil }()
	c := protocol.RuntimeCapability{KittBackend: "cuda", Engine: kittruntime.Engine, Version: kittruntime.Version, RPCSourceCommit: kittruntime.SourceCommit, RPCProtocolMajor: kittruntime.RPCMajor, RPCDevices: []string{"gpu"}, KittModelSHA256: d}
	if !s.kittRuntimeMatchesLocked("gpu", c) {
		t.Fatal("valid KITT capability rejected")
	}
	c.KittModelSHA256 = strings.Repeat("d", 64)
	if s.kittRuntimeMatchesLocked("gpu", c) {
		t.Fatal("different model accepted")
	}
}

func TestKittAuthenticatedProvisionAndOpaqueTunnel(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	s.RequireBuild(strings.Repeat("a", 40), "test")
	profile := protocol.Device{Name: "gpu-guest", Platform: "linux", Architecture: "amd64", BuildCommit: s.buildCommit, CPUCount: 4, RAMBytes: 8 << 30, AvailableRAMBytes: 6 << 30, GPUs: []protocol.GPUDevice{{Vendor: "nvidia", VRAMBytes: 6 << 30, FreeVRAMBytes: 5 << 30}}, Runtime: protocol.RuntimeCapability{KittRPCDesktopCandidate: true}}
	joined := call(t, s.Handler(), http.MethodPost, "/v1/nodes/enroll", joinSecret, "", protocol.Enrollment{Device: profile})
	if joined.Code != http.StatusCreated {
		t.Fatalf("enroll: %d %s", joined.Code, joined.Body.String())
	}
	var cred protocol.Credential
	if err = json.Unmarshal(joined.Body.Bytes(), &cred); err != nil {
		t.Fatal(err)
	}
	endpoint := httptest.NewUnstartedServer(s.LANHandler())
	endpoint.EnableHTTP2 = true
	endpoint.StartTLS()
	defer endpoint.Close()
	pin := sha256.Sum256(endpoint.TLS.Certificates[0].Certificate[0])
	client, err := netclient.New(endpoint.URL, cred.Token, cred.NodeID)
	if err != nil {
		t.Fatal(err)
	}
	if err = client.UsePinnedCertificate(hex.EncodeToString(pin[:])); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	// Actual signed lease of one immutable checkpoint over pinned HTTPS.
	var directive protocol.UpdateDirective
	if _, err = client.Request(ctx, http.MethodPost, "/v1/nodes/heartbeat", profile, &directive); err != nil {
		t.Fatal(err)
	}
	data := []byte("GGUF independently verified mock payload")
	src := filepath.Join(t.TempDir(), "model.gguf")
	if err = os.WriteFile(src, data, 0600); err != nil {
		t.Fatal(err)
	}
	key, count, err := s.SetKittRPC(ctx, src, "f16")
	if err != nil || count != 1 {
		t.Fatalf("activate: %d %v", count, err)
	}
	if _, err = client.Request(ctx, http.MethodPost, "/v1/nodes/heartbeat", profile, &directive); err != nil {
		t.Fatal(err)
	}
	if directive.Runtime == nil {
		t.Fatal("no signed policy")
	}
	if err = protocol.VerifyRuntimePolicy(*directive.Runtime, cred, time.Now()); err != nil {
		t.Fatal(err)
	}
	p := directive.Runtime.Policy
	if p.KittRPCKey != key {
		t.Fatal("incorrect session grant")
	}
	copyPath, err := kittruntime.EnsureModel(ctx, client, t.TempDir(), p.KittModelSHA256, p.KittModelSize)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(copyPath)
	if err != nil || string(got) != string(data) {
		t.Fatal("native model transfer mismatch")
	}
	profile.Runtime = protocol.RuntimeCapability{KittBackend: "cuda", Engine: kittruntime.Engine, Version: kittruntime.Version, RPCSourceCommit: kittruntime.SourceCommit, RPCProtocolMajor: kittruntime.RPCMajor, RPCDevices: []string{"gpu"}, KittModelSHA256: p.KittModelSHA256}
	if _, err = client.Request(ctx, http.MethodPost, "/v1/nodes/heartbeat", profile, &directive); err != nil {
		t.Fatal(err)
	}
	// Synthetic KITT-framed bytes, not a claim of physical GPU execution.
	worker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	go func() {
		c, e := worker.Accept()
		if e == nil {
			defer c.Close()
			_, _ = io.Copy(c, c)
		}
	}()
	tunnelDone := make(chan error, 1)
	go func() { tunnelDone <- rpcmesh.Connect(ctx, client, worker.Addr().String()) }()
	var relay string
	for i := 0; i < 150; i++ {
		relay = s.KittRPCIdleNodes()[cred.NodeID]
		if relay != "" {
			break
		}
		select {
		case e := <-tunnelDone:
			t.Fatalf("tunnel: %v", e)
		default:
		}
		time.Sleep(10 * time.Millisecond)
	}
	if relay == "" {
		t.Fatal("KITT tunnel not ready")
	}
	if s.RPCIdleNodes()[cred.NodeID] != "" {
		t.Fatal("KITT tunnel leaked into stock pool")
	}
	conn, err := net.DialTimeout("tcp", relay, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	payload := []byte{4, 0, 0, 0, 5, 1, 2, 3, 4}
	if _, err = conn.Write(payload); err != nil {
		t.Fatal(err)
	}
	out := make([]byte, len(payload))
	if _, err = io.ReadFull(conn, out); err != nil || string(out) != string(payload) {
		t.Fatalf("opaque relay mismatch: %v %v", out, err)
	}
	s.ResetKittRPC()
	if len(s.KittRPCIdleNodes()) != 0 || len(s.RPCNodes()) != 0 {
		t.Fatal("placement reset left relay")
	}
	if _, err = conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("reset did not close active native connection")
	}
}

func TestKittAndroidAdmissionRequiresPackagedCandidateAndCompatibleCPU(t *testing.T) {
	mobile := protocol.Device{Platform: "android", Architecture: "arm64-v8a", AvailableRAMBytes: 4 << 30, MemoryReserveBytes: 768 << 20}
	if kittCandidateBackend(mobile, true) != "" {
		t.Fatal("unpackaged Android worker accepted")
	}
	mobile.Runtime.KittRPCAndroidCandidate = true
	mobile.Runtime.KittRPCCPUCandidate = true
	if got := kittCandidateBackend(mobile, true); got != "cpu" {
		t.Fatalf("CPU-only Android rejected: %s", got)
	}
	if kittCandidateBackend(mobile, false) != "" {
		t.Fatal("unsupported architecture or KV admitted")
	}
	mobile.Runtime.KittRPCVulkanCandidate = true
	if got := kittCandidateBackend(mobile, false); got != "vulkan" {
		t.Fatalf("Vulkan Android rejected: %s", got)
	}
	mobile.AvailableRAMBytes = 512 << 20
	if kittCandidateBackend(mobile, true) != "" {
		t.Fatal("memory pressure ignored")
	}
}

func TestKittThermalDrainRenewsOnlyVerifiedRuntime(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	rev := strings.Repeat("a", 40)
	s.RequireBuild(rev, "test")
	model := strings.Repeat("c", 64)
	temp := 2
	d := protocol.Device{ID: "phone", Platform: "android", Status: "draining", UnavailableReason: "thermal", BuildCommit: rev,
		ThermalStatus: &temp, LastSeen: time.Now(), Runtime: protocol.RuntimeCapability{
			Engine: kittruntime.Engine, Version: kittruntime.Version, RPCSourceCommit: kittruntime.SourceCommit,
			KittBackend: "cpu", RPCProtocolMajor: kittruntime.RPCMajor, RPCDevices: []string{"cpu"}, KittModelSHA256: model,
		}}
	s.nodes[d.ID] = &nodeState{device: d}
	s.kitt = &kittPlacement{nodes: map[string]string{d.ID: "cpu"}, digest: model, size: 256, kv: "f16", key: strings.Repeat("d", 64)}
	if s.kittSelectedLocked(d.ID) || !s.kittPolicyActiveLocked(d.ID) ||
		s.runtimePolicyLocked(d.ID).Policy.Engine != kittruntime.Engine {
		t.Fatal("thermal drain must neither admit new work nor restart an existing worker")
	}
	s.nodes[d.ID].device.Status = "online"
	if s.kittEligibleLocked(s.nodes[d.ID]) {
		t.Fatal("new placement admitted at Android drain threshold")
	}
	s.nodes[d.ID].device.Status = "draining"
	temp = 3
	if s.kittPolicyActiveLocked(d.ID) {
		t.Fatal("severe heat cannot renew KITT")
	}
	temp = 1
	s.nodes[d.ID].device.Runtime.KittModelSHA256 = ""
	if s.kittPolicyActiveLocked(d.ID) {
		t.Fatal("draining unverified worker received model policy")
	}
	s.kitt = nil
}

func TestKittScopedSignedRangeAndRevocation(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	s.RequireBuild(strings.Repeat("a", 40), "test")
	token := strings.Repeat("c", 32)
	s.nodes["cpu"] = &nodeState{credential: sha256.Sum256([]byte(token)), device: protocol.Device{Platform: "linux", Architecture: "amd64", BuildCommit: s.buildCommit, Status: "online", LastSeen: time.Now(), AvailableRAMBytes: 4 << 30, Runtime: protocol.RuntimeCapability{KittRPCDesktopCandidate: true, KittRPCCPUCandidate: true}}}
	full := []byte("GGUF full original checkpoint")
	scope := []byte("GGUF layer bytes")
	open := func(name string, data []byte) *os.File {
		p := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(p, data, 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.Open(p)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	raw := func(data []byte) string { h := sha256.Sum256(data); return hex.EncodeToString(h[:]) }
	originHasher := kittruntime.NewCheckpointHasher(int64(len(full)))
	originHasher.Write(full)
	origin := kittruntime.FinishCheckpointHasher(originHasher)
	s.kitt = &kittPlacement{file: open("full", full), digest: raw(full), size: int64(len(full)), origin: origin, key: strings.Repeat("e", 64), kv: "f16", nodes: map[string]string{"cpu": "cpu"}, transfer: map[string]*kittTransfer{"cpu": {}}, artifacts: map[string]*kittStageArtifact{"cpu": {file: open("stage", scope), digest: raw(scope), size: int64(len(scope)), start: 2, end: 3}}}
	s.mu.Lock()
	policy := s.runtimePolicyLocked("cpu")
	s.mu.Unlock()
	if policy == nil || policy.Policy.KittModelSHA256 != raw(scope) || policy.Policy.KittStageOrigin != origin || policy.Policy.KittStageStart != 2 || policy.Policy.KittStageEnd != 3 {
		t.Fatalf("bad scoped policy: %+v", policy)
	}
	request := func(hash, rangeHeader, validator string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/v1/nodes/kitt/model/"+hash, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Nodex-Node", "cpu")
		r.Header.Set("Range", rangeHeader)
		r.Header.Set("If-Range", validator)
		w := httptest.NewRecorder()
		s.LANHandler().ServeHTTP(w, r)
		return w
	}
	if w := request(raw(full), "", ""); w.Code != http.StatusNotFound {
		t.Fatal("scoped consumer obtained full GGUF")
	}
	if w := request(raw(scope), "bytes=4-", "\""+raw(scope)+"\""); w.Code != 206 || w.Body.String() != string(scope[4:]) || w.Header().Get("Content-Range") != fmt.Sprintf("bytes 4-%d/%d", len(scope)-1, len(scope)) {
		t.Fatalf("range response %d %s", w.Code, w.Body.String())
	}
	for _, r := range []string{"bytes=0-2,4-5", "bytes=-5", "bytes=999-", "bytes=4-2"} {
		if w := request(raw(scope), r, "\""+raw(scope)+"\""); w.Code != 416 {
			t.Fatalf("bad range accepted %v: %v", r, w.Code)
		}
	}
	if w := request(raw(scope), "bytes=4-", "\"stale\""); w.Code != 416 {
		t.Fatal("stale validator accepted")
	}
	s.ResetKittRPC()
	if w := request(raw(scope), "", ""); w.Code != 404 {
		t.Fatal("revoked scoped artifact accessible")
	}
}
