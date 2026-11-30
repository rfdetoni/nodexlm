package dashboard

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

func TestLostRPCGuestsOnlyConfirmedLoss(t *testing.T) {
	before := map[string]rpcmesh.TunnelStats{
		"healthy": {Epoch: 1, Connected: 2, Idle: 1},
		"gone":    {Epoch: 2, Connected: 1},
		"changed": {Epoch: 3, Connected: 1},
		"idle":    {Epoch: 4, Connected: 1, Idle: 1},
		"session": {Epoch: 5, Connected: 2, Idle: 1},
	}
	after := map[string]rpcmesh.TunnelStats{
		"healthy": {Epoch: 1, Connected: 1},
		"changed": {Epoch: 6, Connected: 1},
		"idle":    {Epoch: 4, Connected: 1, Idle: 1},
		"session": {Epoch: 5, Connected: 2, Idle: 2},
	}
	nodes := []string{"healthy", "gone", "changed", "idle", "session", "unknown"}
	if got := lostRPCGuests(nodes, before, after, true); !reflect.DeepEqual(got, []string{"gone", "changed", "session"}) {
		t.Fatalf("unexpected failed Guests: %v", got)
	}
	if got := lostRPCGuests(nodes, before, after, false); !reflect.DeepEqual(got, []string{"gone", "changed"}) {
		t.Fatalf("unexpected load-time failed Guests: %v", got)
	}
}

func TestFilterRPCGuestsPreservesInput(t *testing.T) {
	input := []RPCGuest{{ID: "a"}, {ID: "b"}}
	got := filterRPCGuests(input, map[string]bool{"a": true})
	if len(got) != 1 || got[0].ID != "b" || input[0].ID != "a" {
		t.Fatalf("filter changed input or selected excluded Guest: %v", got)
	}
}

func TestWatchRPCGenerationCancelsConfirmedLoss(t *testing.T) {
	baseline := map[string]rpcmesh.TunnelStats{"guest": {Epoch: 1, Connected: 2, Idle: 1}}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	watched, stop := watchRPCGeneration(ctx, []string{"guest"}, baseline, func() map[string]rpcmesh.TunnelStats {
		return map[string]rpcmesh.TunnelStats{"guest": {Epoch: 1, Connected: 1, Idle: 1}}
	}, time.Millisecond)
	defer stop()
	<-watched.Done()
	var loss *rpcGuestLostError
	if !errors.As(context.Cause(watched), &loss) || !reflect.DeepEqual(loss.guests, []string{"guest"}) {
		t.Fatalf("expected confirmed Guest loss, got %v", context.Cause(watched))
	}
}

func TestWatchRPCGenerationLeavesHealthyIdleSession(t *testing.T) {
	baseline := map[string]rpcmesh.TunnelStats{"guest": {Epoch: 1, Connected: 2, Idle: 1}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	checked := make(chan struct{}, 1)
	watched, stop := watchRPCGeneration(ctx, []string{"guest"}, baseline, func() map[string]rpcmesh.TunnelStats {
		select {
		case checked <- struct{}{}:
		default:
		}
		return baseline
	}, time.Millisecond)
	defer stop()
	select {
	case <-checked:
	case <-time.After(time.Second):
		t.Fatal("watcher did not check relay")
	}
	if watched.Err() != nil {
		t.Fatal(watched.Err())
	}
}

func TestLostRPCGuestsDetectsIndividualSessionReplacement(t *testing.T) {
	before := map[string]rpcmesh.TunnelStats{
		"guest": {Epoch: 1, Connected: 3, Idle: 1, NativeSessions: [8]uint64{10, 11}},
	}
	after := map[string]rpcmesh.TunnelStats{
		"guest": {Epoch: 1, Connected: 3, Idle: 1, NativeSessions: [8]uint64{11, 12}},
	}
	if got := lostRPCGuests([]string{"guest"}, before, after, true); !reflect.DeepEqual(got, []string{"guest"}) {
		t.Fatalf("replacement masked native session loss: %v", got)
	}
}

func TestModelSessionsExcludePreflightEvenWhenItClosesLate(t *testing.T) {
	before := map[string]rpcmesh.TunnelStats{"guest": {Epoch: 1, Connected: 2, Idle: 1, NativeSessions: [8]uint64{5}}}
	loaded := map[string]rpcmesh.TunnelStats{"guest": {Epoch: 1, Connected: 2, NativeSessions: [8]uint64{5, 6}}}
	nodes := []string{"guest"}
	sessions := modelRPCSessions(nodes, before, loaded)
	after := map[string]rpcmesh.TunnelStats{"guest": {Epoch: 1, Connected: 2, Idle: 1, NativeSessions: [8]uint64{6}}}
	if lost := lostRPCGuests(nodes, sessions, after, true); len(lost) != 0 {
		t.Fatalf("preflight shutdown looked like a model failure: %v", lost)
	}
	after["guest"] = rpcmesh.TunnelStats{Epoch: 1, Connected: 2, Idle: 1, NativeSessions: [8]uint64{7}}
	if lost := lostRPCGuests(nodes, sessions, after, true); len(lost) != 1 {
		t.Fatalf("lost model session was masked by a replacement: %v", lost)
	}
}
