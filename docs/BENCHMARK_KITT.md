# Comparing KITT Inference and llama.cpp

Keep NodexLM's production backend until a repeatable comparison on physical
hardware favors the candidate. A local engine throughput result is not a
cluster result. Compare the same checkpoint (SHA-256 recorded), machine,
context, CPU thread count and maximum output budget:

```sh
python3 scripts/benchmark-backends.py \
  --model /models/Qwen3-4B-Q4_K_M.gguf \
  --llama-bin /path/to/llama-server \
  --kitt-bin /path/to/kitt-inference \
  --context 4096 --threads 4 --iterations 5 --max-tokens 64 \
  --verify-json --cpu --output cpu-engines.json
```

Omit `--cpu` for GPU tests; select the KITT backend with
`--kitt-backend cuda|vulkan|hip`. For GPU comparability use a llama.cpp binary
built for the same accelerator; the script cannot independently certify
llama.cpp's actual placement. The KITT status must report ready, the exact
alias, requested context, and requested backend or the trial fails. One
subprocess at a time; KITT uses a fresh private state directory and API key
only in the child environment, never on the command line. No engine or model
downloads, shell execution or model changes. The existing
`--mistralrs-bin` remains available for servers with the requisite streaming
usage fields. Use `--dry-run` for startup argument inspection.

The script reports:

- Model-loading wall time separately from measured requests; one warm-up and
  repeated measured requests. Identical prompts may reuse different numbers
  of cached tokens; inspect prompt counts and cache accounting rather than
  attributing warm-cache speed to kernels.
- Actual token counts from the SSE usage record, first SSE event, first
  visible text (excludes reasoning), and total wall-clock tokens/s. Native
  prefill/decode rates appear only if the server reports them. Missing
  observations are null. SSE event timing is not exact token timing.
- Process-lifetime RSS high-water mark on Linux. Optional `--sample-vram`
  polls NVIDIA process GPU memory every 0.5 seconds; sampled maxima can miss
  short allocation peaks, exclude subprocesses, impose a small measurement
  overhead, and are unavailable on other GPUs. Neither metric is whole-cluster
  memory or proof of identical offloading strategy.
- With `--verify-json`, exact JSON integer result, no extra/duplicate keys,
  valid terminal SSE frames and stop finish are required. Verified
  tasks/minute includes the verification-inclusive wall time of unsuccessful
  measured attempts. Load/warm-up time are separate; a startup/warm-up failure
  is reported as such. This is a protocol microtask, **not** a verified Agent
  programming task. Real coding evaluation needs an isolated project and an
  independent test runner.

Alternate engine order across repeat runs, keep the actual context, model
hash, binary revision, backend, memory settings and sampler constant, record
temperature/clock limits, and compare both correctness and wall time. Never
claim raw-token parity from text-only API results.

## Distributed tests and scheduling

The existing `scripts/benchmark-cluster.py` enforces the same runtime/model
fingerprint, topology and token-rate basis, and checks relay counter epochs.
Use it where the backend provides that full evidence. Do not use llama.cpp
benchmark records to rank a KITT-native Guest, or compare one runtime's
native decode with another's end-to-end rate. The existing
`clusterplan.SelectWithHostSpeedAndRTT` is an estimate from equal-basis
observations and measured latency, not a verified improvement.

A matched physical matrix must measure one Host, Host + one Guest, then
Host + multiple Guests, with the same model, quantization, effective context
and workload; capture verified completions, total latency, network bytes,
peak memory, failure/reconnection behavior and power/temperature. In
particular, validate an RTX 2060 Turing + ARM64 Android or Vega Guest before
promoting the default. Slow peers may hurt latency more than additional memory
helps; retain local placement when capacity permits and measured results
favor it. A native KITT RPC operation has different costs and restrictions
from a GGML tensor operation, so mixed-protocol or mixed-runtime placement
must not be inferred solely from reported memory.

Offline tests:

```sh
python3 scripts/test-benchmark-backends.py
python3 scripts/test-benchmark-cluster.py
```
