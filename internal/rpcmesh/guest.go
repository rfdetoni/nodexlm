// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package rpcmesh

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/netclient"
)

// ErrGuestCredentialsRejected requires re-pairing; automatic retries with an
// invalid token can never restore connectivity.
var ErrGuestCredentialsRejected = errors.New("RPC Guest credentials rejected")

// ErrTunnelCapacity is a transient, authenticated Host-side capacity limit.
var ErrTunnelCapacity = errors.New("RPC tunnel capacity exhausted")

// Connect creates one outgoing secure, pinned, authenticated connection from a
// Guest to its Host. Native RPC is contacted only when an inference starts.
func Connect(ctx context.Context, client *netclient.Client, rpcAddress string) error {
	if err := ValidateRPCAddress(rpcAddress); err != nil {
		return err
	}
	if client.NodeID == "" || client.Token == "" {
		return errors.New("Guest enrollment required")
	}
	u, err := url.Parse(client.Base)
	if err != nil || u.Scheme != "https" {
		return errors.New("RPC tunnels require HTTPS")
	}
	transport, ok := client.HTTP.Transport.(*http.Transport)
	if !ok {
		return ErrTunnelUnavailable
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, ServerName: u.Hostname()}
	if transport.TLSClientConfig != nil {
		cfg = transport.TLSClientConfig.Clone()
		cfg.ServerName = u.Hostname()
	}
	// The binary GGML relay uses HTTP/1.1 CONNECT followed by hijacking.
	// The REST client may have advertised "h2" on its shared TLS config.
	// Inheriting that ALPN breaks raw CONNECT: HTTP/2 SETTINGS is parsed as
	// a malformed HTTP/1.1 response. Keep pinned TLS verification unchanged.
	cfg.NextProtos = []string{"http/1.1"}
	cfg.ClientSessionCache = client.RPCSessionCache()
	d := &net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	raw, err := d.DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return err
	}
	configureTunnelKeepAlive(raw)
	secured := tls.Client(raw, cfg)
	// Bound TLS negotiation independently of the long-lived tunnel context.
	handshakeCtx, cancelHandshake := context.WithTimeout(ctx, 5*time.Second)
	err = secured.HandshakeContext(handshakeCtx)
	cancelHandshake()
	if err != nil {
		secured.Close()
		return fmt.Errorf("RPC TLS handshake: %w", err)
	}
	negotiated := secured.ConnectionState().NegotiatedProtocol
	if negotiated != "" && negotiated != "http/1.1" {
		secured.Close()
		return fmt.Errorf("RPC tunnel requires HTTP/1.1, TLS negotiated %q", negotiated)
	}
	defer secured.Close()
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		select {
		case <-ctx.Done():
			secured.Close()
		case <-finished:
		}
	}()
	// No user-controlled HTTP paths or header values are interpolated.
	req, err := http.NewRequest(http.MethodConnect, client.Base+"/v1/nodes/rpc/tunnel", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+client.Token)
	req.Header.Set("X-Nodex-Node", client.NodeID)
	// Advertise support without forcing compression on stock Hosts.
	// The authenticated Host selects the marker and may disable it.
	compression := rpcCompressionEnabled(true)
	caps := "directional-v1"
	if compression {
		caps += ",deflate-v1"
	}
	req.Header.Set("X-Nodex-RPC-Capabilities", caps)
	// A stalled Host must not consume a tunnel slot indefinitely during CONNECT.
	if err = secured.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		return err
	}
	if err = req.Write(secured); err != nil {
		return err
	}
	reader := bufio.NewReader(secured)
	response, err := http.ReadResponse(reader, req)
	if err != nil {
		return err
	}
	if response.StatusCode != http.StatusOK {
		switch response.StatusCode {
		case http.StatusUnauthorized, http.StatusForbidden:
			return fmt.Errorf("%w: HTTP %d", ErrGuestCredentialsRejected, response.StatusCode)
		case http.StatusServiceUnavailable:
			return fmt.Errorf("%w: HTTP %d", ErrTunnelCapacity, response.StatusCode)
		default:
			return fmt.Errorf("RPC tunnel refused: HTTP %d", response.StatusCode)
		}
	}
	if client.OnReady != nil {
		client.OnReady()
	}
	// The relay intentionally remains idle until model loading requests a slot.
	if err = secured.SetDeadline(time.Time{}); err != nil {
		return err
	}
	// Marker is sent by coordinator only when llama.cpp connects to the relay.
	marker, err := reader.ReadByte()
	if err != nil {
		return err
	}
	if marker == 2 || marker == 3 {
		_ = secured.SetDeadline(time.Now().Add(15 * time.Second))
		if err := echoBenchmark(reader, secured); err != nil {
			return err
		}
		if marker == 3 {
			return directionalGuest(reader, secured)
		}
		return nil
	}
	if marker != 1 && (marker != compressedNativeMarker || !compression) {
		return errors.New("invalid RPC relay handshake")
	}
	network, address := "tcp", rpcAddress
	if strings.HasPrefix(address, "unix:") {
		network = "unix"
		address = strings.TrimPrefix(address, "unix:")
	}
	native, err := net.DialTimeout(network, address, 3*time.Second)
	if err != nil {
		return fmt.Errorf("local rpc-server: %w", err)
	}
	defer native.Close()
	var stream net.Conn = &buffered{Conn: secured, reader: reader}
	if marker == compressedNativeMarker {
		stream = &framedConn{Conn: stream}
	}
	bridge(native, stream)
	return nil
}

type buffered struct {
	net.Conn
	reader *bufio.Reader
}

func (b *buffered) Read(p []byte) (int, error) { return b.reader.Read(p) }
