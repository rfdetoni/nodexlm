// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package coordinator

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/llamaruntime"
	"github.com/rfdetoni/nodexlm/internal/pairing"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/requestlog"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

const (
	maxBody        = 1 << 20
	leaseWait      = 20 * time.Second
	heartbeatGrace = 65 * time.Second
	queuedJobTTL   = 4 * time.Minute
	legacyJobTTL   = 4 * time.Minute
)

type nodeState struct {
	device       protocol.Device
	admission    protocol.ComputeAdmission
	credential   [32]byte
	signal       chan struct{}
	active       string
	decisionSeen time.Time
	decisionEWMA time.Duration
	cachePeer    *peerCacheEntry
}

type Server struct {
	mu                 sync.Mutex
	buildCommit        string
	buildVersion       string
	trellisRPC         bool
	admin              [32]byte
	enrollment         [32]byte
	clusterID          string
	epoch              uint64
	authorityPriv      ed25519.PrivateKey
	authorityPub       ed25519.PublicKey
	revokedNodes       map[string]uint64
	allowLoopbackPeers bool
	nodes              map[string]*nodeState
	jobs               map[string]*protocol.Job
	queue              []string
	events             map[string]*jobEvents
	measurements       map[string][]rpcmesh.Measurement
	decisionTimings    map[string][]time.Duration
	logger             *slog.Logger
	storePath          string
	pair               *pairing.Session
	certDER            []byte
	rpcHub             *rpcmesh.Hub
	kittHub            *rpcmesh.Hub
	kitt               *kittPlacement
	rpcMicrobench      func(string)
	rpcDrain           func(string)
	modelCacheDir      string
	modelCacheSlots    chan struct{}
	draining           bool
	fenced             bool
	handoff            HandoffState
}

func New(adminToken, enrollmentToken string) (*Server, error) {
	if len(adminToken) < 32 || len(enrollmentToken) < 32 || adminToken == enrollmentToken {
		return nil, errors.New("admin and enrollment tokens must be distinct, at least 32 characters each")
	}
	clusterID, epoch, pub, priv, err := newAuthorityIdentity()
	if err != nil {
		return nil, err
	}
	return &Server{
		admin:              sha256.Sum256([]byte(adminToken)),
		enrollment:         sha256.Sum256([]byte(enrollmentToken)),
		clusterID:          clusterID,
		epoch:              epoch,
		authorityPriv:      priv,
		authorityPub:       pub,
		revokedNodes:       map[string]uint64{},
		allowLoopbackPeers: os.Getenv("NODEXLM_P2P_ALLOW_LOOPBACK") == "1",
		measurements:       map[string][]rpcmesh.Measurement{},
		decisionTimings:    map[string][]time.Duration{},
		events:             map[string]*jobEvents{},
		nodes:              map[string]*nodeState{},
		jobs:               map[string]*protocol.Job{},
		logger:             slog.Default(),
		rpcHub:             rpcmesh.NewHub(),
		kittHub:            rpcmesh.NewOpaqueHub(),
		modelCacheSlots:    make(chan struct{}, 4),
	}, nil
}

// RequireBuild binds released workers to the exact Host source revision.
// Local developer/test builds without a release identity remain testable.
func (s *Server) RequireBuild(commit, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if protocol.ValidBuildCommit(commit) {
		s.buildCommit, s.buildVersion = commit, version
	}
}

func (s *Server) updateDirective(commit string) protocol.UpdateDirective {
	return protocol.UpdateDirective{RequiredBuildCommit: s.buildCommit, RequiredVersion: s.buildVersion, UpdateRequired: s.buildCommit != "" && commit != s.buildCommit}
}

// Readiness refers to the control plane. An unloaded model is a valid Host state.
func (s *Server) readiness(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	ready := !s.draining && !s.fenced
	s.mu.Unlock()
	if !ready {
		respond(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable"})
		return
	}
	respond(w, http.StatusOK, map[string]string{"status": "ready"})
}

// Handler includes administrative endpoints and must only be exposed on localhost.
func (s *Server) Handler() http.Handler { return s.handler(true) }

// LANHandler is limited to authenticated Guest and pairing traffic.
// Administrative endpoints are only served by the loopback dashboard.
func (s *Server) LANHandler() http.Handler { return s.handler(false) }

func (s *Server) handler(administrative bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	if administrative {
		mux.HandleFunc("GET /readyz", s.readiness)
	}
	mux.HandleFunc("POST /v1/nodes/enroll", s.enroll)
	mux.HandleFunc("GET /v1/pairing/offer", s.pairingOffer)
	if administrative {
		mux.HandleFunc("POST /v1/pairing/start", s.pairingStart)
		mux.HandleFunc("POST /v1/pairing/invitation", s.pairingNewInvitation)
	}
	mux.HandleFunc("POST /v1/pairing/enroll", s.pairingEnroll)
	mux.HandleFunc("POST /v1/nodes/heartbeat", s.heartbeat)
	mux.HandleFunc("GET /v1/nodes/authority", s.nodeAuthority)
	mux.HandleFunc("GET /v1/nodes/catalog", s.modelCatalog)
	mux.HandleFunc("POST /v1/nodes/cache/announce", s.announcePeerCache)
	mux.HandleFunc("GET /v1/nodes/cache/peers/{sha256}", s.peerCacheLookup)
	mux.HandleFunc("GET /v1/nodes/cache/{sha256}", s.nodeModelCache)
	mux.HandleFunc("GET /v1/nodes/kitt/model/{sha256}", s.nodeKittModel)
	mux.HandleFunc("POST /v1/nodes/lease", s.lease)
	mux.HandleFunc("CONNECT /v1/nodes/rpc/tunnel", s.rpcTunnel)
	mux.HandleFunc("POST /v1/nodes/result/{id}", s.result)
	mux.HandleFunc("GET /v1/nodes/jobs/{id}", s.nodeJob)
	mux.HandleFunc("POST /v1/nodes/jobs/{id}/renew", s.nodeJob)
	mux.HandleFunc(jobStreamPattern, s.uploadJobStream)
	if administrative {
		mux.HandleFunc("GET /v1/nodes", s.listNodes)
		mux.HandleFunc("GET /metrics", s.Metrics)
		mux.HandleFunc("GET /v1/models", s.models)
		mux.HandleFunc("POST /v1/bench/{id}", s.bench)
		mux.HandleFunc("DELETE /v1/nodes/{id}", s.revokeNode)
		mux.HandleFunc("POST /v1/jobs", s.submit)
		mux.HandleFunc("GET /v1/jobs/{id}", s.getJob)
		mux.HandleFunc("DELETE /v1/jobs/{id}", s.cancelJob)
		mux.HandleFunc("POST /v1/chat/completions", s.chat)
		mux.HandleFunc("POST /v1/handoff/plan", s.handoffPlanHTTP)
		mux.HandleFunc("POST /v1/handoff/start", s.handoffStartHTTP)
		mux.HandleFunc("GET /v1/handoff/status", s.handoffStatusHTTP)
		mux.HandleFunc("POST /v1/handoff/cancel", s.handoffCancelHTTP)
		mux.HandleFunc("POST /v1/handoff/rollback", s.handoffRollbackHTTP)
		mux.HandleFunc("POST /v1/handoff/verify", s.handoffVerifyHTTP)
	}
	return requestlog.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.Method != "GET" {
			if _, pattern := mux.Handler(r); pattern != jobStreamPattern {
				r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			}
		}
		mux.ServeHTTP(w, r)
	}))
}

func auth(r *http.Request, sum [32]byte) bool {
	v := r.Header.Get("Authorization")
	if !strings.HasPrefix(v, "Bearer ") {
		return false
	}
	candidate := sha256.Sum256([]byte(strings.TrimPrefix(v, "Bearer ")))
	return subtle.ConstantTimeCompare(candidate[:], sum[:]) == 1
}

func (s *Server) adminOK(w http.ResponseWriter, r *http.Request) bool {
	if auth(r, s.admin) {
		return true
	}
	fail(w, http.StatusUnauthorized, "unauthorized")
	return false
}

func parse(w http.ResponseWriter, r *http.Request, out any) bool {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		fail(w, http.StatusBadRequest, "invalid JSON or body too large")
		return false
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		fail(w, http.StatusBadRequest, "unexpected trailing JSON data")
		return false
	}
	return true
}

func respond(w http.ResponseWriter, status int, obj any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(obj)
}
func fail(w http.ResponseWriter, status int, msg string) {
	respond(w, status, map[string]string{"error": msg})
}

func token() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func (s *Server) enroll(w http.ResponseWriter, r *http.Request) {
	if !auth(r, s.enrollment) {
		fail(w, 401, "invalid join credential")
		return
	}
	var req protocol.Enrollment
	if !parse(w, r, &req) {
		return
	}
	if !validDevice(req.Device) {
		fail(w, 400, "invalid node profile")
		return
	}
	s.register(w, req.Device)
}

// Validates every externally supplied resource field before it is persisted
// or included in memory planning. Server-owned identity/status are overwritten.
func validDevice(d protocol.Device) bool {
	if d.Runtime.KittGPUScopedStageV1 != "" && !protocol.ValidBuildCommit(d.Runtime.KittGPUScopedStageV1) {
		return false
	}
	if d.Runtime.KittCPUThreads < 0 || d.Runtime.KittCPUThreads > 8 ||
		(d.Runtime.KittCPUThreads != 0 && d.Platform != "android") {
		return false
	}
	if (d.Runtime.KittModelSHA256 != "" && !protocol.IsSHA256Hex(d.Runtime.KittModelSHA256)) || (d.Runtime.KittBackend != "" && d.Runtime.KittBackend != "cpu" && d.Runtime.KittBackend != "cuda" && d.Runtime.KittBackend != "vulkan" && d.Runtime.KittBackend != "hip") || len(d.Name) == 0 || len(d.Name) > 100 || len(d.AppVersion) > 80 || (d.BuildCommit != "" && !protocol.ValidBuildCommit(d.BuildCommit)) ||
		len(d.Platform) == 0 || len(d.Platform) > 30 ||
		len(d.Architecture) > 100 || len(d.Models) > 128 || len(d.DecisionModels) > 32 ||
		len(d.GPUs) > 16 || d.CPUCount < 1 || d.CPUCount > 4096 ||
		d.RAMBytes > 1<<50 || d.AvailableRAMBytes > d.RAMBytes ||
		d.MaxContributionBytes > 1<<50 || d.MemoryReserveBytes > 1<<50 ||
		!validMobileTelemetry(d) || !validUsage(d.CPUUsagePercent) || (d.RAMUsedBytes != nil && *d.RAMUsedBytes > d.RAMBytes) ||
		len(d.Runtime.Engine) > 80 || len(d.Runtime.Version) > 80 || len(d.Runtime.RPCSourceCommit) > 64 ||
		d.Runtime.RPCProtocolMajor < 0 || d.Runtime.RPCProtocolMajor > 255 ||
		d.Runtime.RPCProtocolMinor < 0 || d.Runtime.RPCProtocolMinor > 255 ||
		d.Runtime.RPCProtocolPatch < 0 || d.Runtime.RPCProtocolPatch > 255 ||
		!validRPCDeviceTopology(d.Runtime.RPCDevices) ||
		(d.PeerPubKey != "" && !protocol.ValidPeerPubKey(d.PeerPubKey)) ||
		len(d.UnavailableReason) > 128 {
		return false
	}
	for _, m := range d.Models {
		if len(m) < 1 || len(m) > 256 {
			return false
		}
	}
	for _, m := range d.DecisionModels {
		if !ValidDecisionModel(m) || m == "*" {
			return false
		}
	}
	for _, gpu := range d.GPUs {
		if len(gpu.DeviceID) > 128 || len(gpu.Name) > 128 || len(gpu.Vendor) > 80 || len(gpu.DriverVersion) > 128 ||
			(gpu.MemoryType != "" && gpu.MemoryType != "shared" && gpu.MemoryType != "dedicated" && gpu.MemoryType != "unknown") ||
			gpu.VRAMBytes > 1<<50 || gpu.FreeVRAMBytes > gpu.VRAMBytes ||
			!validUsage(gpu.UsagePercent) || (gpu.VRAMUsedBytes != nil && *gpu.VRAMUsedBytes > gpu.VRAMBytes) {
			return false
		}
	}
	return true
}

// At most 16 GPU devices followed by one CPU, matching the native worker.
func validRPCDeviceTopology(kinds []string) bool {
	if len(kinds) > 17 {
		return false
	}
	gpus := 0
	for i, kind := range kinds {
		switch kind {
		case "gpu":
			gpus++
		case "cpu":
			if i != len(kinds)-1 {
				return false
			}
		default:
			return false
		}
	}
	return gpus <= 16
}

func validMobileTelemetry(d protocol.Device) bool {
	return (d.BatteryPercent == nil || (*d.BatteryPercent >= 0 && *d.BatteryPercent <= 100)) &&
		(d.ThermalStatus == nil || (*d.ThermalStatus >= 0 && *d.ThermalStatus <= 6)) &&
		(d.ThermalHeadroom == nil || (*d.ThermalHeadroom >= 0 && *d.ThermalHeadroom <= 10))
}

// Zero is a measured idle sample; nil means unavailable.
func validUsage(value *float64) bool {
	return value == nil || (*value >= 0 && *value <= 100)
}

func (s *Server) register(w http.ResponseWriter, d protocol.Device) {
	id, err := token()
	if err != nil {
		fail(w, 500, "identity generation failed")
		return
	}
	secret, err := token()
	if err != nil {
		fail(w, 500, "identity generation failed")
		return
	}
	d.ID = id
	for i := range d.GPUs {
		if d.GPUs[i].DeviceID == "" {
			d.GPUs[i].DeviceID = fmt.Sprintf("%s:gpu:%d", id, i)
		}
	}
	d.LastSeen = time.Now()
	d.Status = "online"
	d.Busy = false
	s.mu.Lock()
	s.nodes[id] = &nodeState{device: d, credential: sha256.Sum256([]byte(secret)), signal: make(chan struct{}, 1)}
	s.nodes[id].admission.Observe(d, d.LastSeen)
	if len(d.DecisionModels) > 0 {
		s.nodes[id].decisionSeen = time.Now()
	}
	if err := s.saveLocked(); err != nil {
		delete(s.nodes, id)
		s.mu.Unlock()
		fail(w, 500, "could not persist node")
		return
	}
	authInfo := s.authoritySnapshotLocked()
	s.mu.Unlock()
	respond(w, 201, protocol.Credential{
		NodeID:          id,
		Token:           secret,
		ClusterID:       authInfo.ClusterID,
		Epoch:           authInfo.Epoch,
		AuthorityPubKey: authInfo.AuthorityPubKey,
	})
}

func (s *Server) identify(r *http.Request) (*nodeState, string) {
	id := r.Header.Get("X-Nodex-Node")
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[id]
	if n == nil || !auth(r, n.credential) {
		return nil, ""
	}
	return n, id
}

func (s *Server) lease(w http.ResponseWriter, r *http.Request) {
	n, id := s.identify(r)
	if n == nil {
		fail(w, 401, "unauthorized")
		return
	}
	// Guests send a full Device profile on lease; only resource fields are
	// applied, and server-owned identity/status are never trusted.
	var req protocol.Device
	if !parse(w, r, &req) {
		return
	}
	if len(req.AppVersion) > 80 || (req.BuildCommit != "" && !protocol.ValidBuildCommit(req.BuildCommit)) || len(req.Models) > 128 || len(req.DecisionModels) > 32 || len(req.GPUs) > 16 ||
		req.RAMBytes > 1<<50 || req.AvailableRAMBytes > req.RAMBytes ||
		req.MaxContributionBytes > 1<<50 || req.MemoryReserveBytes > 1<<50 ||
		!validMobileTelemetry(req) || !validUsage(req.CPUUsagePercent) || (req.RAMUsedBytes != nil && *req.RAMUsedBytes > req.RAMBytes) ||
		len(req.Runtime.Engine) > 80 || len(req.Runtime.Version) > 80 || len(req.Runtime.RPCSourceCommit) > 64 ||
		req.Runtime.RPCProtocolMajor < 0 || req.Runtime.RPCProtocolMajor > 255 ||
		req.Runtime.RPCProtocolMinor < 0 || req.Runtime.RPCProtocolMinor > 255 ||
		req.Runtime.RPCProtocolPatch < 0 || req.Runtime.RPCProtocolPatch > 255 ||
		!validRPCDeviceTopology(req.Runtime.RPCDevices) {
		fail(w, 400, "invalid node resources")
		return
	}
	for _, model := range req.Models {
		if len(model) == 0 || len(model) > 256 {
			fail(w, 400, "invalid model filename")
			return
		}
	}
	for _, model := range req.DecisionModels {
		if !ValidDecisionModel(model) || model == "*" {
			fail(w, 400, "invalid decision model")
			return
		}
	}
	for _, gpu := range req.GPUs {
		if len(gpu.Name) > 128 || len(gpu.Vendor) > 80 || len(gpu.DriverVersion) > 128 ||
			(gpu.MemoryType != "" && gpu.MemoryType != "shared" && gpu.MemoryType != "dedicated" && gpu.MemoryType != "unknown") ||
			gpu.VRAMBytes > 1<<50 || gpu.FreeVRAMBytes > gpu.VRAMBytes ||
			!validUsage(gpu.UsagePercent) || (gpu.VRAMUsedBytes != nil && *gpu.VRAMUsedBytes > gpu.VRAMBytes) {
			fail(w, 400, "invalid GPU resource report")
			return
		}
	}
	deadline := time.NewTimer(leaseWait)
	defer deadline.Stop()
	observed := false
	for {
		s.mu.Lock()
		if s.nodes[id] != n {
			s.mu.Unlock()
			fail(w, 401, "node authorization revoked")
			return
		}
		if s.fenced {
			s.mu.Unlock()
			fail(w, http.StatusConflict, "coordinator fenced at newer epoch")
			return
		}
		if !observed {
			n.device.LastSeen = time.Now()
			n.device.BuildCommit, n.device.AppVersion = req.BuildCommit, req.AppVersion
		}
		directive := s.updateDirective(req.BuildCommit)
		if directive.UpdateRequired {
			if !observed {
				n.device.Status = "updating"
				n.device.UnavailableReason = "build_mismatch"
			}
			s.mu.Unlock()
			respond(w, 200, directive)
			return
		}
		// A long-poll wakeup is not a fresh telemetry report. Do not replay
		// stale resource data over a newer authenticated heartbeat.
		if !observed {
			// A partial lease cannot revoke the Guest's own drain announcement.
			if n.device.Status != "draining" {
				n.device.Status = "online"
				n.device.UnavailableReason = ""
			}
			n.device.Models = append([]string(nil), req.Models...)
			n.device.DecisionModels = append([]string(nil), req.DecisionModels...)
			if len(req.DecisionModels) > 0 {
				n.decisionSeen = time.Now()
			} else {
				n.decisionSeen = time.Time{}
			}
			// Lease updates are partial and may come from older Guest clients.
			// Keep the most recent measured values when the lease omits them.
			if req.CPUUsagePercent != nil {
				n.device.CPUUsagePercent = req.CPUUsagePercent
			}
			if req.RAMUsedBytes != nil {
				n.device.RAMUsedBytes = req.RAMUsedBytes
			}
			if req.RAMBytes > 0 && req.RAMBytes < 1<<50 && req.AvailableRAMBytes <= req.RAMBytes {
				n.device.RAMBytes = req.RAMBytes
				n.device.AvailableRAMBytes = req.AvailableRAMBytes
				n.device.MaxContributionBytes = req.MaxContributionBytes
				n.device.MemoryReserveBytes = req.MemoryReserveBytes
			}
			if req.BatteryPercent != nil {
				n.device.BatteryPercent = req.BatteryPercent
			}
			if req.Charging != nil {
				n.device.Charging = req.Charging
			}
			if req.ThermalStatus != nil {
				n.device.ThermalStatus = req.ThermalStatus
			}
			if req.ThermalHeadroom != nil {
				n.device.ThermalHeadroom = req.ThermalHeadroom
			}
			if req.GPUs != nil {
				valid := true
				for _, gpu := range req.GPUs {
					if gpu.VRAMBytes > 1<<50 || gpu.FreeVRAMBytes > gpu.VRAMBytes || len(gpu.Name) > 128 ||
						!validUsage(gpu.UsagePercent) || (gpu.VRAMUsedBytes != nil && *gpu.VRAMUsedBytes > gpu.VRAMBytes) {
						valid = false
						break
					}
				}
				if valid {
					n.device.GPUs = append([]protocol.GPUDevice(nil), req.GPUs...)
				}
			}
			if req.Runtime.TrellisAndroidCandidate && n.device.Platform == "android" {
				n.device.Runtime.TrellisAndroidCandidate = true
			}
			if req.Runtime.Engine != "" {
				if rpcIdentityChanged(n.device.Runtime, req.Runtime) {
					s.removeRPCNode(id)
				}
				n.device.Runtime.TrellisAndroidCandidate = req.Runtime.TrellisAndroidCandidate
				n.device.Runtime.Installed = req.Runtime.Installed
				n.device.Runtime.Engine = req.Runtime.Engine
				n.device.Runtime.Version = req.Runtime.Version
				n.device.Runtime.RPCSourceCommit = req.Runtime.RPCSourceCommit
				n.device.Runtime.KittModelSHA256 = req.Runtime.KittModelSHA256
				n.device.Runtime.KittBackend = req.Runtime.KittBackend
				n.device.Runtime.KittRPCCPUCandidate = req.Runtime.KittRPCCPUCandidate
				n.device.Runtime.KittRPCAndroidCandidate = req.Runtime.KittRPCAndroidCandidate
				n.device.Runtime.KittRPCDesktopCandidate = req.Runtime.KittRPCDesktopCandidate
				n.device.Runtime.KittRPCVulkanCandidate = req.Runtime.KittRPCVulkanCandidate
				n.device.Runtime.KittGPUScopedStageV1 = req.Runtime.KittGPUScopedStageV1
				n.device.Runtime.RPCProtocolMajor = req.Runtime.RPCProtocolMajor
				n.device.Runtime.RPCProtocolMinor = req.Runtime.RPCProtocolMinor
				n.device.Runtime.RPCProtocolPatch = req.Runtime.RPCProtocolPatch
				n.device.Runtime.Benchmark = req.Runtime.Benchmark
				n.device.Runtime.RPCDevices = append([]string(nil), req.Runtime.RPCDevices...)
				// RPC readiness is set exclusively by the authenticated tunnel.
			}
			n.admission.Observe(req, n.device.LastSeen)
			observed = true
		}
		if n.active == "" && n.device.Status == "online" && !s.draining && !s.fenced && n.admission.Reason(n.device) == "" {
			for i, jid := range s.queue {
				j := s.jobs[jid]
				if j == nil || j.Status != "queued" {
					continue
				}
				if j.Request.TargetNode != "" && j.Request.TargetNode != id {
					continue
				}
				if j.Kind == "decision" {
					if !modelAvailable(req.DecisionModels, j.Request.Model) {
						continue
					}
				} else if !modelAvailable(req.Models, j.Request.Model) {
					continue
				}
				s.queue = append(s.queue[:i], s.queue[i+1:]...)
				now := time.Now()
				j.Status = "running"
				j.NodeID = id
				j.Started = &now
				ttl := legacyJobTTL
				if req.RenewableJobLease {
					ttl = renewableJobTTL
					j.RenewalSeconds = int(ttl / time.Second)
				}
				s.events[jid].leaseUntil = now.Add(ttl)
				n.active = jid
				n.device.Busy = true
				result := *j
				s.mu.Unlock()
				respond(w, 200, result)
				return
			}
		}
		ch := n.signal
		s.mu.Unlock()
		select {
		case <-ch:
		case <-deadline.C:
			w.WriteHeader(http.StatusNoContent)
			return
		case <-r.Context().Done():
			return
		}
	}
}

func modelAvailable(models []string, name string) bool {
	for _, v := range models {
		if v == name || v == "*" {
			return true
		}
	}
	return false
}

func (s *Server) result(w http.ResponseWriter, r *http.Request) {
	_, id := s.identify(r)
	if id == "" {
		fail(w, 401, "unauthorized")
		return
	}
	var out protocol.JobResult
	if !parse(w, r, &out) {
		return
	}
	if len(out.Result) > maxBody/2 || len(out.Error) > 1024 {
		fail(w, 400, "result too large")
		return
	}
	jid := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.jobs[jid]
	s.expireJobLeaseLocked(j, time.Now())
	n := s.nodes[id]
	if j == nil || j.NodeID != id || n == nil || (j.Status != "running" && j.Status != "cancelled") || n.active != jid {
		fail(w, 409, "job is not leased to node")
		return
	}
	if j.Status == "cancelled" {
		n.active = ""
		n.device.Busy = false
		respond(w, 200, map[string]string{"status": "cancelled"})
		return
	}
	if events := s.events[jid]; j.Request.Stream && out.Error == "" && (events == nil || !events.uploadComplete) {
		fail(w, 409, "stream upload must finish before successful result")
		return
	}
	if j.Kind == "decision" && out.Error == "" && (!json.Valid([]byte(out.Result)) || out.Result == "") {
		fail(w, 400, "invalid decision JSON result")
		return
	}
	now := time.Now()
	j.Completed = &now
	j.Result = out.Result
	j.Error = out.Error
	if out.Error != "" {
		j.Status = "failed"
	} else {
		j.Status = "completed"
	}
	if j.Kind == "decision" && j.Status == "completed" && j.Started != nil {
		elapsed := now.Sub(*j.Started)
		if n.decisionEWMA == 0 {
			n.decisionEWMA = elapsed
		} else {
			n.decisionEWMA = time.Duration(0.7*float64(n.decisionEWMA) + 0.3*float64(elapsed))
		}
		series := append(s.decisionTimings[id], elapsed)
		if len(series) > 64 {
			series = series[len(series)-64:]
		}
		s.decisionTimings[id] = series
	}
	n.active = ""
	n.device.Busy = false
	s.notifyLocked(jid)
	respond(w, 200, map[string]string{"status": j.Status})
}

func (s *Server) listNodes(w http.ResponseWriter, r *http.Request) {
	if !s.adminOK(w, r) {
		return
	}
	respond(w, 200, s.DevicesSnapshot())
}

func validateChat(req protocol.ChatRequest) string { return protocol.ValidateChat(req) }

func (s *Server) queueJob(req protocol.ChatRequest) (*protocol.Job, error) {
	id, err := token()
	if err != nil {
		return nil, err
	}
	job := &protocol.Job{ID: id, Request: req, Status: "queued", Created: time.Now()}
	s.mu.Lock()
	if s.fenced {
		s.mu.Unlock()
		return nil, errors.New("coordinator is fenced at a newer epoch")
	}
	if s.draining {
		s.mu.Unlock()
		return nil, errors.New("coordinator is draining for handoff")
	}
	if len(s.queue) >= 128 || len(s.jobs) >= 4096 {
		s.mu.Unlock()
		return nil, errors.New("queue at capacity")
	}
	s.jobs[id] = job
	s.events[id] = &jobEvents{changed: make(chan struct{}, 1)}
	s.queue = append(s.queue, id)
	sort.SliceStable(s.queue, func(i, j int) bool { return s.jobs[s.queue[i]].Request.Priority > s.jobs[s.queue[j]].Request.Priority })
	for _, n := range s.nodes {
		select {
		case n.signal <- struct{}{}:
		default:
		}
	}
	snapshot := *job
	s.mu.Unlock()
	return &snapshot, nil
}
func (s *Server) submit(w http.ResponseWriter, r *http.Request) {
	if !s.adminOK(w, r) {
		return
	}
	var req protocol.ChatRequest
	if !parse(w, r, &req) {
		return
	}
	if reason := validateChat(req); reason != "" {
		fail(w, 400, reason)
		return
	}
	if req.Stream {
		fail(w, 400, "streaming jobs require chat completions")
		return
	}
	j, err := s.queueJob(req)
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	respond(w, 202, j)
}
func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	if !s.adminOK(w, r) {
		return
	}
	s.mu.Lock()
	j := s.jobs[r.PathValue("id")]
	var out protocol.Job
	if j != nil {
		out = *j
	}
	s.mu.Unlock()
	if j == nil {
		fail(w, 404, "job not found")
		return
	}
	respond(w, 200, out)
}
func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	if !s.adminOK(w, r) {
		return
	}
	var req protocol.ChatRequest
	if !parse(w, r, &req) {
		return
	}
	if reason := validateChat(req); reason != "" {
		fail(w, 400, reason)
		return
	}
	j, err := s.queueJob(req)
	if err != nil {
		fail(w, 503, err.Error())
		return
	}
	s.waitChat(w, r, j.ID, req.Stream)
}

// Cleanup cancels timed-out jobs and releases busy nodes. It does not retry an
// uncertain generation automatically, which could run the same job twice.
func (s *Server) Cleanup(ctx context.Context) {
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.mu.Lock()
			now := time.Now()
			for _, j := range s.jobs {
				s.expireJobLeaseLocked(j, now)
				if j.Status == "queued" && now.Sub(j.Created) > queuedJobTTL {
					j.Status = "failed"
					j.Error = "no compatible node available"
					j.Completed = &now
					s.notifyLocked(j.ID)
				}
				if (j.Status == "completed" || j.Status == "failed" || j.Status == "cancelled") && j.Completed != nil && now.Sub(*j.Completed) > time.Hour {
					delete(s.jobs, j.ID)
					delete(s.events, j.ID)
				}
			}
			q := s.queue[:0]
			for _, id := range s.queue {
				if j := s.jobs[id]; j != nil && j.Status == "queued" {
					q = append(q, id)
				}
			}
			s.queue = q
			s.mu.Unlock()
		}
	}
}

// RPCEndpoints returns the loopback-only RPC endpoints whose Guests have
// active authenticated connections. Each endpoint represents one remote node.
func (s *Server) RPCNodes() map[string]string {
	out := s.rpcHub.ReadyNodes()
	for id, endpoint := range s.kittHub.ReadyNodes() {
		out[id] = endpoint
	}
	return out
}
func (s *Server) RPCIdleNodes() map[string]string          { return s.rpcHub.IdleNodes() }
func (s *Server) RPCStats() map[string]rpcmesh.TunnelStats { return s.combinedRPCStats() }
func (s *Server) CloseRPC()                                { s.ResetKittRPC(); s.rpcHub.Close(); s.kittHub.Close() }
func (s *Server) SetRPCMicrobenchCallbacks(start, drain func(string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rpcMicrobench, s.rpcDrain = start, drain
}

func (s *Server) rpcTunnel(w http.ResponseWriter, r *http.Request) {
	_, id := s.identify(r)
	if id == "" {
		fail(w, 401, "invalid node credential")
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.nodes[id]
	if n == nil || !auth(r, n.credential) {
		fail(w, 401, "node authorization revoked")
		return
	}
	if s.fenced {
		fail(w, http.StatusConflict, "coordinator fenced at newer epoch")
		return
	}
	// An already-draining Guest cannot re-advertise itself as healthy just
	// because an in-flight tunnel reconnects after its withdrawal heartbeat.
	// Existing claimed tunnels are unaffected until the Guest closes them.
	if s.updateDirective(n.device.BuildCommit).UpdateRequired {
		fail(w, http.StatusServiceUnavailable, "Guest update required")
		return
	}
	if n.device.Status == "draining" {
		fail(w, http.StatusServiceUnavailable, "RPC Guest draining")
		return
	}
	if s.kitt != nil && s.kitt.nodes[id] != "" {
		if !s.kittSelectedLocked(id) || !s.kittRuntimeMatchesLocked(id, n.device.Runtime) {
			fail(w, http.StatusServiceUnavailable, "KITT runtime switch or verified checkpoint required")
			return
		}
		n.device.LastSeen = time.Now()
		s.kittHub.ServeRuntimeTunnel(w, r, id, false)
		return
	}
	if n.device.Runtime.Engine == kittruntime.Engine {
		fail(w, http.StatusServiceUnavailable, "KITT placement inactive")
		return
	}
	trellis := trellisEligible(n.device) && s.trellisRPC
	if trellis && (!trellisDesktop(n.device) || os.Getenv("NODEXLM_EXPERIMENTAL_TRELLIS_GPU") != "1") && slices.Contains(n.device.Runtime.RPCDevices, "gpu") {
		fail(w, http.StatusServiceUnavailable, "Trellis GPU policy disabled")
		return
	}
	if trellis && !trellisRuntimeMatches(n.device.Runtime) || !trellis && n.device.Runtime.RPCSourceCommit == llamaruntime.TrellisSourceCommit {
		fail(w, http.StatusServiceUnavailable, "RPC runtime switch required")
		return
	}
	n.device.LastSeen = time.Now()
	n.device.Status = "online"
	s.rpcHub.ServeRuntimeTunnel(w, r, id, trellis)
	if s.rpcMicrobench != nil && n.admission.Reason(n.device) == "" {
		go s.rpcMicrobench(id)
	}
}

// heartbeat retains the authenticated node identity while updating live
// resources. A node is not allowed to advertise itself as another node.
func (s *Server) heartbeat(w http.ResponseWriter, r *http.Request) {
	_, id := s.identify(r)
	if id == "" {
		fail(w, 401, "unauthorized")
		return
	}
	var profile protocol.Device
	if !parse(w, r, &profile) {
		return
	}
	if !validDevice(profile) {
		fail(w, 400, "invalid node profile")
		return
	}
	s.mu.Lock()
	n := s.nodes[id]
	if n == nil {
		s.mu.Unlock()
		fail(w, 401, "unauthorized")
		return
	}
	profile.ID = id
	profile.LastSeen = time.Now()
	// A retiring Guest must not receive a new tensor placement, even while
	// the already authenticated tunnels remain attached to finish work.
	if profile.Status != "draining" {
		profile.Status = "online"
		profile.UnavailableReason = ""
	}
	directive := s.updateDirective(profile.BuildCommit)
	if directive.UpdateRequired {
		profile.Status = "updating"
		profile.UnavailableReason = "build_mismatch"
	}
	profile.Busy = n.device.Busy
	// An RPC-only heartbeat must not erase a concurrently running decision
	// worker; its capability still expires when its own lease stops.
	if profile.DecisionModels == nil {
		profile.DecisionModels = append([]string(nil), n.device.DecisionModels...)
	}
	// RPCReady is asserted only when a tunnel is authenticated, not by a guest.
	profile.Runtime.RPCReady = false
	for i := range profile.GPUs {
		if profile.GPUs[i].DeviceID == "" {
			profile.GPUs[i].DeviceID = fmt.Sprintf("%s:gpu:%d", id, i)
		}
	}
	if profile.PeerPubKey == "" {
		profile.PeerPubKey = n.device.PeerPubKey
	}
	if rpcIdentityChanged(n.device.Runtime, profile.Runtime) {
		// Never reuse an idle tunnel from an earlier native ABI.
		s.removeRPCNode(id)
	}
	n.admission.Observe(profile, profile.LastSeen)
	n.device = profile
	admissionBlocked := n.admission.Reason(profile) != ""
	authInfo := s.authoritySnapshotLocked()
	runtimePolicy := s.runtimePolicyLocked(id)
	start, drain := s.rpcMicrobench, s.rpcDrain
	if profile.Runtime.Engine == kittruntime.Engine || (s.kitt != nil && s.kitt.nodes[id] != "") {
		start = nil
	}
	var measurement rpcmesh.Measurement
	history := s.measurements[id]
	if len(history) != 0 {
		measurement = history[len(history)-1]
	}
	s.mu.Unlock()
	if measurement.Samples > 0 && time.Since(measurement.MeasuredAt) < 5*time.Minute && measurement.RoundTripMS >= 0 && measurement.RTTSpreadMS >= 0 {
		w.Header().Set("X-Nodex-RPC-RTT", fmt.Sprintf("%.2f", measurement.RoundTripMS))
		w.Header().Set("X-Nodex-RPC-Jitter", fmt.Sprintf("%.2f", measurement.RTTSpreadMS))
		w.Header().Set("X-Nodex-RPC-Measured", measurement.MeasuredAt.UTC().Format(time.RFC3339Nano))
	}
	if (profile.Status == "draining" || directive.UpdateRequired || admissionBlocked) && drain != nil {
		drain(id)
	} else if start != nil && profile.Status == "online" && !directive.UpdateRequired && !admissionBlocked {
		go start(id)
	}
	respond(w, 200, map[string]any{
		"status":                profile.Status,
		"required_build_commit": directive.RequiredBuildCommit,
		"required_version":      directive.RequiredVersion,
		"update_required":       directive.UpdateRequired,
		"runtime_policy":        runtimePolicy,
		"cluster_id":            authInfo.ClusterID,
		"epoch":                 authInfo.Epoch,
		"authority_pubkey":      authInfo.AuthorityPubKey,
		"revoked_nodes":         authInfo.RevokedNodes,
	})
}

// DevicesSnapshot returns an immutable copy for the localhost dashboard.
func (s *Server) DevicesSnapshot() []protocol.Device {
	ready := s.RPCNodes()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]protocol.Device, 0, len(s.nodes))
	now := time.Now()
	for _, n := range s.nodes {
		d := n.device
		d.GPUs = append([]protocol.GPUDevice(nil), d.GPUs...)
		d.Models = append([]string(nil), d.Models...)
		d.DecisionModels = append([]string(nil), d.DecisionModels...)
		d.Runtime.RPCDevices = append([]string(nil), d.Runtime.RPCDevices...)
		if now.Sub(d.LastSeen) > heartbeatGrace {
			d.Status = "offline"
		}
		if d.Status != "offline" && s.updateDirective(d.BuildCommit).UpdateRequired {
			d.Status = "updating"
			d.UnavailableReason = "build_mismatch"
		}
		_, d.Runtime.RPCReady = ready[d.ID]
		if d.Status == "online" {
			if reason := n.admission.Reason(d); reason != "" {
				d.UnavailableReason = reason
				d.Runtime.RPCReady = false
			}
		}
		d.Runtime.RPCReady = d.Runtime.RPCReady && d.Status == "online"
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Server) UseUnixRPC() error { return s.rpcHub.UseUnix() }
