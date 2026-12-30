// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rfdetoni/nodexlm/internal/debuglog"
	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/kittruntime"
	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/process"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/rpcmesh"
)

func policyUsesKitt(p *protocol.SignedRuntimePolicy) bool {
	return p != nil && p.Policy.Engine == kittruntime.Engine
}

func validateKittPolicy(p protocol.RuntimePolicy) error {
	if p.Engine != kittruntime.Engine || p.HostBuildCommit != buildCommit || p.SourceCommit != kittruntime.SourceCommit || !protocol.ValidBuildCommit(p.SourceCommit) || p.Release != kittruntime.Version || p.RPCMajor != kittruntime.RPCMajor || p.RPCMinor != 0 || p.RPCPatch != 0 || p.ExperimentalGPU || len(p.ArchiveSHA256) != 0 {
		return errors.New("unrecognized KITT native runtime policy")
	}
	if !protocol.IsSHA256Hex(p.KittModelSHA256) || p.KittModelSize < 8 || p.KittModelSize > 150<<30 || !protocol.IsSHA256Hex(p.KittRPCKey) {
		return errors.New("invalid KITT checkpoint or session identity")
	}
	if p.KittBackend != "cpu" && p.KittBackend != "cuda" && p.KittBackend != "vulkan" && p.KittBackend != "hip" {
		return errors.New("unsupported KITT signed backend")
	}
	if p.KittStageEnd != 0 || p.KittStageStart != 0 || p.KittStageOrigin != "" {
		if (p.KittBackend != "cpu" && (kittruntime.GPUScopedStageRevision() == "" || !kittruntime.IsGPUStageBackend(p.KittBackend))) || p.KittKV != "f16" || !protocol.IsSHA256Hex(p.KittStageOrigin) || p.KittStageStart < 0 || p.KittStageEnd <= p.KittStageStart || p.KittStageEnd >= 512 || p.KittLlamaNumerics {
			return errors.New("invalid signed KITT stage scope")
		}
	}
	if p.KittBackend == "cpu" && p.KittKV != "f16" {
		return errors.New("KITT CPU worker requires F16 KV")
	}
	switch p.KittKV {
	case "f16", "q8", "q8_0", "q4", "q4_0":
	default:
		return errors.New("unsupported KITT policy KV format")
	}
	return nil
}

func sameKittSelection(a, b protocol.RuntimePolicy) bool {
	return a.Engine == b.Engine && a.SourceCommit == b.SourceCommit && a.Release == b.Release && a.KittBackend == b.KittBackend && a.KittModelSHA256 == b.KittModelSHA256 && a.KittModelSize == b.KittModelSize && a.KittStageOrigin == b.KittStageOrigin && a.KittStageStart == b.KittStageStart && a.KittStageEnd == b.KittStageEnd && a.KittKV == b.KittKV && a.KittLlamaNumerics == b.KittLlamaNumerics && a.KittRPCKey == b.KittRPCKey
}

// Native stage backend must match the signed selection. Refuse unsupported
// devices rather than substituting another runtime or precision.
func kittGuestBackend(request, device string, profile protocol.Device) (string, error) {
	if !kittruntime.Supported() {
		return "", errors.New("KITT-native RPC requires a supported Linux/Windows amd64 GPU Guest")
	}
	if request == "cpu" {
		if device != "auto" && device != "" && device != "0" && device != "CPU" {
			return "", errors.New("CPU KITT stage requires automatic or CPU device")
		}
		if profile.AvailableRAMBytes <= max(uint64(512<<20), profile.MemoryReserveBytes)+(512<<20) {
			return "", errors.New("insufficient measured RAM for KITT CPU layer worker")
		}
		return "cpu", nil
	}
	if device != "auto" && device != "" && device != "0" {
		return "", errors.New("KITT-native worker supports one GPU (--rpc-device auto or 0)")
	}
	if request == "auto" {
		request = "vulkan"
		for _, gpu := range profile.GPUs {
			if strings.Contains(strings.ToLower(gpu.Vendor), "nvidia") && gpu.FreeVRAMBytes > 0 {
				request = "cuda"
				break
			}
		}
	}
	if request != "cuda" && request != "vulkan" && request != "hip" {
		return "", errors.New("KITT-native RPC does not support this GPU backend")
	}
	for _, gpu := range profile.GPUs {
		vendor := strings.ToLower(gpu.Vendor)
		if gpu.FreeVRAMBytes == 0 {
			continue
		}
		if request == "cuda" && !strings.Contains(vendor, "nvidia") {
			continue
		}
		if request == "hip" && !strings.Contains(vendor, "amd") {
			continue
		}
		return request, nil
	}
	return "", errors.New("no measured GPU memory for KITT-native RPC")
}

func runKittGuest(ctx context.Context, cli *netclient.Client, credential protocol.Credential, home, backend, device string, threads int, cache bool, policy protocol.RuntimePolicy, args []string) error {
	profile := hardware.Collect(credential.NodeID, nil)
	if backend != "auto" && backend != policy.KittBackend {
		return errors.New("signed KITT backend conflicts with Guest selection")
	}
	selected, err := kittGuestBackend(policy.KittBackend, device, profile)
	if err != nil {
		return err
	}
	// While provisioning, heartbeat only reports hardware; no ready native
	// runtime is advertised until exact checkpoint and worker start succeed.
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	updates := make(chan protocol.UpdateDirective, 1)
	failures := make(chan error, 1)
	ready := make(chan struct{})
	var heartbeatMu sync.Mutex
	lastPolicyAt := time.Now()
	report := func(require bool) error {
		heartbeatMu.Lock()
		defer heartbeatMu.Unlock()
		isReady := false
		select {
		case <-ready:
			isReady = true
		default:
		}

		fresh := hardware.Collect(credential.NodeID, nil)
		fresh.BuildCommit, fresh.AppVersion = buildCommit, version
		markKittCandidate(&fresh, backend, device, true)
		if isReady {
			kind := "gpu"
			if selected == "cpu" {
				kind = "cpu"
			}
			fresh.Runtime = protocol.RuntimeCapability{KittRPCDesktopCandidate: true, KittBackend: selected, KittRPCCPUCandidate: backend == "auto" || backend == "cpu", Engine: kittruntime.Engine, Version: kittruntime.Version, Installed: true, RPCDevices: []string{kind}, RPCProtocolMajor: kittruntime.RPCMajor, RPCSourceCommit: kittruntime.SourceCommit, KittModelSHA256: policy.KittModelSHA256, ReconnectFailures: cli.ReconnectFailures.Load(), KittGPUScopedStageV1: fresh.Runtime.KittGPUScopedStageV1}
		}
		beat, stop := context.WithTimeout(c, 8*time.Second)
		defer stop()
		var d protocol.UpdateDirective
		status, err := cli.Request(beat, http.MethodPost, "/v1/nodes/heartbeat", fresh, &d)
		if err != nil {
			if status == http.StatusUnauthorized {
				return rpcmesh.ErrGuestCredentialsRejected
			}
			if require || time.Since(lastPolicyAt) > 45*time.Second {
				return fmt.Errorf("KITT signed policy renewal unavailable: %w", err)
			}
			slog.Warn("KITT Guest heartbeat failed", "error", err)
			return nil
		}
		if d.UpdateRequired {
			select {
			case updates <- d:
			default:
			}
			return errRuntimeSwitch
		}
		if err = verifyHostRuntimePolicy(credential, d.Runtime); err != nil {
			return err
		}
		if !policyUsesKitt(d.Runtime) || !sameKittSelection(policy, d.Runtime.Policy) {
			return errRuntimeSwitch
		}
		lastPolicyAt = time.Now()
		return nil
	}
	monitorDone := make(chan struct{})
	go func() {
		defer close(monitorDone)
		tick := time.NewTicker(15 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-c.Done():
				return
			case <-tick.C:
				if e := report(false); e != nil {
					select {
					case failures <- e:
					default:
					}
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-monitorDone }()
	run := func() error {
		provision, stop := context.WithTimeout(c, 75*time.Minute)
		defer stop()
		binary, err := kittruntime.Ensure(provision, home)
		if err != nil {
			return err
		}
		checkpointHome := home
		if !cache {
			checkpointHome, err = os.MkdirTemp(home, ".kitt-model-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(checkpointHome)
		}
		model, nativeIdentity, err := kittruntime.EnsureModelIdentity(provision, cli, checkpointHome, policy.KittModelSHA256, policy.KittModelSize)
		if err != nil {
			return err
		}
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		addr := listener.Addr().String()
		_ = listener.Close()
		workerArgs := []string{"rpc-worker", "--model", model, "--addr", addr, "--backend", selected, "--kv", policy.KittKV, "--threads", strconv.Itoa(threads), "--mtp", "0", "--spec-type", "none"}
		if policy.KittStageEnd > 0 {
			workerArgs = append(workerArgs, "--layer-range", fmt.Sprintf("%d:%d", policy.KittStageStart, policy.KittStageEnd), "--stage-sha256", policy.KittModelSHA256, "--stage-origin", policy.KittStageOrigin)
			nativeIdentity = policy.KittStageOrigin
		}
		if selected == "cpu" {
			workerArgs = append(workerArgs, "--ram-margin", "512")
		} else {
			workerArgs = append(workerArgs, "--device", "0")
		}
		if policy.KittLlamaNumerics {
			workerArgs = append(workerArgs, "--llama-numerics")
		}
		cmd := exec.CommandContext(c, binary, workerArgs...)
		process.KillWithParent(cmd)
		cmd.Env = append(os.Environ(), "STRATA_RPC_KEY="+policy.KittRPCKey)
		cmd.Stdout, cmd.Stderr = debuglog.NativeOutput(), debuglog.NativeOutput()
		if err = cmd.Start(); err != nil {
			return fmt.Errorf("start KITT worker: %w", err)
		}
		exited := make(chan struct{})
		var workerErr error
		go func() { workerErr = cmd.Wait(); close(exited) }()
		defer func() { _ = cmd.Process.Kill(); <-exited }()
		deadline := time.NewTimer(15 * time.Minute)
		defer deadline.Stop()
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-c.Done():
				return c.Err()
			case <-exited:
				return fmt.Errorf("KITT worker exited before ready: %v", workerErr)
			case <-deadline.C:
				return errors.New("KITT worker readiness timeout")
			case <-ticker.C:
			}
			probe, err := net.DialTimeout("tcp", addr, 250*time.Millisecond)
			if err == nil {
				err = kittruntime.ProbeWorker(probe, policy.KittRPCKey, selected, nativeIdentity)
				probe.Close()
				if err != nil {
					return fmt.Errorf("KITT worker native readiness: %w", err)
				}
				break
			}
		}
		select {
		case <-exited:
			return errors.New("KITT worker exited at readiness")
		default:
		}
		close(ready)
		if err = report(true); err != nil {
			return err
		}
		slog.Info("KITT-native Guest ready", "backend", selected)
		tunnelCtx, stopTunnel := context.WithCancel(c)
		defer stopTunnel()
		tunnelsDone := make(chan error, 1)
		go func() { tunnelsDone <- rpcmesh.RunAttachedGuest(tunnelCtx, cli, addr, 1) }()
		select {
		case err = <-tunnelsDone:
			return err
		case <-exited:
			stopTunnel()
			<-tunnelsDone
			return fmt.Errorf("KITT worker exited: %v", workerErr)
		case <-c.Done():
			stopTunnel()
			<-tunnelsDone
			return c.Err()
		}
	}
	err = run()
	select {
	case update := <-updates:
		return applyGuestUpdate(ctx, update, append([]string{"rpc-node"}, args...))
	default:
	}
	select {
	case failure := <-failures:
		return failure
	default:
		return err
	}
}

// Only source-managed Guests advertise KITT candidates. The Host chooses the
// signed backend; CPU-only user choices are never silently overridden.
func markKittCandidate(profile *protocol.Device, requested, device string, managed bool) {
	if !managed || !kittruntime.Supported() || (device != "auto" && device != "" && device != "0" && device != "CPU") {
		return
	}
	profile.Runtime.KittRPCDesktopCandidate = true
	profile.Runtime.KittGPUScopedStageV1 = kittruntime.GPUScopedStageRevision()
	if device == "CPU" {
		requested = "cpu"
	}
	switch requested {
	case "cpu":
		profile.Runtime.KittBackend = "cpu"
		profile.Runtime.KittRPCCPUCandidate = true
	case "auto", "":
		profile.Runtime.KittRPCCPUCandidate = true
	case "cuda", "vulkan", "hip":
		profile.Runtime.KittBackend = requested
	}
}
