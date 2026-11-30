// SPDX-License-Identifier: AGPL-3.0-only
package rpcmesh

import (
	"bytes"
	"encoding/binary"
	"io"
	"math/rand/v2"
	"net"
	"testing"
	"time"
)

func TestCompressionNegotiationIsOptInAndLegacySafe(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	for _, tc := range []struct {
		header string
		on     bool
		want   byte
	}{
		{"", true, 1},
		{"directional-v1", true, 1},
		{"deflate-v10", true, 1},
		{"directional-v1,deflate-v1", false, 1},
		{"directional-v1,deflate-v1", true, compressedNativeMarker},
	} {
		if got := nativeTunnelMarker(negotiateTunnel(a, tc.header), tc.on); got != tc.want {
			t.Fatalf("%q enabled=%v: marker %d", tc.header, tc.on, got)
		}
	}
}

func TestFramedRPCPreservesMixedDataAndBoundsWire(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(3 * time.Second))
	_ = b.SetDeadline(time.Now().Add(3 * time.Second))
	stats := &relay{}
	sender := &framedConn{Conn: a, stats: stats}
	receiver := &framedConn{Conn: b}
	input := bytes.Repeat([]byte{42}, 2*maxRPCFrame)
	random := make([]byte, maxRPCFrame)
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	input = append(input, random...)
	input = append(input, []byte("control")...)
	done := make(chan error, 1)
	go func() {
		_, err := sender.Write(input)
		done <- err
	}()
	output := make([]byte, len(input))
	if _, err := io.ReadFull(receiver, output); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(input, output) {
		t.Fatal("RPC stream changed after compression")
	}
	if wire := stats.framedWireToGuest.Load(); wire >= uint64(len(input)) || wire < maxRPCFrame {
		t.Fatalf("unexpected wire byte count %d", wire)
	}
	if stats.framedNativeToGuest.Load() != uint64(len(input)) {
		t.Fatal("native byte accounting changed")
	}
}

func TestFramedRPCRejectsOversizedAndInvalidDeflate(t *testing.T) {
	for _, tc := range []struct {
		raw, wire uint32
		data      []byte
	}{
		{maxRPCFrame + 1, 1, nil},
		{0, 0, nil},
		{8, 9, nil},
		{128, 3, []byte{0xff, 0xff, 0xff}},
	} {
		a, b := net.Pipe()
		_ = b.SetDeadline(time.Now().Add(time.Second))
		go func() {
			defer a.Close()
			var header [8]byte
			binary.BigEndian.PutUint32(header[:4], tc.raw)
			binary.BigEndian.PutUint32(header[4:], tc.wire)
			if writeRPCProbe(a, header[:]) == nil && len(tc.data) > 0 {
				_ = writeRPCProbe(a, tc.data)
			}
		}()
		receiver := &framedConn{Conn: b}
		_, err := receiver.Read(make([]byte, 1))
		b.Close()
		if err == nil {
			t.Fatalf("accepted invalid frame %+v", tc)
		}
	}
}

func TestTrellisCompressionDefaultAndExplicitOverride(t *testing.T) {
	for _, tc := range []struct {
		value   string
		stock   bool
		trellis bool
	}{
		{"", false, true},
		{"auto", false, true},
		{"0", false, false},
		{"1", true, true},
	} {
		t.Setenv("NODEXLM_RPC_COMPRESSION", tc.value)
		if rpcCompressionEnabled(false) != tc.stock || rpcCompressionEnabled(true) != tc.trellis {
			t.Fatalf("incorrect compression default for %q", tc.value)
		}
	}
}

func TestCompressionSamplesAfterIncompressibleFrames(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(5 * time.Second))
	_ = b.SetDeadline(time.Now().Add(5 * time.Second))
	stats := &relay{}
	sender := &framedConn{Conn: a, stats: stats}
	receiver := &framedConn{Conn: b}
	random := make([]byte, maxRPCFrame)
	rng := rand.New(rand.NewPCG(5, 7))
	for i := range random {
		random[i] = byte(rng.Uint32())
	}
	input := append(append([]byte(nil), random...), random...)
	// Seven skipped frames followed by a compressible sample.
	input = append(input, bytes.Repeat([]byte{9}, 8*maxRPCFrame)...)
	done := make(chan error, 1)
	go func() {
		_, err := sender.Write(input)
		done <- err
	}()
	output := make([]byte, len(input))
	if _, err := io.ReadFull(receiver, output); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(input, output) || sender.rawFramesLeft != 0 || sender.compressionMisses != 0 {
		t.Fatal("adaptive framing did not recover without changing data")
	}
	wire := stats.framedWireToGuest.Load()
	if wire < 9*maxRPCFrame || wire >= uint64(len(input)) {
		t.Fatalf("expected nine raw frames and one compressed sample, got %d bytes", wire)
	}
}

type frameRecordingConn struct {
	net.Conn
	data   bytes.Buffer
	writes int
}

func (c *frameRecordingConn) Write(p []byte) (int, error) {
	c.writes++
	return c.data.Write(p)
}

func TestFramedRPCWritesHeaderAndPayloadTogether(t *testing.T) {
	conn := &frameRecordingConn{}
	sender := &framedConn{Conn: conn}
	input := bytes.Repeat([]byte{7}, 2*maxRPCFrame+1)
	if n, err := sender.Write(input); err != nil || n != len(input) {
		t.Fatalf("write: %d %v", n, err)
	}
	if conn.writes != 3 {
		t.Fatalf("expected one write per frame, got %d", conn.writes)
	}
	receiver := &framedConn{Conn: &frameInputConn{reader: bytes.NewReader(conn.data.Bytes())}}
	output := make([]byte, len(input))
	if _, err := io.ReadFull(receiver, output); err != nil || !bytes.Equal(input, output) {
		t.Fatalf("frame roundtrip failed: %v", err)
	}
}

type frameInputConn struct {
	net.Conn
	reader *bytes.Reader
}

func (c *frameInputConn) Read(p []byte) (int, error) { return c.reader.Read(p) }

func FuzzFramedRPCRead(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0, 0, 0, 1, 42})
	f.Add([]byte{0, 1, 0, 1, 0, 0, 0, 1})
	f.Add([]byte{0, 0, 0, 128, 0, 0, 0, 3, 255, 255, 255})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 2*(maxRPCFrame+8) {
			return
		}
		conn := &framedConn{Conn: &frameInputConn{reader: bytes.NewReader(data)}}
		out := make([]byte, maxRPCFrame)
		for range 2 {
			n, err := conn.Read(out)
			if n < 0 || n > len(out) {
				t.Fatalf("invalid read count: %d", n)
			}
			if err != nil {
				return
			}
			if n == 0 {
				t.Fatal("read made no progress")
			}
		}
	})
}
