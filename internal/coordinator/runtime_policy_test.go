package coordinator

import (
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestTrellisPolicyIsDesktopOnly(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	s.RequireBuild(strings.Repeat("a", 40), "test")
	s.nodes["desktop"] = &nodeState{device: protocol.Device{
		Platform: "linux", BuildCommit: s.buildCommit, Status: "online", LastSeen: time.Now(),
		Runtime: protocol.RuntimeCapability{RPCSourceCommit: llamaruntime.SourceCommit},
	}}
	s.nodes["mobile"] = &nodeState{device: protocol.Device{Platform: "android"}}
	t.Setenv("NODEXLM_EXPERIMENTAL_TRELLIS_GPU", "1")
	if got := s.SetTrellisRPC(true); got != 1 {
		t.Fatalf("eligible desktop count: %d", got)
	}
	if p := s.runtimePolicyLocked("desktop"); p == nil || p.Policy.Engine != "trellis" || p.Policy.RPCPatch != 3 || !p.Policy.ExperimentalGPU {
		t.Fatalf("unexpected desktop policy: %+v", p)
	}
	if p := s.runtimePolicyLocked("mobile"); p == nil || p.Policy.Engine != "llama.cpp" || p.Policy.ExperimentalGPU {
		t.Fatalf("unexpected Android policy: %+v", p)
	}
	s.SetTrellisRPC(false)
	if p := s.runtimePolicyLocked("desktop"); p == nil || p.Policy.Engine != "llama.cpp" || p.Policy.ExperimentalGPU {
		t.Fatalf("stock policy was not restored: %+v", p)
	}
}

func TestTrellisAndroidRequiresCandidateAndOptIn(t *testing.T) {
	d := protocol.Device{Platform: "android", Architecture: "arm64-v8a"}
	t.Setenv("NODEXLM_EXPERIMENTAL_TRELLIS_ANDROID", "1")
	if trellisEligible(d) {
		t.Fatal("stock APK admitted as Trellis candidate")
	}
	d.Runtime.TrellisAndroidCandidate = true
	if !trellisEligible(d) {
		t.Fatal("explicit Android CPU candidate excluded")
	}
	d.Architecture = "x86_64"
	if trellisEligible(d) {
		t.Fatal("unsupported Android ABI admitted")
	}
	d.Architecture = "armeabi-v7a"
	t.Setenv("NODEXLM_EXPERIMENTAL_TRELLIS_ANDROID", "0")
	if trellisEligible(d) {
		t.Fatal("candidate admitted without Host opt-in")
	}
}

func TestRPCIdentityChangeFencesSameSource(t *testing.T) {
	base := protocol.RuntimeCapability{RPCSourceCommit: llamaruntime.TrellisSourceCommit,
		RPCProtocolMajor: 10, RPCProtocolPatch: 3, RPCDevices: []string{"cpu"}}
	if rpcIdentityChanged(base, base) {
		t.Fatal("unchanged identity fenced")
	}
	changed := base
	changed.RPCProtocolPatch = 2
	if !rpcIdentityChanged(base, changed) {
		t.Fatal("same-source ABI change was not fenced")
	}
	changed = base
	changed.RPCDevices = []string{"gpu", "cpu"}
	if !rpcIdentityChanged(base, changed) {
		t.Fatal("same-source topology change was not fenced")
	}
}

func TestTrellisProvisioningCountsAndroidCandidateBeforeNativeStartup(t *testing.T) {
	t.Setenv("NODEXLM_EXPERIMENTAL_TRELLIS_ANDROID", "1")
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	defer s.CloseRPC()
	s.RequireBuild(strings.Repeat("a", 40), "test")
	s.nodes["mobile"] = &nodeState{device: protocol.Device{
		Platform: "android", Architecture: "arm64-v8a", BuildCommit: s.buildCommit,
		Status: "online", LastSeen: time.Now(),
		Runtime: protocol.RuntimeCapability{TrellisAndroidCandidate: true},
	}}
	if count := s.SetTrellisRPC(true); count != 1 {
		t.Fatalf("candidate omitted before native startup: %d", count)
	}
	if p := s.runtimePolicyLocked("mobile"); p == nil || p.Policy.Engine != "trellis" || p.Policy.RPCPatch != 3 {
		t.Fatalf("candidate did not receive signed Trellis policy: %+v", p)
	}
	if trellisRuntimeMatches(s.nodes["mobile"].device.Runtime) {
		t.Fatal("provisioning announcement alone admitted native RPC")
	}
}
