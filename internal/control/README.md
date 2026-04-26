# Durable control plane

`Store` owns transactional SQLite metadata; `Service` joins metadata to a private
HTTP `blob.Client` and a `validator.Process`. `Routes` is an independently durable,
generation-fenced consumer. Each boundary has explicit replay and failure behavior.
See [ADR 0007](../../docs/adr/0007-durable-control-and-isolated-validation.md).

Run `make control-test` for local race checks. On macOS with an **existing running
arm64 Podman VM**, run:

```
PODMAN=/opt/homebrew/bin/podman make control-linux
```

This builds source fixtures and Linux binaries, copies a temporary package to the
existing VM, runs hard-budget/SQL/blob tests, then starts separate blob/control
processes for a real HTTP journey. It creates only dedicated local test cgroups;
there are no cloud resources or image downloads. Go1.27.1 and an existing Linux
cgroup-v2 VM with root/delegation and clone3 are required. The Linux script currently
targets arm64. On native Linux, build the commands plus `labs/control` as
`bin/control-demo`, build `artifacts/function.wasm`, and run
`sudo sh scripts/phase05-demo-linux.sh`. The script retains demo state/logs in the
printed temporary directory. Demo tokens are public local-only test strings.

A standalone development service uses:

```
ROOKLET_BLOB_TOKEN=<private-service-token> bin/blobstore -dir /durable/blobs
ROOKLET_BLOB_TOKEN=<private-service-token> ROOKLET_CONTROL_TOKEN=<scope-token> \
  bin/controlplane -db /durable/meta.db -routes /durable/routes.db \
  -validator /absolute/path/bin/validator -cgroup /sys/fs/cgroup/rooklet-validator
```

Provision the dedicated cgroup with enabled memory/pids/cpu controllers first. The
control token is bound by administrator flags `-tenant` and `-project` (defaults
dev/dev). These are development credentials, not a real identity/role system. Bind
HTTP to private loopback; remote use needs authenticated TLS deployment. Never give
blob credentials to tenants. The object directory and control database each have
exclusive service locks. SQLite metadata assumes one control authority and reliable
local disk; it provides process-crash recovery, not replicated host-loss recovery.

## Management operations

All operations require `Authorization: Bearer <control token>`. JSON writes require
`Idempotency-Key`, except upload/finalize/preview which have explicit state/pin
semantics. The same key with changed input returns409. Fields currently use Go's
capitalized JSON names; unknown fields are rejected. Errors return stable codes
and an `X-Correlation-ID`; internal errors/paths do not escape.

| Route | Input / behavior |
|---|---|
| POST /v1/endpoints | `{ "ID": "endpoint" }` |
| GET /v1/endpoints?after=&limit=50 | Keyset page, maximum100, scoped to configured project |
| GET /v1/endpoints/{id} | Active/previous release and authoritative generation |
| POST /v1/versions | ID, Kind=config/secret, Value; immutable version metadata |
| POST /v1/artifacts | ID, Digest=lowercase SHA256, Kind=code/model, Size |
| PUT /v1/artifacts/{id}/bytes | Exact Content-Length; maximum10MiB |
| POST /v1/artifacts/{id}/finalize | Digest/size then isolated engine/ABI policy; failure cannot publish |
| GET /v1/artifacts/{id} | Upload/validation status |
| GET /v1/artifacts/{id}/bytes | Authorized ready bytes only |
| POST /v1/releases | ID, Endpoint, Artifact, ABI=function-abi-v1, Config, optional Model/Secrets |
| GET /v1/releases/{id} | Immutable references/digests |
| POST /v1/releases/{id}/preview | ABI request JSON, isolated execution, no route mutation |
| PUT /v1/endpoints/{id}/active | Release, Expected generation, optional Rollback=true |
| DELETE /v1/releases/{id} | Retained/in-flight/active/previous/outbox references protected |

Tenant/project bootstrap is an administrator-only Store operation; the development
command provisions its configured scope idempotently. Upload/finalize failures
leave explicit status and retryable leases. The background loop reconciles bounded
batches and refreshes one route page per tick. The durable route consumer is the
Phase5 control boundary; Phase4's static-artifact gateway is not silently converted
to a distributed gateway. Phase7 integrates authoritative snapshots with remote
execution and outage semantics.

## State and storage ownership

`allocated -> uploading -> uploaded -> validating -> ready`; rejected validation
becomes failed, while infrastructure failure waits for lease recovery. Expired or
failed artifacts enter deleting, then deleted only after private storage confirms
its durable deletion fence. Recovery can return a lost upload to allocated, or a
verified blob to uploaded; it never infers validation readiness from blob presence.

Release deletion retains metadata/tombstones. Blob bytes follow the documented
24-hour retention plus24-hour mark grace. Safe previous releases, live references,
consumer route leases and pins are covered. This is not completed account erasure;
see ADR retention limits and Phase12 obligations.
