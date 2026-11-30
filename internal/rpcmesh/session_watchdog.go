// SPDX-License-Identifier: AGPL-3.0-only
package rpcmesh

import (
	"encoding/binary"
	"io"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

var nativeSessionSequence atomic.Uint64

const defaultRPCResponseTimeout = 120 * time.Second

// The timeout applies only while a recognized, complete request awaits a
// response. Slow accelerators may opt into a longer per-operation bound.
// Zero disables this application watchdog, not TCP/write liveness.
func rpcResponseTimeout() time.Duration {
	raw := os.Getenv("NODEXLM_RPC_RESPONSE_TIMEOUT")
	if raw == "0" {
		return 0
	}
	if d, err := time.ParseDuration(raw); err == nil && d >= time.Second && d <= 30*time.Minute {
		return d
	}
	return defaultRPCResponseTimeout
}

// Both pinned GGML revisions use command/u64-length/payload requests and
// u64-length/payload responses. Only commands whose native handlers send a
// reply enter the outstanding count. Unknown framing disables observation;
// this diagnostic never modifies or rejects forwarded bytes.
type rpcProgress struct {
	mu           sync.Mutex
	disabled     bool
	hello        bool
	request      [9]byte
	requestUsed  int
	requestLeft  uint64
	expectReply  bool
	response     [8]byte
	responseUsed int
	responseLeft uint64
	pending      uint32
	last         time.Time
}

func rpcCommandReply(cmd byte) (reply, known bool) {
	switch cmd {
	case 0, 1, 2, 3, 7, 8, 9, 11, 13, 14, 15, 19, 20:
		return true, true
	case 4, 5, 6, 10, 12, 16, 17, 18, 21, 22:
		return false, true
	default:
		return false, false
	}
}

func (p *rpcProgress) observe(request bool, data []byte, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disabled || len(data) == 0 {
		return
	}
	p.last = now
	if request {
		for len(data) > 0 {
			if p.requestLeft == 0 && p.requestUsed < len(p.request) {
				n := copy(p.request[p.requestUsed:], data)
				p.requestUsed += n
				data = data[n:]
				if p.requestUsed != len(p.request) {
					return
				}
				cmd := p.request[0]
				size := binary.LittleEndian.Uint64(p.request[1:])
				reply, known := rpcCommandReply(cmd)
				if !known || size > 1<<50 || (!p.hello && (cmd != 14 || size != 24)) ||
					(p.hello && cmd == 14) {
					p.disabled = true
					return
				}
				p.hello = true
				p.expectReply = reply
				p.requestLeft = size
			}
			n := min(uint64(len(data)), p.requestLeft)
			p.requestLeft -= n
			data = data[int(n):]
			if p.requestLeft == 0 {
				p.requestUsed = 0
				if p.expectReply {
					if p.pending >= 1024 {
						p.disabled = true
						return
					}
					p.pending++
				}
			}
		}
		return
	}
	for len(data) > 0 {
		if !p.hello || p.pending == 0 {
			p.disabled = true
			return
		}
		if p.responseLeft == 0 && p.responseUsed < len(p.response) {
			n := copy(p.response[p.responseUsed:], data)
			p.responseUsed += n
			data = data[n:]
			if p.responseUsed != len(p.response) {
				return
			}
			p.responseLeft = binary.LittleEndian.Uint64(p.response[:])
			if p.responseLeft > 1<<50 {
				p.disabled = true
				return
			}
		}
		n := min(uint64(len(data)), p.responseLeft)
		p.responseLeft -= n
		data = data[int(n):]
		if p.responseLeft == 0 {
			p.responseUsed = 0
			p.pending--
		}
	}
}

func (p *rpcProgress) stallAge(now time.Time) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.disabled || p.pending == 0 {
		return 0
	}
	return max(0, now.Sub(p.last))
}

// Observe before writing: the response pump can run as soon as the last
// request byte leaves the writer, before that Write returns.
type rpcObservedWriter struct {
	io.Writer
	progress *rpcProgress
	request  bool
}

func (w rpcObservedWriter) Write(b []byte) (int, error) {
	w.progress.observe(w.request, b, time.Now())
	return w.Writer.Write(b)
}

func (r *relay) beginSession() (uint64, *rpcProgress) {
	id, p := nativeSessionSequence.Add(1), &rpcProgress{}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = make(map[uint64]*rpcProgress)
	}
	r.sessions[id] = p
	return id, p
}

func (r *relay) endSession(id uint64) {
	r.mu.Lock()
	delete(r.sessions, id)
	r.mu.Unlock()
}

// Caller owns relay.mu. Benchmark tunnels never enter this map.
func (r *relay) sessionStats(now time.Time) (ids [8]uint64, stallSeconds uint64) {
	i := 0
	for id, p := range r.sessions {
		if i < len(ids) {
			ids[i] = id
			i++
		}
		stallSeconds = max(stallSeconds, uint64(p.stallAge(now)/time.Second))
	}
	slices.Sort(ids[:i])
	return
}
