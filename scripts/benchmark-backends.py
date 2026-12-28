#!/usr/bin/env python3
"""Compare local GGUF engines, one resident model at a time.

Python standard library only; no downloads, sudo, shell evaluation or model
modifications. Stream timing is observed, not the engine's per-token timing.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import math
import os
import pathlib
import secrets
import shutil
import socket
import statistics
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

PROMPT = "Explain in two short paragraphs how a small local AI cluster works."
VERIFY_PROMPT = 'Return exactly this JSON object, without Markdown or other text: {"result":4}'


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


HTTP = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as server:
        server.bind(("127.0.0.1", 0))
        return int(server.getsockname()[1])


def command(engine: str, binary: str, model: pathlib.Path, port: int,
            context: int, threads: int, cpu: bool, kitt_backend: str = "cuda") -> list[str]:
    if engine == "llama.cpp":
        return [binary, "--host", "127.0.0.1", "--port", str(port),
                "--model", str(model), "--alias", model.name,
                "--ctx-size", str(context), "--threads", str(threads),
                "--gpu-layers", "0" if cpu else "auto", "--parallel", "1", "--no-webui"]
    if engine == "mistralrs":
        cmd = [binary, "serve", "--host", "127.0.0.1", "--port", str(port),
               "--no-ui", "--max-model-len", str(context), "-f", str(model)]
        return cmd + (["--cpu"] if cpu else [])
    if engine == "kitt-inference":
        cmd = [binary, "serve", "--addr", f"127.0.0.1:{port}",
               "--model", str(model), "--alias", model.name,
               "--ctx", str(context), "--threads", str(threads), "--parallel", "1"]
        return cmd + ([] if cpu else ["--gpu", "--backend", kitt_backend])
    raise ValueError(f"unsupported engine: {engine}")


def request(url, payload=None, timeout=5.0, key=None):
    raw = None if payload is None else json.dumps(payload).encode()
    headers = {"Content-Type": "application/json"}
    if key:
        headers["Authorization"] = "Bearer " + key
    return HTTP.open(urllib.request.Request(url, data=raw, headers=headers), timeout=timeout)


def http_json(url, payload=None, timeout=5.0, key=None):
    with request(url, payload, timeout, key) as response:
        return json.load(response)


def ready(engine, base, key=None):
    try:
        if engine == "llama.cpp":
            return http_json(base + "/health", timeout=1).get("status") == "ok"
        if engine == "kitt-inference":
            status = http_json(base + "/v1/status", timeout=1, key=key)
            return status.get("state") == "ready"
        data = http_json(base + "/v1/models", timeout=1)
        return any(x.get("status") == "loaded" for x in data.get("data", []))
    except (OSError, ValueError, urllib.error.URLError):
        return False


def runtime_info(engine, base, model, opts, key):
    if engine == "kitt-inference":
        status = http_json(base + "/v1/status", key=key)
        # Status fields report the effective loaded path; requested flags
        # alone are not evidence that CUDA or the requested context was used.
        if status.get("loaded_model") != model.name or status.get("context_window") != opts.context:
            raise ValueError("KITT actual loaded alias/context differs from requested configuration")
        actual = status.get("backend")
        expected = "cpu" if opts.cpu else opts.kitt_backend
        if actual != expected:
            raise ValueError(f"KITT backend mismatch: expected {expected}, got {actual}")
        return {"actual_backend": actual, "actual_context": status["context_window"],
                "memory_placement": status.get("memory_placement")}
    if engine == "llama.cpp":
        models = http_json(base + "/v1/models")
        if not any(item.get("id") == model.name for item in models.get("data", [])):
            raise ValueError("llama.cpp did not advertise the expected alias")
        props = http_json(base + "/props")
        actual_ctx = (props.get("default_generation_settings") or {}).get("n_ctx")
        if actual_ctx is not None and actual_ctx != opts.context:
            raise ValueError("llama.cpp actual context differs from request")
        return {"actual_backend": None, "actual_context": actual_ctx, "memory_placement": None}
    return {"actual_backend": None, "actual_context": None, "memory_placement": None}


def rss_bytes(pid: int) -> int | None:
    # Linux process lifetime RSS high-water mark, not cluster-wide RAM.
    try:
        for line in pathlib.Path(f"/proc/{pid}/status").read_text().splitlines():
            if line.startswith("VmHWM:"):
                return int(line.split()[1]) * 1024
    except (OSError, ValueError, IndexError):
        pass
    return None


class NvidiaMemory:
    """Opt-in process-only NVIDIA sample, never label it a physical peak."""
    def __init__(self, pid, enabled):
        self.pid = pid
        self.binary = shutil.which("nvidia-smi") if enabled else None
        self.stop = threading.Event()
        self.peak = None
        self.thread = None

    def __enter__(self):
        if self.binary:
            self.thread = threading.Thread(target=self.poll, daemon=True)
            self.thread.start()
        return self

    def poll(self):
        while not self.stop.is_set():
            try:
                result = subprocess.run(
                    [self.binary, "--query-compute-apps=pid,used_gpu_memory",
                     "--format=csv,noheader,nounits"], capture_output=True,
                    text=True, timeout=2, check=True)
                values = []
                for line in result.stdout.splitlines():
                    pid, _, mib = line.partition(",")
                    if pid.strip() == str(self.pid):
                        values.append(int(mib.strip()) * 1024 * 1024)
                if values:
                    self.peak = max(self.peak or 0, sum(values))
            except (OSError, ValueError, subprocess.SubprocessError):
                pass
            self.stop.wait(.5)

    def __exit__(self, *args):
        self.stop.set()
        if self.thread:
            self.thread.join(timeout=3)


def count(value):
    return value if type(value) is int and value >= 0 else None


def rate(value):
    return value if type(value) in (int, float) and math.isfinite(value) and value >= 0 else None


def read_stream(response, began, deadline):
    first_event = first_generated = first_content = None
    content = []
    finish = usage = timings = None
    done = False
    for raw in response:
        if time.monotonic() > deadline:
            raise TimeoutError("stream exceeded request time budget")
        line = raw.decode("utf-8").strip()
        if not line.startswith("data:"):
            continue
        event = line[5:].strip()
        if event == "[DONE]":
            done = True
            break
        data = json.loads(event)
        if data.get("error"):
            raise RuntimeError("server sent an SSE error")
        now = time.monotonic() - began
        if first_event is None:
            first_event = now
        if isinstance(data.get("usage"), dict):
            usage = data["usage"]
        if isinstance(data.get("timings"), dict):
            timings = data["timings"]
        for choice in data.get("choices") or []:
            if choice.get("index", 0) != 0:
                raise ValueError("unexpected additional choice")
            delta = choice.get("delta") or {}
            piece = delta.get("content")
            if first_generated is None and (piece or delta.get("reasoning_content") or delta.get("tool_calls")):
                first_generated = now
            if isinstance(piece, str) and piece:
                if first_content is None:
                    first_content = now
                content.append(piece)
            if choice.get("finish_reason"):
                finish = choice["finish_reason"]
    if not done or not finish:
        raise ValueError("incomplete SSE response (missing DONE or finish reason)")
    tokens = count((usage or {}).get("completion_tokens"))
    if tokens is None:
        raise ValueError("server did not report valid completion_tokens")
    return "".join(content), finish, tokens, usage, timings or {}, first_event, first_generated, first_content


def request_sample(engine, base, model, opts, key):
    payload = {
        "model": "default" if engine == "mistralrs" else model.name,
        "messages": [{"role": "user", "content": VERIFY_PROMPT if opts.verify_json else opts.prompt}],
        "temperature": 0, "top_p": 1, "max_tokens": opts.max_tokens, "stream": True,
        "stream_options": {"include_usage": True},
    }
    began = time.monotonic()
    try:
        with request(base + "/v1/chat/completions", payload, opts.request_timeout, key) as response:
            content, finish, tokens, usage, timings, first, first_generated, first_text = read_stream(
                response, began, began + opts.request_timeout)
        inference_elapsed = time.monotonic() - began
        valid = None
        if opts.verify_json:
            try:
                # Reject duplicate/additional keys, booleans/floats and finish=length.
                pairs = json.loads(content, object_pairs_hook=lambda items: items)
                valid = (finish == "stop" and type(pairs) is list and len(pairs) == 1
                         and type(pairs[0]) is tuple and pairs[0][0] == "result"
                         and type(pairs[0][1]) is int and pairs[0][1] == 4)
            except (ValueError, TypeError):
                valid = False
        verified_elapsed = time.monotonic() - began
        return {"seconds": inference_elapsed, "verified_wall_seconds": verified_elapsed,
                "tokens": tokens, "prompt_tokens": count(usage.get("prompt_tokens")),
                "cached_prompt_tokens": count((usage.get("prompt_tokens_details") or {}).get(
                    "cached_tokens", timings.get("cache_n"))),
                "first_sse_event_seconds": first, "first_generated_delta_seconds": first_generated,
                "first_visible_text_seconds": first_text,
                "native_prefill_tokens_per_second": rate(timings.get("prompt_per_second")),
                "native_decode_tokens_per_second": rate(timings.get("predicted_per_second")),
                "end_to_end_tokens_per_second": tokens / inference_elapsed,
                "finish_reason": finish, "verified": valid}
    except (OSError, ValueError, RuntimeError, TimeoutError, urllib.error.URLError) as error:
        elapsed = time.monotonic() - began
        return {"seconds": elapsed, "verified_wall_seconds": elapsed,
                "verified": False if opts.verify_json else None, "error": type(error).__name__}


def benchmark_one(engine, binary, model, opts):
    port = free_port()
    base = f"http://127.0.0.1:{port}"
    cmd = command(engine, binary, model, port, opts.context, opts.threads, opts.cpu, opts.kitt_backend)
    key = secrets.token_hex(32) if engine == "kitt-inference" else None
    with tempfile.TemporaryDirectory(prefix="nodex-bench-") as scratch, open(os.devnull, "wb") as sink:
        env = os.environ.copy()
        # NodexLM native bundles ship dependent libraries alongside the binary.
        if engine == "llama.cpp":
            name = "PATH" if os.name == "nt" else ("DYLD_LIBRARY_PATH" if sys.platform == "darwin" else "LD_LIBRARY_PATH")
            env[name] = str(pathlib.Path(binary).parent) + (os.pathsep + env[name] if env.get(name) else "")
        if key:
            env["KITT_INFERENCE_API_KEY"] = key
            env["KITT_INFERENCE_STATE_DIR"] = scratch
            env["XDG_DATA_HOME"] = scratch
        start = time.monotonic()
        proc = subprocess.Popen(cmd, stdin=subprocess.DEVNULL, stdout=sink,
                                stderr=sink, shell=False, env=env)
        gpu_memory = NvidiaMemory(proc.pid, opts.sample_vram and not opts.cpu)
        gpu_memory.__enter__()
        try:
            while time.monotonic() - start < opts.startup_timeout:
                if proc.poll() is not None:
                    raise RuntimeError(f"{engine} exited during startup ({proc.returncode})")
                if ready(engine, base, key):
                    break
                time.sleep(.25)
            else:
                raise TimeoutError(f"{engine} did not load within {opts.startup_timeout}s")
            load_s = time.monotonic() - start
            info = runtime_info(engine, base, model, opts, key)
            warmup = request_sample(engine, base, model, opts, key)
            if "error" in warmup:
                raise RuntimeError(f"{engine} warmup failed: {warmup['error']}")
            samples = [request_sample(engine, base, model, opts, key)
                       for _ in range(opts.iterations)]
            rates = [s["end_to_end_tokens_per_second"] for s in samples if "error" not in s]
            passes = sum(s["verified"] is True for s in samples)
            wall = sum(s["verified_wall_seconds"] for s in samples)
            return {"backend": engine, "binary": binary, **info, "model": model.name,
                    "cpu_only": opts.cpu, "load_seconds": load_s,
                    "warmup": warmup,
                    "median_end_to_end_tokens_per_second": statistics.median(rates) if rates else None,
                    "peak_main_process_rss_bytes": rss_bytes(proc.pid),
                    "sampled_peak_main_process_nvidia_vram_bytes": gpu_memory.peak, "samples": samples,
                    "verified_passes": passes if opts.verify_json else None,
                    "verified_tasks_per_minute": passes * 60 / wall if opts.verify_json and wall else None}
        finally:
            gpu_memory.__exit__()
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait(timeout=5)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--model", required=True, type=pathlib.Path)
    p.add_argument("--llama-bin", required=True, type=pathlib.Path)
    p.add_argument("--mistralrs-bin", type=pathlib.Path)
    p.add_argument("--kitt-bin", type=pathlib.Path)
    p.add_argument("--kitt-backend", choices=("cuda", "vulkan", "hip"), default="cuda")
    p.add_argument("--cpu", action="store_true")
    p.add_argument("--sample-vram", action="store_true", help="opt-in nvidia-smi process sampling; adds measurement overhead")
    p.add_argument("--threads", type=int, default=4)
    p.add_argument("--context", type=int, default=2048)
    p.add_argument("--iterations", type=int, default=3)
    p.add_argument("--max-tokens", type=int, default=64)
    p.add_argument("--startup-timeout", type=int, default=300)
    p.add_argument("--request-timeout", type=int, default=120)
    p.add_argument("--prompt", default=PROMPT)
    p.add_argument("--verify-json", action="store_true", help="host-verify a fixed strict JSON microtask, not an Agent edit")
    p.add_argument("--output", type=pathlib.Path)
    p.add_argument("--dry-run", action="store_true")
    opts = p.parse_args()
    if (opts.context < 256 or not 1 <= opts.iterations <= 30 or
            not 1 <= opts.max_tokens <= 2048 or min(opts.threads, opts.startup_timeout, opts.request_timeout) < 1):
        p.error("invalid benchmark limits")
    if not opts.kitt_bin and not opts.mistralrs_bin:
        p.error("supply --kitt-bin and/or --mistralrs-bin")
    model = opts.model.expanduser().resolve()
    if not opts.dry_run and (not model.is_file() or model.suffix.lower() != ".gguf"):
        p.error("--model must be an existing GGUF file")
    engines = {"llama.cpp": opts.llama_bin}
    if opts.kitt_bin:
        engines["kitt-inference"] = opts.kitt_bin
    if opts.mistralrs_bin:
        engines["mistralrs"] = opts.mistralrs_bin
    for engine, path in engines.items():
        binary = str(path.expanduser().resolve())
        if not opts.dry_run and not (os.path.isfile(binary) and os.access(binary, os.X_OK)):
            p.error(f"{engine} binary must be an existing executable")
        engines[engine] = binary
    if opts.dry_run:
        for engine, binary in engines.items():
            print(json.dumps({"engine": engine, "args":
                command(engine, binary, model, 1234, opts.context, opts.threads, opts.cpu, opts.kitt_backend)}))
        return 0
    with model.open("rb") as source:
        digest = hashlib.file_digest(source, "sha256").hexdigest()
    report = {
        "measured_at_utc": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
        "model_sha256": digest, "context_requested": opts.context,
        "threads_requested": opts.threads, "max_tokens": opts.max_tokens,
        "sampler": {"temperature": 0, "top_p": 1},
        "method": "warmup=1; sequential streaming; warm prompt cache may differ; native phase rates only when reported",
        "warning": "No cross-engine numerical parity, end-to-end Agent qualification or cluster gain established; sampled VRAM is not a true peak",
        "results": [],
    }
    failed = False
    for engine, binary in engines.items():
        try:
            result = benchmark_one(engine, binary, model, opts)
            report["results"].append(result)
            failed |= any("error" in s or s["verified"] is False for s in result["samples"])
        except (OSError, TimeoutError, RuntimeError, ValueError, urllib.error.URLError) as error:
            report["results"].append({"backend": engine, "error": str(error)})
            failed = True
    output = json.dumps(report, indent=2, allow_nan=False)
    print(output)
    if opts.output:
        opts.output.expanduser().resolve().write_text(output + "\n")
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
