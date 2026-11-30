package local

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestResidentNativeHealthDetectsFailureAndSkipsActiveRequests(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	engine, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	exit := &nativeProcessExit{done: make(chan struct{})}
	m := &Managed{processExit: exit, endpoint: engine, activeRequests: 1}
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.watchNativeHealth(exit, engine, "/health", BackendLlama, 10*time.Millisecond)
	}()
	defer func() {
		close(exit.done)
		<-done
	}()
	time.Sleep(35 * time.Millisecond)
	if calls.Load() != 0 {
		t.Fatal("active generation was probed")
	}
	m.mu.Lock()
	m.activeRequests = 0
	m.mu.Unlock()
	deadline := time.Now().Add(time.Second)
	for !m.NativeUnhealthy() {
		if time.Now().After(deadline) {
			t.Fatal("idle native failure was not detected")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if calls.Load() < 2 {
		t.Fatal("single readiness failure marked native runtime unhealthy")
	}
}

func TestNewRequestCancelsIdleNativeProbeWithoutWaiting(t *testing.T) {
	started, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
	}))
	defer server.Close()
	engine, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	exit := &nativeProcessExit{done: make(chan struct{})}
	m := &Managed{processExit: exit, endpoint: engine}
	done := make(chan struct{})
	go func() {
		defer close(done)
		m.watchNativeHealth(exit, engine, "/health", BackendLlama, 10*time.Millisecond)
	}()
	defer func() {
		close(exit.done)
		<-done
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("idle probe did not start")
	}
	m.mu.Lock()
	m.activeRequests++
	m.beginNativeRequestLocked()
	m.mu.Unlock()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("idle probe did not cancel when generation started")
	}
	if m.NativeUnhealthy() {
		t.Fatal("cancelled idle probe fenced healthy runtime")
	}
}
