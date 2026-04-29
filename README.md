# Rooklet

A learning-led reimplementation of a WebAssembly function platform, inspired by Raptor. Phases 0–10 provide a teaching interpreter, bounded Wazero runtime, function ABI and Go SDK, actors built from scratch, durable control plane, tenant isolation, distributed gateway/worker execution, reproducible performance experiments, trained-model Wasm inference, and a measured shadow-only prewarming investigation. This is an incremental implementation; production SaaS launch gates remain open.

## Persistent local PoC and release assets

For a stable HTTPS console/backend on Mac using the existing Podman Linux VM, follow the [persistent setup and recovery runbook](docs/runbooks/phase13-local.md). It preserves private mock credentials and state for connected development; identity/key/payment services remain simulated. The [Phase12 demo](docs/runbooks/phase12-customer.md) is the complete ephemeral customer journey.

See [operations and proposed SLOs](docs/runbooks/phase13-operations.md), [local signed release candidates](docs/RELEASE.md), [release gate status](docs/release-gates.md), [contributing](CONTRIBUTING.md), [security reporting](SECURITY.md), and [roadmap](docs/ROADMAP.md). No paid/public production launch is approved.

## End-to-end virtualized demo

With Go 1.27.1, Podman CLI and an existing running arm64 Linux VM with cgroup v2 and sudo:

```sh
sh scripts/phase07-demo.sh
```

The script builds the actual services and runs them in dedicated VM cgroups. It exercises identity and scoped tokens, artifact upload and validation, encrypted secrets, publication, a gateway with two workers, isolated Wasm execution, durable rate admission, worker restart, control-plane outage, security-grant expiry and recovery. It then verifies removal of its processes, cgroups, keys and state.

Identity and KMS use explicit local mocks; no AWS key or image pull is needed. The demo is ephemeral and intended for verification. See the [distributed runtime guide](internal/remote/README.md) and [local security runbook](docs/runbooks/phase06-security.md) for boundaries and prerequisites. A same-VM run does not establish multi-region or production readiness.

## Performance and placement (Phase 8, review pending)

Run `sh scripts/phase08-demo.sh` to carry the complete command journey forward
into reproducible open-loop workload, cache and resource measurements. Load runs
on macOS and execution in the existing Linux VM on the same physical computer.
See the [performance learner guide](docs/phase-08-performance.md) and
[requirement-mapped evidence](docs/evidence/phase-08.md) for raw outcomes, rejected
traffic, profiles, cost assumptions and the limits of these local measurements.

For the complete journey followed by workload and cache measurements, run `sh scripts/phase08-demo.sh --out /tmp/rooklet-performance-run`. Read the [performance guide](docs/phase-08-performance.md) for interpretation and shared-host limitations.

Run `sh scripts/phase09-demo.sh` for trained sensor-model inference, input-contract rejection, model metrics and rollback through the real service journey. See the [training lab](labs/training/README.md), [model card](models/sensor-v1/MODEL_CARD.md).

Run `sh scripts/phase10-demo.sh` to include bounded prewarming shadow observations and fallback checks. The [policy lab](labs/prewarm/README.md) records the negative learned-policy result; no learned action is applied.

## Learn and verify

Read the [staff interview deep dive](docs/STAFF_INTERVIEW_DEEP_DIVE.md) for the architecture, systems tradeoffs and evidence behind the project. The [junior engineer walkthrough](docs/JUNIOR_ENGINEER_WALKTHROUGH.md) teaches the implementation from first principles, with source links, exercises and technical cross-questions.

```sh
# Go 1.27.1, Make and a host C compiler for race tests
make verify demo
```

Run `make engine-demo` for local lifecycle timings and failure/cleanup evidence; `make engine-experiment` records five paired cache trials per engine mode and guest plus repeated-call resource samples. See [engine ownership and limits](internal/engine/README.md) and [Phase 2 evidence](docs/evidence/phase-02.md).

Run `make abi-demo` for the original protocol failure lab and production HTTP round-trips; `make abi-fuzz` exercises framing. See [ABI v1](abi/v1.md), [Go SDK](sdk/go/README.md), and [Phase 3 evidence](docs/evidence/phase-03.md).

Start with [setup](docs/SETUP.md), [Phase 0 evidence](docs/evidence/phase-00.md), [architecture](docs/ARCHITECTURE.md), [charter](docs/CHARTER.md), and [threat model](docs/THREAT_MODEL.md). The [guide](docs/IMPLEMENTATION_GUIDE.md), [engineering contracts](docs/ENGINEERING_CONTRACTS.md), and [actor track](docs/ACTOR_FRAMEWORK.md) define the full learning and production gates. The teaching interpreter will never run customer code.

Apache-2.0: [LICENSE](LICENSE), [NOTICE](NOTICE), [third-party audit](docs/THIRD_PARTY.md).
