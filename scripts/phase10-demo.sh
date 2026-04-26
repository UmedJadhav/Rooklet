#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
export ROOKLET_PHASE10=1
exec sh "$ROOT/scripts/phase09-demo.sh"
