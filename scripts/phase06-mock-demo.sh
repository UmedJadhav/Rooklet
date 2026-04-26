#!/bin/sh
# One-command local demo; requires the existing arm64 Podman VM and pinned Go.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
export GOTOOLCHAIN=local
make toolchain
PACKAGE=$(mktemp -d /tmp/rooklet-localmock-build.XXXXXX)
trap 'rm -rf "$PACKAGE"' EXIT
mkdir -p "$PACKAGE/bin" "$PACKAGE/artifacts"
{ git rev-parse HEAD; go version; git status --short -- cmd internal scripts labs; } > "$PACKAGE/source.txt"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$PACKAGE/bin/" ./cmd/controlplane ./cmd/blobstore ./cmd/identityadmin ./cmd/executor ./cmd/validator ./cmd/localdemo ./cmd/gateway ./cmd/worker ./cmd/rooklet
if [ "${ROOKLET_PHASE11:-0}" = "1" ]; then
 mkdir -p "$PACKAGE/legacy"
 git archive 8299981fb274edd48918b9037c61d287b8b98223 cmd internal abi sdk go.mod go.sum | tar -C "$PACKAGE/legacy" -xf -
 (cd "$PACKAGE/legacy" && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$PACKAGE/bin/legacy-gateway" ./cmd/gateway)
 echo 'legacy_gateway_source=8299981fb274edd48918b9037c61d287b8b98223' >> "$PACKAGE/source.txt"
fi
GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$PACKAGE/artifacts/hostile.wasm" ./labs/fixtures/hostile
shasum -a 256 "$PACKAGE/bin/"* "$PACKAGE/artifacts/hostile.wasm" >> "$PACKAGE/source.txt"
if [ "${ROOKLET_PHASE09:-0}" = "1" ]; then
 GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$PACKAGE/artifacts/model.wasm" ./labs/fixtures/model
 cp models/sensor-v1/bundle.json "$PACKAGE/artifacts/bundle.json"
 shasum -a 256 "$PACKAGE/artifacts/model.wasm" "$PACKAGE/artifacts/bundle.json" >> "$PACKAGE/source.txt"
fi
COPYFILE_DISABLE=1 tar -C "$PACKAGE" -cf "$PACKAGE/package.tar" bin artifacts source.txt
PHASE07=${ROOKLET_PHASE07:-0}
PHASE09=${ROOKLET_PHASE09:-0}
PHASE10=${ROOKLET_PHASE10:-0}
PHASE11=${ROOKLET_PHASE11:-0}
PHASE12=${ROOKLET_PHASE12:-0}
REMOTE=/tmp/rooklet-localmock-$(date +%s)-$$
podman machine ssh "mkdir '$REMOTE'; chmod 755 '$REMOTE'; tar -C '$REMOTE' -xf -" < "$PACKAGE/package.tar"
podman machine ssh "sudo sh -s '$REMOTE' '$PHASE07' '$PHASE09' '$PHASE10' '$PHASE11' '$PHASE12'" <<'LINUX'
set -eu
ROOT=$1
export ROOKLET_PHASE07=$2
export ROOKLET_PHASE09=$3
export ROOKLET_PHASE10=$4
export ROOKLET_PHASE11=$5
export ROOKLET_PHASE12=$6
case "$ROOT" in /tmp/rooklet-localmock-*) ;; *) exit 1;; esac
CGROUP=/sys/fs/cgroup/rooklet-localmock-$$
cleanup() {
 cleanup_status=0
 if [ -d "$CGROUP" ]; then
  echo 1 > "$CGROUP/cgroup.kill" || cleanup_status=1
  n=0
  while grep -q 'populated 1' "$CGROUP/cgroup.events" && [ "$n" -lt 50 ]; do sleep 0.1; n=$((n+1)); done
  find "$CGROUP" -mindepth 1 -depth -type d -exec rmdir {} + || cleanup_status=1
  rmdir "$CGROUP" || cleanup_status=1
 fi
 # Always attempt sensitive-state removal, even if cgroup cleanup failed.
 rm -rf "$ROOT" || cleanup_status=1
 test ! -e "$ROOT" || cleanup_status=1
 test ! -e "$CGROUP" || cleanup_status=1
 return "$cleanup_status"
}
on_exit() {
 original_status=$?
 trap - EXIT
 if [ "$ROOKLET_PHASE09" = "1" ] && [ -d "$CGROUP" ]; then
  echo PHASE09_ROOT_CGROUP_COUNTERS_BEFORE_CLEANUP
  cat "$CGROUP/memory.peak" "$CGROUP/memory.events" "$CGROUP/cpu.stat" || true
 fi
 if cleanup; then
  echo 'PASS cleanup verified: dedicated VM processes, cgroups, state, keys and credentials removed'
 else
  echo 'FAIL cleanup: inspect dedicated demo resources' >&2
  if [ "$original_status" -eq 0 ]; then original_status=1; fi
 fi
 exit "$original_status"
}
trap on_exit EXIT
chown root:root "$ROOT" # Exact run directory; protects private executor-root ancestors.
cat "$ROOT/source.txt"
if [ "$ROOKLET_PHASE09" = "1" ]; then
 uname -a
 lscpu
 cat /proc/meminfo
fi
test "$(uname -m)" = aarch64
mkdir "$CGROUP"
echo '+cpu +memory +pids' > "$CGROUP/cgroup.subtree_control"
mkdir "$CGROUP/region-0" "$CGROUP/region-1"
echo '+cpu +memory +pids' > "$CGROUP/region-0/cgroup.subtree_control"
echo '+cpu +memory +pids' > "$CGROUP/region-1/cgroup.subtree_control"
mkdir "$CGROUP/services" "$CGROUP/executor" "$CGROUP/validator" "$CGROUP/worker-a" "$CGROUP/worker-b"
echo 1073741824 > "$CGROUP/services/memory.max"
echo 0 > "$CGROUP/services/memory.swap.max"
echo 128 > "$CGROUP/services/pids.max"
echo '+cpu +memory +pids' > "$CGROUP/executor/cgroup.subtree_control"
echo '+cpu +memory +pids' > "$CGROUP/validator/cgroup.subtree_control"
echo '+cpu +memory +pids' > "$CGROUP/worker-a/cgroup.subtree_control"
echo '+cpu +memory +pids' > "$CGROUP/worker-b/cgroup.subtree_control"
# The trusted supervisor needs root only inside this existing VM to create
# namespaces/cgroups and drop helper credentials. Blobstore drops to UID65534.
sh -c 'echo $$ > "$1/services/cgroup.procs"; exec "$2/bin/localdemo" "$2" "$1"' sh "$CGROUP" "$ROOT"
if [ "$ROOKLET_PHASE09" = "1" ]; then
 echo PHASE09_SERVICE_MEMORY_PEAK_AND_EVENTS
 cat "$CGROUP/services/memory.peak" "$CGROUP/services/memory.events"
fi
LINUX
