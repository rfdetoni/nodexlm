#!/usr/bin/env python3
"""Offline regressions for KITT/llama local benchmark, no models downloaded."""
import json
import pathlib
import subprocess
import sys
import runpy
import tempfile
import time
import unittest
from types import SimpleNamespace
from unittest.mock import patch

M = runpy.run_path(str(pathlib.Path(__file__).with_name("benchmark-backends.py")))


def sse(*events):
    return (("data: " + (e if isinstance(e, str) else json.dumps(e)) + "\n").encode()
            for e in events)


class FakeResponse:
    def __init__(self, events):
        self.events = events

    def __enter__(self):
        return sse(*self.events)

    def __exit__(self, *args):
        pass


class LocalBenchmark(unittest.TestCase):
    def test_kitt_args_do_not_expose_remote_listener_or_key(self):
        model = pathlib.Path("/tmp/test.gguf")
        command = M["command"]
        cmd = command("kitt-inference", "kitt", model, 1234, 2048, 4, True)
        self.assertIn("127.0.0.1:1234", cmd)
        self.assertNotIn("--gpu", cmd)
        self.assertNotIn("--api-key", cmd)
        self.assertEqual(command("kitt-inference", "kitt", model, 1234, 2048, 4, False, "vulkan")[-3:],
                         ["--gpu", "--backend", "vulkan"])

    def test_strict_stream_uses_usage_and_native_rates(self):
        now = time.monotonic()
        parsed = M["read_stream"](sse(
            {"choices": [{"delta": {"role": "assistant"}}]},
            {"choices": [{"delta": {"reasoning_content": "thought"}}]},
            {"choices": [{"delta": {"content": "OK"}, "finish_reason": "stop"}]},
            {"choices": [], "usage": {"completion_tokens": 3},
             "timings": {"predicted_per_second": 42.0}}, "[DONE]"), now, now + 10)
        content, finish, tokens, _, timings, first, generated, text = parsed
        self.assertEqual((content, finish, tokens), ("OK", "stop", 3))
        self.assertEqual(timings["predicted_per_second"], 42)
        self.assertGreaterEqual(text, generated)
        self.assertGreaterEqual(generated, first)

    def test_reject_truncation_and_false_usage(self):
        now = time.monotonic()
        usage = {"usage": {"completion_tokens": True}}
        done = {"choices": [{"finish_reason": "stop", "delta": {}}]}
        for events in ((done,), (usage, "[DONE]"), (done, usage, "[DONE]")):
            with self.subTest(events=events), self.assertRaises(ValueError):
                M["read_stream"](sse(*events), now, now + 10)

    def test_ready_uses_state_not_liveness_and_enforces_context(self):
        ready = M["ready"]
        with patch.dict(ready.__globals__, {"http_json": lambda *a, **k: {"state": "loading"}}):
            self.assertFalse(ready("kitt-inference", "http://127.0.0.1"))
        info = M["runtime_info"]
        base = {"loaded_model": "test.gguf", "context_window": 2048, "backend": "cpu"}
        opts = SimpleNamespace(context=2048, cpu=True)
        with patch.dict(info.__globals__, {"http_json": lambda *a, **k: base}):
            self.assertEqual(info("kitt-inference", "", pathlib.Path("test.gguf"), opts, "")["actual_backend"], "cpu")
            for field, val in (("loaded_model", "other"), ("context_window", 4096), ("backend", "cuda")):
                with self.subTest(field=field), patch.dict(base, {field: val}), self.assertRaises(ValueError):
                    info("kitt-inference", "", pathlib.Path("test.gguf"), opts, "")

    def test_verified_json_rejects_extra_keys_duplicates_and_truncation(self):
        sample = M["request_sample"]
        opts = SimpleNamespace(verify_json=True, max_tokens=32, request_timeout=10)
        for content, reason, expected in [
            ('{"result":4}', "stop", True), ('{"result":4,"result":4}', "stop", False),
            ('{"result":4,"extra":0}', "stop", False), ('{"result":4.0}', "stop", False),
            ('{"result":4}', "length", False), ('[["result",4]]', "stop", False)]:
            events = [{"choices": [{"delta": {"content": content}, "finish_reason": reason}]},
                      {"usage": {"completion_tokens": 8}}, "[DONE]"]
            with self.subTest(content=content, reason=reason), patch.dict(
                sample.__globals__, {"request": lambda *a, **k: FakeResponse(events)}):
                result = sample("kitt-inference", "", pathlib.Path("test"), opts, "")
                self.assertEqual(result["verified"], expected)
                self.assertGreaterEqual(result["verified_wall_seconds"], result["seconds"])

    def test_real_http_mock_processes_and_report(self):
        # Synthetic engine only: exercises launch/readiness, API credential,
        # SSE completion, failure counting and teardown over actual loopback.
        fake = r"""#!/usr/bin/env python3
import http.server, json, os, sys
args = sys.argv[1:]
def flag(name):
    return args[args.index(name) + 1]
kitt = "--addr" in args
port = int(flag("--addr").split(":")[-1] if kitt else flag("--port"))
alias = flag("--alias")
ctx = int(flag("--ctx" if kitt else "--ctx-size"))
key = os.environ.get("KITT_INFERENCE_API_KEY") if kitt else None
calls = 0
class Handler(http.server.BaseHTTPRequestHandler):
    def reply(self, data):
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps(data).encode())
    def authorized(self):
        if kitt and self.headers.get("Authorization") != "Bearer " + key:
            self.send_error(401)
            return False
        return True
    def do_GET(self):
        if not self.authorized():
            return
        self.reply({
            "/health": {"status":"ok"},
            "/v1/status":{"state":"ready", "loaded_model":alias, "context_window":ctx, "backend":"cpu"},
            "/v1/models":{"data":[{"id":alias}]},
            "/props":{"default_generation_settings":{"n_ctx":ctx}}
        }[self.path])
    def do_POST(self):
        global calls
        if not self.authorized():
            return
        payload = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        assert payload["model"] == alias and payload["stream"] is True
        calls += 1
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        content = json.dumps({"result":5 if calls == 3 else 4})
        for event in [
            {"choices":[{"delta":{"role":"assistant"}}]},
            {"choices":[{"delta":{"content":content}, "finish_reason":"stop"}]},
            {"usage":{"prompt_tokens":10, "completion_tokens":5}, "timings":{"predicted_per_second":10}}
        ]:
            self.wfile.write(("data: " + json.dumps(event) + "\n\n").encode())
        self.wfile.write(b"data: [DONE]\n\n")
http.server.HTTPServer(("127.0.0.1", port), Handler).serve_forever()
"""
        with tempfile.TemporaryDirectory() as dirname:
            d = pathlib.Path(dirname)
            binfile = d / "fake-engine"
            binfile.write_text(fake)
            binfile.chmod(0o700)
            model = d / "test.gguf"
            model.write_bytes(b"fake GGUF fixture")
            run = subprocess.run(
                [sys.executable, str(pathlib.Path(__file__).with_name("benchmark-backends.py")),
                 "--model", str(model), "--llama-bin", str(binfile), "--kitt-bin", str(binfile),
                 "--cpu", "--verify-json", "--iterations", "2", "--startup-timeout", "5"],
                capture_output=True, text=True, timeout=20)
            self.assertEqual(run.returncode, 1, run.stderr)
            report = json.loads(run.stdout)
            self.assertEqual(len(report["results"]), 2)
            for result in report["results"]:
                self.assertEqual(result["verified_passes"], 1)
                self.assertEqual(len(result["samples"]), 2)
                self.assertGreater(result["verified_tasks_per_minute"], 0)
                self.assertEqual(result["actual_context"], 2048)
                self.assertEqual(result["samples"][1]["verified"], False)
            self.assertEqual(report["results"][1]["actual_backend"], "cpu")

    def test_failed_measured_trial_keeps_elapsed_time(self):
        fn = M["request_sample"]
        def fail(*a, **k):
            raise TimeoutError()
        with patch.dict(fn.__globals__, {"request": fail}):
            result = fn("kitt-inference", "", pathlib.Path("test"),
                        SimpleNamespace(verify_json=True, max_tokens=32, request_timeout=1), "")
        self.assertFalse(result["verified"])
        self.assertGreater(result["verified_wall_seconds"], 0)
        self.assertEqual(result["error"], "TimeoutError")


if __name__ == "__main__":
    unittest.main()
