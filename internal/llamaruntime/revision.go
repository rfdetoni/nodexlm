package llamaruntime

import (
	_ "embed"
	"encoding/json"
	"maps"
)

//go:embed revision.json
var revisionJSON []byte
var revision = readRevision()
var Version = revision.Version
var SourceCommit = revision.Commit

type runtimeRevision struct {
	UnixRPC            bool              `json:"unix_rpc"`
	ParallelRPCUploads bool              `json:"parallel_rpc_uploads"`
	Version            string            `json:"version"`
	Commit             string            `json:"commit"`
	RPCRelease         string            `json:"rpc_release"`
	Published          map[string]string `json:"published"`
	RPCProtocolMajor   byte              `json:"rpc_protocol_major"`
	RPCProtocolMinor   byte              `json:"rpc_protocol_minor"`

	RPCProtocolPatch byte `json:"rpc_protocol_patch"`
}

// RPCWireVersion is the exact wire ABI of the pinned native runtime.
func RPCWireVersion(trellis bool) [3]byte {
	if trellis {
		return [3]byte{10, 0, 3}
	}
	return [3]byte{revision.RPCProtocolMajor, revision.RPCProtocolMinor, revision.RPCProtocolPatch}
}

func BundledParallelRPCUploadsSupported() bool {
	return revision.ParallelRPCUploads
}

func BundledRPCRelease() string {
	return revision.RPCRelease
}

func readRevision() runtimeRevision {
	var r runtimeRevision
	if err := json.Unmarshal(revisionJSON, &r); err != nil {
		panic("invalid embedded llama.cpp revision: " + err.Error())
	}
	if r.RPCProtocolMajor == 0 {
		panic("missing native RPC protocol version in embedded revision")
	}
	return r
}

// PublishedRPCDigests returns a detached snapshot of the reviewed archives.
func PublishedRPCDigests() map[string]string {
	return maps.Clone(revision.Published)
}
