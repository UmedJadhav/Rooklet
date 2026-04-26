#!/bin/sh
# Reuse the actual-command Phase 6 journey in its dedicated existing VM resources.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
export ROOKLET_PHASE07=1
exec sh "$ROOT/scripts/phase06-mock-demo.sh"
