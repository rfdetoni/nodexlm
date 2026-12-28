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
