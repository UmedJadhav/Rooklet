#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")"
assembler=${WAT2WASM:-wat2wasm}
test "$("$assembler" --version)" = 1.0.42
for source in testdata/*.wat; do "$assembler" "$source" -o "${source%.wat}.wasm"; done
shasum -a 256 testdata/*.wasm
