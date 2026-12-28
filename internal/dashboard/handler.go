// Copyright (C) 2026 Rodrigo Felipe de Toni Grave
// SPDX-License-Identifier: AGPL-3.0-only
package dashboard

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/rfdetoni/nodexlm/internal/catalog"
	"github.com/rfdetoni/nodexlm/internal/clusterplan"
	"github.com/rfdetoni/nodexlm/internal/hardware"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rfdetoni/nodexlm/internal/coordinator"
	"github.com/rfdetoni/nodexlm/internal/local"
	compat "github.com/rfdetoni/nodexlm/internal/openai"
	"github.com/rfdetoni/nodexlm/internal/protocol"
	"github.com/rfdetoni/nodexlm/internal/requestlog"
)

//go:embed static/*
var static embed.FS

type Dashboard struct {
	Manager        *Manager
	Cluster        *coordinator.Server
	admin          [32]byte
	apiKey         [32]byte
	apiEnabled     bool
	hardwareMu     sync.Mutex
	hardwareAt     time.Time
	hardwareReport protocol.Device

	benchmarkStreaming atomic.Bool
	authMu             sync.Mutex
	authFailures       map[string]authWindow
}

// The UI uses one short-lived snapshot for duplicate cluster/catalog polls.
// Memory admission for loading models continues collecting live hardware.
func (d *Dashboard) hostSnapshot() protocol.Device {
	d.hardwareMu.Lock()
	defer d.hardwareMu.Unlock()
	if d.hardwareAt.IsZero() || time.Since(d.hardwareAt) >= 8*time.Second {
		name, _ := os.Hostname()
		d.hardwareReport = hardware.Collect("Host: "+name, nil)
		d.hardwareAt = time.Now()
	}
	host := d.hardwareReport
	host.Runtime = d.Manager.hostRuntime()
	host.Status = "online"
	host.LastSeen = time.Now()
	return host
}

func New(manager *Manager, cluster *coordinator.Server, adminToken string) *Dashboard {
	return &Dashboard{Manager: manager, Cluster: cluster, admin: sha256.Sum256([]byte(adminToken))}
}
func (d *Dashboard) Handler() http.Handler {
	mux := http.NewServeMux()
	cluster := d.Cluster.Handler()
	mux.Handle("GET /healthz", cluster)
	mux.Handle("GET /readyz", cluster)
	openAI := &compat.Handler{Forward: d.Manager.openAI, Decision: d.decide, Target: d.chat, Models: func() []string { return d.Manager.modelIDs(true) }, ResolveModel: d.Manager.resolveLoadedModel, Observe: d.Manager.recordInference, Vision: d.Manager.HasVision}
	inferenceAPI := d.inference(openAI.ServeHTTP)
	mux.HandleFunc("GET /metrics", d.api(func(w http.ResponseWriter, r *http.Request) { d.Cluster.WriteMetrics(w); d.Manager.WriteMetrics(w) }))
	mux.HandleFunc("POST /api/bench/rpc-device/{id}", d.api(func(w http.ResponseWriter, r *http.Request) {
		sample, err := d.Manager.MeasureRPCDevice(r.Context(), r.PathValue("id"))
		if err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, sample)
	}))
	mux.HandleFunc("POST /api/bench/stream", d.api(d.benchmarkStream))
	mux.HandleFunc("POST /api/bench/inference", d.api(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model    string `json:"model"`
			Node     string `json:"node_id"`
			Extended bool   `json:"extended,omitempty"`
		}
		if !decode(w, r, &input) {
			return
		}
		sample, err := d.Manager.benchmarkInference(r.Context(), input.Model, input.Node, input.Extended)
		if err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, sample)
	}))
	mux.HandleFunc("POST /api/bench/inference-series", d.api(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model  string `json:"model"`
			Rounds int    `json:"rounds"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.Rounds < 2 || input.Rounds > 10 {
			failure(w, 400, errors.New("cluster series requires 2–10 rounds"))
			return
		}
		rows, err := d.Manager.benchmarkSeries(r.Context(), input.Model, "cluster", false, input.Rounds)
		if err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, rows)
	}))
	mux.HandleFunc("GET /api/bench/model-identity", d.api(func(w http.ResponseWriter, r *http.Request) {
		identity, err := d.Manager.benchmarkModelIdentity(r.Context(), r.URL.Query().Get("model"))
		if err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, identity)
	}))
	mux.HandleFunc("GET /api/bench/metadata", d.api(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, d.benchmarkMetadata())
	}))
	mux.HandleFunc("POST /api/bench/stability", d.api(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model   string `json:"model"`
			Node    string `json:"node_id"`
			Minutes int    `json:"minutes"`
		}
		if !decode(w, r, &input) {
			return
		}
		if input.Minutes < 1 || input.Minutes > 60 {
			failure(w, 400, errors.New("stability duration must be 1–60 minutes"))
			return
		}
		rows, err := d.Manager.benchmarkSeriesDuration(r.Context(), input.Model, input.Node, false, 1, time.Duration(input.Minutes)*time.Minute)
		if err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, rows[0].Inference)
	}))
	mux.HandleFunc("POST /api/bench/autotune", d.api(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model string `json:"model"`
			Node  string `json:"node_id"`
		}
		if !decode(w, r, &input) {
			return
		}
		report, err := d.Manager.tuneInferenceTarget(r.Context(), input.Model, input.Node)
		if err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, report)
	}))
	mux.HandleFunc("GET /api/inference/topology", d.api(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, d.Manager.InferenceTopology())
	}))
	mux.HandleFunc("GET /api/inference/activity", d.api(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, d.Manager.InferenceActivity())
	}))
	mux.HandleFunc("GET /api/observability", d.api(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]any{"inference": d.Manager.InferenceSamples(), "nodes": d.Cluster.Observations()})
	}))
	mux.HandleFunc("GET /api/decision-workers", d.api(func(w http.ResponseWriter, r *http.Request) { reply(w, 200, d.Cluster.DecisionWorkers()) }))
	mux.HandleFunc("GET /api/resident-models", d.api(func(w http.ResponseWriter, r *http.Request) { reply(w, 200, d.Manager.LoadedModels()) }))
	mux.HandleFunc("POST /api/resident-models", d.api(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model string `json:"model"`
		}
		if !decode(w, r, &input) {
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Minute)
		defer cancel()
		if err := d.Manager.LoadModel(ctx, input.Model); err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 201, d.Manager.LoadedModels())
	}))
	mux.HandleFunc("DELETE /api/resident-models/{model}", d.api(func(w http.ResponseWriter, r *http.Request) {
		d.Manager.UnloadModel(r.PathValue("model"))
		reply(w, 200, d.Manager.LoadedModels())
	}))
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src 'self' data:; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		b, err := static.ReadFile("static/index.html")
		if err != nil {
			http.Error(w, "UI unavailable", 500)
			return
		}
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /app.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		b, _ := static.ReadFile("static/app.js")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /styles.css", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		b, _ := static.ReadFile("static/styles.css")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("POST /api/pairing/qr", d.api(d.pairingQR))
	mux.HandleFunc("GET /api/plan", d.api(func(w http.ResponseWriter, r *http.Request) {
		plan, err := d.Manager.Plan()
		if err != nil {
			failure(w, 400, err)
			return
		}
		reply(w, 200, plan)
	}))
	mux.HandleFunc("GET /api/runtimes", d.api(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, local.RuntimeRegistry())
	}))
	mux.HandleFunc("GET /api/status", d.api(func(w http.ResponseWriter, r *http.Request) {
		runtimeState := d.Manager.State()
		if d.Cluster != nil {
			runtimeState["kitt_provision"] = d.Cluster.KittProvisionSnapshot()
		}
		reply(w, 200, map[string]any{"runtime": runtimeState, "settings": d.Manager.Settings(), "download": d.Manager.DownloadState()})
	}))
	mux.HandleFunc("GET /api/cluster", d.api(func(w http.ResponseWriter, r *http.Request) {
		host := d.hostSnapshot()
		nodes := d.Cluster.DevicesSnapshot()
		devices := append([]protocol.Device{host}, nodes...)
		summary := clusterplan.Aggregate(devices, time.Now())
		reply(w, 200, map[string]any{
			"resources":  summary,
			"rpc_guests": d.Cluster.RPCNodes(),
			"rpc_stats":  d.Cluster.RPCStats(),
			"devices":    devices,
			"authority":  d.Cluster.AuthoritySnapshot(),
			"handoff":    d.Cluster.HandoffStatus(),
		})
	}))
	mux.HandleFunc("GET /api/catalog", d.api(func(w http.ResponseWriter, r *http.Request) {
		host := d.hostSnapshot()
		summary := clusterplan.Aggregate(append([]protocol.Device{host}, d.Cluster.DevicesSnapshot()...), time.Now())
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		defer cancel()
		models, err := (catalog.Hub{}).Search(ctx, r.URL.Query().Get("q"))
		if err != nil {
			failure(w, 400, err)
			return
		}
		recommendations := make([]clusterplan.Recommendation, 0, len(models))
		for _, m := range models {
			recommendations = append(recommendations, clusterplan.Assess(summary, m))
		}
		reply(w, 200, recommendations)
	}))
	mux.HandleFunc("GET /api/models", d.api(func(w http.ResponseWriter, r *http.Request) {
		items, err := d.Manager.Models()
		if err != nil {
			failure(w, 500, err)
			return
		}
		reply(w, 200, items)
	}))
	mux.HandleFunc("GET /api/models/folder", d.api(func(w http.ResponseWriter, r *http.Request) {
		reply(w, 200, map[string]string{"path": d.Manager.ModelFolder()})
	}))
	mux.HandleFunc("POST /api/models/import-directory", d.api(d.importDirectory))
	mux.HandleFunc("POST /api/models/folder/open", d.api(func(w http.ResponseWriter, r *http.Request) {
		if err := d.Manager.OpenModelFolder(); err != nil {
			failure(w, 500, err)
			return
		}
		reply(w, 200, map[string]string{"status": "opened"})
	}))
	mux.HandleFunc("DELETE /api/models/{name}", d.api(func(w http.ResponseWriter, r *http.Request) {
		if err := d.Manager.DeleteModel(r.PathValue("name")); err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 200, map[string]string{"status": "deleted"})
	}))
	mux.HandleFunc("DELETE /api/download", d.api(func(w http.ResponseWriter, r *http.Request) {
		d.Manager.CancelDownload()
		reply(w, 202, map[string]string{"status": "cancelling"})
	}))
	mux.HandleFunc("GET /api/download", d.api(func(w http.ResponseWriter, r *http.Request) { reply(w, 200, d.Manager.DownloadState()) }))
	mux.HandleFunc("POST /api/download", d.api(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			URL  string `json:"url"`
			Name string `json:"name"`
		}
		if !decode(w, r, &in) {
			return
		}
		if err := d.Manager.StartDownload(in.URL, in.Name); err != nil {
			failure(w, 400, err)
			return
		}
		reply(w, 202, map[string]string{"status": "downloading"})
	}))
	mux.HandleFunc("PUT /api/settings", d.api(func(w http.ResponseWriter, r *http.Request) {
		var s Settings
		if !decode(w, r, &s) {
			return
		}
		if err := d.Manager.Update(s); err != nil {
			failure(w, 400, err)
			return
		}
		reply(w, 200, s)
	}))
	mux.HandleFunc("POST /api/models/apply", d.api(func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Model   string `json:"model"`
			Replace bool   `json:"replace,omitempty"`
		}
		if !decode(w, r, &input) {
			return
		}
		if err := d.Manager.applyAutomaticModel(input.Model, input.Replace); err != nil {
			failure(w, 409, err)
			return
		}
		reply(w, 202, d.Manager.State())
	}))
	mux.HandleFunc("POST /api/load", d.api(func(w http.ResponseWriter, r *http.Request) {
		if err := d.Manager.StartLoad(); err != nil {
			failure(w, 400, err)
			return
		}
		reply(w, 202, d.Manager.State())
	}))
	mux.HandleFunc("POST /api/inference/cancel-load", d.api(func(w http.ResponseWriter, r *http.Request) {
		d.Manager.CancelLoad()
		reply(w, 200, d.Manager.State())
	}))
	mux.HandleFunc("POST /api/unload", d.api(func(w http.ResponseWriter, r *http.Request) { d.Manager.Unload(); reply(w, 200, d.Manager.State()) }))

	mux.HandleFunc("POST /api/chat", d.api(d.chat))
	mux.HandleFunc("POST /api/documents/text", d.api(d.documentText))
	mux.HandleFunc("POST /api/chat/fallback", d.api(d.fallback))
	mux.HandleFunc("POST /api/images/generations", d.api(d.generateImage))
	mux.HandleFunc("POST /v1/images/generations", d.inference(d.generateImage))

	return requestlog.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Dashboard access is exclusively via loopback; use an SSH tunnel for remote management.
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		ip := net.ParseIP(host)
		if !(strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())) {
			if compat.IsPath(r.URL.Path) {
				compat.Error(w, 403, "API access requires loopback", "", "forbidden")
			} else {
				http.Error(w, "localhost only", 403)
			}
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			if err != nil || u.Scheme != "http" || u.Host != r.Host {
				if compat.IsPath(r.URL.Path) {
					compat.Error(w, 403, "Origin rejected", "", "forbidden")
				} else {
					http.Error(w, "origin rejected", 403)
				}
				return
			}
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cache-Control", "no-store")
		if compat.IsPath(r.URL.Path) {
			inferenceAPI(w, r)
			return
		}
		if r.URL.Path == "/api/documents/text" {
			r.Body = http.MaxBytesReader(w, r.Body, (16<<20)+1)
			mux.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/v1/") && r.URL.Path != "/v1/models" &&
			r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/v1/images/generations" {
			cluster.ServeHTTP(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		mux.ServeHTTP(w, r)
	}))
}

// bearerHash parses and hashes an Authorization bearer token once.
func bearerHash(header string) ([32]byte, bool) {
	if !strings.HasPrefix(header, "Bearer ") {
		return [32]byte{}, false
	}
	return sha256.Sum256([]byte(strings.TrimPrefix(header, "Bearer "))), true
}

func (d *Dashboard) api(next http.HandlerFunc) http.HandlerFunc {
	return d.authorized(next, false)
}
func decode(w http.ResponseWriter, r *http.Request, out any) bool {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		http.Error(w, "JSON required", 415)
		return false
	}
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(out); err != nil {
		http.Error(w, "invalid JSON", 400)
		return false
	}
	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		http.Error(w, "unexpected JSON trailing data", 400)
		return false
	}
	return true
}
func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
func failure(w http.ResponseWriter, code int, err error) {
	reply(w, code, map[string]string{"error": err.Error()})
}

// SetAPIKey configures a credential restricted to inference endpoints. Call before serving.
func (d *Dashboard) SetAPIKey(key string) error {
	if len(key) < 32 {
		return fmt.Errorf("API key must contain at least 32 characters")
	}
	digest := sha256.Sum256([]byte(key))
	if subtle.ConstantTimeCompare(digest[:], d.admin[:]) == 1 {
		return fmt.Errorf("API key must differ from admin token")
	}
	d.apiKey = digest
	d.apiEnabled = true
	return nil
}
func (d *Dashboard) inference(next http.HandlerFunc) http.HandlerFunc {
	return d.authorized(next, true)
}

func (d *Dashboard) authorized(next http.HandlerFunc, allowInference bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		hash, ok := bearerHash(r.Header.Get("Authorization"))
		if ok && (subtle.ConstantTimeCompare(hash[:], d.admin[:]) == 1 ||
			allowInference && d.apiEnabled && subtle.ConstantTimeCompare(hash[:], d.apiKey[:]) == 1) {
			next(w, r)
			return
		}

		status, message, code := http.StatusUnauthorized, "Invalid API key", "invalid_api_key"
		if retry := d.authRetryAfter(r.RemoteAddr); retry > 0 {
			w.Header().Set("Retry-After", fmt.Sprint(retry))
			status, message, code = http.StatusTooManyRequests, "Too many authentication failures", "auth_rate_limit"
		}
		if compat.IsPath(r.URL.Path) {
			compat.Error(w, status, message, "", code)
		} else {
			http.Error(w, strings.ToLower(http.StatusText(status)), status)
		}
	}
}

type authWindow struct {
	until time.Time
	count int
}

// Keep bounded state by transport IP. Valid credentials skip this path.
func (d *Dashboard) authRetryAfter(remote string) int {
	source, _, err := net.SplitHostPort(remote)
	if err != nil {
		source = ""
	}
	now := time.Now()
	d.authMu.Lock()
	defer d.authMu.Unlock()
	if d.authFailures == nil {
		d.authFailures = make(map[string]authWindow)
	}
	window := d.authFailures[source]
	if !now.Before(window.until) {
		const duration = 30 * time.Second
		if len(d.authFailures) >= 64 {
			for ip, entry := range d.authFailures {
				if !now.Before(entry.until) {
					delete(d.authFailures, ip)
				}
			}
			if len(d.authFailures) >= 64 {
				return int(duration / time.Second)
			}
		}
		window = authWindow{until: now.Add(duration)}
	}
	if window.count >= 10 {
		return int((window.until.Sub(now) + time.Second - 1) / time.Second)
	}
	window.count++
	d.authFailures[source] = window
	return 0
}
