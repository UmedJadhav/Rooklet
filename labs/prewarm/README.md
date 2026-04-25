# One prewarm decision, four policies

This lab asks whether to retain an artifact for ten seconds after execution.
Read the [frozen protocol](../../docs/experiments/phase10-protocol.md) first.
The learned model fails the gates; the service continues its existing cache
lifecycle with **no speculative prewarm**. Existing warm hits are not ML wins.

Run from the repository root:

```sh
python3 -m unittest discover -s labs/prewarm -v
python3 labs/prewarm/verify.py docs/evidence/phase-10/offline
python3 labs/prewarm/review_replay.py docs/evidence/phase-10 /private/tmp/prewarm-review-new-directory
python3 labs/prewarm/experiment.py /private/tmp/prewarm-new-directory
python3 labs/prewarm/supplement.py docs/evidence/phase-10/offline /private/tmp/prewarm-size-new-directory
GOTOOLCHAIN=local go test -race ./internal/prewarm ./internal/control
sh scripts/phase10-demo.sh
```

The output directory must not already exist. Fresh reproduction uses the same
fixtures, not a new independent test set. Models/trace bytes reproduce exactly;
measured Python prediction times and their tiny cost contribution do not.
No third-party Python package or cloud account is required. The service demo
requires the already configured Podman Linux VM and pinned Go toolchain. It
inherits the actual Phase 7/9 journey, local identity/KMS mocks, quotas, cleanup,
and unchanged five-second supervisor deadline.

Trace rows carry start time, feature availability, previous profile observation
time, tenant/artifact fixture identity, six features, missingness, next-arrival
label, a separate simulator oracle compile cost, and split. Never feed oracle
cost or the label to the predictor. Training sees only the chronological train
partition. Validation is reported, without tuning. Models are frozen on disk
before test files are read. Seeds 100–104 are five independent generated worlds;
seed 100 is the embedded shadow example, not a best-test-score selection.

The classifier target is the next inter-arrival <=10 seconds. Replay retains for
10 seconds after service completion. This arrival-relative label is a proxy for
post-completion reuse: traffic during a busy compile cannot benefit, and the
proxy diverges as compile cost grows. Sensitivity multipliers expose this
limitation; they do not correct it. No model promotion is justified.

The replay uses two 128MiB reservations, one slot per tenant, compile occupancy,
a 10MiB artifact ceiling, no queue, no idle-lease eviction before expiry, and
20ms warm service. This intentionally differs from the demo's four 256MiB
slots. The simulator `none` policy releases its slot after each request; the live
no-speculative-prewarm baseline still keeps ordinary demand-filled caches under
the existing lifecycle. These are different retention semantics, so the replay
is not a measured comparison against the deployed baseline.
It neither models CPU-sharing slowdown nor actual compiled-code memory,
network, process startup, unknown outcomes, or distributed fencing. Pressure is
an exogenous fixture covariate, not a measured consequence of each policy.
Profile observations come from a synthetic isolated profiler and can exist for
requests a replay policy would reject. All these counterfactual assumptions are
explicit; no logged placement is used to invent another placement's result.

In the service, `internal/prewarm` stores bounded metadata-only shadow records
for five minutes (256 keys, 512 records). It collects real compile/cold wall time
and cgroup memory.current divided by the configured executor limit, records
current completed measurements, and uses previous successful cold profiles on
hits. This differs from the synthetic profiler and is a distribution shift.
No data is automatically exported or trained on. Authorized project readers
can inspect `/v1/policy-shadow`; invocation credentials cannot. Tenant removal
clears both history and records under the durable deletion fence. The sampler
covers executions reaching control-plane record insertion, not all gateway
admissions or fleetwide load. A missing measurement is never imputed as warm.

The six-value Go predictor validates version/schema, detects >8-standard-
deviation drift, missing/invalid/stale features, and rejects predictions beyond
its 1ms elapsed budget. It cannot forcibly overcome an OS scheduling pause;
there are no unbounded goroutines or arbitrary callbacks. Model proposals
cannot invoke an executor or reserve memory. Scheduler eligibility is unknown
in this collector, so `Allowed` is false, and `Applied` is always false.
The production safety mechanism is the absence of an actuator; any future
canary must independently revalidate tenant/runtime/epoch/capacity constraints.

For a walkthrough, compare the learned and ablated model weights, then explain
why high next-arrival accuracy can coexist with worse system cost: artifact size
correlates with demand in these fixtures, retaining one tenant blocks another,
and rejected demand carries a large explicit penalty. Check every outcome in
`results.json` before looking at averages. The valid-size supplement is explicitly
post-holdout diagnostic evidence and never a retuning opportunity.


Independent review found the original replay omitted idle reservations from the
per-tenant limit and keyed hits by artifact alone. The corrected replay requires
(tenant, artifact) identity and keeps idle slots reserved until expiry. Separate
post-holdout regressions cover multiple artifacts per tenant and colliding names
across tenants. All 470 historical timing-independent results reproduce unchanged;
the original one-artifact-per-tenant fixtures concealed both bugs. See the
[correction evidence](../../docs/evidence/phase-10.md#independent-review-correction-tenant-reservations-and-artifact-identity).
