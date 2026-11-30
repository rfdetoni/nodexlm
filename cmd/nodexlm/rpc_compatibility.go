package main

import (
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// The stock RPC bundle and a fork may share a major/minor protocol without
// sharing a tensor ABI. An official Host requires the full pinned identity.
func compatibleStockRPC(cap protocol.RuntimeCapability, strict bool) bool {
	wire := llamaruntime.RPCWireVersion(false)
	if strict {
		return cap.RPCSourceCommit == llamaruntime.SourceCommit && cap.MatchesRPCWire(wire)
	}
	return (cap.RPCSourceCommit == "" || cap.RPCSourceCommit == llamaruntime.SourceCommit) &&
		(cap.RPCProtocolMajor == 0 || cap.RPCProtocolMajor == int(wire[0])) &&
		(cap.RPCProtocolMinor == 0 || cap.RPCProtocolMinor == int(wire[1])) &&
		(cap.RPCProtocolPatch == 0 || cap.RPCProtocolPatch == int(wire[2]))
}

func compatibleTrellisRPC(cap protocol.RuntimeCapability) bool {
	return cap.RPCSourceCommit == llamaruntime.TrellisSourceCommit &&
		cap.MatchesRPCWire(llamaruntime.RPCWireVersion(true))
}
