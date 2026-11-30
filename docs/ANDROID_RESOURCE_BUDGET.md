# Android guest resource budget

The first optimization stage retains the pinned GGML RPC wire protocol, native
CPU/Vulkan kernels, exact enrolled TLS certificate pin and isolated :rpc
process. Process isolation remains until the cooperative native stop/join path is
verified on real devices; a stuck Vulkan graph must not terminate unrelated UI work.

- Start two standby TLS relays and add slots on native claims, bounded by the
  existing eight-slot Host limit. Never cut an active or potentially claimed
  connection to reclaim memory.
- Stop waits are event-driven; eliminate 500 ms wakeups in heartbeat and
  reconnect backoff. Reuse the enrolled TLS context for heartbeat.
- Automatic Android reserve is bounded by device RAM and OS low-memory
  threshold plus 256 MiB; minimum 512 MiB. Existing saved explicit reserves
  remain unchanged. Host honors explicitly reported Android reserves above
  its 512 MiB minimum and retains 1 GiB for missing telemetry/non-Android.
  Existing 20% graph allowance and shared Vulkan/CPU accounting are unchanged.
- Actual process bitness determines the ARM32 address-space cap. Android GGML's reusable one-dimensional tensor upload staging buffer is capped at 4 MiB rather than 16 MiB (up to 12 MiB less live buffer capacity when a full-size buffer would otherwise be allocated). ARM32 rejects oversized wire lengths before narrowing. Measure upload throughput for CPU/Vulkan; smaller chunks can increase driver submissions.
- A STOP intent for an inactive whole-model worker no longer initializes GGML in the UI process. ONNX probe sessions are released after validation, cached validation avoids loading weights on every lease, and switching model types releases the previous weights. Both model types expire after two idle minutes; external ONNX weights count toward admission.

## Hardware release gate

Compare same Host revision, GGUF hash, model layers, context, batch, device
mode, thermal state and Wi-Fi. Run at least five cold and warm trials with
screen on and off; include simultaneous native sessions and probe/upload.

Use `bash scripts/android-rpc-acceptance.sh --output evidence/rust-idle --resource-samples 12 --resource-interval 5`. Compare against a pinned baseline APK on the same physical device, with separate inference and screen-off captures. The script records process PSS/RSS/native heap, CPU and thread observations without collecting credentials. Compare only same-device, same-workload intervals. Collect `adb shell dumpsys meminfo dev.nodexlm.app:rpc` (PSS, native heap),
`adb shell dumpsys meminfo dev.nodexlm.app`, `adb shell top -H -b -n 1`,
Host relay counters, free Vulkan heap, weight allocation, first-token latency,
decode throughput and LMKD/thermal events. Test ARM32 and ARM64, Android 10/11/12
and recent Android. No claimed percentage reduction until measured.

## Rust RPC transport

Standard APKs build one Rust JNI transport for ARMv7 and ARM64. It uses
claim-driven TLS tunnel growth, bounded buffers, exact certificate pinning,
HTTP/1.1 CONNECT and the existing benchmark/claim markers. Shutdown cancels
the sockets. Thermal draining stops new connections and lets claimed sessions
finish within the existing safety window. Kotlin owns the foreground service
and energy policy. The pinned GGML runtimes execute the graphs.

Build locally with `gradle :app:assembleDebug` after installing the pinned
Android SDK/NDK and Rust toolchain. `-PnodexRustRpc=false` is for UI and
Host/LiteRT build jobs that intentionally omit the RPC Guest transport.

## Remaining hardware-dependent engineering

The Rust relay now reuses at most two cleared 32 KiB buffers. Optional
CPU affinity uses measured CPU capacity within the Android cpuset; unsupported
or homogeneous devices retain default scheduling. Dedicated Guest mode closes
the UI task, leaving the foreground :rpc service alive (Android controls
whether the UI process remains cached). An Android-only pinned GGML patch now requests cooperative socket shutdown,
releases native backends on every server exit and joins the native thread with
a bounded timeout. The isolated process remains the fallback; do not unify
processes until real device tests prove shutdown even with in-flight graphs. Evaluate reduced ONNX packaging, OpenCL and KV/cache
policies only with parity and hardware measurements. Do not automatically lower the safety reserve under sustained
memory pressure. No automatic fallback from an authentication failure.
