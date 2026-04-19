# Remote execution, one boundary at a time

Phase 7 extends the existing local actors; no external actor runtime is used.
`cmd/gateway -cluster-config /private/gateway.json` and
`cmd/worker -cluster-config /private/worker.json` are the distributed entrypoints.
The earlier gateway flags still select its explicitly local development mode.

Run the complete, actual-command Linux journey on the existing Podman VM:

```sh
sh scripts/phase07-demo.sh
```

This reuses Phase 6 provisioning, upload, validation, immutable publish and local
identity/KMS mocks. It starts gateway, two workers and isolated tenant executors
in dedicated cgroups. It creates no containers/images or cloud resources and
never touches other workloads. The wrapper verifies cleanup even on failure.

For the transport/actor failure drills without Linux prerequisites:

```sh
go test -race -count=1 -v ./internal/remote
```

## Reading order

1. `transport.go`: four-byte network-order length, strict JSON, TLS 1.3, mutual
   certificate verification, pinned DNS SAN, connection limits and IO deadlines.
2. `state.go`: persisted worker epochs, static membership, sequence fences,
   round-robin leases and a finite SQLite attempt journal.
3. `cache.go`: digest-verified snapshots, distinct route/security expiries,
   bounded safe-read retries, event hints and periodic full reconciliation.
4. `execution.go`: explicit request/start/result protocol over local actors.
5. `internal/clusterapp/app.go`: actual command lifecycles and admission.

A request is version 1 and names one operation: heartbeat, drain, or execute.
Execute carries logical invocation and attempt IDs, lease ID, worker epoch,
actor system/ID/generation, tenant/project/endpoint/release/digest/generation,
credential hash, absolute deadline, remaining budget, and a guest ABI request.
Only the ABI request enters Wasm; cluster identities never enter the guest ABI.
Replies repeat attempt and lease identity. Execution emits start then result;
a pre-start rejection emits only rejection. Unknown/malformed/lost replies never
cause execution replay. Heartbeat and snapshot reads retry at most three times
under their original caller deadline; drain is sticky and idempotent per epoch.

Each connection is independent. Reconnection authenticates again; it does not
resume a stream or replay an invocation. Registration is gateway polling of a
statically configured worker's authenticated heartbeat. Sequence and epoch must
advance according to the durable high-water marks. A worker process holds its
epoch file lock until shutdown; its fsynced epoch advances before listening.
Do not clone, erase, or restore this state for an existing worker identity.

The gateway holds an exclusive journal-owner lock. Restarts preserve terminal
rows and convert dispatched/started rows to unknown. A new process requires a
fresh control-plane snapshot before serving. This is deliberately a single
control authority, not a replicated consensus or active-active design.

## State and failure knowledge

```text
admitted -> dispatched -> started -> succeeded / guest_failed / timed_out
   |             |           |
 rejected    rejected     outcome_unknown
                 \------> outcome_unknown
```

Unknown is retained as observer evidence, not proof that execution stopped. No
result-query reconciliation or application retry API is enabled in this phase.
Never resubmit arbitrary work to resolve unknown: an application wishing to
retry must supply its own durable idempotency contract for external effects.
Logical invocation IDs do not establish exactly-once effects. Client retries
of `/invoke` are new logical invocations and may duplicate effects.

Worker deduplication retains a logical ID through its original deadline, rejects
duplicates as unknown, and refuses new work when its bounded set is full. A
restart changes epoch; old PIDs and assignments fail. Gateway journal admission
prevents redispatch of a retained logical invocation. These are safety fences,
not an exactly-once promise. A stale result cannot update terminal accounting.
An in-flight rollout or expired grant can make an already-performed effect's
result unknown; fencing cannot reverse it.

An actor waiter owns capacity until its Runner actually returns. Cancellation
ends the observer's wait but cannot forcibly stop arbitrary native Go. A broken
adapter that ignores cancellation keeps its slot/waiter charged; it cannot
create more than the configured bound. The actual adapter uses Phase 6's Linux
executor supervisor to enforce context deadlines, kill and reap tenant helpers.
Shutdown uses bounded drain/cleanup deadlines; process exit is the final boundary
for a broken native adapter. Tests explicitly demonstrate retained capacity and
reclamation when an adapter returns.

## Bounds and security policy

| Resource | Command policy |
|---|---|
| Worker RPC connections | 8; library maximum 128 |
| TLS/partial-frame/handler connection lifetime | 6 seconds |
| Frame | 16 MiB; zero/oversized lengths rejected before allocation |
| Worker actors | 2, one mailbox entry each; at most 2 active requests |
| Tenant executor processes | 2 globally, 1 per tenant; 256 MiB configured memory |
| Gateway accepted connections / active HTTP requests | 32 / 8 |
| Independent tenant invocation rate | 120 per fixed minute, one durable row; preserved across restart |
| Diagnostic queue / writer goroutines | 64 bounded records / 1; overflow drops, 100 ms shutdown wait |
| Invocation budget | 4 seconds, conservatively reduced by 100 ms clock-skew reserve |
| Membership / lease freshness | 5 seconds; 1-second heartbeat poll |
| Static workers | library ceiling 64 |
| Deduplication IDs | 4096 per worker; fail closed at capacity |
| Journal | 10,000 retained logical invocations; fail closed at capacity |
| Runtime snapshot cache | 1 endpoint, 16 MiB in each command; library ceilings 64 keys, 256 MiB |
| Artifact / environment | 10 MiB / 4096 aggregate key+value bytes, 32 entries |
| Route / security grant expiry | 5 minutes / at most 30 seconds (also capped by token expiry) |
| Reconciliation / outbox hint polling | 5 seconds / 1 second |

Clones for active invocations and serialized frames also consume memory within
connection/actor bounds. These are configured ceilings, not measured RSS or
throughput claims. A production sizing exercise belongs to Phase 8.

The control snapshot endpoint requires both a verified cluster certificate and
an invocation token scoped to exactly one endpoint. Tenant headers do not grant
access. The worker independently resolves the cached capability and compares
all binding fields before actor execution. Secrets remain in memory only and
are dropped from cache on expiry; no physical zeroization guarantee is made for
Go strings or previously admitted work. Credentials never appear in command-line
arguments. Provider failures do not select mock mode automatically.

Route events are hints, coalesced in a capacity-one channel. Only fetching an
authoritative snapshot renews freshness. Missed/reordered/pruned events cannot
stop periodic reconciliation. Expired grants fail closed even if the ordinary
route TTL remains live. Immediate revocation across arbitrary partitions is not
promised: the maximum permitted revocation delay is the remaining security TTL.
A newly started process fails closed if the control plane is unavailable.

The single-endpoint command configuration intentionally does not infer caller
identity from tenant headers or accept arbitrary customer-selected artifacts.
Scale-out configuration, managed certificates, real identity/KMS, multi-region
clock/partition evidence and durable billing remain separate production gates.

## Configuration

Keep config and epoch/journal files in a private directory. Supply
`ROOKLET_INVOCATION_TOKEN` through the process environment using a scoped token
issued by the control plane. Common JSON fields are `Listen`, `Cert`, `Key`,
`CA`, `ControlName`, `SnapshotURL` (HTTPS `/worker/snapshot/<endpoint>`), `Tenant`,
`Project`, `Endpoint`, and `GatewayName` (the gateway certificate SAN).

Workers additionally require `WorkerID`, `EpochFile`, absolute `Executor` helper
path and a dedicated delegated Linux `Cgroup`. Gateways additionally require
`Registry`, `Journal`, and `Workers`: objects with `ID`, `Address`, and pinned
`ServerName`. Static membership is bound to its registry file; membership changes
need an explicit state migration, not deletion of fencing history. Rotate
certificates and scoped credentials with controlled restarts; expiry does not
fall back to unauthenticated operation. `cmd/localdemo/remote.go` is a runnable
configuration example with separate gateway and worker certificates.

When journal capacity is exhausted, stop admission, preserve/export evidence,
and perform an explicit operator retention/migration procedure. This phase does
not silently evict accounting history or implement the Phase 11 usage ledger.

## Admission and diagnostic outages

The single gateway debits its tenant's independent 120-request fixed-minute
invocation quota after checking the cached credential, before parsing the body
or dispatching work. Later malformed, rejected, failed or unknown requests still
consume that debit, as in Phase 6. Unauthorized requests do not. SQLite retains
one tenant-bound quota row alongside (but separate from) attempt records; restart
or a backwards clock step does not reset it. Forward minute rollover starts the
next window. A storage failure fails closed; no worker dispatch occurs on quota
rejection. This is a fixed-window policy, not a sliding-window promise. It is not
a distributed aggregate limiter for multiple independent gateways.

During a control-plane outage, a still-valid cached grant permits admission only
under the same local durable rate budget. Snapshot refresh rates are an entirely
separate control bucket and cannot substitute for invocation admission. Expired
grants still fail closed first. Adding multiple gateway authorities requires an
explicit shared quota/allocation design rather than multiplying local limits.

Diagnostics use a 64-record nonblocking queue and one writer goroutine. Fields
are limited to correlation IDs, worker ID, bounded state and a start bit; no
payloads or grants enter the queue. Overflow, invalid-size records, failed writes
and shutdown discards increment an in-memory dropped counter. Diagnostic loss
never changes the durable attempt journal or rate row and is never invoice truth.
A blocked stdout pipe cannot hold the HTTP response or an admission slot. Close
rejects new offers, discards queued diagnostics and waits at most 100 ms in the
command. It cannot force an arbitrary borrowed io.Writer to return: at most one
writer goroutine may remain until the writer returns or the process exits. No
replacement goroutines or retry queues are created. Tests hold that writer
blocked while 100 responses complete, then offer 10,000 more diagnostics and
verify fixed ownership, queue/drop bounds, bounded close and eventual reclamation.
