package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

// GenerateStream forwards complete OpenAI SSE events, preserving usage and
// finish reasons. A broken backend stream is an error, never a false [DONE].
func (e *Engine) GenerateStream(ctx context.Context, request protocol.ChatRequest, emit func([]byte) error) error {
	request.Stream = true
	raw, err := encodeChatPayload(request)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.BackendURL+"/v1/chat/completions", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if e.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+e.APIKey)
	}
	res, err := e.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 200))
		return fmt.Errorf("llama-server HTTP %d: %s", res.StatusCode, body)
	}
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		return errors.New("backend did not return an SSE stream")
	}
	scan := bufio.NewScanner(res.Body)
	scan.Buffer(make([]byte, 4096), 1<<20)
	var frame []byte
	send := func() (bool, error) {
		if frame == nil {
			return false, nil
		}
		payload := frame[len("data: "):]
		done := bytes.Equal(payload, []byte("[DONE]"))
		if !done {
			if bytes.IndexByte(payload, '\n') >= 0 {
				// OpenAI clients may expect one data field. Compact only multiline
				// JSON, preserving number literals and escaped string contents.
				compact := bytes.NewBuffer(append(make([]byte, 0, len(frame)+2), "data: "...))
				if err := json.Compact(compact, payload); err != nil {
					return false, errors.New("invalid backend SSE JSON")
				}
				frame = compact.Bytes()
			} else if !json.Valid(payload) {
				return false, errors.New("invalid backend SSE JSON")
			}
		}
		// The emitter may retain the slice. Never reuse an emitted frame.
		out := append(frame, '\n', '\n')
		frame = nil
		if err := emit(out); err != nil {
			return false, err
		}
		return done, nil
	}
	size := 0
	for scan.Scan() {
		line := scan.Bytes()
		size += len(line) + 1
		if size > 1<<20 {
			return errors.New("backend SSE event too large")
		}
		if len(line) == 0 {
			done, err := send()
			if err != nil {
				return err
			}
			if done {
				return nil
			}
			size = 0
			continue
		}
		if bytes.HasPrefix(line, []byte("data:")) {
			if frame == nil {
				frame = append([]byte(nil), "data: "...)
			} else {
				frame = append(frame, '\n')
			}
			frame = append(frame, bytes.TrimPrefix(line[len("data:"):], []byte(" "))...)
		}
	}
	if err := scan.Err(); err != nil {
		return err
	}
	return errors.New("backend stream ended before [DONE]")
}

func (m *Managed) withEndpoint(ctx context.Context, generate func(*Engine) error) error {
	// Dashboard admission bounds parallelism and waits for all cancelled
	// requests before closing the resident engine. Nonresident CLI remains serial.
	if m.KeepLoaded && m.ParallelSlots > 1 {
		m.mu.Lock()
		err := m.ensure(ctx)
		endpoint := m.endpoint
		if err == nil && m.unhealthy {
			err = protocol.ErrRuntimeUnhealthy
		}
		if err == nil {
			m.activeRequests++
			m.beginNativeRequestLocked()
		}
		m.mu.Unlock()
		if err != nil {
			return err
		}
		defer func() {
			m.mu.Lock()
			m.activeRequests--
			m.mu.Unlock()
		}()
		return generate(endpoint)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
	if err := m.ensure(ctx); err != nil {
		return err
	}
	if m.unhealthy {
		return protocol.ErrRuntimeUnhealthy
	}
	defer func() {
		if !m.KeepLoaded {
			if m.Idle <= 0 {
				m.stopLocked()
			} else {
				m.idleTimer = time.AfterFunc(m.Idle, func() { m.mu.Lock(); defer m.mu.Unlock(); m.stopLocked() })
			}
		}
	}()
	m.beginNativeRequestLocked()
	return generate(m.endpoint)
}
func (m *Managed) beginNativeRequestLocked() {
	m.requestSequence++
	if m.idleProbe != nil {
		m.idleProbe()
		m.idleProbe = nil
	}
}

func (m *Managed) GenerateStream(ctx context.Context, req protocol.ChatRequest, emit func([]byte) error) error {
	m.normalizeModel(&req)
	return m.withEndpoint(ctx, func(engine *Engine) error { return engine.GenerateStream(ctx, req, emit) })
}
func (m *Managed) Complete(ctx context.Context, req protocol.ChatRequest) (json.RawMessage, error) {
	m.normalizeModel(&req)
	var raw json.RawMessage
	err := m.withEndpoint(ctx, func(engine *Engine) error { var err error; raw, err = engine.Complete(ctx, req); return err })
	return raw, err
}
