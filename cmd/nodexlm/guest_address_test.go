package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/coordinator"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

func TestGuestAddressChangeRequiresCurrentAuthority(t *testing.T) {
	authority := coordinator.AuthoritySnapshot{ClusterID: "cluster", Epoch: 2, AuthorityPubKey: "paired-authority"}
	host := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/nodes/authority" || r.Header.Get("Authorization") != "Bearer node-token" ||
			r.Header.Get("X-Nodex-Node") != "node-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(authority)
	}))
	defer host.Close()
	digest := sha256.Sum256(host.Certificate().Raw)
	agent := config.Agent{Coordinator: "https://127.0.0.1:8442", CertificateFingerprint: hex.EncodeToString(digest[:]),
		Node: protocol.Credential{NodeID: "node-1", Token: "node-token", ClusterID: "cluster", Epoch: 1, AuthorityPubKey: "paired-authority"},
	}
	dir := filepath.Join(t.TempDir(), "guest")
	if err := config.SaveAgent(dir, agent); err != nil {
		t.Fatal(err)
	}
	if err := updateGuestAddress(dir, agent, host.URL); err == nil {
		t.Fatal("unrecognized authority epoch accepted")
	}
	saved, err := config.ReadAgent(dir)
	if err != nil || saved != agent {
		t.Fatal("failed move replaced enrolled credentials")
	}
	agent.Node.Epoch = 2
	if err := updateGuestAddress(dir, agent, host.URL); err != nil {
		t.Fatal(err)
	}
	saved, err = config.ReadAgent(dir)
	if err != nil || saved.Coordinator != host.URL || saved.Node != agent.Node ||
		saved.CertificateFingerprint != agent.CertificateFingerprint {
		t.Fatal("pinned address change modified credentials")
	}
}
