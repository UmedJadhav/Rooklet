# Local engine contract (Phase 2)

`New(DefaultConfig())` creates an adapter; it does not start an executor process.
`ReadArtifact(ctx, path, limit)` reads a trusted local regular file and closes its
file descriptor; `NewArtifact` copies a bounded caller slice. `Compile(ctx, a,
Pure)` or `Compile(ctx, a, WASICommand)` validates/compiles and returns a Program
lease plus timings. Always `defer program.Close()`. Use `Call(ctx,"add",40,2)` for
numeric exports or `Run(ctx,input)` for a WASI `_start () -> ()` command. Always
close the Engine after leases are released. Errors expose the stable invocation
code; `errors.Is`/`errors.As` can inspect private causes internally.

## Owners and limits

| Resource | Owner, lifetime and bound |
|---|---|
| Artifact bytes | Immutable Artifact owned by caller; 10 MiB maximum; caller must bound artifacts held outside this adapter |
| Compile admission | Engine: 8 admitted leases/compiles including gate waiters, one compile gate, immediate rejection beyond capacity; no detached compile goroutine |
| Artifact cache | Engine: 32 MiB retained/reserved source bytes, 16 entries, LRU of unreferenced entries; pinned capacity rejects misses |
| Compiled code | One Wazero runtime/CompiledModule per cache entry; engine-supported reuse, closed on eviction/shutdown; entry count bounded, **compiled bytes/RSS opaque, no hard cap** |
| Program lease | Caller closes idempotently; retains compiled entry and admission slot; calls on a single lease reject busy immediately; distinct leases may execute concurrently |
| Guest state | One fresh unnamed instance per call; linear memory ≤2,048 pages (128 MiB); memory/globals/tables/WASI state closed on success, trap or cancellation |
| Numeric values | ≤32 numeric parameters/results (256 bytes each); no reference-valued host boundary; request copy and owned result |
| WASI buffers | Per call: input copy ≤1 MiB, stdout ≤1 MiB, stderr ≤64 KiB; sticky overflow fails even when guest ignores errno |
| Capabilities | Fixed versioned policy: WASI function-name/signature allowlist from registered host; no imported memory/global/table, FS preopens, inherited env, network or arbitrary I/O; fixed argv |
| Clocks/sleep/random | Wall/monotonic clocks available; sleep observes request cancellation; default deterministic random is **not cryptographic entropy** |
| Context | Caller deadline is never extended; compile maximum 5s, invocation maximum 1s; tests use 60s compile for race-instrumented Go guest |

Inputs must not be concurrently mutated while copied. No caller buffer is retained.
Wazero validation runs before a small bounded import-kind scan that closes the
public metadata gap for global/table imports. It is not the teaching validator.
Pure exports have no imports; WASI names and signatures are checked before a
Program is returned. Core features are explicitly V2 with debug parsing disabled.
A Wasm start section executes during instantiation (and is bounded by the call's
context); the WASI exported `_start` executes afterward, measured separately.

The cache key includes SHA-256, pinned engine version, Go version, OS, architecture,
engine mode, ABI profile, memory cap and engine/capability policy revision. This
is compatibility identity, **not tenant authorization**. No persistent native-code
cache or caller-provided runtime configuration is accepted. Wazero's default
per-runtime cache and CompiledModule handles supply code reuse; fresh mutable
instances are never pooled. Admission serializes and rechecks cache misses, so
concurrent successful same-artifact preparations compile once.

`TrimCache` closes only idle entries, rejecting a busy compiler. `Engine.Close`
stops new admission, waits for leases under its supplied context, then closes all
entries. Timeout leaves it closing; release leases and retry. It does not forcibly
terminate a Go compiler or revoke leaked caller leases. Program.Close waits for
that lease's bounded active guest call and clears references. Cleanup uses fresh
background contexts only for resource close, never to execute a request.

## What these bounds do not establish

Wazero 1.12.0 does not expose native compiled size or a compiled-memory quota.
Artifact accounting is exact source-byte storage accounting, not a surrogate for
native-code size. Decode/validation and a single function compile are not hard
preemptible. Compilation is synchronous: cancellation is checked before admission,
after the compile gate, after Wazero compile and before publishing a cache entry;
late results are discarded/closed. One admitted compiler can still exceed its
wall deadline or exhaust the shared host. Host allocations, tables, stacks, compiler
workspace, retained code, allocator slack and aggregate concurrency exceed linear
memory accounting. Strong hostile-upload limits need a killable validator/executor
process with Linux resource enforcement in Phases 5–6. Local macOS evidence is
neither Linux isolation evidence nor permission to expose customer code.

Local file reads check a byte cap and regular-file type; an OS file operation may
block despite context cancellation. Do not use this trusted-path helper as an
untrusted filesystem/upload endpoint. Future network host calls require independent
deadlines/byte limits and destination authorization; arbitrary host I/O is absent.

## Measurements

`make engine-demo` runs a short demonstration. `make engine-experiment` prints
JSONL with five paired miss/hit trials per mode and guest; redirect it to a file.
`python3 scripts/phase02-summary.py file.jsonl` summarizes all stage distributions.
Read includes local file read/close, immutable copy and digest. Prepare includes
admission/cache lookup, compilation and host initialization; nested compile timing
is Wazero validation/compilation only (zero on a retained-handle hit). Instantiate
includes Wasm start-section execution, but excludes exported command `_start`.
Execute is the pure function or command `_start` (including Go runtime startup).
Decode is numeric checking or JSON validation, not the future HTTP ABI. Total also
includes request setup/module cleanup/lease close. Runtime teardown follows each
paired trial; code is retained between miss/hit, guest instances are not. Filesystem
page cache/host process/toolchain remain warm. Empty timer overhead is reported
without subtraction. These sequential local samples are not a throughput/SLO test.

Finite pure and WASI soaks include failures, GC-separated RSS/heap/fd samples and
post-close counters. They detect growth/leaks in this run, not an absolute bound or
per-request RSS attribution. The module notifier used in tests is experimental and
never exposed as a production API.

## Function ABI v1 (Phase 3)

Compile with `FunctionV1` (`function-abi-v1`) then call `Program.Invoke(ctx,
abi.Request{...})`. It returns validated response fields, separate stderr and
timings. `Run` is only for the older raw WASI command profile; `Invoke` only for
function v1. The profile participates in the existing compiled-code cache key;
unknown profiles fail with `abi_unsupported`. Guest wire version is independently
checked after execution. Declared profile is a compatibility binding, not proof
that untrusted code behaves; output always passes the boundary validator.

The profile grants exactly the existing WASI capabilities and preserves fresh
instance lifecycle. Deadline covers encoding, invocation and decode, clamped to
caller, configured engine limit and any earlier metadata deadline. Metadata is
host-built, never derived from an identity header. HTTP headers/status are validated
before hop-by-hop stripping. No parser detail or raw partial stdout is returned
on malformed output. See [wire contract](../../abi/v1.md) for exact limits.

Input/output caps remain **1 MiB for the complete frame**, including the 12-byte
frame header, metadata, header pairs and field lengths. The 960 KiB body limit
leaves space for maximum request fields. The maximum accepted request with all
field maxima is 1,032,392 bytes (960 KiB body, 32 KiB serialized headers,
16 KiB path/query, 32-byte method, 128-byte ID, 8-byte deadline, 20 field-length
bytes, 12-byte frame header). Response maximum is 1,015,828 bytes. Copy counts
are bounded but multiple buffers coexist; these numbers are not aggregate RSS.

`make abi-demo` runs the legacy failure lab and new host/guest experiment;
`make abi-fuzz` exercises framing. CI rebuilds `artifacts/function.wasm` from Go
source. Host tests cover v2, malformed stdout, invalid status/header, trailing logs,
hop stripping, max binary body, deadline and repeated fresh state.
