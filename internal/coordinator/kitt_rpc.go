// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package coordinator

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/local"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

// kittPlacement is scoped to one explicit distributed model load. The selected
// file descriptor is held until unload; credentials never enter persisted state.
type kittPlacement struct {
	file            *os.File
	digest          string
	size            int64
	key             string
	kv              string
	nodes           map[string]string
	artifacts       map[string]*kittStageArtifact
	artifactDir     string
	origin          string
	ranges          map[string][2]int
	activationBytes uint64
	ctxTokens       uint32
	transfer        map[string]*kittTransfer
}

// Match policy to platform and measured resources, never infer mobile GPU
// support from the presence of a stock JNI library.
func kittCandidateBackend(d protocol.Device, cpuAllowed bool) string {
	desktop := (d.Platform == "linux" || d.Platform == "windows") && d.Architecture == "amd64" && d.Runtime.KittRPCDesktopCandidate
	android := d.Platform == "android" && (d.Architecture == "arm64-v8a" || d.Architecture == "aarch64") && d.Runtime.KittRPCAndroidCandidate
	if !desktop && !android {
		return ""
	}
	gpu := kittruntime.SelectComputeBackend(d.GPUs)
	if android {
		if d.Runtime.KittRPCVulkanCandidate && d.AvailableRAMBytes > max(uint64(512<<20), d.MemoryReserveBytes)+(512<<20) && kittStageBudget(d, "vulkan") > 0 {
			return "vulkan"
		}
	} else {
		switch d.Runtime.KittBackend {
		case "cpu":
			gpu = "cpu"
		case "vulkan":
			if gpu != "cpu" {
				gpu = "vulkan"
			}
		case "hip":
			if gpu != "cpu" {
				gpu = "hip"
			}
		case "cuda":
			if gpu != "cuda" {
				gpu = "cpu"
			}
		}
		if gpu != "cpu" && kittStageBudget(d, gpu) > 0 {
			return gpu
		}
	}
	if cpuAllowed && d.Runtime.KittRPCCPUCandidate && d.AvailableRAMBytes > max(uint64(512<<20), d.MemoryReserveBytes)+(512<<20) {
		return "cpu"
	}
	return ""
}

func (s *Server) kittEligibleLocked(n *nodeState) bool {
	return n != nil && n.device.BuildCommit == s.buildCommit &&
		n.device.Status == "online" && !n.device.Busy && n.active == "" &&
		// The Android supervisor starts draining at MODERATE, before the
		// severe global admission limit. Do not place a new model in this gap.
		(n.device.Platform != "android" || n.device.ThermalStatus == nil || *n.device.ThermalStatus < 2) &&
		time.Since(n.device.LastSeen) < heartbeatGrace && n.admission.Reason(n.device) == ""
}

func (s *Server) kittAssignedLocked(id string) bool {
	n := s.nodes[id]
	if s.kitt == nil || s.kitt.nodes[id] == "" || s.fenced || s.draining || n == nil ||
		n.device.BuildCommit != s.buildCommit || time.Since(n.device.LastSeen) >= heartbeatGrace ||
		n.admission.Reason(n.device) != "" {
		return false
	}
	if s.kitt.artifact(id).end > 0 && s.kitt.nodes[id] != "cpu" {
		rev := kittruntime.GPUScopedStageRevision()
		return rev != "" && n.device.Runtime.KittGPUScopedStageV1 == rev
	}
	return true
}

func (s *Server) kittSelectedLocked(id string) bool {
	return s.kittAssignedLocked(id) && s.nodes[id].device.Status == "online"
}

// A moderate thermal drain withdraws from new work, but must not look like
// a runtime switch to an already verified Android worker. Only keep its
// existing signed policy; admission to downloads and tunnels remains closed.
func (s *Server) kittPolicyActiveLocked(id string) bool {
	if !s.kittAssignedLocked(id) {
		return false
	}
	d := s.nodes[id].device
	return d.Status == "online" || (d.Platform == "android" && d.Status == "draining" &&
		d.UnavailableReason == "thermal" && d.ThermalStatus != nil && *d.ThermalStatus <= 2 &&
		s.kittRuntimeMatchesLocked(id, d.Runtime))
}

func (s *Server) kittRuntimeMatchesLocked(id string, c protocol.RuntimeCapability) bool {
	if s.kitt == nil {
		return false
	}
	backend := s.kitt.nodes[id]
	kind := "gpu"
	if backend == "cpu" {
		kind = "cpu"
	}
	if backend == "" {
		return false
	}
	return s.kitt != nil && c.Engine == kittruntime.Engine && c.Version == kittruntime.Version &&
		c.RPCSourceCommit == kittruntime.SourceCommit && c.MatchesRPCWire([3]byte{kittruntime.RPCMajor, 0, 0}) &&
		c.KittModelSHA256 == s.kitt.artifact(id).digest && c.KittBackend == backend && slices.Equal(c.RPCDevices, []string{kind})
}

// SetKittRPC starts a signed provisioning policy only for a verified local
// checkpoint and a fixed snapshot of suitable paired Guests. No public paths,
// executable commands or arbitrary downloads are accepted from Guests.
func (s *Server) SetKittRPC(ctx context.Context, path, kv string) (string, int, error) {
	return s.SetKittRPCExcept(ctx, path, kv, "capacity", nil)
}

func (s *Server) SetKittRPCExcept(ctx context.Context, path, kv, strategy string, excluded map[string]struct{}) (string, int, error) {
	return s.SetKittRPCPlanned(ctx, path, kv, strategy, excluded, 0, protocol.Device{})
}

func (s *Server) SetKittRPCPlanned(ctx context.Context, path, kv, strategy string, excluded map[string]struct{}, ctxTokens uint32, host protocol.Device) (string, int, error) {
	if !protocol.ValidBuildCommit(kittruntime.SourceCommit) {
		return "", 0, errors.New("KITT runtime revision not pinned")
	}
	if !filepath.IsAbs(path) || (kv != "f16" && kv != "q8" && kv != "q4") {
		return "", 0, errors.New("invalid KITT model or KV configuration")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	kept := false
	defer func() {
		if !kept {
			_ = f.Close()
		}
	}()
	st, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !st.Mode().IsRegular() || st.Size() < 8 || st.Size() > 150<<30 {
		return "", 0, errors.New("invalid KITT GGUF size or type")
	}
	magic := make([]byte, 4)
	if _, err = io.ReadFull(f, magic); err != nil || string(magic) != "GGUF" {
		return "", 0, errors.New("KITT distributed mode requires a single GGUF file")
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	hash := sha256.New()
	native := kittruntime.NewCheckpointHasher(st.Size())
	checkpointHash := io.MultiWriter(hash, native)
	buf := make([]byte, 1<<20)
	for {
		if err = ctx.Err(); err != nil {
			return "", 0, err
		}
		n, e := f.Read(buf)
		if n > 0 {
			_, _ = checkpointHash.Write(buf[:n])
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return "", 0, e
		}
	}
	after, err := f.Stat()
	if err != nil || after.Size() != st.Size() || !after.ModTime().Equal(st.ModTime()) {
		return "", 0, errors.New("KITT checkpoint changed during verification")
	}
	var secret [32]byte
	if _, err = rand.Read(secret[:]); err != nil {
		return "", 0, err
	}
	p := &kittPlacement{ctxTokens: ctxTokens, origin: kittruntime.FinishCheckpointHasher(native), file: f, digest: hex.EncodeToString(hash.Sum(nil)), size: st.Size(), key: hex.EncodeToString(secret[:]), kv: kv, nodes: map[string]string{}, transfer: map[string]*kittTransfer{}}
	meta, inspectErr := local.InspectGGUF(path)
	exactPlan := ctxTokens > 0 && ctxTokens <= 131072 && inspectErr == nil && (meta.Architecture == "qwen2" || meta.Architecture == "qwen3") && !meta.IsMoE
	cpuAllowed := inspectErr == nil && (meta.Architecture == "qwen2" || meta.Architecture == "qwen3") && !meta.IsMoE && kv == "f16" && ctxTokens <= 131072
	s.mu.Lock()
	defer s.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return "", 0, err
	}
	if s.buildCommit == "" || s.draining || s.fenced || s.kitt != nil || s.trellisRPC {
		return "", 0, errors.New("coordinator unavailable for KITT placement")
	}
	for id, n := range s.nodes {
		if _, skip := excluded[id]; !skip && s.kittEligibleLocked(n) {
			if backend := kittCandidateBackend(n.device, cpuAllowed); backend != "" {
				p.nodes[id] = backend
				p.transfer[id] = &kittTransfer{}
			}
		}
	}
	// A CPU Guest has no measured KITT stage throughput yet. Speed mode
	// prioritizes an available accelerator; capacity mode uses all candidates.
	// If CPU is the only compatible Guest, explicit distribution can still use it.
	if !exactPlan && strategy != "capacity" {
		haveGPU := false
		for _, b := range p.nodes {
			if b != "cpu" {
				haveGPU = true
				break
			}
		}
		if haveGPU {
			for id, b := range p.nodes {
				if b == "cpu" {
					delete(p.nodes, id)
					delete(p.transfer, id)
				}
			}
		}
	}
	if !exactPlan && inspectErr == nil && meta.BlockCount > 1 && len(p.nodes) > int(meta.BlockCount)-1 {
		ids := make([]string, 0, len(p.nodes))
		for id := range p.nodes {
			ids = append(ids, id)
		}
		capacity := func(id string) uint64 {
			return kittStageBudget(s.nodes[id].device, p.nodes[id])
		}
		sort.Slice(ids, func(i, j int) bool {
			a, b := capacity(ids[i]), capacity(ids[j])
			if a != b {
				return a > b
			}
			return ids[i] < ids[j]
		})
		for _, id := range ids[int(meta.BlockCount)-1:] {
			delete(p.nodes, id)
			delete(p.transfer, id)
		}
	}
	if len(p.nodes) == 0 {
		return "", 0, errors.New("no compatible KITT Guests online")
	}
	if exactPlan && meta.BlockCount > 1 {
		if err := s.planKittStagesLocked(p, meta, ctxTokens, strategy, host); err != nil {
			return "", 0, err
		}
		if len(p.ranges) > 0 && cpuAllowed {
			gpuScoped := map[string]bool{}
			if revision := kittruntime.GPUScopedStageRevision(); revision != "" && os.Getenv("NODEXLM_EXPERIMENTAL_KITT_GPU_SCOPED") == "1" {
				for id, backend := range p.nodes {
					if scopedGPUStageEligible(revision, s.nodes[id].device.Runtime.KittGPUScopedStageV1, backend, meta.Architecture, p.kv, meta.IsMoE, true) {
						gpuScoped[id] = true
					}
				}
			}
			// No policy is visible while native exports or provisioning run.
			s.mu.Unlock()
			err = p.prepareStageArtifacts(ctx, config.DefaultDir(), path, p.ranges, gpuScoped, int(meta.BlockCount))
			s.mu.Lock()
			if err != nil {
				return "", 0, err
			}
			defer func() {
				if !kept {
					p.closeArtifacts()
				}
			}()
			latest, e := os.Stat(path)
			if e != nil || !os.SameFile(st, latest) || latest.Size() != st.Size() || !latest.ModTime().Equal(st.ModTime()) || ctx.Err() != nil || s.buildCommit == "" || s.draining || s.fenced || s.kitt != nil || s.trellisRPC {
				return "", 0, errors.New("KITT placement changed during stage export")
			}
			for id := range p.nodes {
				if !s.kittEligibleLocked(s.nodes[id]) {
					return "", 0, errors.New("KITT Guest changed during stage export")
				}
				if gpuScoped[id] && s.nodes[id].device.Runtime.KittGPUScopedStageV1 != kittruntime.GPUScopedStageRevision() {
					return "", 0, errors.New("KITT GPU stage capability changed during export")
				}
			}
		}
	}
	for id := range p.nodes {
		s.rpcHub.Remove(id)
		s.kittHub.Remove(id)
	}
	s.kitt = p
	kept = true
	return p.key, len(p.nodes), nil
}

func (s *Server) resetKittLocked() {
	if s.kitt == nil {
		return
	}
	p := s.kitt
	s.kitt = nil
	for id := range p.nodes {
		s.kittHub.Remove(id)
	}
	_ = p.file.Close()
	p.closeArtifacts()
}

func (s *Server) ResetKittRPC() { s.mu.Lock(); defer s.mu.Unlock(); s.resetKittLocked() }

func (s *Server) KittRPCIdleNodes() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	nodes := s.kittHub.IdleNodes()
	for id := range nodes {
		if !s.kittSelectedLocked(id) || !s.kittRuntimeMatchesLocked(id, s.nodes[id].device.Runtime) {
			delete(nodes, id)
		}
	}
	return nodes
}

// Progress records bytes successfully written to the HTTP stream, not a
// guessed layer count or an assertion that the Guest verified the hash.
type kittTransfer struct {
	sent   atomic.Int64
	active bool
}
type KittProvisionStatus struct {
	Name         string `json:"name"`
	Backend      string `json:"backend"`
	SentBytes    int64  `json:"sent_bytes"`
	TotalBytes   int64  `json:"total_bytes"`
	Transferring bool   `json:"transferring"`
	Verified     bool   `json:"verified"`
	Ready        bool   `json:"ready"`
}

func (s *Server) KittProvisionSnapshot() map[string]KittProvisionStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]KittProvisionStatus{}
	if s.kitt == nil {
		return out
	}
	ready := s.kittHub.ReadyNodes()
	for id := range s.kitt.nodes {
		n := s.nodes[id]
		if n == nil {
			continue
		}
		t := s.kitt.transfer[id]
		if t == nil {
			continue
		}
		verified := s.kittSelectedLocked(id) && s.kittRuntimeMatchesLocked(id, n.device.Runtime)
		out[id] = KittProvisionStatus{Name: n.device.Name, Backend: s.kitt.nodes[id], SentBytes: t.sent.Load(), TotalBytes: s.kitt.artifact(id).size, Transferring: t.active, Verified: verified, Ready: verified && ready[id] != ""}
	}
	return out
}

type kittProgressWriter struct {
	w io.Writer
	t *kittTransfer
}

func (w *kittProgressWriter) Write(b []byte) (int, error) {
	n, err := w.w.Write(b)
	// The counter belongs only to this placement. A retired transfer cannot
	// update its successor; no global coordinator lock is needed per write.
	w.t.sent.Add(int64(n))
	return n, err
}

// A transfer is rejected if the active load, pairing or admission is revoked.
// Each reader has an independent position; the chosen file is never exposed by path.
type kittModelReader struct {
	s         *Server
	id        string
	placement *kittPlacement
	r         *io.SectionReader
	ctx       context.Context
}

func (r *kittModelReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	r.s.mu.Lock()
	allowed := r.s.kitt == r.placement && r.s.kittSelectedLocked(r.id)
	r.s.mu.Unlock()
	if !allowed {
		return 0, errors.New("KITT placement revoked")
	}
	return r.r.Read(p)
}

func (s *Server) nodeKittModel(w http.ResponseWriter, r *http.Request) {
	_, id := s.identify(r)
	if id == "" {
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	select {
	case s.modelCacheSlots <- struct{}{}:
		defer func() { <-s.modelCacheSlots }()
	default:
		w.Header().Set("Retry-After", "1")
		fail(w, http.StatusTooManyRequests, "model transfer busy")
		return
	}
	s.mu.Lock()
	p := s.kitt
	n := s.nodes[id]
	if n == nil || !auth(r, n.credential) || !s.kittSelectedLocked(id) || p.artifact(id).digest != r.PathValue("sha256") {
		s.mu.Unlock()
		fail(w, http.StatusNotFound, "KITT checkpoint not assigned")
		return
	}
	// Accept a single authenticated range bound to the signed content digest.
	// A resumed byte count is not a claim that the Guest has verified it.
	artifact := p.artifact(id)
	start, end, status, err := kittByteRange(r, artifact.digest, artifact.size)
	if err != nil {
		s.mu.Unlock()
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", artifact.size))
		fail(w, http.StatusRequestedRangeNotSatisfiable, "invalid KITT checkpoint range")
		return
	}
	t := p.transfer[id]
	if t == nil || t.active {
		s.mu.Unlock()
		fail(w, http.StatusConflict, "checkpoint transfer already active")
		return
	}
	t.active = true
	t.sent.Store(start)
	defer func() { s.mu.Lock(); t.active = false; s.mu.Unlock() }()
	reader := &kittModelReader{s: s, id: id, placement: p, r: io.NewSectionReader(artifact.file, start, end-start), ctx: r.Context()}
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("ETag", "\""+artifact.digest+"\"")
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Content-Length", strconv.FormatInt(end-start, 10))
	if status == http.StatusPartialContent {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end-1, artifact.size))
	}
	w.WriteHeader(status)
	_, _ = io.CopyBuffer(&kittProgressWriter{w: w, t: t}, reader, make([]byte, 1<<20))

}

// kittByteRange rejects suffix/multipart ranges and stale validators rather
// than returning a full file that might be appended to an incompatible prefix.
func kittByteRange(r *http.Request, digest string, size int64) (int64, int64, int, error) {
	raw := r.Header.Get("Range")
	if raw == "" {
		return 0, size, http.StatusOK, nil
	}
	bad := errors.New("invalid range")
	if r.Header.Get("If-Range") != "\""+digest+"\"" || !strings.HasPrefix(raw, "bytes=") {
		return 0, 0, 0, bad
	}
	a, b, ok := strings.Cut(strings.TrimPrefix(raw, "bytes="), "-")
	start, err := strconv.ParseInt(a, 10, 64)
	if !ok || err != nil || a != strconv.FormatInt(start, 10) || start < 0 || start >= size {
		return 0, 0, 0, bad
	}
	end := size
	if b != "" {
		last, err := strconv.ParseInt(b, 10, 64)
		if err != nil || b != strconv.FormatInt(last, 10) || last < start || last >= size {
			return 0, 0, 0, bad
		}
		end = last + 1
	}
	return start, end, http.StatusPartialContent, nil
}

// One node may change engines, so remove both independent relay namespaces on
// revocation or identity changes. Only stock is eligible for GGML probes.
func (s *Server) removeRPCNode(id string) { s.rpcHub.Remove(id); s.kittHub.Remove(id) }

func (s *Server) combinedRPCStats() map[string]rpcmesh.TunnelStats {
	out := s.rpcHub.Stats()
	for id, v := range s.kittHub.Stats() {
		out[id] = v
	}
	return out
}
