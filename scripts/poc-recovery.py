#!/usr/bin/env python3
"""Exclusive-operator drill: backup stopped PoC, mutate, restore, verify HTTPS."""
import importlib.util
import json
from pathlib import Path
import re
import subprocess
import time

spec = importlib.util.spec_from_file_location("poc_client", Path(__file__).with_name("poc-client.py"))
module = importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


def command(*args):
    return subprocess.check_output(["sh", "scripts/local-poc.sh", *args], text=True)


def client():
    c = module.Client("https://127.0.0.1:18443", Path(".cache/local-poc"))
    for attempt in range(20):
        try:
            c.onboard()
            return c
        except OSError:
            if attempt == 19:
                raise
            time.sleep(0.5)


def main():
    c = client()
    assert not c.probe(1), "pre-backup invocation"
    before = c.call("GET", "/v1/endpoints")
    usage = c.call("GET", "/v1/usage")
    command("stop")
    subprocess.run(["podman", "machine", "ssh", "sudo test ! -e /sys/fs/cgroup/system.slice/rooklet-poc.service"], check=True)
    print("PASS stopped unit has no remaining descendant cgroups", flush=True)
    backup = command("backup")
    match = re.search(r"([0-9]{8}T[0-9]{6}Z)\.tar", backup)
    assert match, "backup ID"
    print("backup_id=" + match[1], flush=True)
    command("start")
    c = client()
    c.call("POST", "/v1/endpoints", {"ID": "after-backup"}, key="recovery-mutation-v1")
    assert any(e["ID"] == "after-backup" for e in c.call("GET", "/v1/endpoints"))
    assert not c.probe(1)
    command("stop")
    start = time.monotonic()
    command("restore", match[1])
    command("start")
    c = client()
    assert c.call("GET", "/v1/endpoints") == before, "restored endpoint snapshot"
    restored = c.call("GET", "/v1/usage")
    for field in ["Admitted", "Terminal", "Metered", "Reserved", "Unknown"]:
        assert restored[field] == usage[field], "restored ledger " + field
    assert not c.probe(1), "restored artifact, release and encrypted-secret binding"
    print(json.dumps({"restore_seconds": round(time.monotonic() - start, 3),
                      "scope": "stopped local VM snapshot; no traffic during backup",
                      "result": "PASS restored ledger, artifact, secret binding and endpoint; post-backup mutation absent"}))


if __name__ == "__main__":
    main()
