#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-only
# Build-only candidate. Does not package, start, advertise or qualify KITT RPC.
set -euo pipefail
if [[ $# != 3 ]]; then
  echo "Usage: $0 /absolute/kitt-inference-checkout exact-commit-sha /absolute/output-directory" >&2
  exit 2
fi
source_dir="$1"
revision="$2"
output="$3"
[[ "$source_dir" == /* && "$output" == /* && "$revision" =~ ^[0-9a-f]{40}$ ]] || {
  echo "Absolute paths and a full commit SHA required" >&2; exit 2;
}
[[ "$(git -C "$source_dir" rev-parse HEAD)" == "$revision" && -z "$(git -C "$source_dir" status --porcelain --untracked-files=normal)" ]] || {
  echo "KITT checkout must be clean and at the exact requested commit" >&2; exit 1;
}
[[ -s "$source_dir/Cargo.lock" && -s "$source_dir/LICENSE.md" && -s "$source_dir/NOTICE.md" && -s "$source_dir/UPSTREAM.md" ]]
sdk="${ANDROID_SDK_ROOT:-${ANDROID_HOME:-}}"
ndk="${NODEXLM_ANDROID_NDK:-$sdk/ndk/27.2.12479018}"
case "$(uname -s)" in
  Linux) host=linux-x86_64 ;;
  Darwin) host=darwin-x86_64 ;;
  *) echo "Android NDK build requires Linux or macOS" >&2; exit 1 ;;
esac
bin="$ndk/toolchains/llvm/prebuilt/$host/bin"
for name in aarch64-linux-android29-clang llvm-ar llvm-readelf llvm-strip; do
  [[ -x "$bin/$name" ]] || { echo "Missing NDK tool: $bin/$name" >&2; exit 1; }
done
# Explicit toolchain version: installing a newer Rust or target is an operator step.
toolchain="${KITT_ANDROID_RUST_TOOLCHAIN:-1.101.0}"
command -v rustup >/dev/null || { echo "rustup required" >&2; exit 1; }
rustup target list --toolchain "$toolchain" --installed | grep -Fxq aarch64-linux-android || {
  echo "Install the aarch64-linux-android target for Rust $toolchain first" >&2; exit 1;
}
export CARGO_TARGET_AARCH64_LINUX_ANDROID_LINKER="$bin/aarch64-linux-android29-clang"
export CC_aarch64_linux_android="$bin/aarch64-linux-android29-clang"
export AR_aarch64_linux_android="$bin/llvm-ar"
# Override KITT's host-specific target-cpu=native flag.
export RUSTFLAGS="-C target-cpu=generic -C link-arg=-Wl,-z,max-page-size=16384"
export KITT_INFERENCE_BUILD_REVISION="$revision"
mkdir -p "$output"
cd "$source_dir"
cargo +"$toolchain" build --locked --release --target aarch64-linux-android --target-dir "$output/target"
# Strip debug information only on the distributable copy; preserve
# the original cargo artifact and dynamic linkage.
install -m 0755 "$output/target/aarch64-linux-android/release/kitt-inference" "$output/kitt-inference"
binary="$output/kitt-inference"
"$bin/llvm-strip" --strip-debug "$binary"
"$bin/llvm-readelf" -hW "$binary" | grep -Fq AArch64
alignments="$("$bin/llvm-readelf" -lW "$binary" | awk '$1 == "LOAD" {print $NF}')"
[[ -n "$alignments" ]]
for alignment in $alignments; do
  (( alignment >= 0x4000 )) || { echo "ELF LOAD segment not 16 KiB aligned" >&2; exit 1; }
done
cp LICENSE.md NOTICE.md UPSTREAM.md "$output/"
printf '%s\n' "$revision" > "$output/source-commit"
python3 - "$output/kitt-inference" <<'PY'
import hashlib, pathlib, sys
path = pathlib.Path(sys.argv[1])
with path.open("rb") as stream:
    sha = hashlib.file_digest(stream, "sha256").hexdigest()
path.with_name("sha256").write_text(sha + "  " + path.name + "\n")
PY
echo "Build candidate only; Android Vulkan, model and TLS-tunnel qualification are still required."
