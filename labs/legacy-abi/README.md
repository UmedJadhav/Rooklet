# Original protocol experiment

Run `go run ./labs/legacy-abi` and `go test ./labs/legacy-abi`.
Read-only sources: Raptor `proto/types.proto`, `sdk/sdk.go`,
`internal/shared/shared.go` (original baseline recorded in Phase 0).
This is an independently written wire-level reproduction, not a production parser.
The request is a valid protobuf HTTPRequest using original fields 1/2/3;
other fields take proto3 defaults. Repeated headers were field 6, and managerPID
was field 11; neither is required to demonstrate trailer ambiguity.

Prediction: short trailers and impossible lengths fail; zero/invalid status is
accepted; leading logs work as designed; interleaving between body writes and
trailer silently moves body bytes into the log region; after-trailer logs corrupt
length/status. The original has no output cap; our 4096-byte harness rejects
excess before parsing instead of risking unbounded allocation.

Observed by tests/demo: exactly those outcomes. Original SDK Header returns a new
map every call, default status is zero, WriteHeader is last-wins. Production SDK
conformance will explicitly reverse those three behaviors.

The demo passes the encoded protobuf through `legacyGuest`'s bounded input reader
and parses its actual echo/trailer output (binary body `00ff`, default status zero).
For real OS stdin/stdout, run `go run ./labs/legacy-abi guest`; supply a protobuf
HTTPRequest and consume the binary output. The lab decoder supports original
length-delimited fields and skips unknown length-delimited fields; scalar/map/PID
semantics are outside this deliberately minimal reproduction.
