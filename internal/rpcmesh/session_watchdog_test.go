package rpcmesh

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func rpcTestRequest(cmd byte, payload int) []byte {
	b := make([]byte, 9+payload)
	b[0] = cmd
	binary.LittleEndian.PutUint64(b[1:], uint64(payload))
	return b
}

func rpcTestResponse(payload int) []byte {
	b := make([]byte, 8+payload)
	binary.LittleEndian.PutUint64(b, uint64(payload))
	return b
}

func TestRPCProgressTracksOnlyOutstandingResponses(t *testing.T) {
	p := &rpcProgress{}
	now := time.Now()
	hello := rpcTestRequest(14, 24)
	for _, b := range hello {
		p.observe(true, []byte{b}, now)
	}
	if age, _ := p.stallAge(now.Add(time.Minute)); age != time.Minute {
		t.Fatalf("outstanding hello age: %v", age)
	}
	response := rpcTestResponse(rpcHelloResponseSize)
	p.observe(false, response[:9], now.Add(time.Minute))
	if age, _ := p.stallAge(now.Add(time.Minute)); age != 0 {
		t.Fatalf("response progress ignored: %v", age)
	}
	p.observe(false, response[9:], now.Add(time.Minute))
	p.observe(true, append(rpcTestRequest(6, 32), rpcTestRequest(18, 64)...), now)
	if age, _ := p.stallAge(now.Add(time.Hour)); age != 0 {
		t.Fatalf("one-way upload/compute or idle timed out: %v", age)
	}
	p.observe(true, rpcTestRequest(8, 16), now)
	if age, _ := p.stallAge(now.Add(time.Minute)); age != time.Minute {
		t.Fatalf("missing native tensor-response stall: %v", age)
	}
	p.observe(false, rpcTestResponse(8), now.Add(time.Minute))
	if age, _ := p.stallAge(now.Add(time.Hour)); age != 0 {
		t.Fatalf("completed response remained pending: %v", age)
	}
}

func TestRPCProgressUnknownProtocolStaysTransparent(t *testing.T) {
	p := &rpcProgress{}
	now := time.Now()
	p.observe(true, rpcTestRequest(42, 0), now)
	p.observe(true, rpcTestRequest(14, 24), now)
	if age, _ := p.stallAge(now.Add(time.Hour)); age != 0 {
		t.Fatalf("unknown protocol must not trigger watchdog: %v", age)
	}
}

func TestRPCNativeSessionSnapshotDistinguishesReplacement(t *testing.T) {
	r := &relay{}
	first, _ := r.beginSession(false)
	second, _ := r.beginSession(false)
	r.endSession(first, false)
	third, _ := r.beginSession(false)
	ids, _ := r.sessionStats(time.Now())
	if ids != [8]uint64{second, third} {
		t.Fatalf("unexpected active session IDs: %v", ids)
	}
}

func TestBridgeWatchdogClosesBothSidesOnOutstandingRPC(t *testing.T) {
	t.Setenv("NODEXLM_RPC_RESPONSE_TIMEOUT", "1s")
	host, hostRelay := net.Pipe()
	guestRelay, guest := net.Pipe()
	defer host.Close()
	defer guest.Close()
	_ = host.SetDeadline(time.Now().Add(4 * time.Second))
	_ = guest.SetDeadline(time.Now().Add(4 * time.Second))
	r := &relay{}
	done := make(chan struct{})
	go func() {
		bridgeTracked(hostRelay, guestRelay, r)
		close(done)
	}()
	hello := rpcTestRequest(14, 24)
	read := make(chan error, 1)
	go func() {
		_, err := io.ReadFull(guest, make([]byte, len(hello)))
		read <- err
	}()
	if _, err := host.Write(hello); err != nil {
		t.Fatal(err)
	}
	if err := <-read; err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("watchdog did not terminate bridge")
	}
	if r.stalledSessions != 1 {
		t.Fatal("watchdog closure was not recorded")
	}
	if _, err := host.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("host side still open: %v", err)
	}
	if _, err := guest.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("guest side still open: %v", err)
	}
}

func TestRPCProgressDoesNotRefreshOldestReplyOnRequestTraffic(t *testing.T) {
	p := &rpcProgress{}
	start := time.Now()
	p.observe(true, rpcTestRequest(rpcHelloCommand, rpcHelloRequestSize), start)
	p.observe(false, rpcTestResponse(rpcHelloResponseSize), start)
	p.observe(true, rpcTestRequest(8, 16), start)
	p.observe(true, rpcTestRequest(6, 1024), start.Add(time.Minute))
	p.observe(true, rpcTestRequest(10, 256), start.Add(time.Minute))
	p.observe(true, rpcTestRequest(8, 16), start.Add(time.Minute))
	if age, armed := p.stallAge(start.Add(2 * time.Minute)); !armed || age != 2*time.Minute {
		t.Fatalf("later traffic hid the oldest pending reply: age=%v armed=%t", age, armed)
	}
	p.observe(false, rpcTestResponse(16), start.Add(2*time.Minute))
	if _, armed := p.stallAge(start.Add(time.Hour)); armed {
		t.Fatal("healthy graph can legitimately delay the following native reply")
	}
	p.observe(false, rpcTestResponse(16)[:9], start.Add(time.Hour))
	if age, armed := p.stallAge(start.Add(time.Hour + time.Second)); !armed || age != time.Second {
		t.Fatalf("expected a bounded transfer after confirmed graph completion: age=%v armed=%t", age, armed)
	}
}

func FuzzRPCProgressFragmentation(f *testing.F) {
	f.Add(rpcTestRequest(rpcHelloCommand, rpcHelloRequestSize), rpcTestResponse(rpcHelloResponseSize), uint8(1))
	f.Add(append(rpcTestRequest(rpcHelloCommand, rpcHelloRequestSize), rpcTestRequest(6, 1024)...), rpcTestResponse(rpcHelloResponseSize), uint8(79))
	f.Add([]byte{42, 7, 0, 0, 0, 0, 0, 0, 255}, []byte{255}, uint8(8))
	f.Fuzz(func(t *testing.T, requests, replies []byte, chunk uint8) {
		if len(requests)+len(replies) > 1<<16 {
			return
		}
		now := time.Now()
		whole := &rpcProgress{}
		whole.observe(true, requests, now)
		whole.observe(false, replies, now)
		fragmented := &rpcProgress{}
		feed := func(request bool, data []byte) {
			for len(data) != 0 {
				n := min(int(chunk)+1, len(data))
				fragmented.observe(request, data[:n], now)
				data = data[n:]
			}
		}
		feed(true, requests)
		feed(false, replies)
		if whole.disabled != fragmented.disabled ||
			(!whole.disabled && (whole.pending != fragmented.pending || whole.watching() != fragmented.watching())) {
			t.Fatal("observed protocol state changed with fragmentation")
		}
	})
}
