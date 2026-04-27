#!/bin/sh
# Existing authenticated SSH masters only; never accepts or stores a password.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
exec python3 scripts/remote/regional-hosts.py "$@"
