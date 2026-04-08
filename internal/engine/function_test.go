package engine

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/invocation"
)

func functionEngine(t *testing.T) (*Engine, *Program) {
	t.Helper()
	b, err := os.ReadFile("../../artifacts/function.wasm")
	if err != nil {
		t.Fatal("run make fixture:", err)
	}
	a, err := NewArtifact(b, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	c := DefaultConfig()
	c.CompileTimeout = time.Minute
	// Race-instrumented host execution competes with other package fixture builds.
	// Conformance is not a latency assertion; the explicit timeout test stays 50ms.
	c.InvokeTimeout = 30 * time.Second
	e, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := e.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	p, _, err := e.Compile(context.Background(), a, FunctionV1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	if e.Key(a, FunctionV1) == e.Key(a, WASICommand) {
		t.Fatal("profile cache collision")
	}
	if _, _, err = e.Compile(context.Background(), a, Profile("function-abi-v2")); invocation.ErrorCode(err) != invocation.InvalidABI {
		t.Fatal(err)
	}
	return e, p
}
func TestFunctionCompatibilityAndRoundTrip(t *testing.T) {
	e, p := functionEngine(t)
	req := abi.Request{Method: "POST", EscapedPath: "/caf%C3%A9/%2f", RawQuery: "a=1&a=2&q=%FF&empty=", Headers: []abi.Header{{Name: "X-Repeated", Value: "one"}, {Name: "X-Repeated", Value: "two"}, {Name: "Connection", Value: "X-Secret"}, {Name: "X-Secret", Value: "drop"}, {Name: "X-Invocation", Value: "tenant-spoof"}}, Body: []byte{0, 255, 128, 'x'}, Metadata: abi.Metadata{InvocationID: "platform-id"}}
	for i := 0; i < 2; i++ {
		result, err := p.Invoke(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		h, err := abi.ToHTTP(result.Response.Headers)
		if err != nil {
			t.Fatal(err)
		}
		if result.Response.Status != 201 || !bytes.Equal(result.Response.Body, req.Body) || !reflect.DeepEqual(h.Values("Set-Cookie"), []string{"a=1", "b=2"}) || !reflect.DeepEqual(h.Values("X-Repeated"), []string{"one", "two"}) || h.Get("X-Calls") != "1" || h.Get("X-Path") != req.EscapedPath || h.Get("X-Query") != req.RawQuery || h.Get("X-Method") != "POST" || h.Get("X-Invocation") != "platform-id" {
			t.Fatalf("%+v %v", result.Response, h)
		}
		if !bytes.Contains(result.Stderr, []byte("stderr fixture log")) {
			t.Fatal("missing separate log")
		}
	}
	empty, err := p.Invoke(context.Background(), abi.Request{Method: "GET", EscapedPath: "/empty"})
	if err != nil || empty.Response.Status != http.StatusOK || len(empty.Response.Body) != 0 || len(empty.Response.Headers) != 0 {
		t.Fatalf("%+v %v", empty, err)
	}
	req.Body = bytes.Repeat([]byte{0xff}, abi.MaxBodyBytes)
	result, err := p.Invoke(context.Background(), req)
	if err != nil || !bytes.Equal(result.Response.Body, req.Body) {
		t.Fatalf("max body: %v", err)
	}
	if e.Stats().ActiveInstances != 0 {
		t.Fatal("instance leaked")
	}
	if _, err := p.Run(context.Background(), nil); invocation.ErrorCode(err) != invocation.InvalidABI {
		t.Fatal("raw API accepted function profile")
	}
}
func TestFunctionHostBoundary(t *testing.T) {
	_, p := functionEngine(t)
	for path, want := range map[string]invocation.Code{"/v2": invocation.InvalidABI, "/malformed": invocation.PlatformError, "/invalid-status": invocation.PlatformError, "/invalid-header": invocation.PlatformError, "/trailing": invocation.PlatformError} {
		result, err := p.Invoke(context.Background(), abi.Request{Method: "GET", EscapedPath: path})
		if err == nil || invocation.ErrorCode(err) != want || err.Error() != string(want) || len(result.Response.Body) != 0 || len(result.Stderr) != 0 {
			t.Fatalf("%s: %+v %v", path, result, err)
		}
	}
	hop, err := p.Invoke(context.Background(), abi.Request{Method: "GET", EscapedPath: "/hop"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hop.Response.Headers, []abi.Header{{Name: "Set-Cookie", Value: "a=1"}, {Name: "Set-Cookie", Value: "b=2"}}) {
		t.Fatalf("hop-by-hop leak: %v", hop.Response.Headers)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := p.Invoke(ctx, abi.Request{Method: "GET", EscapedPath: "/sleep"}); invocation.ErrorCode(err) != invocation.Timeout {
		t.Fatal(err)
	}
	if _, err := p.Invoke(context.Background(), abi.Request{Method: "GET", EscapedPath: "/sleep", Metadata: abi.Metadata{DeadlineUnixMilli: time.Now().Add(-time.Second).UnixMilli()}}); invocation.ErrorCode(err) != invocation.Timeout {
		t.Fatal(err)
	}
	// A failed/malformed/terminated instance cannot poison the retained program.
	if _, err := p.Invoke(context.Background(), abi.Request{Method: "GET", EscapedPath: "/empty"}); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(frameFailure(abi.ErrUnsupported), abi.ErrUnsupported) {
		t.Fatal("private cause lost")
	}
}
