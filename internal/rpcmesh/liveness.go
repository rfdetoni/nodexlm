// SPDX-License-Identifier: AGPL-3.0-only
package rpcmesh

import (
	"log/slog"
	"net"
	"time"
)

const rpcWriteTimeout = 120 * time.Second

// Probe the TCP peer, not application inactivity: loaded models may remain
// idle indefinitely, and native prefill can legitimately produce no RPC bytes.
func configureTunnelKeepAlive(conn net.Conn) {
	if wrapped, ok := conn.(interface{ NetConn() net.Conn }); ok {
		conn = wrapped.NetConn()
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		if err := tcp.SetKeepAliveConfig(net.KeepAliveConfig{
			Enable: true, Idle: 30 * time.Second, Interval: 15 * time.Second, Count: 4,
		}); err != nil {
			slog.Debug("RPC TCP keepalive configuration unavailable", "error", err)
		}
	}
}

// Bound blocked writes only. Reads and time spent computing without a write
// retain no deadline. A timed-out TLS write is fatal to the existing bridge.
type stallBoundWriter struct {
	conn    net.Conn
	timeout time.Duration
}

func (w stallBoundWriter) Write(p []byte) (int, error) {
	if err := w.conn.SetWriteDeadline(time.Now().Add(w.timeout)); err != nil {
		return 0, err
	}
	n, err := w.conn.Write(p)
	_ = w.conn.SetWriteDeadline(time.Time{})
	return n, err
}
