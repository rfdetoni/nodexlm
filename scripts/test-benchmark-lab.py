#!/usr/bin/env python3
"""Offline regressions for independent controlled benchmark cycles."""
import json
import pathlib
import runpy
import tempfile
import unittest

LAB = runpy.run_path(str(pathlib.Path(__file__).with_name("benchmark-lab.py")))
run = LAB["run_experiment"]
NODE = "b" * 64


def sample(model, rate=10, topology="CPU", fingerprint="a" * 64):
    return {"kind": "benchmark", "model": model, "tokens": 16, "tokens_per_second": rate,
            "benchmark_topology": topology, "fingerprint": fingerprint, "rate_basis": "native_decode",
            "native_system_info": "Bearer PRIVATE_SENTINEL", "first_text_ms": None}


class API:
    def __init__(self):
        self.calls = []
        self.cluster_calls = 0
        self.change = False
        self.fail = False
        self.short = False

    def __call__(self, path, body):
        self.calls.append(path)
        if path == "/api/bench/inference":
            return sample(body["model"])
        self.cluster_calls += 1
        if self.fail and self.cluster_calls == 2:
            raise RuntimeError("Bearer PRIVATE_SENTINEL")
        n = body["rounds"] - int(self.short)
        topology = NODE + (":changed" if self.change and self.cluster_calls == 2 else ":CPU")
        previous = {"relay_epoch": 1, **{k: 0 for k in LAB["BASE"]["COUNTERS"]}}
        after = {"relay_epoch": 1, **{k: 3 for k in LAB["BASE"]["COUNTERS"]}}
        return [{"inference": sample(body["model"] + "@bench-cluster", 12 + i, topology),
                 "rpc_stats_before": {NODE: previous}, "rpc_stats_after": {NODE: after}} for i in range(n)]


class LabTest(unittest.TestCase):
    def test_independent_cycles_alternate_and_aggregate(self):
        api = API()
        result = run(api, "tiny.gguf", 3, 3)
        self.assertEqual(result["status"], "measured")
        self.assertEqual([p.rsplit("/", 1)[-1] for p in api.calls],
                         ["inference", "inference-series", "inference-series", "inference", "inference", "inference-series"])
        self.assertEqual(result["summary"]["cluster_to_host_median_ratio"], 1.3)
        self.assertEqual(result["summary"]["cluster_tokens_per_second"]["n"], 3)
        self.assertEqual(result["cycles"][0]["rpc_totals"][0]["bytes_to_guest"], 3)
        self.assertNotIn(NODE, json.dumps(result))
        self.assertNotIn("PRIVATE_SENTINEL", json.dumps(result))
        self.assertNotIn("first_text_ms", result["cycles"][0]["host"])

    def test_rejects_changed_placement_across_cycles(self):
        api = API(); api.change = True
        result = run(api, "tiny.gguf", 3, 3)
        self.assertEqual(result["status"], "incomplete")
        self.assertEqual(len(result["cycles"]), 1)
        self.assertIsNone(result["summary"])

    def test_failure_preserves_completed_cycles_without_raw_error(self):
        api = API(); api.fail = True
        result = run(api, "tiny.gguf", 3, 3)
        self.assertEqual(result["failure"]["cycle"], 2)
        self.assertIsNone(result["summary"])
        self.assertNotIn("PRIVATE_SENTINEL", json.dumps(result))
        self.assertIn("No comparative conclusion", LAB["markdown"](result))

    def test_missing_host_is_not_treated_as_cluster_only(self):
        api = API()
        def call(path, body):
            return None if path.endswith("/inference") else api(path, body)
        result = run(call, "tiny.gguf", 3, 3)
        self.assertEqual(result["status"], "incomplete")
        self.assertIsNone(result["summary"])

    def test_short_series_rejected(self):
        api = API(); api.short = True
        self.assertEqual(run(api, "tiny.gguf", 3, 3)["cycles"], [])

    def test_cluster_only_does_not_invent_host(self):
        api = API()
        result = run(api, "tiny.gguf", 3, 3, True)
        self.assertIsNone(result["summary"]["host_tokens_per_second"])
        self.assertIsNone(result["summary"]["cluster_to_host_median_ratio"])
        self.assertTrue(all(p.endswith("inference-series") for p in api.calls))

    def test_minimum_three_and_dispersion(self):
        with self.assertRaises(ValueError):
            run(API(), "tiny.gguf", 2, 3)
        self.assertEqual(LAB["distribution"]([1, 2, 9]), {"n": 3, "median": 2, "min": 1, "max": 9, "mad": 1})

    def test_phase_rate_basis_matches_server_contract(self):
        clean = LAB["sample_metrics"]({"phase_rate_basis": "sse_event_window", "observed_answer_tokens_per_second": 2.0})
        self.assertEqual(clean["phase_rate_basis"], "sse_event_window")
        self.assertEqual(clean["observed_answer_tokens_per_second"], 2.0)

    def test_required_trellis_and_guest_traffic(self):
        api = API()
        def trellis(path, body):
            value = api(path, body)
            if isinstance(value, list):
                for row in value:
                    row["inference"]["benchmark_topology"] += ":trellis-cpu-host"
            else:
                value["benchmark_topology"] = ":trellis-cpu-host"
            return value
        result = run(trellis, "tiny.gguf", 3, 3, require_trellis=True, required_guests=[NODE])
        self.assertEqual(result["status"], "measured")
        self.assertEqual(result["required_guest_count"], 1)
        self.assertNotIn(NODE, json.dumps(result))
        self.assertEqual(run(API(), "tiny.gguf", 3, 3, require_trellis=True)["status"], "incomplete")
        self.assertEqual(run(trellis, "tiny.gguf", 3, 3, required_guests=["c" * 64])["status"], "incomplete")

    def test_required_guest_with_no_bidirectional_traffic_is_rejected(self):
        api = API()
        def no_download(path, body):
            value = api(path, body)
            if isinstance(value, list):
                for row in value:
                    row["rpc_stats_after"][NODE]["bytes_from_guest"] = 0
            return value
        self.assertEqual(run(no_download, "tiny.gguf", 3, 3, required_guests=[NODE])["status"], "incomplete")

    def test_atomic_markdown(self):
        with tempfile.TemporaryDirectory() as directory:
            path = pathlib.Path(directory) / "report.md"
            LAB["write_markdown"](path, LAB["markdown"](run(API(), "tiny.gguf", 3, 3)))
            self.assertIn("1.300x", path.read_text())
            self.assertEqual(path.stat().st_mode & 0o777, 0o600)


if __name__ == "__main__":
    unittest.main()
