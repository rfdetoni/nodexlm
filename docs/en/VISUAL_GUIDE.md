# Visual operator guide

[Index](INDEX.md) · [Português](../GUIA_VISUAL.md) · [Installation](INSTALL.md)

The actual Web console currently uses Portuguese labels. The English names below correspond to the real controls in [index.html](../../internal/dashboard/static/index.html).

| Screen | Operation |
|---|---|
| Acessar painel / Login | Start Host, retrieve nodexlm web-token in a separate terminal, enter admin credential at http://127.0.0.1:8787 |
| Visão geral / Overview | Confirm active model, registered/online devices, estimated capacity and shortcuts |
| Modelos / Models | Search, download/import GGUFs; retain original shard names and use complete sets |
| Inferência / Inference | Select model, engine, threads, context, memory mode, GPU layers, distribution, KV, batch, draft and MoE options; save, preview, load |
| Dispositivos / Devices | Generate temporary pairing code or QR; verify RPC readiness and resource cards; use device tools |
| Benchmarks | Unload models before measuring; compare matching workloads and timing bases |
| Diagnóstico / Diagnostics | Review actual RTT, tunnel failures and observations; unknown does not mean zero |
| Decisões / Decisions | Choose compatible System One executor; request typed decisions |
| Chat | Select a resident model, stream responses, stop, inspect TTFT and decode; history is browser-local |
| Imagens / Images | Optional sd-cli and NODEXLM_SD_MODEL; unload LLMs before generation |

Start with a small GGUF on the Host alone. Use conservative settings and collect a baseline. Pair desktop/Android Guests, confirm RPC-ready rather than simply online, unload, enable distribution and reload. Speed prioritizes fewer nodes/latency; Capacity prioritizes memory. The plan is an estimate; the loaded topology records what started. Alternative engines do not distribute GGML layers automatically.

## Screenshots

The [complete gallery](../screenshots/README.md) contains 20 actual captures of an empty isolated Host. Desktop: 1440×1000; mobile Web: 390×844. The dashboard currently uses Portuguese labels.

| Screen | Desktop | Mobile Web |
|---|---|---|
| Login | [Open](../screenshots/desktop-login.png) | [Open](../screenshots/mobile-login.png) |
| Overview | [Open](../screenshots/desktop-overview.png) | [Open](../screenshots/mobile-overview.png) |
| Models | [Open](../screenshots/desktop-models.png) | [Open](../screenshots/mobile-models.png) |
| Inference | [Open](../screenshots/desktop-inference.png) | [Open](../screenshots/mobile-inference.png) |
| Devices | [Open](../screenshots/desktop-cluster.png) | [Open](../screenshots/mobile-cluster.png) |
| Benchmarks | [Open](../screenshots/desktop-benchmark.png) | [Open](../screenshots/mobile-benchmark.png) |
| Diagnostics | [Open](../screenshots/desktop-observability.png) | [Open](../screenshots/mobile-observability.png) |
| Decisions | [Open](../screenshots/desktop-decisions.png) | [Open](../screenshots/mobile-decisions.png) |
| Chat | [Open](../screenshots/desktop-chat.png) | [Open](../screenshots/mobile-chat.png) |
| Images | [Open](../screenshots/desktop-images.png) | [Open](../screenshots/mobile-images.png) |

![NodexLM overview](../screenshots/desktop-overview.png)

## Capture the real console

The [capture script](../../scripts/capture-dashboard.py) starts a temporary isolated Host with empty state and disposable credentials. It captures login and nine workspaces at 1440×1000 and 390×844. No model or Guest is loaded. Device names, private paths and pairing regions are masked. Visible metrics belong to the disposable Host. These are initial viewport captures, not proof of hardware inference.

```sh
go build -o nodexlm ./cmd/nodexlm
python3 -m venv .venv-docs
. .venv-docs/bin/activate
python -m pip install playwright
python -m playwright install chromium
python scripts/capture-dashboard.py --binary ./nodexlm --output build/docs-screenshots
```

Use an empty output directory, then review the results before replacing the checked-in screenshots. Pass --chromium-executable to reuse an installed browser. On Windows compile nodexlm.exe and invoke the Python executable inside the venv.

The [Documentation screenshots workflow](https://github.com/rfdetoni/nodexlm/actions/workflows/docs-screenshots.yml) uploads the same real initial-state screenshots as the nodexlm-docs-screenshots artifact, retained 14 days. The workflow compiles only the Go Host, not native runtimes or APKs; no automatic publishing. Download a successful run and review the images before updating the checked-in gallery. The current gallery comes from [run 46976526272](https://github.com/rfdetoni/nodexlm/actions/runs/46976526272), revision `88679224`, dated December 2, 2026.

## Native Android

Install the [signed beta APK](https://github.com/rfdetoni/nodexlm/releases/tag/android-debug), pair via Cluster, enable Guest RPC, select CPU/Vulkan as supported, and configure memory reserve/threads and battery restrictions in Settings. Updates use the beta channel when available. See [Android](ANDROID.md).

On a disposable test device with USB debugging, open the intended screen and capture:

```sh
adb devices
adb exec-out screencap -p > android-cluster.png
```

Review private information before publishing. A screenshot is not an Android acceptance test. Native Android images require a physical device or emulator and are not generated by the Web capture workflow.
