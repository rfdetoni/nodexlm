// SPDX-License-Identifier: AGPL-3.0-only
package kittruntime

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"time"
)

// ProbeWorker is a real RPC v3 handshake, not merely a TCP listener check.
// The Guest verifies build/backend/full model before advertising readiness.
func ProbeWorker(conn net.Conn, key, backend, identity string) error {
	_ = conn.SetDeadline(time.Now().Add(120 * time.Second))
	put := func(b *bytes.Buffer, s string) {
		_ = binary.Write(b, binary.LittleEndian, uint32(len(s)))
		b.WriteString(s)
	}
	var body bytes.Buffer
	put(&body, "STRATA-RPC")
	_ = binary.Write(&body, binary.LittleEndian, uint32(RPCMajor))
	put(&body, key)
	put(&body, Version+":"+SourceCommit)
	frame := make([]byte, 5)
	binary.LittleEndian.PutUint32(frame, uint32(body.Len()))
	frame[4] = 1
	if _, err := conn.Write(append(frame, body.Bytes()...)); err != nil {
		return err
	}
	if _, err := io.ReadFull(conn, frame); err != nil {
		return err
	}
	size := binary.LittleEndian.Uint32(frame)
	if size > 4096 || size == 0 || frame[4] != 2 {
		return errors.New("worker rejected native HELLO")
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(conn, payload); err != nil {
		return err
	}
	r := bytes.NewReader(payload)
	var v uint32
	if err := binary.Read(r, binary.LittleEndian, &v); err != nil || v != RPCMajor {
		return errors.New("invalid native RPC version")
	}
	get := func() (string, error) {
		var n uint32
		if err := binary.Read(r, binary.LittleEndian, &n); err != nil || n > 1024 || int(n) > r.Len() {
			return "", errors.New("invalid native HELLO string")
		}
		b := make([]byte, n)
		_, err := io.ReadFull(r, b)
		return string(b), err
	}
	build, err := get()
	if err != nil || build != Version+":"+SourceCommit {
		return errors.New("native worker revision mismatch")
	}
	checkpoint, err := get()
	if err != nil || checkpoint != identity {
		return errors.New("native worker checkpoint identity mismatch")
	}
	var layers uint32
	var capacity uint64
	if binary.Read(r, binary.LittleEndian, &layers) != nil || binary.Read(r, binary.LittleEndian, &capacity) != nil || layers < 2 || capacity == 0 {
		return errors.New("native worker has no measured stage capacity")
	}
	kind, err := get()
	if err != nil || kind != backend {
		return errors.New("native worker backend mismatch")
	}
	device, err := get()
	if err != nil || device == "" || r.Len() != 0 {
		return errors.New("invalid native worker device")
	}
	return nil
}
