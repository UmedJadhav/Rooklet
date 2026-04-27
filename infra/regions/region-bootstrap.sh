#!/bin/sh
# Baked into an operator-reviewed arm64 AMI with AWS CLI, Python3 and systemd.
# Runtime/config provisioning requires an actual external deployment review.
set -eu
umask 077
role=$1
secret=$2
region=$3
case "$role" in gateway) binary=gateway;; worker-a|worker-b) binary=worker;; *) exit 1;; esac
mkdir -p /run/rooklet /var/lib/rooklet
aws secretsmanager get-secret-value --region "$region" --secret-id "$secret" --query SecretString --output text > /run/rooklet/material.json
python3 - "$binary" <<'PY'
import json, pathlib, sys
root=pathlib.Path('/run/rooklet')
material=json.loads((root/'material.json').read_text())
# Secrets and paths are configured by the operator, never guest content.
for name in ('tls.crt','tls.key','ca.crt'):
    (root/name).write_text(material[name])
config=material['config']
assert config['Cert']=='/run/rooklet/tls.crt' and config['Key']=='/run/rooklet/tls.key' and config['CA']=='/run/rooklet/ca.crt'
assert config['SnapshotURL'].startswith('https://') and config['Region']
assert config['Listen'].endswith(':443' if sys.argv[1]=='gateway' else ':8443')
(root/'config.json').write_text(json.dumps(config))
token=material['invocation_token']
assert len(token)>=32 and all(c.isalnum() or c in '_-' for c in token)
(root/'runtime.env').write_text('ROOKLET_INVOCATION_TOKEN='+token+'\n')
(root/'material.json').unlink()
PY
if [ "$binary" = worker ]; then
 mkdir -p /sys/fs/cgroup/rooklet
 echo '+cpu +memory +pids' > /sys/fs/cgroup/rooklet/cgroup.subtree_control
fi
# The reviewed AMI must unpack runtime.tar and verify its per-file manifest at
# image build time. Startup checks its immutable tar digest in CloudFormation.
cat > /run/systemd/system/rooklet.service <<UNIT
[Unit]
Description=Rooklet regional $binary
After=network-online.target
[Service]
EnvironmentFile=/run/rooklet/runtime.env
ExecStart=/opt/rooklet/bin/$binary -cluster-config /run/rooklet/config.json
Restart=on-failure
RestartSec=5
TimeoutStopSec=10
KillMode=control-group
LimitNOFILE=4096
MemoryMax=2G
TasksMax=256
[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl start rooklet
