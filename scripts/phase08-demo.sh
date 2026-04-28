#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
# Actual production command journey, including inherited security and quotas.
sh "$ROOT/scripts/phase07-demo.sh"
# Separate trusted-fixture measurement lab, with the same executor isolation.
exec python3 "$ROOT/scripts/phase08-benchmark.py" "$@"
