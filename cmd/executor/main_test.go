package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"rooklet.local/rooklet/abi"
	"rooklet.local/rooklet/internal/engine"
	"rooklet.local/rooklet/internal/executor"
	"strings"
	"testing"
	"time"
)

func TestLogRedaction(t *testing.T) {
	b := redact([]byte("token=secret password=password"), map[string]string{"SECRET_API_KEY": "secret", "APP_PASSWORD": "password"})
	if strings.Contains(string(b), "secret") || strings.Contains(string(b), "password") {
		t.Fatal(string(b))
	}
}

func TestVerifiedArtifactRegistration(t *testing.T) {
	data, err := os.ReadFile("../../artifacts/function.wasm")
	if err != nil {
		t.Fatal(err)
	}
	c := engine.DefaultConfig()
	c.CompileTimeout = time.Minute
	c.InvokeTimeout = 30 * time.Second
	runtime, err := engine.New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close(context.Background())
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	in := executor.Request{ArtifactDigest: digest, Request: abi.Request{Method: "GET", EscapedPath: "/"}}
	out := execute(runtime, c, in, executor.Response{})
	if !out.ArtifactMissing || out.Error != "" || runtime.Stats().Entries != 0 {
		t.Fatal("missing executed", out)
	}
	in.Prefetch = true
	in.Wasm = append([]byte(nil), data...)
	in.Wasm[len(in.Wasm)-1] ^= 1
	out = execute(runtime, c, in, executor.Response{})
	if out.Error != "artifact_invalid" || runtime.Stats().Entries != 0 {
		t.Fatal("corrupt registration", out)
	}
	in.Wasm = data
	out = execute(runtime, c, in, executor.Response{})
	if out.Error != "" || out.ArtifactMissing || out.CacheHit {
		t.Fatal("registration", out)
	}
	in.Wasm = nil
	in.Prefetch = false
	for i := 0; i < 2; i++ {
		out = execute(runtime, c, in, executor.Response{})
		if out.Error != "" || !out.CacheHit {
			t.Fatal(out)
		}
		fresh := false
		for _, h := range out.Response.Headers {
			if h.Name == "X-Calls" && h.Value == "1" {
				fresh = true
			}
		}
		if !fresh {
			t.Fatal("guest state retained", out.Response.Headers)
		}
	}
	if err = runtime.TrimCache(); err != nil {
		t.Fatal(err)
	}
	out = execute(runtime, c, in, executor.Response{})
	if !out.ArtifactMissing || out.ExecuteNanos != 0 {
		t.Fatal("evicted reference executed", out)
	}
}

func TestPrefetchNeverExecutesGuest(t *testing.T) {
	c := engine.DefaultConfig()
	c.Mode = engine.Interpreter
	c.CompileTimeout = 10 * time.Second
	machine, err := engine.New(c)
	if err != nil {
		t.Fatal(err)
	}
	defer machine.Close(context.Background())
	data, err := os.ReadFile("../../artifacts/function.wasm")
	if err != nil {
		t.Fatal(err)
	}
	a, err := engine.NewArtifact(data, c.MaxArtifactBytes)
	if err != nil {
		t.Fatal(err)
	}
	out := execute(machine, c, executor.Request{Wasm: data, ArtifactDigest: a.Digest(), Prefetch: true, Request: abi.Request{Method: "POST", EscapedPath: "/sleep"}}, executor.Response{})
	if out.Error != "" || out.ExecuteNanos != 0 || out.Response.Status != 0 || machine.Stats().ActivePrograms != 0 || out.CacheBytes != len(data) {
		t.Fatal(out)
	}
}

func TestArtifactBytesCannotDirectlyExecuteGuest(t *testing.T) {
	// Invalid demand registration must return before touching an engine at all.
	out := execute(nil, engine.DefaultConfig(), executor.Request{ArtifactDigest: fmt.Sprintf("%064x", 0), Wasm: []byte("artifact")}, executor.Response{})
	if out.Error != "artifact_invalid" || out.ExecuteNanos != 0 || out.Response.Status != 0 {
		t.Fatal(out)
	}
}
