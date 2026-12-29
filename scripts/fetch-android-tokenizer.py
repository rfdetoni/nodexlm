#!/usr/bin/env python3
"""Retrieve reproducible 16 KiB-compatible DJL tokenizer JNI for Android.

DJL's last Maven Central Android tokenizer AAR (0.33.0) contains an arm64
binary aligned for 4 KiB pages. DJL publishes its newer 0.40.0 build on its
official binary CDN, with arm64 ELF segments aligned to 16 KiB. We pin both
ABIs by SHA-256 instead of shipping a mutable SNAPSHOT or relaxing Android
page-size verification. No model weights are downloaded by this script.
"""
from __future__ import annotations

import hashlib
import os
import pathlib
import sys
import tempfile
import urllib.request

UPSTREAM = "https://publish.djl.ai/tokenizers/0.21.0/jnilib/0.40.0/android"
# DJL's official CDN replaced the files behind its versioned URL on 2026-12-04.
# Pin the actual object revisions as well, so future rebuilds cannot silently
# change the artifact. Both independently retrieved object versions matched
# the current CDN bytes, ELF architecture and JNI symbols; arm64 LOAD
# segments have 16 KiB alignment. No upstream signed checksum is published.
HASHES = {
    "armeabi-v7a": "93ef7bd1aaa93604d3fb38219d8ab15cd1da5c191ded2647020270db64bbea75",
    "arm64-v8a": "29bb4ada4a41709c42a7923cbd93096e7930763ed05bda0f3fe4cafecee4134e",
}
OBJECT_VERSIONS = {
    "armeabi-v7a": "00DzvvByY7FcR_xuVIRftIimSsCY5AqP",
    "arm64-v8a": "w5kB2vbI9TQZVIJFTqx.VTMqq5GQNLkq",
}
MAX_BYTES = 64 * 1024 * 1024


def digest(path: pathlib.Path) -> str:
    sha = hashlib.sha256()
    with path.open("rb") as stream:
        for chunk in iter(lambda: stream.read(256 * 1024), b""):
            sha.update(chunk)
    return sha.hexdigest()


def install(root: pathlib.Path, arch: str, expected: str) -> None:
    target_dir = root / arch
    target_dir.mkdir(parents=True, exist_ok=True)
    target = target_dir / "libdjl_tokenizer.so"
    if target.exists() and digest(target) == expected:
        print(f"Verified cached DJL tokenizer: {arch}")
        return
    fd, temp = tempfile.mkstemp(prefix=".libdjl-", suffix=".so", dir=target_dir)
    os.close(fd)
    staged = pathlib.Path(temp)
    try:
        version = OBJECT_VERSIONS[arch]
        url = f"{UPSTREAM}/{arch}/libdjl_tokenizer.so?versionId={version}"
        request = urllib.request.Request(url, headers={"User-Agent": "NodexLM-Android/1"})
        with urllib.request.urlopen(request, timeout=50) as source, staged.open("wb") as output:
            if source.headers.get("x-amz-version-id") != version:
                raise ValueError(f"Unexpected upstream DJL object version for {arch}")
            length = 0
            while True:
                chunk = source.read(256 * 1024)
                if not chunk:
                    break
                length += len(chunk)
                if length > MAX_BYTES:
                    raise ValueError(f"Tokenizer binary over size limit for {arch}")
                output.write(chunk)
            output.flush()
            os.fsync(output.fileno())
        found = digest(staged)
        if found != expected:
            raise ValueError(f"Upstream DJL tokenizer checksum mismatch for {arch}: {found}")
        # Refuse a tampered/mislabeled artifact even when a digest was repinned.
        # ELF e_machine: ARM (40) for armeabi-v7a, AArch64 (183) for arm64.
        with staged.open("rb") as binary:
            header = binary.read(20)
        if (len(header) != 20 or header[:4] != b"\x7fELF"
                or header[4] != (1 if arch == "armeabi-v7a" else 2)
                or header[5] != 1
                or int.from_bytes(header[18:20], "little") != (40 if arch == "armeabi-v7a" else 183)):
            raise ValueError(f"DJL tokenizer {arch} has an invalid ELF architecture")
        os.replace(staged, target)
        print(f"Verified DJL tokenizer {arch}: {found}")
    finally:
        staged.unlink(missing_ok=True)


def main() -> None:
    if len(sys.argv) != 2:
        raise SystemExit("Usage: fetch-android-tokenizer.py <android-jniLibs-dir>")
    root = pathlib.Path(sys.argv[1]).resolve()
    for arch, expected in HASHES.items():
        install(root, arch, expected)


if __name__ == "__main__":
    main()
