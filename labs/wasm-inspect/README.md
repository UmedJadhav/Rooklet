# Wasm bytes to execution (Phase 1 teaching lab)

This independent Go module is educational. Never use it for customer execution.
Specification pin: [WebAssembly Core 1.0, W3C Recommendation 5 December 2019](https://www.w3.org/TR/2019/REC-wasm-core-1-20191205/).
Consult its binary values/modules/instructions (§5), validation (§3), and execution (§4).
The lab implements a subset, not all Core 1.0 or later proposals.

## Reproduce the handwritten add fixture

Use Go 1.27.1 (`GOTOOLCHAIN=local`) and WABT **1.0.42** `wat2wasm`.
Download a platform release from https://github.com/WebAssembly/wabt/releases/tag/1.0.42
and verify its published SHA-256 before extraction. The macOS arm64 archive used here
has SHA-256 `3f654779b436c628db3ca4323c51538815f5fbc887a6d5f3bb1c18d36281e240`.
WABT is an external development tool (Apache-2.0); its executable is not redistributed.

From this directory:

```sh
WAT2WASM=/path/to/wabt-1.0.42/bin/wat2wasm ./assemble.sh
xxd -g1 testdata/add.wasm
```

The checked-in `.wasm` files are generated from the adjacent handwritten `.wat` files;
no debug names are added. `add.wasm` is 41 bytes, SHA-256
`f61fd62f57c41269c3c23f360eeaf1090b1db9c38651106674d48bc65dba88ba`.

## Five-minute raw-byte walkthrough

Read `testdata/add.wat`, then follow these offsets (hexadecimal):

| Offset | Bytes | Meaning |
|---|---|---|
| 00 | `00 61 73 6d` | Wasm magic |
| 04 | `01 00 00 00` | binary version 1 |
| 08 | `01 07` | type section ID 1, payload length 7 |
| 0a | `01 60 02 7f 7f 01 7f` | one function type; two i32 parameters, one i32 result |
| 11 | `03 02 01 00` | function section; one defined function referencing type index 0 |
| 15 | `07 07 01 03 61 64 64 00 00` | export section; name `add`, kind function, function index 0 |
| 1e | `0a 09 01 07` | code section; one body, body byte length 7 |
| 22 | `00` | zero groups of additional locals (parameters already are locals) |
| 23 | `20 00 20 01 6a 0b` | local.get 0; local.get 1; i32.add; end |

Minute 1: identify magic/version. Minute 2: distinguish section lengths from vector counts.
Minute 3: connect export function index → function type index → signature.
Minute 4: trace operands for inputs 20 and 22: `[] → [20] → [20,22] → [42]`.
Minute 5: change the last local index to 2 and explain why validation must reject it
before execution. Function indices and type indices are separate namespaces; imported
functions precede defined functions. Section/body lengths include their payloads only.

## Run and verify

From the repository root, `make lab-fixtures` downloads the pinned assembler into
ignored `.cache/`, verifies the pinned archive digest, and rebuilds every fixture.
The bootstrap supports macOS arm64 and Linux x64; on other hosts supply a verified
WABT 1.0.42 executable with `WAT2WASM=/path/to/wat2wasm make lab-fixtures`.
`make lab-test lab-vet lab-race lab-demo` covers this nested Go module explicitly.
`make verify demo` includes it along with Phase 0. CI rebuilds fixtures on Linux
and checks the Git diff; both configured hosts run the lab tests/vet/race/demo.
A configured CI workflow is not evidence that hosted jobs have run.

From this directory:

```sh
GOTOOLCHAIN=local go run ./cmd/wasm-inspect inspect testdata/add.wasm
GOTOOLCHAIN=local go run ./cmd/wasm-inspect run testdata/add.wasm add 20 22
GOTOOLCHAIN=local go run ./cmd/wasm-inspect run -budget 100 testdata/control.wasm infinite
GOTOOLCHAIN=local go run ./cmd/wasm-inspect demo
GOTOOLCHAIN=local go test -run '^$' -fuzz '^FuzzParse$' -fuzztime=15s -parallel=2
GOTOOLCHAIN=local go test -run '^$' -fuzz '^FuzzValidationAgainstWazero$' -fuzztime=15s -parallel=2
```

The `run` command grants no host imports. The demo deliberately supplies `env.log`
with stdout as its sink. Library embedders explicitly supply a `Host` capability.
There is no WASI, ambient guest filesystem, environment, clock, or networking API.
The CLI's host-side file reads are not guest capabilities.

## Exact supported profile

| Construct | Accepted behavior |
|---|---|
| Binary | Version 1, ordered unique standard sections; repeated custom sections with UTF-8 names are ignored |
| Signatures/locals | i32 only; up to one result; parameters precede zero-initialized locals |
| Sections | type, one optional function import, function, one optional memory, function/memory exports, code, active data |
| Host import | One function, signature `(i32,i32)->()`; linking requires `env.log`, a supplied callback, and defined memory |
| Numeric | `i32.const`, `i32.add`, `i32.sub`, `i32.eqz`, `eq`, `ne`, signed/unsigned `lt`, `gt`, `le`, `ge` |
| Variables/calls | `local.get`, `local.set`, direct `call`, `drop` |
| Control | `block`, `loop`, `br_if`, `end`; block type empty or i32 result, no block parameters |
| Memory | wasm32; 64 KiB pages; `i32.load`, `i32.store`, `memory.size`, `memory.grow`; unaligned access allowed, alignment hint at most 2 |
| Data | Active memory-zero segments with `i32.const` offsets; initialized in order, later segments overwrite earlier bytes |

All other opcodes/section kinds/types are rejected, including `if/else`, `br`,
`return`, `unreachable`, `local.tee`, division, multiplication, floats, i64, globals,
tables, indirect calls, start functions, reference types, SIMD, threads, shared
memory, bulk memory, multiple memories, memory64, multi-value, and WASI.
Division is intentionally absent, so no division-trap claim is made. Add/sub wrap
modulo 2^32; comparisons choose signed or unsigned interpretation of the same bits.
Legal padded LEB encodings are accepted within 32-bit width limits; unused high
bits must match unsigned zero-extension or signed sign-extension.

The i32-only validator uses a stack height as its type-stack representation: every
admitted stack value is proven i32. Blocks forbid consuming values below their
entry height. Every normal end must have exactly the declared results. A taken
branch discards temporary operands, preserves a block/function result, and exits
to that label's end. A loop label has zero arguments even when the loop has an i32
result; branching resets its stack and restarts its body. `br_if` fallthrough
retains the label arguments. There are no stack-polymorphic unreachable paths in
this profile because their producing instructions are not admitted.

## Resource and ownership contract

| Resource | Lab ceiling |
|---|---|
| Module/file bytes | 1 MiB, checked before decode/allocation; CLI bounded read |
| Sections, types, defined functions, exports, data segments | 4,096 each; at most one additional imported function |
| Name bytes | 4,096; valid UTF-8 |
| Parameters + locals per frame | 1,024 |
| Operand values per frame | 4,096 |
| Control labels | 128 including the function label |
| Call frames | 128 including host import frames |
| Guest instructions per invocation | Caller chooses 1..10,000,000; default CLI 10,000 |
| Memory | 16 pages (1 MiB); a smaller declared maximum is honored; omitted maximum uses the lab ceiling |
| Host log bytes | 4,096 per call, 65,536 total per invocation |

The budget counts each executed opcode (including control markers) and one step
for entering a host import; it is shared across calls and renewed by Invoke.
Instruction budget, call depth, and memory ceilings are independent. Context
cancellation is checked on every iteration. A trusted host callback must honor its
context; neither the budget nor Go can forcibly terminate arbitrary host code.
The CLI adds a two-second wall deadline. This is an educational in-process lab,
not a security sandbox or a claim about production isolation.

A parsed Module owns copied function/data bytes and can be shared read-only.
Instantiate creates fresh memory; an Instance is caller-serialized and retains its
memory between calls. Locals/stacks are new per call. Traps do not roll back earlier
guest writes. `ReadMemory` and log callbacks receive owned copies; retaining or
mutating them cannot alias guest memory. Range checks widen addresses and offsets
to uint64 before addition, then compare lengths by subtraction before converting
to host indices. Failed growth returns i32 -1 and leaves memory unchanged.

```mermaid
flowchart LR
  Module["Module: immutable types + decoded code + data"] --> Instance["Instance: mutable linear memory"]
  Invoke["Invoke: one budget + context"] --> Frames["Call stack: function, PC, locals, labels"]
  Frames --> Values["Operand stack per frame: temporary i32 values"]
  Values -->|"checked load/store addresses"| Instance
  Instance -->|"bounds check then copy"| Host["Host log: owned byte slice"]
```

A call stack remembers *where to return* and each function's locals. An operand
stack holds *values an instruction consumes*. Linear memory holds *guest bytes*
across function calls. None is a substitute for the others.

## Failure classes and independent oracle

`ErrMalformed` means an invalid binary envelope/encoding; `ErrInvalid` means an
invalid index, type, or stack program in the admitted profile; `ErrUnsupported`
means the lab does not implement that construct (it may be valid Wasm).
`ErrLimit` is the lab's finite resource policy. `ErrLink` is an unavailable import
or export, `ErrTrap` is a runtime memory failure, and `ErrBudget` terminates excess
instruction work. Context and host-callback errors retain their original identity
through Go error wrapping. Rejecting unsupported input does not claim it is
malformed, and accepting an envelope with Decode does not permit execution:
Instantiate requires a Module returned by Parse.

The test-only oracle is [Wazero v1.12.0](https://github.com/wazero/wazero/releases/tag/v1.12.0),
with Go minimum 1.25.0, tested here on the pinned Go 1.27.1. Its transitive x/sys
v0.44.0 also requires Go 1.25.0. The production engine decision belongs to Phase 2.
The root's v1.6.0 remains a baseline fixture dependency. No Wazero code is called
by this lab's decoder, validator, interpreter, or CLI.

Tests cover all supported numeric opcodes with boundary values and deterministic
random inputs, calls/locals/structured branch results, memory contents/growth/traps,
and copied import payloads. FuzzParse also instantiates and invokes up to eight
accepted exports with a 256-step budget. Differential fuzzing is one-way: every
lab-accepted executable must compile in the more capable reference engine.
This is bounded test evidence, not a full Wasm conformance proof.

Reference caveat found during differential fuzzing: Wazero 1.12.0's optional debug
custom-section reader treats a zero-byte payload at EOF as an EOF error. WABT
1.0.42 validates that module; Core custom payloads permit zero bytes. The oracle
uses `WithDebugInfoEnabled(false)` and retains the exact shape as a regression
seed; it does not ignore executable validation failures. Custom metadata remains
outside the teaching interpreter's semantics. See `internal/wasm/binary/custom.go`
and `decoder.go` in the pinned dependency for the reference implementation detail.

A targeted follow-up also confirmed that the reference always interprets `name`
custom payloads even with DWARF disabled. An opaque `name` payload ending in `ff`
is accepted by the lab and by WABT with `--ignore-custom-section-errors`, but the
reference rejects the optional metadata. Differential fuzzing therefore removes
custom sections **only after** the lab validates their framing and UTF-8 names;
it preserves every standard-section byte, including padded LEBs. A regression
checks this preservation. No standard executable rejection is suppressed.
