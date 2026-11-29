# Cluster reliability and performance — execution backlog

Baseline: main 55bea10. One branch/PR, preserve mandatory checks and existing
runtime pins. No physical performance claims until measured.

## First delivery (CI acceptance pending)

- PERF-01: coalesce framed writes, retain 64 KiB protocol; benchmark required.
- PERF-03: byte-oriented SSE, validate every JSON event; no false DONE.
- PERF-06: paired client idle pool only.
- STAB-01 / EXTRA-01: TCP keepalive and per-write deadline; this detects
  transport failure, not a native computation hang. No idle read deadline.
- STAB-02: cancel an active distributed generation on observed relay loss.
  No automatic retry or model change. Structured API code/epoch and explicit
  idempotent retry are still pending.
- STAB-06: log rotation; health endpoints, digest and service watchdog pending.
- SEC-05: CORP header; global Origin and other headers already present.
  Authentication throttling pending.
- SEC-06: framed-read fuzz target with scheduled/manual fuzz; other parsers pending.
- CI: benchmark rendering remains mandatory; Pages publication requires
  repository variable NODEXLM_PUBLISH_BENCHMARKS=true and configured Pages.

## Remaining execution sequence

1. Native liveness: STAB-01, STAB-03, STAB-04, STAB-07, EXTRA-01. Per-session
   request/response progress from the pinned engines, idle health checks,
   explicit limits and network chaos tests. Never infer failure from idle bytes.
2. Security: SEC-01 (standard PAKE or independent audit), SEC-02, SEC-03,
   SEC-04, SEC-05, SEC-06, SEC-07, SEC-08. Fail closed on release signatures;
   establish independently controlled signing trust, not self-issued trust.
3. Placement and compression: PERF-02, PERF-04, PERF-05, EXTRA-02 through
   EXTRA-12. Measure prefill/decode, real memory and per-direction link costs;
   avoid new dependencies until data warrants them.
4. Recovery/persistence: STAB-02, STAB-05, STAB-06, FALL-01 through FALL-05.
   Never silently replay a streamed response, change model, or use external AI.
5. Compatibility: COMP-01 through COMP-07. Candidate-only upstream rebases,
   capability catalog, platform builds, dual-stack discovery, explicit aliases,
   OEM guidance, reproducible toolchains.

## Gates

Go/race/vet and targeted RPC E2E on the exact PR revision. Android build
when Android or native sources change; physical Android interoperability remains required. Check native
protocol parity, including Trellis/Android. Physical matrix: CPU, Vulkan,
CUDA, Metal, ARMv7/ARM64, mixed topology. Measure MTTR, load, prefill, decode,
CPU and RAM against identical baseline. Do not declare native hang detection,
release provenance, PAKE audit or physical acceptance complete from unit tests.
