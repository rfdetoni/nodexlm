package dashboard

import (
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

func TestLoadStateUsesOnlyMeasuredRPCBytesFromCurrentLoad(t *testing.T) {
	m, err := NewManager(t.TempDir(), t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	now := time.Now()
	samples := map[string]rpcmesh.TunnelStats{"guest": {
		Epoch: 7, BytesToGuest: 1200, BytesFromGuest: 300, Connected: 2, Idle: 1,
		LastActivityMS: now.UnixMilli(),
	}}
	m.SetRPCStatsProvider(func() map[string]rpcmesh.TunnelStats { return samples })
	m.mu.Lock()
	m.loading = true
	m.loadStartedAt = now.Add(-15 * time.Second)
	m.phaseStartedAt = now.Add(-10 * time.Second)
	m.loadPhase = "loading_model"
	m.loadUploadPlan = &inferenceTopology{}
	m.loadRPCNodes = []string{"guest"}
	m.loadRPCBaseline = map[string]rpcmesh.TunnelStats{"guest": {
		Epoch: 7, BytesToGuest: 1000, BytesFromGuest: 200,
	}}
	m.mu.Unlock()
	state := m.State()
	activity, ok := state["rpc_transfer"].(map[string]rpcLoadTransfer)
	if !ok {
		t.Fatalf("missing RPC transfer: %+v", state)
	}
	node := activity["guest"]
	if node.Sent != 200 || node.Received != 100 {
		t.Fatalf("reported cumulative bytes instead of this load: %+v", node)
	}
	if node.LastActivityOffsetMS == nil || *node.LastActivityOffsetMS != 10000 {
		t.Fatalf("unexpected activity timestamp: %+v", node)
	}
	samples["guest"] = rpcmesh.TunnelStats{Epoch: 8, BytesToGuest: 4000}
	if reset := m.State()["rpc_transfer"].(map[string]rpcLoadTransfer); len(reset) != 0 {
		t.Fatalf("bytes from a replaced relay counted as upload: %+v", reset)
	}
	if node.Connected != 2 || node.Idle != 1 {
		t.Fatalf("lost tunnel state: %+v", node)
	}
}
