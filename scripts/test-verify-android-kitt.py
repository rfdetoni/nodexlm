#!/usr/bin/env python3
"""Synthetic APK contract checks (no device or actual signer needed)."""
import hashlib
import runpy
import struct
import tempfile
import unittest
from pathlib import Path
from zipfile import ZipFile

V = runpy.run_path(str(Path(__file__).with_name("verify-android-kitt.py")))
PIN = "a" * 40


def fake_elf(alignment=16384):
    data = bytearray(64 + 2 * 56 + 21)
    data[:6] = b"\x7fELF\x02\x01"
    struct.pack_into("<HH", data, 16, 3, 183)
    struct.pack_into("<Q", data, 32, 64)
    struct.pack_into("<HH", data, 54, 56, 2)
    struct.pack_into("<I", data, 64, 1)
    struct.pack_into("<Q", data, 64 + 48, alignment)
    struct.pack_into("<I", data, 120, 3)
    struct.pack_into("<Q", data, 120 + 8, 176)
    interp = b"/system/bin/linker64\x00"
    struct.pack_into("<Q", data, 120 + 32, len(interp))
    data[176:176+len(interp)] = interp
    return bytes(data)


class ApkTest(unittest.TestCase):
    def make_apk(self, tmp, *, binary=None, pin=PIN, bad_sha=False, omit=None):
        binary = fake_elf() if binary is None else binary
        file = Path(tmp) / "fake.apk"
        sha = "0" * 64 if bad_sha else hashlib.sha256(binary).hexdigest()
        names = {
            V["BINARY"]: binary,
            V["ASSETS"] + "source-commit": pin,
            V["ASSETS"] + "sha256": sha + "  libnodexlm_kitt_worker.so\n",
            **{V["ASSETS"] + name: "fixture license" for name in ("LICENSE.md", "NOTICE.md", "UPSTREAM.md")},
        }
        if omit:
            del names[omit]
        with ZipFile(file, "w") as z:
            for name, value in names.items():
                z.writestr(name, value)
        return file

    def test_valid_and_refuse_bad(self):
        with tempfile.TemporaryDirectory() as tmp:
            V["verify"](self.make_apk(tmp), PIN)
            for kwargs in (
                {"bad_sha": True}, {"pin": "b" * 40},
                {"binary": fake_elf(4096)}, {"omit": V["ASSETS"] + "LICENSE.md"},
            ):
                with self.assertRaises(ValueError):
                    V["verify"](self.make_apk(tmp, **kwargs), PIN)


if __name__ == "__main__":
    unittest.main()
