package main

import (
	"errors"
	"maps"
	"time"

	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func verifyHostRuntimePolicy(credential protocol.Credential, signed *protocol.SignedRuntimePolicy) error {
	if signed == nil {
		// Local development Hosts and older manually enrolled credentials
		// do not advertise a release policy. Released paired Guests require it.
		if protocol.ValidBuildCommit(buildCommit) && credential.AuthorityPubKey != "" {
			return errors.New("Host did not supply a signed runtime policy")
		}
		return nil
	}
	if err := protocol.VerifyRuntimePolicy(*signed, credential, time.Now()); err != nil {
		return err
	}
	p := signed.Policy
	if p.Engine == kittruntime.Engine {
		return validateKittPolicy(p)
	}
	wire := llamaruntime.RPCWireVersion(p.Engine == "trellis")
	matchingWire := [3]byte{p.RPCMajor, p.RPCMinor, p.RPCPatch} == wire
	if p.Engine == "trellis" {
		if p.HostBuildCommit != buildCommit || p.SourceCommit != llamaruntime.TrellisSourceCommit ||
			p.Release != llamaruntime.TrellisRPCRelease || !matchingWire || len(p.ArchiveSHA256) != 0 {
			return errors.New("unrecognized Trellis RPC runtime policy")
		}
		return nil
	}
	if p.HostBuildCommit != buildCommit || p.Engine != "llama.cpp" || p.ExperimentalGPU ||
		p.SourceCommit != llamaruntime.SourceCommit || p.Release != llamaruntime.BundledRPCRelease() ||
		!matchingWire ||
		!maps.Equal(p.ArchiveSHA256, llamaruntime.PublishedRPCDigests()) {
		return errors.New("Host runtime policy differs from the reviewed local release catalog")
	}
	return nil
}

var errRuntimeSwitch = errors.New("Host selected a different native runtime")

func policyUsesTrellis(signed *protocol.SignedRuntimePolicy) bool {
	return signed != nil && signed.Policy.Engine == "trellis"
}

func policyAllowsTrellisGPU(signed *protocol.SignedRuntimePolicy) bool {
	return policyUsesTrellis(signed) && signed.Policy.ExperimentalGPU
}
