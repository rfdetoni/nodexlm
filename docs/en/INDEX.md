# NodexLM documentation

[README](../../README.en.md) · [Português](../DOCUMENTATION.md) · [Releases](https://github.com/rfdetoni/nodexlm/releases)

## Getting started

| Step | Guide |
|---|---|
| Install or update on Linux, Windows, macOS, Android or Docker | [Installation](INSTALL.md) |
| Start the coordinator and access the console | [Host](HOST.md) |
| Download a small GGUF and run the first chat | [Models](MODELS.md) · [Visual guide](VISUAL_GUIDE.md) |
| Pair a desktop or mobile Guest | [Desktop Guest](GUEST.md) · [Android](ANDROID.md) |
| Confirm RPC readiness and measure the same workload locally and distributed | [CLI and configuration](CLI.md) |
| Connect OpenAI-compatible applications and agents | [API guide](../OPENAI_COMPATIBILITY.md) (PT-BR, code examples) |
| Diagnose failures and secure the network | [Diagnostics](DIAGNOSTICS.md) · [Pairing](PAIRING.md) · [Operations](../OPERATIONS.md) |

## Architecture

```mermaid
flowchart LR
  Client["Browser / API client"] -->|"loopback HTTP :8787"| Host["Host: scheduler and model runtime"]
  Host <-->|"authenticated TLS/RPC :8443"| Desktop["Desktop Guest"]
  Host <-->|"authenticated TLS/RPC :8443"| Android["Android Guest"]
  Host --> GGUF["GGUF files and local state"]
```

The Host holds the model and coordinates placement. RPC Guests process assigned tensors and operations. Whole-model workers run their own model and lease jobs; they do not contribute layers to the RPC model. GPU and physical RAM may overlap. Distribution can increase usable capacity but may reduce decode performance.

The current native revision, ABI and supported published bundles are defined in [revision.json](../../internal/llamaruntime/revision.json). Update the Host and Guests together. Use a trusted LAN/VPN; keep administrative HTTP on loopback. An alpha build or screenshot is not a hardware compatibility or security certification.

Further references: [Security](../../SECURITY.md), [Contributing](../../CONTRIBUTING.md), [Release signing](../RELEASE.md) (PT-BR), [Inference backends](../INFERENCE_BACKENDS.md) (PT-BR), [Optimization](../INFERENCE_OPTIMIZATION.md) (PT-BR) and [System One](../DECISION_MODELS.md) (PT-BR).
