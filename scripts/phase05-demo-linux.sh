#!/bin/sh
# Execute prebuilt Linux binaries, isolated validator, and source-built fixture.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
RUN=$(mktemp -d /tmp/rooklet-phase05-demo.XXXXXX)
CGROUP=/sys/fs/cgroup/rooklet-phase05-demo-$$
mkdir "$CGROUP"
echo '+memory +pids +cpu' > "$CGROUP/cgroup.subtree_control"
export ROOKLET_BLOB_TOKEN=local-demo-blob-token-0000000000000000
export ROOKLET_CONTROL_TOKEN=local-demo-control-token-00000000000
blob_pid=''
control_pid=''
cleanup() {
 exit_code=$?
 set +e
 if [ -n "$control_pid" ]; then
  shutdown_start=$(date +%s%N)
  kill "$control_pid" 2>/dev/null
  attempts=0
  while kill -0 "$control_pid" 2>/dev/null && [ "$attempts" -lt 50 ]; do sleep 0.1; attempts=$((attempts+1)); done
  if kill -0 "$control_pid" 2>/dev/null; then kill -KILL "$control_pid"; exit_code=1; fi
  wait "$control_pid"
  control_status=$?
  elapsed_ms=$((($(date +%s%N)-shutdown_start)/1000000))
  echo "control_exit=$control_status cleanup_elapsed_ms=$elapsed_ms"
  if [ "$control_status" -ne 0 ]; then exit_code=1; fi
 fi
 if [ -n "$blob_pid" ]; then kill "$blob_pid" 2>/dev/null; wait "$blob_pid" 2>/dev/null; fi
 scopes=$(find "$CGROUP" -mindepth 1 -maxdepth 1 -type d | wc -l)
 echo "remaining_validator_scopes=$scopes"
 if [ "$scopes" -ne 0 ]; then exit_code=1; fi
 echo 1 > "$CGROUP/cgroup.kill"
 rmdir "$CGROUP" || exit_code=1
 echo "Demo state/logs retained in $RUN" >&2
 exit "$exit_code"
}
trap cleanup EXIT INT TERM
"$ROOT/bin/blobstore" -dir "$RUN/objects" -listen 127.0.0.1:18091 >"$RUN/blob.log" 2>&1 &
blob_pid=$!
"$ROOT/bin/controlplane" -development -db "$RUN/meta.db" -routes "$RUN/routes.db" -listen 127.0.0.1:18090 -objects http://127.0.0.1:18091 -validator "$ROOT/bin/validator" -cgroup "$CGROUP" >"$RUN/control.log" 2>&1 &
control_pid=$!
if ! "$ROOT/bin/control-demo" -url http://127.0.0.1:18090 -wasm "$ROOT/artifacts/function.wasm" -routes "$RUN/routes.db" -shutdown-pid "$control_pid" -cgroup "$CGROUP"; then cat "$RUN/control.log" >&2; exit 1; fi
