// The runnable Phase 3 experiment validates results before printing success.
package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"reflect"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/invocation"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
func run() error {
	ctx := context.Background()
	c := engine.DefaultConfig()
	c.CompileTimeout = time.Minute
	c.InvokeTimeout = 5 * time.Second
	e, err := engine.New(c)
	if err != nil {
		return err
	}
	defer e.Close(ctx)
	a, err := engine.ReadArtifact(ctx, "artifacts/function.wasm", c.MaxArtifactBytes)
	if err != nil {
		return err
	}
	p, _, err := e.Compile(ctx, a, engine.FunctionV1)
	if err != nil {
		return err
	}
	defer p.Close()
	fmt.Println("prediction: exact binary/path/query/cookies; default empty 200; each fresh instance counter=1; stdout corruption -> platform_error; v2 -> abi_unsupported")
	req := abi.Request{Method: "POST", EscapedPath: "/caf%C3%A9/%2F", RawQuery: "q=%FF&a=1&a=2", Headers: []abi.Header{{Name: "X-Repeated", Value: "a"}, {Name: "X-Repeated", Value: "b"}}, Body: []byte{0, 255, 128}, Metadata: abi.Metadata{InvocationID: "demo-correlation"}}
	for i := 0; i < 2; i++ {
		result, err := p.Invoke(ctx, req)
		if err != nil {
			return err
		}
		h, err := abi.ToHTTP(result.Response.Headers)
		if err != nil {
			return err
		}
		if !bytes.Equal(result.Response.Body, req.Body) || result.Response.Status != 201 || h.Get("X-Calls") != "1" || h.Get("X-Path") != req.EscapedPath || h.Get("X-Query") != req.RawQuery || !reflect.DeepEqual(h.Values("Set-Cookie"), []string{"a=1", "b=2"}) || len(result.Stderr) == 0 {
			return fmt.Errorf("roundtrip mismatch")
		}
		fmt.Printf("roundtrip %d: status=%d body=%x path=%s query=%s cookies=%q counter=%s stderr-separate=true\n", i+1, result.Response.Status, result.Response.Body, h.Get("X-Path"), h.Get("X-Query"), h.Values("Set-Cookie"), h.Get("X-Calls"))
	}
	result, err := p.Invoke(ctx, abi.Request{Method: "GET", EscapedPath: "/empty"})
	if err != nil {
		return err
	}
	if result.Response.Status != 200 || len(result.Response.Body) != 0 {
		return fmt.Errorf("empty response mismatch")
	}
	fmt.Println("empty: status=200 body-bytes=0")
	for _, path := range []string{"/malformed", "/invalid-status", "/invalid-header", "/trailing", "/v2"} {
		_, err := p.Invoke(ctx, abi.Request{Method: "GET", EscapedPath: path})
		want := invocation.PlatformError
		if path == "/v2" {
			want = invocation.InvalidABI
		}
		if err == nil || invocation.ErrorCode(err) != want || err.Error() != string(want) {
			return fmt.Errorf("unexpected error at %s: %v", path, err)
		}
		fmt.Printf("%s: public-error=%s\n", path, err)
	}
	fmt.Printf("active-instances-after-calls=%d\n", e.Stats().ActiveInstances)
	return nil
}
