# CLI and configuration

[Index](INDEX.md) · [Português](../CLI_REFERENCE.md) · [Diagnostics](DIAGNOSTICS.md)

Use `nodexlm help` and `nodexlm <command> --help` for the installed build.

| Command | Purpose |
|---|---|
| version, build-commit, doctor --json | Identify build and diagnose |
| healthcheck | Local Host readiness |
| host, coordinator, web-token | Start and manage Host |
| pairing, join, guest, rpc-node | Enrollment and RPC |
| node | Whole-model worker |
| nodes, revoke --id ID | Manage device access |
| hub search/download/import, models | Model catalog and files |
| runtimes, local, chat, image | Runtime provisioning and inference |
| bench, benchmark run/compare | Measured performance |
| handoff, cert | Advanced coordinator migration and TLS identity |

## Host

```sh
nodexlm host
# Alternative startup examples (choose one):
nodexlm host --debug --model-dir /path/models
nodexlm host --web-addr 127.0.0.1:8788
```

The HTTPS listener is controlled by --addr, admin loopback by --web-addr (off disables Web/API). --dir selects private state. --discovery-port changes UDP discovery; configure both sides. --rpc-exclude-ids temporarily excludes exact Guest IDs without revocation. --rpc-transport auto/unix/tcp selects private native transport; never expose it to the LAN.

## Guest

```sh
nodexlm guest --backend cpu
# Or explicit Host address:
nodexlm guest --server https://192.168.1.100:8443 --name guest-lab
```

--backend auto/cpu/vulkan/metal/cuda depends on compatible hardware/runtime. --rpc-device CPU forces CPU; --rpc-bin must match the Host native revision. --threads N takes priority over --thread-policy performance. --tunnels supports 1–8, default 8. --rpc-cache may retain model weights on Guest disk. --fingerprint verifies a full out-of-band certificate SHA-256. --rejoin only replaces enrollment after authenticated pairing. --engine, --inference-endpoint and --model allow compatible whole-model worker paths, not mixed-engine GGML layer sharing.

## Models and runtimes

```sh
nodexlm hub search --query "qwen gguf" --json
nodexlm hub download --repo OWNER/REPO --file MODEL.gguf --dir ./models
nodexlm hub import --file /path/model.gguf --dir ./models
nodexlm models --dir ./models
nodexlm local --model ./models/model.gguf --prompt "Hello"
nodexlm runtimes --help
nodexlm runtimes provision --engine llamafile
```

Use the Host's configured model directory for a shared catalog. Runtime support is platform-dependent.

## Benchmark

Unload resident models first. Keep model/hash, settings and prompts identical.

```sh
nodexlm nodes
nodexlm bench --node GUEST_ID --json
nodexlm bench --model MODEL.gguf
nodexlm benchmark run --model MODEL.gguf --profile standard --output host.json
nodexlm benchmark run --model MODEL.gguf --profile standard --node cluster --output cluster.json
nodexlm benchmark compare --baseline host.json --current cluster.json
```

Profiles: standard, extended, compare, capacity, stability. Reports are private new files and comparison may reject different fingerprints, topology or timing bases. Echo throughput is not tokens/s.

## Environment

| Variable | Purpose |
|---|---|
| NODEXLM_HOME | Private state/data directory |
| NODEXLM_ADMIN_TOKEN | Local administrative override |
| NODEXLM_JOIN_TOKEN | Legacy enrollment secret |
| NODEXLM_API_KEY | Restricted inference key, at least 32 characters and distinct from admin/join |
| NODEXLM_MODEL_ALIASES | Comma-separated alias=filename.gguf mappings |
| NODEXLM_LOG_FORMAT=json | Structured process logs |
| NODEXLM_EXPERIMENTAL_MISTRALRS=1 | Experimental mistral.rs |
| NODEXLM_EXPERIMENTAL_TRELLIS_RPC=1 | Trellis candidate, subject to build checks |
| NODEXLM_EXPERIMENTAL_TRELLIS_GPU=1 | Experimental GPU restrictions apply |
| NODEXLM_PARALLEL_RPC_UPLOAD=0 | Disable supported parallel upload |

Do not commit credentials. Logs under NODEXLM_HOME/logs are private; redact before sharing.

## Remote access and OpenAI

Use a local SSH forward instead of exposing the console:

```sh
ssh -N -L 8787:127.0.0.1:8787 user@HOST_IP
```

Guests use HTTPS 8443 on the trusted LAN; discovery uses UDP 46465 and optionally DNS-SD UDP 5353.

Configure NODEXLM_API_KEY in the Host's private environment before startup. After loading a model, query its actual ID:

```sh
curl -sS http://127.0.0.1:8787/v1/models \
  -H "Authorization: Bearer $NODEXLM_API_KEY"
curl -sS http://127.0.0.1:8787/v1/chat/completions \
  -H "Authorization: Bearer $NODEXLM_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"model":"MODEL.gguf","messages":[{"role":"user","content":"Hello"}],"stream":true}'
```

The contract depends on the selected model/runtime; see [OpenAI compatibility](../OPENAI_COMPATIBILITY.md), [Operations](../OPERATIONS.md) and [Pairing](PAIRING.md).
