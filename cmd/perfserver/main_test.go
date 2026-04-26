package main

import (
	"context"
	"os"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"testing"
	"time"
)

func TestRepresentativeGuestResults(t *testing.T) {
	bytes, err := os.ReadFile("../../artifacts/performance.wasm")
	if err != nil {
		t.Skip("build performance fixture with make fixture")
	}
	c := engine.DefaultConfig()
	// This checks fixture semantics, not the production compile deadline.
	// Parallel race-instrumented packages can slow native compilation heavily.
	c.CompileTimeout = time.Minute
	c.InvokeTimeout = 10 * time.Second
	e, err := engine.New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close(context.Background())
	a, err := engine.NewArtifact(bytes, c.MaxArtifactBytes)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := e.Compile(context.Background(), a, engine.FunctionV1)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	for _, test := range []struct {
		path, body, want string
		length           int
	}{{"noop", "", "ok", 2}, {"json", `{"Name":"rooklet","Values":[1,2,3]}`, "", 27}, {"allocation", "", "227", 3}, {"cpu", "", "", 0}, {"output", "", "", 256 << 10}, {"inference", `[1,2,3,4,5,6,7,8]`, "", 0}} {
		out, err := p.Invoke(context.Background(), abi.Request{Method: "POST", EscapedPath: "/" + test.path, Body: []byte(test.body)})
		if err != nil || out.Response.Status != 200 {
			t.Fatal(test.path, out, err)
		}
		if test.want != "" && string(out.Response.Body) != test.want {
			t.Fatal(test.path, string(out.Response.Body))
		}
		if test.length > 0 && len(out.Response.Body) != test.length {
			t.Fatal(test.path, len(out.Response.Body))
		}
	}
}
