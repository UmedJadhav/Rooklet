#!/bin/sh
# Fixed names deliberately scope every mutation to this environment.
set -eu
umask 077
BASE=/var/lib/rooklet-poc
UNIT=rooklet-poc.service
owned() { test "$(cat "$BASE/.rooklet-owned" 2>/dev/null)" = 'rooklet-poc-v1'; }
stopped() { if systemctl is-active --quiet "$UNIT"; then echo 'stop first' >&2; exit 1; fi; }
case "${1:-}" in
init)
 if test -e "$BASE"; then owned; test -f "$BASE/state/private.env"; exit 0; fi
 mkdir -m 755 "$BASE"
 echo rooklet-poc-v1 > "$BASE/.rooklet-owned"
 mkdir -m 700 "$BASE/state" "$BASE/backups"
 mkdir -m 755 "$BASE/objects"
 chown 65534:65534 "$BASE/objects"
 owner=$(openssl rand -hex 32)
 blob=$(openssl rand -hex 32)
 key=$(openssl rand -hex 32)
 operator=$(openssl rand -hex 32)
 printf "ROOKLET_BLOB_TOKEN='%s'\nROOKLET_MOCK_KEY='%s'\nROOKLET_MOCK_IDENTITIES='{\"%s\":\"poc-owner\"}'\nROOKLET_OPERATOR_TOKEN='%s'\n" "$blob" "$key" "$owner" "$operator" > "$BASE/state/private.env"
 printf '%s\n' "$owner" > "$BASE/state/owner.token"
 openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj '/CN=Rooklet private PoC' -addext 'subjectAltName=IP:127.0.0.1,DNS:localhost' -addext 'basicConstraints=critical,CA:TRUE' -keyout "$BASE/state/tls.key" -out "$BASE/state/ca.pem" 2>/dev/null
 ;;
start) owned; systemctl start "$UNIT";;
stop) owned; systemctl stop "$UNIT";;
status) owned; systemctl status "$UNIT" --no-pager;;
logs) owned; journalctl -u "$UNIT" -n 80 --no-pager;;
backup)
 owned; stopped
 id=$(date -u +%Y%m%dT%H%M%SZ)
 test ! -e "$BASE/backups/$id.tar"
 tar -C "$BASE" --exclude=state/executor-roots -cf "$BASE/backups/$id.tar" state objects
 sha256sum "$BASE/backups/$id.tar"
 ;;
restore)
 owned; stopped
 id=${2:-}
 case "$id" in ????????T??????Z) ;; *) echo 'expected backup ID YYYYMMDDTHHMMSSZ' >&2; exit 1;; esac
 case "$id" in *[!0-9TZ]*) exit 1;; esac
 test -f "$BASE/backups/$id.tar"
 # Only operator-created archives in this root-private directory are accepted.
 test ! -e "$BASE/before-restore"
 mkdir "$BASE/before-restore"
 mv "$BASE/state" "$BASE/objects" "$BASE/before-restore/"
 tar -C "$BASE" -xf "$BASE/backups/$id.tar"
 echo 'restored; previous data retained in before-restore (one restore per reset)'
 ;;
reset)
 owned; stopped
 test "${2:-}" = '--confirm-delete-poc'
 rm -rf "$BASE"
 ;;
*) echo 'init|start|stop|status|logs|backup|restore ID|reset --confirm-delete-poc' >&2; exit 2;;
esac
