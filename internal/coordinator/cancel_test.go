package coordinator

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestDisconnectedChatReclaimsQueue(t *testing.T) {
	s, _ := New(adminSecret, joinSecret)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m","messages":[{"role":"user","content":"test"}]}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+adminSecret)
	done := make(chan struct{})
	go func() { s.Handler().ServeHTTP(httptest.NewRecorder(), req); close(done) }()
	deadline := time.Now().Add(time.Second)
	for {
		s.mu.Lock()
		count := len(s.queue)
		s.mu.Unlock()
		if count > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not queued")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) != 0 {
		t.Fatal("disconnected job leaked queue capacity")
	}
	for _, j := range s.jobs {
		if j.Status != "cancelled" {
			t.Fatal(j.Status)
		}
	}
}
func TestRevokedWorkerCannotFinishJob(t *testing.T) {
	s, _ := New(adminSecret, joinSecret)
	out := call(t, s.Handler(), http.MethodPost, "/v1/nodes/enroll", joinSecret, "", protocol.Enrollment{Device: protocol.Device{Name: "test", Platform: "linux", CPUCount: 1, Models: []string{"m"}}})
	var cred protocol.Credential
	_ = json.Unmarshal(out.Body.Bytes(), &cred)
	job, _ := s.queueJob(protocol.ChatRequest{Model: "m"})
	res := call(t, s.Handler(), http.MethodPost, "/v1/nodes/lease", cred.Token, cred.NodeID, protocol.Device{Models: []string{"m"}})
	if res.Code != 200 {
		t.Fatal(res.Code)
	}
	call(t, s.Handler(), http.MethodDelete, "/v1/nodes/"+cred.NodeID, adminSecret, "", nil)
	res = call(t, s.Handler(), http.MethodPost, "/v1/nodes/result/"+job.ID, cred.Token, cred.NodeID, protocol.JobResult{Result: "late"})
	if res.Code != 401 {
		t.Fatal(res.Code)
	}
}

func TestRenewableJobLeaseCannotReviveOrPublishLateResult(t *testing.T) {
	s, _ := New(adminSecret, joinSecret)
	h := s.Handler()
	enrolled := call(t, h, http.MethodPost, "/v1/nodes/enroll", joinSecret, "", protocol.Enrollment{
		Device: protocol.Device{Name: "worker", Platform: "linux", CPUCount: 1},
	})
	var cred protocol.Credential
	if err := json.Unmarshal(enrolled.Body.Bytes(), &cred); err != nil {
		t.Fatal(err)
	}
	job, err := s.queueJob(protocol.ChatRequest{Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	res := call(t, h, http.MethodPost, "/v1/nodes/lease", cred.Token, cred.NodeID, protocol.Device{
		Models: []string{"m"}, RenewableJobLease: true,
	})
	var assignment protocol.Job
	if res.Code != 200 || json.Unmarshal(res.Body.Bytes(), &assignment) != nil || assignment.RenewalSeconds == 0 {
		t.Fatalf("renewable assignment failed: %d %s", res.Code, res.Body)
	}
	s.mu.Lock()
	s.events[job.ID].leaseUntil = time.Now().Add(time.Second)
	s.mu.Unlock()
	path := "/v1/nodes/jobs/" + job.ID + "/renew"
	if res := call(t, h, http.MethodPost, path, cred.Token, cred.NodeID, nil); res.Code != http.StatusOK {
		t.Fatalf("renewal failed: %d %s", res.Code, res.Body)
	}
	s.mu.Lock()
	extended := time.Until(s.events[job.ID].leaseUntil)
	s.events[job.ID].leaseUntil = time.Now().Add(-time.Second)
	s.mu.Unlock()
	if extended < renewableJobTTL/2 {
		t.Fatal("renewal did not extend the active assignment")
	}
	if res := call(t, h, http.MethodPost, path, cred.Token, cred.NodeID, nil); res.Code != http.StatusConflict {
		t.Fatalf("expired lease revived: %d", res.Code)
	}
	if res := call(t, h, http.MethodPost, "/v1/nodes/result/"+job.ID, cred.Token, cred.NodeID, protocol.JobResult{Result: "late"}); res.Code != http.StatusConflict {
		t.Fatalf("late result accepted: %d", res.Code)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.jobs[job.ID].Status != "failed" || s.nodes[cred.NodeID].active != "" {
		t.Fatal("expired assignment was not fenced and released")
	}
}
