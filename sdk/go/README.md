# Go guest SDK

```go
package main

import (
    "log"
    "net/http"
    sdk "rooklet.local/rooklet/sdk/go"
)

func main() {
    err := sdk.Handle(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
        w.Header().Add("Set-Cookie", "first=1")
        w.Header().Add("Set-Cookie", "second=2")
        log.Print("handled request") // standard log defaults to stderr
        _, _ = w.Write([]byte("hello")) // implicitly status 200
    }))
    if err != nil { log.Fatal(err) }
}
```

Build inside this module using Go 1.27.1:
`GOOS=wasip1 GOARCH=wasm CGO_ENABLED=0 go build -trimpath -buildvcs=false -o guest.wasm ./path/to/main`.
For a separate local module, require `rooklet.local/rooklet v0.0.0` and use a local
`replace rooklet.local/rooklet => /path/to/rooklet`; no external module release has
been published. Host loads this guest with `engine.FunctionV1` and calls `Invoke`.

[ABI contract](../../abi/v1.md) specifies body/header/frame limits, timeouts,
unsupported streaming and exact response-writer semantics. `InvocationMetadata`
reads correlation/deadline from request context. It never authenticates the caller.
All stdlib `log` calls must keep stderr as destination. Never print to stdout,
including after `Handle` returns. `Serve` exposes a reader/writer seam for native
unit tests; unlike the engine, it cannot forcibly terminate a blocking Go handler.

Run `make abi-demo` for actual host/guest round-trips. `make fixture` builds the
malicious/conformance fixture from auditable source; no unknown binaries are used.
