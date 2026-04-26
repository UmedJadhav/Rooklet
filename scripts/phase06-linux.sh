#!/bin/sh
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
PACKAGE=$(mktemp -d /tmp/rooklet-phase06-build.XXXXXX)
mkdir -p "$PACKAGE/bin" "$PACKAGE/artifacts"
{ git rev-parse HEAD; go version; git status --short -- cmd internal scripts go.mod go.sum; } > "$PACKAGE/source.txt"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$PACKAGE/bin/executor" ./cmd/executor
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o "$PACKAGE/bin/executor.test" ./internal/executor
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$PACKAGE/bin/validator" ./cmd/validator
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o "$PACKAGE/bin/control.test" ./internal/control
cp artifacts/function.wasm "$PACKAGE/artifacts/"
GOOS=wasip1 GOARCH=wasm go build -trimpath -o "$PACKAGE/artifacts/hostile.wasm" ./labs/fixtures/hostile
cp internal/engine/testdata/unknown-import.wasm "$PACKAGE/artifacts/forbidden.wasm"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o "$PACKAGE/bin/sandbox.test" ./internal/sandbox
shasum -a 256 "$PACKAGE/bin/executor" "$PACKAGE/artifacts/hostile.wasm" >> "$PACKAGE/source.txt"
COPYFILE_DISABLE=1 tar -C "$PACKAGE" -cf "$PACKAGE/package.tar" bin artifacts source.txt
REMOTE=/tmp/rooklet-phase06-$(date +%s)-$$
podman machine ssh "mkdir -p '$REMOTE'; tar -C '$REMOTE' -xf -" < "$PACKAGE/package.tar"
podman machine ssh "sudo sh -s '$REMOTE' '${ROOKLET_PHASE06_TEST_FILTER:-.}'" <<'LINUX'
set -eu
ROOT=$1
FILTER=$2
cat "$ROOT/source.txt"
uname -a
uptime
free -m
ps -eo pid,comm,pcpu,pmem --sort=-pcpu | head -12
vmstat 1 > "$ROOT/vmstat.log" &
SAMPLER=$!
CGROUP=/sys/fs/cgroup/rooklet-phase06-tests-$$
mkdir "$CGROUP"
echo '+memory +pids +cpu' > "$CGROUP/cgroup.subtree_control"
trap 'kill "$SAMPLER" 2>/dev/null || true; echo 1 > "$CGROUP/cgroup.kill"; rmdir "$CGROUP"; cat "$ROOT/vmstat.log"' EXIT
ROOKLET_TEST_CGROUP="$CGROUP" ROOKLET_TEST_EXECUTOR="$ROOT/bin/executor" ROOKLET_TEST_WASM="$ROOT/artifacts/function.wasm" "$ROOT/bin/executor.test" -test.v -test.run "$FILTER"
"$ROOT/bin/sandbox.test" -test.v
ROOKLET_TEST_CGROUP="$CGROUP" ROOKLET_TEST_EXECUTOR="$ROOT/bin/executor" ROOKLET_TEST_VALIDATOR="$ROOT/bin/validator" ROOKLET_TEST_WASM="$ROOT/artifacts/function.wasm" "$ROOT/bin/control.test" -test.v -test.run TestRealTenantRuntime
LINUX
