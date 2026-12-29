# Cluster hardening and performance

Baseline for PR [#148](https://github.com/rfdetoni/nodexlm/pull/148) was
`main@55bea10a7d70ae0d9c4800fa83fa9de80417aeef` and
`feat/cluster-reliability-performance-hardening@4cfa93fb3a6eb4147e60799a7de6ac59231515c4`.
All eight workflows completed successfully on the previous HEAD. The [checks there](https://github.com/rfdetoni/nodexlm/pull/148/checks)
included CPU native E2E, Trellis CPU and Android CPU candidate build, Go, security,
iOS build benchmark rendering, and a test-only Android APK. On that HEAD the Android UI compilation,
Windows cross-build, OpenAI SDK acceptance, security fuzzing, permanent APK signing and Pages deploy
had conditional skips. The Android cross-compiled Trellis artifact is a candidate.

## Tracker

**Validated** means the stated code-level acceptance test ran. **Awaiting validation**
means a remaining environment-specific gate applies. **Partial** means a concrete
part of the requested behavior remains. **Blocked** names an external dependency.
The follow-up to a52e85b preserves both native pins. The stock bundle stays at source `171527522610996f5f0acf12334e185156ca8f44`
(RPC 10.0.2). Trellis stays at `dc5521842f7991ceae73139f9d242d8f877e12d4`
(RPC 10.0.3, experimental). Both pins were checked for HELLO framing,
command numbering, reply order and one-way graph commands.

| ID | State | Evidence and closure criterion |
| --- | --- | --- |
| STAB-01 | Partial | Loaded snapshots exclude sessions already present at the preflight boundary. `internal/rpcmesh/session_watchdog.go` and `hub.go` track the oldest reply per session, ignore unrelated uploads, close both ends on expiry and leave idle sessions without an application timer. Rust enables TCP keepalive and bounds writes. Tests cover fragmentation, coalescence, EOF, replacement and graph fences. Network DROP timing and per-model session attribution across physical platforms still need validation. |
| SEC-01 | Blocked | QR and manual invitations use a 256-bit, single-use credential with an out-of-band certificate pin. Concurrent TLS redemption, plaintext rejection and session replacement are covered by `TestTLSInvitationIsBoundAndSingleUse`. The short-code flow still uses the legacy commitment. Stable APK and desktop tag guards stay active. Select and review an interoperable, maintained PAKE implementation against the [SPAKE2](https://www.rfc-editor.org/rfc/rfc9382) or [OPAQUE](https://www.rfc-editor.org/rfc/rfc9807) requirements, migrate Go, Kotlin and iOS together, verify official vectors and commission independent protocol review before stable release. |
| EXTRA-01 | Partial | `internal/local/native_health.go` fences idle endpoints after two failed readiness probes, with request admission cancelling any in-flight probe. Native process exit is checked at generation boundaries. The idle unit tests exercise both paths. Healthy HTTP with stuck GPU work can still require an explicit native compute signal. Add application-independent graph progress in both native pins and validate responsive-HTTP hangs on CPU/GPU/mobile. |
| EXTRA-02 | Partial | Exact ABI lookup is shared by Go policy, probes, benchmark and Guest advertisement. `internal/coordinator/runtime_policy.go` fences on engine, release, revision, ABI or device-layout change. Keep experimental Trellis eligibility and preflight. Validate automatic stock→Trellis→stock, graph and tensor self-tests, and rollback on physical Android and GPU before promotion. |
| STAB-02 | Partial | `internal/dashboard/recovery.go` and `internal/protocol/inference_error.go` surface `guest_lost`, `native_stalled` and `runtime_unhealthy`. Dashboard, CLI and OpenAI preserve codes after failure. OpenAI regressions cover a partial tool call and a failure before the first SSE event. An optional idempotent pre-output retry and physically interrupted decode still require acceptance. |
| STAB-03 | Partial | Startup and idle checks share `nativeHealthReady`. Idle fencing has two consecutive failures, short probes and cancellation on activity. Recovery stays in the model manager. Verify restart backoff across repeated process crashes and tune an adaptive interval with data. |
| PERF-02 | Partial | `internal/rpcmesh/compression.go` retains negotiated raw/deflate. TLS A/B data is below. Compare zstd against deflate on real tensor data and mobile CPU/energy before adding a codec or negotiating a new format. |
| FALL-01 | Partial | `internal/dashboard/recovery.go` excludes failed Guests and reuses the model manager to recover the same model before a later generation. Those paths preserve explicit primary choices and avoid replay. Exercise memory-constrained subset/Host-only paths and explicit, streaming whole-model/external fallback. |
| SEC-02 | Blocked | Stock POSIX uses private sockets when available. Windows loopback in `cmd/nodexlm/main.go` provides no per-process authentication. Requires a supported authenticated IPC or native protocol change, a pinned build and unprivileged same-user isolation testing on Windows. |
| SEC-03 | Blocked | Stable and offline desktop installers require SLSA provenance from the exact release workflow. Offline verification uses operator-provided roots and a local bundle. The POSIX smoke fixture tests verification dispatch, checksum rejection and prior-install preservation. Existing pinned SHA-256 and runtime-integrity checks are in `internal/llamaruntime/runtime_integrity.go` and `trellis_integrity.go`. Release engineering needs an independently provisioned trust anchor and verified manifests, SBOM and attestations on all installers and runtime paths, including offline verification and staged rollback. |
| SEC-04 | Partial | `internal/coordinator/authority.go` and handoff tests cover signed authority epochs and revocation. Certificate and credential rotation with signed continuity, bounded overlap and termination of old sessions still needs implementation across platforms. |
| COMP-01 | Partial | `.github/workflows/trellis-runtime.yml` and the existing RPC candidate jobs pin and test native builds. Add scheduled upstream candidate rebases with patch replay, E2E, pinned perplexity and microbench before manual promotion. |
| COMP-02 | Partial | `internal/local/runtime_registry.go` describes actual adapters and checks the loaded-model registry on external local workers. A measured per-platform availability/capability catalog shared by API and UI remains. |
| EXTRA-03 | Partial | `internal/dashboard/memory_admission.go`, `hybrid_policy.go` and `internal/clusterplan` already use layer bytes and KV estimates. Close coverage for native scratch, PLE, shared VRAM and mixed-node OOM with hardware runs. |
| EXTRA-04 | Partial | `internal/local/native_activity.go`, `internal/dashboard/benchmark_workloads.go` and relay counters expose wall time and traffic by direction, with measurement limits. Exclusive compute and native communication waits still need independent timing on each backend. |
| EXTRA-05 | Partial | Go and Android Rust adapt compression per stream direction by observed savings. TLS microbench distinguishes compressed and raw frames. Traffic-class, CPU/decode-cost and thermal-aware policy still need measurements and validation. |
| EXTRA-06 | Partial | `internal/dashboard/benchmark_placement.go` and `hybrid_policy.go` apply measured placement guards. Add measured slow-Guest exclusion for multi-Guest placements, with hysteresis and safe transition testing. |
| EXTRA-07 | Partial | `internal/safedownload/content_cache.go` reuses verified file content. Live native weights remain session-owned. A validated runtime/ABI/hash/lease-aware reuse protocol and PLE scoping remain. |
| EXTRA-08 | Partial | `internal/dashboard/benchmark_placement.go` compares controlled topologies and favors a smaller viable placement. Add load-time amortization and measured whole-model-remote comparison across representative sessions. |
| PERF-04 | Partial | `internal/dashboard/autotune.go` exercises supported configuration variants and honors cancellation. Tuning has a 20-minute measurement budget and drops a candidate once two runs can no longer meet the median threshold. TTL-bound measured fingerprints and a wider comparison of tuning strategies remain. |
| PERF-05 | Partial | Benchmark workloads distinguish prefill and decode. `internal/clusterplan/adaptive.go` uses link/placement measurements. Workload-aware prefill/decode modeling and physical transition validation remain. |
| STAB-04 | Partial | `internal/rpcmesh/hub.go` caps claimed plus waiting connections per relay and shares tunnel limits. Local OpenAI and dashboard inference use caller cancellation. CLI chat keeps the dial limit and supports Ctrl-C. Go whole-model workers negotiate a 40-second renewable lease, self-fence if contact is lost and reject expired renewals or late results. Android whole-model workers retain the fixed lease until their native cancellation path is validated. |
| STAB-05 | Partial | `internal/openai/store.go` and `internal/coordinator/jobs.go` keep bounded state in RAM. Optional consent-driven durable recovery and exactly-once restart tests are pending. |
| STAB-06 | Awaiting validation | `Dockerfile` pins verified registry digests and includes an unprivileged readiness check. `compose.yaml` limits logs and uses host loopback for management. `deploy/nodexlm.service` supplies systemd isolation. Go readiness and systemd script tests ran; the Docker gate needs a Docker runner. |
| STAB-07 | Partial | RPC tests reproduce missing replies and EOF. `scripts/e2e-rpc.py` can stop an enrolled same-machine Guest and checks recovery of the same model. A privileged LAN fault matrix for DROP/Doze/disk-full and a two-week soak remain unexecuted. |
| FALL-02 | Partial | `internal/safedownload/fetch.go` and `ranges.go` implement verified staging and resumption. Precompiled stock RPC now accepts one explicit, public HTTPS mirror and uses the embedded digest directly. Redirects and runtime-source fallback are rejected for that mirror. Resumption and mirror support for model/PLE downloads remain. |
| FALL-03 | Partial | `internal/llamaruntime/runtime_integrity.go` and `cmd/nodexlm/guest_update.go` cover verified installs and update recovery. Persist and verify a last-known-good device/driver/backend record with explicit rollback tests. |
| FALL-04 | Partial | `internal/local/backend.go` rejects incompatible native settings explicitly. Add evidence-based alternatives for KV, speculation and context without changing quality parameters implicitly. |
| SEC-05 | Partial | Existing global Origin, CORP and authentication scopes are exercised by dashboard tests; paired control clients reject redirects. Console and inference authorization share bounded per-origin failure tracking and return HTTP 429 with Retry-After. Correct credentials still work after failures. Session-scoped tracking on the LAN coordinator remains. |
| SEC-06 | Partial | `security.yml` runs bounded framing, fragmentation, discovery and archive fuzzing on schedule/manual dispatch. Signed peer-grant verification also has a scheduled fuzz target. Extend to manifests and JNI/Android parsers. |
| SEC-07 | Partial | `internal/protocol/peer_grant.go` binds proofs to nonce, grant, scope and epoch, with replay and age checks. Both peers still use wall-clock windows. Replace the proof timing dependency with a challenged, cross-platform flow and test skew without relaxing replay protection. |
| COMP-03 | Partial | CGO-disabled Go builds passed for Linux ARMv7, Darwin amd64 and Windows amd64/arm64. Native software, driver and physical validation is still required before advertising new GGML targets. |
| COMP-04 | Partial | Explicit HTTPS pairing now accepts bracketed directly attached ULA IPv6 and IPv6 loopback. Scoped link-local addresses, IPv6 discovery and physical mixed-network tests remain. |
| COMP-05 | Validated | The Host accepts `--model-aliases alias=model.gguf` or `NODEXLM_MODEL_ALIASES`. `internal/dashboard/pool.go` resolves aliases only for loaded models, rejects duplicate keys and lists loaded aliases in `/v1/models`. Dashboard and OpenAI share canonical resolution. HTTP tests and the native cluster E2E exercise listing and inference. |
| EXTRA-09 | Partial | Relay capacity and blocked writes are bounded in Go and Rust. Adaptive backpressure across memory, upload parallelism, bandwidth and temperature requires representative multi-device throughput and memory tests. |
| EXTRA-10 | Partial | `internal/dashboard/inference_resources.go` and existing device/transfer reporting expose inference estimates. Actual per-process control-plane/native RSS, CPU and VRAM accounting remains platform-specific work. |
| EXTRA-11 | Partial | `internal/dashboard/benchmarks_cache.go` persists a capped, atomic 24-hour cache without prompts and bounds reads from the on-disk cache to 1 MiB. Require authenticated model content identity, driver and network/topology invalidation before wider automatic placement reuse. |
| EXTRA-12 | Partial | `BenchmarkRPCFramingTLS` measures synthetic raw vs compressible fixtures in both directions. Extend with representative tensor classes, codec CPU/RSS and Android thermal/energy data. |
| FALL-05 | Partial | `internal/config/config.go` persists the enrolled URL. CLI accepts an explicit Host/pin and supports DNS-SD where available. Desktop `guest --server` verifies the enrolled pin, credential and current cluster authority before persisting the new address. Automatic discovery-driven migration and mobile UX remain. |
| SEC-08 | Partial | E2E diagnostic output masks pairing codes and relay warnings omit private socket paths. Security tooling is pinned to govulncheck v1.10.0. Complete signed upstream provenance, credential/URL redaction and audit remaining action refs and dependency sources. |
| COMP-06 | Partial | `docs/GUIA_ANDROID.md` documents foreground, Doze and OEM behavior and `docs/PRIVATELM_MOBILE_FOLLOWUP.md` records the foreground-only iOS limit. Validate across physical Android versions/ROMs and iOS before extending compatibility claims. |
| COMP-07 | Validated | `go.mod` sets Go 1.26.12 as the minimum and retains Go 1.27.5 as the preferred CI/build toolchain. Minimum patched version and preferred toolchain address Go security advisories. |
| PERF-01 | Validated | TLS 1.3 loopback A/B shows one fewer underlying TCP write for compact frames and no write savings on 64 KiB raw frames. `compression.go` only coalesces within the 16 KiB TLS plaintext limit. The 64 KiB wire framing contract is unchanged. |
| PERF-03 | Validated | `internal/local/stream.go` validates every joined data event and compacts only multiline JSON. `internal/openai/stream.go` emits valid data fields, requires protocol-specific termination and preserves partial tool/error events. Go and native SSE E2E cover the changed paths. The official OpenAI and Agents SDK scripts also passed locally with the pinned native archive and verified GGUF fixtures. |
| PERF-06 | Validated | `internal/netclient/client_test.go` shows paired TLS 1.3 connection reuse, certificate pinning and redirect rejection. The idle per-origin pool stays at eight. No end-user latency or idle-memory speedup is inferred from this check. |

## Simplification review

- Removed shared dashboard/OpenAI whole-request inference deadlines and the
  settings-dependent timeout resolver. Caller cancellation is propagated by the
  same request contexts. Chat CLI removes only the response-header bound on its
  dedicated inference client and retains the connect bound.
- Removed the test-only `ServeTunnel`, `Hub.Endpoints`, and
  `preflightRPCGuests` wrappers, the unreferenced `Server.RPCEndpoints` and
  `pairing.ListenAddress`, and the relay bridge forwarding wrapper. Full-tree
  reference searches covered production and tests. Consumers moved to
  `ServeRuntimeTunnel`, `ReadyNodes`, `preflightRPCGuestsRuntime` or
  `bridgeTracked`. No public HTTP route used those symbols.
- Replaced separate native startup and idle HTTP request logic with
  `nativeHealthReady`. A probe owns its cancellation and cannot publish stale
  health after request admission or process replacement. Relay socket directories
  are owned and cleaned up per relay, including after revocation.
- Replaced Go's split version and patch helpers with a single pinned stock/Trellis
  version lookup. Runtime admission still requires the native data-path probe.
- Native tunnel supervision uses a timer only for an observable pending reply.
  It cannot determine graph compute progress from the passive wire. The first
  reply after one-way graph work remains unbounded until its full header arrives.
  Transport failures remain subject to OS keepalive and write bounds.
- Reused existing workflows and dependencies. Docker runs on relevant PRs, and
  the existing security job runs the extra fuzz targets only when scheduled or
  dispatched. Pages still render independently of opt-in publication.

## Bottleneck audit follow-up

- Model display inventory reuses GGUF metadata while shard identities, sizes and
  modification times match. The loading path still performs independent tensor
  validation. Buffered GGUF parsing cuts per-value reads and heap allocations.
- Host admission bounds pending generations by slot count and accounts for
  Linux cgroup memory limits. Whole-model workers send one ordered NDJSON stream
  per job. Desktop and Android Guests require the matching Host release.
- The Host, plan preview and controlled benchmarks share the admitted RPC
  device split. Benchmarks record the available device and driver identity and
  invalidate when the sampled model fingerprint changes. Speed mode requires a
  matching single-Guest benchmark to win decode, elapsed latency and cold load.
- Secondary resident processes share the Host model library and benchmark
  history. Android RPC is provided by one transport and desktop provisioning
  uses the pinned stock runtime path. The old Kotlin relay, unpopulated
  upstream stock artifact branch and unused autotune persistence were removed.
- HTTP/2 SSE deadlines apply to writing an event and clear after flushing it.

## Validation and reproduction

- Go `go test -race ./... -timeout 120s`, `go vet ./...`, formatting and
  CGO-disabled cross builds for Linux ARMv7, Darwin amd64 and Windows amd64/arm64.
  Use `GOTOOLCHAIN=local go test ./... -timeout 120s` with Go 1.26.12 to test
  the minimum explicitly.
- Rust 1.94.0 `cargo test --locked` in `android/rpc-rust`. This exercises the
  Linux host target of the Rust transport crate. Android NDK, Gradle, APK
  signing and iOS/Metal must be checked on their appropriate runners.
- JavaScript console checks and real Chromium/Playwright covered login, multi-turn
  SSE, history, cancellation and responsive layout with two native Guests. The
  official OpenAI SDK and Agents SDK passed tools, Chat Completions, Responses
  and embeddings with the verified Qwen and BGE fixtures from the workflow.
- Installer smoke, Android change-scope script,
  systemd handoff script, benchmark-cluster/lab tests, benchmark rendering,
  coordinator smoke and `govulncheck@v1.10.0` were exercised on Linux.
- The real E2E uses two independently enrolled CPU Guests, the pinned stock
  RPC archive and the hash-verified `stories260K.gguf`, on a Linux amd64 VM
  exposing AMD EPYC 9V45 vCPUs. The environment denies AF_UNIX socket creation
  and netlink multicast inventory. Use `NODEXLM_TEST_RPC_TRANSPORT=tcp`
  locally with the existing script and the verified fixture paths from
  `e2e-rpc.yml`. Set `NODEXLM_TEST_PREPLANNED_UPLOAD=1` and
  `NODEXLM_TEST_GUEST_FAILURE=1` for the two-direction load and recovery checks.
- The optional Linux cancel-during-load polling fixture (`NODEXLM_TEST_DEVICE_MICROBENCH=1`)
  missed the 1.2 MB model load locally on both the previous HEAD and the changed
  tree. It needs a workload with an observable upload window. The native
  microbench executed before that failure.
- `go test ./internal/rpcmesh -run '^$' -bench '^BenchmarkRPCFramingTLS$' -benchmem -benchtime=200ms -count=3`
  measured synthetic frames on loopback, with the pinned Go toolchain. Deflate
  frames used 2→1 underlying TCP writes and 142→120 bytes in both directions.
  Raw frames used about 5 writes and 65,654 bytes in both cases. Timing varied
  between runs. The benchmark excludes codec encoding time, uses synthetic data
  and counts calls to the TCP connection. The benchmark does not measure OS
  syscalls, GPU time, energy, production RSS or a 15% reduction in model load.
- For physical runs, use `scripts/hardware-acceptance.py --help`,
  `docs/GUIA_ANDROID.md` and `docs/OPERATIONS.md`. Record matching model hashes,
  runtime/backend/driver versions, network and workload settings, TTFT/prefill/
  decode p50/p95, tokens/s, CPU/RSS/VRAM and bytes per direction. Validate idle
  failure within 60 seconds and confirmed fault propagation within five seconds.
  Test silent TCP DROP within 120 seconds on an isolated LAN with a privileged
  network operator, then exercise cancellation, CPU/GPU/thermal transitions,
  Android ARM64/ARMv7, iOS, Windows, Trellis/PLE and a two-week soak. No physical
  hardware, energy or independent security audit result is claimed here.

## Update and release

Use matched Host and Guest application builds through the existing release
pipelines. The native revisions, wire framing, pairing format and credentials
remain compatible with this branch. The stable pairing gate remains active.
The Docker readiness command is `nodexlm healthcheck`. It targets the default
loopback console, or `--addr 127.0.0.1:<port>` with a custom console port.
`/healthz` is liveness and `/readyz` reports control-plane readiness while the
Host is accepting work. No model is required for readiness.
