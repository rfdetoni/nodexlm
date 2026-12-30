package main

import (
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"strings"
	"testing"
)

func TestKittPolicyRejectsUnpinned(t *testing.T) {
	p := protocol.RuntimePolicy{Engine: kittruntime.Engine, HostBuildCommit: buildCommit, SourceCommit: "other", Release: kittruntime.Version, RPCMajor: kittruntime.RPCMajor, KittModelSHA256: strings.Repeat("a", 64), KittModelSize: 100, KittKV: "f16", KittRPCKey: strings.Repeat("b", 64)}
	if validateKittPolicy(p) == nil {
		t.Fatal("mismatched pin accepted")
	}
}
func TestKittScopedPolicyRequiresQualifiedPinAndF16(t *testing.T) {
	p := protocol.RuntimePolicy{Engine: kittruntime.Engine, HostBuildCommit: buildCommit, SourceCommit: kittruntime.SourceCommit,
		Release: kittruntime.Version, RPCMajor: kittruntime.RPCMajor, KittModelSHA256: strings.Repeat("a", 64),
		KittModelSize: 100, KittKV: "f16", KittRPCKey: strings.Repeat("b", 64), KittBackend: "cpu",
		KittStageOrigin: strings.Repeat("c", 64), KittStageStart: 1, KittStageEnd: 3}
	if err := validateKittPolicy(p); err != nil {
		t.Fatalf("baseline CPU scope: %v", err)
	}
	for _, backend := range []string{"cuda", "hip", "vulkan"} {
		p.KittBackend = backend
		if got := validateKittPolicy(p) == nil; got != (kittruntime.GPUScopedStageRevision() != "") {
			t.Fatalf("GPU %s admission not tied to pin", backend)
		}
		p.KittKV = "q8"
		if validateKittPolicy(p) == nil {
			t.Fatal("non-F16 scoped GPU accepted")
		}
		p.KittKV = "f16"
	}
	p.KittStageOrigin = ""
	p.KittStageStart, p.KittStageEnd = 0, 0
	if err := validateKittPolicy(p); err != nil {
		t.Fatalf("full-file GPU policy changed: %v", err)
	}
}

func TestKittSelectionChanges(t *testing.T) {
	p := protocol.RuntimePolicy{Engine: kittruntime.Engine, KittModelSHA256: strings.Repeat("a", 64), KittKV: "f16", KittRPCKey: strings.Repeat("b", 64)}
	if !sameKittSelection(p, p) {
		t.Fatal("identical policy switched")
	}
	next := p
	next.KittModelSHA256 = strings.Repeat("c", 64)
	if sameKittSelection(p, next) {
		t.Fatal("model change ignored")
	}
	next = p
	next.KittRPCKey = strings.Repeat("d", 64)
	if sameKittSelection(p, next) {
		t.Fatal("key rotation ignored")
	}
	if _, err := kittGuestBackend("cpu", "auto", protocol.Device{}); err == nil {
		t.Fatal("CPU guest unexpectedly accepted")
	}
}
