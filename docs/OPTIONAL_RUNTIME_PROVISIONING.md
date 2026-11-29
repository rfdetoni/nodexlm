# Automatic optional runtime provisioning

The local catalog distinguishes installation from execution. No optional engine
is assigned a GGML tensor-RPC capability just because it exposes an OpenAI API.
The default model selection remains llama.cpp / Trellis format admission.

| Engine | Reviewed version | Provisioning | Managed inference |
| --- | --- | --- | --- |
| Llamafile | 0.10.6 thin | Linux/macOS AMD64, ARM64; Windows AMD64 | CPU GGUF |
| KoboldCpp | v1.125.1 | Linux/Windows AMD64; macOS ARM64 | CPU GGUF |
| Ollama | v0.40.19 | Linux/Windows AMD64 and ARM64; macOS AMD64/ARM64 | existing local endpoint only |
| LiteRT-LM | v0.20.0 | macOS ARM64 native CLI; existing optional Android build unchanged | existing local endpoint only |
| ik_llama.cpp | c9643aeba313e38bf49d03596c0c14484b2021f9 | Desktop CPU source build; requires git, CMake and compiler | existing local endpoint only |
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

Ollama, LiteRT-LM, ik_llama.cpp and OpenVINO installers only prepare binaries. Their model
formats, runtime dependencies and launch contracts must be separately admitted.
Do not treat installation as proof of model serving. vLLM, SGLang, MLX-LM,
TabbyAPI, TGI, TensorRT-LLM and LM Studio remain registered
operator endpoints until immutable platform-specific packages and actual
execution gates are reviewed.
