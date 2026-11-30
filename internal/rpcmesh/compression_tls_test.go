// SPDX-License-Identifier: AGPL-3.0-only
package rpcmesh

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

type countedTCP struct {
	net.Conn
	writes atomic.Uint64
	bytes  atomic.Uint64
}

func (c *countedTCP) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.writes.Add(1)
	c.bytes.Add(uint64(n))
	return n, err
}

func BenchmarkRPCFramingTLS(b *testing.B) {
	fixture := httptest.NewTLSServer(http.NotFoundHandler())
	defer fixture.Close()
	roots := x509.NewCertPool()
	roots.AddCert(fixture.Certificate())
	clientConfig := &tls.Config{RootCAs: roots, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS13}
	serverConfig := &tls.Config{Certificates: fixture.TLS.Certificates, MinVersion: tls.VersionTLS13}

	for _, compressed := range []bool{false, true} {
		input := bytes.Repeat([]byte{7}, maxRPCFrame)
		kind := "deflate"
		if !compressed {
			kind = "raw"
			rng := rand.New(rand.NewPCG(1, 2))
			for i := range input {
				input[i] = byte(rng.Uint32())
			}
		}
		recorded := &frameRecordingConn{}
		writer := &framedConn{Conn: recorded}
		if _, err := writer.Write(input); err != nil {
			b.Fatal(err)
		}
		frame := recorded.data.Bytes()
		if compressed == (len(frame) == len(input)+8) {
			b.Fatal("fixture did not produce the expected framing mode")
		}
		for _, hostToGuest := range []bool{true, false} {
			direction := "guest_to_host"
			if hostToGuest {
				direction = "host_to_guest"
			}
			for _, combined := range []bool{false, true} {
				mode := "split"
				if combined {
					mode = "combined"
				}
				b.Run(kind+"/"+direction+"/"+mode, func(b *testing.B) {
					benchmarkFrameWrites(b, clientConfig, serverConfig, frame, hostToGuest, combined)
				})
			}
		}
	}
}

func benchmarkFrameWrites(b *testing.B, clientConfig, serverConfig *tls.Config, frame []byte, hostToGuest, combined bool) {
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	defer listener.Close()
	guestConn, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		b.Fatal(err)
	}
	defer guestConn.Close()
	hostConn, err := listener.Accept()
	if err != nil {
		b.Fatal(err)
	}
	defer hostConn.Close()
	hostTCP, guestTCP := &countedTCP{Conn: hostConn}, &countedTCP{Conn: guestConn}
	host := tls.Server(hostTCP, serverConfig)
	guest := tls.Client(guestTCP, clientConfig)
	handshake := make(chan error, 1)
	go func() { handshake <- host.Handshake() }()
	if err := guest.Handshake(); err != nil {
		b.Fatal(err)
	}
	if err := <-handshake; err != nil {
		b.Fatal(err)
	}
	tx, rx, tcp := host, guest, hostTCP
	if !hostToGuest {
		tx, rx, tcp = guest, host, guestTCP
	}
	deadline := time.Now().Add(20 * time.Second)
	_ = tx.SetDeadline(deadline)
	_ = rx.SetDeadline(deadline)
	decoded := &framedConn{Conn: rx}
	done := make(chan error, 1)
	go func() {
		output := make([]byte, maxRPCFrame)
		for range b.N {
			if _, err := io.ReadFull(decoded, output); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	var buffer []byte
	tcp.writes.Store(0)
	tcp.bytes.Store(0)
	b.SetBytes(maxRPCFrame)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if combined {
			buffer = append(buffer[:0], frame[:8]...)
			buffer = append(buffer, frame[8:]...)
			err = writeRPCProbe(tx, buffer)
		} else {
			err = writeRPCProbe(tx, frame[:8])
			if err == nil {
				err = writeRPCProbe(tx, frame[8:])
			}
		}
		if err != nil {
			b.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		b.Fatal(err)
	}
	b.StopTimer()
	b.ReportMetric(float64(tcp.writes.Load())/float64(b.N), "tcp-writes/op")
	b.ReportMetric(float64(tcp.bytes.Load())/float64(b.N), "tcp-B/op")
}
