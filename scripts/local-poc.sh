#!/bin/sh
# Persistent self-hosted PoC on the existing Podman Linux VM, no image pulls.
set -eu
ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"
ACTION=${1:-help}
case "$ACTION" in
install)
 make toolchain
 arch=$(podman machine ssh uname -m | tr -d '\r')
 case "$arch" in aarch64) target=arm64;; x86_64) target=amd64;; *) exit 1;; esac
 package=$(mktemp -d /tmp/rooklet-poc-build.XXXXXX)
 trap 'rm -rf "$package"' EXIT
 mkdir "$package/bin"
 GOTOOLCHAIN=local GOOS=linux GOARCH=$target CGO_ENABLED=0 go build -trimpath -buildvcs=false -o "$package/bin/" ./cmd/controlplane ./cmd/blobstore ./cmd/identityadmin ./cmd/executor ./cmd/validator ./cmd/rooklet
 cp infra/local/* "$package/"
 { git rev-parse HEAD; git status --short; go version; shasum -a 256 "$package/bin/"*; } > "$package/source.txt"
 # Refuse replacement while running. Never touch another service or container.
 podman machine ssh 'sudo sh -c '\''! systemctl is-active --quiet rooklet-poc.service && { test ! -e /opt/rooklet-poc || test -f /opt/rooklet-poc/rooklet-poc.service; } && mkdir -p /opt/rooklet-poc'\'''
 COPYFILE_DISABLE=1 tar -C "$package" -cf - . | podman machine ssh 'sudo tar -C /opt/rooklet-poc -xf -'
 podman machine ssh 'sudo chmod 755 /opt/rooklet-poc/*.sh; sudo cp /opt/rooklet-poc/rooklet-poc.service /etc/systemd/system/rooklet-poc.service; sudo systemctl daemon-reload; sudo sh /opt/rooklet-poc/manage.sh init'
 ;;
start|stop|status|logs|backup)
 podman machine ssh "sudo sh /opt/rooklet-poc/manage.sh $ACTION"
 ;;
restore)
 id=${2:-}; case "$id" in *[!0-9TZ]*|'') echo 'invalid backup ID' >&2; exit 2;; esac
 podman machine ssh "sudo sh /opt/rooklet-poc/manage.sh restore $id"
 ;;
reset)
 test "${2:-}" = '--confirm-delete-poc'
 podman machine ssh 'sudo sh /opt/rooklet-poc/manage.sh reset --confirm-delete-poc'
 ;;
access)
 # Export only the public CA and mock-owner credential, never encryption keys.
 umask 077
 mkdir -p .cache/local-poc
 podman machine ssh 'sudo cat /var/lib/rooklet-poc/state/ca.pem' > .cache/local-poc/ca.pem
 podman machine ssh 'sudo cat /var/lib/rooklet-poc/state/owner.token' > .cache/local-poc/owner.token
 echo 'Private files: .cache/local-poc/{ca.pem,owner.token}. URL: https://127.0.0.1:18443 (run tunnel).'
 ;;
tunnel)
 # Use Podman-managed SSH identity; forwarding is loopback-only and foreground.
 port=$(podman machine inspect --format '{{.SSHConfig.Port}}')
 key=$(podman machine inspect --format '{{.SSHConfig.IdentityPath}}')
 user=$(podman machine inspect --format '{{.SSHConfig.RemoteUsername}}')
 exec ssh -i "$key" -p "$port" -o IdentitiesOnly=yes -o ExitOnForwardFailure=yes -o ServerAliveInterval=15 -N -L 127.0.0.1:18443:127.0.0.1:18443 "$user@127.0.0.1"
 ;;
*) echo 'usage: sh scripts/local-poc.sh install|start|stop|status|logs|access|tunnel|backup|restore ID|reset --confirm-delete-poc';;
esac
