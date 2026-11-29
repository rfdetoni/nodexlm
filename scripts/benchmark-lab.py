#!/usr/bin/env python3
"""Repeat controlled NodexLM RPC A/B benchmarks with independent engine loads.

Uses the existing authenticated benchmark endpoints; each server round already
performs warmup and three measured requests. Requires a dedicated idle lab.
This does not benchmark whole-model remote adapters or certify physical support.
"""
from __future__ import annotations

import argparse
import datetime as dt
import hashlib
import json
import math
import os
import pathlib
import re
import runpy
import statistics
import sys
import tempfile

BASE = runpy.run_path(str(pathlib.Path(__file__).with_name("benchmark-cluster.py")))
METRICS = (
    "tokens", "prompt_tokens", "cached_tokens", "seconds", "tokens_per_second",
    "prompt_ms", "prefill_tokens_per_second", "load_ms", "first_output_ms",
    "first_text_ms", "first_reasoning_ms", "reasoning_tokens", "non_reasoning_tokens",
    "observed_reasoning_tokens_per_second", "observed_answer_tokens_per_second",
    "output_chunk_p50_ms", "output_chunk_p95_ms", "elapsed_ms", "runs",
)


def sample_metrics(sample):
    # Allowlist rather than serialize arbitrary server diagnostics or node IDs.
    result = {key: sample[key] for key in METRICS if key in sample
              and type(sample[key]) in (int, float) and math.isfinite(sample[key])
              and sample[key] >= 0}
    if sample.get("phase_rate_basis") == "sse_event_window":
        result["phase_rate_basis"] = "sse_event_window"
    return result


def distribution(values):
    median = statistics.median(values)
    return {"n": len(values), "median": median, "min": min(values), "max": max(values),
            "mad": statistics.median(abs(x - median) for x in values)}


def topology_digest(value):
    if not isinstance(value, str):
        raise ValueError("invalid placement")
    return hashlib.sha256(value.encode()).hexdigest()


def verify_required_placement(validated, host, require_trellis, required_guests):
    topology = validated["cluster_topology"]
    if require_trellis and (not topology.endswith(":trellis-cpu-host") or
                            host is not None and not host.get("benchmark_topology", "").endswith(":trellis-cpu-host")):
        raise ValueError("expected the controlled Trellis CPU Host runtime")
    # The topology begins with full authenticated IDs, not display names or
    # substring matches. Require actual bidirectional traffic in every round.
    selected = set()
    for part in topology.split(":"):
        if not re.fullmatch(r"[a-f0-9]{64}", part):
            break
        selected.add(part)
    if not set(required_guests) <= selected:
        raise ValueError("required Guest missing from measured placement")
    for delta in validated["rpc_relay_deltas"]:
        for node in required_guests:
            counters = delta.get(node, {})
            if counters.get("bytes_to_guest", 0) <= 0 or counters.get("bytes_from_guest", 0) <= 0:
                raise ValueError("required Guest has no measured bidirectional RPC traffic")


def run_experiment(call, model, runs, cluster_rounds, cluster_only=False,
                   require_trellis=False, required_guests=()):
    """call(path, body) returns the authenticated server's decoded JSON."""
    if not 3 <= runs <= 10 or not 3 <= cluster_rounds <= 10:
        raise ValueError("at least three independent cycles and cluster rounds required")
    result = {"schema": "nodexlm-lab-ab-v1", "measured_at": dt.datetime.now(dt.timezone.utc).isoformat(),
              "model": model, "status": "incomplete", "cycles_requested": runs,
              "cluster_rounds_requested": cluster_rounds, "cycles": [], "failure": None,
              "summary": None, "timing_note": "SSE chunk latencies are not per-token timings; absent metrics are not zero.",
              "required_runtime": "trellis-cpu-host" if require_trellis else None,
              "required_guest_count": len(set(required_guests)), "physical_acceptance": "not-established"}
    identity = None
    for i in range(runs):
        order = ["cluster"] if cluster_only else (["host", "cluster"] if i % 2 == 0 else ["cluster", "host"])
        host, rounds = None, None
        try:
            for mode in order:
                if mode == "host":
                    host = call("/api/bench/inference", {"model": model, "node_id": ""})
                else:
                    rounds = call("/api/bench/inference-series", {"model": model, "rounds": cluster_rounds})
            if not cluster_only and host is None:
                raise ValueError("Host measurement missing")
            validated = BASE["report"](model, host, rounds, {})
            verify_required_placement(validated, host, require_trellis, required_guests)
            if len(rounds) != cluster_rounds:
                raise ValueError("server returned an unexpected number of rounds")
            current = (validated["fingerprint"], validated["rate_basis"],
                       topology_digest(validated["cluster_topology"]),
                       topology_digest(host.get("benchmark_topology", "")) if host is not None else None)
            if identity is not None and current != identity:
                raise ValueError("benchmark identity or placement changed between independent cycles")
            identity = current
            # Keep each independent engine-load round, not raw diagnostics.
            result["cycles"].append({"order": order, "host": sample_metrics(host) if host is not None else None,
                                     "cluster": [sample_metrics(s) for s in validated["cluster_rounds"]],
                                     "rpc_totals": [{k: sum(v[k] for v in delta.values()) for k in BASE["COUNTERS"]}
                                                    for delta in validated["rpc_relay_deltas"]],
                                     "cluster_median_tokens_per_second": validated["median_cluster_tokens_per_second"]})
        except (OSError, RuntimeError, ValueError, TypeError, KeyError, OverflowError):
            # No exception text: an upstream failure may contain sensitive data.
            result["failure"] = {"cycle": i + 1, "status": "measurement_or_validation_failed"}
            break
    if identity is not None:
        result.update(zip(("fingerprint", "rate_basis", "cluster_topology_sha256", "host_topology_sha256"), identity))
    if len(result["cycles"]) == runs:
        cluster = distribution([c["cluster_median_tokens_per_second"] for c in result["cycles"]])
        host = None if cluster_only else distribution([c["host"]["tokens_per_second"] for c in result["cycles"]])
        result["summary"] = {"cluster_tokens_per_second": cluster, "host_tokens_per_second": host,
                             "cluster_to_host_median_ratio": cluster["median"] / host["median"] if host else None}
        result["status"] = "measured"
    return result


def markdown(result):
    lines = ["# NodexLM — controlled lab A/B", "", f"Status: {result['status']}",
             f"Independent cycles accepted: {len(result['cycles'])}/{result['cycles_requested']}",
             "", "Each server round includes warmup and three measured requests.",
             "No physical capability is certified by this report alone.", ""]
    if result["summary"] is None:
        lines.append("No comparative conclusion: the requested series did not complete.")
    else:
        lines.extend([f"Timing basis: {result['rate_basis']}", "", "| Mode | n | Median t/s | Min | Max | MAD |",
                      "|---|---:|---:|---:|---:|---:|"])
        for mode in ("host", "cluster"):
            d = result["summary"][mode + "_tokens_per_second"]
            if d is not None:
                lines.append(f"| {mode} | {d['n']} | {d['median']:.3f} | {d['min']:.3f} | {d['max']:.3f} | {d['mad']:.3f} |")
        ratio = result["summary"]["cluster_to_host_median_ratio"]
        if ratio is not None:
            lines.extend(["", f"Cluster/Host median ratio: {ratio:.3f}x"])
    return "\n".join(lines) + "\n"


def write_markdown(path, content):
    with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=path.parent, delete=False) as f:
        tmp = pathlib.Path(f.name)
        try:
            os.chmod(tmp, 0o600)
            f.write(content)
            f.flush()
            os.fsync(f.fileno())
        except BaseException:
            tmp.unlink(missing_ok=True)
            raise
    try:
        os.replace(tmp, path)
    finally:
        tmp.unlink(missing_ok=True)


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--url", default="http://127.0.0.1:8787")
    parser.add_argument("--model", required=True)
    parser.add_argument("--runs", type=int, choices=range(3, 11), default=3)
    parser.add_argument("--cluster-rounds", type=int, choices=range(3, 11), default=3)
    parser.add_argument("--cluster-only", action="store_true")
    parser.add_argument("--require-trellis", action="store_true",
                        help="reject any measured runtime other than controlled Trellis CPU Host")
    parser.add_argument("--require-guest", action="append", default=[],
                        help="require this authenticated node ID in every placement and traffic sample")
    parser.add_argument("--token-env", default="NODEXLM_ADMIN_TOKEN")
    parser.add_argument("--ca-cert", type=pathlib.Path)
    parser.add_argument("--output-dir", type=pathlib.Path, required=True, help="new directory; existing results are never overwritten")
    args = parser.parse_args(argv)
    if not re.fullmatch(r"[A-Za-z0-9_.-]{1,180}[.]gguf", args.model, re.I):
        parser.error("--model must be a GGUF filename without directories")
    if not re.fullmatch(r"[A-Z][A-Z0-9_]{0,79}", args.token_env):
        parser.error("invalid token environment variable name")
    if any(not re.fullmatch(r"[a-f0-9]{64}", node) for node in args.require_guest):
        parser.error("--require-guest requires a 64-character authenticated node ID")
    token = os.environ.get(args.token_env)
    if not token:
        parser.error("missing administrator token environment variable")
    base = BASE["endpoint"](args.url)
    opener = BASE["client"](args.ca_cert)
    args.output_dir.mkdir(mode=0o700, parents=False, exist_ok=False)
    def call(path, body):
        return BASE["post"](opener, base, path, token, body, 30 * 60)
    result = run_experiment(call, args.model, args.runs, args.cluster_rounds, args.cluster_only,
                            args.require_trellis, args.require_guest)
    BASE["save"](args.output_dir / "benchmark-results.json", result)
    write_markdown(args.output_dir / "BENCHMARK_REPORT.md", markdown(result))
    print(f"Benchmark status: {result['status']}")
    return 0 if result["status"] == "measured" else 1


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (OSError, RuntimeError, ValueError):
        print("Benchmark setup or output failed", file=sys.stderr)
        sys.exit(1)
