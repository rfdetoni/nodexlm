#!/usr/bin/env python3
"""Verify the signed APK contains the exact pinned separate KITT ARM64 worker."""
import argparse
import hashlib
import re
import struct
from pathlib import Path
from zipfile import ZipFile

BINARY = "lib/arm64-v8a/libnodexlm_kitt_worker.so"
ASSETS = "assets/kitt-inference/"


def verify_elf(stream):
    header = stream.read(64)
    if len(header) != 64 or header[:6] != b"\x7fELF\x02\x01":
        raise ValueError("KITT worker must be a little-endian ELF64")
    kind, machine = struct.unpack_from("<HH", header, 16)
    offset = struct.unpack_from("<Q", header, 32)[0]
    entry_size, count = struct.unpack_from("<HH", header, 54)
    if kind != 3 or machine != 183 or entry_size != 56 or not 1 <= count <= 128 or not 64 <= offset <= 1 << 20:
        raise ValueError("KITT worker must be an AArch64 PIE executable")
    stream.seek(offset)
    loads = False
    interp = None
    for _ in range(count):
        data = stream.read(entry_size)
        if len(data) != entry_size:
            raise ValueError("Truncated KITT ELF program headers")
        kind = struct.unpack_from("<I", data)[0]
        if kind == 1:
            loads = True
            if struct.unpack_from("<Q", data, 48)[0] < 16384:
                raise ValueError("KITT PT_LOAD lacks 16 KiB alignment")
        elif kind == 3:
            interp = struct.unpack_from("<Q", data, 8)[0], struct.unpack_from("<Q", data, 32)[0]
    if not loads or interp is None:
        raise ValueError("KITT worker missing PT_LOAD or Android interpreter")
    start, length = interp
    expected = b"/system/bin/linker64\x00"
    if length != len(expected) or not 64 <= start <= 1 << 20:
        raise ValueError("Invalid KITT Android interpreter extent")
    stream.seek(start)
    if stream.read(length) != expected:
        raise ValueError("KITT worker does not use Android linker64")


def verify(apk, revision):
    if not re.fullmatch(r"[0-9a-f]{40}", revision):
        raise ValueError("Expected exact KITT source commit")
    with ZipFile(apk) as z:
        names = [i.filename for i in z.infolist()]
        expected = [BINARY] + [ASSETS + x for x in (
            "source-commit", "sha256", "LICENSE.md", "NOTICE.md", "UPSTREAM.md")]
        if any(names.count(n) != 1 for n in expected):
            raise ValueError("Missing or duplicate KITT executable/license APK entries")
        if any(n.endswith("/libnodexlm_kitt_worker.so") and n != BINARY for n in names):
            raise ValueError("Unexpected KITT worker ABI")
        if z.read(ASSETS + "source-commit").decode().strip() != revision:
            raise ValueError("Packaged KITT revision mismatches desktop pin")
        sha = z.read(ASSETS + "sha256").decode().split()
        if len(sha) != 2 or sha[1] != Path(BINARY).name or not re.fullmatch(r"[0-9a-f]{64}", sha[0]):
            raise ValueError("Malformed packaged KITT SHA manifest")
        with z.open(BINARY) as stream:
            verify_elf(stream)
            stream.seek(0)
            if hashlib.file_digest(stream, "sha256").hexdigest() != sha[0]:
                raise ValueError("Packaged KITT worker SHA-256 mismatch")
        for name in ("LICENSE.md", "NOTICE.md", "UPSTREAM.md"):
            if not z.read(ASSETS + name).strip():
                raise ValueError(f"Empty KITT license asset {name}")
    print(f"Verified KITT ARM64 candidate source {revision}, SHA-256 {sha[0]}")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("apk", type=Path)
    parser.add_argument("--revision")
    default_pin = Path(__file__).resolve().parent.parent / "internal/kittruntime/runtime.go"
    args = parser.parse_args()
    revision = args.revision
    if revision is None:
        match = re.search(r'SourceCommit\s*=\s*"([0-9a-f]{40})"', default_pin.read_text())
        if not match:
            raise ValueError("Missing KITT desktop source pin")
        revision = match.group(1)
    verify(args.apk, revision)
