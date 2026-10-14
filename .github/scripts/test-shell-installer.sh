#!/usr/bin/env bash
set -Eeuo pipefail
repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
fixture="$(mktemp -d "${TMPDIR:-/tmp}/orchcli-shell-test.XXXXXX")"
trap 'rm -rf -- "$fixture"' EXIT
mkdir -p "$fixture/bin" "$fixture/install" "$fixture/tmp"
export FIXTURE_ROOT="$fixture"
cat >"$fixture/binary" <<'BINARY'
#!/bin/sh
printf '%s\n' 'OrchCLI 9.9.9 (controlled installer fixture)'
BINARY
# A valid release binary exceeds the installer minimum size.
for _ in $(seq 1 80); do printf '%s\n' '# deterministic fixture padding' >>"$fixture/binary"; done
digest="$(sha256sum "$fixture/binary" | awk '{print $1}')"
cat >"$fixture/bin/curl" <<'CURL'
#!/usr/bin/env bash
set -eu
if [[ "${1:-}" == --version ]]; then echo 'curl 8.14.1 (controlled transport fixture)'; exit 0; fi
output=''; limit=''; url=''
while [[ $# -gt 0 ]]; do
  case "$1" in
    --output) output="$2"; shift 2;;
    --max-filesize) limit="$2"; shift 2;;
    --proto|--proto-redir|--max-redirs|--connect-timeout|--max-time|--retry|--retry-max-time) shift 2;;
    -fsSL) shift;;
    *) url="$1"; shift;;
  esac
done
[[ "$url" == https://github.com/KubeOrch/cli/releases/download/v9.9.9/* ]] || exit 81
if [[ "$url" == */checksums.txt ]]; then
  [[ "$limit" == 1048576 ]] || exit 82
  cp "$FIXTURE_ROOT/checksums.txt" "$output"
else
  [[ "$limit" == 134217728 ]] || exit 83
  [[ "${FIXTURE_MODE:-valid}" != network-failure ]] || exit 84
  cp "$FIXTURE_ROOT/binary" "$output"
  [[ "${FIXTURE_MODE:-valid}" != corrupt ]] || printf 'corrupted' >>"$output"
fi
CURL
chmod 755 "$fixture/bin/curl"
case "$(uname -m)" in x86_64|amd64) arch=amd64;; arm64|aarch64) arch=arm64;; *) exit 2;; esac
case "$(uname -s)" in MINGW*|MSYS*|CYGWIN*) binary='orchcli.exe'; asset="orchcli_windows_${arch}.exe";; Darwin) binary=orchcli; asset="orchcli_darwin_${arch}";; *) binary=orchcli; asset="orchcli_linux_${arch}";; esac
export PATH="$fixture/bin:$PATH" ORCHCLI_VERSION=9.9.9 ORCHCLI_INSTALL_DIR="$fixture/install" ORCHCLI_NO_SUDO=1 TMPDIR="$fixture/tmp"
printf '%s  %s\n' "$digest" "$asset" >"$fixture/checksums.txt"
sh "$repo_root/install.sh" >"$fixture/positive.log"
"$fixture/install/$binary" --version | grep -F 'OrchCLI 9.9.9' >/dev/null
before="$(sha256sum "$fixture/install/$binary" | awk '{print $1}')"
for mode in corrupt duplicate malformed unsafe-name network-failure; do
  export FIXTURE_MODE="$mode"
  printf '%s  %s\n' "$digest" "$asset" >"$fixture/checksums.txt"
  case "$mode" in
    duplicate) printf '%s  %s\n' "$digest" "$asset" >>"$fixture/checksums.txt";;
    malformed) printf 'bad-hash  %s\n' "$asset" >"$fixture/checksums.txt";;
    unsafe-name) printf '%s  ../%s\n' "$digest" "$asset" >"$fixture/checksums.txt";;
  esac
  if sh "$repo_root/install.sh" >"$fixture/negative.log" 2>&1; then echo "Installer accepted $mode" >&2; exit 1; fi
  [[ "$(sha256sum "$fixture/install/$binary" | awk '{print $1}')" == "$before" ]]
done
if ORCHCLI_VERSION='../invalid' sh "$repo_root/install.sh" >"$fixture/negative.log" 2>&1; then exit 1; fi
[[ -z "$(find "$fixture/tmp" -mindepth 1 -print -quit)" ]]
echo 'Shell installer controlled-download positive and corruption/duplicate/malformed/path/network/version negative checks passed.'
