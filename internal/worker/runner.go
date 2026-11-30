// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"runtime"
	"time"

	"github.com/rfdetoni/nodexlm/internal/config"
	"github.com/rfdetoni/nodexlm/internal/hardware"
	"github.com/rfdetoni/nodexlm/internal/netclient"
	"github.com/rfdetoni/nodexlm/internal/protocol"
)

type Generator interface {
	Generate(context.Context, protocol.ChatRequest) (string, error)
}

type Runner struct {
	Client        *netclient.Client
	Engine        Generator
	Model         string
	DecisionModel string
	Decider       DecisionEngine
	Logger        *slog.Logger
	Runtime       string
	BuildCommit   string
	AppVersion    string
	OnUpdate      func(context.Context, protocol.UpdateDirective) error
}

func Enroll(ctx context.Context, coordinator, joinToken, name, model string) (config.Agent, error) {
	c, err := netclient.New(coordinator, joinToken, "")
	if err != nil {
		return config.Agent{}, err
	}
	if name == "" {
		return config.Agent{}, errors.New("name required")
	}
	dev := protocol.Device{Name: name, Platform: runtime.GOOS, Architecture: runtime.GOARCH, CPUCount: runtime.NumCPU()}
	if model != "" {
		dev.Models = []string{model}
	}
	var cred protocol.Credential
	_, err = c.Request(ctx, http.MethodPost, "/v1/nodes/enroll", protocol.Enrollment{Device: dev}, &cred)
	if err != nil {
		return config.Agent{}, err
	}
	return config.Agent{Coordinator: coordinator, Node: cred}, nil
}
func (r *Runner) Run(ctx context.Context) error {
	if r.Logger == nil {
		r.Logger = slog.Default()
	}
	if (r.Model == "" || r.Engine == nil) && (r.DecisionModel == "" || r.Decider == nil) {
		return errors.New("worker requires a chat or decision model and local inference engine")
	}
	delay := time.Second
	deviceName, _ := os.Hostname()
	var profile protocol.Device
	var sampledAt time.Time
	for ctx.Err() == nil {
		if time.Since(sampledAt) >= 15*time.Second {
			models := []string(nil)
			if r.Model != "" && r.Engine != nil {
				models = []string{r.Model}
				if r.Runtime != "" {
					probeCtx, done := context.WithTimeout(ctx, 4*time.Second)
					check, ok := r.Engine.(interface {
						CheckModel(context.Context, string) error
					})
					if ok && check.CheckModel(probeCtx, r.Model) != nil {
						models = nil
					}
					done()
				}
			}
			profile = hardware.Collect(deviceName, models)
			profile.BuildCommit, profile.AppVersion = r.BuildCommit, r.AppVersion
			profile.RenewableJobLease = true
			profile.Runtime.Engine = r.Runtime
			if profile.Runtime.Engine == "" {
				profile.Runtime.Engine = "llama.cpp"
			}
			if r.Decider != nil && r.DecisionModel != "" {
				probeCtx, done := context.WithTimeout(ctx, 4*time.Second)
				check, ok := r.Decider.(interface {
					Check(context.Context, string) error
				})
				if !ok || check.Check(probeCtx, r.DecisionModel) == nil {
					profile.DecisionModels = []string{r.DecisionModel}
				}
				done()
			}
			profile.Runtime.Installed = len(models) > 0 || len(profile.DecisionModels) > 0
			sampledAt = time.Now()
		}
		var response struct {
			protocol.Job
			protocol.UpdateDirective
		}
		queryCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		status, err := r.Client.Request(queryCtx, http.MethodPost, "/v1/nodes/lease", profile, &response)
		cancel()
		if err != nil {
			r.Logger.Warn("coordinator temporarily unavailable", "error", err)
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay + time.Duration(rand.Intn(500))*time.Millisecond):
			}
			if delay < 20*time.Second {
				delay *= 2
			}
			continue
		}
		delay = time.Second
		if response.UpdateRequired {
			if r.OnUpdate == nil {
				return errors.New("Host requires a newer compatible worker")
			}
			return r.OnUpdate(ctx, response.UpdateDirective)
		}
		if r.Client.OnReady != nil {
			r.Client.OnReady()
		}
		work := response.Job
		if status == http.StatusNoContent {
			continue
		}
		r.Logger.Info("inference job started", "job_id", work.ID, "model", work.Request.Model)
		jobCtx, stop := r.beginJob(ctx, work)

		var answer string
		var generateErr error
		if jobCtx.Err() != nil {
			generateErr = jobCtx.Err()
		} else if work.Kind == "decision" {
			if r.Decider == nil || work.Request.Model != r.DecisionModel {
				generateErr = errors.New("decision worker cannot run requested model")
			} else {
				var raw json.RawMessage
				raw, generateErr = r.Decider.Decide(jobCtx, work.Request.Model, work.Decision)
				if generateErr == nil {
					answer = string(raw)
				}
			}
		} else if work.Kind != "" && work.Kind != "chat" {
			generateErr = errors.New("unsupported worker job kind")
		} else if r.Engine == nil || (r.Model != "*" && work.Request.Model != r.Model) {
			generateErr = errors.New("worker cannot run requested model")
		} else if work.Request.Stream {
			if engine, ok := r.Engine.(interface {
				GenerateStream(context.Context, protocol.ChatRequest, func([]byte) error) error
			}); ok {
				reader, writer := io.Pipe()
				stopUpload := context.AfterFunc(jobCtx, func() { reader.CloseWithError(jobCtx.Err()) })
				uploaded := make(chan error, 1)
				go func() {
					err := r.Client.UploadJobStream(jobCtx, work.ID, reader)
					reader.CloseWithError(err)
					uploaded <- err
				}()
				generateErr = engine.GenerateStream(jobCtx, work.Request, func(frame []byte) error {
					payload := bytes.TrimSpace(bytes.TrimPrefix(frame, []byte("data: ")))
					_, err := writer.Write(append(payload[:len(payload):len(payload)], '\n'))
					return err
				})
				writer.CloseWithError(generateErr)
				if err := <-uploaded; generateErr == nil {
					generateErr = err
				}
				stopUpload()
			} else {
				generateErr = errors.New("worker engine does not support streaming")
			}
		} else {
			answer, generateErr = r.Engine.Generate(jobCtx, work.Request)
		}

		if generateErr == nil && jobCtx.Err() != nil {
			generateErr = jobCtx.Err()
		}
		stop()
		out := boundedResult(answer, generateErr)
		resultCtx, done := context.WithTimeout(ctx, 15*time.Second)
		_, err = r.Client.Request(resultCtx, http.MethodPost, "/v1/nodes/result/"+work.ID, out, nil)
		done()
		if err != nil {
			r.Logger.Error("could not submit result", "job_id", work.ID, "error", err)
		}
	}
	return nil
}

// A renewable assignment has a shorter worker-side safety bound. A worker
// must stop sending output after losing contact with the lease owner.
func (r *Runner) beginJob(ctx context.Context, work protocol.Job) (context.Context, func()) {
	path := "/v1/nodes/jobs/" + work.ID
	method := http.MethodGet
	var jobCtx context.Context
	var cancel context.CancelFunc
	var window time.Duration
	if work.RenewalSeconds >= 12 && work.RenewalSeconds <= 120 {
		window = time.Duration(work.RenewalSeconds) * time.Second / 2
		path += "/renew"
		method = http.MethodPost
		jobCtx, cancel = context.WithCancel(ctx)
	} else {
		jobCtx, cancel = context.WithTimeout(ctx, 3*time.Minute)
	}
	poll := func(deadline time.Time) (bool, bool) {
		pollCtx, stop := context.WithDeadline(jobCtx, deadline)
		defer stop()
		var state struct {
			Status string `json:"status"`
		}
		status, err := r.Client.Request(pollCtx, method, path, nil, &state)
		if err == nil {
			return state.Status == "running", state.Status != "running"
		}
		return false, status == http.StatusUnauthorized || status == http.StatusNotFound || status == http.StatusConflict
	}

	lastRenewal := time.Now()
	if window > 0 {
		ok, _ := poll(lastRenewal.Add(5 * time.Second))
		if !ok {
			cancel()
			return jobCtx, cancel
		}
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-jobCtx.Done():
				return
			case <-ticker.C:
			}
			now := time.Now()
			deadline := now.Add(5 * time.Second)
			if window > 0 && lastRenewal.Add(window).Before(deadline) {
				deadline = lastRenewal.Add(window)
			}
			ok, lost := poll(deadline)
			if ok {
				lastRenewal = now
			}
			if lost || window > 0 && !time.Now().Before(lastRenewal.Add(window)) {
				cancel()
				return
			}
		}
	}()
	return jobCtx, func() {
		cancel()
		<-stopped
	}
}

// boundedResult enforces BOTH the coordinator's 512 KiB text ceiling and
// its 1 MiB HTTP JSON body limit. Escape-heavy text can be much larger on
// the wire; check its actual encoding without reducing valid ASCII limits.
func boundedResult(answer string, generateErr error) protocol.JobResult {
	if generateErr != nil {
		message := generateErr.Error()
		if len(message) > 1000 {
			message = message[:1000]
		}
		return protocol.JobResult{Error: message}
	}
	const maxResultBytes = 1 << 19
	result := protocol.JobResult{Result: answer}
	if len(answer) <= maxResultBytes {
		if encoded, err := json.Marshal(result); err == nil && len(encoded) <= 1<<20 {
			return result
		}
	}
	return protocol.JobResult{Error: "inference result exceeds coordinator limit; reduce max_tokens"}
}
