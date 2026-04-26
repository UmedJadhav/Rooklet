#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
export ROOKLET_PHASE12=1
exec sh "$ROOT/scripts/phase11-demo.sh"
