# Experimental Trellis / Gyro runtime

The ordinary llama.cpp v1.1.0 RPC bundle remains unchanged. The dashboard detects
GGML tensor IDs 144–149 from descriptors (including shards) and selects a separate
Host-only adapter. The source candidate is MIT-licensed halo-box/strix-llama.cpp at
dc5521842f7991ceae73139f9d242d8f877e12d4. This revision contains TQ2_T, TQK6,
TQK7, TQP5, TQP6, TQP7 and the external --ple option. Standard TQ2_0 is type 35.

## Installation

On Linux with Git, CMake and a C++ compiler, run from the NodexLM checkout:

    bash scripts/install-trellis-runtime.sh cpu

For a Vulkan-capable Host with the relevant SDK and drivers, choose vulkan
instead. CUDA and Metal build options are provided as candidates; not all
kernel/backend combinations have been validated. The script pins source, builds
locally, checks --ple help, and installs into a distinct revision/backend path
under NODEXLM_HOME (default ~/.nodexlm). No stock bundle is modified. Advanced
operators can set NODEXLM_TRELLIS_BIN to an absolute compatible binary path.
Select the corresponding Host GPU backend in the dashboard, disable distribution,
use one slot and turn speculative decoding off. The ordinary API authentication
and loopback binding remain in effect.

For Qwen3.8-Flash-Next -noPLE variants, download the shared table once:

    hf download Delgon/Qwen3.8-Flash-Next-PLE-GGUF Qwen3.8-Flash-Next-PLE-Q8_0.gguf --local-dir ~/.nodexlm/models

Place it beside the model in a custom model directory. The adapter passes --ple
automatically and defaults to lazy lookup for the sidecar. Ensure adequate SSD
space and memory for the selected context. The native loader validates the
table's actual shapes and compatibility. The existing weights do not need
re-downloading. Model card:
https://huggingface.co/agentionai/Qwen3.8-Flash-Next-Gyro-abliterated-Huihui-GGUF

## Validation and limits

The candidate RPC header has patch version 3 and 102 operations; stock has
patch version 2 and 101 operations. The fork also adds tensor IDs the stock
workers cannot deserialize. Never mix the two, even though both advertise
major/minor 10.0. Distributed execution is rejected before the handshake.
Dedicated matched Guest binaries, capability negotiation and real quantized
tensor tests are required before enabling distributed Trellis. No Android,
Windows, macOS or GPU binary release is claimed by this adapter. The CPU
candidate workflow checks source compilation and the CLI flag, not actual
126B-model generation or hardware performance.

Automatic provisioning: selecting a supported Trellis model triggers a pinned native build if the separate runtime is absent, using the installed Git/CMake/C++ toolchain. No administrator privileges are requested. Known noPLE models automatically fetch the reviewed 54.4 GB table, verify its SHA-256 and publish atomically. A Trellis load uses effective Host-only settings, leaving normal GGUF preferences unchanged. The preview does not download or compile anything. Insufficient Host memory fails before provisioning; matching distributed Trellis workers are still required. The stock RPC probe now enforces the patch version as well as major/minor.

Existing PLE files, including manually copied tables, must also match the reviewed SHA-256 before automatic provisioning accepts them. Successful verification is cached by regular-file identity, size and modification time for the current process only. Restarts or modifications trigger another verification; symbolic links are rejected. This does not add distributed PLE or Trellis RPC support.

### Isolated desktop CPU RPC candidate

On Linux, `bash scripts/install-trellis-runtime.sh cpu rpc-candidate` builds the pinned Host and Guest binaries with RPC enabled into a separate `cpu-rpc-candidate` directory. Before publishing locally, it runs the fork's multi-server and unreachable-endpoint tests and NodexLM's byte-for-byte upload/readback of all six Trellis tensor types through two native RPC workers. The CI builds that candidate once, instead of separately compiling the same Host-only source. These tests cover native transport, not model inference quality, PLE distribution, Android or TLS mesh integration. The normal Host auto-loader does not select this candidate unless the experimental RPC flag is enabled, and it must not be mixed with stock RPC workers.

The RPC candidate pipeline now checks Bash syntax before compiling. The runtime also rechecks the PLE dependency at the actual model load boundary, and cancellation during the SHA-256 pass preserves the staged download for retry.

The mesh now has an explicit Trellis HELLO probe for the pinned 10.0.3 ABI. Stock probes retain their exact pinned version and cannot accept a Trellis worker. This probe only validates framing, version and device count; the fork-specific tensor allocation and full inference integration are still separate admission gates.

### Experimental Host-managed CPU cluster

Set `NODEXLM_EXPERIMENTAL_TRELLIS_RPC=1` on a released Host to allow a selected Trellis GGUF to request the pinned CPU candidate from enrolled desktop Guests through their signed runtime policy. Guests stop their former worker, build/cache the reviewed fork and reconnect without changing pairing. The Host accepts only matching ABI 10.0.3 and uses loopback TCP relays for this fork. Stock Android/iOS are not included. The candidate uses a separate source-built cache, disables stock upload patches and verifies native F32 roundtrip before loading. Unloading or a failed load restores the stock runtime policy. This is experimental; native six-format transport tests are not evidence of real-model graph correctness, GPU support or physical-device performance.

The experimental candidate deliberately uses the Host's opt-in environment flag; ordinary releases continue to keep Trellis Host-only. CPU runtime provisioning is source-based and needs a compiler, CMake and Git on each participating desktop. Mobile builds and physical GPU validation remain separate targets.

The Trellis preflight now verifies all six pinned quantized wire layouts on each selected Guest, alongside F32 and exact device count. The native CI also runs small matrix-vector graphs for every format against the local pinned CPU reference. Source-built candidate installations contain a SHA-256 manifest of their binaries and libraries; missing or changed files cause quarantine and rebuild, not execution. These local manifests detect corruption and accidental replacement, not a privileged attacker able to modify both files and manifest. The candidate remains experimental until real-model and physical-device validation.

### External PLE placement

The pinned fork's qwen4exp model uses Host-side row gathering (qwen4exp_ple_gather_sync and llm_graph_input_ple::set_input), then passes the gathered embeddings through ggml_backend_tensor_set. For distributed noPLE models, automatic loading now requests on-direct on supported non-Windows Hosts: the external table is opened by llama_ple_disk and skipped as a full resident tensor. On Windows the fork's direct reader is explicitly unsupported, so auto keeps the existing mmap lazy mode. The full external table is not copied to tensor RPC Guests; whole-model remote execution would still require its own local verified dependency. The exact model graph and memory behavior remain subject to real-model validation.

### Experimental heterogeneous GPU Guests

The released Host may opt into GPU candidates by setting both NODEXLM_EXPERIMENTAL_TRELLIS_RPC=1 and NODEXLM_EXPERIMENTAL_TRELLIS_GPU=1. The GPU authorization is part of the signed runtime policy, not a Guest-supplied setting. Desktop Guests select their native CUDA, Vulkan or Metal backend based on existing hardware discovery, provision the pinned fork in a backend-specific cache, and run the six-format graph smoke test against each proposed native device before advertising it. Compilation failure, missing usable GPU devices, numerical disagreement, or test timeout falls back to the Trellis CPU worker. The Host validates native wire ABI, device count, GPU budget and quantized transfers before loading. The Host can also attempt a separately sealed GPU RPC build under the same experimental GPU flag. The CPU placement must already fit, a single dedicated GPU must have measured free memory for the exact local partition plus overhead, and the candidate must pass the six-format native graph test before use. Otherwise the matching CPU runtime is retained. Physical GPU performance and full-model correctness are not yet certified. Android/iOS continue to use the stock runtime.

## Optional verified PLE content cache

When NODEXLM_MODEL_P2P=1 or NODEXLM_MODEL_DEDUP=1, a locally verified, published
PLE GGUF is indexed by its reviewed SHA-256 in the existing content cache.
Its verified file identity is reused across the staging rename; no additional
54 GB copy or second complete hash scan is required for registration. The
existing cache authorization and digest verification still apply to consumers.
Tensor-RPC does not automatically transfer the PLE table. Automatic dependency
acquisition by a whole-model remote worker remains a separate requirement.

## Controlled Trellis benchmarks and planning

Unload resident models before measuring. Controlled Trellis Host/cluster
benchmarks use the pinned CPU Host backend in both modes, even when a GPU is
configured for production inference; compatible GPU Guests may participate.
The cluster benchmark provisions Trellis once, uses the Trellis wire probe,
keeps placement fixed across rounds, and restores the stock policy after
cleanup or failure. Capacity strategy is used for the cluster measurement.
Custom Trellis binaries and generic stock autotuning are not admitted to this
controlled comparison. Runtime identity is shared across the two sealed builds;
actual topology remains separate. Old benchmark fingerprints are invalidated.

The plan previews currently ready Trellis workers without switching their
runtime. CPU-only planning excludes VRAM; the experimental Host GPU path never
credits unverified GPU memory as additional capacity. It requires exact block
sizes and known KV metadata, so unsupported/missing telemetry retains CPU.
Android ARM64/ARMv7 remains experimental and is not enabled in normal releases.

## Experimental Android CPU candidate APK

The pinned fork originally serialized native size_t directly as the RPC
response length. This is incorrect on ARMv7, where size_t is 32-bit and the
wire expects 64-bit lengths. The isolated mobile build applies a reviewed patch
for fixed-width frames and rejects several unrepresentable allocation sizes.
It intentionally leaves the stock JNI runtime untouched.

On Linux with Android NDK 27.2.12479018, CMake and Git installed:

    export ANDROID_NDK_HOME=/path/to/ndk/27.2.12479018
    bash scripts/build-android-trellis-candidate.sh /tmp/trellis-android-cpu

The separate Trellis workflow compiles ARM64 and ARMv7 workers and six-format
graph test binaries, verifies ELF architecture, and retains a checksum-bearing
archive for lab tests. The PR debug APK includes the two native executables for
each ABI; normal release builds remain stock unless explicitly built with
`-PnodexTrellis=true`. The released Host must opt into both
`NODEXLM_EXPERIMENTAL_TRELLIS_RPC=1` and
`NODEXLM_EXPERIMENTAL_TRELLIS_ANDROID=1`.
The candidate is CPU-only, uses an app-private filesystem Unix socket with TCP
disabled in its native transport, and must pass all six quantized graph
self-tests before advertising ABI 10.0.3. It is tied to the lifetime of the
isolated :rpc process. A signed policy transition requests service redelivery
with the existing enrollment; a manual stop cancels redelivery.
There is no claim that Android will always redeliver a foreground service
under OEM power or process restrictions. Cross-compilation and APK packaging
do not establish kernel correctness, wire interoperability, Android process
lifecycle, thermal behavior or mixed-device inference. Real-device acceptance
remains required before enabling this candidate by default.

## Managed alternative runtime: mistral.rs

The experimental mistral.rs adapter now provisions a pinned upstream v0.9.5
binary when no explicit binary was configured. Reviewed artifacts cover Linux
amd64/arm64 (CPU), Windows amd64 (CPU), and macOS arm64 (Metal). Downloads are
bounded and SHA-256 checked, extracted through the existing safe archive
extractors, version-probed, sealed and atomically installed. CPU-only artifacts
do not satisfy explicit GPU-only requests. Explicit binary configuration remains
available for other hardware. The experimental opt-in remains mandatory because
the upstream HTTP endpoint does not provide the same authentication contract as
the stock runtime. The adapter is loopback-only and does not participate in
GGML tensor RPC. Other external adapters still require separately configured
endpoints. Actual inference using the new artifacts requires platform testing.

## Mixed-device validation

The Trellis native CI also exercises the actual pinned CPU worker through two
authenticated TLS/CONNECT relay endpoints. One enrollment uses an Android
candidate capability profile to test signed policy transitions and rejects a
stock ABI during Trellis mode. Both native workers are desktop binaries; this
is not Android emulation or real-model certification.

For physical validation, run the controlled benchmark with the target Trellis
GGUF already available, no resident model, and the intended enrolled nodes:

    export NODEXLM_ADMIN_TOKEN="$(nodexlm web-token)"
    python3 scripts/benchmark-lab.py --model MODEL.gguf --require-trellis \
      --require-guest ANDROID_NODE_ID --require-guest DESKTOP_NODE_ID \
      --output-dir ./trellis-lab-result
    unset NODEXLM_ADMIN_TOKEN

Use actual 64-character authenticated node IDs and a new output directory.
Add --cluster-only if the Host cannot fit the full model. Each cycle must use
the requested Trellis runtime and all specified Guests, with nonzero
bidirectional RPC traffic in every measured round. Reports contain aggregate
counters and hashed topology, not raw node IDs or credentials. Physical
hardware and GPU backend certification still require device-side evidence.

## Runtime admission and measurements

Every provisioned desktop Trellis RPC candidate now includes the six-format
native graph check. The CPU fallback is tested before being advertised, just
as the GPU candidate is. A cross-process installation lock prevents another
CLI from quarantining or replacing a runtime during installation. Changes in
wire revision or native device ordering invalidate the existing relay even
when the source commit stays unchanged.

Production loading retries an initially insufficient placement while eligible
Guests are provisioning. Controlled cluster benchmarks wait for the initially
eligible count, rather than accepting only the first ready Guest. Cancellation
still restores the stock policy. Stock and Trellis tensor microbenchmarks use
their respective wire revisions and separate cache files. Controlled CPU Host
Trellis inference rates are not used to predict experimental GPU placements.

### Controlled autotuning

Trellis autotuning now uses the same pinned CPU-Host benchmark path, including
one signed provisioning transition for an RPC target and restoration after
cleanup. Only CPU thread counts and prefill batch sizes are varied; stock
speculative modes and native scheduler toggles are excluded. The report
identifies the measured runtime as trellis-cpu-host and does not recommend
CPU settings for a requested GPU Host. This is an experimental measurement
path, not a claim of improved tokens/s on untested physical devices.

### RPC compression and concurrent weight upload

Trellis relays negotiate the existing lossless deflate-v1 framing by default
with capable peers, using authenticated TLS and the unchanged native ABI
10.0.3. Set NODEXLM_RPC_COMPRESSION=0 on the Host to disable it. Stock Host
compression remains opt-in. Frames below 16 KiB are sent raw; the Host Go
encoder retains compression only when it saves at least 12.5%, and samples
every eighth large frame after repeated misses. Wire and native byte counters
remain separate; savings do not imply a faster decode.

The desktop Trellis source build includes the pinned parallel loader patch
and an integrity-sealed patch digest. On two or more independent RPC endpoints,
the managed Host enables parallel weight upload automatically. One FIFO worker
per endpoint shares the native dispatcher across its devices. Mmap weights
are not copied; buffered reads use at most 1 MiB scratch per worker. External
PLE, lazy weights, BF16 conversions, direct IO and tensor validation retain
the upstream path. Workers drain before mappings are unmapped. Set
NODEXLM_TRELLIS_PARALLEL_RPC_UPLOAD=0 to force sequential loading.
The Trellis candidate CI tests compressed transport with two authenticated
workers, six Trellis formats and real tiny GGUF inference after loading
in mmap and buffered modes. This is not a benchmark on physical mixed devices.
