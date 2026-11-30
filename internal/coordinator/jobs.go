package coordinator

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

const renewableJobTTL = 40 * time.Second

type jobEvents struct {
	changed    chan struct{}
	frames     []json.RawMessage
	bytes      int
	leaseUntil time.Time
}

func (s *Server) expireJobLeaseLocked(j *protocol.Job, now time.Time) {
	if j == nil || j.Status != "running" && j.Status != "cancelled" {
		return
	}
	n, events := s.nodes[j.NodeID], s.events[j.ID]
	if n == nil || n.active != j.ID || events == nil || events.leaseUntil.IsZero() || now.Before(events.leaseUntil) {
		return
	}
	n.active, n.device.Busy = "", false
	if j.Status == "running" {
		j.Status, j.Error, j.Completed = "failed", "execution lease expired", &now
	}
	s.notifyLocked(j.ID)
}

func (s *Server) notifyLocked(id string) {
	if e := s.events[id]; e != nil {
		select {
		case e.changed <- struct{}{}:
		default:
		}
	}
}
func (s *Server) cancelLocked(id, reason string) {
	j := s.jobs[id]
	if j == nil || j.Status != "queued" && j.Status != "running" {
		return
	}
	now := time.Now()
	j.Status = "cancelled"
	j.Error = reason
	j.Completed = &now
	// Keep the node busy until it acknowledges cancellation or its lease expires;
	// otherwise another generation could be sent to the same native engine.
	if j.NodeID == "" {
		for i, q := range s.queue {
			if q == id {
				s.queue = append(s.queue[:i], s.queue[i+1:]...)
				break
			}
		}
	}
	s.notifyLocked(id)
}
func (s *Server) cancelJob(w http.ResponseWriter, r *http.Request) {
	if !s.adminOK(w, r) {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	id := r.PathValue("id")
	if s.jobs[id] == nil {
		fail(w, 404, "job not found")
		return
	}
	s.cancelLocked(id, "cancelled by client")
	respond(w, 200, s.jobs[id])
}
func (s *Server) nodeJob(w http.ResponseWriter, r *http.Request) {
	_, id := s.identify(r)
	if id == "" {
		fail(w, 401, "unauthorized")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.jobs[r.PathValue("id")]
	if j == nil || j.NodeID != id {
		fail(w, 404, "job not found")
		return
	}
	now := time.Now()
	s.expireJobLeaseLocked(j, now)
	if r.Method == http.MethodPost {
		n := s.nodes[id]
		if j.Status != "running" || j.RenewalSeconds == 0 || n == nil || n.active != j.ID {
			fail(w, http.StatusConflict, "job lease cannot be renewed")
			return
		}
		s.events[j.ID].leaseUntil = now.Add(renewableJobTTL)
		n.device.LastSeen = now
	}
	respond(w, 200, map[string]string{"status": j.Status})
}
func (s *Server) streamChunk(w http.ResponseWriter, r *http.Request) {
	_, id := s.identify(r)
	if id == "" {
		fail(w, 401, "unauthorized")
		return
	}
	var in struct {
		Data json.RawMessage `json:"data"`
	}
	if !parse(w, r, &in) {
		return
	}
	if len(in.Data) == 0 || len(in.Data) > 65536 {
		fail(w, 400, "invalid stream event")
		return
	}
	if bytes.IndexByte(in.Data, '\n') >= 0 || bytes.IndexByte(in.Data, '\r') >= 0 {
		var compact bytes.Buffer
		if err := json.Compact(&compact, in.Data); err != nil {
			fail(w, 400, "invalid stream event")
			return
		}
		in.Data = compact.Bytes()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	jid := r.PathValue("id")
	j := s.jobs[jid]
	s.expireJobLeaseLocked(j, time.Now())
	e := s.events[jid]
	n := s.nodes[id]
	if j == nil || n == nil || j.NodeID != id || n.active != jid || j.Status != "running" || !j.Request.Stream || e == nil {
		fail(w, 409, "job not streaming on this node")
		return
	}
	if e.bytes+len(in.Data) > maxBody/2 || len(e.frames) >= 128 {
		fail(w, 429, "stream buffer exceeded")
		return
	}
	e.bytes += len(in.Data)
	e.frames = append(e.frames, in.Data)
	s.notifyLocked(jid)
	w.WriteHeader(204)
}

func (s *Server) waitChat(w http.ResponseWriter, r *http.Request, id string, stream bool) {
	defer func() { s.mu.Lock(); s.cancelLocked(id, "client disconnected"); s.mu.Unlock() }()
	ctx := r.Context()
	started := false
	controller := http.NewResponseController(w)
	emit := func(payload []byte) error {
		if !started {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("X-Accel-Buffering", "no")
			started = true
		}
		_ = controller.SetWriteDeadline(time.Now().Add(15 * time.Second))
		defer controller.SetWriteDeadline(time.Time{})
		if _, err := fmt.Fprintf(w, "data: %s\n\n", payload); err != nil {
			return err
		}
		return controller.Flush()
	}
	for {
		s.mu.Lock()
		job := s.jobs[id]
		events := s.events[id]
		if job == nil || events == nil {
			s.mu.Unlock()
			return
		}
		j := *job
		frames := events.frames
		events.frames, events.bytes = nil, 0
		changed := events.changed
		s.mu.Unlock()
		for _, frame := range frames {
			if err := emit(frame); err != nil {
				return
			}
		}
		if j.Status == "completed" {
			if stream {
				_ = emit([]byte("[DONE]"))
			} else {
				respond(w, 200, map[string]any{"id": j.ID, "object": "chat.completion", "created": j.Created.Unix(), "model": j.Request.Model, "choices": []any{map[string]any{"index": 0, "message": map[string]string{"role": "assistant", "content": j.Result}, "finish_reason": "stop"}}})
			}
			return
		}
		if j.Status == "failed" || j.Status == "cancelled" {
			if started {
				raw, _ := json.Marshal(map[string]string{"error": j.Error})
				_ = emit(raw)
			} else {
				fail(w, 502, j.Error)
			}
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// QueueChat is called after the loopback dashboard has authenticated either
// an admin or its inference-only API credential.
func (s *Server) QueueChat(w http.ResponseWriter, r *http.Request, req protocol.ChatRequest) {
	job, err := s.queueJob(req)
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	s.waitChat(w, r, job.ID, req.Stream)
}
