package coordinator

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func cancelledAdmissionLease(t *testing.T, h http.Handler, cred protocol.Credential, profile protocol.Device) {
	t.Helper()
	raw, err := json.Marshal(profile)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodPost, "/v1/nodes/lease", bytes.NewReader(raw)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+cred.Token)
	req.Header.Set("X-Nodex-Node", cred.NodeID)
	req.RemoteAddr = "127.0.0.1:22334"
	h.ServeHTTP(httptest.NewRecorder(), req)
}

func TestAdmissionCannotBeClearedByPartialLease(t *testing.T) {
	s, err := New(adminSecret, joinSecret)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.CloseRPC)
	h := s.Handler()
	profile := protocol.Device{Name: "phone", Platform: "android", CPUCount: 8, Models: []string{"tiny.gguf"}, DecisionModels: []string{"ollaya/laya:multilingual"}}
	enroll := call(t, h, "POST", "/v1/nodes/enroll", joinSecret, "", protocol.Enrollment{Device: profile})
	if enroll.Code != 201 {
		t.Fatal(enroll.Body.String())
	}
	var cred protocol.Credential
	if err := json.Unmarshal(enroll.Body.Bytes(), &cred); err != nil {
		t.Fatal(err)
	}
	job := call(t, h, "POST", "/v1/jobs", adminSecret, "", protocol.ChatRequest{Model: "tiny.gguf", Messages: []protocol.Message{{Role: "user", Content: "test"}}})
	if job.Code != 202 {
		t.Fatal(job.Body.String())
	}
	profile.Status = "draining"
	profile.UnavailableReason = "thermal"
	if out := call(t, h, "POST", "/v1/nodes/heartbeat", cred.Token, cred.NodeID, profile); out.Code != 200 {
		t.Fatal(out.Body.String())
	}
	cancelledAdmissionLease(t, h, cred, protocol.Device{Models: profile.Models, DecisionModels: profile.DecisionModels})
	d := s.DevicesSnapshot()[0]
	if d.Status != "draining" || d.UnavailableReason != "thermal" || d.Busy {
		t.Fatalf("partial lease overwrote local drain or took work: %+v", d)
	}

	hot, cool := 3, 1
	profile.Status, profile.UnavailableReason = "online", ""
	profile.ThermalStatus = &hot
	if out := call(t, h, "POST", "/v1/nodes/heartbeat", cred.Token, cred.NodeID, profile); out.Code != 200 {
		t.Fatal(out.Body.String())
	}
	profile.ThermalStatus = &cool
	if out := call(t, h, "POST", "/v1/nodes/heartbeat", cred.Token, cred.NodeID, profile); out.Code != 200 {
		t.Fatal(out.Body.String())
	}
	cancelledAdmissionLease(t, h, cred, protocol.Device{Models: profile.Models, DecisionModels: profile.DecisionModels})
	d = s.DevicesSnapshot()[0]
	if d.UnavailableReason != "thermal_cooldown" || d.Busy {
		t.Fatalf("cooldown bypassed: %+v", d)
	}
	if choices := s.decisionCandidates(profile.DecisionModels[0]); len(choices) != 0 {
		t.Fatalf("cooldown ignored by decision routing: %+v", choices)
	}
}
