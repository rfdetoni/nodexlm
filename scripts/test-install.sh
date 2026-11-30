#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
TMP=$(mktemp -d)
trap 'rm -rf "$TMP"' EXIT HUP INT TERM
mkdir -p "$TMP/release" "$TMP/mock-bin" "$TMP/home"
[ -x "$ROOT/nodexlm" ] || (cd "$ROOT" && go build -o nodexlm ./cmd/nodexlm)
cp "$ROOT/nodexlm" "$TMP/release/nodexlm"
(cd "$TMP/release" && tar -czf nodexlm_linux_amd64.tar.gz nodexlm)
(cd "$TMP/release" && sha256sum nodexlm_linux_amd64.tar.gz > SHA256SUMS.txt)
cat > "$TMP/mock-bin/curl" <<'MOCK'
#!/bin/sh
set -eu
while [ "$#" -gt 0 ]; do
  case "$1" in
    -o) out=$2;shift 2;;
    http*|https*) url=$1;shift;;
    *) shift;;
  esac
done
case "$url" in
  */nodexlm_linux_amd64.tar.gz) cp "$MOCK_RELEASE/nodexlm_linux_amd64.tar.gz" "$out";;
  */SHA256SUMS.txt) cp "$MOCK_RELEASE/SHA256SUMS.txt" "$out";;
  *) exit 22;;
esac
MOCK
chmod +x "$TMP/mock-bin/curl"
export MOCK_RELEASE="$TMP/release" HOME="$TMP/home" NODEXLM_INSTALL_DIR="$TMP/home/bin" NODEXLM_CHANNEL=edge PATH="$TMP/mock-bin:$PATH"
sh -n "$ROOT/install.sh"
sh "$ROOT/install.sh" > "$TMP/ok.log" 2>&1
"$TMP/home/bin/nodexlm" version > "$TMP/version.log"
sh "$ROOT/install.sh" >> "$TMP/ok.log" 2>&1
cat > "$TMP/mock-bin/gh" <<'MOCK'
#!/bin/sh
set -eu
[ "$1" = attestation ] && [ "$2" = verify ]
[ "$4" = --repo ] && [ "$5" = rfdetoni/nodexlm ]
[ "$6" = --signer-workflow ] && [ "$7" = rfdetoni/nodexlm/.github/workflows/desktop-binaries.yml ]
[ "$8" = --predicate-type ] && [ "$9" = https://slsa.dev/provenance/v1 ] && [ "${10}" = --deny-self-hosted-runners ]
if [ "$#" = 14 ]; then
  [ "${11}" = --bundle ] && [ -f "${12}" ]
  [ "${13}" = --custom-trusted-root ] && [ "${14}" = "$NODEXLM_ATTESTATION_TRUSTED_ROOT" ]
  printf '%s\n' offline >> "$MOCK_RELEASE/provenance.log"
else
  [ "$#" = 10 ]
  printf '%s\n' checked >> "$MOCK_RELEASE/provenance.log"
fi
exit "${MOCK_PROVENANCE_RESULT:-0}"
MOCK
chmod +x "$TMP/mock-bin/gh"
NODEXLM_CHANNEL=stable sh "$ROOT/install.sh" > "$TMP/stable.log" 2>&1
test "$(cat "$TMP/release/provenance.log")" = checked
before=$(sha256sum "$TMP/home/bin/nodexlm")
if NODEXLM_CHANNEL=stable MOCK_PROVENANCE_RESULT=1 sh "$ROOT/install.sh" > "$TMP/fail.log" 2>&1; then
  echo 'stable installer accepted an invalid attestation' >&2
  exit 1
fi
grep -q 'release provenance verification failed' "$TMP/fail.log"
test "$(sha256sum "$TMP/home/bin/nodexlm")" = "$before"
if NODEXLM_OFFLINE_RELEASE_DIR="$TMP/release" sh "$ROOT/install.sh" > "$TMP/fail.log" 2>&1; then
  echo 'offline installer accepted a release without a trusted root' >&2
  exit 1
fi
grep -q 'pre-trusted root' "$TMP/fail.log"
touch "$TMP/release/nodexlm_linux_amd64.tar.gz.intoto.jsonl" "$TMP/trusted_root.jsonl"
NODEXLM_OFFLINE_RELEASE_DIR="$TMP/release" NODEXLM_ATTESTATION_TRUSTED_ROOT="$TMP/trusted_root.jsonl" \
  sh "$ROOT/install.sh" > "$TMP/offline.log" 2>&1
test "$(tail -1 "$TMP/release/provenance.log")" = offline
# Corrupt the expected hash and assert fail-closed, without overwriting prior install.
printf '%064d  nodexlm_linux_amd64.tar.gz\n' 0 > "$TMP/release/SHA256SUMS.txt"
if sh "$ROOT/install.sh" > "$TMP/fail.log" 2>&1; then
  echo 'installer accepted a mismatched SHA256' >&2
  exit 1
fi
grep -q 'SHA-256 mismatch' "$TMP/fail.log"
"$TMP/home/bin/nodexlm" version >/dev/null
printf '%s\n' 'POSIX installer smoke test: PASS (download, re-install, checksum and provenance rejection)'
