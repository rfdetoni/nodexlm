package rpcmesh

import (
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func TestStallBoundWriterTimesOutBlockedWrite(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_, err := (stallBoundWriter{conn: a, timeout: 30 * time.Millisecond}).Write([]byte("blocked"))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("expected blocked write timeout, got %v", err)
	}
}

func TestStallBoundWriterLeavesIdleReadUsable(t *testing.T) {
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	done := make(chan error, 1)
	go func() {
		var first [1]byte
		if _, err := io.ReadFull(b, first[:]); err != nil {
			done <- err
			return
		}
		time.Sleep(60 * time.Millisecond)
		_, err := b.Write([]byte{2})
		done <- err
	}()
	if _, err := (stallBoundWriter{conn: a, timeout: 30 * time.Millisecond}).Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	_ = a.SetReadDeadline(time.Now().Add(time.Second))
	var result [1]byte
	if _, err := io.ReadFull(a, result[:]); err != nil || result[0] != 2 {
		t.Fatalf("idle read failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
