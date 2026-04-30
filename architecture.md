# Rooklet Architecture & Contributor Guide

This document explains how Rooklet is structured, who owns each piece of state, which invariants must never be violated, and where to start reading the codebase before contributing.

---

## 1. Design Principles

1. **Separate coordination from isolation.** Process-local actors (`internal/actor`) manage concurrency, backpressure, and lifecycle ordering. They are *not* a security boundary. Untrusted compilation and guest execution always cross an OS boundary (`cmd/validator`, `cmd/executor`, `internal/sandbox`) and fail closed if Linux prerequisites are missing.
2. **Cache compiled code, never guest state.** Compiling Wasm is expensive; instantiating fresh linear memory is bounded. `internal/engine` shares compiled modules through reference-counted leases while guaranteeing fresh guest memory, globals, and I/O buffers per invocation.
3. **Never hide ambiguous execution behind silent retries.** Once a request may have started guest execution, a lost reply or timeout is recorded as an explicit `unknown` outcome with its conservative resource reservation retained until expiry.
4. **Make every queue, buffer, and frame finite.** Every network frame, HTTP body, guest stdout/stderr stream, mailbox, waiter list, and cache has an explicit hard ceiling enforced before allocation.
5. **Keep authority durable and content-addressed.** Artifacts are immutable SHA-256 blobs; releases bind immutable digests; route publication uses compare-and-swap generations; billing is driven by durable reservation/outcome records rather than logs.

---

## 2. System Topology

```mermaid
flowchart LR
    subgraph ControlPlane["Control Plane (cmd/controlplane)"]
        HTTP["HTTP / TLS API<br/>internal/control"]
        SVC["Control Service<br/>CAS Publish · Outbox"]
        DB[("SQLite Authority<br/>WAL / FULL")]
        ID["Identity & RBAC<br/>internal/identity"]
        SEC["Secrets Adapter<br/>internal/secrets"]
        USE["Usage & Billing<br/>internal/usage · billing"]
    end

    subgraph Storage["Object & Validation"]
        BLOB["Blob Service<br/>cmd/blobstore · internal/blob"]
        VAL["Validator<br/>cmd/validator · internal/validator"]
    end

    subgraph DataPlane["Data Plane (Local or Distributed)"]
        GW["Gateway<br/>cmd/gateway · internal/gateway"]
        REM["Remote Transport & State<br/>internal/remote · internal/placement"]
        WRK["Worker<br/>cmd/worker · internal/clusterapp"]
        ACT["Actor Runtime<br/>internal/actor"]
    end

    subgraph Runtime["Isolated Execution"]
        SUP["Supervisor<br/>internal/executor"]
        SBX["Linux Sandbox<br/>internal/sandbox"]
        EXE["Helper Process<br/>cmd/executor"]
        ENG["Wazero Engine<br/>internal/engine"]
        ABI["ABI v1 Codec<br/>abi/ · sdk/go/"]
    end

    HTTP --> ID
    HTTP --> SVC
    SVC --> DB
    SVC --> SEC
    SVC --> USE
    SVC --> BLOB
    SVC --> VAL
    SVC -.->|"Snapshots"| GW
    GW --> REM --> WRK
    GW --> ACT
    WRK --> ACT
    WRK --> SUP
    SVC -->|"Local Invoke"| SUP
    SUP --> SBX --> EXE --> ENG --> ABI
```

---

## 3. Core Request Flows

### 3.1 Deployment & Release Publication

```mermaid
sequenceDiagram
    participant C as Client / Console
    participant CP as Control Plane
    participant B as Blob Store
    participant V as Isolated Validator
    participant DB as SQLite Authority

    C->>CP: POST /v1/artifacts (allocate)
    CP->>DB: Create pending artifact record
    C->>CP: PUT upload bytes
    CP->>B: Write temp -> fsync -> atomic link by SHA-256
    C->>CP: POST finalize
    CP->>V: Compile & ABI-check inside disposable Linux cgroup
    V-->>CP: Validated digest / classified failure
    CP->>DB: Mark artifact ready
    C->>CP: POST /v1/releases (code + config + secret + optional model)
    CP->>DB: Insert immutable release
    C->>CP: POST /v1/endpoints/{id}/publish (expected_generation)
    CP->>DB: CAS generation++ & enqueue outbox event
```

**Key invariant:** Stale route generations can never overwrite a newer publication, and deleted tenants/objects are fenced by durable tombstones so late uploads or background work cannot resurrect removed data.

### 3.2 Invocation & Accounting

```mermaid
sequenceDiagram
    participant C as Caller
    participant GW as Gateway / Control Plane
    participant U as Usage Ledger
    participant W as Worker (Actor + Epoch)
    participant E as Linux Executor + Wazero

    C->>GW: POST /invoke (scoped token + deadline)
    GW->>U: Reserve conservative admission budget
    GW->>W: Fenced RPC (epoch, lease, attempt ID)
    W->>E: Prepare artifact ref -> Execute fresh Wasm instance
    E-->>W: Bounded ABI v1 response frame + scalar stage timings
    W-->>GW: Terminal outcome (ok / failed / timeout)
    GW->>U: Reconcile durable terminal event
    GW-->>C: HTTP response (never partial guest bytes)
```

**Key invariant:** If transport fails *after* dispatch, the gateway records `outcome_unknown`, retains the reservation until lease expiry, and does **not** transparently replay execution.

---

## 4. State Ownership & Invariants

| Resource | Owning Package | Invariant |
| --- | --- | --- |
| Metadata, releases, quotas, outbox | `internal/control` | Single SQLite authority (WAL/FULL); quotas enforced in SQLite triggers; exclusive lock file beside DB prevents split-brain startup. |
| Artifact bytes & tombstones | `internal/blob` | Immutable SHA-256 objects published via atomic link + dir sync; deletion writes a durable tombstone fence that rejects late PUTs. |
| Tenant roles & scoped tokens | `internal/identity` | Live tenant/project/role check inside immediate transactions; unknown scopes return `not_found` (never `forbidden`) to prevent enumeration. |
| Secret ciphertext | `internal/secrets` | Context-bound encryption tying ciphertext to immutable tenant/secret/version identity. |
| Actor mailboxes & lifecycle | `internal/actor` | One receive loop per actor; bounded mailboxes and waiters; channels are never closed; stale PID generations are rejected. |
| Compiled Wasm cache | `internal/engine` | Partitioned leases with bounded artifact-byte accounting and shared in-flight compile outcomes; misses at pinned capacity fail explicitly. |
| Guest memory, globals, I/O | `internal/engine`, `abi/` | Fresh per invocation; strict size caps; trailing stdout bytes after an ABI frame invalidate the entire response. |
| Tenant helper processes | `internal/executor`, `internal/sandbox` | Per-tenant Linux helper behind cgroup v2, namespaces, `chroot`, unprivileged UID, and seccomp with `TSYNC`; failed teardown quarantines the slot. |
| Placement reservations | `internal/placement`, `internal/remote` | Hard eligibility constraints filter before ranking; registry retains `max(requestBytes, memoryPerSlot)` per unexpired lease so heartbeats cannot shrink active debits. |
| Usage & billing | `internal/usage`, `internal/billing` | Durable reservation/outcome ledger; only durably confirmed valid ABI completions incur a metered count. |
| Shadow prewarm policy | `internal/prewarm` | Evaluated offline and logged in shadow mode only; no actuator path exists to turn a proposal into reserved memory. |

---

## 5. Package Map & Recommended Reading Order

If you are new to the codebase, read in this dependency order:

### Layer 1 — Foundations & Contracts
1. `internal/invocation/` — Stdlib-only outcome vocabulary and correlation IDs.
2. `abi/` (`abi/v1.md`, `abi/frame.go`) — Bounded binary HTTP request/response wire format and golden tests.
3. `sdk/go/` — Guest-side `net/http` adapter for writing Wasm functions.
4. `labs/wasm-inspect/` — Optional standalone teaching Wasm decoder/validator/interpreter (not used in production execution).

### Layer 2 — Local Runtime & Coordination
5. `internal/actor/` — Bounded mailboxes, `Ask`/`Send`/`SendWait`, supervision, restart budgets, and retirement.
6. `internal/engine/` — Wazero v1.12.0 compilation, lease cache, WASI command isolation, and ABI invocation.
7. `internal/gateway/` — Dual-owner HTTP + worker admission, socket deadlines, and connection caps.

### Layer 3 — Durable Services & Isolation
8. `internal/blob/` — Content-addressed HTTP object store with fsync durability and kill tests.
9. `internal/identity/` & `internal/secrets/` — Tenant RBAC, OIDC introspection / local mock provider, and KMS / local AEAD encryption.
10. `internal/sandbox/`, `internal/executor/`, `internal/validator/` — Linux helper installation, seccomp/namespaces/cgroups, framed pipe protocol, and two-slot hostile compilation.

### Layer 4 — Distributed Execution, Control Plane & ML
11. `internal/placement/`, `internal/remote/`, `internal/clusterapp/` — Authenticated mTLS cluster transport, worker epoch fencing, snapshot caches, and gateway/worker wiring.
12. `internal/usage/`, `internal/billing/` — Durable accounting journal, conservative admission budgets, and signed mock webhook simulator.
13. `internal/control/` — SQLite store (`store.go`), orchestration service (`service.go`), and authenticated HTTPS API (`http.go`).
14. `internal/model/`, `models/sensor-v1/`, `internal/prewarm/` — Release-bound WASI sensor inference and shadow prewarm evaluation.

### Layer 5 — Executables & Console
15. `cmd/` — Entry points (`controlplane`, `gateway`, `worker`, `executor`, `validator`, `blobstore`, `identityadmin`, `rooklet`, `walkthrough`, `snapshotproxy`, `drainworker`, and benchmark/demo runners).
16. `web/` — React + TypeScript operational companion; `pnpm --dir web build` writes embedded assets into `internal/control/console/`.

---

## 6. Runtime Modes

| Mode | Entry Point | What Is Real | What Is Simulated / Scoped |
| --- | --- | --- | --- |
| **Local Gateway Lab** | `make gateway-demo` | HTTP admission, actors, Wazero, ABI v1 guest | Single trusted local fixture; no multi-tenant isolation or control plane |
| **Standalone Console** | `go run ./cmd/walkthrough` | Embedded React UI, charts, accessibility, routes | All API data is deterministic in-memory synthetic state; no backend or credentials |
| **Local-Mock Platform** | `scripts/local-poc.sh` | TLS API, SQLite, blob store, Linux cgroup validator/executor, Wasm execution | Identity, KMS, and payment providers use explicit local mock adapters |
| **Distributed / Regional** | `cmd/gateway`, `cmd/worker`, `scripts/remote/` | mTLS RPC, epoch fencing, placement, snapshot proxies | Experimental harness; requires configured hosts and TLS material |

---

## 7. Testing & Contribution Workflow

- **Fast local iteration:** `go test -count=1 ./internal/<pkg>` and `go test -race -count=1 ./internal/<pkg>`.
- **Full repository verification:** `make verify` (builds all `cmd/` binaries and 5 Wasm fixtures, runs root + nested `labs/wasm-inspect` tests, `go vet`, serialized `-race` tests, and `gofmt`).
- **Frontend changes:** Edit `web/src/`, run `pnpm --dir web build` to update `internal/control/console/`, run Playwright specs (`pnpm --dir web exec playwright test`), and re-run `go test -race ./internal/control ./cmd/walkthrough`.
- **Linux isolation tests:** Guarded by Linux build tags and delegated cgroup prerequisites. A skipped Linux test on macOS is **not** passing evidence for isolation changes — verify on a Linux host or VM.
- **Formatting & dependencies:** Keep Go code `gofmt`-clean, preserve `.go-version` (`1.27.1`), and run `go mod verify` whenever `go.mod` or `go.sum` changes.
