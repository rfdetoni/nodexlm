# KITT Inference stage workers on Android

KITT's native stage protocol is not GGML RPC. The APK packages a separate
ARM64 PIE executable under its own license and launches it only when the
paired Host sends an authenticated, signed KITT placement. The stock
llama.cpp/Trellis JNI remains available when the Host selects it; there is
no silent fallback from a failed KITT placement.

- Android 10+ ARM64 supports a packaged CPU-stage candidate (dense Qwen2/Qwen3,
  F16 KV) and a Vulkan-stage candidate on devices reporting Vulkan 1.3.
- Android ARMv7 retains the stock runtime, not KITT distribution.
- The Host sends the exact runtime revision, backend, checkpoint SHA-256,
  size, KV policy and scoped key. For an eligible dense CPU stage, the signed
  payload additionally binds its exact layer interval and native identity of
  the full checkpoint; only its compact tensor artifact is downloaded.
  Vulkan and unqualified architectures retain the full-file route. Transfers
  resume a contiguous private prefix using the digest-bound ETag and exact
  Range response; final SHA-256 verification precedes atomic publication.
  An opt-in persistent weight cache is rehashed before each use; ephemeral
  copies are removed after stopping. No downloaded executable is run.
- The Rust TLS relay permits only a private Unix socket (stock) or IPv4 loopback
  TCP (KITT). KITT uses one tunnel and no GGML compression protocol.
  The binary is considered ready only after a successful native v3 HELLO checks
  source build, backend and the complete framed checkpoint identity (the
  scoped artifact's raw digest and range were checked before listening).
- CPU and GPU stages honor mobile memory reserves; policy renewals, foreground
  lifecycle, screen-off locks and thermal/battery/memory drain remain in the
  existing Guest service.

## Build

The standard build includes the KITT worker when the Rust relay is enabled.
Use `-PnodexKitt=false` to build a stock-only APK. The Gradle task pins the
same KITT commit/version/RPC major as the desktop runtime, builds Rust
1.101.0 (override with a compatible explicitly selected toolchain), uses
Android NDK 27.2.12479018 and API 29, and verifies AArch64 and 16 KiB LOAD
alignment before packaging, stripping debug information only from the distributable copy. The separate executable, SHA and license/notice
assets are included in the signed APK. Armv7 installs ignore the ARM64 binary.

For independent cross-building from a clean, verified source checkout:

```sh
rustup target add --toolchain 1.101.0 aarch64-linux-android
scripts/build-android-kitt-candidate.sh /abs/kitt-inference FULL_COMMIT_SHA /abs/output
```

KITT code remains under RustingStrata's license; NodexLM remains AGPL-3.0-only.
Uses RustingStrata by Vasyl Trefilov.

## Physical acceptance

A native cross-build or successful APK unit test does not qualify physical
Android hardware. Before treating a device as faster than stock, validate:

1. Installation with the permanent APK signature and 16 KiB APK alignment;
   CPU and Vulkan native HELLO against the actual device.
2. Host-only vs Host+Android, same GGUF/precision/context. Check raw greedy
   token parity and elapsed verified completion time, RAM and shared GPU memory.
3. Signed placement withdrawal/reload, screen-off, thermal drain, battery and
   network interruption. Confirm the child terminates and the stock runtime
   restarts only on the signed Host transition.
4. Cold scoped checkpoint transfer, resumed byte range, subsequent verified
   cache hit, wrong digest, out-of-range LOAD, low-storage and limited-memory refusal. Do not sum shared GPU and system RAM.

No physical speed claim is implied by an APK offering the candidate.
