# Local HTTP execution

Build source fixtures and run:

```
make fixture build
./bin/gateway -wasm artifacts/function.wasm -listen 127.0.0.1:8080
curl --data-binary 'hello' http://127.0.0.1:8080/invoke
# Ctrl-C/SIGTERM drains and prints final resource counters.
make actor-demo gateway-demo
make gateway-experiment
python3 scripts/phase04-process.py
```

This is one **development tenant**, not authenticated public hosting. The default
binary prefetches and validates its fixed artifact before listening. Defaults:
4 worker actors + 4 dispatchers, queue 16, tenant reservations 20, accepted TCP
connections 64, telemetry records 256, input body 960 KiB, ABI headers 32 KiB.
HTTP header timeout 1s, request/read/write budget 2s, cleanup/response reserve
100ms, idle connections 5s. net/http's parser adds its documented header slop;
ABI header validation applies its stricter byte/pair limits before guest execution.
Artifact cache limits and 5s compile / 1s invoke defaults remain engine-owned.

Service owns a Runner. LocalRunner owns the engine and fixed immutable artifact.
Compile/Invoke leases close before returning. Caller cancellation removes queued
jobs immediately. An executing native adapter must cooperate; its worker/admission
slot remains charged until actual return even if HTTP already reports timeout.
No request is retried on actor failure. Current resolves a replacement worker only
for a subsequent invocation. Excess HTTP requests receive capacity_unavailable;
there is no implicit downstream retry or Retry-After promise.

Snapshot accounting:
- Offered counts handler entries. Admitted means successfully queued, not merely
  body-reading reservation. Rejected includes invalid routes/bodies and either
  capacity rejection branch. During reads, Offered can temporarily exceed
  Admitted+Rejected; after retirement it equals their sum.
- Admitted equals Completed+Cancelled+TimedOut+Failed after HTTP terminal states.
  Active is outstanding reservations, including work surviving HTTP timeout;
  Running is dispatcher-held work, QueueDepth/OldestQueueAge describe waiting work.
- CompileCount counts request-path actual compile attempts observed in returned
  timings; startup prefetch is reported separately by experiment manifest and
  Engine cache stats. ArtifactBytes is retained input bytes, **not native code or
  RSS**. No aggregate memory/security guarantee follows from these bounds.
- Events report Admission (validation before read), Read, Queue, Run, Encode,
  Write and Total. Engine CompileWait/Compile/Instantiate/Execute are nested
  detail inside Run, not additive extra stages. Timed-out work reports observed
  run time at HTTP completion; the worker can retire later. Percentiles do not add.
- Started indicates worker dispatch, not proof of guest side effects. Delivered
  means local Write/Flush success, not acknowledgement. Public errors never expose
  panic strings, host paths, stdout/stderr or stacks.

The bounded listener is necessary for the connection-goroutine ceiling. Mounting
Service on an arbitrary external server does not inherit that ceiling or header
parser timeouts. HTTP/2/TLS need a separately tested stream admission policy.
The library cannot force arbitrary ResponseWriters/Readers or Go handlers to stop.

See ADR 0006 and docs/evidence/phase-04.md for failure evidence and launch gates.
