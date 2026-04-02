#!/usr/bin/env bash
# Fetch only the pinned assembler; no install into a global tool directory.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
case "$(uname -s)-$(uname -m)" in
  Darwin-arm64) platform=macos-arm64; digest=3f654779b436c628db3ca4323c51538815f5fbc887a6d5f3bb1c18d36281e240 ;;
  Linux-x86_64) platform=linux-x64; digest=84895407a6bbb80e918f33b16b2fb2206021c150b6bc9ff6f761263a745ab131 ;;
  *) echo 'Supply WAT2WASM for WABT 1.0.42 on this host; automatic download supports macOS arm64 and Linux x64.' >&2; exit 1 ;;
esac
cache="$root/.cache/wabt-1.0.42-$platform"
if [ ! -x "$cache/wabt-1.0.42/bin/wat2wasm" ]; then
  mkdir -p "$cache"
  curl --fail --location --silent --show-error "https://github.com/WebAssembly/wabt/releases/download/1.0.42/wabt-1.0.42-$platform.tar.gz" -o "$cache/archive.tar.gz"
  actual=$(shasum -a 256 "$cache/archive.tar.gz" | cut -d ' ' -f 1)
  test "$actual" = "$digest" || { echo 'WABT checksum mismatch' >&2; exit 1; }
  tar -xzf "$cache/archive.tar.gz" -C "$cache"
fi
printf '%s\n' "$cache/wabt-1.0.42/bin/wat2wasm"
