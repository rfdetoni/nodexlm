package dashboard

import (
	"time"

	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

type modelLoadReport struct {
	TotalMilliseconds  int64                      `json:"total_ms"`
	NativeMilliseconds int64                      `json:"native_ms"`
	Guests             map[string]rpcLoadTransfer `json:"guests,omitempty"`
}

type rpcLoadTransfer struct {
	Name                 string `json:"name,omitempty"`
	Sent                 uint64 `json:"to_guest_bytes"`
	Received             uint64 `json:"from_guest_bytes"`
	Connected            int    `json:"connected"`
	Idle                 int    `json:"idle"`
	LastActivityMS       int64  `json:"last_activity_ms,omitempty"`
	LastActivityOffsetMS *int64 `json:"last_activity_ms_since_start,omitempty"`
	WaitTimeouts         uint64 `json:"wait_timeouts"`
}

// Measure native relay bytes within one load and one relay epoch per Guest.
func loadTransfers(nodes []string, before, after map[string]rpcmesh.TunnelStats, start time.Time) map[string]rpcLoadTransfer {
	rows := make(map[string]rpcLoadTransfer, len(nodes))
	for _, id := range nodes {
		a, b := before[id], after[id]
		if a.Epoch == 0 || a.Epoch != b.Epoch ||
			b.BytesToGuest < a.BytesToGuest || b.BytesFromGuest < a.BytesFromGuest || b.WaitTimeouts < a.WaitTimeouts {
			continue
		}
		row := rpcLoadTransfer{
			Sent: b.BytesToGuest - a.BytesToGuest, Received: b.BytesFromGuest - a.BytesFromGuest,
			Connected: b.Connected, Idle: b.Idle, WaitTimeouts: b.WaitTimeouts - a.WaitTimeouts,
		}
		if b.LastActivityMS >= start.UnixMilli() && row.Sent+row.Received > 0 {
			row.LastActivityMS = b.LastActivityMS
			offset := b.LastActivityMS - start.UnixMilli()
			row.LastActivityOffsetMS = &offset
		}
		rows[id] = row
	}
	return rows
}
