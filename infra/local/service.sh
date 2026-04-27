#!/bin/sh
# Runs only inside the dedicated systemd unit. systemd owns descendant cleanup.
set -eu
BASE=/var/lib/rooklet-poc
CGROUP=/sys/fs/cgroup$(awk -F: '$1 == "0" {print $3}' /proc/self/cgroup)
case "$CGROUP" in */rooklet-poc.service) ;; *) echo 'dedicated systemd unit required' >&2; exit 1;; esac
mkdir -p "$CGROUP/services" "$CGROUP/executor" "$CGROUP/validator"
echo $$ > "$CGROUP/services/cgroup.procs"
echo '+cpu +memory +pids' > "$CGROUP/cgroup.subtree_control"
echo '+cpu +memory +pids' > "$CGROUP/executor/cgroup.subtree_control"
echo '+cpu +memory +pids' > "$CGROUP/validator/cgroup.subtree_control"
set -a
. "$BASE/state/private.env"
set +a
/opt/rooklet-poc/bin/blobstore -dir "$BASE/objects" -listen 127.0.0.1:18444 &
blob=$!
/opt/rooklet-poc/bin/controlplane -local-mock -db "$BASE/state/meta.db" -routes "$BASE/state/routes.db" -identity-db "$BASE/state/identity.db" -listen 127.0.0.1:18443 -objects http://127.0.0.1:18444 -validator /opt/rooklet-poc/bin/validator -cgroup "$CGROUP/validator" -executor /opt/rooklet-poc/bin/executor -executor-cgroup "$CGROUP/executor" -executor-root "$BASE/state/executor-roots" -tls-cert "$BASE/state/ca.pem" -tls-key "$BASE/state/tls.key" -worker-ca "$BASE/state/ca.pem" &
control=$!
trap 'kill "$control" "$blob" 2>/dev/null || true; wait || true' EXIT
trap 'exit 0' TERM INT
# Fail the unit if either child dies; systemd stops all remaining descendants.
while kill -0 "$control" 2>/dev/null && kill -0 "$blob" 2>/dev/null; do sleep 1 & wait $! || true; done
exit 1
