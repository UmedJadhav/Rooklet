# Rooklet

Rooklet is a learning-led WebAssembly function platform written in Go. It combines a bounded Wazero runtime, an original actor framework, immutable releases, tenant-scoped management APIs, isolated Linux execution, and durable usage accounting. A React companion provides connected administration and a separate, resettable synthetic walkthrough.

Rooklet is a PoC, not a production SaaS offering. Identity, encryption-key service, and payment integrations in the local journey are explicitly simulated. Public untrusted hosting, independent security review, real cloud/provider integration, and production launch gates remain open. See [current scope](docs/POC_SCOPE.md) and [release gates](docs/release-gates.md).

## Features

- Source-built Wasm functions using a versioned HTTP ABI and Go SDK.
- Bounded compilation/cache ownership, fresh guest instances, output limits, cancellation, and explicit failure outcomes.
- Actors implemented here, with bounded mailboxes, supervision, generation fencing, and explicit remote failure semantics.
- SQLite-backed metadata, immutable artifact/config/secret/release identities, publication generations, rollback, and outbox propagation.
- Tenant/project authorization, scoped tokens, encrypted secrets, Linux cgroup/process isolation, and fail-closed validation.
- Gateway/worker execution, regional-readiness and placement experiments, trained sensor-model inference, and shadow-only prewarming investigation.
- Durable invocation reservations, usage reports, mock invoice/payment journeys, and offline recovery tooling.

These are implemented capabilities with different evidence levels, not production guarantees. The [architecture guide](docs/ARCHITECTURE.md) explains ownership and boundaries.

## Architecture

Rooklet separates **management authority**, **invocation coordination**, and **untrusted execution**. The diagram shows logical responsibilities, not one process per box: the local PoC co-locates control services, while the configured distributed path runs separate gateway and worker commands.

```mermaid
flowchart TB
    Author["Developer / operator<br/>CLI · React console"]
    Caller["Invocation client<br/>Scoped token · deadline"]

    subgraph Authority["Management and durable authority"]
        API["HTTPS control API<br/>Tenant / project / role authorization"]
        SQL[("SQLite authority<br/>Releases · generations<br/>Identity · outbox")]
        Blobs[("Private blob service<br/>Digest-verified artifacts")]
        Validate["Isolated validator<br/>Compile / ABI limits"]
        Routes["Route consumers<br/>Generation fences<br/>Snapshots + grants"]
        Usage[("Usage ledger<br/>Reservations · outcomes")]
    end

    subgraph Coordination["Invocation coordination"]
        Local["Local invoke<br/>Pin release"]
        Gateway["Gateway<br/>Admission · placement<br/>Attempt journal"]
        Worker["Worker actors<br/>Epochs · generations<br/>Bounded admission"]
    end

    subgraph Isolation["Linux tenant execution boundary"]
        Supervisor["Executor supervisor<br/>Slots · kill / reap"]
        Sandbox["cgroups · namespaces<br/>chroot · UID drop<br/>Syscall hardening"]
        Engine["Wazero engine<br/>Compiled cache + leases"]
        Guest["Fresh Wasm guest<br/>ABI v1 · bounded I/O<br/>Private memory"]
    end

    Providers["Provider adapters<br/>Identity · key service<br/>Explicit local mocks"]
    Walkthrough["Standalone walkthrough<br/>Synthetic UI only<br/>No backend authority"]

    Author -->|"Manage / publish"| API
    API --> SQL
    API -->|"Artifact bytes"| Blobs
    API -->|"Finalize"| Validate
    SQL -->|"Outbox + reconciliation"| Routes
    Providers -.->|"Auth / keys"| API
    Caller -->|"/v1/invoke/endpoint"| API
    API --> Local
    Local -->|"Reserve / reconcile"| Usage
    Local --> Supervisor
    Caller -->|"Distributed /invoke"| Gateway
    Routes -.->|"Snapshots / grants"| Gateway
    Routes -.->|"Snapshots / grants"| Worker
    Gateway -->|"mTLS · bounded RPC"| Worker
    Gateway -->|"Usage via control"| Usage
    Worker --> Supervisor
    Supervisor --> Sandbox --> Engine --> Guest
```

Solid arrows show requests, data flow, or execution containment; dotted arrows show provider/snapshot dependencies. Results return through the admitting path. The validator has its own disposable Linux isolation scope, separate from the tenant executor shown below it.

### Technical contracts

- **Deploy:** allocate an artifact → upload bytes → verify digest/size and isolated validation → create an immutable release binding code, configuration and secret versions → publish with an expected generation. Outbox delivery and reconciliation update consumers; stale generations cannot overwrite newer routes.
- **Invoke:** the local control path resolves and pins a release; the remote path authenticates snapshots and worker leases/epochs before bounded actor execution. Both use the tenant executor. Cluster identities remain outside the guest ABI; only the request and permitted environment enter Wasm.
- **Isolate:** compiled code can be cached, but guest memory, globals and I/O buffers are fresh per call. Linux resource/process boundaries enforce limits that actors and Go contexts alone cannot. Missing isolation prerequisites fail closed.
- **Account and recover:** durable reservations and outcomes—not logs—drive usage. Lost replies can leave an explicit unknown outcome; reconnecting does not automatically replay execution or guarantee exactly-once effects. SQLite is a single control authority, not a consensus-replicated store.
- **Keep demonstrations honest:** the standalone walkthrough is disconnected synthetic UI. Local identity, key service and payments are mocked; Wasm execution, TLS, SQLite and Linux isolation in the connected journey are real. Prewarming remains shadow-only, not learned production placement.

For implementation ownership and source links, see [Architecture](docs/ARCHITECTURE.md), [actor contracts](internal/actor/README.md), [engine lifecycle](internal/engine/README.md), [remote protocol](internal/remote/README.md), and [ABI v1](abi/v1.md).

## Get started

Use Go **1.27.1**, Make, and a C compiler for race tests:

```sh
git clone https://github.com/UmedJadhav/roooklet.git
cd roooklet
go mod download
go mod verify
make build fixture
make gateway-demo
```

The repository spelling `roooklet` matches the configured Git remote; the product is **Rooklet**. The gateway lab runs real HTTP-to-Wasm round trips with trusted source-built fixtures; it is not the complete tenant-management journey.

For persistent connected administration, upload, publish, secrets and invocation with real Linux boundaries, follow [Getting started](docs/GETTING_STARTED.md) and the [local-VM runbook](docs/runbooks/phase13-local.md). A Docker setup is not required or maintained by this onboarding guide. Local tests do not establish production readiness.

## Documentation

| Purpose | Guide |
| --- | --- |
| Native development and connected local-VM journey | [Getting started](docs/GETTING_STARTED.md) |
| Toolchains, code changes, SDK and frontend | [Developer guide](docs/DEVELOPER_GUIDE.md) |
| Current architecture and source map | [Architecture](docs/ARCHITECTURE.md) |
| HTTP API, auth and CLI | [API reference](docs/API_REFERENCE.md) |
| Flags, secrets, limits and local ports | [Configuration](docs/CONFIGURATION.md) |
| Unit, race, frontend and Linux checks | [Testing](docs/TESTING.md) |
| Common startup and workflow failures | [Troubleshooting](docs/TROUBLESHOOTING.md) |
| Backup, recovery and upgrades | [Operations](docs/runbooks/phase13-operations.md) |
| Releases and public-repository checklist | [Open-source readiness](docs/OPEN_SOURCE_READINESS.md) |

Start at the [documentation index](docs/README.md). Deep-dive architecture and walkthrough material is available in the [junior walkthrough](docs/JUNIOR_ENGINEER_WALKTHROUGH.md), [staff deep dive](docs/STAFF_INTERVIEW_DEEP_DIVE.md), [ABI v1](abi/v1.md), and [Go SDK](sdk/go/README.md).

## Develop and contribute

Use Go **1.27.1** from `.go-version`, Make, and a C compiler for race tests:

```sh
go mod download
go mod verify
make verify
make demo
```

Linux isolation tests require additional delegated cgroup/executor prerequisites; a skipped test is not passing evidence of that boundary. Frontend source uses Node **24.19.0** and pnpm **11.19.0**. See [Developer guide](docs/DEVELOPER_GUIDE.md) and [CONTRIBUTING.md](CONTRIBUTING.md).

Please include exact validation results in contributions and preserve attribution and verification provenance.

## Support, security and roadmap

Use repository issues for reproducible bugs and proposals. Include revision, platform, startup command, and sanitized diagnostics. Never attach private tokens, key files, state archives, or customer payloads. Follow [SECURITY.md](SECURITY.md) for confidential disclosure. No security-response SLA or production support is promised. The [roadmap](docs/ROADMAP.md), [release process](docs/RELEASE.md), and [release gates](docs/release-gates.md) record remaining work.

## License

Apache License 2.0: [LICENSE](LICENSE), [NOTICE](NOTICE), and [third-party attribution](docs/THIRD_PARTY.md). Dependencies and upstream source snapshots retain their own terms. Review generated media and evidence separately before redistribution.

The documentation layout follows the separation of overview, user setup, contributor setup, and operations used by [Kubernetes](https://github.com/kubernetes/kubernetes), [Prometheus](https://github.com/prometheus/prometheus), and [containerd](https://github.com/containerd/containerd). Rooklet is not a CNCF member project.
