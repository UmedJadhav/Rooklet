# Local actor contract

`New` caps actors, combined Ask/SendWait callers, and supervisor events. Each
actor owns one goroutine, one bounded mailbox, and optionally one idle timer.
Behavior factories and Receive run without registry locks and never concurrently
for one actor. The registry mutex linearizes enqueue against stop. Mailbox
channels are never closed. Send is nonblocking; SendWait is context bounded.
A nil send result transfers ownership, including when cancellation races enqueue.
The sender must create its own deep copy of mutable messages. Context cancellation
after enqueue does not retract side effects; cancelled queued work is skipped.

Ask assigns a correlation ID and a private one-element reply channel, bounded by
the system waiter quota. There is no global response map. Cancellation retires
the waiter immediately; late responses are harmless and never block the actor.
The queued message may remain until its bounded mailbox is serviced or discarded.

Stop(drain=true) rejects admission and finishes queued work. Stop(false) cancels
the active handler context and discards queued work. Both are idempotent for a
retired PID. Shutdown first drains; on deadline it cancels all actors and returns
the deadline error. Retry Shutdown to await actual retirement. **Native handlers
must cooperate.** An uncooperative handler retains its slot; no detached replacement
handler is launched to pretend the old one stopped.

The supervisor installs restart policy at Spawn: maximum restarts in a rolling
window plus fixed nonzero backoff. Panic emits a bounded supervisor event, fails
the current Ask, discards queued work, cancels children, and increments generation.
Factories create fresh state. Current explicitly resolves the next generation;
stale PIDs reject. No failed or ambiguous message is replayed. Factory panics use
the same restart budget. Event overflow increments DroppedEvents; event delivery
is diagnostic, not authoritative supervision. Parent retirement cancels children;
system shutdown waits for every child separately. A child that ignores cancellation
remains charged until it exits. Idle expiry drains after no pending messages;
the receive loop alone resets/stops its one-shot timer after work.

Run `go run ./labs/actors` and `go test -race ./internal/actor`. Actor isolation is
state ownership, not security, durable delivery, exactly-once effects, or CPU/RSS
isolation. Remote identity/authentication and transport belong to Phase 7.

## Incremental reading walkthrough

1. Start at PID, Behavior, entry and Spawn: one registered identity owns one loop.
2. Read find/enqueue/Send: the registry lock protects an atomic admission decision,
   the channel bounds storage, and changed broadcasts capacity/stop transitions.
3. Read acquire/Ask/respond: the waiter ceiling and private reply channel make
   cancellation and late replies independent of a global response registry.
4. Read stop/Stop/Shutdown and run's defer: admission closes before draining;
   forced cancellation never closes a sender-visible mailbox.
5. Read construct/receive and run's failed branch: a supervisor-selected restart
   budget, new generation, fresh factory and discard replace poisoned state.
6. Finish with run's timer: only the loop resets the single idle timer; retirement
   stops it. Follow the counter demo, then the actor-backed HTTP workers.
