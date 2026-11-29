#!/usr/bin/env bash
# Build separate Android CPU candidates. Never publish or modify the stock APK.
set -euo pipefail
if [[ $# != 1 ]]; then
  echo "usage: $0 NEW_OUTPUT_DIRECTORY" >&2
  exit 2
fi
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
revision=dc5521842f7991ceae73139f9d242d8f877e12d4
ndk=${ANDROID_NDK_HOME:-${ANDROID_NDK_ROOT:-${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}/ndk/27.2.12479018}}
if [[ -z "$ndk" || ! -f "$ndk/build/cmake/android.toolchain.cmake" ]]; then
  echo 'Android NDK 27.2.12479018 required (ANDROID_NDK_HOME)' >&2
  exit 2
fi
grep -Eq '^Pkg\.Revision[[:space:]]*=[[:space:]]*27\.2\.12479018[[:space:]]*$' "$ndk/source.properties"
command -v cmake >/dev/null
command -v git >/dev/null
command -v readelf >/dev/null
out=$(realpath -m -- "$1")
mkdir -p -- "$(dirname -- "$out")"
# Require a new directory: no replacing published or previously tested files.
[[ ! -e "$out" && ! -L "$out" ]]
work=$(mktemp -d "$(dirname -- "$out")/.trellis-android.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir -p "$work/install" "$work/project"
git init -q "$work/src"
git -C "$work/src" fetch --depth=1 https://github.com/halo-box/strix-llama.cpp.git "$revision"
git -C "$work/src" checkout -q --detach FETCH_HEAD
test "$(git -C "$work/src" rev-parse HEAD)" = "$revision"
patch="$repo/internal/llamaruntime/patches/trellis-arm32-rpc-wire.patch"
git -C "$work/src" apply --check "$patch"
git -C "$work/src" apply "$patch"
unix_patch="$repo/internal/llamaruntime/patches/trellis-android-unix.patch"
git -C "$work/src" apply --check "$unix_patch"
git -C "$work/src" apply "$unix_patch"
cp "$repo/internal/llamaruntime/testdata/trellis-rpc-tensors.cpp" "$work/project/selftest.cpp"
cat > "$work/project/entry.cpp" <<'CPP'
#include <cerrno>
#include <cstdlib>
#include <csignal>
#include <sys/prctl.h>
#include <unistd.h>
int NODEXLM_ENTRY(int argc, char ** argv);
int main(int argc, char ** argv) {
    // A killed Android :rpc process must not leave a native worker holding RAM.
    const char * expected = std::getenv("NODEXLM_PARENT_PID");
    char * end = nullptr;
    errno = 0;
    const long parent = expected ? std::strtol(expected, &end, 10) : -1;
    if (errno || !end || *end || parent <= 1 || parent != getppid() ||
        prctl(PR_SET_PDEATHSIG, SIGKILL) != 0 || parent != getppid()) {
        return 125;
    }
    return NODEXLM_ENTRY(argc, argv);
}
CPP
cat > "$work/project/CMakeLists.txt" <<'CMAKE'
cmake_minimum_required(VERSION 3.22)
project(nodexlm_trellis_android LANGUAGES C CXX)
set(CMAKE_RUNTIME_OUTPUT_DIRECTORY "${CMAKE_BINARY_DIR}/bin")
add_subdirectory("${TRELLIS_SOURCE}/ggml" ggml)
set_source_files_properties("${TRELLIS_SOURCE}/tools/rpc/rpc-server.cpp" PROPERTIES COMPILE_DEFINITIONS "main=nodexlm_worker_main")
set_source_files_properties(selftest.cpp PROPERTIES COMPILE_DEFINITIONS "main=nodexlm_selftest_main")
add_executable(ggml-rpc-server "${TRELLIS_SOURCE}/tools/rpc/rpc-server.cpp" entry.cpp)
target_compile_definitions(ggml-rpc-server PRIVATE NODEXLM_ENTRY=nodexlm_worker_main)
target_link_libraries(ggml-rpc-server PRIVATE ggml ggml-rpc)
target_compile_features(ggml-rpc-server PRIVATE cxx_std_17)
add_executable(nodexlm-trellis-rpc-tensors selftest.cpp entry.cpp)
target_compile_definitions(nodexlm-trellis-rpc-tensors PRIVATE NODEXLM_ENTRY=nodexlm_selftest_main)
target_link_libraries(nodexlm-trellis-rpc-tensors PRIVATE ggml ggml-rpc)
target_compile_features(nodexlm-trellis-rpc-tensors PRIVATE cxx_std_17)
CMAKE
for abi in arm64-v8a armeabi-v7a; do
  build="$work/build-$abi"
  cmake -S "$work/project" -B "$build" \
    -DCMAKE_TOOLCHAIN_FILE="$ndk/build/cmake/android.toolchain.cmake" \
    -DANDROID_ABI="$abi" -DANDROID_PLATFORM=android-29 \
    -DANDROID_STL=c++_static -DANDROID_SUPPORT_FLEXIBLE_PAGE_SIZES=ON \
    -DCMAKE_BUILD_TYPE=Release -DTRELLIS_SOURCE="$work/src" \
    -DBUILD_SHARED_LIBS=OFF -DGGML_BACKEND_DL=OFF -DGGML_NATIVE=OFF \
    -DGGML_CPU_ALL_VARIANTS=OFF -DGGML_CPU_KLEIDIAI=OFF -DGGML_LLAMAFILE=OFF \
    -DGGML_OPENMP=OFF -DGGML_BLAS=OFF -DGGML_RPC=ON -DGGML_RPC_RDMA=OFF \
    -DGGML_TRELLIS=ON -DGGML_VULKAN=OFF -DGGML_CUDA=OFF -DGGML_METAL=OFF \
    -DGGML_BUILD_TESTS=OFF -DGGML_BUILD_EXAMPLES=OFF
  cmake --build "$build" --parallel "${NODEXLM_BUILD_JOBS:-2}" \
    --target ggml-rpc-server nodexlm-trellis-rpc-tensors
  mkdir "$work/install/$abi"
  for binary in ggml-rpc-server nodexlm-trellis-rpc-tensors; do
    file="$build/bin/$binary"
    test -x "$file"
    if [[ "$abi" == arm64-v8a ]]; then
      LC_ALL=C readelf -h "$file" | grep -Eq 'Machine:[[:space:]]+AArch64$'
    else
      LC_ALL=C readelf -h "$file" | grep -Eq 'Machine:[[:space:]]+ARM$'
    fi
    cp "$file" "$work/install/$abi/"
  done
done
cp "$work/src/LICENSE" "$work/install/"
printf '%s\n' "$revision" > "$work/install/source-commit.txt"
(cd "$work/install" && sha256sum source-commit.txt LICENSE arm64-v8a/* armeabi-v7a/* > SHA256SUMS)
# GNU mv -T prevents an unexpected existing directory from receiving install/.
# -n preserves an existing destination if another build won the race.
mv -T -n -- "$work/install" "$out"
test ! -e "$work/install"
echo 'Cross-compiled candidates only; Android device execution remains required.'
