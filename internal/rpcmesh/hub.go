// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
// Package rpcmesh bridges unauthenticated ggml RPC over authenticated HTTPS
// tunnels. The native RPC server and the proxy listeners bind to loopback only.
package rpcmesh

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	rpcTunnelCapacity     = 8
	rpcTunnelWait         = 8 * time.Second
	rpcTunnelReplyTimeout = 5 * time.Second
)

// idleTunnel owns its idle reader until a Host-side RPC connection claims it.
// The Guest cannot send application data before receiving the relay marker.
type idleTunnel struct {
	conn    net.Conn
	claimed chan struct{}
	stopped chan struct{}
}

type relay struct {
	nodeID                string
	trellis               bool
	opaque                bool
	listener              net.Listener
	socketDir             string
	waiting               []*idleTunnel
	ready                 chan struct{}
	closed                chan struct{}
	mu                    sync.Mutex
	available             int
	accepted              uint64
	rejected              uint64
	timeouts              uint64
	bytesToGuest          atomic.Uint64
	bytesFromGuest        atomic.Uint64
	writesToGuest         atomic.Uint64
	writesFromGuest       atomic.Uint64
	lastActivityMS        atomic.Int64
	framedWireToGuest     atomic.Uint64
	framedWireFromGuest   atomic.Uint64
	framedNativeToGuest   atomic.Uint64
	framedNativeFromGuest atomic.Uint64
	epoch                 uint64
	peers                 map[net.Conn]struct{}
	sessions              map[uint64]*rpcProgress
	stalledSessions       uint64
	recentStalls          [rpcTunnelCapacity]uint64
}

var relayEpoch atomic.Uint64

type Hub struct {
	mu     sync.Mutex
	nodes  map[string]*relay
	closed bool
	unix   bool
	opaque bool
}

func NewHub() *Hub { return &Hub{nodes: make(map[string]*relay)} }

// NewOpaqueHub forwards a distinct native protocol over TCP without interpreting GGML frames.
func NewOpaqueHub() *Hub { return &Hub{nodes: make(map[string]*relay), opaque: true} }

// ServeRuntimeTunnel transfers a connection to the relay after the
// coordinator authenticates the Guest and selects its native runtime.
func (h *Hub) ServeRuntimeTunnel(w http.ResponseWriter, r *http.Request, nodeID string, trellis bool) {
	if r.Method != http.MethodConnect {
		http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "HTTP/1.1 required", http.StatusHTTPVersionNotSupported)
		return
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		http.Error(w, "shutting down", 503)
		return
	}
	item := h.nodes[nodeID]
	if item == nil {
		var ln net.Listener
		var err error
		var dir string
		if h.unix && !trellis && !h.opaque {
			dir, err = os.MkdirTemp("", "nodexlm-relay-")
			if err == nil {
				ln, err = net.Listen("unix", filepath.Join(dir, "rpc.sock"))
				if err != nil {
					_ = os.RemoveAll(dir)
				}
			}
		} else {
			ln, err = net.Listen("tcp", "127.0.0.1:0")
		}
		if err != nil {
			h.mu.Unlock()
			http.Error(w, "local RPC relay unavailable", 503)
			return
		}
		item = &relay{nodeID: nodeID, trellis: trellis, opaque: h.opaque, epoch: relayEpoch.Add(1), listener: ln, socketDir: dir, waiting: make([]*idleTunnel, 0, rpcTunnelCapacity), ready: make(chan struct{}, 1), closed: make(chan struct{}), peers: make(map[net.Conn]struct{})}
		h.nodes[nodeID] = item
		go item.accept()
	}
	h.mu.Unlock()
	item.mu.Lock()
	if item.available >= rpcTunnelCapacity {
		item.rejected++
		item.mu.Unlock()
		slog.Warn("RPC tunnel capacity reached", "node", nodeID, "capacity", rpcTunnelCapacity)
		http.Error(w, "RPC tunnel capacity reached", 503)
		return
	}
	item.available++
	item.accepted++
	item.mu.Unlock()
	conn, buf, err := hj.Hijack()
	if err != nil {
		item.decrement()
		return
	}
	// A capability belongs to this authenticated CONNECT, not to a stale
	// heartbeat or another tunnel from the same Guest.
	configureTunnelKeepAlive(conn)
	conn = negotiateTunnel(conn, r.Header.Get("X-Nodex-RPC-Capabilities"))
	if !item.track(conn) {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	_ = conn.SetWriteDeadline(time.Now().Add(rpcTunnelReplyTimeout))
	// The buffered writer owns HTTP headers; do not pass the socket to ggml until
	// the relay sends a one-byte ready signal when a local RPC connection arrives.
	if _, err = buf.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err == nil {
		err = buf.Flush()
	}
	if err != nil {
		item.finish(conn)
		return
	}
	_ = conn.SetWriteDeadline(time.Time{})
	pending := &idleTunnel{
		conn:    conn,
		claimed: make(chan struct{}),
		stopped: make(chan struct{}),
	}
	if item.enqueue(pending) {
		// Hijacking transfers ownership to the relay. The request context
		// cannot track this connection after ServeTunnel returns.
		go item.watchIdle(pending)
	}
}

// watchIdle detects a Guest that disconnected before being assigned to a
// GGML session. Only this goroutine reads from the idle socket; accept() stops
// it before writing the ready marker and starting the bidirectional bridge.
func (r *relay) watchIdle(t *idleTunnel) {
	defer close(t.stopped)
	var b [1]byte
	n, err := t.conn.Read(b[:])
	if n != 0 {
		slog.Warn("RPC Guest sent data before relay ready marker")
		r.finish(t.conn)
		return
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		select {
		case <-t.claimed:
			return
		default:
		}
	}
	// EOF, connection errors and unsolicited timeouts are disconnects.
	r.finish(t.conn)
}
func (r *relay) signalReady() {
	select {
	case r.ready <- struct{}{}:
	default:
	}
}
func (r *relay) enqueue(t *idleTunnel) bool {
	r.mu.Lock()
	select {
	case <-r.closed:
		r.mu.Unlock()
		r.finish(t.conn)
		return false
	default:
	}
	r.waiting = append(r.waiting, t)
	r.mu.Unlock()
	r.signalReady()
	return true
}
func (r *relay) decrement() { r.mu.Lock(); r.available--; r.mu.Unlock() }
func (r *relay) track(conn net.Conn) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	select {
	case <-r.closed:
		r.available--
		return false
	default:
		r.peers[conn] = struct{}{}
		return true
	}
}
func (r *relay) finish(conn net.Conn) {
	r.mu.Lock()
	if _, ok := r.peers[conn]; ok {
		delete(r.peers, conn)
		r.available--
	}
	for i, t := range r.waiting {
		if t.conn == conn {
			copy(r.waiting[i:], r.waiting[i+1:])
			r.waiting[len(r.waiting)-1] = nil
			r.waiting = r.waiting[:len(r.waiting)-1]
			break
		}
	}
	r.mu.Unlock()
	_ = conn.Close()
}
func (r *relay) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.available
}
func (r *relay) idleCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.waiting)
}
func (r *relay) takeIdle() net.Conn {
	r.mu.Lock()
	if len(r.waiting) == 0 {
		r.mu.Unlock()
		return nil
	}
	pending := r.waiting[0]
	r.waiting[0] = nil
	r.waiting = r.waiting[1:]
	close(pending.claimed)
	more := len(r.waiting) > 0
	r.mu.Unlock()
	if more {
		r.signalReady()
	}
	// Only the idle watcher reads from the socket. Stop it before giving
	// ownership to bridge(), otherwise the first RPC byte can be consumed.
	_ = pending.conn.SetReadDeadline(time.Now())
	<-pending.stopped
	_ = pending.conn.SetReadDeadline(time.Time{})
	r.mu.Lock()
	_, connected := r.peers[pending.conn]
	r.mu.Unlock()
	if !connected {
		return nil
	}
	return pending.conn
}
func (r *relay) accept() {
	slots := make(chan struct{}, rpcTunnelCapacity)
	for {
		upstream, err := r.listener.Accept()
		if err != nil {
			return
		}
		select {
		case slots <- struct{}{}:
		default:
			_ = upstream.Close()
			continue
		}
		go func() {
			defer func() { <-slots }()
			// A worker that is not connected must never stall model load indefinitely.
			var guest net.Conn
			timeout := time.NewTimer(rpcTunnelWait)
			defer timeout.Stop()
			// Idle clients that disconnected are reclaimed before capacity
			// checks; wake promptly when a healthy Guest reconnects.
			for guest == nil {
				guest = r.takeIdle()
				if guest != nil {
					break
				}
				select {
				case <-r.ready:
				case <-timeout.C:
					r.mu.Lock()
					r.timeouts++
					r.mu.Unlock()
					slog.Warn("RPC relay timed out waiting for an idle Guest tunnel",
						"guest_id", r.nodeID,
						"connected_tunnels", r.count(), "idle_tunnels", r.idleCount())
					_ = upstream.Close()
					return
				case <-r.closed:
					_ = upstream.Close()
					return
				}
			}
			// Tell the guest to dial its loopback-only native rpc-server.
			marker := nativeTunnelMarker(guest, rpcCompressionEnabled(r.trellis))
			_ = guest.SetWriteDeadline(time.Now().Add(rpcWriteTimeout))
			_, err := guest.Write([]byte{marker})
			_ = guest.SetWriteDeadline(time.Time{})
			if err != nil {
				upstream.Close()
				r.finish(guest)
				return
			}
			slog.Debug("RPC native request claimed Guest tunnel", "guest_id", r.nodeID)
			stream := guest
			if marker == compressedNativeMarker {
				stream = &framedConn{Conn: guest, stats: r}
			}
			bridgeTracked(upstream, stream, r)
			r.finish(guest)
		}()
	}
}

var rpcCopyBuffers = sync.Pool{
	New: func() any {
		buffer := make([]byte, 128<<10)
		return &buffer
	},
}

// relayWriter measures successfully forwarded bytes (not planned layer
// counts). Atomic counters avoid taking the relay queue mutex on writes.
type relayWriter struct {
	io.Writer
	relay   *relay
	toGuest bool
}

func (w relayWriter) Write(p []byte) (int, error) {
	n, err := w.Writer.Write(p)
	if n > 0 {
		logTransfer := false
		var sent uint64
		if w.toGuest {
			sent = w.relay.bytesToGuest.Add(uint64(n))
			before := sent - uint64(n)
			w.relay.writesToGuest.Add(1)
			// Never log individual model buffers. One event after 1 MiB,
			// then at 32 MiB boundaries is enough for stalled-load diagnosis.
			logTransfer = (before < 1<<20 && sent >= 1<<20) ||
				sent/(32<<20) > before/(32<<20)
		} else {
			w.relay.bytesFromGuest.Add(uint64(n))
			w.relay.writesFromGuest.Add(1)
		}
		w.relay.lastActivityMS.Store(time.Now().UnixMilli())
		if logTransfer {
			slog.Debug("RPC bytes forwarded Host to Guest", "guest_id", w.relay.nodeID,
				"total_bytes", sent, "total_mib", sent>>20)
		}
	}
	return n, err
}

// Bridge only forwards native GGML bytes; reuse bounded buffers so repeated
// tensor transfers do not allocate a new 32 KiB buffer per direction.
// Guest-side forwarding has no Host relay to measure.
func bridge(a, b net.Conn) { bridgeTracked(a, b, nil) }

func bridgeTracked(a, b net.Conn, stats *relay) {
	var once sync.Once
	var progress *rpcProgress
	var limit time.Duration
	var id uint64
	var changes <-chan struct{}
	if stats != nil {
		if !stats.opaque {
			limit = rpcResponseTimeout()
		}
		id, progress = stats.beginSession(limit > 0)
		changes = progress.changed
	}
	closeBoth := func(stalled bool) {
		once.Do(func() {
			if stats != nil {
				stats.endSession(id, stalled)
			}
			_ = a.Close()
			_ = b.Close()
		})
	}
	done := make(chan struct{}, 2)
	pump := func(dst, src net.Conn, toGuest bool) {
		buffer := rpcCopyBuffers.Get().(*[]byte)
		var out io.Writer = stallBoundWriter{conn: dst, timeout: rpcWriteTimeout}
		if stats != nil {
			out = relayWriter{Writer: out, relay: stats, toGuest: toGuest}
			if !stats.opaque {
				out = rpcObservedWriter{Writer: out, progress: progress, request: toGuest}
			}
		}
		_, _ = io.CopyBuffer(out, src, *buffer)
		rpcCopyBuffers.Put(buffer)
		closeBoth(false)
		done <- struct{}{}
	}
	go pump(a, b, false) // Guest -> Host
	go pump(b, a, true)  // Host -> Guest, including tensor uploads
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	var deadline <-chan time.Time
	for {
		select {
		case <-done:
			<-done
			return
		case <-changes:
		case <-deadline:
		}
		age, waiting := progress.stallAge(time.Now())
		switch {
		case !waiting:
			if timer != nil {
				timer.Stop()
			}
			deadline = nil
		case age >= limit:
			closeBoth(true)
			slog.Warn("RPC response watchdog expired", "guest_id", stats.nodeID, "timeout", limit)
			changes, deadline = nil, nil
		default:
			if timer == nil {
				timer = time.NewTimer(limit - age)
			} else {
				timer.Reset(limit - age)
			}
			deadline = timer.C
		}
	}
}
func (h *Hub) ReadyNodes() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]string{}
	for id, r := range h.nodes {
		if r.count() > 0 {
			out[id] = relayAddress(r.listener)
		}
	}
	return out
}

// IdleNodes is used to admit NEW model loads. Busy Guests remain connected
// but should not be selected for another load without an available RPC tunnel.
func (h *Hub) IdleNodes() map[string]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := map[string]string{}
	for id, r := range h.nodes {
		if r.idleCount() > 0 {
			out[id] = relayAddress(r.listener)
		}
	}
	return out
}
func (h *Hub) Remove(id string) {
	h.mu.Lock()
	r := h.nodes[id]
	delete(h.nodes, id)
	h.mu.Unlock()
	if r != nil {
		close(r.closed)
		r.mu.Lock()
		peers := make([]net.Conn, 0, len(r.peers))
		for c := range r.peers {
			peers = append(peers, c)
		}
		r.mu.Unlock()
		for _, c := range peers {
			r.finish(c)
		}
		_ = r.listener.Close()
		if r.socketDir != "" {
			_ = os.RemoveAll(r.socketDir)
		}
	}
}
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	ids := make([]string, 0, len(h.nodes))
	for id := range h.nodes {
		ids = append(ids, id)
	}
	h.mu.Unlock()
	for _, id := range ids {
		h.Remove(id)
	}
}

var ErrTunnelUnavailable = errors.New("RPC tunnel unavailable")

func ValidateRPCAddress(addr string) error {
	if strings.HasPrefix(addr, "unix:") {
		path := strings.TrimPrefix(addr, "unix:")
		if runtime.GOOS == "windows" || !filepath.IsAbs(path) || len(path) > 100 {
			return errors.New("invalid private Unix RPC socket path")
		}
		info, err := os.Stat(filepath.Dir(path))
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
			return errors.New("Unix RPC parent directory must be private (0700)")
		}
		return nil
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("RPC native endpoint must bind to loopback: %s", addr)
	}
	return nil
}

func (h *Hub) UseUnix() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.nodes) != 0 {
		return errors.New("RPC transport must be selected before Guests connect")
	}
	h.unix = true
	return nil
}
func relayAddress(listener net.Listener) string {
	if listener.Addr().Network() == "unix" {
		return "unix:" + listener.Addr().String()
	}
	return listener.Addr().String()
}
