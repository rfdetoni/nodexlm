# Automatic optional runtime provisioning

The local catalog distinguishes installation from execution. No optional engine
is assigned a GGML tensor-RPC capability just because it exposes an OpenAI API.
The default model selection remains llama.cpp / Trellis format admission.

| Engine | Reviewed version | Provisioning | Managed inference |
| --- | --- | --- | --- |
| Llamafile | 0.10.6 thin | Linux/macOS AMD64, ARM64; Windows AMD64 | CPU GGUF |
| KoboldCpp | v1.125.1 | Linux/Windows AMD64; macOS ARM64 | CPU GGUF |
| Ollama | v0.40.19 | Linux/Windows AMD64 and ARM64; macOS AMD64/ARM64 | CPU GGUF experimental |
| LiteRT-LM | v0.20.0 | macOS ARM64 native CLI; existing optional Android build unchanged | existing local endpoint only |
| ik_llama.cpp | c9643aeba313e38bf49d03596c0c14484b2021f9 | Desktop CPU source build; requires git, CMake and compiler | CPU GGUF |
| OpenVINO Model Server | v2026.4.1 | Ubuntu 22.04/24.04 AMD64 and Windows AMD64 | existing local endpoint only |

The binary catalog uses official release URLs, exact asset lengths and SHA-256
digests. Installation is private, on demand, disk-admitted, serialized across
processes, staged and atomically published. Cache integrity is checked before
reuse. Linux Ollama requires an existing zstd tool; no root, system package
installation, background daemon or arbitrary install script is used. Other
platforms fail closed. Some official archives may require system libraries;
installation does not certify native execution on the hardware.

Examples:

    nodexlm runtimes
    nodexlm runtimes provision --engine ollama
    nodexlm runtimes provision --engine litertlm
    nodexlm local --engine llamafile --model ./models/model.gguf --prompt hello
    nodexlm node --engine koboldcpp --model model.gguf --model-path ./models/model.gguf --gpu-layers 0

The Host settings now expose Llamafile and KoboldCpp. Select CPU and disable
tensor distribution; the process is started on numeric loopback with a private
generated key. Optional whole-model Guest commands still require a local model
path and an enrolled Guest. The Host does not yet remotely provision or
transfer whole-model workloads on demand.

LiteRT-LM and OpenVINO installers only prepare binaries. Their model
formats, runtime dependencies and launch contracts must be separately admitted.
Do not treat installation as proof of model serving. SGLang,
TabbyAPI, TGI, TensorRT-LLM and LM Studio remain registered
operator endpoints until immutable platform-specific packages and actual
execution gates are reviewed.

## Isolated Python candidates

On macOS ARM64 with native Python 3.11–3.13 and pip, the explicit command
below provisions MLX-LM 0.32.2 or the official vLLM 0.34.0 CPU wheel:

    NODEXLM_EXPERIMENTAL_PYTHON_RUNTIMES=1 nodexlm runtimes provision --engine mlx-lm
    NODEXLM_EXPERIMENTAL_PYTHON_RUNTIMES=1 nodexlm runtimes provision --engine vllm

The reviewed root wheel has a fixed SHA-256. Dependencies are resolved once
from the configured public PyPI index using wheels only, then all resolved
wheel hashes are recorded and enforced during offline installation. The
sealed private cache includes the dependency inventory; nothing is installed
into system Python. This is trust-on-first-resolution for dependencies, not
a curated cross-platform transitive lock. A missing dependency, incompatible
wheel or failed server help probe rejects publication.

The returned executable is a local server launcher, not proof of native model
inference or GPU compatibility. The OCI and llmster candidates below still require separate execution tests. No new runtime is admitted to tensor RPC.

ik_llama.cpp now also has a CPU GGUF managed adapter, with a temporary
private API-key file and the same process cleanup and readiness polling as
the other managed adapters. The loopback port is held during provisioning
and released immediately before native startup.

## Linux CUDA candidates

The explicit Linux AMD64 path provisions the official vLLM 0.34.0 CUDA
wheel or SGLang 0.5.23 CPython 3.12 wheel. Both require native Python 3.12,
the Python-runtime and CUDA-runtime experimental flags, and a working
NVIDIA driver with an Ampere-or-newer device (compute capability >= 8.0).
A resolved torch build must initialize CUDA and execute a small device
operation before cache publication. Dependencies remain first-resolution
hash locked, and actual model inference is not yet certified.

    NODEXLM_EXPERIMENTAL_PYTHON_RUNTIMES=1 NODEXLM_EXPERIMENTAL_CUDA_RUNTIMES=1 nodexlm runtimes provision --engine sglang

## Managed Ollama

The CPU-only experimental adapter imports a single existing local GGUF via
the pinned Ollama API. It streams a missing weight blob rather than buffering
it in Go, isolates the content-addressed model store, disables cloud use,
and requires successful registry verification and model warmup before
publishing readiness. The model store persists for reuse and is locked for
the entire server lifetime. It requires free disk for Ollama's own weight
copy. The native loopback server is unauthenticated, so enable it explicitly:

    NODEXLM_EXPERIMENTAL_OLLAMA=1 nodexlm local --engine ollama --model ./models/model.gguf --prompt hello --gpu-layers 0

The dashboard uses host_gpu=cpu, gpu_layers=0, and distributed=false. No
new alternative engine is compatible with stock/Trellis tensor RPC merely
because it supports OpenAI chat.

## Remaining runtime provisioning

All concrete engine IDs in the registry now have a provisioning path.
The generic `openai` entry is a transport adapter, not a downloadable engine.
Provisioning is on demand and platform-scoped; it does not download all
engines to every Guest or expose an inference service.

| Engine | Distribution | Admitted platform |
| --- | --- | --- |
| TGI | 3.3.7 GHCR pinned CPU or CUDA manifest | Linux AMD64 |
| TabbyAPI | GHCR pinned Linux AMD64 manifest | Linux AMD64 CUDA candidate |
| TensorRT-LLM | NVIDIA NGC release 1.3.0 pinned per-architecture manifest | Linux AMD64/ARM64 CUDA candidate |
| LM Studio | llmster 0.1.2-1 full bundle, vendor SHA-512 first-use pin | Linux/macOS/Windows AMD64/ARM64 candidate |

The OCI provisioner only pulls and validates images; it does not create or
run containers. It requires an existing local Docker socket (remote Docker
contexts are rejected), verifies the storage budget, serializes large pulls,
and checks architecture and digest after download. No Docker package is
installed or elevated privileges requested. CUDA candidates require the
existing conservative NVIDIA preflight. TGI's repository is archived and
the NGC release image has published vulnerability scan findings; these
are explicitly experimental images, not a security certification.

    NODEXLM_EXPERIMENTAL_OCI_RUNTIMES=1 nodexlm runtimes provision --engine tgi
    NODEXLM_EXPERIMENTAL_OCI_RUNTIMES=1 NODEXLM_EXPERIMENTAL_CUDA_RUNTIMES=1 nodexlm runtimes provision --engine tabbyapi
    NODEXLM_EXPERIMENTAL_OCI_RUNTIMES=1 NODEXLM_EXPERIMENTAL_CUDA_RUNTIMES=1 nodexlm runtimes provision --engine tensorrt-llm

The CLI returns an immutable `image` reference, never a fake executable
path. Source manifest references: official GitHub Packages pages for
huggingface/text-generation-inference and theroyallab/tabbyapi; NVIDIA
NGC catalog release/1.3.0.

For LM Studio the fixed vendor archive and mandatory SHA-512 sidecar are
downloaded over public HTTPS, bounded, verified and extracted without
running the online install script. The vendor's verified bootstrap is
called with a private HOME/profile and PATH modification disabled. The
CLI is probed and the resulting inventory sealed before readiness.
Vendor checksum first-use trust is explicit, not an independently pinned
release hash. The published checksum endpoints were not reachable from
the development environment; the physical bootstrap remains unverified.

    NODEXLM_EXPERIMENTAL_LMSTUDIO=1 nodexlm runtimes provision --engine lmstudio

The private LM Studio home must be retained when integrating a managed
server. No daemon is started by this provisioner and no model is loaded.
Full runtime lifecycle, remote Guest policy and model transfer remain
separate work. No alternative backend has been admitted to stock/Trellis
tensor RPC.
