#!/bin/sh
# Reproduce Linux evidence in an existing local Podman VM; no downloads/cloud.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
PODMAN=${PODMAN:-podman}
PACKAGE=$(mktemp -d /tmp/rooklet-phase05-build.XXXXXX)
mkdir -p "$PACKAGE/bin" "$PACKAGE/artifacts" "$PACKAGE/scripts" "$PACKAGE/internal/control/migrations"
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$PACKAGE/bin/" ./cmd/blobstore ./cmd/controlplane ./cmd/validator
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -o "$PACKAGE/bin/control-demo" ./labs/control
for name in validator control blob; do GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go test -c -o "$PACKAGE/bin/$name.test" "./internal/$name"; done
cp artifacts/function.wasm "$PACKAGE/artifacts/"
cp scripts/phase05-demo-linux.sh "$PACKAGE/scripts/"
cp internal/control/migrations/*.sql "$PACKAGE/internal/control/migrations/"
COPYFILE_DISABLE=1 tar -C "$PACKAGE" -cf "$PACKAGE/package.tar" bin artifacts scripts internal
REMOTE=/tmp/rooklet-phase05-$(date +%s)-$$
"$PODMAN" machine ssh "mkdir -p '$REMOTE'; tar -C '$REMOTE' -xf -" < "$PACKAGE/package.tar"
"$PODMAN" machine ssh "sudo sh -s '$REMOTE'" <<'LINUX'
set -eu
ROOT=$1
uname -a
cat /sys/fs/cgroup/cgroup.controllers
CGROUP=/sys/fs/cgroup/rooklet-phase05-tests-$$
mkdir "$CGROUP"
echo '+memory +pids +cpu' > "$CGROUP/cgroup.subtree_control"
trap 'echo 1 > "$CGROUP/cgroup.kill"; rmdir "$CGROUP"' EXIT
ROOKLET_TEST_CGROUP="$CGROUP" ROOKLET_TEST_VALIDATOR="$ROOT/bin/validator" ROOKLET_TEST_WASM="$ROOT/artifacts/function.wasm" "$ROOT/bin/validator.test" -test.v
(cd "$ROOT/internal/control" && "$ROOT/bin/control.test" -test.v)
"$ROOT/bin/blob.test" -test.v
sh "$ROOT/scripts/phase05-demo-linux.sh"
LINUX
