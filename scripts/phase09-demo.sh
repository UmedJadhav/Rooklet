#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
export ROOKLET_PHASE09=1
exec sh "$ROOT/scripts/phase07-demo.sh"
