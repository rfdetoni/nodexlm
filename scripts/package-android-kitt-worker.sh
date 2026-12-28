#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
set -euo pipefail
[[ $# == 4 && "$1" =~ ^[0-9a-f]{40}$ && "$2" == /* && "$3" == /* && "$4" == /* ]] || {
  echo "Usage: $0 exact-commit-sha /absolute/workdir /absolute/jniLibs /absolute/assets" >&2; exit 2;
}
revision="$1"; work="$2"; jni="$3"; assets="$4"
mkdir -p "$work"
src="${NODEXLM_KITT_SOURCE:-$work/source-$revision}"
if [[ -z "${NODEXLM_KITT_SOURCE:-}" && ! -d "$src/.git" ]]; then
  stage="$(mktemp -d "$work/.source-XXXXXX")"
  trap 'rm -rf "$stage"' EXIT
  git -C "$stage" init --quiet
  git -C "$stage" fetch --depth=1 https://github.com/rfdetoni/kitt-inference.git "$revision"
  git -C "$stage" checkout --detach FETCH_HEAD
  [[ "$(git -C "$stage" rev-parse HEAD)" == "$revision" ]]
  mv "$stage" "$src"
  trap - EXIT
fi
toolchain="${KITT_ANDROID_RUST_TOOLCHAIN:-1.101.0}"
rustup run "$toolchain" rustc --version >/dev/null 2>&1 || rustup toolchain install --profile minimal "$toolchain"
rustup target add --toolchain "$toolchain" aarch64-linux-android
"$(dirname "$0")/build-android-kitt-candidate.sh" "$src" "$revision" "$work/build-$revision"
built="$work/build-$revision"
mkdir -p "$jni/arm64-v8a" "$assets/kitt-inference"
# Android 10+ forbids exec from writable application files. The APK's
# extracted nativeLibraryDir contains this separate PIE executable.
install -m 0755 "$built/kitt-inference" "$jni/arm64-v8a/libnodexlm_kitt_worker.so"
cp "$built/"{LICENSE.md,NOTICE.md,UPSTREAM.md,source-commit} "$assets/kitt-inference/"
python3 - "$built/sha256" "$jni/arm64-v8a/libnodexlm_kitt_worker.so" "$assets/kitt-inference/sha256" <<'PYHASH'
import hashlib, pathlib, sys
expected = pathlib.Path(sys.argv[1]).read_text().split()[0]
binary = pathlib.Path(sys.argv[2])
with binary.open('rb') as stream:
    digest = hashlib.file_digest(stream, 'sha256').hexdigest()
if digest != expected:
    raise SystemExit("Packaged KITT worker SHA-256 mismatch")
pathlib.Path(sys.argv[3]).write_text(digest + "  " + binary.name + "\n")
PYHASH
