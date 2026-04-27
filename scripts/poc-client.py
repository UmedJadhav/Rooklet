#!/usr/bin/env python3
"""Bounded, verified-HTTPS seed/probe for the private local PoC (no extra deps)."""
import argparse
import hashlib
import json
from pathlib import Path
import ssl
import sys
import time
import urllib.error
import urllib.request
import uuid


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


class Client:
    def __init__(self, base, private):
        if base != "https://127.0.0.1:18443":
            raise ValueError("this demo client accepts only its fixed loopback origin")
        if not ssl.HAS_TLSv1_3:
            raise RuntimeError("TLS 1.3 required; use /opt/homebrew/bin/python3 on this Mac")
        self.base = base
        self.owner = (private / "owner.token").read_text().strip()
        self.scope = {"Tenant": "", "Project": "default"}
        self.opener = urllib.request.build_opener(NoRedirect(), urllib.request.HTTPSHandler(
            context=ssl.create_default_context(cafile=str(private / "ca.pem"))))

    def call(self, method, path, body=None, token=None, key=None):
        raw = body if isinstance(body, bytes) else (json.dumps(body).encode() if body is not None else None)
        req = urllib.request.Request(self.base + path, data=raw, method=method, headers={
            "Authorization": "Bearer " + (token or self.owner),
            "X-Tenant-ID": self.scope["Tenant"], "X-Project-ID": self.scope["Project"],
            "Content-Type": "application/json", "Idempotency-Key": key or str(uuid.uuid4())})
        with self.opener.open(req, timeout=40) as response:
            if response.headers.get("X-Rooklet-Mode") != "local-mock":
                raise RuntimeError("expected explicitly labeled mock mode")
            data = response.read(2 * 1024 * 1024 + 1)
            if len(data) > 2 * 1024 * 1024:
                raise RuntimeError("oversized API response")
            return json.loads(data)

    def onboard(self):
        self.scope = self.call("POST", "/v1/onboard", {}, key="poc-onboard-v1")

    def seed(self, fixture):
        self.onboard()
        data = fixture.read_bytes()
        digest = hashlib.sha256(data).hexdigest()
        endpoints = self.call("GET", "/v1/endpoints")
        active = next((e for e in endpoints if e["ID"] == "hello"), {})
        if active.get("Generation", 0):
            artifact = self.call("GET", "/v1/artifacts/code-v1")
            if artifact["Digest"] != digest:
                raise RuntimeError("seed fixture changed; reset or create new version IDs")
            print(json.dumps({"seed": "already-ready", "scope": self.scope, "fixture_sha256": digest}))
            return
        self.call("POST", "/v1/endpoints", {"ID": "hello"}, key="poc-endpoint-v1")
        self.call("POST", "/v1/versions", {"ID": "config-v1", "Kind": "config", "Value": "{}"}, key="poc-config-v1")
        self.call("POST", "/v1/secrets", {"ID": "secret-v1", "Name": "SECRET_DEMO", "Value": "simulated-secret-only"}, key="poc-secret-v1")
        self.call("POST", "/v1/artifacts", {"ID": "code-v1", "Kind": "code", "Digest": digest, "Size": len(data)}, key="poc-artifact-v1")
        # A successful previous seed must retain the same fixture digest. Mutation
        # keys deliberately refuse replacement bytes; reset or choose new IDs.
        endpoints = self.call("GET", "/v1/endpoints")
        active = next((e for e in endpoints if e["ID"] == "hello"), {})
        if not active.get("Generation", 0):
            self.call("PUT", "/v1/artifacts/code-v1/bytes", data, key="poc-bytes-v1")
            self.call("POST", "/v1/artifacts/code-v1/finalize", {}, key="poc-finalize-v1")
            self.call("POST", "/v1/releases", {"ID": "release-v1", "Endpoint": "hello", "Artifact": "code-v1", "Config": "config-v1", "ABI": "function-abi-v1", "Secrets": ["secret-v1"]}, key="poc-release-v1")
            self.call("PUT", "/v1/endpoints/hello/active", {"Release": "release-v1", "Expected": 0}, key="poc-publish-v1")
        print(json.dumps({"seed": "ready", "scope": self.scope, "fixture_sha256": digest}))

    def probe(self, count):
        self.onboard()
        token = self.call("POST", "/v1/tokens", {"Purpose": "invocation", "Resource": "hello", "Seconds": 300})["token"]
        failed = 0
        for _ in range(count):
            start = time.monotonic()
            good, outcome = False, "transport"
            try:
                result = self.call("POST", "/v1/invoke/hello", {"Method": "GET", "EscapedPath": "/empty"}, token=token)
                good = result.get("Status") == 200 and not result.get("Body")
                outcome = "good" if good else "unexpected_guest_response"
            except urllib.error.HTTPError as error:
                outcome = "http_" + str(error.code)
            except (OSError, ValueError):
                pass
            failed += not good
            print(json.dumps({"time": int(time.time()), "good": good, "outcome": outcome,
                              "client_ms": round((time.monotonic() - start) * 1000, 3)}), flush=True)
        return bool(failed)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("action", choices=["seed", "probe", "inspect"])
    p.add_argument("--private", type=Path, default=Path(".cache/local-poc"))
    p.add_argument("--fixture", type=Path, default=Path("artifacts/function.wasm"))
    p.add_argument("--count", type=int, default=1)
    a = p.parse_args()
    if not 1 <= a.count <= 100:
        p.error("count must be 1..100")
    c = Client("https://127.0.0.1:18443", a.private)
    if a.action == "seed":
        c.seed(a.fixture)
    elif a.action == "probe":
        return c.probe(a.count)
    else:
        c.onboard()
        print(json.dumps({path: c.call("GET", path) for path in
                          ["/v1/status", "/v1/endpoints", "/v1/usage", "/v1/billing", "/v1/export"]}))


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Exception as error:
        # Neither credentials nor server response bodies belong in diagnostics.
        print("PoC request failed: " + (str(error) if isinstance(error, RuntimeError) else type(error).__name__), file=sys.stderr)
        sys.exit(1)
