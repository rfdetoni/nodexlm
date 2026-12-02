#!/usr/bin/env python3
# SPDX-License-Identifier: AGPL-3.0-only
"""Capture the real NodexLM dashboard in an isolated, empty test instance."""
import argparse
import os
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import time
import urllib.request

VIEWS = (
    ("overview", "Visão geral"), ("models", "Modelos"),
    ("inference", "Inferência"), ("cluster", "Dispositivos"),
    ("benchmark", "Benchmarks"), ("observability", "Diagnóstico"),
    ("decisions", "Decisões"), ("chat", "Chat"), ("images", "Imagens"),
)
MASKS = ("#secret", "#pairingSession", "#modelFolder",
         ".resource-node-head strong",
         "#handoffCert", "#handoffUrl", "#pairQRHost")


def unused_port(kind):
    with socket.socket(socket.AF_INET, kind) as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_ready(proc, url):
    for _ in range(150):
        if proc.poll() is not None:
            raise RuntimeError("Temporary Host exited before readiness")
        try:
            with urllib.request.build_opener(urllib.request.ProxyHandler({})).open(url, timeout=1) as response:
                if response.status == 200:
                    return
        except OSError:
            time.sleep(0.2)
    raise RuntimeError("Temporary Host did not become ready")


def capture(browser, url, token, output, label, viewport):
    context = browser.new_context(viewport=viewport, device_scale_factor=1,
                                  service_workers="block")
    try:
        # No external requests from the screenshot browser.
        context.route("**/*", lambda route: route.continue_()
                      if route.request.url.startswith(url + "/")
                      else route.abort())
        page = context.new_page()
        page.goto(url, wait_until="domcontentloaded")
        page.locator("#loginSubmit").wait_for(state="visible")
        page.screenshot(path=str(output / (label + "-login.png")),
                        animations="disabled")
        page.locator("#secret").fill(token)
        page.locator("#loginSubmit").click()
        page.locator("#app").wait_for(state="visible")
        page.wait_for_function("document.getElementById('nodeCount').textContent !== '—'")
        page.wait_for_function("!document.getElementById('loginSubmit').disabled")
        for slug, title in VIEWS:
            page.locator("#nav-" + slug).click()
            page.locator("#view-" + slug).wait_for(state="visible")
            page.wait_for_function("(title) => document.getElementById('workspaceTitle').textContent === title", arg=title)
            page.evaluate("window.scrollTo(0, 0); document.getElementById('consoleMain')?.scrollTo(0, 0)")
            # Keep screenshots readable and never expose the temporary secret.
            if token in page.locator("body").inner_text():
                raise RuntimeError("Credential appeared in visible text")
            if slug == "chat":
                for selector in ("#chatModel", "#chatTarget"):
                    bounds = page.locator(selector).bounding_box()
                    if not bounds or bounds["width"] < 90:
                        raise RuntimeError("Chat selector is too narrow: " + selector)
            page.screenshot(path=str(output / (label + "-" + slug + ".png")),
                            animations="disabled", mask_color="#263341",
                            mask=[page.locator(selector) for selector in MASKS])
    finally:
        context.close()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--binary", required=True, type=Path)
    parser.add_argument("--chromium-executable", type=Path,
                        help="Use an installed Chromium/Chrome instead of Playwright browser")
    parser.add_argument("--output", default=Path("build/docs-screenshots"), type=Path)
    args = parser.parse_args()
    binary = args.binary.resolve(strict=True)
    output = args.output.resolve()
    if output.exists() and any(output.iterdir()):
        raise RuntimeError("Output must be empty; choose a new directory")
    output.mkdir(parents=True, exist_ok=True)
    from playwright.sync_api import sync_playwright

    # Do not inherit real NODEXLM credentials, aliases or experimental settings.
    env = {key: value for key, value in os.environ.items()
           if not key.startswith("NODEXLM_")}
    token = secrets.token_hex(32)
    with tempfile.TemporaryDirectory(prefix="nodexlm-docs-") as temporary:
        home = Path(temporary)
        env.update(NODEXLM_HOME=str(home), NODEXLM_ADMIN_TOKEN=token,
                   NODEXLM_JOIN_TOKEN=secrets.token_hex(32))
        subprocess.run([str(binary), "cert", "--dir", str(home)],
                       env=env, check=True, stdout=subprocess.DEVNULL,
                       stderr=subprocess.DEVNULL, timeout=30)
        port = unused_port(socket.SOCK_STREAM)
        discovery = unused_port(socket.SOCK_DGRAM)
        url = "http://127.0.0.1:" + str(port)
        # No --pair: no active enrollment code. Port zero also disables mDNS.
        command = [str(binary), "coordinator", "--dir", str(home),
                   "--addr", "127.0.0.1:0", "--web-addr",
                   "127.0.0.1:" + str(port), "--discovery-port",
                   str(discovery), "--rpc-transport", "tcp"]
        with subprocess.Popen(command, env=env, cwd=home,
                              stdout=subprocess.DEVNULL,
                              stderr=subprocess.DEVNULL) as proc:
            try:
                wait_ready(proc, url)
                with sync_playwright() as playwright:
                    browser = playwright.chromium.launch(
                        executable_path=str(args.chromium_executable.resolve(strict=True))
                        if args.chromium_executable else None,
                        args=["--no-proxy-server"])
                    try:
                        capture(browser, url, token, output, "desktop",
                                {"width": 1440, "height": 1000})
                        capture(browser, url, token, output, "mobile",
                                {"width": 390, "height": 844})
                    finally:
                        browser.close()
            finally:
                if proc.poll() is None:
                    proc.terminate()
                    try:
                        proc.wait(timeout=15)
                    except subprocess.TimeoutExpired:
                        proc.kill()
                        proc.wait()
    index = ["# Real dashboard screenshots", "",
             "Isolated empty Host; no loaded model or enrolled Guest. "
             "Sensitive regions masked. Review before publishing.", ""]
    for label in ("desktop", "mobile"):
        index += ["## " + label.title(), ""]
        for slug, title in (("login", "Login"),) + VIEWS:
            index += ["### " + title, "",
                      "![" + title + "](" + label + "-" + slug + ".png)", ""]
    (output / "README.md").write_text("\n".join(index), encoding="utf-8")
    expected = {label + "-" + slug + ".png" for label in ("desktop", "mobile")
                for slug, _ in (("login", "Login"),) + VIEWS}
    if {p.name for p in output.glob("*.png")} != expected:
        raise RuntimeError("Incomplete screenshot collection")
    print("Captured", len(expected), "screenshots in", output)


if __name__ == "__main__":
    main()
