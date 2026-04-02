package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"rooklet.local/rooklet/internal/invocation"
)

func TestHelloFixture(t *testing.T) {
	path := "../../artifacts/hello.wasm"
	if _, err := os.Stat(path); err != nil {
		t.Fatal("build fixtures first with make fixture:", err)
	}
	var previous string
	for range 2 {
		// Wazero 1.12 compiler race instrumentation can exceed the CLI
		// five-second budget; this trusted-fixture test is not a latency gate.
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		got := run(ctx, path)
		cancel()
		if got.Code != "" || got.Output != "Hello, Rooklet!\n" || got.InvocationID == "" || got.InvocationID == previous {
			t.Fatalf("%+v", got)
		}
		previous = got.InvocationID
	}
}

func TestInvalidFixture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bad.wasm")
	if err := os.WriteFile(path, []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	got := run(context.Background(), path)
	if got.Code != invocation.InvalidArtifact || got.InvocationID == "" || got.Output != "" {
		t.Fatalf("%+v", got)
	}
}

func TestOutputBound(t *testing.T) {
	var out boundedOutput
	if _, err := out.Write(make([]byte, outputLimit)); err != nil {
		t.Fatal(err)
	}
	if _, err := out.Write([]byte("x")); err == nil || out.Len() != outputLimit {
		t.Fatal("output exceeded bound")
	}
}
