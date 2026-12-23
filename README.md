# Rooklet

A from-scratch WebAssembly function platform written in Go. Rooklet combines a bounded [Wazero](https://wazero.io/) execution engine, a handwritten actor runtime, a versioned binary function ABI, immutable content-addressed releases, Linux cgroup/namespace tenant isolation, and a durable usage and billing ledger — paired with a React operational console and standalone synthetic walkthrough.

> **Scope:** Rooklet is a local-first systems engineering proof of concept, not a hosted production SaaS. In local mode, external identity, KMS, and payment providers are explicitly mocked; Wasm compilation/execution, TLS, SQLite transactions, and Linux process/cgroup isolation are real.

---

## Why Rooklet Exists

Serverless WebAssembly platforms often blur the line between **request coordination**, **code caching**, and **OS-level isolation** — pooling mutable guest state, coupling cluster internals to the guest ABI, or reconstructing billing from best-effort logs.

Rooklet was built from first principles to make each boundary explicit, bounded, and verifiable:

| Problem | Rooklet's Approach |
| --- | --- |
| **Unbounded compilation & memory growth** | Compiled Wasm modules are cached behind bounded artifact-byte leases; every invocation instantiates fresh guest linear memory, globals, and I/O buffers. |
| **Ambiguous failures & silent retries** | A handwritten actor runtime and fenced worker epochs track in-flight work. Lost replies produce explicit `unknown` outcomes rather than transparent replay. |
| **Leaky guest contracts** | Guests speak a bounded, versioned binary frame protocol (`abi/v1.md`) over stdin/stdout with exact-EOF checks. Credentials and cluster identities never enter the guest. |
| **Weak multi-tenant isolation** | Actors coordinate lifecycle only. Untrusted compilation (`cmd/validator`) and execution (`cmd/executor`) run inside Linux cgroups, namespaces, `chroot`, unprivileged UIDs, and seccomp filters — failing closed when kernel prerequisites are absent. |
| **Non-atomic deployments & stale routes** | Artifacts are content-addressed (SHA-256) in a private blob store; releases immutably bind code, config, secrets, and optional model bundles; publishing uses compare-and-swap route generations and a durable outbox. |
| **Log-derived billing** | Durable reservations and terminal outcome events in SQLite drive metering and mock invoice reconciliation — never scraped diagnostic logs. |

---

## Console UI Preview

Rooklet ships with an embedded React operational console (`web/`) that works against both a live local control plane and a zero-credential standalone synthetic walkthrough (`go run ./cmd/walkthrough`).

### Fleet Overview (Light & Dark)

Live request rate, P95 latency, error rate, and replay controls across the synthetic bare-metal fleet, with light and dark theme support.

![Rooklet Console Overview (Light)](assets/screenshots/overview-light.png)

![Rooklet Console Overview (Dark)](assets/screenshots/overview-dark.png)

### Functions & Immutable Releases

Inspect deployed functions, active release bindings, and route generations, or create configurations and upload immutable Wasm artifacts.

![Rooklet Functions and Releases](assets/screenshots/functions.png)

### Regional Topology & Traffic Experiments

Inspect datacenter readiness, rack/node capacity, drain controls, and canary traffic split experiments across sites.

![Rooklet Regional Topology and Canary Controls](assets/screenshots/regions.png)

### Durable Usage Ledger & Invoice Preview

Authoritative admitted, metered, reserved, and unknown/uncharged invocation counts separated from diagnostic logs, paired with mock invoice reconciliation.

![Rooklet Usage Ledger and Invoice Preview](assets/screenshots/usage.png)

### Execution Activity, Models & Shadow Scheduling Policy

Retained execution samples for investigating guest errors without automatic replay, alongside release-bound model telemetry and shadow-only prewarm scheduling observations.

![Rooklet Execution Activity](assets/screenshots/activity.png)

![Rooklet Models and Shadow Scheduling Policy](assets/screenshots/models.png)

---

## High-Level Architecture

Rooklet separates **management authority**, **invocation coordination**, and **Linux tenant execution**. In the local single-host PoC, control services co-locate; in the distributed path, gateways and workers run as separate authenticated processes over mTLS.

```mermaid
flowchart TB
    Dev["Developer / Operator<br/>CLI · React Console"]
    Client["Invocation Client<br/>Scoped Token · Deadline"]

    subgraph Control["Management & Durable Authority"]
        API["HTTPS Control API<br/>Tenant / Project / Role Auth"]
        SQL[("SQLite Authority<br/>Releases · Generations<br/>Identity · Outbox")]
        Blob[("Blob Store<br/>SHA-256 Immutable Objects")]
        Val["Isolated Validator<br/>Disposable Linux Cgroup"]
        Routes["Route Consumers<br/>Generation-Fenced Snapshots"]
        Usage[("Usage & Billing Ledger<br/>Reservations · Outcomes")]
    end

    subgraph Coord["Invocation Coordination"]
        Local["Local Invoke<br/>Release Pinning"]
        GW["Gateway<br/>Admission · Placement<br/>Attempt Journal"]
        Worker["Worker Actors<br/>Epochs · Bounded Mailboxes"]
    end

    subgraph Exec["Linux Tenant Execution Boundary"]
        Sup["Executor Supervisor<br/>Slot Admission · Kill / Reap"]
        Box["Linux Sandbox<br/>cgroups · namespaces · chroot<br/>UID drop · seccomp"]
        Eng["Wazero Engine<br/>Leased Compiled Cache"]
        Guest["Fresh Wasm Guest<br/>ABI v1 · Private Memory"]
    end

    Mocks["Provider Adapters<br/>Identity · KMS · Billing<br/>(Explicit Local Mocks)"]
    Demo["Standalone Walkthrough<br/>Embedded UI · Synthetic State"]

    Dev -->|"Deploy / Publish"| API
    API --> SQL
    API -->|"Upload Bytes"| Blob
    API -->|"Validate"| Val
    SQL -->|"Outbox + Reconcile"| Routes
    Mocks -.->|"Auth / Keys"| API

    Client -->|"/v1/invoke/{endpoint}"| API
    API --> Local
    Local -->|"Reserve / Reconcile"| Usage
    Local --> Sup

    Client -->|"Distributed /invoke"| GW
    Routes -.->|"Snapshots / Grants"| GW
    Routes -.->|"Snapshots / Grants"| Worker
    GW -->|"mTLS · Bounded Frames"| Worker
    GW -->|"Metering"| Usage
    Worker --> Sup

    Sup --> Box --> Eng --> Guest
```

For a deep dive into package ownership, state machines, invariants, wire protocols, and contributor reading order, see **[architecture.md](architecture.md)**.

---

## Key Capabilities

- **Bounded Wasm Runtime (`internal/engine`):** Wazero v1.12.0 adapter with partitioned compiled-code leases, shared in-flight compilation, fresh per-call guest instances, strict output caps, and context cancellation.
- **Teaching Wasm Interpreter (`labs/wasm-inspect`):** Standalone Go module implementing LEB128 decoding, typed stack validation, bounded linear memory, and differential oracle tests against Wazero.
- **Function ABI v1 & Go SDK (`abi/`, `sdk/go/`):** Versioned binary HTTP request/response framing with hop-by-hop header filtering, exact-EOF enforcement, and a standard `net/http` guest adapter.
- **Original Actor Runtime (`internal/actor`):** Handwritten process-local actors with bounded mailboxes, bounded waiters, PID generation fencing, supervisor restart budgets, and cooperative shutdown.
- **Durable Control Plane & Blob Store (`internal/control`, `internal/blob`):** WAL/FULL SQLite authority with idempotent mutations, CAS release publishing, transactional outbox, and fsync-backed immutable object storage with deletion tombstones.
- **Identity, Secrets & Linux Isolation (`internal/identity`, `internal/secrets`, `internal/sandbox`, `internal/executor`, `internal/validator`):** Live tenant/project RBAC, scoped revocable tokens, context-bound KMS/local encryption, and fail-closed Linux cgroup/namespace/seccomp isolation.
- **Distributed Execution & Placement (`internal/gateway`, `internal/remote`, `internal/placement`, `internal/clusterapp`):** Mutual-TLS framed RPC, epoch-fenced worker leases, hard-constraint placement with retained byte debits, and snapshot-only replica proxies.
- **ML Inference & Shadow Prewarming (`models/sensor-v1`, `internal/model`, `internal/prewarm`):** Reproducible CPU sensor classifier served inside WASI with 1e-12 Python/Wasm parity, plus an offline-evaluated shadow-only prewarm policy with no live actuator.
- **Operational Companion UI (`web/`, `cmd/walkthrough`):** React + Vite console supporting both live HTTPS backend administration and an isolated, resettable synthetic walkthrough.

---

## Quick Start

### Prerequisites

- **Go `1.27.1`** (pinned in `.go-version`; `GOTOOLCHAIN=local` is enforced by `Makefile`)
- **Make** and a **C compiler** (for `go test -race`)
- **Node `24.19.0`** and **pnpm `11.19.0`** (only if rebuilding the React console under `web/`)
- **Linux host or VM** with delegated cgroup v2 and namespaces (only for real Linux isolation/validator runs; unit and local gateway labs run natively on macOS and Linux)

### Build, Test, and Run the Local Gateway Demo

```sh
go mod download
go mod verify
make build fixture
make gateway-demo
```

`make gateway-demo` builds the source-controlled Wasm fixtures into `artifacts/`, prefetches `artifacts/function.wasm`, and executes real loopback HTTP-to-Wasm invocations with bounded actor admission and shutdown retirement checks.

### Run the Full Verification Suite

```sh
make verify
```

`make verify` builds all 16 binaries under `cmd/`, compiles all 5 Wasm guest fixtures, runs root and nested (`labs/wasm-inspect`) unit tests, runs `go vet`, runs serialized `-race` tests across every package, and checks `gofmt`.

### Run the Standalone Interactive Console

```sh
go run ./cmd/walkthrough
```

This serves the embedded React console locally with seeded synthetic scenarios and zero external credentials.

### Other Useful Make Targets

```sh
make demo              # Run CLI doctor, Wasm inspect, teaching interpreter, engine, ABI, actor, and gateway demos
make lab-demo          # Run the standalone teaching Wasm interpreter CLI demo
make abi-demo          # Compare legacy trailer framing failures against Function ABI v1
make abi-fuzz          # Run a 5-second fuzz pass over ABI frame encoding/decoding
make actor-demo        # Run the bounded actor counter lifecycle demo
make engine-demo       # Measure paired cold/warm compile & fresh-instance lifecycle stages
```

---

## Repository Layout

```text
.
├── abi/            Versioned binary Function ABI v1 specification and stdlib codec
├── assets/         Console UI screenshots used in documentation
├── cmd/            16 executables (controlplane, gateway, worker, executor, validator,
│                   blobstore, identityadmin, rooklet, walkthrough, benchmarks, demos)
├── infra/          Local systemd units and regional execution bootstrap templates
├── internal/       Core Go subsystems (actor, billing, blob, clusterapp, command,
│                   control, demodiag, engine, executor, gateway, identity, invocation,
│                   load, model, placement, prewarm, remote, sandbox, secrets, usage, validator)
├── labs/           Self-contained experiments, Wasm guest fixtures, and teaching interpreter
├── models/         Frozen sensor-v1 classifier bundle, schema, golden vectors, and model card
├── scripts/        Linux VM runners, benchmark summarizers, PoC lifecycle & release tooling
├── sdk/go/         Guest-side Go SDK adapting ABI v1 frames to net/http handlers
├── web/            React + Vite operational companion and Playwright UX/accessibility tests
├── Makefile        Pinned-toolchain build, fixture, test, vet, race, and demo targets
└── architecture.md Deep-dive system architecture and contributor guide
```

---

## Contributing & Verification

1. Read **[architecture.md](architecture.md)** to understand ownership contracts, invariants, and the recommended source reading order.
2. Keep changes scoped to the owning package and add focused unit/race tests for every invariant or failure mode you touch.
3. If you edit frontend files in `web/`, rebuild the embedded console assets (`pnpm --dir web build`) before running Go tests, since `internal/control/console` is embedded at compile time.
4. Run `make verify` before opening a pull request. Linux isolation changes should also be exercised on a Linux host or VM with delegated cgroups.

## License

Licensed under the MIT License. See [LICENSE](LICENSE).
