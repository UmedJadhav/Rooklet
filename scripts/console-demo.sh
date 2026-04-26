#!/bin/sh
# Scoped lifecycle only. No external base image, privileged container, or backend access.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
umask 077
NAME=rooklet-ui-walkthrough
SOCKET="$ROOT/.cache/console-image/tunnel.sock"
IMAGE=localhost/rooklet-ui-walkthrough:phase14
VM_PORT=4175
if [ "$(uname -s)" = Darwin ]; then VM_PORT=4176; fi
case "${1:-start}" in
 build|start)
  command -v podman >/dev/null
  command -v pnpm >/dev/null || { echo 'Install pinned Node24.19.0 and pnpm11.19.0; see phase14 runbook' >&2; exit 1; }
  pnpm --dir web install --frozen-lockfile
  pnpm --dir web build
  ARCH=$(podman info --format '{{.Host.Arch}}')
  case "$ARCH" in arm64|amd64) ;; aarch64) ARCH=arm64 ;; x86_64) ARCH=amd64 ;; *) echo 'Unsupported container architecture' >&2; exit 1;; esac
  mkdir -p .cache/console-image
  GOOS=linux GOARCH="$ARCH" CGO_ENABLED=0 go build -trimpath -buildvcs=false -o .cache/console-image/console ./cmd/walkthrough
  chmod 755 .cache/console-image/console
  cp infra/console/Containerfile .cache/console-image/Containerfile
  podman build --format docker --pull=never -t "$IMAGE" .cache/console-image
  if [ "${1:-start}" = build ]; then exit 0; fi
  if podman container exists "$NAME"; then echo "Container $NAME already exists; inspect it or run this script stop before starting." >&2; exit 1; fi
  podman run -d --name "$NAME" --label io.rooklet.owner=phase14-console --read-only --cap-drop=ALL --security-opt=no-new-privileges --memory=128m --pids-limit=32 --cpus=1 -p "127.0.0.1:$VM_PORT:4173" "$IMAGE"
  if [ "$(uname -s)" = Darwin ]; then
   # Podman machine forwarding is not assumed; scope a tunnel to this demo.
   port=$(podman machine inspect --format '{{.SSHConfig.Port}}')
   key=$(podman machine inspect --format '{{.SSHConfig.IdentityPath}}')
   user=$(podman machine inspect --format '{{.SSHConfig.RemoteUsername}}')
   ssh -M -S "$SOCKET" -f -N -i "$key" -p "$port" -o IdentitiesOnly=yes -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -L "127.0.0.1:4175:127.0.0.1:$VM_PORT" "$user@127.0.0.1"
  fi
  curl --fail --silent --show-error --max-time 5 http://127.0.0.1:4175/ > /dev/null
  echo 'Walkthrough: http://127.0.0.1:4175 (synthetic, credential-free; no live APIs)'
  ;;
 health) podman healthcheck run "$NAME"; curl --fail --silent --show-error --max-time 5 http://127.0.0.1:4175/ > /dev/null; echo "PASS container and host HTTP health" ;;
 status) podman inspect --format '{{.State.Status}}' "$NAME" ;;
 stop)
  test "$(podman inspect --format '{{index .Config.Labels "io.rooklet.owner"}}' "$NAME")" = phase14-console
  if [ -S "$SOCKET" ]; then ssh -S "$SOCKET" -O exit 127.0.0.1; fi
  podman rm -f "$NAME"
  ;;
 *) echo 'Usage: console-demo.sh [start|build|health|status|stop]' >&2; exit 1 ;;
esac
