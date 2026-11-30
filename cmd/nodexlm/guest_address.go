package main

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/coordinator"
	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/pairing"
)

// A manual address change preserves the existing credentials and authority.
func updateGuestAddress(dir string, agent config.Agent, address string) error {
	endpoint, err := pairing.LANOrigin(address)
	if err != nil {
		return err
	}
	if endpoint == agent.Coordinator {
		return nil
	}
	if agent.CertificateFingerprint == "" || agent.Node.ClusterID == "" ||
		agent.Node.AuthorityPubKey == "" || agent.Node.Epoch == 0 {
		return errors.New("changing the Host address requires a pinned enrollment with cluster authority")
	}
	client, err := netclient.New(endpoint, agent.Node.Token, agent.Node.NodeID)
	if err != nil {
		return err
	}
	defer client.HTTP.CloseIdleConnections()
	if err := client.UsePinnedCertificate(agent.CertificateFingerprint); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var authority coordinator.AuthoritySnapshot
	if _, err := client.Request(ctx, http.MethodGet, "/v1/nodes/authority", nil, &authority); err != nil {
		return errors.New("new address did not authenticate the enrolled Host")
	}
	if authority.ClusterID != agent.Node.ClusterID || authority.Epoch != agent.Node.Epoch ||
		authority.AuthorityPubKey != agent.Node.AuthorityPubKey {
		return errors.New("new address does not match the enrolled cluster authority")
	}
	agent.Coordinator = endpoint
	return config.SaveAgent(dir, agent)
}
